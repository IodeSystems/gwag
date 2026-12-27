package oas

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// Parse reads an OpenAPI 3.x JSON document and resolves its $refs.
// Only local references ("#/...") resolve; a reference to another
// document is an error. Load such a document with a loader that
// resolves and internalizes references first (gwag uses kin-openapi).
func Parse(data []byte) (*T, error) {
	doc := &T{}
	if err := json.Unmarshal(data, doc); err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	if err := Resolve(doc, data); err != nil {
		return nil, err
	}
	return doc, nil
}

// Resolve sets the Value of every reference in doc. raw is the
// document's JSON, for references that point anywhere but a component;
// nil marshals doc.
func Resolve(doc *T, raw []byte) error {
	r := &resolver{doc: doc, raw: raw, is31: doc.IsOpenAPI31OrLater(),
		seen: map[*Schema]bool{}, byPointer: map[string]any{}, resolving: map[string]bool{}}
	return r.run()
}

type resolver struct {
	doc       *T
	raw       []byte
	rawDoc    any
	is31      bool
	seen      map[*Schema]bool
	byPointer map[string]any // pointer → decoded target outside components
	resolving map[string]bool
}

func (r *resolver) run() error {
	if c := r.doc.Components; c != nil {
		for _, name := range sortedKeys(c.Schemas) {
			if err := r.schemaRef(c.Schemas[name]); err != nil {
				return err
			}
		}
		for _, name := range sortedKeys(c.Parameters) {
			if err := r.parameterRef(c.Parameters[name]); err != nil {
				return err
			}
		}
		for _, name := range sortedKeys(c.Headers) {
			if err := r.headerRef(c.Headers[name]); err != nil {
				return err
			}
		}
		for _, name := range sortedKeys(c.RequestBodies) {
			if err := r.requestBodyRef(c.RequestBodies[name]); err != nil {
				return err
			}
		}
		for _, name := range sortedKeys(c.Responses) {
			if err := r.responseRef(c.Responses[name]); err != nil {
				return err
			}
		}
		for _, name := range sortedKeys(c.Callbacks) {
			if err := r.callbackRef(c.Callbacks[name]); err != nil {
				return err
			}
		}
		for _, name := range sortedKeys(c.PathItems) {
			if err := r.pathItem(c.PathItems[name]); err != nil {
				return err
			}
		}
	}
	for _, path := range sortedKeys(r.doc.Paths.Map()) {
		if err := r.pathItem(r.doc.Paths.Value(path)); err != nil {
			return err
		}
	}
	for _, name := range sortedKeys(r.doc.Webhooks) {
		if err := r.pathItem(r.doc.Webhooks[name]); err != nil {
			return err
		}
	}
	return nil
}

func (r *resolver) pathItem(p *PathItem) error {
	if p == nil {
		return nil
	}
	if p.Ref != "" && !p.refResolved {
		name, ok := componentName(p.Ref, "pathItems")
		var target *PathItem
		if ok && r.doc.Components != nil {
			target = r.doc.Components.PathItems[name]
		}
		if target == nil {
			return fmt.Errorf("openapi: unresolved $ref %q", p.Ref)
		}
		if target == p || r.resolving[p.Ref] {
			return fmt.Errorf("openapi: $ref cycle at %q", p.Ref)
		}
		r.resolving[p.Ref] = true
		err := r.pathItem(target)
		delete(r.resolving, p.Ref)
		if err != nil {
			return err
		}
		// The members next to $ref override the item's own, as
		// kin-openapi merges them; marshalling writes back only $ref
		// and those members.
		ref := p.Ref
		siblings := *p
		siblings.Ref = ""
		*p = *target
		p.Ref = ref
		p.refResolved = true
		if !siblings.isEmpty() {
			p.mergeSiblings(&siblings)
			p.refSiblings = &siblings
		}
		return nil
	}
	for _, pr := range p.Parameters {
		if err := r.parameterRef(pr); err != nil {
			return err
		}
	}
	methods := make([]string, 0)
	ops := p.Operations()
	for m := range ops {
		methods = append(methods, m)
	}
	sort.Strings(methods)
	for _, m := range methods {
		if err := r.operation(ops[m]); err != nil {
			return err
		}
	}
	return nil
}

func (r *resolver) operation(op *Operation) error {
	for _, pr := range op.Parameters {
		if err := r.parameterRef(pr); err != nil {
			return err
		}
	}
	if err := r.requestBodyRef(op.RequestBody); err != nil {
		return err
	}
	if op.Responses != nil {
		for _, code := range sortedKeys(op.Responses.Map()) {
			if err := r.responseRef(op.Responses.Value(code)); err != nil {
				return err
			}
		}
	}
	for _, name := range sortedKeys(op.Callbacks) {
		if err := r.callbackRef(op.Callbacks[name]); err != nil {
			return err
		}
	}
	return nil
}

func (r *resolver) parameterRef(x *ParameterRef) error {
	if x == nil {
		return nil
	}
	if x.Ref != "" && x.Value == nil {
		v, err := lookup(r, x.Ref, "parameters", func(c *Components, n string) *ParameterRef { return c.Parameters[n] },
			func(t *ParameterRef) *Parameter { return t.Value }, r.parameterRef)
		if err != nil {
			return err
		}
		x.Value = r.parameterDescription(v, x.Extensions)
	}
	if x.Value == nil {
		return nil
	}
	if err := r.schemaRef(x.Value.Schema); err != nil {
		return err
	}
	return r.content(x.Value.Content)
}

func (r *resolver) requestBodyRef(x *RequestBodyRef) error {
	if x == nil {
		return nil
	}
	if x.Ref != "" && x.Value == nil {
		v, err := lookup(r, x.Ref, "requestBodies", func(c *Components, n string) *RequestBodyRef { return c.RequestBodies[n] },
			func(t *RequestBodyRef) *RequestBody { return t.Value }, r.requestBodyRef)
		if err != nil {
			return err
		}
		x.Value = r.requestBodyDescription(v, x.Extensions)
	}
	if x.Value == nil {
		return nil
	}
	return r.content(x.Value.Content)
}

func (r *resolver) responseRef(x *ResponseRef) error {
	if x == nil {
		return nil
	}
	if x.Ref != "" && x.Value == nil {
		v, err := lookup(r, x.Ref, "responses", func(c *Components, n string) *ResponseRef { return c.Responses[n] },
			func(t *ResponseRef) *Response { return t.Value }, r.responseRef)
		if err != nil {
			return err
		}
		x.Value = r.responseDescription(v, x.Extensions)
	}
	if x.Value == nil {
		return nil
	}
	for _, name := range sortedKeys(x.Value.Headers) {
		if err := r.headerRef(x.Value.Headers[name]); err != nil {
			return err
		}
	}
	return r.content(x.Value.Content)
}

func (r *resolver) headerRef(x *HeaderRef) error {
	if x == nil {
		return nil
	}
	if x.Ref != "" && x.Value == nil {
		v, err := lookup(r, x.Ref, "headers", func(c *Components, n string) *HeaderRef { return c.Headers[n] },
			func(t *HeaderRef) *Header { return t.Value }, r.headerRef)
		if err != nil {
			return err
		}
		x.Value = r.headerDescription(v, x.Extensions)
	}
	if x.Value == nil {
		return nil
	}
	if err := r.schemaRef(x.Value.Schema); err != nil {
		return err
	}
	return r.content(x.Value.Content)
}

func (r *resolver) callbackRef(x *CallbackRef) error {
	if x == nil {
		return nil
	}
	if x.Ref != "" && x.Value == nil {
		v, err := lookup(r, x.Ref, "callbacks", func(c *Components, n string) *CallbackRef { return c.Callbacks[n] },
			func(t *CallbackRef) *Callback { return t.Value }, r.callbackRef)
		if err != nil {
			return err
		}
		x.Value = v
	}
	if x.Value == nil {
		return nil
	}
	for _, expr := range sortedKeys(x.Value.m) {
		if err := r.pathItem(x.Value.m[expr]); err != nil {
			return err
		}
	}
	return nil
}

func (r *resolver) content(c Content) error {
	for _, mt := range sortedKeys(c) {
		m := c[mt]
		if m == nil {
			continue
		}
		if err := r.schemaRef(m.Schema); err != nil {
			return err
		}
		if err := r.schemaRef(m.ItemSchema); err != nil {
			return err
		}
	}
	return nil
}

// lookup resolves ref to the value of a component of kind, or of
// anything else the pointer names (decoded from the raw document).
func lookup[R any, V any](r *resolver, ref, kind string, get func(*Components, string) *R, value func(*R) *V, resolve func(*R) error) (*V, error) {
	if name, ok := componentName(ref, kind); ok {
		var target *R
		if r.doc.Components != nil {
			target = get(r.doc.Components, name)
		}
		if target == nil {
			return nil, fmt.Errorf("openapi: unresolved $ref %q", ref)
		}
		if r.resolving[ref] {
			return nil, fmt.Errorf("openapi: $ref cycle at %q", ref)
		}
		r.resolving[ref] = true
		err := resolve(target)
		delete(r.resolving, ref)
		if err != nil {
			return nil, err
		}
		return value(target), nil
	}
	if cached, ok := r.byPointer[ref]; ok {
		return value(cached.(*R)), nil
	}
	target := new(R)
	if err := r.decodePointer(ref, target); err != nil {
		return nil, err
	}
	r.byPointer[ref] = target
	if err := resolve(target); err != nil {
		return nil, err
	}
	return value(target), nil
}

// schemaRef resolves x and every schema below it.
func (r *resolver) schemaRef(x *SchemaRef) error {
	if x == nil {
		return nil
	}
	if x.Ref != "" && x.Value == nil {
		v, err := r.schemaTarget(x.Ref)
		if err != nil {
			return err
		}
		x.Value = v
		if r.is31 && len(x.Extensions) > 0 {
			if x.Value, err = r.applySiblings(v, x.Extensions); err != nil {
				return fmt.Errorf("openapi: the fields next to $ref %q: %w", x.Ref, err)
			}
		}
	}
	return r.schema(x.Value)
}

func (r *resolver) schemaTarget(ref string) (*Schema, error) {
	if name, ok := componentName(ref, "schemas"); ok {
		var target *SchemaRef
		if r.doc.Components != nil {
			target = r.doc.Components.Schemas[name]
		}
		if target == nil {
			return nil, fmt.Errorf("openapi: unresolved $ref %q", ref)
		}
		if target.Value == nil {
			if r.resolving[ref] {
				return nil, fmt.Errorf("openapi: $ref cycle at %q", ref)
			}
			r.resolving[ref] = true
			err := r.schemaRef(target)
			delete(r.resolving, ref)
			if err != nil {
				return nil, err
			}
		}
		return target.Value, nil
	}
	if cached, ok := r.byPointer[ref]; ok {
		return cached.(*SchemaRef).Value, nil
	}
	if s := r.schemaAtPointer(ref); s != nil {
		return s, nil
	}
	target := &SchemaRef{}
	if err := r.decodePointer(ref, target); err != nil {
		return nil, err
	}
	r.byPointer[ref] = target
	if err := r.schemaRef(target); err != nil {
		return nil, err
	}
	return target.Value, nil
}

// schemaAtPointer finds a schema below a component schema
// ("#/components/schemas/A/properties/b/items"), sharing the decoded
// schema. nil when the pointer leaves the schema tree.
func (r *resolver) schemaAtPointer(ref string) *Schema {
	segs, ok := pointerSegments(ref)
	if !ok || len(segs) < 4 || segs[0] != "components" || segs[1] != "schemas" || r.doc.Components == nil {
		return nil
	}
	cur := r.doc.Components.Schemas[segs[2]]
	for i := 3; cur != nil && i < len(segs); i++ {
		if cur.Value == nil {
			if err := r.schemaRef(cur); err != nil {
				return nil
			}
		}
		s := cur.Value
		if s == nil {
			return nil
		}
		seg := segs[i]
		next := func() string {
			if i+1 < len(segs) {
				i++
				return segs[i]
			}
			return ""
		}
		switch seg {
		case "properties":
			cur = s.Properties[next()]
		case "patternProperties":
			cur = s.PatternProperties[next()]
		case "dependentSchemas":
			cur = s.DependentSchemas[next()]
		case "$defs":
			cur = s.Defs[next()]
		case "items":
			cur = s.Items
		case "not":
			cur = s.Not
		case "contains":
			cur = s.Contains
		case "propertyNames":
			cur = s.PropertyNames
		case "if":
			cur = s.If
		case "then":
			cur = s.Then
		case "else":
			cur = s.Else
		case "contentSchema":
			cur = s.ContentSchema
		case "additionalProperties":
			cur = s.AdditionalProperties.Schema
		case "allOf", "oneOf", "anyOf", "prefixItems":
			list := map[string]SchemaRefs{"allOf": s.AllOf, "oneOf": s.OneOf, "anyOf": s.AnyOf, "prefixItems": s.PrefixItems}[seg]
			n, err := strconv.Atoi(next())
			if err != nil || n < 0 || n >= len(list) {
				return nil
			}
			cur = list[n]
		default:
			return nil
		}
	}
	if cur == nil {
		return nil
	}
	if cur.Value == nil {
		if err := r.schemaRef(cur); err != nil {
			return nil
		}
	}
	return cur.Value
}

// schema resolves every reference below s, once per schema.
func (r *resolver) schema(s *Schema) error {
	if s == nil || r.seen[s] {
		return nil
	}
	r.seen[s] = true
	for _, list := range []SchemaRefs{s.OneOf, s.AnyOf, s.AllOf, s.PrefixItems} {
		for _, x := range list {
			if err := r.schemaRef(x); err != nil {
				return err
			}
		}
	}
	for _, x := range []*SchemaRef{s.Not, s.Items, s.Contains, s.PropertyNames, s.If, s.Then, s.Else,
		s.ContentSchema, s.AdditionalProperties.Schema, s.UnevaluatedItems.Schema, s.UnevaluatedProperties.Schema} {
		if err := r.schemaRef(x); err != nil {
			return err
		}
	}
	for _, m := range []Schemas{s.Properties, s.PatternProperties, s.DependentSchemas, s.Defs} {
		for _, name := range sortedKeys(m) {
			if err := r.schemaRef(m[name]); err != nil {
				return err
			}
		}
	}
	return nil
}

// refSiblingAnnotations are the keywords next to an OpenAPI 3.1 $ref
// that replace the referenced schema's own (kin-openapi's list); any
// other keyword is one more allOf conjunct.
var refSiblingAnnotations = map[string]bool{
	"$comment": true, "allowEmptyValue": true, "default": true, "deprecated": true, "description": true,
	"discriminator": true, "example": true, "examples": true, "externalDocs": true, "nullable": true,
	"readOnly": true, "title": true, "writeOnly": true, "xml": true,
}

// applySiblings returns a copy of target with the keywords written
// next to its $ref applied, as JSON Schema 2020-12 reads them.
func (r *resolver) applySiblings(target *Schema, siblings map[string]any) (*Schema, error) {
	raw, err := json.Marshal(siblings)
	if err != nil {
		return nil, err
	}
	var sib Schema
	if err := json.Unmarshal(raw, &sib); err != nil {
		return nil, err
	}
	cp := *target
	var assertions []string
	xs := map[string]any{}
	for k, v := range siblings {
		switch {
		case strings.HasPrefix(k, "x-"):
			xs[k] = v
		case refSiblingAnnotations[k]:
			copyField(&cp, &sib, k)
		default:
			assertions = append(assertions, k)
		}
	}
	if len(xs) > 0 {
		// The nearer extension wins, as the annotations do.
		cp.Extensions = mergeMaps(target.Extensions, xs)
	}
	sort.Strings(assertions)
	if len(assertions) > 0 {
		var conj Schema
		for _, k := range assertions {
			copyField(&conj, &sib, k)
		}
		if !conj.IsEmpty() {
			if err := r.schema(&conj); err != nil {
				return nil, err
			}
			all := make(SchemaRefs, 0, len(cp.AllOf)+1)
			cp.AllOf = append(append(all, cp.AllOf...), &SchemaRef{Value: &conj})
		}
	}
	return &cp, nil
}

var schemaFieldByKey = func() map[string]int {
	m := map[string]int{}
	t := reflect.TypeOf(Schema{})
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			m[name] = i
		}
	}
	return m
}()

// copyField sets dst's field for JSON member key from src; an unknown
// key goes to Extensions.
func copyField(dst, src *Schema, key string) {
	i, ok := schemaFieldByKey[key]
	if !ok {
		if v, ok := src.Extensions[key]; ok {
			if dst.Extensions == nil {
				dst.Extensions = map[string]any{}
			}
			dst.Extensions[key] = v
		}
		return
	}
	reflect.ValueOf(dst).Elem().Field(i).Set(reflect.ValueOf(src).Elem().Field(i))
}

// decodePointer decodes the value a local JSON pointer names.
func (r *resolver) decodePointer(ref string, into any) error {
	segs, ok := pointerSegments(ref)
	if !ok {
		return fmt.Errorf("openapi: $ref %q: only local references (#/...) resolve", ref)
	}
	if r.rawDoc == nil {
		raw := r.raw
		if raw == nil {
			var err error
			if raw, err = json.Marshal(r.doc); err != nil {
				return err
			}
		}
		if err := json.Unmarshal(raw, &r.rawDoc); err != nil {
			return err
		}
	}
	cur := r.rawDoc
	for _, seg := range segs {
		switch v := cur.(type) {
		case map[string]any:
			next, ok := v[seg]
			if !ok {
				return fmt.Errorf("openapi: unresolved $ref %q", ref)
			}
			cur = next
		case []any:
			n, err := strconv.Atoi(seg)
			if err != nil || n < 0 || n >= len(v) {
				return fmt.Errorf("openapi: unresolved $ref %q", ref)
			}
			cur = v[n]
		default:
			return fmt.Errorf("openapi: unresolved $ref %q", ref)
		}
	}
	b, err := json.Marshal(cur)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, into)
}

// pointerSegments splits a local reference "#/a/b~1c" into its
// unescaped segments.
func pointerSegments(ref string) ([]string, bool) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, false
	}
	segs := strings.Split(ref[2:], "/")
	for i, s := range segs {
		segs[i] = strings.ReplaceAll(strings.ReplaceAll(s, "~1", "/"), "~0", "~")
	}
	return segs, true
}

// componentName is the name in "#/components/<kind>/<name>".
func componentName(ref, kind string) (string, bool) {
	segs, ok := pointerSegments(ref)
	if !ok || len(segs) != 3 || segs[0] != "components" || segs[1] != kind {
		return "", false
	}
	return segs[2], true
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func mergeMaps(a, b map[string]any) map[string]any {
	m := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		m[k] = v
	}
	for k, v := range b {
		m[k] = v
	}
	return m
}

// refDescription is the description written next to a 3.1 Reference
// Object, which replaces the target's own (kin-openapi applies it too).
func (r *resolver) refDescription(ext map[string]any) (string, bool) {
	if !r.is31 {
		return "", false
	}
	d, ok := ext["description"].(string)
	return d, ok
}

// The 3.1 description next to a $ref applies to a copy: the target is
// shared by every reference to it.

func (r *resolver) parameterDescription(v *Parameter, ext map[string]any) *Parameter {
	if d, ok := r.refDescription(ext); ok && v != nil {
		cp := *v
		cp.Description = d
		return &cp
	}
	return v
}

func (r *resolver) requestBodyDescription(v *RequestBody, ext map[string]any) *RequestBody {
	if d, ok := r.refDescription(ext); ok && v != nil {
		cp := *v
		cp.Description = d
		return &cp
	}
	return v
}

func (r *resolver) responseDescription(v *Response, ext map[string]any) *Response {
	if d, ok := r.refDescription(ext); ok && v != nil {
		cp := *v
		cp.Description = &d
		return &cp
	}
	return v
}

func (r *resolver) headerDescription(v *Header, ext map[string]any) *Header {
	if d, ok := r.refDescription(ext); ok && v != nil {
		cp := *v
		cp.Description = d
		return &cp
	}
	return v
}
