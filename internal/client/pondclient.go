package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/cespare/xxhash/v2"
	"github.com/quic-go/quic-go"

	"github.com/Allergic2Bulletz/wani/internal/appdata"
	"github.com/Allergic2Bulletz/wani/internal/identity"
	"github.com/Allergic2Bulletz/wani/internal/protocol"
)

// sanitizeFileName returns just the base name of name, rejecting anything
// that isn't a plain file name. Mirrors internal/pond's own check — kept as
// a separate tiny copy here rather than shared, since internal/pond already
// imports internal/client (for the QUIC/ICE helpers) and importing back
// would create a cycle.
func sanitizeFileName(name string) (string, error) {
	base := filepath.Base(filepath.FromSlash(name))
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return "", fmt.Errorf("invalid file name")
	}
	return base, nil
}

// PondInfo is what a member records locally about a pond it has joined —
// saved to ponds.json. PondPubKey is pinned at join time and checked on
// every reconnect, the same trust-on-first-use model as an SSH known_hosts
// entry.
type PondInfo struct {
	PondID      string    `json:"pond_id"`
	PondName    string    `json:"pond_name"`
	PondPubKey  []byte    `json:"pond_pubkey"`
	MyMemberID  string    `json:"my_member_id"`
	DisplayName string    `json:"display_name"`
	JoinedAt    time.Time `json:"joined_at"`
}

// loadPonds reads ponds.json, returning an empty slice if it doesn't exist yet.
func loadPonds(dataDir string) ([]PondInfo, error) {
	data, err := os.ReadFile(appdata.PondsJSONPath(dataDir))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("client.loadPonds: %w", err)
	}
	var ponds []PondInfo
	if err := json.Unmarshal(data, &ponds); err != nil {
		return nil, fmt.Errorf("client.loadPonds: %w", err)
	}
	return ponds, nil
}

func savePonds(dataDir string, ponds []PondInfo) error {
	data, err := json.MarshalIndent(ponds, "", "  ")
	if err != nil {
		return fmt.Errorf("client.savePonds: %w", err)
	}
	if err := os.WriteFile(appdata.PondsJSONPath(dataDir), data, 0o600); err != nil {
		return fmt.Errorf("client.savePonds: %w", err)
	}
	return nil
}

// upsertPond adds info to ponds.json, replacing any existing entry for the same pond.
func upsertPond(dataDir string, info PondInfo) error {
	ponds, err := loadPonds(dataDir)
	if err != nil {
		return err
	}
	replaced := false
	for i, p := range ponds {
		if p.PondID == info.PondID {
			ponds[i] = info
			replaced = true
			break
		}
	}
	if !replaced {
		ponds = append(ponds, info)
	}
	return savePonds(dataDir, ponds)
}

// ListJoinedPonds returns every pond this device has joined, as recorded in
// ponds.json.
func ListJoinedPonds(dataDir string) ([]PondInfo, error) {
	return loadPonds(dataDir)
}

// LoadPondInfo returns the saved info for pondID, or nil if this device
// hasn't joined it.
func LoadPondInfo(dataDir, pondID string) (*PondInfo, error) {
	ponds, err := loadPonds(dataDir)
	if err != nil {
		return nil, err
	}
	for _, p := range ponds {
		if p.PondID == pondID {
			return &p, nil
		}
	}
	return nil, nil
}

// JoinPond joins a pond via a one-time invite code: SPAKE2 over the full
// code via the signaling relay (the server only ever sees the nameplate
// portion), then the now-TLS-exporter-bound HMAC QUIC handshake, then a
// "join" pond-protocol request. Saves the result to ponds.json.
func JoinPond(ctx context.Context, serverURL, inviteCode, displayName, dataDir string) (*PondInfo, error) {
	deviceKey, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(dataDir))
	if err != nil {
		return nil, fmt.Errorf("client.JoinPond: device key: %w", err)
	}

	setupCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	sc, err := Connect(setupCtx, serverURL)
	if err != nil {
		return nil, fmt.Errorf("client.JoinPond: connect: %w", err)
	}
	defer sc.Close()

	// pond_connect makes this connection the ad-hoc session's "creator" side
	// (same as a regular sender after CreateSession) — the pond is the one
	// that calls JoinSession, on its own new connection. We just wait for
	// session_ready, like a sender's WaitForPeer.
	nameplate, _ := protocol.SplitCode(inviteCode)
	if _, err := sc.PondConnect(nameplate); err != nil {
		return nil, fmt.Errorf("client.JoinPond: pond_connect: %w", err)
	}
	if err := sc.WaitForPeer(setupCtx); err != nil {
		return nil, fmt.Errorf("client.JoinPond: waiting for pond: %w", err)
	}

	id, err := identity.NewEphemeralIdentity(identity.RoleSender, []byte(inviteCode))
	if err != nil {
		return nil, fmt.Errorf("client.JoinPond: identity: %w", err)
	}
	if err := sc.ExchangeSPAKE2(setupCtx, id); err != nil {
		return nil, fmt.Errorf("client.JoinPond: pairing failed (wrong invite code?): %w", err)
	}
	if err := sc.PingPong(setupCtx, id); err != nil {
		return nil, fmt.Errorf("client.JoinPond: pairing failed (wrong invite code?): %w", err)
	}

	agent, err := NewICEAgent(nil)
	if err != nil {
		return nil, fmt.Errorf("client.JoinPond: ice agent: %w", err)
	}
	// Member = ICE controlling + QUIC dialer.
	iceConn, err := GatherAndConnect(setupCtx, agent, sc, true, nil)
	if err != nil {
		return nil, fmt.Errorf("client.JoinPond: ice connect: %w", err)
	}

	quicConn, err := DialQUIC(setupCtx, iceConn, id.SharedSecret())
	if err != nil {
		return nil, fmt.Errorf("client.JoinPond: quic dial: %w", err)
	}
	defer quicConn.CloseWithError(0, "done")

	stream, err := quicConn.OpenStreamSync(setupCtx)
	if err != nil {
		return nil, fmt.Errorf("client.JoinPond: open stream: %w", err)
	}
	defer stream.Close()

	req := protocol.PondRequest{Op: protocol.PondOpJoin, PubKey: deviceKey.Public, DisplayName: displayName}
	if err := json.NewEncoder(stream).Encode(req); err != nil {
		return nil, fmt.Errorf("client.JoinPond: send join: %w", err)
	}
	var resp protocol.PondJoinResponse
	if err := json.NewDecoder(stream).Decode(&resp); err != nil {
		return nil, fmt.Errorf("client.JoinPond: read response: %w", err)
	}
	if !resp.OK {
		return nil, fmt.Errorf("client.JoinPond: pond rejected join: %s", resp.Error)
	}

	info := PondInfo{
		PondID:      resp.PondID,
		PondName:    resp.PondName,
		PondPubKey:  resp.PondPubKey,
		MyMemberID:  resp.MemberID,
		DisplayName: displayName,
		JoinedAt:    time.Now(),
	}
	if err := upsertPond(dataDir, info); err != nil {
		return nil, fmt.Errorf("client.JoinPond: save ponds.json: %w", err)
	}
	return &info, nil
}

// ConnectPond reconnects to a previously-joined pond using mutual TLS (no
// SPAKE2 needed — identity comes from each side's persistent key), and
// sends a "hello" request.
func ConnectPond(ctx context.Context, serverURL, pondID, dataDir string) (*protocol.PondHelloResponse, error) {
	deviceKey, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(dataDir))
	if err != nil {
		return nil, fmt.Errorf("client.ConnectPond: device key: %w", err)
	}

	quicConn, cancel, err := dialPondMutualTLS(ctx, serverURL, pondID, dataDir, deviceKey)
	if err != nil {
		return nil, fmt.Errorf("client.ConnectPond: %w", err)
	}
	defer cancel()
	defer quicConn.CloseWithError(0, "done")

	stream, err := quicConn.OpenStreamSync(ctx)
	if err != nil {
		return nil, fmt.Errorf("client.ConnectPond: open stream: %w", err)
	}
	defer stream.Close()

	if err := json.NewEncoder(stream).Encode(protocol.PondRequest{Op: protocol.PondOpHello}); err != nil {
		return nil, fmt.Errorf("client.ConnectPond: send hello: %w", err)
	}
	var resp protocol.PondHelloResponse
	if err := json.NewDecoder(stream).Decode(&resp); err != nil {
		return nil, fmt.Errorf("client.ConnectPond: read response: %w", err)
	}
	if !resp.OK {
		return nil, fmt.Errorf("client.ConnectPond: pond rejected hello: %s", resp.Error)
	}
	return &resp, nil
}

// dialPondMutualTLS does the setup shared by every member request against an
// already-joined pond: load the device key, look up the pond's pinned
// public key, connect to the signaling server, ICE, and dial QUIC with
// mutual TLS. The returned cancel must be deferred by the caller (it covers
// the whole setup phase's timeout, same pattern as Send/Receive).
func dialPondMutualTLS(ctx context.Context, serverURL, pondID, dataDir string, deviceKey *identity.DeviceKey) (*quic.Conn, context.CancelFunc, error) {
	info, err := LoadPondInfo(dataDir, pondID)
	if err != nil {
		return nil, nil, err
	}
	if info == nil {
		return nil, nil, fmt.Errorf("this device hasn't joined pond %s — use 'pond join' first", pondID)
	}
	expectedPondFingerprint := identity.FingerprintFromPublicKey(info.PondPubKey)

	setupCtx, cancel := context.WithTimeout(ctx, 60*time.Second)

	sc, err := Connect(setupCtx, serverURL)
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("connect: %w", err)
	}
	defer sc.Close()

	if _, err := sc.PondConnect(pondID); err != nil {
		cancel()
		return nil, nil, fmt.Errorf("pond_connect: %w", err)
	}
	if err := sc.WaitForPeer(setupCtx); err != nil {
		cancel()
		return nil, nil, fmt.Errorf("waiting for pond: %w", err)
	}

	agent, err := NewICEAgent(nil)
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("ice agent: %w", err)
	}
	// Member = ICE controlling + QUIC dialer.
	iceConn, err := GatherAndConnect(setupCtx, agent, sc, true, nil)
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("ice connect: %w", err)
	}

	cert, err := deviceKey.TLSCertificate()
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("tls cert: %w", err)
	}
	quicConn, err := DialQUICMutualTLS(setupCtx, iceConn, cert, expectedPondFingerprint)
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("quic dial: %w", err)
	}
	return quicConn, cancel, nil
}

// PondFilesList lists the files in a pond space (just "shared" for M3).
func PondFilesList(ctx context.Context, serverURL, pondID, dataDir, space string) ([]protocol.PondFileInfo, error) {
	deviceKey, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(dataDir))
	if err != nil {
		return nil, fmt.Errorf("client.PondFilesList: device key: %w", err)
	}
	quicConn, cancel, err := dialPondMutualTLS(ctx, serverURL, pondID, dataDir, deviceKey)
	if err != nil {
		return nil, fmt.Errorf("client.PondFilesList: %w", err)
	}
	defer cancel()
	defer quicConn.CloseWithError(0, "done")

	stream, err := quicConn.OpenStreamSync(ctx)
	if err != nil {
		return nil, fmt.Errorf("client.PondFilesList: open stream: %w", err)
	}
	defer stream.Close()

	if err := json.NewEncoder(stream).Encode(protocol.PondRequest{Op: protocol.PondOpFilesList, Space: space}); err != nil {
		return nil, fmt.Errorf("client.PondFilesList: send request: %w", err)
	}
	var resp protocol.PondFilesListResponse
	if err := json.NewDecoder(stream).Decode(&resp); err != nil {
		return nil, fmt.Errorf("client.PondFilesList: read response: %w", err)
	}
	if !resp.OK {
		return nil, fmt.Errorf("client.PondFilesList: %s", resp.Error)
	}
	return resp.Files, nil
}

// PondUpload uploads filePath to the pond's shared folder. progress may be
// nil.
func PondUpload(ctx context.Context, serverURL, pondID, dataDir, filePath string, progress ProgressFunc) (fileID string, err error) {
	return pondUpload(ctx, serverURL, pondID, dataDir, filePath, protocol.UploadTargetShared, "", progress)
}

// PondSendToMember uploads filePath to toMemberID's inbox in the mail room.
// progress may be nil.
func PondSendToMember(ctx context.Context, serverURL, pondID, dataDir, toMemberID, filePath string, progress ProgressFunc) (fileID string, err error) {
	return pondUpload(ctx, serverURL, pondID, dataDir, filePath, protocol.UploadTargetMember, toMemberID, progress)
}

func pondUpload(ctx context.Context, serverURL, pondID, dataDir, filePath, target, toMemberID string, progress ProgressFunc) (fileID string, err error) {
	deviceKey, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(dataDir))
	if err != nil {
		return "", fmt.Errorf("client.PondUpload: device key: %w", err)
	}

	f, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("client.PondUpload: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("client.PondUpload: %w", err)
	}

	quicConn, cancel, err := dialPondMutualTLS(ctx, serverURL, pondID, dataDir, deviceKey)
	if err != nil {
		return "", fmt.Errorf("client.PondUpload: %w", err)
	}
	defer cancel()
	defer quicConn.CloseWithError(0, "done")

	stream, err := quicConn.OpenStreamSync(ctx)
	if err != nil {
		return "", fmt.Errorf("client.PondUpload: open stream: %w", err)
	}
	defer stream.Close()

	// Hash the whole file up front — the pond needs the size and hash
	// declared before it will accept any bytes (storage cap check).
	h := xxhash.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("client.PondUpload: hash: %w", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("client.PondUpload: %w", err)
	}

	req := protocol.PondRequest{
		Op:         protocol.PondOpUpload,
		Name:       filepath.Base(filePath),
		Size:       info.Size(),
		XXHash:     h.Sum64(),
		Target:     target,
		ToMemberID: toMemberID,
	}
	if err := json.NewEncoder(stream).Encode(req); err != nil {
		return "", fmt.Errorf("client.PondUpload: send request: %w", err)
	}
	var ack protocol.PondUploadAck
	if err := json.NewDecoder(stream).Decode(&ack); err != nil {
		return "", fmt.Errorf("client.PondUpload: read ack: %w", err)
	}
	if !ack.OK {
		return "", fmt.Errorf("client.PondUpload: %s", ack.Error)
	}

	var src io.Reader = f
	if progress != nil {
		src = &progressReader{r: f, path: filepath.Base(filePath), total: info.Size(), progress: progress}
	}
	if _, err := io.Copy(stream, src); err != nil {
		return "", fmt.Errorf("client.PondUpload: send data: %w", err)
	}

	var result protocol.PondUploadResult
	if err := json.NewDecoder(stream).Decode(&result); err != nil {
		return "", fmt.Errorf("client.PondUpload: read result: %w", err)
	}
	if !result.OK {
		return "", fmt.Errorf("client.PondUpload: %s", result.Error)
	}
	return result.FileID, nil
}

// PondDownload downloads fileID into outDir, verifying the xxHash.
// progress may be nil.
func PondDownload(ctx context.Context, serverURL, pondID, dataDir, fileID, outDir string, progress ProgressFunc) error {
	deviceKey, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(dataDir))
	if err != nil {
		return fmt.Errorf("client.PondDownload: device key: %w", err)
	}

	quicConn, cancel, err := dialPondMutualTLS(ctx, serverURL, pondID, dataDir, deviceKey)
	if err != nil {
		return fmt.Errorf("client.PondDownload: %w", err)
	}
	defer cancel()
	defer quicConn.CloseWithError(0, "done")

	stream, err := quicConn.OpenStreamSync(ctx)
	if err != nil {
		return fmt.Errorf("client.PondDownload: open stream: %w", err)
	}
	defer stream.Close()

	if err := json.NewEncoder(stream).Encode(protocol.PondRequest{Op: protocol.PondOpDownload, FileID: fileID}); err != nil {
		return fmt.Errorf("client.PondDownload: send request: %w", err)
	}
	dec := json.NewDecoder(stream)
	var ack protocol.PondDownloadAck
	if err := dec.Decode(&ack); err != nil {
		return fmt.Errorf("client.PondDownload: read ack: %w", err)
	}
	if !ack.OK {
		return fmt.Errorf("client.PondDownload: %s", ack.Error)
	}

	name, err := sanitizeFileName(ack.Name)
	if err != nil {
		return fmt.Errorf("client.PondDownload: pond sent an invalid file name")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("client.PondDownload: %w", err)
	}
	destPath := filepath.Join(outDir, name)
	out, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("client.PondDownload: %w", err)
	}
	defer out.Close()

	h := xxhash.New()
	dst := io.MultiWriter(out, h)
	// dec may have buffered some of the file's bytes while decoding the ack
	// (it reads ahead in chunks) — recover them before reading the rest raw,
	// or the start of the file would be silently dropped. json.Encoder.Encode
	// always writes exactly one trailing newline after the value, which ends
	// up as the first buffered byte here; discard it before the real data.
	rawReader := io.MultiReader(dec.Buffered(), stream)
	if _, err := io.ReadFull(rawReader, make([]byte, 1)); err != nil {
		return fmt.Errorf("client.PondDownload: read framing byte: %w", err)
	}
	var src io.Reader = io.LimitReader(rawReader, ack.Size)
	if progress != nil {
		src = &progressReader{r: src, path: name, total: ack.Size, progress: progress}
	}
	if _, err := io.Copy(dst, src); err != nil {
		return fmt.Errorf("client.PondDownload: %w", err)
	}
	if h.Sum64() != ack.XXHash {
		return fmt.Errorf("client.PondDownload: xxHash mismatch — downloaded file may be corrupt")
	}
	return nil
}

// PondMembersList lists every member of the pond.
func PondMembersList(ctx context.Context, serverURL, pondID, dataDir string) ([]protocol.PondMemberInfo, error) {
	deviceKey, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(dataDir))
	if err != nil {
		return nil, fmt.Errorf("client.PondMembersList: device key: %w", err)
	}
	quicConn, cancel, err := dialPondMutualTLS(ctx, serverURL, pondID, dataDir, deviceKey)
	if err != nil {
		return nil, fmt.Errorf("client.PondMembersList: %w", err)
	}
	defer cancel()
	defer quicConn.CloseWithError(0, "done")

	stream, err := quicConn.OpenStreamSync(ctx)
	if err != nil {
		return nil, fmt.Errorf("client.PondMembersList: open stream: %w", err)
	}
	defer stream.Close()

	if err := json.NewEncoder(stream).Encode(protocol.PondRequest{Op: protocol.PondOpMembersList}); err != nil {
		return nil, fmt.Errorf("client.PondMembersList: send request: %w", err)
	}
	var resp protocol.PondMembersListResponse
	if err := json.NewDecoder(stream).Decode(&resp); err != nil {
		return nil, fmt.Errorf("client.PondMembersList: read response: %w", err)
	}
	if !resp.OK {
		return nil, fmt.Errorf("client.PondMembersList: %s", resp.Error)
	}
	return resp.Members, nil
}

// PondInboxList lists the files waiting in the calling device's own inbox.
func PondInboxList(ctx context.Context, serverURL, pondID, dataDir string) ([]protocol.PondFileInfo, error) {
	info, err := LoadPondInfo(dataDir, pondID)
	if err != nil {
		return nil, fmt.Errorf("client.PondInboxList: %w", err)
	}
	if info == nil {
		return nil, fmt.Errorf("client.PondInboxList: this device hasn't joined pond %s — use 'pond join' first", pondID)
	}
	return PondFilesList(ctx, serverURL, pondID, dataDir, "inbox:"+info.MyMemberID)
}

// PondInboxAck marks fileID delivered after a successful download, and
// deletes it from the pond. Call this after PondDownload succeeds.
func PondInboxAck(ctx context.Context, serverURL, pondID, dataDir, fileID string) error {
	return pondInboxFinish(ctx, serverURL, pondID, dataDir, protocol.PondOpInboxAck, fileID)
}

// PondInboxDecline deletes fileID from the pond without downloading it.
func PondInboxDecline(ctx context.Context, serverURL, pondID, dataDir, fileID string) error {
	return pondInboxFinish(ctx, serverURL, pondID, dataDir, protocol.PondOpInboxDecline, fileID)
}

func pondInboxFinish(ctx context.Context, serverURL, pondID, dataDir, op, fileID string) error {
	deviceKey, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(dataDir))
	if err != nil {
		return fmt.Errorf("client.pondInboxFinish: device key: %w", err)
	}
	quicConn, cancel, err := dialPondMutualTLS(ctx, serverURL, pondID, dataDir, deviceKey)
	if err != nil {
		return fmt.Errorf("client.pondInboxFinish: %w", err)
	}
	defer cancel()
	defer quicConn.CloseWithError(0, "done")

	stream, err := quicConn.OpenStreamSync(ctx)
	if err != nil {
		return fmt.Errorf("client.pondInboxFinish: open stream: %w", err)
	}
	defer stream.Close()

	if err := json.NewEncoder(stream).Encode(protocol.PondRequest{Op: op, FileID: fileID}); err != nil {
		return fmt.Errorf("client.pondInboxFinish: send request: %w", err)
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
	}
	if err := json.NewDecoder(stream).Decode(&resp); err != nil {
		return fmt.Errorf("client.pondInboxFinish: read response: %w", err)
	}
	if !resp.OK {
		return fmt.Errorf("client.pondInboxFinish: %s", resp.Error)
	}
	return nil
}

// PondWatchEvents opens a dedicated connection to the pond and calls onEvent
// for every event pushed while it stays open — e.g. new mail arriving.
// It blocks until ctx is canceled or the connection drops (returning the
// error that caused it); the caller is responsible for reconnecting with
// backoff if it wants to keep watching, the same pattern pond.Host.Run uses
// on the hosting side.
func PondWatchEvents(ctx context.Context, serverURL, pondID, dataDir string, onEvent func(protocol.PondEvent)) error {
	deviceKey, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(dataDir))
	if err != nil {
		return fmt.Errorf("client.PondWatchEvents: device key: %w", err)
	}
	quicConn, cancel, err := dialPondMutualTLS(ctx, serverURL, pondID, dataDir, deviceKey)
	if err != nil {
		return fmt.Errorf("client.PondWatchEvents: %w", err)
	}
	defer cancel()
	defer quicConn.CloseWithError(0, "done")

	stream, err := quicConn.OpenStreamSync(ctx)
	if err != nil {
		return fmt.Errorf("client.PondWatchEvents: open stream: %w", err)
	}
	defer stream.Close()

	if err := json.NewEncoder(stream).Encode(protocol.PondRequest{Op: protocol.PondOpEvents}); err != nil {
		return fmt.Errorf("client.PondWatchEvents: send request: %w", err)
	}

	// dec.Decode below blocks on a plain stream read with no awareness of
	// ctx — canceling ctx alone wouldn't unblock it. Watch for cancellation
	// ourselves and force the connection closed, which does unblock it (the
	// same fix applied to pond.Host.runOnce's equivalent blocking read).
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			quicConn.CloseWithError(0, "watch canceled")
		case <-done:
		}
	}()

	dec := json.NewDecoder(stream)
	for {
		var ev protocol.PondEvent
		if err := dec.Decode(&ev); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("client.PondWatchEvents: %w", err)
		}
		onEvent(ev)
	}
}

// PondDelete deletes fileID from the pond (uploader or admin only).
func PondDelete(ctx context.Context, serverURL, pondID, dataDir, fileID string) error {
	deviceKey, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(dataDir))
	if err != nil {
		return fmt.Errorf("client.PondDelete: device key: %w", err)
	}

	quicConn, cancel, err := dialPondMutualTLS(ctx, serverURL, pondID, dataDir, deviceKey)
	if err != nil {
		return fmt.Errorf("client.PondDelete: %w", err)
	}
	defer cancel()
	defer quicConn.CloseWithError(0, "done")

	stream, err := quicConn.OpenStreamSync(ctx)
	if err != nil {
		return fmt.Errorf("client.PondDelete: open stream: %w", err)
	}
	defer stream.Close()

	if err := json.NewEncoder(stream).Encode(protocol.PondRequest{Op: protocol.PondOpDelete, FileID: fileID}); err != nil {
		return fmt.Errorf("client.PondDelete: send request: %w", err)
	}
	var resp protocol.PondDeleteResponse
	if err := json.NewDecoder(stream).Decode(&resp); err != nil {
		return fmt.Errorf("client.PondDelete: read response: %w", err)
	}
	if !resp.OK {
		return fmt.Errorf("client.PondDelete: %s", resp.Error)
	}
	return nil
}
