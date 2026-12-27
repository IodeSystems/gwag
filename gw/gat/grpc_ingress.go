package gat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/iodesystems/gwag/v2/gw/internal/protocodec"
	"github.com/iodesystems/gwag/v2/gw/ir"
	"github.com/iodesystems/gwag/v2/gw/ir/irproto"
)

// HandleMux is the minimal mux surface RegisterGRPC writes to. Stdlib
// *http.ServeMux satisfies it; chi/gorilla/etc. do too.
//
// Stability: stable
type HandleMux interface {
	Handle(pattern string, handler http.Handler)
}

// RegisterGRPC mounts a connect-go handler per captured operation on
// mux, under prefix. Each operation becomes available at the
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
// Must be called AFTER RegisterHuma — RegisterGRPC reads the
// FileDescriptorSet projection of g.services, which only exists
// once the schema is built.
//
// Stability: stable
func RegisterGRPC(mux HandleMux, g *Gateway, prefix string) error {
	if !g.built {
		return fmt.Errorf("gat: RegisterHuma must be called before RegisterGRPC")
	}
	fds, err := irproto.RenderProtoFiles(g.services)
	if err != nil {
		return fmt.Errorf("gat: render proto files: %w", err)
	}
	files, err := protodesc.NewFiles(fds)
	if err != nil {
		return fmt.Errorf("gat: build files registry: %w", err)
	}

	// Captured ops and streams by procedure, so two versions that share
	// an OperationID land on their own package's method.
	capturedByOp := make(map[*ir.Operation]*capturedOp, len(g.captured))
	for _, c := range g.captured {
		if c.irOp != nil {
			capturedByOp[c.irOp] = c
		}
	}
	streamsByOp := make(map[*ir.Operation]*streamOp, len(g.subs))
	for _, st := range g.subs {
		if st.irOp != nil {
			streamsByOp[st.irOp] = st
		}
	}
	capturedByProc := map[string]*capturedOp{}
	streamsByProc := map[string]*streamOp{}
	for _, svc := range g.services {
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

	byo := g.byoOps()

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
							byoStream(g, op, md, procedure),
							connect.WithSchema(md),
							connect.WithRequestInitializer(newRequestInitializer(nil)),
							connect.WithCodec(fastProtoCodec{}),
						))
					} else {
						mux.Handle(prefix+procedure, connect.NewUnaryHandler(
							procedure,
							byoUnary(g, op, md, procedure),
							connect.WithSchema(md),
							connect.WithRequestInitializer(newRequestInitializer(nil)),
							connect.WithCodec(fastProtoCodec{}),
						))
					}
					continue
				}
				if st, ok := streamsByProc[string(sd.FullName())+"/"+name]; ok && md.IsStreamingServer() {
					mux.Handle(prefix+procedure, connect.NewServerStreamHandler(
						procedure,
						connectStream(g, st, md, procedure),
						connect.WithSchema(md),
						connect.WithRequestInitializer(newRequestInitializer(wireDecoderFor(st.inputType, st.irOp, st.check, md))),
						connect.WithCodec(fastProtoCodec{}),
					))
					continue
				}
				cap, ok := capturedByProc[string(sd.FullName())+"/"+name]
				if !ok {
					continue
				}
				handler := connect.NewUnaryHandler(
					procedure,
					connectUnary(g, cap, md, procedure),
					connect.WithSchema(md),
					connect.WithRequestInitializer(newRequestInitializer(wireDecoderFor(cap.inputType, cap.irOp, cap.check, md))),
					connect.WithCodec(fastProtoCodec{}),
				)
				mux.Handle(prefix+procedure, handler)
			}
		}
		return true
	})

	return nil
}

// wireDecoderFor is the operation's wire fast path, or nil. Input
// checks need the request as args, which only the dynamicpb message
// gives, so a checked operation keeps that path.
func wireDecoderFor(inputType reflect.Type, irOp *ir.Operation, check *inputCheck, md protoreflect.MethodDescriptor) *requestDecoder {
	if check != nil {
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
// the gRPC spec uses for that semantic. The mapping mirrors the
// table in https://connectrpc.com/docs/protocol#error-codes (inverse
// direction). Anything we can't classify falls back to CodeUnknown so
// the caller can still tell something went wrong without misleading
// them into a more specific failure mode.
func httpStatusToConnectCode(status int) connect.Code {
	switch status {
	case http.StatusBadRequest: // 400
		return connect.CodeInvalidArgument
	case http.StatusUnauthorized: // 401
		return connect.CodeUnauthenticated
	case http.StatusForbidden: // 403
		return connect.CodePermissionDenied
	case http.StatusNotFound: // 404
		return connect.CodeNotFound
	case http.StatusConflict: // 409
		return connect.CodeAlreadyExists
	case http.StatusGone: // 410
		return connect.CodeNotFound
	case http.StatusPreconditionFailed: // 412
		return connect.CodeFailedPrecondition
	case http.StatusRequestEntityTooLarge: // 413
		return connect.CodeResourceExhausted
	case http.StatusTooManyRequests: // 429
		return connect.CodeResourceExhausted
	case http.StatusNotImplemented: // 501
		return connect.CodeUnimplemented
	case http.StatusBadGateway, http.StatusGatewayTimeout: // 502, 504
		return connect.CodeUnavailable
	case http.StatusServiceUnavailable: // 503
		return connect.CodeUnavailable
	}
	if status >= 500 {
		return connect.CodeInternal
	}
	if status >= 400 {
		return connect.CodeInvalidArgument
	}
	return connect.CodeUnknown
}

// connectUnary builds the typed unary handler that bridges
// dynamicpb messages to the captured huma handler.
func connectUnary(g *Gateway, cap *capturedOp, md protoreflect.MethodDescriptor, procedure string) func(context.Context, *connect.Request[wireRequest]) (*connect.Response[wireResult], error) {
	bind := newConnectBinder(cap.inputType, cap.irOp, md)
	call := GRPCCall{Procedure: procedure}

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

	return func(ctx context.Context, req *connect.Request[wireRequest]) (*connect.Response[wireResult], error) {
		in, err := bindRequest(req.Msg, bind)
		if err != nil {
			return nil, err
		}
		if g.preCall != nil {
			var done func(context.Context)
			ctx, done, err = g.preCall(withHeaderMetadata(ctx, req.Header()), call)
			if done != nil {
				defer done(ctx)
			}
			if err != nil {
				return nil, connectError(err)
			}
		}
		var args map[string]any
		if cap.check != nil {
			args = messageToArgs(req.Msg.message())
		}
		var inbound *http.Request
		if cap.needsRequest {
			inbound = connectInboundRequest(req)
		}
		ctx, _ = newScope(ctx, inbound, false)
		out, err := cap.invoke(ctx, in, args)
		if err != nil {
			return nil, handlerErrorToConnect(err)
		}
		body := wrapResponseValue(extractBody(out))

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
func newConnectBinder(inputType reflect.Type, irOp *ir.Operation, md protoreflect.MethodDescriptor) func(*dynamicpb.Message) (any, error) {
	bodyArg := bodyArgOf(irOp)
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
			if err := bindInput(in, irOp, messageToArgs(msg), bodyArg); err != nil {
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
