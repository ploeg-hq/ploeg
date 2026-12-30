// Package changeproof holds what shows a person that a pull request does what
// its Work Item asked (ADR-0217): the acceptance criteria with the proof their
// writer named, and what the repository's own CI job showed of each one.
package changeproof

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Version is the version of the report a CI job leaves for Ploeg
// (docs/contracts/change-proof.v1.schema.json).
const Version = 1

const (
	// Directory is where the job leaves its files, among its artifacts.
	Directory = "change-proof"
	// ReportPath is the report among the job's artifacts.
	ReportPath = Directory + "/report.json"
	// MaxReportBytes is the largest report Ploeg reads.
	MaxReportBytes = 256 << 10

	maxCriteria  = 30
	maxCell      = 600
	maxLongFilm  = 3600
	maxPathBytes = 200
)

// Result is what the CI job found for one criterion.
type Result string

const (
	// Shown means the job did the steps and found every text it looked for.
	Shown Result = "shown"
	// NotShown means the job did the steps and did not find what should be there.
	NotShown Result = "not_shown"
	// NotTried means the job did not look, for example because no page shows it.
	NotTried Result = "not_tried"
)

// TestResult is what the test a criterion names as its proof did in the
// pipeline of the CI job. It says nothing about the code before the change.
type TestResult string

const (
	// TestPassed means the named test ran and passed.
	TestPassed TestResult = "passed"
	// TestFailed means the named test ran and did not pass.
	TestFailed TestResult = "failed"
	// TestNotRun means the test was skipped, or no test has the name.
	TestNotRun TestResult = "not_run"
)

// Criterion is one row of the "Done when" table, with what the CI job showed.
type Criterion struct {
	DoneWhen string `json:"doneWhen"`
	Proof    string `json:"proof,omitempty"`
	Where    string `json:"where,omitempty"`
	Result   Result `json:"result,omitempty"`
	// Test is what the named test did, for a criterion that has one. A change
	// without a page is proven by it alone.
	Test TestResult `json:"test,omitempty"`
	// Note is one line of the job about this criterion, such as the text it
	// did not find.
	Note string `json:"note,omitempty"`
	// Seconds is where the film shows the criterion.
	Seconds *float64 `json:"seconds,omitempty"`
	// Picture is a file under Directory.
	Picture string `json:"picture,omitempty"`
}

// Proof is everything a person can look at instead of the diff. Film, Before
// and After are files under Directory.
type Proof struct {
	Criteria   []Criterion `json:"criteria"`
	NotChanged string      `json:"notChanged,omitempty"`
	MadeUp     string      `json:"madeUp,omitempty"`
	Film       string      `json:"film,omitempty"`
	Before     string      `json:"before,omitempty"`
	After      string      `json:"after,omitempty"`
	// Note is one line of the job about the whole, such as why it made no film.
	Note string `json:"note,omitempty"`
}

// Empty reports whether there is nothing in p for a person to look at.
func (p Proof) Empty() bool {
	return len(p.Criteria) == 0 && p.NotChanged == "" && p.MadeUp == "" && !p.Showed()
}

type report struct {
	Version  int               `json:"version"`
	Film     string            `json:"film"`
	Before   string            `json:"before"`
	After    string            `json:"after"`
	Note     string            `json:"note"`
	Criteria []reportCriterion `json:"criteria"`
}

type reportCriterion struct {
	DoneWhen string     `json:"doneWhen"`
	Result   Result     `json:"result"`
	Test     TestResult `json:"test"`
	Note     string     `json:"note"`
	Seconds  *float64   `json:"seconds"`
	Picture  string     `json:"picture"`
}

// WithReport adds what the job's report says to p. A row of the report belongs
// to the criterion with the same words; one that matches none is left out, so
// the job cannot add a criterion nobody asked for. A file the report names
// outside Directory, or of a kind that is no film or picture, refuses the whole
// report.
func (p Proof) WithReport(raw []byte) (Proof, error) {
	var r report
	if err := json.Unmarshal(raw, &r); err != nil {
		return p, fmt.Errorf("the report is not JSON: %w", err)
	}
	if r.Version != Version {
		return p, fmt.Errorf("the report has version %d, not %d", r.Version, Version)
	}
	for _, f := range []struct{ name, kind string }{{r.Film, "film"}, {r.Before, "picture"}, {r.After, "picture"}} {
		if err := checkFile(f.name, f.kind); err != nil {
			return p, err
		}
	}
	answers := map[string]reportCriterion{}
	for i, c := range r.Criteria {
		if err := c.check(r.Film); err != nil {
			return p, fmt.Errorf("criterion %d of the report: %w", i+1, err)
		}
		answers[sameWords(c.DoneWhen)] = c
	}
	out := p
	out.Film, out.Before, out.After, out.Note = r.Film, r.Before, r.After, oneLine(r.Note)
	out.Criteria = slices.Clone(p.Criteria)
	for i := range out.Criteria {
		c := &out.Criteria[i]
		if answer, ok := answers[sameWords(c.DoneWhen)]; ok {
			c.Result, c.Test, c.Note, c.Seconds, c.Picture = answer.Result, answer.Test, oneLine(answer.Note), answer.Seconds, answer.Picture
		}
	}
	return out, nil
}

// The names under which a consumer asks for a file of a Proof. A picture of one
// criterion is PictureName of its place in the table, counted from 1.
const (
	FilmName   = "film"
	BeforeName = "before"
	AfterName  = "after"
)

// PictureName is the name of the picture of criterion n, counted from 1.
func PictureName(n int) string { return fmt.Sprintf("criterion-%d", n) }

// File is the path among the job's artifacts of the file a consumer asks for by
// name, empty when the proof has none.
func (p Proof) File(name string) string {
	files := map[string]string{FilmName: p.Film, BeforeName: p.Before, AfterName: p.After}
	for i, c := range p.Criteria {
		files[PictureName(i+1)] = c.Picture
	}
	if files[name] == "" {
		return ""
	}
	return Directory + "/" + files[name]
}

// Showed reports whether the job left anything for a person to look at: a film,
// a picture, or an answer about one criterion from a browser or a test.
func (p Proof) Showed() bool {
	return p.Film != "" || p.Before != "" || p.After != "" || slices.ContainsFunc(p.Criteria, Criterion.answered)
}

func (c Criterion) answered() bool {
	return c.Result == Shown || c.Result == NotShown || c.Test == TestPassed || c.Test == TestFailed
}

var (
	markup     = regexp.MustCompile("[*_`\\\\]")
	linkOfText = regexp.MustCompile(`\[([^\[\]]*)\]\([^()\s]*\)`)
)

func sameWords(text string) string {
	return strings.ToLower(markup.ReplaceAllString(linkOfText.ReplaceAllString(oneLine(text), "$1"), ""))
}

func (c reportCriterion) check(film string) error {
	switch c.Result {
	case Shown, NotShown, NotTried:
	default:
		return fmt.Errorf("unknown result %q", c.Result)
	}
	switch c.Test {
	case "", TestPassed, TestFailed, TestNotRun:
	default:
		return fmt.Errorf("unknown test result %q", c.Test)
	}
	if c.Seconds != nil {
		if film == "" {
			return errors.New("it names a second of a film the report does not have")
		}
		if math.IsNaN(*c.Seconds) || *c.Seconds < 0 || *c.Seconds > maxLongFilm {
			return errors.New("its second is outside the film")
		}
	}
	return checkFile(c.Picture, "picture")
}

var (
	plainPath  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*$`)
	mediaTypes = map[string]map[string]string{
		"film":    {".webm": "video/webm", ".mp4": "video/mp4"},
		"picture": {".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp"},
	}
)

func checkFile(name, kind string) error {
	if name == "" {
		return nil
	}
	if len(name) > maxPathBytes || !plainPath.MatchString(name) {
		return fmt.Errorf("the report names the file %.80q, which is no plain path under %s/", name, Directory)
	}
	if mediaTypes[kind][strings.ToLower(path.Ext(name))] == "" {
		return fmt.Errorf("the report names %.80q as a %s", name, kind)
	}
	return nil
}

// MediaType is the media type of a film or picture a Proof names.
func MediaType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if t := mediaTypes["film"][ext]; t != "" {
		return t
	}
	return mediaTypes["picture"][ext]
}

// Read finds the "Done when" table of a pull request description, and the two
// labels under it. It is empty for a description without that table.
func Read(description string) Proof {
	lines := strings.Split(strings.ReplaceAll(description, "\r\n", "\n"), "\n")
	var p Proof
	for i := 0; i < len(lines); i++ {
		at, found := columns(lines[i])
		if !found || i+1 >= len(lines) || !isDelimiter(lines[i+1]) {
			continue
		}
		rows := lines[i+2:]
		n := 0
		for n < len(rows) && strings.HasPrefix(strings.TrimSpace(rows[n]), "|") {
			if c := at.criterion(cells(rows[n])); c.DoneWhen != "" && len(p.Criteria) < maxCriteria {
				p.Criteria = append(p.Criteria, c)
			}
			n++
		}
		p.NotChanged, p.MadeUp = labels(rows[n:])
		break
	}
	return p
}

type tableColumns struct{ doneWhen, proof, where int }

func columns(line string) (tableColumns, bool) {
	at := tableColumns{-1, -1, -1}
	for i, cell := range cells(line) {
		switch strings.ToLower(strings.Trim(cell, "*_ ")) {
		case "done when":
			at.doneWhen = i
		case "proof":
			at.proof = i
		case "where to see it":
			at.where = i
		}
	}
	return at, at.doneWhen >= 0 && at.proof >= 0
}

func (at tableColumns) criterion(row []string) Criterion {
	cell := func(i int) string {
		if i < 0 || i >= len(row) {
			return ""
		}
		text := oneLine(row[i])
		if text == "-" {
			return ""
		}
		return text
	}
	return Criterion{DoneWhen: cell(at.doneWhen), Proof: cell(at.proof), Where: cell(at.where)}
}

var delimiterCell = regexp.MustCompile(`^:?-+:?$`)

func isDelimiter(line string) bool {
	row := cells(line)
	for _, cell := range row {
		if !delimiterCell.MatchString(cell) {
			return false
		}
	}
	return len(row) > 0
}

// cells splits a table row at its bars. A bar behind a backslash belongs to its
// cell.
func cells(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") {
		return nil
	}
	var row []string
	var cell strings.Builder
	escaped := false
	for _, r := range line[1:] {
		switch {
		case escaped:
			if r != '|' {
				cell.WriteByte('\\')
			}
			cell.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case r == '|':
			row = append(row, strings.TrimSpace(cell.String()))
			cell.Reset()
		default:
			cell.WriteRune(r)
		}
	}
	if rest := strings.TrimSpace(cell.String()); rest != "" {
		row = append(row, rest)
	}
	return row
}

func labels(lines []string) (notChanged, madeUp string) {
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			break
		}
		if text, ok := labelled(line, "Not changed:"); ok && notChanged == "" {
			notChanged = text
		}
		if text, ok := labelled(line, "Made up:"); ok && madeUp == "" {
			madeUp = text
		}
	}
	return notChanged, madeUp
}

func labelled(line, label string) (string, bool) {
	line = strings.TrimLeft(line, "*_- ")
	if len(line) < len(label) || !strings.EqualFold(line[:len(label)], label) {
		return "", false
	}
	text := oneLine(strings.TrimLeft(line[len(label):], "*_ "))
	return text, text != ""
}

func oneLine(text string) string {
	text = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(text, ""), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if utf8.RuneCountInString(text) <= maxCell {
		return text
	}
	return string([]rune(text)[:maxCell-1]) + "…"
}
