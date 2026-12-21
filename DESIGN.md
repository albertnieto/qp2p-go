# Design and security notes

This document explains what the program does, which formulas it uses, and what
it does **not** do. It is written so a reviewer can check each choice.

> qp2p-go is a **simulation**. The "photons" are numbers sent over TCP. A real
> attacker on that connection can read them. The code follows the *protocol*
> and *security accounting* of real QKD so you can study them. It gives no
> physical security.

## 1. Protocol

Asymmetric BB84 with finite-key analysis, as in

> M. Tomamichel, C. C. W. Lim, N. Gisin, R. Renner, *Tight finite-key analysis
> for quantum cryptography*, Nature Communications 3, 634 (2012),
> [arXiv:1103.4130](https://arxiv.org/abs/1103.4130).

Two bases are used for different jobs: the **key basis** (`+`, 0°/90°) makes the
key, and the **test basis** (`x`, 45°/135°) measures the error rate. Each
photon and each detection uses the test basis with probability
`TestBasisProb` (default 0.3). The paper's optimum is `p_x = 1/(1+√(k/n))`.

Steps (message names in `pkg/qkd/wire.go`):

| # | Step | Who sees what |
|---|------|---------------|
| 1 | `hello`: version, cipher, security parameters, pre-shared pool id and position | public |
| 2 | Alice sends photons (quantum channel) | Eve may attack |
| 3 | Bob reports which slots clicked and his bases, then Alice reveals hers | public |
| 4 | Sifting: keep slots where Bob clicked and both used the same basis. Key basis → raw key (`n` bits). Test basis → test bits (`k` bits) | |
| 5 | Both reveal the `k` test bits. `λ` = share that differ. Abort if `λ > Q_tol` | public |
| 6 | Cascade error correction (Bob fixes his raw key) | parities public |
| 7 | Key check: Alice sends a Toeplitz hash (`⌈log2(1/ε_cor)⌉` bits, fresh random seed) of her raw key | public |
| 8 | Privacy amplification: Alice sends a random Toeplitz seed and length `ℓ`; both compute `ℓ` key bits | seed public |
| 9 | Both authenticate the **whole** classical transcript with Wegman–Carter tags | |
| 10 | The first 48 key bytes refill the pre-shared pool; the rest is the session key | |

### Key length

With `n` raw bits, `k` test bits, `leak_EC` bits revealed by error correction:

```
ℓ ≤ n · (q − h(Q_tol + μ)) − leak_EC − log2( 2 / (ε_sec² · ε_cor) )
μ = sqrt( (n+k)/(n·k) · (k+1)/k · ln(4/ε_sec) )
```

with `q = 1` (ideal single-photon source) and `h` the truncated binary entropy.
This is Eq. (2) of the paper. See `pkg/qkd/finitekey.go`; the unit test
compares one value with an independent Python calculation.

Notes on how it is applied:

* The bound uses the **tolerance** `Q_tol`, not the measured error rate. The
  measured rate is only used to decide whether to abort. This matches the paper's
  protocol definition: the key is already short enough for the worst error rate
  that is allowed to pass, so an attack that stays under the tolerance does not
  make the key insecure. (The cost is that a very clean channel gets a shorter
  key than it could.)
* `leak_EC` is counted exactly: one bit for every parity Alice answers, and Alice
  refuses to answer more than `n` parities.
* The `⌈log2(1/ε_cor)⌉` bits of the key check are included in the
  `log2(2/ε_cor)` term.
* The length is rounded down to whole bytes.
* Bob recomputes the bound himself and rejects any `ℓ` larger than it, and any
  security parameters weaker than his own. Alice cannot talk him into a longer
  key.

Default parameters: `Q_tol = 5%`, `ε_sec = 1e-10`, `ε_cor = 1e-15`.

### Fixed-length mode (`fixed.go`)

By default the length is computed from the observed statistics (and, for error
correction, from the observed test error rate). That is a variable-length
protocol, and a fixed-length proof does not cover it (Wiesemann et al., Quantum
2026, arXiv:2405.16578). With `-fixed`, both peers agree before the session on
the error correction limit and, for decoy states, on lower bounds for the vacuum
and single-photon events and an upper bound on the single-photon test error
rate. The length is computed from these numbers and the fixed sample sizes
alone. A session that misses any of them ends without a key; it never gives a
shorter one. Only the `conservative` bound is allowed, because its Serfling term
only improves when the true counts are above the thresholds.

The length formula is still Lim et al.'s (or Tomamichel et al.'s), evaluated at
the thresholds, not the formula of Wiesemann et al. Some choices (intensities,
block sizes, thresholds) come from `qkd plan`, which must run before the session
and not on its data. In 60 simulated runs at 10 km, 59 passed the suggested
thresholds.

### What the security claim covers

There are two light sources (`-source single|decoy`).

**Single (ideal).** The paper proves security against general (coherent)
attacks for a source that really emits one photon per pulse in the BB84
states, a memoryless Bob whose detection probability does not depend on his
basis, and an authenticated classical channel. The simulation matches these.

**Decoy (weak laser).** A real laser emits a random number of photons per
pulse (Poisson with mean μ). Pulses with two or more photons let Eve keep one
copy (photon-number-splitting, PNS) and learn the bit without causing any error.
Alice therefore picks one of three mean photon numbers per pulse at random
(signal μ1 = 0.5, decoys μ2 = 0.1 and μ3 = 0, probabilities 0.5/0.25/0.25) and
reveals the choice after Bob's detections. Bob's detection rate for each
intensity then bounds how many detections came from single photons (see §3b).
The bound is the finite-key analysis of Lim, Curty, Walenta, Xu, Zbinden, PRA
89, 022307 (2014).

Both modes use the same classical steps (sifting, test, Cascade, key check,
privacy amplification, authentication). Only the key-length bound changes.

## 2. Authentication

A man in the middle on the classical channel can impersonate both peers, so BB84
is only secure with authenticated classical messages. We use
**Wegman–Carter** authentication with information-theoretic security:

* Both peers hold an identical **pre-shared pool** (`pkg/psk`), created once
  with `qkd psk` and copied over a trusted path.
* Each session takes 48 bytes: `r` (hash point), `s_A`, `s_B` (one-time masks).
  Both peers announce their pool position in `hello` and both start at the larger
  one, so they use the same bytes even if one pool is ahead. Skipped bytes are
  discarded.
* The tag is `h_r(transcript) + s mod p`, with `p = 2^127 − 1` and `h_r` a
  polynomial hash over `GF(p)` (`internal/uhash`). For messages up to `L` blocks
  of 15 bytes, any forgery succeeds with probability at most `L / p`.
  `ForgeryBound` returns this number.
* The transcript is every classical message of the session, in order, tagged
  with its sender and length. Alice's tag covers everything up to her tag. Bob's
  tag covers that plus Alice's tag. Alice then confirms.
* Pool bytes are deleted from the file before use. The same bytes are never used
  twice, even when a session fails.
* After a successful session the pool is refilled with fresh QKD key, so it never
  runs out as long as sessions succeed. Failed sessions use 48 bytes; a pool of
  4096 bytes allows many failures.

**Limits.** The quantum channel messages are not authenticated by tags, but a
photon that Eve replaces is exactly an attack on the quantum channel, which the
error rate covers. Denial of service (Eve cutting the wire) is possible and not
prevented. The first session needs the pool to be shared in a trusted way; no
protocol can avoid that.

## 3. Universal hashing

* **Toeplitz hashing** (`uhash.Toeplitz`): the `m × n` matrix has constant
  diagonals and is defined by `n + m − 1` random bits. It is a universal₂
  family, so the Leftover Hash Lemma applies to privacy amplification, and key
  verification collides with probability `2^−m` for different inputs. The fast
  version packs bits into 64-bit words; tests compare it with the plain
  definition and check the collision probability.
* Seeds come from `crypto/rand`. They are sent in the clear (that is allowed:
  the seed only needs to be independent of Eve's information).

## 3b. Decoy-state key length (`decoy.go`)

Notation: key basis `+` ("X" in the paper), test basis `x` ("Z" in the paper).
For each intensity `k` the program counts `n_{X,k}` (detections in the key
basis), `n_{Z,k}` (test basis) and `m_{Z,k}` (test-basis errors). With
`τ_n = Σ_k p_k e^{−μ_k} μ_k^n / n!` and Hoeffding-shifted counts
`n^±_{k} = e^{μ_k}/p_k · (n_k ± sqrt(n/2 · ln(1/ε)))` it computes lower bounds on
vacuum events `s_{X,0}` and single-photon events `s_{X,1}`, an upper bound on
the single-photon bit-error count `v_{Z,1}`, and from it an upper bound `φ` on
the phase error rate of the single-photon events. The key length is

`ℓ = ⌊ s_{X,0} + s_{X,1}(1 − h(φ)) − leak_EC − 6·log2(31/ε_sec) − log2(2/ε_cor) ⌋`,

rounded down to whole bytes.

Failure terms. I use ε = ε_sec/31 per event, which is more than needed. Counting
the events of these estimators one by one (key basis: `n_{μ1}⁺, n_{μ2}⁺, n_{μ2}⁻,
n_{μ3}⁺, n_{μ3}⁻`; test basis: the same five; errors: `m_{μ2}⁺, m_{μ3}⁻`) gives 12
one-sided Hoeffding events, plus one for the sampling step: 13. The review in
Mannalath et al. (arXiv:2410.04095, Appendix II) also gets 13 for the same
estimators. Using 31 makes each deviation about 3% larger than 13 would. I kept
31 because my subsets are fixed-size and the argument for them is not the
paper's. For MDI I count 59 events and use 128.

`-bound sharp` replaces the Serfling term by the relaxed Chernoff bound of
arXiv:2410.04095 (`sharpPhase`). The program **does not follow the paper to the
letter** in these places. All are on the safe side, but they are my choices and
nobody has reviewed them:

1. **31 instead of 21 failure terms.** The paper splits `ε_sec` over 21 events.
   I count about ten more Hoeffding events (the test-basis statistics), so I
   use `ε = ε_sec/31` everywhere. The key is slightly shorter.
2. **Phase error via Serfling.** The paper uses a Chernoff-style bound
   (Fung–Ma–Chau) whose correction is undefined at zero errors. I use a
   Serfling bound for sampling without replacement: the phase error of the
   `s_{X,1}` key single-photon events is bounded by the error rate seen on the
   `s_{Z,1}` test single-photon events plus
   `sqrt((c+d)/(cd) · (c+1)/c · ½ ln(1/ε))` with `c = s_{Z,1}`, `d = s_{X,1}`
   (both lower bounds).
3. **Fixed sample sizes.** n_X and n_Z are set in advance (`-key-block`,
   `-test-block`, defaults 200000 and 40000). After sifting, Alice picks a
   uniformly random subset of exactly these sizes (exact Fisher–Yates with
   `crypto/rand`) and sends it as a bit mask; Bob checks the sizes. Sizes never
   depend on the data. The paper does not say how fixed totals give the fixed
   per-intensity numbers it assumes; I use the realized per-intensity counts of
   the subset in the Hoeffding terms and did not prove this matches the paper.
4. **Clamping.** Known non-negative counts are clamped at zero.

`-bound paper` switches to the paper's own choices: ε_sec/21, the function γ
of Fung, Ma and Chau (Eq. (5)) and 6·log2(21/ε_sec). It refuses to make a key
when no bit error is seen among the single-photon events, where γ is undefined.
Differences 1 and 2 above then disappear; the sample sizes (3) stay.

All arithmetic runs in interval arithmetic (§3c): each result is an interval
guaranteed to contain the true value, and the key length uses the lower end.

**Tests.** `TestPaperBound` checks the paper mode (soundness, key, refusal at zero
errors, PNS). `TestDecoyKeyLengthMonotone` checks that more leakage, more
errors or fewer detections never lengthen the key. `TestDecoyBoundsAreSound` simulates the whole source, fiber and
detectors and checks that the lower bounds `s_{X,0}`, `s_{X,1}` never exceed the
true number of vacuum and single-photon events. `TestDecoyBoundIsReasonablyTight`
checks the bound uses most (>70%) of the true single-photon events at 10 km.
`TestPNSAttackLeavesNoKey` and `TestDecoyExchangePNSAttackFails` check that the
PNS attack, which Eve can run without causing a single error, leaves no key at
10, 25 and 50 km. These are statistical checks of the *implementation*, not a
proof of the paper's theorem.

With the defaults (4M pulses, 30% test basis, no eavesdropper, 0.2 dB/km, 1%
noise) a 10 km link gives about 90k secret bits and 25 km about 35k. Short
blocks give no key: the bound needs many events per intensity.

**Independent check.** `tools/refcheck.py` re-implements Tomamichel Eq. (2) and
the decoy bound (both modes) in 100-digit decimal arithmetic with no code from
the Go program, and writes `pkg/qkd/testdata/reference.json` (40 single and
80 decoy random cases). `TestMatchesIndependentReference` checks that the Go
program refuses and accepts the same cases, matches the numbers to 1e-9, gets
the same single-photon key lengths exactly, and never a longer decoy key (at
most one byte shorter). Both programs are my reading of the same paper, so this
finds coding mistakes, not a misreading of the paper.

## 3c. Interval arithmetic and constant-time tags

* `internal/ival` implements intervals of 256-bit `big.Float` with outward
  rounding, including `exp`, `ln`, `log2` and `sqrt` with explicit series
  remainders. `secretKeyLength` and the decoy bound compute with intervals and
  use the safe end, so floating-point rounding cannot make the key longer than
  the formulas allow. Abort thresholds are compared exactly (`big.Rat`).
  Float64 values appear only in displays and as the probabilities of the
  simulation.
* `internal/ival/ref_test.go` checks `Exp`, `Ln`, `Log2`, `Sqrt` and the
  operations on thousands of random inputs against independent 1200-bit
  references written without any code from the package: the true value must be
  inside the interval, and the width must stay below 2^-197 (relative).
* Random choices (§6) use `crypto/rand` only. `bernoulli(p)` is exact for the
  float64 value p: it compares a 64-bit random word with ⌊p·2^64⌋ and resolves
  the fractional part by repeating the experiment with it. Poisson and
  intensity choices compare random words with interval CDF values and refine
  with more words in the rare close case. Deviation from the ideal
  distribution: at most 2^-128 per pulse (the Poisson tail cut).
* `uhash` computes Wegman–Carter tags in GF(2^127−1) with fixed-size limbs and
  `bits.Mul64/Add64/Sub64` and mask-based reduction, without `math/big`, so the
  tag arithmetic has no secret-dependent branches or memory addresses. A test
  compares it with a `big.Int` reference, including edge cases. This covers
  tag arithmetic only: Go gives no constant-time guarantee for the rest of the
  program and I did not measure timing.

## 4. Error correction

Cascade (Brassard–Salvail 1993), 8 passes, first block size `⌈0.73/Q⌉`, doubling
each pass up to `n/4`. Bob searches all wrong blocks in parallel, so a pass takes
about `log2(block)` round trips. Passes use a public permutation seed. In our
tests Cascade reveals about 1.2× the Shannon limit `n·h(Q)` at 5–10% error, and
more at 1% error (up to 2× at 0.2%).

**The key length uses a limit fixed in advance, not the real leak.** Before
error correction, both sides compute `ecBudget(n, k_test, Q)` from public data:
the first parity of every block in every pass (known exactly from `n` and the
starting block size), plus `log2(k0)+1` bits per error for the binary searches
(measured cost: about `log2(k0)+0.4`), for the number of errors 4 standard errors
above the observed rate. Alice stops answering when the total would pass the
limit, and the key length formula subtracts the limit. This follows the
requirement in Tupkary et al. (arXiv:2502.10340, §5.4.4) that the cost be a
function of what was announced before, not of the realized transcript. The
limit is empirical, not a worst case. A too-low limit stops the session
(availability only). The price is about 8% of the key at 10 km.

**Correctness does not depend on Cascade being tuned right.** If Cascade leaves
a difference, the key check (a random Toeplitz hash, see §3) catches it with
probability `1 − ε_cor` and both sides discard the key. Failures therefore cost
availability, never secrecy or correctness. `TestBrokenErrorCorrectionIsCaught`
sets Cascade to one pass and checks that the session ends with `ErrKeyMismatch`
and no key. The pass count (8) and the block rule are empirical (no failure
in 1500 simulated runs); that is a statement about availability only.

## 5. Application encryption

* `aes`: AES-256-GCM, first 32 key bytes, per-message counter authenticated as
  additional data, direction byte to prevent reflection. Computationally secure.
* `otp`: one-time pad plus Wegman–Carter tag per message. Each direction has its
  own half of the key; every message uses `len + 16` bytes. Information-theoretic
  security as long as the key material is not reused (it never is: it is deleted
  as used). When the key is used up, sending fails with `ErrExhausted`.

## 6. Physics model (`photon.go`, `eve.go`)

* A photon is a polarization angle (hundredths of a degree). Measurement at
  angle `α` gives outcome 0 with probability `cos²(θ − α)` (Malus's law).
* Fiber: loss `10^(−αL/10)` (default 0.2 dB/km) and a polarization flip
  probability.
* Detectors: efficiency and dark counts. A time slot with no click is dropped
  in sifting.
* **Eve** is a separate man in the middle (`qkd eve`, `Eve.Relay`). She sees and
  may change both channels and does not share any program state with Alice. Her
  statistics are computed only from what she could see.
  * `intercept`: random basis measure-and-resend. 25% errors on attacked photons;
    she guesses 75% of attacked bits.
  * `breidbart`: measure at 22.5°, resend at 22.5°/112.5°. 25% errors; she
    guesses 85.4%.
  * `pns`: photon-number splitting. For each pulse with two or more photons
    Eve keeps one, forwards the others, and measures hers in the right basis
    after the bases are announced. She blocks one-photon pulses and replaces the
    fiber loss with her own lossless line, forwarding enough multi-photon
    pulses that Bob sees about the detection rate he expects. She causes no
    errors. Against the single-photon source she can only block.
  * `-fraction f`: attack only a share of photons (not used by `pns`).
  * `-tamper`: change one public message; detected only when authentication is on.

**Detector monitor.** Both security proofs assume Bob's detection chance does
not depend on his basis. Both sides compare the share of clicks for Bob's two
bases (two-proportion z-test, threshold 7 standard errors, about 3·10⁻¹² false
alarms per session, skipped with fewer than 100 slots per basis) and abort with
`ErrDetectorMismatch` if they differ. This catches a crude flaw (for example
`-basis-mismatch 0.1`). It is a monitor for a violated assumption, **not** a
proof: a bias below the statistical noise, or any other detector flaw, passes.

Tests measure all these rates (error 0.25, guess 0.75 and 0.854, Malus law,
loss, detection).

## 7. Trusted-relay network (`internal/network`)

Each link runs its own authenticated QKD exchange with one-time-pad messaging.
An end-to-end key is encrypted hop by hop. **Every relay sees the key**; the code
returns `SeenBy` to make this visible. Untrusted-relay designs (such as
measurement-device-independent QKD) are not simulated.

## 8. Robustness

* Classical messages are JSON lines, at most 64 MiB each. A quantum-channel
  message may be 6 bytes per allowed pulse (the pulse limit is the receiver's
  `-max-photons`). The reader never buffers more than its limit.
* Every read and write has a timeout (default 2 minutes) until the chat starts.
* Pulse counts are limited (default 32M) before any memory is allocated.
* Parity requests are range-checked, and the number of parities is capped.
* A hello message carries the protocol version, authentication and cipher
  settings; mismatches abort with `ErrIncompatible` on both sides.
* Fuzz tests feed random bytes to both roles (`FuzzPeerInput`: no panics, no
  hangs over about 900k inputs).

## 9. Known limitations

These are real gaps. Please open issues or pull requests.

0. See [THREAT_MODEL.md](THREAT_MODEL.md) for every assumption, the code that
   relies on it, and its tests.
1. **Not audited.** Nobody outside this repository has reviewed this code, the
   deviations in §3b (31 terms, Serfling, the use of realized subset counts) or the
   simulation of the weak laser. A security claim needs a review by people who
   know the decoy-state analysis.
2. **Side channels are only partly covered.** The detector monitor (§6) catches
   a large basis-dependent detection difference. Detector blinding, timing,
   Trojan-horse and other attacks, and any flaw smaller than the monitor's
   statistical resolution, are not modeled or detected. No software can remove
   hardware side channels.
3. **Simulation, not physics.** The "photons" travel over TCP. The weak laser is
   modeled with ideal phase randomization, an exact Poisson photon number and
   exact intensities. Real lasers have intensity fluctuations and correlations
   that the analysis does not cover. Random numbers for the simulated physics
   come from `crypto/rand`, sampled exactly (§3c); the physics itself is
   float64 (the Malus-law probability cos²θ has rounding error about 2^-52).
4. **Timing.** Tag arithmetic is written without secret-dependent branches
   (§3c), but the rest (Toeplitz, Cascade, AES via the Go library) is not
   written or tested to be constant-time.
5. **Block-size limits.** The decoy bound needs millions of pulses per session
   (about 4M for a useful key at 10 km) and gives no key at long distance or
   with small blocks. `qkd plan` estimates what a link needs. With a realistic
   detector (10% efficiency) it finds a key at 5 km and 25 km (about 10 kbit
   from 32M pulses), and none at 50 km within 32M pulses; real systems send
   billions of pulses. Pulse counts are limited to 32M (default `-max-photons`).
6. **The tolerance is fixed per session.** `Q_tol` (single) or the phase error
   tolerance (decoy) is not adapted to the channel.
7. **No persistent identity beyond the pool.** There is no key rotation policy
   other than the automatic refilling.
8. **Trusted relays only.** A relay in the network mode knows the key.

Previously listed and now addressed (with the caveats above): rounding of
floating-point math (interval arithmetic), single-photon-only source (decoy
states and PNS attack), Cascade tuning (correctness no longer depends on it),
and part of the timing issue (tag arithmetic).

## 9b. MDI-QKD model (`pkg/mdi`, experimental)

Two senders send weak decoy pulses to an untrusted relay that announces Bell
measurement successes. The estimate (`bound.go`) is my own derivation:

* For each basis, the unknown successes `S(n,m)` by photon numbers (up to
  6 per sender) are tied to the nine observed intensity-pair counts. The
  smallest possible single-photon count is found by linear programming (exact
  rational simplex, `simplex.go`). The result is then re-checked in interval
  arithmetic by weak duality (`dualBound`), so a wrong solver cannot produce a
  wrong bound.
* The class counts get Bernstein/Chernoff intervals (ε = ε_sec/128), events
  with more than 6 photons get a separate bound, and the key sample and phase
  error use Serfling bounds.
* Intensities matter a lot: (0.5, 0.1, 0) gives a 25% phase error bound at
  1e12 pulses, (0.15, 0.05, 0.005) gives 6.8%.
* Result: a key at about 3e11 pulses or more for an honest relay at 30%
  transmittance per arm. Noisy, multi-photon and test-basis-biased relays get
  none (`expected_test.go`).

Limits: the Bell states are merged into one stream (not proven), error
correction is only modeled, there is no network protocol and no real key, the
honest relay is a toy model, and nobody has reviewed it. `qkd mdi` prints the
result for expected counts.

## 10. References

1. C. H. Bennett, G. Brassard, *Quantum cryptography: public key distribution and
   coin tossing*, 1984.
2. M. Tomamichel, C. C. W. Lim, N. Gisin, R. Renner, *Tight finite-key analysis
   for quantum cryptography*, Nat. Commun. 3, 634 (2012). arXiv:1103.4130.
3. P. W. Shor, J. Preskill, *Simple proof of security of the BB84 quantum key
   distribution protocol*, PRL 85, 441 (2000).
4. G. Brassard, L. Salvail, *Secret-key reconciliation by public discussion*,
   EUROCRYPT 1993.
5. M. N. Wegman, J. L. Carter, *New hash functions and their use in
   authentication and set equality*, JCSS 22, 265 (1981).
6. R. Renner, *Security of quantum key distribution*, PhD thesis, ETH Zürich,
   2005 (leftover hash lemma).
7. H. Krawczyk, *LFSR-based hashing and authentication*, CRYPTO 1994 (Toeplitz
   hashing).
8. C.-C. W. Lim, M. Curty, N. Walenta, F. Xu, H. Zbinden, *Concise security
   bounds for practical decoy-state quantum key distribution*, PRA 89, 022307
   (2014). arXiv:1311.7129.
9. W.-Y. Hwang, *Quantum key distribution with high loss: toward global secure
   communication*, PRL 91, 057901 (2003).
10. H.-K. Lo, X. Ma, K. Chen, *Decoy state quantum key distribution*, PRL 94,
    230504 (2005).
11. X.-B. Wang, *Beating the photon-number-splitting attack in practical quantum
    cryptography*, PRL 94, 230503 (2005).
12. B. Huttner, N. Imoto, N. Gisin, T. Mor, *Quantum cryptography with coherent
    states*, PRA 51, 1863 (1995); G. Brassard, N. Lütkenhaus, T. Mor, B. Sanders,
    *Limitations on practical quantum cryptography*, PRL 85, 1330 (2000).
