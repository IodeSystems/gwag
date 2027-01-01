package grpcgat

import (
	"bytes"
	"context"
	"io"
	"math"
	"os"
	"reflect"
	"testing"

	"github.com/bufbuild/protocompile"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

// jsonTestProto covers each shape the JSON plan takes: every scalar
// kind, presence, an explicit json_name, prefixed enum values, lists,
// nested and recursive messages, and a list row.
const jsonTestProto = `syntax = "proto3";
package jsontest.v1;

enum Kind {
  Kind_a = 0;
  Kind_b = 1;
  Kind_c = 2;
}

message Node {
  string label = 1;
  repeated Node kids = 2;
}

message Req {
  message GridRow { repeated int32 value = 1; }

  string s = 1;
  int32 i32 = 2;
  int64 i64 = 3;
  uint32 u32 = 4;
  uint64 u64 = 5;
  sint32 si32 = 6;
  fixed64 f64 = 7;
  float fl = 8;
  double db = 9;
  bool b = 10;
  Kind kind = 11;
  optional string os = 12;
  optional int64 oi64 = 13;
  optional Kind okind = 14;
  optional bool ob = 15;
  optional double odb = 16;
  string renamed = 17 [json_name = "otherName"];
  repeated string tags = 18;
  repeated int64 nums = 19;
  repeated Kind kinds = 20;
  Node node = 21;
  repeated Node nodes = 22;
  repeated GridRow grid = 23;
  string user_id = 24;
}
`

func jsonTestDesc(tb testing.TB) protoreflect.MessageDescriptor {
	tb.Helper()
	c := protocompile.Compiler{Resolver: &protocompile.SourceResolver{
		Accessor: func(p string) (io.ReadCloser, error) {
			if p == "jsontest.proto" {
				return io.NopCloser(bytes.NewReader([]byte(jsonTestProto))), nil
			}
			return nil, os.ErrNotExist
		},
	}}
	files, err := c.Compile(context.Background(), "jsontest.proto")
	if err != nil {
		tb.Fatal(err)
	}
	return files[0].Messages().ByName("Req")
}

// jsonSeeds: inputs the plan decodes and inputs it must leave to
// protojson (or refuse with it).
var jsonSeeds = []string{
	`{}`,
	`{"s":"x","i32":5,"i64":"9007199254740993","u32":7,"u64":"18446744073709551615","si32":-3,"f64":"12"}`,
	`{"i64":12,"u64":0,"i32":"5","u32":"0"}`,
	`{"fl":1.5,"db":-0,"b":true,"kind":"Kind_b"}`,
	`{"fl":3.4e39}`,
	`{"db":"NaN","fl":"Infinity"}`,
	`{"db":"-Infinity"}`,
	`{"db":"1.5"}`,
	`{"kind":2,"okind":"Kind_a","kinds":["Kind_c",0,"Kind_a"]}`,
	`{"kind":"Kind_z"}`,
	`{"kind":7}`,
	`{"os":"","oi64":"0","ob":false,"odb":0}`,
	`{"s":"","i32":0,"b":false,"kind":"Kind_a","db":0}`,
	`{"otherName":"r"}`,
	`{"renamed":"r"}`,
	`{"renamed":"r","otherName":"q"}`,
	`{"userId":"u"}`,
	`{"user_id":"u"}`,
	`{"user_id":"u","userId":"v"}`,
	`{"tags":[],"nums":["1",2,"-3"]}`,
	`{"tags":["a",null]}`,
	`{"tags":null,"node":null,"s":null}`,
	`{"node":{}}`,
	`{"node":{"label":"a","kids":[{"label":"b","kids":[{}]}]}}`,
	`{"nodes":[{"label":"a"},{}]}`,
	`{"grid":[{"value":[1,2]},{}]}`,
	`{"unknown":{"deep":[1,2,{"x":null}]},"s":"k"}`,
	`{"unknown":1,"unknown":2}`,
	`{"[ext.name]":1}`,
	`{"s":"a","s":"b"}`,
	`{"s":"esc\"aped\u00e9\n"}`,
	`{"s":"\ud800"}`,
	`{"i32":1e2}`,
	`{"i32":1.0}`,
	`{"i32":"01"}`,
	`{"i32":" 1"}`,
	`{"i32":2147483648}`,
	`{"u32":-1}`,
	`{"u64":"-0"}`,
	`{"i64":"-0"}`,
	`{"b":"true"}`,
	`{"s":1}`,
	`[]`,
	`null`,
	`{"s":"x"} {}`,
	`{"s":"x"`,
	`{"s":"x",}`,
	` {"s" : "x"} `,
}

func TestJSONPlanMatchesProtojson(t *testing.T) {
	md := jsonTestDesc(t)
	p := newArgsPlan(md)
	if p == nil {
		t.Fatal("no JSON plan for the test message")
	}
	decoded := 0
	for _, s := range jsonSeeds {
		if checkJSONPlan(t, p, md, []byte(s)) {
			decoded++
		}
	}
	// Most seeds are the plan's to decode; a plan that declines
	// everything would pass the comparison and speed nothing up.
	if decoded < len(jsonSeeds)/2 {
		t.Errorf("the plan decoded %d of %d seeds", decoded, len(jsonSeeds))
	}
}

func FuzzJSONPlan(f *testing.F) {
	md := jsonTestDesc(f)
	p := newArgsPlan(md)
	for _, s := range jsonSeeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		checkJSONPlan(t, p, md, data)
	})
}

// checkJSONPlan fails when the plan decodes data other than protojson
// plus messageToPipelineArgs would, and reports whether it decoded it.
func checkJSONPlan(t *testing.T, p *argsPlan, md protoreflect.MessageDescriptor, data []byte) bool {
	t.Helper()
	got, ok := p.decodeJSON(data)
	if !ok {
		return false
	}
	msg := dynamicpb.NewMessage(md)
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true, AllowPartial: true}).Unmarshal(data, msg); err != nil {
		t.Errorf("%s: the plan accepts what protojson refuses (%v): %v", data, err, got)
		return true
	}
	want := messageToPipelineArgs(msg)
	if !reflect.DeepEqual(nanSafe(got), nanSafe(want)) {
		t.Errorf("%s:\n  plan:      %#v\n  protojson: %#v", data, got, want)
	}
	return true
}

// nanSafe replaces NaN (never DeepEqual to itself) with a marker.
func nanSafe(v any) any {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) {
			return "NaN!"
		}
		if x == 0 && math.Signbit(x) {
			return "-0!"
		}
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = nanSafe(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = nanSafe(e)
		}
		return out
	}
	return v
}
