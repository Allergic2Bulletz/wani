package server

import (
	"sync"
	"testing"

	"github.com/gorilla/websocket"
)

// fakeConn returns a distinct *websocket.Conn usable only as a map key —
// CreateSender never dials or writes to it.
func fakeConn() *websocket.Conn {
	return new(websocket.Conn)
}

func TestCreateSenderAllocatesSmallestUnusedNameplate(t *testing.T) {
	ss := NewSessionStore()

	n1, _ := ss.CreateSender(fakeConn())
	if n1 != "1" {
		t.Fatalf("first nameplate = %q, want %q", n1, "1")
	}

	n2, _ := ss.CreateSender(fakeConn())
	if n2 != "2" {
		t.Fatalf("second nameplate = %q, want %q", n2, "2")
	}

	n3, _ := ss.CreateSender(fakeConn())
	if n3 != "3" {
		t.Fatalf("third nameplate = %q, want %q", n3, "3")
	}
}

func TestCreateSenderReusesNameplateAfterDelete(t *testing.T) {
	ss := NewSessionStore()

	n1, _ := ss.CreateSender(fakeConn())
	n2, _ := ss.CreateSender(fakeConn())
	if n1 != "1" || n2 != "2" {
		t.Fatalf("got nameplates %q, %q, want 1, 2", n1, n2)
	}

	ss.Delete(n1)

	n3, _ := ss.CreateSender(fakeConn())
	if n3 != "1" {
		t.Fatalf("nameplate after delete = %q, want reused %q", n3, "1")
	}
}

func TestCreateSenderConcurrentAllocationsAreUnique(t *testing.T) {
	ss := NewSessionStore()

	const n = 50
	results := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			nameplate, _ := ss.CreateSender(fakeConn())
			results[i] = nameplate
		}(i)
	}
	wg.Wait()

	seen := make(map[string]bool, n)
	for _, r := range results {
		if seen[r] {
			t.Fatalf("nameplate %q allocated more than once", r)
		}
		seen[r] = true
	}
}
