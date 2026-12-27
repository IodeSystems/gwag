package irproto

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	greeterv1 "github.com/iodesystems/gwag/v2/examples/multi/gen/greeter/v1"
	"github.com/iodesystems/gwag/v2/gw/ir"
)

// Fixtures and helpers shared with gw/ir's tests (copied: an internal
// test package cannot import another's).

func greeterService() *ir.Service {
	svc := IngestProto(greeterv1.File_greeter_proto)[0]
	svc.Namespace = "greeter"
	svc.Version = "v1"
	return svc
}

// xAdditionalOperations is ir's extension for OpenAPI 3.2 methods a
// 3.0 Path Item has no field for.
const xAdditionalOperations = "x-additional-operations"

const openapiTestSpec = `{
  "openapi": "3.0.0",
  "info": {"title": "petstore", "version": "1.0.0", "description": "demo"},
  "paths": {
    "/pets/{id}": {
      "get": {
        "operationId": "getPet",
        "parameters": [
          {"name": "id", "in": "path", "required": true, "schema": {"type": "string"}},
          {"name": "verbose", "in": "query", "schema": {"type": "boolean"}}
        ],
        "responses": {
          "200": {
            "description": "ok",
            "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Pet"}}}
          }
        }
      },
      "post": {
        "operationId": "updatePet",
        "parameters": [
          {"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}
        ],
        "requestBody": {
          "required": true,
          "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Pet"}}}
        },
        "responses": {
          "200": {
            "description": "ok",
            "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Pet"}}}
          }
        }
      }
    },
    "/pets": {
      "post": {
        "operationId": "createPet",
        "requestBody": {
          "required": true,
          "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Pet"}}}
        },
        "responses": {
          "200": {
            "description": "ok",
            "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Pet"}}}
          }
        }
      }
    }
  },
  "components": {
    "schemas": {
      "Pet": {
        "type": "object",
        "required": ["id", "name"],
        "properties": {
          "id": {"type": "string"},
          "name": {"type": "string"},
          "tag": {"type": "string"},
          "ageYears": {"type": "integer", "format": "int32"},
          "weightG": {"type": "integer", "format": "int64"}
        }
      }
    }
  }
}`

// loadOpenAPI parses the test spec into a kin-openapi document.
// Helper kept tiny so the test files stay focused on assertions.
func loadOpenAPI(t *testing.T) *openapi3.T {
	t.Helper()
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData([]byte(openapiTestSpec))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := doc.Validate(loader.Context); err != nil {
		t.Fatalf("validate: %v", err)
	}
	return doc
}

const openapiStreamSpec = `{
  "openapi": "3.2.0",
  "info": {"title": "ticks", "version": "1.0.0"},
  "paths": {
    "/sse": {"get": {"operationId": "sseJSON",
      "parameters": [{"name": "n", "in": "query", "schema": {"type": "integer"}}],
      "responses": {"200": {"description": "ok", "content": {"text/event-stream": {"itemSchema": {
        "type": "object", "required": ["data"],
        "properties": {
          "data": {"type": "string", "contentMediaType": "application/json",
                   "contentSchema": {"$ref": "#/components/schemas/Tick"}},
          "event": {"type": "string"}, "id": {"type": "string"},
          "retry": {"type": "integer", "minimum": 0}}}}}}}}},
    "/sse-raw": {"get": {"operationId": "sseRaw",
      "responses": {"200": {"description": "ok", "content": {"text/event-stream": {"itemSchema": {
        "type": "object", "required": ["data"],
        "properties": {
          "data": {"type": "string"}, "event": {"type": "string"},
          "id": {"type": "string"}, "retry": {"type": "integer"}}}}}}}}},
    "/jsonl": {"get": {"operationId": "jsonl",
      "responses": {"200": {"description": "ok", "content": {"application/jsonl": {"itemSchema": {"$ref": "#/components/schemas/Tick"}}}}}}},
    "/ndjson": {"post": {"operationId": "ndjson",
      "responses": {"200": {"description": "ok", "content": {"application/x-ndjson": {"itemSchema": {"$ref": "#/components/schemas/Tick"}}}}}}},
    "/seq": {"get": {"operationId": "seq",
      "responses": {"200": {"description": "ok", "content": {"application/json-seq": {"itemSchema": {"$ref": "#/components/schemas/Tick"}}}}}}},
    "/both": {"get": {"operationId": "both",
      "responses": {"200": {"description": "ok", "content": {
        "application/json": {"schema": {"type": "array", "items": {"$ref": "#/components/schemas/Tick"}}},
        "application/jsonl": {"itemSchema": {"$ref": "#/components/schemas/Tick"}}}}}}},
    "/legacy": {"get": {"operationId": "legacy",
      "responses": {"200": {"description": "ok", "content": {"text/event-stream": {"schema": {"type": "string"}}}}}}}
  },
  "components": {"schemas": {"Tick": {"type": "object", "required": ["n"],
    "properties": {"n": {"type": "integer"}, "msg": {"type": "string"}}}}}
}`

func loadStreamSpec(t *testing.T) (*openapi3.T, *ir.Service) {
	t.Helper()
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData([]byte(openapiStreamSpec))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("validate: %v", err)
	}
	svc := ir.IngestOpenAPI(doc)
	svc.Namespace, svc.Version = "ticks", "v1"
	ir.PopulateSchemaIDs(svc)
	return doc, svc
}

const nestedListSpec = `{
  "openapi": "3.0.0",
  "info": {"title": "geo", "version": "1.0.0"},
  "paths": {
    "/regions": {
      "post": {
        "operationId": "putRegion",
        "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Region"}}}},
        "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Region"}}}}}
      }
    }
  },
  "components": {"schemas": {
    "Point": {"type": "object", "required": ["lon"], "properties": {"lon": {"type": "number"}}},
    "Region": {
      "type": "object",
      "required": ["points", "cubes", "rings"],
      "properties": {
        "points": {"type": "array", "items": {"type": "array", "items": {"type": "number"}}},
        "cubes":  {"type": "array", "items": {"type": "array", "nullable": true, "items": {"type": "array", "items": {"type": "integer"}}}},
        "rings":  {"type": "array", "items": {"type": "array", "items": {"$ref": "#/components/schemas/Point"}}}
      }
    }
  }}
}`

func nestedListService(t *testing.T) *ir.Service {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromData([]byte(nestedListSpec))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	svc := ir.IngestOpenAPI(doc)
	svc.Namespace = "geo"
	svc.Version = "v1"
	svc.ServiceName = "GeoService"
	return svc
}

const openapiSpecWithRef = `{
  "openapi": "3.0.0",
  "info": {"title": "t", "version": "1.0.0"},
  "paths": {
    "/pets": {
      "get": {
        "operationId": "listPets",
        "x-ref": "server/main.go:listPets",
        "responses": {"200": {"description": "ok"}}
      }
    }
  }
}`

// runtimeSDL builds the runtime graphql.Schema for svcs and prints it as
// SDL — the artifact the gateway serves at /schema/graphql, and the only
// GraphQL SDL producer in the package.
func runtimeSDL(t *testing.T, svcs ...*ir.Service) string {
	t.Helper()
	schema, err := ir.RenderGraphQLRuntime(svcs, ir.NewDispatchRegistry(), ir.RuntimeOptions{})
	if err != nil {
		t.Fatalf("RenderGraphQLRuntime: %v", err)
	}
	return ir.PrintSchemaSDL(schema)
}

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

func loadSpec(t *testing.T, raw []byte) *openapi3.T {
	t.Helper()
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData(raw)
	if err != nil {
		t.Fatalf("load: %v\n%s", err, raw)
	}
	if err := doc.Validate(loader.Context); err != nil {
		t.Fatalf("validate %s: %v\n%s", doc.OpenAPI, err, raw)
	}
	return doc
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}
