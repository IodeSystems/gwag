package grpcgat

// The args plan: how a fast op's request message reads into the args it
// binds from, for the two codecs that decode straight into them.
//
// For a fast op (gatx.Op.Fast) the handler binds from, and checks,
// messageToPipelineArgs of the request message. That message only exists
// to be walked: protojson or proto.Unmarshal fills a dynamicpb message
// field by field, and the walk reads it back into maps. argsPlan reads
// the request once, by the message descriptor, into those maps: JSON in
// connect_json.go, the binary wire format in connect_wireargs.go. Each
// must equal messageToPipelineArgs of what its codec decodes, and accept
// nothing its codec refuses; anything it does not reproduce exactly it
// leaves to the codec. The plan does not form for maps, bytes, groups,
// well-known types, real oneofs or extensions.

import (
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/iodesystems/gwag/v2/gw/ir/irproto"
)

// argsMaxDepth bounds nesting; past it protojson or proto.Unmarshal
// decides (their limits are far deeper, so they accept what this
// declines).
const argsMaxDepth = 64

// argsMaxFields bounds the fields of one message: seen is a bitset.
const argsMaxFields = 256

// argsMaxNumber bounds the field numbers the wire walk indexes.
const argsMaxNumber = 1024

type argsPlan struct {
	root *argsMsg
}

type argsMsg struct {
	byName map[string]*argsField
	// byNum is indexed by field number, up to argsMaxNumber; nil when a
	// number is past it (the wire walk declines the message).
	byNum []*argsField
	// listRow: the message is a list row (irproto.IsListRow); its value
	// is its one list field's, as pipelineValue reads it.
	listRow *argsField
	nFields int
}

type argsField struct {
	idx      int
	key      string // output key, as pipelineMap names it
	kind     protoreflect.Kind
	list     bool
	presence bool // a zero is kept (fd.HasPresence)
	msg      *argsMsg

	// closed: a closed (proto2) enum, whose unknown numbers
	// proto.Unmarshal keeps as unknown fields, not values.
	closed     bool
	enumByName map[string]protoreflect.EnumNumber
	enumOut    map[protoreflect.EnumNumber]string
}

// newArgsPlan plans md, or returns nil when md has a shape decode does
// not reproduce.
func newArgsPlan(md protoreflect.MessageDescriptor) *argsPlan {
	root := planArgsMsg(md, map[protoreflect.FullName]*argsMsg{})
	if root == nil || root.listRow != nil {
		return nil
	}
	return &argsPlan{root: root}
}

func planArgsMsg(md protoreflect.MessageDescriptor, seen map[protoreflect.FullName]*argsMsg) *argsMsg {
	if m, ok := seen[md.FullName()]; ok {
		return m
	}
	if strings.HasPrefix(string(md.FullName()), "google.protobuf.") || irproto.IsMapValueBox(md) {
		return nil
	}
	fields := md.Fields()
	if fields.Len() > argsMaxFields {
		return nil
	}
	for i := range md.Oneofs().Len() {
		if !md.Oneofs().Get(i).IsSynthetic() {
			return nil
		}
	}
	m := &argsMsg{byName: make(map[string]*argsField, 2*fields.Len()), nFields: fields.Len()}
	seen[md.FullName()] = m
	plans := make([]*argsField, fields.Len())
	for i := range fields.Len() {
		fd := fields.Get(i)
		if fd.IsMap() || fd.IsExtension() {
			return nil
		}
		f := &argsField{idx: i, key: string(fd.Name()), kind: fd.Kind(), list: fd.IsList(), presence: fd.HasPresence()}
		if fd.HasJSONName() {
			f.key = fd.JSONName()
		}
		switch fd.Kind() {
		case protoreflect.BytesKind, protoreflect.GroupKind:
			return nil
		case protoreflect.MessageKind:
			if f.msg = planArgsMsg(fd.Message(), seen); f.msg == nil {
				return nil
			}
		case protoreflect.EnumKind:
			ed := fd.Enum()
			if strings.HasPrefix(string(ed.FullName()), "google.protobuf.") {
				return nil
			}
			f.closed = ed.IsClosed()
			f.enumByName = map[string]protoreflect.EnumNumber{}
			f.enumOut = map[protoreflect.EnumNumber]string{}
			for j := range ed.Values().Len() {
				ev := ed.Values().Get(j)
				f.enumByName[string(ev.Name())] = ev.Number()
				if _, dup := f.enumOut[ev.Number()]; dup {
					continue // an alias: ByNumber gives the first
				}
				out := string(ev.Name())
				if ext, ok := strings.CutPrefix(out, string(ed.Name())+"_"); ok {
					out = ext
				}
				f.enumOut[ev.Number()] = out
			}
		}
		plans[i] = f
	}
	// As protojson looks a name up: the JSON name, then the proto name.
	for i, f := range plans {
		m.byName[string(fields.Get(i).Name())] = f
	}
	for i, f := range plans {
		m.byName[fields.Get(i).JSONName()] = f
	}
	if irproto.IsListRow(md) {
		m.listRow = plans[0]
	}
	maxNum := protoreflect.FieldNumber(0)
	for i := range fields.Len() {
		maxNum = max(maxNum, fields.Get(i).Number())
	}
	if maxNum <= argsMaxNumber {
		m.byNum = make([]*argsField, maxNum+1)
		for i, f := range plans {
			m.byNum[fields.Get(i).Number()] = f
		}
	}
	return m
}
