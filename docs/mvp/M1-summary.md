# M1 summary: library orchestration + GUI shell

## What changed

The send/receive logic that used to live directly in the CLI now lives in the
transfer library, so both the CLI and a new local-web GUI can drive it. Along
the way, testing surfaced and fixed four real bugs (listed below) that
weren't part of the original M1 scope but were worth fixing while the code
was already open.

## File → function map

| File | What's there |
|---|---|
| `internal/client/session.go` | `Send(ctx, SendOptions, Events) error` and `Receive(ctx, ReceiveOptions, Events) error` — the actual pairing/transfer logic, moved out of the CLI. `Events` is a struct of optional callback functions (`OnCode`, `OnStatus`, `OnManifest`, `OnDestination`, `OnProgress`, `OnDebug`) a caller supplies instead of the library printing anything itself. `progressAdapter` turns the low-level per-file progress callback into the richer (file, file-bytes, whole-transfer-bytes) shape `Events.OnProgress` expects. |
| `cmd/wani-client/main.go` | Thin wrapper now: `runSend`/`runReceive` just build an `Events` whose callbacks print to the terminal and drive the existing progress bar, then call `client.Send`/`client.Receive`. New: `runGUI` (starts the GUI server, opens the browser, blocks until Ctrl+C), `openBrowser` (OS-specific browser launch, no new dependency), `-data` flag (registered, not consumed yet — M2 is the first real user), `help`/`gui` subcommands, no-args now launches the GUI instead of printing usage. |
| `internal/appdata/appdata.go` | `Dir(override string) (string, error)` — resolves and creates the app data directory (`os.UserConfigDir()/wani`, or the `-data` override). Not wired to anything yet; exists so M2 has it ready. |
| `internal/gui/gui.go` | `Server` type: binds `127.0.0.1` on a random port, generates a random auth token, routes `/api/*`. `Stop` closes a `done` channel so long-lived handlers (the event stream) wake up immediately on shutdown instead of making `Shutdown` wait out its timeout. |
| `internal/gui/token.go` | Random hex token generation. |
| `internal/gui/events.go` | `broker` (simple pub-sub so multiple browser tabs could watch the same transfer), `handleEvents` (the SSE-style stream at `/api/events`, with a 15s heartbeat so idle connections don't get silently dropped), `eventsFor` (builds the `client.Events` that forward everything to the broker as tagged JSON). |
| `internal/gui/handlers.go` | `handleSend`/`handleReceive` — decode the JSON request, refuse a second transfer while one's running, run `client.Send`/`client.Receive` in a goroutine, publish `done`/`error` to the broker when it finishes. |
| `internal/gui/browse.go` | `handleBrowseFile`/`handleBrowseFolder` — native OS file/folder dialogs via `github.com/ncruces/zenity` (new dependency; no CGO, confirmed via the Windows cross-compile). |
| `internal/gui/web/*` | Vanilla HTML/CSS/JS: Send and Receive tabs, Browse buttons, a hand-rolled SSE reader (uses `fetch()` with a streaming body rather than the browser's `EventSource`, because `EventSource` can't send the auth header), with auto-reconnect on disconnect. |

## Why it was done this way

- **Callbacks instead of a bigger interface or event bus**: the plan called for this shape explicitly, and it's the smallest thing that lets two very different consumers (a terminal and a browser) watch the same transfer.
- **`fetch()` streaming instead of `EventSource`** for the GUI's live updates: browsers won't let `EventSource` set custom headers, and every API call needed the same token header for consistency — not worth special-casing the one endpoint that doesn't actually need it to be insecure.
- **Text field + native OS dialog instead of HTML drag-and-drop**: a browser page (even on localhost) is never given the real filesystem path, only a filename — a hard browser security limitation, not something to code around. The plan anticipated this and called for a native picker from day one.

## Bugs found and fixed during this milestone (not originally scoped)

1. **Receiver-disconnect race** (found before the move, carried into `session.go`): the receiver was closing its side of the connection immediately after finishing, occasionally cutting off the sender's final "got it" acknowledgment before it fully arrived — making the sender wrongly think the receiver had crashed. Fixed by having the receiver wait briefly for the sender to close first (since the sender only closes after reading that ack), with a timeout fallback.
2. **Duplicate "Scanning files..." print** — copy-paste leftover in the GUI's manifest callback, caught by an end-to-end smoke test.
3. **Raw OS error on a bad path** — `send: build manifest: CreateFile ...: The system cannot find the file specified.` is now `send: no such file or folder: <path>`, and it's checked before a pairing code is even generated for a doomed transfer.
4. **GUI event stream death**: two separate causes — (a) the server's shutdown was waiting indefinitely on the still-open event stream instead of signaling it to stop, making Ctrl+C hang ~5s and then report a scary (but harmless) error; (b) a silent/idle event stream was getting dropped by something in the OS/browser stack after a while. Fixed with an explicit shutdown signal and a periodic heartbeat, plus client-side auto-reconnect as a backstop.

## Known gaps

- `-data` flag exists but nothing reads it yet (expected — M2's device identity is the first real consumer).
- Only one Send or Receive can run at a time per GUI instance (a `busy` flag rejects a second one with a clear error). Matches the CLI's existing one-at-a-time nature; not a new limitation.
- The GUI never shows ICE debug trace lines (the `-debug` flag only wires through on the CLI path today). Low priority since it's a diagnostic feature, not user-facing.
- A small UX wrinkle from the original CLI: pairing failures used to print an extra "Pairing failed." line to stderr before the detailed error. That specific duplicate line is gone now — the detailed error still prints once, just without the friendlier lead-in.

## Suggested `work_log.md` entry

> Moved send/receive orchestration into `internal/client/session.go` with an event-callback API; added the localhost GUI (`internal/gui`) with Send/Receive tabs, native file/folder picker via zenity, and SSE-style live progress. Fixed a receiver-close race, a raw-error UX issue, and two GUI event-stream bugs (shutdown hang, idle disconnect) found during testing.

## Suggested commit message

> feat: move transfer orchestration into client library, add localhost GUI
>
> Send/Receive now live in internal/client/session.go behind an Events
> callback API so the CLI and new GUI (internal/gui) share one
> implementation. GUI adds Send/Receive tabs, native file/folder picker
> (zenity), and SSE-based live progress. Also fixes a receiver-close race
> condition, a raw stat-error message, and two GUI event-stream bugs
> (shutdown hang, idle-connection drop) surfaced during testing.
