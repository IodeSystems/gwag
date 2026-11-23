package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
	"github.com/mark3labs/mcp-go/server/servertest"
)

// newTestMCPServer builds an in-process MCP server exposing two tools
// and serves it over the Streamable HTTP transport via httptest.
func newTestMCPServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := mcpserver.NewMCPServer("test-mcp", "1.0.0",
		mcpserver.WithToolCapabilities(false),
	)
	s.AddTool(
		mcp.NewTool("echo",
			mcp.WithDescription("Echo the message back"),
			mcp.WithString("message", mcp.Required(), mcp.Description("Text to echo")),
		),
		func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return mcp.NewToolResultText("echo: " + req.GetArguments()["message"].(string)), nil
		},
	)
	s.AddTool(
		mcp.NewTool("greet",
			mcp.WithDescription("Greet someone in a tone"),
			mcp.WithString("name", mcp.Required()),
			mcp.WithString("tone", mcp.Enum("formal", "casual")),
		),
		func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			args := req.GetArguments()
			tone, _ := args["tone"].(string)
			return mcp.NewToolResultText(fmt.Sprintf("greet(%v, tone=%q)", args["name"], tone)), nil
		},
	)
	srv := servertest.NewTestStreamableHTTPServer(s)
	t.Cleanup(srv.Close)
	return srv
}

func mcpEndpoint(t *testing.T) string {
	t.Helper()
	return newTestMCPServer(t).URL
}

// TestAddMCP_ToolsSurfaceAsMutations pins that AddMCP introspects the
// upstream and exposes each tool as a GraphQL Mutation.
func TestAddMCP_ToolsSurfaceAsMutations(t *testing.T) {
	endpoint := mcpEndpoint(t)
	gw := New(WithoutMetrics(), WithoutBackpressure())
	t.Cleanup(gw.Close)
	if err := gw.AddMCP(MCPHTTP, endpoint, As("tools")); err != nil {
		t.Fatalf("AddMCP: %v", err)
	}
	srv := httptest.NewServer(gw.SchemaHandler())
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + "/schema/graphql")
	if err != nil {
		t.Fatalf("schema GET: %v", err)
	}
	defer resp.Body.Close()
	sdl, _ := io.ReadAll(resp.Body)
	for _, want := range []string{"type Mutation", "echo", "greet", "message: String"} {
		if !strings.Contains(string(sdl), want) {
			t.Errorf("SDL missing %q; got:\n%s", want, sdl)
		}
	}
}

// TestAddMCP_DispatchToolCall runs a tool end-to-end: GraphQL mutation
// → mcpDispatcher → tools/call → result conversion.
func TestAddMCP_DispatchToolCall(t *testing.T) {
	endpoint := mcpEndpoint(t)
	gw := New(WithoutMetrics(), WithoutBackpressure())
	t.Cleanup(gw.Close)
	if err := gw.AddMCP(MCPHTTP, endpoint, As("tools")); err != nil {
		t.Fatalf("AddMCP: %v", err)
	}
	srv := httptest.NewServer(gw.Handler())
	t.Cleanup(srv.Close)

	body := `{"query":"mutation { tools { echo(message:\"hello\") } }"}`
	resp, err := http.Post(srv.URL+"/graphql", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}
	var out struct {
		Data struct {
			Tools struct {
				Echo any `json:"echo"`
			} `json:"tools"`
		} `json:"data"`
		Errors []any `json:"errors"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if len(out.Errors) > 0 {
		t.Fatalf("graphql errors: %v", out.Errors)
	}
	result, ok := out.Data.Tools.Echo.(map[string]any)
	if !ok {
		t.Fatalf("echo result not an object: %T %v", out.Data.Tools.Echo, out.Data.Tools.Echo)
	}
	content, ok := result["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("result has no content blocks: %v", result)
	}
	first, _ := content[0].(map[string]any)
	if first["text"] != "echo: hello" {
		t.Errorf("echo text = %v; want %q", first["text"], "echo: hello")
	}
}

// TestAddMCP_UnreachableServerFails pins that a dead upstream at boot
// surfaces as a registration error rather than a half-registered slot.
func TestAddMCP_UnreachableServerFails(t *testing.T) {
	gw := New(WithoutMetrics(), WithoutBackpressure())
	t.Cleanup(gw.Close)
	err := gw.AddMCP(MCPHTTP, "http://127.0.0.1:1/mcp", As("dead"))
	if err == nil {
		t.Fatal("AddMCP against an unreachable server should fail")
	}
}

// newTestMCPSSEServer builds the same two-tool in-process MCP server as
// newTestMCPServer and serves it over the SSE transport via httptest.
// Returns the /sse endpoint URL, which is what MCPSSE passes to
// client.NewSSEMCPClient.
func newTestMCPSSEServer(t *testing.T) string {
	t.Helper()
	s := mcpserver.NewMCPServer("test-mcp-sse", "1.0.0",
		mcpserver.WithToolCapabilities(false),
	)
	s.AddTool(
		mcp.NewTool("echo",
			mcp.WithDescription("Echo the message back"),
			mcp.WithString("message", mcp.Required(), mcp.Description("Text to echo")),
		),
		func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return mcp.NewToolResultText("echo: " + req.GetArguments()["message"].(string)), nil
		},
	)
	s.AddTool(
		mcp.NewTool("greet",
			mcp.WithDescription("Greet someone in a tone"),
			mcp.WithString("name", mcp.Required()),
			mcp.WithString("tone", mcp.Enum("formal", "casual")),
		),
		func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			args := req.GetArguments()
			tone, _ := args["tone"].(string)
			return mcp.NewToolResultText(fmt.Sprintf("greet(%v, tone=%q)", args["name"], tone)), nil
		},
	)
	srv := servertest.NewTestServer(s)
	t.Cleanup(srv.Close)
	return srv.URL + "/sse"
}

// TestAddMCP_SSE_ToolsSurfaceAsMutations pins that AddMCP over the SSE
// transport introspects the upstream and exposes each tool as a GraphQL
// Mutation, the same as over Streamable HTTP.
func TestAddMCP_SSE_ToolsSurfaceAsMutations(t *testing.T) {
	endpoint := newTestMCPSSEServer(t)
	gw := New(WithoutMetrics(), WithoutBackpressure())
	t.Cleanup(gw.Close)
	if err := gw.AddMCP(MCPSSE, endpoint, As("tools")); err != nil {
		t.Fatalf("AddMCP: %v", err)
	}
	srv := httptest.NewServer(gw.SchemaHandler())
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + "/schema/graphql")
	if err != nil {
		t.Fatalf("schema GET: %v", err)
	}
	defer resp.Body.Close()
	sdl, _ := io.ReadAll(resp.Body)
	for _, want := range []string{"type Mutation", "echo", "greet", "message: String"} {
		if !strings.Contains(string(sdl), want) {
			t.Errorf("SDL missing %q; got:\n%s", want, sdl)
		}
	}
}

// mcpStdioTarget returns the command line for the stdio test server.
// It is a `go run` of the testdata helper in gw/testdata/mcpstdio,
// which exposes the same echo/greet tools as the HTTP and SSE
// in-process servers.
func mcpStdioTarget(t *testing.T) string {
	t.Helper()
	// go run compiles and launches the helper as a subprocess.
	// AddMCP splits the target on whitespace into argv.
	return "go run ./testdata/mcpstdio"
}

// TestAddMCP_Stdio_ToolsSurfaceAsMutations pins that AddMCP over the
// stdio transport introspects the upstream (spawning a subprocess) and
// exposes each tool as a GraphQL Mutation.
func TestAddMCP_Stdio_ToolsSurfaceAsMutations(t *testing.T) {
	target := mcpStdioTarget(t)
	gw := New(WithoutMetrics(), WithoutBackpressure())
	t.Cleanup(gw.Close)
	if err := gw.AddMCP(MCPStdio, target, As("tools")); err != nil {
		t.Fatalf("AddMCP(stdio): %v", err)
	}
	srv := httptest.NewServer(gw.SchemaHandler())
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + "/schema/graphql")
	if err != nil {
		t.Fatalf("schema GET: %v", err)
	}
	defer resp.Body.Close()
	sdl, _ := io.ReadAll(resp.Body)
	for _, want := range []string{"type Mutation", "echo", "greet", "message: String"} {
		if !strings.Contains(string(sdl), want) {
			t.Errorf("SDL missing %q; got:\n%s", want, sdl)
		}
	}
}

// TestAddMCP_Stdio_DispatchToolCall runs a tool end-to-end over the
// stdio transport: GraphQL mutation → mcpDispatcher → tools/call →
// result conversion. It mirrors TestAddMCP_DispatchToolCall (streamable-HTTP)
// over the stdio transport, proving the round-trip works over a
// subprocess as well as over a network connection.
func TestAddMCP_Stdio_DispatchToolCall(t *testing.T) {
	target := mcpStdioTarget(t)
	gw := New(WithoutMetrics(), WithoutBackpressure())
	t.Cleanup(gw.Close)
	if err := gw.AddMCP(MCPStdio, target, As("tools")); err != nil {
		t.Fatalf("AddMCP(stdio): %v", err)
	}
	srv := httptest.NewServer(gw.Handler())
	t.Cleanup(srv.Close)

	body := `{"query":"mutation { tools { echo(message:\"hello\") } }"}`
	resp, err := http.Post(srv.URL+"/graphql", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}
	var out struct {
		Data struct {
			Tools struct {
				Echo any `json:"echo"`
			} `json:"tools"`
		} `json:"data"`
		Errors []any `json:"errors"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if len(out.Errors) > 0 {
		t.Fatalf("graphql errors: %v", out.Errors)
	}
	result, ok := out.Data.Tools.Echo.(map[string]any)
	if !ok {
		t.Fatalf("echo result not an object: %T %v", out.Data.Tools.Echo, out.Data.Tools.Echo)
	}
	content, ok := result["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("result has no content blocks: %v", result)
	}
	first, _ := content[0].(map[string]any)
	if first["text"] != "echo: hello" {
		t.Errorf("echo text = %v; want %q", first["text"], "echo: hello")
	}
}

// TestAddMCP_SSE_DispatchToolCall runs a tool end-to-end over the SSE
// transport: GraphQL mutation → mcpDispatcher → tools/call → result
// conversion. It mirrors TestAddMCP_DispatchToolCall (streamable-HTTP)
// over the SSE transport, proving the round-trip works over SSE as well
// as HTTP.
func TestAddMCP_SSE_DispatchToolCall(t *testing.T) {
	endpoint := newTestMCPSSEServer(t)
	gw := New(WithoutMetrics(), WithoutBackpressure())
	t.Cleanup(gw.Close)
	if err := gw.AddMCP(MCPSSE, endpoint, As("tools")); err != nil {
		t.Fatalf("AddMCP: %v", err)
	}
	srv := httptest.NewServer(gw.Handler())
	t.Cleanup(srv.Close)

	body := `{"query":"mutation { tools { echo(message:\"hello\") } }"}`
	resp, err := http.Post(srv.URL+"/graphql", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}
	var out struct {
		Data struct {
			Tools struct {
				Echo any `json:"echo"`
			} `json:"tools"`
		} `json:"data"`
		Errors []any `json:"errors"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if len(out.Errors) > 0 {
		t.Fatalf("graphql errors: %v", out.Errors)
	}
	result, ok := out.Data.Tools.Echo.(map[string]any)
	if !ok {
		t.Fatalf("echo result not an object: %T %v", out.Data.Tools.Echo, out.Data.Tools.Echo)
	}
	content, ok := result["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("result has no content blocks: %v", result)
	}
	first, _ := content[0].(map[string]any)
	if first["text"] != "echo: hello" {
		t.Errorf("echo text = %v; want %q", first["text"], "echo: hello")
	}
}

// TestAddMCP_DispatchEveryTool pins the "each tool" clause of the MCP spec:
// every tool returned by tools/list is dispatchable as its own GraphQL
// Mutation, not just the first one. The test server exposes echo and greet;
// this runs both through the GraphQL endpoint in one request and checks each
// tool's tools/call round-trip returns its own JSON result.
func TestAddMCP_DispatchEveryTool(t *testing.T) {
	endpoint := mcpEndpoint(t)
	gw := New(WithoutMetrics(), WithoutBackpressure())
	t.Cleanup(gw.Close)
	if err := gw.AddMCP(MCPHTTP, endpoint, As("tools")); err != nil {
		t.Fatalf("AddMCP: %v", err)
	}
	srv := httptest.NewServer(gw.Handler())
	t.Cleanup(srv.Close)

	body := `{"query":"mutation { tools { echo(message:\"hello\") greet(name:\"world\", tone:formal) } }"}`
	resp, err := http.Post(srv.URL+"/graphql", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}
	var out struct {
		Data struct {
			Tools struct {
				Echo  any `json:"echo"`
				Greet any `json:"greet"`
			} `json:"tools"`
		} `json:"data"`
		Errors []any `json:"errors"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if len(out.Errors) > 0 {
		t.Fatalf("graphql errors: %v", out.Errors)
	}
	for name, want := range map[string]any{
		"echo":  "echo: hello",
		"greet": `greet(world, tone="formal")`,
	} {
		result, ok := map[string]any{"echo": out.Data.Tools.Echo, "greet": out.Data.Tools.Greet}[name].(map[string]any)
		if !ok {
			t.Fatalf("%s result not an object: %T %v", name, map[string]any{"echo": out.Data.Tools.Echo, "greet": out.Data.Tools.Greet}[name], map[string]any{"echo": out.Data.Tools.Echo, "greet": out.Data.Tools.Greet}[name])
		}
		content, ok := result["content"].([]any)
		if !ok || len(content) == 0 {
			t.Fatalf("%s result has no content blocks: %v", name, result)
		}
		first, _ := content[0].(map[string]any)
		if first["text"] != want {
			t.Errorf("%s text = %v; want %q", name, first["text"], want)
		}
	}
}

// TestAddMCP_RefusesCrossOriginRedirect pins GO-2026-6911: an MCP
// upstream that answers with a 3xx to another host must not make the
// gateway send a request there. mcp-go v1.6.0's default client only
// follows same-origin redirects; this guards against a regression in
// that default or a custom client in newMCPClient without the policy.
func TestAddMCP_RefusesCrossOriginRedirect(t *testing.T) {
	for _, tc := range []struct {
		name      string
		transport MCPTransport
		path      string
	}{
		{"http", MCPHTTP, "/mcp"},
		{"sse", MCPSSE, "/sse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(other.Close)
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
			}))
			t.Cleanup(front.Close)

			gw := New(WithoutMetrics(), WithoutBackpressure())
			t.Cleanup(gw.Close)
			if err := gw.AddMCP(tc.transport, front.URL+tc.path, As("redir")); err == nil {
				t.Fatal("AddMCP should fail when the upstream redirects to another origin")
			}
			if n := hits.Load(); n != 0 {
				t.Fatalf("redirect target got %d request(s); want 0", n)
			}
		})
	}
}
