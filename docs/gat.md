# gat — embedded GraphQL + gRPC for huma services

`gat` (GraphQL API Translator) is gwag's in-process variant: a
single-server translator that turns a [huma](https://huma.rocks/)
HTTP service into REST + GraphQL + gRPC on **one** port. No NATS,
no cluster, no admin endpoints, no MCP — just typed surfaces
emitted from the same handlers huma already runs.

Import:

```go
import "github.com/iodesystems/gwag/v2/gw/gat"
```

A runnable end-to-end demo with React/TypeScript codegen lives at
[`examples/gat/`](../examples/gat/README.md).

## When to reach for gat (vs full gwag)

gat fits one Go binary serving its own huma operations — single
process, no NATS, no cluster, no runtime control-plane registration,
no admin UI. ~250 deps vs ~498.

Use full gwag when multiple service binaries register at runtime,
when you need NATS-backed pub/sub or cluster KV, or when the admin
UI / MCP tools / self-introspecting admin OpenAPI is load-bearing.

## What it costs

Each surface, measured against the tool you'd otherwise hand-write it
with, on the same huma handler and the same payload:
[`compare/gatbench/`](../compare/gatbench/README.md).

Short version: the REST path is huma unmodified, so it costs nothing
extra. GraphQL lands ahead of a hand-written gqlgen server — gat runs
the same plan cache + append-mode executor `gw/` uses, which appends
response JSON straight into a pooled buffer. Connect/gRPC is the
surface that costs: ~1.7-3× a hand-written connect-go service,
because gat binds through dynamicpb and reflection where connect-go
uses generated message types.

The GraphQL ingress answers **200** for any query that reached
execution, including one that resolved to errors — an errors envelope
is a successful exchange, per GraphQL-over-HTTP. A malformed request
(body isn't JSON, or carries no query) is still a 400.

## Mental model

Huma is the source of truth. You register each operation with huma
as you always have — except you call `gat.Register` instead of
`huma.Register` for the operations you want surfaced via GraphQL
and/or gRPC. `gat.Register` is a paired drop-in:

```go
func Register[I, O any](
    api huma.API,
    g *gat.Gateway,
    op huma.Operation,
    handler func(context.Context, *I) (*O, error),
)
```

It calls `huma.Register(api, op, handler)` (so REST keeps working
exactly as before) AND captures the handler reference on `g` so gat
can dispatch GraphQL and gRPC requests to it in-process. No loopback
HTTP, no network hops, no second handler implementation.

After all operations are registered, you wire gat's two mount points:

```go
gat.RegisterHuma(api, g, "/api")         // GraphQL + 3 schema views
grpcgat.Register(mux, g, "/api/grpc")    // connect-go handlers
```

gRPC lives in its own package, `gw/gat/grpcgat`, so a REST + GraphQL
embedder links no grpc-go, protobuf or protocompile. Leave out
`grpcgat` and `{prefix}/schema/proto` answers 404; import it and that
route serves the FileDescriptorSet.

gat reads OpenAPI documents with `gw/ir/oas`, on the standard library.
To ingest an upstream spec file (YAML, external `$ref`s, validation),
import `gw/ir/oaskin`, which links kin-openapi:

```go
doc, err := oaskin.Load(spec, oaskin.Options{Validate: true})
reg := gat.ServiceRegistration{Service: ir.IngestOpenAPI(doc), BaseURL: upstream}
```

`RegisterHuma` finalizes the gateway: it reads huma's accumulated
`OpenAPI` document, ingests it via the same IR pipeline as full
gwag, wires the captured handlers as in-process dispatchers, builds
the GraphQL schema, and mounts the GraphQL + schema-view endpoints
as huma operations.

`grpcgat.Register` adds [connect-go](https://connectrpc.com/) handlers
per operation. Each operation gets a path of the canonical Connect /
gRPC shape: `{prefix}/{Service.FullName}/{MethodName}`. Wire-protocol
coverage is what connect-go gives: grpc-go clients, connect-go
clients, and grpc-web clients all hit the same handler.

## Routes

For a `gat.RegisterHuma(api, g, "/api")` + `grpcgat.Register(mux, g, "/api/grpc")`
setup, the endpoints are:

| URL                                            | What                                        |
| ---------------------------------------------- | ------------------------------------------- |
| `POST /api/graphql`                            | GraphQL queries + mutations                 |
| `GET  /api/graphql` (WebSocket upgrade)        | `graphql-transport-ws` subscriptions        |
| `POST /api/grpc/{Service.FullName}/{Method}` (stream) | Server streams for `RegisterSSE` ops   |
| `GET  /api/schema/graphql`                     | SDL (default), `?format=json` introspection |
| `GET  /api/schema/proto`                       | `descriptorpb.FileDescriptorSet` (binary)   |
| `GET  /api/schema/openapi`                     | Re-emitted OpenAPI document                 |
| `POST /api/grpc/{Service.FullName}/{Method}`   | Connect / gRPC / gRPC-Web                   |

Plus huma's own routes — REST per the operation paths, and huma's
default `/openapi.json` for huma's spec.

## Streams (SSE, GraphQL subscriptions, gRPC server streams)

`gat.RegisterSSE` is the paired drop-in for huma's `sse.Register`, as
`gat.Register` is for `huma.Register`. The stream is defined once in
huma; gat serves the same handler on three surfaces:

| Surface | Shape |
| ------- | ----- |
| REST    | `text/event-stream` on the op's path (huma's own SSE) |
| GraphQL | `Subscription.{Namespace}_{OperationID}` over `graphql-transport-ws` on `{prefix}/graphql` |
| gRPC    | server-streaming method on `grpcgat.Register` |

```go
gat.RegisterSSE(api, g, huma.Operation{
    OperationID: "sessionEvents",
    Method:      http.MethodGet,
    Path:        "/sessions/events",
    Middlewares: huma.Middlewares{auth.Required()},
}, map[string]any{
    "event":    SessionEvent{},
    "snapshot": SessionSnapshot{},
}, func(ctx context.Context, in *SessionEventsInput, send sse.Sender) {
    // replay after in.After, then live, until ctx is done
})
```

With two or more event types the output is a union named
`{OperationID}Event`:

```graphql
union Demo_SessionEventsEvent = Demo_SessionEvent | Demo_SessionSnapshot

type Subscription {
  Demo_sessionEvents(after: Long, session: String!): Demo_SessionEventsEvent!
}
```

```proto
message SessionEventsEvent {
  oneof value {
    SessionEvent session_event = 1;
    SessionSnapshot session_snapshot = 2;
  }
}

rpc sessionEvents ( sessionEventsRequest ) returns ( stream SessionEventsEvent );
```

With one event type the field and the stream message are that type.

- Each sent value resolves to the variant of its Go type: the SSE
  `event:` name over REST, `__typename` over GraphQL, the set oneof
  member over gRPC. On GraphQL and gRPC, sending a value of an
  undeclared type makes `send` return an error.
- Only `Message.Data` reaches GraphQL and gRPC. `ID` and `Retry` are
  SSE wire details; a comment-only message (heartbeat) is skipped.
- The huma middleware chain wraps the handler on every surface. A
  rejection is a 401/403 response over REST, an `error` frame with
  `extensions.status` over GraphQL, and the mapped code over gRPC.
- The handler's ctx is cancelled when the client sends `complete`,
  cancels the gRPC call, or disconnects; `send` then returns an error.
- Replay is the handler's job. gat does not buffer or persist events.
- GraphQL and gRPC middlewares see the WebSocket upgrade request or the
  gRPC call's headers. For credentials a browser cannot send on a
  WebSocket, read `gat.ConnectionInitPayload(ctx)` or take a token as
  an argument and check it in a `Resolve` method on the input type
  (see input checks below): a rejection there fails the request before
  the stream starts, with its status, on every surface.
- `gat.PubSub()` can feed a handler; it is best-effort with no history
  (see [`gat-pubsub.md`](./gat-pubsub.md)).
- WebSocket settings, set before serving, apply to `{prefix}/graphql`
  and `{prefix}/_gat/subscribe`:

  ```go
  g.WSInitTimeout(30 * time.Second)  // connection_init deadline; default 3s
  g.WSWriteTimeout(30 * time.Second) // per write; default 5s
  g.WSOriginPatterns("*.example.com") // origins besides Host; default none
  g.WSSkipOriginCheck(true)          // any origin: your gate checked it
  ```

  A client that misses the init deadline gets close code 1008,
  reason `init timeout`.

### Pub/sub transport (`UseBus`, `gatnats`)

`PubSub()` runs on a `gat.Bus`. The default is in-process;
`EnablePeerMesh` swaps in an HTTP peer fanout; `g.UseBus(b)` takes any
other `Bus`. `gw/gat/gatnats` is the NATS one, in a separate package
so `gat` does not depend on nats.go:

```go
nc, _ := nats.Connect(natsURL)
g.UseBus(gatnats.New(nc))
```

Call `UseBus` before serving traffic. Subscribe-token checks and the
per-subscriber buffer stay in gat on every bus. Details:
[`gat-pubsub.md`](./gat-pubsub.md#other-transports-usebus).

`gat.Subscribe` (channel source, GraphQL + gRPC only, not on REST) is
deprecated in favour of `RegisterSSE`.

### Streamed responses from an upstream spec (OpenAPI 3.2 `itemSchema`)

An upstream OpenAPI operation whose success response (200, 201 or
`default`) declares `itemSchema` on a sequential media type becomes a
GraphQL subscription. This applies to gat's BYO-IR registrations
(`ServiceRegistration{Service: ir.IngestOpenAPI(doc), BaseURL: ...}`)
and to gwag's `AddOpenAPI`. Supported media types:

| Media type | Framing | One event is |
| ---------- | ------- | ------------ |
| `text/event-stream` | SSE | see below |
| `application/jsonl`, `application/x-ndjson` | one JSON value per line | the line, typed by `itemSchema` |
| `application/json-seq` | RFC 7464, RS before each value | the record, typed by `itemSchema` |

```yaml
openapi: 3.2.0
paths:
  /ticks:
    get:
      operationId: ticks
      parameters: [{name: n, in: query, schema: {type: integer}}]
      responses:
        "200":
          content:
            text/event-stream:
              itemSchema:
                type: object
                required: [data]
                properties:
                  data:
                    type: string
                    contentMediaType: application/json
                    contentSchema: {$ref: "#/components/schemas/Tick"}
```

```graphql
type Subscription {
  demo_ticks(n: Int): demo_Tick!  # namespace "demo"
}
```

For `text/event-stream`, an `itemSchema` describes the SSE event:

- `data` with `contentSchema` (and `contentMediaType` JSON or unset):
  the event is the `contentSchema` value, decoded from `data`.
- `data` without `contentSchema`: the event is the envelope
  `{data, event, id, retry}`, with `data` as text (decoded as JSON when
  the `data` property is typed as something other than a string).
- No `data` property: the `itemSchema` is read as the schema of the
  JSON in `data`.

SSE parsing follows the `text/event-stream` rules: `data` lines are
joined with newlines, comment lines (`: heartbeat`) are skipped, CR /
LF / CRLF line endings are accepted, and an event left unterminated at
end of stream is dropped.

Behaviour:

- Each subscription opens its own upstream request with the same
  parameters, body and forwarded headers as a unary call, and
  `Accept` set to the stream's media type. There is no fan-out or
  pub/sub between subscribers.
- An upstream error status before the stream starts is an `error`
  frame carrying the status (gat: `extensions.status` / `code`; gwag:
  `extensions.code`). An item that does not decode, or a read failure,
  ends the subscription with an error. Upstream EOF sends `complete`.
- The client's `complete`, or a disconnect, closes the upstream body.
- If a response also declares `application/json` with a schema, the
  operation stays a unary Query/Mutation and the stream alternative is
  not exposed.
- A `text/event-stream` response without `itemSchema` (OpenAPI 3.0 /
  3.1 style) is not a stream: it stays a unary operation, as before.

gwag only:

- The source's `MaxStreams` and the gateway's `MaxStreamsTotal` cap
  these streams, as they cap proto server streams; over a cap the
  subscription is refused with `RESOURCE_EXHAUSTED`. The unary
  `MaxInflight`, quota and runtime middleware are not applied. The
  upstream timeout bounds the wait for response headers, not the
  stream.
- `IngressHandler` serves the operation at its own path and relays
  the items in the declared media type (an SSE stream in data mode is
  written back as `data: <json>` events).
- The gRPC ingress serves it as a server-streaming method.

gat does not serve BYO-IR OpenAPI operations on `grpcgat.Register` (unary
or streamed); a host that wants them on gRPC adds `grpcgat.Route`s.

## Request attributes (share a session across fused operations)

One GraphQL request can fuse several operations, and huma middleware
runs once per operation. A middleware that looks the session up would
look it up once per operation. `gat.Attrs` is a bag scoped to the
inbound request that every operation of it shares:

```go
api.UseMiddleware(func(hctx huma.Context, next func(huma.Context)) {
	ctx := hctx.Context()
	user, err := gat.LockIfAbsentAndFill(ctx, sessionKey{}, func() (*User, error) {
		return sessions.Lookup(ctx, hctx.Header("Cookie")) // once per request
	})
	if err != nil {
		_ = huma.WriteErr(api, hctx, http.StatusUnauthorized, "login required")
		return
	}
	n, _ := gat.LockIfAbsentAndFill(ctx, opCountKey{}, func() (*atomic.Int64, error) {
		return new(atomic.Int64), nil
	})
	if n.Add(1) > 20 { // operations in this request
		_ = huma.WriteErr(api, hctx, http.StatusTooManyRequests, "too many operations")
		return
	}
	next(huma.WithValue(hctx, principalKey{}, user))
})
```

- `LockIfAbsentAndFill`: the first caller locks the key and runs
  `fill`; callers arriving meanwhile wait for its result. The result,
  error included, is kept for the rest of the request. `fill` must not
  ask for its own key.
- `AttrsFrom(ctx)` returns the bag: `Get`, `PutIfAbsent`.
- Scope: one bag per GraphQL HTTP request, per gRPC call, and per
  graphql-transport-ws connection (every subscription on it). Not per
  keep-alive HTTP connection: a proxy carries many clients' requests
  over one.
- REST requests reach huma without passing through gat. Wrap the mux
  with `gat.AttrsMiddleware` to give them a bag too; gat reuses an
  enclosing bag, so the GraphQL handler then shares it.
- No bag in the context (a call gat did not scope): nothing is shared
  and `fill` runs every time.

## One copy per operation (`VersionedOnly`)

By default every operation renders twice in GraphQL: at `ns.op` (the
latest version) and at `ns.v1.op`. To keep only the versioned copy:

```go
g, _ := gat.New()
g.VersionedOnly(true) // before RegisterHuma
```

Then `ns.op` is gone and `ns.v1.op` stays; subscriptions are named
`ns_v1_op` instead of `ns_op`. Type names, REST and gRPC do not change.
Experimental.

## Several versions in one process

`RegisterHuma` serves one huma API as version `v1`. To keep an old
version alive next to a new one (for clients that cannot upgrade yet),
give each version its own huma API, ingest each with
`RegisterHumaVersion`, then finalize once:

```go
mux := http.NewServeMux()
v1 := humago.New(mux, cfgFor("v1")) // OpenAPIPath /v1/openapi, ...
v2 := humago.New(mux, cfgFor("v2")) // OpenAPIPath /v2/openapi, ...

g, _ := gat.New()
orders.RegisterV2(v2, g) // gat.Register(...) under /v2/...
orders.RegisterV1(v1, g) // gat.Register(...) under /v1/..., adapts onto v2

gat.RegisterHumaVersion(v1, g, "v1")
gat.RegisterHumaVersion(v2, g, "v2")
gat.RegisterHuma(v2, g, "/api")      // or gat.RegisterHTTP(mux, g, "/api")
grpcgat.Register(mux, g, "/api/grpc")
```

Each API needs its own `OpenAPIPath`, `SchemasPath` and `DocsPath` (or
`""`) so their routes do not collide on one mux. A `huma.Group` shares
its parent's OpenAPI document, so it counts as the parent's version.

`RegisterHumaVersion` reads only the operations registered on that
API. It builds and mounts nothing; `RegisterHuma` (on any API) or
`RegisterHTTP` builds one schema from all versions. An operation
registered on an API that no `RegisterHumaVersion` call covers makes
that call fail. `RegisterHuma` without versions behaves as before.

The surface is gwag's (see [`lifecycle.md`](./lifecycle.md#version)):

| Surface | v1 (older) | v2 (latest) |
| --- | --- | --- |
| GraphQL | `{ ns { v1 { op } } }`, `@deprecated(reason: "v2 is current")` | `{ ns { v2 { op } } }` and `{ ns { op } }` |
| GraphQL types | `ns_v1_Order` | `ns_Order` |
| Subscriptions | `ns_v1_op`, deprecated | `ns_op` |
| gRPC | `{prefix}/ns.v1.Service/op`, proto `option deprecated` on file, service, methods | `{prefix}/ns.v2.Service/op` |
| OpenAPI view | `deprecated: true` on every operation | as huma built it |

Two versions can both have an `Order`: the older one's GraphQL type
gets the version in its name, and each version is its own proto
package. `VersionedOnly(true)` drops the flat copy; `{ ns { v2 { op } } }`
is then the only path to the latest.

- **Version** is `v` and a number. The latest is the highest number.
- **Namespace** comes from each API's OpenAPI title, as with
  `RegisterHuma`, or from `gat.VersionNamespace("orders")`. All
  versions must have the same one.
- **Manual deprecation**: `gat.VersionDeprecated("ends 2027-06")` sets
  the reason on a version. On the latest it deprecates the flat fields
  too, ahead of a newer version. Proto options have no reason field.

### Schema views per version

The schema routes take gwag's selector, `?service=ns[:vN][,...]`, and
the shorthand `?version=vN`:

```
GET /api/schema/openapi?version=v1        v1's spec, operations deprecated
GET /api/schema/openapi?service=orders:v2 v2's spec
GET /api/schema/openapi                   {"orders": {"v1": ..., "v2": ...}}
GET /api/schema/proto?version=v1          v1's file only
GET /api/schema/proto                     both files
GET /api/schema/graphql                   one SDL, every version
```

One selected service is written as its spec. Several are a map by
namespace, then by version when a namespace has more than one (gwag
always writes the two-level map). A selector that matches nothing is
a 404. `/schema/graphql` has no selector in gat; gwag's
`?service=` on it is gwag-only.

### Registering the versions with gwag

`g.OpenAPISpec("v1")` returns the OpenAPI document huma built for the
API registered as `v1`, without deprecation marks. That is the spec to
hand to gwag's controlclient, one `Service` per version (see
[`services.md`](./services.md#two-versions-in-one-binary)):

```go
specV1, _ := g.OpenAPISpec("v1")
specV2, _ := g.OpenAPISpec("v2")
Services: []controlclient.Service{
	{Namespace: "orders", Version: "v1", OpenAPISpec: specV1},
	{Namespace: "orders", Version: "v2", OpenAPISpec: specV2},
},
```

gwag deprecates older versions itself. Leaving the marks out means a
frozen version's spec does not change when a newer version is added;
`/schema/openapi?version=v1` shows the marked copy. gwag forwards to
the REST paths of each spec, so both `/v1/...` and `/v2/...` must be
reachable from the gateway. After a plain `RegisterHuma`,
`OpenAPISpec("v1")` returns that API's document.

A complete service with v1 as an adapter over the domain, frozen
snapshots, contract tests and the steps to retire v1:
[`versioning.md`](./versioning.md),
[`examples/versioning`](../examples/versioning).

Limits: `DispatchObserver` and `DispatchHook` get the OperationID,
which two versions share; tell them apart with a huma middleware per
API if needed. The deprecated `Subscribe` works on one API only; use
`RegisterSSE`. Experimental.

## Integer scalars (money in cents)

A Go `int64` renders as `Long`, which is a string unless
`LongAsNumber(true)`. For an integer type that should travel as a
JSON number under its own name, such as money in cents, return
`gat.IntegerScalar` from the type's `huma.SchemaProvider` method:

```go
type Cents int64

func (Cents) Schema(huma.Registry) *huma.Schema {
    return gat.IntegerScalar("Cents", "Money in integer cents.")
}
```

| Surface | `Cents` is |
|---|---|
| GraphQL | `scalar Cents` (not namespace-prefixed). Output is a JSON number whatever `LongAsNumber` says. Input takes a number or a decimal string. Exact within ±(2^53-1): a fraction or a value past the range is refused, and output past it is a field error, never rounded. |
| REST / OpenAPI | `type: integer, format: int64`, `minimum`/`maximum` ±(2^53-1), plus `x-gwag-scalar: Cents`. |
| proto / Connect | `int64`. |

Map it in graphql-codegen with `scalars: { Cents: 'number' }`. A BYO
OpenAPI spec gets the same scalar by putting `x-gwag-scalar` on an
integer schema.

## Parallel queries

Fused query operations run one after another by default: two 100ms
operations take 200ms. `ParallelQueries(n)` runs up to `n` of them at
once per request, so the request takes as long as the slowest one:

```go
g, _ := gat.New()
g.ParallelQueries(8) // before RegisterHuma
```

- Queries only. Mutations stay serial, as the GraphQL spec requires.
  gRPC and REST calls carry one operation and are unaffected.
- Past `n`, operations run inline on the request goroutine, so at most
  `n` goroutines plus the request goroutine work at once.
- A panic in a handler becomes that field's error; siblings keep their
  data.
- Handlers, huma middlewares and the `ObserveDispatch` observer run
  concurrently. Per-request state they shared without a lock must move
  to `Attrs` (above): `LockIfAbsentAndFill` makes one sibling resolve
  the session while the rest wait.
- Cost when on: 3 allocations (~120 B) per query operation, including
  requests that fuse nothing (`BenchmarkParallelQueries_OneOp`).

## Request limits (public APIs)

```go
g.MaxOperations(64)        // the default: operations per request, aliases included
g.MaxDepth(8)              // field nesting, namespace included
g.DisableIntrospection()   // production: no __schema, no /schema/*
g.MaxRequestBytes(1 << 20) // the default: huma's REST body limit
```

- `MaxOperations(n)`: a document selecting more than `n` operations
  (aliases and fragment spreads count) is refused whole; nothing runs.
  A validation rule, like `MaxDepth`. A batch may hold at most `n`
  documents and `n` operations over all of them; a batch over the cap is
  refused with 400 and nothing runs. Default 64; `MaxOperations(0)`
  turns it off.
- `MaxDepth(n)`: queries nesting fields deeper than `n` are refused
  (every field level counts, the namespace included). A validation
  rule: checked once per distinct query, the verdict cached with the
  plan.
- `DisableIntrospection()`: refuses `__schema` / `__type` (not
  `__typename`) and stops serving `{prefix}/schema/*`. Generate client
  code at build time against a gateway with it on.
- Mutations over GET get 405 before anything runs (GraphQL over HTTP
  forbids them; they would be a CSRF hole for cookie sessions).
- `MaxRequestBytes(n)`: a larger GraphQL body gets 413 before it is
  decoded. On by default at 1 MiB, the limit huma applies to the same
  operation over REST. A declared `Content-Length` is checked for
  free; only chunked bodies pay for a limiting reader.

## Dependent operations (instead of links)

A fused query runs independent operations together. When one call
needs another's results — the orders, then the customers they name —
mark the field with **`@export`** and read the variable in the same
document:

```graphql
query ($ids: [String!]) {
  Shop {
    listOrders(limit: 50) { id total customerId @export(as: "ids") }
    getCustomersById(ids: $ids) { id name }
  }
}
```

One request, one ordinary GraphQL response, one generated type for
codegen. That is `orders.map(o => o.customerId)` written in GraphQL; no
N+1: `getCustomersById` runs once with every id.

How it runs: gat sees that `getCustomersById` reads `$ids`, which
`listOrders` exports, and splits the document into stages at plan time
(cached per document). Each stage is an ordinary document run by the
ordinary executor; its exports fill the next stage's variables, and the
stages' data merges into one response in the query's field order.

- Branches and chains: independent fields share a stage (parallel
  under `ParallelQueries`); a field reading two exports waits for both;
  `A → B → C` is three stages. A cycle is refused (`EXPORT_DEPENDENCY`).
- `$ids` is declared in the operation (optional) so the document
  validates anywhere; a value the client sends wins over the export.
- An export feeds operations, not a field inside another operation's
  result. Results come back side by side, not nested: the client joins
  `customerId` to `id`. Nesting needs the server to know the join —
  links, below.
- The same works as a **batch**: a POST body that is an array of
  documents runs them in order, each one's exports feeding the next,
  and answers with an array of results.
- Values are deduplicated, so 50 orders naming 3 customers send 3 ids.
  A field under a list (or exported twice) exports a list; a single
  field exports a scalar.
- Every step is an ordinary operation: same huma middlewares, same
  context, same handler as over REST and gRPC. The document (or batch)
  shares one request scope, so `Attrs`, cookies and the cache-header
  merge span all of it. `MaxOperations` applies to each document and
  to the batch as a whole: its length, and the operations of all its
  documents summed.
- A batch entry refused before it runs (unknown document id, query text
  under enforced trusted documents) gets an errors object in its slot;
  the others still run. Batches are POST only.
- The lookup operation is a normal one. Give it a bounded list
  parameter — `` IDs []string `query:"ids" maxItems:"100"` `` — and REST
  callers can use it as `GET /customers?ids=a&ids=b`.

**Why gat has no links or nested resolvers.** Resolving a reference
inside the server ("`order.customer` calls the customer loader")
looks convenient and brings the problems this avoids: N+1 calls that
need batching machinery, fan-out nobody bounded (a list of orders,
each with its list of items, each with…), a second auth path for the
hidden calls, and fields that exist only over GraphQL. With `@export`
the client states the dependency, each step is an operation you already
test, and the size of every step is the size of a parameter you
declared. OpenAPI response `links` on a huma operation stay
documentation; gat logs a note pointing here when it sees one.

## Response headers of fused operations

Over REST each operation answers alone with its own headers. A GraphQL
response carries several operations, so gat combines what their huma
outputs set (`header:"..."` fields):

- `Set-Cookie`: all of them are emitted.
- `Cache-Control`: passed through when every operation sent the same
  value; otherwise the most restrictive combination (`no-store` >
  `no-cache` > `private` > `public`, the shortest `max-age` /
  `s-maxage`, grace periods only when all grant them).
- An operation without `Cache-Control` next to ones that set it, or
  any field error, makes the response `no-store`.
- `ETag`: one operation's passes through; several combine into a weak
  ETag over all of them plus the query and variables. Any operation
  without one: no ETag.
- `Last-Modified`: the latest, when every operation sets one. `Vary`:
  the union.
- A GET whose `If-None-Match` matches gets 304 without a body.

gat caches nothing itself; caching stays with clients and whatever sits
in front of the server. The header fields are located once per output
type, so operations without them cost nothing.

## Trusted documents

Clients built with graphql-codegen can send a document id instead of
the query. Turn on `persistedDocuments` in the client preset; it writes
`persisted-documents.json` (id → document) next to the generated code.

```go
docs, err := gat.ParseTrustedDocuments(manifestBytes)
g.TrustedDocuments(docs, true) // true: ids only
```

Requests:

```
POST {"documentId": "<id>", "variables": {...}}
POST {"extensions": {"persistedQuery": {"sha256Hash": "<id>"}}, ...}   (Apollo APQ)
GET  ?documentId=<id>&variables=<json>                                 (CDN-cacheable)
```

- Enforced (`true`): a request with query text gets 400
  `TRUSTED_DOCUMENT_REQUIRED`. Only the queries your apps shipped can
  run, so arbitrary queries against a public endpoint are closed.
- Not enforced (`false`): ids and query text both work, for a rollout
  while older clients still send text.
- Unknown id: 200 with `PERSISTED_QUERY_NOT_FOUND`, the code APQ
  clients react to. gat does not register documents at runtime: the
  manifest is the allowlist.
- A known id skips reading and parsing the query; the plan is kept per
  id. Ids match with or without an algorithm prefix (`sha256:`).
- GET requests also read `variables` and `extensions` as JSON from the
  query string (previously ignored).

## Observing operations

Both hooks fire for every in-process operation call, GraphQL field or
gRPC unary call, around the huma middlewares, input checks and
handler. Unset, they cost nothing.

```go
g.ObserveDispatch(func(op string, dur time.Duration, err error) {
	opLatency.WithLabelValues(op).Observe(dur.Seconds())
})
g.HookDispatch(func(ctx context.Context, op string) (context.Context, func(error)) {
	ctx, span := tracer.Start(ctx, op) // the handler sees this ctx
	return ctx, func(err error) {
		if err != nil {
			span.RecordError(err)
		}
		span.End()
	}
})
```

gat takes no tracing or metrics dependency; these are the join
points. Under `ParallelQueries` they run concurrently.

## Incremental adoption

`gat.Register` is opt-in per operation. Plain `huma.Register`
operations keep serving REST and don't appear in the GraphQL schema
or proto descriptor set, so you can migrate handler-by-handler.

## `gwag serve` — CLI shortcut

For the single-upstream case (one OpenAPI spec or one `.proto`, one
backend), the `gwag` CLI ships a `serve` subcommand that wires this
package without any Go scaffolding:

```bash
# Front an OpenAPI spec.
gwag serve --openapi spec.yaml --to http://localhost:8081

# Front a remote gRPC service.
gwag serve --proto greeter.proto --to localhost:50051

# Mount under a prefix, override the GraphQL namespace, change listen addr.
gwag serve --openapi spec.yaml --to http://localhost:8081 \
           --addr :9090 --prefix /api --namespace pets
```

The serve command boots gat (no NATS, no admin, no cluster) and
mounts `/graphql` plus `/schema/{graphql,proto,openapi}` on a plain
`http.ServeMux`. For richer needs (auth, metrics, multiple sources)
write Go directly against this package — `gwag serve` is just the
zero-friction entry point.

## Mounting on a plain mux

`gat.RegisterHTTP(mux, g, prefix)` is the huma-free counterpart of
`RegisterHuma`. Mount on any `*http.ServeMux` (or anything satisfying
`gat.HandleMux`) after `gat.New(regs...)` has built the gateway:

```go
g, _ := gat.New(regs...)
mux := http.NewServeMux()
if err := gat.RegisterHTTP(mux, g, "/api"); err != nil {
    log.Fatal(err)
}
http.ListenAndServe(":8080", mux)
```

Endpoints: `POST /api/graphql`, `GET /api/schema/graphql` (SDL or
`?format=json` introspection), `GET /api/schema/proto` (FDS),
`GET /api/schema/openapi`. `gwag serve` uses exactly this path.

### Serving a schema you assemble

`g.SetSchema(schema, annotations, services)` (experimental) serves a
`*graphql.Schema` the host built itself, and replaces it at run time:
requests already running finish on the schema they started with, new
ones get the replacement. Until the first schema, the GraphQL handler
answers 503 `NOT_READY`. Set `MaxOperations` / `MaxDepth` /
`DisableIntrospection` before the first schema; `ParallelQueries`
applies only to dispatchers gat wired itself.

### Ingress hooks

A host that serves gat's GraphQL handler as its own can put its request
handling around it (all experimental, all off by default, set before
serving):

```go
g.PreRequest(func(w http.ResponseWriter, r *http.Request) (context.Context, func(context.Context), bool) {
    ctx, _ := tracer.Start(r.Context(), "graphql")
    return ctx, endSpan, true // endSpan(ctx): trace.SpanFromContext(ctx).End()
})
g.WSUpgrade(gate)                          // same signature, for graphql-ws upgrades
g.GraphiQL(page)                           // http.Handler for browser GETs
g.ParseContentType("multipart/form-data", 32<<20, parseUpload)
g.AcceptStringVariables(true)              // "variables": "{\"id\":1}"
g.UsePlanCache(cache)                      // your *graphql.PlanCache and its rules
g.EchoComplete(true)                       // answer a client's graphql-ws complete
g.AllowLossyInputCoercion(true)            // graphql-go v2 coercion of Int/Float/ID variables
g.LegacyNullArgs(true)                     // drop null args before dispatch, as on graphql-go v2
```

- `PreRequest` runs for every HTTP request (not WebSocket upgrades)
  before the body is read. The context it returns is the one resolvers
  see; `done(ctx)` runs with it after the response is written (so it
  can be one func, not a closure per request); `ok=false` means the
  hook answered the request itself.
- `WSUpgrade` runs before a graphql-ws upgrade is accepted. Its context
  is the connection's: cancel it and the connection closes. `done`
  runs when the connection ends.
- `GraphiQL` serves the handler when `Accept` names `text/html` and not
  `application/json`, and the URL has no `raw` parameter.
- `ParseContentType` reads POST bodies of one media type with your
  `RequestParser` (returns a `gat.Request`), under its own byte cap. A
  parser error answers 400 with its message; `*http.MaxBytesError`
  answers 413. Every other body is read as JSON.
- `UsePlanCache` replaces gat's plan cache, and with it the rules gat
  builds from `MaxOperations`, `MaxDepth` and `DisableIntrospection`.
- `EchoComplete` sends `complete` back after a client completes a
  subscription. Off by default; the protocol has the server stay silent.
- `AllowLossyInputCoercion` and `LegacyNullArgs` restore graphql-go v2
  input behaviour; see
  [operations: input coercion and null arguments](./operations.md#input-coercion-and-null-arguments).

### gRPC routes you supply

A host can serve its own methods on gat's gRPC ingress, beside or
instead of gat's operations (experimental):

```go
rpc := grpcgat.New(g).PreCall(hook) // one per Gateway
rpc.Register(mux, "/api/grpc")      // gat's own operations, as grpcgat.Register
rpc.SetRoutes([]grpcgat.Route{{
    Method:  md, // protoreflect.MethodDescriptor
    Unary:   func(ctx context.Context, req *dynamicpb.Message) (proto.Message, error) { ... },
    Release: putBack, // optional: gets the response once it is encoded
    Data:    myInfo,  // handed to PreCall
}})
mux.Handle("/rpc/", http.StripPrefix("/rpc", rpc.Handler())) // Connect, gRPC-Web, gRPC (h2c/TLS)
srv := grpc.NewServer(grpc.UnknownServiceHandler(rpc.StreamHandler()))
```

- A server-streaming method takes `Stream(ctx, req, send)` instead of
  `Unary`. Client-streaming and bidi methods are refused.
- `SetRoutes` replaces the whole table atomically: a call already
  running finishes on its old route. Call it again whenever your set of
  methods changes.
- `PreCall(hook)` runs for every gRPC call, gat's own operations
  included, after the request is read. The call's metadata is on the
  context (`metadata.FromIncomingContext`) on every transport. An error
  refuses the call; `done(ctx)` runs when the call ends, refused or not.
- Errors map to codes with `grpcgat.ErrorCode`, on both servers: a gRPC
  status or `*connect.Error` keeps its code, an error with
  `GetStatus() int` maps by HTTP status (404 NotFound, 409
  AlreadyExists, 503 Unavailable, ...), context errors map to Canceled
  and DeadlineExceeded, anything else is Internal. `grpcgat.HTTPStatus`
  turns a code back into an HTTP status (Connect's table); gwag's REST
  ingress answers with `HTTPStatus(ErrorCode(err))`.

## Front a remote gRPC service from a .proto

The huma-paired flow above hosts handlers in the same Go binary as
gat. The companion `grpcgat.ProtoFile` / `grpcgat.ProtoSource` helpers point
gat at a *remote* gRPC service instead — gat compiles the `.proto`,
dials the target, and dispatches GraphQL queries to the upstream via
`grpc.ClientConn.Invoke` per call.

```go
regs, err := grpcgat.ProtoFile("greeter.proto", "localhost:50051")
if err != nil { log.Fatal(err) }
g, err := gat.New(regs...)
if err != nil { log.Fatal(err) }
http.Handle("/graphql", g.Handler())
```

The bytes variant accepts an embedded `.proto`:

```go
//go:embed greeter.proto
var greeterProto []byte

regs, _ := grpcgat.ProtoSource("greeter.proto", greeterProto, nil, "localhost:50051")
g, _ := gat.New(regs...)
```

Namespace / version derive from the proto package by default —
`greeter.v1` → namespace `greeter` + version `v1` (the trailing `vN`
segment is recognised); `pets` → namespace `pets` + version `v1`.
Override per-service after the helper returns:

```go
regs[0].Service.Namespace = "external"
regs[0].Service.Version = "v2"
```

The default transport is insecure (no TLS). For mTLS or other dial
credentials, dial yourself and supply custom dispatchers via
`ServiceRegistration.Dispatchers` — see `gat.New`'s BYO-IR pattern.

This path is unary-only. Server-streaming RPCs (GraphQL
subscriptions) aren't supported by gat; bring full gwag if you need
them.

## Dispatch internals

Each captured operation gets an `ir.Dispatcher` that:

1. Receives the canonical args map (`map[string]any` keyed by IR Arg
   name) from the graphql-go runtime or from a Connect/gRPC request
   (after `protojson` round-trip).
2. Allocates a fresh `*I` via `reflect.New(inputType)`.
3. Walks the IR's `op.Args` and binds each arg's value into the
   matching huma input field by tag (`path:"id"`, `query:"limit"`,
   `header:"X-Foo"`, `cookie:"sid"`) or, for body args, JSON-
   unmarshals into the `Body` field.
4. Calls the captured handler.
5. Extracts `Body` from the typed output (or returns the whole
   struct if there is no `Body` field).

The reflection-based binding is JSON-shaped, so anything huma's
codec already accepts at the REST boundary also works at the GraphQL
and gRPC boundaries.

## Schema endpoints

Three views over the same IR projection:

- `/api/schema/graphql` → `graphql-codegen`, typed-document-node,
  gql.tada
- `/api/schema/proto` → `buf`, `ts-proto`, `protobuf-es`
- `/api/schema/openapi` (or huma's `/openapi.json`) →
  `openapi-typescript`, `openapi-fetch`, `kubb`, `orval`

### Validation (`Validation`)

An OpenAPI arg declared base64 (`format: byte`, `contentEncoding:
base64`), in a parameter or anywhere in a JSON body, is checked before
dispatch. Standard or URL-safe alphabet, padded or not.

```go
g.Validation("warn") // "strict" (default), "warn" or "off"
```

- `strict`: the call fails. gwag answers REST with 400.
- `warn`: the field path is logged, up to 16 lines per operation, and
  the call goes through.
- `off`: no check.

In gwag the option is `WithValidation("warn")`. Errors and logs carry
the field path, not the value.

Also checked: string parts of a `multipart/form-data` body that are not
files (`contentEncoding: base64`, or `format: byte` inside `allOf` /
`oneOf` / a nullable wrapper, or nested in an object part; a plain
`format: byte` part is a file and is skipped). A `oneOf` / `anyOf` with
several branches passes when any branch whose JSON type fits the value
accepts it.

Responses are checked in `warn` mode only, and only logged: `strict`
would turn an upstream's bad bytes into a client error. Proto `bytes` args always fail on bad
base64, in every mode: they cannot be encoded. Experimental.

### OpenAPI version (`OpenAPIVersion`)

By default `/api/schema/openapi` writes a synthesized spec (proto or
GraphQL source) as `"openapi": "3.0.0"`, and an OpenAPI source (huma's
spec, an ingested upstream) as its source declared it. huma writes
3.1.0. To get one version for every service:

```go
g.OpenAPIVersion("3.0") // or "3.1"; "" is the default
```

or per request, `GET /api/schema/openapi?openapi=3.0` (or `3.1`). A
full version such as `3.0.3` also works; anything else, `3.2`
included, is a 400. In gwag the option is `WithOpenAPIVersion("3.0")`
with the same query parameter on `SchemaOpenAPIHandler`. From Go,
`ir.RenderOpenAPIWith(svc, ir.RenderOpenAPIOptions{Version: "3.0"})`.
Experimental; v3 makes 3.1 the default.

`3.0` is for client generators that do not read 3.1
(openapi-generator's 3.1 support is beta, swagger-codegen and NSwag
read 3.0 only). A 3.1 or 3.2 source is converted to
`"openapi": "3.0.3"`; a 3.0 source and a synthesized spec are
unchanged. `3.1` converts a 3.0 source up and a 3.2 source down to
`"openapi": "3.1.0"`.

The conversion keeps what the target version cannot express in `x-`
extensions instead of dropping it. Tools of that version ignore
those, so for them the cases marked "no" below are lossy: a validator
generated from the 3.0 spec accepts values the source rejects, or a
generator does not see an operation. The extensions:

- `x-gwag-oas31`: 3.1 members 3.0 has no field for, verbatim, on the
  object that had them. `?openapi=3.1` puts them back.
- `x-gwag-oas32`: the same for members 3.2 added.
- `x-webhooks`: the document's `webhooks` (ReDoc reads it).
- `x-additional-operations`: a Path Item's QUERY and custom-method
  operations, keyed by method. Synthesized specs already use it.
- `x-item-schema`: a Media Type's `itemSchema`, verbatim.

gwag and gat ingest `x-additional-operations` and `x-item-schema`, so
a converted spec registers with the same QUERY, custom-method and
streamed operations as its source. gwag's REST ingress routes them too.

Schemas, 3.1 → 3.0:

| 3.1                                        | 3.0                                                | Lossless |
| ------------------------------------------ | -------------------------------------------------- | -------- |
| `type: [T, "null"]`                        | `type: T, nullable: true`                          | yes |
| `type: "null"`                             | `nullable: true, enum: [null]`                     | yes |
| `type: [A, B]` (+ `"null"`)                | `anyOf: [{type: A}, {type: B}]` (+ `nullable`)     | yes |
| `oneOf` / `anyOf` with a `{type: "null"}` branch | branch dropped, `nullable: true`; one branch left → `allOf: [branch]` | yes |
| `$ref` with sibling keywords               | `allOf: [{$ref}]`, siblings beside it              | yes |
| `const: v`                                 | `enum: [v]`                                        | yes |
| `exclusiveMinimum: x`                      | `minimum: x, exclusiveMinimum: true`               | yes |
| `exclusiveMinimum` and `minimum`           | the stricter; a dropped exclusive bound goes to `x-gwag-oas31` | yes |
| `examples: [x]`                            | `example: x`                                       | yes |
| `examples: [x, y, ...]`                    | `example: x`; the list in `x-gwag-oas31`           | no  |
| `true` / `false` schema                    | `{}` / `{not: {}}`                                 | yes |
| `$defs`                                    | `components.schemas` (the def's name, `Parent_Def` on a clash); `$ref`s rewritten | yes |
| `contentEncoding: base64`                  | `format: byte`; keyword in `x-gwag-oas31`          | yes |
| `contentMediaType` not text, JSON or XML   | `format: binary`; keyword in `x-gwag-oas31`        | yes |
| other `contentEncoding` / `contentMediaType`, `contentSchema` | `x-gwag-oas31`                  | no  |
| `prefixItems` (and `items` beside it)      | `items: {}`; both in `x-gwag-oas31`                | no  |
| `if` / `then` / `else`, `dependentSchemas`, `dependentRequired`, `patternProperties`, `propertyNames`, `contains`, `minContains`, `maxContains`, `unevaluatedItems`, `unevaluatedProperties` | `x-gwag-oas31` | no |
| `$id`, `$anchor`, `$dynamicRef`, `$dynamicAnchor`, `$schema`, `$vocabulary`, `$comment`, unknown keywords | `x-gwag-oas31` | no |
| `const` beside `enum`                      | `x-gwag-oas31`                                     | no  |

The document, 3.1 → 3.0:

| 3.1                                        | 3.0                                                | Lossless |
| ------------------------------------------ | -------------------------------------------------- | -------- |
| `webhooks`                                 | `x-webhooks`                                       | no  |
| `jsonSchemaDialect`, the default one       | dropped                                            | yes |
| `jsonSchemaDialect`, another               | `x-gwag-oas31`                                     | no  |
| `info.summary`, `license.identifier`       | `x-gwag-oas31`                                     | no  |
| `summary` / `description` beside a non-schema `$ref` | `x-gwag-oas31`                           | no  |
| Path Item `$ref` to `components.pathItems` | inlined; `components.pathItems` in `x-gwag-oas31`  | yes |
| `mutualTLS` security scheme                | `x-gwag-oas31` of `components`; requirements that use it are dropped from `security` (original list in `x-gwag-oas31`); a list left empty is removed, so an operation falls back to the document's `security` | no |
| no `paths`                                 | `paths: {}`                                        | yes |
| operation without `responses`              | `responses: {default: {description: ""}}`          | yes |

3.2 → 3.1 and 3.0 (schemas keep their 3.1 form for a 3.1 target):

| 3.2                                        | 3.1 / 3.0                                          | Lossless |
| ------------------------------------------ | -------------------------------------------------- | -------- |
| Path Item `query`, `additionalOperations`  | `x-additional-operations`                          | no  |
| Media Type `itemSchema`                    | `x-item-schema`; `schema` stays when present       | no  |
| `in: querystring` parameter                | `x-gwag-oas32` of the operation or Path Item (or of `components`) | no |
| Media Type `$ref` to `components.mediaTypes` | inlined; `components.mediaTypes` in `x-gwag-oas32` | yes |
| Example `dataValue`                        | `value` when there is none; `dataValue`, `serializedValue` in `x-gwag-oas32` | yes |
| Response without `description`             | `description: ""`                                  | yes |
| `$self`, Server `name`, Tag `summary` / `parent` / `kind`, Response `summary`, Discriminator `defaultMapping`, XML `nodeType`, Security Scheme `deprecated` / `oauth2MetadataUrl`, `deviceAuthorization` flow, Media Type `itemEncoding` / `prefixEncoding`, Encoding `encoding` / `prefixEncoding` / `itemEncoding` | `x-gwag-oas32` | no |

What gwag reads from a converted spec differs from the source in two
places. `format: binary` ingests as the `Upload` scalar where
`contentMediaType` ingested as `String`, and a hoisted `$defs` entry
becomes a type of its own. A `querystring` parameter is not read back.
`format: byte` and `contentEncoding: base64` both ingest as a base64
`String`, except that `format: byte` in `multipart/form-data` is a file.

In 3.1 output (`?openapi=3.1` of a 3.0 spec), schemas use the JSON
Schema 2020-12 forms:

| 3.0                                     | 3.1                                       |
| --------------------------------------- | ----------------------------------------- |
| `type: string, nullable: true`          | `type: [string, "null"]`                  |
| `allOf: [$ref], nullable: true`         | `oneOf: [$ref, {type: "null"}]`           |
| `minimum: 0, exclusiveMinimum: true`    | `exclusiveMinimum: 0`                     |
| `example: x`                            | `examples: [x]`                           |

A nullable `enum` also gets `null` in its values.

## Trap: parameters on an unexported field

**huma skips unexported fields when it discovers request parameters.**
An embedded field takes its name from its type, so embedding an
*unexported* type hides every parameter inside it:

```go
type scope struct {                // lowercase type name ⇒
    Dir string `query:"dir"`       // unexported FIELD name ⇒
}                                  // invisible to huma

type statusInput struct {
    scope                          // ← dir is dropped
    Spec string `query:"spec"`     // ← this one is fine
}
```

**Export the type and it works** — huma walks exported embedded structs
normally:

```go
type Scope struct {
    Dir string `query:"dir"`
}

type statusInput struct {
    Scope                          // ← dir is documented and bound
    Spec string `query:"spec"`
}
```

One character. Embedding is not the problem; **exportedness** is. The
same rule silently drops an ordinary unexported field carrying a
parameter tag.

gat binds parameters promoted out of an exported embed correctly as of
v1.3.2. Before that, the argument appeared in the GraphQL schema and the
proto request but was never written to the field — the same silent
zero-value failure one layer down.

### Why it is easy to misread

The failure is quiet in the worst way. `?dir=/some/path` is accepted and
ignored, the handler reads `""`, and whatever default it falls back to
looks like correct behaviour. The OpenAPI document omits the parameter
entirely, so a generated client cannot send it even if it wants to.
Nothing errors, nothing logs.

Because it is silent, it is easy to conclude the wrong thing — that
embedded params are unsupported and every input struct must be flattened.
They are supported. Check the case of the type name first.

### How you find out

gat refuses to mount, naming every unreachable parameter:

```
gat: 2 request parameter(s) unreachable by huma:
  status: statusInput.scope.Dir has `query:"dir"` — it sits inside an unexported embedded struct, so huma will not see it
  status: statusInput.scope.Now has `query:"now"` — it sits inside an unexported embedded struct, so huma will not see it

huma skips unexported fields when it discovers parameters, and an embedded field
takes its name from its type — so embedding an unexported type hides everything
inside it. The parameter is absent from the OpenAPI document and is never bound,
so the handler silently reads the zero value.

Fix: export the type or field (`scope` -> `Scope`). Exported embeds work fine.
```

gat cannot apply the fix — huma owns parameter discovery, and Go has no
way to promote a field's visibility — but gat is the layer that notices,
because it builds GraphQL and proto from that same document and the
parameter is simply absent. Plain huma gives you no warning at all.

There is related upstream discussion, though it is about *generic* /
interface-typed inputs rather than this visibility rule:

- [huma#617 — Allow anonymous fields to be used as request input
  parameters](https://github.com/danielgtaylor/huma/issues/617)
- [huma#870 — Enabling recursive process structs for
  parameters](https://github.com/danielgtaylor/huma/issues/870)

To unblock an existing codebase while types are being exported:

```go
g.AllowEmbeddedParams(true)   // before RegisterHuma; logs instead of failing
```

**Only parameter tags are affected.** A struct with no `query` / `path` /
`header` / `cookie` tags embeds normally whatever its case, and `Body`
fields are unaffected.

### Checking inputs gat does not capture

The mount-time check only sees operations registered through
`gat.Register`. Anything registered with plain `huma.Register` — the
incremental-adoption path above — is invisible to gat, and gat cannot
recover the Go type from the OpenAPI document precisely because the
parameter is missing from it.

`gat.CheckEmbeddedParams` is the same detector, exported, so those
inputs can be asserted in your own tests:

```go
func TestNoHiddenParams(t *testing.T) {
    if err := gat.CheckEmbeddedParams(
        reflect.TypeFor[listThingsInput](),
        reflect.TypeFor[getThingInput](),
    ); err != nil {
        t.Fatal(err)
    }
}
```

Worth doing even in a codebase with no gat at all: it is a five-line
test against a failure mode that otherwise ships silently.

## Constraints (current shape)

- Register every operation before `RegisterHuma` (or `RegisterHTTP`,
  `New(regs...)`). A later `Register`, `RegisterSSE` or `Subscribe`
  serves REST only, with no error; `g.StrictRegister(true)` makes it
  panic, naming the operation.
- One huma API per gat gateway, or one per version of a single
  namespace (`RegisterHumaVersion`, above). Several namespaces from
  several huma APIs are doable (BYO-IR path) but not the recommended
  path.
- Streams in gat are adopter-sourced (`gat.RegisterSSE`, above):
  single node, no broker. gat also has a separate
  publish/subscribe primitive, in-process by default, with HTTP peer
  fanout or NATS (`gatnats`) as options; see
  [`gat-pubsub.md`](./gat-pubsub.md). gwag's `ps.pub` / `ps.sub`
  GraphQL fields (auth tiers, channel bindings) and proto
  server-streaming subscriptions remain gwag-only.
- gat doesn't manage auth. `net/http` middleware wrapped around the
  router applies to gat's GraphQL/gRPC routes, since they ride on the
  same handler chain. huma middlewares (`api.UseMiddleware` and
  `huma.Operation.Middlewares`) captured by `gat.Register` run on every
  in-process call, in huma's order. A middleware that writes an error
  instead of calling `next` becomes the field's GraphQL error or the
  gRPC status.
- A GraphQL or gRPC call to an op registered with `gat.Register`,
  `gat.RegisterSSE` or `gat.Subscribe` runs huma's own request
  pipeline: gat builds the request from the call's arguments (path,
  query and cookie arguments; the body argument as JSON) and the
  inbound request's headers, and huma parses, applies `default` tags,
  validates and runs input `Resolve` methods exactly as over REST.
  Header parameters have no GraphQL argument or proto field: they are
  read from the inbound request's headers (for a subscription, the
  WebSocket upgrade request; over gRPC, the call's metadata). A
  refusal is a 422 (or the status a Resolver error carries): in
  GraphQL `extensions.status`, with per-field `extensions.fields`;
  over gRPC the status's code. The middleware sees the op's
  `Method()`, `Param()` and URL, and the body.
  `gw/gat/conformance_test.go` checks that a GraphQL or gRPC call
  hands the handler what the same REST call does, and
  `stream_conformance_test.go` the same for streams.
- Over gRPC, proto3 shapes differ from REST JSON: an unset scalar
  field is not sent (so a nullable scalar sent as its zero value
  arrives as null, and an enum's first value as unset), and a 64-bit
  integer is a decimal string in protojson.
  `g.ProtoPresence(true)` closes the first: every singular scalar and
  enum field renders proto3 `optional`, so a zero that was set is on
  the wire, both ways. Wire-compatible, but generated client code
  changes (Go: pointer fields), so it is off by default.
- The fast path: a GraphQL call to an op whose input has none of the
  shapes gat's own binding handles differently binds by gat's rules,
  then huma's input checks (validation, `Resolve`), without building
  a request. The shapes that keep huma's pipeline: a `default` tag, a
  header or cookie parameter, `[]byte` / `json.RawMessage`, a type
  with `UnmarshalJSON` or `UnmarshalText` (`time.Time`), `any`, an
  integer narrower than 64 bits other than `int32`, an unsigned
  integer, a Resolver. Over gRPC the op also needs no embedded struct
  (grpcgat's decoders do not shadow names as `encoding/json` does); a
  required field is checked for presence against the request as huma's
  pipeline reads it, so a zero proto3 leaves off the wire is refused
  as missing there too. A request to a fast op, Connect JSON or
  binary, is read straight into those args
  (`grpcgat/connect_argsplan.go`), not through protojson or
  `proto.Unmarshal` and a dynamicpb message; what it does not
  reproduce exactly falls back to them, and fuzz tests hold each pair
  together. `gw/gat/fast_bind.go` decides; the
  conformance suites run with it on and off, and fail when a fast op
  binds differently.
- Answers: `answer_conformance_test.go` checks an op's answer reads
  alike over REST, GraphQL and gRPC. By design: a selected GraphQL
  field is in the answer (null where REST omits an `omitempty` field);
  over gRPC a JSON value is a string field holding its JSON text, an
  enum value name carries the enum type prefix, and a zero value is
  left off the wire.
