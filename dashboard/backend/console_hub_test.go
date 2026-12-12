package main

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"
)

// lockedBuffer is a bytes.Buffer the console's goroutine writes into
// while the test reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestConsoleFirstReaderGetsEverything: the reader that opens a console
// gets it from its first byte - the stream used to start before that
// reader was registered, and what it printed first went to nobody.
func TestConsoleFirstReaderGetsEverything(t *testing.T) {
	for i := range 2000 {
		h := &consoleHub{}
		var out lockedBuffer
		sub := h.subscribe("m", func(_ context.Context, w io.Writer) error {
			_, err := io.WriteString(w, "boot\nok\n")
			return err
		}, &out)
		if err := <-sub.done; err != nil {
			t.Fatal(err)
		}
		if got := out.String(); got != "boot\nok\n" {
			t.Fatalf("run %d: the first reader got %q", i, got)
		}
	}
}

// TestConsoleHubHidesSecrets: what the hub hands every reader of a
// machine's console has its private keys and its pairing or rescue codes
// hidden - a code written last, the console ending right after it,
// included.
func TestConsoleHubHidesSecrets(t *testing.T) {
	codes, codesWant, _ := codeSample(t)
	h := &consoleHub{}
	var out lockedBuffer
	sub := h.subscribe("m", func(_ context.Context, w io.Writer) error {
		for _, part := range []string{consoleSample, codes[:len(codes)/2], codes[len(codes)/2:]} {
			if _, err := io.WriteString(w, part); err != nil {
				return err
			}
		}
		return nil
	}, &out)
	if err := <-sub.done; err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), consoleWant+codesWant; got != want {
		t.Fatalf("the hub relayed:\n got %q\nwant %q", got, want)
	}
}

// TestConsoleHubWait: a stream whose reader left at once still runs its
// open - which reads newDriver -, and wait returns only once it is done:
// a test's cleanup put newDriver back while such a stream opened its
// console (a data race in #873's CI).
func TestConsoleHubWait(t *testing.T) {
	var h consoleHub
	release := make(chan struct{})
	var opened, closed sync.WaitGroup
	opened.Add(1)
	done := false
	var mu sync.Mutex
	sub := h.subscribe("m1", func(ctx context.Context, _ io.Writer) error {
		opened.Done()
		<-release
		<-ctx.Done()
		mu.Lock()
		done = true
		mu.Unlock()
		return nil
	}, io.Discard)
	opened.Wait()
	h.unsubscribe(sub)
	closed.Add(1)
	go func() {
		defer closed.Done()
		h.wait()
		mu.Lock()
		defer mu.Unlock()
		if !done {
			t.Error("wait returned while the stream's open still ran")
		}
	}()
	close(release)
	closed.Wait()
}
