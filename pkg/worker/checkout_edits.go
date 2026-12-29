package worker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// checkoutEdits reads which files a writing Run changed so far, committed or
// not, from its checkout. It runs git in a repository of the worker's own, as
// openWorkerRepository explains, so nothing the agent wrote is executed.
type checkoutEdits struct {
	dir   string
	base  string
	start string
}

// files are the changed paths, sorted: what differs from the commit the Run's
// work stands on, and new files the repository does not ignore. After a rebase
// that commit is the newer head of the base branch, so what others landed
// there is not counted as this Run's.
func (c checkoutEdits) files(ctx context.Context) ([]string, error) {
	refs, err := readCheckoutRefs(filepath.Join(c.dir, ".git"))
	if err != nil {
		return nil, fmt.Errorf("read the checkout's refs: %w", err)
	}
	repo, err := openWorkerRepository(ctx, c.dir, "", "")
	if err != nil {
		return nil, err
	}
	defer repo.remove()
	stands := c.start
	if tip := refs.refs["refs/remotes/origin/"+c.base]; tip != "" {
		if out, err := repo.local(ctx, "", "merge-base", refs.head, tip).Output(); err == nil {
			stands = strings.TrimSpace(string(out))
		}
	}
	if err := repo.takeIndex(); err != nil {
		return nil, err
	}
	changes, err := repo.changedSince(ctx, stands)
	if err != nil {
		return nil, err
	}
	files := changes.all()
	slices.Sort(files)
	return slices.Compact(files), nil
}

// takeIndex copies the checkout's index, whose file times spare git reading
// every file of a large repository again. The copy keeps the index's own time:
// git reads a file again only when its time is not older than the index's, so a
// newer copy hides a change made in the same second that kept the file's size.
func (r *workerRepository) takeIndex() error {
	source := filepath.Join(r.workTree, ".git", "index")
	index, err := readRegularFile(source)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	written, err := os.Lstat(source)
	if err != nil {
		return err
	}
	taken := filepath.Join(r.gitDir, "index")
	if err := os.WriteFile(taken, index, 0o600); err != nil {
		return err
	}
	return os.Chtimes(taken, written.ModTime(), written.ModTime())
}
