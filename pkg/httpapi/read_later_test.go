package httpapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestReadLaterWaitsLongerEachTimeAndGivesUpAloud(t *testing.T) {
	logs := &bytes.Buffer{}
	s := &Server{Log: slog.New(slog.NewTextHandler(logs, nil))}
	ctx, now, reads := context.Background(), time.Now(), 0
	failing := func(context.Context) error { reads++; return errors.New("busy") }
	s.readLater("edit clickup 1", failing)
	s.readLater("edit clickup 1", failing)

	var gaps []time.Duration
	last := now
	for at := now; at.Before(now.Add(time.Hour)); at = at.Add(5 * time.Second) {
		before := reads
		s.ReadLater(ctx, at)
		if reads == before {
			continue
		}
		if reads != before+1 {
			t.Fatalf("the same read ran %d times at once", reads-before)
		}
		gaps, last = append(gaps, at.Sub(last)), at
	}
	if len(gaps) != maxReadsLater {
		t.Fatalf("reads after %v, want %d of them", gaps, maxReadsLater)
	}
	for i := 1; i < len(gaps); i++ {
		if gaps[i] <= gaps[i-1] {
			t.Errorf("read %d came %s after the last one, no longer than the %s before it", i+1, gaps[i], gaps[i-1])
		}
	}
	if !strings.Contains(logs.String(), "given up") || !strings.Contains(logs.String(), "edit clickup 1") {
		t.Errorf("nothing says what is lost: %s", logs)
	}
}

func TestReadLaterRefusesWhatDoesNotFit(t *testing.T) {
	s := &Server{Log: slog.New(slog.DiscardHandler)}
	later := func(key int) bool {
		return s.readLater(strconv.Itoa(key), func(context.Context) error { return nil })
	}
	for key := range maxReadsWaiting {
		if !later(key) {
			t.Fatalf("read %d of %d was refused", key+1, maxReadsWaiting)
		}
	}
	if later(maxReadsWaiting) {
		t.Error("a read that did not fit was promised")
	}
	if !later(0) {
		t.Error("a read that waits already was refused")
	}
}

func TestReadLaterForgetsAReadThatSucceeds(t *testing.T) {
	s, reads := &Server{Log: slog.New(slog.DiscardHandler)}, 0
	s.readLater("edit clickup 1", func(context.Context) error { reads++; return nil })
	for range 3 {
		s.ReadLater(context.Background(), time.Now().Add(time.Hour))
	}
	if reads != 1 {
		t.Fatalf("a read that succeeded ran %d times", reads)
	}
}
