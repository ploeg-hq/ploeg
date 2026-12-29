package httpapi

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

var (
	// agentCommand is a line that starts with /ploeg. GitLab leaves a command
	// it does not know in the comment and carries out nothing.
	agentCommand = regexp.MustCompile(`(?mi)^ {0,3}/ploeg(?:[\s:,.!?]|$)`)
	mention      = regexp.MustCompile("(?:^|[^A-Za-z0-9_.@/-])@([A-Za-z0-9_][A-Za-z0-9_./-]*)")
	inlineCode   = regexp.MustCompile("`+[^`\n]*`+")
)

// callsAgent reports whether a comment on a Ploeg pull request asks an agent
// to act on it: a line of it starts with /ploeg, or it mentions an account
// Ploeg acts as. What its author quotes or shows as code asks nothing.
func (s *Server) callsAgent(ctx context.Context, providerName string, ev provider.ForgeEvent) bool {
	said := ownWords(ev.Body)
	if agentCommand.MatchString(said) {
		return true
	}
	mentioned := mentionsIn(said)
	if len(mentioned) == 0 {
		return false
	}
	names := func(account string) bool {
		login := strings.TrimSuffix(strings.TrimSpace(account), "[bot]")
		return login != "" && slices.ContainsFunc(mentioned, func(name string) bool { return strings.EqualFold(name, login) })
	}
	return slices.ContainsFunc(s.forgeLogins(ctx), names) || names(s.agentThatOpened(ctx, providerName, ev))
}

// agentThatOpened is the account that opened the pull request when it is a
// program's. GitLab offers that name first to whoever writes a comment, and
// makes another one for every Run. Empty for a pull request a person opened.
func (s *Server) agentThatOpened(ctx context.Context, providerName string, ev provider.ForgeEvent) string {
	fp := s.Forges[providerName]
	if fp == nil {
		return ""
	}
	author, err := s.Store.PullRequestAuthor(ctx, fp.Name(), ev.Repo, ev.PR)
	if err != nil {
		s.Log.Error("author of the pull request not read; a mention of it starts no agent", "repo", ev.Repo, "pr", ev.PR, "err", err)
		return ""
	}
	if author == "" {
		return ""
	}
	if person, err := provider.HasWriteAccess(ctx, fp, ev.Repo, author); err != nil || person {
		return ""
	}
	return author
}

// ownWords leaves out the lines a comment quotes and the code it shows.
func ownWords(text string) string {
	var own []string
	fence := ""
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if fence = opensFence(trimmed); fence != "" || strings.HasPrefix(trimmed, ">") {
			continue
		}
		own = append(own, inlineCode.ReplaceAllString(line, ""))
	}
	return strings.Join(own, "\n")
}

// opensFence is what ends the block of code, or the GitLab quote of several
// lines, that line opens. Empty when it opens none.
func opensFence(line string) string {
	for _, fence := range []string{"```", "~~~", ">>>"} {
		if rest, opens := strings.CutPrefix(line, fence); opens && !strings.Contains(rest, fence) {
			return fence
		}
	}
	return ""
}

func mentionsIn(text string) []string {
	var names []string
	for _, found := range mention.FindAllStringSubmatch(text, -1) {
		names = append(names, strings.TrimRight(found[1], "./-"))
	}
	return names
}
