package irproto

import (
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/iodesystems/gwag/v2/gw/ir"

	greeterv1 "github.com/iodesystems/gwag/v2/examples/multi/gen/greeter/v1"
)

// Pins RenderOptions.Presence: a synthesized message's singular scalar
// and enum fields get proto3 optional (a registry builds from it), lists,
// maps and message fields do not, the default render is unchanged, and
// a proto-origin file is emitted as written.
func TestRenderPresence(t *testing.T) {
	doc := loadOpenAPI(t)
	svc := ir.IngestOpenAPI(doc)
	svc.Namespace, svc.Version, svc.ServiceName = "petstore", "v1", "PetstoreService"

	plain, err := RenderProtoFiles([]*ir.Service{svc})
	if err != nil {
		t.Fatal(err)
	}
	withP, err := RenderProtoFilesWith([]*ir.Service{svc}, RenderOptions{Presence: true})
	if err != nil {
		t.Fatal(err)
	}
	again, _ := RenderProtoFiles([]*ir.Service{svc})
	if !proto.Equal(plain, again) {
		t.Fatal("RenderProtoFilesWith changed what RenderProtoFiles renders")
	}
	files, err := protodesc.NewFiles(withP)
	if err != nil {
		t.Fatalf("registry from presence render: %v", err)
	}
	var optional, plainScalars int
	files.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		for i := 0; i < fd.Messages().Len(); i++ {
			walkPresence(t, fd.Messages().Get(i), &optional, &plainScalars)
		}
		return true
	})
	if optional == 0 {
		t.Fatal("no field got proto3 optional")
	}
	if plainScalars != 0 {
		t.Errorf("%d singular scalar fields without presence", plainScalars)
	}

	pr := IngestProto(greeterv1.File_greeter_proto)[0]
	pr.Namespace, pr.Version = "greeter", "v1"
	a, _ := RenderProtoFiles([]*ir.Service{pr})
	b, _ := RenderProtoFilesWith([]*ir.Service{pr}, RenderOptions{Presence: true})
	if !proto.Equal(a, b) {
		t.Error("Presence changed a proto-origin file")
	}
}

func walkPresence(t *testing.T, md protoreflect.MessageDescriptor, optional, plain *int) {
	if md.IsMapEntry() {
		return
	}
	for i := 0; i < md.Fields().Len(); i++ {
		f := md.Fields().Get(i)
		switch {
		case f.IsList() || f.IsMap() || f.Kind() == protoreflect.MessageKind:
			if f.HasOptionalKeyword() {
				t.Errorf("%s: optional on a list, map or message", f.FullName())
			}
		case f.ContainingOneof() != nil && !f.ContainingOneof().IsSynthetic():
		case f.HasOptionalKeyword():
			*optional++
		default:
			*plain++
		}
	}
	for i := 0; i < md.Messages().Len(); i++ {
		walkPresence(t, md.Messages().Get(i), optional, plain)
	}
}
