## BUGS
- Sender gets "Receiver disconnected. Waiting for rejoin on code: blitz-banknote-clasp-appliance Waiting for receiver..." message after sending and receiver properly disconnects.

## TODOs
- [ ] Update AGENTS.md: during planning, particularly during bug-fixing, if the agent gets caught on something weird from my question, it can ask me for clarification. For example, it wasn't sure if I was providing example inputs and outputs from a binary running through Windows Powershell or running a linux binary via WSL. Rather than go in circles thinking about it, just ask for clarification.
- [ ] The process flow has drifted since the choices made during reasearch. MVP design choices should be summarized; important to keep an up-to-date version of current architecture / process flow!
- [x] When sending a directory, the receiving client should automatically recreate the directory structure instead of dumping the contents into the folder wani-client is called from.
- [ ] Actual graceful exiting/error handling
- [ ] Related to above: differentiate between failed transfer/dead client and connection issues? (How do we test this?) What do we do with .wani-resume.json if the client dies?
- [ ] Receiver initialized resuming? Check to make sure the sender's manifest matches?
- [ ] Prompt before overwriting existing files on receive (ask user yes/no per file, overwrite all, or add `--overwrite` flag)
- [ ] When sending multiple files, compact the transfer bar to just showing the overall progress. If possible, refresh the CLI to show   the name/size/details of the current file, but don't create a new line for each file. If the sender/receiver uses a --detailed flag, then instead show a transfer bar for each file in sequence (current behavior.)
- [ ] Investigate cross-platform CLI argument parsing — currently there is ad-hoc handling (e.g. stripping trailing `"` characters from pairing codes) but there may be more edge cases across platforms (Windows shell quoting, PowerShell, etc.). Centralize all argument sanitization in one place in `cmd/wani-client/`.
- [x] Double check our QUIC process flow to ensure we're not exposing security-relevant info - is the passphrase used for identification and crypto? Does the server ever see the passphrase exactly? — Resolved by M1b (nameplates): the server now only ever sees a short number, never the 4-word passphrase.
- [ ] Send / receive fails if client is not allowed through firewall already.
- [ ] Windows 10/11 specifically identifies binary as a threat when using -debug
- [ ] Investigate how we use multiplexing
- [ ] Shorten long filenames for nested folders etc.

## Signaling server crash fixed (2026-12-06)

Found via a server log review (not a user report): `concurrent write to
websocket connection` panic in `handlePondConnect`. The GUI's background
per-pond watch loops made many members' `pond_connect` requests land close
together, and that handler wrote to the *pond's* control connection from
whichever member's goroutine happened to be handling the request, with no
lock — gorilla/websocket panics (and, confirmed with `-race`, is a real
data race) on concurrent writes to one connection. `net/http` recovers the
panic per-connection, so it didn't crash the whole server, but it did drop
whatever connection hit it. Fixed by giving `PondRegistry` a per-connection
write mutex (`internal/server/ponds.go`'s new `WriteJSON` method), the same
pattern `Session` already used correctly for its own sender/receiver
connections. Regression test: `internal/server/pond_connect_race_test.go`
(confirmed it reproduces the exact panic/race against the old code, and
passes cleanly under `-race` against the fix).

## M5 GUI feedback (2026-12-06, from real testing)

Real bugs found and fixed during M5 testing: `pond watch`/the GUI's background
watch connections could hang on shutdown (same class of bug as M3/M4's
close-too-early fixes — `PondWatchEvents` didn't tie its blocking read to
`ctx` cancellation); the Host status API's `storage_used` field used
`omitempty`, so an empty pond (0 bytes) silently dropped the field and the
page showed "NaN MB" instead of "0 B"; an open pond's Shared/Inbox/Members
lists never refreshed on their own (only the top-level Ponds/Host tabs
polled), so another member's changes didn't show up until you backed out
and reopened the pond; "Send to a member" listed yourself as a valid
recipient; and the settings form would silently revert an unsaved edit
after ~5s because the background poll kept overwriting it.

- [x] The hosting device's own pond didn't show up under its own "Ponds"
      tab, and had no way to use the shared folder or mail room as a normal
      member. Fixed (2026-12-06): `internal/pond/host.go`'s network
      handlers were refactored into plain `*Pond` methods
      (`internal/pond/actions.go`) with no network code in them, so the
      GUI's new `/api/host/self/*` endpoints can call the exact same logic
      in-process. Deliberately *not* implemented by having the host dial
      itself over the network (NAT hairpinning to your own public IP is
      unreliable).
- [x] First version of the above put the host's own pond behind a separate
      "Open my pond" button on the Host tab, reachable only from there —
      which meant Back took you to the Host tab instead of the Ponds list,
      and (the real bug) that back-button code path skipped re-showing the
      join form and ponds list, so returning to the Ponds tab afterward
      showed nothing at all. Fixed by unifying: the host's own pond is now
      just another row in the normal Ponds list (`pondRow` in `app.js`),
      opened and closed exactly like any joined pond, so there's no
      special-cased navigation left to go wrong.
- [x] Found while verifying the above with a real headless-browser test
      (Playwright, since the owner was away): the host never got a live
      toast for mail sent to its own inbox — `watchPond` subscribes to
      every *joined* pond's events over the network, but the host's own
      pond was never subscribed to anything, so its own `NotifyMember`
      calls had no listener. It still showed up within ~5s via the
      regular poll (the badge count), just no instant toast. Fixed by
      having `startHosting` call the now-exported `Host.Subscribe`
      in-process for the owner's own member ID, forwarding events to the
      same SSE broker — no network dial needed, same reasoning as the
      rest of the host-self work.

Remaining UX polish, explicitly deferred (function over form per the owner):
- [ ] A toast/confirmation for every pond action was added in the first round
      of fixes; revisit after more real use to see what's still missed.
- [ ] "Unsaved changes" text next to Save Settings was added to stop the
      silent revert; consider disabling the Save button until something's
      actually changed, or auto-saving on blur, instead.
- [ ] Near-term: progress bar for pond uploads/downloads. Today they're
      synchronous HTTP calls with no feedback beyond the final
      toast — fine for the small files tested so far, but needs the same
      broker/SSE progress-event treatment Send/Receive already has once
      larger pond files are common.
- [ ] Long-term: per-space shared-folder toggles (separately disable upload /
      download / visibility, rather than one on/off switch) so "shared
      folder disabled" doesn't read as an all-or-nothing wall — today even
      the admin can't download an already-stored file while the shared
      folder is disabled.
- [ ] Long-term: show pond settings to members for transparency. The data
      already reaches them (`PondHelloResponse`/`PondJoinResponse` include
      `Settings`), it's just not surfaced in the Ponds-tab UI yet.

## Future Considerations

### UDP Buffer Sizing (quic-go + pion/ice Architecture Limitation)

**Problem:** quic-go logs a warning at startup — "connection doesn't allow setting of receive buffer size. Not a *net.UDPConn?" — because our P2P data path routes through `icePacketConn`, an adapter that wraps `*ice.Conn` (pion's virtual stream) rather than exposing a real OS UDP socket. quic-go tries to enlarge the OS receive buffer from ~200KB to 7MB for throughput, but can't reach the underlying socket through the adapter. The buffer stays at the OS default, which can cause packet drops at high sustained throughput (roughly 1 Gbps+ or high-latency paths).

**Potential fix — ICE for hole-punching only, raw socket for data:**
After ICE selects a winning candidate pair, we know the exact local and remote UDP address. Instead of routing data through pion's internal pipe, we could open a fresh `*net.UDPConn` bound to the same local port using `SO_REUSEPORT` and hand that directly to quic-go. quic-go gets a real OS socket it can tune. The complication: pion/ice runs STUN keepalives on that port to maintain the NAT hole — these would need to be demultiplexed away from QUIC data. This is a non-trivial architectural change, worth revisiting as a performance pass once relay and resume are complete.

**Why adding TURN relay (Phase 4) does NOT fix this:**
ICE's built-in relay candidates (TURN) still route data through `*ice.Conn` and the same `icePacketConn` adapter. The warning would persist. The buffer limitation would only go away on the relay path if relay is implemented as a *separate* non-ICE code path — a direct `*net.UDPConn` to the TURN server handed straight to quic-go, bypassing pion/ice for the data plane entirely. This is a valid long-term design (ICE for P2P discovery, raw UDP for relay data) but means two distinct relay code paths rather than reusing ICE's built-in relay support.

### Nameplate-prefixed codes are longer than is preferable (M1b, 2026-12-05)

Pairing codes are now `<nameplate>-w1-w2-w3-w4` (e.g. `7-dance-anytime-chief-bubbling`) instead of just 4 words, so the server never sees the words (see architecture decision in `docs/mvp/MVP_PLAN.md`). The leading number is a minor but real UX annoyance — it's one more chunk to read/type/copy correctly. Worth revisiting once the MVP is stable: options include a shorter/non-numeric nameplate alphabet, or visually de-emphasizing the nameplate in the GUI (e.g. showing it smaller/separated from the memorable words) so it reads less like "one more word to get right."

### Encrypt the signaling connection (wss) — different problem than the pairing code (M1b, 2026-12-05)

Today the signaling server is reached over plain `ws://`. This is unrelated to the pairing-code secrecy problem M1b fixed (nameplates stop the *server* from ever learning the 4 words — TLS wouldn't help there either, since the server is the legitimate endpoint of a TLS connection and TLS doesn't hide data from the endpoint that's decrypting it). What plain `ws://` *does* expose to someone eavesdropping on the network path (not the server): the nameplate number (harmless on its own), and the ICE candidates relayed between peers (real IP/port metadata). A network-path attacker could also inject or tamper with signaling messages. Switching to `wss://` would close both gaps. Not urgent — SPAKE2 and the HMAC ping-pong are already designed to be safe over an insecure channel — but worth doing before any real-world exposure beyond testing.

### Portable vs Global
If we make an installer, or on the first run of the app, decide whether to store stuff in the same folder as the executable or in somewhere like "Roaming"

### CLI flag ordering gotcha (`-name`, `-out`) (M2/M3, 2026-12-05)

Go's `flag` package stops parsing flags at the first positional argument — it
does not interleave flags and positional args. This has bitten real testing
twice: `pond join -name Alice <code>` and `pond get -out <dir> <pondID>
<fileID>` both require the flag to come *before* the positional arguments,
or it's silently ignored / misparsed (e.g. `-out` left at its default, the
current directory, which once caused a test file to be silently
overwritten). Leaving this documented rather than fixing it now; worth
centralizing argument parsing in `cmd/wani-client/` (see the existing TODO
on cross-platform CLI argument parsing above) when there's time to do it
properly rather than patching each command one at a time.

### Set alternate directories/drives for Pond storage