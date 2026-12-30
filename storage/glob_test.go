package storage

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestMatchName(t *testing.T) {
	testcases := []struct {
		pattern, name string
		want          bool
	}{
		{"*", "", true},
		{"*", "anything", true},
		{"a*c", "abbbc", true},
		{"a*c", "abbb", false},
		{"a?c", "abc", true},
		{"a?c", "ac", false},
		{"a?c", "a\u00e9c", true},
		{"a?c", "a\xe9c", true},
		{"*.txt", "a.txt.bak", false},
		{"*a*a*", "xaxaxb", true},
		// only "*" and "?" are special.
		{"a[1]*", "a[1]x", true},
		{"a[1]*", "a1x", false},
		{"[0-9]*", "1", false},
		{`a\*`, `a\x`, true},
		{`a\*`, "a*", false},
		{"caf\xe9*", "caf\xe8", false},
	}

	for _, tc := range testcases {
		if got := matchName(tc.pattern, tc.name); got != tc.want {
			t.Errorf("matchName(%q, %q) = %v", tc.pattern, tc.name, got)
		}
	}
}

// The directory of a pattern is cut off like filepath.Glob does it, on both
// kinds of systems.
func TestGlobDir(t *testing.T) {
	testcases := []struct {
		dir, volume string
		windows     bool
		want        string
	}{
		{"", "", false, "."},
		{"/", "", false, "/"},
		{"a[1]/", "", false, "a[1]"},
		{`a\`, "", false, `a\`},
		{`a\`, "", true, "a"},
		{`C:\`, "C:", true, `C:\`},
		{`C:\a[1]\`, "C:", true, `C:\a[1]`},
		{"C:", "C:", true, "C:."},
		{`\\host\share\`, `\\host\share`, true, `\\host\share\`},
		{`\\host\share\x\`, `\\host\share`, true, `\\host\share\x`},
	}

	for _, tc := range testcases {
		if got := globDir(tc.dir, tc.volume, tc.windows); got != tc.want {
			t.Errorf("globDir(%q, %q, %v) = %q, want %q", tc.dir, tc.volume, tc.windows, got, tc.want)
		}
	}
}

func TestGlob(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a[1]/x.txt", "a1/y.txt", "b/a[1].txt", "b/a1.txt"} {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	testcases := []struct {
		pattern string
		want    []string
	}{
		{"a[1]/*", []string{"a[1]/x.txt"}},
		{"a*/*", []string{"a1/y.txt", "a[1]/x.txt"}},
		{"b/a[1]*", []string{"b/a[1].txt"}},
		{"*/a[1].txt", []string{"b/a[1].txt"}},
		{"a[0-9]/*", nil},
		{"missing/*", nil},
		{"a1/y.txt", []string{"a1/y.txt"}},
	}

	for _, tc := range testcases {
		var got []string
		found, err := glob(filepath.Join(root, filepath.FromSlash(tc.pattern)))
		if err != nil {
			t.Errorf("glob(%q) error = %v", tc.pattern, err)
		}
		for _, match := range found {
			rel, err := filepath.Rel(root, match)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, filepath.ToSlash(rel))
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("glob(%q) = %v, want %v (%s)", tc.pattern, got, tc.want, runtime.GOOS)
		}
	}
}
