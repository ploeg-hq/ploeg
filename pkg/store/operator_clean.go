package store

import (
	"bytes"
	"net/url"
	"regexp"
)

const operatorRunTokenLength = 48

var (
	operatorKeyMarks = [][]byte{[]byte("sk-"), []byte("bearer ")}
	operatorFoldsToS = []byte("\u017f")
	operatorFoldsToK = []byte("\u212a")
	operatorLinkKeys = [][]byte{[]byte(`"url"`), []byte(`"prUrl"`), []byte(`"links"`)}
	operatorEscape   = []byte(`\u`)
	operatorEscapes  = regexp.MustCompile(`^(?:0026|003[ce]|00[01][0-9a-f]|202[89])`)
)

// operatorHoldsNothingToClean reports whether operatorClean would leave this
// JSON document as it is. It may say no for a document that needs no cleaning,
// and never says yes for one that does.
func operatorHoldsNothingToClean(raw []byte) bool {
	return !operatorHidesLetters(raw) && !operatorMayHoldRunToken(raw) && !operatorMayHoldKey(raw) && operatorLinksAreClean(raw)
}

// operatorHidesLetters reports whether the document escapes a character that
// neither PostgreSQL nor encoding/json escapes, so the text could not be
// searched as it is written.
func operatorHidesLetters(raw []byte) bool {
	for {
		at := bytes.Index(raw, operatorEscape)
		if at < 0 {
			return false
		}
		raw = raw[at+len(operatorEscape):]
		if !operatorEscapes.Match(raw) {
			return true
		}
	}
}

func operatorMayHoldRunToken(raw []byte) bool {
	run := 0
	for _, c := range raw {
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') {
			run++
			if run == operatorRunTokenLength {
				return true
			}
			continue
		}
		run = 0
	}
	return false
}

func operatorMayHoldKey(raw []byte) bool {
	if bytes.Contains(raw, operatorFoldsToS) || bytes.Contains(raw, operatorFoldsToK) {
		return true
	}
	for _, mark := range operatorKeyMarks {
		if operatorContainsFold(raw, mark) {
			return true
		}
	}
	return false
}

func operatorContainsFold(raw, mark []byte) bool {
	last := mark[len(mark)-1]
	for from := len(mark) - 1; from < len(raw); from++ {
		next := bytes.IndexByte(raw[from:], last)
		if next < 0 {
			return false
		}
		from += next
		if bytes.EqualFold(raw[from+1-len(mark):from+1], mark) {
			return true
		}
	}
	return false
}

func operatorLinksAreClean(raw []byte) bool {
	for _, key := range operatorLinkKeys {
		for rest := raw; ; {
			at := bytes.Index(rest, key)
			if at < 0 {
				break
			}
			rest = bytes.TrimLeft(rest[at+len(key):], " ")
			if len(rest) == 0 || rest[0] != ':' {
				continue
			}
			if !operatorLinkValueIsClean(bytes.TrimLeft(rest[1:], " ")) {
				return false
			}
		}
	}
	return true
}

func operatorLinkValueIsClean(value []byte) bool {
	if bytes.HasPrefix(value, []byte("null")) {
		return true
	}
	if bytes.HasPrefix(value, []byte("[")) {
		for value = bytes.TrimLeft(value[1:], ", "); !bytes.HasPrefix(value, []byte("]")); value = bytes.TrimLeft(value, ", ") {
			link, rest, ok := operatorPlainString(value)
			if !ok || operatorLink(link) != link {
				return false
			}
			value = rest
		}
		return true
	}
	link, _, ok := operatorPlainString(value)
	return ok && operatorLink(link) == link
}

func operatorPlainString(value []byte) (text string, rest []byte, ok bool) {
	if len(value) == 0 || value[0] != '"' {
		return "", nil, false
	}
	end := bytes.IndexAny(value[1:], `"\`)
	if end < 0 || value[1+end] != '"' {
		return "", nil, false
	}
	return string(value[1 : 1+end]), value[2+end:], true
}

func operatorLink(link string) string {
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return ""
	}
	u.RawQuery, u.Fragment = "", ""
	return u.String()
}
