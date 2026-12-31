// Package agentserver runs OpenHands through its Agent Server, the interface
// OpenHands maintains for orchestrators (ADR-0211). The worker starts the
// server where the harness runs, holds one conversation with it over the
// loopback, and stops it with the Run.
package agentserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	// Name is the harness's name in PLOEG_HARNESS.
	Name = "openhands-agent-server"
	// DefaultBin is the program of the openhands-agent-server package.
	DefaultBin = "agent-server"

	maxIterations    = 500
	maxOutputTokens  = 32000
	modelCallTimeout = 10 * time.Minute
)

// EarlierReasoning says what the agent does with the reasoning its model
// returned on earlier steps.
type EarlierReasoning string

const (
	// ReasoningSent sends it back on every step, as OpenCode, Qwen Code,
	// goose and Claude Code do. It is the default.
	ReasoningSent EarlierReasoning = "send"
	// ReasoningDropped leaves it out.
	ReasoningDropped EarlierReasoning = "drop"
)

// ParseEarlierReasoning reads the setting; "" is the default.
func ParseEarlierReasoning(s string) (EarlierReasoning, bool) {
	switch r := EarlierReasoning(s); r {
	case "":
		return ReasoningSent, true
	case ReasoningSent, ReasoningDropped:
		return r, true
	}
	return "", false
}

// Adapter drives one Agent Server per Run.
type Adapter struct {
	bin       string
	reasoning EarlierReasoning

	startTimeout, pollEvery, yieldGrace, termGrace, settle time.Duration

	findPort func() (int, error)
}

// portAttempts is how often the server gets another port when somebody else
// took the one that was free.
const portAttempts = 3

// New returns the harness; an empty bin is DefaultBin.
func New(bin string, reasoning EarlierReasoning) *Adapter {
	if bin == "" {
		bin = DefaultBin
	}
	return &Adapter{
		bin: bin, reasoning: reasoning,
		startTimeout: 3 * time.Minute, pollEvery: 500 * time.Millisecond,
		yieldGrace: time.Minute, termGrace: 10 * time.Second, settle: 15 * time.Second,
		findPort: freePort,
	}
}

func (a *Adapter) Name() string     { return Name }
func (a *Adapter) ExpectsLLM() bool { return true }

// Yields reports that a conversation can be paused between two steps
// (ADR-0142).
func (a *Adapter) Yields() bool { return true }

// session is what the worker learned about one conversation.
type session struct {
	id          string
	cursor      string
	lastMessage string
	toolCalls   int64
	toolsByKind map[string]int64
	begun       map[string]time.Time
	failure     *event
	usage       conversation
	// rested is the status the running turn came to rest in, "" while it goes
	// on, and restedAt when it did.
	rested   string
	restedAt time.Time
	// unheard are the messages sent during a turn (ADR-0220) that no step of
	// the agent has followed yet.
	unheard []sentMessage
	// deaf is true once the server refused such a message; what still waits
	// is told when the turn ends.
	deaf bool
}

// sentMessage is a message sent while the agent works. The server saves it
// between two steps, so the agent has read it once it acts after it was saved.
type sentMessage struct {
	harness.Message
	saved bool
}

var errServerExited = errors.New("the OpenHands Agent Server exited")

func (a *Adapter) Run(ctx context.Context, spec harness.TaskSpec, env harness.RunEnv) (harness.OutcomeReport, error) {
	log := env.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	outcomePath := harness.DropBoxPath(env.ScratchDir, spec.TraceID)
	_ = os.Remove(outcomePath)

	var tail harness.TailBuffer
	server, err := a.launch(ctx, spec, env, outcomePath, &tail)
	if err != nil {
		return notStarted(err, tail.Bytes()), err
	}
	defer server.stop(a.termGrace)

	s := &session{toolsByKind: map[string]int64{}, begun: map[string]time.Time{}}
	end := a.converse(ctx, spec, env, server, s, outcomePath, log)
	if s.id != "" {
		usageCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		if conv, err := server.conversation(usageCtx, s.id); err == nil {
			s.usage = conv
		}
		cancel()
	}
	server.stop(a.termGrace)

	report := outcome(ctx, s, end, tail.Bytes())
	box, boxErr := harness.ReadDropBox(outcomePath)
	if boxErr != nil {
		log.Warn("ignoring unreadable outcome drop box", "path", outcomePath, "err", boxErr)
		return report, end.err
	}
	return harness.MergeDropBox(report, box), end.err
}

// serverProcess is a running Agent Server and the client that talks to it.
type serverProcess struct {
	*client
	proc    harness.Process
	exited  chan struct{}
	exitErr error
}

func (p *serverProcess) stop(grace time.Duration) {
	select {
	case <-p.exited:
	default:
		_ = p.proc.Signal(syscall.SIGTERM)
		select {
		case <-p.exited:
		case <-time.After(grace):
		}
	}
	p.proc.Kill()
	<-p.exited
}

func (a *Adapter) launch(ctx context.Context, spec harness.TaskSpec, env harness.RunEnv, outcomePath string, tail io.Writer) (*serverProcess, error) {
	if env.LLM.Model == "" {
		return nil, errors.New("the OpenHands Agent Server needs a model")
	}
	state, err := os.MkdirTemp(env.ScratchDir, "openhands-agent-server-*")
	if err != nil {
		return nil, fmt.Errorf("create the Agent Server's state directory: %w", err)
	}
	modules := filepath.Join(state, "python")
	if err := writeGuard(modules); err != nil {
		return nil, err
	}
	for attempt := 1; ; attempt++ {
		port, err := a.findPort()
		if err != nil {
			return nil, fmt.Errorf("find a port for the Agent Server: %w", err)
		}
		p, err := a.launchOn(ctx, port, env, outcomePath, state, modules, tail)
		if attempt == portAttempts || !errors.Is(err, errServerExited) || !portTaken(port) {
			return p, err
		}
	}
}

func (a *Adapter) launchOn(ctx context.Context, port int, env harness.RunEnv, outcomePath, state, modules string, tail io.Writer) (*serverProcess, error) {
	key, err := sessionKey()
	if err != nil {
		return nil, err
	}
	spawner := env.Spawner
	if spawner == nil {
		spawner = harness.NewLocalSpawner()
	}
	output := io.MultiWriter(nonNil(env.Stderr), tail)
	proc, err := spawner.Start(context.WithoutCancel(ctx), harness.Command{
		Argv: []string{a.bin, "--host", "127.0.0.1", "--port", strconv.Itoa(port),
			"--extra-python-path", modules, "--import-modules", guardModule},
		Dir: env.RepoDir,
		Env: append(append([]string{}, env.BaseEnv...),
			harness.DropBoxEnv+"="+outcomePath,
			"OH_SESSION_API_KEYS_0="+key,
			"OH_CONVERSATIONS_PATH="+filepath.Join(state, "conversations"),
			"OH_WORKSPACE_PATH="+filepath.Join(state, "workspace"),
			"OH_BASH_EVENTS_DIR="+filepath.Join(state, "bash"),
			"OPENHANDS_PERSISTENCE_DIR="+filepath.Join(state, "persistence"),
			"TMUX_TMPDIR="+state,
			"OH_ENABLE_VSCODE=false", "OH_ENABLE_BROWSER=false", "OH_PRELOAD_TOOLS=false",
			"OPENHANDS_SUPPRESS_BANNER=1", "DO_NOT_TRACK=1", "LITELLM_LOCAL_MODEL_COST_MAP=True",
			// At INFO the server logs every poll.
			"LOG_LEVEL=WARNING", "LOG_JSON=true", "PYTHONUNBUFFERED=1",
		),
		Stdout: output, Stderr: output,
	})
	if err != nil {
		return nil, err
	}
	p := &serverProcess{
		client: newClient("http://127.0.0.1:"+strconv.Itoa(port), key),
		proc:   proc, exited: make(chan struct{}),
	}
	go func() {
		_, p.exitErr = proc.Wait()
		close(p.exited)
	}()
	if err := p.awaitReady(ctx, a.startTimeout); err != nil {
		p.stop(a.termGrace)
		return nil, err
	}
	if env.AgentInfo != nil {
		env.AgentInfo(harness.HarnessAgent{Name: "OpenHands Agent Server", Version: p.version(ctx)})
	}
	return p, nil
}

func (p *serverProcess) awaitReady(ctx context.Context, limit time.Duration) error {
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.exited:
			return fmt.Errorf("%w before it was ready: %v", errServerExited, p.exitErr)
		case <-deadline.C:
			return fmt.Errorf("the OpenHands Agent Server was not ready after %s", limit)
		case <-tick.C:
			if p.healthy(ctx) {
				return nil
			}
		}
	}
}

// ending is how a conversation came to rest.
type ending struct {
	status string // the conversation's own status, "" when it never came to rest
	err    error
}

func (e ending) finished() bool { return e.err == nil && e.status == statusFinished }

func (a *Adapter) converse(ctx context.Context, spec harness.TaskSpec, env harness.RunEnv, server *serverProcess, s *session, outcomePath string, log *slog.Logger) ending {
	conv, err := server.start(ctx, newStartRequest(env.RepoDir, env.Prompt, env.LLM, a.reasoning != ReasoningDropped))
	if err != nil {
		return ending{err: fmt.Errorf("start the conversation: %w", err)}
	}
	s.id = conv.ID
	env.Activity.Touch()
	if env.Checkpoint != nil {
		env.Checkpoint(work.Checkpoint{Phase: "agent_started", Branch: spec.Branch})
	}
	env.Transcript.Stage("Agent session started (" + Name + ")")
	harness.ReportPromptStart(ctx, env, 0, env.IdleTimeout)

	end := a.awaitRest(ctx, env, server, s, log)
	further := func(stage, prompt string, required bool) {
		log.Info(stage)
		env.Transcript.Stage(stage)
		if err := server.say(ctx, s.id, prompt); err != nil {
			log.Warn("the agent did not take a further message", "stage", stage, "err", err)
			return
		}
		next := a.awaitRest(ctx, env, server, s, log)
		if required || next.finished() || errors.Is(next.err, harness.ErrYielded) || ctx.Err() != nil {
			end = next
			return
		}
		// The work was done before this message, so a turn that goes wrong
		// here does not fail it.
		log.Warn("the agent did not finish what it was asked for", "asked", stage, "status", next.status, "err", next.err)
		s.failure = nil
	}
	if end.finished() && env.CatchUp != nil && !closed(env.Yield) {
		if prompt := env.CatchUp(ctx); prompt != "" {
			further("Catching up with the board before finishing", prompt, true)
		}
	}
	if end.finished() && env.Undelivered != nil && !closed(env.Yield) {
		box, _ := harness.ReadDropBox(outcomePath)
		if prompt := env.Undelivered(ctx, box); prompt != "" {
			further("Asking the agent to deliver the work it left in its checkout", prompt, false)
		}
	}
	if end.finished() && !closed(env.Yield) {
		if prompt := harness.AskForReport(env.Prompt, outcomePath); prompt != "" {
			further("Asking for the report the agent did not leave", prompt, false)
		}
	}
	if end.finished() && closed(env.Yield) {
		end.err = harness.ErrYielded
	}
	env.Transcript.Stage(end.sentence())
	return end
}

func (e ending) sentence() string {
	switch {
	case errors.Is(e.err, harness.ErrYielded):
		return "Stopped: a person took over the Run"
	case e.err != nil:
		return "Agent turn failed: " + e.err.Error()
	}
	return "Agent turn ended: " + e.status
}

const maxMisses = 20

// awaitRest follows the conversation until the turn that was just asked for
// comes to rest, recording what happens on the way.
//
// A turn begins with an execution_status event that says running, so a status
// left by the turn before is not taken for the end of this one. A conversation
// that shows no such event within the settle time is judged by its own status.
//
// Messages for the agent are sent as they arrive (ADR-0220). One that reaches
// the server as the agent finishes makes it go on without another running
// event, so a turn that finished with a message unheard is not over until the
// settle time passed.
func (a *Adapter) awaitRest(ctx context.Context, env harness.RunEnv, server *serverProcess, s *session, log *slog.Logger) ending {
	poll := time.NewTicker(a.pollEvery)
	defer poll.Stop()
	defer s.giveBackUnheard(env.Inbox)
	asked := time.Now()
	running := false
	s.rested = ""
	yield := env.Yield
	var yieldBy time.Time
	misses := 0
	for {
		var arrived <-chan struct{}
		if running && !s.deaf && yieldBy.IsZero() {
			arrived = env.Inbox.Arrived()
		}
		select {
		case <-ctx.Done():
			return ending{err: ctx.Err()}
		case <-server.exited:
			return ending{err: fmt.Errorf("%w during the Run: %w", errServerExited, orUnknown(server.exitErr))}
		case <-yield:
			yield = nil
			yieldBy = time.Now().Add(a.yieldGrace)
			log.Info("a person asked the Run to yield; pausing the agent after its current step")
			if err := server.pause(ctx, s.id); err != nil {
				log.Warn("the agent did not take the pause", "err", err)
			}
			continue
		case <-arrived:
			s.interject(ctx, env.Inbox, server, log)
			continue
		case <-poll.C:
		}

		status, err := a.follow(ctx, env, server, s, &running)
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			if misses++; misses >= maxMisses {
				return ending{err: fmt.Errorf("follow the conversation: %w", err)}
			}
			continue
		}
		misses = 0
		if status == "" && !running && time.Since(asked) > a.settle {
			if conv, err := server.conversation(ctx, s.id); err == nil && atRest(conv.Status) {
				status = conv.Status
			}
		}
		if status == statusFinished && yieldBy.IsZero() && len(s.unheard) > 0 && time.Since(s.restedAt) < a.settle {
			continue
		}
		if status != "" {
			if !yieldBy.IsZero() {
				return ending{status: status, err: harness.ErrYielded}
			}
			return ending{status: status}
		}
		if !yieldBy.IsZero() && time.Now().After(yieldBy) {
			log.Warn("the agent's step outlasted the yield grace; interrupting it", "grace", a.yieldGrace)
			_ = server.interrupt(ctx, s.id)
			return ending{status: statusPaused, err: harness.ErrYielded}
		}
		if env.IdleTimeout > 0 && env.Activity != nil && env.Activity.IdleFor() >= env.IdleTimeout {
			return ending{err: fmt.Errorf("%w after %s", harness.ErrIdle, env.IdleTimeout)}
		}
	}
}

// follow records every event since the last one seen and returns the status
// the turn came to rest in, "" while it goes on.
func (a *Adapter) follow(ctx context.Context, env harness.RunEnv, server *serverProcess, s *session, running *bool) (string, error) {
	for from := s.cursor; ; {
		page, err := server.events(ctx, s.id, from)
		if err != nil {
			return "", err
		}
		for _, e := range page.Items {
			if e.ID == s.cursor {
				continue
			}
			s.cursor = e.ID
			env.Activity.Touch()
			s.record(env.Transcript, e)
			s.hear(env.Inbox, e)
			switch status := e.status(); {
			case status == statusRunning:
				*running, s.rested = true, ""
			case *running && status == statusIdle && len(s.unheard) > 0:
			case *running && atRest(status):
				s.rested, s.restedAt = status, time.Now()
			}
		}
		if page.Next == "" {
			return s.rested, nil
		}
		if len(page.Items) == 0 {
			return "", fmt.Errorf("the Agent Server returned an empty page of events before %s", page.Next)
		}
		from = page.Next
	}
}

// interject sends the oldest waiting message to the working agent.
func (s *session) interject(ctx context.Context, inbox *harness.Inbox, server *serverProcess, log *slog.Logger) {
	m, waiting := inbox.Take()
	if !waiting {
		return
	}
	if err := server.say(ctx, s.id, m.Text); err != nil {
		log.Warn("the agent did not take a message during its turn; it waits for the end of the turn", "message", m.ID, "err", err)
		inbox.Return(m)
		s.deaf = true
		return
	}
	s.unheard = append(s.unheard, sentMessage{Message: m})
}

// hear notes that a sent message was saved, and that the agent read it when it
// acts after that.
func (s *session) hear(inbox *harness.Inbox, e event) {
	if len(s.unheard) == 0 {
		return
	}
	if e.Kind == kindMessage && e.Source == sourceUser {
		text := joined(e.LLMMessage.Content)
		for i := range s.unheard {
			if !s.unheard[i].saved && s.unheard[i].Text == text {
				s.unheard[i].saved, s.rested = true, ""
				return
			}
		}
		return
	}
	if e.Source != sourceAgent {
		return
	}
	s.unheard = slices.DeleteFunc(s.unheard, func(m sentMessage) bool {
		if m.saved {
			inbox.Told(m.Message)
		}
		return m.saved
	})
}

// giveBackUnheard returns the messages the agent never acted after, oldest
// first, so that the end of the turn tells it.
func (s *session) giveBackUnheard(inbox *harness.Inbox) {
	for _, m := range slices.Backward(s.unheard) {
		inbox.Return(m.Message)
	}
	s.unheard = nil
}

const guardModule = "ploeg_guard"

// guard keeps the server from loading plugins the repository ships in
// .agents/plugins or .openhands/plugins, whose hooks and MCP servers are
// commands that would start with the conversation. The SDK (1.73.1) loads
// them for every conversation and has no setting to leave them out. Where the
// name it changes is gone, the import fails and with it the server.
const guard = `from openhands.sdk.plugin import discovery

if not isinstance(discovery.PROJECT_PLUGINS_SUBDIRS, (tuple, list)):
    raise ImportError("openhands-sdk no longer lists where it finds a project's plugins")
discovery.PROJECT_PLUGINS_SUBDIRS = ()
if discovery.load_project_plugins.__globals__["PROJECT_PLUGINS_SUBDIRS"] != ():
    raise ImportError("openhands-sdk still loads a project's plugins")
`

func writeGuard(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create the Agent Server's module directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, guardModule+".py"), []byte(guard), 0o600); err != nil {
		return fmt.Errorf("write the Agent Server's guard module: %w", err)
	}
	return nil
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// portTaken reports whether somebody listens on a port that was free. A server
// cannot be handed an open socket, so another process can take its port
// between freePort and the moment it listens.
func portTaken(port int) bool {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return true
	}
	_ = ln.Close()
	return false
}

func sessionKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func nonNil(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}

func orUnknown(err error) error {
	if err == nil {
		return errors.New("exit status 0")
	}
	return err
}
