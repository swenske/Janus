package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/machines"
)

// sseEvent is one event of a stream as a client reads it: text is a
// console chunk decoded (the events without a name), data anything else.
type sseEvent struct{ name, text, data string }

// readConsole reads GET /api/machines/{id}/console over HTTP, as a page
// does, until the stream ends or until returns true for what came so
// far.
func readConsole(t *testing.T, a *app, id, query string, until func([]sseEvent) bool) []sseEvent {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/machines/{id}/console", asAdmin(a.handleMachineConsole))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/machines/"+id+"/console"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("console%s: %d %s", query, resp.StatusCode, body)
	}
	var events []sseEvent
	var cur sseEvent
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			cur.name = line[len("event: "):]
		case strings.HasPrefix(line, "data: "):
			cur.data += line[len("data: "):]
		case line == "" && cur != (sseEvent{}):
			if cur.name == "" {
				if err := json.Unmarshal([]byte(cur.data), &cur.text); err != nil {
					t.Fatalf("a console chunk that isn't a JSON string: %q", cur.data)
				}
				cur.data = ""
			}
			events = append(events, cur)
			cur = sseEvent{}
			if until != nil && until(events) {
				return events
			}
		}
	}
	return events
}

// fastConsoleRetry: a followed console is opened again at once.
func fastConsoleRetry(t *testing.T) {
	t.Helper()
	prev := consoleRetry
	consoleRetry = func(time.Duration) time.Duration { return time.Millisecond }
	t.Cleanup(func() { consoleRetry = prev })
}

// scriptConsole makes the consoles opened from now on what fn says, n
// counting them from 1; opened says how many were.
func scriptConsole(fake *fakeDriver, fn func(ctx context.Context, n int, w io.Writer) error) (opened func() int) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	first := fake.consoles
	fake.consoleFn = func(ctx context.Context, n int, w io.Writer) error { return fn(ctx, n-first, w) }
	return func() int {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.consoles - first
	}
}

// A machine's console followed across a restart (#954): the stream goes
// on, "closed" says once that the console closed - not each refusal of
// a machine being started -, and what the firmware prints first reaches
// the reader.
func TestMachineConsoleFollowsARestart(t *testing.T) {
	fastConsoleRetry(t)
	a, fake := newTestApp(t)
	m, _ := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	const denied = "BdsDxe: failed to load Boot0001: Access Denied\r\n"
	scriptConsole(fake, func(ctx context.Context, n int, w io.Writer) error {
		switch n {
		case 1: // as it runs, then stopped
			_, err := io.WriteString(w, "reboot: Power down\r\n")
			return err
		case 2:
			return errors.New("Requested operation is not valid: domain is not running")
		case 3:
			return errors.New("operation failed: PTY device is not yet assigned")
		}
		if _, err := io.WriteString(w, denied); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	})
	got := readConsole(t, a, m.ID, "?follow=1", func(ev []sseEvent) bool { return ev[len(ev)-1].text == denied })
	want := []sseEvent{{text: "reboot: Power down\r\n"}, {name: "closed", data: "the console closed"}, {text: denied}}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

// A console that can't be opened - the machine is off - says so at once
// to a reader who follows it, then gives what the machine prints once
// it starts.
func TestMachineConsoleFollowsAMachineThatIsOff(t *testing.T) {
	fastConsoleRetry(t)
	a, fake := newTestApp(t)
	m, _ := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	const off = "Requested operation is not valid: domain is not running"
	scriptConsole(fake, func(ctx context.Context, n int, w io.Writer) error {
		if n <= 3 {
			return errors.New(off)
		}
		if _, err := io.WriteString(w, "Linux version 7.3.11\r\n"); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	})
	got := readConsole(t, a, m.ID, "?follow=true", func(ev []sseEvent) bool { return ev[len(ev)-1].text != "" })
	want := []sseEvent{{name: "closed", data: off}, {text: "Linux version 7.3.11\r\n"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

// A followed console that is closed is joined as soon as someone else
// has it open - the Controller, starting its machine again - without
// waiting for its own next try, nor asking the hypervisor again.
func TestMachineConsoleFollowJoinsAnOpenConsole(t *testing.T) {
	prev, prevJoin := consoleRetry, consoleJoin
	consoleRetry, consoleJoin = func(time.Duration) time.Duration { return time.Hour }, time.Millisecond
	t.Cleanup(func() { consoleRetry, consoleJoin = prev, prevJoin })
	a, fake := newTestApp(t)
	m, _ := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	const off, denied = "Requested operation is not valid: domain is not running", "BdsDxe: failed to load Boot0001: Access Denied\r\n"
	opened := scriptConsole(fake, func(ctx context.Context, n int, w io.Writer) error {
		if n == 1 {
			return errors.New(off)
		}
		// The firmware, for as long as it takes the page to be there.
		for ctx.Err() == nil {
			if _, err := io.WriteString(w, denied); err != nil {
				return err
			}
			time.Sleep(2 * time.Millisecond)
		}
		return nil
	})
	var other *consoleSub
	got := readConsole(t, a, m.ID, "?follow=1", func(ev []sseEvent) bool {
		if other == nil {
			open, err := a.machineConsole(m)
			if err != nil {
				t.Fatal(err)
			}
			other = a.consoles.subscribe(m.ID, open, io.Discard)
		}
		return strings.Contains(ev[len(ev)-1].text, denied)
	})
	a.consoles.unsubscribe(other)
	if len(got) < 2 || got[0] != (sseEvent{name: "closed", data: off}) || opened() != 2 {
		t.Fatalf("%d consoles opened, got %q", opened(), got)
	}
}

// Followed until its machine has no virtual machine any more: the
// stream ends there, with "failure".
func TestMachineConsoleFollowEnds(t *testing.T) {
	fastConsoleRetry(t)
	a, fake := newTestApp(t)
	m, _ := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	scriptConsole(fake, func(context.Context, int, io.Writer) error { return errors.New("no such domain") })
	gone := false
	got := readConsole(t, a, m.ID, "?follow=1", func(ev []sseEvent) bool {
		if !gone {
			gone = true
			if _, err := a.machines.Update(m.ID, func(m *machines.Machine) error { m.Ref = nil; return nil }); err != nil {
				t.Error(err)
			}
		}
		return false
	})
	want := []sseEvent{{name: "closed", data: "no such domain"}, {name: "failure", data: errNoVM.Error()}}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

// Without follow, as before: the stream ends with the console, "failure"
// saying so, and nothing is opened again.
func TestMachineConsoleEndsWithItsMachine(t *testing.T) {
	fastConsoleRetry(t)
	a, fake := newTestApp(t)
	m, _ := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	opened := scriptConsole(fake, func(_ context.Context, _ int, w io.Writer) error {
		_, err := io.WriteString(w, "reboot: Power down\r\n")
		return err
	})
	for _, query := range []string{"", "?follow=0"} {
		before := opened()
		got := readConsole(t, a, m.ID, query, nil)
		want := []sseEvent{{text: "reboot: Power down\r\n"}, {name: "failure", data: "the console closed"}}
		if !slices.Equal(got, want) || opened()-before != 1 {
			t.Fatalf("%q: %d consoles opened, got %q\nwant %q", query, opened()-before, got, want)
		}
	}
}

// end closes a machine's console for everyone reading it: they are told
// it closed, and the next reader opens it anew.
func TestConsoleHubEnd(t *testing.T) {
	h := &consoleHub{}
	var opened atomic.Int32
	open := func(ctx context.Context, _ io.Writer) error {
		opened.Add(1)
		<-ctx.Done()
		return nil
	}
	h.end("m") // none open: nothing to do
	var out lockedBuffer
	one, two := h.subscribe("m", open, &out), h.subscribe("m", open, &out)
	h.end("m")
	for _, sub := range []*consoleSub{one, two} {
		select {
		case err := <-sub.done:
			if err != nil {
				t.Errorf("a reader of an ended console: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a reader of an ended console wasn't told")
		}
	}
	h.unsubscribe(h.subscribe("m", open, &out))
	h.wait()
	if n := opened.Load(); n != 2 {
		t.Errorf("%d consoles opened, 2 expected", n)
	}
}
