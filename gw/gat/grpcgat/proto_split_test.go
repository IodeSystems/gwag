package grpcgat

import "testing"

func TestSplitProtoPackage(t *testing.T) {
	cases := []struct {
		pkg     string
		wantNS  string
		wantVer string
	}{
		{"", "default", "v1"},
		{"greeter", "greeter", "v1"},
		{"greeter.v1", "greeter", "v1"},
		{"greeter.v2", "greeter", "v2"},
		{"a.b.c.v3", "a_b_c", "v3"},
		{"a.b.c", "a_b_c", "v1"},
		{"v1", "v1", "v1"}, // single-segment "v1" is the namespace, not a stripped suffix
	}
	for _, tc := range cases {
		gotNS, gotVer := splitProtoPackage(tc.pkg)
		if gotNS != tc.wantNS || gotVer != tc.wantVer {
			t.Errorf("splitProtoPackage(%q) = (%q, %q), want (%q, %q)",
				tc.pkg, gotNS, gotVer, tc.wantNS, tc.wantVer)
		}
	}
}
