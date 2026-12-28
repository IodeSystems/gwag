package gat

import (
	"encoding"
	"encoding/json"
	"maps"
	"reflect"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/iodesystems/gwag/v2/gw/ir"
)

// The fast path: gat's own binding (bindInput, then huma's input checks)
// instead of huma's request pipeline, for an op whose input has none of
// the shapes where the two differ. Binding straight from the arguments
// skips building and parsing a request (a 25-row body: about 75 µs
// against 200-280 µs). The conformance suites (conformance_test.go)
// run with it on, so a shape it takes and binds differently fails them;
// fastBindable is what a shape must pass to be taken.
//
// Not fast: a `default` tag (gat applies none); a header or cookie
// parameter (read from the request); []byte and json.RawMessage
// (base64, raw JSON); a type with UnmarshalJSON or UnmarshalText, time
// included; an `any` (huma decodes numbers as float64); an integer
// narrower than 64 bits other than int32 (huma refuses an overflow);
// unsigned integers; a Resolver anywhere.

// fastBind turns the fast path on; tests turn it off to compare.
var fastBind = true

// fastBindable reports whether an op with input type t (the struct
// behind *I) binds the same by gat's rules as by huma's pipeline.
func fastBindable(t reflect.Type) bool {
	if t.Kind() != reflect.Struct || resolves(t) {
		return false
	}
	for _, f := range reflect.VisibleFields(t) {
		if !f.IsExported() {
			continue
		}
		if f.Anonymous {
			if f.Type.Kind() == reflect.Struct || f.Type.Kind() == reflect.Pointer {
				if resolves(f.Type) {
					return false
				}
				continue // its fields are visited as promoted fields
			}
			return false
		}
		if _, ok := f.Tag.Lookup("default"); ok {
			return false
		}
		if _, ok := f.Tag.Lookup("header"); ok {
			return false
		}
		if _, ok := f.Tag.Lookup("cookie"); ok {
			return false
		}
		_, inPath := f.Tag.Lookup("path")
		_, inQuery := f.Tag.Lookup("query")
		switch {
		case inPath || inQuery:
			if !fastParam(f.Type) {
				return false
			}
		case f.Name == "Body":
			if !fastValue(f.Type, map[reflect.Type]bool{}) {
				return false
			}
		case f.Tag.Get("json") == "-" || f.Tag == "":
			// Neither a parameter nor the body: huma leaves it alone too.
			if strings.HasPrefix(string(f.Tag), "form") {
				return false
			}
		default:
			return false
		}
	}
	return true
}

var (
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
	humaResolver    = reflect.TypeFor[huma.Resolver]()
	pathResolver    = reflect.TypeFor[huma.ResolverWithPath]()
)

func implementsAny(t reflect.Type, ifaces ...reflect.Type) bool {
	for _, i := range ifaces {
		if t.Implements(i) || reflect.PointerTo(t).Implements(i) {
			return true
		}
	}
	return false
}

func resolves(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return implementsAny(t, humaResolver, pathResolver)
}

// fastParam: a path or query parameter of a plain scalar or a list of
// them.
func fastParam(t reflect.Type) bool {
	if t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	if implementsAny(t, jsonUnmarshaler, textUnmarshaler) {
		return false
	}
	switch t.Kind() {
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int32, reflect.Int64, reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

// fastValue: a body type built only of the shapes gat binds as huma
// does.
func fastValue(t reflect.Type, seen map[reflect.Type]bool) bool {
	if implementsAny(t, jsonUnmarshaler, textUnmarshaler, humaResolver, pathResolver) {
		return false
	}
	switch t.Kind() {
	case reflect.Pointer:
		return fastValue(t.Elem(), seen)
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int32, reflect.Int64, reflect.Float32, reflect.Float64:
		return true
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return false
		}
		return fastValue(t.Elem(), seen)
	case reflect.Map:
		return t.Key().Kind() == reflect.String && fastValue(t.Elem(), seen)
	case reflect.Struct:
		if seen[t] {
			return true
		}
		seen[t] = true
		for _, f := range reflect.VisibleFields(t) {
			if !f.IsExported() || f.Anonymous {
				continue
			}
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "-" {
				continue
			}
			if _, ok := f.Tag.Lookup("default"); ok {
				return false
			}
			if !fastValue(f.Type, seen) {
				return false
			}
		}
		return true
	}
	return false
}

// fastOverGRPC reports whether a fast op takes the fast path over gRPC
// too. grpcgat's own decoders refuse no missing required field (proto3
// cannot tell one from a zero value) and do not shadow embedded field
// names as encoding/json does, so an op with either keeps huma's
// pipeline there.
func fastOverGRPC(t reflect.Type, op *huma.Operation, reg huma.Registry) bool {
	if op == nil || embeds(t, map[reflect.Type]bool{}) {
		return false
	}
	for _, p := range op.Parameters {
		if p != nil && p.Required {
			return false
		}
	}
	if rb := op.RequestBody; rb != nil {
		if rb.Required {
			return false
		}
		for _, mt := range rb.Content {
			if mt != nil && requiresAny(mt.Schema, reg, map[*huma.Schema]bool{}) {
				return false
			}
		}
	}
	return true
}

func embeds(t reflect.Type, seen map[reflect.Type]bool) bool {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return false
	}
	seen[t] = true
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous || embeds(f.Type, seen) {
			return true
		}
	}
	return false
}

func requiresAny(s *huma.Schema, reg huma.Registry, seen map[*huma.Schema]bool) bool {
	if s != nil && s.Ref != "" && reg != nil {
		s = reg.SchemaFromRef(s.Ref)
	}
	if s == nil || seen[s] {
		return false
	}
	seen[s] = true
	if len(s.Required) > 0 {
		return true
	}
	for _, p := range s.Properties {
		if requiresAny(p, reg, seen) {
			return true
		}
	}
	if ap, ok := s.AdditionalProperties.(*huma.Schema); ok && requiresAny(ap, reg, seen) {
		return true
	}
	return requiresAny(s.Items, reg, seen)
}

// dropEmptyParams returns args without the empty query arguments: huma reads an empty parameter value as not sent, so a
// required one is refused as missing and the others are not validated.
// The fast path binds from args, so it drops them first. args is copied
// only when there is one to drop.
func dropEmptyParams(op *ir.Operation, args map[string]any) map[string]any {
	out, cloned := args, false
	for _, a := range op.Args {
		if !strings.EqualFold(a.OpenAPILocation, "query") {
			continue
		}
		if v, ok := args[a.Name]; !ok || v != "" {
			continue
		}
		if !cloned {
			out, cloned = maps.Clone(args), true
		}
		delete(out, a.Name)
	}
	return out
}
