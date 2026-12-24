package worker

import (
	"bytes"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
)

const (
	maxPushAnswerBytes  = 64 << 10
	maxPushRefusalRunes = 300
)

// pushAnswers keeps which commits a Run pushed and why its newest push was
// refused. The agent reads the refusal in its terminal; without this, the
// person who finds nothing delivered does not learn of it.
type pushAnswers struct {
	mu      sync.Mutex
	refusal string
	sent    []string
}

func (p *pushAnswers) sending(push pushCommands) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, u := range push.updates {
		p.sent = append(p.sent, strings.ToLower(u.newID))
	}
}

// headByOther reports whether head, new since before, is no commit this Run
// pushed. A Run whose pushes Ploeg does not see reports false.
func (p *pushAnswers) headByOther(head string, before ...string) bool {
	if p == nil || head == "" || slices.ContainsFunc(before, func(b string) bool { return strings.EqualFold(b, head) }) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return !slices.Contains(p.sent, strings.ToLower(head))
}

func (p *pushAnswers) sentNothing() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.sent) == 0
}

func (p *pushAnswers) lastRefusal() string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refusal
}

func (p *pushAnswers) settled(refusal string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refusal = refusal
}

func (p *pushAnswers) hear(resp *http.Response) {
	if p == nil || resp.Request == nil || resp.StatusCode != http.StatusOK || !isReceivePack(resp.Request) {
		return
	}
	resp.Body = &heardAnswer{ReadCloser: resp.Body, to: p}
}

type heardAnswer struct {
	io.ReadCloser
	to    *pushAnswers
	heard bytes.Buffer
	once  sync.Once
}

func (h *heardAnswer) Read(b []byte) (int, error) {
	n, err := h.ReadCloser.Read(b)
	h.heard.Write(b[:min(n, maxPushAnswerBytes-h.heard.Len())])
	if err != nil {
		h.once.Do(h.settle)
	}
	return n, err
}

func (h *heardAnswer) settle() {
	refusal, answered := forgeRefusal(h.heard.Bytes())
	if !answered {
		return
	}
	if refusal != "" {
		refusal = "the forge refused it: " + refusal
	}
	h.to.settled(refusal)
}

// forgeRefusal reads the result of a push: what the forge said when it refused
// a ref, or nothing when it took them all. answered is false when answer
// holds no result.
func forgeRefusal(answer []byte) (refusal string, answered bool) {
	var said, report strings.Builder
	for r := bytes.NewReader(answer); ; {
		payload, flush, err := readPktLine(r)
		if err != nil || flush {
			break
		}
		if text, ok := strings.CutPrefix(payload, sideBandMessage); ok {
			said.WriteString(text)
		} else if text, ok := strings.CutPrefix(payload, sideBandReport); ok {
			report.WriteString(text)
		}
	}
	why := ""
	for r := strings.NewReader(report.String()); ; {
		line, flush, err := readPktLine(r)
		if err != nil || flush {
			break
		}
		answered = true
		if ref, ok := strings.CutPrefix(strings.TrimSpace(line), "ng "); ok {
			_, why, _ = strings.Cut(ref, " ")
			why = strings.TrimSpace(why)
		}
	}
	if why == "" {
		return "", answered
	}
	var lines []string
	for _, line := range strings.Split(said.String(), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "GL-HOOK-ERR:"))
		if strings.Trim(line, "=") != "" {
			lines = append(lines, line)
		}
	}
	text := strings.Join(append(lines, "("+why+")"), " ")
	if runes := []rune(text); len(runes) > maxPushRefusalRunes {
		text = string(runes[:maxPushRefusalRunes]) + "…"
	}
	return text, true
}
