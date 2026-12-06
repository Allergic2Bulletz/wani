# M0 cross-NAT test result

Run on the old build (pre-M1), using the Windows `.exe`.

- **Apartment Wi-Fi → phone hotspot:** succeeded. Since TURN relay (Phase 4) was never
  implemented, this must have been a direct path via ICE hole punching (no relay
  candidate exists in the codebase to fall back to) — so hole punching across this
  particular NAT pair works today.
- **WSL:** send/receive did *not* work when run inside WSL. Expected — WSL2 adds its
  own virtual NAT layer on top of the host's, which can break hole punching. This is
  a known limitation (see `docs/mvp/MVP_PLAN.md` risks section); always use the
  Windows `.exe` for network tests, never a WSL-built binary.

**Open question:** the earlier hotel-router-in-Germany failure (logged before this MVP
plan) is still unexplained and can't be re-tested right now. If hole punching fails
again on a future network, TURN relay (stretch goal 1) is the real fix — `pion/turn`
is already a dependency, ICE just needs relay candidates to pick from.
