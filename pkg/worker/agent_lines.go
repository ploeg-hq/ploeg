package worker

import (
	"bytes"
	"errors"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

// agentLines reads a file an agent appends to, one JSON value per line, as it
// grows, and never more than limit bytes of it.
type agentLines struct {
	path  string
	limit int64

	read  int64
	lines int
}

// agentLine is one complete line that is not blank, with its number in the
// file.
type agentLine struct {
	number int
	text   []byte
}

// next returns the lines the agent completed since the last call. A file that
// is gone has none; harness.ErrNotRegularFile says that the agent replaced it
// with something that is not a file.
func (a *agentLines) next() ([]agentLine, error) {
	f, err := harness.OpenAgentFile(a.path)
	if errors.Is(err, harness.ErrNotRegularFile) {
		return nil, err
	}
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	if a.read >= a.limit {
		return nil, nil
	}
	if _, err := f.Seek(a.read, 0); err != nil {
		return nil, nil
	}
	buf := make([]byte, a.limit-a.read)
	got, _ := f.Read(buf)
	buf = buf[:got]
	end := bytes.LastIndexByte(buf, '\n')
	if end < 0 {
		return nil, nil
	}
	a.read += int64(end + 1)
	var out []agentLine
	for _, line := range bytes.Split(buf[:end], []byte("\n")) {
		a.lines++
		if line = bytes.TrimSpace(line); len(line) > 0 {
			out = append(out, agentLine{number: a.lines, text: line})
		}
	}
	return out, nil
}
