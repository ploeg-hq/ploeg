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

	"github.com/ploeg-hq/ploeg/pkg/work"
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
	repo, stands, err := c.open(ctx)
	if err != nil {
		return nil, err
	}
	defer repo.remove()
	changes, err := repo.changedSince(ctx, stands)
	if err != nil {
		return nil, err
	}
	files := changes.all()
	slices.Sort(files)
	return slices.Compact(files), nil
}

// largestShownFile is the size from which git calls a file binary here, which
// keeps a generated file of many megabytes out of the worker's memory.
const largestShownFile = "1m"

// patches are how the Run changed each of files so far, against the commit its
// work stands on, cut at work.MaxPatchRunes. A file it did not change has an
// empty patch, and so has one that holds no text.
func (c checkoutEdits) patches(ctx context.Context, files []string) ([]work.FileEdit, error) {
	repo, stands, err := c.open(ctx)
	if err != nil {
		return nil, err
	}
	defer repo.remove()
	out := make([]work.FileEdit, 0, len(files))
	for _, file := range files {
		if err := repo.local(ctx, repo.workTree, "--literal-pathspecs", "add", "--intent-to-add", "--", file).Run(); err != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		patch, err := repo.local(ctx, repo.workTree, "-c", "core.bigFileThreshold="+largestShownFile, "--literal-pathspecs", "diff", "--no-color", "--no-renames", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", stands, "--", file).Output()
		if err != nil {
			return nil, fmt.Errorf("git diff: %w", err)
		}
		out = append(out, work.FileEdit{Path: file, Patch: shownPatch(string(patch))})
	}
	return out, nil
}

// shownPatch is a patch without the lines that name objects and modes, cut at
// the end of a line.
func shownPatch(patch string) string {
	at := strings.Index(patch, "\n@@")
	if at < 0 {
		return ""
	}
	header := strings.Split(patch[:at], "\n")
	shown := strings.Join(header[max(0, len(header)-2):], "\n") + patch[at:]
	runes := []rune(shown)
	if len(runes) <= work.MaxPatchRunes {
		return shown
	}
	const more = "\n(the rest is not shown)"
	kept := string(runes[:work.MaxPatchRunes-len(more)])
	return kept[:max(strings.LastIndex(kept, "\n"), 0)] + more
}

// open makes a repository of the worker's own over the checkout and finds the
// commit the Run's work stands on.
func (c checkoutEdits) open(ctx context.Context) (repo *workerRepository, stands string, err error) {
	refs, err := readCheckoutRefs(filepath.Join(c.dir, ".git"))
	if err != nil {
		return nil, "", fmt.Errorf("read the checkout's refs: %w", err)
	}
	repo, err = openWorkerRepository(ctx, c.dir, "", "")
	if err != nil {
		return nil, "", err
	}
	stands = c.start
	if tip := refs.refs["refs/remotes/origin/"+c.base]; tip != "" {
		if out, err := repo.local(ctx, "", "merge-base", refs.head, tip).Output(); err == nil {
			stands = strings.TrimSpace(string(out))
		}
	}
	if err := repo.takeIndex(); err != nil {
		repo.remove()
		return nil, "", err
	}
	return repo, stands, nil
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
