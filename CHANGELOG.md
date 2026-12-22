# Changelog

## v0.2.0

Added
- Exact random sampling (Bernoulli, Poisson, intensity choice) from `crypto/rand`.
- `pkg/qkdrs`: key exchange with the Rust library qkd-rust (build tag `qkdrust`).
- Fixed-length mode (`-fixed`, `Config.Fixed`): the key length and acceptance thresholds are agreed before the session; `qkd plan` suggests them.
- Fixed random sample sizes (`-key-block`, `-test-block`) and exact subset selection.
- `qkd plan` and `qkd.Plan`: suggest pulses and block sizes for a link.
- `-bound sharp`: tighter sampling bound (Mannalath et al.), 25–30% smaller phase error bound, about 14% more key at 10 km.
- Cross-check with an outside implementation (KlenM/Finite-key-Decoy-state-QKD) and an exact binomial test of the new confidence bound.
- `-bound paper`: decoy bound following Lim et al. 2014 next to the default conservative one.
- Independent checks: Python reference (`tools/refcheck.py`) and interval-arithmetic reference tests.
- Error correction leak limit fixed in advance (`ecBudget`): the key length no longer depends on the realized Cascade transcript; Alice enforces the limit.
- Experimental MDI-QKD model in `pkg/mdi` and the `qkd mdi` command: a key is certified at about 3e11 pulses or more.
- Package documentation and runnable examples.

Fixed
- `qkd listen` lacked `-source`, `-bound`, `-key-block`, `-test-block`, `-test-prob` and `-max-photons`, so decoy mode could not run between two processes.

Changed
- Packages moved from `internal/` to `pkg/` (`pkg/qkd`, `pkg/psk`), so other programs can import them.
- Protocol version 4; the pulse limit is 32M and quantum-channel messages scale with it.
- Larger default blocks (200000 key bits, 40000 test bits).

Known limits: see DESIGN.md section 9 and THREAT_MODEL.md. The code has had no outside review.
