package gat

import (
	"encoding/json"
	"reflect"
	"testing"
)

type jfInner struct {
	A string `json:"a"`
	B string // untagged: key "B"
	C string `json:"c"`
}

type JFOther struct {
	C string `json:"c"` // ties jfInner.C at depth 1: ambiguous, dropped
	D string `json:"d"`
}

type jfTagged struct {
	E string `json:"e"`
}

type jfUntaggedE struct {
	E string
}

type jfDeep struct {
	jfInner
}

type jfOuter struct {
	jfInner  // unexported embed by value: promoted
	*JFOther // pointer embed: allocated when a key lands in it
	jfTagged // tagged E beats the untagged E at the same depth
	jfUntaggedE
	Named   jfDeep `json:"named"` // tagged embed-like field: an object, not promoted
	A       string `json:"a"`     // shallower: shadows jfInner.A
	Skip    string `json:"-"`
	private string
}

// assignMapToStruct must land each key where encoding/json does.
func TestAssignMapToStructMatchesEncodingJSON(t *testing.T) {
	m := map[string]any{
		"a": "outer-a", "B": "b", "c": "c", "d": "d", "e": "e",
		"named": map[string]any{"a": "deep-a"},
		"Skip":  "x", "private": "x", "unknown": "x",
	}
	var want jfOuter
	if err := json.Unmarshal(mustJSON(t, m), &want); err != nil {
		t.Fatal(err)
	}
	var got jfOuter
	if err := assignMapToStruct(reflect.ValueOf(&got).Elem(), m); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}

	var folded jfOuter
	if err := assignMapToStruct(reflect.ValueOf(&folded).Elem(), map[string]any{"NAMED": map[string]any{"A": "x"}, "b": "y"}); err != nil {
		t.Fatal(err)
	}
	if folded.Named.A != "x" || folded.B != "y" {
		t.Fatalf("case-insensitive keys must match: %+v", folded)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
