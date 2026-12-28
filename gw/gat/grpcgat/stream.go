package grpcgat

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	"github.com/iodesystems/gwag/v2/gw/gat/internal/gatx"
	"github.com/iodesystems/gwag/v2/gw/ir/irproto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

// connectStream builds the gRPC server-stream handler for a streamOp.
// The run is synchronous here, so the middleware chain wraps the whole
// stream, as it does over REST.
func connectStream(srv *Server, s *gatx.Stream, md protoreflect.MethodDescriptor, procedure string) func(context.Context, *connect.Request[wireRequest], *connect.ServerStream[dynamicpb.Message]) error {
	bind := newConnectBinder(s.Input, s.IROp, md, false)
	out := md.Output()
	call := Call{Procedure: procedure, Streaming: true}
	return func(ctx context.Context, req *connect.Request[wireRequest], stream *connect.ServerStream[dynamicpb.Message]) error {
		var in any
		var err error
		if !s.Pipelined {
			if in, err = bindRequest(req.Msg, bind); err != nil {
				return err
			}
		}
		if srv.preCall != nil {
			var done func(context.Context)
			ctx, done, err = srv.preCall(withHeaderMetadata(ctx, req.Header()), call)
			if done != nil {
				defer done(ctx)
			}
			if err != nil {
				return connectError(err)
			}
		}
		ctx = gatx.NewScope(ctx, connectInboundRequest(req))
		var args map[string]any
		switch {
		case s.Pipelined:
			args = messageToPipelineArgs(req.Msg.message())
			ctx = gatx.WithProtoArgs(ctx)
		case s.Checked:
			args = messageToArgs(req.Msg.message())
		}
		started := false
		emit := func(v any) error {
			body := v
			if s.Union != "" {
				schema, err := s.EventSchema(v)
				if err != nil {
					return err
				}
				// The union renders as a oneof message; select the
				// member for this event's type.
				body = map[string]any{irproto.ProtoUnionFieldName(schema): v}
			}
			msg := dynamicpb.NewMessage(out)
			if err := jsonToDynamic(body, msg); err != nil {
				return err
			}
			return stream.Send(msg)
		}
		err = s.Run(ctx, in, args, func() { started = true }, emit)
		if err == nil || (started && errors.Is(err, context.Canceled)) {
			return nil
		}
		return handlerErrorToConnect(err)
	}
}
