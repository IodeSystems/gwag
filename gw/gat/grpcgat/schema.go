package grpcgat

import (
	"github.com/iodesystems/gwag/v2/gw/ir"
	"github.com/iodesystems/gwag/v2/gw/ir/irproto"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

// deprecateProtoFile returns a copy of fp with the deprecated option
// on the file, its services and their methods. Proto options carry no
// reason.
func deprecateProtoFile(fp *descriptorpb.FileDescriptorProto) *descriptorpb.FileDescriptorProto {
	fp = proto.Clone(fp).(*descriptorpb.FileDescriptorProto)
	if fp.Options == nil {
		fp.Options = &descriptorpb.FileOptions{}
	}
	fp.Options.Deprecated = proto.Bool(true)
	for _, sd := range fp.Service {
		if sd.Options == nil {
			sd.Options = &descriptorpb.ServiceOptions{}
		}
		sd.Options.Deprecated = proto.Bool(true)
		for _, md := range sd.Method {
			if md.Options == nil {
				md.Options = &descriptorpb.MethodOptions{}
			}
			md.Options.Deprecated = proto.Bool(true)
		}
	}
	return fp
}

// renderProto renders services as a FileDescriptorSet, deprecated
// ones (deps) with the deprecated option. Same files, order and
// dedupe as irproto.RenderProtoFiles(services).
func renderProto(services []*ir.Service, deps map[*ir.Service]string, presence bool) (*descriptorpb.FileDescriptorSet, error) {
	opts := irproto.RenderOptions{Presence: presence}
	if len(deps) == 0 {
		return irproto.RenderProtoFilesWith(services, opts)
	}
	fds := &descriptorpb.FileDescriptorSet{}
	seen := map[string]bool{}
	for _, svc := range services {
		one, err := irproto.RenderProtoFilesWith([]*ir.Service{svc}, opts)
		if err != nil {
			return nil, err
		}
		for _, fp := range one.File {
			if seen[fp.GetName()] {
				continue
			}
			seen[fp.GetName()] = true
			if deps[svc] != "" {
				fp = deprecateProtoFile(fp)
			}
			fds.File = append(fds.File, fp)
		}
	}
	return fds, nil
}

// marshalProto renders services as the binary FileDescriptorSet of
// {prefix}/schema/proto; installed as gatx.RenderProto.
func marshalProto(services []*ir.Service, deps map[*ir.Service]string, presence bool) ([]byte, error) {
	fds, err := renderProto(services, deps, presence)
	if err != nil {
		return nil, err
	}
	return proto.MarshalOptions{Deterministic: true}.Marshal(fds)
}
