package main

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sinthmux/sinthmux/pkg/protocol"
)

type recordedWrite struct {
	data []byte
	at   time.Time
}

type fakeTerminalProcess struct {
	mu     sync.Mutex
	writes []recordedWrite
	notify chan struct{}
	closed chan struct{}
}

func (f *fakeTerminalProcess) Read([]byte) (int, error) {
	<-f.closed
	return 0, os.ErrClosed
}

func (f *fakeTerminalProcess) Write(p []byte) (int, error) {
	f.mu.Lock()
	f.writes = append(f.writes, recordedWrite{data: append([]byte(nil), p...), at: time.Now()})
	f.mu.Unlock()
	select {
	case f.notify <- struct{}{}:
	default:
	}
	return len(p), nil
}

func (f *fakeTerminalProcess) Resize(uint16, uint16) error { return nil }
func (f *fakeTerminalProcess) Wait() error                 { <-f.closed; return nil }
func (f *fakeTerminalProcess) Close() error {
	select {
	case <-f.closed:
	default:
		close(f.closed)
	}
	return nil
}

func TestInputWriterSeparatesStandaloneCROutsidePasteBurst(t *testing.T) {
	pty := &fakeTerminalProcess{
		notify: make(chan struct{}, 8),
		closed: make(chan struct{}),
	}
	streams := newTerminalStreams(func(protocol.Envelope) error { return nil })
	_, cancel := context.WithCancel(context.Background())
	stream := &terminalStream{
		pty:    pty,
		cancel: cancel,
		in:     make(chan []byte, terminalInputQueueSize),
		closed: make(chan struct{}),
	}
	streams.active["s1"] = stream
	t.Cleanup(func() {
		stream.close()
		_ = pty.Close()
	})
	streams.startInputWriter("s1", stream)

	streams.input(&protocol.StreamData{StreamID: "s1", Data: []byte("/help")})
	streams.input(&protocol.StreamData{StreamID: "s1", Data: []byte("\r")})

	deadline := time.After(2 * time.Second)
	for {
		pty.mu.Lock()
		n := len(pty.writes)
		pty.mu.Unlock()
		if n >= 2 {
			break
		}
		select {
		case <-pty.notify:
		case <-deadline:
			t.Fatalf("timed out waiting for writes")
		}
	}

	pty.mu.Lock()
	defer pty.mu.Unlock()
	if string(pty.writes[0].data) != "/help" || string(pty.writes[1].data) != "\r" {
		t.Fatalf("unexpected writes: %q, %q", pty.writes[0].data, pty.writes[1].data)
	}
	gap := pty.writes[1].at.Sub(pty.writes[0].at)
	if gap < 120*time.Millisecond {
		t.Fatalf("standalone CR arrived too soon after text (%v), would trigger TUI paste-burst", gap)
	}
}

func TestInputWriterSeparatesStandaloneCRWithTrailingInputQueued(t *testing.T) {
	pty := &fakeTerminalProcess{
		notify: make(chan struct{}, 8),
		closed: make(chan struct{}),
	}
	streams := newTerminalStreams(func(protocol.Envelope) error { return nil })
	_, cancel := context.WithCancel(context.Background())
	stream := &terminalStream{
		pty:    pty,
		cancel: cancel,
		in:     make(chan []byte, terminalInputQueueSize),
		closed: make(chan struct{}),
	}
	streams.active["s1"] = stream
	t.Cleanup(func() {
		stream.close()
		_ = pty.Close()
	})

	// Queue body, standalone CR, and trailing keystroke before the writer starts
	// so len(stream.in) > 0 when "\r" is popped.
	streams.input(&protocol.StreamData{StreamID: "s1", Data: []byte("/help")})
	streams.input(&protocol.StreamData{StreamID: "s1", Data: []byte("\r")})
	streams.input(&protocol.StreamData{StreamID: "s1", Data: []byte("z")})
	streams.startInputWriter("s1", stream)

	deadline := time.After(2 * time.Second)
	for {
		pty.mu.Lock()
		n := len(pty.writes)
		pty.mu.Unlock()
		if n >= 3 {
			break
		}
		select {
		case <-pty.notify:
		case <-deadline:
			t.Fatalf("timed out waiting for writes")
		}
	}

	pty.mu.Lock()
	defer pty.mu.Unlock()
	if string(pty.writes[0].data) != "/help" || string(pty.writes[1].data) != "\r" || string(pty.writes[2].data) != "z" {
		t.Fatalf("unexpected writes order/content: %q, %q, %q", pty.writes[0].data, pty.writes[1].data, pty.writes[2].data)
	}
	preCRGap := pty.writes[1].at.Sub(pty.writes[0].at)
	if preCRGap < 120*time.Millisecond {
		t.Fatalf("standalone CR with trailing input arrived too soon after text (%v), would trigger TUI paste-burst", preCRGap)
	}
	postCRGapActual := pty.writes[2].at.Sub(pty.writes[1].at)
	if postCRGapActual < 50*time.Millisecond {
		t.Fatalf("trailing input arrived too soon after standalone CR (%v), would coalesce with CR in ConPTY", postCRGapActual)
	}
}

func TestInputWriterSeparatesConsecutiveStandaloneCR(t *testing.T) {
	pty := &fakeTerminalProcess{
		notify: make(chan struct{}, 8),
		closed: make(chan struct{}),
	}
	streams := newTerminalStreams(func(protocol.Envelope) error { return nil })
	_, cancel := context.WithCancel(context.Background())
	stream := &terminalStream{
		pty:    pty,
		cancel: cancel,
		in:     make(chan []byte, terminalInputQueueSize),
		closed: make(chan struct{}),
	}
	streams.active["s1"] = stream
	t.Cleanup(func() {
		stream.close()
		_ = pty.Close()
	})

	streams.input(&protocol.StreamData{StreamID: "s1", Data: []byte("\r")})
	streams.input(&protocol.StreamData{StreamID: "s1", Data: []byte("\r")})
	streams.startInputWriter("s1", stream)

	deadline := time.After(2 * time.Second)
	for {
		pty.mu.Lock()
		n := len(pty.writes)
		pty.mu.Unlock()
		if n >= 2 {
			break
		}
		select {
		case <-pty.notify:
		case <-deadline:
			t.Fatalf("timed out waiting for writes")
		}
	}

	pty.mu.Lock()
	defer pty.mu.Unlock()
	if string(pty.writes[0].data) != "\r" || string(pty.writes[1].data) != "\r" {
		t.Fatalf("unexpected writes: %q, %q", pty.writes[0].data, pty.writes[1].data)
	}
	if gap := pty.writes[1].at.Sub(pty.writes[0].at); gap < 50*time.Millisecond {
		t.Fatalf("consecutive standalone CR arrived too soon (%v), would coalesce in ConPTY", gap)
	}
}

func TestTerminalAttachUsesUTF8(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	socketDir, err := os.MkdirTemp("/tmp", "sinthmux-utf8-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	t.Setenv("TMUX_TMPDIR", socketDir)
	t.Setenv("TMUX", "")
	t.Setenv("LANG", "C")
	t.Setenv("LC_ALL", "C")
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-server").Run() })
	if output, err := exec.Command("tmux", "new-session", "-d", "-s", "utf8_test").CombinedOutput(); err != nil {
		t.Fatalf("create session: %v: %s", err, output)
	}

	streams := newTerminalStreams(func(protocol.Envelope) error { return nil })
	t.Cleanup(streams.closeAll)
	streams.open(&protocol.StreamOpen{StreamID: "test", Session: "utf8_test", Cols: 80, Rows: 24})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		output, err := exec.Command("tmux", "list-clients", "-F", "#{client_utf8}").CombinedOutput()
		if err == nil && strings.TrimSpace(string(output)) == "1" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("attached tmux client did not enable UTF-8")
}
