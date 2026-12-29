package gitlab

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// AcknowledgeComment puts the eyes emoji on a merge request note, on a line of
// the diff or not. GitLab answers 404 when Ploeg's account already did.
func (p *Provider) AcknowledgeComment(ctx context.Context, repo string, mr int, id string) error {
	base, err := p.mergeRequestBase(repo, mr)
	if err != nil {
		return err
	}
	note, err := strconv.ParseInt(id, 10, 64)
	if err != nil || note <= 0 {
		return fmt.Errorf("gitlab: %q is not the id of a note", id)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/notes/%d/award_emoji?name=eyes", base, note), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if err := p.authorize(req); err != nil {
		return err
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusNotFound && strings.Contains(string(answer), "already been taken"):
		return nil
	}
	return fmt.Errorf("gitlab: note %d on %s!%d not marked as seen: HTTP %d: %s", note, repo, mr, resp.StatusCode, bytes.TrimSpace(answer))
}
