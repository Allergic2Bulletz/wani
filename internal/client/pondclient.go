package client

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/Allergic2Bulletz/wani/internal/appdata"
	"github.com/Allergic2Bulletz/wani/internal/identity"
	"github.com/Allergic2Bulletz/wani/internal/protocol"
)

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
	info, err := LoadPondInfo(dataDir, pondID)
	if err != nil {
		return nil, fmt.Errorf("client.ConnectPond: %w", err)
	}
	if info == nil {
		return nil, fmt.Errorf("client.ConnectPond: this device hasn't joined pond %s — use 'pond join' first", pondID)
	}
	expectedPondFingerprint := identity.FingerprintFromPublicKey(info.PondPubKey)

	setupCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	sc, err := Connect(setupCtx, serverURL)
	if err != nil {
		return nil, fmt.Errorf("client.ConnectPond: connect: %w", err)
	}
	defer sc.Close()

	if _, err := sc.PondConnect(pondID); err != nil {
		return nil, fmt.Errorf("client.ConnectPond: pond_connect: %w", err)
	}
	if err := sc.WaitForPeer(setupCtx); err != nil {
		return nil, fmt.Errorf("client.ConnectPond: waiting for pond: %w", err)
	}

	agent, err := NewICEAgent(nil)
	if err != nil {
		return nil, fmt.Errorf("client.ConnectPond: ice agent: %w", err)
	}
	// Member = ICE controlling + QUIC dialer.
	iceConn, err := GatherAndConnect(setupCtx, agent, sc, true, nil)
	if err != nil {
		return nil, fmt.Errorf("client.ConnectPond: ice connect: %w", err)
	}

	cert, err := deviceKey.TLSCertificate()
	if err != nil {
		return nil, fmt.Errorf("client.ConnectPond: tls cert: %w", err)
	}
	quicConn, err := DialQUICMutualTLS(setupCtx, iceConn, cert, expectedPondFingerprint)
	if err != nil {
		return nil, fmt.Errorf("client.ConnectPond: quic dial: %w", err)
	}
	defer quicConn.CloseWithError(0, "done")

	stream, err := quicConn.OpenStreamSync(setupCtx)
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
