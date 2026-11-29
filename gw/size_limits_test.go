package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/iodesystems/gwag/v2/gw/controlclient"
	cpv1 "github.com/iodesystems/gwag/v2/gw/proto/controlplane/v1"
)

// bigSpec is an OpenAPI spec of about n bytes (a long description).
func bigSpec(n int) []byte {
	return []byte(strings.Replace(quarShopPlainSpec, `"info":{"title":"s","version":"1"}`,
		`"info":{"title":"s","version":"1","description":"`+strings.Repeat("x", n)+`"}`, 1))
}

func bigRegister(t *testing.T, addr, ns string, spec []byte) (*controlclient.Registration, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	reg, err := controlclient.SelfRegister(ctx, controlclient.Options{
		GatewayAddr: addr,
		ServiceAddr: "http://127.0.0.1:1",
		InstanceID:  ns + "-big",
		Logger:      func(f string, a ...any) { t.Logf(ns+": "+f, a...) },
		Services:    []controlclient.Service{{Namespace: ns, Version: "v1", OpenAPISpec: spec}},
	})
	if err == nil {
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = reg.Close(ctx)
		})
	}
	return reg, err
}

// Schemas above the NATS max_payload (1 MiB) and above gRPC's default
// 4 MiB register through the control plane on a cluster at level 3,
// and a node that joins later serves them.
func TestSizeLimits_LargeSchemas(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)
	for _, c := range []struct {
		ns string
		n  int
	}{{"big2", 2 << 20}, {"big5", 5 << 20}} {
		if _, err := bigRegister(t, a.cpAddr, c.ns, bigSpec(c.n)); err != nil {
			t.Fatalf("register %s (%d bytes): %v", c.ns, c.n, err)
		}
		waitForSlotIR(t, b.gw, c.ns, "v1")
	}
	if n := registryRefs(t, a.gw); n != 2 {
		t.Fatalf("%d registry values name a schema object, want 2", n)
	}
	b.gw.Close()
	c := newSharedClusterNode(t, testCluster.b)
	waitForSlotIR(t, c.gw, "big2", "v1")
	waitForSlotIR(t, c.gw, "big5", "v1")
}

// A Register above the configured limit is refused at once with an
// error that names the size and the limit; the client does not retry
// it.
func TestSizeLimits_OverLimit(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a, WithControlPlaneMaxMessageBytes(1<<20))
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)
	start := time.Now()
	_, err := bigRegister(t, a.cpAddr, "big", bigSpec(2<<20))
	if err == nil || !strings.Contains(err.Error(), "larger than max") || time.Since(start) > 5*time.Second {
		t.Fatalf("over-limit Register over gRPC: %v after %s, want a refusal naming the sizes at once", err, time.Since(start))
	}
	// The same limit on the schema, whatever the entry point.
	_, err = a.gw.ControlPlane().Register(context.Background(), &cpv1.RegisterRequest{
		Addr:     "http://127.0.0.1:1",
		Services: []*cpv1.ServiceBinding{{Namespace: "big", Version: "v1", OpenapiSpec: bigSpec(2 << 20)}},
	})
	if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "above the limit of 1048576 bytes") {
		t.Fatalf("over-limit schema: %v", err)
	}
}

// Below level 3 a registry value carries its schema: one that does
// not fit in a NATS message is refused up front, naming the limit.
func TestSizeLimits_RegistryValueBelowLevel3(t *testing.T) {
	cl := newLevelCluster(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	peers := seedLegacyPeer(t, cl, "PREVNODE", "prev")
	if _, err := peers.Put(ctx, "PREVNODE", []byte(`{"node_id":"PREVNODE","name":"prev","joined_unix_ms":1,"version":"v2.13.0","level_max":2}`)); err != nil {
		t.Fatal(err)
	}
	g := levelGateway(t, cl)
	if _, err := g.startClusterTracking(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err := g.ControlPlane().Register(ctx, &cpv1.RegisterRequest{
		Addr:     "http://127.0.0.1:1",
		Services: []*cpv1.ServiceBinding{{Namespace: "big", Version: "v1", OpenapiSpec: bigSpec(2 << 20)}},
	})
	if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "max_payload") {
		t.Fatalf("Register below level 3: %v, want InvalidArgument naming max_payload", err)
	}
}
