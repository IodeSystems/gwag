package grpcgat

import "github.com/iodesystems/gwag/v2/gw/gat/internal/gatx"

// Linking grpcgat in serves gat's {prefix}/schema/proto.
func init() {
	gatx.RenderProto = marshalProto
}
