# M4 summary: mail room + live connection

## What changed

Members can now send a file directly to another member's inbox instead of
the shared folder. The recipient sees it waiting whenever they check (or
instantly, if their app happens to be connected and watching), and can
accept it (download, verified by hash, then it's deleted from the pond) or
decline it (deleted without ever downloading). Unclaimed mail older than
the pond's configured expiry gets swept away automatically. Everything here
builds on M3's shared-folder machinery — same storage table, same
permission-check pattern, same upload/download stream shape — just a
second space (`inbox:<memberID>`) with its own rules.

## File → function map

| File | What's there |
|---|---|
| `internal/protocol/pond.go` | New ops (`members_list`, `inbox_ack`, `inbox_decline`, `events`), upload gains `target`/`to_member_id`, new response types, and `PondEvent` — the one message shape the pond pushes *unprompted* rather than in response to a request. |
| `internal/pond/authz.go` | `canRead` now also covers `inbox:<memberID>` — strictly self-only, no admin override. New `canSendToMember` (mail room on, member-to-member on, recipient currently accepting). |
| `internal/pond/store.go` | `CountFiles` (inbox badge on hello), `ExpiredInboxFiles` (for the sweeper). |
| `internal/pond/host.go` | `handleUpload` branches on `target` to route into a recipient's inbox; `handleMembersList`, `handleInboxAck`, `handleInboxDecline`; `handleEvents` (keeps a stream open, pushing notifications); a `Host`-level subscriber registry (`subscribe`/`notifyMember`) so a delivery can wake up an online recipient immediately; `runSweeper` (hourly, deletes expired mail). |
| `internal/client/pondclient.go` | `PondSendToMember` (shares its wire logic with `PondUpload` via a common `pondUpload` helper), `PondMembersList`, `PondInboxList`, `PondInboxAck`/`PondInboxDecline`, `PondWatchEvents` (blocks, calling back on each pushed event, until the connection drops). |
| `cmd/wani-client/main.go` | `pond members`, `pond send`, `pond inbox`, `pond inbox-accept`, `pond inbox-decline`, `pond watch` (same Ctrl+C/backoff pattern as `pond serve`). |

## Why it was done this way

- **The mail room is just another space on the same `files` table and the same upload/download wire shapes**, not a parallel subsystem — the only new pieces are the permission rule (`canSendToMember`) and the two inbox-specific endings (ack deletes after download, decline deletes without one).
- **"Live" notifications use a dedicated connection, not a rework of how every other request works.** Each pond operation (list, upload, download, delete, members, ack, decline) still opens its own short-lived connection, exactly like M3. `pond watch` is the one exception: it opens a connection solely to send the `events` request and then just reads whatever the pond pushes, for as long as the connection stays up. That kept this milestone additive — a fully multiplexed "one connection for everything" design is more naturally where the GUI (M5) will live, not something the CLI needs yet.
- **No admin view into other members' inboxes.** The MVP plan explicitly lists this as the first thing to cut if time is short, and the Goal section's framing ("only the recipient — and admin — can see an inbox item") is about a future GUI feature, not a wire-level requirement for the CLI milestone. `canRead` for inbox spaces is strictly self-only; this can be loosened later without touching the storage layer.
- **`set_profile` (editing display name / the accept-from-others toggle after joining) stayed out of scope**, per the plan's explicit M5/GUI framing — the toggle exists as a column and default (on), just no way to flip it yet outside the database directly.

## Known gaps

- No way to toggle "accept files from others" except by editing the pond's database directly — `set_profile` is M5 (GUI) work per the plan.
- The hourly expiry sweep wasn't tested live (waiting an hour wasn't practical this session) — verified by reading the code path (`runSweeper` → `sweepExpiredInbox` → `Store.ExpiredInboxFiles`), which mirrors the already-tested shared-folder delete logic.
- `pond watch` holds one connection open purely for notifications; a real GUI will want one connection serving both notifications and on-demand requests rather than one connection per purpose. That's a natural M5 redesign, not a bug here.

## Tested on

Confirmed on real Windows (`.exe`, three `-data` dirs: host + two members) with
files up to 6.3 MB: `pond members`, `pond send`, `pond inbox`,
`pond inbox-accept` (byte-perfect, hash-verified), `pond inbox-decline`
(deleted without downloading), and `pond watch` printing a live
notification the instant a second file arrived — all matching the
"done when" bar in `docs/mvp/MVP_PLAN.md`. Also confirmed the
accepts-from-others rejection path locally (toggled directly in the
pond's SQLite database, since there's no CLI command for it yet): the
sender gets a clear `recipient is not accepting files from other members`
error before any data moves.

## Suggested `work_log.md` entry

> Implemented the pond mail room: member-to-member sends into a recipient's
> inbox, accept/decline, an inbox count on hello, a live "events" connection
> so an online recipient gets notified the instant something arrives, and
> an hourly sweep of unclaimed mail past its expiry.

## Suggested commit message

> feat: pond mail room + live connection (M4)
>
> Members can send files directly to another member's inbox (checked
> against mail-room/member-to-member settings and the recipient's
> accept-direct-sends toggle), accept them (hash-verified download, then
> deleted from the pond) or decline them (deleted unseen). A dedicated
> `pond watch` connection lets an online member get pushed a notification
> immediately when mail arrives, and an hourly sweeper clears anything left
> unclaimed past the pond's configured expiry.
