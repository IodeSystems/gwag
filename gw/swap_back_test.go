package gateway

import (
	"context"
	"encoding/hex"
	"testing"
	"time"

	cpv1 "github.com/iodesystems/gwag/v2/gw/proto/controlplane/v1"
)

// slotHash is the schema hash gw holds for ns/ver, "" when none.
func slotHash(gw *Gateway, ns, ver string) string {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	if s := gw.slots[poolKey{namespace: ns, version: ver}]; s != nil {
		return hex.EncodeToString(s.hash[:4])
	}
	return ""
}

// Below level 3: an unstable slot swapped to a new schema stays on
// it when a replica registered with the old schema heartbeats (its
// heartbeat re-puts the old value). It used to swap back on every
// such heartbeat.
func TestReconciler_OldUnstableReplicaDoesNotSwapBack(t *testing.T) {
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
		t.Fatal(err)
	}
	if g.ClusterLevel() >= levelSlotLog {
		t.Fatalf("level %d, want below %d", g.ClusterLevel(), levelSlotLog)
	}
	oldID := registerID(t, g, &cpv1.RegisterRequest{Addr: "http://127.0.0.1:1", Services: []*cpv1.ServiceBinding{{Namespace: "shop", Version: "unstable", OpenapiSpec: []byte(quarShopPlainSpec)}}})
	waitForSlotIR(t, g, "shop", "unstable")
	oldHash := slotHash(g, "shop", "unstable")
	registerID(t, g, &cpv1.RegisterRequest{Addr: "http://127.0.0.1:2", Services: []*cpv1.ServiceBinding{{Namespace: "shop", Version: "unstable", OpenapiSpec: bigSpec(10)}}})
	waitUntilErr(t, 10*time.Second, "swapped to the new schema", func() error {
		if h := slotHash(g, "shop", "unstable"); h == oldHash || h == "" {
			return errNotYet
		}
		return nil
	})
	newHash := slotHash(g, "shop", "unstable")
	heartbeat(t, g, oldID)
	time.Sleep(time.Second)
	if h := slotHash(g, "shop", "unstable"); h != newHash {
		t.Fatalf("after the old replica's heartbeat the slot has schema %s, want the new %s (old %s)", h, newHash, oldHash)
	}
}
