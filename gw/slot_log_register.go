package gateway

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Register, removal and serving at levelSlotLog (slot_log.go).

// slotLogBudget bounds a Register's slot log path: 90% of the time
// left before ctx's deadline (at most 30 s, at least the time left
// minus 500 ms), so the Register answers Unavailable before the
// client gives up.
func slotLogBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	budget := 30 * time.Second
	if d, ok := ctx.Deadline(); ok {
		left := time.Until(d)
		b := left * 9 / 10
		if left-b > 500*time.Millisecond {
			b = left - 500*time.Millisecond
		}
		if b < budget {
			budget = b
		}
	}
	return context.WithTimeout(ctx, budget)
}

// putBlobs stores the schema object of every binding and returns
// their names. Unavailable on a store error: the client retries.
func (l *slotLog) putBlobs(ctx context.Context, prep []preparedBinding) ([]string, error) {
	names := make([]string, len(prep))
	for i := range prep {
		raw, name := blobOfPrepared(&prep[i]).encode()
		if err := l.putBlob(ctx, raw, name); err != nil {
			return nil, status.Errorf(codes.Unavailable, "controlplane: store the schema of %s/%s (%d bytes): %v; retry", prep[i].namespace, prep[i].version, len(raw), err)
		}
		names[i] = name
	}
	return names, nil
}

// healBlobs puts again any object the GC removed between putBlobs and
// the entry (see blobGCGrace): appliers wait for a missing object.
func (l *slotLog) healBlobs(ctx context.Context, prep []preparedBinding, names []string) {
	for i, name := range names {
		if _, err := l.obj.GetInfo(ctx, name); errors.Is(err, jetstream.ErrObjectNotFound) {
			raw, _ := blobOfPrepared(&prep[i]).encode()
			_ = l.putBlob(ctx, raw, name)
		}
	}
}

// registerEntry appends a Register's set entry and waits for its
// verdict here. err (Unavailable) when the entry is not acked or not
// applied before ctx ends; verdict non-nil when the log refused it.
func (l *slotLog) registerEntry(ctx context.Context, regID string, prep []preparedBinding, names []string) (seq uint64, verdict, err error) {
	e := slotLogEntry{Op: "set", RegID: regID}
	for i := range prep {
		e.Bindings = append(e.Bindings, slotLogBinding{
			NS: prep[i].namespace, Ver: prep[i].version, Kind: prep[i].kind().String(),
			Hash: hex.EncodeToString(prep[i].hash[:]), Blob: names[i],
		})
	}
	seq, err = l.appendEntry(ctx, e)
	if err != nil {
		return 0, nil, status.Errorf(codes.Unavailable, "controlplane: append to the slot log: %v; retry", err)
	}
	verdict, err = l.waitVerdict(ctx, seq)
	if err != nil {
		return seq, nil, status.Errorf(codes.Unavailable, "controlplane: slot log entry %d not applied on this node: %v; retry", seq, err)
	}
	return seq, verdict, nil
}

// noteRegistryDelete runs after the reconciler applied a registry
// delete: once no live replica of the accepted schema is left, the
// slot gets a remove entry (removeLoop).
func (g *Gateway) noteRegistryDelete(key poolKey) {
	l := g.slotLogActive()
	if l == nil {
		return
	}
	g.mu.Lock()
	accepted := l.acceptedLocked(key) != nil
	g.mu.Unlock()
	if !accepted {
		return
	}
	l.rmu.Lock()
	l.drops[key] = true
	l.rmu.Unlock()
	l.kickLoop()
}

func (l *slotLog) kickLoop() {
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

// slotLogLoop brings the instances of changed slots in line with
// the log, then runs maintain, on every kick and every 10 s.
func (t *peerTracker) slotLogLoop(ctx context.Context) {
	defer close(t.slogLoopDone)
	tk := time.NewTicker(10 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		case <-t.slog.kick:
		}
		l := t.slog
		l.rmu.Lock()
		changed := l.changed
		l.changed = nil
		l.rmu.Unlock()
		keys := make([]poolKey, 0, len(changed))
		for k := range changed {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return poolKeyLess(keys[i], keys[j]) })
		for _, k := range keys {
			t.rec.reapplyLogSlot(ctx, k)
		}
		l.maintain(ctx, t.rec)
	}
}

// maintain appends the remove entries of accepted slots with no live
// replica, the set entries of registry values written before the
// level (adopt), and joins instances the log accepted since
// (reapply). Only at the level and after the registry replay.
func (l *slotLog) maintain(ctx context.Context, rec *reconciler) {
	g := l.g
	if !g.clusterFeatureOn(levelSlotLog) || g.registrySync.Load() != registrySyncDone {
		return
	}
	now := time.Now()
	type adoptKey struct {
		id   string
		key  poolKey
		quar bool
	}
	var (
		check   []poolKey
		adopt   []adoptKey
		reapply = map[poolKey]bool{}
	)
	g.mu.Lock()
	live := map[poolKey]bool{}
	for id, inst := range g.gate.instances {
		if inst.replicaID == "" {
			continue
		}
		cur := l.slots[inst.key]
		switch {
		case cur == nil:
			adopt = append(adopt, adoptKey{id: id, key: inst.key, quar: g.isQuarantinedLocked(inst.key)})
		case cur.hash == inst.hash:
			live[inst.key] = true
			if inst.unaccepted {
				reapply[inst.key] = true
			}
		}
	}
	l.rmu.Lock()
	for k := range l.slots {
		if live[k] {
			delete(l.absent, k)
			continue
		}
		first, ok := l.absent[k]
		if !ok {
			l.absent[k] = now
			first = now
		}
		if l.drops[k] || now.Sub(first) >= removeGrace {
			check = append(check, k)
		}
	}
	for k := range l.absent {
		if l.slots[k] == nil {
			delete(l.absent, k)
		}
	}
	l.drops = map[poolKey]bool{}
	for i := 0; i < len(adopt); i++ {
		if l.adopted[adopt[i].id] {
			adopt = append(adopt[:i], adopt[i+1:]...)
			i--
		}
	}
	l.rmu.Unlock()
	g.mu.Unlock()

	sort.Slice(check, func(i, j int) bool { return poolKeyLess(check[i], check[j]) })
	for _, k := range check {
		l.removeIfUnused(ctx, k)
	}
	// Kept slots first, then quarantined ones, each sorted: the
	// order in which a finalize brings the slots into the log.
	sort.Slice(adopt, func(i, j int) bool {
		if adopt[i].quar != adopt[j].quar {
			return !adopt[i].quar
		}
		if adopt[i].key != adopt[j].key {
			return poolKeyLess(adopt[i].key, adopt[j].key)
		}
		return adopt[i].id < adopt[j].id
	})
	for _, a := range adopt {
		l.adopt(ctx, a.id, a.key)
	}
	if rec != nil {
		for k := range reapply {
			rec.reapplyLogSlot(ctx, k)
		}
	}
}

// removeIfUnused appends remove for key when the registry holds no
// live replica of its accepted schema. after is read before the
// registry: a Register puts its registry key before it appends, so a
// key this look misses belongs to an entry after after, which makes
// the remove a no-op.
func (l *slotLog) removeIfUnused(ctx context.Context, key poolKey) {
	g := l.g
	g.mu.Lock()
	cur := l.slots[key]
	after := l.applied
	g.mu.Unlock()
	if cur == nil {
		return
	}
	nc := g.cfg.cluster.Conn
	kctx, cancel := kvCtx(ctx)
	defer cancel()
	keys, err := kvLeaderKeysMatching(kctx, nc, registryBucketName, "pool."+key.namespace+"."+key.version+".*")
	if err != nil {
		return
	}
	for _, k := range keys {
		raw, ok, err := kvLeaderGet(kctx, nc, registryBucketName, k)
		if err != nil {
			return
		}
		if !ok {
			continue
		}
		var v registryValue
		if json.Unmarshal(raw, &v) == nil && hex.EncodeToString(v.Hash) == hex.EncodeToString(cur.hash[:]) {
			return
		}
	}
	if _, err := l.appendEntry(kctx, slotLogEntry{Op: "remove", NS: key.namespace, Ver: key.version, Hash: hex.EncodeToString(cur.hash[:]), After: after}); err != nil && ctx.Err() == nil {
		g.cfg.cluster.Server.Warnf("gateway: slot log: remove %s/%s: %v", key.namespace, key.version, err)
	}
}

// adopt brings a registry value whose slot the log does not hold into
// the log: a value written before the level (it carries its schema),
// at the finalize or by a node that had not seen the raise yet. A
// value that names a schema object was written at the level, so the
// log removed or refused it; it is left alone. Once per registry key
// per node.
func (l *slotLog) adopt(ctx context.Context, id string, key poolKey) {
	l.rmu.Lock()
	l.adopted[id] = true
	l.rmu.Unlock()
	kctx, cancel := kvCtx(ctx)
	defer cancel()
	raw, ok, err := kvLeaderGet(kctx, l.g.cfg.cluster.Conn, registryBucketName, id)
	if err != nil || !ok {
		l.rmu.Lock()
		delete(l.adopted, id)
		l.rmu.Unlock()
		return
	}
	var v registryValue
	if json.Unmarshal(raw, &v) != nil || v.SchemaRef != "" {
		return
	}
	blob := blobOfValue(&v)
	braw, name := blob.encode()
	if err := l.putBlob(kctx, braw, name); err != nil {
		l.rmu.Lock()
		delete(l.adopted, id)
		l.rmu.Unlock()
		return
	}
	e := slotLogEntry{Op: "set", RegID: v.RegID, Bindings: []slotLogBinding{{
		NS: key.namespace, Ver: key.version, Kind: blob.Kind, Hash: hex.EncodeToString(v.Hash), Blob: name,
	}}}
	if _, err := l.appendEntry(kctx, e); err != nil {
		l.rmu.Lock()
		delete(l.adopted, id)
		l.rmu.Unlock()
	}
}

// applySlotLog is feature level levelSlotLog: brings the registered
// slots into the log (maintain adopts them). The stream and the
// object store exist already (startClusterTracking opens them at every
// level). Idempotent.
func applySlotLog(ctx context.Context, t *peerTracker) error {
	t.slog.kickLoop()
	return nil
}

// valueAcceptedLocked reports whether the log accepted v's schema at
// its slot. Caller holds g.mu.
func (l *slotLog) valueAcceptedLocked(key poolKey, v *registryValue) bool {
	cur := l.slots[key]
	if cur == nil || hex.EncodeToString(cur.hash[:]) != hex.EncodeToString(v.Hash) {
		return false
	}
	kind := slotKindProto
	switch {
	case v.IsGraphQL():
		kind = slotKindGraphQL
	case v.IsOpenAPI():
		kind = slotKindOpenAPI
	}
	return cur.kind == kind
}

// removedFromLog reports whether a binding of reg was accepted by the
// log and its slot has since been removed: the client should
// register again (Heartbeat answers not ok). A slot swapped to
// another schema does not count. Caller holds cp.mu and g.mu.
func (l *slotLog) removedFromLogLocked(reg *registration) bool {
	for _, b := range reg.bindings {
		if b.logSeq != 0 && l.slots[b.prep.key()] == nil {
			return true
		}
	}
	return false
}

// slotOrderLocked returns every slot in quarantine resolution order:
// slots with no registry entry (the gateway's own and library Add*
// slots) in local registration order; slots the log accepted, by the
// entry that set their schema; registry slots the log does not hold,
// by (namespace, version). Standalone: local order. Caller holds
// g.mu.
func (g *Gateway) slotOrderLocked() []poolKey {
	var (
		backed map[poolKey]bool
		log    *slotLog
	)
	if g.cfg.cluster != nil {
		backed = g.registryBackedLocked()
		if g.peers != nil {
			log = g.peers.slog
		}
	}
	ranks := make([]slotRank, 0, len(g.slots))
	for k, s := range g.slots {
		r := slotRank{key: k, n: s.seq}
		if backed[k] {
			r.group, r.n = 2, 0
			if log != nil {
				if ls := log.slots[k]; ls != nil {
					r.group, r.n = 1, ls.since
				}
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

