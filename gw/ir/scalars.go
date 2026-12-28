package ir

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/IodeSystems/graphql-go/v3"
	"github.com/IodeSystems/graphql-go/v3/language/ast"
)

// maxSafeInteger is JavaScript's Number.MAX_SAFE_INTEGER (2^53 - 1): the largest
// magnitude a JS number holds exactly. At or below it a Long round-trips losslessly
// as a JSON number; above it only a decimal string preserves precision.
const maxSafeInteger = int64(1)<<53 - 1

// newIntNumberScalar is the scalar a TypeRef.ScalarName names: an
// integer emitted as a JSON number, exact within ±maxSafeInteger. It
// accepts a JSON number or a decimal string; a fraction, or a value
// past the range, is refused rather than rounded. Output past the
// range serializes to null (a field error on a non-null field).
func newIntNumberScalar(name string) *graphql.Scalar {
	parse := func(v any) any {
		if n, ok := safeInt(v); ok {
			return n
		}
		return nil
	}
	return graphql.NewScalar(graphql.ScalarConfig{
		Name: name,
		Description: "Integer sent as a JSON number, exact within ±(2^53-1). " +
			"Accepts a JSON number or a decimal string as input.",
		Serialize:  parse,
		ParseValue: parse,
		ParseLiteral: func(v ast.Value) any {
			switch x := v.(type) {
			case *ast.IntValue:
				return parse(x.Value)
			case *ast.StringValue:
				return parse(x.Value)
			}
			return nil
		},
	})
}

// safeInt returns v as an int64 when it is an integer within
// ±maxSafeInteger: a Go integer, an integral float64 (encoding/json's
// number), a json.Number, or a decimal string.
func safeInt(v any) (int64, bool) {
	var n int64
	switch x := v.(type) {
	case int64:
		n = x
	case int:
		n = int64(x)
	case int32:
		n = int64(x)
	case uint32:
		n = int64(x)
	case uint64:
		if x > uint64(maxSafeInteger) {
			return 0, false
		}
		n = int64(x)
	case float64:
		if x != math.Trunc(x) || x > float64(maxSafeInteger) || x < -float64(maxSafeInteger) {
			return 0, false
		}
		n = int64(x)
	case json.Number:
		return safeInt(string(x))
	case string:
		var err error
		if n, err = strconv.ParseInt(x, 10, 64); err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	if n > maxSafeInteger || n < -maxSafeInteger {
		return 0, false
	}
	return n, true
}

// validScalarName reports whether name can name a TypeRef.ScalarName
// scalar: a GraphQL name that is not one of the built-in scalars or
// reserved by introspection.
func validScalarName(name string) bool {
	if name == "" || strings.HasPrefix(name, "__") {
		return false
	}
	switch name {
	case "Int", "Float", "String", "Boolean", "ID", "Long", "JSON":
		return false
	}
	for i, c := range name {
		switch {
		case c == '_', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

// longToInt64 coerces any JSON-decoded scalar form — number or decimal string — to an
// int64. This is the lenient (Jackson-style) input rule: a Long field accepts either
// wire form, so changing how Long is *emitted* never breaks a caller's *input*.
func longToInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	case uint64:
		return int64(x), true
	case float64:
		return int64(x), true
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n, true
		}
		if f, err := x.Float64(); err == nil {
			return int64(f), true
		}
	case string:
		if n, err := strconv.ParseInt(x, 10, 64); err == nil {
			return n, true
		}
		if f, err := strconv.ParseFloat(x, 64); err == nil {
			return int64(f), true
		}
	}
	return 0, false
}

// beyondInt64 returns v as a uint64 when it is an integer above
// math.MaxInt64 a uint64 holds: a Long carries a uint64 field's whole
// range (ScalarUInt64). Checked before longToInt64, whose float fallback
// would turn such a value into a wrong int64.
func beyondInt64(v any) (uint64, bool) {
	var s string
	switch x := v.(type) {
	case uint64:
		return x, x > math.MaxInt64
	case json.Number:
		s = string(x)
	case string:
		s = x
	default:
		return 0, false
	}
	u, err := strconv.ParseUint(s, 10, 64)
	return u, err == nil && u > math.MaxInt64
}

// StandardScalars constructs the Long + JSON scalars used by every IR-rendered GraphQL
// schema with the legacy string Long encoding. Equivalent to StandardScalarsWith(false).
//
// Stability: stable
func StandardScalars() (long *graphql.Scalar, jsonValue *graphql.Scalar) {
	return StandardScalarsWith(false)
}

// StandardScalarsWith constructs the Long + JSON scalars. Per-source IRTypeBuilders share
// these so the final graphql.Schema sees one named instance — graphql-go rejects two
// scalars sharing a Name even when equivalently shaped.
//
// The Long scalar is lenient on input (accepts a JSON number or a decimal string,
// normalized to int64) regardless of longAsNumber. On output:
//   - longAsNumber == false (default): always a decimal string (legacy, precision-safe).
//   - longAsNumber == true: a JSON number when JS-safe (|v| <= 2^53-1), else a decimal
//     string. The wire form is then an honest promise — a number is exact, a string means
//     "too large for a JS number" — so clients type Long as `number | string`.
//
// Stability: stable
func StandardScalarsWith(longAsNumber bool) (long *graphql.Scalar, jsonValue *graphql.Scalar) {
	desc := "64-bit integer encoded as a decimal string to preserve precision past 2^53. " +
		"Accepts a JSON number or a decimal string as input."
	if longAsNumber {
		desc = "64-bit integer. Emitted as a JSON number when JS-safe (|v| <= 2^53-1) or a " +
			"decimal string when larger (to preserve precision) — type `number | string`. " +
			"Accepts either form as input."
	}
	long = graphql.NewScalar(graphql.ScalarConfig{
		Name:        "Long",
		Description: desc,
		Serialize: func(v any) any {
			if u, ok := beyondInt64(v); ok {
				return strconv.FormatUint(u, 10)
			}
			n, ok := longToInt64(v)
			if !ok {
				return nil
			}
			if longAsNumber && n <= maxSafeInteger && n >= -maxSafeInteger {
				return n
			}
			return strconv.FormatInt(n, 10)
		},
		// Normalize every accepted input form to the decimal-string the downstream
		// dispatch already binds to int64 (the stringified-Long contract).
		ParseValue: func(v any) any {
			if u, ok := beyondInt64(v); ok {
				return strconv.FormatUint(u, 10)
			}
			if n, ok := longToInt64(v); ok {
				return strconv.FormatInt(n, 10)
			}
			return nil
		},
		ParseLiteral: func(v ast.Value) any {
			switch x := v.(type) {
			case *ast.IntValue:
				return x.Value
			case *ast.StringValue:
				if u, ok := beyondInt64(x.Value); ok {
					return strconv.FormatUint(u, 10)
				}
				if n, ok := longToInt64(x.Value); ok {
					return strconv.FormatInt(n, 10)
				}
			case *ast.FloatValue:
				if n, ok := longToInt64(x.Value); ok {
					return strconv.FormatInt(n, 10)
				}
			}
			return nil
		},
	})
	jsonValue = graphql.NewScalar(graphql.ScalarConfig{
		Name:         "JSON",
		Description:  "Untyped JSON value (used as a fallback for OpenAPI schemas that can't be mapped exactly).",
		Serialize:    func(v any) any { return v },
		ParseValue:   func(v any) any { return v },
		ParseLiteral: JSONLiteral,
	})
	return long, jsonValue
}

// JSONLiteral converts an inline GraphQL literal for an untyped scalar
// (JSON, or a custom scalar) into the plain Go value a variable of the
// same shape would carry: map[string]any, []any, string, bool, nil,
// int64 (json.Number when outside int64), float64. An enum literal
// becomes its name.
//
// A variable nested inside the literal (`{a: $x}`) cannot be resolved
// here (ParseLiteral receives no variables), so the whole literal
// yields nil and validation reports an invalid value. Pass the whole
// argument as a variable instead.
//
// Stability: experimental
func JSONLiteral(v ast.Value) any {
	out, ok := jsonLiteral(v)
	if !ok {
		return nil
	}
	return out
}

func jsonLiteral(v ast.Value) (any, bool) {
	switch x := v.(type) {
	case *ast.ObjectValue:
		m := make(map[string]any, len(x.Fields))
		for _, f := range x.Fields {
			fv, ok := jsonLiteral(f.Value)
			if !ok {
				return nil, false
			}
			m[f.Name.Value] = fv
		}
		return m, true
	case *ast.ListValue:
		l := make([]any, len(x.Values))
		for i, e := range x.Values {
			ev, ok := jsonLiteral(e)
			if !ok {
				return nil, false
			}
			l[i] = ev
		}
		return l, true
	case *ast.StringValue:
		return x.Value, true
	case *ast.BooleanValue:
		return x.Value, true
	case *ast.IntValue:
		if n, err := strconv.ParseInt(x.Value, 10, 64); err == nil {
			return n, true
		}
		return json.Number(x.Value), true
	case *ast.FloatValue:
		f, err := strconv.ParseFloat(x.Value, 64)
		if err != nil {
			return json.Number(x.Value), true
		}
		return f, true
	case *ast.EnumValue:
		return x.Value, true
	}
	// *ast.Variable, or anything unknown.
	return nil, false
}
