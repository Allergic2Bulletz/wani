package gui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/Allergic2Bulletz/wani/internal/client"
	"github.com/Allergic2Bulletz/wani/internal/protocol"
)

// broker fans out operation events to every connected /api/events stream.
// A slow or gone subscriber is dropped rather than blocking the sender.
type broker struct {
	mu   sync.Mutex
	subs map[chan []byte]struct{}
}

func newBroker() *broker {
	return &broker{subs: make(map[chan []byte]struct{})}
}

func (b *broker) subscribe() chan []byte {
	ch := make(chan []byte, 32)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch
}

func (b *broker) unsubscribe(ch chan []byte) {
	b.mu.Lock()
	delete(b.subs, ch)
	b.mu.Unlock()
	close(ch)
}

func (b *broker) publish(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- data:
		default:
			// subscriber too slow; drop this event for it rather than block.
		}
	}
}

// handleEvents serves Server-Sent Events. Browsers can't attach a custom
// X-Wani-Token header to the built-in EventSource API, so the frontend uses
// fetch() with a streaming body (which can set headers) instead — this
// handler's output format (text/event-stream "data: ...\n\n" lines) is
// identical either way.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ch := s.broker.subscribe()
	defer s.broker.unsubscribe(ch)

	// A comment line every 15s keeps the connection from going silent long
	// enough that the OS, browser, or security software decides it's dead and
	// drops it — SSE comment lines (": ...") are ignored by readers but still
	// count as traffic.
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-s.done:
			return
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case data, ok := <-ch:
			if !ok {
				return
			}
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
	}
}

// eventsFor builds the client.Events callbacks that forward every transfer
// event to the broker as a JSON-tagged message for the GUI to render.
func (s *Server) eventsFor() client.Events {
	return client.Events{
		OnCode: func(code string) {
			s.broker.publish(map[string]any{"type": "code", "code": code})
		},
		OnStatus: func(status string) {
			s.broker.publish(map[string]any{"type": "status", "message": status})
		},
		OnManifest: func(m protocol.Manifest) {
			var totalBytes int64
			for _, f := range m.Files {
				totalBytes += f.Size
			}
			s.broker.publish(map[string]any{"type": "manifest", "files": len(m.Files), "bytes": totalBytes})
		},
		OnDestination: func(dir string) {
			s.broker.publish(map[string]any{"type": "destination", "dir": dir})
		},
		OnProgress: func(file string, fileDone, fileTotal, allDone, allTotal int64) {
			s.broker.publish(map[string]any{
				"type":       "progress",
				"file":       file,
				"file_done":  fileDone,
				"file_total": fileTotal,
				"all_done":   allDone,
				"all_total":  allTotal,
			})
		},
	}
}
