package gateway

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/nats-io/nats.go/jetstream"

	cpv1 "github.com/iodesystems/gwag/v2/gw/proto/controlplane/v1"
)

// sharedCluster is a package-level 2-node NATS cluster started once
// in TestMain and reused across all cluster tests. Each test creates
// its own gateways that connect to the shared NATS servers, avoiding
// the per-test Raft meta-leader election cost (~15 s per test).
type sharedCluster struct {
	once sync.Once
	// Two NATS servers forming a cluster. Each has its own JetStream
	// and data directory. The servers are started in TestMain and
	// shut down when the test process exits.
	a, b *Cluster
	// Shared temp directory for both nodes' JetStream storage.
	dataDir string
	// mu guards setup/teardown.
	mu sync.Mutex
}

var testCluster sharedCluster

// getSharedCluster returns the shared 2-node cluster, starting it
// lazily on first call. The cluster is shut down in TestMain's
// deferred cleanup.
func getSharedCluster(t *testing.T) (a, b *Cluster) {
	t.Helper()
	testCluster.once.Do(func() {
		// Not t.TempDir: that is removed when the first cluster test
		// ends, while both servers keep writing JetStream state into it.
		dir, err := os.MkdirTemp("", "gwag-cluster-test-")
		if err != nil {
			t.Fatalf("shared cluster data dir: %v", err)
		}
		testCluster.dataDir = dir
		addrA := freeAddr(t)
		addrB := freeAddr(t)

		dirA := testCluster.dataDir + "/nodeA"
		dirB := testCluster.dataDir + "/nodeB"
		os.MkdirAll(dirA, 0755)
		os.MkdirAll(dirB, 0755)

		testCluster.a, err = startSharedClusterNode(t, "A", addrA, []string{addrB}, dirA)
		if err != nil {
			t.Fatalf("shared cluster node A: %v", err)
		}
		testCluster.b, err = startSharedClusterNode(t, "B", addrB, []string{addrA}, dirB)
		if err != nil {
			testCluster.a.Close()
			t.Fatalf("shared cluster node B: %v", err)
		}

		// Wait for both nodes to have JetStream ready and peer.
		jsCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, n := range []*Cluster{testCluster.a, testCluster.b} {
			if err := n.WaitForJetStream(jsCtx); err != nil {
				t.Fatalf("WaitForJetStream %s: %v", n.Server.Name(), err)
			}
		}

		// Wait for route to be established (both nodes see each other).
		peerCtx, peerCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer peerCancel()
		for peerCtx.Err() == nil {
			routesA := testCluster.a.Server.NumRoutes()
			routesB := testCluster.b.Server.NumRoutes()
			if routesA >= 1 && routesB >= 1 {
				return
			}
			select {
			case <-peerCtx.Done():
				t.Fatalf("shared cluster route convergence timeout: A routes=%d B routes=%d", routesA, routesB)
			case <-time.After(100 * time.Millisecond):
			}
		}
	})
	return testCluster.a, testCluster.b
}

// startSharedClusterNode is like startClusterNode but only starts the
// NATS server (no gateway, no control plane). Used by getSharedCluster.
func startSharedClusterNode(t *testing.T, name, clusterAddr string, peers []string, dataDir string) (*Cluster, error) {
	clientAddr := freeAddr(t)
	cluster, err := StartCluster(ClusterOptions{
		NodeName:      name,
		ClientListen:  clientAddr,
		ClusterListen: clusterAddr,
		Peers:         peers,
		DataDir:       dataDir,
		StartTimeout:  10 * time.Second,
		LogLevel:      "silent",
	})
	if err != nil {
		return nil, fmt.Errorf("[%s] StartCluster: %w", name, err)
	}
	return cluster, nil
}

// resetSharedCluster purges all KV buckets so the next test starts
// with a clean slate. Must be called at the beginning of each cluster
// test (via t.Cleanup or explicitly).
// liveTrackers holds every running peer tracker and the stack that
// started it (trackerHook), so a reset can name one an earlier test
// left running.
var liveTrackers sync.Map

func init() {
	trackerHook = func(t *peerTracker, started bool) {
		if started {
			liveTrackers.Store(t, string(debug.Stack()))
		} else {
			liveTrackers.Delete(t)
		}
	}
}

// leakedTrackers describes the running trackers on cls.
func leakedTrackers(cls ...*Cluster) []string {
	var out []string
	liveTrackers.Range(func(k, v any) bool {
		if slices.Contains(cls, k.(*peerTracker).gw.cfg.cluster) {
			out = append(out, v.(string))
		}
		return true
	})
	return out
}

// resetBuckets are the KV buckets resetSharedCluster deletes.
var resetBuckets = []string{
	peersBucketName,
	registryBucketName,
	stableBucketName,
	deprecatedBucketName,
	mcpConfigBucketName,
	drainBucketName,
	externalDependentsBucketName,
	notificationsBucketName,
	appKeysBucketName,
	clusterBucketName,
	schemasBucketName,
	limitsBucketName,
	quotaCountersBucketName,
	usageBucketName,
	pulledBucketName,
	adminSessionsBucketName,
}

func resetSharedCluster(t *testing.T) {
	t.Helper()
	testCluster.mu.Lock()
	ca, cb := testCluster.a, testCluster.b
	testCluster.mu.Unlock()
	if leaked := leakedTrackers(ca, cb); len(leaked) > 0 {
		t.Errorf("%d gateways of an earlier test still track the shared cluster; started at:\n%s", len(leaked), strings.Join(leaked, "\n---\n"))
	}
	jsCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	testCluster.mu.Lock()
	clusterA := testCluster.a
	clusterB := testCluster.b
	testCluster.mu.Unlock()
	for _, cl := range []*Cluster{clusterA, clusterB} {
		if cl == nil || cl.JS == nil {
			continue
		}
		// Delete and recreate buckets. Using the first node's JS context
		// is sufficient — the buckets are cluster-scoped.
		for _, bucket := range resetBuckets {
			kv, err := cl.JS.KeyValue(jsCtx, bucket)
			if err != nil {
				// Bucket may not exist yet — that's fine.
				continue
			}
			_ = kv.Delete(jsCtx, bucket, jetstream.LastRevision(0))
			_ = cl.JS.DeleteKeyValue(jsCtx, bucket)
		}
	}
	for _, cl := range []*Cluster{clusterA, clusterB} {
		if cl == nil || cl.JS == nil {
			continue
		}
		_ = cl.JS.DeleteStream(jsCtx, slotLogStream)
		_ = cl.JS.DeleteObjectStore(jsCtx, slotSchemasBucket)
	}
	// A delete reaches the other node later, or fails (its error is not
	// checked above): wait until both nodes list every stream gone,
	// deleting again what is left, so the next test does not start on
	// a stale slot log or a bucket a late delete then removes.
	gone := []string{slotLogStream, "OBJ_" + slotSchemasBucket}
	for _, b := range resetBuckets {
		gone = append(gone, "KV_"+b)
	}
	waitUntilErr(t, 10*time.Second, "shared cluster reset", func() error {
		for _, cl := range []*Cluster{clusterA, clusterB} {
			if cl == nil || cl.JS == nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			names := cl.JS.StreamNames(ctx)
			var left []string
			for n := range names.Name() {
				if slices.Contains(gone, n) {
					left = append(left, n)
				}
			}
			err := names.Err()
			cancel()
			if err != nil {
				return fmt.Errorf("list streams: %w", err)
			}
			if len(left) > 0 {
				// A delete can fail (a meta leader change); send it
				// again.
				dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
				for _, n := range left {
					_ = cl.JS.DeleteStream(dctx, n)
				}
				dcancel()
				return fmt.Errorf("still there: %v", left)
			}
		}
		return nil
	})
}

// newSharedClusterNode creates a gateway + control plane attached to
// the shared NATS cluster node (a or b). The gateway and its listeners
// are cleaned up via t.Cleanup. opts are added to the gateway's.
func newSharedClusterNode(t *testing.T, cl *Cluster, opts ...Option) *clusterNode {
	t.Helper()
	// "auto" keeps the 2-node shared cluster at R2, which the
	// replication tests wait for; TestClusterReplicas_Odd covers the
	// default policy.
	gw := New(append([]Option{WithCluster(cl), WithClusterReplicas(ClusterReplicasAuto), WithoutMetrics(), WithoutBackpressure()}, opts...)...)
	t.Cleanup(gw.Close)

	cpAddr := freeAddr(t)
	cpLis, err := net.Listen("tcp", cpAddr)
	if err != nil {
		t.Fatalf("cp listen: %v", err)
	}
	grpcSrv := grpc.NewServer(gw.ControlPlaneServerOptions()...)
	cpv1.RegisterControlPlaneServer(grpcSrv, gw.ControlPlane())
	go func() { _ = grpcSrv.Serve(cpLis) }()
	t.Cleanup(grpcSrv.Stop)

	srv := httptest.NewServer(gw.Handler())
	t.Cleanup(srv.Close)

	// Start cluster tracking (creates KV buckets, watch loops, reconciler).
	trkCtx, trkCancel := context.WithCancel(context.Background())
	t.Cleanup(trkCancel)
	// Retry like bootClusterTracking does: right after
	// resetSharedCluster deletes the buckets, JetStream can briefly
	// answer "no responders" for the recreated cluster bucket.
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err := gw.startClusterTracking(trkCtx)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("startClusterTracking: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}

	return &clusterNode{
		cluster: cl, gw: gw, cpAddr: cpAddr,
		httpSrv: srv, grpcSrv: grpcSrv,
	}
}

// waitForPeers blocks until both gateways see at least 2 live peers
// (each other + self).
func waitForPeers(t *testing.T, ga, gb *Gateway) {
	t.Helper()
	peerCtx, peerCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer peerCancel()
	for peerCtx.Err() == nil {
		if len(ga.peers.LivePeers()) >= 2 && len(gb.peers.LivePeers()) >= 2 {
			return
		}
		select {
		case <-peerCtx.Done():
			t.Fatalf("peer convergence timeout: A live=%v B live=%v",
				ga.peers.LivePeers(), gb.peers.LivePeers())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// waitForSlotTest blocks until the gateway has a slot for (ns, ver).
func waitForSlotTest(t *testing.T, gw *Gateway, ns, ver string, timeout time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for ctx.Err() == nil {
		gw.mu.Lock()
		s := gw.slots[poolKey{namespace: ns, version: ver}]
		gw.mu.Unlock()
		if s != nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("slot %s/%s never appeared on gateway (timeout %v); %s", ns, ver, timeout, slotDiag(gw))
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// slotDiag describes what a node holds, for a wait that timed out: its
// slots, cluster level and slot log stream.
func slotDiag(gw *Gateway) string {
	gw.mu.Lock()
	var slots []string
	for k := range gw.slots {
		slots = append(slots, k.namespace+"/"+k.version)
	}
	gw.mu.Unlock()
	sort.Strings(slots)
	out := fmt.Sprintf("slots %v, level %d", slots, gw.ClusterLevel())
	if cl := gw.cfg.cluster; cl != nil && cl.JS != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if st, err := cl.JS.Stream(ctx, slotLogStream); err != nil {
			out += fmt.Sprintf(", slot log: %v", err)
		} else {
			out += fmt.Sprintf(", slot log msgs %d last seq %d", st.CachedInfo().State.Msgs, st.CachedInfo().State.LastSeq)
		}
	}
	return out
}

// TestMain starts and stops the shared cluster fixture.
func TestMain(m *testing.M) {
	code := m.Run()
	// Shut down shared cluster after all tests.
	testCluster.mu.Lock()
	if testCluster.a != nil {
		testCluster.a.Close()
	}
	if testCluster.b != nil {
		testCluster.b.Close()
	}
	if testCluster.dataDir != "" {
		os.RemoveAll(testCluster.dataDir)
	}
	testCluster.mu.Unlock()
	os.Exit(code)
}
