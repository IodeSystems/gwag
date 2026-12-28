// Package gatx connects gat's core to its opt-in subpackages
// (grpcgat). gat fills the accessors from its init; a subpackage fills
// the renderers it provides from its own. Nothing here is API.
package gatx

import (
	"context"
	"net/http"
	"reflect"

	"github.com/iodesystems/gwag/v2/gw/ir"
)

// Op is an operation captured by gat.Register.
type Op struct {
	IROp   *ir.Operation
	Input  reflect.Type // I, behind *I
	Output reflect.Type // O, behind *O
	// Checked is set when the op has input checks; a transport then
	// passes the args it bound from to Invoke.
	Checked bool
	// NeedsRequest is set when Invoke runs a huma middleware chain or
	// input checks, which read an *http.Request.
	NeedsRequest bool
	// Invoke runs the middlewares, the input checks, then the handler.
	// With Pipelined and a nil in, it runs huma's own request pipeline
	// on args instead (gat's huma_pipeline.go).
	Invoke func(ctx context.Context, in any, args map[string]any) (any, error)
	// Pipelined is set when Invoke(ctx, nil, args) runs huma's pipeline.
	Pipelined bool
	// Fast is set for an op huma registered that gat binds itself (the
	// fast path): its args are the ones huma's pipeline would read (JSON
	// names, external enum names), and its input check reads them.
	Fast bool
}

type protoArgsKey struct{}

// WithProtoArgs marks ctx: the args of the call were read from a proto
// message, so JSON-typed values arrive as JSON text and enum values by
// their proto names.
func WithProtoArgs(ctx context.Context) context.Context {
	return context.WithValue(ctx, protoArgsKey{}, true)
}

// ProtoArgs reports the mark WithProtoArgs sets.
func ProtoArgs(ctx context.Context) bool {
	v, _ := ctx.Value(protoArgsKey{}).(bool)
	return v
}

// Stream is a streaming operation from gat.RegisterSSE or Subscribe.
type Stream struct {
	IROp    *ir.Operation
	Input   reflect.Type
	Checked bool
	// Union is the IR union type of the events; "" with one event type.
	Union string
	// EventSchema is the component schema name of v's declared event.
	EventSchema func(v any) (string, error)
	// Run executes one stream (see gat's streamOp.run). With Pipelined
	// and a nil in, huma's pipeline binds args.
	Run func(ctx context.Context, in any, args map[string]any, started func(), emit func(any) error) error
	// Pipelined is set when Run(ctx, nil, args, ...) runs huma's pipeline.
	Pipelined bool
}

// View is what a subpackage reads of a built gat.Gateway.
type View struct {
	Built bool
	// ProtoPresence: render proto3 optional fields (Gateway.ProtoPresence).
	ProtoPresence bool
	Services      []*ir.Service
	Ops           []*Op
	Streams       []*Stream
	// Dispatcher is the registry's dispatcher for a schema id, or nil.
	Dispatcher func(id ir.SchemaID) ir.Dispatcher
}

// Set by gat's init.
var (
	// Of returns the view of g, a *gat.Gateway.
	Of func(g any) *View
	// NewScope gives ctx gat's request scope (attributes, cookies off),
	// as every transport does before it invokes an op.
	NewScope func(ctx context.Context, inbound *http.Request) context.Context
	// BindInput, BodyArgOf, Collect, FieldByPath and ExtractBody are
	// gat's reflection binding of transport args to huma inputs and of
	// huma outputs to bodies.
	BindInput   func(in reflect.Value, op *ir.Operation, args map[string]any, bodyArg string) error
	BodyArgOf   func(op *ir.Operation) string
	Collect     func(t reflect.Type, prefix []int, tagLookup map[string][]int, bodyIdx *[]int)
	FieldByPath func(v reflect.Value, path []int) (reflect.Value, error)
	ExtractBody func(out any) any
	// StatusCodeName is the Connect code name for an HTTP status.
	StatusCodeName func(status int) string
)

// Set by grpcgat's init.
var (
	// RenderProto renders services as a binary FileDescriptorSet,
	// those in deps deprecated, for {prefix}/schema/proto.
	RenderProto func(services []*ir.Service, deps map[*ir.Service]string, presence bool) ([]byte, error)
)
