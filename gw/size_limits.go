package gateway

import (
	"encoding/json"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Size limits on the registration path. Each one is either a setting
// or refused before anything is written, with an error that names the
// size and the limit:
//
//   - gRPC control plane message: gRPC's default receive limit is
//     4 MiB. ControlPlaneServerOptions sets WithControlPlaneMaxMessageBytes
//     (default 64 MiB) on the server that hosts ControlPlane; gRPC
//     refuses a larger message with ResourceExhausted naming both
//     sizes, and the registration clients do not retry it.
//   - Each binding's schema (proto source and imports, OpenAPI spec,
//     GraphQL introspection the gateway fetched): at most the same
//     limit (checkSchemaSizes), whichever entry point registered it.
//   - NATS max_payload (1 MiB by default): below cluster feature level
//     3 a registry value carries its schema and must fit in one
//     message (checkRegistryValueSizes). From level 3 schemas go to
//     the gwag-slot-schemas object store in chunks, and registry
//     values and slot log entries are small.

// DefaultControlPlaneMaxMessageBytes is the default of
// WithControlPlaneMaxMessageBytes.
//
// Stability: experimental
const DefaultControlPlaneMaxMessageBytes = 64 << 20

// WithControlPlaneMaxMessageBytes sets the largest control plane
// message (a Register with its schemas) and the largest schema of one
// binding. The gRPC server that hosts ControlPlane takes it through
// ControlPlaneServerOptions. n <= 0 keeps the default
// (DefaultControlPlaneMaxMessageBytes).
//
// Stability: experimental
func WithControlPlaneMaxMessageBytes(n int) Option {
	return func(cfg *config) { cfg.controlPlaneMaxMsg = n }
}

// ControlPlaneMaxMessageBytes is the limit WithControlPlaneMaxMessageBytes set.
//
// Stability: experimental
func (g *Gateway) ControlPlaneMaxMessageBytes() int {
	if n := g.cfg.controlPlaneMaxMsg; n > 0 {
		return n
	}
	return DefaultControlPlaneMaxMessageBytes
}

// ControlPlaneServerOptions returns the options for the gRPC server
// that hosts ControlPlane: receive and send limits of
// ControlPlaneMaxMessageBytes instead of gRPC's 4 MiB.
//
// Stability: experimental
func (g *Gateway) ControlPlaneServerOptions() []grpc.ServerOption {
	n := g.ControlPlaneMaxMessageBytes()
	return []grpc.ServerOption{grpc.MaxRecvMsgSize(n), grpc.MaxSendMsgSize(n)}
}

// schemaSize is the size of a binding's schema bytes.
func (p *preparedBinding) schemaSize() int {
	n := len(p.protoSource) + len(p.openAPISpec) + len(p.graphqlIntrospection)
	for k, v := range p.protoImports {
		n += len(k) + len(v)
	}
	return n
}

// checkSchemaSizes refuses a binding whose schema is larger than
// ControlPlaneMaxMessageBytes.
func (g *Gateway) checkSchemaSizes(prep []preparedBinding) error {
	limit := g.ControlPlaneMaxMessageBytes()
	for i := range prep {
		if n := prep[i].schemaSize(); n > limit {
			return status.Error(codes.InvalidArgument, fmt.Sprintf(
				"controlplane: %s/%s: schema is %d bytes, above the limit of %d bytes (WithControlPlaneMaxMessageBytes, --control-plane-max-msg-bytes)",
				prep[i].namespace, prep[i].version, n, limit))
		}
	}
	return nil
}

// checkRegistryValueSizes refuses, before anything is written, a
// binding whose registry value would not fit in one NATS message.
// Below levelSlotLog the value carries the schema; the server refuses
// a message above its max_payload with an error that names neither
// the schema nor the limit.
func (g *Gateway) checkRegistryValueSizes(prep []preparedBinding) error {
	if g.cfg.cluster == nil || g.cfg.cluster.Conn == nil {
		return nil
	}
	limit := g.cfg.cluster.Conn.MaxPayload()
	if limit <= 0 {
		return nil
	}
	for i := range prep {
		p := &prep[i]
		v := registryValue{Namespace: p.namespace, Version: p.version, Hash: p.hash[:]}
		blobOfPrepared(p).fill(&v)
		raw, _ := json.Marshal(v)
		if n := int64(len(raw)) + 4096; n > limit {
			return status.Errorf(codes.InvalidArgument,
				"controlplane: %s/%s: the registry value would be about %d bytes, above the NATS max_payload of %d bytes. Below cluster feature level %d the registry value carries the schema; run gwag ctl cluster finalize once every node runs this version (schemas then go to the %s object store, without this limit)",
				p.namespace, p.version, n, limit, levelSlotLog, slotSchemasBucket)
		}
	}
	return nil
}
