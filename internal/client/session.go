package client

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Allergic2Bulletz/wani/internal/identity"
	"github.com/Allergic2Bulletz/wani/internal/protocol"
)

// Events is a set of optional callbacks a caller (CLI, GUI, ...) supplies to
// observe a Send or Receive in progress. Every field may be left nil.
type Events struct {
	// OnCode is called once the sender has a pairing code to show the user.
	OnCode func(code string)
	// OnStatus reports a human-readable phase change (e.g. "Paired successfully!").
	OnStatus func(status string)
	// OnManifest is called once the file list for the transfer is known.
	OnManifest func(m protocol.Manifest)
	// OnDestination is called on Receive once the effective destination directory
	// is known (it can differ from the requested one when the sender sent a
	// directory, which gets recreated under it).
	OnDestination func(dir string)
	// OnProgress reports both per-file and whole-transfer byte progress.
	OnProgress func(file string, fileDone, fileTotal, allDone, allTotal int64)
	// OnDebug, if set and Debug is requested, receives ICE/connection trace lines.
	OnDebug func(format string, args ...any)
}

func (ev Events) status(s string) {
	if ev.OnStatus != nil {
		ev.OnStatus(s)
	}
}

func (ev Events) debugLogf() func(string, ...any) {
	if ev.OnDebug == nil {
		return nil
	}
	return ev.OnDebug
}

// progressAdapter turns the internal per-file ProgressFunc into the richer
// (file, fileDone, fileTotal, allDone, allTotal) shape callers get in Events.
// It relies on the fact that the final call for a given file always reports
// bytesWritten == totalBytes (io.Copy only stops once every byte is read).
func progressAdapter(totalBytes int64, cb func(file string, fileDone, fileTotal, allDone, allTotal int64)) ProgressFunc {
	if cb == nil {
		return nil
	}
	var completedBytes int64
	var lastPath string
	var lastTotal int64
	return func(path string, written, total int64) {
		if path != lastPath {
			if lastPath != "" {
				completedBytes += lastTotal
			}
			lastPath = path
		}
		lastTotal = total
		cb(path, written, total, completedBytes+written, totalBytes)
	}
}

// SendOptions configures a Send call.
type SendOptions struct {
	ServerURL string
	Path      string
	Debug     bool
}

// ReceiveOptions configures a Receive call.
type ReceiveOptions struct {
	ServerURL string
	Code      string
	OutDir    string
	Debug     bool
}

// Send creates a pairing session for Path, waits for a receiver, and transfers
// the file(s). It re-waits if the receiver disconnects and the signaling
// connection is still alive, and resumes transfers the receiver already has
// partial progress on.
func Send(ctx context.Context, opts SendOptions, ev Events) error {
	path := filepath.Clean(strings.TrimRight(opts.Path, `"`))

	// Fail fast with a clear message before creating a pairing code nobody
	// can use, instead of a raw OS stat error surfacing later from BuildManifest.
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("send: no such file or folder: %s", opts.Path)
		}
		return fmt.Errorf("send: cannot read %s: %w", opts.Path, err)
	}

	setupCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	sc, err := Connect(setupCtx, opts.ServerURL)
	if err != nil {
		return fmt.Errorf("send: connect: %w", err)
	}
	defer sc.Close()

	code, err := sc.CreateSession()
	if err != nil {
		return fmt.Errorf("send: create session: %w", err)
	}
	if ev.OnCode != nil {
		ev.OnCode(code)
	}

	ev.status("Scanning files...")
	manifest, err := BuildManifest(path)
	if err != nil {
		return fmt.Errorf("send: build manifest: %w", err)
	}
	if ev.OnManifest != nil {
		ev.OnManifest(manifest)
	}
	var totalBytes int64
	for _, f := range manifest.Files {
		totalBytes += f.Size
	}

	// Re-wait loop: if the receiver disconnects mid-transfer and the signaling
	// connection is still alive, we wait for the receiver to rejoin.
	firstWait := true
	for {
		ev.status("Waiting for receiver...")
		waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Minute)
		waitErr := sc.WaitForPeer(waitCtx)
		waitCancel()
		if waitErr != nil {
			if firstWait {
				return fmt.Errorf("send: nobody accepted the transfer in time (code: %s)", code)
			}
			return fmt.Errorf("send: receiver did not reconnect in time (code: %s)", code)
		}
		firstWait = false

		// Fresh per-attempt setup context; release before file transfer.
		attemptCtx, attemptCancel := context.WithTimeout(context.Background(), 60*time.Second)

		id, err := identity.NewEphemeralIdentity(identity.RoleSender, []byte(code))
		if err != nil {
			attemptCancel()
			return fmt.Errorf("send: identity: %w", err)
		}
		// A failed handshake (wrong code, or the receiver gave up) ends this
		// send attempt entirely — there's no going back to wait for a new
		// receiver once a handshake is underway, so the sender has to be
		// restarted too, not just the receiver.
		if err := sc.ExchangeSPAKE2(attemptCtx, id); err != nil {
			attemptCancel()
			return fmt.Errorf("send: pairing failed (wrong code, or the receiver gave up) — restart send and share the code again: %w", err)
		}
		if err := sc.PingPong(attemptCtx, id); err != nil {
			attemptCancel()
			return fmt.Errorf("send: pairing failed (wrong code, or the receiver gave up) — restart send and share the code again: %w", err)
		}

		ev.status("Paired successfully!")

		// ICE: gather and connect (controlling = sender).
		ev.status("Establishing P2P connection...")
		agent, err := NewICEAgent(nil)
		if err != nil {
			attemptCancel()
			return fmt.Errorf("send: ICE agent: %w", err)
		}
		var logf func(string, ...any)
		if opts.Debug {
			logf = ev.debugLogf()
		}
		iceConn, err := GatherAndConnect(attemptCtx, agent, sc, true, logf)
		if err != nil {
			attemptCancel()
			return fmt.Errorf("send: ICE connect: %w", err)
		}

		// QUIC over ICE.
		quicConn, err := DialQUIC(attemptCtx, iceConn, id.SharedSecret())
		if err != nil {
			attemptCancel()
			return fmt.Errorf("send: QUIC dial: %w", err)
		}

		// Manifest exchange.
		resp, err := SendManifest(attemptCtx, quicConn, manifest)
		if err != nil {
			quicConn.CloseWithError(0, "done") //nolint:errcheck
			attemptCancel()
			return fmt.Errorf("send: manifest: %w", err)
		}
		if resp.Status != "ready" {
			quicConn.CloseWithError(0, "done") //nolint:errcheck
			attemptCancel()
			return fmt.Errorf("send: receiver not ready: %s", resp.Status)
		}

		// Release the setup deadline — file transfer has no time limit.
		attemptCancel()
		transferCtx := context.Background()

		skipped := len(resp.Completed)
		if skipped > 0 {
			ev.status(fmt.Sprintf("Resuming: skipping %d already-received file(s)", skipped))
		}

		progress := progressAdapter(totalBytes, ev.OnProgress)
		transferErr := SendFiles(transferCtx, quicConn, manifest, resp, path, progress)
		quicConn.CloseWithError(0, "done") //nolint:errcheck

		if transferErr == nil {
			ev.status(fmt.Sprintf("Transfer complete: %d file(s)", len(manifest.Files)))
			return nil
		}

		// Differentiate: peer closed the connection (receiver died) vs. a real
		// transfer error (hash mismatch, file create failure, etc.).
		if !IsPeerClosedError(transferErr) {
			return fmt.Errorf("send: transfer: %w", transferErr)
		}

		// Receiver disconnected mid-transfer. Wait for rejoin if signaling is alive.
		if pingErr := sc.Ping(); pingErr != nil {
			return fmt.Errorf("send: receiver disconnected and signaling connection lost — restart the transfer")
		}
		ev.status(fmt.Sprintf("Receiver disconnected. Waiting for rejoin on code: %s", code))
		// Loop back to WaitForPeer.
	}
}

// Receive joins a pairing session by code and receives the transfer into OutDir.
// It resumes from any files already received in a previous attempt.
func Receive(ctx context.Context, opts ReceiveOptions, ev Events) error {
	outDir := filepath.Clean(strings.TrimRight(opts.OutDir, `"`))

	setupCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	sc, err := Connect(setupCtx, opts.ServerURL)
	if err != nil {
		return fmt.Errorf("receive: connect: %w", err)
	}
	defer sc.Close()

	if err := sc.JoinSession(opts.Code); err != nil {
		return fmt.Errorf("receive: join session: %w", err)
	}

	id, err := identity.NewEphemeralIdentity(identity.RoleReceiver, []byte(opts.Code))
	if err != nil {
		return fmt.Errorf("receive: identity: %w", err)
	}
	// A failed handshake here ends the sender's attempt too, even if you
	// retry with the right code right after — the sender has to restart
	// send, not just the receiver retry receive.
	if err := sc.ExchangeSPAKE2(setupCtx, id); err != nil {
		return fmt.Errorf("receive: pairing failed — if you mistyped the code, ask the sender to restart send and share the code again: %w", err)
	}
	if err := sc.WaitAndPong(setupCtx, id); err != nil {
		return fmt.Errorf("receive: pairing failed — if you mistyped the code, ask the sender to restart send and share the code again: %w", err)
	}

	ev.status("Paired successfully!")

	// ICE: gather and connect (controlled = receiver).
	ev.status("Establishing P2P connection...")
	agent, err := NewICEAgent(nil)
	if err != nil {
		return fmt.Errorf("receive: ICE agent: %w", err)
	}
	var logf func(string, ...any)
	if opts.Debug {
		logf = ev.debugLogf()
	}
	iceConn, err := GatherAndConnect(setupCtx, agent, sc, false, logf)
	if err != nil {
		return fmt.Errorf("receive: ICE connect: %w", err)
	}

	// QUIC over ICE.
	quicConn, err := ListenQUIC(setupCtx, iceConn, id.SharedSecret())
	if err != nil {
		return fmt.Errorf("receive: QUIC listen: %w", err)
	}
	defer quicConn.CloseWithError(0, "done")

	// Manifest exchange.
	manifest, effectiveOutDir, completed, err := ReceiveManifest(setupCtx, quicConn, outDir)
	if err != nil {
		return fmt.Errorf("receive: manifest: %w", err)
	}
	if ev.OnManifest != nil {
		ev.OnManifest(manifest)
	}
	if ev.OnDestination != nil {
		ev.OnDestination(effectiveOutDir)
	}

	skip := make(map[string]bool, len(completed))
	for _, p := range completed {
		skip[p] = true
	}
	if len(skip) > 0 {
		ev.status(fmt.Sprintf("Resuming: %d file(s) already received", len(skip)))
	}

	// Release the setup deadline — file transfer has no time limit.
	cancel()
	transferCtx := context.Background()

	var totalBytes int64
	for _, f := range manifest.Files {
		totalBytes += f.Size
	}
	progress := progressAdapter(totalBytes, ev.OnProgress)

	if err := ReceiveFiles(transferCtx, quicConn, manifest, skip, effectiveOutDir, progress); err != nil {
		if IsPeerClosedError(err) {
			return fmt.Errorf("receive: sender disconnected mid-transfer: %w", err)
		}
		return fmt.Errorf("receive: transfer: %w", err)
	}

	ev.status(fmt.Sprintf("Received %d file(s) → %s", len(manifest.Files), effectiveOutDir))

	// The sender only closes its side after it reads our ack for the last file,
	// so waiting for that close (instead of hanging up first ourselves) avoids a
	// race where our own close clips the in-flight ack and makes the sender
	// think we disconnected mid-transfer. 2s is far more than this ever takes;
	// the fallback keeps us from hanging if the sender already died.
	select {
	case <-quicConn.Context().Done():
	case <-time.After(2 * time.Second):
	}
	return nil
}
