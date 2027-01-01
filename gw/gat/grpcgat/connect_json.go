package grpcgat

// Decoding a Connect JSON request straight into the args a fast op binds
// from.
//
// For a fast op (gatx.Op.Fast) the handler binds from, and checks,
// messageToPipelineArgs of the request message. Over the JSON codec that
// message only exists to be walked: protojson fills a dynamicpb message
// field by field (a value per field, boxed to check its type), and the
// walk reads it back into maps. decodeJSON reads the JSON once, by the
// args plan (connect_argsplan.go), into those maps.
//
// The output must equal messageToPipelineArgs(protojson.Unmarshal(data))
// for every input protojson accepts, and decodeJSON must not accept what
// protojson refuses: either mistake hands the handler a plausible input.
// So decodeJSON reports ok=false, and the codec runs protojson, for anything
// it does not reproduce exactly: a number in a form other than a plain
// integer where an integer goes, a float as a string other than NaN and
// the infinities, an enum name the enum lacks (protojson drops it), null
// in a list, an extension name, deep nesting, and any JSON error, so
// protojson's error is the one the client gets. jsontext refuses
// duplicate names and invalid UTF-8, as protojson does. The plan does not
// form for maps, bytes, groups, well-known types or real oneofs; those
// ops keep protojson. connect_json_test.go fuzzes the two against each
// other.

import (
	"bytes"
	"errors"
	"io"
	"math"
	"strconv"
	"sync"

	"encoding/json/jsontext"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// jsonDecoder is a pooled decoder and its reader: a new one per request
// costs more allocations than a small request's whole decode.
type jsonDecoder struct {
	r   bytes.Reader
	dec *jsontext.Decoder
}

var jsonDecoders = sync.Pool{New: func() any {
	jd := &jsonDecoder{}
	jd.dec = jsontext.NewDecoder(&jd.r)
	return jd
}}

// decodeJSON returns the args for data, or ok=false where protojson decides.
func (p *argsPlan) decodeJSON(data []byte) (map[string]any, bool) {
	jd := jsonDecoders.Get().(*jsonDecoder)
	jd.r.Reset(data)
	jd.dec.Reset(&jd.r)
	defer func() {
		jd.r.Reset(nil)
		jd.dec.Reset(&jd.r)
		jsonDecoders.Put(jd)
	}()
	dec := jd.dec
	out, ok := p.root.object(dec, 0)
	if !ok {
		return nil, false
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return out, true
}

// object decodes one JSON object as m.
func (m *argsMsg) object(dec *jsontext.Decoder, depth int) (map[string]any, bool) {
	if depth > argsMaxDepth {
		return nil, false
	}
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
		return nil, false
	}
	out := make(map[string]any, m.nFields)
	var seen [argsMaxFields / 64]uint64
	for {
		if dec.PeekKind() == '}' {
			if _, err := dec.ReadToken(); err != nil {
				return nil, false
			}
			return out, true
		}
		raw, err := dec.ReadValue()
		if err != nil || raw.Kind() != '"' {
			return nil, false
		}
		name, ok := unquoted(raw)
		if !ok {
			return nil, false
		}
		f := m.byName[string(name)]
		if f == nil {
			if len(name) > 1 && name[0] == '[' && name[len(name)-1] == ']' {
				return nil, false // an extension name
			}
			if err := dec.SkipValue(); err != nil {
				return nil, false
			}
			continue
		}
		w, bit := f.idx/64, uint64(1)<<(f.idx%64)
		if seen[w]&bit != 0 {
			return nil, false // protojson: duplicate field
		}
		seen[w] |= bit
		if dec.PeekKind() == 'n' {
			if _, err := dec.ReadValue(); err != nil {
				return nil, false
			}
			continue // null: not set
		}
		switch {
		case f.list:
			l, ok := f.listValue(dec, depth)
			if !ok {
				return nil, false
			}
			if len(l) > 0 {
				out[f.key] = l
			}
		case f.msg != nil:
			v, ok := f.msg.value(dec, depth+1)
			if !ok {
				return nil, false
			}
			out[f.key] = v
		default:
			v, zero, ok := f.scalar(dec)
			if !ok {
				return nil, false
			}
			if zero && !f.presence {
				continue // proto3 does not set a zero
			}
			out[f.key] = v
		}
	}
}

// value is a message field's value as pipelineValue renders it.
func (m *argsMsg) value(dec *jsontext.Decoder, depth int) (any, bool) {
	obj, ok := m.object(dec, depth)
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

func (f *argsField) listValue(dec *jsontext.Decoder, depth int) ([]any, bool) {
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '[' {
		return nil, false
	}
	var out []any
	for {
		switch dec.PeekKind() {
		case ']':
			if _, err := dec.ReadToken(); err != nil {
				return nil, false
			}
			return out, true
		case 'n':
			return nil, false
		}
		var v any
		var ok bool
		if f.msg != nil {
			v, ok = f.msg.value(dec, depth+1)
		} else {
			v, _, ok = f.scalar(dec)
		}
		if !ok {
			return nil, false
		}
		out = append(out, v)
	}
}

// scalar reads one scalar as valueToAny / pipelineValue render it, and
// whether it is the zero proto3 leaves unset.
func (f *argsField) scalar(dec *jsontext.Decoder) (v any, zero, ok bool) {
	raw, err := dec.ReadValue()
	if err != nil {
		return nil, false, false
	}
	k := raw.Kind()
	switch f.kind {
	case protoreflect.BoolKind:
		switch k {
		case 't':
			return true, false, true
		case 'f':
			return false, true, true
		}
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		if n, ok := intLiteral(raw, 32); ok {
			return float64(n), n == 0, true
		}
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		if n, ok := intLiteral(raw, 64); ok {
			return strconv.FormatInt(n, 10), n == 0, true
		}
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		if n, ok := uintLiteral(raw, 32); ok {
			return float64(n), n == 0, true
		}
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		if n, ok := uintLiteral(raw, 64); ok {
			return strconv.FormatUint(n, 10), n == 0, true
		}
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		bits := 64
		if f.kind == protoreflect.FloatKind {
			bits = 32
		}
		var x float64
		switch k {
		case '0':
			n, err := strconv.ParseFloat(string(raw), bits)
			if err != nil {
				return nil, false, false
			}
			x = n
		case '"':
			s, ok := unquoted(raw)
			if !ok {
				return nil, false, false
			}
			switch string(s) {
			case "NaN":
				x = math.NaN()
			case "Infinity":
				x = math.Inf(1)
			case "-Infinity":
				x = math.Inf(-1)
			default:
				return nil, false, false
			}
		default:
			return nil, false, false
		}
		if bits == 32 {
			x = float64(float32(x))
		}
		return x, math.Float64bits(x) == 0, true
	case protoreflect.StringKind:
		if k == '"' {
			s, ok := unquoted(raw)
			if !ok {
				return nil, false, false
			}
			return string(s), len(s) == 0, true
		}
	case protoreflect.EnumKind:
		var num protoreflect.EnumNumber
		switch k {
		case '"':
			s, ok := unquoted(raw)
			if !ok {
				return nil, false, false
			}
			n, known := f.enumByName[string(s)]
			if !known {
				return nil, false, false // protojson drops it
			}
			num = n
		case '0':
			n, ok := intLiteral(raw, 32)
			if !ok {
				return nil, false, false
			}
			num = protoreflect.EnumNumber(n)
		default:
			return nil, false, false
		}
		if out, ok := f.enumOut[num]; ok {
			return out, num == 0, true
		}
		return float64(num), num == 0, true
	}
	return nil, false, false
}

// unquoted is a JSON string's content; it aliases raw unless the string
// has escapes.
func unquoted(raw jsontext.Value) ([]byte, bool) {
	if len(raw) < 2 || raw[0] != '"' {
		return nil, false
	}
	if bytes.IndexByte(raw, '\\') < 0 {
		return raw[1 : len(raw)-1], true
	}
	s, err := jsontext.AppendUnquote(nil, raw)
	return s, err == nil
}

// intLiteral parses a plain integer (-?(0|[1-9][0-9]*)), as a JSON
// number or the content of a JSON string. Anything else (exponents,
// fractions, spaces) is left to protojson.
func intLiteral(raw jsontext.Value, bits int) (int64, bool) {
	s, ok := plainInt(raw, true)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(string(s), 10, bits)
	return n, err == nil
}

func uintLiteral(raw jsontext.Value, bits int) (uint64, bool) {
	s, ok := plainInt(raw, false)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(string(s), 10, bits)
	return n, err == nil
}

func plainInt(raw jsontext.Value, signed bool) ([]byte, bool) {
	s := []byte(raw)
	if raw.Kind() == '"' {
		var ok bool
		if s, ok = unquoted(raw); !ok {
			return nil, false
		}
	} else if raw.Kind() != '0' {
		return nil, false
	}
	d := s
	if signed && len(d) > 0 && d[0] == '-' {
		d = d[1:]
	}
	if len(d) == 0 || len(d) > 1 && d[0] == '0' {
		return nil, false
	}
	for _, c := range d {
		if c < '0' || c > '9' {
			return nil, false
		}
	}
	return s, true
}
