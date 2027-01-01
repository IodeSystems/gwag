package grpcgat

import (
	"context"
	"io"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/bufbuild/protocompile"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

// wireSeeds: binary requests to jsonTestProto's Req, built from its
// JSON seeds (proto.Marshal of what protojson decodes) plus the shapes
// only the wire has.
func wireSeeds(t testing.TB, md protoreflect.MessageDescriptor) [][]byte {
	var out [][]byte
	for _, s := range jsonSeeds {
		msg := dynamicpb.NewMessage(md)
		if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal([]byte(s), msg); err != nil {
			continue
		}
		b, err := proto.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	tag := func(b []byte, n protowire.Number, typ protowire.Type) []byte { return protowire.AppendTag(b, n, typ) }
	varint := func(n protowire.Number, v uint64) []byte {
		return protowire.AppendVarint(tag(nil, n, protowire.VarintType), v)
	}
	bytesF := func(n protowire.Number, v []byte) []byte {
		return protowire.AppendBytes(tag(nil, n, protowire.BytesType), v)
	}
	cat := func(parts ...[]byte) []byte {
		var b []byte
		for _, p := range parts {
			b = append(b, p...)
		}
		return b
	}
	packed := func(n protowire.Number, vs ...uint64) []byte {
		var p []byte
		for _, v := range vs {
			p = protowire.AppendVarint(p, v)
		}
		return bytesF(n, p)
	}
	fixed64 := func(n protowire.Number, v uint64) []byte {
		return protowire.AppendFixed64(tag(nil, n, protowire.Fixed64Type), v)
	}
	fixed32 := func(n protowire.Number, v uint32) []byte {
		return protowire.AppendFixed32(tag(nil, n, protowire.Fixed32Type), v)
	}
	node := bytesF(1, []byte("x"))
	out = append(out,
		nil,
		cat(varint(2, 5), varint(2, 0)),                     // last wins: a zero unsets
		cat(varint(13, 5), varint(13, 0)),                   // presence keeps the zero
		cat(varint(2, math.MaxUint64)),                      // int32 -1 as ten bytes
		cat(varint(2, 1<<40|3)),                             // int32 truncates
		cat(varint(4, 1<<33|7)),                             // uint32 truncates
		cat(varint(6, 1<<33|3)),                             // sint32 truncates
		cat(varint(10, 2)),                                  // bool from 2
		cat(varint(11, 9)),                                  // open enum: unknown number kept
		cat(varint(11, math.MaxUint64)),                     // enum -1
		cat(varint(20, 1), packed(20, 2, 9), varint(20, 0)), // packed and unpacked
		cat(packed(19)),                                     // empty packed
		cat(packed(19, 1), packed(19, 2)),
		cat(bytesF(18, nil), bytesF(18, []byte("b"))),
		cat(bytesF(21, node), bytesF(21, nil)), // a message twice: merged
		cat(bytesF(22, node), bytesF(22, nil), bytesF(22, node)),
		cat(bytesF(23, packed(1, 1, 2)), bytesF(23, nil)),
		cat(bytesF(21, bytesF(2, bytesF(2, node)))),
		cat(bytesF(1, []byte{0xff})),                            // not UTF-8
		cat(varint(1, 3)),                                       // wrong wire type
		cat(fixed64(2, 1)),                                      // wrong wire type
		cat(fixed64(9, math.Float64bits(math.Copysign(0, -1)))), // -0 is set
		cat(fixed64(9, math.Float64bits(math.NaN()))),
		cat(fixed32(8, math.Float32bits(1.5))),
		cat(fixed64(7, math.MaxUint64)),
		cat(varint(99, 1), bytesF(98, []byte("zz")), fixed32(97, 1), varint(1000, 1)), // unknown fields
		tag(nil, 99, protowire.StartGroupType),                                        // a group left open
		cat(tag(nil, 99, protowire.StartGroupType), varint(1, 1), tag(nil, 99, protowire.EndGroupType)),
		tag(nil, 0, protowire.VarintType),
		[]byte{0x80},
		cat(bytesF(1, []byte("x"))[:3]),
		cat(varint(3, 1<<63), varint(5, math.MaxUint64), varint(24, 0)),
	)
	return out
}

func TestWireArgsMatchUnmarshal(t *testing.T) {
	md := jsonTestDesc(t)
	p := newArgsPlan(md)
	if p == nil {
		t.Fatal("no args plan for the test message")
	}
	seeds := wireSeeds(t, md)
	decoded := 0
	for _, b := range seeds {
		if checkWireArgs(t, p, md, b) {
			decoded++
		}
	}
	if decoded < len(seeds)/2 {
		t.Errorf("the plan decoded %d of %d seeds", decoded, len(seeds))
	}
}

func FuzzWireArgs(f *testing.F) {
	md := jsonTestDesc(f)
	p := newArgsPlan(md)
	for _, b := range wireSeeds(f, md) {
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		checkWireArgs(t, p, md, data)
	})
}

// checkWireArgs compares the plan with proto.Unmarshal and
// messageToPipelineArgs on data; it reports whether the plan decoded it.
func checkWireArgs(t *testing.T, p *argsPlan, md protoreflect.MessageDescriptor, data []byte) bool {
	t.Helper()
	got, ok := p.decodeWire(data)
	if !ok {
		return false
	}
	msg := dynamicpb.NewMessage(md)
	if err := (proto.UnmarshalOptions{AllowPartial: true}).Unmarshal(data, msg); err != nil {
		t.Errorf("%x: the plan accepts what proto.Unmarshal refuses (%v): %v", data, err, got)
		return true
	}
	want := messageToPipelineArgs(msg)
	if !reflect.DeepEqual(nanSafe(got), nanSafe(want)) {
		t.Errorf("%x:\n  plan:  %#v\n  proto: %#v", data, got, want)
	}
	return true
}

// A closed (proto2) enum keeps an unknown number as an unknown field:
// the plan leaves that to proto.Unmarshal.
func TestWireArgsClosedEnum(t *testing.T) {
	c := protocompile.Compiler{Resolver: &protocompile.SourceResolver{
		Accessor: func(p string) (io.ReadCloser, error) {
			if p == "closed.proto" {
				return io.NopCloser(strings.NewReader(`syntax = "proto2";
package closedtest.v1;
enum E { E_a = 1; E_b = 2; }
message M { optional E e = 1; repeated E es = 2; }
`)), nil
			}
			return nil, os.ErrNotExist
		},
	}}
	files, err := c.Compile(context.Background(), "closed.proto")
	if err != nil {
		t.Fatal(err)
	}
	md := files[0].Messages().ByName("M")
	p := newArgsPlan(md)
	if p == nil {
		t.Fatal("no args plan")
	}
	known := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 2)
	unknown := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 7)
	unknownList := protowire.AppendVarint(protowire.AppendTag(nil, 2, protowire.VarintType), 7)
	if !checkWireArgs(t, p, md, known) {
		t.Error("a known value of a closed enum was left to proto.Unmarshal")
	}
	for _, b := range [][]byte{unknown, unknownList} {
		if _, ok := p.decodeWire(b); ok {
			t.Errorf("%x: the plan decoded an unknown number of a closed enum", b)
		}
	}
}
