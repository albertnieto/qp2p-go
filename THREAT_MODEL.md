# Threat model and review checklist

This file lists every assumption the security claim needs, where the code
relies on it, and which test covers it. A reviewer can go through it line by
line. "Covered" means a test checks that the **code matches the intended
behavior**. It does not mean the assumption is true in the real world.

**This project is a simulation. It gives no physical security.** The photons are
numbers on a TCP connection. Everything below describes what the *protocol and
accounting* guarantee **if** the assumptions hold.

## Who the attacker is

Eve controls both channels (quantum and classical): she can read, delete,
insert and change messages, and she has unlimited computing power and quantum
memory. She cannot break the pre-shared authentication key, and she has no
access to the laboratories of Alice and Bob.

## Assumptions

| # | Assumption | Where used | What happens if it fails | Test / check |
| - | --- | --- | --- | --- |
| A1 | The first pre-shared key pool is shared in a trusted way. | `pkg/psk`, `uhash` tags | Eve can impersonate; no protocol can avoid this. | `TestTamperingIsDetectedOnlyWithAuth` |
| A2 | Alice and Bob each use every pool key bits once. | `psk.Pool`, `finish` | Tag forgery bound `ForgeryBound` no longer holds. | `psk` tests: key bytes are deleted when taken |
| A3 | Alice's source emits one photon per pulse (single mode), or a phase-randomized Poisson source with exactly the announced intensities (decoy mode). | `photon.go`, `decoy.go` | Single mode: PNS gives Eve the key. Decoy mode: the bound is wrong if intensities fluctuate. | `TestPoissonDistribution`, `TestIntensityDistribution`, `TestPNSAttackLeavesNoKey`, `TestDecoyExchangePNSAttackFails` |
| A4 | Bob's detection probability does not depend on his basis. | proofs of both bounds | The bound is invalid. | `detectorSymmetric` monitor: `TestDetectorMismatchDetected`, `TestDetectorSymmetricStatistic`. It only notices a bias above about 7 standard errors. |
| A5 | Bob's device has no other flaw (blinding, timing, back-flash, Trojan horse). | not modeled | Eve can read or control the key. | **Not covered. No software can cover it.** |
| A6 | The random number source (`crypto/rand`) is good. | `rng.go` | All secrets are guessable. | `TestBernoulli*`, `TestPoissonDistribution`, `TestChooseSample` check the sampling logic only |
| A7 | Alice's and Bob's secret data stay in their computers. | everything | Total failure. | Not covered |
| A8 | The finite-key theorems (Tomamichel et al. 2012; Lim et al. 2014) are correct and apply to this protocol as implemented. | `finitekey.go`, `decoy.go` | The key length is wrong. | `TestSecretKeyLength` (independent reference value), `TestDecoyBoundsAreSound`, `TestDecoyBoundIsReasonablyTight`, `TestPaperBound`. **No outside review.** |
| A9 | Go's `math/big` and the standard library are correct. | `ival`, `uhash` tests | wrong numbers | `ival` tests against independent 1200-bit references (`ref_test.go`) |

## Where the code follows the papers exactly, and where it does not

* `-bound paper` follows Lim et al. Eqs. (1)–(5) with ε_sec/21 per event, the
  Fung–Ma–Chau γ function and 6·log2(21/ε_sec). It refuses to make a key when γ
  is undefined (no bit error among the single-photon events).
* `-bound conservative` (default) uses ε_sec/31 and a Serfling bound for the
  phase error rate, which is valid at zero errors too. It gives a slightly
  shorter key. It is my own variant and has had no outside review.
* The sample sizes n_X and n_Z are fixed in advance (`-key-block`,
  `-test-block`). Alice chooses a uniformly random subset of exactly these sizes
  with `crypto/rand` after sifting and sends it, so no size depends on the data.
  The single-photon mode uses all detections unless you set the sizes
  (Tomamichel et al. also fix n and k).
* Lim et al. leave open how to turn "n_{X,k} per intensity" into fixed numbers;
  a random subset of a fixed total does not fix the numbers per intensity. The
  Hoeffding terms here use the realized counts of the subset. I did not prove
  that this matches the paper's argument.

## What the arithmetic guarantees

* The key length, the abort thresholds and the key check size are computed
  with interval arithmetic (256 bits, outward rounding) or exact rationals, so
  floating-point rounding cannot lengthen the key.
* Probabilities are sampled exactly for the given float64 values
  (`bernoulli`), and Poisson / intensity choices from interval CDFs. The
  simulation can differ from the ideal distribution by at most 2^-128 per pulse
  (Poisson tail cut). The Malus-law probability cos²θ itself is computed in
  float64 (error about 2^-52).
* Wegman–Carter tag arithmetic has no secret-dependent branches or table
  lookups. Nothing else in the program is claimed to be constant-time, and no
  timing was measured.

## What is still open

1. No independent audit of the code, the 31-term accounting, the Serfling
   variant, or the translation of the papers' formulas.
2. Hardware side channels and detector flaws (A4 beyond the monitor, A5).
3. A real laser is not an ideal phase-randomized Poisson source (A3).
4. The simulation runs over TCP: an attacker on that connection reads the
   "photons".
5. Trusted relays know the key in network mode.
6. `pkg/mdi` is experimental: own derivation, Bell states merged, error correction only modeled, no protocol, no review.
