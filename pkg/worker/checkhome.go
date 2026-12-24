package worker

import (
	"io/fs"
	"os"
	"path/filepath"
)

// checkHome is an empty home and temporary directory for the commands the
// worker runs after the harness.
type checkHome struct{ root string }

func newCheckHome(parent string) (checkHome, error) {
	root, err := os.MkdirTemp(parent, "check-home-")
	if err != nil {
		return checkHome{}, err
	}
	h := checkHome{root: root}
	for _, dir := range []string{h.home(), h.tmp()} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			h.remove()
			return checkHome{}, err
		}
	}
	return h, nil
}

func (h checkHome) home() string { return filepath.Join(h.root, "home") }

func (h checkHome) tmp() string { return filepath.Join(h.root, "tmp") }

func (h checkHome) environment(env []string) []string {
	for _, kv := range homeEnvironment(h.home(), h.tmp()) {
		env = withEnv(env, kv.name, kv.value)
	}
	return env
}

// remove also deletes directories a tool left read-only, as Go's module cache
// does.
func (h checkHome) remove() {
	if os.RemoveAll(h.root) == nil {
		return
	}
	_ = filepath.WalkDir(h.root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	_ = os.RemoveAll(h.root)
}
