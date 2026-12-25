package provider

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestDecodeAnswerReadsAPageOfMegabytesAndRefusesPartOfOne(t *testing.T) {
	page := func(bytes int) io.Reader {
		return strings.NewReader(`["` + strings.Repeat("a", bytes) + `"]`)
	}
	var out []string
	if err := DecodeAnswer(page(6<<20), &out); err != nil || len(out) != 1 || len(out[0]) != 6<<20 {
		t.Fatalf("a page of 6 MiB: %d entries, %v", len(out), err)
	}
	if err := DecodeAnswer(page(MaxAnswer), &out); !errors.Is(err, ErrAnswerTooLarge) {
		t.Errorf("an answer above the limit: %v, want ErrAnswerTooLarge", err)
	}
	if err := DecodeAnswer(strings.NewReader(""), &out); !errors.Is(err, io.EOF) {
		t.Errorf("no answer: %v, want io.EOF", err)
	}
	if err := DecodeAnswer(strings.NewReader(`["cut`), &out); err == nil {
		t.Error("a broken answer was read")
	}
}
