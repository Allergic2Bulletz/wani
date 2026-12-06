package server

import (
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// inviteTTL is how long a pond invite nameplate stays valid if unused.
const inviteTTL = 24 * time.Hour

// pondInvite is a single-use invite nameplate pointing at a pond.
type pondInvite struct {
	pondID    string
	expiresAt time.Time
}

// PondRegistry tracks which ponds are currently reachable (via their
// long-lived control connection) and active invite nameplates. The server
// never sees pond member data or invite words — only pond IDs (fingerprints)
// and short nameplate numbers, same principle as transfer session nameplates.
type PondRegistry struct {
	mu         sync.Mutex
	conns      map[string]*websocket.Conn // pondID -> control connection
	connToPond map[*websocket.Conn]string
	// connMu holds one write mutex per control connection — gorilla/websocket
	// panics on concurrent writes to the same *websocket.Conn, and a pond's
	// control connection is written to both by its own goroutine (acking its
	// own requests) and by every other member's goroutine that connects to
	// it (pond_incoming notifications), so it needs the same per-connection
	// locking Session already does for its sender/receiver connections.
	connMu  map[*websocket.Conn]*sync.Mutex
	invites map[string]*pondInvite // nameplate -> invite
}

// NewPondRegistry creates an empty PondRegistry.
func NewPondRegistry() *PondRegistry {
	return &PondRegistry{
		conns:      make(map[string]*websocket.Conn),
		connToPond: make(map[*websocket.Conn]string),
		connMu:     make(map[*websocket.Conn]*sync.Mutex),
		invites:    make(map[string]*pondInvite),
	}
}

// Register makes pondID reachable at conn. Last registration wins — a pond
// reconnecting after a drop simply re-registers; a squatter who registers
// first can only cause denial of service, since members verify the pond's
// key over mutual TLS regardless of who's currently registered as it.
func (r *PondRegistry) Register(pondID string, conn *websocket.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conns[pondID] = conn
	r.connToPond[conn] = pondID
	if _, ok := r.connMu[conn]; !ok {
		r.connMu[conn] = &sync.Mutex{}
	}
}

// Unregister removes conn's pond registration, e.g. on disconnect. Only
// clears the pondID->conn entry if conn is still the registered one, so an
// old connection's cleanup can't clobber a newer reconnection.
func (r *PondRegistry) Unregister(conn *websocket.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pondID, ok := r.connToPond[conn]
	if !ok {
		return
	}
	delete(r.connToPond, conn)
	delete(r.connMu, conn)
	if r.conns[pondID] == conn {
		delete(r.conns, pondID)
	}
}

// WriteJSON writes v to conn, serialized against any other write to that
// same connection going through this registry. Every write to a pond
// control connection — whether from the pond's own goroutine or from a
// member's goroutine notifying it — must go through this, not conn.WriteJSON
// directly.
func (r *PondRegistry) WriteJSON(conn *websocket.Conn, v any) error {
	r.mu.Lock()
	mu, ok := r.connMu[conn]
	if !ok {
		mu = &sync.Mutex{}
		r.connMu[conn] = mu
	}
	r.mu.Unlock()

	mu.Lock()
	defer mu.Unlock()
	return conn.WriteJSON(v)
}

// Lookup returns the control connection currently registered for pondID.
func (r *PondRegistry) Lookup(pondID string) (*websocket.Conn, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	conn, ok := r.conns[pondID]
	return conn, ok
}

// PondIDForConn returns the pond ID conn is registered as, if any.
func (r *PondRegistry) PondIDForConn(conn *websocket.Conn) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.connToPond[conn]
	return id, ok
}

// CreateInvite allocates the smallest unused positive-integer nameplate for
// pondID, valid for inviteTTL and single-use.
func (r *PondRegistry) CreateInvite(pondID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.evictExpiredLocked()
	for n := 1; ; n++ {
		candidate := strconv.Itoa(n)
		if _, exists := r.invites[candidate]; !exists {
			r.invites[candidate] = &pondInvite{pondID: pondID, expiresAt: time.Now().Add(inviteTTL)}
			return candidate
		}
	}
}

// LookupInvite returns the pond ID for nameplate, if it exists and hasn't
// expired. This is deliberately non-consuming — it's just routing, used on
// every pond_connect attempt for that nameplate, success or not. Real
// single-use enforcement happens one layer up, in the pond's own database
// (it's the only one that knows whether a join actually succeeded); the
// signaling server doesn't see enough to tell the two apart.
func (r *PondRegistry) LookupInvite(nameplate string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	inv, ok := r.invites[nameplate]
	if !ok || time.Now().After(inv.expiresAt) {
		return "", false
	}
	return inv.pondID, true
}

func (r *PondRegistry) evictExpiredLocked() {
	now := time.Now()
	for k, inv := range r.invites {
		if now.After(inv.expiresAt) {
			delete(r.invites, k)
		}
	}
}
