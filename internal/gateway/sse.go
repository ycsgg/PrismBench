package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// SSE reader & writer distilled from yetone/magpie/internal/gateway/sse.go.

// readSSE walks a Server-Sent Events stream, invoking fn for each event.
func readSSE(r io.Reader, fn func(event, data string) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 32<<20)
	var event string
	var data []string
	flush := func() error {
		if len(data) == 0 {
			event = ""
			return nil
		}
		err := fn(event, strings.Join(data, "\n"))
		event, data = "", nil
		return err
	}
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		switch {
		case line == "":
			if err := flush(); err != nil {
				return err
			}
		case strings.HasPrefix(line, ":"):
			// SSE keepalive comment, ignore
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(line[6:])
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(line[5:], " "))
		}
	}
	if err := flush(); err != nil {
		return err
	}
	return sc.Err()
}

// sseWriter writes Server-Sent Events to an http.ResponseWriter and flushes each event.
type sseWriter struct {
	w     http.ResponseWriter
	f     http.Flusher
	begun bool
}

func newSSEWriter(w http.ResponseWriter) *sseWriter {
	f, _ := w.(http.Flusher)
	return &sseWriter{w: w, f: f}
}

func (s *sseWriter) begin() {
	if s.begun {
		return
	}
	s.begun = true
	h := s.w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	s.w.WriteHeader(http.StatusOK)
	s.flush()
}

func (s *sseWriter) flush() {
	if s.f != nil {
		s.f.Flush()
	}
}

func (s *sseWriter) WriteEvent(name string, v any) {
	s.begin()
	_, _ = s.w.Write(formatSSE(name, v))
	s.flush()
}

func (s *sseWriter) WriteRaw(name, data string) {
	s.begin()
	_, _ = s.w.Write(formatSSE(name, data))
	s.flush()
}

func formatSSE(name string, v any) []byte {
	var b bytes.Buffer
	if name != "" {
		b.WriteString("event: ")
		b.WriteString(name)
		b.WriteByte('\n')
	}
	switch x := v.(type) {
	case string:
		for _, line := range strings.Split(x, "\n") {
			b.WriteString("data: ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
	case []byte:
		b.WriteString("data: ")
		b.Write(x)
		b.WriteByte('\n')
	case json.RawMessage:
		b.WriteString("data: ")
		b.Write(x)
		b.WriteByte('\n')
	default:
		j, _ := json.Marshal(x)
		b.WriteString("data: ")
		b.Write(j)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return b.Bytes()
}

// jsonWhole tracks streamed JSON fragments to detect when a complete object/array has arrived.
type jsonWhole struct {
	depth int
	str   bool
	esc   bool
	began bool
}

func (j *jsonWhole) feed(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case j.esc:
			j.esc = false
		case j.str:
			if c == '\\' {
				j.esc = true
			} else if c == '"' {
				j.str = false
			}
		case c == '"':
			j.str = true
			if j.depth == 0 {
				j.began = false
			}
		case c == '{' || c == '[':
			j.depth++
			j.began = true
		case c == '}' || c == ']':
			j.depth--
		case c != ' ' && c != '\t' && c != '\n' && c != '\r' && j.depth == 0:
			j.began = false
		}
	}
	return j.began && j.depth == 0 && !j.str
}

// StreamDecoder converts a single upstream SSE payload into zero or more canonical Events.
type StreamDecoder interface {
	Decode(event, data string, emit func(Event)) error
	Flush(emit func(Event))
}

// StreamEncoder writes canonical Events to a client SSE stream in the client's protocol.
type StreamEncoder interface {
	Emit(ev Event)
	Finish()
}
