package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	cpv1 "github.com/iodesystems/gwag/v2/gw/proto/controlplane/v1"
)

// A clash the per-namespace registration check cannot see: a
// downstream GraphQL service in namespace gq declares scalar Cents,
// rendered gq_Cents; an OpenAPI service in another namespace names its
// x-gwag-scalar gq_Cents. Each namespace renders alone and both names
// are scalars (one identity in schemaNameIndex), so the check passes,
// and the full build fails with two types named gq_Cents.

const quarCentsIntrospection = `{"data":{"__schema":{"queryType":{"name":"Query"},"mutationType":null,"subscriptionType":null,"types":[
{"kind":"OBJECT","name":"Query","fields":[{"name":"price","args":[],"type":{"kind":"SCALAR","name":"Cents"}}]},
{"kind":"SCALAR","name":"Cents"}]}}}`

const quarShopSpec = `{"openapi":"3.0.0","info":{"title":"s","version":"1"},
"paths":{"/p":{"get":{"operationId":"price","responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"type":"object","properties":{
"c":{"type":"integer","format":"int64","x-gwag-scalar":"gq_Cents"}}}}}}}}}}}`

// quarGraphQLUpstream serves the gq introspection and answers
// { price } with 5.
func quarGraphQLUpstream(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(req.Query, "__schema") {
			_, _ = w.Write([]byte(quarCentsIntrospection))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"price":5}}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// quarOpenAPIUpstream answers GET /p with {"c":7}.
func quarOpenAPIUpstream(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"c":7}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func quarantined(gw *Gateway) []string {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	var out []string
	for k := range gw.quarantined {
		out = append(out, k.namespace+"/"+k.version)
	}
	return out
}

// Library path, live: the registration that does not build with the
// others is quarantined, AddOpenAPI returns the error, every other
// service keeps serving and later registrations take effect. When the
// slot it clashed with leaves, it is back in the schema.
func TestQuarantine_Library(t *testing.T) {
	gw := metricsGateway(t)
	if err := gw.AddGraphQL(quarGraphQLUpstream(t), As("gq")); err != nil {
		t.Fatal(err)
	}
	gw.Handler()
	err := gw.AddOpenAPIBytes([]byte(quarShopSpec), To(quarOpenAPIUpstream(t)), As("shop"))
	if err == nil || !strings.Contains(err.Error(), "shop/v1") || !strings.Contains(err.Error(), "quarantined") {
		t.Fatalf("AddOpenAPI: err = %v, want shop/v1 quarantined", err)
	}
	if got := quarantined(gw); len(got) != 1 || got[0] != "shop/v1" {
		t.Fatalf("quarantined = %v, want [shop/v1]", got)
	}
	if got, want := checkQuery(t, gw, `{ gq { price } }`), `{"data":{"gq":{"price":5}}}`; got != want {
		t.Fatalf("gq query: %s, want %s", got, want)
	}
	if got := checkQuery(t, gw, `{ shop { price { c } } }`); !strings.Contains(got, "errors") {
		t.Fatalf("quarantined slot is in the schema: %s", got)
	}
	// Not frozen: a later registration takes effect.
	if err := gw.AddProtoBytes("other.proto", []byte(checkOtherProto), To(checkConn{}), As("other")); err != nil {
		t.Fatalf("good registration while a slot is quarantined: %v", err)
	}
	if got, want := checkQuery(t, gw, `{ gq { price } other { get { a } } }`), `{"data":{"gq":{"price":5},"other":{"get":{"a":""}}}}`; got != want {
		t.Fatalf("query: %s, want %s", got, want)
	}
	body := scrapeBody(t, gw)
	wantSeries(t, body, mp+`quarantined_services{kind="openapi"}`, "1")
	wantSeries(t, body, mp+`schema_build_failures_total`, "1")

	// Admin listing: shop/v1 is listed with its quarantine.
	rr := httptest.NewRecorder()
	newAdminRouter(t, gw).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/admin/services", nil))
	var out struct {
		Services []struct {
			Namespace  string `json:"namespace"`
			Quarantine *struct {
				Reason      string `json:"reason"`
				SinceUnixMs int64  `json:"sinceUnixMs"`
			} `json:"quarantine"`
		} `json:"services"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rr.Body.String(), err)
	}
	seen := map[string]bool{}
	for _, s := range out.Services {
		seen[s.Namespace] = s.Quarantine != nil
		if s.Namespace == "shop" && (s.Quarantine == nil || !strings.Contains(s.Quarantine.Reason, "gq_Cents") || s.Quarantine.SinceUnixMs == 0) {
			t.Fatalf("shop quarantine = %+v, want a reason naming gq_Cents", s.Quarantine)
		}
	}
	if !seen["shop"] || seen["gq"] || seen["other"] {
		t.Fatalf("admin quarantine flags = %v, want shop only", seen)
	}

	// The slot it clashed with leaves: shop builds again.
	gw.mu.Lock()
	gw.releaseSlotLocked(poolKey{namespace: "gq", version: "v1"})
	err = gw.assembleLocked()
	gw.mu.Unlock()
	if err != nil {
		t.Fatalf("rebuild after gq left: %v", err)
	}
	if got := quarantined(gw); len(got) != 0 {
		t.Fatalf("quarantined = %v after the clash left", got)
	}
	if got, want := checkQuery(t, gw, `{ shop { price { c } } }`), `{"data":{"shop":{"price":{"c":7}}}}`; got != want {
		t.Fatalf("shop query: %s, want %s", got, want)
	}
	wantSeries(t, scrapeBody(t, gw), mp+`quarantined_services{kind="openapi"}`, "")
}

// Boot path: nothing is built until Handler, so every slot is a
// candidate. The bad ones are found in sorted order (shop, shop2:
// both use gq_Cents) and the rest serve.
func TestQuarantine_BootSortedOrder(t *testing.T) {
	gw := metricsGateway(t)
	up := quarOpenAPIUpstream(t)
	if err := gw.AddProtoBytes("col.proto", []byte(checkGoodProto), To(checkConn{}), As("a")); err != nil {
		t.Fatal(err)
	}
	if err := gw.AddGraphQL(quarGraphQLUpstream(t), As("gq")); err != nil {
		t.Fatal(err)
	}
	for _, ns := range []string{"shop", "shop2"} {
		if err := gw.AddOpenAPIBytes([]byte(quarShopSpec), To(up), As(ns)); err != nil {
			t.Fatal(err)
		}
	}
	if err := gw.AddProtoBytes("other.proto", []byte(checkOtherProto), To(checkConn{}), As("zz")); err != nil {
		t.Fatal(err)
	}
	gw.Handler()
	got := quarantined(gw)
	if len(got) != 2 || !(got[0] == "shop/v1" && got[1] == "shop2/v1" || got[0] == "shop2/v1" && got[1] == "shop/v1") {
		t.Fatalf("quarantined = %v, want shop/v1 and shop2/v1", got)
	}
	if got, want := checkQuery(t, gw, `{ a { get { a } } gq { price } zz { get { a } } }`), `{"data":{"a":{"get":{"a":""}},"gq":{"price":5},"zz":{"get":{"a":""}}}}`; got != want {
		t.Fatalf("query: %s, want %s", got, want)
	}
}

// A build that fails without the changed slots too keeps the last
// good schema and quarantines nothing.
func TestQuarantine_BaseFailureKeepsSchema(t *testing.T) {
	gw := metricsGateway(t)
	if err := gw.AddProtoBytes("col.proto", []byte(checkGoodProto), To(checkConn{}), As("col")); err != nil {
		t.Fatal(err)
	}
	gw.Handler()
	fd, err := compileProtoBytes("colb.proto", []byte(checkBadProto), nil)
	if err != nil {
		t.Fatal(err)
	}
	// The bad slot is put in place without being marked changed, as
	// if it had been in the last good build.
	bad := poolKey{namespace: "colb", version: "v1"}
	gw.mu.Lock()
	s := &slot{key: bad, kind: slotKindProto, proto: &pool{file: fd}}
	gw.bakeSlotIRLocked(s)
	gw.slots[bad] = s
	gw.changedSlots = map[poolKey]bool{{namespace: "x", version: "v1"}: true}
	err = gw.assembleLocked()
	q := len(gw.quarantined)
	gw.mu.Unlock()
	if err == nil || q != 0 {
		t.Fatalf("assemble: err = %v, quarantined = %d; want an error and none", err, q)
	}
	if got, want := checkQuery(t, gw, `{ col { get { a } } }`), `{"data":{"col":{"get":{"a":""}}}}`; got != want {
		t.Fatalf("query: %s, want %s", got, want)
	}
}

// Control plane, standalone: the Register whose binding is
// quarantined fails and is rolled back, so the slot leaves and the
// quarantine clears; the gateway keeps serving.
func TestQuarantine_ControlPlane(t *testing.T) {
	gw := metricsGateway(t)
	gw.Handler()
	ctx := context.Background()
	if _, err := gw.ControlPlane().Register(ctx, &cpv1.RegisterRequest{
		Addr:     "127.0.0.1:1",
		Services: []*cpv1.ServiceBinding{{Namespace: "gq", Version: "v1", GraphqlEndpoint: quarGraphQLUpstream(t)}},
	}); err != nil {
		t.Fatal(err)
	}
	_, err := gw.ControlPlane().Register(ctx, &cpv1.RegisterRequest{
		Addr:     quarOpenAPIUpstream(t),
		Services: []*cpv1.ServiceBinding{{Namespace: "shop", Version: "v1", OpenapiSpec: []byte(quarShopSpec)}},
	})
	if err == nil || !strings.Contains(err.Error(), "quarantined") {
		t.Fatalf("Register shop: err = %v, want quarantined", err)
	}
	gw.mu.Lock()
	_, has := gw.slots[poolKey{namespace: "shop", version: "v1"}]
	gw.mu.Unlock()
	if has {
		t.Fatal("refused Register left its slot")
	}
	if got := quarantined(gw); len(got) != 0 {
		t.Fatalf("quarantined = %v after the rollback", got)
	}
	if _, err := gw.ControlPlane().Register(ctx, &cpv1.RegisterRequest{
		Addr:     "127.0.0.1:1",
		Services: []*cpv1.ServiceBinding{{Namespace: "other", Version: "v1", ProtoSource: []byte(checkOtherProto)}},
	}); err != nil {
		t.Fatalf("Register other: %v", err)
	}
	if got := rootFields(t, gw); got != "gq,other,ps" {
		t.Fatalf("root fields = %s, want gq,other,ps", got)
	}
}

// rootFields lists the Query fields of gw's schema, comma-separated.
func rootFields(t *testing.T, gw *Gateway) string {
	t.Helper()
	var out struct {
		Data struct {
			Schema struct {
				QueryType struct {
					Fields []struct{ Name string } `json:"fields"`
				} `json:"queryType"`
			} `json:"__schema"`
		} `json:"data"`
	}
	body := checkQuery(t, gw, `{ __schema { queryType { fields { name } } } }`)
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var names []string
	for _, f := range out.Data.Schema.QueryType.Fields {
		names = append(names, f.Name)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// Cluster: the clashing binding passes the check on A and reaches the
// registry; both reconcilers quarantine the same slot and keep
// serving, and a later registration on B takes effect on both.
func TestQuarantine_Cluster(t *testing.T) {
	resetSharedCluster(t)
	_, _ = getSharedCluster(t)
	a := newSharedClusterNode(t, testCluster.a)
	b := newSharedClusterNode(t, testCluster.b)
	waitForPeers(t, a.gw, b.gw)

	clusterRegisterOn(t, a, &cpv1.RegisterRequest{
		Addr:     "127.0.0.1:1",
		Services: []*cpv1.ServiceBinding{{Namespace: "gq", Version: "v1", GraphqlEndpoint: quarGraphQLUpstream(t)}},
	})
	for _, n := range []*clusterNode{a, b} {
		waitForSlotIR(t, n.gw, "gq", "v1")
	}
	clusterRegisterOn(t, a, &cpv1.RegisterRequest{
		Addr:     quarOpenAPIUpstream(t),
		Services: []*cpv1.ServiceBinding{{Namespace: "shop", Version: "v1", OpenapiSpec: []byte(quarShopSpec)}},
	})
	for _, n := range []*clusterNode{a, b} {
		waitForSlotIR(t, n.gw, "shop", "v1")
		deadline := time.Now().Add(10 * time.Second)
		for {
			got := quarantined(n.gw)
			if len(got) == 1 && got[0] == "shop/v1" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("node %s quarantined = %v, want [shop/v1]", n.cluster.NodeID, got)
			}
			time.Sleep(50 * time.Millisecond)
		}
		if got, want := checkQuery(t, n.gw, `{ gq { price } }`), `{"data":{"gq":{"price":5}}}`; got != want {
			t.Fatalf("node %s gq query: %s, want %s", n.cluster.NodeID, got, want)
		}
	}
	// The registry entry stays: quarantine is local state.
	keys, _ := a.gw.registryKV().Keys(context.Background())
	var kept bool
	for _, k := range keys {
		kept = kept || strings.HasPrefix(k, "pool.shop.")
	}
	if !kept {
		t.Fatal("quarantine removed the registry entry")
	}
	clusterRegisterOn(t, b, &cpv1.RegisterRequest{
		Addr:     "127.0.0.1:1",
		Services: []*cpv1.ServiceBinding{{Namespace: "other", Version: "v1", ProtoSource: []byte(checkOtherProto)}},
	})
	for _, n := range []*clusterNode{a, b} {
		waitForSlotIR(t, n.gw, "other", "v1")
		deadline := time.Now().Add(10 * time.Second)
		want := "gq,other,ps"
		for {
			got := rootFields(t, n.gw)
			if got == want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("node %s root fields: %s, want %s", n.cluster.NodeID, got, want)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}
