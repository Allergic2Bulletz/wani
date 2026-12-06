package server

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/Allergic2Bulletz/wani/internal/protocol"
)

// TestPondConnectConcurrentDoesNotPanic reproduces a real crash seen during
// GUI testing: the GUI's background per-pond watch loops made many
// members' pond_connect requests land close together, and handlePondConnect
// wrote to the pond's control connection from each member's own goroutine
// with no lock — gorilla/websocket panics on concurrent writes to one
// connection. Run with -race to also catch the underlying data race, not
// just the panic.
func TestPondConnectConcurrentDoesNotPanic(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := New(ctx, ":0")
	ts := httptest.NewServer(srv.mux)
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"

	pondConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial pond conn: %v", err)
	}
	defer pondConn.Close()

	if err := pondConn.WriteJSON(protocol.SignalMessage{Type: protocol.MsgPondRegister, Code: "pond1"}); err != nil {
		t.Fatalf("pond_register: %v", err)
	}
	var ack protocol.SignalMessage
	if err := pondConn.ReadJSON(&ack); err != nil || ack.Type != protocol.MsgPondRegistered {
		t.Fatalf("pond_registered ack: %v, %+v", err, ack)
	}

	// Keep reading on the pond side so incoming pond_incoming notifications
	// don't back up — a full read buffer would make this test flaky for
	// reasons unrelated to the race it's meant to catch.
	go func() {
		var m protocol.SignalMessage
		for pondConn.ReadJSON(&m) == nil {
		}
	}()

	const n = 25
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
			if err != nil {
				t.Errorf("dial member conn: %v", err)
				return
			}
			defer conn.Close()
			if err := conn.WriteJSON(protocol.SignalMessage{Type: protocol.MsgPondConnect, Code: "pond1"}); err != nil {
				t.Errorf("pond_connect: %v", err)
				return
			}
			var resp protocol.SignalMessage
			_ = conn.ReadJSON(&resp) // best-effort; the point is the server side didn't panic/race
		}()
	}
	wg.Wait()
}
