package irproto

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/iodesystems/gwag/v2/gw/ir"
	"github.com/iodesystems/gwag/v2/gw/ir/oas"
	"github.com/iodesystems/gwag/v2/gw/ir/oaskin"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// TestProtoAnnotations_RoundTrip: a proto `@gql` comment is ingested into
// IR, re-emitted into the proto SDL view, and surfaces as a GraphQL
// directive.
func TestProtoAnnotations_RoundTrip(t *testing.T) {
	// Drive through the OpenAPI→proto render path for SourceCodeInfo,
	// reusing the proto egress; ingest is covered by the gat test. Here
	// assert the IR→proto comment emission directly.
	svc := &ir.Service{
		Namespace:   "svc",
		Version:     "v1",
		ServiceName: "S",
		OriginKind:  ir.KindOpenAPI,
		Operations: []*ir.Operation{{
			Name:        "doThing",
			Kind:        ir.OpMutation,
			Annotations: []ir.Annotation{{Name: "hasRole", Args: []ir.AnnotationArg{{Name: "role", Kind: ir.AnnIdent, Value: "ADMIN"}}}},
		}},
	}
	fds, err := RenderProtoFiles([]*ir.Service{svc})
	if err != nil {
		t.Fatalf("RenderProtoFiles: %v", err)
	}
	sci := fds.File[0].GetSourceCodeInfo()
	if sci == nil {
		t.Fatal("no SourceCodeInfo")
	}
	found := false
	for _, loc := range sci.GetLocation() {
		if strings.Contains(loc.GetLeadingComments(), "@gql hasRole(role: ADMIN)") {
			found = true
		}
	}
	if !found {
		t.Errorf("proto comment missing @gql: %+v", sci.GetLocation())
	}
}

// A cross-kind render into a 3.0 document has no Path Item field for
// QUERY or custom methods; they go under x-additional-operations.
// Proto render must accept the same ops.
func TestOpenAPIRender_32MethodsCrossKind(t *testing.T) {
	svc := ir.IngestOpenAPI(loadOpenAPI32(t))
	svc.Namespace, svc.Version = "q", "v1"
	ir.PopulateSchemaIDs(svc)

	if _, err := RenderProtoFiles([]*ir.Service{svc}); err != nil {
		t.Fatalf("RenderProtoFiles: %v", err)
	}

	svc.OriginKind, svc.Origin = ir.KindGraphQL, nil
	doc, err := ir.RenderOpenAPI(svc)
	if err != nil {
		t.Fatalf("RenderOpenAPI: %v", err)
	}
	item := doc.Paths.Value("/things/search")
	if item == nil || item.Get == nil {
		t.Fatalf("GET /things/search missing")
	}
	if item.Query != nil || len(item.AdditionalOperations) != 0 {
		t.Fatalf("3.0 output carries 3.2 fields")
	}
	extra, _ := item.Extensions[xAdditionalOperations].(map[string]*oas.Operation)
	for _, m := range []string{"QUERY", "PURGE", "LINK"} {
		if extra[m] == nil {
			t.Errorf("%s missing from %s: %v", m, xAdditionalOperations, extra)
		}
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := oaskin.Load(b, oaskin.Options{Validate: true}); err != nil {
		t.Fatalf("rendered 3.0 doc invalid: %v", err)
	}
	if !strings.Contains(string(b), `"x-additional-operations":{`) {
		t.Fatalf("marshalled doc lacks extension: %s", b)
	}
}

func TestNestedList_ProtoExport(t *testing.T) {
	fds, err := RenderProtoFiles([]*ir.Service{nestedListService(t)})
	if err != nil {
		t.Fatalf("RenderProtoFiles: %v", err)
	}
	files, err := protodesc.NewFiles(fds)
	if err != nil {
		t.Fatalf("descriptor does not resolve: %v", err)
	}
	var found bool
	files.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		msgs := fd.Messages()
		for i := 0; i < msgs.Len(); i++ {
			if msgs.Get(i).Name() != "Region" {
				continue
			}
			found = true
			cubes := msgs.Get(i).Fields().ByName("cubes")
			// cubes: repeated CubesRow; CubesRow.value: repeated ValueRow;
			// ValueRow.value: repeated int.
			row := cubes.Message()
			if !cubes.IsList() || row == nil || row.Name() != "CubesRow" {
				t.Fatalf("cubes = %v", cubes)
			}
			inner := row.Fields().ByName("value")
			if !inner.IsList() || inner.Message() == nil {
				t.Fatalf("CubesRow.value = %v", inner)
			}
			leaf := inner.Message().Fields().ByName("value")
			if !leaf.IsList() || leaf.Message() != nil {
				t.Fatalf("leaf = %v", leaf)
			}
		}
		return true
	})
	if !found {
		t.Fatal("Region message missing")
	}
}

func TestOpenAPIStream_Renders(t *testing.T) {
	doc, svc := loadStreamSpec(t)
	got, err := ir.RenderOpenAPI(svc)
	if err != nil || got != doc {
		t.Fatalf("RenderOpenAPI is not the source doc: %v", err)
	}
	fds, err := RenderProtoFiles([]*ir.Service{svc})
	if err != nil {
		t.Fatalf("RenderProtoFiles: %v", err)
	}
	streaming := map[string]bool{}
	for _, f := range fds.File {
		for _, s := range f.Service {
			for _, m := range s.Method {
				streaming[m.GetName()] = m.GetServerStreaming()
			}
		}
	}
	for _, name := range []string{"sseJSON", "sseRaw", "jsonl", "ndjson", "seq"} {
		if !streaming[name] {
			t.Errorf("%s: not a server-streaming rpc", name)
		}
	}
	if streaming["both"] {
		t.Errorf("both: rendered server-streaming")
	}
}

// TestOpenAPIRefCarriage: an OpenAPI x-ref extension is captured into
// IR.Ref and re-emitted both as a GraphQL @ref doc line and as a proto
// method leading comment (SourceCodeInfo).
func TestOpenAPIRefCarriage(t *testing.T) {
	doc, err := oaskin.Load([]byte(openapiSpecWithRef), oaskin.Options{})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	svc := ir.IngestOpenAPI(doc)
	svc.Namespace = "pets"
	svc.Version = "v1"
	svc.ServiceName = "PetsService"

	var op *ir.Operation
	for _, o := range svc.Operations {
		if o.Name == "listPets" {
			op = o
		}
	}
	if op == nil {
		t.Fatal("listPets op missing")
	}
	if op.Ref != "server/main.go:listPets" {
		t.Fatalf("op.Ref = %q", op.Ref)
	}

	// GraphQL emit: the served SDL is the runtime schema printed via
	// PrintSchemaSDL.
	sdl := runtimeSDL(t, svc)
	if !strings.Contains(sdl, "@ref server/main.go:listPets") {
		t.Errorf("SDL missing @ref marker\n--- SDL ---\n%s", sdl)
	}

	// Proto emit: leading comment on the synthesized method.
	fds, err := RenderProtoFiles([]*ir.Service{svc})
	if err != nil {
		t.Fatalf("RenderProtoFiles: %v", err)
	}
	sci := fds.File[0].GetSourceCodeInfo()
	if sci == nil {
		t.Fatal("no SourceCodeInfo on rendered proto")
	}
	found := false
	for _, loc := range sci.GetLocation() {
		if strings.Contains(loc.GetLeadingComments(), "@ref server/main.go:listPets") {
			found = true
		}
	}
	if !found {
		t.Errorf("proto SourceCodeInfo missing @ref leading comment: %+v", sci.GetLocation())
	}
}

func TestRenderOpenAPIWith_31Proto(t *testing.T) {
	svc := greeterService()
	out, err := ir.RenderOpenAPIWith(svc, ir.RenderOpenAPIOptions{Version: "3.1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.OpenAPI != ir.OpenAPI31Version {
		t.Fatalf("openapi = %q", out.OpenAPI)
	}
	loadSpec(t, mustJSON(t, out))
}
