package gitlab

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

const (
	jobLogReadLimit = 100 << 20
	jobLogRawTail   = 256 << 10
)

var (
	jobPage          = regexp.MustCompile(`/-/jobs/(\d+)/?$`)
	scriptSectionEnd = regexp.MustCompile(`section_end:\d+:(?:step_script|build_script)\b`)
	sectionMarker    = regexp.MustCompile(`section_(?:start|end):\d+:[^\s\x1b]*`)
	terminalEscape   = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	runnerTimestamp  = regexp.MustCompile(`(?m)^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d+Z \d{2}[OE]([ +])?`)
)

// CIJobLog returns the end of the log of the job behind check, from
// GET /projects/:id/jobs/:job_id/trace: whole lines of at most maxBytes
// together, without terminal colours and the runner's own marks. The log ends
// where the job's script ended, so the runner's clean-up does not push the
// failure out. It is empty for a check that is no GitLab job of its own.
func (p *Provider) CIJobLog(ctx context.Context, repo string, check provider.CommitCheck, maxBytes int) (string, error) {
	if err := validRepo(repo); err != nil {
		return "", err
	}
	page := jobPage.FindStringSubmatch(check.TargetURL)
	if page == nil {
		return "", nil
	}
	endpoint := fmt.Sprintf("%s/api/v4/projects/%s/jobs/%s/trace", strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), page[1])
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	if err := p.authorize(req); err != nil {
		return "", err
	}
	resp, err := p.withoutTokenElsewhere().Do(req)
	if err != nil {
		return "", fmt.Errorf("gitlab: log of job %s of %s: %w", page[1], repo, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("gitlab: log of job %s of %s: %w", page[1], repo, answeredStatus(resp.StatusCode))
	}
	raw, err := tail(io.LimitReader(resp.Body, jobLogReadLimit), jobLogRawTail)
	if err != nil {
		return "", fmt.Errorf("gitlab: log of job %s of %s: %w", page[1], repo, err)
	}
	return lastLines(readableJobLog(raw), maxBytes), nil
}

// withoutTokenElsewhere is the client for an answer GitLab may redirect to
// its object storage, which must not see the token.
func (p *Provider) withoutTokenElsewhere() *http.Client {
	c := *p.client()
	follow := c.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Host != via[0].URL.Host {
			req.Header.Del("PRIVATE-TOKEN")
		}
		if follow != nil {
			return follow(req, via)
		}
		if len(via) >= 10 {
			return fmt.Errorf("stopped after %d redirects", len(via))
		}
		return nil
	}
	return &c
}

func tail(r io.Reader, size int) ([]byte, error) {
	var kept []byte
	chunk := make([]byte, 32<<10)
	for {
		n, err := r.Read(chunk)
		kept = append(kept, chunk[:n]...)
		if len(kept) > 2*size {
			kept = append(kept[:0], kept[len(kept)-size:]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if len(kept) > size {
		kept = kept[len(kept)-size:]
	}
	return kept, nil
}

func readableJobLog(raw []byte) string {
	if ends := scriptSectionEnd.FindAllIndex(raw, -1); len(ends) > 0 {
		raw = raw[:ends[len(ends)-1][0]]
	}
	text := strings.ToValidUTF8(string(bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))), "")
	text = terminalEscape.ReplaceAllString(sectionMarker.ReplaceAllString(text, ""), "")
	text = runnerTimestamp.ReplaceAllString(text, "")
	var kept []string
	repeated := 0
	closeRepeat := func() {
		if repeated > 0 {
			kept = append(kept, fmt.Sprintf("(the line above %d more times)", repeated))
		}
		repeated = 0
	}
	last := ""
	for _, line := range strings.Split(text, "\n") {
		line = shownLine(line)
		if line == last {
			if line != "" {
				repeated++
			}
			continue
		}
		closeRepeat()
		kept, last = append(kept, line), line
	}
	closeRepeat()
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// shownLine is what a terminal leaves of line after its carriage returns,
// with which a progress bar writes over itself.
func shownLine(line string) string {
	line = strings.TrimRight(line, " \t\r")
	return strings.TrimRight(line[strings.LastIndex(line, "\r")+1:], " \t")
}

func lastLines(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	cut := text[len(text)-maxBytes:]
	if i := strings.IndexByte(cut, '\n'); i >= 0 {
		return cut[i+1:]
	}
	return strings.ToValidUTF8(cut, "")
}
