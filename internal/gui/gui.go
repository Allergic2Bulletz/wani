// Package gui serves a localhost-only HTTP API and the embedded web frontend
// for wani-client. It talks to internal/client for the actual transfer work
// and never prints to the terminal — cmd/wani-client owns that.
package gui

import (
	"context"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"sync"

	"github.com/Allergic2Bulletz/wani/internal/pond"
)

// Options configures a Server.
type Options struct {
	ServerURL string // signaling server WebSocket URL used for Send/Receive and ponds
	DataDir   string // resolved data directory (device key, ponds.json, hosted pond)
}

// pondStatus is this server's cached view of one joined pond's live state,
// kept up to date by that pond's background watch loop (see watchPond) —
// so the Ponds list can show online/offline and an inbox badge without a
// network round trip on every page load.
type pondStatus struct {
	Online     bool
	InboxCount int
}

// Server is the localhost GUI backend: one random port, one random token,
// a JSON API under /api/, and the embedded frontend at /.
type Server struct {
	opts   Options
	token  string
	broker *broker

	mu   sync.Mutex // guards busy; only one Send/Receive runs at a time
	busy bool

	// bgCtx/bgCancel govern every background goroutine this server starts
	// (hosting a pond, watching joined ponds for inbox events) — canceling
	// it is how Stop tells them to wind down.
	bgCtx    context.Context
	bgCancel context.CancelFunc

	// hostMu guards hostPond/host: at most one hosted pond per device in
	// the MVP, same assumption pond.Open makes for the CLI.
	hostMu   sync.Mutex
	hostPond *pond.Pond
	host     *pond.Host
	hostUp   bool

	// statusMu guards status and watching, used for every *joined* pond
	// (as opposed to hostPond above, which is this device's own hosted
	// pond, if any).
	statusMu sync.Mutex
	status   map[string]*pondStatus
	watching map[string]bool

	// done is closed by Stop so long-lived handlers (handleEvents) wake up and
	// return immediately instead of leaving Shutdown waiting on them until its
	// context times out — Shutdown only waits for handlers to return on their
	// own, it doesn't cancel them.
	done      chan struct{}
	closeOnce sync.Once

	listener net.Listener
	httpSrv  *http.Server
}

// New builds a Server with a fresh random token. It doesn't bind a port yet;
// call Start for that.
func New(opts Options) (*Server, error) {
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	return &Server{
		opts:     opts,
		token:    token,
		broker:   newBroker(),
		done:     make(chan struct{}),
		status:   make(map[string]*pondStatus),
		watching: make(map[string]bool),
	}, nil
}

// Start binds 127.0.0.1 on a random free port and begins serving in the
// background. Call URL() for the address to open in a browser.
func (s *Server) Start() error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("gui.Start: listen: %w", err)
	}
	s.listener = ln
	s.bgCtx, s.bgCancel = context.WithCancel(context.Background())

	mux := http.NewServeMux()
	webRoot, err := fs.Sub(webFS, "web")
	if err != nil {
		return fmt.Errorf("gui.Start: web fs: %w", err)
	}
	mux.Handle("/", http.FileServer(http.FS(webRoot)))
	mux.HandleFunc("/api/events", s.withAuth(s.handleEvents))
	mux.HandleFunc("/api/send", s.withAuth(s.handleSend))
	mux.HandleFunc("/api/receive", s.withAuth(s.handleReceive))
	mux.HandleFunc("/api/browse-file", s.withAuth(s.handleBrowseFile))
	mux.HandleFunc("/api/browse-folder", s.withAuth(s.handleBrowseFolder))

	mux.HandleFunc("GET /api/ponds", s.withAuth(s.handlePondsList))
	mux.HandleFunc("POST /api/ponds/join", s.withAuth(s.handlePondJoin))
	mux.HandleFunc("GET /api/ponds/{pondID}/hello", s.withAuth(s.handlePondHello))
	mux.HandleFunc("GET /api/ponds/{pondID}/members", s.withAuth(s.handlePondMembers))
	mux.HandleFunc("GET /api/ponds/{pondID}/files", s.withAuth(s.handlePondFiles))
	mux.HandleFunc("POST /api/ponds/{pondID}/upload", s.withAuth(s.handlePondUpload))
	mux.HandleFunc("POST /api/ponds/{pondID}/send", s.withAuth(s.handlePondSend))
	mux.HandleFunc("POST /api/ponds/{pondID}/download", s.withAuth(s.handlePondDownload))
	mux.HandleFunc("POST /api/ponds/{pondID}/delete", s.withAuth(s.handlePondDelete))
	mux.HandleFunc("POST /api/ponds/{pondID}/inbox/accept", s.withAuth(s.handlePondInboxAccept))
	mux.HandleFunc("POST /api/ponds/{pondID}/inbox/decline", s.withAuth(s.handlePondInboxDecline))

	mux.HandleFunc("GET /api/host/status", s.withAuth(s.handleHostStatus))
	mux.HandleFunc("POST /api/host/create", s.withAuth(s.handleHostCreate))
	mux.HandleFunc("POST /api/host/invite", s.withAuth(s.handleHostInvite))
	mux.HandleFunc("POST /api/host/settings", s.withAuth(s.handleHostSettings))
	mux.HandleFunc("GET /api/host/self/files", s.withAuth(s.handleHostSelfFiles))
	mux.HandleFunc("GET /api/host/self/members", s.withAuth(s.handleHostSelfMembers))
	mux.HandleFunc("POST /api/host/self/upload", s.withAuth(s.handleHostSelfUpload))
	mux.HandleFunc("POST /api/host/self/send", s.withAuth(s.handleHostSelfSend))
	mux.HandleFunc("POST /api/host/self/download", s.withAuth(s.handleHostSelfDownload))
	mux.HandleFunc("POST /api/host/self/delete", s.withAuth(s.handleHostSelfDelete))
	mux.HandleFunc("POST /api/host/self/inbox/accept", s.withAuth(s.handleHostSelfInboxAccept))
	mux.HandleFunc("POST /api/host/self/inbox/decline", s.withAuth(s.handleHostSelfInboxDecline))

	s.httpSrv = &http.Server{Handler: mux}
	go s.httpSrv.Serve(ln) //nolint:errcheck

	s.autoStartHosting()
	s.watchAllJoinedPonds()

	return nil
}

// Stop shuts the server down, waking up any blocked long-lived handlers first.
func (s *Server) Stop(ctx context.Context) error {
	s.closeOnce.Do(func() { close(s.done) })
	if s.bgCancel != nil {
		s.bgCancel()
	}
	if s.httpSrv == nil {
		return nil
	}
	return s.httpSrv.Shutdown(ctx)
}

// Addr returns the bound host:port (available after Start).
func (s *Server) Addr() string {
	return s.listener.Addr().String()
}

// URL returns the browser URL, token included as a fragment (never sent to
// the server over the wire; the frontend JS reads it from location.hash).
func (s *Server) URL() string {
	return fmt.Sprintf("http://%s/#token=%s", s.Addr(), s.token)
}

// requestCtx returns a context canceled when either the HTTP request ends
// or the server is shutting down. Pond operations dial out over ICE/QUIC
// and can block for up to 60s setting that up (see dialPondMutualTLS);
// http.Server.Shutdown does not cancel in-flight requests' contexts on its
// own, so without this, closing the app while one of those calls is in
// flight makes Shutdown wait out Stop's own deadline and return a
// confusing "context deadline exceeded" instead of exiting promptly.
func (s *Server) requestCtx(r *http.Request) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(r.Context())
	go func() {
		select {
		case <-s.bgCtx.Done():
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// withAuth rejects any /api/ call that doesn't carry the correct token, so a
// page in another browser tab can't drive this instance's transfers.
func (s *Server) withAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Wani-Token") != s.token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

// tryStart marks the server busy if it's idle, returning false if a
// Send/Receive is already running (only one at a time in the MVP).
func (s *Server) tryStart() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy {
		return false
	}
	s.busy = true
	return true
}

func (s *Server) finish() {
	s.mu.Lock()
	s.busy = false
	s.mu.Unlock()
}
