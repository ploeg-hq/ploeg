package gitlab

import (
	"context"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func TestOnlyAPrivateProjectIsPrivate(t *testing.T) {
	for project, want := range map[string]bool{
		`{"visibility":"private"}`: true, `{"visibility":"internal"}`: false, `{"visibility":"public"}`: false, `{}`: false,
	} {
		got, err := provider.RepositoryIsPrivate(context.Background(), repositoryForge(t, project, nil), "acme/internal/widgets")
		if err != nil || got != want {
			t.Errorf("%s: private = %v, err = %v, want %v", project, got, err, want)
		}
	}
	if private, err := provider.RepositoryIsPrivate(context.Background(), repositoryForge(t, `{}`, nil), "acme/other"); err == nil || private {
		t.Errorf("private = %v, err = %v for a project GitLab does not show, want an error", private, err)
	}
}
