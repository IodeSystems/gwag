package gat

import (
	"bytes"
	"encoding/json"
	"strconv"
)

// GraphQL variables arrive as JSON, and encoding/json decodes a number
// to float64, which holds an integer exactly only up to 2^53: a Long of
// 9007199254740993 became …992 before any scalar saw it. Variables are
// decoded with UseNumber instead, then each number becomes the float64 it
// always was, except an integer a float64 cannot hold exactly, which
// becomes its int64 (its uint64 above int64). Scalars see what they saw before for every value
// that worked; Long gets the exact value; Int still refuses it as out of
// range.

const maxExactFloatInt = 1 << 53

// decodeVariables decodes a JSON object of GraphQL variables.
func decodeVariables(raw []byte) (map[string]any, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	for k, v := range m {
		m[k] = exactNumbers(v)
	}
	return m, nil
}

// exactNumbers replaces the json.Numbers in v, in place.
func exactNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		s := string(x)
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			if n > maxExactFloatInt || n < -maxExactFloatInt {
				return n
			}
			return float64(n)
		}
		if u, err := strconv.ParseUint(s, 10, 64); err == nil {
			return u // above int64: a uint64's range
		}
		f, _ := strconv.ParseFloat(s, 64)
		return f
	case map[string]any:
		for k, item := range x {
			x[k] = exactNumbers(item)
		}
	case []any:
		for i, item := range x {
			x[i] = exactNumbers(item)
		}
	}
	return v
}

// UnmarshalJSON decodes a Request, its variables by decodeVariables.
func (r *Request) UnmarshalJSON(b []byte) error {
	type plain Request
	var w struct {
		plain
		Variables json.RawMessage `json:"variables"`
	}
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	vars, err := decodeVariables(w.Variables)
	if err != nil {
		return err
	}
	*r = Request(w.plain)
	r.Variables = vars
	return nil
}

// UnmarshalJSON decodes a lenient request: variables may be an object
// or a JSON string holding one.
func (w *lenientRequest) UnmarshalJSON(b []byte) error {
	type plain Request
	var wire struct {
		plain
		Variables json.RawMessage `json:"variables"`
	}
	if err := json.Unmarshal(b, &wire); err != nil {
		return err
	}
	w.Request = Request(wire.plain)
	w.Request.Variables = nil
	raw := bytes.TrimSpace(wire.Variables)
	switch {
	case len(raw) == 0 || bytes.Equal(raw, []byte("null")):
		w.Variables = nil
	case raw[0] == '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		w.Variables = s
	case raw[0] == '{':
		vars, err := decodeVariables(raw)
		if err != nil {
			return err
		}
		w.Variables = vars
	default:
		w.Variables = json.RawMessage(raw) // not an object: request() refuses it
	}
	return nil
}

// UnmarshalJSON decodes a graphql-transport-ws subscribe payload.
func (p *wsSubscribePayload) UnmarshalJSON(b []byte) error {
	type plain wsSubscribePayload
	var w struct {
		plain
		Variables json.RawMessage `json:"variables,omitempty"`
	}
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	vars, err := decodeVariables(w.Variables)
	if err != nil {
		return err
	}
	*p = wsSubscribePayload(w.plain)
	p.Variables = vars
	return nil
}
