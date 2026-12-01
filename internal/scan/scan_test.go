package scan

import "testing"

func TestParseTrackNo(t *testing.T) {
	for in, want := range map[string][2]any{
		"11": {11, ""}, "011": {11, ""}, "11a": {11, "a"}, "11B": {11, "b"}, "11a/20": {11, "a"}, " 3 / 12": {3, ""},
		"7-2": {7, ""}, "": {0, ""}, "A1": {0, ""}, "12ab": {12, "ab"}, "5 b": {5, "b"},
	} {
		n, s := parseTrackNo(in)
		if n != want[0].(int) || s != want[1].(string) {
			t.Errorf("parseTrackNo(%q) = %d %q, want %v", in, n, s, want)
		}
	}
	if n, s := parseTrackNo("", "4c"); n != 4 || s != "c" {
		t.Errorf("fallback candidate: %d %q", n, s)
	}
}
