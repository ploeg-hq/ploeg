package worker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/untrusted"
)

const mergeQuickActionConsent = "merge_request_diff_head_sha"

var errUninspectableText = errors.New("the forge proxy reads a GitLab write only as one JSON document or a URL-encoded form; send application/json")

// refuseQuickActions refuses a GitLab write whose text GitLab would act on.
// A note or a description is a second way to merge, approve, retarget or
// close, which the endpoint allowlist cannot see.
func refuseQuickActions(r *http.Request) (refusalReason, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return refusalUninspectableBody, fmt.Errorf("read the API request body: %w", err)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	texts, err := requestTexts(r, body)
	if err != nil {
		return refusalUninspectableBody, err
	}
	for _, text := range texts {
		if strings.TrimSpace(text) == mergeQuickActionConsent {
			return refusalQuickAction, fmt.Errorf("this Run may not send %s: a person merges its merge request", mergeQuickActionConsent)
		}
		if line, found := untrusted.QuickAction(text); found {
			return refusalQuickAction, fmt.Errorf("GitLab would run the line %q as a quick action, which this Run may not use; put it in backticks inside a sentence, or leave it out", line)
		}
	}
	return "", nil
}

func requestTexts(r *http.Request, body []byte) ([]string, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, errUninspectableText
	}
	texts := formTexts(query)
	if len(body) == 0 {
		return texts, nil
	}
	declared := r.Header.Values("Content-Type")
	if len(declared) != 1 {
		return nil, errUninspectableText
	}
	mediaType, _, err := mime.ParseMediaType(declared[0])
	if err != nil {
		return nil, errUninspectableText
	}
	switch mediaType {
	case "application/json":
		sent, err := jsonTexts(body)
		return append(texts, sent...), err
	case "application/x-www-form-urlencoded":
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, errUninspectableText
		}
		return append(texts, formTexts(form)...), nil
	default:
		return nil, errUninspectableText
	}
}

func formTexts(form url.Values) []string {
	var texts []string
	for name, values := range form {
		texts = append(append(texts, name), values...)
	}
	return texts
}

// jsonTexts returns every string of a JSON document, keys and both values of
// a repeated key included, because parsers disagree on which one counts.
func jsonTexts(body []byte) ([]string, error) {
	if !json.Valid(body) {
		return nil, errUninspectableText
	}
	var texts []string
	decoder := json.NewDecoder(bytes.NewReader(body))
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return texts, nil
		}
		if err != nil {
			return nil, errUninspectableText
		}
		if text, ok := token.(string); ok {
			texts = append(texts, text)
		}
	}
}
