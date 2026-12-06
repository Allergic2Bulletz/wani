package server

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sync"

	"github.com/gorilla/websocket"
)

// Server holds the HTTP mux, listen address, and signaling state.
type Server struct {
	addr    string
	mux     *http.ServeMux
	store   *SessionStore
	ponds   *PondRegistry
	httpSrv *http.Server

	connsMu sync.Mutex
	conns   map[*websocket.Conn]struct{}
}

// New creates a Server listening on addr and registers all handlers.
// ctx is used to stop background goroutines (e.g. session cleanup).
func New(ctx context.Context, addr string) *Server {
	mux := http.NewServeMux()
	store := NewSessionStore()
	s := &Server{
		addr:  addr,
		mux:   mux,
		store: store,
		ponds: NewPondRegistry(),
		conns: make(map[*websocket.Conn]struct{}),
	}
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/ws", s.handleWS)
	store.StartCleanup(ctx)
	return s
}

// ListenAndServe starts the HTTP server. It blocks until the server stops
// (via Shutdown) or fails.
func (s *Server) ListenAndServe() error {
	fmt.Fprintf(os.Stderr, "wani-server: listening on %s\n", s.addr)
	s.httpSrv = &http.Server{Addr: s.addr, Handler: s.mux}
	if err := s.httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("server.ListenAndServe: %w", err)
	}
	return nil
}

// Shutdown stops the server gracefully. Every signaling connection this
// server holds is long-lived by design (a sender waiting for a receiver, a
// pond's control connection, ...), so http.Server.Shutdown's normal
// wait-for-connections-to-go-idle behavior would hang indefinitely — we
// forcibly close every tracked WebSocket connection first, which unblocks
// their read loops immediately and lets Shutdown finish quickly.
func (s *Server) Shutdown(ctx context.Context) error {
	s.closeAllConns()
	if s.httpSrv == nil {
		return nil
	}
	if err := s.httpSrv.Shutdown(ctx); err != nil {
		return fmt.Errorf("server.Shutdown: %w", err)
	}
	return nil
}

func (s *Server) trackConn(c *websocket.Conn) {
	s.connsMu.Lock()
	s.conns[c] = struct{}{}
	s.connsMu.Unlock()
}

func (s *Server) untrackConn(c *websocket.Conn) {
	s.connsMu.Lock()
	delete(s.conns, c)
	s.connsMu.Unlock()
}

func (s *Server) closeAllConns() {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	for c := range s.conns {
		c.Close() //nolint:errcheck
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("Server is listening on " + s.addr + "\n"))
}
