package gat

import (
	"math"
	"math/bits"
	"reflect"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

// huma documents a uint32 (and a 32-bit uint) as `format: int32` with
// `minimum: 0` and accepts values up to 4294967295; a uint64 as `format:
// int64`, `minimum: 0`, up to 18446744073709551615. From the document
// alone that is a non-negative int32, so the GraphQL schema typed it Int
// and refused every value above 2^31-1. gat has the Go types: before it
// ingests, it adds each such field's true maximum, and gw/ir types an
// integer whose bounds pass int32 as Long. The document gains a fact; no
// value huma accepted is refused.

const schemaRefPrefix = "#/components/schemas/"

func boundUnsigned(doc *huma.OpenAPI, captured []*capturedOp) {
	if doc != nil && doc.Components != nil && doc.Components.Schemas != nil {
		reg := doc.Components.Schemas
		for name, s := range reg.Map() {
			t := reg.TypeFromRef(schemaRefPrefix + name)
			for t != nil && t.Kind() == reflect.Pointer {
				t = t.Elem()
			}
			if t == nil || t.Kind() != reflect.Struct {
				continue
			}
			for _, f := range reflect.VisibleFields(t) {
				if !f.IsExported() || f.Anonymous {
					continue
				}
				name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
				if name == "-" {
					continue
				}
				if name == "" {
					name = f.Name
				}
				if p := s.Properties[name]; p != nil {
					boundSchema(p, f.Type, reg)
				}
			}
		}
	}
	for _, c := range captured {
		if c.pipelineOp == nil {
			continue
		}
		for _, f := range reflect.VisibleFields(c.inputType) {
			loc, name := paramTag(f)
			if loc == "" {
				continue
			}
			for _, p := range c.pipelineOp.Parameters {
				if p != nil && p.In == loc && p.Name == name && p.Schema != nil {
					boundSchema(p.Schema, f.Type, nil)
				}
			}
		}
	}
}

func paramTag(f reflect.StructField) (loc, name string) {
	for _, l := range []string{"path", "query", "header", "cookie"} {
		if v, ok := f.Tag.Lookup(l); ok {
			name, _, _ = strings.Cut(v, ",")
			return l, name
		}
	}
	return "", ""
}

// boundSchema sets s's maximum when t is an unsigned integer wider than
// int32 documented without one, through pointers and list items.
func boundSchema(s *huma.Schema, t reflect.Type, reg huma.Registry) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if s.Ref != "" {
		return // a named type: bounded where it is defined
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() != reflect.Uint8 && s.Items != nil {
			boundSchema(s.Items, t.Elem(), reg)
		}
	case reflect.Uint32:
		setMax(s, math.MaxUint32)
	case reflect.Uint64:
		setMax(s, math.MaxUint64)
	case reflect.Uint:
		if bits.UintSize == 32 {
			setMax(s, math.MaxUint32)
		} else {
			setMax(s, math.MaxUint64)
		}
	}
}

// setMax sets an integer schema's maximum when it has none. A uint64's
// maximum, as a float64, is 2^64: one past the type's, and only read as
// "past int64" (gw/ir's unsignedBeyondInt64); huma's decode refuses the overflow.
func setMax(s *huma.Schema, max float64) {
	if s.Type == huma.TypeInteger && s.Maximum == nil {
		s.Maximum = &max
	}
}
