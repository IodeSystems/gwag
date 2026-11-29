package gateway

import (
	"encoding/json"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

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
