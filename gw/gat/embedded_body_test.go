package gat_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/iodesystems/gwag/v2/gw/gat"
)

// A request body that embeds an exported struct. huma's schema promotes its
// fields and REST decodes them (encoding/json), so the in-process GraphQL
// path must set them too. An embed of an unexported type is not in huma's
// schema: REST refuses its fields as unexpected properties.

type SessionRef struct {
	Agent   string `json:"agent"`
	Session string `json:"session"`
}

type Paging struct {
	Limit int `json:"limit"`
}

type renameBody struct {
	SessionRef
	*Paging
	Name string `json:"name"`
}

type renameInput struct {
	Body renameBody
}

func TestEmbeddedBodyFieldsBindLikeREST(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("Demo", "1.0.0"))
	g := mustNewGat(t)

	var got renameBody
	gat.Register(api, g, huma.Operation{
		OperationID: "rename", Method: http.MethodPost, Path: "/rename",
	}, func(ctx context.Context, in *renameInput) (*okOutput, error) {
		got = in.Body
		out := &okOutput{}
		out.Body.OK = true
		return out, nil
	})
	if err := gat.RegisterHuma(api, g, "/api"); err != nil {
		t.Fatalf("RegisterHuma: %v", err)
	}

	check := func(via string) {
		t.Helper()
		if got.Agent != "A" || got.Session != "S" || got.Name != "N" {
			t.Fatalf("%s: agent=%q session=%q name=%q, want A S N", via, got.Agent, got.Session, got.Name)
		}
		if got.Paging == nil || got.Limit != 7 {
			t.Fatalf("%s: pointer embed not set: %+v", via, got.Paging)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/rename",
		strings.NewReader(`{"agent":"A","session":"S","limit":7,"name":"N"}`))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("rest: %d %s", rec.Code, rec.Body.String())
	}
	check("rest")

	got = renameBody{}
	q := `{"query":"mutation { Demo { rename(body: {agent:\"A\", session:\"S\", limit:7, name:\"N\"}) { ok } } }"}`
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(q))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"errors"`) {
		t.Fatalf("graphql: %d %s", rec.Code, rec.Body.String())
	}
	check("graphql")
}
