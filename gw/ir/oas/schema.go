package oas

import (
	"bytes"
	"encoding/json"
	"slices"
)

// JSON Schema type names.
const (
	TypeArray   = "array"
	TypeBoolean = "boolean"
	TypeInteger = "integer"
	TypeNumber  = "number"
	TypeObject  = "object"
	TypeString  = "string"
	TypeNull    = "null"
)

// Schemas maps a name to a schema.
type Schemas map[string]*SchemaRef

// SchemaRefs is a list of schemas.
type SchemaRefs []*SchemaRef

// SchemaRef is a Schema Object or a reference to one. Once the
// document is resolved, Value is the schema either way: the referenced
// one, shared by every reference to it, or in OpenAPI 3.1 a copy of it
// with the keywords written next to $ref applied.
type SchemaRef struct {
	Ref   string
	Value *Schema
	// Extensions holds the members written next to $ref.
	Extensions map[string]any
}

func (x *SchemaRef) UnmarshalJSON(data []byte) error {
	if ref, rest, ok := isRef(data); ok {
		*x = SchemaRef{Ref: ref, Extensions: rest}
		return nil
	}
	x.Value = &Schema{}
	return json.Unmarshal(data, x.Value)
}

func (x SchemaRef) MarshalJSON() ([]byte, error) {
	if x.Ref != "" {
		return encodeRef(x.Ref, x.Extensions)
	}
	return json.Marshal(x.Value)
}

// Types is a schema's type: one name, or in OpenAPI 3.1 several.
type Types []string

// Is reports a single type equal to typ.
func (t *Types) Is(typ string) bool { return t != nil && len(*t) == 1 && (*t)[0] == typ }

// Slice returns the type names.
func (t *Types) Slice() []string {
	if t == nil {
		return nil
	}
	return *t
}

// Includes reports typ among the types.
func (t *Types) Includes(typ string) bool { return t != nil && slices.Contains(*t, typ) }

// Permits reports typ allowed: no type allows any.
func (t *Types) Permits(typ string) bool { return t == nil || t.Includes(typ) }

// IncludesNull reports "null" among the types.
func (t *Types) IncludesNull() bool { return t.Includes(TypeNull) }

// IsMultiple reports more than one type.
func (t *Types) IsMultiple() bool { return t != nil && len(*t) > 1 }

// IsSingle reports exactly one type.
func (t *Types) IsSingle() bool { return t != nil && len(*t) == 1 }

func (t *Types) UnmarshalJSON(data []byte) error {
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*t = Types{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return err
	}
	*t = many
	return nil
}

func (t Types) MarshalJSON() ([]byte, error) {
	if len(t) == 1 {
		return json.Marshal(t[0])
	}
	return json.Marshal([]string(t))
}

// BoolSchema is a keyword that holds a boolean or a schema
// (additionalProperties, unevaluatedProperties, unevaluatedItems).
type BoolSchema struct {
	Has    *bool
	Schema *SchemaRef
}

// AdditionalProperties is the additionalProperties keyword.
type AdditionalProperties = BoolSchema

func (b BoolSchema) MarshalJSON() ([]byte, error) {
	if b.Has != nil {
		return json.Marshal(*b.Has)
	}
	if b.Schema != nil {
		return json.Marshal(b.Schema)
	}
	return []byte("null"), nil
}

func (b *BoolSchema) UnmarshalJSON(data []byte) error {
	var has bool
	if err := json.Unmarshal(data, &has); err == nil {
		*b = BoolSchema{Has: &has}
		return nil
	}
	b.Schema = &SchemaRef{}
	return json.Unmarshal(data, b.Schema)
}

func (b BoolSchema) isZero() bool { return b.Has == nil && b.Schema == nil }

// ExclusiveBound is exclusiveMinimum / exclusiveMaximum: a boolean
// modifier of minimum / maximum in OpenAPI 3.0, the bound itself in
// 3.1.
type ExclusiveBound struct {
	Bool  *bool
	Value *float64
}

// IsSet reports either form set.
func (e ExclusiveBound) IsSet() bool { return e.Bool != nil || e.Value != nil }

// IsTrue reports the 3.0 form set to true.
func (e ExclusiveBound) IsTrue() bool { return e.Bool != nil && *e.Bool }

func (e ExclusiveBound) MarshalJSON() ([]byte, error) {
	switch {
	case e.Value != nil:
		return json.Marshal(*e.Value)
	case e.Bool != nil:
		return json.Marshal(*e.Bool)
	}
	return []byte("null"), nil
}

func (e *ExclusiveBound) UnmarshalJSON(data []byte) error {
	var b bool
	if err := json.Unmarshal(data, &b); err == nil {
		*e = ExclusiveBound{Bool: &b}
		return nil
	}
	var f float64
	if err := json.Unmarshal(data, &f); err != nil {
		return err
	}
	*e = ExclusiveBound{Value: &f}
	return nil
}

// Discriminator is the Discriminator Object.
type Discriminator struct {
	PropertyName string                `json:"propertyName"`
	Mapping      map[string]MappingRef `json:"mapping,omitempty"`
	Extensions   map[string]any        `json:"-"`
}

type discriminatorAlias Discriminator

func (x *Discriminator) UnmarshalJSON(data []byte) error {
	var a discriminatorAlias
	ext, err := decodeObject(data, &a)
	if err != nil {
		return err
	}
	a.Extensions = ext
	*x = Discriminator(a)
	return nil
}

func (x Discriminator) MarshalJSON() ([]byte, error) {
	return encodeObject(discriminatorAlias(x), x.Extensions)
}

// MappingRef is a discriminator mapping value: a $ref string or a
// schema name.
type MappingRef struct {
	Ref string
}

func (m MappingRef) MarshalJSON() ([]byte, error) { return json.Marshal(m.Ref) }

func (m *MappingRef) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &m.Ref) }

// Schema is the Schema Object (OpenAPI 3.0 schemas and JSON Schema
// 2020-12 for 3.1). Always is set for a boolean schema (true / false).
type Schema struct {
	OneOf        SchemaRefs `json:"oneOf,omitempty"`
	AnyOf        SchemaRefs `json:"anyOf,omitempty"`
	AllOf        SchemaRefs `json:"allOf,omitempty"`
	Not          *SchemaRef `json:"not,omitempty"`
	Type         *Types     `json:"type,omitempty"`
	Title        string     `json:"title,omitempty"`
	Format       string     `json:"format,omitempty"`
	Description  string     `json:"description,omitempty"`
	Enum         []any      `json:"enum,omitempty"`
	Default      any        `json:"default,omitempty"`
	Example      any        `json:"example,omitempty"`
	ExternalDocs any        `json:"externalDocs,omitempty"`

	UniqueItems          bool                 `json:"uniqueItems,omitempty"`
	ExclusiveMin         ExclusiveBound       `json:"exclusiveMinimum,omitzero"`
	ExclusiveMax         ExclusiveBound       `json:"exclusiveMaximum,omitzero"`
	Nullable             bool                 `json:"nullable,omitempty"`
	ReadOnly             bool                 `json:"readOnly,omitempty"`
	WriteOnly            bool                 `json:"writeOnly,omitempty"`
	AllowEmpty           bool                 `json:"allowEmptyValue,omitempty"`
	Deprecated           bool                 `json:"deprecated,omitempty"`
	XML                  any                  `json:"xml,omitempty"`
	Min                  *float64             `json:"minimum,omitempty"`
	Max                  *float64             `json:"maximum,omitempty"`
	MultipleOf           *float64             `json:"multipleOf,omitempty"`
	MinLength            uint64               `json:"minLength,omitempty"`
	MaxLength            *uint64              `json:"maxLength,omitempty"`
	Pattern              string               `json:"pattern,omitempty"`
	MinItems             uint64               `json:"minItems,omitempty"`
	MaxItems             *uint64              `json:"maxItems,omitempty"`
	Items                *SchemaRef           `json:"items,omitempty"`
	Required             []string             `json:"required,omitempty"`
	Properties           Schemas              `json:"properties,omitempty"`
	MinProps             uint64               `json:"minProperties,omitempty"`
	MaxProps             *uint64              `json:"maxProperties,omitempty"`
	AdditionalProperties AdditionalProperties `json:"additionalProperties,omitzero"`
	Discriminator        *Discriminator       `json:"discriminator,omitempty"`

	// OpenAPI 3.1 / JSON Schema 2020-12.
	Const                 any                 `json:"const,omitempty"`
	Examples              []any               `json:"examples,omitempty"`
	PrefixItems           SchemaRefs          `json:"prefixItems,omitempty"`
	Contains              *SchemaRef          `json:"contains,omitempty"`
	MinContains           *uint64             `json:"minContains,omitempty"`
	MaxContains           *uint64             `json:"maxContains,omitempty"`
	PatternProperties     Schemas             `json:"patternProperties,omitempty"`
	DependentSchemas      Schemas             `json:"dependentSchemas,omitempty"`
	PropertyNames         *SchemaRef          `json:"propertyNames,omitempty"`
	UnevaluatedItems      BoolSchema          `json:"unevaluatedItems,omitzero"`
	UnevaluatedProperties BoolSchema          `json:"unevaluatedProperties,omitzero"`
	If                    *SchemaRef          `json:"if,omitempty"`
	Then                  *SchemaRef          `json:"then,omitempty"`
	Else                  *SchemaRef          `json:"else,omitempty"`
	DependentRequired     map[string][]string `json:"dependentRequired,omitempty"`
	Defs                  Schemas             `json:"$defs,omitempty"`
	SchemaDialect         string              `json:"$schema,omitempty"`
	Comment               string              `json:"$comment,omitempty"`
	SchemaID              string              `json:"$id,omitempty"`
	Anchor                string              `json:"$anchor,omitempty"`
	DynamicRef            string              `json:"$dynamicRef,omitempty"`
	DynamicAnchor         string              `json:"$dynamicAnchor,omitempty"`
	ContentMediaType      string              `json:"contentMediaType,omitempty"`
	ContentEncoding       string              `json:"contentEncoding,omitempty"`
	ContentSchema         *SchemaRef          `json:"contentSchema,omitempty"`

	Always     *bool          `json:"-"`
	Extensions map[string]any `json:"-"`
}

type schemaAlias Schema

func (s *Schema) UnmarshalJSON(data []byte) error {
	switch string(bytes.TrimSpace(data)) {
	case "true", "false":
		b := string(bytes.TrimSpace(data)) == "true"
		*s = Schema{Always: &b}
		return nil
	}
	var a schemaAlias
	ext, err := decodeObject(data, &a)
	if err != nil {
		return err
	}
	a.Extensions = ext
	*s = Schema(a)
	return nil
}

func (s Schema) MarshalJSON() ([]byte, error) {
	if s.Always != nil {
		return json.Marshal(*s.Always)
	}
	return encodeObject(schemaAlias(s), s.Extensions)
}

// NewSchema returns an empty schema.
func NewSchema() *Schema { return &Schema{} }

// NewSchemaRef returns a reference to value under ref ("" for inline).
func NewSchemaRef(ref string, value *Schema) *SchemaRef { return &SchemaRef{Ref: ref, Value: value} }

// IsEmpty reports a schema that constrains nothing.
func (s *Schema) IsEmpty() bool {
	b, _ := json.Marshal(s)
	return string(b) == "{}"
}
