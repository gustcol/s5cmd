package command

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/peak/s5cmd/v2/storage"
	"github.com/peak/s5cmd/v2/storage/url"
)

// moveTargets holds where the sources of one mv command are moved to. A
// source may only be removed if no other one is written over its copy, so
// the second one that leads to a file or key is left where it is.
type moveTargets struct {
	root     string
	dryRun   bool
	resolver *storage.LocalResolver
	// taken maps a case folded file name to the files claimed under it, and
	// each of those to the object that is moved there.
	taken map[string]map[string]*url.URL
	// keys maps a destination object to the source that is moved there.
	keys map[string]*url.URL
}

func newMoveTargets(root string, dryRun bool) *moveTargets {
	return &moveTargets{
		root:     root,
		dryRun:   dryRun,
		resolver: storage.NewLocalResolver(root),
		taken:    map[string]map[string]*url.URL{},
		keys:     map[string]*url.URL{},
	}
}

// claimKey reserves the object that src is moved to.
func (m *moveTargets) claimKey(src, dst *url.URL) error {
	key := dst.Absolute()
	if other, ok := m.keys[key]; ok {
		return fmt.Errorf("not moving %q: it goes to the same object as %q", src, other)
	}
	m.keys[key] = src
	return nil
}

// claim reserves the file that src, written below the root as name, goes to.
func (m *moveTargets) claim(src *url.URL, name string) error {
	name = path.Clean(strings.TrimLeft(filepath.ToSlash(name), "/"))
	file, err := m.resolver.Name(name)
	if err != nil {
		return fmt.Errorf("not moving %q: %w", src, err)
	}

	folded := foldName(file)
	others := m.taken[folded]
	other, same := others[file]
	if !same && len(others) > 0 && m.ignoresCase(name) {
		for _, o := range others {
			other, same = o, true
			break
		}
	}
	if same {
		return fmt.Errorf("not moving %q: it goes to the same local file as %q", src, other)
	}

	if others == nil {
		others = map[string]*url.URL{}
		m.taken[folded] = others
	}
	others[file] = src
	return nil
}

func (m *moveTargets) ignoresCase(name string) bool {
	// nothing is removed by a dry run, and it must not write.
	if m.dryRun {
		return false
	}
	dir := filepath.Dir(filepath.Join(m.root, filepath.FromSlash(name)))
	if err := os.MkdirAll(dir, os.ModePerm); err != nil {
		return true
	}
	return storage.IgnoresCase(dir)
}
