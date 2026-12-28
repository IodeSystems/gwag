package gat_test

// Conformance: an operation called over GraphQL (in process) must hand its
// handler the same input as the same call over huma's REST path, and refuse
// what REST refuses. huma is the spec. Each case registers one op, sends one
// REST request and the equivalent GraphQL request (the same JSON values, as
// variables), and compares what the handler received, or how each refused.
//
// A case marked gap is a known mismatch: it is logged, not failed, and it
// fails once it conforms, so the marker is removed with the fix. Run with -v
// for the full table.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/iodesystems/gwag/v2/gw/gat"
	"github.com/iodesystems/gwag/v2/gw/gat/grpcgat"
)

type confCase struct {
	name string
	// register registers op "conf" on api and records the handler's input.
	register func(api huma.API, g *gat.Gateway, got *any)
	method   string         // REST method; GET maps to a Query, else a Mutation
	path     string         // REST path with path params filled in
	query    url.Values     // REST query
	header   http.Header    // sent on both requests
	args     map[string]any // GraphQL args; "body" is also the REST body
	gap      string         // known GraphQL mismatch, with the reason
	grpcGap  string         // known gRPC mismatch, with the reason
	// jsonGap: known Connect JSON mismatch; empty means grpcGap,
	// noGap means none.
	jsonGap string
}

const noGap = "none"

func confOp[I any](method, path string) func(huma.API, *gat.Gateway, *any) {
	return func(api huma.API, g *gat.Gateway, got *any) {
		gat.Register(api, g, huma.Operation{OperationID: "conf", Method: method, Path: path},
			func(ctx context.Context, in *I) (*okOutput, error) {
				*got = *in
				out := &okOutput{}
				out.Body.OK = true
				return out, nil
			})
	}
}

// outcome is what one transport did with the call.
type outcome struct {
	called bool
	input  any
	status int    // refusal status; 0 when GraphQL refused without one
	detail string // refusal text
}

func (o outcome) String() string {
	if o.called {
		return fmt.Sprintf("called with %+v", o.input)
	}
	return fmt.Sprintf("refused %d: %s", o.status, o.detail)
}

func runREST(t *testing.T, mux http.Handler, c confCase, got *any) outcome {
	t.Helper()
	*got = nil
	u := c.path
	if len(c.query) > 0 {
		u += "?" + c.query.Encode()
	}
	var body []byte
	if c.args["body"] != nil {
		body = mustMarshal(t, c.args["body"])
	}
	req := httptest.NewRequest(c.method, u, bytes.NewReader(body))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, vs := range c.header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if *got != nil {
		return outcome{called: true, input: *got}
	}
	return outcome{status: rec.Code, detail: strings.TrimSpace(rec.Body.String())}
}

func runGraphQL(t *testing.T, mux http.Handler, c confCase, got *any) outcome {
	t.Helper()
	*got = nil
	root := "Mutation"
	kw := "mutation"
	if c.method == http.MethodGet {
		root, kw = "Query", "query"
	}
	ns := introspectField(t, mux, root, "Demo")
	argTypes := introspectArgs(t, mux, ns, "conf")
	var decls, uses []string
	vars := map[string]any{}
	names := make([]string, 0, len(c.args))
	for k := range c.args {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		typ, ok := argTypes[k]
		if !ok {
			return outcome{detail: fmt.Sprintf("no GraphQL argument %q (have %v)", k, keys(argTypes))}
		}
		decls = append(decls, fmt.Sprintf("$%s: %s", k, typ))
		uses = append(uses, fmt.Sprintf("%s: $%s", k, k))
		vars[k] = c.args[k]
	}
	q := kw
	if len(decls) > 0 {
		q += "(" + strings.Join(decls, ", ") + ")"
	}
	call := "conf"
	if len(uses) > 0 {
		call += "(" + strings.Join(uses, ", ") + ")"
	}
	q += " { Demo { " + call + " { ok } } }"
	resp := confPost(t, mux, q, vars, c.header)
	if *got != nil {
		return outcome{called: true, input: *got}
	}
	var r struct {
		Errors []struct {
			Message    string         `json:"message"`
			Extensions map[string]any `json:"extensions"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(resp, &r)
	o := outcome{detail: strings.TrimSpace(string(resp))}
	if len(r.Errors) > 0 {
		o.detail = r.Errors[0].Message
		if s, ok := r.Errors[0].Extensions["status"].(float64); ok {
			o.status = int(s)
		}
	}
	return o
}

func confPost(t *testing.T, mux http.Handler, q string, vars map[string]any, h http.Header) []byte {
	t.Helper()
	b := mustMarshal(t, map[string]any{"query": q, "variables": vars})
	req := httptest.NewRequest(http.MethodPost, "/api/graphql", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	for k, vs := range h {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec.Body.Bytes()
}

type typeRef struct {
	Kind   string   `json:"kind"`
	Name   string   `json:"name"`
	OfType *typeRef `json:"ofType"`
}

func (r *typeRef) String() string {
	switch r.Kind {
	case "NON_NULL":
		return r.OfType.String() + "!"
	case "LIST":
		return "[" + r.OfType.String() + "]"
	}
	return r.Name
}

const typeRefSel = `kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name } } } }`

func introspectType(t *testing.T, mux http.Handler, name string) []struct {
	Name string  `json:"name"`
	Type typeRef `json:"type"`
	Args []struct {
		Name string  `json:"name"`
		Type typeRef `json:"type"`
	} `json:"args"`
} {
	t.Helper()
	q := fmt.Sprintf(`{ __type(name: %q) { fields { name type { %s } args { name type { %s } } } } }`, name, typeRefSel, typeRefSel)
	var r struct {
		Data struct {
			Type struct {
				Fields []struct {
					Name string  `json:"name"`
					Type typeRef `json:"type"`
					Args []struct {
						Name string  `json:"name"`
						Type typeRef `json:"type"`
					} `json:"args"`
				} `json:"fields"`
			} `json:"__type"`
		} `json:"data"`
	}
	if err := json.Unmarshal(confPost(t, mux, q, nil, nil), &r); err != nil {
		t.Fatal(err)
	}
	return r.Data.Type.Fields
}

func introspectField(t *testing.T, mux http.Handler, typ, field string) string {
	t.Helper()
	for _, f := range introspectType(t, mux, typ) {
		if f.Name == field {
			r := &f.Type
			for r.OfType != nil {
				r = r.OfType
			}
			return r.Name
		}
	}
	t.Fatalf("%s.%s not in schema", typ, field)
	return ""
}

func introspectArgs(t *testing.T, mux http.Handler, typ, field string) map[string]string {
	t.Helper()
	for _, f := range introspectType(t, mux, typ) {
		if f.Name == field {
			out := map[string]string{}
			for _, a := range f.Args {
				out[a.Name] = a.Type.String()
			}
			return out
		}
	}
	t.Fatalf("%s.%s not in schema", typ, field)
	return nil
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// conforms reports whether g did what r did: the same input, or a refusal
// on both. A refusal's status is compared when GraphQL carries one.
func conforms(r, g outcome, name string) (bool, string) {
	switch {
	case r.called && g.called:
		if reflect.DeepEqual(r.input, g.input) {
			return true, ""
		}
		return false, fmt.Sprintf("input differs\n  rest:    %#v\n  %-8s %#v", r.input, name+":", g.input)
	case !r.called && !g.called:
		if g.status != 0 && g.status != r.status {
			return false, fmt.Sprintf("both refuse, status differs: rest %d, %s %d", r.status, name, g.status)
		}
		return true, ""
	case r.called:
		return false, fmt.Sprintf("rest calls the handler, %s refuses\n  rest:    %v\n  %-8s %v", name, r, name+":", g)
	default:
		return false, fmt.Sprintf("rest refuses, %s calls the handler\n  rest:    %v\n  %-8s %v", name, r, name+":", g)
	}
}

// fastCases must take the fast path (fast_bind.go) over GraphQL, so the
// suite checks it and not only huma's pipeline.
var fastCases = map[string]bool{"body/flat": true, "body/range-ok": true, "body/minimum": true, "body/shadowed-name": true, "query/required-missing": true, "path/values": true}

// TestConformanceRESTvsGraphQL runs the suite with the fast path on (as
// served); TestConformanceNoFastBind with every op on huma's pipeline.
func TestConformanceRESTvsGraphQL(t *testing.T) { runConformance(t, true) }

func TestConformanceNoFastBind(t *testing.T) {
	defer gat.SetFastBind(gat.SetFastBind(false))
	runConformance(t, false)
}

func runConformance(t *testing.T, fast bool) {
	var mismatches, gaps, fastOnes []string
	for _, c := range conformanceCases() {
		t.Run(c.name, func(t *testing.T) {
			if c.method == "" {
				c.method = http.MethodPost
			}
			if c.path == "" {
				c.path = "/conf"
			}
			var got any
			serve := func(presence bool) (*http.ServeMux, *gat.Gateway) {
				mux := http.NewServeMux()
				api := humago.New(mux, huma.DefaultConfig("Demo", "1.0.0"))
				g := mustNewGat(t).ProtoPresence(presence)
				c.register(api, g, &got)
				if err := gat.RegisterHuma(api, g, "/api"); err != nil {
					t.Fatalf("RegisterHuma: %v", err)
				}
				if err := grpcgat.Register(mux, g, "/api/grpc"); err != nil {
					t.Fatalf("grpcgat.Register: %v", err)
				}
				return mux, g
			}
			mux, g := serve(false)
			presenceMux, _ := serve(true)
			switch isFast := gat.FastBound(g, "conf"); {
			case isFast && !fast:
				t.Errorf("fast path taken with it off")
			case isFast:
				fastOnes = append(fastOnes, c.name)
			case fast && fastCases[c.name]:
				t.Errorf("not on the fast path; fastCases lists it")
			}
			r := runREST(t, mux, c, &got)
			// ProtoPresence closes the proto-shape gaps.
			presenceGap := c.grpcGap
			if strings.HasPrefix(presenceGap, "proto shape:") {
				presenceGap = ""
			}
			jsonGap, jsonPresenceGap := c.jsonGap, c.jsonGap
			switch jsonGap {
			case "":
				jsonGap, jsonPresenceGap = c.grpcGap, presenceGap
			case noGap:
				jsonGap, jsonPresenceGap = "", ""
			}
			for _, tr := range []struct {
				name string
				gap  string
				mux  http.Handler
				run  func(*testing.T, http.Handler, confCase, *any) outcome
			}{
				{"graphql", c.gap, mux, runGraphQL},
				{"grpc", c.grpcGap, mux, runGRPC},
				{"grpc+presence", presenceGap, presenceMux, runGRPC},
				{"connect-json", jsonGap, mux, runConnectJSON},
				{"connect-json+presence", jsonPresenceGap, presenceMux, runConnectJSON},
			} {
				o := tr.run(t, tr.mux, c, &got)
				ok, why := conforms(r, o, tr.name)
				switch {
				case ok && tr.gap != "":
					t.Errorf("%s conforms now; remove the gap marker (%s)", tr.name, tr.gap)
				case ok:
					t.Logf("%s ok: rest %v", tr.name, r)
				case tr.gap != "":
					gaps = append(gaps, c.name+" ("+tr.name+"): "+tr.gap)
					t.Logf("%s known gap (%s): %s", tr.name, tr.gap, why)
				default:
					mismatches = append(mismatches, c.name+" ("+tr.name+")")
					t.Errorf("%s: %s", tr.name, why)
				}
			}
		})
	}
	if fast {
		t.Logf("fast path: %s", strings.Join(fastOnes, ", "))
	}
	if len(gaps) > 0 {
		t.Logf("known gaps:\n  %s", strings.Join(gaps, "\n  "))
	}
	if len(mismatches) > 0 {
		t.Logf("mismatches:\n  %s", strings.Join(mismatches, "\n  "))
	}
}

// runGRPC makes the call over gRPC (Connect protocol, binary codec): the
// args become the request message by protojson, as a gRPC client's JSON
// would, then go on the wire as proto bytes.
func runGRPC(t *testing.T, mux http.Handler, c confCase, got *any) outcome {
	t.Helper()
	*got = nil
	proc, in := protoMethod(t, mux, "conf")
	msg := dynamicpb.NewMessage(in)
	if err := protojson.Unmarshal(mustMarshal(t, protoShape(c.args, in)), msg); err != nil {
		return outcome{detail: "cannot build the request message: " + err.Error()}
	}
	b, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/grpc"+proc, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/proto")
	req.Header.Set("Connect-Protocol-Version", "1")
	for k, vs := range c.header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if *got != nil {
		return outcome{called: true, input: *got}
	}
	return outcome{detail: fmt.Sprintf("%d %s", rec.Code, strings.TrimSpace(rec.Body.String()))}
}

// runConnectJSON makes the call over Connect with the JSON codec: the
// request is the protojson a client would send.
func runConnectJSON(t *testing.T, mux http.Handler, c confCase, got *any) outcome {
	t.Helper()
	*got = nil
	proc, in := protoMethod(t, mux, "conf")
	req := httptest.NewRequest(http.MethodPost, "/api/grpc"+proc, bytes.NewReader(mustMarshal(t, protoShape(c.args, in))))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	for k, vs := range c.header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if *got != nil {
		return outcome{called: true, input: *got}
	}
	return outcome{detail: fmt.Sprintf("%d %s", rec.Code, strings.TrimSpace(rec.Body.String()))}
}

// protoShape is v as a gRPC client sends it for md: enum values by their
// proto names, a JSON value in a string field as JSON text.
func protoShape(v any, md protoreflect.MessageDescriptor) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := make(map[string]any, len(m))
	for k, item := range m {
		fd := md.Fields().ByJSONName(k)
		if fd == nil {
			fd = md.Fields().ByName(protoreflect.Name(k))
		}
		if fd == nil {
			out[k] = item
			continue
		}
		out[k] = protoField(item, fd)
	}
	return out
}

func protoField(v any, fd protoreflect.FieldDescriptor) any {
	switch {
	case fd.IsMap():
		m, ok := v.(map[string]any)
		if !ok {
			return v
		}
		out := make(map[string]any, len(m))
		for k, item := range m {
			out[k] = protoValue(item, fd.MapValue())
		}
		return out
	case fd.IsList():
		l, ok := v.([]any)
		if !ok {
			return v
		}
		out := make([]any, len(l))
		for i, item := range l {
			out[i] = protoValue(item, fd)
		}
		return out
	}
	return protoValue(v, fd)
}

func protoValue(v any, fd protoreflect.FieldDescriptor) any {
	switch fd.Kind() {
	case protoreflect.EnumKind:
		if s, ok := v.(string); ok {
			ed := fd.Enum()
			if ed.Values().ByName(protoreflect.Name(s)) == nil {
				if ev := ed.Values().ByName(protoreflect.Name(string(ed.Name()) + "_" + s)); ev != nil {
					return string(ev.Name())
				}
			}
		}
	case protoreflect.StringKind:
		if _, ok := v.(string); !ok && v != nil {
			b, _ := json.Marshal(v)
			return string(b)
		}
	case protoreflect.MessageKind:
		return protoShape(v, fd.Message())
	}
	return v
}

// protoMethod finds an operation's method in the served proto: its
// Connect procedure path and its input message.
func protoMethod(t *testing.T, mux http.Handler, operationID string) (string, protoreflect.MessageDescriptor) {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/schema/proto", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/schema/proto: %d %s", rec.Code, rec.Body.String())
	}
	fds := &descriptorpb.FileDescriptorSet{}
	if err := proto.Unmarshal(rec.Body.Bytes(), fds); err != nil {
		t.Fatal(err)
	}
	files, err := protodesc.NewFiles(fds)
	if err != nil {
		t.Fatal(err)
	}
	var proc string
	var in protoreflect.MessageDescriptor
	files.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		for i := 0; i < fd.Services().Len(); i++ {
			svc := fd.Services().Get(i)
			for j := 0; j < svc.Methods().Len(); j++ {
				m := svc.Methods().Get(j)
				if strings.EqualFold(string(m.Name()), operationID) {
					proc, in = "/"+string(svc.FullName())+"/"+string(m.Name()), m.Input()
					return false
				}
			}
		}
		return true
	})
	if in == nil {
		t.Fatalf("no proto method for %q", operationID)
	}
	return proc, in
}

// ---- case types ----

type cFlat struct {
	Body struct {
		Name  string  `json:"name"`
		Count int     `json:"count"`
		Ratio float64 `json:"ratio"`
		On    bool    `json:"on"`
	}
}

type CRef struct {
	Agent   string `json:"agent"`
	Session string `json:"session"`
}

type CPage struct {
	Limit int `json:"limit"`
}

type cEmbedBody struct {
	CRef
	Name string `json:"name"`
}
type cEmbed struct{ Body cEmbedBody }

type cEmbedPtrBody struct {
	*CPage
	Name string `json:"name"`
}
type cEmbedPtr struct{ Body cEmbedPtrBody }

type CShadow struct {
	Name  string `json:"name"`
	Other string `json:"other"`
}
type cShadowBody struct {
	CShadow
	Name string `json:"name"`
}
type cShadowed struct{ Body cShadowBody }

type cOmitBody struct {
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
}
type cOmit struct{ Body cOmitBody }

type cNullableBody struct {
	Name *string `json:"name,omitempty"`
	N    *int    `json:"n,omitempty"`
}
type cNullable struct{ Body cNullableBody }

type cDefaultBody struct {
	Name string `json:"name"`
	Def  string `json:"def,omitempty" default:"dflt"`
	N    int    `json:"n,omitempty" default:"7"`
	On   bool   `json:"on,omitempty" default:"true"`
}
type cDefault struct{ Body cDefaultBody }

type cNestedDefaultItem struct {
	ID   string `json:"id"`
	Kind string `json:"kind,omitempty" default:"plain"`
}
type cNestedDefaultBody struct {
	Items []cNestedDefaultItem `json:"items"`
	Sub   *cNestedDefaultItem  `json:"sub,omitempty"`
}
type cNestedDefault struct{ Body cNestedDefaultBody }

type cRequiredBody struct {
	Name string `json:"name"`
	Must string `json:"must"`
}
type cRequired struct{ Body cRequiredBody }

type cEnumBody struct {
	Kind string `json:"kind" enum:"a,b"`
}
type cEnum struct{ Body cEnumBody }

type cRangeBody struct {
	N    int      `json:"n" minimum:"1" maximum:"10"`
	S    string   `json:"s" minLength:"2" maxLength:"4"`
	L    []string `json:"l" maxItems:"2"`
	Code string   `json:"code" pattern:"^[a-z]+$"`
}
type cRange struct{ Body cRangeBody }

type cFormatBody struct {
	Email string `json:"email" format:"email"`
	ID    string `json:"id" format:"uuid"`
	At    string `json:"at" format:"date-time"`
}
type cFormat struct{ Body cFormatBody }

type cLongBody struct {
	Big int64   `json:"big"`
	U   uint32  `json:"u"`
	F32 float32 `json:"f32"`
	Neg int8    `json:"neg"`
}
type cLong struct{ Body cLongBody }

type cTimeBody struct {
	At time.Time `json:"at"`
}
type cTime struct{ Body cTimeBody }

type cRawBody struct {
	Raw json.RawMessage `json:"raw"`
}
type cRaw struct{ Body cRawBody }

type cMapBody struct {
	Counts map[string]int  `json:"counts"`
	Refs   map[string]CRef `json:"refs"`
	Any    map[string]any  `json:"any"`
}
type cMap struct{ Body cMapBody }

type cBytesBody struct {
	Data []byte `json:"data"`
}
type cBytes struct{ Body cBytesBody }

// cUnmarshaler decodes itself from an object with a "v" key into Value.
type cUnmarshaler struct{ Value string }

func (u *cUnmarshaler) UnmarshalJSON(b []byte) error {
	var m struct {
		V string `json:"v"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	u.Value = "decoded:" + m.V
	return nil
}

func (cUnmarshaler) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: "object", Properties: map[string]*huma.Schema{"v": {Type: "string"}}}
}

type cCustomBody struct {
	U cUnmarshaler `json:"u"`
}
type cCustom struct{ Body cCustomBody }

type cAnyBody struct {
	V any `json:"v"`
}
type cAny struct{ Body cAnyBody }

type cResolverBody struct {
	Name string `json:"name"`
}

func (b *cResolverBody) Resolve(ctx huma.Context) []error {
	if b.Name == "bad" {
		return []error{&huma.ErrorDetail{Message: "name is bad", Location: "body.name", Value: b.Name}}
	}
	return nil
}

type cResolver struct{ Body cResolverBody }

type cQuery struct {
	Limit int       `query:"limit" default:"5" maximum:"10"`
	Tags  []string  `query:"tags"`
	Flag  bool      `query:"flag"`
	Since time.Time `query:"since"`
}

type cQueryUnsigned struct {
	N  uint32   `query:"n"`
	Ns []uint32 `query:"ns"`
}

type cQueryRequired struct {
	Q string `query:"q" required:"true"`
}

type cQueryMinLength struct {
	Q string `query:"q" minLength:"2"`
	E string `query:"e" enum:"a,b"`
	N int64  `query:"n" minimum:"1"`
}

type cBodyMinLength struct {
	Body struct {
		Name string `json:"name" minLength:"2"`
		Must string `json:"must"`
	}
}

type cPath struct {
	ID string `path:"id" pattern:"^[a-z]+$"`
	N  int    `path:"n"`
}

type cHeader struct {
	Trace string `header:"X-Trace"`
	Mode  string `header:"X-Mode" default:"fast"`
}

type cCookie struct {
	Sid string `cookie:"sid"`
}

type cQueryDefaultList struct {
	Tags []string `query:"tags" default:"a,b"`
}

func conformanceCases() []confCase {
	return []confCase{
		{name: "body/flat", register: confOp[cFlat](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"name": "n", "count": 3, "ratio": 0.5, "on": true}}},
		{name: "body/embedded-exported", register: confOp[cEmbed](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"agent": "a", "session": "s", "name": "n"}}},
		{name: "body/embedded-pointer", register: confOp[cEmbedPtr](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"limit": 4, "name": "n"}}},
		{name: "body/shadowed-name", register: confOp[cShadowed](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"name": "outer", "other": "o"}}},
		{name: "body/omitempty-omitted", register: confOp[cOmit](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"name": "n"}}},
		{name: "body/nullable-null", register: confOp[cNullable](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"name": nil}}},
		{name: "body/nullable-set", grpcGap: "proto shape: a nullable scalar renders without proto3 presence, so 0 is sent as unset", register: confOp[cNullable](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"name": "x", "n": 0}}},
		{name: "body/default-omitted", register: confOp[cDefault](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"name": "n"}}},
		{name: "body/default-sent", register: confOp[cDefault](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"name": "n", "def": "mine", "n": 1, "on": false}}},
		{name: "body/nested-default", register: confOp[cNestedDefault](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"items": []any{map[string]any{"id": "1"}}, "sub": map[string]any{"id": "2"}}}},
		{name: "body/required-missing", register: confOp[cRequired](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"name": "n"}}},
		{name: "body/enum-ok", grpcGap: "proto shape: an enum's first value is number 0, which proto3 leaves off the wire, so it arrives as unset", register: confOp[cEnum](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"kind": "a"}}},
		{name: "body/enum-bad", register: confOp[cEnum](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"kind": "c"}}},
		{name: "body/range-ok", register: confOp[cRange](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"n": 5, "s": "abc", "l": []any{"x"}, "code": "ab"}}},
		{name: "body/minimum", register: confOp[cRange](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"n": 0, "s": "abc", "l": []any{}, "code": "ab"}}},
		{name: "body/maxLength", register: confOp[cRange](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"n": 1, "s": "abcdef", "l": []any{}, "code": "ab"}}},
		{name: "body/maxItems", register: confOp[cRange](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"n": 1, "s": "ab", "l": []any{"a", "b", "c"}, "code": "ab"}}},
		{name: "body/pattern", register: confOp[cRange](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"n": 1, "s": "ab", "l": []any{}, "code": "AB"}}},
		{name: "body/format-ok", register: confOp[cFormat](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"email": "a@b.co", "id": "6f1c2a8e-5d0b-4b6e-9a3e-1f2d3c4b5a69", "at": "2026-12-27T10:00:00Z"}}},
		{name: "body/format-bad", register: confOp[cFormat](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"email": "nope", "id": "nope", "at": "nope"}}},
		{name: "body/int64-exact", register: confOp[cLong](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"big": int64(9007199254740993), "u": 1, "f32": 1.5, "neg": -5}}},
		{name: "body/uint32-above-int32", register: confOp[cLong](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"big": 1, "u": 4000000000, "f32": 1, "neg": 1}}},
		{name: "body/int64-as-string", grpcGap: "by design: a proto int64 takes a decimal string (protojson); REST wants a number", gap: "by design: a GraphQL Long takes a string to keep precision; REST wants a number", register: confOp[cLong](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"big": "9007199254740993", "u": 1, "f32": 1, "neg": 1}}},
		{name: "body/int8-overflow", register: confOp[cLong](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"big": 1, "u": 1, "f32": 1, "neg": 300}}},
		{name: "body/time", register: confOp[cTime](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"at": "2026-12-27T10:00:00.5+02:00"}}},
		{name: "body/raw-message", register: confOp[cRaw](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"raw": map[string]any{"a": []any{1, "x"}}}}},
		{name: "body/maps", register: confOp[cMap](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"counts": map[string]any{"a": 1}, "refs": map[string]any{"r": map[string]any{"agent": "a", "session": "s"}}, "any": map[string]any{"k": []any{true}}}}},
		{name: "body/bytes", register: confOp[cBytes](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"data": "aGVsbG8="}}},
		{name: "body/json-unmarshaler", register: confOp[cCustom](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"u": map[string]any{"v": "x"}}}},
		{name: "body/any", register: confOp[cAny](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"v": map[string]any{"n": 1.5}}}},
		{name: "body/resolver-ok", register: confOp[cResolver](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"name": "good"}}},
		{name: "body/resolver-refuses", register: confOp[cResolver](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"name": "bad"}}},

		{name: "query/default-omitted", register: confOp[cQuery](http.MethodGet, "/conf"), method: http.MethodGet,
			args: map[string]any{}},
		{name: "query/values", register: confOp[cQuery](http.MethodGet, "/conf"), method: http.MethodGet,
			query: url.Values{"limit": {"3"}, "tags": {"a,b"}, "flag": {"true"}, "since": {"2026-12-27T10:00:00Z"}},
			args:  map[string]any{"limit": 3, "tags": []any{"a", "b"}, "flag": true, "since": "2026-12-27T10:00:00Z"}},
		{name: "query/uint32-above-int32", register: confOp[cQueryUnsigned](http.MethodGet, "/conf"), method: http.MethodGet,
			query: url.Values{"n": {"4000000000"}, "ns": {"1,4000000000"}}, args: map[string]any{"n": "4000000000", "ns": []any{"1", "4000000000"}}},
		{name: "query/maximum", register: confOp[cQuery](http.MethodGet, "/conf"), method: http.MethodGet,
			query: url.Values{"limit": {"50"}}, args: map[string]any{"limit": 50}},
		{name: "query/required-missing", register: confOp[cQueryRequired](http.MethodGet, "/conf"), method: http.MethodGet,
			args: map[string]any{}},
		{name: "query/required-empty", register: confOp[cQueryRequired](http.MethodGet, "/conf"), method: http.MethodGet,
			query: url.Values{"q": {""}}, args: map[string]any{"q": ""}},
		{name: "query/minLength-empty", register: confOp[cQueryMinLength](http.MethodGet, "/conf"), method: http.MethodGet,
			query: url.Values{"q": {""}}, args: map[string]any{"q": ""}},
		{name: "query/minLength-short", register: confOp[cQueryMinLength](http.MethodGet, "/conf"), method: http.MethodGet,
			query: url.Values{"q": {"x"}}, args: map[string]any{"q": "x"}},
		{name: "query/enum-empty", gap: "by design: a GraphQL enum has no empty value", grpcGap: "by design: a proto enum has no empty value",
			// protojson drops the unknown name "": not sent, as REST reads it.
			jsonGap: noGap, register: confOp[cQueryMinLength](http.MethodGet, "/conf"), method: http.MethodGet,
			query: url.Values{"e": {""}}, args: map[string]any{"e": ""}},
		{name: "query/enum-outside", jsonGap: "by design: protojson (DiscardUnknown) drops an enum name it does not know, for schema skew; the field arrives unset", register: confOp[cQueryMinLength](http.MethodGet, "/conf"), method: http.MethodGet,
			query: url.Values{"e": {"z"}}, args: map[string]any{"e": "z"}},
		{name: "query/minimum-zero", grpcGap: "proto shape: a zero int64 is not sent without presence, so it is not validated", register: confOp[cQueryMinLength](http.MethodGet, "/conf"), method: http.MethodGet,
			query: url.Values{"n": {"0"}}, args: map[string]any{"n": 0}},
		{name: "body/minLength-empty", register: confOp[cBodyMinLength](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"name": "", "must": "m"}}},
		{name: "body/required-empty", grpcGap: "proto shape: an empty string is not sent without presence, so a required one is missing", register: confOp[cBodyMinLength](http.MethodPost, "/conf"),
			args: map[string]any{"body": map[string]any{"name": "nn", "must": ""}}},
		{name: "query/default-list", register: confOp[cQueryDefaultList](http.MethodGet, "/conf"), method: http.MethodGet,
			args: map[string]any{}},
		{name: "path/values", register: confOp[cPath](http.MethodGet, "/conf/{id}/{n}"), method: http.MethodGet,
			path: "/conf/abc/4", args: map[string]any{"id": "abc", "n": 4}},
		{name: "path/pattern", register: confOp[cPath](http.MethodGet, "/conf/{id}/{n}"), method: http.MethodGet,
			path: "/conf/ABC/4", args: map[string]any{"id": "ABC", "n": 4}},
		{name: "group/prefixed-path", method: http.MethodGet, path: "/v9/conf/abc/4",
			register: func(api huma.API, g *gat.Gateway, got *any) {
				confOp[cPath](http.MethodGet, "/conf/{id}/{n}")(huma.NewGroup(api, "/v9"), g, got)
			},
			args: map[string]any{"id": "abc", "n": 4}},
		{name: "group/empty-path", method: http.MethodGet, path: "/v9/conf",
			register: func(api huma.API, g *gat.Gateway, got *any) {
				confOp[cQuery](http.MethodGet, "")(huma.NewGroup(api, "/v9/conf"), g, got)
			},
			args: map[string]any{}}, // limit's default applies
		{name: "header/values-and-default", register: confOp[cHeader](http.MethodGet, "/conf"), method: http.MethodGet,
			header: http.Header{"X-Trace": {"t1"}}, args: map[string]any{}},
		{name: "cookie/value", register: confOp[cCookie](http.MethodGet, "/conf"), method: http.MethodGet,
			header: http.Header{"Cookie": {"sid=s1"}}, args: map[string]any{"sid": "s1"}},
	}
}
