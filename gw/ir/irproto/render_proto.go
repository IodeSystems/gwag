package irproto

import (
	"fmt"
	"github.com/iodesystems/gwag/v2/gw/ir"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// RenderProtoFiles emits a FileDescriptorSet representing svcs.
// Same-kind round-trip (KindProto Origin present) is byte-stable
// modulo source-code info — the renderer just hands the original
// FileDescriptorProto through. Cross-kind round-trip (Origin from
// OpenAPI / GraphQL or unset) synthesizes a FileDescriptorProto
// from the canonical fields, which is necessarily lossy:
//
//   - field numbers default to 1..N in declaration order; existing
//     ProtoNumber values are honored when set.
//   - OpenAPI parameter location / GraphQL directives drop on the
//     floor.
//   - JSON Schema constraints (pattern, min/max, format) drop —
//     proto has no native equivalent.
//   - Operation HTTP method / path drop unless rendered as a
//     google.api.http annotation (TODO; not implemented in v1).
//
// For svcs that mix origin kinds, each is rendered independently:
// proto-origin services emit one .proto file (the original);
// non-proto services emit one synthesized file each.
//
// Stability: stable
func RenderProtoFiles(svcs []*ir.Service) (*descriptorpb.FileDescriptorSet, error) {
	return RenderProtoFilesWith(svcs, RenderOptions{})
}

// RenderOptions tweaks RenderProtoFilesWith. The zero value renders as
// RenderProtoFiles.
//
// Stability: experimental
type RenderOptions struct {
	// Presence marks every singular scalar and enum field of a
	// synthesized message (a non-proto origin) proto3 `optional`, so a
	// field set to its zero value is told from one not set, as in the
	// JSON it came from. Wire-compatible; generated code changes (Go:
	// a pointer field). A proto-origin file is emitted as written.
	Presence bool
}

// RenderProtoFilesWith is RenderProtoFiles with opts.
//
// Stability: experimental
func RenderProtoFilesWith(svcs []*ir.Service, opts RenderOptions) (*descriptorpb.FileDescriptorSet, error) {
	fds := &descriptorpb.FileDescriptorSet{}
	seen := map[string]bool{} // dedupe by file path

	for _, svc := range svcs {
		fp, err := renderProtoService(svc)
		if err != nil {
			return nil, fmt.Errorf("render %s/%s: %w", svc.Namespace, svc.Version, err)
		}
		if fp == nil {
			continue
		}
		if opts.Presence && !(svc.OriginKind == ir.KindProto && fp == svc.Origin) {
			fp = proto.Clone(fp).(*descriptorpb.FileDescriptorProto)
			for _, m := range fp.MessageType {
				addPresence(m)
			}
		}
		path := fp.GetName()
		if seen[path] {
			continue
		}
		seen[path] = true
		fds.File = append(fds.File, fp)
	}
	return fds, nil
}

// addPresence marks m's singular non-message fields outside a oneof
// proto3 optional, each in its synthetic oneof `_<name>` (after the real
// oneofs, as protoc places them), and does the same for nested messages.
// Map entries are left alone.
func addPresence(m *descriptorpb.DescriptorProto) {
	if m.GetOptions().GetMapEntry() {
		return
	}
	for _, f := range m.Field {
		if f.GetLabel() != descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL ||
			f.GetType() == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE ||
			f.GetType() == descriptorpb.FieldDescriptorProto_TYPE_GROUP ||
			f.OneofIndex != nil {
			continue
		}
		idx := int32(len(m.OneofDecl))
		m.OneofDecl = append(m.OneofDecl, &descriptorpb.OneofDescriptorProto{Name: stringPtr(syntheticOneofName(m, f.GetName()))})
		f.OneofIndex = &idx
		f.Proto3Optional = proto.Bool(true)
	}
	for _, n := range m.NestedType {
		addPresence(n)
	}
}

// syntheticOneofName is protoc's name for an optional field's oneof:
// "_" + the field name, prefixed with more "X" until it is unused.
func syntheticOneofName(m *descriptorpb.DescriptorProto, field string) string {
	name := "_" + field
	for taken(m, name) {
		name = "X" + name
	}
	return name
}

func taken(m *descriptorpb.DescriptorProto, name string) bool {
	for _, f := range m.Field {
		if f.GetName() == name {
			return true
		}
	}
	for _, o := range m.OneofDecl {
		if o.GetName() == name {
			return true
		}
	}
	return false
}

func renderProtoService(svc *ir.Service) (*descriptorpb.FileDescriptorProto, error) {
	if svc.OriginKind == ir.KindProto {
		// Same-kind shortcut: emit the captured source file.
		fp, ok := svc.Origin.(*descriptorpb.FileDescriptorProto)
		if ok && fp != nil {
			return fp, nil
		}
	}
	// Synthesize a FileDescriptorProto from the canonical fields.
	// Proto3 syntax; package name follows the gateway's namespace
	// model (`<namespace>.<version>`) so registries don't collide.
	pkg := svc.Namespace
	if svc.Version != "" {
		pkg = svc.Namespace + "." + svc.Version
	}
	fileName := fmt.Sprintf("%s/%s.proto", svc.Namespace, svc.Version)
	syntax := "proto3"
	fp := &descriptorpb.FileDescriptorProto{
		Name:    &fileName,
		Package: &pkg,
		Syntax:  &syntax,
	}

	// Emit messages + enums for every Type in the service. Ordering:
	// declaration order (we don't track it explicitly; iterate by
	// looking at Operations' references first then the rest).
	for _, t := range svc.SortedTypes() {
		switch t.TypeKind {
		case ir.TypeObject, ir.TypeInput:
			fp.MessageType = append(fp.MessageType, renderProtoMessage(t, pkg))
		case ir.TypeEnum:
			fp.EnumType = append(fp.EnumType, renderProtoEnum(t))
		case ir.TypeUnion:
			// proto3 has no top-level union; a message holding one
			// oneof stands in, so fields and outputs that name the
			// union resolve.
			fp.MessageType = append(fp.MessageType, renderProtoUnion(svc, t, pkg))
		}
		// TypeInterface / TypeScalar drop — proto3 has no direct
		// equivalent.
	}

	// Build one ServiceDescriptorProto with all operations. For
	// non-proto-origin operations (no Origin MethodDescriptor) we
	// synthesize <Op>Request / <Op>Response messages from Args /
	// Output and add them to the file's MessageType. proto3 needs
	// concrete input/output types — we don't import
	// google.protobuf.Empty just to point at it. Service.Groups
	// flattens via FlatOperations so nested namespaces from a
	// GraphQL ingest project to dotted-prefix proto method names.
	flatOps := svc.FlatOperations()
	if len(flatOps) > 0 {
		serviceName := svc.ServiceName
		if serviceName == "" {
			serviceName = "Service"
		}
		sp := &descriptorpb.ServiceDescriptorProto{
			Name: &serviceName,
		}
		for _, op := range flatOps {
			if op.OriginKind == ir.KindProto {
				if mp, ok := op.Origin.(*descriptorpb.MethodDescriptorProto); ok && mp != nil {
					sp.Method = append(sp.Method, mp)
					continue
				}
			}
			reqName := uniqueSynthName(svc, sanitizeProtoIdentifier(op.Name)+"Request")
			fp.MessageType = append(fp.MessageType, synthRequestMessage(reqName, op.Args, pkg))
			fullReq := pkg + "." + reqName

			// Output: when op.Output is a non-repeated Named ref to a
			// type already emitted from svc.Types, point the method
			// at that type directly — proto methods always return a
			// message, so the wrapper synthesised by
			// synthResponseMessage is only needed for primitives /
			// repeated outputs / nil. Avoiding the wrapper also dodges
			// a name collision when an OpenAPI op's inline response
			// schema lands in svc.Types under "<Op>Response" (the
			// natural name the wrapper would otherwise claim).
			fullResp := ""
			if op.Output != nil && !op.OutputRepeated && op.Output.IsNamed() {
				if existing, ok := svc.Types[op.Output.Named]; ok && (existing.TypeKind == ir.TypeObject || existing.TypeKind == ir.TypeInput || existing.TypeKind == ir.TypeUnion) {
					fullResp = pkg + "." + sanitizeProtoIdentifier(localName(op.Output.Named))
				}
			}
			if fullResp == "" {
				respName := uniqueSynthName(svc, sanitizeProtoIdentifier(op.Name)+"Response")
				fp.MessageType = append(fp.MessageType, synthResponseMessage(respName, op.Output, op.OutputRepeated, pkg))
				fullResp = pkg + "." + respName
			}

			fp.Service = append(fp.Service, &descriptorpb.ServiceDescriptorProto{Name: &serviceName, Method: []*descriptorpb.MethodDescriptorProto{}})
			lastSP := fp.Service[len(fp.Service)-1]
			streamServer := op.Kind == ir.OpSubscription
			streamClient := op.StreamingClient
			lastSP.Method = append(lastSP.Method, &descriptorpb.MethodDescriptorProto{
				Name:            stringPtr(op.Name),
				InputType:       stringPtr("." + fullReq),
				OutputType:      stringPtr("." + fullResp),
				ClientStreaming: &streamClient,
				ServerStreaming: &streamServer,
			})
		}
		// Collapse the per-op service-list entries into the canonical
		// single-Service shape: stash methods on sp[0] and drop the
		// rest. (We added one sp per op above so the above
		// append+lastSP shorthand worked without coordinating index;
		// merge here.)
		merged := sp
		for _, extra := range fp.Service {
			merged.Method = append(merged.Method, extra.Method...)
		}
		fp.Service = []*descriptorpb.ServiceDescriptorProto{merged}

		// Attach `@ref` source-of-truth markers as method leading
		// comments so the proto SDL view (protoprint honours
		// SourceCodeInfo) carries the reference. Exactly one method is
		// appended per op above, in flatOps order, so method index ==
		// flatOps index. Path [6,0,2,i] = file.service[0].method[i]
		// (FileDescriptorProto.service=6, ServiceDescriptorProto.method=2).
		var locs []*descriptorpb.SourceCodeInfo_Location
		for i, op := range flatOps {
			lead := ir.ProtoMetaComment(op.Ref, op.Annotations)
			if lead == "" {
				continue
			}
			locs = append(locs, &descriptorpb.SourceCodeInfo_Location{
				Path: []int32{6, 0, 2, int32(i)},
				// Synthesized methods have no real source position;
				// protoprint requires a valid span (3 or 4 ints) and
				// associates the comment by Path. Distinct line per
				// method keeps ordering deterministic.
				Span:            []int32{int32(i), 0, 0},
				LeadingComments: &lead,
			})
		}
		if len(locs) > 0 {
			fp.SourceCodeInfo = &descriptorpb.SourceCodeInfo{Location: locs}
		}
	}

	// renderProtoField defaults Named refs to TYPE_MESSAGE because
	// it can't tell enums from messages from a TypeRef alone. Walk
	// the file once we have the full enum-type list and downgrade
	// MESSAGE → ENUM on any field whose TypeName resolves to a
	// declared enum. Without this, protodesc.NewFiles rejects the
	// FDS with "resolved X, but it is not an message".
	enumNames := map[string]bool{}
	for _, e := range fp.EnumType {
		enumNames[pkg+"."+e.GetName()] = true
	}
	if len(enumNames) > 0 {
		for _, m := range fp.MessageType {
			fixupEnumFields(m, enumNames)
		}
	}
	return fp, nil
}

// fixupEnumFields walks `m` (recursing into nested types) and
// switches any TYPE_MESSAGE field whose TypeName resolves to an
// entry in `enumNames` to TYPE_ENUM. Field numbers / labels are
// preserved.
func fixupEnumFields(m *descriptorpb.DescriptorProto, enumNames map[string]bool) {
	for _, f := range m.Field {
		if f.Type == nil || *f.Type != descriptorpb.FieldDescriptorProto_TYPE_MESSAGE {
			continue
		}
		tn := f.GetTypeName()
		if tn == "" {
			continue
		}
		if enumNames[strings.TrimPrefix(tn, ".")] {
			et := descriptorpb.FieldDescriptorProto_TYPE_ENUM
			f.Type = &et
		}
	}
	for _, nested := range m.NestedType {
		fixupEnumFields(nested, enumNames)
	}
}

// uniqueSynthName returns a name that doesn't collide with anything
// already in svc.Types. Used for the synthesised <Op>Request /
// <Op>Response wrappers — OpenAPI inline schemas occasionally land
// under "<Op>Response" in svc.Types (when the operationId happens
// to be the response type's natural name), and proto descriptor
// loaders reject duplicate message names. The "_Wrap" suffix is
// arbitrary; what matters is that the wrapper is structurally
// addressable but not name-identical to a user-facing type.
func uniqueSynthName(svc *ir.Service, base string) string {
	if _, taken := svc.Types[base]; !taken {
		return base
	}
	candidate := base + "_Wrap"
	for i := 1; ; i++ {
		if _, taken := svc.Types[candidate]; !taken {
			return candidate
		}
		candidate = fmt.Sprintf("%s_Wrap%d", base, i)
	}
}

// synthRequestMessage builds a DescriptorProto whose fields mirror
// the operation's Args. Used when an Operation has no proto Origin
// (OpenAPI / GraphQL ingest); proto3 needs a concrete input message.
func synthRequestMessage(name string, args []*ir.Arg, pkg string) *descriptorpb.DescriptorProto {
	mp := &descriptorpb.DescriptorProto{Name: &name}
	num := int32(0)
	for _, a := range args {
		if !isValidProtoIdentifier(a.Name) {
			continue
		}
		num++
		f := &ir.Field{
			Name:     a.Name,
			Type:     a.Type,
			Repeated: a.Repeated,
			Required: a.Required,
		}
		fd, nested := renderProtoField(f, num, pkg, name)
		mp.Field = append(mp.Field, fd)
		mp.NestedType = append(mp.NestedType, nested...)
	}
	return mp
}

// synthResponseMessage wraps a single Output TypeRef in a
// `<Op>Response` message with one field "value" — an artifact of
// the lossy cross-kind translation since proto methods always
// return a message, never a primitive.
func synthResponseMessage(name string, output *ir.TypeRef, repeated bool, pkg string) *descriptorpb.DescriptorProto {
	mp := &descriptorpb.DescriptorProto{Name: &name}
	if output == nil {
		return mp
	}
	num := int32(1)
	f := &ir.Field{
		Name:     "value",
		Type:     *output,
		Repeated: repeated,
	}
	fd, nested := renderProtoField(f, num, pkg, name)
	mp.Field = append(mp.Field, fd)
	mp.NestedType = append(mp.NestedType, nested...)
	return mp
}

// renderProtoUnion renders a TypeUnion as a message with one oneof,
// `value`, holding a field per object variant:
//
//	message SessionEvent { oneof value { Event event = 1; Snapshot snapshot = 2; } }
//
// Field names are the snake_case variant names. Variants that are not
// objects in svc.Types (proto has no scalar oneof member to point at
// for a non-message variant) are skipped.
func renderProtoUnion(svc *ir.Service, t *ir.Type, pkg string) *descriptorpb.DescriptorProto {
	name := sanitizeProtoIdentifier(localName(t.Name))
	mp := &descriptorpb.DescriptorProto{Name: &name}
	oneof := int32(0)
	seen := map[string]bool{}
	for _, v := range t.Variants {
		vt, ok := svc.Types[v]
		if !ok || (vt.TypeKind != ir.TypeObject && vt.TypeKind != ir.TypeInput) {
			continue
		}
		fieldName := ProtoUnionFieldName(v)
		for base, i := fieldName, 2; seen[fieldName]; i++ {
			fieldName = fmt.Sprintf("%s_%d", base, i)
		}
		seen[fieldName] = true
		f := &ir.Field{Name: fieldName, Type: ir.TypeRef{Named: v}}
		fd, _ := renderProtoField(f, int32(len(mp.Field)+1), pkg, name)
		fd.OneofIndex = &oneof
		mp.Field = append(mp.Field, fd)
	}
	if len(mp.Field) > 0 {
		mp.OneofDecl = []*descriptorpb.OneofDescriptorProto{{Name: stringPtr("value")}}
	}
	return mp
}

// ProtoUnionFieldName is the oneof field name renderProtoUnion gives a
// union variant: the snake_case of its unqualified name
// ("SessionEvent" → "session_event").
//
// Stability: experimental
func ProtoUnionFieldName(variant string) string {
	rs := []rune(sanitizeProtoIdentifier(localName(variant)))
	upper := func(r rune) bool { return r >= 'A' && r <= 'Z' }
	var b strings.Builder
	for i, r := range rs {
		if upper(r) {
			// Break before an upper that starts a word: after a lower
			// or digit ("sessionEvent"), or the last upper of an
			// acronym run ("HTTPInfo" → "http_info").
			if i > 0 && rs[i-1] != '_' && (!upper(rs[i-1]) || (i+1 < len(rs) && !upper(rs[i+1]) && rs[i+1] != '_')) {
				b.WriteByte('_')
			}
			b.WriteRune(r + ('a' - 'A'))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func renderProtoMessage(t *ir.Type, pkg string) *descriptorpb.DescriptorProto {
	if t.OriginKind == ir.KindProto {
		if mp, ok := t.Origin.(*descriptorpb.DescriptorProto); ok && mp != nil {
			return mp
		}
	}
	name := sanitizeProtoIdentifier(localName(t.Name))
	mp := &descriptorpb.DescriptorProto{Name: &name}
	num := int32(0)
	for _, f := range t.Fields {
		// Cross-kind sources can carry field names proto can't
		// express — JSON Schema's `$schema` meta-property, OpenAPI
		// extension keys with `x-`, etc. Skip them here rather
		// than fabricating a sanitized name; the lossy translation
		// is a stripped field, not a renamed one.
		if !isValidProtoIdentifier(f.Name) {
			continue
		}
		num++
		fd, nested := renderProtoField(f, num, pkg, name)
		mp.Field = append(mp.Field, fd)
		// Map fields carry synthesised entry (and wrapper) messages that
		// must live inside the parent, per the proto3 map encoding.
		mp.NestedType = append(mp.NestedType, nested...)
	}
	return mp
}

// isValidProtoIdentifier matches proto3's identifier rules:
// [a-zA-Z_][a-zA-Z0-9_]*. Used to skip JSON-Schema-flavored field
// names like `$schema` that came in via OpenAPI ingest.
func isValidProtoIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !(r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
				return false
			}
			continue
		}
		if !(r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

// sanitizeProtoIdentifier replaces non-identifier characters in s
// with underscores. Used for type names (which can't be skipped —
// dropping the type would orphan refs).
func sanitizeProtoIdentifier(s string) string {
	if isValidProtoIdentifier(s) {
		return s
	}
	out := make([]rune, 0, len(s))
	for i, r := range s {
		ok := r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		if i > 0 {
			ok = ok || (r >= '0' && r <= '9')
		}
		if ok {
			out = append(out, r)
		} else {
			out = append(out, '_')
		}
	}
	if len(out) == 0 || (out[0] >= '0' && out[0] <= '9') {
		out = append([]rune{'_'}, out...)
	}
	return string(out)
}

// ProtoEnumValueName is the descriptor-level name renderProtoEnum gives an IR
// enum value: the enum type, an underscore, then the external value name. Proto
// scopes enum VALUE names to the enclosing package, so two enums sharing a value
// (PENDING on an input status and an output status) would collide as duplicate
// descriptors at files-registry build.
//
// Stability: experimental
func ProtoEnumValueName(enum, value string) string {
	return localName(enum) + "_" + value
}

// EnumValueByExternalName resolves an externally-visible enum value (the
// unprefixed IR/GraphQL/REST spelling, e.g. "ADMIN") against a rendered proto
// enum descriptor, where it is stored prefixed ("Role_ADMIN").
//
// Every non-proto surface speaks the unprefixed name, so any conversion INTO a
// dynamic proto message has to undo the prefix. Looking up the bare name only
// works for proto-origin enums, which keep their descriptor names verbatim —
// hence both spellings are tried.
//
// Stability: experimental
func EnumValueByExternalName(ed protoreflect.EnumDescriptor, name string) protoreflect.EnumValueDescriptor {
	if ed == nil {
		return nil
	}
	if ev := ed.Values().ByName(protoreflect.Name(name)); ev != nil {
		return ev
	}
	return ed.Values().ByName(protoreflect.Name(ProtoEnumValueName(string(ed.Name()), name)))
}

func renderProtoEnum(t *ir.Type) *descriptorpb.EnumDescriptorProto {
	if t.OriginKind == ir.KindProto {
		if ep, ok := t.Origin.(*descriptorpb.EnumDescriptorProto); ok && ep != nil {
			return ep
		}
	}
	name := localName(t.Name)
	ep := &descriptorpb.EnumDescriptorProto{Name: &name}
	for _, ev := range t.Enum {
		num := ev.Number
		// Proto scopes enum *value* names to the enclosing package, so two distinct
		// enums sharing a value (e.g. PENDING on both an input status and an output
		// status) would collide as a duplicate descriptor at files-registry build.
		// Prefix the proto value name with the enum type to disambiguate it. The
		// GraphQL/REST/MCP surfaces render from the IR EnumValue.Name (unprefixed),
		// not this descriptor, so the externally-visible value is unaffected; this
		// name only identifies the value within the internal proto FileDescriptor.
		evp := &descriptorpb.EnumValueDescriptorProto{
			Name:   stringPtr(ProtoEnumValueName(name, ev.Name)),
			Number: &num,
		}
		ep.Value = append(ep.Value, evp)
	}
	return ep
}

// renderProtoField renders one field. A map field additionally
// returns the synthesised `<Field>Entry` message the caller must
// nest inside the parent — proto3 has no standalone map type, so
// `map<K,V> foo` is sugar for `repeated FooEntry foo` plus a nested
// entry message marked `map_entry`.
func renderProtoField(f *ir.Field, defaultNumber int32, pkg, parent string) (*descriptorpb.FieldDescriptorProto, []*descriptorpb.DescriptorProto) {
	num := f.ProtoNumber
	if num == 0 {
		num = defaultNumber
	}
	label := descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL
	if f.Repeated || f.Type.IsMap() {
		label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED
	}
	out := &descriptorpb.FieldDescriptorProto{
		Name:   stringPtr(f.Name),
		Number: &num,
		Label:  &label,
	}
	if f.JSONName != "" && f.JSONName != f.Name {
		out.JsonName = stringPtr(f.JSONName)
	}
	switch {
	case f.Type.IsBuiltin():
		out.Type = scalarToProtoKind(f.Type.Builtin).Enum()
	case f.Type.IsNamed():
		// Synthesize a fully-qualified TypeName. For proto-origin
		// IR the Named field carries the FullName already
		// ("greeter.v1.HelloRequest" — no leading dot). For non-
		// proto origins (OpenAPI components key like "ChannelInfo")
		// we prepend the rendered package so the in-file lookup
		// resolves. We don't know whether Named refers to a
		// message or enum here; default to MESSAGE — protoc
		// resolves both via TypeName, and the IR's Type registry
		// already pre-renders enums under their qualified names so
		// cross-references stay consistent.
		qualified := f.Type.Named
		if pkg != "" && !looksFullyQualified(qualified, pkg) {
			qualified = pkg + "." + qualified
		}
		out.TypeName = stringPtr("." + qualified)
		out.Type = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum()
	case f.Type.IsList():
		// proto has no list of lists: each inner list is boxed in a
		// synthesised `<Field>Row { repeated T value = 1; }`, rendered
		// recursively for deeper nesting. The box is hosted by parent.
		row := protoListRowName(f.Name)
		inner := &ir.Field{Name: "value", Type: f.Type.List.Elem, Repeated: true}
		fd, nested := renderProtoField(inner, 1, pkg, qualifyLocal(row, parent))
		box := &descriptorpb.DescriptorProto{Name: stringPtr(row)}
		box.Field = append(box.Field, fd)
		box.NestedType = append(box.NestedType, nested...)
		out.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
		out.TypeName = stringPtr("." + qualifyNested(row, pkg, parent))
		out.Type = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum()
		return out, []*descriptorpb.DescriptorProto{box}
	case f.Type.IsMap():
		entry, extra := renderProtoMapEntry(f, pkg, parent)
		out.TypeName = stringPtr("." + qualifyNested(entry.GetName(), pkg, parent))
		out.Type = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum()
		return out, append([]*descriptorpb.DescriptorProto{entry}, extra...)
	default:
		// Cross-kind shapes the proto can't represent (unconstrained
		// JSON, oneOf-without-discriminator, etc.) land here.
		// Default to string so the synthesized descriptor at least
		// resolves. Lossy by design — proto3 has no JSON type.
		out.Type = descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()
	}
	return out, nil
}

// renderProtoMapEntry builds the nested `<Field>Entry` message for a
// map field: `key` = 1, `value` = 2, `options.map_entry = true`.
//
// proto3 forbids a map as a map VALUE, so a nested map is boxed in a
// synthesised `<Field>Value` wrapper holding a single field —
// rendered recursively, so nesting depth is arbitrary.
// The wrapper and anything it in turn needs come back as `extra` for
// the parent message to host: a map_entry message is synthetic and
// must not itself carry nested types.
func renderProtoMapEntry(f *ir.Field, pkg, parent string) (entry *descriptorpb.DescriptorProto, extra []*descriptorpb.DescriptorProto) {
	name := protoMapEntryName(f.Name)
	mapEntry := true
	entry = &descriptorpb.DescriptorProto{
		Name:    &name,
		Options: &descriptorpb.MessageOptions{MapEntry: &mapEntry},
	}
	// proto restricts map keys to integral and string types; anything
	// else becomes a string key.
	keyKind := descriptorpb.FieldDescriptorProto_TYPE_STRING
	if f.Type.Map.KeyType.IsBuiltin() {
		if k := scalarToProtoKind(f.Type.Map.KeyType.Builtin); validProtoMapKey(k) {
			keyKind = k
		}
	}
	entry.Field = append(entry.Field, mapEntryField("key", 1, keyKind, ""))

	val := f.Type.Map.ValueType
	switch {
	case val.IsMap():
		// Box the inner map. The wrapper's own field recurses, so
		// map<string, map<string, map<string, T>>> renders correctly.
		wrapper := protoMapValueName(f.Name)
		inner := &ir.Field{Name: "value", Type: val}
		fd, nested := renderProtoField(inner, 1, pkg, qualifyLocal(wrapper, parent))
		box := &descriptorpb.DescriptorProto{Name: stringPtr(wrapper)}
		box.Field = append(box.Field, fd)
		box.NestedType = append(box.NestedType, nested...)
		extra = append(extra, box)
		entry.Field = append(entry.Field,
			mapEntryField("value", 2, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE,
				"."+qualifyNested(wrapper, pkg, parent)))
	case val.IsList():
		// A list as a map value: box it as a list row (see IsListRow).
		wrapper := protoListRowName(f.Name)
		inner := &ir.Field{Name: "value", Type: val.List.Elem, Repeated: true}
		fd, nested := renderProtoField(inner, 1, pkg, qualifyLocal(wrapper, parent))
		box := &descriptorpb.DescriptorProto{Name: stringPtr(wrapper)}
		box.Field = append(box.Field, fd)
		box.NestedType = append(box.NestedType, nested...)
		extra = append(extra, box)
		entry.Field = append(entry.Field,
			mapEntryField("value", 2, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE,
				"."+qualifyNested(wrapper, pkg, parent)))
	case val.IsNamed():
		entry.Field = append(entry.Field,
			mapEntryField("value", 2, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE,
				"."+qualifyTop(val.Named, pkg)))
	case val.IsBuiltin():
		entry.Field = append(entry.Field, mapEntryField("value", 2, scalarToProtoKind(val.Builtin), ""))
	default:
		// An unconstrained value (no builtin, no name, no map). Lossy by
		// design, same as the scalar fallback elsewhere in this file.
		entry.Field = append(entry.Field,
			mapEntryField("value", 2, descriptorpb.FieldDescriptorProto_TYPE_STRING, ""))
	}
	return entry, extra
}

// qualifyLocal joins a nested message name onto its parent scope.
func qualifyLocal(name, parent string) string {
	if parent == "" {
		return name
	}
	return parent + "." + name
}

// qualifyNested fully qualifies a message nested inside `parent`.
func qualifyNested(name, pkg, parent string) string {
	q := qualifyLocal(name, parent)
	return qualifyTop(q, pkg)
}

// qualifyTop prefixes the file package unless the name already carries it.
func qualifyTop(name, pkg string) string {
	if pkg != "" && !looksFullyQualified(name, pkg) {
		return pkg + "." + name
	}
	return name
}

func mapEntryField(name string, num int32, kind descriptorpb.FieldDescriptorProto_Type, typeName string) *descriptorpb.FieldDescriptorProto {
	label := descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL
	f := &descriptorpb.FieldDescriptorProto{
		Name:   stringPtr(name),
		Number: &num,
		Label:  &label,
		Type:   kind.Enum(),
	}
	if typeName != "" {
		f.TypeName = stringPtr(typeName)
	}
	return f
}

func validProtoMapKey(k descriptorpb.FieldDescriptorProto_Type) bool {
	switch k {
	case descriptorpb.FieldDescriptorProto_TYPE_STRING,
		descriptorpb.FieldDescriptorProto_TYPE_INT32,
		descriptorpb.FieldDescriptorProto_TYPE_INT64,
		descriptorpb.FieldDescriptorProto_TYPE_UINT32,
		descriptorpb.FieldDescriptorProto_TYPE_UINT64,
		descriptorpb.FieldDescriptorProto_TYPE_BOOL:
		return true
	}
	return false
}

// protoMapValueName names the wrapper that boxes a map value proto3
// cannot hold directly. `sets` → `SetsValue`.
// protoListRowName names the box for one inner list of a nested list:
// `points` → `PointsRow`.
func protoListRowName(field string) string {
	return strings.TrimSuffix(protoMapEntryName(field), "Entry") + "Row"
}

// IsListRow reports whether md is the box RenderProtoFiles emits for
// one inner list of a nested list: a message nested in another
// message, named `<Field>Row`, whose only field is `repeated value`.
// gRPC ingress unboxes a row to a plain list on the way in and boxes
// a list on the way out. Only messages rendered from a non-proto IR
// carry this meaning; a proto-origin service's own messages are
// never treated as rows.
//
// Stability: experimental
func IsListRow(md protoreflect.MessageDescriptor) bool {
	if md == nil || !strings.HasSuffix(string(md.Name()), "Row") || md.Fields().Len() != 1 {
		return false
	}
	if _, nested := md.Parent().(protoreflect.MessageDescriptor); !nested {
		return false
	}
	f := md.Fields().Get(0)
	return f.Name() == "value" && f.IsList()
}

// IsMapValueBox reports whether md is the box RenderProtoFiles emits
// for an inner map of a map of maps: a message nested in another
// message, named `<Field>Value` (see protoMapValueName), whose only
// field is `map value`. Same ingress contract as IsListRow.
//
// Stability: experimental
func IsMapValueBox(md protoreflect.MessageDescriptor) bool {
	if md == nil || !strings.HasSuffix(string(md.Name()), "Value") || md.Fields().Len() != 1 {
		return false
	}
	if _, nested := md.Parent().(protoreflect.MessageDescriptor); !nested {
		return false
	}
	f := md.Fields().Get(0)
	return f.Name() == "value" && f.IsMap()
}

func protoMapValueName(field string) string {
	return strings.TrimSuffix(protoMapEntryName(field), "Entry") + "Value"
}

// protoMapEntryName mirrors protoc: the field name in UpperCamelCase
// with "Entry" appended. `current` → `CurrentEntry`,
// `output_text` → `OutputTextEntry`.
func protoMapEntryName(field string) string {
	var b strings.Builder
	upper := true
	for _, r := range field {
		if r == '_' {
			upper = true
			continue
		}
		if upper && r >= 'a' && r <= 'z' {
			r = r - 'a' + 'A'
		}
		upper = false
		b.WriteRune(r)
	}
	b.WriteString("Entry")
	return b.String()
}

// looksFullyQualified reports whether `name` already starts with a
// dot-component matching `pkg` (the destination file's package).
// Avoids double-prefixing when the IR's Named was set to
// "<pkg>.<Local>" already (proto-origin paths).
func looksFullyQualified(name, pkg string) bool {
	if pkg == "" {
		return false
	}
	if len(name) < len(pkg)+1 {
		return false
	}
	return name[:len(pkg)] == pkg && name[len(pkg)] == '.'
}

func renderProtoMethod(op *ir.Operation, pkg string) *descriptorpb.MethodDescriptorProto {
	if op.OriginKind == ir.KindProto {
		if mp, ok := op.Origin.(*descriptorpb.MethodDescriptorProto); ok && mp != nil {
			return mp
		}
	}
	// Synthesize input + output messages from Args/Output. v1: skip
	// — non-proto origins don't have a real proto type story until
	// the bench needs it.
	in := "google.protobuf.Empty"
	outName := "google.protobuf.Empty"
	streamServer := op.Kind == ir.OpSubscription
	streamClient := op.StreamingClient
	mp := &descriptorpb.MethodDescriptorProto{
		Name:            stringPtr(op.Name),
		InputType:       stringPtr("." + in),
		OutputType:      stringPtr("." + outName),
		ClientStreaming: &streamClient,
		ServerStreaming: &streamServer,
	}
	return mp
}

// localName extracts the unqualified message / enum name from a
// dotted FullName. "greeter.v1.HelloRequest" → "HelloRequest".
func localName(fullName string) string {
	for i := len(fullName) - 1; i >= 0; i-- {
		if fullName[i] == '.' {
			return fullName[i+1:]
		}
	}
	return fullName
}

func stringPtr(s string) *string { return &s }

func scalarToProtoKind(s ir.ScalarKind) descriptorpb.FieldDescriptorProto_Type {
	switch s {
	case ir.ScalarBool:
		return descriptorpb.FieldDescriptorProto_TYPE_BOOL
	case ir.ScalarString, ir.ScalarTimestamp, ir.ScalarID:
		return descriptorpb.FieldDescriptorProto_TYPE_STRING
	case ir.ScalarBytes:
		return descriptorpb.FieldDescriptorProto_TYPE_BYTES
	case ir.ScalarInt32:
		return descriptorpb.FieldDescriptorProto_TYPE_INT32
	case ir.ScalarUInt32:
		return descriptorpb.FieldDescriptorProto_TYPE_UINT32
	case ir.ScalarInt64:
		return descriptorpb.FieldDescriptorProto_TYPE_INT64
	case ir.ScalarUInt64:
		return descriptorpb.FieldDescriptorProto_TYPE_UINT64
	case ir.ScalarFloat:
		return descriptorpb.FieldDescriptorProto_TYPE_FLOAT
	case ir.ScalarDouble:
		return descriptorpb.FieldDescriptorProto_TYPE_DOUBLE
	}
	return descriptorpb.FieldDescriptorProto_TYPE_STRING
}
