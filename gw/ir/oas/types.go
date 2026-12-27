package oas

import (
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// T is an OpenAPI 3.x document.
type T struct {
	OpenAPI    string               `json:"openapi"`
	Info       *Info                `json:"info,omitempty"`
	Paths      *Paths               `json:"paths,omitempty"`
	Components *Components          `json:"components,omitempty"`
	Webhooks   map[string]*PathItem `json:"webhooks,omitempty"`
	Extensions map[string]any       `json:"-"`
}

type tAlias T

func (doc *T) UnmarshalJSON(data []byte) error {
	var a tAlias
	ext, err := decodeObject(data, &a)
	if err != nil {
		return err
	}
	a.Extensions = ext
	*doc = T(a)
	return nil
}

func (doc T) MarshalJSON() ([]byte, error) { return encodeObject(tAlias(doc), doc.Extensions) }

// OpenAPIMajorMinor is the "3.y" of the document's "3.y" or "3.y.z"
// version.
func (doc *T) OpenAPIMajorMinor() string {
	parts := strings.SplitN(doc.OpenAPI, ".", 3)
	if len(parts) < 2 {
		return doc.OpenAPI
	}
	return parts[0] + "." + parts[1]
}

// IsOpenAPI30 reports a 3.0 document.
func (doc *T) IsOpenAPI30() bool { return doc.OpenAPIMajorMinor() == "3.0" }

// IsOpenAPI31OrLater reports a 3.1 or 3.2 document.
func (doc *T) IsOpenAPI31OrLater() bool {
	return slices.Contains([]string{"3.1", "3.2"}, doc.OpenAPIMajorMinor())
}

// IsOpenAPI32OrLater reports a 3.2 document.
func (doc *T) IsOpenAPI32OrLater() bool { return doc.OpenAPIMajorMinor() == "3.2" }

// Info is the Info Object.
type Info struct {
	Title       string         `json:"title"`
	Version     string         `json:"version"`
	Description string         `json:"description,omitempty"`
	Extensions  map[string]any `json:"-"`
}

type infoAlias Info

func (x *Info) UnmarshalJSON(data []byte) error {
	var a infoAlias
	ext, err := decodeObject(data, &a)
	if err != nil {
		return err
	}
	a.Extensions = ext
	*x = Info(a)
	return nil
}

func (x Info) MarshalJSON() ([]byte, error) { return encodeObject(infoAlias(x), x.Extensions) }

// Paths maps a path template to its Path Item. Members starting with
// x- are Extensions.
type Paths struct {
	m          map[string]*PathItem
	Extensions map[string]any
}

// NewPaths returns an empty Paths.
func NewPaths() *Paths { return &Paths{} }

// Map returns the path items by path; nil when there are none.
func (p *Paths) Map() map[string]*PathItem {
	if p == nil {
		return nil
	}
	return p.m
}

// Value returns the path item of key, or nil.
func (p *Paths) Value(key string) *PathItem {
	if p == nil {
		return nil
	}
	return p.m[key]
}

// Set sets the path item of key.
func (p *Paths) Set(key string, v *PathItem) {
	if p.m == nil {
		p.m = map[string]*PathItem{}
	}
	p.m[key] = v
}

// Len is the number of paths.
func (p *Paths) Len() int {
	if p == nil {
		return 0
	}
	return len(p.m)
}

func (p *Paths) UnmarshalJSON(data []byte) error {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	*p = Paths{}
	for k, raw := range all {
		if strings.HasPrefix(k, "x-") {
			var v any
			if err := json.Unmarshal(raw, &v); err != nil {
				return err
			}
			if p.Extensions == nil {
				p.Extensions = map[string]any{}
			}
			p.Extensions[k] = v
			continue
		}
		item := &PathItem{}
		if err := json.Unmarshal(raw, item); err != nil {
			return err
		}
		p.Set(k, item)
	}
	return nil
}

func (p Paths) MarshalJSON() ([]byte, error) {
	m := make(map[string]any, len(p.m)+len(p.Extensions))
	for k, v := range p.Extensions {
		m[k] = v
	}
	for k, v := range p.m {
		m[k] = v
	}
	return json.Marshal(m)
}

// MethodQuery is the HTTP QUERY method, a fixed Path Item field in
// OpenAPI 3.2.
const MethodQuery = "QUERY"

// PathItemMethods returns the HTTP methods with a dedicated Path Item
// field, sorted.
func PathItemMethods() []string {
	m := []string{http.MethodConnect, http.MethodDelete, http.MethodGet, http.MethodHead, http.MethodOptions,
		http.MethodPatch, http.MethodPost, http.MethodPut, http.MethodTrace, MethodQuery}
	sort.Strings(m)
	return m
}

// PathItem is the Path Item Object.
type PathItem struct {
	Ref                  string                `json:"$ref,omitempty"`
	Summary              string                `json:"summary,omitempty"`
	Description          string                `json:"description,omitempty"`
	Connect              *Operation            `json:"connect,omitempty"`
	Delete               *Operation            `json:"delete,omitempty"`
	Get                  *Operation            `json:"get,omitempty"`
	Head                 *Operation            `json:"head,omitempty"`
	Options              *Operation            `json:"options,omitempty"`
	Patch                *Operation            `json:"patch,omitempty"`
	Post                 *Operation            `json:"post,omitempty"`
	Put                  *Operation            `json:"put,omitempty"`
	Trace                *Operation            `json:"trace,omitempty"`
	Query                *Operation            `json:"query,omitempty"`
	Parameters           Parameters            `json:"parameters,omitempty"`
	AdditionalOperations map[string]*Operation `json:"additionalOperations,omitempty"`
	Extensions           map[string]any        `json:"-"`

	refResolved bool
	refSiblings *PathItem
}

type pathItemAlias PathItem

func (x *PathItem) UnmarshalJSON(data []byte) error {
	var a pathItemAlias
	ext, err := decodeObject(data, &a)
	if err != nil {
		return err
	}
	a.Extensions = ext
	*x = PathItem(a)
	return nil
}

func (x PathItem) MarshalJSON() ([]byte, error) {
	if x.Ref != "" && x.refResolved {
		if x.refSiblings == nil {
			return encodeRef(x.Ref, nil)
		}
		sib := *x.refSiblings
		sib.Ref = x.Ref
		return encodeObject(pathItemAlias(sib), sib.Extensions)
	}
	return encodeObject(pathItemAlias(x), x.Extensions)
}

func (x *PathItem) isEmpty() bool {
	return x.Summary == "" && x.Description == "" && len(x.Parameters) == 0 &&
		len(x.Operations()) == 0 && len(x.Extensions) == 0
}

// mergeSiblings lays the members written next to a $ref over the
// resolved item.
func (x *PathItem) mergeSiblings(sib *PathItem) {
	if len(sib.Extensions) != 0 {
		ext := make(map[string]any, len(x.Extensions)+len(sib.Extensions))
		for k, v := range x.Extensions {
			ext[k] = v
		}
		for k, v := range sib.Extensions {
			ext[k] = v
		}
		x.Extensions = ext
	}
	if sib.Summary != "" {
		x.Summary = sib.Summary
	}
	if sib.Description != "" {
		x.Description = sib.Description
	}
	for _, m := range PathItemMethods() {
		if op := sib.GetOperation(m); op != nil {
			x.SetOperation(m, op)
		}
	}
	if len(sib.AdditionalOperations) != 0 {
		x.AdditionalOperations = sib.AdditionalOperations
	}
	if len(sib.Parameters) != 0 {
		x.Parameters = sib.Parameters
	}
}

func (x *PathItem) fixedOperations() map[string]*Operation {
	ops := map[string]*Operation{}
	for _, m := range PathItemMethods() {
		if op := x.GetOperation(m); op != nil {
			ops[m] = op
		}
	}
	return ops
}

// Operations returns the operations by HTTP method, AdditionalOperations
// included; a fixed field wins over an additional operation of the
// same method.
func (x *PathItem) Operations() map[string]*Operation {
	ops := x.fixedOperations()
	for m, op := range x.AdditionalOperations {
		if op == nil {
			continue
		}
		if _, ok := ops[m]; !ok {
			ops[m] = op
		}
	}
	return ops
}

// GetOperation returns the operation of method, or nil.
func (x *PathItem) GetOperation(method string) *Operation {
	switch method {
	case http.MethodConnect:
		return x.Connect
	case http.MethodDelete:
		return x.Delete
	case http.MethodGet:
		return x.Get
	case http.MethodHead:
		return x.Head
	case http.MethodOptions:
		return x.Options
	case http.MethodPatch:
		return x.Patch
	case http.MethodPost:
		return x.Post
	case http.MethodPut:
		return x.Put
	case http.MethodTrace:
		return x.Trace
	case MethodQuery:
		return x.Query
	}
	return x.AdditionalOperations[method]
}

// SetOperation sets the operation of method; nil removes it.
func (x *PathItem) SetOperation(method string, op *Operation) {
	switch method {
	case http.MethodConnect:
		x.Connect = op
	case http.MethodDelete:
		x.Delete = op
	case http.MethodGet:
		x.Get = op
	case http.MethodHead:
		x.Head = op
	case http.MethodOptions:
		x.Options = op
	case http.MethodPatch:
		x.Patch = op
	case http.MethodPost:
		x.Post = op
	case http.MethodPut:
		x.Put = op
	case http.MethodTrace:
		x.Trace = op
	case MethodQuery:
		x.Query = op
	default:
		if op == nil {
			delete(x.AdditionalOperations, method)
			return
		}
		if x.AdditionalOperations == nil {
			x.AdditionalOperations = map[string]*Operation{}
		}
		x.AdditionalOperations[method] = op
	}
}

// Operation is the Operation Object.
type Operation struct {
	Tags        []string                `json:"tags,omitempty"`
	Summary     string                  `json:"summary,omitempty"`
	Description string                  `json:"description,omitempty"`
	OperationID string                  `json:"operationId,omitempty"`
	Parameters  Parameters              `json:"parameters,omitempty"`
	RequestBody *RequestBodyRef         `json:"requestBody,omitempty"`
	Responses   *Responses              `json:"responses,omitempty"`
	Callbacks   map[string]*CallbackRef `json:"callbacks,omitempty"`
	Deprecated  bool                    `json:"deprecated,omitempty"`
	Extensions  map[string]any          `json:"-"`
}

type operationAlias Operation

func (x *Operation) UnmarshalJSON(data []byte) error {
	var a operationAlias
	ext, err := decodeObject(data, &a)
	if err != nil {
		return err
	}
	a.Extensions = ext
	*x = Operation(a)
	return nil
}

func (x Operation) MarshalJSON() ([]byte, error) {
	return encodeObject(operationAlias(x), x.Extensions)
}

// Parameters is a list of Parameter Objects or references.
type Parameters []*ParameterRef

// ParameterRef is a Parameter Object or a reference to one; Value is
// the parameter either way once the document is resolved.
type ParameterRef struct {
	Ref        string
	Value      *Parameter
	Extensions map[string]any // members next to $ref
}

func (x *ParameterRef) UnmarshalJSON(data []byte) error {
	if ref, rest, ok := isRef(data); ok {
		*x = ParameterRef{Ref: ref, Extensions: rest}
		return nil
	}
	x.Value = &Parameter{}
	return json.Unmarshal(data, x.Value)
}

func (x ParameterRef) MarshalJSON() ([]byte, error) {
	if x.Ref != "" {
		return encodeRef(x.Ref, x.Extensions)
	}
	return json.Marshal(x.Value)
}

// Parameter is the Parameter Object.
type Parameter struct {
	Name        string         `json:"name"`
	In          string         `json:"in"`
	Description string         `json:"description,omitempty"`
	Required    bool           `json:"required,omitempty"`
	Deprecated  bool           `json:"deprecated,omitempty"`
	Style       string         `json:"style,omitempty"`
	Explode     *bool          `json:"explode,omitempty"`
	Schema      *SchemaRef     `json:"schema,omitempty"`
	Content     Content        `json:"content,omitempty"`
	Extensions  map[string]any `json:"-"`
}

type parameterAlias Parameter

func (x *Parameter) UnmarshalJSON(data []byte) error {
	var a parameterAlias
	ext, err := decodeObject(data, &a)
	if err != nil {
		return err
	}
	a.Extensions = ext
	*x = Parameter(a)
	return nil
}

func (x Parameter) MarshalJSON() ([]byte, error) {
	return encodeObject(parameterAlias(x), x.Extensions)
}

// RequestBodyRef is a Request Body Object or a reference to one.
type RequestBodyRef struct {
	Ref        string
	Value      *RequestBody
	Extensions map[string]any
}

func (x *RequestBodyRef) UnmarshalJSON(data []byte) error {
	if ref, rest, ok := isRef(data); ok {
		*x = RequestBodyRef{Ref: ref, Extensions: rest}
		return nil
	}
	x.Value = &RequestBody{}
	return json.Unmarshal(data, x.Value)
}

func (x RequestBodyRef) MarshalJSON() ([]byte, error) {
	if x.Ref != "" {
		return encodeRef(x.Ref, x.Extensions)
	}
	return json.Marshal(x.Value)
}

// RequestBody is the Request Body Object.
type RequestBody struct {
	Description string         `json:"description,omitempty"`
	Required    bool           `json:"required,omitempty"`
	Content     Content        `json:"content"`
	Extensions  map[string]any `json:"-"`
}

type requestBodyAlias RequestBody

func (x *RequestBody) UnmarshalJSON(data []byte) error {
	var a requestBodyAlias
	ext, err := decodeObject(data, &a)
	if err != nil {
		return err
	}
	a.Extensions = ext
	*x = RequestBody(a)
	return nil
}

func (x RequestBody) MarshalJSON() ([]byte, error) {
	return encodeObject(requestBodyAlias(x), x.Extensions)
}

// Content maps a media type to its Media Type Object.
type Content map[string]*MediaType

// Get returns the media type of mime, as kin-openapi does: the key
// listing it (keys may list several comma-separated ranges, case
// ignored), else its base without parameters, else "type/*", else
// "*/*". An empty mime is "*/*".
func (c Content) Get(mime string) *MediaType {
	if mime == "" {
		return c.lookup("*/*")
	}
	mime = strings.ToLower(strings.TrimSpace(mime))
	if v := c.lookup(mime); v != nil {
		return v
	}
	base, _, _ := strings.Cut(mime, ";")
	base = strings.TrimSpace(base)
	if v := c.lookup(base); v != nil {
		return v
	}
	typ, _, ok := strings.Cut(base, "/")
	if !ok {
		return nil
	}
	if v := c.lookup(typ + "/*"); v != nil {
		return v
	}
	return c.lookup("*/*")
}

func (c Content) lookup(want string) *MediaType {
	if v := c[want]; v != nil {
		return v
	}
	for k, v := range c {
		for _, entry := range strings.Split(k, ",") {
			if strings.ToLower(strings.TrimSpace(entry)) == want {
				return v
			}
		}
	}
	return nil
}

// MediaType is the Media Type Object. ItemSchema is OpenAPI 3.2's
// schema of each item of a streamed body.
type MediaType struct {
	Schema     *SchemaRef     `json:"schema,omitempty"`
	ItemSchema *SchemaRef     `json:"itemSchema,omitempty"`
	Extensions map[string]any `json:"-"`
}

type mediaTypeAlias MediaType

func (x *MediaType) UnmarshalJSON(data []byte) error {
	var a mediaTypeAlias
	ext, err := decodeObject(data, &a)
	if err != nil {
		return err
	}
	a.Extensions = ext
	*x = MediaType(a)
	return nil
}

func (x MediaType) MarshalJSON() ([]byte, error) {
	return encodeObject(mediaTypeAlias(x), x.Extensions)
}

// Responses maps a status code (or "default") to its response.
// Members starting with x- are Extensions.
type Responses struct {
	m          map[string]*ResponseRef
	Extensions map[string]any
}

// NewResponses returns an empty Responses.
func NewResponses() *Responses { return &Responses{} }

// Map returns the responses by status; nil when there are none.
func (r *Responses) Map() map[string]*ResponseRef {
	if r == nil {
		return nil
	}
	return r.m
}

// Value returns the response of key, or nil.
func (r *Responses) Value(key string) *ResponseRef {
	if r == nil {
		return nil
	}
	return r.m[key]
}

// Set sets the response of key.
func (r *Responses) Set(key string, v *ResponseRef) {
	if r.m == nil {
		r.m = map[string]*ResponseRef{}
	}
	r.m[key] = v
}

// Status returns the response of an HTTP status code, or nil.
func (r *Responses) Status(status int) *ResponseRef { return r.Value(strconv.Itoa(status)) }

// Default returns the default response, or nil.
func (r *Responses) Default() *ResponseRef { return r.Value("default") }

// Len is the number of responses.
func (r *Responses) Len() int {
	if r == nil {
		return 0
	}
	return len(r.m)
}

func (r *Responses) UnmarshalJSON(data []byte) error {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	*r = Responses{}
	for k, raw := range all {
		if strings.HasPrefix(k, "x-") {
			var v any
			if err := json.Unmarshal(raw, &v); err != nil {
				return err
			}
			if r.Extensions == nil {
				r.Extensions = map[string]any{}
			}
			r.Extensions[k] = v
			continue
		}
		v := &ResponseRef{}
		if err := json.Unmarshal(raw, v); err != nil {
			return err
		}
		r.Set(k, v)
	}
	return nil
}

func (r Responses) MarshalJSON() ([]byte, error) {
	m := make(map[string]any, len(r.m)+len(r.Extensions))
	for k, v := range r.Extensions {
		m[k] = v
	}
	for k, v := range r.m {
		m[k] = v
	}
	return json.Marshal(m)
}

// ResponseRef is a Response Object or a reference to one.
type ResponseRef struct {
	Ref        string
	Value      *Response
	Extensions map[string]any
}

func (x *ResponseRef) UnmarshalJSON(data []byte) error {
	if ref, rest, ok := isRef(data); ok {
		*x = ResponseRef{Ref: ref, Extensions: rest}
		return nil
	}
	x.Value = &Response{}
	return json.Unmarshal(data, x.Value)
}

func (x ResponseRef) MarshalJSON() ([]byte, error) {
	if x.Ref != "" {
		return encodeRef(x.Ref, x.Extensions)
	}
	return json.Marshal(x.Value)
}

// Response is the Response Object.
type Response struct {
	Description *string        `json:"description,omitempty"`
	Headers     Headers        `json:"headers,omitempty"`
	Content     Content        `json:"content,omitempty"`
	Extensions  map[string]any `json:"-"`
}

type responseAlias Response

func (x *Response) UnmarshalJSON(data []byte) error {
	var a responseAlias
	ext, err := decodeObject(data, &a)
	if err != nil {
		return err
	}
	a.Extensions = ext
	*x = Response(a)
	return nil
}

func (x Response) MarshalJSON() ([]byte, error) { return encodeObject(responseAlias(x), x.Extensions) }

// Headers maps a header name to its Header Object.
type Headers map[string]*HeaderRef

// HeaderRef is a Header Object or a reference to one.
type HeaderRef struct {
	Ref        string
	Value      *Header
	Extensions map[string]any
}

func (x *HeaderRef) UnmarshalJSON(data []byte) error {
	if ref, rest, ok := isRef(data); ok {
		*x = HeaderRef{Ref: ref, Extensions: rest}
		return nil
	}
	x.Value = &Header{}
	return json.Unmarshal(data, x.Value)
}

func (x HeaderRef) MarshalJSON() ([]byte, error) {
	if x.Ref != "" {
		return encodeRef(x.Ref, x.Extensions)
	}
	return json.Marshal(x.Value)
}

// Header is the Header Object.
type Header struct {
	Description string         `json:"description,omitempty"`
	Required    bool           `json:"required,omitempty"`
	Schema      *SchemaRef     `json:"schema,omitempty"`
	Content     Content        `json:"content,omitempty"`
	Extensions  map[string]any `json:"-"`
}

type headerAlias Header

func (x *Header) UnmarshalJSON(data []byte) error {
	var a headerAlias
	ext, err := decodeObject(data, &a)
	if err != nil {
		return err
	}
	a.Extensions = ext
	*x = Header(a)
	return nil
}

func (x Header) MarshalJSON() ([]byte, error) { return encodeObject(headerAlias(x), x.Extensions) }

// Callback maps an expression to the Path Item called back.
type Callback struct {
	m          map[string]*PathItem
	Extensions map[string]any
}

// Map returns the path items by expression.
func (c *Callback) Map() map[string]*PathItem {
	if c == nil {
		return nil
	}
	return c.m
}

func (c *Callback) UnmarshalJSON(data []byte) error {
	var p Paths
	if err := p.UnmarshalJSON(data); err != nil {
		return err
	}
	*c = Callback{m: p.m, Extensions: p.Extensions}
	return nil
}

func (c Callback) MarshalJSON() ([]byte, error) {
	return Paths{m: c.m, Extensions: c.Extensions}.MarshalJSON()
}

// CallbackRef is a Callback Object or a reference to one.
type CallbackRef struct {
	Ref        string
	Value      *Callback
	Extensions map[string]any
}

func (x *CallbackRef) UnmarshalJSON(data []byte) error {
	if ref, rest, ok := isRef(data); ok {
		*x = CallbackRef{Ref: ref, Extensions: rest}
		return nil
	}
	x.Value = &Callback{}
	return json.Unmarshal(data, x.Value)
}

func (x CallbackRef) MarshalJSON() ([]byte, error) {
	if x.Ref != "" {
		return encodeRef(x.Ref, x.Extensions)
	}
	return json.Marshal(x.Value)
}

// Components is the Components Object, the targets of local $refs.
type Components struct {
	Schemas       Schemas                    `json:"schemas,omitempty"`
	Parameters    map[string]*ParameterRef   `json:"parameters,omitempty"`
	Headers       Headers                    `json:"headers,omitempty"`
	RequestBodies map[string]*RequestBodyRef `json:"requestBodies,omitempty"`
	Responses     map[string]*ResponseRef    `json:"responses,omitempty"`
	Callbacks     map[string]*CallbackRef    `json:"callbacks,omitempty"`
	PathItems     map[string]*PathItem       `json:"pathItems,omitempty"`
	Extensions    map[string]any             `json:"-"`
}

type componentsAlias Components

func (x *Components) UnmarshalJSON(data []byte) error {
	var a componentsAlias
	ext, err := decodeObject(data, &a)
	if err != nil {
		return err
	}
	a.Extensions = ext
	*x = Components(a)
	return nil
}

func (x Components) MarshalJSON() ([]byte, error) {
	return encodeObject(componentsAlias(x), x.Extensions)
}
