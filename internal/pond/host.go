package pond

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/Allergic2Bulletz/wani/internal/client"
	"github.com/Allergic2Bulletz/wani/internal/identity"
	"github.com/Allergic2Bulletz/wani/internal/protocol"
)

// waitForPeerClose gives the member a bounded chance to finish reading our
// response before we tear the connection down — closing immediately after
// writing can clip the response in flight (the same race fixed for regular
// transfers: closing a stream and then the whole connection right after
// risks losing data that hadn't fully reached the wire yet).
func waitForPeerClose(ctx context.Context, conn *quic.Conn) {
	select {
	case <-conn.Context().Done():
	case <-time.After(2 * time.Second):
	case <-ctx.Done():
	}
}

// HostEvents are optional callbacks for observing a running Host — this
// package has no terminal I/O, so cmd/ wires these to print.
type HostEvents struct {
	OnStatus func(msg string)
	OnError  func(err error)
}

func (ev HostEvents) status(s string) {
	if ev.OnStatus != nil {
		ev.OnStatus(s)
	}
}

func (ev HostEvents) reportError(err error) {
	if ev.OnError != nil && err != nil {
		ev.OnError(err)
	}
}

// Host runs a pond's long-lived control connection to the signaling server
// and handles incoming member connections.
type Host struct {
	Pond      *Pond
	ServerURL string
	Events    HostEvents
}

// NewHost creates a Host for an already-created or already-opened pond.
func NewHost(p *Pond, serverURL string, events HostEvents) *Host {
	return &Host{Pond: p, ServerURL: serverURL, Events: events}
}

// Run registers the pond and handles pond_incoming notifications until ctx
// is canceled, reconnecting with capped exponential backoff if the control
// connection drops.
func (h *Host) Run(ctx context.Context) error {
	backoff := time.Second
	const maxBackoff = 30 * time.Second
	for {
		if err := h.runOnce(ctx); err != nil && ctx.Err() == nil {
			h.Events.reportError(fmt.Errorf("pond.Host: %w", err))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (h *Host) runOnce(ctx context.Context) error {
	sc, err := client.Connect(ctx, h.ServerURL)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer sc.Close()

	if err := sc.PondRegister(h.Pond.ID()); err != nil {
		return fmt.Errorf("register: %w", err)
	}
	h.Events.status(fmt.Sprintf("Registered pond %s — online", h.Pond.ID()))

	for {
		sessionCode, kind, nameplate, err := sc.ReadPondIncoming()
		if err != nil {
			return fmt.Errorf("control connection: %w", err)
		}
		go h.handleIncoming(ctx, sessionCode, kind, nameplate)
	}
}

// handleIncoming opens a new connection for one member and sees it through
// to a single pond-protocol request (join or hello) — the full set of ops a
// connection can make and whether it stays open for more come in M3/M4.
func (h *Host) handleIncoming(ctx context.Context, sessionCode, kind, nameplate string) {
	if err := h.handleIncomingErr(ctx, sessionCode, kind, nameplate); err != nil {
		h.Events.reportError(fmt.Errorf("pond.Host: member connection: %w", err))
	}
}

func (h *Host) handleIncomingErr(ctx context.Context, sessionCode, kind, nameplate string) error {
	sc, err := client.Connect(ctx, h.ServerURL)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer sc.Close()

	if err := sc.JoinSession(sessionCode); err != nil {
		return fmt.Errorf("join session: %w", err)
	}

	switch kind {
	case protocol.PondKindInvite:
		return h.handleInviteJoin(ctx, sc, nameplate)
	case protocol.PondKindMember:
		return h.handleMemberReconnect(ctx, sc)
	default:
		return fmt.Errorf("unknown kind %q", kind)
	}
}

// handleInviteJoin runs the SPAKE2 handshake (password = the invite's full
// code, which only this pond and the inviting admin ever knew), then ICE —
// in that order, matching the member's own order (SPAKE2 then ICE, same as
// a regular transfer): both sides relay SPAKE2 and ICE messages over the
// same connection, each reading by message type, so if one side moved on to
// ICE before the other finished SPAKE2, its SPAKE2 messages would just sit
// unread while it waits for ICE candidates that won't arrive yet — a
// deadlock. Then handles the member's "join" request.
func (h *Host) handleInviteJoin(ctx context.Context, sc *client.SignalingClient, nameplate string) error {
	inv, err := h.Pond.Store.PeekInvite(nameplate)
	if err != nil {
		return fmt.Errorf("invite: %w", err)
	}

	id, err := identity.NewEphemeralIdentity(identity.RoleReceiver, []byte(inv.Code))
	if err != nil {
		return fmt.Errorf("identity: %w", err)
	}
	if err := sc.ExchangeSPAKE2(ctx, id); err != nil {
		return fmt.Errorf("SPAKE2: %w", err)
	}
	if err := sc.WaitAndPong(ctx, id); err != nil {
		return fmt.Errorf("ping-pong: %w", err)
	}

	agent, err := client.NewICEAgent(nil)
	if err != nil {
		return fmt.Errorf("ice agent: %w", err)
	}
	// Pond = ICE controlled + QUIC listener; the member is controlling/dialer.
	iceConn, err := client.GatherAndConnect(ctx, agent, sc, false, nil)
	if err != nil {
		return fmt.Errorf("ice connect: %w", err)
	}

	quicConn, err := client.ListenQUIC(ctx, iceConn, id.SharedSecret())
	if err != nil {
		return fmt.Errorf("quic listen: %w", err)
	}
	defer quicConn.CloseWithError(0, "done")

	stream, err := quicConn.AcceptStream(ctx)
	if err != nil {
		return fmt.Errorf("accept stream: %w", err)
	}
	defer stream.Close()

	var req protocol.PondRequest
	if err := json.NewDecoder(stream).Decode(&req); err != nil {
		return fmt.Errorf("decode request: %w", err)
	}
	if req.Op != protocol.PondOpJoin {
		enc := json.NewEncoder(stream)
		_ = enc.Encode(protocol.PondJoinResponse{OK: false, Error: "expected join op"})
		return fmt.Errorf("unexpected op %q for invite mode", req.Op)
	}

	resp := h.handleJoin(nameplate, req)
	if err := json.NewEncoder(stream).Encode(resp); err != nil {
		return fmt.Errorf("encode response: %w", err)
	}
	waitForPeerClose(ctx, quicConn)
	return nil
}

// handleJoin validates the join request, consumes the invite (single-use),
// and records the new member.
func (h *Host) handleJoin(nameplate string, req protocol.PondRequest) protocol.PondJoinResponse {
	if len(req.PubKey) != ed25519.PublicKeySize {
		return protocol.PondJoinResponse{OK: false, Error: "invalid public key"}
	}
	if req.DisplayName == "" {
		return protocol.PondJoinResponse{OK: false, Error: "display name required"}
	}
	taken, err := h.Pond.Store.DisplayNameTaken(req.DisplayName)
	if err != nil {
		return protocol.PondJoinResponse{OK: false, Error: "internal error"}
	}
	if taken {
		return protocol.PondJoinResponse{OK: false, Error: "display name already in use"}
	}

	memberID := identity.FingerprintFromPublicKey(ed25519.PublicKey(req.PubKey))

	// Consume the invite only once we're about to actually add the member —
	// a failure after this point still leaves the invite burned, which is
	// the simplest safe behavior (matches "reusing an invite fails").
	if err := h.Pond.Store.MarkInviteUsed(nameplate, memberID); err != nil {
		return protocol.PondJoinResponse{OK: false, Error: "invite already used"}
	}

	now := time.Now()
	if err := h.Pond.Store.AddMember(Member{
		MemberID:      memberID,
		PubKey:        req.PubKey,
		DisplayName:   req.DisplayName,
		IsAdmin:       false,
		AcceptsDirect: true,
		JoinedAt:      now,
		LastSeen:      now,
	}); err != nil {
		return protocol.PondJoinResponse{OK: false, Error: "internal error"}
	}

	return protocol.PondJoinResponse{
		OK:         true,
		MemberID:   memberID,
		PondID:     h.Pond.ID(),
		PondName:   h.Pond.Name,
		PondPubKey: h.Pond.Key.Public,
		Settings:   h.Pond.Settings,
	}
}

// handleMemberReconnect authenticates a returning member via mutual TLS
// (pinned to its known public key — no SPAKE2 needed after the first join)
// and handles its "hello" request.
func (h *Host) handleMemberReconnect(ctx context.Context, sc *client.SignalingClient) error {
	agent, err := client.NewICEAgent(nil)
	if err != nil {
		return fmt.Errorf("ice agent: %w", err)
	}
	// Pond = ICE controlled + QUIC listener; the member is controlling/dialer.
	iceConn, err := client.GatherAndConnect(ctx, agent, sc, false, nil)
	if err != nil {
		return fmt.Errorf("ice connect: %w", err)
	}

	cert, err := h.Pond.Key.TLSCertificate()
	if err != nil {
		return fmt.Errorf("tls cert: %w", err)
	}
	quicConn, err := client.ListenQUICMutualTLS(ctx, iceConn, cert, func(fp string) bool {
		m, err := h.Pond.Store.GetMember(fp)
		return err == nil && m != nil
	})
	if err != nil {
		return fmt.Errorf("quic listen: %w", err)
	}
	defer quicConn.CloseWithError(0, "done")

	memberID, err := client.PeerFingerprint(quicConn)
	if err != nil {
		return fmt.Errorf("peer fingerprint: %w", err)
	}

	stream, err := quicConn.AcceptStream(ctx)
	if err != nil {
		return fmt.Errorf("accept stream: %w", err)
	}
	defer stream.Close()

	var req protocol.PondRequest
	if err := json.NewDecoder(stream).Decode(&req); err != nil {
		return fmt.Errorf("decode request: %w", err)
	}
	if req.Op != protocol.PondOpHello {
		enc := json.NewEncoder(stream)
		_ = enc.Encode(protocol.PondHelloResponse{OK: false, Error: "expected hello op"})
		return fmt.Errorf("unexpected op %q for member mode", req.Op)
	}

	resp := h.handleHello(memberID)
	if err := json.NewEncoder(stream).Encode(resp); err != nil {
		return fmt.Errorf("encode response: %w", err)
	}
	waitForPeerClose(ctx, quicConn)
	return nil
}

func (h *Host) handleHello(memberID string) protocol.PondHelloResponse {
	m, err := h.Pond.Store.GetMember(memberID)
	if err != nil || m == nil {
		return protocol.PondHelloResponse{OK: false, Error: "unknown member"}
	}
	return protocol.PondHelloResponse{
		OK:          true,
		MemberID:    m.MemberID,
		DisplayName: m.DisplayName,
		IsAdmin:     m.IsAdmin,
		Settings:    h.Pond.Settings,
		InboxCount:  0, // mail room isn't implemented until M4
	}
}
