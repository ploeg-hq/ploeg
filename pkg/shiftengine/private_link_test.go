package shiftengine

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type visibleForge struct {
	*fakeForge
	private bool
	err     error
}

func (f visibleForge) RepositoryIsPrivate(context.Context, string) (bool, error) {
	return f.private, f.err
}

func TestTheWorkItemLinkReachesOnlyAPrivateRepository(t *testing.T) {
	const link = "https://console.example/items/42"
	target := &work.Target{Owner: "acme", Repo: "widgets"}
	for name, tc := range map[string]struct {
		forge    provider.ForgeProvider
		template string
		target   *work.Target
		want     string
	}{
		"private":                        {visibleForge{private: true}, "https://console.example/items/{id}", target, link},
		"public":                         {visibleForge{}, "https://console.example/items/{id}", target, ""},
		"visibility unreadable":          {visibleForge{private: true, err: errors.New("HTTP 502")}, "https://console.example/items/{id}", target, ""},
		"a forge that cannot tell":       {&fakeForge{}, "https://console.example/items/{id}", target, ""},
		"no address configured":          {visibleForge{private: true}, "", target, ""},
		"no repository on the Work Item": {visibleForge{private: true}, "https://console.example/items/{id}", nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			e := &Engine{Log: slog.New(slog.DiscardHandler), DefaultForge: "webgrip",
				Forges: map[string]provider.ForgeProvider{"webgrip": tc.forge}, ReportLinks: ReportLinks{WorkItem: tc.template}}
			if got := e.PrivateWorkItemLink(context.Background(), work.WorkItem{ID: "42", Target: tc.target}); got != tc.want {
				t.Errorf("link = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTheUsageReportShowsTheFollowLinkOnceAndUnfolded(t *testing.T) {
	const link = "https://console.example/items/42"
	in := usageReportInput{Shift: store.ShiftUsage{Team: "bronze", Runs: sampleRuns()}, Links: ReportLinks{WorkItem: link}, Follow: link}
	body := usageReport(in)
	read, _, _ := strings.Cut(body, "<details>")
	if !strings.Contains(read, "[Follow this work]("+link+")") || strings.Count(body, link) != 1 {
		t.Errorf("the link is not shown once above the fold:\n%s", body)
	}
	in.Follow = ""
	if read, folded, _ := strings.Cut(usageReport(in), "<details>"); strings.Contains(read, link) || !strings.Contains(folded, link) {
		t.Errorf("without a private repository the link left the fold:\n%s", read+folded)
	}
}
