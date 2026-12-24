package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/provider/clickup"
	"github.com/ploeg-hq/ploeg/pkg/provider/forgejo"
	"github.com/ploeg-hq/ploeg/pkg/provider/github"
	"github.com/ploeg-hq/ploeg/pkg/provider/githubissues"
	"github.com/ploeg-hq/ploeg/pkg/provider/gitlab"
	"github.com/ploeg-hq/ploeg/pkg/provider/vikunja"
)

const largestGitHubDelivery = 25 << 20

type blankBody struct{ read int64 }

func (b *blankBody) Read(p []byte) (int, error) {
	if b.read >= largestGitHubDelivery {
		return 0, io.EOF
	}
	for i := range p {
		p[i] = ' '
	}
	b.read += int64(len(p))
	return len(p), nil
}

func TestAnOversizedWebhookIsRefusedBeforeItsSignatureIsChecked(t *testing.T) {
	const (
		secret             = "webhook-secret"
		maxUnverifiedBytes = 4 << 20
	)
	log := slog.New(slog.DiscardHandler)
	h := (&Server{
		Store: testStore,
		Log:   log,
		Trackers: map[string]provider.TrackerProvider{
			"clickup": &clickup.Provider{Secret: secret},
			"github":  &githubissues.Provider{Secret: secret},
			"vikunja": &vikunja.Provider{Secret: secret},
		},
		Forges: map[string]provider.ForgeProvider{
			"forgejo": &forgejo.Provider{Secret: secret, Log: log},
			"github":  &github.Provider{Secret: secret},
			"gitlab":  &gitlab.Provider{Secret: secret},
		},
	}).Handler()
	for _, route := range []string{"tracker/clickup", "tracker/github", "tracker/vikunja", "forge/forgejo", "forge/github", "forge/gitlab"} {
		t.Run(route, func(t *testing.T) {
			body := &blankBody{}
			req := httptest.NewRequest(http.MethodPost, "/webhooks/"+route, body)
			req.ContentLength = -1
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("status %d, want 413", rec.Code)
			}
			if body.read > maxUnverifiedBytes {
				t.Errorf("ploegd read %d bytes of an unverified delivery", body.read)
			}
		})
	}
}
