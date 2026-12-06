package server

import (
	"testing"
	"time"
)

func TestPondRegistryRegisterAndLookup(t *testing.T) {
	r := NewPondRegistry()
	conn := fakeConn()

	if _, ok := r.Lookup("pond1"); ok {
		t.Fatal("pond1 should not be registered yet")
	}

	r.Register("pond1", conn)
	got, ok := r.Lookup("pond1")
	if !ok || got != conn {
		t.Fatalf("Lookup(pond1) = %v, %v; want %v, true", got, ok, conn)
	}

	id, ok := r.PondIDForConn(conn)
	if !ok || id != "pond1" {
		t.Fatalf("PondIDForConn = %q, %v; want pond1, true", id, ok)
	}
}

func TestPondRegistryLastRegistrationWins(t *testing.T) {
	r := NewPondRegistry()
	conn1, conn2 := fakeConn(), fakeConn()

	r.Register("pond1", conn1)
	r.Register("pond1", conn2)

	got, ok := r.Lookup("pond1")
	if !ok || got != conn2 {
		t.Fatalf("Lookup(pond1) = %v; want conn2 (last writer wins)", got)
	}
}

func TestPondRegistryUnregisterIgnoresStaleConn(t *testing.T) {
	r := NewPondRegistry()
	conn1, conn2 := fakeConn(), fakeConn()

	r.Register("pond1", conn1)
	r.Register("pond1", conn2) // conn2 is now the live registration
	r.Unregister(conn1)        // stale — should not remove pond1

	got, ok := r.Lookup("pond1")
	if !ok || got != conn2 {
		t.Fatalf("Lookup(pond1) = %v, %v; want conn2, true (stale unregister must not evict current)", got, ok)
	}

	r.Unregister(conn2)
	if _, ok := r.Lookup("pond1"); ok {
		t.Fatal("pond1 should be gone after unregistering its current connection")
	}
}

func TestPondRegistryLookupInviteIsNonConsuming(t *testing.T) {
	// LookupInvite is deliberately not single-use at this layer — every
	// pond_connect attempt for a nameplate looks it up, success or not.
	// Real single-use enforcement is the pond's own database, one layer up.
	r := NewPondRegistry()
	r.Register("pond1", fakeConn())

	nameplate := r.CreateInvite("pond1")

	pondID, ok := r.LookupInvite(nameplate)
	if !ok || pondID != "pond1" {
		t.Fatalf("first LookupInvite = %q, %v; want pond1, true", pondID, ok)
	}

	pondID, ok = r.LookupInvite(nameplate)
	if !ok || pondID != "pond1" {
		t.Fatalf("second LookupInvite = %q, %v; want pond1, true (not single-use at this layer)", pondID, ok)
	}
}

func TestPondRegistryInviteExpiry(t *testing.T) {
	r := NewPondRegistry()
	r.Register("pond1", fakeConn())
	nameplate := r.CreateInvite("pond1")

	// Force expiry without waiting 24h.
	r.mu.Lock()
	r.invites[nameplate].expiresAt = time.Now().Add(-time.Second)
	r.mu.Unlock()

	if _, ok := r.LookupInvite(nameplate); ok {
		t.Fatal("expired invite should not resolve")
	}
}

func TestPondRegistryCreateInviteAllocatesSmallestUnused(t *testing.T) {
	r := NewPondRegistry()
	r.Register("pond1", fakeConn())

	n1 := r.CreateInvite("pond1")
	n2 := r.CreateInvite("pond1")
	if n1 != "1" || n2 != "2" {
		t.Fatalf("got nameplates %q, %q; want 1, 2", n1, n2)
	}

	// Expiring (not consuming) n1 frees it up for reuse — CreateInvite
	// evicts expired entries lazily before allocating the next one.
	r.mu.Lock()
	r.invites[n1].expiresAt = time.Now().Add(-time.Second)
	r.mu.Unlock()

	n3 := r.CreateInvite("pond1")
	if n3 != "1" {
		t.Fatalf("expected reused nameplate %q, got %q", "1", n3)
	}
}
