package gateway

import (
	"errors"
	"fmt"
	"sort"
	"time"

	graphql "github.com/IodeSystems/graphql-go/v3"

	"github.com/iodesystems/gwag/v2/gw/ir"
)

// Quarantine. The registration check (schema_check.go) sees one
// namespace at a time, so a clash between namespaces it cannot see (a
// downstream GraphQL scalar and an x-gwag-scalar of the same rendered
// name) lets a slot in whose full build fails. Without quarantine that
// slot fails every later build and freezes the gateway on its last
// good schema.
//
// On a failed full build, assembleLocked builds without the
// candidates: the slots changed (created, swapped, re-baked) since the
// last good build plus the slots already quarantined. If that build
// fails too, the last good schema stays (the failure is not a
// candidate's). Otherwise the candidates are added back in order and
// each one that does not build with the ones kept before it is
// quarantined: it stays registered (in g.slots, in the admin listing,
// in the registry KV) but is not in the schema, the dispatchers or
// the gRPC ingress. The greedy pass uses a binary search for the
// longest prefix that builds, so k quarantined slots cost O(k log n)
// builds, not n.
//
// With a resolution order (standalone, or a cluster at
// levelSlotClaims) the verdict must be the one a pass over every slot
// in order gives, whatever this node saw first. verdictHoldsLocked
// checks that (one build per quarantined slot that comes before a
// non-candidate); when it does not hold, the pass runs again over
// every slot from the first candidate on.
//
// The order: standalone, local registration order; a cluster at
// levelSlotClaims, the slot claims (slot_claims.go), so every node
// reaches the same verdict; a cluster below it, sorted (namespace,
// version), and a node that saw the slots arrive in another order can
// reach another verdict.
//
// Quarantined slots are candidates again on every rebuild, so one
// comes back as soon as the slot it clashed with leaves or it is
// swapped for a schema that builds. Releasing the slot clears its
// entry. Quarantine itself is derived state on each node; nothing
// about it is written to the cluster.

// quarantinedSlot is a slot left out of the schema.
type quarantinedSlot struct {
	err   string
	since time.Time
	// prefix is the slots before this one in resolution order when
	// the last build quarantined it (ordered builds only), for
	// knownQuarantinedLocked.
	prefix []*slot
}

// markSlotChangedLocked records that key's slot was created, swapped,
// re-baked or released since the last good build. Caller holds g.mu.
func (g *Gateway) markSlotChangedLocked(key poolKey) {
	if g.changedSlots == nil {
		g.changedSlots = map[poolKey]bool{}
	}
	g.changedSlots[key] = true
}

// isQuarantinedLocked reports whether key is left out of the schema.
// Caller holds g.mu.
func (g *Gateway) isQuarantinedLocked(key poolKey) bool {
	_, ok := g.quarantined[key]
	return ok
}

// quarantineSnapshot copies the quarantine for the admin listing.
func (g *Gateway) quarantineSnapshot() map[poolKey]quarantinedSlot {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.quarantined) == 0 {
		return nil
	}
	out := make(map[poolKey]quarantinedSlot, len(g.quarantined))
	for k, v := range g.quarantined {
		out[k] = v
	}
	return out
}

// schemaBuild is one build attempt's output.
type schemaBuild struct {
	schema      *graphql.Schema
	annotations *ir.AnnotationIndex
	dispatchers *ir.DispatchRegistry
}

// tryBuildLocked builds the schema without the slots in exclude into
// a fresh dispatcher registry. g.dispatchers is left as it was.
// Caller holds g.mu.
func (g *Gateway) tryBuildLocked(exclude map[poolKey]bool) (schemaBuild, error) {
	prev := g.dispatchers
	g.dispatchers = ir.NewDispatchRegistry()
	schema, annotations, err := g.buildSchemaLocked(schemaFilter{exclude: exclude})
	b := schemaBuild{schema: schema, annotations: annotations, dispatchers: g.dispatchers}
	g.dispatchers = prev
	return b, err
}

// buildServedLocked returns the build to serve. nil with an error:
// nothing builds, keep the last good schema. Non-nil with an error:
// a slot changed since the last good build is quarantined (the error
// names it, for the registration that caused the rebuild). Caller
// holds g.mu.
func (g *Gateway) buildServedLocked() (*schemaBuild, error) {
	full, err := g.tryBuildLocked(nil)
	if err == nil {
		g.lastBuildErr = ""
		g.changedSlots = nil
		g.setQuarantineLocked(nil)
		return &full, nil
	}
	fullErr := err
	if msg := err.Error(); msg != g.lastBuildErr {
		g.lastBuildErr = msg
		g.tm.buildFailure()
		g.appKeyWarnf("schema build failed: %v", err)
	}
	cand := func(k poolKey) bool { return g.changedSlots[k] || g.isQuarantinedLocked(k) }
	var (
		cands []poolKey
		order []poolKey // resolution order; nil below levelSlotClaims
	)
	if g.cfg.cluster != nil && !g.clusterFeatureOn(levelSlotClaims) {
		for k := range g.slots {
			if cand(k) {
				cands = append(cands, k)
			}
		}
		sort.Slice(cands, func(i, j int) bool { return poolKeyLess(cands[i], cands[j]) })
	} else {
		order = g.slotOrderLocked()
		for _, k := range order {
			if cand(k) {
				cands = append(cands, k)
			}
		}
	}
	if len(cands) == 0 {
		g.appKeyWarnf("schema build failed with no changed slot, serving the last schema that built")
		return nil, fullErr
	}
	// known: quarantined slots the last build found failing with
	// the same slots before them; they still fail (ordered only).
	var known map[poolKey]error
	rest := cands
	if order != nil {
		known = g.knownQuarantinedLocked(order)
		if len(known) > 0 {
			rest = nil
			for _, k := range cands {
				if _, ok := known[k]; !ok {
					rest = append(rest, k)
				}
			}
		}
	}
	quar, best, err := g.greedyLocked(rest, known, fullErr)
	if err != nil {
		g.appKeyWarnf("schema build failed without the %d changed or quarantined slots too, serving the last schema that built: %v", len(cands), err)
		return nil, fullErr
	}
	if order != nil && !g.verdictHoldsLocked(order, quar, known) {
		// A candidate quarantined above comes before a slot it
		// clashes with, so the order keeps it and quarantines the
		// other: add back every slot from the first candidate on.
		first := 0
		for order[first] != cands[0] {
			first++
		}
		if quar, best, err = g.greedyLocked(order[first:], nil, fullErr); err != nil {
			g.appKeyWarnf("schema build failed without the %d slots from %s/%s on, serving the last schema that built: %v", len(order)-first, cands[0].namespace, cands[0].version, err)
			return nil, fullErr
		}
	}
	var errs []error
	for _, k := range cands {
		if e := quar[k]; e != nil && g.changedSlots[k] {
			errs = append(errs, fmt.Errorf("%s/%s: schema does not build with the other services, slot quarantined (not served): %w", k.namespace, k.version, e))
		}
	}
	g.changedSlots = nil
	g.setQuarantineLocked(quar)
	if order != nil {
		for i, k := range order {
			if q, ok := g.quarantined[k]; ok {
				q.prefix = make([]*slot, i)
				for j, o := range order[:i] {
					q.prefix[j] = g.slots[o]
				}
				g.quarantined[k] = q
			}
		}
	}
	return &best, errors.Join(errs...)
}

// greedyLocked keeps every slot not in rest or known, leaves known
// out, adds rest back in order and quarantines each one that does not
// build with the ones kept before it. fullErr is the error of the
// build with every slot. err: the build without rest fails. Caller
// holds g.mu.
func (g *Gateway) greedyLocked(rest []poolKey, known map[poolKey]error, fullErr error) (map[poolKey]error, schemaBuild, error) {
	quar := make(map[poolKey]error, len(known))
	for k, e := range known {
		quar[k] = e
	}
	// exclude(n): every slot of rest not kept, with rest[:n] added.
	exclude := func(n int) map[poolKey]bool {
		m := make(map[poolKey]bool, len(quar)+len(rest)-n)
		for k := range quar {
			m[k] = true
		}
		for _, k := range rest[n:] {
			m[k] = true
		}
		return m
	}
	best, err := g.tryBuildLocked(exclude(0))
	if err != nil {
		return nil, schemaBuild{}, err
	}
	// The kept set builds (best); add the longest prefix of rest that
	// builds with it, quarantine the next one, repeat. hiErr is the
	// error of building with rest[:hi]; the first round's hi is the
	// full build, unless known slots are left out.
	hiErr := fullErr
	if len(known) > 0 {
		hiErr = nil
	}
	for len(rest) > 0 {
		lo, hi := 0, len(rest)
		if hiErr == nil {
			b, err := g.tryBuildLocked(exclude(hi))
			if err == nil {
				best = b
				break
			}
			hiErr = err
		}
		for hi-lo > 1 {
			mid := (lo + hi) / 2
			b, err := g.tryBuildLocked(exclude(mid))
			if err == nil {
				lo, best = mid, b
			} else {
				hi, hiErr = mid, err
			}
		}
		quar[rest[lo]] = hiErr
		rest = rest[lo+1:]
		hiErr = nil
	}
	return quar, best, nil
}

// verdictHoldsLocked reports whether quar, found by greedyLocked over
// the candidates only (every other slot kept), is the verdict of a
// greedy pass over every slot in order. It is, unless a quarantined
// slot builds with the kept slots before it in order: then a kept
// slot after it is the one that clashes, and the full pass keeps the
// quarantined one instead. A quarantined slot with no kept
// non-candidate after it was tested against exactly those slots
// already, and so was a known one (knownQuarantinedLocked). One
// build per other quarantined slot; nothing to build in the usual
// cases (the newest slot is the bad one, or a slot registers after
// one quarantined). Assumes, as greedyLocked does, that a subset of a
// set that builds builds. Caller holds g.mu.
func (g *Gateway) verdictHoldsLocked(order []poolKey, quar, known map[poolKey]error) bool {
	last := -1 // position of the last slot kept without being a candidate
	for i, k := range order {
		if !g.changedSlots[k] && !g.isQuarantinedLocked(k) {
			last = i
		}
	}
	for i, k := range order {
		if i >= last {
			break
		}
		if _, q := quar[k]; !q {
			continue
		}
		if _, ok := known[k]; ok {
			continue
		}
		ex := make(map[poolKey]bool, len(quar)+len(order)-i)
		for o := range quar {
			if o != k {
				ex[o] = true
			}
		}
		for _, o := range order[i+1:] {
			ex[o] = true
		}
		_, err := g.tryBuildLocked(ex)
		if err == nil {
			return false
		}
		quar[k] = err
	}
	return true
}

// setQuarantineLocked replaces the quarantine, logging each slot
// that enters it (once, with its build error) and each that leaves
// it. Caller holds g.mu.
func (g *Gateway) setQuarantineLocked(q map[poolKey]error) {
	for k := range g.quarantined {
		if _, still := q[k]; !still {
			if _, ok := g.slots[k]; ok {
				g.appKeyWarnf("slot %s/%s builds again, back in the schema", k.namespace, k.version)
			}
			delete(g.quarantined, k)
		}
	}
	for k, err := range q {
		if _, ok := g.quarantined[k]; ok {
			continue
		}
		if g.quarantined == nil {
			g.quarantined = map[poolKey]quarantinedSlot{}
		}
		g.quarantined[k] = quarantinedSlot{err: err.Error(), since: time.Now()}
		g.appKeyWarnf("slot %s/%s quarantined, not in the schema: %v", k.namespace, k.version, err)
	}
}

// knownQuarantinedLocked returns the quarantined slots, with their
// errors, whose slots before them in order are the ones the last
// build saw: the same slots (no release, swap or move, compared by
// pointer), none changed since. Their verdicts are the same, so such
// a slot still fails and the rebuild leaves it out without a build.
// Caller holds g.mu.
func (g *Gateway) knownQuarantinedLocked(order []poolKey) map[poolKey]error {
	if len(g.quarantined) == 0 {
		return nil
	}
	var out map[poolKey]error
	for i, k := range order {
		if g.changedSlots[k] {
			break
		}
		q, ok := g.quarantined[k]
		if !ok || len(q.prefix) != i {
			continue
		}
		same := true
		for j, o := range order[:i] {
			if q.prefix[j] != g.slots[o] {
				same = false
				break
			}
		}
		if same {
			if out == nil {
				out = map[poolKey]error{}
			}
			out[k] = errors.New(q.err)
		}
	}
	return out
}

func poolKeyLess(a, b poolKey) bool {
	if a.namespace != b.namespace {
		return a.namespace < b.namespace
	}
	return a.version < b.version
}
