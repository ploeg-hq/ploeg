package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ploeg-hq/ploeg/pkg/operatorclient"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
)

func registerAgentTools(srv *mcp.Server, s *server, readOnly func(string) *mcp.ToolAnnotations) {
	mcp.AddTool(srv, &mcp.Tool{Name: "ploeg_run_steps", Title: "A Run's steps", Annotations: readOnly("A Run's steps"),
		Description: "What an agent did in one Run and what went wrong. show=failed (default) lists the tool calls that failed or missed a program, each with its reason, what was run and what it answered; show=skills the skills it opened; show=all every call, without text. Use it to find out why a Run failed, was slow or went the wrong way. runId comes from ploeg_get_work or ploeg_recent_runs."}, s.runSteps)
	mcp.AddTool(srv, &mcp.Tool{Name: "ploeg_agents", Title: "How agents do", Annotations: readOnly("How agents do"),
		Description: "How each agent (OpenHands, OpenCode, Claude Code and so on, per version and model) did in a window: Runs that failed or got stuck, tool calls that failed and why, programs its image lacks, time in tools against the whole Run, and which offered skills it opened. Use it to compare agents and to find what to fix in their images or instructions."}, s.agents)
}

type runStepsIn struct {
	RunID string `json:"runId"`
	Show  string `json:"show,omitempty" jsonschema:"failed (default), skills or all"`
	Limit int    `json:"limit,omitempty" jsonschema:"1 to 200; default 30"`
}

type untrustedStep struct {
	Input  string `json:"input,omitempty"`
	Output string `json:"output,omitempty" jsonschema:"the start and the end of what the call answered"`
}

type stepLine struct {
	Seq            int64          `json:"seq" jsonschema:"position in the Run's transcript"`
	At             string         `json:"at"`
	Seconds        float64        `json:"seconds"`
	Tool           string         `json:"tool"`
	Program        string         `json:"program,omitempty"`
	Skill          string         `json:"skill,omitempty"`
	Status         string         `json:"status"`
	ExitCode       *int           `json:"exitCode,omitempty"`
	Failure        string         `json:"failure,omitempty" jsonschema:"why it failed; nonzero_exit alone is often no fault, such as a search that found nothing"`
	MissingProgram string         `json:"missingProgram,omitempty" jsonschema:"a program the agent's image lacks; other means one outside Ploeg's list"`
	Untrusted      *untrustedStep `json:"untrusted,omitempty"`
}

type runStepsOut struct {
	Summary  string     `json:"summary"`
	Steps    []stepLine `json:"steps"`
	More     bool       `json:"more" jsonschema:"true when the Run has more of these steps than limit"`
	UpToDate bool       `json:"upToDate" jsonschema:"false while Ploeg still reads the newest steps; ask again in a minute"`
}

func (s *server) runSteps(ctx context.Context, _ *mcp.CallToolRequest, in runStepsIn) (*mcp.CallToolResult, runStepsOut, error) {
	var out runStepsOut
	show := store.ToolCallsShown(in.Show)
	if show == "" {
		show = store.ToolCallsFailed
	}
	page, err := s.c.ToolCalls(ctx, in.RunID, show, bounded(in.Limit, 30, 200))
	if err != nil {
		return nil, out, explain(err)
	}
	var texts map[int64]untrustedStep
	withheld := false
	if show == store.ToolCallsFailed && len(page.ToolCalls) > 0 {
		texts, err = s.stepTexts(ctx, in.RunID, page.ToolCalls)
		if withheld = errors.Is(err, operatorclient.ErrForbidden); err != nil && !withheld {
			return nil, out, explain(err)
		}
	}
	out.Steps, out.More, out.UpToDate = make([]stepLine, 0, len(page.ToolCalls)), page.HasMore, page.UpToDate
	reasons := map[string]int{}
	for _, c := range page.ToolCalls {
		line := stepLine{Seq: c.Seq, At: stamp(&c.StartedAt), Tool: orKind(c), Program: c.Program, Skill: c.Skill, Status: c.Status,
			ExitCode: c.ExitCode, Failure: c.Failure, MissingProgram: c.MissingProgram}
		if c.FinishedAt != nil {
			line.Seconds = cents(c.FinishedAt.Sub(c.StartedAt).Seconds())
		}
		if text, told := texts[c.Seq]; told {
			line.Untrusted = &text
		}
		if c.Failure != "" {
			reasons[c.Failure]++
		}
		out.Steps = append(out.Steps, line)
	}
	out.Summary = fmt.Sprintf("%d steps%s.", len(out.Steps), counted(reasons))
	if withheld {
		out.Summary += " This Operator Consumer may not read what agents ran and got back."
	}
	return nil, out, nil
}

func orKind(c store.OperatorToolCall) string {
	if c.Tool == "" {
		return c.Kind
	}
	return c.Tool
}

func counted(reasons map[string]int) string {
	var parts []string
	for _, symptom := range append(transcript.Symptoms(), "nonzero_exit", "other") {
		if n := reasons[string(symptom)]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, symptom))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return ": " + strings.Join(parts, ", ")
}

const transcriptPage = 500

// stepTexts reads what the calls were given and answered from the Run's
// transcript, by the seq each call starts with.
func (s *server) stepTexts(ctx context.Context, runID string, calls []store.OperatorToolCall) (map[int64]untrustedStep, error) {
	wanted := map[int64]bool{}
	for _, c := range calls {
		wanted[c.Seq] = true
	}
	starts := map[string]int64{}
	texts := map[int64]untrustedStep{}
	after, last := calls[0].Seq-1, calls[len(calls)-1].Seq
	for {
		page, err := s.c.Transcript(ctx, runID, after, transcriptPage)
		if err != nil {
			return nil, err
		}
		for _, e := range page.Entries {
			if wanted[e.Seq] {
				starts[e.ToolCallID] = e.Seq
			}
			seq, ours := starts[e.ToolCallID]
			if !ours {
				continue
			}
			text := texts[seq]
			if e.Input != "" {
				text.Input = clip(e.Input, 300)
			}
			if e.Kind == transcript.KindToolOutput {
				text.Output = ends(e.Text, 600)
			}
			texts[seq] = text
		}
		done := page.NextAfter > last && texts[last].Output != ""
		if !page.HasMore || done {
			return texts, nil
		}
		after = page.NextAfter
	}
}

func ends(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	from := len(s) - n/2
	for from < len(s) && !utf8Start(s[from]) {
		from++
	}
	return clip(s, n/2) + "\n" + s[from:]
}

type agentsIn struct {
	Window string `json:"window,omitempty" jsonschema:"24h, 7d or 30d; default 7d"`
	Team   string `json:"team,omitempty"`
}

type agentsOut struct {
	Summary string                      `json:"summary"`
	Window  string                      `json:"window"`
	Agents  []store.OperatorAgentHealth `json:"agents"`
}

func (s *server) agents(ctx context.Context, _ *mcp.CallToolRequest, in agentsIn) (*mcp.CallToolResult, agentsOut, error) {
	var out agentsOut
	got, err := s.c.Agents(ctx, in.Window, in.Team)
	if err != nil {
		return nil, out, explain(err)
	}
	out.Window, out.Agents = got.Window, got.Agents
	lines := make([]string, 0, len(got.Agents))
	for _, a := range got.Agents {
		lines = append(lines, fmt.Sprintf("%s: %d Runs, %d failed or stuck, %d of %d tool calls failed", a.Agent, a.Runs, a.FailedRuns+a.StuckRuns, a.FailedCalls, a.Calls))
	}
	out.Summary = "No Runs in " + out.Window + "."
	if len(lines) > 0 {
		out.Summary = strings.Join(lines, "; ") + "."
	}
	return nil, out, nil
}
