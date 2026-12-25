package shiftengine

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/diffmeasure"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
)

const maxNamedUnwantedFiles = 10

var (
	secretFile = regexp.MustCompile(`(?i)^(\.env(\.(local|development|test|staging|production)(\.local)?)?|.+\.(pem|key|p12|pfx|jks|keystore|kdbx)|id_(rsa|dsa|ecdsa|ed25519)|\.htpasswd|kubeconfig)$`)

	installedDirectories = []string{"node_modules", "bower_components", ".venv", "venv", "__pycache__", ".terraform", ".gradle"}
)

// unwantedFiles is what a pull request adds that rarely belongs in a
// repository.
type unwantedFiles struct {
	// Secrets names files that look like they hold a credential.
	Secrets []string
	// Installed names directories a package manager or a build fills.
	Installed []string
}

// addsUnwantedFiles names the files of a pull request that hold a credential,
// by their name or by what the diff adds to them, and the directories of
// installed packages it brings along. A paths list the forge cut short counts
// only what it holds.
func addsUnwantedFiles(changed provider.ChangedPaths, diff []byte) unwantedFiles {
	var secrets []string
	installed := map[string]int{}
	for _, p := range changed.Paths {
		if p.Status == provider.PathDeleted {
			continue
		}
		if dir, ok := installedDirectory(p.Path); ok {
			installed[dir]++
		} else if secretFile.MatchString(path.Base(p.Path)) && p.Status != provider.PathModified {
			secrets = append(secrets, p.Path)
		}
	}
	for _, file := range diffmeasure.ChangedLines(diff) {
		if _, ok := installedDirectory(file.Path); ok || slices.Contains(secrets, file.Path) {
			continue
		}
		if transcript.HoldsIssuedKey(strings.Join(file.Added, "\n")) {
			secrets = append(secrets, file.Path)
		}
	}
	return unwantedFiles{Secrets: namedFiles(secrets), Installed: namedDirectories(installed, changed.Truncated)}
}

func installedDirectory(file string) (string, bool) {
	parts := strings.Split(path.Dir(file), "/")
	for i, dir := range parts {
		if slices.Contains(installedDirectories, dir) {
			return strings.Join(parts[:i+1], "/"), true
		}
	}
	return "", false
}

func namedFiles(files []string) []string {
	names := make([]string, 0, len(files))
	for _, file := range files {
		names = append(names, untrusted.MarkdownCode(file))
	}
	return firstNamed(names)
}

func namedDirectories(files map[string]int, more bool) []string {
	names := make([]string, 0, len(files))
	for dir, n := range files {
		count := fmt.Sprintf("%d files", n)
		if n == 1 {
			count = "1 file"
		}
		if more {
			count = "at least " + count
		}
		names = append(names, untrusted.MarkdownCode(dir+"/")+" ("+count+")")
	}
	slices.Sort(names)
	return firstNamed(names)
}

func firstNamed(names []string) []string {
	if more := len(names) - maxNamedUnwantedFiles; more > 0 {
		return append(names[:maxNamedUnwantedFiles:maxNamedUnwantedFiles], fmt.Sprintf("and %d more", more))
	}
	return names
}
