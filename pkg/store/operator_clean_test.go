package store

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

var runToken = strings.Repeat("0a1b2c3d", 6)

func decodedBothWays(t testing.TB, raw string) (quick, cleaned any) {
	t.Helper()
	quickErr, cleanedErr := operatorDecode([]byte(raw), &quick), operatorDecodeCleaned([]byte(raw), &cleaned)
	if (quickErr == nil) != (cleanedErr == nil) {
		t.Fatalf("operatorDecode(%q) = %v, operatorDecodeCleaned = %v", raw, quickErr, cleanedErr)
	}
	return quick, cleaned
}

func TestOperatorDecodeLeavesOutWhatNoReaderMaySee(t *testing.T) {
	for name, row := range map[string]struct {
		raw, want string
		clean     bool
	}{
		"an ordinary row":                 {`{"title": "Fix the export", "url": "https://tracker.example/t/1", "headSha": "` + strings.Repeat("ab", 20) + `"}`, `{"title":"Fix the export","url":"https://tracker.example/t/1","headSha":"` + strings.Repeat("ab", 20) + `"}`, true},
		"no links":                        {`{"url": "", "links": [], "prUrl": null}`, `{"url":"","links":[],"prUrl":null}`, true},
		"plain links":                     {`{"links": ["https://forge.example/pulls/1", "https://forge.example/pulls/2"]}`, `{"links":["https://forge.example/pulls/1","https://forge.example/pulls/2"]}`, true},
		"a field name as text":            {`{"title": "url"}`, `{"title":"url"}`, true},
		"a Run token":                     {`{"summary": "used ` + runToken + ` to push"}`, `{"summary":"used [redacted] to push"}`, false},
		"a Run token after a line break":  {`{"summary": "token:\n` + runToken + `"}`, `{"summary":"token:\n[redacted]"}`, false},
		"a digest that is no Run token":   {`{"digest": "` + runToken + `0011"}`, `{"digest":"` + runToken + `0011"}`, false},
		"a model key":                     {`{"findings": "it printed sk-abcdefgh12345"}`, `{"findings":"it printed [redacted]"}`, false},
		"a model key in capitals":         {`{"findings": "SK-ABCDEFGH12345"}`, `{"findings":"[redacted]"}`, false},
		"a model key in folded letters":   {`{"findings": "ſK-abcdefgh12345 sK-abcdefgh12345"}`, `{"findings":"ſK-abcdefgh12345 [redacted]"}`, false},
		"a bearer header":                 {`{"stuckReason": "Authorization: bearer abc.def/ghi+jkl="}`, `{"stuckReason":"Authorization: [redacted]"}`, false},
		"a word that ends like a key":     {`{"title": "Add a task-list to the page"}`, `{"title":"Add a task-list to the page"}`, false},
		"a link with a query":             {`{"url": "https://forge.example/a?token=1#x"}`, `{"url":"https://forge.example/a"}`, false},
		"a link with a sign-in":           {`{"prUrl": "https://user:pass@forge.example/a"}`, `{"prUrl":""}`, false},
		"a link that is a script":         {`{"links": ["https://forge.example/a", "javascript:alert(1)"]}`, `{"links":["https://forge.example/a",""]}`, false},
		"a link in Go's encoding":         {`{"url":"https://forge.example/a?b=1\u0026c=2"}`, `{"url":"https://forge.example/a"}`, false},
		"a model key in escapes":          {`{"title": "\u0073k-abcdefgh12345"}`, `{"title":"[redacted]"}`, false},
		"text in Go's encoding":           {`{"title":"a \u003c b \u0026 c"}`, `{"title":"a < b & c"}`, true},
		"a nested row":                    {`{"item": {"pullRequest": {"url": "ftp://forge.example/a"}}}`, `{"item":{"pullRequest":{"url":""}}}`, false},
		"a number beyond a float's reach": {`{"id": 9007199254740993}`, `{"id":9007199254740993}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			var got json.RawMessage
			if err := operatorDecode([]byte(row.raw), &got); err != nil {
				t.Fatal(err)
			}
			var read, want any
			if json.Unmarshal(got, &read) != nil || json.Unmarshal([]byte(row.want), &want) != nil || !reflect.DeepEqual(read, want) {
				t.Errorf("operatorDecode(%s) = %s, want %s", row.raw, got, row.want)
			}
			if clean := operatorHoldsNothingToClean([]byte(row.raw)); clean != row.clean {
				t.Errorf("operatorHoldsNothingToClean(%s) = %t, want %t", row.raw, clean, row.clean)
			}
		})
	}
}

func FuzzOperatorDecodeMatchesCleaning(f *testing.F) {
	for _, seed := range []string{
		`{"url": "https://forge.example/a", "links": ["https://forge.example/b?c"], "summary": "` + runToken + `"}`,
		`{"prUrl": null, "links": [{"url": "x"}, 3], "text": "Bearer abcdefgh, sk-abcdefgh"}`,
		`{"\u0075rl": "https://forge.example/a?b", "text": "\u0042earer abcdefgh", "a\\u0041": "\\"}`,
		`["url", ":", {"url": ["\"", "https://a.example"]}]`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if !json.Valid([]byte(raw)) {
			return
		}
		if quick, cleaned := decodedBothWays(t, raw); !reflect.DeepEqual(quick, cleaned) {
			t.Fatalf("operatorDecode(%q) = %v, want %v", raw, quick, cleaned)
		}
	})
}

func BenchmarkOperatorDecode(b *testing.B) {
	raw := []byte(`{"id": "42", "workItemId": "7", "role": "build", "summary": "` + strings.Repeat("Changed the export so that it reads the address again before writing. ", 40) + `", "links": ["https://forge.example/org/app/pulls/42"], "usage": {"inputTokens": 120000, "models": ["model-a"]}}`)
	for name, decode := range map[string]func([]byte, any) error{"quick": operatorDecode, "cleaned": operatorDecodeCleaned} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				var run OperatorRun
				if err := decode(raw, &run); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
