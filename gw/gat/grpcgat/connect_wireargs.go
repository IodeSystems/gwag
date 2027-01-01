package grpcgat

// Decoding a binary (proto) request straight into the args a fast op
// binds from: what decodeJSON does for JSON, for the wire format.
//
// The output must equal messageToPipelineArgs(proto.Unmarshal(data)) for
// every input proto.Unmarshal accepts, and decodeWire must not accept
// what it refuses. proto.Unmarshal's rules, as the walk reproduces them:
// the last value of a singular scalar wins, and a zero leaves a field
// without presence unset (even after a non-zero); a repeated field takes
// packed and unpacked values alike, in order, and is unset when empty; an
// open enum keeps an unknown number. decodeWire reports ok=false, and the
// codec runs proto.Unmarshal, for what it does not reproduce exactly: a
// singular message field sent twice (proto.Unmarshal merges the two), a
// known field with the wrong wire type (proto.Unmarshal keeps it as an
// unknown field), an unknown number of a closed enum, a string that is
// not UTF-8, a field number past the largest valid one, deep nesting,
// and any malformed input, so proto.Unmarshal's
// error is the one the client gets. Unknown fields are skipped, as the
// walk over the message skips them. connect_wireargs_test.go fuzzes the
// two against each other.

import (
	"math"
	"strconv"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// decodeWire returns the args for data, or ok=false where proto.Unmarshal
// decides.
func (p *argsPlan) decodeWire(data []byte) (map[string]any, bool) {
	return p.root.wire(data, 0)
}

// wire decodes one message's bytes as m.
func (m *argsMsg) wire(b []byte, depth int) (map[string]any, bool) {
	if depth > argsMaxDepth || m.byNum == nil {
		return nil, false
	}
	out := make(map[string]any, m.nFields)
	var seen [argsMaxFields / 64]uint64 // singular message fields
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 || !num.IsValid() {
			return nil, false
		}
		b = b[n:]
		var f *argsField
		if int(num) < len(m.byNum) {
			f = m.byNum[num]
		}
		if f == nil {
			n = protowire.ConsumeFieldValue(num, typ, b)
			if n < 0 {
				return nil, false
			}
			b = b[n:]
			continue
		}
		switch {
		case f.msg != nil:
			if typ != protowire.BytesType {
				return nil, false
			}
			v, n := protowire.ConsumeBytes(b)
			if n < 0 {
				return nil, false
			}
			b = b[n:]
			val, ok := f.msg.wireValue(v, depth+1)
			if !ok {
				return nil, false
			}
			if f.list {
				l, _ := out[f.key].([]any)
				out[f.key] = append(l, val)
				continue
			}
			w, bit := f.idx/64, uint64(1)<<(f.idx%64)
			if seen[w]&bit != 0 {
				return nil, false // proto.Unmarshal merges the two
			}
			seen[w] |= bit
			out[f.key] = val
		case f.list && typ == protowire.BytesType && f.kind != protoreflect.StringKind:
			// Packed.
			v, n := protowire.ConsumeBytes(b)
			if n < 0 {
				return nil, false
			}
			b = b[n:]
			l, _ := out[f.key].([]any)
			for len(v) > 0 {
				val, _, n := f.wireScalar(f.packedType(), v)
				if n < 0 {
					return nil, false
				}
				v = v[n:]
				l = append(l, val)
			}
			if len(l) > 0 {
				out[f.key] = l
			}
		default:
			val, zero, n := f.wireScalar(typ, b)
			if n < 0 {
				return nil, false
			}
			b = b[n:]
			switch {
			case f.list:
				l, _ := out[f.key].([]any)
				out[f.key] = append(l, val)
			case zero && !f.presence:
				delete(out, f.key) // proto3 does not set a zero
			default:
				out[f.key] = val
			}
		}
	}
	return out, true
}

// wireValue is a message field's value as pipelineValue renders it.
func (m *argsMsg) wireValue(b []byte, depth int) (any, bool) {
	obj, ok := m.wire(b, depth)
	if !ok {
		return nil, false
	}
	if m.listRow != nil {
		if v, ok := obj[m.listRow.key]; ok {
			return v, true
		}
		return []any{}, true
	}
	return obj, true
}

// packedType is the wire type of one packed element of f.
func (f *argsField) packedType() protowire.Type {
	switch f.kind {
	case protoreflect.Fixed32Kind, protoreflect.Sfixed32Kind, protoreflect.FloatKind:
		return protowire.Fixed32Type
	case protoreflect.Fixed64Kind, protoreflect.Sfixed64Kind, protoreflect.DoubleKind:
		return protowire.Fixed64Type
	}
	return protowire.VarintType
}

// wireScalar reads one scalar of wire type typ as valueToAny /
// pipelineValue render it, whether it is the zero proto3 leaves unset,
// and the bytes it took (<0: proto.Unmarshal decides).
func (f *argsField) wireScalar(typ protowire.Type, b []byte) (v any, zero bool, n int) {
	if typ != f.wireType() {
		return nil, false, -1 // proto.Unmarshal: an unknown field
	}
	switch typ {
	case protowire.VarintType:
		x, n := protowire.ConsumeVarint(b)
		if n < 0 {
			return nil, false, -1
		}
		switch f.kind {
		case protoreflect.BoolKind:
			return x != 0, x == 0, n
		case protoreflect.Int32Kind:
			return float64(int32(x)), int32(x) == 0, n
		case protoreflect.Sint32Kind:
			s := int32(protowire.DecodeZigZag(x & math.MaxUint32))
			return float64(s), s == 0, n
		case protoreflect.Uint32Kind:
			return float64(uint32(x)), uint32(x) == 0, n
		case protoreflect.Int64Kind:
			return strconv.FormatInt(int64(x), 10), x == 0, n
		case protoreflect.Sint64Kind:
			s := protowire.DecodeZigZag(x)
			return strconv.FormatInt(s, 10), s == 0, n
		case protoreflect.Uint64Kind:
			return strconv.FormatUint(x, 10), x == 0, n
		case protoreflect.EnumKind:
			num := protoreflect.EnumNumber(int32(x))
			out, known := f.enumOut[num]
			if !known {
				if f.closed {
					return nil, false, -1 // proto.Unmarshal: an unknown field
				}
				return float64(num), num == 0, n
			}
			return out, num == 0, n
		}
	case protowire.Fixed32Type:
		x, n := protowire.ConsumeFixed32(b)
		if n < 0 {
			return nil, false, -1
		}
		switch f.kind {
		case protoreflect.Fixed32Kind:
			return float64(x), x == 0, n
		case protoreflect.Sfixed32Kind:
			return float64(int32(x)), x == 0, n
		case protoreflect.FloatKind:
			fl := float64(math.Float32frombits(x))
			return fl, x == 0, n
		}
	case protowire.Fixed64Type:
		x, n := protowire.ConsumeFixed64(b)
		if n < 0 {
			return nil, false, -1
		}
		switch f.kind {
		case protoreflect.Fixed64Kind:
			return strconv.FormatUint(x, 10), x == 0, n
		case protoreflect.Sfixed64Kind:
			return strconv.FormatInt(int64(x), 10), x == 0, n
		case protoreflect.DoubleKind:
			return math.Float64frombits(x), x == 0, n
		}
	case protowire.BytesType:
		s, n := protowire.ConsumeBytes(b)
		if n < 0 || !utf8.Valid(s) {
			return nil, false, -1
		}
		return string(s), len(s) == 0, n
	}
	return nil, false, -1
}

// wireType is the wire type of one unpacked value of f.
func (f *argsField) wireType() protowire.Type {
	switch f.kind {
	case protoreflect.StringKind, protoreflect.MessageKind:
		return protowire.BytesType
	}
	return f.packedType()
}
