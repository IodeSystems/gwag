package ir

import (
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

// OpenAPI 3.2 adds the QUERY method as a Path Item field and custom
// methods under additionalOperations. HEAD / OPTIONS are not ingested
// and must be reported by UnsupportedOpenAPIOperations.
const openapi32Spec = `{
  "openapi": "3.2.0",
  "info": {"title": "q", "version": "1.0.0"},
  "paths": {
    "/things/search": {
      "get": {
        "operationId": "listThings",
        "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "object"}}}}}
      },
      "query": {
        "operationId": "searchThings",
        "requestBody": {
          "required": true,
          "content": {"application/json": {"schema": {
            "type": "object", "properties": {"name": {"type": "string"}}
          }}}
        },
        "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "object"}}}}}
      },
      "head": {
        "operationId": "headThings",
        "responses": {"200": {"description": "ok"}}
      },
      "additionalOperations": {
        "PURGE": {
          "operationId": "purgeThings",
          "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "object"}}}}}
        },
        "LINK": {
          "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "object"}}}}}
        }
      }
    },
    "/other": {
      "options": {"responses": {"200": {"description": "ok"}}}
    }
  }
}`

func loadOpenAPI32(t *testing.T) *openapi3.T {
	t.Helper()
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData([]byte(openapi32Spec))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := doc.Validate(loader.Context); err != nil {
		t.Fatalf("validate: %v", err)
	}
	return doc
}

func TestOpenAPIIngest_32Methods(t *testing.T) {
	svc := IngestOpenAPI(loadOpenAPI32(t))

	type want struct {
		method string
		kind   OpKind
	}
	wants := []struct {
		name string
		want
	}{
		{"listThings", want{"GET", OpQuery}},
		{"searchThings", want{"QUERY", OpQuery}},
		{"LINK/things/search", want{"LINK", OpMutation}},
		{"purgeThings", want{"PURGE", OpMutation}},
	}
	if len(svc.Operations) != len(wants) {
		var names []string
		for _, o := range svc.Operations {
			names = append(names, o.Name)
		}
		t.Fatalf("ops=%v, want %d", names, len(wants))
	}
	for i, w := range wants {
		op := svc.Operations[i]
		if op.Name != w.name || op.HTTPMethod != w.method || op.Kind != w.kind || op.HTTPPath != "/things/search" {
			t.Errorf("op[%d]=%s %s kind=%v path=%s, want %s %s kind=%v", i, op.Name, op.HTTPMethod, op.Kind, op.HTTPPath, w.name, w.method, w.kind)
		}
		if op.Origin == nil {
			t.Errorf("%s: Origin not set", op.Name)
		}
	}
	search := svc.Operations[1]
	var body *Arg
	for _, a := range search.Args {
		if a.Name == "body" {
			body = a
		}
	}
	if body == nil || body.OpenAPILocation != "body" || !body.Required {
		t.Fatalf("searchThings body arg = %+v, want required body", body)
	}

	got := UnsupportedOpenAPIOperations(loadOpenAPI32(t))
	if strings.Join(got, ",") != "HEAD /things/search,OPTIONS /other" {
		t.Fatalf("UnsupportedOpenAPIOperations=%v", got)
	}
}
