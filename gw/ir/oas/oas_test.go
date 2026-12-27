package oas

import (
	"encoding/json"
	"strings"
	"testing"
)

func mustParse(t *testing.T, spec string) *T {
	t.Helper()
	doc, err := Parse([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Unmodelled members survive a parse and marshal.
func TestRoundTripKeepsUnknownMembers(t *testing.T) {
	spec := `{"openapi":"3.1.0","info":{"title":"t","version":"1","summary":"s"},
"security":[{"k":[]}],"x-top":1,
"paths":{"/a":{"x-p":true,"servers":[{"url":"u"}],
  "get":{"operationId":"a","security":[],"responses":{"200":{"description":"ok","links":{"l":{}}},"x-r":2}}}},
"components":{"securitySchemes":{"k":{"type":"http","scheme":"bearer"}},
  "schemas":{"S":{"type":"object","x-s":"v","$comment":"c","properties":{"n":{"type":["string","null"]}}}}}}`
	doc := mustParse(t, spec)
	var want, got any
	if err := json.Unmarshal([]byte(spec), &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(mustJSON(t, doc)), &got); err != nil {
		t.Fatal(err)
	}
	if mustJSON(t, want) != mustJSON(t, got) {
		t.Fatalf("round trip:\n got %s\nwant %s", mustJSON(t, got), mustJSON(t, want))
	}
}

// A schema $ref resolves to the shared component; a recursive schema
// terminates.
func TestSchemaRefsShareAndRecurse(t *testing.T) {
	doc := mustParse(t, `{"openapi":"3.0.3","info":{"title":"t","version":"1"},"paths":{},
"components":{"schemas":{
  "Node":{"type":"object","properties":{"next":{"$ref":"#/components/schemas/Node"},"tag":{"$ref":"#/components/schemas/Tag"}}},
  "Tag":{"type":"string","description":"tag"}}}}`)
	node := doc.Components.Schemas["Node"].Value
	if node.Properties["next"].Value != node {
		t.Fatal("recursive $ref is not the component itself")
	}
	if node.Properties["tag"].Value != doc.Components.Schemas["Tag"].Value {
		t.Fatal("$ref is not shared")
	}
	if got := mustJSON(t, node.Properties["next"]); got != `{"$ref":"#/components/schemas/Node"}` {
		t.Fatalf("a $ref marshals as %s", got)
	}
}

// A pointer below a component schema, and a pointer into paths,
// resolve.
func TestSchemaPointerRefs(t *testing.T) {
	doc := mustParse(t, `{"openapi":"3.1.0","info":{"title":"t","version":"1"},
"paths":{"/a":{"get":{"responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"type":"integer"}}}}}}}},
"components":{"schemas":{
  "A":{"type":"object","$defs":{"L":{"type":"boolean"}},"properties":{
     "l":{"$ref":"#/components/schemas/A/$defs/L"},
     "p":{"$ref":"#/paths/~1a/get/responses/200/content/application~1json/schema"}}}}}}`)
	a := doc.Components.Schemas["A"].Value
	if v := a.Properties["l"].Value; v != a.Defs["L"].Value {
		t.Fatalf("$defs pointer: %+v", v)
	}
	if v := a.Properties["p"].Value; v == nil || !v.Type.Is(TypeInteger) {
		t.Fatalf("paths pointer: %+v", v)
	}
}

// In 3.1, annotations next to $ref apply to a copy; assertions become
// an allOf conjunct; x- members merge, the nearer winning. In 3.0
// $ref replaces its object.
func TestRefSiblings(t *testing.T) {
	const body = `"info":{"title":"t","version":"1"},"paths":{},
"components":{"schemas":{
  "T":{"type":"string","description":"own","x-a":1,"x-b":1},
  "U":{"properties":{"t":{"$ref":"#/components/schemas/T","description":"near","maxLength":3,"x-b":2}}}}}}`
	doc := mustParse(t, `{"openapi":"3.1.0",`+body)
	tt := doc.Components.Schemas["T"].Value
	got := doc.Components.Schemas["U"].Value.Properties["t"].Value
	if got == tt || tt.Description != "own" {
		t.Fatal("the shared target was written to")
	}
	if got.Description != "near" || len(got.AllOf) != 1 || got.AllOf[0].Value.MaxLength == nil || *got.AllOf[0].Value.MaxLength != 3 {
		t.Fatalf("siblings: %s", mustJSON(t, got))
	}
	if got.Extensions["x-a"] != float64(1) || got.Extensions["x-b"] != float64(2) {
		t.Fatalf("extensions: %v", got.Extensions)
	}

	doc = mustParse(t, `{"openapi":"3.0.3",`+body)
	if doc.Components.Schemas["U"].Value.Properties["t"].Value != doc.Components.Schemas["T"].Value {
		t.Fatal("3.0: siblings applied")
	}
}

// Parameter, response and path-item references resolve, with the 3.1
// description / summary next to them.
func TestComponentRefs(t *testing.T) {
	doc := mustParse(t, `{"openapi":"3.1.0","info":{"title":"t","version":"1"},
"paths":{
  "/a":{"get":{"parameters":[{"$ref":"#/components/parameters/P","description":"near"}],
    "responses":{"200":{"$ref":"#/components/responses/R"}}}},
  "/b":{"$ref":"#/components/pathItems/B","summary":"near"}},
"components":{
  "parameters":{"P":{"name":"p","in":"query","description":"own","schema":{"$ref":"#/components/schemas/S"}}},
  "responses":{"R":{"description":"ok"}},
  "schemas":{"S":{"type":"string"}},
  "pathItems":{"B":{"summary":"own","get":{"operationId":"b","responses":{"200":{"description":"ok"}}}}}}}`)
	p := doc.Paths.Value("/a").Get.Parameters[0].Value
	if p.Name != "p" || p.Description != "near" || p.Schema.Value != doc.Components.Schemas["S"].Value {
		t.Fatalf("parameter: %s", mustJSON(t, p))
	}
	if doc.Components.Parameters["P"].Value.Description != "own" {
		t.Fatal("the shared parameter was written to")
	}
	if r := doc.Paths.Value("/a").Get.Responses.Status(200).Value; r == nil || *r.Description != "ok" {
		t.Fatalf("response: %+v", r)
	}
	b := doc.Paths.Value("/b")
	if b.Get == nil || b.Get.OperationID != "b" || b.Summary != "near" {
		t.Fatalf("path item: %+v", b)
	}
	if got := mustJSON(t, b); got != `{"$ref":"#/components/pathItems/B","summary":"near"}` {
		t.Fatalf("a path item $ref marshals as %s", got)
	}
}

func TestParseErrors(t *testing.T) {
	for name, spec := range map[string]string{
		"missing":  `{"openapi":"3.0.3","info":{"title":"t","version":"1"},"paths":{"/a":{"get":{"responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"$ref":"#/components/schemas/Nope"}}}}}}}}}`,
		"external": `{"openapi":"3.0.3","info":{"title":"t","version":"1"},"paths":{"/a":{"get":{"responses":{"200":{"$ref":"other.json#/R"}}}}}}`,
		"cycle":    `{"openapi":"3.0.3","info":{"title":"t","version":"1"},"paths":{},"components":{"parameters":{"A":{"$ref":"#/components/parameters/B"},"B":{"$ref":"#/components/parameters/A"}}}}`,
	} {
		if _, err := Parse([]byte(spec)); err == nil || !strings.Contains(err.Error(), "openapi:") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestContentGet(t *testing.T) {
	json := &MediaType{}
	any := &MediaType{}
	img := &MediaType{}
	c := Content{"application/json, text/json": json, "image/*": img, "*/*": any}
	for mime, want := range map[string]*MediaType{
		"text/json":                       json,
		"Application/JSON; charset=utf-8": json,
		"image/png":                       img,
		"text/plain":                      any,
		"":                                any,
	} {
		if got := c.Get(mime); got != want {
			t.Errorf("Get(%q) = %p, want %p", mime, got, want)
		}
	}
	if c.Get("nonsense") != nil {
		t.Error("a mime without / matched a wildcard")
	}
}

func TestPathItemOperations(t *testing.T) {
	item := &PathItem{}
	get, query, copyOp := &Operation{}, &Operation{}, &Operation{}
	item.SetOperation("GET", get)
	item.SetOperation(MethodQuery, query)
	item.SetOperation("COPY", copyOp)
	item.AdditionalOperations["GET"] = &Operation{}
	ops := item.Operations()
	if len(ops) != 3 || ops["GET"] != get || ops[MethodQuery] != query || ops["COPY"] != copyOp {
		t.Fatalf("operations: %v", ops)
	}
}

func TestVersions(t *testing.T) {
	for v, want := range map[string][3]bool{"3.0.3": {true, false, false}, "3.1.0": {false, true, false}, "3.2.0": {false, true, true}} {
		doc := &T{OpenAPI: v}
		if got := [3]bool{doc.IsOpenAPI30(), doc.IsOpenAPI31OrLater(), doc.IsOpenAPI32OrLater()}; got != want {
			t.Errorf("%s: %v, want %v", v, got, want)
		}
	}
}
