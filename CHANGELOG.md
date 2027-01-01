# Changelog

Notable changes to gwag, conventional-commits-derived but human-edited.
One section per release; `Unreleased` at the top while main moves.

The version contract is in [`docs/stability.md`](./docs/stability.md):
SemVer over the symbols marked `// Stability: stable`, additive
changes on MINOR, drops on MAJOR.

## Unreleased

### Changed
- Releases: development moves to `dev`; a release is cut as the branch `vX.Y.x`, tested as `vX.Y.Z-rc.N` tags (GitHub prereleases, image `:X.Y.Z-rc.N`, not `:latest`) and finalized on the rc's commit; `main` is the latest release. Each tag needs ci.yml to have passed on its commit. `checksums.txt` is signed with minisign (`checksums.txt.minisig`, trusted comment `gwag <version> checksums`, key `release/minisign.pub`). `:latest` moves only for the newest final. [`RELEASE.md`](./RELEASE.md).
- grpcgat: a binary (proto) request to a fast op is decoded straight into its args, as Connect JSON is since v2.14.2 (no dynamicpb message); anything it does not reproduce exactly falls back to `proto.Unmarshal`. Ops with a required field gain the most: binary 25-row create 389 → 254 allocs per call.

## v2.14.2 — 2026-12-28

Faster gRPC/Connect: required-field ops take the fast path, and Connect JSON requests to fast ops skip protojson.

### Changed
- gat fast path over gRPC/Connect: an op with a required field or parameter takes it too (it kept huma's pipeline). Connect point lookup about 41 → 17 µs, create about 220 → 100 µs (903 → 535 allocs). A required body property not sent is refused as huma's pipeline refuses it, over GraphQL as well ("expected required property … to be present").
- grpcgat: a Connect JSON request to a fast op is decoded straight into its args (no protojson, no dynamicpb message); anything it does not reproduce exactly falls back to protojson. Connect's JSON codec skips protojson's proto2 initialization check. Connect JSON create 903 → 240 allocs per call since v2.14.1.

## v2.14.1 — 2026-12-28

A fast-path fix: an empty query argument is read as not sent, as huma reads it.

### Fixed
- gat fast path (v2.14.0): an empty query argument was validated as a value, where huma reads it as not sent. A required query parameter sent as `""` reached the handler (huma refuses it, 422 "required query parameter is missing"), and `minLength` / `enum` refused an empty optional one huma lets through. A required query, header or cookie parameter not sent is refused as huma does on the non-pipeline paths too. The conformance suites gain empty-value, `minLength`, `enum` and `minimum` cases, run with the fast path on and off.

## v2.14.0 — 2026-12-27

Answers read alike over REST, GraphQL and gRPC (exact int64 and uint64, JSON values and enums over gRPC), checked by a new answer conformance suite. A fast path brings simple GraphQL calls back to about 70 µs, gated on the conformance suites. Opt-in proto3 presence for gRPC. Proto clients of a `uint64` field regenerate (see Changed).

### Added
- gat `Gateway.ProtoPresence(bool)` (experimental) and `irproto.RenderProtoFilesWith(svcs, irproto.RenderOptions{Presence: true})`: the rendered proto (`{prefix}/schema/proto`, the `grpcgat` ingress) marks every singular scalar and enum field of a synthesized message proto3 `optional`, so a gRPC client tells a field set to its zero value from one not set (a nullable 0, an enum's first value, a required field sent empty, a zero in an answer). Wire-compatible; generated client code changes (Go: pointer fields). Default off; proto-origin files are emitted as written.

### Changed
- OpenAPI ingest (`ir.IngestOpenAPI`, gwag and gat): an integer schema with `format: uint64`, or `minimum >= 0` and a `maximum` past int64, is unsigned 64-bit (`ir.ScalarUInt64`): a proto `uint64` field where it was `int64`. The GraphQL type stays `Long`, which now carries values up to 2^64-1 (a decimal string past int64). gat documents a Go `uint64` (and a 64-bit `uint`) with that `maximum`. Proto clients regenerate.
- gat: a GraphQL call to an op whose input has no `default` tag, header or cookie parameter, `[]byte` or `json.RawMessage`, type with `UnmarshalJSON` / `UnmarshalText` (`time.Time` included), `any`, integer narrower than 64 bits other than `int32`, unsigned integer or Resolver binds by gat's own rules again, not huma's pipeline (25-row create in process: about 280 µs back to 70 µs). Over gRPC only when the op also has no required field or parameter and no embedded struct; huma makes a body field without `omitempty` required, so most gRPC body ops keep the pipeline. The conformance suites run with it on and off. Docs: [`docs/gat.md`](./docs/gat.md).

### Fixed
- gat: an op registered on a `huma.Group` with an empty path (the group's prefix is its path) bound by gat's own rules on GraphQL and gRPC (no `default` tags, no header parameters); it runs huma's pipeline like every other op.
- gat: an integer answer above 2^53 (int64, a map value, a list item) came back rounded over GraphQL (the answer was decoded to float64). It is exact.
- gat: a `uint64` answer above 2^63-1 was a negative `Long` over GraphQL and a 500 over gRPC. It is exact on both.
- gat over gRPC: an answer with a JSON value (`json.RawMessage`, `any`) was a 500 (`invalid value for string field`); it is the value's JSON text, as on input. An enum answer was dropped (protojson discarded the unprefixed name); it is sent.
- Cluster: a replica raise that met a transient JetStream error (placement briefly seeing a peer offline, an unreadable evacuation record) is retried after 250 ms, doubling to 5 s, instead of at the next peer refresh (10 s), so buckets and event streams no longer sit below the policy that long.

## v2.13.0 — 2026-12-27

gat calls in process run huma's own request pipeline over GraphQL and gRPC, streams included, so they hand a handler what the same REST call does: `default` tags, header parameters, `UnmarshalJSON`, range checks. A conformance suite pins it. Also exact big integers, `uint32` as `Long`, and dependency bumps.

### Changed
- OpenAPI ingest (`ir.IngestOpenAPI`, gwag and gat): an integer schema whose `minimum` / `maximum` pass the int32 range renders as `Long`, not `Int`, whatever its `format`. GraphQL clients that declared such a variable as `Int` declare it `Long`.
- gat: a GraphQL or gRPC call to a `gat.Register`, `RegisterSSE` or `Subscribe` op runs huma's own request pipeline (parameter parsing, body decode, `default` tags, validation, Resolvers) on a request built from its arguments, instead of gat's copy of huma's rules. GraphQL and gRPC (`grpcgat`), streams included, now apply `default` tags, read header parameters from the inbound request (GraphQL request, WebSocket upgrade, gRPC metadata), decode `[]byte` from base64, run a field type's `UnmarshalJSON`, and refuse a value outside an integer type's range with a 422 (gRPC `invalid_argument`) where it was silently narrowed. A body-heavy call costs what huma's REST decode costs (25-row create in process: GraphQL about 68 µs to 280 µs, Connect about 75 µs to 200 µs). Docs: [`docs/gat.md`](./docs/gat.md).
- Dependency bumps. Go: grpc v1.86.0, mcp-go v1.10.0, nats-server v2.15.4, otel v1.48.0, go-oidc v3.22.0, kin-openapi v0.154.0, prometheus/common v0.75.0, x/net v0.65.0, x/crypto v0.62.0; `events/kafka` franz-go v1.22.5. `@gwag/registration`: @connectrpc/connect and connect-node 2.4.2. `gwag-events-schemaregistry`: httpx 0.29.0.

### Fixed
- gat: a GraphQL call bound an input body's embedded struct fields as zero values; they bind as over REST.
- gat: an integer GraphQL variable above 2^53 lost precision (variables decoded to float64); it reaches a Long exactly. Every other number decodes as before.
- gat: a `uint32` (and a 32-bit `uint`) field or parameter was typed GraphQL `Int` and refused values above 2^31-1. gat adds the type's true `maximum` to its schema, and it is a `Long`.

## v2.12.0 — 2026-12-27

A light gat core: gRPC moves to `gw/gat/grpcgat`, proto ingest to `gw/ir/irproto`, and OpenAPI reads through the stdlib model `gw/ir/oas` (kin-openapi only in `gw/ir/oaskin`), so `gw/gat` links 233 packages, not 408. Breaks stable symbols in a minor release (see Migration and `docs/stability.md`). Also settable WebSocket deadlines, an embedder-owned origin check and `StrictRegister`.

### Added
- gat WebSocket settings (experimental), for `{prefix}/graphql` and `{prefix}/_gat/subscribe`: `Gateway.WSInitTimeout(d)` (connection_init deadline, default 3s), `WSWriteTimeout(d)` (per write, default 5s), `WSOriginPatterns(patterns...)` (origins accepted besides Host), `WSSkipOriginCheck(bool)` (any origin, for an embedder that checks it first). Defaults unchanged. Docs: [`docs/gat.md`](./docs/gat.md#streams-sse-graphql-subscriptions-grpc-server-streams).
- gat `Gateway.StrictRegister(bool)` (experimental): `Register`, `RegisterSSE` or `Subscribe` after the schema is built panics, naming the operation, instead of serving REST only. Default off.
- `WithControlPlaneMaxMessageBytes(n)` / `--control-plane-max-msg-bytes` (`gwag up`, `gwag`, example gateway; default 64 MiB, `DefaultControlPlaneMaxMessageBytes`) and `Gateway.ControlPlaneServerOptions()` (experimental): the gRPC server that hosts the control plane accepts messages up to the limit instead of gRPC's 4 MiB, and `Register` refuses a schema above it with `InvalidArgument` naming both sizes. Docs: [`docs/operations.md`](./docs/operations.md#registration-size-limits).
- Cluster feature level 3 (`slot-log`): a replicated state machine decides which schema each slot has. The `GWAG_SLOTLOG` stream holds one entry per control plane `Register` (subjects `gwag.slotlog.e`, `gwag.slotlog.snap`); every node applies the entries in order and accepts or refuses each with the registration check against the slots accepted before it, so every node, a late joiner included, reaches the same verdicts. Schema bytes go to the `gwag-slot-schemas` object store (content-addressed, chunked); registry values name the object (`schema_ref`) and no longer carry the schema. A slot is served when the log accepted it and a live replica with the accepted hash is in the registry. Snapshots compact the log; unreferenced schema objects older than 10 minutes are deleted. This binary supports levels 0-3. Docs: [`docs/cluster.md`](./docs/cluster.md#feature-levels).
- `WithLossyInputCoercion()` / `--allow-lossy-coercion-of-inputs` (gwag up, gwag serve, flag-mode gwag, example gateway; gat `AllowLossyInputCoercion(bool)`), experimental: client variables for `Int`, `Float` and `ID` coerce as on graphql-go v2 (`2.5` → `2`, `true` → `1`). Default off. Docs: [`docs/operations.md`](./docs/operations.md#input-coercion-and-null-arguments).
- `WithLegacyNullArgs()` / `--legacy-null-args` (same commands; gat `LegacyNullArgs(bool)`, `ir.RuntimeOptions.LegacyNullArgs`, `ir.DropNullArgs`), experimental: null arguments and null input-object fields are dropped before dispatch, as on graphql-go v2. Default off.
- `gwag login --web [--context N] [--web-url URL] [--no-browser]` and `gwag service login --web` (experimental; the URL base is `--web-url`, else the login's `web_url`, else its endpoint; set `web_url` with `gwag use NAME --web-url URL` or `gwag login --web-url URL`, or for a service with `gwag service install --public-url URL`, which `gwag service login` copies into its context and `gwag service status` shows): sign the admin UI in a browser in with the CLI's bearer, no token paste, no SSO needed. Admin op `createAdminSessionCode` (`POST /admin/sessions/code`, dev or admin; the admin or dev token or a `gwo_` SSO bearer only: a session cookie or a credential the `AdminAuthorizer` delegate checks is refused, 403, because a cookie would freeze the delegate's per-request answer) mints a one-time code (256 bits, 60 s, single use cluster-wide, at most 64 waiting and 4 per subject) carrying the token's role; the CLI prints `http://HOST/#code=CODE`. Route `POST /auth/session` (`{code, replace}`, `Sec-Fetch-Site: same-origin`; 409 without `replace: true` when the request already carries a valid `gwag_session` cookie, the code not spent; a replaced session ends on the server) sets the `gwag_session` cookie, signed with the session key for its own purpose, with the role inside; subject `token:admin` / `token:dev`. A code minted with a `gwo_` bearer sets an SSO session cookie (email and groups), whose role the SSO rules give per request. Logout, the denylist and `revokeAdminSessions` apply. `Gateway.MountAdminSessions(mux)` registers the route, plus `GET /auth/whoami` and `POST /auth/logout` when SSO is off; `gateway.AdminSessionTTLer`, `gateway.DefaultAdminSessionTTL` (12h; `--sso-session-ttl` when SSO is on), `oidc.SSO.AdminSessionTTL`; `gateway.AdminSessionSecurer`, `oidc.SSO.AdminSessionSecure` (the cookie gets Secure by the SSO rule, an https redirect URL included, when SSO is on). `/auth/whoami` gains `"via": "token"`. `admin_auth_total` gains `ok_session_code`, `denied_session_code` and `denied_session_replace`. The admin UI asks before it redeems the code (it signs the browser in as whoever ran the command; a session it replaces is named), then shows the subject and a sign-out button. Docs: [`docs/admin-auth.md`](./docs/admin-auth.md#browser-sign-in-from-the-cli-gwag-login---web).
- `gwag service install|uninstall|start|stop|restart|status|logs|login`: run `gwag up` as a user service (systemd user unit `Type=notify` on Linux, LaunchAgent on macOS), with the data dir under `~/.local/share/gwag/NAME` and `login` writing a credentials context. The gateway sends sd_notify `READY=1` (listener up, `/health` serving) and `STOPPING=1` (drain) when `NOTIFY_SOCKET` is set. `make install` builds the UI and installs `gwag` (`PREFIX`, `DESTDIR`, atomic rename). `gwag service init|check|wait|schema` still work as aliases. Docs: [`docs/running.md`](./docs/running.md#run-as-a-service).
- Browser SSO for the admin UI and API (experimental), OpenID Connect authorization code flow with PKCE, state and nonce. New package `gw/oidc` (`New(Config)`, `SSO.Mount`, `Rule`, `ParseRule`, `RegisterFlags`; test provider `gw/oidc/oidctest`); go-oidc and x/oauth2 are not imported by `gw`. `gwag up` and the example gateway take `--sso-issuer`, `--sso-client-id`, `--sso-client-secret-env` (default `GWAG_SSO_CLIENT_SECRET`), `--sso-redirect-url`, `--sso-scopes`, `--sso-groups-claim`, `--sso-rule KIND:VALUE=ROLE` (email, domain, group; first match wins; no match refuses the sign-in), `--sso-allow-unverified-email`, `--sso-session-ttl` (12h). Routes `GET /auth/login`, `GET /auth/callback`, `POST /auth/logout` (ends that session on every node through a denylist), `GET /auth/whoami`. Session cookie `gwag_session` (HMAC-signed email, groups, issued, expiry, session id; HttpOnly, SameSite=Lax); the role is evaluated per request. Cookie-authenticated writes need `Sec-Fetch-Site: same-origin`, WebSocket upgrades an `Origin` naming the host. The admin UI shows "Sign in with SSO", the email and a sign-out button. Docs: [`docs/admin-auth.md`](./docs/admin-auth.md#sso).
- `gateway.WithAdminSession(AdminSessionAuthenticator)`, `AdminSession`, `AdminSessionRole` (`AdminSessionAdmin`, `AdminSessionDev`), `AdminForwardHeaders` (forward on the admin self-ingest), `Gateway.AdminSessionKey`, `AdminSessionNotBefore`, `RevokeAdminSessions` (cutoff = now + `AdminSessionRevokeSkew`, 30 s, for clock skew between nodes; sign-in for the subject refused until then), `AdminSessionsAll`, `DenyAdminSession` / `AdminSessionDenied` (logout denylist). `admin_auth_total` gains the outcomes `ok_session` and `denied_session_csrf`.
- `gwag login --sso [--no-browser]` (experimental): sign the CLI in through the gateway's SSO with a loopback redirect to `127.0.0.1` and save a bearer `gwo_...` in the login. Routes `GET /auth/cli` (`port`, `state`, `challenge`) and `POST /auth/cli/token` (`{code, verifier}` → `{token, email, role, expires_at}`); one-time codes last 60 s, single use cluster-wide. Flag `--sso-cli-token-ttl` (12h, capped by the session TTL). Role per request, revoked by `revokeAdminSessions`; `gwag logout` ends it on the gateway (`POST /auth/logout` with the bearer). `gateway.AdminSessionBearerPrefix`, `AdminSessionBearerAuthenticator`, `Gateway.PutAdminLoginCode`, `TakeAdminLoginCode`; `oidc.Config.CLITokenTTL`, `oidc.CLITokenResponse`, `oidc.DefaultCLITokenTTL`. `admin_auth_total` gains `ok_session_bearer` and `denied_session_bearer`.
- Admin op `revokeAdminSessions` (`POST /admin/sessions/revoke`, `{subject}`, `*` for everyone; admin): refuses the subject's sessions issued until now on every node.
- Cluster feature level 2 (`admin-sessions`): the KV bucket `gwag-admin-sessions` (no TTL) holds the session signing key and revocation cutoffs. This binary supports levels 0-2. Standalone: `<adminDataDir>/session-key` and `admin-sessions.json`.
- `gwag up` flags for replay verification (experimental). Blue: `--replay-verify-target URL` (green's verify URL), `--replay-verify-token-file FILE` (the bearer, read for every post, so green's system key can be written after blue starts and rotated without a restart; a missing file makes the post an `error` outcome), `--replay-verify-sample-rate F` (default 1). Green: `--replay-verify-endpoint` serves `POST /api/admin/replay/verify`. Before, replay verification needed a Go gateway. Docs: [`docs/cutover.md`](./docs/cutover.md#replay-verification).
- Upstream rate limits (experimental). ServiceOptions `RateLimit(rps, burst)` and `OperationRateLimit(op, rps, burst)`; admin ops `setRateLimit` (`PUT /admin/limits/rate`, `{service, operation, rps, burst}`), `deleteRateLimit` (`DELETE /admin/limits/rate`), `listLimits` (`GET /admin/limits`, dev); CLI `gwag limit set|delete|list`. A token bucket per (namespace, version, operation) scope; each node applies rps and burst divided by the live peer count, recomputed when it changes. Calls wait for a token up to the backpressure `MaxWaitTime`, then fail `ResourceExhausted` (HTTP 429 with `Retry-After`). Operator limits are in the new KV bucket `gwag-limits` and replace a code limit for the same scope. Applies to OpenAPI, downstream GraphQL, proto (dispatcher and gRPC ingress) and MCP upstreams. Docs: [`docs/quota.md`](./docs/quota.md).
- Upstream 429 pause: a service with a rate limit that answers HTTP 429 (or gRPC `ResourceExhausted` with `RetryInfo`) is paused on every node for its `Retry-After` (at most 1h; without one, `WithUpstream429Pause(d)`, default 1s). The pause travels on the NATS subject `gwag.upstream.pause`. Calls during it fail 429 with the remaining time. Services without a rate limit relay 429 as before.
- Built-in quotas per caller id (experimental): admin ops `setQuota` (`PUT /admin/limits/quota`, `{caller | default, service, operation, limit, per, units}`), `deleteQuota`; CLI `gwag quota set (--caller ID | --default) [--service ns[:vN]] [--op X] --limit N --per 1s|1m|1h|1d [--units]`, `delete`, `list`. Fixed windows up to 24h; windows under 1m split across the live nodes, longer ones counted in the new bucket `gwag-quota-counters` (flushed by compare and set). `WithQuota` (the delegate) replaces them. Refusals are `ResourceExhausted` with `Retry-After` to the window's end.
- Operation costs: ServiceOption `OperationCost(op, units)`, admin ops `setCost` / `deleteCost` (`PUT|DELETE /admin/limits/cost`), CLI `gwag cost set|delete|list`. Units count against `--units` quotas and in usage.
- Usage report (experimental): `WithUsage(UsageOptions{Retention, FlushInterval})` / `gwag up --usage [--usage-retention D]`. Per (UTC day, caller, namespace, version, operation): calls, units, rate-limit and quota refusals, upstream 429s, errors; cluster totals in the new bucket `gwag-usage` (max age the retention, default 35 days). Admin op `getUsage` (`GET /admin/usage?from=&to=&caller=&service=[&format=csv]`, dev); CLI `gwag usage [--csv]`.
- Upstream SLA metrics (default sink): `upstream_requests_total{namespace,version,method,code}` (upstream HTTP status or gRPC code per attempt sent), `upstream_ttfb_seconds`, `upstream_request_bytes`, `upstream_response_bytes`; and `limit_rejections_total{reason=rate_limit|quota|paused}`, `upstream_pauses_total{origin=local|peer}`, `rate_limit_wait_seconds`, `rate_limit_split_peers`. Docs: [`docs/operations.md`](./docs/operations.md#upstream-sla).
- The cluster state document (`exportClusterState` / `importClusterState`) carries `limits` (operator rate limits, quotas, costs); the import result counts them. The cutover freeze refuses limit, quota and cost writes.
- Instance verification (experimental). `ServiceBinding.verify` (field 14, `Verify {health_url, spec_url}`): the gateway routes to an instance only after the registered address accepts a connection, `health_url` answers 200 and the spec at `spec_url` equals the registered one (canonical form, deprecation marks ignored; GraphQL bindings are introspected again), and re-probes it (`WithVerification(VerifyOptions{Interval, Retry, Timeout, ProfileHosts, HTTPClient})`, default 30 s green, 2 s red, 5 s timeout). Probe URLs must be on the registered host; redirects are not followed. A binding not yet green is `WAITING` (old clients wait as for a missing dependency); one that was green and fails is reported `WAITING` and its replicas are not picked, while other instances of the line keep serving. `BindingStatus` gains `verification` (5, `VerificationState` UNSPECIFIED / PENDING / GREEN / RED) and `verify_reasons` (6); `InstanceStatus` gains `verification` (7), `verify_reasons` (8), `verified_unix_ms` (9). Registry KV values gain `verification`, `verify_reasons`, `verified_unix_ms`. Admin `GET /admin/services` instances and `GET /admin/graph` instances gain `verification` (`none`, `pending`, `green`, `red`) and `verifyReasons`; the admin UI node detail shows a Verified column. Metrics `service_verification{namespace,version,state}` and `service_verification_changes_total{namespace,version,from,to}` (default sink). Docs: [`docs/integrate.md`](./docs/integrate.md).
- Service profile (experimental): package `gw/profile` (`Profile`, `Load`, `Parse`, `Validate`, `Canonical`, `Resolve`, JSON Schema `profile.Schema`), the file `gwag.yaml` / `gwag.json` naming a service's provided versions (kind, spec file, spec URL, health URL, snapshot), depends and subscribes. `controlclient.LoadProfile(path, serviceAddr)` / `ServicesFromProfile`; `controlclient.Service` gains `HealthURL` and `SpecURL`; `controlclient.BindingStatus` gains `Verification` and `VerifyReasons`. `@gwag/registration` `loadProfile`, `healthUrl` / `specUrl`; `gwag_registration.load_profile`, `health_url` / `spec_url`.
- CLI `gwag service init` (writes the profile from spec files), `gwag service check [--profile] [--url] [--grpc-addr] [--well-known] [--gateway] [--json]` (exit 3 profile, 4 unreachable, 5 spec or served profile differs, 6 dependency missing on the gateway), `gwag service wait --service NS[:V] [--instance] [--green] [--any] [--timeout] [--json]` (exit 0 green, 3 not green, 4 no instance), `gwag service schema`.
- Pulled services (experimental): control-plane RPCs `AddServiceProfile`, `RemoveServiceProfile`, `ListServiceProfiles`; admin ops `addServiceProfile` (`POST /admin/services/profiles`), `removeServiceProfile` (`POST /admin/services/profiles/remove`), `listServiceProfiles` (`GET /admin/services/profiles`); CLI `gwag services add|remove --profile-url URL`, `gwag services profiles`. The gateway reads the profile served at `/.well-known/gwag.json` and the specs it names, registers the service itself (instance id `pull:<url>`) and verifies it like a pushed one. Profile URLs are stored in the new KV bucket `gwag-pulled-services` (no TTL; in memory standalone); in a cluster the live node with the lowest id holds the registration.
- Event stream mirror between clusters (experimental), the NATS part of a cutover. Blue: `ClusterOptions.MirrorListen` / `gwag up --mirror-listen ADDR` opens a NATS leafnode listener; a connection must carry a system key of blue (checked on connect, closed at its expiry, closed within 30 s of a revoke) and may use only the JetStream sourcing subjects (`$GWAG.MIRROR.API.>`, `$GWAG.MIRROR.DELIVER.>`, `$GWAG.MIRROR.INBOX.>`, `$JS.FC.>`, `$JSC.R.>`). Green: `ClusterOptions.MirrorFrom` + `MirrorKey` / `gwag up --mirror-from ADDR --mirror-key-file FILE` (or `GWAG_MIRROR_KEY`) connects to it; `ClusterOptions.MirrorTLS` / `--mirror-tls-cert`, `--mirror-tls-key`, `--mirror-tls-ca` for TLS. Admin ops on green (dev for status, admin or system key otherwise): `getClusterMirror` (`GET /admin/cluster/mirror`), `startClusterMirror` (`POST /admin/cluster/mirror`, `{from, streams}`), `stopClusterMirror` (`POST /admin/cluster/mirror/stop`, `{streams}`). Start adds a JetStream source to green's `EV_*` stream (creating it from blue's subject when missing); stop removes it and the stream stays. Status: per stream mirrored, blue and green last sequence and message count, lag. CLI `gwag cluster mirror [--from BLUE] [--channel NAME]... [--status] [--stop] --gateway GREEN`. Event stream config writes keep a stream's sources. Without the mirror options nothing changes on the client port. Docs: [`docs/cutover.md`](./docs/cutover.md#event-stream-mirror).
- `gwag schema snapshot check|update --spec FILE|URL --snapshot FILE [--format openapi|graphql|proto] [-I DIR] [--allow-breaking]`: compare a generated spec with a committed, frozen snapshot after normalizing both. `check` exits 0 equal, 3 additive only, 4 breaking, with a line diff and the `schema diff` classification (GraphQL; structural for OpenAPI and proto). `update` refuses breaking changes without `--allow-breaking`. Docs: [`docs/lifecycle.md`](./docs/lifecycle.md#frozen-spec-snapshots).
- Package `gw/contract`: `Run(t, handler, dir)` replays golden JSON request/response cases against an `http.Handler` (huma, gat GraphQL) ignoring key order, `-contract.update` rewrites goldens, `Record(baseURL, dir, cases)` records them from a live service. Docs: [`docs/contract-tests.md`](./docs/contract-tests.md).
- gat: several versions of one namespace in one process (experimental). `gat.RegisterHumaVersion(api, g, "vN", opts...)` ingests one huma API per version; `RegisterHuma` or `RegisterHTTP` then builds one schema: latest flat under the namespace, each version under `ns.vN`, older ones `@deprecated(reason: "vN is current")`, older types `ns_vN_T`, gRPC packages `ns.vN`. Options `gat.VersionNamespace(ns)`, `gat.VersionDeprecated(reason)`. `/schema/openapi` and `/schema/proto` take `?service=ns[:vN]` (gwag's selector) and `?version=vN`; a deprecated version has `deprecated: true` on its OpenAPI operations and the proto `deprecated` option on its file, services and methods. With several versions of a namespace, unfiltered `/schema/openapi` is `{ns: {vN: spec}}`. `Gateway.OpenAPISpec(version)` returns a version's huma spec for gwag's controlclient. `RegisterHuma` with one API is unchanged. Docs: [`docs/gat.md`](./docs/gat.md#several-versions-in-one-process).
- Switchover (experimental), the second part of a cutover to a separate cluster. Blue: `WithSwitchover(SwitchoverOptions{Target, Percent, Rules, StickyHeader, Client, Timeout, MaxBytes, Keep, LogEvery})` forwards a share of GraphQL POST JSON requests and WebSocket upgrades on `Handler()` to green's GraphQL endpoint with the client's headers and returns green's answer. `SwitchoverRule{OperationName, Header, HeaderValue, Percent, Exclude}`; sticky per client (caller id, else `StickyHeader`, else source address; `fnv32a(key) mod 100 < percent`, so raising the percent only moves clients to green). On a green failure (`connect`, `timeout`, `transport`, `status`, `bad_response`) blue serves the request, except a mutation that may have reached green, which gets a 502. Header `X-Gwag-Switchover` (`SwitchoverHeader`) marks forwarded requests. Admin ops `getSwitchover` (`GET /admin/switchover`, dev), `setSwitchover` (`PUT /admin/switchover`, admin), `clearSwitchover` (`DELETE /admin/switchover`, admin); in a cluster the setting is the `switchover` key of the `gwag-cluster` bucket. CLI `gwag cluster switchover [--percent N] [--rule SPEC]... [--target URL] [--clear] [--gateway URL]`; `gwag up --switchover`, `--switchover-target`, `--switchover-sticky-header`. Metrics `switchover_total{outcome=green|fallback|error|blue}`, `switchover_green_errors_total{reason}` (default sink). Docs: [`docs/cutover.md`](./docs/cutover.md#switchover).
- System keys (experimental): a cluster-to-cluster credential, `gws_<id>_<secret>`, minted with `gwag key create --system --ttl 30d [--note]` (admin op `createSystemKey`, `POST /admin/system-keys`, admin role). Stored, listed, expired and revoked like app keys (same `gwag-app-keys` bucket, record field `kind: "system"`; `listAppKeys` and `gwag key list` gain `kind`). It authorizes only `POST /admin/replay/verify`, `exportClusterState`, `importClusterState`, the event stream mirror ops and a leafnode connection to the mirror listener; every other admin route is 403, and the control plane, the Schema Registry and the admin delegates refuse or never see it. `POST /admin/replay/verify` now takes a system key or the admin role. `admin_auth_total` gains the role `system` and outcomes `ok_system_key`, `denied_system_key`, `forbidden_system_key`. Docs: [`docs/cutover.md`](./docs/cutover.md#system-keys).
- Cluster state copy for a cutover (experimental). `exportClusterState` (`GET /admin/cluster/state[?allowUnfrozen=true]`, admin or system key) returns one JSON document (`"v": 1`): stable and deprecated marks, app and system keys with their stored hashes, external dependents, and the Schema Registry with every context and its ids (default context included, control plane subject left out). `importClusterState` (`POST /admin/cluster/state`, `{state, overwrite, dryRun}`) applies it idempotently; with conflicts nothing is written unless `overwrite`; Schema Registry conflicts always refuse. CLI `gwag cluster export --gateway URL [--allow-unfrozen]` and `gwag cluster import --gateway URL [--overwrite] [--dry-run] FILE|-`. Registrations are not copied. Docs: [`docs/cutover.md`](./docs/cutover.md#state-copy).
- Cutover freeze (experimental): `freezeCluster` (`POST /admin/cluster/freeze`, `{ttl, note}`, default 10m, at most 24h), `unfreezeCluster` (`POST /admin/cluster/unfreeze`), `getClusterFreeze` (`GET /admin/cluster/freeze`); CLI `gwag cluster freeze [--ttl] [--note]` / `unfreeze`. The record is the key `freeze` of the `gwag-cluster` bucket (in memory standalone). While it holds, every node refuses retract stable, deprecate, undeprecate (admin and control plane: 409 / `FailedPrecondition`), app and system key create and revoke, external dependent writes, and Schema Registry REST writes (409, `error_code` 40903; a register of a schema the subject holds is still answered). Export refuses unless frozen.
- `gwag deploy`: `up` / `down` / `status` / `login` for Docker Compose and minikube, and `export --platform compose|k8s|minikube|ecs --out DIR` to write files only (Compose YAML, plain Kubernetes YAML, ECS Fargate CloudFormation JSON plus task definition JSON). `--replicas` takes 1 or an odd number of 3 or more; 2 and other even numbers warn. One node per replica with stable DNS for `--nats-peer`, a volume per node, `/api/health` readiness and an admin token held as a platform secret. Root `Dockerfile` (multi-stage, distroless, non-root, `/data` volume). `gwag up` gains `--admin-token-file` and reads `GWAG_ADMIN_TOKEN`; new `gwag probe [--live] URL`. Docs: [`docs/deploy.md`](./docs/deploy.md).
- Replay verification (experimental), the first part of a cutover to a separate cluster. Blue: `WithReplayVerify(ReplayVerifyOptions{Target, Token, Match, SampleRate, QueueSize, Workers, MaxBytes, MaxLegs, Keep, LogEvery, Redact})` records a sample of GraphQL POST JSON requests to `Handler()` with every upstream call (gRPC, OpenAPI, downstream GraphQL, MCP, in-process proto handlers) and posts the recording to green off the client path (bounded queue; drop and count when full). Green: `WithReplayVerifyEndpoint()` serves `POST /admin/replay/verify` (admin role) on `AdminHumaRouter`; `Gateway.ReplayVerify` runs the request with every upstream call answered from the recording (no upstream is called) and returns per-leg request diffs and the client response diff. Metric `replay_verify_total{outcome=match|diff|unverifiable|dropped|error}` (default sink); admin op `listReplayDiffs` (`GET /admin/replay/diffs`, admin role). Types `ReplayExchange`, `ReplayLeg`, `ReplayMessage`, `ReplayResult`, `ReplayLegResult`, `ReplayDiff`, `ReplayMatch`. Docs: [`docs/cutover.md`](./docs/cutover.md).
- Shadow check at Register. With the Schema Registry on, the gateway compares each `(gwag.ps.v1.shadow)` message of a service registering through the control plane with the subject it names in the gateway's own registry (context named by the option's `registry`, else any other non-default context). A difference is a warning, never a rejection: gateway log, metric `shadow_check_total{outcome=match|mismatch|not_found|error}` (default sink), `RegisterResponse.warnings` (field 4), `ServiceInfo.warnings` (field 11; `GET /admin/services` `warnings`, `gwag services list`). Runs at Register only. `events/schemaregistry`: `Shadow`, `ShadowOf`, `ShadowTarget`, `SubjectPath`, `CheckShadow` (the code behind `gwag schema check`). Docs: [`docs/events-kafka.md`](./docs/events-kafka.md#check-at-register).
- Cluster feature levels (experimental). Each binary supports a range of levels (this one 0-2) and publishes it, with its version, in its peers entry; the cluster's active level is in the new KV bucket `gwag-cluster` (key `level`, no TTL, replicated like the other buckets). A change to shared state that older nodes cannot handle is gated on the active level: the new binary reads both formats and writes the old one until an operator raises the level. A new cluster starts at the highest level; a node joining nodes without level support starts at 0. A node whose range does not contain the active level does not start cluster tracking and answers health 503 `"status":"incompatible"` with `"error"`. Level 1 turns subject delete markers on for `gwag-registry` and `gwag-peers`. `Gateway.ClusterLevel()`. Docs: [`docs/cluster.md`](./docs/cluster.md#feature-levels).
- Control-plane RPC `FinalizeCluster(FinalizeClusterRequest {level, dry_run})` → `FinalizeClusterResponse {previous_level, active_level, blockers}`: raises the active level; `FailedPrecondition` while a live peer cannot run at it (a dry run returns the blockers instead). The level never goes down. Admin op `finalizeCluster` (`POST /admin/cluster/finalize`, body `{level, dryRun}`, 409 when blocked). CLI `gwag cluster finalize [--level N] [--dry-run]`. `WithClusterAutoFinalize()` / `--cluster-auto-finalize` (`gwag up`, example gateway; off by default) raise it as soon as every live peer supports a higher level.
- Control-plane RPC `EvacuatePeer(EvacuatePeerRequest {node_id, check_only, leave})` → `EvacuatePeerResponse {name, remaining, done, left}`: moves every JetStream stream replica off a live peer (NATS `$JS.API.SERVER.EVACUATE`); `remaining` lists streams still on it or not current; with `leave`, a peer that holds no replica also leaves the JetStream meta group (its JetStream turns off). Admin op `evacuatePeer` (`POST /admin/peers/{nodeId}/evacuate`, body `{checkOnly, leave}`). CLI `gwag peer evacuate NODE_ID [--check] [--leave] [--wait 2m]`.
- `Peer` gains `version` (4), `min_level` (5), `max_level` (6); `ListPeersResponse` gains `active_level` (2), `meta_leader` (3), `meta_size` (4), `meta_offline` (5), the JetStream meta group as the answering node sees it; `ForgetPeerResponse` gains `meta_removed` (3). The same fields on `GET /admin/peers` (`version`, `minLevel`, `maxLevel`, `activeLevel`, `metaLeader`, `metaSize`, `metaOffline`) and `forgetPeer` (`metaRemoved`), in `gwag peer list` (LEVELS, VERSION columns, level and meta lines) and the admin UI peers page. Metric `cluster_feature_level{kind=active|min|max}` (cluster nodes, default sink). Health body gains `cluster_level` on cluster nodes.
- Schema Registry: the control plane's schema (`gw/proto/controlplane/v1/control.proto`) is a default subject, `gateway.controlplane.v1.ControlPlane` (`gateway.ControlPlaneSubject`), registered when the registry starts, in the default context. A service generates its registration client from `GET /schema-registry/subjects/gateway.controlplane.v1.ControlPlane/versions/latest`.
- `ts/registration` (`@gwag/registration`, private, not published) and `py/gwag-registration` (uv project, `gwag_registration`, not published) (experimental): registration clients for TypeScript (`@connectrpc/connect-node`) and Python (`grpclib`). `register()` announces, waits for the gateway's ok, heartbeats at TTL/3, registers again when evicted, fails over between gateway addresses and deregisters on close or signal; an application key goes out as `authorization: Bearer <key>` metadata. Stubs are generated from `control.proto` and drift-checked by `examples/events/check.sh`. Docs: [`docs/registration-clients.md`](./docs/registration-clients.md).
- Schema Registry served by gwag (experimental). `WithSchemaRegistry(SchemaRegistryOptions{Strategy, Topics, Writes})` and `Gateway.SchemaRegistryHandler()`; `gwag up` / `gwag serve` flags `--schema-registry` (off by default, mounts `/schema-registry`), `--schema-registry-writes`, `--schema-registry-strategy`, `--schema-registry-topic`. Confluent REST routes under the mount: `/schemas/types`, `/schemas/ids/{id}[/schema|/versions|/subjects]`, `/subjects[/{s}[/versions[/{v}[/schema|/referencedby]]]]`, `POST /subjects/{s}` (lookup), `POST /subjects/{s}/versions` (writes only), `/config[/{s}]`, `/mode[/{s}]`, `POST /compatibility/subjects/{s}/versions[/{v}]`, `/contexts`, every route under `/contexts/{context}/`, and `POST /contexts/{context}/gwag/import` (admin token). Reads are open; writes need `--schema-registry-writes` and the admin token (basic-auth password or bearer). Named channels of proto slots register as subjects. Cluster state in the new JetStream KV bucket `gwag-schemas`, under the cluster replica policy. Docs: [`docs/schema-registry.md`](./docs/schema-registry.md).
- `gwag schema import --from URL --into CONTEXT [--to URL] [--subject S]... [--include-deleted] [--dry-run]`: copies a Schema Registry into a context of gwag's, keeping ids and versions.
- Schema Registry contexts, as Confluent serves them: each context (`.corp`) is its own id space with its own subjects, versions and compatibility levels. `GET /contexts`, `/contexts/{context}/<route>`, qualified subjects (`:.corp:s`) in every route and in answers, `GET /subjects` listing every context, `?subject=` on `/schemas/ids/{id}` and root reads of a subject only another context holds picking that context, context-level config (`/contexts/.corp/config`, `/config/:.corp:`). KV keys of another context sit under `ctx.<base64 name>.` in `gwag-schemas`; default-context keys are unchanged. Docs: [`docs/schema-registry.md`](./docs/schema-registry.md#contexts), [`docs/events-kafka.md`](./docs/events-kafka.md#one-id-space-per-producer).
- Serdes: a registry per channel, for channels another system produces: Go `schemaregistry.ChannelClient(key, client)`, TypeScript `channelClients`, Python `channel_clients`. An empty key or missing client fails construction with `schema registry: channel client for channel "KEY": want a channel key and a client` in all three.
- `events/schemaregistry`: `Client.Subjects`, `Versions`, `Version` (with `deleted`), `Config`; `CompareShared` (fields both messages declare). `srtest` serves `GET /subjects/{s}/versions` and `GET /config`.
- `examples/events/sr-replace.sh`: gwag in place of a Confluent registry, checked with the gwag serdes and Confluent's Python and Java deserializers. The `srinterop` examples take a produce mode (`lookup`, `latest`).
- Named event channels. `gwag.ps.v1.ChannelBinding.name` (field 2) names a channel; its key is `<proto package>.<name>`. Messages of one file that share a name and pattern form a union channel. Patterns may name segments (`events.orders.{orderId}`), matched like `*` everywhere (bindings, `WithChannelAuth`, `ps_sub`). One name with two patterns, one pattern with two names, a name without a pattern, a malformed `{...}` segment, or a channel key another slot claims rejects the registration. Docs: [`docs/pubsub.md`](./docs/pubsub.md#named-channels).
- Typed events on named channels: binary proto body with NATS headers `Gwag-Type` (message full name), `Gwag-Channel` (channel key) and `Nats-Msg-Id` (constants `EventHeaderType`, `EventHeaderChannel`, `EventHeaderMsgID`). `ps_sub` delivers them as an `Event` with the protojson payload and `payloadType`; unknown types and bad bodies are dropped and counted in `pubsub_typed_skipped_total{reason}`. `ps.pub` on a named channel takes JSON plus the new `PubRequest.payload_type` (field 5, GraphQL arg `payload_type`; required on a union) and publishes a typed event with a random message id.
- Cluster: one JetStream stream per named channel, `EV_<package>_<name>` (subject = the pattern, named segments as `*`; file storage; limits retention; 2-minute duplicates window; replicas from `WithClusterReplicas`). `WithEventStreamMaxAge(d)` sets its max age (default 7 days). Streams are created or updated when a declaring slot registers and are never deleted by the gateway.
- `ServiceBinding.subscribes` (field 13, `Subscription {channel, group}`) and `controlclient.Service.Subscribes` (`controlclient.Subscription`): the channels a binding listens on. Each resolves to the line that declares the channel and counts like a `depends` entry in the start gate, the cycle check, the sunset rule and `dependency_unmet`. Stored on the slot and replicated with the manifest; reported in `ServiceInfo.subscribes` (field 10) and `GET /admin/services` `subscribes`. `DependencyStatus` gains `channel` / `group` (fields 4, 5; also on admin `depends` entries and `controlclient.DependencyStatus`).
- `GET /admin/graph` `desiredEdges[]` gain `edgeKind` (`rpc` | `channel`), `channel` and `group`. `GET /admin/bindings` rows gain `name`, `channel` and `stream`; `pattern` is shown as declared.
- gat: `Header` and the optional `HeaderBus` interface (`PublishMsg` / `SubscribeMsg`), implemented by `LocalBus` and `gatnats.Bus`. Existing `Bus` implementations are unchanged.
- `gwag gen --lang go|ts|python [--out DIR] [-I DIR]... [--opt K=V]... [--grpc] [--module-dir DIR] FILE.proto...` (experimental): runs the project-pinned base generator (`go tool protoc-gen-go`, `node_modules/.bin/protoc-gen-es`, `uv run --locked protoc-gen-python_betterproto2`; never from `PATH`) and writes typed event code for each named channel. `gw/proto/ps/v1/options.proto` and `gwag/ps/v1/options.proto` are built in. Guide: [`docs/events.md`](./docs/events.md).
- `github.com/iodesystems/gwag/v2/events` (experimental): runtime for generated Go event code. `Backend` interface, consumer groups, redelivery with backoff, dead letters on `gwag.dlq.<stream>`, `Bus.Subscriptions()` for `controlclient` `Subscribes`. Backends `events/jetstream` and `events/memory`; `events/eventstest` is the shared backend suite. Generated Go: `<file>.events.go` with `Bus`, `Publish<Channel>` / `On<Channel>`, `<Channel>Subject`, per-case oneof handlers and a sealed `<Channel>Event` for unions.
- `ts/events` (`@gwag/events`, private, not published): TypeScript runtime for generated event code. JetStream backend that matches the Go one on the wire, memory backend, backend suite. Generated `<file>_events.ts` has a `<File>Bus` class. `--opt events_import=MODULE` names the runtime module.
- `py/gwag-events` (uv project, import `gwag_events`, not published): Python runtime for generated event code. JetStream (`nats-py`) and memory backends that match the Go ones on the wire. Generated `<pkg>/<file>_events.py` has an asyncio `<File>Bus`; it and the runtime pass `mypy --strict`.
- Event examples in `examples/events/`: Go, TypeScript and Python on JetStream; Kafka backends `go-kafka` (own module), `ts-kafka` (kafkajs) and `py-kafka` (aiokafka); Go-TypeScript (`interop.sh`) and Go-Python interop checks; `check.sh` regenerates and fails on drift.
- Root `go.mod` gains `tool google.golang.org/protobuf/cmd/protoc-gen-go` (no new module).
- Admin roles. A second bearer, the dev token, generated and persisted like the admin token (`<adminDataDir>/dev-token`, logged at boot as `dev token = …`; `WithDevToken`, `Gateway.DevToken` / `DevTokenHex` / `DevTokenPath` / `RotateDevToken`). It reads every admin route and edits external dependents (`PUT` / `DELETE /admin/external-dependents/{id}`); every other write needs the admin token (403 for dev). New admin ops `whoami` (`GET /admin/whoami` → `{role: anonymous|dev|admin}`) and `rotateDevToken` (`POST /admin/dev-token/rotate`, admin only, 409 when pinned with `WithDevToken`). Role per op: [`docs/admin-auth.md`](./docs/admin-auth.md).
- Public services: `ServiceBinding.public` (field 12) and `ServiceInfo.public` (field 9); `controlclient.Service.Public`; the `AsPublic()` ServiceOption for boot-time `Add*`; `WithPublicServices("all" | namespaces...)` and `--public-services` (`gwag up`, example gateway). Stored on the slot manifest and replicated in the registry KV like `owner`. `GET /admin/services` and `GET /admin/graph` nodes gain `public`. Admin visibility only; dispatch is unchanged.
- `AdminAuthorizer`: `AuthorizeResponse.subject` (field 4, optional, additive): who the delegate authenticated; recorded with the role as the identity behind external-dependent writes. `AuthorizeResponse.role` (field 3, enum `AdminRole` `UNSPECIFIED` / `ADMIN` / `DEV`). Unset means admin, so delegates written before roles keep their behaviour. The delegate is now also consulted for a read that presents a bearer.
- `admin_auth_total` gains a `role` label (`admin`, `dev`, `anonymous`) and the outcome `forbidden_role`. Custom `Metrics` sinks get it by also implementing `RecordAdminAuthRole(method, outcome, role string)`; others keep `RecordAdminAuth`.
- Admin UI: sign-in takes either token and shows the role (Admin / Dev chip); controls the role cannot use are disabled with a tooltip; the no-token banner explains the public-only view.
- Graceful HTTP shutdown in every long-running mode (`gwag`, `gwag up`, `gwag serve` full and lite paths, example gateway). On SIGTERM/SIGINT: `Drain` (health 503, WebSockets cancelled), `--shutdown-delay`, `http.Server.Shutdown` (waits for in-flight requests, bounded by `--shutdown-timeout`), gRPC `GracefulStop`, `Cluster.Close()`. A second signal exits at once. New flags `--shutdown-delay` (default `5s`) and `--shutdown-timeout` (default `30s`). New library helpers `gateway.NewHTTPServer` (`ReadHeaderTimeout` 10s, `IdleTimeout` 120s, no read/write timeout) and `gateway.ServeHTTP` / `gateway.ShutdownOptions` (experimental). Before this, in-flight unary requests were cut when the process exited.
- Prometheus gateway metrics (default sink only; `go_api_gateway_` / `WithMetricPrefix` prefix): `requests_in_progress{ingress}`, `request_size_bytes{ingress}` and `response_size_bytes{ingress}` (counted as bytes flow); `requests_rejected_total{ingress,reason}`; `graphql_errors_total{kind=parse|validate|execution}` and `graphql_partial_responses_total`; `upstream_retries_total{namespace,version,reason}`, `upstream_timeouts_total{namespace,version}`, `replica_ejections_total{namespace,version,replica}`, `replicas_ejected{namespace,version}`; `schema_rebuilds_total{result}`, `schema_rebuild_duration_seconds`, `schema_build_failures_total`, `registrations_total{kind,outcome}`, `registered_services{kind}`, `cluster_peers`; `build_info{version,go_version}`. New ingress label values: `connect`, `mcp`, `graphql_ws`. `docs/operations.md` lists every exported metric.
- Prometheus service-lifecycle metrics on `/metrics` (default sink only, per-node): `service_instances{namespace,version,state}`, `service_drain_instances{namespace,version,drain_state}`, `start_gate_transitions_total{namespace,version,from,to}`, `dependency_unmet{consumer_kind,consumer_namespace,consumer_version,provider}` (`consumer_kind`: `service` or `external`), `line_sunsetable{namespace,version}` (admin graph rule, 1h window) and `drain_requests_total{outcome}`, under the usual `go_api_gateway_` / `WithMetricPrefix` prefix. Gauges are computed at scrape time; series go away with their instance or line.
- gat: a failed huma input check (constraint or Resolver) reaches GraphQL with `extensions.fields: [{path, message}]` next to `status` / `code`, one entry per huma `ErrorDetail`. `path` is in GraphQL argument terms: `body.name` (the body arg is `body`), a bare `limit` for a query / path / header / cookie param, list indexes as dot segments (`body.items.1.name`). Errors without details carry no `fields`.
- Admin op `usageEdges` (`GET /admin/services/usage?window=1m|1h|24h&namespace=&version=`): active dependencies by method for every service. One edge per (caller, namespace, version, method) with count, okCount and lastSeenUnixMs, plus a per-(namespace, version) rollup that lists registered services with no traffic. Per-node, in-memory; caller identity comes from `WithCallerIDExtractor` / `WithCallerHeaders`.
- Control plane: service manifest fields on `ServiceBinding`: `depends` (field 10, `repeated Dependency {service, lines}`, the provider namespaces and lines a binding calls) and `owner` (field 11, `Owner {team, contact}`). Optional; a Register without them works as before. Stored on the (namespace, version) slot, replicated through the registry KV, and reported in `ServiceInfo.depends` / `ServiceInfo.owner` (fields 6, 7). The latest registration on a slot is the one reported. A `depends` entry with an empty service, no lines, a line that is not `vN` / `unstable`, or a repeated service rejects the Register.
- `controlclient.Service.Depends` / `.Owner` (`controlclient.Dependency`, `controlclient.Owner`) send the manifest from `SelfRegister`.
- `WithEnvironment(name)` and `--environment` (`gwag`, `gwag up`, example gateway): a label naming the environment (cluster) the gateway belongs to. Reported in `ListServicesResponse.environment` (field 4) and `gwag services list`. It does not change routing or the NATS cluster name.
- Admin API `GET /admin/services` (GraphQL `admin.listServices`): `environment` on the response, and `depends: [{service, lines}]` (never null) and `owner: {team, contact}` (omitted when not declared) on each service.
- Control plane start gate: `RegisterResponse.bindings` (field 3) and `HeartbeatResponse.bindings` (field 2) report, per binding in request order, a `BindingStatus {namespace, version, state, depends}`. `state` is `InstanceState` `READY`, `WAITING` (a dependency has no ready instance on any accepted line) or `DEGRADED` (was ready, a dependency is gone since; it keeps serving). Each `DependencyStatus {service, lines, present_lines}` names the accepted lines that have a ready instance now, so the service can pick the line to call. An empty list (older gateway) means ready.
- `ServiceInfo.instances` (field 8, `InstanceStatus {replica_id, registration_id, instance_id, addr, state, depends}`): every control-plane-registered instance with its start-gate state, waiting ones included. Admin API `GET /admin/services` carries it as `instances: [{replicaId, registrationId, instanceId, addr, state: ready|waiting|degraded, depends: [{service, lines, presentLines}]}]` (never null).
- A Register whose `depends` close a cycle in the (service, line) graph, counting every accepted line and every known instance across the cluster, is refused with `FailedPrecondition` and the cycle in the message (`greeter/v1 -> library/v1 -> greeter/v1`).
- `controlclient`: `Registration.Bindings()` (`[]BindingStatus {Namespace, Version, State, Depends []DependencyStatus}`), `Registration.PresentLines(service)` (lines of a dependency with a ready instance, for picking the client line), `State` (`StateReady` / `StateWaiting` / `StateDegraded`), and `Options.ReadyPollInterval` (default 1s).
- Per-instance drain. Control-plane RPC `DrainInstance(DrainInstanceRequest {instance, cancel})` → `DrainInstanceResponse {registration_id, instance_id, state, reasons, inflight, lines}` with enum `DrainState` (`SERVING`, `DRAINING`, `BLOCKED`, `SAFE_TO_STOP`). `instance` is a registration_id, or an instance_id carried by one registration. The gateway stops routing new requests to every line of that registration and reports `SAFE_TO_STOP` when nothing is in flight to it. It holds the drain as `BLOCKED` (routing continues, `reasons` names each dependent and its lines) while some dependent whose `depends` accept a line of the instance would have no accepted line with another ready instance. Idempotent: call again to poll; `cancel` withdraws it. Cluster: the request is stored in the new `gwag-drain` KV bucket and applies on every node; `SAFE_TO_STOP` needs routing stopped and 0 in flight on every live node. Drain and the start gate count the same ready set: a draining instance does not satisfy a dependent's gate, and a WAITING instance is not cover.
- Admin ops `drainInstance` (`POST /admin/instances/{instance}/drain`, body `{cancel}`) and `listInstances` (`GET /admin/instances`): each instance as `{registrationId, instanceId, addr, state, reasons, inflight, lines}`, `state` one of `serving`, `draining`, `blocked`, `safe_to_stop`. `GET /admin/services` gains `drains` (never null) per service: the instances on that line with a drain requested.
- `gwag drain INSTANCE [--wait] [--timeout 5m] [--cancel]` and `gwag drain --list`: drain one instance through `DrainInstance`; `--wait` exits 0 at `safe_to_stop`, 1 at the timeout.
- `controlclient.Registration.Drain(ctx)`: drain this registration and wait for `safe_to_stop`. `Options.DrainOnSIGTERM` (off by default) catches SIGTERM, drains (at most `Options.DrainTimeout`, default 60s), deregisters, then calls `Options.OnDrained` or re-raises SIGTERM. `Options.DrainPollInterval` sets the poll rate (default 500ms). `Registration.Close` is now safe to call more than once.
- Admin op `dependencyGraph` (`GET /admin/graph?window=1m|1h|24h`, default 1h): the dependency graph in one read. `nodes` (one per (namespace, line): `kind`, `owner`, `replicaCount`, ready / waiting / degraded / draining counts, `trafficCount` in the window, `sunsetable` + `sunsetReason`, `instances` with drain state), `desiredEdges` (declared depends: consumer line → provider namespace, `lines`, `presentLines`, `met`), `activeEdges` (observed traffic: `caller` mapped to `consumerNamespace` / `consumerVersion` when it names a registered namespace or `ns/line`, `count`, `methods`). A line is `sunsetable` when every dependent that accepts it also accepts another line with a ready instance and it had no traffic in the window; the only line of a namespace is never `sunsetable`. Also `environment`, `window`, `scope: "node"` (usage is this node's only) and `callerSource` (`header` = forgeable, `extractor`, `none`).
- External dependents: consumers the gateway cannot see (an API customer, a partner integration, an app release) that pin lines. Admin ops `listExternalDependents` (`GET /admin/external-dependents`), `putExternalDependent` (`PUT /admin/external-dependents/{id}`, body `{name, kind: customer|partner|app|other, owner: {team, contact}, depends: [{service, lines}], note, reviewAt}`, `reviewAt` required, returns `{externalDependent, warnings}`), `reviewExternalDependent` (`POST /admin/external-dependents/{id}/review`, body `{reviewAt}`: sets a future `reviewAt` and records `reviewedAt` / `reviewedBy`, nothing else changes; `reviewedBy` and the new `updatedBy` are the authenticated caller: the role, `admin` or `dev`, plus `:subject` when the `AdminAuthorizer` delegate names one, never request text) and `deleteExternalDependent` (`DELETE /admin/external-dependents/{id}`, 404 when unknown). A declaration counts as a dependent in the sunset rule, `dependency_unmet` (`consumer_kind="external"`) and drain coverage (a drain it would leave uncovered is `blocked`, with a reason naming it); not in the start gate. Past `reviewAt` it keeps counting and is listed with `reviewDue: true`; nothing happens automatically. Pins on a service or line not registered, and a `reviewAt` in the past or more than a year out, are accepted with a warning. Cluster: new `gwag-external-dependents` KV bucket (no TTL), replicated like the other buckets. `dependencyGraph` gains `externalDependents` and `desiredEdges[].consumerKind` (`service` | `external`; external edges have `consumerNamespace` = the id, `consumerVersion` = ""). The admin UI draws them on the graph, with a detail panel, an add / edit form and a Mark reviewed action.
- Admin op `listNotifications` (`GET /admin/notifications`) → `{items: [{kind, id, title, detail, since, href}]}`: items that need a person, oldest first. Kinds: `declaration_review_due` (an external dependent past `reviewAt`) and `declaration_hook_failed` (a declarations hook delivery given up; stored in the new `gwag-notifications` KV bucket, so every node lists it, at most 20). Items carry `dismissable`; admin op `dismissNotification` (`POST /admin/notifications/{id}/dismiss`, dev role) clears a hook failure on every node, and is how a delta-mode failure ends (a full-mode failure also clears on the next successful delivery from any node). The admin UI shows them under a bell in the app bar; the events tray icon becomes a feed icon. Metrics (default sink): `declarations_review_due` (gauge, no labels) and `declarations_hook_failures_total` (counter, no labels).
- Declaration sinks: `WithDeclarationsHook(DeclarationsHookOptions{URL, Secret, Mode, ...})` / `--declarations-hook URL`, `--declarations-hook-secret`, `--declarations-hook-mode full|delta` POST each external-dependent put, review and delete, signed with `X-Gwag-Signature: sha256=HMAC(secret, X-Gwag-Timestamp + "." + body)`, retried with backoff; in a cluster only the accepting node POSTs. `WithDeclarationsFile(DeclarationsFileOptions{Path, Mode})` / `--declarations-file PATH`, `--declarations-file-mode full|delta`: every node keeps its own file (full: the set as JSON, replaced atomically, 0644; delta: JSON Lines appended). Payload schemas `gwag.declarations.full/v1` and `gwag.declarations.delta/v1` (`{seq, op, id, before, after, at, by}`; records carry `updatedBy`), documented in `docs/lifecycle.md`. Flags on `gwag up` and the example gateway. `gwag secret gen` prints a random secret that passes the hook secret check.
- GraphQL `extensions.fields: [{path, message}]` for an OpenAPI upstream's 4xx answer that carries huma / RFC 9457 error details (`errors: [{location, message}]`), including the self-ingested `admin` surface. `path` uses the gat rule (`body.depends.0.lines`, a bare `id` for a path param).
- `controlclient.Options.GatewayAddrs`: more control-plane addresses of the cluster, tried after `GatewayAddr` (which may now be empty) in order. When a heartbeat cannot reach the gateway that holds the registration (an error, or no answer within min(`HeartbeatInterval`, 5s)), the Registration registers again on the next address that accepts, with a new registration ID; `SelfRegister` also moves on while an address is unreachable. With one address nothing changes, except that each heartbeat call is now bounded by min(`HeartbeatInterval`, 5s). `Registration.GatewayAddr()` and `Registration.ID()` report where the registration lives now. A Heartbeat that reaches a node without the registration (`ok=false`) still registers again on that node.
- `WithClusterReplicas(ClusterReplicas)` and `--cluster-replicas` (`gwag up`, example gateway): the replica policy of the cluster KV buckets. `odd` (default): the largest odd number <= min(live peers, 3). `auto`: min(live peers, 3). An integer 1..5: fixed, capped at live peers. `ParseClusterReplicas` validates a string; an invalid value fails at boot (`New` panics).
- `github.com/iodesystems/gwag/v2/events/kafka` (experimental, own Go module; the root module gains no Kafka dependency): the franz-go Kafka backend, moved from `examples/events/go-kafka/kafka`. `WithTopics(Mapper)` / `TopicTable` set per channel the topic name, partitions, replication, record key, subject of records from other producers, consumer group, DLQ and retry topic names; `WithReplication`, `WithClientOpts(kgo.Opt...)` (SASL, TLS), `WithProducer(*kgo.Client)`. Per subscribe `RetryInProcess()` (default) or `RetryTopic()` (per-group retry topic `gwag.retry.<topic>.<group>`, headers `Gwag-Attempt`, `Gwag-Retry-At`). `Gwag-Subject` header when the record key is not the subject. Defaults keep the wire of the example backend.
- `events.Serde` with `events.WithSerde` and `events.ProtoSerde` (default, unchanged wire); `events.Topics` for backends that name topics; `Message.Key` (backend record key); `SubscribeOptions.Backend` and `events.BackendOption` for backend-specific subscribe settings; `eventstest.Harness.SubscribeOptions`.
- `github.com/iodesystems/gwag/v2/events/schemaregistry` (experimental): Confluent Schema Registry client and `Serde` with Confluent protobuf framing (magic byte, schema id, message indexes). Subject name strategies, references, `AutoRegister`, lookup-only (default), `UseLatest`, `UseSchemaID`, `Normalize`, `TypeNames`; basic, bearer and TLS; caching. Decodes framed records without `Gwag-*` headers, setting `Gwag-Type` from the schema. `CompareConsumer` and `ProducerCandidate` for shadow checks. `srtest` is an in-memory registry for tests.
- App keys (experimental): namespace-scoped keys for services. Admin ops `createAppKey` (`POST /admin/app-keys`, body `{namespaces, ttl: "30d"|"720h", note}`, returns `{key, appKey}`; the key `gwk_<id>_<secret>` is shown once, only its SHA-256 is stored), `listAppKeys` (`GET /admin/app-keys`, never the key) and `revokeAppKey` (`DELETE /admin/app-keys/{id}`), all admin only (dev gets 403, `listAppKeys` included). CLI `gwag key create --ns NS [--ns ...] --ttl 30d [--note T]` (key alone on stdout), `gwag key list`, `gwag key revoke ID`. Cluster: new KV bucket `gwag-app-keys` (no TTL), replicated like the other buckets; standalone: memory. `ParseAppKeyTTL`.
- `WithRequireAppKeys()` / `--require-app-keys` (`gwag`, `gwag up`; off by default, `gwag up` stays open): remote `Register`, `Heartbeat`, `Deregister` and `DrainInstance` need gRPC metadata `authorization: Bearer <key>` with a key covering every namespace they touch (`Unauthenticated` without a valid key, `PermissionDenied` for an uncovered namespace, `Unavailable` before the cluster store is ready); `ForgetPeer`, `RetractStable`, `Deprecate` and `Undeprecate` need the admin token. The admin token passes every check. In-process calls are not checked. A Heartbeat with an expired or revoked key fails without refreshing the registration, so it drops at its TTL.
- `AppKeyAuthorizer` delegate (`gw/proto/appkeyauth/v1`, namespace `_app_key_auth/v1`): asked before the gateway's own keys; `OK` with `namespaces` accepts, `DENIED` rejects, anything else falls through.
- `controlclient.Options.AppKey` and `AppKeyFunc` (read per call, for keys rotated on disk): sent on every control-plane call.
- Metrics (default sink): `app_key_auth_total{op,outcome}`, `app_key_expiry_seconds{key_id}`, `app_keys_expiring` (within 7 days). The gateway logs each key that expires within 7 days, or has expired, once a day per node.
- Schema Registry: `DELETE /subjects/{s}` and `DELETE /subjects/{s}/versions/{v|latest}`, soft by default, `?permanent=true` after a soft delete, Confluent codes `40404` / `40405` / `40406` / `40407`; refused with `42206` while a schema (live or soft-deleted) references the version. A permanent delete drops schema ids no subject holds any more.
- Python Kafka and Schema Registry (experimental, uv projects, not published): `py/gwag-events-kafka` (`gwag_events_kafka`, aiokafka; topic mapper, `client_config` for SASL/TLS, idempotent `acks=all` producer, `retry_in_process` / `retry_topic`, same topics, groups, dead-letter and retry topics and headers as `events/kafka`) and `py/gwag-events-schemaregistry` (`gwag_events_schemaregistry`, httpx; Confluent framing byte for byte as `events/schemaregistry`, the same subject strategies and options in snake case, `FakeRegistry` for tests). `gwag_events` gains `Serde` (default plain proto), `Topics`, `Message.key`, `SubscribeOptions.backend` and `descriptors`; generated Python buses take `serde=`. `gwag gen --lang python` registers the file descriptors of each events file and its non-builtin imports in the generated `*_events.py`. `examples/events/py-kafka` moves its backend into the package and adds Schema Registry interop with Go and Confluent's Python client.
- `(gwag.ps.v1.shadow)` message option (`Shadow {registry, subject, version, message, side}`, extension 51235): marks a message as gwag's copy of a registry subject. Read only by `gwag schema check`.
- `gwag gen --registry URL --subject SUBJECT[@VERSION]... [--bind SUBJECT=MESSAGE[,name=N][,pattern=P]] [--import-dir DIR] [--lock FILE]`: import a subject and its references as read-only copies with a lock file, and generate a typed channel per subject. `gwag gen --check-lock` fails when the lock, the registry and the copies disagree. `eventgen.Config.Bindings`, `eventgen.ChannelsWith`, `eventgen.Compile`.
- `gwag schema check --registry NAME=URL... FILE.proto...`: compares each `(gwag.ps.v1.shadow)` message with its subject (consumer: per-field subset check; producer: the registry's compatibility API). `gwag schema push --registry URL [--strategy topic|record|topic-record] [--topic KEY=TOPIC]... [--dry-run]`: registers the protos of every named channel. Registry credentials from `GWAG_REGISTRY_USERNAME` / `GWAG_REGISTRY_PASSWORD` / `GWAG_REGISTRY_TOKEN` / `GWAG_REGISTRY_CA`.
- `ts/events-kafka` (`@gwag/events-kafka`, private, not published): the kafkajs Kafka backend, promoted from `examples/events/ts-kafka`. Same mapping as the Go one: `topics: topicTable({...})` (name, partitions, replication, key, subject, group, dlq, retry), `client` (kafkajs `ssl` / `sasl` / ...), idempotent producer with `acks: -1`, `retryInProcess()` / `retryTopic()` with `Gwag-Subject` / `Gwag-Attempt` / `Gwag-Retry-At`. Registers a Snappy codec, because franz-go compresses with Snappy and kafkajs reads gzip only.
- `ts/events-schemaregistry` (`@gwag/events-schemaregistry`, private, not published): `RegistryClient` (plain `fetch`) and `SchemaRegistrySerde` with the Go serde's options in camelCase (`subjectNameStrategy`, `autoRegister`, `useLatest`, `useSchemaId`, `normalize`, `referenceSubject`, `typeNames`). Same framing and same registered schema bytes as Go; decodes records without `Gwag-*` headers. `@gwag/events` gains `Serde`, `ProtoSerde`, `Topics`, `CoreOptions.serde`, `Message.key` and `SubscribeOptions.backend`. `gwag gen --registry ... --lang ts` imports a subject for TypeScript. Generated TypeScript passes the message schema to `core.publish` (was its name): regenerate.
- `gwag up --caller-id-public`: take each call's caller id from the `X-Caller-Id` header (gRPC metadata `caller-id`), as `WithCallerIDPublic`, so usage stats, `deprecatedStats` and the `caller` label name callers. Off by default. Forgeable. Example: [`examples/versioning/walkthrough.sh`](./examples/versioning/walkthrough.sh).
- Release pipeline: `.goreleaser.yaml`, `.github/workflows/release.yml` (on `v*` tags) builds `gwag` for linux and darwin on amd64 and arm64 with the admin UI embedded, publishes `checksums.txt` and a multi-arch image `ghcr.io/iodesystems/gwag` (`Dockerfile.release`). `install.sh` installs a release binary to `~/.local/bin` after a sha256 check. `.github/workflows/ci.yml` runs build, vet, `go test ./gw/...` and the UI build. Docs: [`docs/install.md`](./docs/install.md). Binaries and image appear with the next tag.

### Changed
- **Breaking (Go API):** gat's gRPC surface is the new package `gw/gat/grpcgat`, so `gw/gat` links no grpc-go, protobuf, protocompile or connect (408 → 261 packages in `go list -deps ./gw/gat`; 233 with the kin-openapi change below). `gat.RegisterGRPC(mux, g, p)` → `grpcgat.Register(mux, g, p)`; `g.PreCall`, `g.SetGRPCRoutes`, `g.GRPCHandler`, `g.GRPCStreamHandler` → `grpcgat.New(g)` then `PreCall`, `SetRoutes`, `Handler`, `StreamHandler`; `gat.GRPCRoute` / `GRPCCall` / `CallHook` → `grpcgat.Route` / `Call` / `CallHook`; `gat.ErrorCode`, `HTTPStatus`, `ProtoFile`, `ProtoSource` → `grpcgat.*`. `{prefix}/schema/proto` is still mounted and serves the FileDescriptorSet when `grpcgat` is linked in, else 404. GraphQL `extensions.code` is unchanged.
- **Breaking (Go API):** the proto edge of `gw/ir` is the new package `gw/ir/irproto`, so `gw/ir` links no protobuf: `ir.IngestProto`, `RenderProtoFiles`, `IsUploadField`, `ProtoUnionFieldName`, `ProtoEnumValueName`, `EnumValueByExternalName`, `IsListRow`, `IsMapValueBox`, `ProtoEnumValueGraphQLName` → `irproto.*`. New in `gw/ir` for it: `Service.SortedTypes`, `ProtoMetaComment`, `SplitProtoMeta` (experimental).
- **Breaking (Go API):** `gw/ir` and `gw/gat` link no kin-openapi or YAML (`go list -deps ./gw/gat`: 261 → 233 packages, 27 of them outside the standard library). `ir.IngestOpenAPI` takes, and `RenderOpenAPI` / `RenderOpenAPIWith` return, an `*oas.T` from the new `gw/ir/oas` (an OpenAPI 3.0–3.2 model on the standard library, with kin-openapi's type and field names, and local `$ref` resolution in `oas.Parse`) instead of an `*openapi3.T`. The same applies to `NewOpenAPIValidator`, `OpenAPIStreamOf`, `UnsupportedOpenAPIOperations` and `ExtAdditionalOperations`. The new `gw/ir/oaskin` loads JSON or YAML specs with kin-openapi: `oaskin.Load(data, oaskin.Options{ExternalRefs, Location, Validate})`, `oaskin.FromKin(doc)`. `gw` still loads and validates specs with kin-openapi, and serves the same documents.
- A full schema build that fails no longer freezes the gateway on its last good schema. The slots changed since the last good build, and the slots already quarantined, are taken out; if the rest builds, they are added back one at a time in sorted `(namespace, version)` order and each one that does not build with the ones before it is quarantined: still registered (and in the registry KV), not in the schema, the dispatchers or the gRPC ingress. Logged once per slot with the build error; new gauge `quarantined_services{kind}`; `/admin/services` gets `quarantine {reason, sinceUnixMs}` (reason empty in a restricted view). The registration that caused it gets the error (`AddProto*` / `AddOpenAPI*` / `AddGraphQL` / `AddMCP` return it with the slot left quarantined; a standalone control plane `Register` fails and is rolled back). Quarantined slots are retried on every rebuild, so one comes back when the slot it clashed with leaves or it is swapped for a schema that builds; deregistering it clears it. Quarantine is per-node derived state. If the build fails without the changed slots too, the last good schema stays, as before.
- Control plane `Register` at cluster feature level 3 answers with the slot log's verdict: of two clashing registrations sent to two nodes at once, one is accepted and the other gets `InvalidArgument` (both could be accepted, then one was quarantined). It answers `Unavailable` when the schema object, registry key or log entry cannot be written or the entry is not applied before the deadline (no quorum); the registration clients retry. A heartbeat answers `ok: false` for a registration whose slot the log removed (its replicas were gone), so the client registers again. An `unstable` replica with a superseded schema hash is no longer joined at level 3. Docs: [`docs/operations.md`](./docs/operations.md#schema-quarantine).
- `gw/controlclient`, `@gwag/registration` and `gwag_registration` no longer retry a `Register` that gRPC refused as larger than the server's limit (`ResourceExhausted` "larger than max"); they return the error. Below cluster feature level 3, a `Register` whose registry value would not fit in one NATS message (`max_payload`) is refused up front with `InvalidArgument` naming the size and the limit (it failed in the KV put).
- Schema quarantine order: standalone, local registration order (it was sorted `(namespace, version)`); a cluster at feature level 3, slot log order; below level 3, sorted as before. With an order, the verdict is the one a pass over every slot in that order gives: a slot that arrives on a node before an earlier-registered slot it clashes with is the one quarantined.
- graphql-go v3.1.1 (was v2.1.1; import path `github.com/IodeSystems/graphql-go/v3`). Client-visible changes:
  - Variables for `Int`, `Float`, `ID`: lossless values are accepted (`"2"`, `2.0` for `Int`; numeric strings for `Float`; integral numbers for `ID`, `3000000000` → `"3000000000"`); lossy ones are a request error (`2.5`, `"2.5"`, `true` for `Int`; `true` for `Float`; `2.5`, `true` for `ID`). Literals stay strict.
  - `null` is a literal, and a null variable reaches dispatch. Proto fields and OpenAPI path / query params treat it as unset (as before); an OpenAPI JSON body field and an MCP tool argument are sent as `null` (were dropped). An absent variable is no longer sent to a downstream GraphQL service as `null`.
  - A null variable for a non-null argument is a field error; the variable's default is no longer used. A null variable for `@skip(if:)` / `@include(if:)` is an error at the root and a field error below it. Below an OpenAPI or proto op gwag evaluates the directive itself and answers the same error on the op field, with the op's path (graphql-go nulls the nearest parent; gwag nulls the op even when the directive is deeper).
  - The gat lite path (`gwag serve --openapi | --proto`, gat embedders): an upstream value a built-in scalar cannot hold without loss (`2.5` or `3000000000` for `Int`) is a field error; it was truncated or null. gwag's OpenAPI, GraphQL and proto dispatchers write upstream values as sent, unchanged.
  - An enum value named `true`, `false` or `null` is not a valid GraphQL enum value; gwag renames it to `TRUE`, `FALSE`, `NULL` (see Fixed).
  - SDL: `PrintSchemaSDL` prints a `= null` default (`graphql.ExplicitNull`) as `null`; `gwag ctl schema diff` reads it as `null` (was `<nil>`). `type Foo {}` no longer parses; diff and snapshot say to omit the braces.
- Go floor is now 1.27 (`go 1.27.0` in every `go.mod`; was 1.26.2): library consumers need Go 1.27. Docker build images move to `golang:1.27`. Dependency bumps: huma v2.41.0, kin-openapi v0.153.0, nats-server v2.15.3, nats.go v1.56.0, prometheus/common v0.74.0, go.yaml.in/yaml/v3 v3.0.6, x/net v0.63.0, x/oauth2 v0.38.0, x/sync v0.25.0.
- `/api/health` on a cluster node that has replayed the registry gains `"jetstream": "ok"`, or `"unavailable"` with `"degraded": true` when its last peer-entry refresh (every 10 s) failed, i.e. JetStream has no quorum. The status stays 200 `"serving"`: the node still routes every service in the registry it holds, so a load balancer keeps it. The node logs the change both ways. Docs: [`docs/running.md`](./docs/running.md#health-without-a-quorum).
- Registration clients log `waiting: <reasons>` and `ready, starting` instead of `waiting for dependencies: ...` and `dependencies present, starting`; the reasons include failed verification.
- `ForgetPeer` also removes the forgotten peer from the JetStream meta group (NATS `$JS.API.SERVER.REMOVE`), so its stream replicas are placed on live servers and a stopped member no longer counts against the meta quorum. Skipped when this node never saw the peer's name, or a live peer has the same name.
- Cluster nodes (`StartCluster` with peers) define a system account user with a random password, used only in-process for the JetStream server APIs. Clients without credentials still land in the global account as before; a client that sends a user and password the server does not know is now refused (before, credentials were ignored).
- `events/schemaregistry` (experimental): `NewSerde` returns `(*Serde, error)`. More than one of `AutoRegister`, `UseLatest` and `UseSchemaID` returns `ErrExclusiveModes` (was: the last wins). The TypeScript `SchemaRegistrySerde` constructor now throws on `autoRegister` / `useLatest` / `useSchemaId` combinations (was: `useLatest` > `useSchemaId` > `autoRegister`), and Python raises `ValueError` with the same text: `schema registry: auto-register, use-latest and use-schema-id are mutually exclusive; set at most one`.
- Admin reads without a token show public services only. `whoami`, `listServices`, `servicesStats`, `servicesHistory`, `serviceStats`, `deprecatedStats`, `usageEdges` and `dependencyGraph` answer with public services, owner team without contact, no instance addresses or drain reasons, no external dependents, declared edges with a non-public end dropped, and traffic from non-public callers under the caller `hidden`. `serviceStats` of a non-public line is 404. Every other admin read (peers, channels, bindings, injectors, instances, MCP config and schema, external dependents) is 401 without a token. `admin_events_watchServices` without a token delivers events for public services only, `addr` blank. The same rules apply through the self-ingested `admin` GraphQL fields. A wrong bearer is now 401 on reads too.
- `request_duration_seconds` gains labels `code` (HTTP status, or gRPC code name for gRPC-protocol responses) and `operation_type` (`query|mutation|subscription` for GraphQL, empty elsewhere); its `_count` is the request total. It now also records the `mcp` ingress, and Connect / gRPC-Web calls through `ConnectHandler` record as `ingress="connect"` (they were `grpc`); `request_self_seconds` follows. Queries that sum over `ingress` only keep working; ones that select a series by exact label set need the new labels.
- `controlclient.SelfRegister` blocks until the gateway reports every binding ready: while a binding waits on its dependencies it polls Heartbeat and logs the missing ones. Bindings without `Depends` return as before. It also retries an unreachable gateway (Unavailable, DeadlineExceeded, ResourceExhausted, Aborted) with backoff until ctx ends, instead of returning the first error; a refused Register still returns at once. Pass a ctx with a deadline to bound either wait.
- A control-plane binding with `depends` is not added to its pool until every dependency has a ready instance on at least one accepted line: until then it has no schema fields, takes no traffic and does not advance `stable`. It joins on its own when the dependencies register (standalone or on any cluster node). Bindings without `depends` register exactly as before. In cluster mode the registry KV value gains `waiting` (omitted when false).
- `ListServices` / `GET /admin/services` also list a (namespace, version) whose instances are all waiting, with `replica_count` 0.
- `EvacuatePeer` does not start an evacuation while a gateway KV bucket or event stream is below the replica count the policy gives for the live peers, or has no leader, a replica missing or not current, or a move in progress: it answers `FailedPrecondition` with a `google.rpc.PreconditionFailure` detail, one violation per stream (type `STREAM_NOT_WHOLE`, subject the stream), and starts the raise. Admin op `evacuatePeer` answers 409 with one `errors[]` entry per stream (`location` the stream). `gwag peer evacuate --wait` waits for them before evacuating; without `--wait`, or when it ends first, it lists them and exits 3. `--check` lists them before the evacuation started. A call that renews a started evacuation is not checked. Before, an evacuation could start with a bucket at R1 and hold its raise back until the node was forgotten. A replica raise in progress also stops at the next stream when an evacuation is recorded. Docs: [`docs/cluster.md`](./docs/cluster.md#replica-swap).
- Cluster: a node creates a missing KV bucket at the replica count of `gwag-peers` (R1 on a new cluster, or when the cluster cannot place that many), not at R1; event streams are created at that count or the policy count for the live peers, whichever is higher. A raise never lowers a bucket or stream that is already higher. `EvacuatePeer` records the node in `gwag-cluster` (key `evacuations`, 5 minutes, renewed by each call; cleared by `ForgetPeer`, by `leave`, or on expiry); while a record stands no node raises replica counts, and a node that creates a bucket or stream placed on the evacuated node sends the evacuation again. `EvacuatePeer` reports a stream as remaining while it is being moved. `ForgetPeer` lowers every bucket (`gwag-schemas` included, on a node without the Schema Registry too) and every event stream. Before, a bucket a new node created started at R1, and its later raise could place a replica on a node being evacuated. Docs: [`docs/operations.md`](./docs/operations.md#cluster-kv-replicas).
- The KV bucket replica count now follows the `odd` policy by default: 1 node R1, 2 nodes R1 (was R2), 3 or more nodes R3. A 2-replica group has no quorum when either member dies, so R2 made a 3-node cluster form through a window where one kill stalled the registry and peers buckets (`/api/admin/peers` 500, expiring registrations not replaced). Use `--cluster-replicas=auto` for the old behaviour. Shrinking is unchanged: only `ForgetPeer` lowers the count, now to the policy's value for the remaining peers.
- `dependency_unmet` gains a `channel` label (the channel key of a subscription edge, empty for `depends` edges). Queries that select a series by exact label set need it.
- `ps.pub` refuses `{` and `}` in the channel, like `*` and `>`.
- Schema Registry writes (with `--schema-registry-writes`): the dev token may now register and delete schemas (was `40301`); an app key may register and delete the subjects of the named channels its namespaces declare, and their import subjects (other subjects `40301`). Compatibility levels and `/gwag/import` stay admin only.
- `gwag drain` and `gwag peer` send the `.gw` login's bearer as `authorization: Bearer` on control-plane calls, for gateways with `--require-app-keys`.
- `gwag schema import` requires `--into CONTEXT` and writes into that context (`POST /contexts/{context}/gwag/import`); the root `POST /gwag/import` (default context) answers `42205`. Clients of imported topics use `/schema-registry/contexts/<context>`. Clash checks cover only that context.
- Schema Registry: the control plane subject `gateway.controlplane.v1.ControlPlane` is an ordinary default-context schema (usually id 1; was the reserved id 2147483647).
- Schema Registry: app keys write only default-context subjects; subjects of other contexts need the dev or admin token (`40301`).
- CLI: every command that talks to a running gateway moved under `gwag ctl`: `services` (now also `init`, `check`, `wait`, `schema`, from the old `gwag service`), `peer`, `cluster`, `drain`, `schema`, `key`, `sign`, `secret`, `limit`, `quota`, `cost`, `usage`. Top level keeps `up`, `serve`, `login`, `logout`, `use`, `context`, `deploy`, `gen`, `probe`, `help`. `gwag service` is reserved for the OS service. `gwag ctl help` lists the nouns.
- CLI: the old top-level names and `gwag service init|check|wait|schema` still work for one release: each prints one stderr line (`gwag: "peer" moved to "gwag ctl peer"; ...`) and runs the new command with the same stdout and exit code. They are hidden from help.

### Removed
- `SchemaRegistryOptions.FirstID` and `--schema-registry-first-id`: imports go into their own context, so gwag's ids need no offset.
- The reserved id range of the served Schema Registry (2147483647 counting down, `srserve.Store.RegisterReserved`, KV key `nextres`).

### Fixed
- gat: a graphql-transport-ws client that misses the connection_init deadline gets close code 1008, reason `init timeout`. Before, the connection dropped without a close frame.
- Cluster: a replica registered with an `unstable` slot's old schema no longer swaps the slot back on each heartbeat after the slot was swapped to a new schema (the heartbeat re-puts the old registry value, and every reconciler joined it again). The old replica stays listed, as waiting, and is not routed; it serves again if the new schema's replicas all leave. A node that starts later still replays the registry in last-write order below feature level 3; at level 3 the slot log decides.
- A registration whose GraphQL schema does not build is refused before it changes anything. The check renders the candidate's namespace alone (its other versions included, so type prefixes, enum renames and the stable alias are as in the gateway schema) and refuses a render error (an invalid name, a bad spec); it then compares every gateway-global name the namespace renders (type, input, enum, union and scalar names, the namespace container types, Query / Mutation / Subscription fields) against an index of the names the other namespaces render, kept per namespace and updated on register, swap and deregister, and refuses a name another namespace renders for a different type (for example `col.v1.Thing` and `col.V1_Thing`, both `Col_V1_Thing`; a proto message imported by two namespaces is one type and does not clash). The cost of the check does not grow with the number of registered services. `AddProto*` / `AddOpenAPI*` / `AddGraphQL` / `AddMCP` return the error (they returned nil, and the gateway then answered every request with the error, or kept serving while every later rebuild failed); the control plane `Register` (and so profile pull) answers `InvalidArgument` and, in a cluster, writes no registry entry; a registry entry from another node that is refused is skipped with a log line and `registrations_total{outcome="rejected"}`, and the node keeps its schema. An `unstable` swap that is refused, or whose OpenAPI spec / introspection does not parse, keeps the previous occupant (a spec that did not parse used to evict it). Gateway-bundled slots are not checked. A full schema build that still fails (a clash the check cannot see) is logged once per distinct error and counted in the new `schema_build_failures_total`; the slot that causes it is quarantined (see Changed). A failed rebuild no longer drops the dispatcher registry the live schema uses.
- MCP: a string-enum tool argument was sent as the value's index (`{"tone":0}`), not the value (`{"tone":"formal"}`).
- An enum value that is not a valid GraphQL enum name (OpenAPI / MCP string enums, proto enums: `a-b`, `1st`, `x y`, `""`, `__x`, `true` / `false` / `null`) failed the schema build for the whole gateway. It now gets a valid name: `true` / `false` / `null` → `TRUE` / `FALSE` / `NULL`; other characters outside `[_A-Za-z0-9]` → `_` (case kept); `_` before a leading digit; one `_` for a leading `__`; `_2`, `_3`, … on a clash with another value of the enum, assigned in sorted order of the original values, so every node computes the same names. Valid names do not change. The upstream value is unchanged in both directions; the value's description says `Upstream value: "a-b"` when it had none. Applies to the GraphQL schema, SDL export and the MCP schema corpus (`ir.GraphQLEnumValueNames`, `ir.IsGraphQLEnumValueName`, `ir.EnumRenames`, `ir.ProtoEnumValueGraphQLName`, experimental).
- OpenAPI upstreams: numbers in path and query parameters and multipart fields are sent without exponent form. `3000000000` for a `number` parameter reached the upstream as `3e+09`; `1.5e-7` as `1.5e-07`. A `json.Number` keeps its digits.
- graphql-go v2.1.1: with `WithDocNormalization()` the plan cache shared one plan between queries that differ only in directives or variable defaults; and `Schema.IsPossibleType` crashed with a concurrent map access under load.
- `ForwardHeaders()` with no names now forwards nothing, as documented. It kept the default and forwarded the caller's `Authorization` to the upstream.
- Cluster without a JetStream quorum (2 of 3 nodes down): the surviving node dropped every service registered through its own control plane about 30 s later, though the instances were up. A heartbeat waited out the client's 5 s deadline on its registry refresh, and a Register held the control plane's lock for the 10 s of its failing KV put, so heartbeats queued behind it; the client then moved its registration to a dead address and the janitor evicted it. A heartbeat now spends at most half of the client's deadline on the refresh and answers ok, and Register no longer holds the lock across its KV puts. Services registered through the dead nodes were kept already. Writes (registrations, admin writes, KV, event publishes) still fail until the quorum is back.
- Go, TypeScript and Python serdes: a reference names the subject the serde asked for, not the one the registry answered. At a context URL (`/contexts/.corp`) the answer is qualified (`:.corp:<subject>`), and the qualified reference did not match schemas other clients registered.
- `cluster_peers` now counts this node plus the remote nodes it holds a live NATS route to. It never fell after a peer died, counted a restarted node (new node id) twice, and undercounted for up to 30s after startup, because it counted peers KV watch events and TTL expiry raises none. `/api/admin/peers` still lists a dead peer until its 30s TTL expires.
- Cluster: a registry entry that expired (its control plane died, so nothing refreshed it) is now dropped by every node. JetStream TTL expiry raised no watch event, so nodes that were watching kept routing the service and listing its instance (start gate, drain cover, `/admin/services`), while a node that replayed the registry after the expiry did not have it: up to thousands of `Cannot query field` failures on a restarted node. The `gwag-registry` and `gwag-peers` buckets now keep subject delete markers (`LimitMarkerTTL` = the 30s TTL), which watchers see as a delete; buckets made by an older gateway get them turned on in place at boot. A per-node lookup of the registry keys it holds (every 15s; a key missing for 30s is dropped) covers a watch stalled past the marker's life. A dead peer now also leaves the live-peer set that drain status waits on; before, a drain never reached `safe_to_stop` after any peer died, until `ForgetPeer`.
- `streams_inflight_total`, `/api/health` `active_streams` and `pool_streams_inflight{namespace="ps",version="v1"}` now count open `ps_sub` subscriptions; they stayed 0. Drain now also waits for them.
- `HealthHandler` on a cluster node: 503 with `"status":"starting"` (same body shape) until the reconciler has replayed the registry KV and rebuilt the schema. It returned 200 `serving` at once, so a load balancer sent a restarted node calls that failed with `Cannot query field` until the replay finished. The gate arms when `ControlPlane()` starts cluster tracking; a gateway without `WithCluster` is ready at once as before. A node that cannot reach JetStream stays `starting` (and logs the retry) instead of serving a partial schema. Probes that only check for 503 = draining should also accept `starting`.
- Dispatch metric `dispatch_duration_seconds{code}`: one spelling for every upstream kind, the gRPC code name (`Internal`, `Unauthenticated`, ...). OpenAPI and downstream-GraphQL dispatches, `Reject` errors and unclassified errors used `INTERNAL` / `UNAUTHENTICATED` / `internal` style values. Update dashboards and alerts that match the old upper-case or lower-case values.
- Admin `deprecate` (`POST /admin/services/{namespace}/{version}/deprecate`): an empty `reason` is now a 422 with a `body.reason` field error (GraphQL `extensions.fields`); it was a 500.
- GraphQL responses from OpenAPI and downstream-GraphQL services, including the self-ingested `admin` surface, now hold only the selected fields. With a `Runtime` transform registered (any `InjectPath` / `InjectType`), they returned the whole upstream object: every OpenAPI field (and huma's `$schema` on `admin`), and for GraphQL every scalar field plus `__typename`, with nested object fields null. Clients that read unselected fields get fewer fields. Also fixed on these paths: named fragments (were dropped on OpenAPI, unknown upstream on GraphQL), `@skip` / `@include` on OpenAPI, a field selected twice (OpenAPI emitted a duplicate key), aliased `__typename` on GraphQL (was the unprefixed upstream name), and variables defined for another root field (forwarded to a GraphQL upstream, which rejects unused variables). An OpenAPI body that is not valid JSON is now an error instead of bytes copied into the response.
- GraphQL responses from proto services follow spec field collection: a named fragment spread was dropped (its fields were missing, `{}` when it was the whole selection), `@skip` / `@include` were ignored, a response key selected twice was emitted twice (duplicate JSON key, sub-selections not merged), the same field selected twice at the operation root kept only the first selection, and `__typename` returned the bare message name (`Thing`) instead of the schema type name (`Proj_V1_Thing`).
- Cluster: when a cluster formed, every node sent the same KV bucket and event stream replica raise at once, and nats-server (v2.15.2) answers only some of several concurrent identical stream requests. A node whose request got no answer logged `gateway: event stream … context deadline exceeded` and kept its replica count (`ForgetPeer` reads it) at the old value until a later peer event, though the stream was already raised. A node now reads the stream first and writes only when the config differs; the JetStream meta leader writes at once, other nodes wait up to 2s for its change; a request without an answer is checked by reading the stream again, then retried. The replica count each node holds is read from the buckets on every reconcile (each peer event and every 10s) and before `ForgetPeer` compares. The raise no longer rewrites a bucket's TTL; it changes only the replica count.
- Cluster: `ForgetPeer` now deletes the peer's `gwag-peers` key, so every node drops the forgotten peer at once. Before, with the buckets at level 0 (no delete markers), other nodes kept it in their live set until their sweep, 30-45 s later. The liveness check of `ForgetPeer`, and the entries `ListPeers` and `FinalizeCluster` read, come from the stream leader instead of a direct get, which a replica that is behind can answer: `FinalizeCluster` was refused naming a peer that had just been forgotten (`a live peer cannot run at the requested level 1: b3 (no level support) max 0`). A replica raise no longer runs inside the peer watch: on a node that is not the JetStream leader it waits for the leader, and held every peer event, a forget included, for seconds.
- Cluster: a node that had just joined the JetStream meta group created its new buckets (`gwag-cluster`, `gwag-app-keys`, `gwag-external-dependents`, `gwag-notifications`, `gwag-drain`) at R1 in a cluster at R3: its read of the `gwag-peers` replica count timed out while it was not current with the meta leader, and a failed read counted as R1. The read is retried for up to 20 s. The evacuation record and the feature level record are read from the stream leader, not with a direct get: a replica that is behind can show a cleared evacuation record as still set (raises held for up to 5 minutes), or give an old revision that every compare and set loses. An event stream left below the buckets by a failed raise is raised again.
- Proto op arguments with a snake_case name (`user_id`) reached the upstream unset: the GraphQL schema names them after the proto field, but the request builder only read the lowerCamel key. Both keys are read now.
- OpenAPI upstreams: a 64-bit integer from the gRPC or Connect ingress (proto JSON sends it as a decimal string) is sent as a JSON number when the request body schema says `integer`. Before, the upstream got `"200"` and refused it (huma: `expected integer`). Covers nested objects, arrays and additional properties.
- `go install github.com/iodesystems/gwag/v2/gw/cmd/gwag@latest` failed with `pattern all:dist: no matching files found` (v2.11.0). `ui/dist/.gitkeep` is tracked; a module-proxy build serves the fallback UI page, `bin/build` still embeds the real UI. Release builds report their tag as the binary version.

### Security
- `gwag up` and `gwag serve --mcp` log token values only when stderr is a terminal; otherwise (systemd journal, launchd, docker, CI) they log the token file path.
- `DeclarationsHookOptions.Secret` / `--declarations-hook-secret` is refused unless it is at least 32 bytes with an estimated 128 bits of entropy (repetition such as `aaaa...` or `abcabc...` and constant-step runs do not count): `New` panics, `gwag up` exits with an error naming `openssl rand -base64 48` / `gwag secret gen`. `--subscribe-secret` and `--signer-secret` (hex) are still accepted; the gateway logs a startup warning when one decodes to under 16 bytes.
- `/debug/pprof` (`WithPprof`, `--pprof`) under `AdminMiddleware` answered GETs with no token: GETs passed as public reads. `WithPprof` now registers `/debug/pprof/*` as a destructive read, so it needs the admin token (dev gets 403).
- Anonymous admin reads no longer expose every service, owner contacts, instance addresses, external-dependent declarations, peers, injectors or the MCP config. Before, any client that could reach `/api/admin/*` or the `admin` GraphQL fields read all of it.
- Admin token and dev token comparisons are constant time; both run on every check.
- GO-2026-6911: `AddMCP` over `MCPHTTP` / `MCPSSE` followed a 3xx from the MCP upstream to any host and scheme. mcp-go is now v1.6.0, whose default client follows same-origin redirects only and ignores an SSE `endpoint` event that names another origin. govulncheck still lists the advisory: it has no fixed version.

### Migration
- Go embedders of gat's gRPC surface (redline: `gat.RegisterGRPC`; poly-lsp-mcp fixture: `gat.ProtoSource`): import `github.com/iodesystems/gwag/v2/gw/gat/grpcgat` and use the names under Changed. Users of `ir.IngestProto` / `ir.RenderProtoFiles`: import `gw/ir/irproto`. This breaks symbols `docs/stability.md` marked stable, in a minor release, by decision for the light gat core.
- Callers of `ir.IngestOpenAPI` with a kin-openapi document: `doc, err := oaskin.Load(spec, oaskin.Options{Validate: true})` (import `gw/ir/oaskin`), or `oaskin.FromKin(kdoc)`. In code that reads `ir.RenderOpenAPI`'s result, `openapi3.` becomes `oas.` (import `gw/ir/oas`). Code that only JSON-encodes the result (poly-lsp-mcp's gat-greeter fixture) is unchanged.
- graphql-go v3: library code that passes graphql-go types to gwag (`ir.RenderGraphQLRuntime`, `ir.StandardScalars`, `ir.PrintSchemaSDL`, `ir.IRTypeBuilder`, gat `SetSchema`, ...) imports `github.com/IodeSystems/graphql-go/v3`. A custom `Dispatcher` that returns a nil map for an object now gives `null`.
- Upstreams that return values a built-in scalar cannot hold: on the gat lite path (`gwag serve --openapi | --proto`) and for proto subscriptions and union / interface results this is now a field error (graphql-go v3.1.0 strict scalar output; it was truncated or null). An OpenAPI `integer` without `format` maps to `Int` (32-bit signed): a spec that returns epoch milliseconds, large IDs or other values beyond ±2147483647 needs `format: int64` (`Long`). Docs: [`docs/operations.md`](./docs/operations.md#input-coercion-and-null-arguments).
- Clients that send `null` for an `@skip(if:)` / `@include(if:)` variable on a field below an OpenAPI or proto op get an error (it meant false). Send a boolean, or omit the variable to use its default.
- Clients that send `2.5`, `"2.5"` or booleans for `Int` / `Float` / `ID` variables get a request error. Fix the client, or run with `--allow-lossy-coercion-of-inputs` (`WithLossyInputCoercion()`).
- Upstreams that refuse an explicit `null` in an OpenAPI JSON body or MCP tool argument: run with `--legacy-null-args` (`WithLegacyNullArgs()`). Clients that sent `null` for a non-null argument to get its default must omit the variable.
- SDL files for `gwag ctl schema diff` / `snapshot` with `type Foo {}` (and `input`, `interface`, `enum`): drop the braces.
- Enum values named `true`, `false` or `null` (OpenAPI / MCP string enums, proto enums) are `TRUE`, `FALSE`, `NULL` in the GraphQL schema. Clients that send or compare the lowercase names use the new ones. The upstream still sends and receives the original value.
- Embedding gateways: build the control plane's gRPC server with `grpc.NewServer(gw.ControlPlaneServerOptions()...)` to accept registrations above 4 MiB.
- Consistent registration verdicts across a cluster need feature level 3. Below it each node checks a `Register` against the slots it holds, and a node that starts later can quarantine the other of two clashing slots. Run `gwag ctl cluster finalize` once every node runs this version; the finalize brings the registered slots into the slot log (kept ones first, so the served schema stays). Transforms and allowed tiers must be the same on every node.
- SSO in a cluster needs feature level 2. A cluster upgraded from a binary with levels 0-1 stays at level 1 and refuses SSO sign-in (`/auth/login` 503 naming the level) until `gwag cluster finalize` runs, after every node runs this version. A new cluster starts at 2.
- Mixed-version clusters: delete markers on `gwag-registry` and `gwag-peers` are now feature level 1. A node of this version that joins nodes without level support runs at level 0 and leaves the buckets as they are, so the older nodes' replica-count updates keep working; until the level is raised, an expired key leaves a node by the sweeps (within about 30-45 s) instead of by marker. Run `gwag cluster finalize` once every node runs this version; after it, an older node's replica-count update of those two buckets is refused by NATS ("message TTL status can not be disabled"). Upgrade procedure: [`docs/cluster.md`](./docs/cluster.md#upgrades).
- A cluster of exactly 2 nodes now runs its KV buckets at R1, not R2: the buckets live on one node, and that node's loss stops writes (and loses data on a disk loss) until it returns. Run 3 nodes for fault tolerance, or set `--cluster-replicas=auto` (`WithClusterReplicas(gateway.ClusterReplicasAuto)`) to keep R2 on 2 nodes. Existing buckets at R2 are not lowered at upgrade; they stay until `ForgetPeer` or a fixed policy changes them.- Mixed-version clusters: once a node of this version has turned delete markers on for `gwag-registry` and `gwag-peers`, an older node's replica-count update of those two buckets is refused by NATS ("message TTL status can not be disabled"); the older node logs nothing and retries on the next peer change. The buckets stay at the replica count the newer nodes set. Older nodes still read and write the buckets, and their watches see expired entries as deletes too. Upgrade every node before relying on an older node to raise replicas.
- Anything that reads the admin API without a token (dashboards, scripts, `curl /api/admin/graph`) now sees public services only, and 401 on the other reads. Either run the gateway with `--public-services=all` (`gateway.WithPublicServices("all")`) to keep listing every service to tokenless readers, or send the dev token (`<adminDataDir>/dev-token`) as `Authorization: Bearer <hex>` to read everything. Owner contacts and external dependents need the dev or admin token either way.
- An `AdminAuthorizer` now also sees reads that carry a bearer. A delegate that answers `DENIED` to methods it did not expect (GET) turns those reads into 401; answer `OK` (with `role: ADMIN_ROLE_DEV` for read-only users) or `NOT_CONFIGURED` instead.
- Scripts and CI that call the CLI: replace `gwag peer|cluster|services|schema|sign|drain|key|limit|quota|cost|usage|secret ...` with `gwag ctl <same> ...`, and `gwag service init|check|wait|schema` with `gwag ctl services init|check|wait|schema`. Exit codes and stdout are unchanged. Warnings go to stderr only. The old names are removed in the next release.

## v2.11.0 — 2026-11-06

GraphQL error extensions default to gat's `{status, code}` shape (see Migration), proto lists render non-null elements, Connect ingress in the `gwag` binary, gRPC for gat BYO OpenAPI ops, and a sweep of export, validation and ingress fixes.

### Added
- `gwag` binary (`gwag up`, plain serve, `gwag serve --graphql` / `--mcp`) mounts `gw.ConnectHandler()` at `/api/connect/`: every registered proto service over Connect, gRPC-Web and gRPC (`/api/connect/package.Service/Method`).
- gat `RegisterGRPC` serves the OpenAPI operations of a BYO `ServiceRegistration` (unary, and `itemSchema` streams as server streams). They were in the GraphQL schema and the rendered proto, but a gRPC client got Unimplemented. Nested lists and maps are unboxed on the way in and boxed on the way out.
- **`WithLegacyErrorCodes()`** (experimental) keeps the GraphQL error extensions from before v2.11 (`{code: "NOT_FOUND"}` on a Reject, no code on other errors). For migration; removed in v3.

### Changed
- OpenAPI streamed responses (SSE, JSONL, NDJSON, json-seq): an item that fails to decode is skipped and logged (rate limited) instead of ending the subscription with an error. The subscriber sees no event for it. Errors from the body itself still end the stream. `ir.OpenAPIStreamReader.Next` no longer returns decode errors; `OnSkip` reports them.
- REST ingress: an OpenAPI or GraphQL upstream that fails on a context deadline answers 504 (was 500), and one that fails on cancellation answers 499 (was 500). `gat.ErrorCode` now checks `context.Canceled` / `DeadlineExceeded` ahead of a `GetStatus()` method, so the gRPC ingress gives DeadlineExceeded / Canceled for the same errors (was Internal).
- Base64 validation (`WithValidation` / gat `Validation`) now also covers multipart string parts that are not file uploads, and `oneOf` / `anyOf` with several branches (passes when any branch of matching JSON type accepts). Responses are checked in `warn` mode only and never fail a call.
- **GraphQL error extensions default to gat's shape**, `{status: 404, code: "not_found"}`: the lower-case gRPC code the gRPC and REST ingresses give the same error, plus its HTTP status, on every dispatch error. Was the upper-case `Code` name on a Reject and no code otherwise; an upstream 409 is now `already_exists` (was `INVALID_ARGUMENT`). Planned for v3, moved forward.
- Proto list fields render non-null elements: `[Book!]` (was `[Book]`), in GraphQL and in the OpenAPI export. A proto list element can never be null. Input lists now refuse a null element at validation.

### Deprecated
- `WithConnectErrorCodes()` does nothing; its shape is the default.

### Fixed
- gat BYO OpenAPI dispatch errors carry the upstream HTTP status, so an upstream 404 / 409 / 503 is NotFound / AlreadyExists / Unavailable over gRPC and has `status` / `code` GraphQL error extensions, instead of Internal with none. Transport failures are 502, undecodable responses 502, argument validation 400.
- gRPC ingress: two proto slots declaring the same fully-qualified procedure were served by a random one per schema rebuild. The first slot in (namespace, version) order now serves it, and each rebuild logs one warning per service naming the serving and skipped slots.
- OpenAPI 3.1 to 3.0 downgrade: an operation whose security was only `mutualTLS` lost its `security` and inherited the document-level requirements, so it read stricter than the source. It now gets `security: []`; the original stays in `x-gwag-oas31` and returns on the way back to 3.1.
- OpenAPI export dropped nullability on fields it built from the IR (GraphQL, proto and MCP origins). A list element that may be null (`[Int]`, `[[Int]!]`) now renders `items` with `nullable: true` (3.0) or `type: [X, "null"]` / `oneOf: [$ref, {type: null}]` (3.1); a `$ref` element becomes `allOf: [$ref], nullable: true`. A required-but-nullable field renders nullable. Re-ingest gives the same nullability.
- Cross-kind OpenAPI export (GraphQL or proto origin): an op's list parameter, list request body and list response exported as the element schema. They export as arrays now; map args as objects.

### Migration
- GraphQL clients that match `extensions.code` against upper-case names (`NOT_FOUND`) must match lower-case gRPC codes (`not_found`), or the server sets `WithLegacyErrorCodes()` until they do. Codes can also differ beyond case: an upstream 409 is `already_exists`, an upstream 502/503/504 is `unavailable`.

## v2.10.0 — 2026-11-06

Nested lists and maps: `[][2]float64`, `[[T]]` and map of map render and dispatch correctly over GraphQL, OpenAPI and gRPC, and inline `JSON` literals parse.

### Added
- **`ir.TypeRef.List` / `ir.ListType`** (experimental): the element of a repeated slot can itself be a list, with its own element nullability. `TypeRef.IsList()` and `TypeRef.Leaf()` go with it. `ir.IsListRow(md)` and `ir.IsMapValueBox(md)` identify the proto row and map-value boxes.

### Fixed
- Nested lists flattened. An OpenAPI array of array (huma `[][2]float64`), a downstream-GraphQL `[[T]]`, and an MCP array of array rendered as `[T]`, so a query that sent `[[1,2]]` failed validation. They now render as nested GraphQL lists in both directions, export as nested OpenAPI arrays, and export to proto as a repeated `<Field>Row { repeated T value = 1; }` box. gRPC ingress (gat huma ops, and gwag OpenAPI / GraphQL slots) unboxes rows on the way in and boxes them on the way out, so the handler or upstream sees plain nested arrays.
- Map of map over gRPC ingress. gat huma ops and gwag OpenAPI / GraphQL slots took a `map<K, map<K, V>>` through its `<Field>Value` proto box without unboxing, so handlers and upstreams saw `{"a":{"value":{...}}}` and responses came back empty. Boxes now convert in both directions.
- gat gRPC ingress: a huma map with 64-bit integer values (`map[string]int`) failed to bind, since protojson sends int64 as a decimal string and map values had no string-to-number path. Maps are now walked like structs.
- An inline literal for a `JSON` or custom-scalar argument (`cells: {a: {x: 1}}`) reached handlers and upstreams as GraphQL AST nodes; gat failed to bind it. It now parses to plain values (`ir.JSONLiteral`, experimental). A variable nested inside such a literal is refused at validation; pass the whole argument as a variable.

## v2.9.0 — 2026-10-31

Relay deploys and sub status: `Relay.Shutdown` closes sockets cleanly, and the generated runtime reports each subscription's real state and retries failures.

### Added
- **`Relay.Shutdown(ctx)`** sends close 1001 ("server restarting") to every socket, closes them, and answers new ones with 503, so a deploy is not a 1006 for every client. `http.Server.Shutdown` does not touch hijacked connections: call it from `srv.RegisterOnShutdown`.
- **Relay generated runtime: per-sub status.** `useSub` returns `{status, error}`, and `subscribeRaw` takes an `onState` callback: `pending`, `subscribed` (the relay acked), or `failed` (the mint threw or the relay refused the cap). `setMintRetry` tunes the retry.

### Fixed
- Relay generated runtime: a failed mint dropped the sub until the next reconnect, and a relay `err` frame was ignored. Both now retry with jittered backoff, 2 s to 60 s, while the sub is mounted and the socket is open.

## v2.8.0 — 2026-10-31

Relay liveness and cheap compression: a `ping` op, a heartbeat and live state in the generated runtime, and `WithCompression`, which compresses a fan-out once rather than once per socket.

### Added
- **`relay.WithCompression()`** negotiates permessage-deflate (no context takeover) on the multiplex relay's sockets. Off by default. A data frame is compressed once per event and sub id and shared among sockets, so a fan-out does not compress per socket.
- **Relay `ping` op.** A client frame `{"op":"ping","id":…}` gets `{"op":"pong","id":…}`, so a browser (which cannot send WebSocket ping control frames) can keep a socket alive through a proxy idle timeout and detect a dead one. Before this, the relay answered `ping` with `{"op":"err","err":"unknown op"}`.
- **Relay generated runtime: heartbeat and live state.** The runtime pings every 20 s, replaces a socket that stops answering, and exports `useLiveSocket`, `subscribeLive`, `liveSnapshot` and `setHeartbeat`. React 18 or later is required for `useLiveSocket`.
- Relay generated runtime: wire sub ids are `<channel>#<n>`, so sockets on a channel can share compressed frames. No relay change is needed; a mismatch of runtime and relay versions works.

## v2.7.0 — 2026-10-31

OpenAPI 3.2 ingest, a 3.0 / 3.1 export option with down-conversion, base64 validation, and one pub/sub transport under gat and gwag.

### Migration
- **OpenAPI `format: byte` outside `multipart/form-data` is now a GraphQL `String`**, not `Upload`, and `contentEncoding: base64` ingests the same way. Clients pass base64 text. It used to reach the upstream as a multipart body or query value holding a Go struct. `format: byte` in `multipart/form-data` is still `Upload`.
- **Proto `bytes` fields are base64 both ways** (proto3 JSON). GraphQL args used to take the raw string, and output was base64 on gwag's default path but the raw string on gat and gwag's map path. Clients that send raw text to a `bytes` arg must base64-encode it; gat clients reading `bytes` output must decode it. Input accepts standard or URL-safe base64, padded or not. Upload-marked `bytes` fields are unchanged.
- **Standalone gwag gateways have pub/sub.** `ps/v1` appears in the schema, admin service lists and MCP tools without `WithCluster`. Tests that count services or slots see one more.
- **`WithChannelAuth` patterns** with a `>` before the last token, or an empty token, make `New` panic. Write `a.>` (rest of the channel) or `a.*.b` (one token).

### Added
- **OpenAPI base64 validation** (experimental). Args declared `format: byte` or `contentEncoding: base64` are checked before dispatch. `WithValidation("strict"|"warn"|"off")` (gwag), `Validation(...)` (gat); `strict` is the default, so bad base64 fails the call without reaching the upstream.
- **OpenAPI version of the schema route** (experimental). `WithOpenAPIVersion("3.0"|"3.1")` (gwag), `OpenAPIVersion("3.0"|"3.1")` (gat) or `?openapi=3.0|3.1` write every spec in that version. `3.1` writes `"openapi": "3.1.0"` with JSON Schema 2020-12 forms: `nullable` becomes a `"null"` type entry, boolean exclusive bounds become numbers, a schema `example` becomes `examples`; a 3.2 source is converted down. `3.0` converts 3.1 and 3.2 sources (huma writes 3.1.0) down to `"openapi": "3.0.3"`, for client generators that read only 3.0; what 3.0 cannot express is kept in `x-gwag-oas31`, `x-gwag-oas32`, `x-webhooks`, `x-additional-operations` and `x-item-schema`. Without the option or parameter the output is unchanged: synthesized specs 3.0.0, OpenAPI sources as declared. New `ir.RenderOpenAPIWith`, `ir.RenderOpenAPIOptions{Version}`, `ir.ParseOpenAPIVersion`, `ir.OpenAPI30Version`. See docs/gat.md "OpenAPI version" for every converted construct and which are lossy.
- OpenAPI ingest reads `x-additional-operations` (QUERY and custom methods) and `x-item-schema` (streamed responses), so a 3.0 spec written by gwag registers with the same operations as its source, on GraphQL, gRPC and REST ingress.
- **OpenAPI 3.2 `query` and `additionalOperations`.** A QUERY operation becomes a GraphQL Query field with a `body` arg; a custom method becomes a Mutation. gwag, gat and REST ingress send the declared method and body upstream. HEAD / OPTIONS / TRACE / CONNECT operations are still skipped, now with a warning at registration (new `ir.UnsupportedOpenAPIOperations`). Cross-kind OpenAPI 3.0 export puts these methods under the `x-additional-operations` Path Item extension.
- **OpenAPI 3.2 streamed responses as GraphQL subscriptions.** An upstream OpenAPI operation whose success response has `itemSchema` on `text/event-stream`, `application/jsonl`, `application/x-ndjson` or `application/json-seq` ingests as a subscription (one upstream request per subscriber), in gwag and in gat BYO-IR registrations. gwag also relays it on `IngressHandler` in the declared media type and serves it as a server-streaming gRPC method; streams count against `MaxStreams` / `MaxStreamsTotal`. An operation that also offers `application/json` stays unary. New `ir.OpenAPIStreamOf`, `ir.OpenAPIStream`, `ir.NewOpenAPIStreamReader` (experimental). See docs/gat.md "Streamed responses from an upstream spec".
- **`gat.Bus`** (experimental): one pub/sub transport interface under gat's `PubSub` and gwag's `ps.pub` / `ps.sub`. Implementations `gat.NewLocalBus`, `gat.NewPeerMeshBus` (what `EnablePeerMesh` installs), and `Gateway.UseBus` to plug one in. `gat.MatchChannel` is the shared NATS-style matcher; `gw/gat/bustest` is a conformance suite for new buses.
- **`gw/gat/gatnats`** (experimental): `gatnats.New(nc)` is a `gat.Bus` over a NATS connection, in its own package so `gat` does not import nats.go.
- **Single-node pub/sub.** A gwag gateway without `WithCluster` installs the `ps` slot and serves `ps.pub` / `ps.sub` in-process.
- **Pub/sub degrade mode.** In cluster mode, when the NATS connection is down, `ps.pub` / `ps.sub` deliver on this node only and switch back to NATS on reconnect. New gauge `go_api_gateway_pubsub_bus_degraded`; `HealthHandler` body gains `pubsub` (`nats` / `local` / `local_degraded`) and `degraded: true` while degraded (status code unchanged). See docs/pubsub.md "Transport".

### Changed
- OpenAPI ingest: a nullable `$ref` (`allOf: [$ref]` or a one-branch `oneOf` with `nullable: true`, or the 3.1 `oneOf: [$ref, {type: null}]`) now becomes a nullable field of the referenced type. It used to fall back to a scalar, so the GraphQL type of such fields changes.
- **Subscription errors keep their extensions.** An error a subscription dispatcher returns before the stream starts (e.g. a proto stream over `MaxStreams`) now carries `extensions.code` on the GraphQL `error` frame (was message only).
- **Standalone gwag gateways** now have the `ps/v1` slot: the schema includes `ps.pub` (Query) and `ps_sub` / `ps_stable_sub` (Subscription), and `ps/v1` appears in admin service listings, service stats, and the MCP schema tools, as it already did in cluster mode. `WithChannelBinding` without a cluster no longer panics in `New`.
- **Channel patterns with a `>` that is not the last token** (e.g. in `WithChannelAuth` / `WithChannelBinding`) now match nothing, as in NATS and gat. gwag used to treat such a `>` as "match the rest". `New` now panics on such a `WithChannelAuth` pattern (or one with an empty token): the rule would match nothing, and its channels would fall back to the default HMAC tier, which can be weaker than the tier the rule declared.

### Fixed
- **Repeated and map fields of a proto request message** rendered as a scalar GraphQL arg (`xs: Int`), so a list could not be sent. They are now `[T]` args, and map fields take the JSON scalar.
- **Unset proto fields with presence** (proto2 `optional`, proto3 `optional`, oneof members) read as zero values on gwag's default GraphQL path, and a proto2 enum without a 0 value read as `0`. They now read `null`, as on the map path and in protojson.
- **Proto `map<K,V>` fields** in gRPC args and responses (gwag and gat) panicked in the codec. They now convert as a JSON object: string keys, values in proto3 JSON form (enum names, base64 bytes, 64-bit integers as strings).
- **`uint64` / `fixed64` args** above 2^63-1 were refused, and negative values wrapped. They now parse over the full unsigned range, and a negative value is an error. `uint32` args refuse negative values too.
- `ClusterOptions.ClientListen` with port 0 now picks a free port. natsd read 0 as its default 4222.
- **docs/pubsub.md** showed `ps.pub` as a `Mutation` returning `Boolean!` and `ps.sub` nested under `Subscription.ps`. The real fields are `Query.ps.pub(...)` returning `Gwag_Ps_V1_PubResponse` and `Subscription.ps_sub(...)`, with `ts` as a string and `payloadType` in camelCase.
- **docs/gat-pubsub.md** described gwag pub/sub as durable; it is NATS core, without persistence or replay.

## v2.6.0 — 2026-10-30

gwag's GraphQL and gRPC ingress now run on gat's: one request path, so gwag gains batching, Connect and gRPC-Web.

### Migration
- **gwag GraphQL clients that send malformed requests** now get 400 instead of 200 with errors. This covers invalid JSON, an empty query, and `variables` that is not an object.
- **gat `MaxOperations` refuses the whole request.** This applies to a document or to a batch counted as a whole. Before, the first n operations ran and the rest failed. Raise `MaxOperations` if a client sends more.
- **Status codes are more specific.**
  - gRPC clients of OpenAPI and GraphQL upstreams see AlreadyExists, Unavailable and similar codes where they saw InvalidArgument or Internal.
  - REST clients see the upstream's own HTTP status where they saw 400 or 500.
  - gat handlers that return a `*connect.Error` or a gRPC status keep that code where they got Internal.
- **Pub/sub auth failures** carry `PERMISSION_DENIED` in `extensions.code` (none before).

### Added
- **Batched GraphQL requests.** A POST body that is a JSON array runs each document in order and answers with an array of results; `WithMaxOperations(n)` also caps the batch: at most `n` documents, and at most `n` operations summed over them (over the cap, the whole batch is refused with 400 and nothing runs). (The GraphQL handler now runs on gat's request path.)
- **gat ingress hooks** (experimental). `PreRequest`, `WSUpgrade`, `GraphiQL`, `ParseContentType`, `AcceptStringVariables`, `UsePlanCache`, `EchoComplete` let a host wrap gat's GraphQL handler; see docs/gat.md "Ingress hooks". New `gat.Request`, `gat.RequestHook`, `gat.RequestParser`.
- **Connect and gRPC-Web ingress.** `ConnectHandler()` (experimental) serves the routes `GRPCUnknownHandler` serves over Connect, gRPC-Web and gRPC on an `http.Handler`. Both now run on gat's gRPC ingress; see docs/operations.md "gRPC, Connect and gRPC-Web".
- **gat gRPC routes from the host** (experimental). `SetGRPCRoutes` serves host-supplied methods (`gat.GRPCRoute`) over Connect, gRPC and gRPC-Web (`GRPCHandler`) and on a grpc-go server (`GRPCStreamHandler`); the table swaps atomically. `PreCall` hooks every gRPC call; `gat.ErrorCode` is the one error-to-code mapping both use. See docs/gat.md "gRPC routes you supply".
- **`WithConnectErrorCodes()`** (experimental). GraphQL dispatch errors carry gat's extensions shape, `{status, code: "not_found"}` (lower-case gRPC code, as the gRPC and REST ingresses classify the error), instead of `{code: "NOT_FOUND"}`. Default stays upper case until v3. New `ir.RuntimeOptions.WrapError`.
- **`gat.HTTPStatus(code)`** (experimental). A gRPC / Connect code as an HTTP status, by the Connect protocol's table.

### Changed
- **GraphQL endpoint: 400 on bad input.** A body that is not valid JSON, an empty or missing query, or `variables` that are not an object (a JSON string holding one is still accepted; invalid `variables` on GET included) now answer 400 instead of 200 with a GraphQL error or silently dropped variables.
- **GraphQL endpoint: other input changes.** A multipart body over `WithUploadLimit` answers 413 (was 400). On POST, `query` / `variables` in the URL no longer override the body. A WebSocket upgrade without the `graphql-transport-ws` subprotocol is accepted and closed with 1008 (was served as an HTTP request).
- **gat `MaxOperations` refuses the whole document.** A document selecting more operations than the cap now fails validation and nothing runs (was: the first `n` ran and the rest got field errors). In a batch the cap counts the operations of all its documents together: a batch over it is refused whole with 400.
- **gRPC ingress: more specific status codes.** An OpenAPI or downstream-GraphQL upstream's HTTP error status now picks the gRPC code (`gat.ErrorCode`): 409 AlreadyExists (was InvalidArgument), 412 FailedPrecondition, 413 ResourceExhausted, 501 Unimplemented, 502/503/504 Unavailable (were Internal). GraphQL `extensions.code` is unchanged.
- **REST ingress: upstream statuses relayed.** `IngressHandler` answers a failed dispatch with the upstream's own HTTP status (was: 4xx other than 400/401/403/404/429 became 400, every 5xx became 500). An error with no HTTP status uses `gat.HTTPStatus(gat.ErrorCode(err))`: a gRPC upstream's status picks the REST status (was 500 for all); a cancelled or timed-out call is 499 / 504 (was 500).
- **gat gRPC error codes.** A handler error that is a `*connect.Error` or carries a gRPC status keeps its code (was Internal unless it had an HTTP status); `context.Canceled` / `DeadlineExceeded` answer Canceled / DeadlineExceeded (was Internal). Wrapped errors are unwrapped.
- **Pub/sub auth failures carry a code.** A `ps.pub` / `ps.sub` refused by channel auth (HMAC or delegate) now fails with PermissionDenied: GraphQL `extensions.code` `PERMISSION_DENIED` (was none), gRPC PermissionDenied, REST 403. Messages are unchanged.
- **gat 413 carries `extensions.code`** (`BAD_REQUEST`), as gwag's does.

### Fixed
- **gRPC upstream timeouts recognised.** A gRPC upstream whose copy of the deadline reset the stream just before the gateway's own timer fired was reported as the upstream's DeadlineExceeded, not as the upstream timeout: no `upstream timeout after` message, and no count toward replica ejection.

## v2.5.0 — 2026-10-30

### Migration
- **gwag GraphQL endpoint limits.** A request selecting more than 64 operations is now refused, and a body over 1 MiB gets 413. If a client sends larger requests, set `WithMaxOperations(n)` / `WithMaxRequestBytes(n)`, or pass 0 to turn a limit off. gat had these defaults already.
- **gat with no schema.** A gat handler whose schema is not assembled yet answers 503 `NOT_READY` instead of 200 with an error.
- **Dependencies.** huma v2.40.0, grpc v1.85.0, mcp-go v1.4.0 and golang.org/x/net v0.62.0 are the new minimums.

### Added
- **`WithMetricPrefix(prefix)`.** Opt in to `gwag_*` Prometheus metric names; default stays `go_api_gateway_*` until v3.
- **Request limits.** `WithMaxOperations(n)`, `WithMaxRequestBytes(n)`, `WithMaxDepth(n)`, `WithoutIntrospection()` on the GraphQL endpoint; see docs/operations.md "Request limits". Shared with gat (`gw/internal/gqlguard`).
- **Trusted documents.** `WithTrustedDocuments(docs, enforce)` and `ParseTrustedDocuments`: persisted-document ids, Apollo APQ and GET by id, as in gat.
- **Upstream call timeouts.** `Timeout(d)` (per service),
  `WithUpstreamTimeout(d)` (gateway default) and
  `ServiceBinding.timeout_ms` (control plane) bound unary dispatch to
  gRPC, OpenAPI and downstream-GraphQL upstreams. Off by default.
- **Retry on a different replica** when a unary call provably never
  reached an upstream (connect refused, no connection). Delivered
  requests, 5xx and timeouts are never retried.
- **Replica ejection.** `WithReplicaEjection(failures, cooldown)`: a
  replica with 5 consecutive failures (default) gets no traffic for
  10 s (default). Fails open when every replica is ejected.
- **Integer scalars** (experimental). `gat.IntegerScalar(name, desc)` for a Go type's `huma.SchemaProvider`, or `x-gwag-scalar: <Name>` on an OpenAPI integer schema, renders that field as its own GraphQL scalar: a JSON number exact within ±(2^53-1), input as number or decimal string. REST stays integer/int64, proto int64. New `ir.TypeRef.ScalarName`, `ir.ScalarExtension`.
- **gat `VersionedOnly(true)`** (experimental). Render each GraphQL operation once, at `ns.v1.op`, without the unversioned `ns.op` copy. Default off. New `ir.RuntimeOptions.VersionedOnly`.
- **gat `SetSchema`** (experimental). Serve a host-assembled schema and replace it at run time; in-flight requests keep the schema they started with. A gat handler with no schema yet answers 503 `NOT_READY` (was 200 with a "Must provide schema" error).

### Security
- **Default request limits.** The GraphQL endpoint now refuses documents selecting more than 64 operations and bodies over 1 MiB (413). Raise or turn them off with `WithMaxOperations(0)` / `WithMaxRequestBytes(0)`.
- **GraphiQL no longer runs linked queries.** A browser GET with `?query=` executed the query server-side, outside the plan cache, so it skipped the request limits and the no-mutations-over-GET rule: a link could fire a mutation with the visitor's cookies. The page now only prefills the query.

### Fixed
- **Cluster puts retried.** Deprecate and MCP-config writes retry a put lost to a replica change instead of failing the admin call; the deprecated bucket now follows the cluster replica count.
- **uint64 proto fields.** A set `uint64` / `fixed64` field no longer panics on the map conversion path (gRPC ingress, subscriptions, pub/sub, runtime transforms); it renders as a decimal string.

## v2.4.0 — 2026-10-26

### Added
- **gat `@export` within one document.** A field reading a variable that
  another field of the same query exports runs after it: gat splits the
  document into stages at plan time and merges their data into one
  response in query field order. One request, one result type.
- **gat batched requests with `@export`.** A POST body that is an array
  of operations runs them in order; `@export(as: "x")` on a field passes
  its values (deduplicated; a list under a list) to the operations after
  it as `$x`. The answer to "fetch these, then the things they reference"
  in one round trip, without links or nested resolvers.
- **`ir.RuntimeOptions.Directives`** declares extra directives on the
  rendered schema; `ir.PrintSchemaSDL` prints them.
- **gat request attributes.** `gat.Attrs` is a bag scoped to the
  inbound request (GraphQL HTTP request, gRPC call, graphql-ws
  connection) that every fused operation shares;
  `gat.LockIfAbsentAndFill` computes a value once while concurrent
  callers wait, so a session lookup runs once per request, not once per
  operation. `gat.AttrsMiddleware` scopes REST requests.
- **gat parallel queries.** `ParallelQueries(n)` runs up to `n` query
  operations of one GraphQL request concurrently; mutations stay
  serial. Off by default.
- **gat request limits.** `MaxOperations(n)` caps operations per GraphQL
  request (aliases included; excess ones fail with 400, not dispatched).
  `MaxRequestBytes(n)` caps the GraphQL body.
- **gat trusted documents.** `TrustedDocuments(docs, enforce)` serves
  requests naming a document by `documentId`, the APQ `sha256Hash`
  extension, or `?documentId=` over GET; `enforce` refuses query text.
  `ParseTrustedDocuments` reads graphql-codegen's persisted-documents
  manifest.
- **gat combines fused operations' cache headers.** `Cache-Control`,
  `ETag`, `Last-Modified` and `Vary` from each operation's huma output
  merge into the GraphQL response: identical values pass through,
  otherwise the most restrictive combination; ETags combine into one
  weak ETag. GET with a matching `If-None-Match` gets 304.
- **gat `MaxDepth` and `DisableIntrospection`.** Validation rules run by
  the plan cache, so each distinct query is checked once.
  `DisableIntrospection` also stops serving `{prefix}/schema/*`.
- **gat `HookDispatch`.** A per-operation hook that receives the
  request context and returns the one the handler sees, plus a done
  callback with the error — for trace spans. No tracing dependency.

### Security
- **gwag refuses mutations over GET.** `GET /graphql?query=mutation…`
  ran the mutation upstream, cookies forwarded by `ForwardHeaders`
  included. It now gets 405 before execution, as GraphQL over HTTP
  requires.
- **gat refuses mutations over GET.** `GET {prefix}/graphql?query=mutation…`
  ran the mutation, so any page could trigger one with a visitor's
  cookies (a link or an `<img src>`; `SameSite=Lax` still sends cookies
  on top-level GETs). A GET whose operation is a mutation now gets 405
  before anything runs; GraphQL over HTTP forbids them there.

### Fixed
- **OpenAPI array query parameters and array responses keep their list
  type.** Ingest dropped it: `?ids=a&ids=b` became a `String` argument
  and a JSON-array response a single object (fields read as null), in
  gat and gwag, over GraphQL and gRPC. Outbound OpenAPI calls now send a
  list argument as repeated keys instead of `ids=[a b]`, and gat's gRPC
  ingress answers list operations under the response message's `value`.
- **gat GET requests read `variables` and `extensions`.** They were
  ignored, so a GET query with variables failed.
- **gat `ObserveDispatch` now fires for gRPC calls.** gRPC ingress
  invoked handlers directly and was never observed; observation now
  wraps the handler invocation both surfaces share.

### Changed
- **GraphQL and proto types change for OpenAPI array parameters and
  array responses** (the fix above): `ids: String` → `ids: [String!]`,
  `listThings: Thing` → `listThings: [Thing!]`. Regenerate clients.
- **gat core API is stable**: `Gateway`, `New`, `ServiceRegistration`,
  `Handler`, `Register`, `RegisterHuma`, `RegisterSSE`, `RegisterGRPC`,
  `HandleMux`, and the `/graphql`, `/schema/*` and gRPC routes. The
  rest of `gw/gat` stays experimental (`docs/stability.md`).
- **gat runs at most 64 operations per GraphQL request** by default
  (`MaxOperations`); excess aliases fail with 400 instead of
  dispatching. `MaxOperations(0)` removes the cap.
- **gat refuses GraphQL bodies over 1 MiB with 413** (`MaxRequestBytes`
  default), matching huma's REST limit for the same operation. Set
  `MaxRequestBytes(0)` for no limit.
- **graphql-go fork v2.1.0**: `PlanCacheOptions.Rules`, `Plan.IsMutation`.
- **gat allocates less per request.** Mounted endpoints use the
  adapter's own request on humago/humachi/humamux/humaflow, and binary
  proto requests decode straight into the input struct (gatbench:
  GraphQL Get 88 → 74 allocs/op, Connect proto Get 69 → 59).

## v2.3.1 — 2026-10-22

### Security
- **gat runs huma's input checks on GraphQL and gRPC calls.** Parameter
  and body schema validation (`maxLength`, `pattern`, `minimum`, `enum`,
  formats, ...) and input `Resolve` methods ran over REST only; GraphQL
  and gRPC-ingress calls (unary, `RegisterSSE`, `Subscribe`) reached the
  handler with input REST rejects. A failure is now a 422, or the status
  a Resolver error carries, as GraphQL `extensions.status` or the mapped
  gRPC code.

## v2.3.0 — 2026-10-22

### Added
- **gat: `RegisterSSE`, the paired drop-in for huma's `sse.Register`.**
  One handler serves REST (Server-Sent Events), a GraphQL subscription
  over `graphql-transport-ws`, and a gRPC server-streaming method on
  `RegisterGRPC`, behind the op's huma middlewares. Several event types
  render as a GraphQL union and a proto message with one `oneof`.

### Deprecated
- **gat: `Subscribe`.** Use `RegisterSSE`, which defines the stream in
  huma and also serves it over REST.

### Fixed
- **Proto rendering of unions.** A service with a union type (OpenAPI
  `oneOf`) produced a descriptor set that failed to build
  (`"….AB" not found`), so gat's `RegisterGRPC` failed for it. A
  union now renders as a message holding one `oneof value`.
- **gat: `Subscribe` streams over gRPC.** v2.2.0 listed them as
  server-streaming methods in `/schema/proto` but `RegisterGRPC` did
  not mount them; they are now served.

## v2.2.0 — 2026-10-21

### Added
- **gat: `Subscribe` registers GraphQL subscriptions.** `gat.Subscribe[I, O]`
  takes a huma operation and a source `func(ctx, *I) (<-chan *O, error)`;
  the field is served over `graphql-transport-ws` on `{prefix}/graphql`
  (WebSocket upgrade on `GET`), with the op's huma middlewares applied.
  `gat.ConnectionInitPayload(ctx)` exposes the `connection_init` payload.

## v2.1.3 — 2026-10-21

### Security
- **gat: huma middlewares now run on GraphQL and gRPC dispatch.** An op
  registered with `gat.Register` called its handler directly over
  `/graphql` and gRPC ingress, skipping both `api.UseMiddleware` and
  `huma.Operation.Middlewares`. An op guarded only by a huma middleware
  (auth, role check) was open on those surfaces. The chain now runs in
  huma's order; a middleware that writes an error instead of calling
  `next` becomes a GraphQL error (with `extensions.status`) or the
  mapped Connect code. Middlewares see the transport request's headers,
  `Method()` is the op's method, `Param()` returns `""`, and
  `BodyReader()` is empty.

## v2.1.2 — 2026-10-11

### Fixed
- **SDL descriptions ending in `"` now parse.** A one-line description
  like `e.g. "match 0.97"` rendered as `"""…"match 0.97""""`, which
  closes the block string early; graphql-js and codegen rejected the
  whole schema. Such descriptions now use the multi-line form. An
  embedded `"""` is now escaped as `\"""` (was `\"\"\"`, which put
  the backslashes into the parsed description).
- **`RetractStable` and cluster `Register` survive a KV replica
  change.** The gateway raises the KV buckets' replica count as peers
  join; a put sent during that change could get no ack and fail after
  5s. For a retract, the local retract stayed applied but was not
  persisted; for a registration, the call failed. Both puts now retry
  with a 2s per-attempt timeout inside a 10s budget. Heartbeat TTL
  refreshes retry inside their existing 5s budget.

### Changed
- Go dependencies updated to current minor/patch versions: nats-server
  v2.15.1, nats.go v1.54.0, grpc v1.84.0, otel v1.47.0, mcp-go v1.2.1,
  prometheus client_golang v1.25.0, protoreflect v1.19.0 (v2 module
  v2.0.0 stable), golang.org/x/net v0.61.0. No source changes.
- UI: graphql 17; graphql-request replaced by a fetch client. GraphQL
  errors now read as the error text joined with "; ".

## v2.1.1 — 2026-09-15

### Fixed
- **Subscriptions no longer leak a goroutine per cancelled subscriber.**
  graphql-go v2.0.0 → v2.0.1. `runSubscription` stops reading once its
  context is cancelled; graphql-go's producer then blocked forever on
  its next result send, and its result channel never closed.
- **Cluster tracking retries after a failed start, and `Close` no longer
  hangs.** If the initial self-registration Put failed (for example,
  timing out while JetStream settles at boot), the half-started tracker
  stayed installed. The boot retry loop saw it and stopped, so the
  gateway ran without peer refresh, the reconciler or KV watches, and
  `Close` blocked forever waiting on loops that never started. `Close`
  also no longer hangs when it runs while that start is still in flight,
  as it can against the background start `ControlPlane` launches.

## v2.1.0 — 2026-09-02

### Changed
- **mcp-go v0.52.0 → v1.0.0, kin-openapi 0.138 → 0.149.** Both are
  0.x-major bumps and needed one-line source changes inside gwag. No
  gwag API changed.

## v2.0.1 — 2026-09-02

### Fixed
- **`gat` GraphQL responses set cookies again.** The handler emitted
  the cookie sink before it executed the plan, so the sink was always
  empty and every `Set-Cookie` was dropped. The request still returned
  200 with its data; only the header was missing, so a login mutation
  reported success and set no session. The REST surface was not
  affected. Present from v1.4.1 through v2.0.0.

### Changed
- Go and UI dependencies updated to current minor/patch versions.

## v2.0.0 — 2026-09-01

### Changed
- **Import paths gain a `/v2` suffix.**
  `github.com/iodesystems/gwag` → `github.com/iodesystems/gwag/v2`.
  Required, not cosmetic: gwag's exported API is typed in graphql-go
  values — `*graphql.Scalar`, `graphql.Output`, `*graphql.Schema`,
  `graphql.Fields`, `*graphql.ResolveInfo` — and those types now come
  from `github.com/IodeSystems/graphql-go/v2`. To Go, a type from the
  v1 path and the same type from the v2 path are different types, so a
  caller holding a v1 `*graphql.Scalar` can no longer pass it in. That
  is a MAJOR break under `docs/stability.md`, and v1.4.1 consumers stay
  frozen where they are until they choose to move.

- **graphql-go v1.2.0 → v2.0.0.** `ExecuteParams.ConcurrentThunks` was
  removed upstream; gwag never set it, so nothing here changed but the
  path.

### Fixed
- **Thunked resolvers no longer serialize under append-mode execution.**
  graphql-go's append walker awaited each thunk as its own resolver
  returned, so resolvers that start a goroutine and return a thunk
  waiting on it ran end to end instead of overlapping. A selection set
  now resolves every field before awaiting any thunk. Measured on 20
  fields sleeping 1 ms each: 21.8 ms → 1.49 ms.

### Added
- **`graphql.DoWriter` / `graphql.DoAppend`** are available from
  graphql-go v2 for writing a response body without building the
  `map[string]interface{}` result tree. gwag does not use them yet.

### Performance
- Plan-time allocation in graphql-go dropped: response-key JSON is
  built once per selection set on first append-mode use rather than
  once per field at plan time. `PlanQuery` on a 100-field query went
  325 → 224 allocs/op.

## v1.4.1 — 2026-08-18

### Security
- **The GraphQL parser now caps nesting depth.** Via
  `github.com/IodeSystems/graphql-go` v1.1.0 → v1.2.0. The parser
  descended one Go stack frame per nesting level with no limit, and a
  stack overflow in Go is a fatal runtime error that `recover` cannot
  catch — so a deeply enough nested document killed the gateway process
  rather than failing the request. Roughly three million levels (a ~6 MB
  body) were needed to reach it.

  `WithUploadLimit` did not stand in the way: it defaults to unlimited,
  and it gates the multipart and tus paths, not a plain
  `application/json` GraphQL POST. A stock gateway was exposed.

  The cap is `parser.DefaultMaxDepth` (1000), and gwag picks it up with
  no configuration — it parses with zero-valued `ParseOptions`, which
  selects the default. The limit counts *descent* only: sibling fields,
  list elements and object fields cost no depth, so wide documents are
  unaffected, and 1000 sits far above any real query. Selection sets,
  list values, input-object values and list types each recurse
  independently and all four are capped. Set `ParseOptions.MaxDepth`
  negative to disable the check for trusted input.
- **Three more hostile-query blow-ups are closed** in the same bump:
  syntax-error formatting is linear rather than quadratic,
  abstract-field selections plan lazily instead of exponentially, and
  the overlapping-fields validator terminates on cyclic fragment
  spreads. Each is driven by the query document alone.

## v1.4.0 — 2026-08-17

### Changed
- **gat's GraphQL ingress answers `200` for a query that resolved to
  errors**, where it previously answered `400`. An errors envelope is a
  successful transport exchange under GraphQL-over-HTTP, and this is
  what the full `gw/` gateway has always done — gat was the outlier.
  Transport-level rejections are unaffected: a body that isn't JSON, or
  one carrying no query, is still a `400`. Clients that branch on the
  HTTP status to detect a failed query must read the `errors` key
  instead.
- **gat's GraphQL ingress runs on a plan cache + append-mode executor.**
  It served every request through `graphql.Do` — re-parsing, re-validating
  and re-planning the query each time, then building a `map[string]any`
  result tree to encode. It now looks the query up in a
  `graphql.PlanCache` and runs `ExecutePlanAppend`, writing response JSON
  straight into a pooled buffer, the same path `gw/` moved to in v1.0.0.
  Measured on a 25-row list: 535µs → 119µs, 2180 → 462 allocs; a point
  lookup goes 271µs → 25µs, 1041 → 89 allocs. GraphQL error `extensions`
  (`status` / `code`) still reach the response envelope.
- **gat's Connect/gRPC ingress no longer routes through JSON or an
  intermediate map.** Requests were marshalled to JSON text with
  `protojson` and parsed back into a `map[string]any`, which was then
  bound into the handler's input struct by tag; responses went the other
  way, `json.Marshal` then `protojson.Unmarshal`. Three mount-time plans
  replace all of it: `bindPlan` writes proto fields straight into the
  input struct through cached field paths, `messageToArgs` walks a
  message directly when the bind plan declines, and an encode plan
  writes the response.

  Dropping the map also drops the repair work it required — `assignValue`
  existed largely to undo protojson's encoding, parsing a 64-bit integer
  back out of the string `"5"`. Reading the message directly means an
  int64 is an int64 the whole way.

  Each plan refuses to form for anything it cannot prove it handles
  identically — enums, proto maps, and any Go type with a custom
  JSON/text marshaler or unmarshaler (`time.Time`, `json.RawMessage`) —
  and that operation keeps the older path. Correctness never depends on
  the analysis being clever; only speed does. All three are held against
  their predecessors by differential tests, because `bindInput` silently
  skips what it cannot map and a divergence would surface as a handler
  reading a zero value rather than as an error.

  The per-request scan for the body argument also moved to mount time.
- **gat writes Connect responses straight to proto wire bytes.** The
  response was assembled as a `dynamicpb` message and handed to
  `proto.Marshal`. A memory profile of a 25-row response put roughly
  four fifths of the request's allocations in that arrangement:
  `dynamicpb.NewMessage` once per row, `protoreflect.Value` boxing per
  field, and proto's reflective `marshalMessageSlow`, which is the only
  marshaller available because `dynamicpb` carries no generated fast
  path. The encode plan already knows which Go field feeds which proto
  field, so the bytes are now emitted directly and no message is built.

  gat also mounts its own binary codec, which passes `AllowPartial` to
  `proto.Marshal` on the paths that still need it. proto3 has no
  required fields, so the initialization check it skips could only ever
  succeed while walking the whole message to find that out.

  Emitting the wire format means owning its rules — implicit presence,
  packed versus unpacked repeated fields, length-prefixed nested
  messages, sign-extended negative 32-bit varints. Each is asserted
  byte-for-byte against `proto.Marshal` rather than reasoned about,
  since a mistake yields output that still parses but means something
  else. Responses whose encode plan declines still take the old path.

  On a 25-row list: **Connect binary 100µs → 30µs, 429 → 129 allocs;
  gRPC-Web 87µs → 32µs, 390 → 137 allocs.** That moves gat from ~4.8×
  a hand-written connect-go service to ~1.4×. The JSON codec is
  unchanged — protojson needs a real message, so that path still
  materialises one.

- **The maintainer benchmark directory `perf/` is now `compare/`.**
  `bench/` and `perf/` are synonyms and neither name said which was
  which. `bench/` measures gwag against itself (renders `docs/perf.md`,
  driven by `bin/bench`); `compare/` measures gwag and gat against other
  tools (renders `compare/comparison.md` and
  `compare/gatbench/results.md`, driven by `compare/run.sh`). No shipped
  artefact moves — `docs/perf.md`, `bench/perf-scenarios.yaml` and the
  `bin/bench perf` subcommand keep their names.

### Fixed
- **gat's OpenAPI dispatch reused Go's `http.DefaultClient`**, whose
  `MaxIdleConnsPerHost` is 2. Past two concurrent in-flight requests it
  fell back to a fresh connection and TCP handshake per dispatch, so
  connection churn — not the upstream — became the ceiling. In the
  competitor sweep gat's OpenAPI scenario walled at 20k RPS with p99
  74ms where gwag, which has always pre-baked a tuned client for this
  exact reason, reached 50k. gat now uses the same defaults
  (`MaxIdleConnsPerHost` 1024, 90s idle timeout), shared package-wide
  so every dispatcher draws on one pool.

### Added
- `compare/gatbench/` — a separate Go module benchmarking gat's three
  surfaces against the tools you'd otherwise hand-write each with
  (gqlgen, connect-go, grpc-gateway) on one shared workload. Kept out
  of the root module so those dependencies stay out of every downstream
  `go.sum`. Results are spliced into `compare/README.md` and the root
  README by `compare/gatbench/report.sh`, so the published tables can't
  drift from the numbers.

## v1.3.2 — 2026-07-26

### Fixed
- gat now binds request parameters promoted out of an **exported embedded
  struct**. huma documents and binds them, and gat rendered them into the
  GraphQL schema and the proto request message — but `bindInput` matched
  tags against top-level field indices only, so the argument arrived and
  was silently dropped. Same zero-value failure as the unexported-embed
  trap, one layer down and on the GraphQL/gRPC path specifically. Tag
  lookup now carries a field path and descends exported embeds (matching
  huma), allocating pointer-embedded structs on the way.

## v1.3.1 — 2026-07-26

### Fixed
- **The v1.3.0 embedded-parameter check was over-broad and rejected
  working code.** The real huma rule is *exportedness*, not embedding:
  `_findInType` skips `!f.IsExported()` before it reads a tag, and an
  embedded field takes its name from its type — so embedding an
  **unexported** type (`scope`) hides every parameter inside it, while an
  **exported** embed (`Scope`) is documented and bound correctly. v1.3.0
  refused to mount on both. It now reports only what huma genuinely
  cannot reach: a parameter on an unexported field, or one sitting inside
  an unexported embedded struct (exportedness does not recover below an
  unexported embed). Error text and `docs/gat.md` corrected — the fix is
  to export the type, not to flatten the struct.

### Added
- `gat.CheckEmbeddedParams(types...)` — the same detector, exported, for
  inputs gat never captures: operations registered with plain
  `huma.Register`, or a huma codebase not using gat at all. gat cannot
  recover those Go types from the OpenAPI document precisely because the
  parameter is missing from it, so this is a test assertion you call
  yourself.

## v1.3.0 — 2026-07-26

### Added
- gat now **refuses to mount** when an operation declares request
  parameters on an anonymous embedded struct, naming every lost
  parameter and the fix. huma does not read `query` / `path` / `header`
  / `cookie` tags from an embedded struct — they are absent from the
  OpenAPI document *and* are never bound at runtime, so the handler
  silently receives zero values and any default it falls back to looks
  like correct behaviour. gat cannot repair it (huma owns parameter
  discovery) but it is the layer that notices, because GraphQL and proto
  are built from that same document. `g.AllowEmbeddedParams(true)`
  downgrades the check to a log warning while an existing codebase is
  flattened. Documented in `docs/gat.md` with a pointer from the README.

  This can newly fail a gateway that previously started — hence a minor,
  not a patch. If it fires, those parameters were already being dropped.

### Fixed
- UI build (`bin/build`) no longer falls back to `ui/fallback/`. Two
  generated-type aliases indexed `[number]` into a nullable array
  (`NonNullable<X['services'][number]>` instead of
  `NonNullable<X['services']>[number]`), which failed `tsc` and cascaded
  into implicit-`any` errors; fixing the types then surfaced a genuinely
  unguarded `inj.landings` (nullable in the schema) on the injectors
  page, which now renders the same placeholder for null as for empty.

## v1.2.1 — 2026-07-26

### Fixed
- Enum values now survive a round-trip into a dynamic proto message.
  `renderProtoEnum` prefixes the descriptor spelling with the enum type
  (`ADMIN` → `Role_ADMIN`) because proto scopes enum *value* names to
  the enclosing package, so two enums sharing a value would collide at
  files-registry build. Every other surface speaks the bare name, but
  both value converters looked the bare name up directly against the
  prefixed descriptor and failed with `unknown enum value "ADMIN" for
  pets.v1.Role` — any cross-format call carrying an enum into gRPC
  errored. New `ir.EnumValueByExternalName` bridges the two spellings
  (proto-origin enums keep verbatim names, so both are tried) and both
  converters go through it.
- Proto rendering of map fields. `map<K,V>` has no standalone type in
  proto3 — it is sugar for a nested `<Field>Entry` message marked
  `map_entry` plus a `repeated` field — and the canonical render path
  left that arm unimplemented. Because the empty `case` shadowed the
  `default` arm, a map produced a field with **no type at all** and
  `FileDescriptorSet` construction failed with `cannot resolve type:
  invalid name reference: ""`, so a gat server with a Go `map` anywhere
  in a request or response body would not start. Every other shape
  proto cannot express degrades to `string`; maps were the one that
  turned that into a hard failure.

  Maps now render properly, including **arbitrary nesting**:
  `map<string, map<string, map<string, T>>>` boxes each inner map in a
  synthesised `<Field>Value` wrapper, since proto3 forbids a map as a
  map value. Non-integral map keys degrade to `string` (proto restricts
  keys to integral and string types), and a value shape proto still
  cannot express degrades to `string` rather than to nothing.

## v1.2.0 — 2026-07-13

### Fixed
- OpenAPI / MCP ingest now numbers synthesised enum values 0-based in
  declaration order instead of leaving every value at `0`. The proto
  renderer reads `EnumValue.Number` verbatim, so the old all-zero
  numbering failed `FileDescriptorSet` construction ("conflicting
  non-aliased values on number 0") and kept a gat server from starting
  whenever an ingested schema had a string enum field.
- OpenAPI `nullable: true` (and the 3.1 `type: [..., "null"]` spelling)
  now maps onto GraphQL nullability: a field is rendered non-null only
  when it is required *and* not nullable. A required-but-nullable field
  previously rendered `T!` and errored at query time when its value was
  null.
- `{prefix}/schema/graphql` now answers introspection `POST` queries by
  delegating to the GraphQL execution handler (the `GET` view still
  serves SDL / `?format=json`). graphql-codegen and similar tools
  introspect via `POST`, so they can target the documented schema URL
  instead of getting a 405.

## v1.1.0 — 2026-05-31

### Added
- Admin UI "Sign Token" panel — a GUI for `gwag sign`. A form (channel,
  TTL, optional kid) calls the existing `signSubscriptionToken` admin op
  and shows the returned hmac / timestamp / kid for an operator to hand
  to a subscription client. Bearer-gated like the other admin writes.
- `gateway.WithDestructiveReads(paths...)` — opt specific GET/HEAD paths
  into the admin-auth gate (for reads that have side effects or expose
  sensitive data), instead of `AdminMiddleware` treating every GET as a
  public read. Exact match, or prefix with a trailing `*`. The gate
  applies wherever the path is reached, including the `admin_*` GraphQL
  field that dispatches a GET to it. See
  [`docs/admin-auth.md`](./docs/admin-auth.md).
- Global `gwag` context fallback. When a directory has no project-local
  `./.gw/credentials.json`, login resolution falls back to
  `~/.config/gwag/credentials.json` (XDG_CONFIG_HOME-aware) — kubectl-
  style, so a login set once globally applies in every directory unless
  a project overrides it. `gwag login` / `logout` / `use` take `--global`
  to manage that file; `gwag context` prints the resolved source path;
  `gwag up` still writes the project-local context.
- OAuth/JWT token-exchange outbound auth. `gateway.TokenExchangeClient`
  / `TokenExchangeConfig` / `NewTokenExchangeTransport` perform RFC 8693
  token exchange: the inbound caller's bearer (read from the HTTP request
  or the gRPC ingress metadata) is swapped at a configurable issuer for
  an upstream-scoped token, cached until shortly before expiry (bounded
  by `MaxCachedTokens`; concurrent misses coalesce via singleflight
  without holding the cache lock during the network call) and attached
  outbound.
  Preserves caller identity while re-minting for the upstream's
  audience — the third outbound-identity mode next to `ForwardHeaders`
  (passthrough) and `ServiceAccountTransport` (gateway's own identity).
  Install via `WithOpenAPIClient` / `OpenAPIClient`. See
  [`docs/admin-auth.md`](./docs/admin-auth.md).
- Service-account outbound auth helper. `gateway.ServiceAccountTransport`
  (an `http.RoundTripper`) + the `ServiceAccountClient` shortcut and
  `TokenSource` / `StaticToken` attach the gateway's *own* credential to
  outbound OpenAPI / downstream-GraphQL dispatches — distinct from
  forwarding the caller's token. Install via `WithOpenAPIClient` /
  `OpenAPIClient`. Defaults to `Authorization: Bearer <token>`; header +
  scheme are configurable. See [`docs/admin-auth.md`](./docs/admin-auth.md).
- `gwag --admin-data-dir DIR` flag. Persists (and reloads) the boot
  admin token to `<DIR>/admin-token` for ad-hoc `gwag` startups, mirroring
  the example gateway and `gwag up`. A stable token means
  `gwag sign --gateway --bearer $(cat <DIR>/admin-token)` works against a
  local gateway instead of falling back to local `--secret HEX` signing.
- Static `--openapi` / `--graphql` registration flags for the `gwag`
  command, alongside the existing `--proto`. `--openapi SPEC=[NS@]URL`
  ingests a spec (file or http URL) and forwards to the upstream base;
  `--graphql [NS@]URL` introspects a downstream GraphQL endpoint at
  boot. Both repeatable; compose with `--control-plane` runtime
  registration. A CLI-driven static pipeline no longer needs the
  control plane for those two kinds.
- SDL-visible annotation carriage. An upstream author can attach
  custom directives to an operation / type / field — `x-gwag-annotations`
  on an OpenAPI (incl. huma) operation or schema, or a `@gql Name(args)`
  proto leading comment — and gwag carries them verbatim into every
  egress: real GraphQL SDL directives (with synthesized `directive`
  declarations so the document stays valid), `x-gwag-annotations` on the
  rendered OpenAPI, and `@gql` comments in the proto SDL view. Metadata
  only; runtime policy stays in transforms. New surface: `ir.Annotation`
  / `ir.AnnotationArg`, `ir.Operation/Type/Field.Annotations`,
  `ir.AnnotationIndex` + `ir.NewAnnotationIndex`,
  `ir.RuntimeOptions.AnnotationSink`, and `ir.PrintSchemaSDL` now takes
  an optional `*AnnotationIndex`. Two limits: GraphQL is a destination
  only (introspection can't carry applied directives, so downstream
  GraphQL directives can't be read), and the directives appear in the
  served SDL but not the introspection JSON. See
  [`docs/directives.md`](./docs/directives.md).
- `@ref` source-of-truth markers. A `@ref
  <workspace-relative-path>[:<symbol>]` Doxygen tag an upstream author
  attaches to an operation / type / field is now captured at ingest
  (proto leading comment, OpenAPI `x-ref` extension, or GraphQL
  description line) into the new `ir.Operation/Type/Field.Ref` field and
  re-emitted across every format the gateway serves: a `@ref` line in
  the GraphQL SDL + introspection descriptions, `x-ref` on OpenAPI
  operations, and a method leading comment in the proto SDL view. The
  marker is propagated, never synthesized — it carries through unchanged
  so [tslsmcp](https://github.com/iodesystems/tslsmcp) can link
  generated artifacts back to source. Purely informational; runtime
  behavior unchanged. First marker wins (multi-source deferred).
- gat pubsub. The embedded `gat` translator gains a publish/subscribe
  primitive — `Gateway.PubSub()` with `Publish` / `Subscribe` and
  NATS-style channel patterns (`*` one segment, `>` the rest),
  best-effort buffered delivery. `EnablePeerMesh(PeerMesh{Peers,
  Auth})` adds best-effort cross-node fanout: `Publish` fire-and-
  forgets the event to every peer gat over HTTP (HMAC-signed), and
  each peer fans it out local-only — one hop, no re-broadcast.
  Per-peer bounded queue + circuit breaker so a dead peer never
  stalls the publisher. `RegisterHTTP` / `RegisterHuma` mount a
  WebSocket subscribe stream at
  `{prefix}/_gat/subscribe?channel=PATTERN`, plus the internal
  peer-receive endpoint. `EnableSubscribeAuth(secret)` gates the
  subscribe endpoint behind HMAC tokens minted by
  `gat.SignSubscribeToken` — a key independent of the peer-mesh
  `Auth`. `(*gat.Gateway).SignSubscribeToken(channel)` is the
  import-boundary method form: server-side code holding the gateway
  signs against the configured secret without threading it (errors if
  `EnableSubscribeAuth` is unset). `gat.Gateway` gains `Close()`. See
  [`docs/gat-pubsub.md`](./docs/gat-pubsub.md). Static peer list
  only — a dynamic `PeerProvider` is a followup.

### Changed
- OpenAPI ingest now maps inline (non-`$ref`) object variants in a
  `oneOf` / `anyOf` to real GraphQL union members instead of collapsing
  the union to a JSON scalar. Each inline object variant is synthesised
  as a named type (`<hint>VariantN`), so it also round-trips back out as
  a named OpenAPI component. Non-object variants (scalars) still fall
  back, since a GraphQL union can only hold objects.
- Outbound dispatches now propagate distributed-tracing / correlation
  headers (W3C `traceparent` / `tracestate` / `baggage`, B3,
  `x-request-id`, AWS / GCP trace headers) from the inbound request, so
  a trace survives the gateway hop without configuring OpenTelemetry.
  OpenAPI / downstream-GraphQL forward them as HTTP headers alongside
  the auth allowlist; proto / gRPC dispatch bridges them onto the
  outbound gRPC metadata (inbound source is the HTTP request, or the
  incoming gRPC metadata on the gRPC ingress). An OTel `TracerProvider`,
  when set, still overwrites `traceparent` with the gateway's span
  context. An empty `ForwardHeaders()` opts out of HTTP forwarding,
  trace headers included.

### Removed
- **BREAKING (SemVer deviation):** `ir.RenderGraphQL(svcs) string` is
  removed. It shipped `// Stability: stable` in v1.0.0, so strictly this
  is a 2.0 change — we are making a deliberate exception in this minor
  because it had **zero non-test callers** and silently disagreed with
  the served schema (flat output on `Query`, skipping the
  namespace/version projection and descriptions the runtime path
  applies). The served `/schema/graphql` SDL has always come from the
  runtime path, not this function. **Migration:** build the schema with
  `ir.RenderGraphQLRuntime(svcs, registry, opts)` and serialize with
  `ir.PrintSchemaSDL(schema)`. If you need the old flat renderer, pin to
  `v1.0.x`.

### Fixed
- gat embedded dispatch — in-process huma handler results are now
  JSON-normalized before GraphQL resolution. Previously the raw Go
  value was handed to the graphql-go runtime, so custom
  `json.Marshaler` types and sealed-union responses (`oneOf` +
  discriminator) could not resolve. (`gw/gat/dispatch_inproc.go`)
- gat OpenAPI-origin enums — the graphql-go runtime value for an enum
  member now binds to the enum name (string) rather than the default
  ordinal number, so enum fields in JSON-shaped data resolve instead
  of returning null. (`gw/ir/render_graphql_runtime.go`)
- gat bind — protojson-encoded numbers (int64/uint64 land as JSON
  strings to preserve precision past `Number.MAX_SAFE_INTEGER`) now
  coerce into numeric Go fields with bounds-checked `strconv` parsing,
  both at top-level args and recursively through nested body structs
  and slices. Consumer huma input structs can declare `int64` /
  `uint64` fields directly without ad-hoc `string` shims at every
  call site. (`gw/gat/dispatch_inproc.go`)

## v1.0.0 — 2026-05-16

### Added
- Downstream MCP server ingestion — a fourth ingest kind alongside
  proto / OpenAPI / GraphQL. `gw.AddMCP(transport, target, opts...)`
  connects to an MCP server, runs `tools/list`, and re-exposes each
  tool as a GraphQL Mutation; `tools/call` dispatches at request
  time. Transports: `MCPStdio` (subprocess), `MCPHTTP` (Streamable
  HTTP), `MCPSSE`. CLI: `gwag --mcp-upstream NS:TRANSPORT:TARGET`
  (repeatable, also on `gwag up`). New public symbols `gw.AddMCP`,
  `gw.MCPTransport` + `MCPStdio` / `MCPHTTP` / `MCPSSE`, `ir.IngestMCP`,
  `ir.KindMCP`, `ir.MCPToolOrigin`. Tools-only — resources and
  prompts are not ingested. See [`docs/mcp.md`](./docs/mcp.md).
- `gwag --mcp` mounts the outbound MCP server at `/mcp` on the bare
  `gwag` command (previously only `gwag serve` / `gwag up`).
- Proto `bytes` field → `Upload` arg binding. Mark a `bytes` field
  with `[(gwag.upload.v1.upload) = true]` (extension declared at
  `gwag/upload/v1/options.proto`) and the gateway exposes it as a
  GraphQL `Upload` arg; the proto dispatcher reads the upload body
  (inline graphql-multipart-spec or tus-staged) into the field,
  capped by `WithUploadLimit`. Closes the proto-side gap in the
  upload story — OpenAPI `multipart/form-data` already mapped to
  `Upload`. New IR helper `ir.IsUploadField`; new public symbol
  `gw/proto/upload/v1.E_Upload`. Worked end-to-end in
  `gw/upload_proto_test.go`.
- `ir.AppendDispatcher` (gw/ir/dispatch.go) — optional capability
  interface for dispatchers that can emit their result as JSON bytes
  directly. The runtime renderer prefers `DispatchAppend` over
  `Dispatch` when a registered dispatcher implements it, routing
  through the fork's `ExecutePlanAppend` walker's `ResolveAppend`
  fast path (no per-field resolver tree, no full-tree map
  allocation, no leaf-emitter coercion round-trip). The built-in
  `protoDispatcher`, `openAPIDispatcher`, `graphQLDispatcher` (flat-
  upstream forwarder), and `graphqlGroupDispatcher` (nested-
  namespace forwarder) all implement it; the middleware chain
  (`backpressureMiddleware`, `quotaMiddleware`,
  `callerIDEnforceMiddleware`) passes the capability through. Adopters
  with BYO dispatchers (`gat.ServiceRegistration.Dispatchers`) opt in
  by implementing the method; plain `Dispatcher` continues to work
  unchanged.

  Measured impact (Ryzen 9 3900X, loopback, -benchtime=2s, single
  greeter / pets-style schema):

  | Bench | Before (Dispatch) | After (DispatchAppend) | Speedup |
  |---|---|---|---|
  | `BenchmarkProtoSchemaExec*`   | 436 µs / 68 KB / 937 allocs | 201 µs / 11.5 KB / 187 allocs | 2.2× / 5.9× / 5.0× |
  | `BenchmarkOpenAPISchemaExec*` | 391 µs / 68 KB / 937 allocs | 151 µs / 8.9 KB / 102 allocs | 2.6× / 7.6× / 9.2× |

  Fields whose return type contains a Union or Interface take the
  append path on graphql-origin (upstream resolves `__typename`,
  `prefixResponseTypenames` rewrites to the local prefix) and on
  openAPI-origin (the walker carries IR Service + type prefix to
  discriminate variants via `DiscriminatorProperty` / `Mapping`, then
  a required-fields heuristic, mirroring `IRTypeBuilder.unionFor`'s
  `ResolveType`). Proto-origin abstract returns stay on the Dispatch
  path until proto ingest synthesizes `TypeUnion` and the
  dispatcher carries the discriminator closure.

  New helper files: `gw/proto_append.go` (proto-message → JSON walker
  with selection projection + snake_case→camelCase renaming),
  `gw/openapi_append.go` (JSON-byte projector walking the local
  selection AST, type-aware for Union dispatch).
- `gwag serve --graphql URL [--mcp] [--mcp-include GLOB]`
  (gw/cmd/gwag/serve.go) fronts one downstream GraphQL service with
  the full gateway — metrics, backpressure, subscription proxy, and
  an optional `/mcp` mount. `--openapi` and `--proto` keep using the
  lighter gat translator. README "How to use it" lists all four
  shapes (standalone, gat, MCP exposure, CLI shortcut).
- `gw.WithMCPInclude(globs...)` / `gw.WithMCPExclude(globs...)` /
  `gw.WithMCPAutoInclude()` (gw/gateway.go) seed the MCP allowlist at
  construction. Operators declare which operations agents can call
  before any runtime admin edit, so the `/mcp` endpoint serves a
  meaningful surface from the first request without an out-of-band
  admin POST. Globs are dot-segmented (`*` matches one segment, `**`
  matches any number). Internal `_*` namespaces remain filtered first;
  neither Include nor AutoInclude can override that. Runtime
  `/api/admin/mcp/*` edits still override the seed.
- `gw.MountMCP(mux, opts...)` and `gateway.MCPPath(path)`
  (gw/mcp_server.go) wrap `MCPHandler()` in `AdminMiddleware` and
  register it on a `*http.ServeMux` in one call. Default path
  `/mcp`; override with `MCPPath`. Used by `gwag up` and the multi
  example so the standard gwag binary exposes MCP out of the box.
- `mcpIncludeRemove` and `mcpExcludeRemove` admin huma operations
  (`POST /api/admin/mcp/include/remove`, `POST /api/admin/mcp/exclude/remove`)
  — explicit removal sibling to the existing include / exclude
  endpoints. Needed so the UI can manage entries without overwriting
  the full list.
- `docs/mcp.md` — full MCP surface reference (tools, allowlist
  semantics, mounting, cluster behavior, runtime control). Linked
  from the README and from `docs/admin-auth.md`.
- `gat.RegisterHTTP(mux, g, prefix)` (gw/gat/http_register.go) — the
  huma-free counterpart of `RegisterHuma`. Mounts gat's four HTTP
  endpoints (`/graphql` + three schema views) on any `HandleMux` after
  `gat.New(regs...)` has built the gateway. `gwag serve` uses this
  path internally.
- `gwag serve` subcommand (gw/cmd/gwag/serve.go) boots the embedded
  gat translator against one upstream service described by an OpenAPI
  spec or `.proto` file. `gwag serve --openapi spec.yaml --to
  http://localhost:8081` or `gwag serve --proto greeter.proto --to
  localhost:50051`. No NATS, no admin, no cluster — for those use
  `gwag up`. `--addr`, `--prefix`, `--namespace`, `--version`
  overrides. Mounts `/graphql` + `/schema/{graphql,proto,openapi}`
  on a plain `http.ServeMux`. Doc: `docs/gat.md` "gwag serve — CLI
  shortcut".
- `gat.RegisterHTTP(mux, g, prefix)` (gw/gat/http_register.go) — the
  huma-free counterpart of `RegisterHuma`. Mounts gat's four HTTP
  endpoints (`/graphql` + three schema views) on any `HandleMux` after
  `gat.New(regs...)` has built the gateway. `gwag serve` uses this
  path internally.
- `gat.ProtoFile(path, target)` and `gat.ProtoSource(entry, body, imports, target)`
  (gw/gat/proto.go) compile a `.proto` via `protocompile`, ingest via
  `ir.IngestProto`, dial the target gRPC server, and return
  `[]ServiceRegistration` ready for `gat.New(...)`. The returned
  dispatchers do `grpc.ClientConn.Invoke` per call with `dynamicpb`
  marshal/unmarshal — no pool, no replicas, no backpressure (gat is
  the simple-start variant; pull full gwag for those). Default
  transport is insecure; mTLS or custom dials route through the
  existing `ServiceRegistration.Dispatchers` BYO path. Namespace and
  version derive from the proto package: `greeter.v1` →
  `greeter`/`v1` (trailing `vN` is the version), `pets` →
  `pets`/`v1`. Unary-only; server-streaming is not in gat's scope.
  Doc: `docs/gat.md` "Front a remote gRPC service from a .proto".
- `gw.WithWSLimit(gw.WSLimitOptions{MaxPerIP, RatePerSec, Burst, TrustedIPs})`
  (gw/ws_limit.go) caps the graphql-transport-ws Upgrade path per
  peer IP — a concurrent-connection semaphore plus a token-bucket
  rate limit on the handshake itself. Operators running gwag at the
  edge (no upstream reverse proxy / CDN terminating WebSockets) get
  the minimum DoS guard; an unset option leaves the upgrade path
  uncapped, preserving the pre-v1 behaviour. Rejected upgrades
  return HTTP 429 and increment
  `go_api_gateway_ws_rejected_total{reason}` with reason
  `max_per_ip` or `rate_limit`. Peer IP comes from `r.RemoteAddr`
  (port stripped); spoofable headers like `X-Forwarded-For` are
  not honoured — operators behind a trusted proxy pin its address
  in `TrustedIPs` and rely on the proxy for per-origin limits.
  Doc: `docs/operations.md` "WebSocket upgrade caps".
- `gw.WithTracer(trace.TracerProvider)` (gw/gateway.go) installs an
  OpenTelemetry TracerProvider for distributed tracing. Per-request
  server-kind spans land at every ingress shape: GraphQL
  (`gateway.graphql`), HTTP/JSON (`gateway.http`), gRPC
  (`gateway.grpc`), plus `.subscription` variants for SSE and gRPC
  server-streaming. Each upstream call opens a nested client-kind
  span (`gateway.dispatch.proto`, `gateway.dispatch.openapi`,
  `gateway.dispatch.graphql`, `gateway.dispatch.internal`,
  `gateway.dispatch.proto.subscription`) and injects W3C TraceContext
  on the outbound side — `traceparent` rides HTTP headers
  (OpenAPI / downstream GraphQL) and gRPC metadata (proto unary +
  server-streaming) so downstream services join the same trace. Spans
  carry the canonical `gateway.ingress` / `gateway.namespace` /
  `gateway.method` / `gateway.version` attribute set plus
  ingress-specific `http.*` / `rpc.*` keys from the OpenTelemetry
  semantic conventions. Inbound `traceparent` on the request is
  honoured so the gateway joins the caller's trace. When the option is
  unset, a noop tracer is wired and per-request cost stays near zero.
  Default builds depend on `go.opentelemetry.io/otel` directly.
- `Upload` GraphQL scalar (`gw.UploadScalar`, `*gw.Upload`) — exposed
  in every assembled schema so clients can declare `mutation
  ($f: Upload!)` against upload-capable fields. End-to-end multipart
  uploads via two complementary wire shapes: the
  graphql-multipart-request-spec parser handles inline single-request
  files at `POST /api/graphql`; tus.io v1.0 chunked uploads land at
  `gw.UploadsTusHandler()` (`/api/uploads/tus`) and the upload-id
  rides in GraphQL variables. The `Upload` scalar accepts both forms
  at `ParseValue`; the dispatcher opens the body lazily via
  `(*Upload).Open(ctx, store)` regardless of which wire shape
  delivered it.
- OpenAPI ingest recognises `multipart/form-data` request bodies and
  flattens `type: string, format: binary` schema properties into
  top-level `Upload!` (or `[Upload!]!`) GraphQL args. The
  `openAPIDispatcher` forwards as `multipart/form-data` upstream
  preserving the captured `Filename` and `Content-Type`. The
  gateway's re-exposed REST surface (`gw.IngressHandler`) accepts
  multipart inbound too. Proto-side binding deferred.
- `gw.UploadStore` interface (`Create` / `Append` / `Info` / `Open`
  / `Delete`) backing both wire shapes; default
  `gw.FilesystemUploadStore` impl with 24-hour TTL eviction.
- `gw.WithUploadStore(UploadStore)` plugs a custom store;
  `gw.WithUploadDataDir(string)` shorthand installs the default
  filesystem store (gateway owns lifecycle, `Close` shuts it down);
  `gw.WithUploadLimit(int64)` caps per-upload total bytes at both
  parsers.
- `docs/uploads.md` — adopter-facing docs covering both wire shapes,
  configuration knobs, error shapes, and outbound dispatch
  semantics.
- `docs/stability.md` — SemVer contract for 1.x. Defines what's
  locked, what's allowed to change, and what's experimental.
- `// Stability: stable` and `// Stability: experimental` godoc
  markers on every exported symbol in `gw/`, `gw/ir`, `gw/gat`,
  `gw/controlclient`. 187 stable + 14 experimental.
- `docs/api-audit.md` — pre-v1 export classification with per-symbol
  rationale.
- `CHANGELOG.md` (this file) and `RELEASE.md` (release process).
- `ir.OperationGroup.OriginKind` and `ir.OperationGroup.SchemaID`
  (gw/ir/ir.go) — group-level metadata so the runtime renderer can
  distinguish graphql-origin groups (which now install a single
  forwarding resolver at the top of the chain) from passthroughs.
  Group SchemaIDs use a `_group_<path>` suffix to avoid colliding
  with leaf Operation SchemaIDs. `PopulateSchemaIDs` populates them.

### Fixed
- `gw.AddGraphQL` against nested-namespace upstreams. Previously the
  per-leaf forwarder dropped the parent group chain: a local
  `{ ns { greeter { hello(...) } } }` produced an upstream
  `{ hello(...) }` that any sane GraphQL server rejects ("Cannot
  query field 'hello' on type 'Query'"). Now a single
  `graphqlGroupDispatcher` registers at each top-level graphql
  group; it captures the local sub-selection, forwards once with
  the container path intact (`{ greeter { hello(...) } }`), and a
  new `graphqlGroupChildResolver` demuxes the response map back
  into per-leaf field positions keyed by alias-or-name. Sibling
  leaves under one group ride a single upstream round trip —
  preserves GraphQL's batching across fields, no longer
  N round-trips. Aliases (including same-field-different-args, the
  case where aliasing is structurally required) round-trip
  correctly. Affected schemas: gwag-fronting-gwag, Hot Chocolate's
  grouped operations, some Apollo subgraph layouts. Pinned by
  `TestGraphQLIngest_NestedNamespaceForwarding`,
  `TestGraphQLIngest_DeepNestedNamespaceForwarding`,
  `TestGraphQLIngest_InlineFragmentInGroup`,
  `TestGraphQLIngest_GroupDispatcherIsolatedAcrossVersions`, and
  `TestGraphQLIngest_AliasInGroupSelection`.

### Changed
- OpenAPI namespace derivation now **preserves the spec title's
  case** — a spec titled `Pets` yields the GraphQL namespace `Pets`,
  not `pets`. Previously the library `AddOpenAPI` path preserved
  case while the `gat` translator and `gwag serve --openapi` lower-
  cased it, so the same spec produced a different schema depending
  on how it was registered. All three paths now route through one
  shared rule, `ir.SanitizeNamespace` (case preserved, spaces /
  dashes → `_`, leading digit guarded). This also fixes a latent
  bug where a digit-leading title produced an invalid GraphQL
  identifier.
- `gw.MCPConfig` and `gw.MCPHandler` promoted from `Stability:
  experimental` to `Stability: stable`. Same for the
  `/api/admin/mcp/*` huma operations. The four MCP tools
  (`schema_list` / `schema_search` / `schema_expand` / `query`) and
  the allowlist shape (AutoInclude / Include / Exclude with
  dot-segmented globs) are part of the 1.x contract.
- `gw.AddAdminEvents()` no longer requires a configured cluster — it
  registers the schema fragment unconditionally so SDL-driven codegen
  consumers pick up the `admin_events_watchServices` subscription
  field. Runtime subscriptions return a clean "subscription broker
  not available" error when no cluster resolves; cluster-mode
  behaviour is unchanged.
- Cluster-mode MCP allowlist: the first runtime mutation now merges
  into the local `WithMCPInclude(...)` seed instead of replacing it.
  Previously `tryMutateMCPConfig` started from `MCPConfig{}` when
  the JetStream KV bucket had no record, so the first
  `/api/admin/mcp/include` POST blew the seed away. The CAS path
  now falls back to the local snapshot on `ErrKeyNotFound`; after
  the first Put, KV stays authoritative as before.
- `gwag serve --mcp` now works with `--openapi` and `--proto`, not
  only `--graphql`. When `--mcp` (or `--mcp-include`) is set, the run
  promotes from the lite gat path onto the full `*gateway.Gateway`
  so `/mcp` shares dispatcher, plan cache, and metrics with every
  other ingress. The `/api/graphql` + `/api/schema/*` URL shape
  matches the existing `--graphql` flow; `--prefix` is ignored when
  `--mcp` is on.
- `examples/multi`: MCP mount moved from `/api/mcp` to `/mcp`, and
  the example seeds the allowlist with `WithMCPInclude("greeter.**",
  "library.**", "admin.**")`. Operators previously needed to POST to
  `/api/admin/mcp/include` before any tool returned useful results;
  the seed makes the demo work end-to-end on first boot.
- `gw/ir` SDL renderer emits one block-string per description (rather
  than one block per source line). Resolves a "consecutive
  triple-quoted strings" parse error from GraphQL lexers (including
  graphql-codegen) when descriptions contained blank or multi-line
  text. The rendered SDL is semantically equivalent.
- Wire-level identifiers renamed `go-api-gateway` → `gwag` across
  JetStream KV bucket names (`gwag-{registry,peers,stable,
  deprecated,mcp-config}`), the default NATS cluster name
  (`gwag`), the MCP server-info string returned by `MCPHandler`,
  and the UI's `localStorage` keys (`gwag:admin-token`,
  `gwag:admin-token-changed`). Pre-1.0 cleanup so the project
  ships with one consistent identifier.
- `github.com/IodeSystems/graphql-go` bumped 0.8.1 → 1.0.0 — first
  tagged release of the fork. `ExecutePlanAppend` walker available;
  gateway-side wiring is a follow-on perf step.

### Removed (pre-1.0 cleanup; no SemVer contract yet)
- `gw/`: unexported every admin-internal helper that escaped:
  - Stats / history wire types (`StatsSnapshot`, `MethodStatsSnapshot`,
    `HistoryBucket`, `ServiceHistory`, `SubjectInfo`) and their
    methods (`Snapshot`, `History`, `ActiveSubjects`).
  - MCP admin wire types (`Schema{Expand,List,Search}*`,
    `MCP{QueryInput,ResponseWithEvents,EventsBundle,ChannelEvent}`)
    and admin-only methods (`MCPAllows`, `MCPConfigSnapshot`,
    `MCPQuery`, `MCPSchema{Expand,List,Search}`, `SetMCPConfig`).
    `MCPHandler` stays public (the canonical wiring uses it).
  - Injector inventory types (`InjectorEntry`, `InjectorFrame`,
    `InjectorLanding`, `InjectorRecord`, `InjectorKind`, `InjectorState`
    + their consts) and the `InjectorInventory()` method.
  - `BackpressureConfig` + `BackpressureMiddleware` (internal
    plumbing; `BackpressureOptions` + `WithBackpressure` remain
    the public surface).
  - `Hide{Type,Path}Rewrite` / `Nullable{Type,Path}Rewrite` —
    concrete `SchemaRewrite` impls type-asserted inside `gw/` only.
  - `HeaderInjector` and `Transform.{Headers,Inventory}` — `Transform`
    is now opaque; construct via `InjectHeader` / `InjectType` /
    `InjectPath`.
  - `InternalProto{,Subscription}Handler` callback types.
  - `With{Admin,HTTP}Auth`, `IsAdminAuth`, `WithHTTPRequest` — set
    on ctx inside the gateway, never called from adopter code.
- `gw/`: dropped IR re-export shims (`RenderGraphQLRuntime`,
  `RenderGraphQLRuntimeFields`, `RuntimeOptions`, `IRTypeBuilder`,
  `IRTypeBuilderOptions`, `IRTypeNaming`, `NewIRTypeBuilder`).
  Callers import `gw/ir` directly.
- `gw/gat`: dropped six dead exports (`Option`, `config`, `As`,
  `Version`, `ServiceOption`, `ServiceConfig`) — declared but never
  applied anywhere. Per-registration knobs would go on
  `ServiceRegistration` as plain fields if/when needed.

## v0 — pre-1.0 development

Capsule history of what landed before the 1.0 surface lock. Granular
log lives in `git log`; this is the orientation for adopters reading
the changelog cold.

### Ingest pipeline
- **Proto ingest** via `protocompile` with `SourceInfoStandard` so
  comments survive into SDL + the MCP corpus. Three entry points:
  `AddProto(path)`, `AddProtoFS(fs, entry)`, `AddProtoBytes(entry, body)`.
- **OpenAPI 3.x ingest** via `kin-openapi`. Mirror entry points:
  `AddOpenAPI(spec)`, `AddOpenAPIBytes(spec)`.
- **GraphQL stitching** via boot-time introspection with a
  namespace-prefixed type mirror: `AddGraphQL(endpoint)`.
- Symmetric raw-source wire format across the control plane:
  `ServiceBinding.proto_source` + `proto_imports`, `openapi_spec`.
  The compiled-FileDescriptorSet path was retired pre-1.0.

### Schema rebuild + IR
- Format-agnostic intermediate representation (`gw/ir`) that lifts
  proto / OpenAPI / GraphQL into a common shape. Ingest happens once
  at registration; schema rebuild reads `slot.ir` directly.
- `RenderGraphQL{,Runtime,RuntimeFields}` for client-facing SDL,
  `RenderProtoFiles` for FDS export, `RenderOpenAPI` for the
  OpenAPI re-emit. Each format honours `FlatOperations` if the
  upstream format doesn't natively support nesting.
- Auto-internal namespaces: any namespace prefixed `_` is hidden
  from the public schema (used internally for admin / quota /
  pubsub-auth in-process services).
- Tier model: `unstable` (single overwrite slot), `vN` (locked
  once registered; differing schema-hash → `AlreadyExists`),
  `stable` (computed alias to highest-ever `vN`, monotonic; only
  `RetractStable` walks it back). `--allow-tier` per-deploy policy
  replaces the older `--environment` knob.

### Dispatch
- Reflection-based unary dispatch is the canonical path. Codegen +
  plugin paths are roadmap, not shipped.
- Per-pool backpressure (`BackpressureOptions`) with separate
  unary in-flight caps, per-replica caps, and gateway-wide stream
  caps. No gateway-wide unary cap — pools are the isolation primitive.
- Outbound transport pluggability: `WithOpenAPIClient(c)` / per-
  source `OpenAPIClient(c)` for HTTP; `LoadMTLSConfig` + `WithTLS`
  for mTLS on outbound gRPC.

### Pub/sub
- `gwag.ps.v1.PubSub` proto rides NATS for multi-listener fan-out
  with channel-named topics and a typed payload registry.
- Server-streaming gRPC at egress: each subscriber opens its own
  upstream stream. The earlier "auto-transform every `stream Resp`
  into a NATS subscription" path was retired pre-1.0 — the schema
  no longer lies about an upstream stream that didn't open.
- HMAC + per-pattern auth tiers (`WithChannelAuth(pattern, tier)`):
  `ChannelAuthOpen`, `ChannelAuthHMAC`, `ChannelAuthDelegate`.
  Strictest-tier-wins for wildcard subs. Sign-side: bearer-gated
  `SignSubscribeToken{,WithKid}`.

### Caller identity
- Three extractor styles via `WithCallerID{Public,HMAC,Delegated}`
  + the `WithCallerIDExtractor` seam for custom shapes.
- `WithCallerIDMetricsTopK` caps Prometheus label cardinality;
  overflow folds into the `OtherCallerID = "__other__"` bucket.
- Kid-aware HMAC rotation via `SignCallerIDTokenWithKid`.

### Admin surface
- Operations defined via huma (`gw/admin_huma.go`), mounted at
  `/admin/*`, and self-ingested as OpenAPI so the SDL gains nested
  `Query.admin.*` / `Mutation.admin.*` fields. The same path any
  external huma service takes.
- `AdminMiddleware`: bearer-gated mutations, public reads. Pluggable
  `AdminAuthorizer` delegate registered under `_admin_auth/v1`;
  boot token underneath as the always-works hatch.
- `WithAdminDataDir` persists the boot token under
  `<dir>/admin-token`; pair with `gwag login`/`use`/`context` for
  multi-cluster credential management.

### Multi-gateway clustering
- Embedded NATS via `StartCluster(ClusterOptions)`. JetStream KV
  buckets hold the registry, peer roster, stable map, deprecation
  state, and MCP config.
- Reconcilers on every node sync local slot state from KV watches —
  proto, OpenAPI, and GraphQL bindings ride in the same value
  shape; `slot.kind` picks the install / remove path.
- The gateway publishes its own service-change events on
  `admin_events_watchServices` so UIs can react to pool churn
  without polling.

### Embedded translator (`gw/gat`)
- `gat.New()` + `gat.Register{,Huma,HTTP,GRPC}` ship a single-server
  in-process translator that turns huma operations into both a
  GraphQL surface and connect-go gRPC endpoints. No NATS, no
  admin, no MCP — the minimum-cost entry for a huma app that wants
  typed multi-format clients.
- Proto ingest via `gat.ProtoFile` / `gat.ProtoSource` and the
  `gwag serve` subcommand for single-upstream embedded boot.
- Package classified `experimental`; surface may shift on a minor
  release.

### MCP integration
- `MCPHandler()` mounts an MCP-streamable HTTP endpoint with four
  tools: `schema_list`, `schema_search`, `schema_expand`,
  `gateway_query`. Operator-curated allowlist lives in the
  cluster `gwag-mcp-config` KV bucket; `SetMCPConfig` writes
  through.

### Operability
- Prometheus metrics under the `gateway_*` namespace: dispatch
  histograms, queue depth (per-pool + per-replica), backpressure
  rejects, admin-auth outcomes, caller-id label budgets, MCP
  audit counters.
- `WithPprof` mounts the runtime profiler under
  `AdminMiddleware`.
- Health endpoint (`HealthHandler`) flips to 503 during
  `Drain(ctx)`. Graceful drain waits for in-flight unary +
  active subscriptions before close.
- `WithRequestLog(io.Writer)` opt-in JSON-per-request sink with
  total time, self time, and per-dispatch counts.

### Benchmarking
- `bench/` self-perf harness with `bench traffic` (escalating-
  target-RPS sweep) + `bench perf` (knee detection, p95/p99
  reports → `docs/perf.md`).
- `perf/` competitor matrix scaffolding for head-to-head against
  graphql-mesh, Apollo Router, WunderGraph. Hermetic Docker
  build; scenarios declared in `perf/competitors.yaml`.

### Tooling / DX
- `gwag` binary (`gw/cmd/gwag`) with subcommands: `up` (zero-config
  NATS + admin + UI), `peer {list,forget}`, `services list`,
  `schema {fetch,diff}`, `sign`, `login`, `logout`, `context`, `use`.
- Embedded React + MUI v6 admin console at `ui/` with
  TanStack Router. `ui/embed.go` bundles the built SPA into the
  Go binary.
- `bin/build` single-entry build wrapper handling UI codegen +
  Vite build + Go build with fallback seeding so
  `go:embed all:dist` never breaks an unprepared tree.

### Won't fix (called out intentionally)
- **No Apollo Federation.** Stitching is correct for the common
  case; federation's entity-merging is overkill for most teams.
  See `docs/federation.md`.
- **No AsyncAPI export.** GraphQL SDL with Subscription types
  covers TS codegen; AsyncAPI's TS tooling is patchier.
- **One Register call = one address contributing to N pools, not
  N independent bindings.** Bindings share lifetime. Run two
  binaries for independent lifecycles.
