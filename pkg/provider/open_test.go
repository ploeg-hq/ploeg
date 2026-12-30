package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type openingForge struct {
	statuslessForge
	open     []int
	merged   bool
	ancestry error
	opened   []NewPullRequest
}

func (f *openingForge) OpenPullRequests(context.Context, string, string) ([]int, error) {
	return f.open, nil
}

func (f *openingForge) ClosePullRequest(context.Context, string, int) error { return nil }

func (f *openingForge) IsAncestor(context.Context, string, string, string) (bool, error) {
	return f.merged, f.ancestry
}

func (f *openingForge) PullRequestURL(_ context.Context, _ string, pr int) (string, error) {
	return fmt.Sprintf("pulls/%d", pr), nil
}

func (f *openingForge) OpenPullRequest(_ context.Context, _ string, pr NewPullRequest) (string, error) {
	f.opened = append(f.opened, pr)
	return "pulls/99", nil
}

func TestEnsurePullRequest(t *testing.T) {
	pr := NewPullRequest{Branch: "agent/vik-1", Base: "main", Title: "t", Body: "b"}
	for _, c := range []struct {
		name   string
		forge  *openingForge
		link   string
		err    error
		opened int
	}{
		{"one is open", &openingForge{open: []int{7}}, "pulls/7", nil, 0},
		{"none is open", &openingForge{}, "pulls/99", nil, 1},
		{"the branch holds nothing new", &openingForge{merged: true}, "", ErrNothingPushed, 0},
		{"the branch was never pushed", &openingForge{ancestry: fmt.Errorf("compare: %w", ErrNoSuchRef)}, "", ErrNothingPushed, 0},
	} {
		link, err := EnsurePullRequest(context.Background(), c.forge, "acme/widgets", pr)
		if link != c.link || !errors.Is(err, c.err) || len(c.forge.opened) != c.opened {
			t.Errorf("%s: %q, %v with %d opened; want %q, %v and %d", c.name, link, err, len(c.forge.opened), c.link, c.err, c.opened)
		}
	}
	down := errors.New("HTTP 502")
	if _, err := EnsurePullRequest(context.Background(), &openingForge{ancestry: down}, "acme/widgets", pr); !errors.Is(err, down) || errors.Is(err, ErrNothingPushed) {
		t.Errorf("a forge that is down reads as %v; it must not read as nothing pushed", err)
	}
	if _, err := EnsurePullRequest(context.Background(), statuslessForge{}, "acme/widgets", pr); err == nil || !strings.Contains(err.Error(), "cannot open") {
		t.Errorf("a forge without the capability answers %v", err)
	}
}
