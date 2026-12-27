package irproto

import (
	"github.com/iodesystems/gwag/v2/gw/ir"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// ProtoEnumValueGraphQLName is the GraphQL name of a proto enum value:
// its descriptor name, rewritten as GraphQLEnumValueNames does over the
// enum's values when the name is not a GraphQL enum name (a proto value
// named true, false or null).
//
// Stability: experimental
func ProtoEnumValueGraphQLName(ev protoreflect.EnumValueDescriptor) string {
	name := string(ev.Name())
	if ir.IsGraphQLEnumValueName(name) {
		return name
	}
	vals := ev.Parent().(protoreflect.EnumDescriptor).Values()
	names := make([]string, vals.Len())
	for i := range names {
		names[i] = string(vals.Get(i).Name())
	}
	return ir.GraphQLEnumValueNames(names)[ev.Index()]
}
