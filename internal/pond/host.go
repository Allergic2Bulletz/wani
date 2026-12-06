package pond

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

	// ReadPondIncoming blocks on a plain network read with no awareness of
	// ctx — cancelling ctx alone wouldn't unblock it. Watch for cancellation
	// ourselves and force the connection closed, which does unblock it.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			sc.Close()
		case <-done:
		}
	}()

	for {
		sessionCode, kind, nameplate, err := sc.ReadPondIncoming()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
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

	switch req.Op {
	case protocol.PondOpHello:
		if err := json.NewEncoder(stream).Encode(h.handleHello(memberID)); err != nil {
			return fmt.Errorf("encode response: %w", err)
		}
	case protocol.PondOpFilesList:
		if err := json.NewEncoder(stream).Encode(h.handleFilesList(memberID, req)); err != nil {
			return fmt.Errorf("encode response: %w", err)
		}
	case protocol.PondOpUpload:
		if err := h.handleUpload(stream, memberID, req); err != nil {
			return fmt.Errorf("upload: %w", err)
		}
	case protocol.PondOpDownload:
		if err := h.handleDownload(stream, memberID, req); err != nil {
			return fmt.Errorf("download: %w", err)
		}
	case protocol.PondOpDelete:
		if err := json.NewEncoder(stream).Encode(h.handleDelete(memberID, req)); err != nil {
			return fmt.Errorf("encode response: %w", err)
		}
	default:
		return fmt.Errorf("unknown op %q for member mode", req.Op)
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

func (h *Host) handleFilesList(memberID string, req protocol.PondRequest) protocol.PondFilesListResponse {
	member, err := h.Pond.Store.GetMember(memberID)
	if err != nil || member == nil {
		return protocol.PondFilesListResponse{OK: false, Error: "unknown member"}
	}
	space := req.Space
	if space == "" {
		space = SpaceShared
	}
	if !canRead(h.Pond.Settings, space, *member) {
		return protocol.PondFilesListResponse{OK: false, Error: "not permitted"}
	}

	files, err := h.Pond.Store.ListFiles(space)
	if err != nil {
		return protocol.PondFilesListResponse{OK: false, Error: "internal error"}
	}
	infos := make([]protocol.PondFileInfo, 0, len(files))
	for _, f := range files {
		uploaderName := f.UploaderID
		if uploader, err := h.Pond.Store.GetMember(f.UploaderID); err == nil && uploader != nil {
			uploaderName = uploader.DisplayName
		}
		infos = append(infos, protocol.PondFileInfo{
			ID:           f.FileID,
			Name:         f.Name,
			Size:         f.Size,
			UploaderName: uploaderName,
			CreatedAt:    f.CreatedAt.Unix(),
		})
	}
	return protocol.PondFilesListResponse{OK: true, Files: infos}
}

// handleUpload checks permissions and the storage cap, acks before any
// bytes move (per the MVP plan: exceeding the cap must be rejected before
// data moves), then receives and verifies the blob.
func (h *Host) handleUpload(stream *quic.Stream, memberID string, req protocol.PondRequest) error {
	ack := func(ok bool, errMsg string) error {
		return json.NewEncoder(stream).Encode(protocol.PondUploadAck{OK: ok, Error: errMsg})
	}

	member, err := h.Pond.Store.GetMember(memberID)
	if err != nil || member == nil {
		return ack(false, "unknown member")
	}
	if !canWrite(h.Pond.Settings, SpaceShared, *member) {
		return ack(false, "shared folder is disabled")
	}
	name, err := sanitizeFileName(req.Name)
	if err != nil {
		return ack(false, "invalid file name")
	}
	if req.Size < 0 {
		return ack(false, "invalid size")
	}
	used, err := h.Pond.Store.TotalStorageUsed()
	if err != nil {
		return ack(false, "internal error")
	}
	if used+req.Size > h.Pond.Settings.StorageCapBytes {
		return ack(false, "storage cap exceeded")
	}

	if err := ack(true, ""); err != nil {
		return fmt.Errorf("send ack: %w", err)
	}

	fileID, err := newFileID()
	if err != nil {
		return fmt.Errorf("file id: %w", err)
	}
	if err := receiveBlob(h.Pond.BlobsDir(), fileID, req.Size, req.XXHash, stream); err != nil {
		_ = json.NewEncoder(stream).Encode(protocol.PondUploadResult{OK: false, Error: "upload failed: " + err.Error()})
		return fmt.Errorf("receive blob: %w", err)
	}

	now := time.Now()
	if err := h.Pond.Store.AddFile(File{
		FileID:     fileID,
		Space:      SpaceShared,
		Name:       name,
		Size:       req.Size,
		XXHash:     req.XXHash,
		UploaderID: memberID,
		CreatedAt:  now,
		ExpiresAt:  now,
		State:      "stored",
	}); err != nil {
		return fmt.Errorf("record file: %w", err)
	}

	return json.NewEncoder(stream).Encode(protocol.PondUploadResult{OK: true, FileID: fileID})
}

func (h *Host) handleDownload(stream *quic.Stream, memberID string, req protocol.PondRequest) error {
	ack := func(resp protocol.PondDownloadAck) error {
		return json.NewEncoder(stream).Encode(resp)
	}

	member, err := h.Pond.Store.GetMember(memberID)
	if err != nil || member == nil {
		return ack(protocol.PondDownloadAck{OK: false, Error: "unknown member"})
	}
	f, err := h.Pond.Store.GetFile(req.FileID)
	if err != nil {
		return ack(protocol.PondDownloadAck{OK: false, Error: "internal error"})
	}
	if f == nil {
		return ack(protocol.PondDownloadAck{OK: false, Error: "file not found"})
	}
	if !canRead(h.Pond.Settings, f.Space, *member) {
		return ack(protocol.PondDownloadAck{OK: false, Error: "not permitted"})
	}

	if err := ack(protocol.PondDownloadAck{OK: true, Name: f.Name, Size: f.Size, XXHash: f.XXHash}); err != nil {
		return fmt.Errorf("send ack: %w", err)
	}

	src, err := os.Open(filepath.Join(h.Pond.BlobsDir(), f.FileID))
	if err != nil {
		return fmt.Errorf("open blob: %w", err)
	}
	defer src.Close()

	if _, err := io.Copy(stream, src); err != nil {
		return fmt.Errorf("send blob: %w", err)
	}
	return nil
}

func (h *Host) handleDelete(memberID string, req protocol.PondRequest) protocol.PondDeleteResponse {
	member, err := h.Pond.Store.GetMember(memberID)
	if err != nil || member == nil {
		return protocol.PondDeleteResponse{OK: false, Error: "unknown member"}
	}
	f, err := h.Pond.Store.GetFile(req.FileID)
	if err != nil {
		return protocol.PondDeleteResponse{OK: false, Error: "internal error"}
	}
	if f == nil {
		return protocol.PondDeleteResponse{OK: false, Error: "file not found"}
	}
	if !canDelete(h.Pond.Settings, *member, *f) {
		return protocol.PondDeleteResponse{OK: false, Error: "not permitted"}
	}

	if err := os.Remove(filepath.Join(h.Pond.BlobsDir(), f.FileID)); err != nil && !os.IsNotExist(err) {
		return protocol.PondDeleteResponse{OK: false, Error: "internal error"}
	}
	if err := h.Pond.Store.DeleteFile(f.FileID); err != nil {
		return protocol.PondDeleteResponse{OK: false, Error: "internal error"}
	}
	return protocol.PondDeleteResponse{OK: true}
}
