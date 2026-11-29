package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	cpv1 "github.com/iodesystems/gwag/v2/gw/proto/controlplane/v1"
)

// quarShopPlainSpec is quarShopSpec without the x-gwag-scalar: it
// builds with gq.
const quarShopPlainSpec = `{"openapi":"3.0.0","info":{"title":"s","version":"1"},
"paths":{"/p":{"get":{"operationId":"price","responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"type":"object","properties":{
"c":{"type":"integer","format":"int64"}}}}}}}}}}}`

// registerID registers on gw, retrying while cluster tracking starts,
// and returns the registration id.
func registerID(t *testing.T, gw *Gateway, req *cpv1.RegisterRequest) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var lastErr error
	for ctx.Err() == nil {
		resp, err := gw.ControlPlane().Register(ctx, req)
		if err == nil && resp.GetRegistrationId() != "" {
			return resp.GetRegistrationId()
		}
		lastErr = err
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("Register never succeeded: %v", lastErr)
	return ""
}

func heartbeat(t *testing.T, gw *Gateway, id string) {
	t.Helper()
	resp, err := gw.ControlPlane().Heartbeat(context.Background(), &cpv1.HeartbeatRequest{RegistrationId: id})
	if err != nil || !resp.GetOk() {
		t.Fatalf("heartbeat %s: %v %v", id, resp, err)
	}
}

func deregister(t *testing.T, gw *Gateway, id string) {
	t.Helper()
	if _, err := gw.ControlPlane().Deregister(context.Background(), &cpv1.DeregisterRequest{RegistrationId: id}); err != nil {
		t.Fatalf("deregister %s: %v", id, err)
	}
}

// waitQuarantined waits until gw quarantines exactly want.
func waitQuarantined(t *testing.T, gw *Gateway, want ...string) {
	t.Helper()
	sort.Strings(want)
	deadline := time.Now().Add(15 * time.Second)
	for {
		got := quarantined(gw)
		sort.Strings(got)
		if strings.Join(got, ",") == strings.Join(want, ",") {
			return
		}
		if time.Now().After(deadline) {
			gw.mu.Lock()
			order := gw.slotOrderLocked()
			gw.mu.Unlock()
			state := ""
			if gw.peers != nil {
				state = logState(gw)
			}
			t.Fatalf("quarantined = %v, want %v (order %v, slot log:\n%s)", got, want, order, state)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// logSince is the slot log entry that set ns/ver's schema on gw; 0
// when the log does not hold it.
func logSince(gw *Gateway, ns, ver string) uint64 {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	if gw.peers == nil {
		return 0
	}
	if s := gw.peers.slog.slots[poolKey{namespace: ns, version: ver}]; s != nil {
		return s.since
	}
	return 0
}

func waitLogSince(t *testing.T, gw *Gateway, ns, ver string) uint64 {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if r := logSince(gw, ns, ver); r != 0 {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot log does not hold %s/%s", ns, ver)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// registryRev is the revision of the one registry key of ns/ver.
func registryRev(t *testing.T, gw *Gateway, ns string) uint64 {
	t.Helper()
	ctx := context.Background()
	kv := gw.registryKV()
	keys, err := kv.Keys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if strings.HasPrefix(k, "pool."+ns+".") {
			e, err := kv.Get(ctx, k)
			if err != nil {
				t.Fatal(err)
			}
			return e.Revision()
		}
	}
	t.Fatalf("no registry key for %s", ns)
	return 0
}

// forceFullResolve rebuilds as a node that saw every slot arrive at
// once does: every slot a candidate.
func forceFullResolve(gw *Gateway) {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	for k := range gw.slots {
		gw.markSlotChangedLocked(k)
	}
	_ = gw.assembleLocked()
}

// A clash the registration check cannot see (quarantine fallback):
// shop registers first, gq second, so both nodes quarantine gq. A
// heartbeat re-puts shop's registry key, so a node that joins late
// replays gq first; it orders by the slot log and quarantines gq too.
func TestSlotLog_LateJoinerSameVerdict(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)

	shopID := registerID(t, a.gw, &cpv1.RegisterRequest{
		Addr:     quarOpenAPIUpstream(t),
		Services: []*cpv1.ServiceBinding{{Namespace: "shop", Version: "v1", OpenapiSpec: []byte(quarShopSpec)}},
	})
	for _, n := range []*clusterNode{a, b} {
		waitForSlotIR(t, n.gw, "shop", "v1")
	}
	registerID(t, a.gw, &cpv1.RegisterRequest{
		Addr:     "127.0.0.1:1",
		Services: []*cpv1.ServiceBinding{{Namespace: "gq", Version: "v1", GraphqlEndpoint: quarGraphQLUpstream(t)}},
	})
	for _, n := range []*clusterNode{a, b} {
		waitForSlotIR(t, n.gw, "gq", "v1")
		waitQuarantined(t, n.gw, "gq/v1")
	}
	if s, g := waitLogSince(t, a.gw, "shop", "v1"), waitLogSince(t, a.gw, "gq", "v1"); s >= g {
		t.Fatalf("log since shop %d, gq %d: want shop first", s, g)
	}

	heartbeat(t, a.gw, shopID)
	if s, g := registryRev(t, a.gw, "shop"), registryRev(t, a.gw, "gq"); s <= g {
		t.Fatalf("registry revs shop %d, gq %d: the heartbeat did not reorder", s, g)
	}

	b.gw.Close()
	c := newSharedClusterNode(t, testCluster.b)
	waitForSlotIR(t, c.gw, "shop", "v1")
	waitForSlotIR(t, c.gw, "gq", "v1")
	waitQuarantined(t, c.gw, "gq/v1")
	// A rebuild from scratch agrees.
	forceFullResolve(c.gw)
	waitQuarantined(t, c.gw, "gq/v1")
}

// Quarantine fallback: an unstable swap that clashes in a way the
// check cannot see is the one quarantined: its log entry comes after
// the slot it clashes with, on every node, a late joiner included.
func TestSlotLog_SwapClashQuarantinesNewcomer(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)

	up := quarOpenAPIUpstream(t)
	oldID := registerID(t, a.gw, &cpv1.RegisterRequest{
		Addr:     up,
		Services: []*cpv1.ServiceBinding{{Namespace: "shop", Version: "unstable", OpenapiSpec: []byte(quarShopPlainSpec)}},
	})
	for _, n := range []*clusterNode{a, b} {
		waitForSlotIR(t, n.gw, "shop", "unstable")
	}
	first := waitLogSince(t, a.gw, "shop", "unstable")
	gqID := registerID(t, a.gw, &cpv1.RegisterRequest{
		Addr:     "127.0.0.1:1",
		Services: []*cpv1.ServiceBinding{{Namespace: "gq", Version: "v1", GraphqlEndpoint: quarGraphQLUpstream(t)}},
	})
	for _, n := range []*clusterNode{a, b} {
		waitForSlotIR(t, n.gw, "gq", "v1")
		waitQuarantined(t, n.gw)
	}
	gqRev := waitLogSince(t, a.gw, "gq", "v1")

	// The swap.
	registerID(t, a.gw, &cpv1.RegisterRequest{
		Addr:     up,
		Services: []*cpv1.ServiceBinding{{Namespace: "shop", Version: "unstable", OpenapiSpec: []byte(quarShopSpec)}},
	})
	deregister(t, a.gw, oldID)
	for _, n := range []*clusterNode{a, b} {
		waitQuarantined(t, n.gw, "shop/unstable")
	}
	if r := logSince(a.gw, "shop", "unstable"); r <= gqRev || r == first {
		t.Fatalf("shop log since %d after the swap (was %d, gq %d): want it moved after gq", r, first, gqRev)
	}

	heartbeat(t, a.gw, gqID)
	b.gw.Close()
	c := newSharedClusterNode(t, testCluster.b)
	waitForSlotIR(t, c.gw, "shop", "unstable")
	waitForSlotIR(t, c.gw, "gq", "v1")
	waitQuarantined(t, c.gw, "shop/unstable")
	forceFullResolve(c.gw)
	waitQuarantined(t, c.gw, "shop/unstable")
}

// Standalone: local registration order. shop first, so gq is
// quarantined, and a rebuild from scratch agrees (sorted order would
// keep gq).
func TestSlotLog_StandaloneRegistrationOrder(t *testing.T) {
	gw := metricsGateway(t)
	if err := gw.AddOpenAPIBytes([]byte(quarShopSpec), To(quarOpenAPIUpstream(t)), As("shop")); err != nil {
		t.Fatal(err)
	}
	gw.Handler()
	if err := gw.AddGraphQL(quarGraphQLUpstream(t), As("gq")); err == nil || !strings.Contains(err.Error(), "quarantined") {
		t.Fatalf("AddGraphQL: %v, want quarantined", err)
	}
	waitQuarantined(t, gw, "gq/v1")
	forceFullResolve(gw)
	waitQuarantined(t, gw, "gq/v1")
}

// A slot that moves before one it clashes with (its log entry arrived
// after the registry put) displaces it: the pass over the candidates
// alone would keep the later one, and verdictHoldsLocked sends the
// rebuild to the pass over every slot from the first candidate on.
func TestSlotLog_EarlierCandidateDisplacesLater(t *testing.T) {
	gw := metricsGateway(t)
	if err := gw.AddGraphQL(quarGraphQLUpstream(t), As("gq")); err != nil {
		t.Fatal(err)
	}
	gw.Handler()
	if err := gw.AddOpenAPIBytes([]byte(quarShopSpec), To(quarOpenAPIUpstream(t)), As("shop")); err == nil {
		t.Fatal("AddOpenAPI: want quarantined")
	}
	waitQuarantined(t, gw, "shop/v1")
	gw.mu.Lock()
	shop := poolKey{namespace: "shop", version: "v1"}
	gw.slots[shop].seq = 0
	gw.markSlotChangedLocked(shop)
	_ = gw.assembleLocked()
	gw.mu.Unlock()
	waitQuarantined(t, gw, "gq/v1")
	if got, want := checkQuery(t, gw, `{ shop { price { c } } }`), `{"data":{"shop":{"price":{"c":7}}}}`; got != want {
		t.Fatalf("shop query: %s, want %s", got, want)
	}
}

// The other way: the slot a quarantined one clashed with moves after
// it (a swap, or its log entry moved). The quarantined one is not known to
// fail any more; it is kept and the moved one is quarantined.
func TestSlotLog_PredecessorMovesAfter(t *testing.T) {
	gw := metricsGateway(t)
	if err := gw.AddGraphQL(quarGraphQLUpstream(t), As("gq")); err != nil {
		t.Fatal(err)
	}
	gw.Handler()
	if err := gw.AddOpenAPIBytes([]byte(quarShopSpec), To(quarOpenAPIUpstream(t)), As("shop")); err == nil {
		t.Fatal("AddOpenAPI: want quarantined")
	}
	waitQuarantined(t, gw, "shop/v1")
	gw.mu.Lock()
	gq := poolKey{namespace: "gq", version: "v1"}
	gw.slots[gq].seq = gw.nextSlotSeqLocked()
	gw.markSlotChangedLocked(gq)
	_ = gw.assembleLocked()
	gw.mu.Unlock()
	waitQuarantined(t, gw, "gq/v1")
}

// clashProtos returns two protos whose types both render as
// P<i>_V1_Thing (col.v1.Thing / col.V1_Thing in checkGoodProto /
// checkBadProto): the registration check refuses the second.
func clashProtos(i int) (string, string) {
	pkg := fmt.Sprintf("p%d", i)
	a := strings.ReplaceAll(checkGoodProto, "package col.v1;", "package "+pkg+".v1;")
	b := strings.ReplaceAll(checkBadProto, "package col;", "package "+pkg+";")
	return a, b
}
func noQuarantine(t *testing.T, nodes ...*clusterNode) {
	t.Helper()
	for _, n := range nodes {
		n.gw.mu.Lock()
		q, lastErr := len(n.gw.quarantined), n.gw.lastBuildErr
		n.gw.mu.Unlock()
		if q != 0 || lastErr != "" {
			t.Fatalf("node %s: %d quarantined, last build error %q", n.cluster.NodeID, q, lastErr)
		}
	}
}

// Two nodes register clashing services at the same moment: one is
// accepted, the other refused with InvalidArgument, and no node
// quarantines anything.
func TestSlotLog_ConcurrentClashRefused(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)
	wins := map[string]int{}
	for i := 0; i < 20; i++ {
		pa, pb := clashProtos(i)
		reqs := []*cpv1.RegisterRequest{
			{Addr: "127.0.0.1:1", Services: []*cpv1.ServiceBinding{{Namespace: fmt.Sprintf("ca%d", i), Version: "v1", ProtoSource: []byte(pa)}}},
			{Addr: "127.0.0.1:2", Services: []*cpv1.ServiceBinding{{Namespace: fmt.Sprintf("cb%d", i), Version: "v1", ProtoSource: []byte(pb)}}},
		}
		nodes := []*clusterNode{a, b}
		errs := make([]error, 2)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for j := range reqs {
			wg.Add(1)
			go func(j int) {
				defer wg.Done()
				<-start
				_, errs[j] = nodes[j].gw.ControlPlane().Register(context.Background(), reqs[j])
			}(j)
		}
		close(start)
		wg.Wait()
		ok := 0
		for j, err := range errs {
			switch {
			case err == nil:
				ok++
				wins[[]string{"a", "b"}[j]]++
			case status.Code(err) != codes.InvalidArgument:
				t.Fatalf("iteration %d: node %d: %v, want nil or InvalidArgument", i, j, err)
			}
		}
		if ok != 1 {
			t.Fatalf("iteration %d: %d accepted (%v), want 1", i, ok, errs)
		}
	}
	t.Logf("winners: %v", wins)
	time.Sleep(time.Second)
	noQuarantine(t, a, b)
}

// logState is the accepted slot log state on gw, one line per slot.
func logState(gw *Gateway) string {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	var out []string
	for k, s := range gw.peers.slog.slots {
		out = append(out, fmt.Sprintf("%s/%s %s %x since=%d", k.namespace, k.version, s.kind, s.hash[:4], s.since))
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func waitLogState(t *testing.T, want string, nodes ...*clusterNode) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for _, n := range nodes {
		for {
			got := logState(n.gw)
			if got == want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("node %s slot log:\n%s\nwant:\n%s", n.cluster.NodeID, got, want)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func protoReq(addr, ns, ver, src string) *cpv1.RegisterRequest {
	return &cpv1.RegisterRequest{Addr: addr, Services: []*cpv1.ServiceBinding{{Namespace: ns, Version: ver, ProtoSource: []byte(src)}}}
}

// verdicts copies the verdicts gw holds, by sequence ("" = accepted).
func verdicts(gw *Gateway) map[uint64]string {
	l := gw.peers.slog
	l.vmu.Lock()
	defer l.vmu.Unlock()
	out := map[uint64]string{}
	for seq, v := range l.verdicts {
		out[seq] = ""
		if v != nil {
			out[seq] = v.Error()
		}
	}
	return out
}

// A node that joins later replays the log and reaches every verdict
// the running nodes reached, a refusal included.
func TestSlotLog_LateJoinerSameVerdicts(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)
	pa, pb := clashProtos(0)
	registerID(t, a.gw, protoReq("127.0.0.1:1", "ca", "v1", pa))
	if _, err := b.gw.ControlPlane().Register(context.Background(), protoReq("127.0.0.1:2", "cb", "v1", pb)); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("clashing Register: %v, want InvalidArgument", err)
	}
	registerID(t, b.gw, protoReq("127.0.0.1:3", "other", "v1", checkOtherProto))
	waitLogSince(t, a.gw, "other", "v1")
	want := logState(a.gw)
	if !strings.Contains(want, "ca/v1") || !strings.Contains(want, "other/v1") || strings.Contains(want, "cb/v1") {
		t.Fatalf("slot log on A:\n%s", want)
	}
	waitLogState(t, want, b)
	wantV := verdicts(a.gw)

	b.gw.Close()
	c := newSharedClusterNode(t, testCluster.b)
	waitLogState(t, want, c)
	gotV := verdicts(c.gw)
	refused := 0
	for seq, v := range wantV {
		if gotV[seq] != v {
			t.Fatalf("entry %d: late joiner %q, A %q", seq, gotV[seq], v)
		}
		if strings.Contains(v, "registration refused") {
			refused++
		}
	}
	if refused != 1 {
		t.Fatalf("refused entries %d, want 1: %v", refused, wantV)
	}
	waitForSlotIR(t, c.gw, "ca", "v1")
	waitForSlotIR(t, c.gw, "other", "v1")
	noQuarantine(t, a, c)
}

// An unstable swap whose new schema clashes is refused; the slot keeps
// its schema on every node.
func TestSlotLog_SwapClashRefused(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)
	pa, pb := clashProtos(1)
	registerID(t, a.gw, protoReq("127.0.0.1:1", "ca", "v1", pa))
	registerID(t, a.gw, protoReq("127.0.0.1:2", "sw", "unstable", checkOtherProto))
	before := logState(a.gw)
	_, err := b.gw.ControlPlane().Register(context.Background(), protoReq("127.0.0.1:3", "sw", "unstable", pb))
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("clashing swap: %v, want InvalidArgument", err)
	}
	waitLogState(t, before, a, b)
	for _, n := range []*clusterNode{a, b} {
		waitForSlotIR(t, n.gw, "sw", "unstable")
	}
	noQuarantine(t, a, b)
}

// Deregistering the last replica removes the slot from the log on
// every node; registering again brings it back with a new entry.
func TestSlotLog_RemoveAndReregister(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)
	id := registerID(t, a.gw, protoReq("127.0.0.1:1", "other", "v1", checkOtherProto))
	first := waitLogSince(t, b.gw, "other", "v1")
	waitForSlotIR(t, b.gw, "other", "v1")
	deregister(t, a.gw, id)
	waitLogState(t, "", a, b)
	for _, n := range []*clusterNode{a, b} {
		waitUntilErr(t, 10*time.Second, "slot released", func() error {
			n.gw.mu.Lock()
			defer n.gw.mu.Unlock()
			if n.gw.slots[poolKey{namespace: "other", version: "v1"}] != nil {
				return errors.New("other/v1 still in g.slots")
			}
			return nil
		})
	}
	registerID(t, b.gw, protoReq("127.0.0.1:2", "other", "v1", checkOtherProto))
	if again := waitLogSince(t, a.gw, "other", "v1"); again <= first {
		t.Fatalf("re-registered at %d, first at %d", again, first)
	}
	waitForSlotIR(t, a.gw, "other", "v1")
}

// The registry loses the only replica (as when its key expires) while
// the registration is still held: the log removes the slot, and the
// next heartbeat answers not ok so the client registers again.
func TestSlotLog_HeartbeatNotOkAfterRemove(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)
	id := registerID(t, a.gw, protoReq("127.0.0.1:1", "other", "v1", checkOtherProto))
	waitLogSince(t, b.gw, "other", "v1")
	ctx := context.Background()
	kv := a.gw.registryKV()
	keys, _ := kv.Keys(ctx)
	for _, k := range keys {
		if strings.HasPrefix(k, "pool.other.") {
			if err := kv.Delete(ctx, k); err != nil {
				t.Fatal(err)
			}
		}
	}
	waitLogState(t, "", a, b)
	resp, err := a.gw.ControlPlane().Heartbeat(ctx, &cpv1.HeartbeatRequest{RegistrationId: id})
	if err != nil || resp.GetOk() {
		t.Fatalf("heartbeat after the log removed the slot: %v %v, want not ok", resp, err)
	}
}

// Compaction: with snapshots every few entries, the entries before the
// previous snapshot are purged, and a node that joins later starts
// from the snapshot and reaches the same state.
func TestSlotLog_CompactionReplay(t *testing.T) {
	prev := slotLogSnapEvery
	slotLogSnapEvery = 4
	t.Cleanup(func() { slotLogSnapEvery = prev })
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)
	pa, pb := clashProtos(2)
	registerID(t, a.gw, protoReq("127.0.0.1:1", "ca", "v1", pa))
	if _, err := a.gw.ControlPlane().Register(context.Background(), protoReq("127.0.0.1:2", "cb", "v1", pb)); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("clashing Register: %v", err)
	}
	for i := 0; i < 14; i++ {
		src := strings.ReplaceAll(checkOtherProto, "package other.v1;", fmt.Sprintf("package o%d.v1;", i))
		registerID(t, []*Gateway{a.gw, b.gw}[i%2], protoReq(fmt.Sprintf("127.0.0.1:%d", 10+i), fmt.Sprintf("o%d", i), "v1", src))
	}
	waitLogSince(t, a.gw, "o13", "v1")
	want := logState(a.gw)
	waitLogState(t, want, b)
	st := a.gw.peers.slog.stream
	waitUntilErr(t, 20*time.Second, "a snapshot and a purge", func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		m, err := st.GetLastMsgForSubject(ctx, slotLogSnapSubject)
		if err != nil {
			return err
		}
		info, err := st.Info(ctx, jetstream.WithSubjectFilter(slotLogEntrySubject))
		if err != nil {
			return err
		}
		if n := info.State.Subjects[slotLogEntrySubject]; n >= 16 {
			return fmt.Errorf("snapshot at %d, %d entries left", m.Sequence, n)
		}
		return nil
	})
	b.gw.Close()
	c := newSharedClusterNode(t, testCluster.b)
	waitLogState(t, want, c)
	waitForSlotIR(t, c.gw, "o13", "v1")
	// After the replay the log still refuses the clash.
	if _, err := c.gw.ControlPlane().Register(context.Background(), protoReq("127.0.0.1:3", "cb", "v1", pb)); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("clashing Register after compaction: %v", err)
	}
	noQuarantine(t, a, c)
}

// The object GC keeps an object a Register put and has not named in an
// entry yet (it is younger than blobGCGrace) and deletes an old
// unreferenced one; the Register then goes through.
func TestSlotLog_GCKeepsFreshObject(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)
	l := a.gw.peers.slog
	ctx := context.Background()

	stale, staleName := schemaBlob{Kind: "proto", ProtoSource: []byte("syntax = \"proto3\"; package stale.v1;")}.encode()
	if err := l.putBlob(ctx, stale, staleName); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	prep := []preparedBinding{{namespace: "other", version: "v1", protoSource: []byte(checkOtherProto)}}
	names, err := l.putBlobs(ctx, prep)
	if err != nil {
		t.Fatal(err)
	}
	// Collect with a grace that only the stale object is older than.
	prevGrace := blobGCGrace
	blobGCGrace = time.Second
	t.Cleanup(func() { blobGCGrace = prevGrace })
	a.gw.mu.Lock()
	snap := l.snapshotLocked()
	a.gw.mu.Unlock()
	l.gcObjects(ctx, snap, slotLogSnapMsg{})
	if _, err := l.obj.GetInfo(ctx, staleName); !errors.Is(err, jetstream.ErrObjectNotFound) {
		t.Fatalf("stale object: %v, want deleted", err)
	}
	if _, err := l.obj.GetInfo(ctx, names[0]); err != nil {
		t.Fatalf("fresh object: %v, want kept", err)
	}
	blobGCGrace = prevGrace
	registerID(t, a.gw, protoReq("127.0.0.1:1", "other", "v1", checkOtherProto))
	waitForSlotIR(t, b.gw, "other", "v1")
}

// Below levelSlotLog nothing goes to the log, registry values carry
// the schemas, and a rebuild from scratch orders by (namespace,
// version). The finalize brings the slots into the log, kept ones
// first, so the served set stays; Registers then name schema objects.
func TestSlotLog_FeatureLevel(t *testing.T) {
	cl := newLevelCluster(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	peers := seedLegacyPeer(t, cl, "PREVNODE", "prev")
	if _, err := peers.Put(ctx, "PREVNODE", []byte(`{"node_id":"PREVNODE","name":"prev","joined_unix_ms":1,"version":"v2.13.0","level_max":2}`)); err != nil {
		t.Fatal(err)
	}
	g := levelGateway(t, cl)
	g.Handler()
	if _, err := g.startClusterTracking(context.Background()); err != nil {
		t.Fatalf("startClusterTracking: %v", err)
	}
	if got := g.ClusterLevel(); got != levelSlotLog-1 {
		t.Fatalf("level %d, want %d", got, levelSlotLog-1)
	}
	registerID(t, g, &cpv1.RegisterRequest{
		Addr:     quarOpenAPIUpstream(t),
		Services: []*cpv1.ServiceBinding{{Namespace: "shop", Version: "v1", OpenapiSpec: []byte(quarShopSpec)}},
	})
	waitForSlotIR(t, g, "shop", "v1")
	registerID(t, g, &cpv1.RegisterRequest{
		Addr:     "127.0.0.1:1",
		Services: []*cpv1.ServiceBinding{{Namespace: "gq", Version: "v1", GraphqlEndpoint: quarGraphQLUpstream(t)}},
	})
	waitForSlotIR(t, g, "gq", "v1")
	waitQuarantined(t, g, "gq/v1")
	if s := logState(g); s != "" {
		t.Fatalf("slot log below the level:\n%s", s)
	}
	if refs := registryRefs(t, g); refs != 0 {
		t.Fatalf("%d registry values name a schema object below the level", refs)
	}
	// Sorted fallback: gq before shop.
	forceFullResolve(g)
	waitQuarantined(t, g, "shop/v1")

	if err := peers.Delete(ctx, "PREVNODE"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.finalizeClusterLevel(ctx, 0, false); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	gq, shop := waitLogSince(t, g, "gq", "v1"), waitLogSince(t, g, "shop", "v1")
	if gq >= shop {
		t.Fatalf("adopted at gq %d, shop %d: want the kept slot first", gq, shop)
	}
	waitQuarantined(t, g, "shop/v1")
	forceFullResolve(g)
	waitQuarantined(t, g, "shop/v1")
	registerID(t, g, protoReq("127.0.0.1:2", "other", "v1", checkOtherProto))
	waitForSlotIR(t, g, "other", "v1")
	if refs := registryRefs(t, g); refs != 1 {
		t.Fatalf("%d registry values name a schema object, want 1 (the Register at the level)", refs)
	}
}

// registryRefs counts the registry values that name a schema object.
func registryRefs(t *testing.T, g *Gateway) int {
	t.Helper()
	ctx := context.Background()
	kv := g.registryKV()
	keys, _ := kv.Keys(ctx)
	n := 0
	for _, k := range keys {
		e, err := kv.Get(ctx, k)
		if err != nil {
			continue
		}
		var v registryValue
		if json.Unmarshal(e.Value(), &v) == nil && v.SchemaRef != "" {
			n++
		}
	}
	return n
}
