package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// Adapter is the harness seam: one Run per claim. The orchestrator
// (pkg/worker) owns everything around it — claim/lease/outcome reporting,
// git clone and identity, credential lifecycle, and PR-based outcome
// detection (the forge is ground truth for every harness, so outcome
// inference by PR poll lives OUTSIDE the adapter).
//
// ctx cancellation means the lease is lost: the adapter must kill its
// harness and return promptly.
//
// Session-protocol harnesses (ACP, backlog #64) implement Adapter
// directly; spawn-and-wait harnesses implement CommandAdapter and are
// lifted by RunCommand.
//
// ExpectsLLM distinguishes LLM-driven adapters (openhands, claude-code)
// from exec-only adapters — used by the orchestrator's outcome heuristics
// (VIK-586/VIK-597).
type Adapter interface {
	Name() string
	Run(ctx context.Context, spec TaskSpec, env RunEnv) (OutcomeReport, error)
	ExpectsLLM() bool
}

// RunEnv is everything the orchestrator provisions for one run.
type RunEnv struct {
	RepoDir    string // clone with git identity already configured; the harness's working directory
	ScratchDir string // task files, outcome artifacts
	Prompt     string // Ploeg's delivery-contract prompt (composed by the orchestrator, not the harness)
	BaseEnv    []string
	LLM        LLMEnv
	Stdout     io.Writer // pod log passthrough
	Stderr     io.Writer
	Checkpoint func(work.Checkpoint) // best-effort progress reporting; may be nil
	// Transcript records what the agent does for people to follow
	// (ADR-0090). Nil records nothing; an adapter that cannot see the
	// agent's activity leaves it alone.
	Transcript *transcript.Recorder
	Log        *slog.Logger
	// IdleTimeout ends a spawned harness that shows no activity for this
	// long, returning ErrIdle. Zero disables the watchdog.
	IdleTimeout time.Duration
	// Activity is the clock the idle watchdog reads. Output on stdout or
	// stderr touches it; the orchestrator may touch it for other signs of
	// life, such as model traffic. Nil means output alone counts.
	Activity *Activity
	// RemoteSession records and follows a session that runs outside the
	// worker, such as a Claude Code session in a Team's self-hosted
	// environment (ADR-0084). Nil = the worker offers none.
	RemoteSession RemoteSessionAPI
	// AgentInfo receives the agent's own name and version when it
	// identifies itself, such as in an ACP initialize response (ADR-0097).
	// Nil = the worker records none.
	AgentInfo func(HarnessAgent)
	// PromptStarted receives the moment the agent's prompt starts and the
	// limits that stop it (ADR-0114). Nil = the worker records none.
	PromptStarted func(PromptStart)
	// CatchUp is called once when the agent's prompt turn ends on its own,
	// before the session closes. A non-empty answer is what changed on the
	// board since the Run's briefing, sent to the agent as one further
	// prompt turn by an adapter that can take one (ADR-0124). Nil, or an
	// adapter with a single turn, sends nothing.
	CatchUp func(context.Context) string
	// Undelivered is called once when a writing agent ended its turn, with the
	// report it left so far. A non-empty answer names the work that would be
	// lost with the checkout and is sent to the agent as one further prompt
	// turn by an adapter that can take one. Nil, or an adapter with a single
	// turn, sends nothing.
	Undelivered func(context.Context, OutcomeReport) string
	// PluginDirs are Claude Code plugins the worker installed for this Run
	// from the Team's declaration (ADR-0139). An adapter that cannot load
	// Claude Code plugins ignores them.
	PluginDirs []string
	// Spawner starts the harness and every process it needs where the
	// harness runs (ADR-0138). Nil starts them as the worker's children.
	Spawner Spawner
	// Yield is closed when a person asked the Run to yield (ADR-0142). An
	// adapter that implements Yielder stops the agent at its next safe point
	// and returns ErrYielded; any other adapter ignores it. Nil never closes.
	Yield <-chan struct{}
	// Writes is true for a Run that delivers a change: it edits its clone,
	// commits, pushes and opens or updates the pull request. An adapter that
	// writes the harness's own permission rules allows that only to a writer
	// (ADR-0208).
	Writes bool
	// Scripts are the scripts the Run's prompt tells the agent to run, such
	// as the verification and the fast check. An adapter that writes the
	// harness's own permission rules allows each (ADR-0208).
	Scripts []Script
	// Inbox holds what the worker wants the agent to read while it works
	// (ADR-0220). An adapter whose agent takes a message during a turn hands
	// each one over at the agent's next step; any other adapter ignores it.
	// Nil when the Run gets no messages.
	Inbox *Inbox
}

// Script is a script the worker wrote for the Run: the environment variable
// that names it and its path.
type Script struct {
	Env  string
	Path string
}

// Yielder is implemented by an Adapter that can stop its agent at a safe
// point when RunEnv.Yield closes, leaving the checkout as the agent left it
// between two steps (ADR-0142). The worker tells ploegd at its claim, so a
// take-over of a Run whose Harness cannot yield is refused before anything
// changes.
type Yielder interface {
	Yields() bool
}

// AdapterYields reports whether a can stop at a safe point for a person.
func AdapterYields(a Adapter) bool {
	y, ok := a.(Yielder)
	return ok && y.Yields()
}

// ErrYielded is what an Adapter returns when it stopped its agent because
// RunEnv.Yield closed. The report it returns with it describes the agent's
// work up to that point.
var ErrYielded = errors.New("the Run yielded to a person")

// PromptStart is when a Run's prompt started and the limits that stop it.
// Prompt is the most the prompt may run from At and Idle how long the agent
// may show no activity before a watchdog stops it. Zero is no limit.
type PromptStart struct {
	At     time.Time
	Prompt time.Duration
	Idle   time.Duration
	// Tools are the tools the agent is connected to beside its own.
	Tools []work.EquippedTool
}

// ReportPromptStart tells env.PromptStarted that the prompt starts now. The
// prompt limit is the earlier of prompt and the deadline of ctx, because
// whichever comes first stops the Run.
func ReportPromptStart(ctx context.Context, env RunEnv, prompt, idle time.Duration) {
	if env.PromptStarted == nil {
		return
	}
	now := time.Now()
	if deadline, ok := ctx.Deadline(); ok {
		left := max(deadline.Sub(now), 0)
		if prompt <= 0 || left < prompt {
			prompt = left
		}
	}
	env.PromptStarted(PromptStart{At: now, Prompt: max(prompt, 0), Idle: max(idle, 0), Tools: env.LLM.ConnectedTools()})
}

// PromptLimiter is implemented by an Adapter that stops its prompt by limits
// of its own rather than the worker's idle watchdog. Prompt is the adapter's
// own most the prompt may run and Idle how long the agent may show no
// activity; zero is none. The worker states them in the Run's prompt
// (ADR-0133).
type PromptLimiter interface {
	PromptLimits() (prompt, idle time.Duration)
}

// RemoteSessionAPI is the worker's view of ploegd's record of a remote
// session.
type RemoteSessionAPI interface {
	Record(ctx context.Context, s RemoteSession) error
	State(ctx context.Context) (RemoteSessionState, error)
}

// RemoteSession is a session an adapter dispatched for its Run.
type RemoteSession struct {
	EnvironmentID, SessionID     string
	BaseBranch, Title, Reference string
}

// RemoteSessionState is what the session's runner reported. Reported is
// false until the runner reported that the session ended.
type RemoteSessionState struct {
	Reported     bool
	ExitReason   string
	PushedCommit string
	PullRequest  string
	FinalMessage string
	// Usage is what the runner counted, nil when it counted none.
	Usage *Usage
}

// ErrIdle is returned by RunCommand when its idle watchdog ended a harness.
var ErrIdle = harnessError("harness showed no activity (no output, no model traffic) within its idle timeout")

// LLMEnv is the harness-neutral LLM wiring for one run. Adapters translate
// it into harness-native env names (LLM_* for OpenHands, ANTHROPIC_* for
// Claude Code). The same values are also present in BaseEnv under the LLM_*
// names for harnesses that read them directly.
type LLMEnv struct {
	APIKey  string // per-run minted key; "" = the harness image authenticates itself
	BaseURL string // OpenAI-compatible base URL (LLM_BASE_URL passthrough)
	Model   string // model name with proxy prefixes stripped
	TraceID string // ploeg-<12hex>
	// MCPURL is the model gateway's MCP endpoint, set only when the Run's key
	// was minted with MCP access groups. An adapter that supports it connects
	// to this one server with APIKey and to no other (ADR-0078). "" = no MCP.
	MCPURL string
	// MCPAccessGroups are the groups of the gateway's own MCP servers that
	// the Run's key was minted with, which MCPURL serves.
	MCPAccessGroups []string
	// MCPServers are the registered MCP servers the Run reaches through its
	// credential gateway (ADR-0199): each at the gateway's URL, with APIKey,
	// the Run's capability, as its bearer. No server credential is here.
	MCPServers []MCPServer
}

// ConnectedTools names what an adapter that supports MCP connects to: each
// registered server by its key and each access group of the gateway's own
// servers. It is empty without a key, because no adapter connects without one.
func (l LLMEnv) ConnectedTools() []work.EquippedTool {
	if l.APIKey == "" {
		return nil
	}
	var out []work.EquippedTool
	for _, s := range l.MCPServers {
		out = append(out, work.EquippedTool{Name: s.Name, Source: work.ToolsFromRegistry})
	}
	if l.MCPURL != "" {
		for _, group := range l.MCPAccessGroups {
			out = append(out, work.EquippedTool{Name: group, Source: work.ToolsFromGateway})
		}
	}
	return out
}

// WithoutTools is l for an agent that connects to no MCP server.
func (l LLMEnv) WithoutTools() LLMEnv {
	l.MCPURL, l.MCPAccessGroups, l.MCPServers = "", nil, nil
	return l
}

// MCPServer is one MCP server a harness connects to through the gateway.
type MCPServer struct {
	Name string
	URL  string
}

// CommandAdapter is the spawn-and-wait sub-contract: prepare task input,
// hand back one invocation, interpret the process result. RunCommand lifts
// it to Adapter.
type CommandAdapter interface {
	Name() string
	// Prepare writes harness-specific task input (under env.ScratchDir) and
	// returns the invocation to exec in env.RepoDir.
	Prepare(spec TaskSpec, env RunEnv) (Invocation, error)
	// ParseOutcome maps the process result to a report. Return the zero
	// value to signal "no structured output" — the orchestrator then falls
	// back to forge ground truth and exit-code heuristics.
	ParseOutcome(spec TaskSpec, res ExecResult) (OutcomeReport, error)
	// ExpectsLLM reports whether this adapter is LLM-driven (true for
	// openhands/claudecode, false for exec). Used by the orchestrator's
	// outcome heuristics (VIK-586/VIK-597).
	ExpectsLLM() bool
}

// Invocation is one harness process to run.
type Invocation struct {
	Argv     []string // argv[0] = binary on PATH or absolute path
	ExtraEnv []string // appended to RunEnv.BaseEnv
	// OutcomeFile optionally names a file the harness is expected to write
	// its OutcomeReport JSON to; RunCommand stats it into ExecResult.
	OutcomeFile string
	// CaptureStdout buffers the process stdout (bounded) into
	// ExecResult.Stdout for adapters that parse a structured result
	// envelope. Output still passes through to RunEnv.Stdout either way.
	CaptureStdout bool
	// Converse, when set, talks with the process over its stdin and stdout
	// until stdout ends. RunCommand then passes only what Converse writes to
	// log on to RunEnv.Stdout, and what it returns is ExecResult.Stdout.
	Converse func(ctx context.Context, stdin io.WriteCloser, stdout io.Reader, log io.Writer) []byte
}

// ExecResult is what a finished harness process left behind.
type ExecResult struct {
	ExitCode    int
	Err         error  // exec error (incl. ctx cancellation), nil on exit 0
	LogTail     []byte // last 8 KiB of combined output
	Stdout      []byte // captured stdout when Invocation.CaptureStdout, else nil
	OutcomeFile string // Invocation.OutcomeFile if declared AND present, else ""
}

// maxCapturedStdout bounds ExecResult.Stdout so a runaway harness cannot
// exhaust worker memory.
const maxCapturedStdout = 1 << 20 // 1 MiB

// RunCommand lifts a CommandAdapter to Adapter: exec the invocation in
// RepoDir, tee output into an 8 KiB tail, then hand the result to
// ParseOutcome. A ParseOutcome error downgrades to "no structured signal"
// (logged), never masks the exec error.
func RunCommand(ca CommandAdapter) Adapter { return commandRunner{ca} }

type commandRunner struct{ ca CommandAdapter }

func (r commandRunner) Name() string     { return r.ca.Name() }
func (r commandRunner) ExpectsLLM() bool { return r.ca.ExpectsLLM() }

func (r commandRunner) Run(ctx context.Context, spec TaskSpec, env RunEnv) (OutcomeReport, error) {
	inv, err := r.ca.Prepare(spec, env)
	if err != nil {
		return OutcomeReport{}, err
	}
	if len(inv.Argv) == 0 {
		return OutcomeReport{}, errEmptyArgv
	}

	runCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	var tail TailBuffer
	activity := env.Activity
	if activity == nil {
		activity = NewActivity()
	}
	activity.Touch()
	stdout := io.MultiWriter(nonNil(env.Stdout), &tail, activity)
	var captured *limitBuffer
	if inv.CaptureStdout {
		captured = &limitBuffer{max: maxCapturedStdout}
		stdout = io.MultiWriter(nonNil(env.Stdout), &tail, captured, activity)
	}

	if env.IdleTimeout > 0 {
		go watchIdle(runCtx, stop, activity, env.IdleTimeout)
	}
	res := ExecResult{ExitCode: -1}
	log := io.MultiWriter(nonNil(env.Stdout), &tail)
	said, saying := io.Pipe()
	if inv.Converse != nil {
		stdout = io.MultiWriter(saying, activity)
	}
	proc, runErr := env.spawner().Start(runCtx, Command{
		Argv:   inv.Argv,
		Dir:    env.RepoDir,
		Env:    append(append([]string{}, env.BaseEnv...), inv.ExtraEnv...),
		Stdin:  inv.Converse != nil,
		Stdout: stdout,
		Stderr: io.MultiWriter(nonNil(env.Stderr), &tail, activity),
	})
	if runErr == nil {
		ReportPromptStart(runCtx, env, 0, env.IdleTimeout)
		if inv.Converse != nil {
			hangUp := converse(runCtx, inv.Converse, proc, said, saying, log)
			res.ExitCode, runErr = proc.Wait()
			res.Stdout = hangUp()
		} else {
			res.ExitCode, runErr = proc.Wait()
		}
	}
	if errors.Is(context.Cause(runCtx), ErrIdle) {
		runErr = fmt.Errorf("%w after %s: %v", ErrIdle, env.IdleTimeout, runErr)
	}

	res.Err, res.LogTail = runErr, tail.Bytes()
	if captured != nil && inv.Converse == nil {
		res.Stdout = captured.buf.Bytes()
	}
	if inv.OutcomeFile != "" {
		if _, statErr := os.Stat(inv.OutcomeFile); statErr == nil {
			res.OutcomeFile = inv.OutcomeFile
		}
	}

	report, parseErr := r.ca.ParseOutcome(spec, res)
	if parseErr != nil {
		if env.Log != nil {
			env.Log.Warn("harness outcome parse failed; falling back to heuristics",
				"adapter", r.ca.Name(), "err", parseErr)
		}
		return OutcomeReport{}, runErr
	}
	return report, runErr
}

// converse starts talk over a pipe that stdout feeds and returns the function
// that ends the pipe, waits for talk and returns its answer.
func converse(ctx context.Context, talk func(context.Context, io.WriteCloser, io.Reader, io.Writer) []byte, proc Process, stdout *io.PipeReader, end *io.PipeWriter, log io.Writer) func() []byte {
	answer := make(chan []byte, 1)
	go func() {
		said := talk(ctx, proc.Stdin(), stdout, log)
		_, _ = io.Copy(io.Discard, stdout)
		answer <- said
	}()
	return func() []byte {
		_ = end.Close()
		return <-answer
	}
}

const processWaitDelay = 10 * time.Second

// Activity records when a harness last showed a sign of life. It is safe for
// concurrent use, and every Write touches it.
type Activity struct{ last atomic.Int64 }

// NewActivity returns an Activity touched now.
func NewActivity() *Activity {
	a := &Activity{}
	a.Touch()
	return a
}

func (a *Activity) Write(p []byte) (int, error) {
	a.Touch()
	return len(p), nil
}

// Touch records a sign of life now. A nil Activity ignores it.
func (a *Activity) Touch() {
	if a != nil {
		a.last.Store(time.Now().UnixNano())
	}
}

// IdleFor is how long ago the last sign of life was.
func (a *Activity) IdleFor() time.Duration {
	return time.Since(time.Unix(0, a.last.Load()))
}

func watchIdle(ctx context.Context, stop context.CancelCauseFunc, activity *Activity, limit time.Duration) {
	every := min(limit/4, 5*time.Second)
	every = max(every, 10*time.Millisecond)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if activity.IdleFor() >= limit {
				stop(ErrIdle)
				return
			}
		}
	}
}

type harnessError string

func (e harnessError) Error() string { return string(e) }

const errEmptyArgv = harnessError("harness adapter returned an empty argv")

func nonNil(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}

// TailBuffer keeps the last 8 KiB written — enough for a stuck reason.
//
// Safe for concurrent use. RunCommand only reads it after cmd.Run() returns,
// but a session adapter (ACP) pumps stderr on its own goroutine and may read
// the tail on an early-return path while that pump is still writing. The race
// detector found exactly that; a mutex here fixes it for every adapter rather
// than asking each one to remember.
type TailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (t *TailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 8192 {
		t.buf = t.buf[len(t.buf)-8192:]
	}
	return len(p), nil
}

// Bytes returns a COPY: handing out the live slice would let a caller read it
// while the next Write reslices underneath them.
func (t *TailBuffer) Bytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]byte(nil), t.buf...)
}

// limitBuffer keeps the first max bytes written and drops the rest.
type limitBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		if len(p) > room {
			l.buf.Write(p[:room])
		} else {
			l.buf.Write(p)
		}
	}
	return len(p), nil
}

func (env RunEnv) spawner() Spawner {
	if env.Spawner != nil {
		return env.Spawner
	}
	return NewLocalSpawner()
}
