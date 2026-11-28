package gateway

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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
			t.Fatalf("quarantined = %v, want %v", got, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// claimRev is the claim revision gw holds for ns/ver; 0 = none.
func claimRev(gw *Gateway, ns, ver string) uint64 {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	return gw.slotClaims[poolKey{namespace: ns, version: ver}].rev
}

func waitClaim(t *testing.T, gw *Gateway, ns, ver string) uint64 {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if r := claimRev(gw, ns, ver); r != 0 {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("no claim for %s/%s", ns, ver)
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

// The bug: shop registers first, gq second, so both nodes quarantine
// gq. A heartbeat re-puts shop's registry key, so a node that joins
// late replays gq first; ordering by the registry it would keep gq
// and quarantine shop. It orders by the claims and quarantines gq.
func TestSlotClaims_LateJoinerSameVerdict(t *testing.T) {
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
	if s, g := waitClaim(t, a.gw, "shop", "v1"), waitClaim(t, a.gw, "gq", "v1"); s >= g {
		t.Fatalf("claim revs shop %d, gq %d: want shop first", s, g)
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

// An unstable swap that clashes is the one quarantined: its claim
// moves after the slot it clashes with, on every node, including one
// that joins after a heartbeat reordered the registry.
func TestSlotClaims_SwapClashQuarantinesNewcomer(t *testing.T) {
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
	first := waitClaim(t, a.gw, "shop", "unstable")
	gqID := registerID(t, a.gw, &cpv1.RegisterRequest{
		Addr:     "127.0.0.1:1",
		Services: []*cpv1.ServiceBinding{{Namespace: "gq", Version: "v1", GraphqlEndpoint: quarGraphQLUpstream(t)}},
	})
	for _, n := range []*clusterNode{a, b} {
		waitForSlotIR(t, n.gw, "gq", "v1")
		waitQuarantined(t, n.gw)
	}
	gqRev := waitClaim(t, a.gw, "gq", "v1")

	// The swap.
	registerID(t, a.gw, &cpv1.RegisterRequest{
		Addr:     up,
		Services: []*cpv1.ServiceBinding{{Namespace: "shop", Version: "unstable", OpenapiSpec: []byte(quarShopSpec)}},
	})
	deregister(t, a.gw, oldID)
	for _, n := range []*clusterNode{a, b} {
		waitQuarantined(t, n.gw, "shop/unstable")
	}
	if r := claimRev(a.gw, "shop", "unstable"); r <= gqRev || r == first {
		t.Fatalf("shop claim rev %d after the swap (was %d, gq %d): want it moved after gq", r, first, gqRev)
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

// The claim stays while a replica of the slot is in the registry and
// is deleted when the last one leaves.
func TestSlotClaims_RemovedOnLastReplicaLeave(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)

	req := func(addr string) *cpv1.RegisterRequest {
		return &cpv1.RegisterRequest{
			Addr:     addr,
			Services: []*cpv1.ServiceBinding{{Namespace: "other", Version: "v1", ProtoSource: []byte(checkOtherProto)}},
		}
	}
	id1 := registerID(t, a.gw, req("127.0.0.1:1"))
	id2 := registerID(t, b.gw, req("127.0.0.1:2"))
	rev := waitClaim(t, a.gw, "other", "v1")
	waitForSlotIR(t, b.gw, "other", "v1")

	deregister(t, a.gw, id1)
	time.Sleep(time.Second)
	if r := claimRev(b.gw, "other", "v1"); r != rev {
		t.Fatalf("claim rev %d with a replica left, want %d", r, rev)
	}
	deregister(t, b.gw, id2)
	ctx := context.Background()
	deadline := time.Now().Add(15 * time.Second)
	for {
		_, err := a.gw.slotClaimsKV().Get(ctx, "slot.other.v1")
		if errors.Is(err, jetstream.ErrKeyNotFound) && claimRev(a.gw, "other", "v1") == 0 && claimRev(b.gw, "other", "v1") == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("claim still there after the last replica left: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// Registering again claims the slot again.
	registerID(t, a.gw, req("127.0.0.1:1"))
	if r := waitClaim(t, b.gw, "other", "v1"); r <= rev {
		t.Fatalf("new claim rev %d, want > %d", r, rev)
	}
}

// A slot whose claim is lost (the race with a concurrent re-register,
// see slot_claims.go) is claimed again by the nodes that hold it.
func TestSlotClaims_LostClaimRecreated(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)
	registerID(t, a.gw, &cpv1.RegisterRequest{
		Addr:     "127.0.0.1:1",
		Services: []*cpv1.ServiceBinding{{Namespace: "other", Version: "v1", ProtoSource: []byte(checkOtherProto)}},
	})
	rev := waitClaim(t, b.gw, "other", "v1")
	if err := a.gw.slotClaimsKV().Delete(context.Background(), "slot.other.v1"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		if r := claimRev(b.gw, "other", "v1"); r > rev {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("lost claim not created again")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Below levelSlotClaims nothing is claimed and a rebuild from scratch
// orders by (namespace, version), as before the level. The finalize
// claims the slots (kept ones first), and from then on the verdict is
// the claims'.
func TestSlotClaims_FeatureLevel(t *testing.T) {
	cl := newLevelCluster(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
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
	if got := g.ClusterLevel(); got != levelSlotClaims-1 {
		t.Fatalf("level %d, want %d", got, levelSlotClaims-1)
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
	keys, err := g.slotClaimsKV().Keys(ctx)
	if err != nil && !errors.Is(err, jetstream.ErrNoKeysFound) {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Fatalf("claims below the level: %v", keys)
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
	if g.ClusterLevel() != levelSlotClaims {
		t.Fatalf("level %d after finalize", g.ClusterLevel())
	}
	// Kept gq is claimed before quarantined shop: the verdict stays.
	gq, shop := waitClaim(t, g, "gq", "v1"), waitClaim(t, g, "shop", "v1")
	if gq >= shop {
		t.Fatalf("backfill revs gq %d, shop %d: want the kept slot first", gq, shop)
	}
	waitQuarantined(t, g, "shop/v1")
	forceFullResolve(g)
	waitQuarantined(t, g, "shop/v1")
	// Apply again: idempotent.
	g.peers.applyFeatures(ctx)
	if err := applySlotClaims(ctx, g.peers); err != nil {
		t.Fatal(err)
	}
	if r := claimRev(g, "gq", "v1"); r != gq {
		t.Fatalf("gq claim rev %d after a second apply, want %d", r, gq)
	}
}

// Standalone: local registration order. shop first, so gq is
// quarantined, and a rebuild from scratch agrees (sorted order would
// keep gq).
func TestSlotClaims_StandaloneRegistrationOrder(t *testing.T) {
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

// A slot that moves before one it clashes with (its claim arrived
// after the registry put) displaces it: the pass over the candidates
// alone would keep the later one, and verdictHoldsLocked sends the
// rebuild to the pass over every slot from the first candidate on.
func TestSlotClaims_EarlierCandidateDisplacesLater(t *testing.T) {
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
// it (a swap, or its claim moved). The quarantined one is not known to
// fail any more; it is kept and the moved one is quarantined.
func TestSlotClaims_PredecessorMovesAfter(t *testing.T) {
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
func TestSlotClaims_ConcurrentClashRefused(t *testing.T) {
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

// Forced interleaving: A passes its check and is held before its
// claim write while B registers the clashing service. A's write then
// fails on the stream sequence, A checks again and is refused.
func TestSlotClaims_LostWriteRechecks(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)
	pa, pb := clashProtos(0)

	held := make(chan struct{})
	release := make(chan struct{})
	var first atomic.Bool
	claimsBeforeWrite = func() {
		if first.CompareAndSwap(false, true) {
			close(held)
			<-release
		}
	}
	t.Cleanup(func() { claimsBeforeWrite = nil })
	errA := make(chan error, 1)
	go func() {
		_, err := a.gw.ControlPlane().Register(context.Background(), &cpv1.RegisterRequest{
			Addr: "127.0.0.1:1", Services: []*cpv1.ServiceBinding{{Namespace: "ca", Version: "v1", ProtoSource: []byte(pa)}},
		})
		errA <- err
	}()
	<-held
	if _, err := b.gw.ControlPlane().Register(context.Background(), &cpv1.RegisterRequest{
		Addr: "127.0.0.1:2", Services: []*cpv1.ServiceBinding{{Namespace: "cb", Version: "v1", ProtoSource: []byte(pb)}},
	}); err != nil {
		t.Fatalf("B: %v", err)
	}
	close(release)
	if err := <-errA; status.Code(err) != codes.InvalidArgument {
		t.Fatalf("A after losing the write: %v, want InvalidArgument", err)
	}
	if r := claimRev(a.gw, "ca", "v1"); r != 0 {
		t.Fatalf("refused registration left a claim (rev %d)", r)
	}
	waitForSlotIR(t, a.gw, "cb", "v1")
	noQuarantine(t, a, b)
}

// The claims stream cannot be read (its leader is moving): Register
// answers Unavailable, and the registration client retries until it
// is accepted.
func TestSlotClaims_LeaderLossUnavailableThenRetry(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)

	var calls atomic.Int32
	orig := claimsLastSeq
	claimsLastSeq = func(ctx context.Context, kv jetstream.KeyValue) (uint64, error) {
		if calls.Add(1) <= 2 {
			return 0, errors.New("no responders available for request")
		}
		return orig(ctx, kv)
	}
	t.Cleanup(func() { claimsLastSeq = orig })

	_, err := a.gw.ControlPlane().Register(context.Background(), &cpv1.RegisterRequest{
		Addr: "127.0.0.1:1", Services: []*cpv1.ServiceBinding{{Namespace: "other", Version: "v1", ProtoSource: []byte(checkOtherProto)}},
	})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("Register with the claims leader gone: %v, want Unavailable", err)
	}
	reg := selfRegister(t, "greeter", a.cpAddr)
	if reg.ID() == "" || calls.Load() < 3 {
		t.Fatalf("client registration %q after %d claims reads", reg.ID(), calls.Load())
	}
	waitForSlotIR(t, b.gw, "greeter", "v1")
}
