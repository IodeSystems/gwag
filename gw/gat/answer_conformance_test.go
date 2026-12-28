package gat_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/iodesystems/gwag/v2/gw/gat"
	"github.com/iodesystems/gwag/v2/gw/gat/grpcgat"
)

// ansCase is one answer shape: op "ans" (GET /ans) answers body.
type ansCase struct {
	name     string
	register func(api huma.API, g *gat.Gateway)
	gap      string // known GraphQL mismatch, with the reason
	grpcGap  string // known gRPC mismatch, with the reason
}

type ansOut[B any] struct{ Body B }

func ansOp[B any](body B) func(huma.API, *gat.Gateway) {
	return func(api huma.API, g *gat.Gateway) {
		gat.Register(api, g, huma.Operation{OperationID: "ans", Method: http.MethodGet, Path: "/ans"},
			func(context.Context, *struct{}) (*ansOut[B], error) { return &ansOut[B]{Body: body}, nil })
	}
}

type aLong struct {
	Big int64 `json:"big"`
	Neg int64 `json:"neg"`
	Low int64 `json:"low"`
}
type aUnsigned struct {
	U64 uint64 `json:"u64"`
	U32 uint32 `json:"u32"`
}
type aFloat struct {
	F   float64 `json:"f"`
	Big float64 `json:"big"`
	F32 float32 `json:"f32"`
}
type aTime struct {
	T time.Time `json:"t"`
}
type aRaw struct {
	Raw json.RawMessage `json:"raw"`
}
type aAny struct {
	V any `json:"v"`
}
type aNullable struct {
	Nil *string `json:"nil"`
	Set *string `json:"set"`
	N   *int64  `json:"n"`
}
type aMap struct {
	Counts map[string]int64  `json:"counts"`
	Names  map[string]string `json:"names"`
}
type aBytes struct {
	Bin []byte `json:"bin"`
}
type aNestedItem struct {
	ID int64 `json:"id"`
}
type aNested struct {
	Sub   aNestedItem   `json:"sub"`
	Items []aNestedItem `json:"items"`
	Ids   []int64       `json:"ids"`
}
type aEnum struct {
	Kind string `json:"kind" enum:"a,b"`
}
type aOmit struct {
	Name string `json:"name,omitempty"`
	N    int32  `json:"n,omitempty"`
}
type aZero struct {
	Name string `json:"name"`
	N    int32  `json:"n"`
	On   bool   `json:"on"`
}

func strp(s string) *string { return &s }
func i64p(n int64) *int64   { return &n }

func answerCases() []ansCase {
	return []ansCase{
		{name: "long", register: ansOp(aLong{Big: 9007199254740993, Neg: -9007199254740993, Low: 7})},
		{name: "unsigned", register: ansOp(aUnsigned{U64: 18446744073709551615, U32: 4294967295})},
		{name: "float", register: ansOp(aFloat{F: 1.5, Big: 1e300, F32: 0.1})},
		{name: "time", register: ansOp(aTime{T: time.Date(2026, 12, 27, 10, 11, 12, 123456789, time.UTC)})},
		{name: "raw", grpcGap: "proto shape: a JSON value is a string field holding its JSON text", register: ansOp(aRaw{Raw: json.RawMessage(`{"a":[1,"x",9007199254740993]}`)})},
		{name: "any", grpcGap: "proto shape: a JSON value is a string field holding its JSON text", register: ansOp(aAny{V: map[string]any{"n": int64(9007199254740993), "s": "x"}})},
		{name: "nullable", register: ansOp(aNullable{Set: strp("x"), N: i64p(9007199254740993)})},
		{name: "map", register: ansOp(aMap{Counts: map[string]int64{"a": 9007199254740993}, Names: map[string]string{"k": "v"}})},
		{name: "bytes", register: ansOp(aBytes{Bin: []byte{0, 1, 2, 255}})},
		{name: "nested", register: ansOp(aNested{Sub: aNestedItem{ID: 9007199254740993}, Items: []aNestedItem{{ID: 9007199254740995}}, Ids: []int64{9007199254740997}})},
		{name: "enum", grpcGap: "proto shape: enum value names carry the enum type prefix in the rendered proto", register: ansOp(aEnum{Kind: "b"})},
		{name: "omitempty", register: ansOp(aOmit{}),
			gap: "by design: a selected GraphQL field is always in the answer, null where REST omits it"},
		{name: "zero", register: ansOp(aZero{})},
	}
}

// TestConformanceAnswers pins that an op's answer reads alike over REST,
// GraphQL and gRPC (Connect, JSON codec). A Long, which GraphQL and
// protojson send as a decimal string, counts as the same number.
func TestConformanceAnswers(t *testing.T) {
	for _, c := range answerCases() {
		t.Run(c.name, func(t *testing.T) {
			serve := func(presence bool) *http.ServeMux {
				mux := http.NewServeMux()
				api := humago.New(mux, huma.DefaultConfig("Demo", "1.0.0"))
				g := mustNewGat(t).ProtoPresence(presence)
				c.register(api, g)
				if err := gat.RegisterHuma(api, g, "/api"); err != nil {
					t.Fatalf("RegisterHuma: %v", err)
				}
				if err := grpcgat.Register(mux, g, "/api/grpc"); err != nil {
					t.Fatalf("grpcgat.Register: %v", err)
				}
				return mux
			}
			mux, presenceMux := serve(false), serve(true)
			rest := answerREST(t, mux)
			for _, s := range []struct {
				name, gap string
				got       any
				absent    absence
			}{
				{"graphql", c.gap, answerGraphQL(t, mux), absentNever},
				// proto3 leaves zero values off the wire.
				{"grpc", c.grpcGap, answerGRPC(t, mux), absentZero},
				// With presence a set zero is on the wire; a null is
				// still left off.
				{"grpc+presence", c.grpcGap, answerGRPC(t, presenceMux), absentNull},
			} {
				diffs := answerDiff("", rest, s.got, s.absent)
				switch {
				case len(diffs) == 0 && s.gap != "":
					t.Errorf("%s conforms now; remove the gap marker (%s)", s.name, s.gap)
				case len(diffs) == 0:
				case s.gap != "":
					t.Logf("%s known gap (%s): %s", s.name, s.gap, strings.Join(diffs, "; "))
				default:
					t.Errorf("%s: %s", s.name, strings.Join(diffs, "; "))
				}
			}
		})
	}
}

func decodeExact(t *testing.T, b []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return v
}

func answerREST(t *testing.T, mux http.Handler) any {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ans", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("REST: %d %s", rec.Code, rec.Body.String())
	}
	v := decodeExact(t, rec.Body.Bytes())
	if m, ok := v.(map[string]any); ok {
		delete(m, "$schema")
	}
	return v
}

func answerGraphQL(t *testing.T, mux http.Handler) any {
	t.Helper()
	ns := introspectField(t, mux, "Query", "Demo")
	out := introspectField(t, mux, ns, "ans")
	q := "query { Demo { ans " + selectionOf(t, mux, out, 0) + " } }"
	resp := confPost(t, mux, q, nil, nil)
	var r struct {
		Data   json.RawMessage `json:"data"`
		Errors []any           `json:"errors"`
	}
	if err := json.Unmarshal(resp, &r); err != nil || len(r.Errors) > 0 {
		t.Fatalf("GraphQL %s: %s", q, resp)
	}
	v := decodeExact(t, r.Data)
	return v.(map[string]any)["Demo"].(map[string]any)["ans"]
}

// selectionOf is the full selection set of an object type.
func selectionOf(t *testing.T, mux http.Handler, typ string, depth int) string {
	t.Helper()
	if depth > 4 {
		t.Fatalf("selection of %s too deep", typ)
	}
	var parts []string
	for _, f := range introspectType(t, mux, typ) {
		r := &f.Type
		for r.OfType != nil {
			r = r.OfType
		}
		if r.Kind == "OBJECT" {
			parts = append(parts, f.Name+" "+selectionOf(t, mux, r.Name, depth+1))
		} else {
			parts = append(parts, f.Name)
		}
	}
	return "{ " + strings.Join(parts, " ") + " }"
}

func answerGRPC(t *testing.T, mux http.Handler) any {
	t.Helper()
	proc, _ := protoMethod(t, mux, "ans")
	req := httptest.NewRequest(http.MethodPost, "/api/grpc"+proc, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return fmt.Sprintf("refused %d %s", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	return decodeExact(t, rec.Body.Bytes())
}

// absence is which REST values a key missing from an answer matches.
type absence int

const (
	absentNever absence = iota
	absentNull          // a null
	absentZero          // a null or a zero value
)

// answerDiff lists where got differs from want (the REST answer).
func answerDiff(path string, want, got any, absent absence) []string {
	if numText(want) != "" && numText(want) == numText(got) {
		return nil
	}
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s: rest %v, got %v", orRoot(path), show(want), show(got))}
		}
		var out []string
		ks := make([]string, 0, len(w)+len(g))
		for k := range w {
			ks = append(ks, k)
		}
		for k := range g {
			if _, ok := w[k]; !ok {
				ks = append(ks, k)
			}
		}
		sort.Strings(ks)
		for _, k := range ks {
			wv, inW := w[k]
			gv, inG := g[k]
			switch {
			case !inG && absent == absentZero && isZeroJSON(wv),
				!inG && absent == absentNull && wv == nil:
			case !inG:
				out = append(out, fmt.Sprintf("%s.%s: rest %v, missing", path, k, show(wv)))
			case !inW:
				out = append(out, fmt.Sprintf("%s.%s: not in rest, got %v", path, k, show(gv)))
			default:
				out = append(out, answerDiff(path+"."+k, wv, gv, absent)...)
			}
		}
		return out
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return []string{fmt.Sprintf("%s: rest %v, got %v", orRoot(path), show(want), show(got))}
		}
		var out []string
		for i := range w {
			out = append(out, answerDiff(fmt.Sprintf("%s[%d]", path, i), w[i], g[i], absent)...)
		}
		return out
	}
	if reflect.DeepEqual(want, got) {
		return nil
	}
	return []string{fmt.Sprintf("%s: rest %v, got %v", orRoot(path), show(want), show(got))}
}

// numText is a number's text, from a JSON number or a decimal string.
func numText(v any) string {
	switch x := v.(type) {
	case json.Number:
		return string(x)
	case string:
		if _, err := json.Number(x).Int64(); err == nil {
			return x
		}
		if strings.Trim(x, "0123456789-") == "" && x != "" && x != "-" {
			return x // beyond int64
		}
	}
	return ""
}

func isZeroJSON(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case json.Number:
		f, _ := x.Float64()
		return f == 0
	case string:
		return x == ""
	case bool:
		return !x
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

func orRoot(p string) string {
	if p == "" {
		return "(root)"
	}
	return p
}

func show(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
