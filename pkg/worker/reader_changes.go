package worker

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const readerChangesNotKept = " [this Run only reads, so the changes it made itself were not kept]"

// readerCheckout is the clone a reading Run worked in: the commit it stood on
// and the instruction files Ploeg itself put back in it.
type readerCheckout struct {
	dir      string
	cloneURL string
	start    string
	pinned   []string
}

// readerChanges are the files a reading Run left different from the commit it
// stood on: edited holds the repository's own files, added the new ones.
type readerChanges struct {
	edited []string
	added  []string
}

func (c readerChanges) all() []string { return slices.Concat(c.edited, c.added) }

// disownReaderChanges says in a reading Run's report that the changes it made
// in its own clone were not kept, when the report speaks of a file it changed.
// Without it a review that "fixed" something reads as if the branch holds the
// fix. An approval of edited code is an approval of something that is not on
// the branch, so it is left out and a person decides.
func disownReaderChanges(ctx context.Context, report harness.OutcomeReport, c readerCheckout) (harness.OutcomeReport, error) {
	if report.Outcome != work.OutcomeNoChangeNeeded {
		return report, nil
	}
	changes, err := c.changes(ctx)
	if err != nil {
		return report, err
	}
	changes = changes.namedIn(report)
	files := changes.all()
	if len(files) == 0 {
		return report, nil
	}
	note := fmt.Sprintf("**Ploeg did not keep the changes this Run made itself.** A Run that only reads cannot deliver changes, "+
		"but it changed %s in its own copy. They are not on the branch. Where the text below says that something was fixed or added, that work still has to be done.",
		quotedPaths(files))
	if report.Verdict == harness.VerdictApprove && len(changes.edited) > 0 {
		report.Verdict = ""
		note += " Its approval is left out, because it approved code that is not on the branch."
	}
	report.Findings = strings.TrimSpace(note + "\n\n" + strings.TrimSpace(report.Findings))
	report.Summary = strings.TrimSpace(report.Summary) + readerChangesNotKept
	return report, nil
}

func (c readerCheckout) changes(ctx context.Context) (readerChanges, error) {
	repo, err := openWorkerRepository(ctx, c.dir, c.cloneURL, "")
	if err != nil {
		return readerChanges{}, err
	}
	defer repo.remove()
	changes, err := repo.changedSince(ctx, c.start)
	if err != nil {
		return readerChanges{}, err
	}
	pinned := func(p string) bool { return slices.Contains(c.pinned, p) }
	return readerChanges{edited: slices.DeleteFunc(changes.edited, pinned), added: slices.DeleteFunc(changes.added, pinned)}, nil
}

// changedSince are the files of the checkout that differ from commit, and the
// new ones the repository does not ignore.
func (r *workerRepository) changedSince(ctx context.Context, commit string) (readerChanges, error) {
	edited, err := r.paths(ctx, "diff", "--name-only", "--no-renames", "--no-ext-diff", "--ignore-submodules=all", "-z", commit, "--")
	if err != nil {
		return readerChanges{}, err
	}
	added, err := r.paths(ctx, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return readerChanges{}, err
	}
	return readerChanges{edited: edited, added: added}, nil
}

func (r *workerRepository) paths(ctx context.Context, args ...string) ([]string, error) {
	out, err := r.local(ctx, r.workTree, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return pathsIn(out), nil
}

// pathsIn reads what git prints with -z. Without it git quotes a name that
// holds an accent or a quotation mark.
func pathsIn(out []byte) []string {
	return strings.FieldsFunc(string(out), func(c rune) bool { return c == 0 })
}

func (c readerChanges) namedIn(report harness.OutcomeReport) readerChanges {
	var said strings.Builder
	said.WriteString(report.Summary + "\n" + report.Findings)
	for _, item := range report.FindingItems {
		said.WriteString("\n" + item.Path + "\n" + item.Title + "\n" + item.Body)
	}
	unnamed := func(p string) bool { return !strings.Contains(said.String(), path.Base(p)) }
	return readerChanges{edited: slices.DeleteFunc(c.edited, unnamed), added: slices.DeleteFunc(c.added, unnamed)}
}

func quotedPaths(paths []string) string {
	named := make([]string, 0, len(paths))
	for _, p := range paths[:min(len(paths), maxNamedUnpublished)] {
		named = append(named, "`"+strings.ReplaceAll(p, "`", "'")+"`")
	}
	if more := len(paths) - maxNamedUnpublished; more > 0 {
		named = append(named, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(named, ", ")
}
