package shiftengine

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
)

const maxNamedCheckChanges = 10

var (
	ciConfiguration = regexp.MustCompile(`^(\.gitlab-ci\.ya?ml|\.gitlab/ci/.+|\.(github|forgejo|gitea)/(workflows|actions)/.+)$`)
	testFile        = regexp.MustCompile(`(?i:[._-](test|spec)s?\.[a-z]+$|^test_.+\.py$)|(Test|Tests|Spec)\.[a-z]+$`)
	testDirectories = []string{"test", "tests", "__tests__", "spec", "specs"}
)

// changesToChecks names the paths of a pull request that change what its own
// checks cover: the forge's CI configuration, and tests it takes away. A pull
// request that does this can be green without the change being right.
func changesToChecks(paths []provider.ChangedPath) []string {
	var named []string
	for _, p := range paths {
		switch {
		case ciConfiguration.MatchString(p.Path) || ciConfiguration.MatchString(p.PreviousPath):
			named = append(named, fmt.Sprintf("%s (%s)", untrusted.MarkdownCode(p.Path), p.Status))
		case p.Status == provider.PathDeleted && isTest(p.Path):
			named = append(named, untrusted.MarkdownCode(p.Path)+" (deleted)")
		}
	}
	if more := len(named) - maxNamedCheckChanges; more > 0 {
		named = append(named[:maxNamedCheckChanges:maxNamedCheckChanges], fmt.Sprintf("and %d more", more))
	}
	return named
}

func isTest(file string) bool {
	return testFile.MatchString(path.Base(file)) || slices.ContainsFunc(strings.Split(path.Dir(file), "/"), func(dir string) bool {
		return slices.Contains(testDirectories, strings.ToLower(dir))
	})
}
