# M1b summary: server-blind codes (nameplates)

## What changed

The signaling server used to generate the entire 4-word pairing code and
hand the whole thing to the sender — meaning it genuinely knew the same
secret both peers used to derive their shared encryption key. Now the server
only ever allocates a short number (the "nameplate," smallest unused
positive integer, e.g. `7`). Each client generates its own 4 words locally
with `crypto/rand`; the full code shown to the user is
`<nameplate>-w1-w2-w3-w4`. The receiver's client splits the code and sends
only the bare nameplate back to the server — the 4 words never appear in any
message the server parses.

## File → function map

| File | What's there |
|---|---|
| `internal/protocol/codes.go` | `ValidateNameplate` (checks the server-facing nameplate is just digits), `SplitCode` (splits a full code into nameplate + words). `GenerateCode` unchanged, but now called client-side only. |
| `internal/server/sessions.go` | `CreateSender` no longer takes a code — it allocates the smallest unused nameplate itself, under the existing lock (no race). |
| `internal/server/ws.go` | `handleCreateSession` uses the new `CreateSender`; `handleJoinSession` validates with `ValidateNameplate` instead of the old word-based `ValidateCode`. |
| `internal/client/signaling.go` | `CreateSession` appends locally-generated words to the server's nameplate. `JoinSession` sends only the nameplate portion over the wire. Added `withDeadline` helper; `ExchangeSPAKE2`, `PingPong`, `WaitAndPong` now take a `context.Context` and time out instead of blocking forever. |
| `internal/server/sessions_test.go` | New — covers nameplate allocation (smallest-unused, reuse after delete, concurrent uniqueness under `-race`). |

Nothing in `internal/client/session.go`'s `Send`/`Receive` structure, the CLI, or the GUI needed to change beyond the error-message wording below — they already treated "the code" as an opaque string.

## Why it was done this way

- **Nameplate allocation lives in the session store, not the handler**: the smallest-unused-number scan and the insert happen under one lock, so two senders creating sessions at the same instant can't race onto the same nameplate.
- **The split happens entirely inside `signaling.go`**: `CreateSession`/`JoinSession` keep their existing signatures (still just "take/return a code string"), so the nameplate mechanics are invisible to every other layer.

## Bugs found and fixed during this milestone (not originally scoped)

1. **Sender hangs forever on a wrong code**: the receiver already failed fast on a bad code, but the sender's SPAKE2/ping-pong reads had no timeout at all, so it just blocked indefinitely instead of giving up. Fixed by threading the existing 60s setup timeout through those reads too (confirmed: now times out cleanly around the 60s mark instead of hanging).
2. **Confusing error text after a failed handshake**: testing surfaced that once a handshake attempt fails (e.g. a mistyped code), the *sender's* run is over too — retyping the correct code on the receiver alone does nothing, because the sender only makes one handshake attempt per `send` invocation. This is pre-existing behavior (unrelated to nameplates), not a regression, but the error message didn't make the "restart both sides" requirement obvious. Both sides now say so explicitly in the error text. See `TODO.md` future-considerations for the retry-tolerance tradeoff (not changed — it has real security implications, since the server can't rate-limit word guesses it never sees).

## Known gaps / deferred

- **One mistyped code ends the whole `send` run**, not just that one attempt — documented above, left as-is given the security tradeoff of looser retry tolerance.
- **Nameplate adds a visible prefix to the code** (`7-word-word-word-word` instead of `word-word-word-word`) — minor UX regression, logged in `TODO.md` future considerations.
- **Signaling is still plain `ws://`**, not `wss://` — unrelated to the pairing-code problem (which nameplates already solve), but still worth doing for transport-level hardening later. Logged in `TODO.md`.
- `research/WaniProcessFlow.md` still describes the old server-generates-the-whole-code design — left untouched per `CLAUDE.md`'s "don't edit research/" rule, at the owner's call.

## Suggested `work_log.md` entry

> Implemented wormhole-style nameplates: the signaling server now only ever allocates a short number, never the 4-word secret (`internal/protocol`, `internal/server`, `internal/client/signaling.go`). Added a timeout to the SPAKE2/ping-pong handshake reads (previously could hang forever on a bad code) and clearer errors explaining that a failed handshake requires restarting both sides, not just retyping the code.

## Suggested commit message

> feat: implement server-blind pairing codes (nameplates)
>
> The signaling server now allocates only a short nameplate; each client
> generates and keeps its own 4-word secret locally, so the server never
> sees the words that form the SPAKE2 password. Also fixes a sender hang
> on a bad pairing code (no timeout on the handshake reads) and clarifies
> the error message when a handshake fails.
