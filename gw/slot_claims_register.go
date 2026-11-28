package gateway

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Register at levelSlotClaims. The registration check
// (schema_check.go) sees the slots this node holds. Two Registers on
// two nodes can each pass it without the other's slot, and the pair
// then clashes in every full build (quarantine). At the level a
// Register instead:
//
//  1. reads N, the last sequence of the claims stream;
//  2. waits until this node holds every slot claimed up to N
//     (claimsAppliedLocked);
//  3. runs the check against those slots;
//  4. writes its claims with the stream's expected last sequence N
//     (then the sequence of its own previous write), so a claim any
//     other writer added after N fails the write. The Register then
//     starts again from 1, at most registerClaimAttempts times.
//
// A Register whose check fails answers InvalidArgument and writes
// nothing. One that cannot read or write the claims stream (its
// leader moved) or whose node does not catch up within
// registerClaimBudget answers Unavailable; the registration clients
// retry it.
//
// A binding whose claim already holds its kind and hash (a replica,
// a re-register) writes no claim: its schema is committed. After its
// registry key is written the Register reads the claim again
// (claimTxn.verify); a swap or a removal that landed in between makes
// the Register fail with Aborted (retryable), its keys deleted.
//
// Library Add* slots on a cluster node are not part of this: they are
// local, not in the registry, and not claimed. A Register checks
// against them like any other slot this node holds; an Add* that
// clashes with a registered slot it cannot see falls to quarantine.

const (
	// registerClaimBudget bounds steps 1-4, so a Register answers
	// within the clients' Register deadline (10 s) with time left
	// for the registry puts.
	registerClaimBudget = 5 * time.Second
	// registerClaimAttempts bounds the restarts after a lost write.
	registerClaimAttempts = 6
	// claimPendingGrace: a claim whose slot is not here yet is
	// waited for while it is younger than this (its Register writes
	// the registry key right after the claim). An older one is a
	// claim left by a Register that failed, or by a slot that left;
	// syncClaims deletes it.
	claimPendingGrace = 5 * time.Second
)

// claimsLastSeq returns the claims stream's last sequence, as its
// leader reports it. A variable so tests can make it fail.
var claimsLastSeq = func(ctx context.Context, kv jetstream.KeyValue) (uint64, error) {
	st, err := kv.Status(ctx)
	if err != nil {
		return 0, err
	}
	bs, ok := st.(*jetstream.KeyValueBucketStatus)
	if !ok {
		return 0, errors.New("unexpected bucket status type")
	}
	return bs.StreamInfo().State.LastSeq, nil
}

// claimsBeforeWrite, when set (tests), runs between the check and
// the claim writes of admitClaimed.
var claimsBeforeWrite func()

type claimRef struct {
	key poolKey
	rev uint64
}

// claimTxn is what a Register did to the claims: the claims it wrote
// (rolled back if the Register fails later) and the unchanged claims
// it relied on (verify). Methods are nil-safe.
type claimTxn struct {
	kv      jetstream.KeyValue
	written []claimRef
	kept    []claimRef
	g       *Gateway
}

// rollback deletes the claims tx wrote, each by compare and set on
// its revision: a claim another writer changed since stays.
func (tx *claimTxn) rollback(ctx context.Context) {
	if tx == nil {
		return
	}
	for _, c := range tx.written {
		kctx, cancel := kvCtx(context.WithoutCancel(ctx))
		_ = tx.kv.Delete(kctx, slotClaimKey(c.key), jetstream.LastRevision(c.rev))
		cancel()
	}
	tx.written = nil
}

// verify reads each kept claim again from the stream leader. Changed
// or gone: Aborted, so the client registers again against the new
// claim.
func (tx *claimTxn) verify(ctx context.Context) error {
	if tx == nil {
		return nil
	}
	for _, c := range tx.kept {
		kctx, cancel := kvCtx(ctx)
		_, rev, ok, err := kvLeaderEntry(kctx, tx.g.cfg.cluster.Conn, slotClaimsBucketName, slotClaimKey(c.key))
		cancel()
		if err != nil {
			return status.Errorf(codes.Unavailable, "controlplane: slot claims: read %s/%s: %v; retry", c.key.namespace, c.key.version, err)
		}
		if !ok || rev != c.rev {
			return status.Errorf(codes.Aborted, "controlplane: %s/%s changed while registering (swapped or removed); retry", c.key.namespace, c.key.version)
		}
	}
	return nil
}

// admitClaimed is admitLocked for a cluster at levelSlotClaims (see
// the top of this file). Returns the claim transaction and the
// waiting flags of admitLocked.
func (cp *controlPlane) admitClaimed(ctx context.Context, kv jetstream.KeyValue, prep []preparedBinding) (*claimTxn, []bool, error) {
	g := cp.gw
	bctx, cancel := context.WithTimeout(ctx, registerClaimBudget)
	defer cancel()
	unavailable := func(format string, a ...any) error {
		return status.Errorf(codes.Unavailable, "controlplane: slot claims: %s; retry", fmt.Sprintf(format, a...))
	}
	type write struct {
		key   poolKey
		value []byte
	}
	for attempt := 0; ; attempt++ {
		if attempt >= registerClaimAttempts {
			return nil, nil, unavailable("%d attempts lost to concurrent registrations", attempt)
		}
		if attempt > 0 {
			d := time.Duration(10+rand.IntN(40*attempt)) * time.Millisecond
			select {
			case <-bctx.Done():
				return nil, nil, unavailable("%v", bctx.Err())
			case <-time.After(d):
			}
		}
		n, err := claimsLastSeq(bctx, kv)
		if err != nil {
			return nil, nil, unavailable("read the claims stream: %v", err)
		}
		if err := g.waitClaimsApplied(bctx, n); err != nil {
			return nil, nil, unavailable("%v", err)
		}
		var (
			writes []write
			kept   []claimRef
		)
		cp.mu.Lock()
		g.mu.Lock()
		waiting, err := g.admitLocked(prep)
		for i := range prep {
			key := prep[i].key()
			want := newSlotClaim(prep[i].kind(), prep[i].hash)
			cur, ok := g.slotClaims[key]
			switch {
			case ok && cur.v.same(want):
				kept = append(kept, claimRef{key: key, rev: cur.rev})
			case ok && key.version != "unstable" && g.slots[key] != nil:
				// vN is locked: the registration is refused when
				// it joins; the claim stays.
			default:
				writes = append(writes, write{key: key, value: want.bytes()})
			}
		}
		g.mu.Unlock()
		cp.mu.Unlock()
		if err != nil {
			return nil, nil, err
		}
		if claimsBeforeWrite != nil {
			claimsBeforeWrite()
		}
		tx := &claimTxn{kv: kv, kept: kept, g: g}
		seq, lost := n, false
		for _, w := range writes {
			ack, err := g.cfg.cluster.JS.Publish(bctx, "$KV."+slotClaimsBucketName+"."+slotClaimKey(w.key), w.value, jetstream.WithExpectLastSequence(seq))
			if err != nil {
				tx.rollback(ctx)
				if wrongLastSeq(err) {
					lost = true
					break
				}
				return nil, nil, unavailable("write the claim of %s/%s: %v", w.key.namespace, w.key.version, err)
			}
			seq = ack.Sequence
			tx.written = append(tx.written, claimRef{key: w.key, rev: ack.Sequence})
		}
		if !lost {
			return tx, waiting, nil
		}
	}
}

func wrongLastSeq(err error) bool {
	var apiErr *jetstream.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence ||
		apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant
}

// waitClaimsApplied waits until claimsAppliedLocked(n) holds or ctx
// ends.
func (g *Gateway) waitClaimsApplied(ctx context.Context, n uint64) error {
	for {
		g.mu.Lock()
		reason := g.claimsAppliedLocked(n, time.Now())
		g.mu.Unlock()
		if reason == "" {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("this node has not caught up with the claims up to %d: %s", n, reason)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// claimsAppliedLocked reports why this node does not yet hold the
// slots claimed up to stream sequence n, or "" when it does. Caught
// up: the claims watch delivered n, and every claim has its slot here
// with the claimed kind and hash, or a waiting registry instance of
// that hash (start gate: checked when it joins, see
// docs/operations.md), or is older than claimPendingGrace with
// neither (left by a failed Register or a slot that left). Caller
// holds g.mu.
func (g *Gateway) claimsAppliedLocked(n uint64, now time.Time) string {
	if g.claimsSeq < n {
		return fmt.Sprintf("claims watch at %d", g.claimsSeq)
	}
	for k, c := range g.slotClaims {
		if s := g.slots[k]; s != nil {
			if s.kind.String() == c.v.Kind && hex.EncodeToString(s.hash[:]) == c.v.Hash {
				continue
			}
			return fmt.Sprintf("slot %s/%s is not the claimed schema yet", k.namespace, k.version)
		}
		if g.waitingInstanceLocked(k, c.v.Hash) {
			continue
		}
		if now.Sub(time.UnixMilli(c.v.At)) >= claimPendingGrace {
			continue
		}
		return fmt.Sprintf("slot %s/%s is claimed and not here yet", k.namespace, k.version)
	}
	return ""
}

// waitingInstanceLocked reports whether a registry instance of key
// with hash (hex) waits in the start gate. Caller holds g.mu.
func (g *Gateway) waitingInstanceLocked(key poolKey, hash string) bool {
	for _, inst := range g.gate.instances {
		if inst.key == key && inst.waiting && inst.replicaID != "" && hex.EncodeToString(inst.hash[:]) == hash {
			return true
		}
	}
	return false
}
