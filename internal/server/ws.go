package server

import (
	"fmt"
	"net/http"

	"github.com/gorilla/websocket"

	"github.com/Allergic2Bulletz/wani/internal/protocol"
)

var upgrader = websocket.Upgrader{
	// TODO - Allow all origins for MVP — tighten for production.
	CheckOrigin: func(r *http.Request) bool { return true },
}

// handleWS upgrades an HTTP connection to WebSocket and processes signaling messages.
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		// Upgrade already wrote an HTTP error response; just return.
		return
	}
	s.trackConn(conn)
	defer func() {
		s.untrackConn(conn)
		conn.Close()
		s.cleanupConn(conn)
	}()

	for {
		var msg protocol.SignalMessage
		if err := conn.ReadJSON(&msg); err != nil {
			// Client disconnected or sent invalid JSON — clean up.
			return
		}
		if err := s.dispatch(conn, msg); err != nil {
			// Send error back to client then continue reading.
			writeErr(conn, err.Error())
		}
	}
}

// dispatch routes a received message to the appropriate handler.
func (s *Server) dispatch(conn *websocket.Conn, msg protocol.SignalMessage) error {
	switch msg.Type {
	case protocol.MsgCreateSession:
		return s.handleCreateSession(conn)
	case protocol.MsgJoinSession:
		return s.handleJoinSession(conn, msg.Code)
	case protocol.MsgRelay:
		return s.handleRelay(conn, protocol.MsgRelay, msg.Payload)
	case protocol.MsgICECandidate:
		// Relay ICE candidates opaquely — server does not parse SDP.
		return s.handleRelay(conn, protocol.MsgICECandidate, msg.Payload)
	case protocol.MsgICECredentials:
		// Relay ICE credentials opaquely — server does not inspect ufrag/pwd.
		return s.handleRelay(conn, protocol.MsgICECredentials, msg.Payload)
	case protocol.MsgPondRegister:
		return s.handlePondRegister(conn, msg.Code)
	case protocol.MsgPondInviteCreate:
		return s.handlePondInviteCreate(conn, msg.Code)
	case protocol.MsgPondConnect:
		return s.handlePondConnect(conn, msg.Code)
	default:
		return fmt.Errorf("unknown message type: %q", msg.Type)
	}
}

// handleCreateSession allocates a nameplate, stores the sender under it, and
// sends session_created. The nameplate is all the server ever learns of the
// pairing code — the 4 words are generated and known only by the clients.
func (s *Server) handleCreateSession(conn *websocket.Conn) error {
	nameplate, _ := s.store.CreateSender(conn)
	return conn.WriteJSON(protocol.SignalMessage{
		Type: protocol.MsgSessionCreated,
		Code: nameplate,
	})
}

// handleJoinSession attaches the receiver to an existing session and notifies both peers.
// code here is just the nameplate — the client strips the words before sending it.
func (s *Server) handleJoinSession(conn *websocket.Conn, code string) error {
	if code == "" {
		return fmt.Errorf("join_session: missing code")
	}
	if !protocol.ValidateNameplate(code) {
		return fmt.Errorf("join_session: invalid code format")
	}
	session, ok := s.store.AddReceiver(code, conn)
	if !ok {
		return fmt.Errorf("join_session: session not found or already joined")
	}
	// Notify receiver first, then sender.
	if err := session.writeToReceiver(protocol.SignalMessage{Type: protocol.MsgSessionReady}); err != nil {
		return fmt.Errorf("join_session: notify receiver: %w", err)
	}
	if err := session.writeToSender(protocol.SignalMessage{Type: protocol.MsgSessionReady}); err != nil {
		return fmt.Errorf("join_session: notify sender: %w", err)
	}
	return nil
}

// handlePondRegister makes conn the control connection for pondID. Last
// registration wins — see PondRegistry.Register for why that's safe.
func (s *Server) handlePondRegister(conn *websocket.Conn, pondID string) error {
	if pondID == "" {
		return fmt.Errorf("pond_register: missing code")
	}
	s.ponds.Register(pondID, conn)
	return s.ponds.WriteJSON(conn, protocol.SignalMessage{Type: protocol.MsgPondRegistered})
}

// handlePondInviteCreate allocates an invite nameplate for the pond
// for pondID, which must currently be online. This deliberately doesn't
// require conn to be pondID's own control connection — `pond invite` is a
// separate one-shot CLI command from `pond serve`, run as its own process.
// That's safe: the invite's 4 words are generated and stored by the real
// pond itself (in its own database, not here), so a nameplate requested by
// anyone other than the real pond's admin just won't match anything when a
// join is attempted — same denial-of-service-only risk already accepted for
// pond_register squatting, no actual join is possible without the words.
func (s *Server) handlePondInviteCreate(conn *websocket.Conn, pondID string) error {
	if pondID == "" {
		return fmt.Errorf("pond_invite_create: missing code")
	}
	if _, online := s.ponds.Lookup(pondID); !online {
		return fmt.Errorf("pond_offline")
	}
	nameplate := s.ponds.CreateInvite(pondID)
	return s.ponds.WriteJSON(conn, protocol.SignalMessage{
		Type: protocol.MsgPondInviteCreated,
		Code: nameplate,
	})
}

// handlePondConnect routes a member to a pond, reusing the regular 1:1
// session machinery: the member becomes the "sender" side of an ad-hoc
// session, and pond_incoming tells the pond's control connection to open a
// new connection and join_session with that same code — from there ICE,
// QUIC, and relay all work exactly as they do for a normal transfer.
func (s *Server) handlePondConnect(conn *websocket.Conn, code string) error {
	if code == "" {
		return fmt.Errorf("pond_connect: missing code")
	}

	kind := protocol.PondKindMember
	nameplate := ""
	pondConn, ok := s.ponds.Lookup(code)
	if !ok {
		// Not a live pond ID directly; try it as an invite nameplate.
		pondID, invOK := s.ponds.LookupInvite(code)
		if !invOK {
			return fmt.Errorf("pond_connect: invalid or expired code")
		}
		kind = protocol.PondKindInvite
		nameplate = code
		pondConn, ok = s.ponds.Lookup(pondID)
		if !ok {
			return fmt.Errorf("pond_offline")
		}
	}

	sessionCode, _ := s.store.CreateSender(conn)
	if err := conn.WriteJSON(protocol.SignalMessage{
		Type: protocol.MsgSessionCreated,
		Code: sessionCode,
	}); err != nil {
		return fmt.Errorf("pond_connect: notify member: %w", err)
	}
	if err := s.ponds.WriteJSON(pondConn, protocol.SignalMessage{
		Type:      protocol.MsgPondIncoming,
		Code:      sessionCode,
		Kind:      kind,
		Nameplate: nameplate,
	}); err != nil {
		return fmt.Errorf("pond_connect: notify pond: %w", err)
	}
	return nil
}

// handleRelay forwards a message to the other peer in the session, preserving the original message type.
func (s *Server) handleRelay(conn *websocket.Conn, msgType string, payload []byte) error {
	_, session, side, ok := s.store.Lookup(conn)
	if !ok {
		return fmt.Errorf("relay: connection not associated with any session")
	}
	msg := protocol.SignalMessage{Type: msgType, Payload: payload}
	switch side {
	case sideSender:
		if session.receiverConn == nil {
			return fmt.Errorf("relay: receiver not yet connected")
		}
		return session.writeToReceiver(msg)
	case sideReceiver:
		return session.writeToSender(msg)
	default:
		return fmt.Errorf("relay: unknown side")
	}
}

// cleanupConn handles a WebSocket disconnection based on which side left.
// If the receiver disconnects the session enters dormancy (receiver may rejoin).
// If the sender disconnects the entire session is deleted. A pond's control
// connection dropping just unregisters it — members then see pond_offline.
func (s *Server) cleanupConn(conn *websocket.Conn) {
	if _, ok := s.ponds.PondIDForConn(conn); ok {
		s.ponds.Unregister(conn)
		return
	}
	code, _, side, ok := s.store.Lookup(conn)
	if !ok {
		return
	}
	switch side {
	case sideReceiver:
		// Keep session alive so the receiver can rejoin with the same code.
		s.store.DisconnectReceiver(code)
	default:
		// Sender left (or unknown) — no point keeping the session.
		s.store.Delete(code)
	}
}

// writeErr sends an error message to a single connection (best-effort).
func writeErr(conn *websocket.Conn, msg string) {
	_ = conn.WriteJSON(protocol.SignalMessage{
		Type:    protocol.MsgError,
		Message: msg,
	})
}
