package shiftengine

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/diffmeasure"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
)

const maxNamedCheckChanges = 10

var (
	ciConfiguration = regexp.MustCompile(`^(\.gitlab-ci\.ya?ml|\.gitlab/ci/.+|\.(github|forgejo|gitea)/(workflows|actions)/.+)$`)
	testFile        = regexp.MustCompile(`(?i:[._-](test|spec)s?\.[a-z]+$|^test_.+\.py$)|(Test|Tests|Spec)\.[a-z]+$`)
	testDirectories = []string{"test", "tests", "__tests__", "spec", "specs"}
	switchedOffTest = regexp.MustCompile(strings.Join([]string{
		`\b(describe|context|suite|test|it)\.(skip|only|todo|fixme)\b`, `\b(xdescribe|xit|xtest|fdescribe|fit)\s*\(`, `\bskip:\s*(true\b|['"` + "`" + `])`,
		`\bt\.Skip(f|Now)?\(`,
		`@(pytest\.mark\.(skip|skipif|xfail)|unittest\.skip\w*)\b`, `\b(pytest\.skip|self\.skipTest)\(`,
		`\bmarkTest(Skipped|Incomplete)\(`, `->(skip|todo)\(`,
		`@(Disabled|Ignore)\b`, `\[Ignore\b`, `\bSkip\s*=\s*"`,
		`#\[ignore\b`,
	}, "|"))
)

// changesToChecks names the paths of a pull request that change what its own
// checks cover: the forge's CI configuration, tests it takes away, and tests
// its diff switches off. A pull request that does this can be green without
// the change being right.
func changesToChecks(paths []provider.ChangedPath, diff []byte) []string {
	var named []string
	for _, p := range paths {
		switch {
		case changesCIConfiguration(p):
			named = append(named, fmt.Sprintf("%s (%s)", untrusted.MarkdownCode(p.Path), p.Status))
		case p.Status == provider.PathDeleted && isTest(p.Path):
			named = append(named, untrusted.MarkdownCode(p.Path)+" (deleted)")
		}
	}
	for _, file := range diffmeasure.ChangedLines(diff) {
		if isTest(file.Path) && switchesOff(file.Added) > switchesOff(file.Removed) {
			named = append(named, untrusted.MarkdownCode(file.Path)+" (switches tests off)")
		}
	}
	if more := len(named) - maxNamedCheckChanges; more > 0 {
		named = append(named[:maxNamedCheckChanges:maxNamedCheckChanges], fmt.Sprintf("and %d more", more))
	}
	return named
}

func changesCIConfiguration(p provider.ChangedPath) bool {
	return ciConfiguration.MatchString(p.Path) || ciConfiguration.MatchString(p.PreviousPath)
}

func switchesOff(lines []string) int {
	n := 0
	for _, line := range lines {
		if switchedOffTest.MatchString(line) {
			n++
		}
	}
	return n
}

func isTest(file string) bool {
	return testFile.MatchString(path.Base(file)) || slices.ContainsFunc(strings.Split(path.Dir(file), "/"), func(dir string) bool {
		return slices.Contains(testDirectories, strings.ToLower(dir))
	})
}
