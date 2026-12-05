package main

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/sinthmux/sinthmux/pkg/protocol"
)

// terminalProcess is a tmux client attached to a pseudo terminal: a Unix PTY
// on macOS/Linux, a ConPTY on Windows (see terminal_unix.go / terminal_windows.go).
type terminalProcess interface {
	io.ReadWriteCloser
	Resize(cols, rows uint16) error
	Wait() error
}

const terminalInputQueueSize = 64

type terminalStream struct {
	pty        terminalProcess
	cancel     context.CancelFunc
	in         chan []byte
	closed     chan struct{}
	closeOnce  sync.Once
	reportOnce sync.Once
}

func (t *terminalStream) close() {
	t.cancel()
	t.closeOnce.Do(func() {
		if t.closed != nil {
			close(t.closed)
		}
		_ = t.pty.Close()
	})
}

type terminalStreams struct {
	mu     sync.Mutex
	active map[string]*terminalStream
	send   func(protocol.Envelope) error
}

func newTerminalStreams(send func(protocol.Envelope) error) *terminalStreams {
	return &terminalStreams{active: make(map[string]*terminalStream), send: send}
}

func (s *terminalStreams) open(request *protocol.StreamOpen) {
	if request == nil || request.StreamID == "" {
		return
	}
	if !protocol.ValidSessionName(request.Session) || request.Cols == 0 || request.Rows == 0 {
		s.reportClose(request.StreamID, "invalid terminal request")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	file, err := startAttach(ctx, request.Session, request.Cols, request.Rows)
	if err != nil {
		cancel()
		s.reportClose(request.StreamID, fmt.Sprintf("cannot open tmux session: %v", err))
		return
	}
	stream := &terminalStream{
		pty:    file,
		cancel: cancel,
		in:     make(chan []byte, terminalInputQueueSize),
		closed: make(chan struct{}),
	}
	s.mu.Lock()
	if _, exists := s.active[request.StreamID]; exists {
		s.mu.Unlock()
		stream.close()
		_ = file.Wait()
		return
	}
	s.active[request.StreamID] = stream
	s.mu.Unlock()
	s.startInputWriter(request.StreamID, stream)
	go func() {
		buffer := make([]byte, 4096)
		for {
			count, readErr := file.Read(buffer)
			if count > 0 {
				data := append([]byte(nil), buffer[:count]...)
				if s.send(protocol.Envelope{Version: protocol.Version, Type: protocol.MessageStreamData, StreamData: &protocol.StreamData{StreamID: request.StreamID, Data: data}}) != nil {
					s.terminate(request.StreamID, stream, "terminal output failed: send", true)
					break
				}
			}
			if readErr != nil {
				break
			}
		}
		_ = file.Wait()
		s.mu.Lock()
		current := s.active[request.StreamID]
		if current == stream {
			delete(s.active, request.StreamID)
		}
		s.mu.Unlock()
		if current == stream {
			s.reportCloseOnce(stream, request.StreamID, "terminal exited")
		}
		stream.close()
	}()
}

func (s *terminalStreams) reportClose(id, reason string) {
	_ = s.send(protocol.Envelope{Version: protocol.Version, Type: protocol.MessageStreamClose, StreamClose: &protocol.StreamClose{StreamID: id, Reason: reason}})
}

func (s *terminalStreams) reportCloseOnce(stream *terminalStream, id, reason string) {
	stream.reportOnce.Do(func() { s.reportClose(id, reason) })
}

func (s *terminalStreams) terminate(id string, stream *terminalStream, reason string, notify bool) {
	s.mu.Lock()
	owned := s.active[id] == stream
	if owned {
		delete(s.active, id)
	}
	s.mu.Unlock()
	stream.close()
	if notify && owned {
		s.reportCloseOnce(stream, id, reason)
	}
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if n < 0 || n > len(data) {
			return fmt.Errorf("invalid terminal write count %d", n)
		}
		data = data[n:]
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

const (
	submitBurstGap = 150 * time.Millisecond
	postCRGap      = 80 * time.Millisecond
)

// startInputWriter drains queued input frames into stream.pty off the WebSocket
// reader goroutine so backpressure in one terminal cannot stall RPCs, pings, or
// other terminal streams on the connector.
func (s *terminalStreams) startInputWriter(id string, stream *terminalStream) {
	go func() {
		var lastNonCR time.Time
		var lastCR time.Time
		for {
			select {
			case <-stream.closed:
				return
			case chunk := <-stream.in:
				isStandaloneCR := len(chunk) == 1 && chunk[0] == '\r'
				var wait time.Duration
				if !lastCR.IsZero() {
					if remaining := postCRGap - time.Since(lastCR); remaining > wait {
						wait = remaining
					}
				}
				if isStandaloneCR && !lastNonCR.IsZero() {
					if remaining := submitBurstGap - time.Since(lastNonCR); remaining > wait {
						wait = remaining
					}
				}
				if wait > 0 {
					timer := time.NewTimer(wait)
					select {
					case <-stream.closed:
						timer.Stop()
						return
					case <-timer.C:
					}
				}
				if err := writeAll(stream.pty, chunk); err != nil {
					s.terminate(id, stream, "terminal input failed: "+err.Error(), true)
					return
				}
				now := time.Now()
				if isStandaloneCR {
					lastCR = now
				} else if len(chunk) > 0 {
					lastCR = time.Time{}
					lastNonCR = now
				}
			}
		}
	}()
}

func (s *terminalStreams) input(data *protocol.StreamData) {
	if data == nil || len(data.Data) > 16<<10 {
		return
	}
	s.mu.Lock()
	stream := s.active[data.StreamID]
	s.mu.Unlock()
	if stream == nil {
		return
	}
	if stream.in != nil {
		chunk := append([]byte(nil), data.Data...)
		select {
		case <-stream.closed:
		case stream.in <- chunk:
		default:
			s.terminate(data.StreamID, stream, "terminal input buffer exceeded", true)
		}
		return
	}
	if err := writeAll(stream.pty, data.Data); err != nil {
		s.terminate(data.StreamID, stream, "terminal input failed: "+err.Error(), true)
	}
}

func (s *terminalStreams) resize(size *protocol.StreamResize) {
	if size == nil || size.Cols == 0 || size.Rows == 0 {
		return
	}
	s.mu.Lock()
	stream := s.active[size.StreamID]
	s.mu.Unlock()
	if stream != nil {
		_ = stream.pty.Resize(size.Cols, size.Rows)
	}
}

func (s *terminalStreams) close(id string) {
	s.mu.Lock()
	stream := s.active[id]
	delete(s.active, id)
	s.mu.Unlock()
	if stream != nil {
		s.terminate(id, stream, "terminal closed", false)
	}
}

func (s *terminalStreams) closeAll() {
	s.mu.Lock()
	streams := s.active
	s.active = make(map[string]*terminalStream)
	s.mu.Unlock()
	for id, stream := range streams {
		s.terminate(id, stream, "terminal closed", false)
	}
}
