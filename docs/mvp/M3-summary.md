# M3 summary: storage + shared folder

## What changed

Ponds can now store files. A member uploads into the shared folder; any
other member can list it and download, with the hash verified on the way
out, same as regular transfers. Deleting is restricted to the uploader or an
admin. Everything added here is additive to M2's existing `pond` package —
no new subsystem, just new tables, new ops, and new CLI commands on top of
what was already there.

## File → function map

| File | What's there |
|---|---|
| `internal/pond/store.go` | New `files` table and `File` type; `AddFile`, `GetFile`, `ListFiles`, `DeleteFile`, `TotalStorageUsed` (for the cap check). |
| `internal/pond/authz.go` (new) | `canRead`/`canWrite`/`canDelete` — every permission check for storage goes through these three, so the M4 mail room space is an addition later, not a rework. |
| `internal/pond/files.go` (new) | `sanitizeFileName` (base name only, rejects empty/`.`/`..`), `newFileID` (random hex), `receiveBlob` (temp file → verify size + xxHash while writing → rename into place; deletes the temp file on any mismatch). |
| `internal/protocol/pond.go` | New ops (`files_list`, `upload`, `download`, `delete`) and their request/response types — upload and download each need two responses on one stream (an upfront ack, then the byte stream, then a final result). |
| `internal/pond/host.go` | `handleMemberReconnect` now dispatches on the request op instead of assuming `hello`; adds `handleFilesList`/`handleUpload`/`handleDownload`/`handleDelete`. Storage cap is checked against the declared size *before* any bytes move. |
| `internal/client/pondclient.go` | Factored the shared "connect to a pond via mutual TLS" setup out of `ConnectPond` into `dialPondMutualTLS`; added `PondFilesList`, `PondUpload`, `PondDownload`, `PondDelete` on top of it. |
| `cmd/wani-client/main.go` | `pond ls <pondID>`, `pond put <pondID> <file>`, `pond get -out <dir> <pondID> <fileID>`. |

## Why it was done this way

- **Permission checks all go through `authz.go`'s three functions, parameterized by space**, even though only `"shared"` exists yet — so M4's `inbox:<memberID>` space is a new case in an existing switch, not new call sites scattered through the handlers.
- **Upload and download are two-response exchanges on one stream** (ack/metadata, then bytes, then — for upload — a final result) rather than separate requests, matching the plan's protocol table and avoiding a second round-trip for something that's fundamentally one transfer.

## Bugs found and fixed during this milestone

Two real protocol bugs, plus two shutdown bugs found incidentally while testing:

1. **Download was silently corrupting file content** (content shifted by one byte — a stray leading byte, missing trailing byte). The pond writes the download ack as JSON immediately followed by the raw file bytes, both on the same stream, no round-trip pause in between. `json.Encoder.Encode` always appends exactly one trailing newline after the value; the decoder's internal read-ahead buffering meant that newline (and, for larger gaps, read-ahead into the file data itself) wasn't being accounted for on the read side. Fixed by explicitly discarding that one known newline byte and recovering the decoder's buffered leftovers before treating the rest as raw file data. Verified against both a small test file and a real 6.3 MB video file from the owner's own test.
2. **The same close-too-early race fixed twice before** (M1's transfer ack, M2's join/hello response) showed up a third time on the download path. Same fix, same place: wait briefly for the peer to close before tearing down.
3. **`wani-server` didn't actually shut down on Ctrl-C** — it set up a cancelable context but never wired it to anything; the HTTP listener ran via the plain blocking `http.ListenAndServe`, completely divorced from that context. Fixed by switching to `http.Server.Shutdown`, driven by the signal-derived context.
4. **Even with that fix, `Shutdown` alone wouldn't have been enough** — it only waits for connections to end on their own, and this server's whole job is holding long-lived WebSocket connections open (pond control connections, waiting senders). Added a tracked set of active connections that get force-closed before `Shutdown` is called, so blocked reads unblock immediately instead of making `Shutdown` wait forever. The exact same issue existed in `pond serve`'s own control-connection loop (a plain blocking read with no awareness of the shutdown signal) — fixed the same way: close the connection out from under it when told to stop.

Both shutdown fixes were verified with a timing test (connection held open, signal sent, time-to-exit measured): both now shut down in about 0.1 seconds instead of hanging indefinitely.

## Known gaps

- Settings changes (storage cap, shared-folder toggle, etc.) require restarting `pond serve` to take effect — there's no live-reload. Not a bug, just not implemented; fine for the CLI-only MVP, worth revisiting once the GUI can edit settings live (M5).
- `pond ls` only ever lists the `"shared"` space — matches M3's scope; the mail room's per-member inbox space is M4.

## Suggested `work_log.md` entry

> Implemented pond storage: shared-folder upload/download/list/delete with per-file xxHash verification and a storage cap enforced before data moves. Fixed a real data-corruption bug in the download path (a JSON/binary stream-framing issue), plus a repeat of the close-too-early race seen in M1/M2, and two independent server/host shutdown hangs on Ctrl-C.

## Suggested commit message

> feat: pond shared folder storage (M3)
>
> Members can now upload to, list, download from, and delete files in a
> pond's shared folder, with per-file xxHash verification and a storage
> cap enforced before any data moves. Fixes a stream-framing bug that
> silently corrupted downloaded files (json.Encoder's trailing newline
> wasn't accounted for before reading the raw bytes that immediately
> follow it), a repeat of the close-too-early race from M1/M2, and two
> shutdown hangs: wani-server's Ctrl-C handler was never wired to its
> listener, and neither it nor pond serve's control loop could unblock a
> pending network read on shutdown.
