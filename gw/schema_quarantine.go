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
// candidate's). Otherwise the candidates are added back in sorted
// (namespace, version) order and each one that does not build with
// the ones kept before it is quarantined: it stays registered (in
// g.slots, in the admin listing, in the registry KV) but is not in the
// schema, the dispatchers or the gRPC ingress. The greedy pass uses a
// binary search for the longest prefix that builds, so k quarantined
// slots cost O(k log n) builds, not n.
//
// Quarantined slots are candidates again on every rebuild, so one
// comes back as soon as the slot it clashed with leaves or it is
// swapped for a schema that builds. Releasing the slot clears its
// entry. Quarantine is derived state on each node; nothing is written
// to the cluster.

// quarantinedSlot is a slot left out of the schema.
type quarantinedSlot struct {
	err   string
	since time.Time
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
	var cands []poolKey
	for k := range g.slots {
		if g.changedSlots[k] || g.isQuarantinedLocked(k) {
			cands = append(cands, k)
		}
	}
	if len(cands) == 0 {
		g.appKeyWarnf("schema build failed with no changed slot, serving the last schema that built")
		return nil, fullErr
	}
	sort.Slice(cands, func(i, j int) bool { return poolKeyLess(cands[i], cands[j]) })

	quar := map[poolKey]error{}
	rest := cands
	// exclude(n): every candidate not kept, with rest[:n] added.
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
		g.appKeyWarnf("schema build failed without the %d changed or quarantined slots too, serving the last schema that built: %v", len(cands), err)
		return nil, fullErr
	}
	// The kept set builds (best); add the longest prefix of rest that
	// builds with it, quarantine the next one, repeat. hiErr is the
	// error of building with rest[:hi]; the first round's hi is the
	// full build.
	hiErr := fullErr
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
	var errs []error
	for _, k := range cands {
		if e := quar[k]; e != nil && g.changedSlots[k] {
			errs = append(errs, fmt.Errorf("%s/%s: schema does not build with the other services, slot quarantined (not served): %w", k.namespace, k.version, e))
		}
	}
	g.changedSlots = nil
	g.setQuarantineLocked(quar)
	return &best, errors.Join(errs...)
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

func poolKeyLess(a, b poolKey) bool {
	if a.namespace != b.namespace {
		return a.namespace < b.namespace
	}
	return a.version < b.version
}
