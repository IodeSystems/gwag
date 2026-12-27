// Package irproto is the proto edge of gw/ir: IngestProto turns a
// proto file descriptor into IR services, RenderProtoFiles renders IR
// services as a FileDescriptorSet, and the helpers name proto
// elements as gwag's gRPC codecs expect. Split from gw/ir so the IR,
// and gat's REST + GraphQL core, link no protobuf.
package irproto
