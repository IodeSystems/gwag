package gat_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"nhooyr.io/websocket"

	"github.com/iodesystems/gwag/v2/gw/gat"
)

// newWSGat serves a one-op gat, configured by opt before the build,
// and returns its base URL.
func newWSGat(t *testing.T, opt func(*gat.Gateway)) string {
	t.Helper()
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("Demo", "1.0.0"))
	g := mustNewGat(t)
	opt(g)
	gat.Register(api, g, huma.Operation{
		OperationID: "getProject",
		Method:      http.MethodGet,
		Path:        "/projects/{id}",
	}, func(ctx context.Context, in *getProjectInput) (*getProjectOutput, error) {
		return &getProjectOutput{Body: project{ID: in.ID}}, nil
	})
	if err := gat.RegisterHuma(api, g, "/api"); err != nil {
		t.Fatalf("RegisterHuma: %v", err)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// dialOrigin opens a WebSocket to path with the given Origin header.
func dialOrigin(ctx context.Context, base, path, origin string) (*websocket.Conn, error) {
	h := http.Header{}
	h.Set("Origin", origin)
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+path, &websocket.DialOptions{
		Subprotocols: []string{"graphql-transport-ws"},
		HTTPHeader:   h,
	})
	return conn, err
}

func TestWS_OriginPolicy(t *testing.T) {
	paths := []string{"/api/graphql", "/api" + gat.SubscribePath + "?channel=c"}
	cases := []struct {
		name string
		opt  func(*gat.Gateway)
		ok   bool
	}{
		{"default refuses another origin", func(*gat.Gateway) {}, false},
		{"skip accepts any origin", func(g *gat.Gateway) { g.WSSkipOriginCheck(true) }, true},
		{"pattern accepts a match", func(g *gat.Gateway) { g.WSOriginPatterns("*.example.com") }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := newWSGat(t, c.opt)
			for _, p := range paths {
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				conn, err := dialOrigin(ctx, base, p, "https://app.example.com")
				cancel()
				if conn != nil {
					conn.Close(websocket.StatusNormalClosure, "")
				}
				if (err == nil) != c.ok {
					t.Fatalf("%s: dial err = %v, want ok=%v", p, err, c.ok)
				}
			}
		})
	}
}

func TestWS_InitTimeout(t *testing.T) {
	base := newWSGat(t, func(g *gat.Gateway) { g.WSInitTimeout(50 * time.Millisecond) })
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/graphql", &websocket.DialOptions{
		Subprotocols: []string{"graphql-transport-ws"},
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	// No connection_init: the server closes after 50ms, well inside
	// the 4s read deadline (the default would be 3s).
	start := time.Now()
	_, _, err = conn.Read(ctx)
	var ce websocket.CloseError
	if !errors.As(err, &ce) || ce.Reason != "init timeout" {
		t.Fatalf("read err = %v, want close \"init timeout\"", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("closed after %v, want about 50ms", d)
	}
}

func TestStrictRegister(t *testing.T) {
	late := huma.Operation{OperationID: "lateOp", Method: http.MethodGet, Path: "/late/{id}"}
	handler := func(ctx context.Context, in *getProjectInput) (*getProjectOutput, error) {
		return &getProjectOutput{}, nil
	}
	build := func(strict bool) (huma.API, *gat.Gateway) {
		mux := http.NewServeMux()
		api := humago.New(mux, huma.DefaultConfig("Demo", "1.0.0"))
		g := mustNewGat(t).StrictRegister(strict)
		gat.Register(api, g, huma.Operation{OperationID: "getProject", Method: http.MethodGet, Path: "/projects/{id}"}, handler)
		if err := gat.RegisterHuma(api, g, "/api"); err != nil {
			t.Fatalf("RegisterHuma: %v", err)
		}
		return api, g
	}

	api, g := build(false)
	gat.Register(api, g, late, handler) // dropped, no panic

	api, g = build(true)
	defer func() {
		r := recover()
		if s, _ := r.(string); !strings.Contains(s, `"lateOp"`) {
			t.Fatalf("recover = %v, want a panic naming lateOp", r)
		}
	}()
	gat.Register(api, g, late, handler)
}
