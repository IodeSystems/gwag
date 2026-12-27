package irproto

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/iodesystems/gwag/v2/gw/ir"

	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// proto3 has no standalone map type: `map<K,V> foo` is sugar for a nested
// `FooEntry` message marked map_entry plus `repeated FooEntry foo`. Before this
// was rendered, a map field emitted no type at all and protocompile failed with
// `invalid name reference: ""` — a hard startup failure rather than the lossy
// degradation every other unrepresentable shape gets.
func mustEntry(e *descriptorpb.DescriptorProto, _ []*descriptorpb.DescriptorProto) *descriptorpb.DescriptorProto {
	return e
}

func mapField(name string, val ir.TypeRef) *ir.Field {
	return &ir.Field{Name: name, Type: ir.TypeRef{Map: &ir.MapType{
		KeyType: ir.TypeRef{Builtin: ir.ScalarString}, ValueType: val}}}
}

func TestRenderProtoFieldEmitsMapEntry(t *testing.T) {
	f := mapField("current", ir.TypeRef{Builtin: ir.ScalarString})
	fd, nested := renderProtoField(f, 3, "kgraph.v1", "RenderResponse")
	var entry *descriptorpb.DescriptorProto
	if len(nested) > 0 {
		entry = nested[0]
	}

	if entry == nil {
		t.Fatal("a map field must produce a nested entry message")
	}
	if fd.GetType() != descriptorpb.FieldDescriptorProto_TYPE_MESSAGE {
		t.Fatalf("map field must be a message, got %v", fd.GetType())
	}
	if fd.GetLabel() != descriptorpb.FieldDescriptorProto_LABEL_REPEATED {
		t.Fatalf("map field must be repeated, got %v", fd.GetLabel())
	}
	if got, want := fd.GetTypeName(), ".kgraph.v1.RenderResponse.CurrentEntry"; got != want {
		t.Fatalf("type name: got %q want %q", got, want)
	}
	if !entry.GetOptions().GetMapEntry() {
		t.Fatal("entry message must set map_entry")
	}
	if len(entry.Field) != 2 {
		t.Fatalf("entry needs key and value, got %d fields", len(entry.Field))
	}
	k, v := entry.Field[0], entry.Field[1]
	if k.GetName() != "key" || k.GetNumber() != 1 || k.GetType() != descriptorpb.FieldDescriptorProto_TYPE_STRING {
		t.Fatalf("key field wrong: %v", k)
	}
	if v.GetName() != "value" || v.GetNumber() != 2 || v.GetType() != descriptorpb.FieldDescriptorProto_TYPE_STRING {
		t.Fatalf("value field wrong: %v", v)
	}
}

// The regression that motivated this: no arm of renderProtoField may return a
// field with no type. That is what protocompile rejects.
func TestRenderProtoFieldNeverEmitsUntypedField(t *testing.T) {
	cases := map[string]*ir.Field{
		"map of string":  mapField("m", ir.TypeRef{Builtin: ir.ScalarString}),
		"map of message": mapField("m", ir.TypeRef{Named: "Thing"}),
		"map of map": {Name: "m", Type: ir.TypeRef{Map: &ir.MapType{
			KeyType: ir.TypeRef{Builtin: ir.ScalarString},
			ValueType: ir.TypeRef{Map: &ir.MapType{
				KeyType: ir.TypeRef{Builtin: ir.ScalarString}, ValueType: ir.TypeRef{Builtin: ir.ScalarString}}}}}},
		"builtin": {Name: "s", Type: ir.TypeRef{Builtin: ir.ScalarString}},
		"named":   {Name: "n", Type: ir.TypeRef{Named: "Thing"}},
		"unknown": {Name: "u", Type: ir.TypeRef{}},
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			fd, _ := renderProtoField(f, 1, "pkg.v1", "Parent")
			if fd.Type == nil {
				t.Fatalf("field %q has no type — protocompile rejects this as an invalid name reference", f.Name)
			}
			if fd.GetType() == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE && fd.GetTypeName() == "" {
				t.Fatalf("field %q is a message with no type name", f.Name)
			}
		})
	}
}

func TestRenderProtoMapEntryValueKinds(t *testing.T) {
	named := mustEntry(renderProtoMapEntry(mapField("m", ir.TypeRef{Named: "Thing"}), "pkg.v1", "P"))
	v := named.Field[1]
	if v.GetType() != descriptorpb.FieldDescriptorProto_TYPE_MESSAGE {
		t.Fatalf("message value: got %v", v.GetType())
	}
	if got, want := v.GetTypeName(), ".pkg.v1.Thing"; got != want {
		t.Fatalf("message value type name: got %q want %q", got, want)
	}
	// Already-qualified names must not be double-prefixed.
	q := mustEntry(renderProtoMapEntry(mapField("m", ir.TypeRef{Named: "pkg.v1.Thing"}), "pkg.v1", "P"))
	if got, want := q.Field[1].GetTypeName(), ".pkg.v1.Thing"; got != want {
		t.Fatalf("qualified value type name: got %q want %q", got, want)
	}
	num := mustEntry(renderProtoMapEntry(mapField("m", ir.TypeRef{Builtin: ir.ScalarInt32}), "pkg.v1", "P"))
	if num.Field[1].GetType() != scalarToProtoKind(ir.ScalarInt32) {
		t.Fatalf("int value: got %v", num.Field[1].GetType())
	}
}

// proto restricts map keys to integral and string types.
func TestRenderProtoMapEntryKeyFallsBackToString(t *testing.T) {
	f := &ir.Field{Name: "m", Type: ir.TypeRef{Map: &ir.MapType{
		KeyType:   ir.TypeRef{Builtin: ir.ScalarFloat},
		ValueType: ir.TypeRef{Builtin: ir.ScalarString}}}}
	if k := mustEntry(renderProtoMapEntry(f, "pkg.v1", "P")).Field[0]; k.GetType() != descriptorpb.FieldDescriptorProto_TYPE_STRING {
		t.Fatalf("a non-integral key must degrade to string, got %v", k.GetType())
	}
	f.Type.Map.KeyType = ir.TypeRef{Builtin: ir.ScalarInt32}
	if k := mustEntry(renderProtoMapEntry(f, "pkg.v1", "P")).Field[0]; k.GetType() != scalarToProtoKind(ir.ScalarInt32) {
		t.Fatalf("an integral key must be preserved, got %v", k.GetType())
	}
}

func TestProtoMapEntryName(t *testing.T) {
	for in, want := range map[string]string{
		"current":     "CurrentEntry",
		"output_text": "OutputTextEntry",
		"Current":     "CurrentEntry",
		"a":           "AEntry",
	} {
		if got := protoMapEntryName(in); got != want {
			t.Errorf("protoMapEntryName(%q) = %q, want %q", in, got, want)
		}
	}
}

// The entry must be nested inside the message that owns the field, or the
// qualified type name does not resolve.
func TestMessageNestsItsMapEntries(t *testing.T) {
	ty := &ir.Type{Name: "RenderResponse", Fields: []*ir.Field{
		{Name: "prompt", Type: ir.TypeRef{Builtin: ir.ScalarString}},
		mapField("current", ir.TypeRef{Builtin: ir.ScalarString}),
	}}
	mp := renderProtoMessage(ty, "kgraph.v1")
	if len(mp.NestedType) != 1 || mp.NestedType[0].GetName() != "CurrentEntry" {
		t.Fatalf("entry not nested in the parent: %v", mp.NestedType)
	}
	var mapFd *descriptorpb.FieldDescriptorProto
	for _, f := range mp.Field {
		if f.GetName() == "current" {
			mapFd = f
		}
	}
	if mapFd == nil {
		t.Fatal("map field missing from the message")
	}
	if !strings.HasSuffix(mapFd.GetTypeName(), ".RenderResponse.CurrentEntry") {
		t.Fatalf("field must point at the nested entry, got %q", mapFd.GetTypeName())
	}
}

// proto3 cannot hold a map as a map value, so nesting is expressed by boxing
// each inner map in a wrapper message. This must work to arbitrary depth.
func TestArbitrarilyNestedMaps(t *testing.T) {
	str := ir.TypeRef{Builtin: ir.ScalarString}
	nest := func(depth int) ir.TypeRef {
		ref := str
		for range depth {
			ref = ir.TypeRef{Map: &ir.MapType{KeyType: str, ValueType: ref}}
		}
		return ref
	}
	for _, depth := range []int{1, 2, 3, 5} {
		t.Run(fmt.Sprintf("depth-%d", depth), func(t *testing.T) {
			ty := &ir.Type{Name: "Root", Fields: []*ir.Field{{Name: "deep", Type: nest(depth)}}}
			mp := renderProtoMessage(ty, "pkg.v1")
			assertResolvable(t, mp, "pkg.v1", map[string]bool{})

			// One entry per level, and one wrapper per level below the top.
			entries, wrappers := countKinds(mp)
			if entries != depth {
				t.Errorf("depth %d: want %d map entries, got %d", depth, depth, entries)
			}
			if want := depth - 1; wrappers != want {
				t.Errorf("depth %d: want %d wrappers, got %d", depth, want, wrappers)
			}
		})
	}
}

func TestNestedMapOfMessages(t *testing.T) {
	str := ir.TypeRef{Builtin: ir.ScalarString}
	inner := ir.TypeRef{Map: &ir.MapType{KeyType: str, ValueType: ir.TypeRef{Named: "Thing"}}}
	ty := &ir.Type{Name: "Root", Fields: []*ir.Field{
		{Name: "by_group", Type: ir.TypeRef{Map: &ir.MapType{KeyType: str, ValueType: inner}}}}}
	mp := renderProtoMessage(ty, "pkg.v1")
	assertResolvable(t, mp, "pkg.v1", map[string]bool{"pkg.v1.Thing": true})
}

// countKinds counts map_entry messages and wrapper messages, recursively.
func countKinds(mp *descriptorpb.DescriptorProto) (entries, wrappers int) {
	for _, n := range mp.NestedType {
		if n.GetOptions().GetMapEntry() {
			entries++
		} else {
			wrappers++
		}
		e, w := countKinds(n)
		entries += e
		wrappers += w
	}
	return
}

// assertResolvable walks every field and checks that each message-typed field
// names something that actually exists — the class of defect protocompile
// reports as `invalid name reference`.
func assertResolvable(t *testing.T, mp *descriptorpb.DescriptorProto, scope string, external map[string]bool) {
	t.Helper()
	declared := map[string]bool{}
	var collect func(m *descriptorpb.DescriptorProto, prefix string)
	collect = func(m *descriptorpb.DescriptorProto, prefix string) {
		full := prefix + "." + m.GetName()
		declared[full] = true
		for _, n := range m.NestedType {
			collect(n, full)
		}
	}
	collect(mp, scope)

	var check func(m *descriptorpb.DescriptorProto)
	check = func(m *descriptorpb.DescriptorProto) {
		for _, f := range m.Field {
			if f.Type == nil {
				t.Fatalf("field %q has no type", f.GetName())
			}
			if f.GetType() != descriptorpb.FieldDescriptorProto_TYPE_MESSAGE {
				continue
			}
			ref := strings.TrimPrefix(f.GetTypeName(), ".")
			if ref == "" {
				t.Fatalf("field %q is a message with an empty type name", f.GetName())
			}
			if !declared[ref] && !external[ref] {
				t.Fatalf("field %q references %q, which is not declared (declared: %v)",
					f.GetName(), ref, keysOf(declared))
			}
		}
		for _, n := range m.NestedType {
			check(n)
		}
	}
	check(mp)
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Proto scopes enum VALUE names to the enclosing package, so two enums that
// share a value name would collide as duplicate descriptors at files-registry
// build. renderProtoEnum prefixes the descriptor spelling to prevent that; every
// other surface keeps the bare name, and EnumValueByExternalName bridges them.
func TestProtoEnumValueNamesArePrefixedToAvoidCollision(t *testing.T) {
	in := &ir.Type{Name: "InputStatus", Enum: []ir.EnumValue{{Name: "PENDING"}, {Name: "DONE", Number: 1}}}
	out := &ir.Type{Name: "OutputStatus", Enum: []ir.EnumValue{{Name: "PENDING"}, {Name: "FAILED", Number: 1}}}

	seen := map[string]bool{}
	for _, ty := range []*ir.Type{in, out} {
		for _, ev := range renderProtoEnum(ty).Value {
			if seen[ev.GetName()] {
				t.Fatalf("duplicate enum value name %q across two enums", ev.GetName())
			}
			seen[ev.GetName()] = true
		}
	}
	if !seen["InputStatus_PENDING"] || !seen["OutputStatus_PENDING"] {
		t.Fatalf("expected both prefixed spellings, got %v", keysOf(seen))
	}
}

// A proto-origin enum keeps its descriptor names verbatim, so the bridge has to
// accept the bare spelling too — not only the prefixed one.
func TestEnumValueByExternalNameHandlesBothSpellings(t *testing.T) {
	rendered := buildEnumDescriptor(t, "Role", map[string]int32{"Role_ADMIN": 0, "Role_MEMBER": 1})
	if ev := EnumValueByExternalName(rendered, "ADMIN"); ev == nil || ev.Number() != 0 {
		t.Fatalf("prefixed descriptor: external name ADMIN must resolve, got %v", ev)
	}
	verbatim := buildEnumDescriptor(t, "Role", map[string]int32{"ADMIN": 0, "MEMBER": 1})
	if ev := EnumValueByExternalName(verbatim, "ADMIN"); ev == nil || ev.Number() != 0 {
		t.Fatalf("verbatim descriptor: ADMIN must resolve, got %v", ev)
	}
	if ev := EnumValueByExternalName(rendered, "NOPE"); ev != nil {
		t.Fatalf("an unknown value must not resolve, got %v", ev.Name())
	}
	if ev := EnumValueByExternalName(nil, "ADMIN"); ev != nil {
		t.Fatal("a nil descriptor must not resolve")
	}
}

func buildEnumDescriptor(t *testing.T, name string, values map[string]int32) protoreflect.EnumDescriptor {
	t.Helper()
	ep := &descriptorpb.EnumDescriptorProto{Name: stringPtr(name)}
	names := make([]string, 0, len(values))
	for n := range values {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		num := values[n]
		ep.Value = append(ep.Value, &descriptorpb.EnumValueDescriptorProto{Name: stringPtr(n), Number: &num})
	}
	fd := &descriptorpb.FileDescriptorProto{
		Name:     stringPtr("enumtest.proto"),
		Package:  stringPtr("enumtest.v1"),
		Syntax:   stringPtr("proto3"),
		EnumType: []*descriptorpb.EnumDescriptorProto{ep},
	}
	files, err := protodesc.NewFiles(&descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{fd}})
	if err != nil {
		t.Fatalf("build descriptor: %v", err)
	}
	f, err := files.FindFileByPath("enumtest.proto")
	if err != nil {
		t.Fatalf("find file: %v", err)
	}
	return f.Enums().Get(0)
}
