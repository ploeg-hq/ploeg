package worker

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

const (
	flushPkt            = "0000"
	pktLengthSize       = 4
	maxPktLength        = 65520
	maxCommandListBytes = 1 << 20
	maxFencedPushBytes  = 64 << 20
	pushCertificate     = "push-cert"
	shallowAdvertised   = "shallow "
	pushOptions         = "push-options"
	reportStatus        = "report-status"
	sideBand            = "side-band-64k"
	branchRefPrefix     = "refs/heads/"
)

var (
	errUnparseablePush = errors.New("the push's ref update list is not a well-formed pkt-line command list")
	errPushOptions     = errors.New("this Run may push commits only: repeat the push without push options (git push -o)")
)

func refusedCommandList(err error) refusalReason {
	if errors.Is(err, errPushOptions) {
		return refusalPushOptions
	}
	return refusalUninspectablePush
}

type pushFence struct {
	runBranchRef string
	content      []contentFence
	fromPack     bool
}

// contentFence checks what a push to the Run's own branch carries, such as
// a prepare Run's one deliverable or a repository's OpenHands hooks file.
type contentFence interface {
	admit(u refUpdate) (refusalReason, error)
}

// packedContentFence checks a push from the push's own pack, where the
// pushed objects are in no local clone: at the credential gateway.
type packedContentFence interface {
	admitPacked(u refUpdate, pack []byte) (refusalReason, error)
}

func newPushFence(runBranch string) pushFence {
	return pushFence{runBranchRef: branchRefPrefix + runBranch}
}

func isReceivePack(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasSuffix(strings.ToLower(r.URL.Path), "/git-receive-pack")
}

// admit reports the push's command list with a refusal, so the refusal can
// be answered in git's own terms. The list is empty when it could not be read.
func (f pushFence) admit(r *http.Request) (pushCommands, refusalReason, error) {
	body, err := decodedPushBody(r)
	if err != nil {
		return pushCommands{}, refusalUninspectablePush, err
	}
	if f.fromPack && len(f.content) > 0 {
		return f.admitWithPack(r, body)
	}
	var inspected bytes.Buffer
	push, err := readPushCommands(io.LimitReader(io.TeeReader(body, &inspected), maxCommandListBytes))
	if err != nil {
		return push, refusedCommandList(err), err
	}
	for _, u := range push.updates {
		if reason, err := f.permits(u); err != nil {
			return push, reason, err
		}
	}
	replay := io.MultiReader(&inspected, body)
	r.Body = struct {
		io.Reader
		io.Closer
	}{replay, r.Body}
	return push, "", nil
}

func decodedPushBody(r *http.Request) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))) {
	case "", "identity":
		return r.Body, nil
	case "gzip", "x-gzip":
		inflated, err := gzip.NewReader(r.Body)
		if err != nil {
			return nil, errUnparseablePush
		}
		r.Header.Del("Content-Encoding")
		r.ContentLength = -1
		r.Header.Del("Content-Length")
		return inflated, nil
	default:
		return nil, fmt.Errorf("the push body's Content-Encoding %q cannot be inspected", r.Header.Get("Content-Encoding"))
	}
}

type refUpdate struct {
	oldID, newID, ref string
}

func (u refUpdate) creates() bool {
	return strings.Trim(u.oldID, "0") == ""
}

func (u refUpdate) deletes() bool {
	return strings.Trim(u.newID, "0") == ""
}

type pushCommands struct {
	updates      []refUpdate
	capabilities string
}

// readsAReport reports whether the client reads a result per ref and a
// message beside it, as git does whenever the forge offers both.
func (p pushCommands) readsAReport() bool {
	asked := strings.Fields(p.capabilities)
	return len(p.updates) > 0 && slices.Contains(asked, sideBand) &&
		(slices.Contains(asked, reportStatus) || slices.Contains(asked, reportStatus+"-v2"))
}

func (f pushFence) admitWithPack(r *http.Request, body io.Reader) (pushCommands, refusalReason, error) {
	raw, err := io.ReadAll(io.LimitReader(body, maxFencedPushBytes+1))
	if err != nil {
		return pushCommands{}, refusalUninspectablePush, errUnparseablePush
	}
	if len(raw) > maxFencedPushBytes {
		return pushCommands{}, refusalUninspectablePush, fmt.Errorf("a prepare Run's push larger than %d bytes cannot be checked against its one deliverable", maxFencedPushBytes)
	}
	commands := bytes.NewReader(raw)
	push, err := readPushCommands(commands)
	if err != nil {
		return push, refusedCommandList(err), err
	}
	pack := raw[len(raw)-commands.Len():]
	for _, u := range push.updates {
		if reason, err := f.permitsBranch(u); err != nil {
			return push, reason, err
		}
		for _, content := range f.content {
			packed, ok := content.(packedContentFence)
			if !ok {
				return push, refusalUninspectablePush, errors.New("this push cannot be checked from its pack")
			}
			if reason, err := packed.admitPacked(u, pack); err != nil {
				return push, reason, err
			}
		}
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	r.Header.Set("Content-Length", strconv.Itoa(len(raw)))
	return push, "", nil
}

func (f pushFence) permits(u refUpdate) (refusalReason, error) {
	if reason, err := f.permitsBranch(u); err != nil {
		return reason, err
	}
	for _, content := range f.content {
		if reason, err := content.admit(u); err != nil {
			return reason, err
		}
	}
	return "", nil
}

func (f pushFence) permitsBranch(u refUpdate) (refusalReason, error) {
	if u.ref != f.runBranchRef {
		return refusalPushToOtherBranch, fmt.Errorf("this Run may push only %s, not %s", f.runBranchRef, u.ref)
	}
	if u.deletes() {
		return refusalBranchDeletion, fmt.Errorf("this Run may not delete its own branch %s", u.ref)
	}
	return "", nil
}

// readPushCommands reads a push's command list. It refuses a push that
// carries push options, because a forge acts on them as the pusher: GitLab
// opens, retargets and auto-merges a merge request and skips checks that way.
func readPushCommands(r io.Reader) (pushCommands, error) {
	var push pushCommands
	for {
		payload, flush, err := readPktLine(r)
		if err != nil {
			return pushCommands{}, err
		}
		if flush {
			if strings.Contains(push.capabilities, pushOptions) {
				return push, errPushOptions
			}
			return push, nil
		}
		line := strings.TrimSuffix(payload, "\n")
		if len(push.updates) == 0 && strings.HasPrefix(line, shallowAdvertised) {
			continue
		}
		if len(push.updates) == 0 {
			if command, capabilities, found := strings.Cut(line, "\x00"); found {
				push.capabilities = capabilities
				line = command
			}
		}
		u, err := parseRefUpdate(line)
		if err != nil {
			return pushCommands{}, err
		}
		push.updates = append(push.updates, u)
	}
}

func pktLine(payload string) string {
	return fmt.Sprintf("%04x%s", len(payload)+pktLengthSize, payload)
}

const (
	sideBandReport     = "\x01"
	sideBandMessage    = "\x02"
	maxSideBandPayload = maxPktLength - pktLengthSize - 1
)

func sideBandPackets(band, payload string) string {
	var b strings.Builder
	for chunk := range slices.Chunk([]byte(payload), maxSideBandPayload) {
		b.WriteString(pktLine(band + string(chunk)))
	}
	return b.String()
}

func readPktLine(r io.Reader) (payload string, flush bool, err error) {
	var size [pktLengthSize]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return "", false, errUnparseablePush
	}
	if string(size[:]) == flushPkt {
		return "", true, nil
	}
	length, err := strconv.ParseUint(string(size[:]), 16, 32)
	if err != nil || length <= pktLengthSize || length > maxPktLength {
		return "", false, errUnparseablePush
	}
	data := make([]byte, length-pktLengthSize)
	if _, err := io.ReadFull(r, data); err != nil {
		return "", false, errUnparseablePush
	}
	return string(data), false, nil
}

func parseRefUpdate(line string) (refUpdate, error) {
	fields := strings.Split(line, " ")
	if len(fields) != 3 || fields[0] == pushCertificate || strings.Contains(line, "\x00") {
		return refUpdate{}, errUnparseablePush
	}
	u := refUpdate{oldID: fields[0], newID: fields[1], ref: fields[2]}
	if !isObjectID(u.oldID) || !isObjectID(u.newID) || len(u.oldID) != len(u.newID) || !strings.HasPrefix(u.ref, "refs/") {
		return refUpdate{}, errUnparseablePush
	}
	return u, nil
}

func isObjectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}
