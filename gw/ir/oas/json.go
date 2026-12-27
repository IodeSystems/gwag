package oas

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
)

// Every object type keeps the members it does not model in Extensions
// (x- extensions and any other key), as kin-openapi does, so a
// document survives a parse and marshal with nothing dropped. Output
// keys are sorted.

var knownKeys sync.Map // reflect.Type -> map[string]bool

// jsonKeys is the set of JSON member names of struct type t.
func jsonKeys(t reflect.Type) map[string]bool {
	if v, ok := knownKeys.Load(t); ok {
		return v.(map[string]bool)
	}
	keys := map[string]bool{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" || !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		keys[name] = true
	}
	knownKeys.Store(t, keys)
	return keys
}

// decodeObject unmarshals data into v, a pointer to a struct without
// methods, and returns the members it has no field for.
func decodeObject(data []byte, v any) (map[string]any, error) {
	if err := json.Unmarshal(data, v); err != nil {
		return nil, err
	}
	var all map[string]any
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	for k := range jsonKeys(reflect.TypeOf(v).Elem()) {
		delete(all, k)
	}
	if len(all) == 0 {
		return nil, nil
	}
	return all, nil
}

// encodeObject marshals v, a struct without methods, with ext merged
// in; a modelled member wins over an extension of the same name.
func encodeObject(v any, ext map[string]any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	for k, x := range ext {
		if _, ok := m[k]; ok {
			continue
		}
		raw, err := json.Marshal(x)
		if err != nil {
			return nil, err
		}
		m[k] = raw
	}
	return json.Marshal(m)
}

// isRef reports whether data is an object with a "$ref" member, and
// returns it with the other members.
func isRef(data []byte) (ref string, rest map[string]any, ok bool) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return "", nil, false
	}
	var probe struct {
		Ref *string `json:"$ref"`
	}
	if json.Unmarshal(data, &probe) != nil || probe.Ref == nil {
		return "", nil, false
	}
	var all map[string]any
	if json.Unmarshal(data, &all) != nil {
		return "", nil, false
	}
	delete(all, "$ref")
	if len(all) == 0 {
		all = nil
	}
	return *probe.Ref, all, true
}

// encodeRef marshals a reference object: $ref and the members written
// next to it.
func encodeRef(ref string, ext map[string]any) ([]byte, error) {
	m := make(map[string]any, len(ext)+1)
	for k, v := range ext {
		m[k] = v
	}
	m["$ref"] = ref
	return json.Marshal(m)
}
