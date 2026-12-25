package worker

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// gitReader is what one git command that changes nothing prints.
type gitReader func(args ...string) (string, error)

func (r *workerRepository) reader(ctx context.Context) gitReader {
	return func(args ...string) (string, error) { return printedBy(r.local(ctx, "", args...)) }
}

func cloneReader(ctx context.Context, cloneDir string) gitReader {
	return func(args ...string) (string, error) { return printedBy(gitCommand(ctx, cloneDir, "", "", args...)) }
}

func printedBy(cmd *exec.Cmd) (string, error) {
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return "", fmt.Errorf("%w: %s", err, tail(exit.Stderr, 400))
	}
	return string(out), err
}

// holdsResolvedMerge reports whether head has a merge that base lacks and in
// which somebody resolved a conflict, as a forge's "Resolve conflicts" button
// makes one. A rebase leaves the merge out and replays the commits before it:
// the same conflict comes back and the resolution is lost. Such a branch takes
// its base in with another merge.
func holdsResolvedMerge(git gitReader, head, base string) (bool, error) {
	out, err := git("rev-list", "--merges", head, "--not", base)
	if err != nil {
		return false, fmt.Errorf("git rev-list: %w", err)
	}
	for _, merge := range strings.Fields(out) {
		resolved, err := resolvedIn(git, merge)
		if err != nil {
			return false, err
		}
		if len(resolved) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// resolvedIn is the files a merge holds otherwise than git merges them itself.
func resolvedIn(git gitReader, merge string) ([]string, error) {
	out, err := git("show", "--remerge-diff", "--format=", "--name-only", "-z", merge)
	if err != nil {
		return nil, fmt.Errorf("git show --remerge-diff: %w", err)
	}
	return strings.FieldsFunc(out, func(r rune) bool { return r == 0 }), nil
}
