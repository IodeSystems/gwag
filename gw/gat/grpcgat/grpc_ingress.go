package grpcgat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/iodesystems/gwag/v2/gw/gat"
	"github.com/iodesystems/gwag/v2/gw/gat/internal/gatx"
	"github.com/iodesystems/gwag/v2/gw/internal/protocodec"
	"github.com/iodesystems/gwag/v2/gw/ir"
	"github.com/iodesystems/gwag/v2/gw/ir/irproto"
)

// Server serves a gat Gateway over gRPC, gRPC-Web and Connect
// (connect-go's protocols): the Gateway's own operations (Register)
// and routes the host supplies (SetRoutes), with one PreCall hook for
// both. Make one per Gateway with New.
//
// Stability: experimental
type Server struct {
	g        *gat.Gateway
	dispatch func(id ir.SchemaID) ir.Dispatcher
	preCall  CallHook
	routes   atomic.Pointer[routeTable]
}

// New returns the gRPC server of g. Call Register once g's schema is
// built.
//
// Stability: experimental
func New(g *gat.Gateway) *Server {
	return &Server{g: g, dispatch: gatx.Of(g).Dispatcher}
}

// Register mounts a connect-go handler per operation of g on mux,
// under prefix: New(g).Register(mux, prefix). Use a Server when you
// also want PreCall or host routes. This was gat.RegisterGRPC.
//
// Stability: stable
func Register(mux gat.HandleMux, g *gat.Gateway, prefix string) error {
	return New(g).Register(mux, prefix)
}

// Register mounts a connect-go handler per operation of the Gateway
// on mux, under prefix. Each operation becomes available at the
// canonical gRPC/Connect path:
//
//	{prefix}/{Service.FullName}/{MethodName}
//
// Wire-protocol coverage is what connect-go gives: clients can use
// grpc-go (HTTP/2 native), connect-go (Connect protocol), or
// grpc-web (browser-friendly) — all hit the same handlers.
//
// Dispatch round-trip: incoming proto wire bytes decoded straight
// into the input (connect_decode.go), or a dynamic message bound by a
// cached field plan (connect_bind.go), or the map walk in
// connect_args.go when the plan declines →
// captured huma handler → extracted Body → JSON → protojson →
// outgoing proto.
//
// Must be called AFTER gat.RegisterHuma (or gat.New(regs...)):
// Register reads the FileDescriptorSet projection of the Gateway's
// services, which only exists once the schema is built.
//
// Stability: experimental
func (srv *Server) Register(mux gat.HandleMux, prefix string) error {
	v := gatx.Of(srv.g)
	if !v.Built {
		return fmt.Errorf("grpcgat: gat.RegisterHuma must be called before Register")
	}
	fds, err := irproto.RenderProtoFilesWith(v.Services, irproto.RenderOptions{Presence: v.ProtoPresence})
	if err != nil {
		return fmt.Errorf("grpcgat: render proto files: %w", err)
	}
	files, err := protodesc.NewFiles(fds)
	if err != nil {
		return fmt.Errorf("grpcgat: build files registry: %w", err)
	}

	// Captured ops and streams by procedure, so two versions that share
	// an OperationID land on their own package's method.
	capturedByOp := make(map[*ir.Operation]*gatx.Op, len(v.Ops))
	for _, c := range v.Ops {
		if c.IROp != nil {
			capturedByOp[c.IROp] = c
		}
	}
	streamsByOp := make(map[*ir.Operation]*gatx.Stream, len(v.Streams))
	for _, st := range v.Streams {
		if st.IROp != nil {
			streamsByOp[st.IROp] = st
		}
	}
	capturedByProc := map[string]*gatx.Op{}
	streamsByProc := map[string]*gatx.Stream{}
	for _, svc := range v.Services {
		if svc.OriginKind != ir.KindOpenAPI {
			continue
		}
		for _, op := range svc.FlatOperations() {
			if c, ok := capturedByOp[op]; ok {
				capturedByProc[protoProcKey(svc, op)] = c
			}
			if st, ok := streamsByOp[op]; ok {
				streamsByProc[protoProcKey(svc, op)] = st
			}
		}
	}

	byo := byoOps(v)

	prefix = strings.TrimRight(prefix, "/")

	files.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		for i := 0; i < fd.Services().Len(); i++ {
			sd := fd.Services().Get(i)
			for j := 0; j < sd.Methods().Len(); j++ {
				md := sd.Methods().Get(j)
				name := string(md.Name())
				procedure := fmt.Sprintf("/%s/%s", sd.FullName(), md.Name())
				if op, ok := byo[string(sd.FullName())+"/"+name]; ok {
					if md.IsStreamingServer() {
						mux.Handle(prefix+procedure, connect.NewServerStreamHandler(
							procedure,
							byoStream(srv, op, md, procedure),
							connect.WithSchema(md),
							connect.WithRequestInitializer(newRequestInitializer(nil, nil)),
							connect.WithCodec(fastProtoCodec{}),
							connect.WithHandlerOptions(jsonCodecs...),
						))
					} else {
						mux.Handle(prefix+procedure, connect.NewUnaryHandler(
							procedure,
							byoUnary(srv, op, md, procedure),
							connect.WithSchema(md),
							connect.WithRequestInitializer(newRequestInitializer(nil, nil)),
							connect.WithCodec(fastProtoCodec{}),
							connect.WithHandlerOptions(jsonCodecs...),
						))
					}
					continue
				}
				if st, ok := streamsByProc[string(sd.FullName())+"/"+name]; ok && md.IsStreamingServer() {
					mux.Handle(prefix+procedure, connect.NewServerStreamHandler(
						procedure,
						connectStream(srv, st, md, procedure),
						connect.WithSchema(md),
						connect.WithRequestInitializer(newRequestInitializer(wireDecoderFor(st.Input, st.IROp, st.Checked || st.Pipelined, md), nil)),
						connect.WithCodec(fastProtoCodec{}),
						connect.WithHandlerOptions(jsonCodecs...),
					))
					continue
				}
				cap, ok := capturedByProc[string(sd.FullName())+"/"+name]
				if !ok {
					continue
				}
				handler := connect.NewUnaryHandler(
					procedure,
					connectUnary(srv, cap, md, procedure),
					connect.WithSchema(md),
					connect.WithRequestInitializer(newRequestInitializer(wireDecoderFor(cap.Input, cap.IROp, cap.Checked || cap.Pipelined, md), argsPlanFor(cap, md))),
					connect.WithCodec(fastProtoCodec{}),
					connect.WithHandlerOptions(jsonCodecs...),
				)
				mux.Handle(prefix+procedure, handler)
			}
		}
		return true
	})

	return nil
}

// argsPlanFor is a fast op's args plan (connect_argsplan.go): its
// request, JSON or binary, decoded straight into args. Or nil.
func argsPlanFor(cap *gatx.Op, md protoreflect.MethodDescriptor) *argsPlan {
	if !cap.Fast || cap.IROp == nil {
		return nil
	}
	return newArgsPlan(md.Input())
}

// wireDecoderFor is the operation's wire fast path into its input, or
// nil. Input checks need the request as args, so a checked operation
// does not take it; a fast one decodes into args instead (argsPlanFor).
func wireDecoderFor(inputType reflect.Type, irOp *ir.Operation, checked bool, md protoreflect.MethodDescriptor) *requestDecoder {
	if checked {
		return nil
	}
	return newRequestDecoder(inputType, irOp, md.Input())
}

// handlerErrorToConnect maps a captured-handler error to a
// connect.Error, its code from ErrorCode. Huma's errors carry their
// HTTP status (GetStatus), which picks the code; an error gat cannot
// classify is Internal.
func handlerErrorToConnect(err error) *connect.Error {
	return connectError(err)
}

// httpStatusToConnectCode maps an HTTP status code to the Connect code
// the gRPC spec uses for that semantic: gat's table (the code its
// GraphQL errors carry in extensions.code), unknown when unclassified.
func httpStatusToConnectCode(status int) connect.Code {
	var c connect.Code
	if err := c.UnmarshalText([]byte(gatx.StatusCodeName(status))); err != nil {
		return connect.CodeUnknown
	}
	return c
}

// connectUnary builds the typed unary handler that bridges
// dynamicpb messages to the captured huma handler.
func connectUnary(srv *Server, cap *gatx.Op, md protoreflect.MethodDescriptor, procedure string) func(context.Context, *connect.Request[wireRequest]) (*connect.Response[wireResult], error) {
	bind := newConnectBinder(cap.Input, cap.IROp, md, cap.Fast)
	call := Call{Procedure: procedure}

	// Plan the response against the operation's types. A nil plan is
	// the normal outcome for anything the walker can't prove it
	// handles identically (custom marshalers, maps, enums); that
	// operation simply keeps the older path.
	outPlan := planResponse(cap, md)

	if outPlan != nil {
		// Ascending field order matches what proto.Marshal emits, which
		// is what the emitter is checked against.
		outPlan.sortFields()
	}

	bodyArg := gatx.BodyArgOf(cap.IROp)
	return func(ctx context.Context, req *connect.Request[wireRequest]) (*connect.Response[wireResult], error) {
		var in any
		var err error
		switch {
		case req.Msg.args != nil:
			// JSON decoded straight to args (connect_json.go).
			inPtr := reflect.New(cap.Input)
			if err := gatx.BindInput(inPtr.Elem(), cap.IROp, req.Msg.args, bodyArg); err != nil {
				return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("bind %s: %w", md.Name(), err))
			}
			in = inPtr.Interface()
		case !cap.Pipelined:
			if in, err = bindRequest(req.Msg, bind); err != nil {
				return nil, err
			}
		}
		if srv.preCall != nil {
			var done func(context.Context)
			ctx, done, err = srv.preCall(withHeaderMetadata(ctx, req.Header()), call)
			if done != nil {
				defer done(ctx)
			}
			if err != nil {
				return nil, connectError(err)
			}
		}
		var args map[string]any
		switch {
		case cap.Pipelined:
			// One decode: huma's pipeline binds the message's args.
			args = messageToPipelineArgs(req.Msg.message())
			ctx = gatx.WithProtoArgs(ctx)
		case cap.Checked && req.Msg.args != nil:
			args = req.Msg.args
		case cap.Checked && cap.Fast:
			args = messageToPipelineArgs(req.Msg.message())
		case cap.Checked:
			args = messageToArgs(req.Msg.message())
		}
		var inbound *http.Request
		if cap.NeedsRequest || cap.Pipelined {
			inbound = connectInboundRequest(req)
		}
		ctx = gatx.NewScope(ctx, inbound)
		out, err := cap.Invoke(ctx, in, args)
		if err != nil {
			return nil, handlerErrorToConnect(err)
		}
		body := wrapResponseValue(gatx.ExtractBody(out))

		if outPlan != nil {
			// Hand over the value, not a message: the codec encodes it.
			return connect.NewResponse(newPlannedResult(md.Output(), outPlan, body)), nil
		}

		respMsg := dynamicpb.NewMessage(md.Output())
		if err := jsonToDynamic(body, respMsg); err != nil {
			return nil, connect.NewError(connect.CodeInternal,
				fmt.Errorf("encode response: %w", err))
		}
		return connect.NewResponse(newBuiltResult(md.Output(), respMsg)), nil
	}
}

// wrapResponseValue puts a list or scalar body under "value". A proto
// method returns a message, so an operation answering with a list or a
// scalar gets a synthesized `{ value }` response message
// (ir.synthResponseMessage). A struct or map body is that message
// already and passes through.
func wrapResponseValue(body any) any {
	v := reflect.ValueOf(body)
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return body
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Invalid, reflect.Struct, reflect.Map:
		return body
	}
	return map[string]any{"value": body}
}

// newConnectBinder returns the request binder for one method: proto
// request message → a fresh *I for the handler. The body arg and the
// field plan are properties of the operation, not the request, so
// they are resolved once here rather than per call.
// fast: bind from the args huma's pipeline would read (messageToPipelineArgs),
// as the fast path does on GraphQL.
func newConnectBinder(inputType reflect.Type, irOp *ir.Operation, md protoreflect.MethodDescriptor, fast bool) func(*dynamicpb.Message) (any, error) {
	toArgs := messageToArgs
	if fast {
		toArgs = messageToPipelineArgs
	}
	bodyArg := gatx.BodyArgOf(irOp)
	inPlan := buildBindPlan(inputType, irOp, bodyArg, md.Input())
	opName := md.Name()
	return func(msg *dynamicpb.Message) (any, error) {
		inPtr := reflect.New(inputType)
		in := inPtr.Elem()
		switch {
		case inPlan != nil:
			// Fast path: proto fields written straight into the input
			// struct through the cached field plan. No intermediate map,
			// and no protojson representations to undo.
			if err := inPlan.bind(in, msg); err != nil {
				return nil, connect.NewError(connect.CodeInvalidArgument,
					fmt.Errorf("bind %s: %w", opName, err))
			}
		case irOp != nil:
			// Walk the message into the args map, then bind by tag. This
			// used to go protojson.Marshal → json.Unmarshal;
			// messageToArgs reproduces that output exactly, pinned
			// against protojson in connect_args_test.go.
			if err := gatx.BindInput(in, irOp, toArgs(msg), bodyArg); err != nil {
				return nil, connect.NewError(connect.CodeInvalidArgument,
					fmt.Errorf("bind %s: %w", opName, err))
			}
		default:
			// Best-effort JSON-into-input for ops never ingested.
			raw, _ := json.Marshal(messageToArgs(msg))
			_ = json.Unmarshal(raw, inPtr.Interface())
		}
		return inPtr.Interface(), nil
	}
}

// jsonToDynamic encodes body as JSON and decodes that into the
// dynamic proto message. The round-trip relies on body being JSON-
// representable, which it always is for huma outputs.
func jsonToDynamic(body any, msg *dynamicpb.Message) error {
	if _, generic := body.(map[string]any); !generic && body != nil {
		// A typed value (a stream event): to its JSON shape first.
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal body: %w", err)
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil {
			return fmt.Errorf("marshal body: %w", err)
		}
	}
	body = shapeForProto(msg.Descriptor(), body)
	b, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal body: %w", err)
	}
	if md := msg.Descriptor(); protocodec.HasBoxes(md) {
		// Nested lists: box each inner list as its proto row message.
		// UseNumber keeps 64-bit integers exact through the detour.
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return fmt.Errorf("marshal body: %w", err)
		}
		if b, err = json.Marshal(protocodec.Box(md, v)); err != nil {
			return fmt.Errorf("marshal body: %w", err)
		}
	}
	opts := protojson.UnmarshalOptions{DiscardUnknown: true}
	if err := opts.Unmarshal(b, msg); err != nil {
		return fmt.Errorf("protojson decode: %w", err)
	}
	return nil
}

// shapeForProto returns v (a JSON value for a message md) with the two
// values protojson reads differently from the op's JSON: an enum value by
// its external name becomes the rendered proto name (prefixed with the
// enum type; protojson would drop it as unknown), and a JSON value in a
// string field (an IR JSON type renders as string) becomes its JSON text.
// Maps and slices are copied, not changed.
func shapeForProto(md protoreflect.MessageDescriptor, v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := make(map[string]any, len(m))
	for k, item := range m {
		fd := md.Fields().ByJSONName(k)
		if fd == nil {
			fd = md.Fields().ByName(protoreflect.Name(k))
		}
		if fd == nil || item == nil {
			out[k] = item
			continue
		}
		out[k] = shapeFieldForProto(fd, item)
	}
	return out
}

func shapeFieldForProto(fd protoreflect.FieldDescriptor, v any) any {
	switch {
	case fd.IsMap():
		m, ok := v.(map[string]any)
		if !ok {
			return v
		}
		out := make(map[string]any, len(m))
		for k, item := range m {
			out[k] = shapeValueForProto(fd.MapValue(), item)
		}
		return out
	case fd.IsList():
		l, ok := v.([]any)
		if !ok {
			return v
		}
		out := make([]any, len(l))
		for i, item := range l {
			out[i] = shapeValueForProto(fd, item)
		}
		return out
	}
	return shapeValueForProto(fd, v)
}

func shapeValueForProto(fd protoreflect.FieldDescriptor, v any) any {
	if v == nil {
		return nil
	}
	switch fd.Kind() {
	case protoreflect.EnumKind:
		if s, ok := v.(string); ok {
			if ev := irproto.EnumValueByExternalName(fd.Enum(), s); ev != nil {
				return string(ev.Name())
			}
		}
	case protoreflect.StringKind:
		if _, ok := v.(string); !ok {
			if b, err := json.Marshal(v); err == nil {
				return string(b)
			}
		}
	case protoreflect.MessageKind, protoreflect.GroupKind:
		inner := fd.Message()
		if irproto.IsListRow(inner) || irproto.IsMapValueBox(inner) {
			// A proto box around one inner list or map; protocodec.Box
			// wraps the value later. Shape what is inside.
			return shapeFieldForProto(inner.Fields().Get(0), v)
		}
		return shapeForProto(inner, v)
	}
	return v
}

// connectInboundRequest gives huma middlewares on a gRPC-ingress call
// the request view they need: the call's headers, peer address, and
// procedure path. Connect does not expose the *http.Request itself.
func connectInboundRequest(req connect.AnyRequest) *http.Request {
	return &http.Request{
		Method:     http.MethodPost,
		URL:        &url.URL{Path: req.Spec().Procedure},
		Header:     req.Header(),
		RemoteAddr: req.Peer().Addr,
	}
}
