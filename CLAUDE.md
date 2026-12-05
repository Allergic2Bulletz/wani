# CLAUDE.md

@AGENTS.md
@docs/mvp/MVP_PLAN.md

The current task is the MVP described in `docs/mvp/MVP_PLAN.md`. `AGENTS.md`, `architecture.md`, `.github/instructions/go-conventions.instructions.md` and `research/WaniCodebaseTour.md` describe the existing system.

## Who you're working with

- The owner directs the work and reviews it, but **does not read Go**. They know C, C++, Java, JavaScript and Python. When Go-specific things matter, explain them in those terms (goroutine ≈ lightweight thread, channel ≈ blocking queue, interface ≈ Java interface satisfied implicitly, `defer` ≈ `finally`, `error` return values ≈ C-style return codes, `context.Context` ≈ a cancellation token).
- When describing changes, name the file and function, and say what it does in a sentence. Don't paste large Go blocks unless asked.
- They prefer a reviewable plan before any code.

## Workflow: one milestone at a time

1. **Read first.** Read the code the milestone touches and briefly summarize how it works today.
2. **Plan.** Propose a plan for that one milestone: files to add or change, new types and functions, wire messages, and the test steps. Wait for approval before editing.
3. **Implement.** Keep changes focused on the milestone. Then run `gofmt -l .`, `go vet ./...`, `go build ./...`, `go test ./...`, and `./build.sh` (produces `build/wani-client.exe`).
4. **Hand over test steps.** Give exact Windows PowerShell commands using the `.exe` (the owner copies `build/wani-client.exe` to Windows). Use two `-data` directories when one machine has to play two roles.
5. **Summarize.** After the owner confirms it works, write `docs/mvp/<milestone>-summary.md`: what changed, a file → function map of where things live, why it was done that way, and known gaps. Suggest a one-line `work_log.md` entry and a commit message.
6. **Stop.** Don't start the next milestone until asked.

## Rules

- **Ask instead of guessing.** If something is ambiguous (for example, whether output came from PowerShell or WSL), ask a short question.
- **Never push to `main` without asking.** A push to `main` rebuilds and redeploys the live signaling server through GitHub Actions. Work on the `mvp` branch. Commit only when the owner asks.
- **No terminal I/O in library packages** (`internal/client`, `internal/protocol`, `internal/identity`, `internal/pond`). Only `cmd/` prints. `internal/gui` serves HTTP but doesn't print.
- **No CGO.** The Windows `.exe` is cross-compiled from WSL, so use pure-Go dependencies only. Ask before adding any new dependency.
- **Frontend** is vanilla HTML/CSS/JS in `internal/gui/web/`, embedded with `//go:embed`. No npm, no bundler.
- **Network tests use the Windows `.exe`, not binaries inside WSL.** WSL2 adds its own NAT layer and can break hole punching.
- **Security:**
  - Never log keys, invite/pairing codes, or shared secrets (even with `-debug`).
  - Sanitize every user-supplied file name; store blobs by random ID.
  - The GUI server binds `127.0.0.1` only and requires the token header on every API call.
  - Verify xxHash on every received file.
  - Never weaken an authentication or permission check to make something work. If a shortcut affects security, say so explicitly and let the owner decide.
- Don't edit files under `research/`. Only change `architecture.md` when a decision changes, and ask first.
