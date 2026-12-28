package gat

import (
	"bytes"
	"context"
	"encoding"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/iodesystems/gwag/v2/gw/gat/internal/gatx"
	"github.com/iodesystems/gwag/v2/gw/ir"
)

// One decode: an in-process call runs huma's own request pipeline, the
// closure huma.Register hands its adapter (middlewares, parameter parsing,
// body decode, defaults, validation, Resolvers), on a synthetic request
// built from the call's arguments. gat keeps no copy of huma's rules, so
// GraphQL binds what REST binds and refuses what REST refuses
// (conformance_test.go).
//
// The handler huma calls is wrapped: on an in-process call it records the
// typed output and error and returns no output, so huma serializes
// nothing; gat takes the output as the handler returned it.

// teeAPI is the API gat.Register hands huma.Register: the caller's API,
// whose adapter also keeps the closure huma registers. huma.Register
// type-asserts the API for OperationDocumenter, so that is forwarded.
type teeAPI struct {
	huma.API
	adapter *teeAdapter
}

func newTeeAPI(api huma.API) *teeAPI {
	return &teeAPI{API: api, adapter: &teeAdapter{Adapter: api.Adapter()}}
}

func (t *teeAPI) Adapter() huma.Adapter { return t.adapter }

// DocumentOperation is huma.Register's documenting step: the wrapped API's
// own when it has one (a huma.Group applies its prefixes and modifiers),
// else what huma does without one.
func (t *teeAPI) DocumentOperation(op *huma.Operation) {
	if d, ok := t.API.(huma.OperationDocumenter); ok {
		d.DocumentOperation(op)
		return
	}
	if !op.Hidden {
		t.API.OpenAPI().AddOperation(op)
	}
}

type teeAdapter struct {
	huma.Adapter
	op      *huma.Operation
	handler func(huma.Context)
}

func (a *teeAdapter) Handle(op *huma.Operation, handler func(huma.Context)) {
	a.op, a.handler = op, handler
	a.Adapter.Handle(op, handler)
}

// teeable reports whether gat can register op through a teeAPI: all but
// an op without a path off a *huma.Group, which huma refuses itself.
func teeable(api huma.API, op huma.Operation) bool {
	if op.Path != "" {
		return true
	}
	_, isGroup := api.(*huma.Group)
	return isGroup
}

// on is the API to register op on. huma accepts an op without a path
// only on a *huma.Group with a prefix, and detects that by type, which
// the tee hides: such an op goes through a group with one empty prefix
// around the tee, which changes nothing (the real group's prefixes,
// modifiers, middlewares and transformers apply beneath it).
func (t *teeAPI) on(op huma.Operation) huma.API {
	if op.Path == "" {
		return huma.NewGroup(t, "")
	}
	return t
}

// pipelineSlot carries one in-process call through huma's closure: the
// op it is for, and what the handler returned.
type pipelineSlot struct {
	owner  *capturedOp
	called bool
	out    any
	err    error
}

type pipelineSlotKey struct{}

// wrapForPipeline is the handler gat registers with huma. Over REST it is
// the handler. On an in-process call for owner it records the result and
// returns no output: huma then writes only a status, and on an error its
// error response, which gat ignores.
func wrapForPipeline[I, O any](owner *capturedOp, h func(context.Context, *I) (*O, error)) func(context.Context, *I) (*O, error) {
	return func(ctx context.Context, in *I) (*O, error) {
		s, _ := ctx.Value(pipelineSlotKey{}).(*pipelineSlot)
		if s == nil || s.owner != owner || s.called {
			return h(ctx, in)
		}
		out, err := h(ctx, in)
		s.called, s.err = true, err
		if out != nil {
			s.out = out
		}
		return nil, err
	}
}

// pipelineParam is one huma parameter of the op and the GraphQL argument
// it is read from.
type pipelineParam struct {
	in, name   string
	schema     *huma.Schema
	arg        string // "" when no argument carries it (header parameters)
	explode    bool
	deepObject bool
}

type pipelinePlan struct {
	params   []pipelineParam
	bodyArg  string
	body     *huma.Schema // the JSON request body's schema; nil when none
	registry huma.Registry
}

func (c *capturedOp) plan() *pipelinePlan { return c.planFor(c.irOp, c.doc) }

// planFor maps the op's huma parameters to irOp's arguments, once.
func (st *pipelineState) planFor(irOp *ir.Operation, doc *huma.OpenAPI) *pipelinePlan {
	st.planOnce.Do(func() {
		p := &pipelinePlan{bodyArg: bodyArgOf(irOp)}
		if doc != nil && doc.Components != nil {
			p.registry = doc.Components.Schemas
		}
		if rb := st.pipelineOp.RequestBody; rb != nil {
			if mt := rb.Content["application/json"]; mt != nil {
				p.body = mt.Schema
			}
		}
		args := map[string]string{} // location:name → arg
		if irOp != nil {
			for _, a := range irOp.Args {
				loc := strings.ToLower(a.OpenAPILocation)
				args[loc+":"+a.Name] = a.Name
				args[loc+":"+argKey(a.Name)] = a.Name
			}
		}
		for _, hp := range st.pipelineOp.Parameters {
			if hp == nil {
				continue
			}
			pp := pipelineParam{in: hp.In, name: hp.Name, schema: hp.Schema, deepObject: hp.Style == "deepObject"}
			if hp.Explode != nil {
				pp.explode = *hp.Explode
			}
			if a, ok := args[hp.In+":"+hp.Name]; ok {
				pp.arg = a
			} else if a, ok := args[hp.In+":"+argKey(hp.Name)]; ok {
				pp.arg = a
			}
			p.params = append(p.params, pp)
		}
		st.pipelinePlan = p
	})
	return st.pipelinePlan
}

// argKey folds a parameter name the way a GraphQL argument name may have
// been derived from it: letters and digits only, lower case.
func argKey(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// runPipeline runs huma's closure for c on the request args describe.
func (c *capturedOp) runPipeline(ctx context.Context, args map[string]any) (any, error) {
	plan := c.plan()
	hctx, err := newPipelineContext(ctx, c.pipelineOp, plan, args)
	if err != nil {
		return nil, &requestRejection{status: http.StatusUnprocessableEntity,
			msg: fmt.Sprintf("%s: %v", c.op.OperationID, err)}
	}
	slot := &pipelineSlot{owner: c}
	hctx.ctx = context.WithValue(hctx.ctx, pipelineSlotKey{}, slot)
	c.pipeline(hctx)
	if slot.called {
		return slot.out, slot.err
	}
	return nil, hctx.rejection(plan.bodyArg)
}

// pipelineContext is the huma.Context of an in-process call: the
// inbound transport request's identity and headers, with the op's own
// path, query, cookies and body built from the call's arguments.
type pipelineContext struct {
	inprocHumaContext
	u         url.URL
	params    map[string]string
	reqHeader http.Header // request headers; the embedded header is the response's
	body      []byte
}

func newPipelineContext(ctx context.Context, op *huma.Operation, plan *pipelinePlan, args map[string]any) (*pipelineContext, error) {
	base := newInprocHumaContext(ctx, op)
	c := &pipelineContext{inprocHumaContext: *base, params: map[string]string{}, reqHeader: http.Header{}}
	for k, vs := range base.r.Header {
		c.reqHeader[k] = append([]string(nil), vs...)
	}
	c.reqHeader.Del("Content-Length")
	c.reqHeader.Del("Content-Type")
	c.reqHeader.Del("Content-Encoding")
	c.reqHeader.Set("Accept", "application/json")

	fromProto := gatx.ProtoArgs(ctx)
	query := url.Values{}
	var cookies []string
	for _, p := range plan.params {
		if p.arg == "" {
			continue // read from the inbound request's headers
		}
		v, ok := args[p.arg]
		if !ok || v == nil {
			continue
		}
		if fromProto {
			v = argsBySchema(v, p.schema, plan.registry, true)
		}
		switch p.in {
		case "path":
			s, err := paramStrings(v)
			if err != nil {
				return nil, fmt.Errorf("arg %q: %w", p.arg, err)
			}
			c.params[p.name] = strings.Join(s, ",")
		case "query":
			if m, ok := v.(map[string]any); ok && p.deepObject {
				for k, mv := range m {
					s, err := paramStrings(mv)
					if err != nil {
						return nil, fmt.Errorf("arg %q: %w", p.arg, err)
					}
					query[p.name+"["+k+"]"] = s
				}
				continue
			}
			s, err := paramStrings(v)
			if err != nil {
				return nil, fmt.Errorf("arg %q: %w", p.arg, err)
			}
			if p.explode {
				query[p.name] = s
			} else {
				query.Set(p.name, strings.Join(s, ","))
			}
		case "header":
			s, err := paramStrings(v)
			if err != nil {
				return nil, fmt.Errorf("arg %q: %w", p.arg, err)
			}
			c.reqHeader.Set(p.name, strings.Join(s, ","))
		case "cookie":
			s, err := paramStrings(v)
			if err != nil {
				return nil, fmt.Errorf("arg %q: %w", p.arg, err)
			}
			cookies = append(cookies, (&http.Cookie{Name: p.name, Value: strings.Join(s, ",")}).String())
		}
	}
	if len(cookies) > 0 {
		// The call's cookie arguments, then the inbound request's other
		// cookies: huma takes the first cookie of a name.
		if inbound := c.reqHeader.Get("Cookie"); inbound != "" {
			cookies = append(cookies, inbound)
		}
		c.reqHeader.Set("Cookie", strings.Join(cookies, "; "))
	}

	path := op.Path
	for k, v := range c.params {
		path = strings.ReplaceAll(path, "{"+k+"}", url.PathEscape(v))
	}
	c.u = url.URL{Path: path, RawQuery: query.Encode()}
	if base.r.URL != nil {
		c.u.Scheme, c.u.Host = base.r.URL.Scheme, base.r.URL.Host
	}

	if plan.bodyArg != "" {
		if v, ok := args[plan.bodyArg]; ok && v != nil {
			b, err := json.Marshal(argsBySchema(v, plan.body, plan.registry, fromProto))
			if err != nil {
				return nil, fmt.Errorf("body: %w", err)
			}
			c.body = b
			c.reqHeader.Set("Content-Type", "application/json")
		}
	}
	return c, nil
}

// paramStrings renders an argument value as huma reads a parameter: a
// list as its items, a time as RFC 3339, a number without an exponent.
func paramStrings(v any) ([]string, error) {
	if l, ok := v.([]any); ok {
		out := make([]string, 0, len(l))
		for _, item := range l {
			s, err := paramString(item)
			if err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, nil
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() != reflect.Uint8 {
		out := make([]string, 0, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			s, err := paramString(rv.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, nil
	}
	s, err := paramString(v)
	if err != nil {
		return nil, err
	}
	return []string{s}, nil
}

func paramString(v any) (string, error) {
	switch x := v.(type) {
	case string:
		return x, nil
	case bool:
		return strconv.FormatBool(x), nil
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32), nil
	case json.Number:
		return x.String(), nil
	case time.Time:
		return x.Format(time.RFC3339Nano), nil
	case encoding.TextMarshaler:
		b, err := x.MarshalText()
		return string(b), err
	case fmt.Stringer:
		return x.String(), nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(rv.Uint(), 10), nil
	case reflect.String:
		return rv.String(), nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (c *pipelineContext) URL() url.URL                 { return c.u }
func (c *pipelineContext) Param(name string) string     { return c.params[name] }
func (c *pipelineContext) Query(name string) string     { return c.u.Query().Get(name) }
func (c *pipelineContext) Header(name string) string    { return c.reqHeader.Get(name) }
func (c *pipelineContext) BodyReader() io.Reader        { return bytes.NewReader(c.body) }
func (c *pipelineContext) Context() context.Context     { return c.ctx }
func (c *pipelineContext) Operation() *huma.Operation   { return c.op }
func (c *pipelineContext) SetStatus(code int)           { c.status = code }
func (c *pipelineContext) Status() int                  { return c.status }
func (c *pipelineContext) SetHeader(name, value string) { c.inprocHumaContext.header.Set(name, value) }
func (c *pipelineContext) AppendHeader(name, value string) {
	c.inprocHumaContext.header.Add(name, value)
}
func (c *pipelineContext) BodyWriter() io.Writer { return &c.inprocHumaContext.body }
func (c *pipelineContext) EachHeader(cb func(name, value string)) {
	for name, vals := range c.reqHeader {
		for _, v := range vals {
			cb(name, v)
		}
	}
}

// rejection is the error for a call huma refused before the handler ran:
// a failed parameter or body check, a Resolver, or a middleware that did
// not call next. huma wrote its error model; a validation failure keeps
// its per-field details, in GraphQL argument terms.
func (c *pipelineContext) rejection(bodyArg string) error {
	var model struct {
		Title  string              `json:"title"`
		Detail string              `json:"detail"`
		Errors []*huma.ErrorDetail `json:"errors"`
	}
	raw := bytes.TrimSpace(c.inprocHumaContext.body.Bytes())
	if len(raw) == 0 || json.Unmarshal(raw, &model) != nil || len(model.Errors) == 0 {
		return c.shortCircuitError()
	}
	status := c.status
	if status == 0 {
		status = http.StatusUnprocessableEntity
	}
	msgs := make([]string, len(model.Errors))
	fields := make([]fieldError, 0, len(model.Errors))
	for i, d := range model.Errors {
		msgs[i] = d.Error()
		fields = append(fields, fieldError{Path: argPathFor(bodyArg, d.Location), Message: d.Message})
	}
	head := model.Detail
	if head == "" {
		head = "validation failed"
	}
	return &requestRejection{status: status, msg: head + ": " + strings.Join(msgs, "; "), fields: fields}
}

// pipelineState is what Register keeps on a capturedOp for one decode:
// huma's closure for the op and the op as huma registered it. pipeline
// is nil for an op registered without a teeAPI (see teeable).
type pipelineState struct {
	pipeline     func(huma.Context)
	pipelineOp   *huma.Operation
	planOnce     sync.Once
	pipelinePlan *pipelinePlan
	// fast: the op binds by gat's rules instead (fast_bind.go);
	// fastGRPC: over gRPC too.
	fast, fastGRPC bool
}

// usePipeline reports whether an in-process call runs huma's pipeline.
func (st *pipelineState) usePipeline() bool { return st.pipeline != nil && !st.fast }

// argsBySchema returns v reshaped to what the op's schema says a REST
// client sends. Maps and slices are copied, not changed: the arguments
// belong to the caller.
//
// Always: a decimal string the schema types as an integer or a number
// becomes a JSON number. GraphQL's Long scalar, and proto's 64-bit
// integers, hand values over as decimal strings (exact past 2^53).
//
// fromProto (args read from a proto message): a string where the schema
// is not a string (any, an object behind a JSON value) is JSON text and
// is decoded, and an enum value is matched to the schema's spelling.
func argsBySchema(v any, s *huma.Schema, reg huma.Registry, fromProto bool) any {
	s = derefSchema(s, reg)
	if s == nil {
		if fromProto {
			return decodeJSONText(v)
		}
		return v
	}
	switch x := v.(type) {
	case string:
		switch {
		case s.Type == huma.TypeInteger || s.Type == huma.TypeNumber:
			if _, err := strconv.ParseFloat(x, 64); err == nil && json.Valid([]byte(x)) {
				return json.Number(x)
			}
		case fromProto && len(s.Enum) > 0:
			return enumSpelling(x, s.Enum)
		case fromProto && s.Type != huma.TypeString:
			return decodeJSONText(v)
		}
		return v
	case map[string]any:
		var extra *huma.Schema
		if ap, ok := s.AdditionalProperties.(*huma.Schema); ok {
			extra = ap
		}
		out := make(map[string]any, len(x))
		for k, item := range x {
			ps := s.Properties[k]
			if ps == nil {
				ps = extra
			}
			if ps == nil {
				ps = propertyOfComposed(s, k, reg)
			}
			if ps == nil && !fromProto {
				out[k] = item
				continue
			}
			out[k] = argsBySchema(item, ps, reg, fromProto)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = argsBySchema(item, s.Items, reg, fromProto)
		}
		return out
	}
	return v
}

// decodeJSONText decodes a string holding JSON; anything else, or text
// that is not JSON, stays as it is.
func decodeJSONText(v any) any {
	x, ok := v.(string)
	if !ok || !json.Valid([]byte(x)) {
		return v
	}
	dec := json.NewDecoder(strings.NewReader(x))
	dec.UseNumber()
	var out any
	if dec.Decode(&out) != nil {
		return v
	}
	return out
}

// enumSpelling maps an enum value as the proto spells it to the schema's
// value: the same text, or the one that matches it ignoring case and
// every character an identifier cannot hold.
func enumSpelling(v string, enum []any) any {
	for _, e := range enum {
		if s, ok := e.(string); ok && s == v {
			return v
		}
	}
	for _, e := range enum {
		if s, ok := e.(string); ok && argKey(s) == argKey(v) {
			return s
		}
	}
	return v
}

// propertyOfComposed finds a property's schema in an allOf member.
func propertyOfComposed(s *huma.Schema, name string, reg huma.Registry) *huma.Schema {
	for _, sub := range s.AllOf {
		if sub = derefSchema(sub, reg); sub != nil {
			if ps := sub.Properties[name]; ps != nil {
				return ps
			}
		}
	}
	return nil
}

func derefSchema(s *huma.Schema, reg huma.Registry) *huma.Schema {
	for i := 0; s != nil && s.Ref != "" && reg != nil && i < 8; i++ {
		s = reg.SchemaFromRef(s.Ref)
	}
	return s
}

// streamSlot carries one in-process stream through huma's closure: the
// op it is for, and the body to run once huma has bound the input. The
// body runs inside the closure, so inside the op's middlewares.
type streamSlot struct {
	owner  *streamOp
	called bool
	body   func(ctx context.Context, in any) error
	err    error
}

type streamSlotKey struct{}

// takeStream returns the slot when ctx carries an in-process stream for
// owner that has not started, and marks it started.
func takeStream(ctx context.Context, owner *streamOp) *streamSlot {
	s, _ := ctx.Value(streamSlotKey{}).(*streamSlot)
	if s == nil || s.owner != owner || s.called {
		return nil
	}
	s.called = true
	return s
}

// runStreamPipeline runs huma's closure for s on the request args
// describe, body streaming once the input is bound.
func (s *streamOp) runStreamPipeline(ctx context.Context, args map[string]any, body func(ctx context.Context, in any) error) error {
	plan := s.planFor(s.irOp, s.doc)
	hctx, err := newPipelineContext(ctx, s.pipelineOp, plan, args)
	if err != nil {
		return &requestRejection{status: http.StatusUnprocessableEntity,
			msg: fmt.Sprintf("%s: %v", s.op.OperationID, err)}
	}
	slot := &streamSlot{owner: s, body: body}
	hctx.ctx = context.WithValue(hctx.ctx, streamSlotKey{}, slot)
	s.pipeline(hctx)
	if !slot.called {
		return hctx.rejection(plan.bodyArg)
	}
	return slot.err
}
