package gat

import (
	"context"
	"net/http"

	"github.com/iodesystems/gwag/v2/gw/gat/internal/gatx"
	"github.com/iodesystems/gwag/v2/gw/ir"
)

// The view gw/gat/grpcgat reads of a Gateway, through gatx.
func init() {
	gatx.Of = func(g any) *gatx.View { return g.(*Gateway).view() }
	gatx.NewScope = func(ctx context.Context, inbound *http.Request) context.Context {
		ctx, _ = newScope(ctx, inbound, false)
		return ctx
	}
	gatx.BindInput = bindInput
	gatx.BodyArgOf = bodyArgOf
	gatx.Collect = collect
	gatx.FieldByPath = fieldByPath
	gatx.ExtractBody = extractBody
	gatx.StatusCodeName = statusCodeName
}

func (g *Gateway) view() *gatx.View {
	v := &gatx.View{
		Built:         g.built,
		ProtoPresence: g.protoPresence,
		Services:      g.services,
		Dispatcher:    func(id ir.SchemaID) ir.Dispatcher { return g.registry.Get(id) },
	}
	for _, c := range g.captured {
		v.Ops = append(v.Ops, &gatx.Op{
			IROp:         c.irOp,
			Input:        c.inputType,
			Output:       c.outputType,
			Checked:      c.check != nil,
			NeedsRequest: c.needsRequest,
			Invoke:       c.invoke,
			Pipelined:    c.pipeline != nil && !c.fastGRPC,
			Fast:         c.pipeline != nil && c.fastGRPC,
		})
	}
	for _, s := range g.subs {
		s := s
		v.Streams = append(v.Streams, &gatx.Stream{
			IROp:    s.irOp,
			Input:   s.inputType,
			Checked: s.check != nil,
			Union:   s.union,
			EventSchema: func(x any) (string, error) {
				e, err := s.eventFor(x)
				return e.schema, err
			},
			Run:       s.run,
			Pipelined: s.pipeline != nil,
		})
	}
	return v
}
