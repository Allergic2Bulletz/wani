# Wani MVP Plan

*Written 2026-12-05. This is the working spec for the MVP. Work through it one milestone at a time (see `CLAUDE.md` for the workflow).*

## Goal

A desktop GUI app that can:

1. Send and receive files by exchanging a code (exists today in the CLI).
2. Create and configure a **pond**.
3. Invite people to the pond.
4. Transfer files asynchronously through the pond:
   - **Shared folder**: every member can see, upload and download (like a shared Google Drive folder).
   - **Mail room**: member-to-member deliveries. The recipient is notified when their app connects and can accept or decline. Only the recipient (and the admin) can see an inbox item.

Barebones is fine, but every piece should be easy to extend later.

## Starting point

- ROADMAP Phases 0–3 are done (tag `v0.1.0`): signaling server on a DigitalOcean VM (`ws://143.198.158.245:8080/ws`, auto-deployed by GitHub Actions on push to `main`), 4-word codes, SPAKE2, full ICE hole punching (pion/ice), QUIC (quic-go), manifest-first transfers with per-file xxHash and resume.
- Phase 4 (TURN relay) was never started.
- The whole send/receive flow lives in `cmd/wani-client/main.go` (`runSend`, `runReceive`) and prints straight to the terminal. It must move into the library before a GUI can use it.
- There is uncommitted work in the WSL repo: `internal/client/ice.go`, `TODO.md`, two deleted PNGs, two untracked Pion trace logs. Handled in M0.

## Decisions (2026-12-05)

| Topic | Decision | Why |
|---|---|---|
| GUI | Local web UI: the Go binary serves embedded HTML/CSS/JS on `127.0.0.1` and opens the browser. Later, wrap the same frontend in **Wails** for a real app window. | No extra toolchain; owner reads/writes JS; matches the "REST daemon for GUI" plan in `architecture.md`. Wails can serve the same `http.Handler`, so migrating is packaging, not a rewrite. |
| Frontend | Vanilla HTML/CSS/JS in `internal/gui/web/`, embedded with `//go:embed`. No npm, no build step. | Fast to iterate, nothing to install. |
| Where a pond runs | Inside the same app. A "Host a pond" page creates it, and it runs while the app is open (auto-starts on launch if a pond exists). The owner is automatically a member and the admin. A headless `wani-client pond serve` exists for always-on boxes/VMs later. | One binary, GUI for setup. |
| Pond reachability | **No port forwarding.** The pond holds a long-lived WebSocket to the public signaling server under its pond ID. Members reach it through the existing ICE hole-punching path, exactly like a direct send. | Only the signaling VM needs to be public, and it already is. |
| Identity | Each device generates an **Ed25519 keypair** on first launch and keeps it in the app data folder. The key *is* the identity: no accounts, nothing shown to the user. Member ID = fingerprint of the public key. The pond has its own keypair, and pond ID = fingerprint of the pond public key. | Matches the April decision ("PersistentIdentity, trust-on-first-use like SSH"). Same idea as Syncthing device IDs. Enables end-to-end encrypted inbox items later. |
| Joining | One-time invite code. The pond and the joining member run SPAKE2 over it (like today's transfer codes). Inside that verified QUIC connection they swap public keys, and the member picks a display name for that pond. | Reuses existing crypto. |
| Reconnecting | Mutual TLS inside QUIC using self-signed certs made from the Ed25519 keys. The pond checks the member's key against its member table, and the member checks the pond's key against the one saved at join time. No SPAKE2 on reconnect. | Authenticated TLS also closes the man-in-the-middle gap in the current HMAC check. |
| Codes | Wormhole-style: the server hands out a short **nameplate** (number), and the client generates the 4 secret words locally. Full code is `<nameplate>-w1-w2-w3-w4`. The server only ever sees the nameplate. Applies to transfer codes (M1b) and pond invites (M2). | Today the server generates the whole code, which is also the SPAKE2 password, so a malicious server could impersonate either peer. The README claim "server never learns the pairing code" is currently false. |
| Pond storage | Files on disk in `blobs/`, named by random ID (never by user-supplied name). Metadata in **SQLite** using pure-Go `modernc.org/sqlite`. | Standard approach; no C compiler needed, so the Windows `.exe` still cross-compiles from WSL. Names-as-IDs avoids collisions and path traversal. |
| Compression | None. The `Compression` field in the manifest stays reserved. | Big files are usually already compressed. |
| Permissions | Every stored file belongs to a **space**: `shared` or `inbox:<memberID>`. All checks go through one place (`canRead`, `canWrite`). | Folder/group/user permissions can plug in later without touching handlers. |
| At-rest encryption | **Not in the MVP.** Files sit unencrypted on the pond, so the admin can technically read them. Say so in docs/demo. | Later: senders encrypt inbox items to the recipient's public key. |
| Member-to-member | Through the mail room (asynchronous, via the pond). Live direct member-to-member transfers (pond only brokers) are a later feature. | |

### Default pond settings

| Setting | Default |
|---|---|
| Shared folder enabled | on |
| Mail room enabled | on |
| Members can create invites | off (admin only) |
| Member-to-member sends | on |
| Storage cap | 10 GB |
| Mail room expiry for unclaimed items | 30 days |

Per-member setting: **accept files from other members** (default on).

## Architecture

```
            public internet
        ┌────────────────────────┐
        │  wani-server (VM)      │  signaling only: sessions, nameplates,
        │  ws://…:8080/ws        │  pond registry. Never sees file data,
        └───▲────────▲───────▲───┘  code words, or keys.
            │        │       │  WebSockets
   ┌────────┴──┐  ┌──┴─────┐ └────────────┐
   │ Member A  │  │ Pond   │ (in owner's  │ Member B
   │ app       │  │ host   │  app)        │ app
   └─────┬─────┘  └───┬────┘              └────┬────┘
         │  ICE hole punch + QUIC (mutual TLS) │
         └────────────┴────────────────────────┘
```

### Package layout (new pieces marked +)

```
cmd/wani-client/        CLI + `gui` subcommand (no args / double-click → GUI)
cmd/wani-server/        unchanged entrypoint
internal/client/        transfer library (+ session.go: Send/Receive orchestration with event callbacks)
                        (+ pondclient.go: JoinPond, ConnectPond, pond requests, live events)
internal/server/        signaling (+ nameplates, + pond registry/routing)
internal/protocol/      wire types (+ pond.go: pond request/response/event types)
internal/identity/      EphemeralIdentity (SPAKE2) (+ device.go: Ed25519 device key, fingerprint, TLS cert)
+internal/pond/         pond host: config, SQLite store, blobs, authz, request handlers, signaling control loop
+internal/appdata/      data dir resolution (os.UserConfigDir()/wani, overridable with -data)
+internal/gui/          localhost HTTP API + SSE events + embedded web/ frontend
```

### Data locations

- Data dir: `os.UserConfigDir()/wani` (Windows: `%AppData%\wani`). The global `-data <dir>` flag overrides it, which allows **two instances on one machine** (pond + member) for local testing.
- `device_key`: Ed25519 private key (file mode 0600).
- `ponds.json`: ponds this device has joined: `{pond_id, pond_name, pond_pubkey, my_member_id, display_name, joined_at}`.
- `ponds/<pondID>/pond.db` and `ponds/<pondID>/blobs/`: only on the hosting device.
- `ponds/<pondID>/pond_key`: the pond's own private key.
- Downloads default to `~/Downloads/Wani`, configurable in the GUI.

## Signaling protocol changes

Existing messages: `create_session`, `join_session`, `relay`, `ice_candidate`, `ice_credentials` / `session_created`, `session_ready`, `error`.

**M1b: nameplates**
- `create_session` → server replies `session_created{code: "<nameplate>"}`, where the nameplate is the smallest unused positive integer (as in magic-wormhole).
- The client generates 4 words locally and shows the full code `<nameplate>-w1-w2-w3-w4`.
- `join_session{code: "<nameplate>"}`: the receiver sends **only the nameplate**.
- SPAKE2 password = the full code. A wrong word means SPAKE2/ping-pong fails, as today.

**M2: ponds**
- `pond_register{code: pondID}`: sent on the pond's long-lived control connection. The server maps pondID → connection. Last registration wins (reconnects are easy; a squatter can only cause denial of service because members verify the pond's key). Reply `pond_registered`.
- `pond_invite_create{code: pondID}` (control connection) → `pond_invite_created{code: "<nameplate>"}`. The server maps nameplate → pondID with a 24h TTL. The pond appends 4 locally generated words and stores the full invite.
- `pond_connect{code: pondID | invite nameplate}` from a member:
  - If the pond isn't registered → `error{message: "pond_offline"}`.
  - Otherwise the server allocates a one-time internal session with the member as the creator side and sends the member `session_created{code}`. It sends the pond's control connection `pond_incoming{code: <session code>, kind: "member" | "invite", nameplate}`.
- The pond opens a **new** WebSocket for that connection and calls `join_session{code}`. From there the existing 1:1 session machinery (relay, ICE candidates/credentials, session_ready) works unchanged.
- Roles: member = ICE controlling + QUIC dialer. Pond = ICE controlled + QUIC listener.

## Pond protocol (over QUIC, after authentication)

**Authentication modes**
- `invite`: SPAKE2 over the full invite code via the signaling relay, then QUIC with the HMAC identity proof. **Fix (M2):** bind the proof to the TLS session: `HMAC(K, label || tls_exporter)`, using `ConnectionState().TLS.ExportKeyingMaterial`. This also applies to normal transfers.
- `member`: QUIC mutual TLS with Ed25519 self-signed certs. Pond: `ClientAuth: tls.RequireAnyClientCert` and `VerifyPeerCertificate` checks the key is a known member. Member: checks the pond cert key equals the saved `pond_pubkey`.
- QUIC config for pond connections: `KeepAlivePeriod` ≈ 5s (the current 10s `MaxIdleTimeout` would otherwise kill idle live connections).

**Requests**: the member opens one bidirectional stream per request. It writes one JSON line `{op, ...}`. The pond replies with one JSON line `{ok, error, ...}`, optionally followed by raw file bytes. File bytes go on the same stream (do not reuse the "one stream per file in order" transfer functions, because requests are concurrent on one connection).

| op | Request | Response / behavior |
|---|---|---|
| `join` | (invite mode only) `{pubkey, display_name}` | `{member_id, pond_id, pond_name, pond_pubkey, settings}`; invite marked used |
| `hello` | | `{member_id, display_name, is_admin, settings, inbox_count}` |
| `events` | | long-lived stream; pond writes JSON lines: `{type: "inbox", item}`, `{type: "shared_changed"}`, `{type: "members_changed"}`, `{type: "settings_changed"}` |
| `members_list` | | `[{member_id, display_name, accepts_direct, is_admin}]` |
| `files_list` | `{space: "shared" \| "inbox"}` | `[{id, name, size, uploader_name, created_at}]` (inbox = caller's own, admin may pass a member) |
| `upload` | `{target: "shared" \| "member", to_member_id?, name, size, xxhash}` | pond checks settings, permissions, recipient's `accepts_direct`, storage cap **before** data → `{ok}` → member streams bytes → pond writes to temp file, verifies hash, renames into `blobs/` → `{ok, file_id}`; recipient gets an `inbox` event if online |
| `download` | `{file_id}` | `{ok, name, size, xxhash}` then bytes; member verifies hash |
| `inbox_ack` | `{file_id}` | after a successful download: mark delivered, delete blob |
| `inbox_decline` | `{file_id}` | delete without downloading |
| `delete` | `{file_id}` | shared space: uploader or admin only |
| `invite_create` | | `{code}` if admin or `members_can_invite` |
| `set_profile` | `{display_name?, accepts_direct?}` | `{ok}`; broadcast `members_changed` |

Admin operations (settings, viewing all inboxes, removing files) run **in-process** on the hosting device through the GUI, not over the wire, for the MVP.

**File names**: pond uploads are single files in the MVP (folders later). Use the base name only; strip path separators; reject empty names, `.`, `..`. The original name is only ever stored as metadata.

## Pond data model (SQLite)

```sql
pond_settings(key TEXT PRIMARY KEY, value TEXT)   -- name, shared_enabled, mailroom_enabled,
                                                  -- members_can_invite, member_to_member,
                                                  -- storage_cap_bytes, mailroom_expiry_days
members(member_id TEXT PRIMARY KEY, pubkey BLOB, display_name TEXT,
        is_admin INTEGER, accepts_direct INTEGER, joined_at INTEGER, last_seen INTEGER)
invites(nameplate TEXT PRIMARY KEY, code TEXT, created_by TEXT,
        created_at INTEGER, expires_at INTEGER, used_by TEXT)
files(file_id TEXT PRIMARY KEY, space TEXT, name TEXT, size INTEGER, xxhash INTEGER,
      uploader_id TEXT, created_at INTEGER, expires_at INTEGER, state TEXT)  -- stored | delivered
```

Use one `*sql.DB`, WAL mode, and `busy_timeout`. Create tables with `CREATE TABLE IF NOT EXISTS`. A sweeper on the host deletes expired mail-room items hourly. Display names must be unique within a pond (reject duplicates at join / `set_profile`).

## GUI

- `wani-client gui`, or running the `.exe` with no arguments (double-click), starts the GUI.
- Binds `127.0.0.1` on a random port, generates a random token, opens `http://127.0.0.1:<port>/#token=…` in the default browser. Every API call must send the `X-Wani-Token` header (otherwise any website could call the local API).
- JSON REST API under `/api/...`; push updates (progress, inbox notifications, pond online status) over Server-Sent Events at `/api/events`.
- **A browser can't give the backend a file's path.** Use a native file/folder picker opened by the Go side (`github.com/ncruces/zenity`, cgo-free on Windows), with a text field fallback for pasting a path.
- Tabs:
  - **Send**: pick file/folder → shows code with copy button → progress.
  - **Receive**: enter code, destination folder → progress.
  - **Ponds**: joined ponds with online/offline status and inbox badge; Join (invite code + display name). Pond view: Shared files (upload/download/delete), Inbox (accept/decline), Send to member, Members, My profile (display name, accept-from-others toggle).
  - **Host**: create pond (name + settings form with defaults), status (registered/online, members, storage used vs. cap), create invite (copy button), edit settings, admin view of inboxes.
- New inbox item → in-page toast + badge. (OS notifications later.)

## Milestones

Each milestone ends with test steps the owner runs on Windows, then a summary in `docs/mvp/`.

### M0: Orientation and environment (~30 min)
- Show `git diff` for `internal/client/ice.go` and `TODO.md`. Summarize in plain language what the change does. Ask the owner: keep (commit on branch `wip/ice-trace`) or discard. Ask whether deleting `demo_croc.png` / `demo_wani.png` was intentional.
- Add `PION_LOG_TRACE_*.txt` to `.gitignore`.
- Create and switch to branch `mvp` (pushing to `main` redeploys the server).
- `go version`, `go build ./...`, `go vet ./...`, `./build.sh` → `build/wani-client.exe`.
- Owner runs the **cross-NAT test** with the Windows `.exe` (not inside WSL): desktop on apartment Wi-Fi sends to a laptop on the phone hotspot. Record the result (direct path? failed at ICE?) in `docs/mvp/nat-test.md`.

**Done when:** binaries build, and the NAT test result is recorded.

### M1: Library orchestration + GUI shell (~1 h)
- Move `runSend` / `runReceive` logic into `internal/client/session.go`: `Send(ctx, SendOptions, Events) error` and `Receive(ctx, ReceiveOptions, Events) error`. `Events` is a struct of optional callbacks: `OnCode`, `OnStatus(string)`, `OnManifest`, `OnProgress(file, fileDone, fileTotal, allDone, allTotal)`. Keep the existing re-wait and resume behavior.
- The CLI becomes a thin wrapper with unchanged behavior.
- Add `internal/appdata` and the global `-data` flag.
- Add `internal/gui` (token, SSE, embedded `web/`), the Send and Receive tabs, `wani-client gui`, and no-args → GUI.

**Done when:** GUI send → CLI receive works, and CLI send → GUI receive works.

### M1b: Server-blind codes (~30 min, recommended, cuttable)
- Implement nameplates as specified above. Update the README claim and `research/WaniProcessFlow.md` if it describes code generation.
- Server and clients deploy together; old clients don't need to keep working.

**Done when:** the server only ever receives the nameplate; a code with one wrong word fails pairing cleanly.

### M2: Device identity, pond create/register, invites and join (~1.5 h)
- `identity/device.go`: load-or-create Ed25519 key, fingerprint (member ID), self-signed TLS cert from the key.
- TLS-exporter binding for the HMAC proof.
- `internal/pond`: `Create(name, settings)` (pond keypair, DB, owner as admin member), `Host.Run(ctx)` (control connection, `pond_register`, reconnect with backoff, `pond_incoming` → one goroutine per member connection).
- Server: `pond_register`, `pond_invite_create`, `pond_connect`, `pond_incoming`. Add Go tests for routing.
- Invites: single-use, 24h expiry. Client: `JoinPond(code, displayName)` saves to `ponds.json`. `ConnectPond(pondID)` uses mutual TLS, then `hello`.
- Minimal CLI test commands: `pond create --name`, `pond serve`, `pond invite`, `pond join <code> --name`, `pond hello <pondID>`.

**Done when** (one machine, two `-data` dirs): create, serve, invite, join, hello all work. Restart both and `hello` still works. A different device key is rejected. Reusing an invite fails.

### M3: Storage + shared folder (~1 h)
- SQLite store, blobs, `authz.go` (`canRead` / `canWrite`), storage cap check, file name sanitization, temp file + hash verify + rename.
- Ops: `upload` (shared), `download`, `files_list`, `delete`.
- CLI: `pond ls`, `pond put <file>`, `pond get <id> [-out dir]`.

**Done when:** member A uploads, member B lists and downloads with the hash verified. Exceeding the cap is rejected before data moves. With the shared folder disabled, uploads are rejected with a clear message.

### M4: Mail room + live connection (~1 h)
- `members_list`, `upload` to a member (checks mail room enabled, member-to-member on, recipient `accepts_direct`), inbox list, `inbox_ack`, `inbox_decline`, expiry sweeper.
- The member app keeps the pond connection open (keep-alive, `events` stream, reconnect with backoff). `hello` reports `inbox_count`. The pond pushes `inbox` events to online recipients.
- The owner's own inbox is read in-process.

**Done when:** A sends to B while B's app is closed → B opens the app → is notified → accepts → the file is on disk and gone from the pond. When B turns off "accept files from others," A's send is rejected with a clear message.

### M5: GUI pond pages (~1 h)
- Ponds, pond view and Host tabs as described in the GUI section. Hosting auto-starts on launch if a pond exists.

**Done when:** the full demo flow works through the GUI on two machines.

### M6: Test and demo (~30 min)
- Test ladder:
  1. Same machine, two `-data` dirs.
  2. Desktop ↔ laptop on the same LAN.
  3. Desktop (Wi-Fi) ↔ laptop on the phone hotspot.
  4. If step 3 fails: Radmin VPN as the demo fallback.
- Write `docs/mvp/DEMO.md` (demo script). Update README status and ROADMAP checkboxes. Suggest `work_log.md` lines.

**Estimated total: about 7 hours.** If time runs short, cut in this order:
1. Admin view of other members' inboxes
2. Mail room expiry sweeper
3. Storage cap enforcement (keep the setting)
4. Editing display name after join
5. Accept-from-others toggle (keep the column, default on)
6. M1b (but keep nameplate-format invite codes in M2)

## Stretch goals (in order)

1. **TURN relay on the VM** (ROADMAP Phase 4). `pion/turn` is already a dependency; ICE picks up relay candidates automatically. This is the real fix if hole punching fails on the apartment network or hotspot.
2. Sender-side outbox: queue uploads while the pond is offline and send when it comes back, with delivery state shown (queued on sender → on pond → delivered).
3. Live direct member-to-member transfers brokered by the pond.
4. End-to-end encrypt inbox items to the recipient's public key.
5. Wails packaging (native window).
6. Folder uploads to ponds; folder/group permissions.
7. Server requires the pond to sign `pond_register` (prevents squatting).

## Out of scope for the MVP

At-rest encryption, file replication across members, removing members and rotating keys, multi-device identity and key export, OS notifications, code signing.

## Risks and gotchas

- **WSL2 has its own virtual NAT.** Running network tests inside WSL adds a second NAT and can break hole punching. Build in WSL, run the Windows `.exe` for every network test.
- **Push to `main` deploys the server.** Work on `mvp`. Merge (with the owner's OK) when cross-network tests need the new server features. Old clients may break after server changes; that's acceptable.
- **Windows Firewall** prompts on first run of `wani-client.exe`; allow it (see TODO: send/receive fails if not allowed). Defender has falsely flagged the binary before (`research/WindowsSecurityFalseFlagReport.md`).
- **Apartment networks and phone hotspots are often carrier-grade NAT.** Hole punching may fail; see the test ladder and TURN stretch goal.
- **Idle timeout**: long-lived pond connections need keep-alives.
- **SQLite concurrency**: one `*sql.DB`, WAL, `busy_timeout`.
- **No CGO**: only pure-Go dependencies, so `GOOS=windows` cross-compiles from WSL.
