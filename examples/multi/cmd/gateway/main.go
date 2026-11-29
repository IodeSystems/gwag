// Gateway binary: serves GraphQL on :8080 and a control plane on :50090.
// Boots empty; services register themselves at runtime. Optionally
// embeds a NATS server and forms a cluster with peer gateways.
//
//	# single-node
//	$ go run ./cmd/gateway --nats-data /tmp/gw1
//
//	# 3-node, gateway 1 is the seed
//	$ go run ./cmd/gateway --nats-data /tmp/gw1 \
//	    --nats-listen :14222 --nats-cluster :14248
//	$ go run ./cmd/gateway --nats-data /tmp/gw2 \
//	    --nats-listen :14223 --nats-cluster :14249 \
//	    --http :8081 --control-plane :50091 --nats-peer localhost:14248
//	$ go run ./cmd/gateway --nats-data /tmp/gw3 \
//	    --nats-listen :14224 --nats-cluster :14250 \
//	    --http :8082 --control-plane :50092 --nats-peer localhost:14248
package main

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"net/http/httptest"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	gateway "github.com/iodesystems/gwag/v2/gw"
	"github.com/iodesystems/gwag/v2/gw/oidc"
	cpv1 "github.com/iodesystems/gwag/v2/gw/proto/controlplane/v1"
	gwui "github.com/iodesystems/gwag/v2/ui"
)

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// apiOrUI is the catch-all for the example mux: unmatched /api/*
// returns JSON 404 (so a typo in a client doesn't render the SPA);
// everything else is the embedded UI bundle, with index.html
// fallback for SPA routes.
func apiOrUI(uiFS http.Handler) http.HandlerFunc {
	ui := uiFS
	if ui == nil {
		ui = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "ui not embedded", http.StatusNotFound)
		})
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			esc := strings.ReplaceAll(r.URL.Path, `\`, `\\`)
			esc = strings.ReplaceAll(esc, `"`, `\"`)
			fmt.Fprintf(w, `{"error":"not found","path":"%s"}`, esc)
			return
		}
		ui.ServeHTTP(w, r)
	}
}

func main() {
	httpAddr := flag.String("http", ":8080", "GraphQL HTTP listen address")
	cpAddr := flag.String("control-plane", ":50090", "Control-plane gRPC listen address")
	cpMaxMsg := flag.Int("control-plane-max-msg-bytes", gateway.DefaultControlPlaneMaxMessageBytes, "Largest control plane message (a Register with its schemas) and largest schema of one binding, in bytes; gRPC alone allows 4 MiB")
	natsListen := flag.String("nats-listen", ":14222", "Embedded NATS client listen address")
	natsCluster := flag.String("nats-cluster", ":14248", "Embedded NATS cluster route listen address")
	natsData := flag.String("nats-data", "", "JetStream storage directory (required to enable cluster mode)")
	nodeName := flag.String("node-name", "", "Cluster node name (defaults to control-plane addr)")
	var natsPeers stringList
	flag.Var(&natsPeers, "nats-peer", "Cluster peer route, repeatable (e.g. localhost:14248)")
	tlsCert := flag.String("tls-cert", "", "Server cert (PEM); enables mTLS on cluster routes + outbound gRPC")
	tlsKey := flag.String("tls-key", "", "Server key (PEM); pair with --tls-cert")
	tlsCA := flag.String("tls-ca", "", "CA bundle (PEM) used to verify peer certs")
	clusterName := flag.String("nats-cluster-name", "", "NATS cluster identifier; empty defaults to \"gwag\". Set distinct values across deployments that must not federate.")
	maxInflight := flag.Int("max-inflight", gateway.DefaultBackpressure.MaxInflight, "Per-pool unary dispatch concurrency cap; 0 disables")
	maxStreams := flag.Int("max-streams", gateway.DefaultBackpressure.MaxStreams, "Per-pool subscription stream cap; 0 disables")
	maxStreamsTotal := flag.Int("max-streams-total", gateway.DefaultBackpressure.MaxStreamsTotal, "Gateway-wide subscription stream cap; 0 disables")
	shutdownDelay := flag.Duration("shutdown-delay", 5*time.Second, "Keep serving this long after /health flips to 503 on SIGTERM/SIGINT, so load balancers pull the node before the listener closes. Default 5s. Use 0 for an interactive run or with no load balancer in front. Otherwise use at least the LB probe interval x unhealthy threshold")
	shutdownTimeout := flag.Duration("shutdown-timeout", gateway.DefaultShutdownTimeout, "Bound for the stream drain and, separately, for in-flight HTTP requests on SIGTERM/SIGINT")
	maxWait := flag.Duration("max-wait", gateway.DefaultBackpressure.MaxWaitTime, "Per-dispatch wait budget; exceeded → backoff reject; 0 disables")
	upstreamTimeout := flag.Duration("upstream-timeout", 0, "Per-call timeout for unary upstream dispatch; 0 disables")
	verifyInterval := flag.Duration("verify-interval", 0, "Probe a verified (green) instance this often (docs/integrate.md); 0 → 30s")
	verifyRetry := flag.Duration("verify-retry", 0, "Probe an instance that is not green this often; 0 → min(verify-interval, 2s)")
	insecureSubscribe := flag.Bool("insecure-subscribe", false, "Disable HMAC verification on subscriptions (dev only)")
	subscribeSecret := flag.String("subscribe-secret", "", "Hex-encoded shared HMAC secret for subscription verification")
	subscribeSkew := flag.Duration("subscribe-skew", 0, "Accepted timestamp drift on subscribe HMACs; 0 → 5min default")
	signerSecret := flag.String("signer-secret", "", "Hex-encoded bearer for the gRPC SignSubscriptionToken RPC; admin token also works as fallback")
	environment := flag.String("environment", "", "Environment name this gateway belongs to (e.g. dev, staging, prod); a label shown by the admin API and UI")
	callerIDPublic := flag.Bool("caller-id-public", false, "Take the caller id from the X-Caller-Id header (gRPC: caller-id metadata). Forgeable; dev and demos only. Feeds usage edges and the dependency graph.")
	legacyNullArgs := flag.Bool("legacy-null-args", false, "Drop null arguments and null input-object fields before dispatch, as graphql-go v2 did")
	lossyInputs := flag.Bool("allow-lossy-coercion-of-inputs", false, "Accept lossy client variables for Int, Float and ID as graphql-go v2 did (2.5 -> 2, true -> 1 for Int). Default: rejected")
	pprofEnable := flag.Bool("pprof", false, "Expose net/http/pprof under /debug/pprof behind AdminMiddleware. Off by default — pprof leaks goroutine and heap state, never make it public.")
	publicServices := flag.String("public-services", "", "Admin readers without a token see these services: \"all\", or a comma-separated list of namespaces. Empty = only services that register with public=true. Admin visibility only; calls through the gateway are not affected.")
	adminDataDir := flag.String("admin-data-dir", "", "Directory under which the gateway persists its boot admin token (empty → in-memory only). Set this to a writable path so a worked example (e.g. cmd/mcp-demo) can read <dir>/admin-token without scraping logs. Implicitly set when --nats-data is.")
	declHook := flag.String("declarations-hook", "", "POST every external-dependent change to this URL. In a cluster the node that accepted the write sends it, once")
	declHookSecret := flag.String("declarations-hook-secret", "", "HMAC-SHA256 key for --declarations-hook (the string's bytes): X-Gwag-Signature over X-Gwag-Timestamp + \".\" + body")
	declHookMode := flag.String("declarations-hook-mode", "full", "--declarations-hook body: full (the whole set) or delta (one change)")
	declFile := flag.String("declarations-file", "", "Keep this file in step with the external dependents. Every node writes its own")
	declFileMode := flag.String("declarations-file-mode", "full", "--declarations-file content: full (the whole set as JSON, replaced atomically) or delta (one JSON line appended per change)")
	autoFinalize := flag.Bool("cluster-auto-finalize", false, "Raise the cluster feature level as soon as every live peer supports a higher one, instead of waiting for gwag ctl cluster finalize. Ends the rollback window without an operator step")
	clusterReplicas := flag.String("cluster-replicas", "odd", "JetStream KV replica policy: odd (largest odd <= min(peers,3); 2 peers stay at R1), auto (min(peers,3)), or a fixed integer 1..5 capped at live peers")
	ssoFlags := oidc.RegisterFlags(flag.CommandLine)
	genMode := flag.Bool("gen", false, "Build the static admin GraphQL schema and print SDL to stdout, then exit. No cluster, no listeners — the gateway is constructed in-process, the admin OpenAPI is self-ingested, and SchemaHandler renders the SDL the UI codegen consumes.")
	flag.Parse()

	if *genMode {
		emitSchemaSDL()
		return
	}

	replicaPolicy, err := gateway.ParseClusterReplicas(*clusterReplicas)
	if err != nil {
		log.Fatalf("--cluster-replicas: %v", err)
	}

	var mtls *tls.Config
	if *tlsCert != "" || *tlsKey != "" || *tlsCA != "" {
		c, err := gateway.LoadMTLSConfig(*tlsCert, *tlsKey, *tlsCA)
		if err != nil {
			log.Fatalf("tls: %v", err)
		}
		mtls = c
	}

	var cluster *gateway.Cluster
	if *natsData != "" {
		name := *nodeName
		if name == "" {
			name = "gw" + *cpAddr
		}
		c, err := gateway.StartCluster(gateway.ClusterOptions{
			NodeName:      name,
			ClientListen:  *natsListen,
			ClusterListen: *natsCluster,
			Peers:         natsPeers,
			DataDir:       *natsData,
			ClusterName:   *clusterName,
			TLS:           mtls,
		})
		if err != nil {
			log.Fatalf("start cluster: %v", err)
		}
		cluster = c
		log.Printf("nats client=%s cluster=%s data=%s peers=%v node=%s tls=%v",
			*natsListen, *natsCluster, *natsData, []string(natsPeers), c.NodeID, mtls != nil)
	}

	var gwOpts []gateway.Option
	if cluster != nil {
		gwOpts = append(gwOpts, gateway.WithCluster(cluster), gateway.WithClusterReplicas(replicaPolicy))
		if *autoFinalize {
			gwOpts = append(gwOpts, gateway.WithClusterAutoFinalize())
		}
	}
	if mtls != nil {
		gwOpts = append(gwOpts, gateway.WithTLS(mtls))
	}
	// Persist the admin token under whichever data dir the operator
	// configured. `--admin-data-dir` wins; `--nats-data` is the
	// historical default (one dir for everything cluster-mode needs).
	// Standalone gateways without either get a fresh in-memory token
	// each boot.
	tokenDir := *adminDataDir
	if tokenDir == "" {
		tokenDir = *natsData
	}
	if tokenDir != "" {
		gwOpts = append(gwOpts, gateway.WithAdminDataDir(tokenDir))
	}
	gwOpts = append(gwOpts, gateway.WithBackpressure(gateway.BackpressureOptions{
		MaxInflight:     *maxInflight,
		MaxStreams:      *maxStreams,
		MaxStreamsTotal: *maxStreamsTotal,
		MaxWaitTime:     *maxWait,
	}))

	if *upstreamTimeout > 0 {
		gwOpts = append(gwOpts, gateway.WithUpstreamTimeout(*upstreamTimeout))
	}
	gwOpts = append(gwOpts, gateway.WithVerification(gateway.VerifyOptions{Interval: *verifyInterval, Retry: *verifyRetry}))

	switch {
	case *insecureSubscribe:
		gwOpts = append(gwOpts, gateway.WithoutSubscriptionAuth())
	case *subscribeSecret != "":
		secret, err := hex.DecodeString(*subscribeSecret)
		if err != nil {
			log.Fatalf("subscribe-secret must be hex: %v", err)
		}
		gwOpts = append(gwOpts, gateway.WithSubscriptionAuth(gateway.SubscriptionAuthOptions{
			Secret:     secret,
			SkewWindow: *subscribeSkew,
		}))
	}
	if *signerSecret != "" {
		secret, err := hex.DecodeString(*signerSecret)
		if err != nil {
			log.Fatalf("signer-secret must be hex: %v", err)
		}
		gwOpts = append(gwOpts, gateway.WithSignerSecret(secret))
	}
	if *pprofEnable {
		gwOpts = append(gwOpts, gateway.WithPprof())
	}
	if *lossyInputs {
		gwOpts = append(gwOpts, gateway.WithLossyInputCoercion())
	}
	if *legacyNullArgs {
		gwOpts = append(gwOpts, gateway.WithLegacyNullArgs())
	}
	if *environment != "" {
		gwOpts = append(gwOpts, gateway.WithEnvironment(*environment))
	}
	if *callerIDPublic {
		gwOpts = append(gwOpts, gateway.WithCallerIDPublic())
	}
	if *publicServices != "" {
		gwOpts = append(gwOpts, gateway.WithPublicServices(strings.Split(*publicServices, ",")...))
	}
	if *declHook != "" {
		m, err := gateway.ParseDeclarationsSinkMode(*declHookMode)
		if err != nil {
			log.Fatalf("--declarations-hook-mode: %v", err)
		}
		gwOpts = append(gwOpts, gateway.WithDeclarationsHook(gateway.DeclarationsHookOptions{URL: *declHook, Secret: []byte(*declHookSecret), Mode: m}))
	}
	if *declFile != "" {
		m, err := gateway.ParseDeclarationsSinkMode(*declFileMode)
		if err != nil {
			log.Fatalf("--declarations-file-mode: %v", err)
		}
		gwOpts = append(gwOpts, gateway.WithDeclarationsFile(gateway.DeclarationsFileOptions{Path: *declFile, Mode: m}))
	}
	// Seed the MCP allowlist so /mcp exposes greeter + library + admin
	// out of the box. Operators retune at runtime via
	// /api/admin/mcp/{include,exclude,auto-include}.
	gwOpts = append(gwOpts, gateway.WithMCPInclude(
		"greeter.**",
		"library.**",
		"admin.**",
	))
	// Browser SSO for the admin UI (--sso-*, docs/admin-auth.md#sso).
	sso, err := ssoFlags.Build()
	if err != nil {
		log.Fatal(err)
	}
	if sso != nil {
		gwOpts = append(gwOpts, gateway.WithAdminSession(sso))
	}
	gwOpts = append(gwOpts, gateway.WithControlPlaneMaxMessageBytes(*cpMaxMsg))
	gw := gateway.New(gwOpts...)

	// ----------------------------------------------------------------
	// Worked-example injectors (plan §1, "InjectType / InjectPath /
	// InjectHeader"). Two of three flavors land here; the third —
	// hide-and-fill via InjectType[*authpb.Context] — lives in
	// examples/auth so the gateway here stays generic (no
	// service-specific proto imports).
	//
	// 1. Inspect-and-default for greeter.Hello.name. Hide(false) keeps
	//    `name` on the external schema; Nullable(true) flips it to
	//    optional. The resolver returns nil to pass through whatever
	//    the caller sent, or the source IP when they omitted it.
	//
	// 2. Header inject for X-Source-IP. Hide(true) (default) ignores
	//    any inbound value; the gateway stamps the header on every
	//    outbound dispatch (HTTP via OpenAPI; gRPC metadata for
	//    proto). The greeter logs incoming metadata so you can see it
	//    land.
	gw.Use(gateway.InjectPath("greeter.Hello.name", func(ctx context.Context, current any) (any, error) {
		if current != nil {
			return nil, nil // pass through caller's value
		}
		return clientIP(ctx), nil
	}, gateway.Hide(false), gateway.Nullable(true)))

	gw.Use(gateway.InjectHeader("X-Source-IP", func(ctx context.Context, _ *string) (string, error) {
		return clientIP(ctx), nil
	}))

	cpLis, err := net.Listen("tcp", *cpAddr)
	if err != nil {
		log.Fatalf("listen control plane: %v", err)
	}
	var grpcOpts []grpc.ServerOption
	if mtls != nil {
		grpcOpts = append(grpcOpts, grpc.Creds(credentials.NewTLS(mtls)))
	}
	// Mount GRPCUnknownHandler on the same gRPC server that hosts
	// ControlPlane — gw doc's recommended pattern. Any registered
	// service (proto / OpenAPI / GraphQL) becomes reachable as gRPC
	// at /<svc.FullName>/<method> via the IR-translation layer.
	grpcOpts = append(grpcOpts, gw.ControlPlaneServerOptions()...)
	grpcOpts = append(grpcOpts, grpc.UnknownServiceHandler(gw.GRPCUnknownHandler()))
	srv := grpc.NewServer(grpcOpts...)
	cpv1.RegisterControlPlaneServer(srv, gw.ControlPlane())

	// Dogfood: define admin routes via huma → emit OpenAPI →
	// self-ingest into the GraphQL surface. Same path any external
	// huma-defined service takes; the UI talks to /graphql only.
	adminMux, adminSpec, err := gw.AdminHumaRouter()
	if err != nil {
		log.Fatalf("admin huma router: %v", err)
	}
	go func() {
		log.Printf("control plane listening on %s", *cpAddr)
		if err := srv.Serve(cpLis); err != nil {
			log.Fatalf("control plane serve: %v", err)
		}
	}()

	// API routes live under /api/. The catch-all on / serves the
	// embedded UI (and falls back to its index.html for unknown paths
	// so client-side routing works), with an explicit JSON 404 for
	// unmatched /api/* so misroutes don't masquerade as the SPA. This
	// is the zdx-go convention.
	mux := http.NewServeMux()
	mux.Handle("/api/graphql", gw.Handler())
	// REST-shape ingress: any registered service becomes reachable as
	// HTTP/JSON. Proto services land at POST /<pkg>.<Service>/<method>;
	// OpenAPI services at their declared path/method. Mounted under
	// /api/ingress/ so it doesn't collide with the SPA catch-all on /.
	mux.Handle("/api/ingress/", http.StripPrefix("/api/ingress", gw.IngressHandler()))
	// The gRPC routes again, for Connect and gRPC-Web clients (browsers):
	// base URL http://host:8080/api/connect.
	mux.Handle("/api/connect/", http.StripPrefix("/api/connect", gw.ConnectHandler()))
	mux.Handle("/api/schema", gw.SchemaHandler()) // back-compat alias
	mux.Handle("/api/schema/graphql", gw.SchemaHandler())
	mux.Handle("/api/schema/proto", gw.SchemaProtoHandler())
	mux.Handle("/api/schema/openapi", gw.SchemaOpenAPIHandler())
	mux.Handle("/api/metrics", gw.MetricsHandler())
	mux.Handle("/api/health", gw.HealthHandler())
	// Bearer-gated by role: the admin token for every route, the dev
	// token for every read plus external-dependent edits; without a
	// token, the graph / status / services reads show public services
	// only (--public-services, ServiceBinding.public).
	mux.Handle("/api/admin/", http.StripPrefix("/api", gw.AdminMiddleware(adminMux)))
	// MCP Streamable HTTP transport at /mcp. MountMCP wraps the
	// handler in AdminMiddleware (bearer-gated) and registers at the
	// conventional path; the allowlist is seeded above via
	// WithMCPInclude and tunable at runtime via /api/admin/mcp/*.
	// See examples/multi/cmd/mcp-demo for a worked client.
	gw.MountMCP(mux)
	// /auth/login, /auth/callback, /auth/logout, /auth/whoami.
	if sso != nil {
		sso.Mount(mux, gw)
	}
	// /auth/session (gwag login --web); /auth/whoami and /auth/logout
	// too when SSO is off.
	gw.MountAdminSessions(mux)
	if pmux := gw.PprofMux(); pmux != nil {
		// Bearer-gated. pprof leaks goroutine + heap state; never serve it
		// without auth.
		mux.Handle("/debug/pprof/", gw.AdminMiddleware(pmux))
		log.Printf("pprof enabled at /debug/pprof (admin bearer required)")
	}
	mux.Handle("/", apiOrUI(gateway.UIHandler(gwui.FS())))
	if path := gw.AdminTokenPath(); path != "" {
		log.Printf("admin token = %s  (persisted to %s)", gw.AdminTokenHex(), path)
		log.Printf("dev token   = %s  (persisted to %s)", gw.DevTokenHex(), gw.DevTokenPath())
	} else {
		log.Printf("admin token = %s  (in-memory, regenerated on restart)", gw.AdminTokenHex())
		log.Printf("dev token   = %s  (in-memory, regenerated on restart)", gw.DevTokenHex())
	}

	// Self-ingest the huma admin OpenAPI so its operations become
	// GraphQL fields under namespace "admin". Note the base URL points
	// at /api so the OpenAPI dispatch path resolves to the gated mount.
	// AdminForwardHeaders carries the bearer and the SSO cookie (with
	// the Sec-Fetch-Site the CSRF check reads) to /api/admin/*.
	if err := gw.AddOpenAPIBytes(adminSpec,
		gateway.As("admin"),
		gateway.To("http://"+selfHost(*httpAddr)+"/api"),
		gateway.ForwardHeaders(gateway.AdminForwardHeaders...)); err != nil {
		log.Fatalf("self-ingest admin openapi: %v", err)
	}

	// Surface admin_events_watchServices in the Subscription type.
	// The gateway publishes ServiceChange events to NATS whenever its
	// registry mutates; UI clients (and any subscriber) see them in
	// real time. Cluster-less invocations still register the schema
	// fragment — runtime subscriptions return a clean error if no
	// broker resolves.
	if err := gw.AddAdminEvents(); err != nil {
		log.Fatalf("AddAdminEvents: %v", err)
	}
	log.Printf("graphql listening on %s", *httpAddr)
	err = gateway.ServeHTTP(gateway.NewHTTPServer(*httpAddr, mux), gw, gateway.ShutdownOptions{
		Delay:   *shutdownDelay,
		Timeout: *shutdownTimeout,
		Teardown: func() {
			srv.GracefulStop()
			cluster.Close()
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}

// clientIP returns the caller's IP for the worked-example injectors.
// Prefers the first hop in X-Forwarded-For (set by an upstream proxy
// you trust), then Forwarded.for=, then the raw RemoteAddr. Returns
// "" off the HTTP path. Trust the XFF chain only if your edge actually
// strips it from untrusted callers — this example reads it
// unconditionally because the demo runs locally.
func clientIP(ctx context.Context) string {
	r := gateway.HTTPRequestFromContext(ctx)
	if r == nil {
		return ""
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if i := strings.IndexByte(xff, ','); i >= 0 {
			return strings.TrimSpace(xff[:i])
		}
		return strings.TrimSpace(xff)
	}
	if v := r.Header.Get("X-Real-IP"); v != "" {
		return v
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// emitSchemaSDL is the --gen entry point. Constructs a fresh gateway
// in-process (no cluster, no listeners), self-ingests the admin
// huma-OpenAPI surface — same path the runtime gateway takes — and
// renders the resulting SDL via the existing SchemaHandler. Output
// goes to stdout so `pnpm run schema` can redirect it into
// schema.graphql without standing up a live process.
//
// Logs are routed to stderr so stdout stays clean for the SDL bytes
// the consumer will write to a file. The base URL passed to
// AddOpenAPIBytes is "http://localhost/api" — purely a placeholder
// since no dispatch happens in --gen mode, but a valid URL is
// required by the OpenAPI ingest.
func emitSchemaSDL() {
	log.SetOutput(os.Stderr)
	gw := gateway.New()
	defer gw.Close()
	_, adminSpec, err := gw.AdminHumaRouter()
	if err != nil {
		log.Fatalf("admin huma router: %v", err)
	}
	if err := gw.AddOpenAPIBytes(adminSpec,
		gateway.As("admin"),
		gateway.To("http://localhost/api")); err != nil {
		log.Fatalf("self-ingest admin openapi: %v", err)
	}
	if err := gw.AddAdminEvents(); err != nil {
		log.Fatalf("AddAdminEvents: %v", err)
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/schema/graphql", nil)
	gw.SchemaHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		log.Fatalf("schema render: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if _, err := os.Stdout.Write(rr.Body.Bytes()); err != nil {
		log.Fatalf("write stdout: %v", err)
	}
}

// selfHost turns a listen address (":8080", "127.0.0.1:8080") into one
// the gateway can dial.
func selfHost(addr string) string {
	if strings.HasPrefix(addr, ":") {
		return "localhost" + addr
	}
	return addr
}
