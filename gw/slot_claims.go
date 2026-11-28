package gateway

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// Slot claims. Quarantine (schema_quarantine.go) adds slots back in
// an order and quarantines each one that does not build with the ones
// before it. In a cluster every node must use the same order, or the
// nodes quarantine different slots. The order of the registry keys
// does not work: heartbeats, the start gate and verification re-put
// them, and a node that joins late replays them in last-write order.
//
// From feature level levelSlotClaims the order comes from the
// gwag-slot-claims bucket: one key per slot, slot.<ns>.<ver>, whose
// value is the slot's kind and schema hash. It is written only when
// the schema changes: created (kv.Create) by the Register that brings
// a new slot, updated (compare and set) by the Register that swaps an
// unstable slot. Heartbeats, the start gate and verification do not
// touch it. Its revision is the place of the slot's last schema
// change in the Raft-ordered log, which every node reads the same.
//
// Resolution order on a cluster node at the level (slotOrderLocked):
//
//  1. Slots with no registry entry (the gateway's own and in-process
//     ones), in local registration order.
//  2. Claimed slots, by claim revision.
//  3. Registry slots with no claim yet, by (namespace, version).
//
// Group 3 holds a slot only for a moment: a claim that a registry put
// overtook on its way here, or one lost to the race below. Every node
// creates the claim of a slot it holds that has none (syncClaims,
// every claimOrphanGrace), so the slot moves to group 2.
//
// When the last replica of a slot leaves the registry, the claim is
// deleted with a compare and set on the revision read before the
// registry was checked (dropClaimIfUnused). A Register that changed
// the claim meanwhile makes the delete fail. A Register that found
// the claim unchanged and wrote its registry key after the check
// loses its claim; syncClaims creates it again, so the slot counts as
// registered at that moment, which it was.
//
// Standalone gateways order by local registration order. Below the
// level a cluster keeps the earlier order: the candidates sorted by
// (namespace, version), each node on its own.

const (
	slotClaimsBucketName = "gwag-slot-claims"

	// claimOrphanGrace: a claim with no slot on this node is checked
	// against the registry only after this long, so a Register that
	// wrote its claim and not yet its registry key keeps it.
	claimOrphanGrace = 10 * time.Second
)

// slotClaimValue is the value of a claim key.
type slotClaimValue struct {
	Kind string `json:"kind"`
	Hash string `json:"hash"`
}

func newSlotClaimValue(kind slotKind, hash [32]byte) []byte {
	b, _ := json.Marshal(slotClaimValue{Kind: kind.String(), Hash: hex.EncodeToString(hash[:])})
	return b
}

func sameSlotClaim(a, b []byte) bool {
	var va, vb slotClaimValue
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return bytes.Equal(a, b)
	}
	return va == vb
}

// slotClaimKey is "slot.<ns>.<ver>"; both parts are dot-free, as in
// replicaKey.
func slotClaimKey(k poolKey) string { return "slot." + k.namespace + "." + k.version }

func parseSlotClaimKey(s string) (poolKey, bool) {
	parts := strings.Split(s, ".")
	if len(parts) != 3 || parts[0] != "slot" {
		return poolKey{}, false
	}
	return poolKey{namespace: parts[1], version: parts[2]}, true
}

func openSlotClaimsBucket(ctx context.Context, js jetstream.JetStream, r int) (jetstream.KeyValue, error) {
	return openKV(ctx, js, jetstream.KeyValueConfig{Bucket: slotClaimsBucketName}, r)
}

// claimState is the tracker's claim bookkeeping.
type claimState struct {
	kick chan struct{}

	mu sync.Mutex
	// drops are slots whose last registry replica left on this node.
	drops map[poolKey]bool
	// orphans are claims with no slot here, by first sighting.
	orphans map[poolKey]time.Time
}

func (t *peerTracker) kickClaims() {
	select {
	case t.claimState.kick <- struct{}{}:
	default:
	}
}

// noteSlotLeft schedules the claim check for key once its slot left
// this node.
func (t *peerTracker) noteSlotLeft(key poolKey) {
	t.claimState.mu.Lock()
	if t.claimState.drops == nil {
		t.claimState.drops = map[poolKey]bool{}
	}
	t.claimState.drops[key] = true
	t.claimState.mu.Unlock()
	t.kickClaims()
}

// slotClaimsKV is the claims bucket, nil standalone or before
// tracking started.
func (g *Gateway) slotClaimsKV() jetstream.KeyValue {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.peers == nil {
		return nil
	}
	return g.peers.claims
}

// loadSlotClaims reads the claims bucket's current state into
// g.slotClaims and returns the watcher, positioned after the initial
// values, for claimsWatchLoop. Runs before the reconciler starts, so
// the first build of a node that joins late already has the order.
func (t *peerTracker) loadSlotClaims(ctx context.Context) (jetstream.KeyWatcher, error) {
	w, err := t.claims.WatchAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s watch: %w", slotClaimsBucketName, err)
	}
	for {
		select {
		case <-ctx.Done():
			_ = w.Stop()
			return nil, ctx.Err()
		case ev, ok := <-w.Updates():
			if !ok {
				return nil, fmt.Errorf("%s watch closed", slotClaimsBucketName)
			}
			if ev == nil {
				return w, nil
			}
			key, ok := parseSlotClaimKey(ev.Key())
			if !ok {
				continue
			}
			t.gw.mu.Lock()
			t.gw.setSlotClaimLocked(key, ev.Revision(), ev.Operation() == jetstream.KeyValuePut)
			t.gw.mu.Unlock()
		}
	}
}

// setSlotClaimLocked records key's claim revision (present) or its
// removal. Reports whether the record changed. Caller holds g.mu.
func (g *Gateway) setSlotClaimLocked(key poolKey, rev uint64, present bool) bool {
	prev, had := g.slotClaims[key]
	if present {
		if had && prev == rev {
			return false
		}
		if g.slotClaims == nil {
			g.slotClaims = map[poolKey]uint64{}
		}
		g.slotClaims[key] = rev
		return true
	}
	if !had {
		return false
	}
	delete(g.slotClaims, key)
	return true
}

// claimsWatchLoop follows the claims bucket after loadSlotClaims. A
// claim that moves a slot this node holds changes the resolution
// order; that only matters while a build fails or a slot is
// quarantined, so only then is the schema rebuilt (once per batch of
// events). A claim deleted under a slot this node holds is created
// again (syncClaims).
func (t *peerTracker) claimsWatchLoop(ctx context.Context, w jetstream.KeyWatcher) {
	defer close(t.claimsDone)
	defer func() { _ = w.Stop() }()
	g := t.gw
	for {
		var ev jetstream.KeyValueEntry
		var ok bool
		select {
		case <-ctx.Done():
			return
		case ev, ok = <-w.Updates():
			if !ok {
				return
			}
		}
		moved, lost := false, false
	batch:
		for {
			if ev != nil {
				if key, kok := parseSlotClaimKey(ev.Key()); kok {
					present := ev.Operation() == jetstream.KeyValuePut
					g.mu.Lock()
					if g.setSlotClaimLocked(key, ev.Revision(), present) && g.slots[key] != nil {
						moved = true
						lost = lost || !present
						g.markSlotChangedLocked(key)
					}
					g.mu.Unlock()
				}
			}
			select {
			case ev, ok = <-w.Updates():
				if !ok {
					return
				}
			default:
				break batch
			}
		}
		if lost {
			t.kickClaims()
		}
		if !moved || !g.clusterFeatureOn(levelSlotClaims) {
			continue
		}
		g.mu.Lock()
		if len(g.quarantined) > 0 || g.lastBuildErr != "" {
			_ = g.assembleLocked() // quarantine changes are logged by setQuarantineLocked
		}
		g.mu.Unlock()
	}
}

// claimLoop runs syncClaims on every kick and every claimOrphanGrace.
func (t *peerTracker) claimLoop(ctx context.Context) {
	defer close(t.claimLoopDone)
	tk := time.NewTicker(claimOrphanGrace)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		case <-t.claimState.kick:
		}
		t.syncClaims(ctx)
	}
}

// syncClaims brings the claims in line with this node's slots: it
// creates the claim of each registry slot here that has none (in the
// order kept slots, then quarantined ones, each by namespace and
// version, so the concurrent passes of several nodes write about the
// same order), and deletes the claims of slots that left the registry.
// Only at levelSlotClaims and after the registry replay: before it,
// every slot looks absent.
func (t *peerTracker) syncClaims(ctx context.Context) {
	g := t.gw
	if !g.clusterFeatureOn(levelSlotClaims) || g.registrySync.Load() != registrySyncDone {
		return
	}
	type want struct {
		key   poolKey
		value []byte
		quar  bool
	}
	var creates []want
	now := time.Now()
	g.mu.Lock()
	backed := g.registryBackedLocked()
	for k := range backed {
		s := g.slots[k]
		if s == nil {
			continue
		}
		if _, ok := g.slotClaims[k]; !ok {
			creates = append(creates, want{key: k, value: newSlotClaimValue(s.kind, s.hash), quar: g.isQuarantinedLocked(k)})
		}
	}
	var orphans []poolKey
	t.claimState.mu.Lock()
	next := map[poolKey]time.Time{}
	for k := range g.slotClaims {
		if g.slots[k] != nil {
			continue
		}
		first, ok := t.claimState.orphans[k]
		if !ok {
			first = now
		}
		if now.Sub(first) >= claimOrphanGrace {
			orphans = append(orphans, k)
		} else {
			next[k] = first
		}
	}
	t.claimState.orphans = next
	for k := range t.claimState.drops {
		if g.slots[k] == nil {
			orphans = append(orphans, k)
		}
	}
	t.claimState.drops = nil
	t.claimState.mu.Unlock()
	g.mu.Unlock()

	sort.Slice(creates, func(i, j int) bool {
		if creates[i].quar != creates[j].quar {
			return !creates[i].quar
		}
		return poolKeyLess(creates[i].key, creates[j].key)
	})
	for _, c := range creates {
		kctx, cancel := kvCtx(ctx)
		_, err := t.claims.Create(kctx, slotClaimKey(c.key), c.value)
		cancel()
		if err != nil && !errors.Is(err, jetstream.ErrKeyExists) && ctx.Err() == nil {
			g.cfg.cluster.Server.Warnf("gateway: slot claim %s/%s: %v", c.key.namespace, c.key.version, err)
			return // the next pass retries
		}
	}
	sort.Slice(orphans, func(i, j int) bool { return poolKeyLess(orphans[i], orphans[j]) })
	for i, k := range orphans {
		if i > 0 && orphans[i-1] == k {
			continue
		}
		t.dropClaimIfUnused(ctx, k)
	}
}

// registryBackedLocked is the set of slots with an instance from the
// registry KV on this node. Caller holds g.mu.
func (g *Gateway) registryBackedLocked() map[poolKey]bool {
	out := map[poolKey]bool{}
	for _, inst := range g.gate.instances {
		if inst.replicaID != "" {
			out[inst.key] = true
		}
	}
	return out
}

// dropClaimIfUnused deletes key's claim when the registry holds no
// entry of the slot. The delete is a compare and set on the revision
// read before the registry: a claim a Register created or updated
// meanwhile stays. Reads go to the stream leaders (kv_leader.go); a
// failed read keeps the claim.
func (t *peerTracker) dropClaimIfUnused(ctx context.Context, key poolKey) {
	nc := t.gw.cfg.cluster.Conn
	kctx, cancel := kvCtx(ctx)
	defer cancel()
	_, rev, ok, err := kvLeaderEntry(kctx, nc, slotClaimsBucketName, slotClaimKey(key))
	if err != nil || !ok {
		return
	}
	keys, err := kvLeaderKeysMatching(kctx, nc, registryBucketName, "pool."+key.namespace+"."+key.version+".*")
	if err != nil {
		return
	}
	for _, k := range keys {
		_, live, err := kvLeaderGet(kctx, nc, registryBucketName, k)
		if err != nil || live {
			return
		}
	}
	if err := t.claims.Delete(kctx, slotClaimKey(key), jetstream.LastRevision(rev)); err == nil {
		t.gw.cfg.cluster.Server.Noticef("gateway: slot %s/%s left the registry, claim removed", key.namespace, key.version)
	}
}

// ensureSlotClaim writes the claim of a slot a Register brings: create
// it when there is none; when there is one with another value, update
// it (compare and set) if swap, else leave it. Same value: nothing.
// swap is true for an unstable slot and for a slot this node does not
// hold (a claim left by a slot that is gone; syncClaims would delete
// it). A vN slot that is held keeps its claim: the vN lock refuses
// the other schema.
func (g *Gateway) ensureSlotClaim(ctx context.Context, kv jetstream.KeyValue, key poolKey, value []byte, swap bool) error {
	nc := g.cfg.cluster.Conn
	k := slotClaimKey(key)
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		kctx, cancel := kvCtx(ctx)
		var (
			cur []byte
			rev uint64
			ok  bool
		)
		cur, rev, ok, err = kvLeaderEntry(kctx, nc, slotClaimsBucketName, k)
		if err == nil {
			switch {
			case !ok:
				_, err = kv.Create(kctx, k, value)
			case sameSlotClaim(cur, value) || !swap:
				cancel()
				return nil
			default:
				_, err = kv.Update(kctx, k, value, rev)
			}
		}
		cancel()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return err
}

// applySlotClaims is feature level levelSlotClaims: claims every slot
// that has none (syncClaims) and rebuilds with the claim order when a
// slot is quarantined or the build fails. The bucket exists already
// (startClusterTracking opens it at every level). Idempotent.
func applySlotClaims(ctx context.Context, t *peerTracker) error {
	t.syncClaims(ctx)
	g := t.gw
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.quarantined) == 0 && g.lastBuildErr == "" {
		return nil
	}
	for k := range g.slots {
		g.markSlotChangedLocked(k)
	}
	_ = g.assembleLocked()
	return nil
}

// slotRank places a slot in the resolution order (see the top of
// this file).
type slotRank struct {
	group int
	n     uint64
	key   poolKey
}

func slotRankLess(a, b slotRank) bool {
	if a.group != b.group {
		return a.group < b.group
	}
	if a.n != b.n {
		return a.n < b.n
	}
	return poolKeyLess(a.key, b.key)
}

// slotOrderLocked returns every slot in resolution order. Caller
// holds g.mu.
func (g *Gateway) slotOrderLocked() []poolKey {
	var backed map[poolKey]bool
	if g.cfg.cluster != nil {
		backed = g.registryBackedLocked()
	}
	ranks := make([]slotRank, 0, len(g.slots))
	for k, s := range g.slots {
		r := slotRank{key: k, n: s.seq}
		if backed[k] {
			r.group, r.n = 2, 0
			if rev, ok := g.slotClaims[k]; ok {
				r.group, r.n = 1, rev
			}
		}
		ranks = append(ranks, r)
	}
	sort.Slice(ranks, func(i, j int) bool { return slotRankLess(ranks[i], ranks[j]) })
	out := make([]poolKey, len(ranks))
	for i, r := range ranks {
		out[i] = r.key
	}
	return out
}

// noteRegistryDelete runs after the reconciler applied a registry
// delete: once the slot is gone from this node its claim is checked
// (dropClaimIfUnused). Every node does it; the compare and set makes
// the deletes idempotent.
func (g *Gateway) noteRegistryDelete(key poolKey) {
	if !g.clusterFeatureOn(levelSlotClaims) {
		return
	}
	g.mu.Lock()
	t := g.peers
	gone := g.slots[key] == nil
	_, claimed := g.slotClaims[key]
	g.mu.Unlock()
	if t != nil && gone && claimed {
		t.noteSlotLeft(key)
	}
}

// writeSlotClaims writes the claims of a Register's bindings in the
// background (ensureSlotClaim), within two call timeouts. Nothing
// below levelSlotClaims.
func (g *Gateway) writeSlotClaims(prep []preparedBinding, swap []bool) {
	kv := g.slotClaimsKV()
	if kv == nil || !g.clusterFeatureOn(levelSlotClaims) {
		return
	}
	type claim struct {
		key   poolKey
		value []byte
		swap  bool
	}
	claims := make([]claim, len(prep))
	for i := range prep {
		claims[i] = claim{key: prep[i].key(), value: newSlotClaimValue(prep[i].kind(), prep[i].hash), swap: swap[i]}
	}
	go func() {
		ctx, cancel := context.WithTimeout(g.life, 2*kvCallTimeout)
		defer cancel()
		for _, c := range claims {
			if err := g.ensureSlotClaim(ctx, kv, c.key, c.value, c.swap); err != nil {
				g.cfg.cluster.Server.Warnf("controlplane: slot claim %s/%s: %v", c.key.namespace, c.key.version, err)
			}
		}
	}()
}
