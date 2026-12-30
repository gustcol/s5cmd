package storage

import "testing"

// sync merges the two listings by their slash separated names, so they must be
// sorted by those names too. A backslash sorts after the upper case letters and
// a slash before them.
func TestLessPathOrdersBySlashNames(t *testing.T) {
	testcases := []struct {
		a, b      string
		separator rune
		want      bool
	}{
		{a: `a\b`, b: "aZ", separator: '\\', want: true},
		{a: `a\b`, b: "a0", separator: '\\', want: true},
		{a: "aZ", b: `a\b`, separator: '\\', want: false},
		{a: "a/b", b: "aZ", separator: '/', want: true},
		// a backslash is an ordinary character where it is not the separator
		{a: `a\b`, b: "aZ", separator: '/', want: false},
	}

	for _, tc := range testcases {
		if got := lessPath(tc.a, tc.b, tc.separator); got != tc.want {
			t.Errorf("lessPath(%q, %q, %q) = %v, want %v", tc.a, tc.b, tc.separator, got, tc.want)
		}
	}
}
