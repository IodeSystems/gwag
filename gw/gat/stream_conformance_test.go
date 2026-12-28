package gat_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/danielgtaylor/huma/v2/sse"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"nhooyr.io/websocket"

	"github.com/iodesystems/gwag/v2/gw/gat"
	"github.com/iodesystems/gwag/v2/gw/gat/grpcgat"
)

// sconfInput is a stream's input with what gat used to bind by its own
// rules: a default, a bound, and a header.
type sconfInput struct {
	Room  string `query:"room" required:"true"`
	Limit int32  `query:"limit" default:"5" maximum:"10"`
	Trace string `header:"X-Trace"`
}

type SconfEcho struct {
	Room  string `json:"room"`
	Limit int32  `json:"limit"`
	Trace string `json:"trace"`
}

func echoOf(in *sconfInput) SconfEcho {
	return SconfEcho{Room: in.Room, Limit: in.Limit, Trace: in.Trace}
}

// streamOutcome is one stream call: the echoed input, or a refusal.
type streamOutcome struct {
	echo    *SconfEcho
	refused string
}

func (o streamOutcome) String() string {
	if o.echo != nil {
		return fmt.Sprintf("echo %+v", *o.echo)
	}
	return "refused: " + o.refused
}

// TestConformanceStreams pins that a stream's input binds alike over
// every surface: the REST SSE stream (huma), a GraphQL subscription and
// a gRPC server stream, for RegisterSSE; GraphQL and gRPC for Subscribe,
// which has no REST route.
func TestConformanceStreams(t *testing.T) {
	cases := []struct {
		name  string
		args  map[string]any // room, limit
		trace string
	}{
		{name: "default-applied", args: map[string]any{"room": "r1"}},
		{name: "set", args: map[string]any{"room": "r1", "limit": 3}, trace: "t1"},
		{name: "above-maximum", args: map[string]any{"room": "r1", "limit": 11}},
	}
	for _, kind := range []string{"sse", "subscribe"} {
		srv := newStreamConfGat(t, kind)
		md := streamConfMethod(t, srv.URL)
		for _, c := range cases {
			t.Run(kind+"/"+c.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				want := streamREST(t, ctx, srv.URL, c.args, c.trace)
				for _, got := range []struct {
					name string
					o    streamOutcome
				}{
					{"graphql", streamGraphQL(t, ctx, srv.URL, c.args, c.trace)},
					{"grpc", streamGRPC(t, ctx, srv, md, c.args, c.trace)},
				} {
					if (want.echo == nil) != (got.o.echo == nil) ||
						(want.echo != nil && *want.echo != *got.o.echo) {
						t.Errorf("%s: rest %v, %s %v", got.name, want, got.name, got.o)
					}
				}
			})
		}
	}
}

// newStreamConfGat registers the stream op "roomEvents" with RegisterSSE
// or Subscribe. For Subscribe, a REST route with the same input stands
// in as the reference: RegisterSSE on another path, same handler.
func newStreamConfGat(t *testing.T, kind string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("Demo", "1.0.0"))
	g := mustNewGat(t)
	gat.Register(api, g, huma.Operation{
		OperationID: "getProject",
		Method:      http.MethodGet,
		Path:        "/projects/{id}",
	}, func(ctx context.Context, in *getProjectInput) (*getProjectOutput, error) {
		return &getProjectOutput{Body: project{ID: in.ID}}, nil
	})
	sseOp := huma.Operation{OperationID: "roomEvents", Method: http.MethodGet, Path: "/rooms/events"}
	send := func(ctx context.Context, in *sconfInput, send sse.Sender) { _ = send.Data(echoOf(in)) }
	switch kind {
	case "sse":
		gat.RegisterSSE(api, g, sseOp, map[string]any{"echo": SconfEcho{}}, send)
	case "subscribe":
		// Subscribe has no REST route: huma's own SSE route with the
		// same input, outside gat, is the reference.
		sseOp.OperationID = "roomEventsRest"
		sse.Register(api, sseOp, map[string]any{"echo": SconfEcho{}}, send)
		gat.Subscribe(api, g, huma.Operation{OperationID: "roomEvents"},
			func(ctx context.Context, in *sconfInput) (<-chan *SconfEcho, error) {
				out := make(chan *SconfEcho, 1)
				e := echoOf(in)
				out <- &e
				close(out)
				return out, nil
			})
	}
	if err := gat.RegisterHuma(api, g, "/api"); err != nil {
		t.Fatalf("RegisterHuma: %v", err)
	}
	if err := grpcgat.Register(mux, g, "/api/grpc"); err != nil {
		t.Fatalf("grpcgat.Register: %v", err)
	}
	srv := httptest.NewUnstartedServer(h2c.NewHandler(mux, &http2.Server{}))
	srv.EnableHTTP2 = true
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func streamREST(t *testing.T, ctx context.Context, base string, args map[string]any, trace string) streamOutcome {
	t.Helper()
	q := url.Values{}
	for k, v := range args {
		q.Set(k, fmt.Sprint(v))
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/rooms/events?"+q.Encode(), nil)
	if trace != "" {
		req.Header.Set("X-Trace", trace)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return streamOutcome{refused: resp.Status}
	}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			var e SconfEcho
			if err := json.Unmarshal([]byte(data), &e); err != nil {
				t.Fatal(err)
			}
			return streamOutcome{echo: &e}
		}
	}
	return streamOutcome{refused: "no event"}
}

func streamGraphQL(t *testing.T, ctx context.Context, base string, args map[string]any, trace string) streamOutcome {
	t.Helper()
	// A header param is no GraphQL argument: it is read from the
	// inbound request, the WebSocket upgrade.
	h := http.Header{}
	if trace != "" {
		h.Set("X-Trace", trace)
	}
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/graphql", &websocket.DialOptions{
		Subprotocols: []string{"graphql-transport-ws"},
		HTTPHeader:   h,
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	wsSend(t, ctx, conn, wsMsg{Type: "connection_init"})
	if m := wsRecv(t, ctx, conn); m.Type != "connection_ack" {
		t.Fatalf("want connection_ack, got %+v", m)
	}
	var parts []string
	for _, k := range []string{"room", "limit"} {
		if v, ok := args[k]; ok {
			b, _ := json.Marshal(v)
			parts = append(parts, k+": "+string(b))
		}
	}
	q := fmt.Sprintf("subscription { Demo_roomEvents(%s) { room limit trace } }", strings.Join(parts, ", "))
	wsSend(t, ctx, conn, subscribeMsg("1", q))
	m := wsRecv(t, ctx, conn)
	if m.Type != "next" {
		return streamOutcome{refused: m.Type + " " + string(m.Payload)}
	}
	var res struct {
		Data   map[string]SconfEcho `json:"data"`
		Errors []json.RawMessage    `json:"errors"`
	}
	if err := json.Unmarshal(m.Payload, &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) > 0 {
		return streamOutcome{refused: string(m.Payload)}
	}
	e := res.Data["Demo_roomEvents"]
	return streamOutcome{echo: &e}
}

func streamConfMethod(t *testing.T, base string) protoreflect.MethodDescriptor {
	t.Helper()
	fds := &descriptorpb.FileDescriptorSet{}
	if err := proto.Unmarshal(mustGET(t, base+"/api/schema/proto"), fds); err != nil {
		t.Fatal(err)
	}
	files, err := protodesc.NewFiles(fds)
	if err != nil {
		t.Fatal(err)
	}
	return findMethod(t, files, "roomEvents")
}

func streamGRPC(t *testing.T, ctx context.Context, srv *httptest.Server, md protoreflect.MethodDescriptor, args map[string]any, trace string) streamOutcome {
	t.Helper()
	procedure := "/" + string(md.Parent().(protoreflect.ServiceDescriptor).FullName()) + "/" + string(md.Name())
	client := connect.NewClient[dynamicpb.Message, dynamicpb.Message](
		srv.Client(), srv.URL+"/api/grpc"+procedure,
		connect.WithSchema(md),
		connect.WithResponseInitializer(func(spec connect.Spec, msg any) error {
			*msg.(*dynamicpb.Message) = *dynamicpb.NewMessage(spec.Schema.(protoreflect.MethodDescriptor).Output())
			return nil
		}),
	)
	in := dynamicpb.NewMessage(md.Input())
	b, _ := json.Marshal(args)
	if err := protojson.Unmarshal(b, in); err != nil {
		t.Fatal(err)
	}
	req := connect.NewRequest(in)
	if trace != "" {
		req.Header().Set("X-Trace", trace)
	}
	stream, err := client.CallServerStream(ctx, req)
	if err != nil {
		return streamOutcome{refused: err.Error()}
	}
	defer stream.Close()
	if !stream.Receive() {
		return streamOutcome{refused: fmt.Sprint(stream.Err())}
	}
	msg := stream.Msg()
	var body proto.Message = msg
	if oneof := msg.Descriptor().Oneofs().ByName("value"); oneof != nil {
		if set := msg.WhichOneof(oneof); set != nil {
			body = msg.Get(set).Message().Interface()
		}
	}
	out, _ := protojson.Marshal(body)
	var e SconfEcho
	if err := json.Unmarshal(out, &e); err != nil {
		t.Fatal(err)
	}
	return streamOutcome{echo: &e}
}
