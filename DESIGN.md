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

Steps (message names in `internal/qkd/wire.go`):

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
This is Eq. (2) of the paper. See `internal/qkd/finitekey.go`; the unit test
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

### What the security claim covers

The paper proves security against **general (coherent) attacks** for a source
that really emits single photons in the BB84 states, a memoryless Bob whose
detection probability does not depend on his basis, and an **authenticated**
classical channel. The simulation matches these: Alice emits ideal single
photons, and Bob's detector is basis-independent (when both detectors click he
picks a random bit — "squashing").

## 2. Authentication

A man in the middle on the classical channel can impersonate both peers, so BB84
is only secure with authenticated classical messages. We use
**Wegman–Carter** authentication with information-theoretic security:

* Both peers hold an identical **pre-shared pool** (`internal/psk`), created once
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

## 4. Error correction

Cascade (Brassard–Salvail 1993), 8 passes, first block size `⌈0.73/Q⌉`, doubling
each pass up to `n/4`. Bob searches all wrong blocks in parallel, so a pass takes
about `log2(block)` round trips. Passes use a public permutation seed. In our
tests Cascade reveals about 1.2× the Shannon limit `n·h(Q)` at 5–10% error, and
more at 1% error. Every revealed bit is counted in `leak_EC`.

If Cascade leaves a difference, the key check (step 7) catches it with
probability `1 − ε_cor` and both sides discard the key.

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
  * `-fraction f`: attack only a share of photons.
  * `-tamper`: change one public message; detected only when authentication is on.

Tests measure all these rates (error 0.25, guess 0.75 and 0.854, Malus law,
loss, detection).

## 7. Trusted-relay network (`internal/network`)

Each link runs its own authenticated QKD exchange with one-time-pad messaging.
An end-to-end key is encrypted hop by hop. **Every relay sees the key**; the code
returns `SeenBy` to make this visible. Untrusted-relay designs (such as
measurement-device-independent QKD) are not simulated.

## 8. Robustness

* Messages are JSON lines, at most 64 MiB each; the reader never buffers more.
* Every read and write has a timeout (default 2 minutes) until the chat starts.
* Photon counts are limited (default 4M) before any memory is allocated.
* Parity requests are range-checked, and the number of parities is capped.
* A hello message carries the protocol version, authentication and cipher
  settings; mismatches abort with `ErrIncompatible` on both sides.
* Fuzz tests feed random bytes to both roles (`FuzzPeerInput`: no panics, no
  hangs over about 900k inputs).

## 9. Known limitations

These are real gaps. Please open issues or pull requests.

1. **Single-photon source only.** No weak coherent pulses, no photon-number
   splitting attack, no decoy states. A real system needs them.
2. **No side channels.** Detector blinding, timing attacks, and others are not
   modeled.
3. **Rounding of floating-point math.** The key length uses `float64`. A
   rigorous implementation would use interval arithmetic and round every term
   in the pessimistic direction. The error is far below one bit, and the
   result is rounded down to a whole byte, but it is not proven.
4. **Small-sample Cascade tuning is empirical.** The 8-pass setup came from
   simulations (zero failures in 1500 runs) and is not a theorem. The key check
   makes failures safe (key discarded), not impossible.
5. **The statistical bound assumes a fixed `Q_tol`.** The program does not adapt
   `Q_tol` to the channel.
6. **Timing.** Tag verification is constant-time, but the rest of the code is
   not written to be constant-time.
7. **No persistent identity beyond the pool.** There is no key rotation policy
   other than the automatic refilling.
8. **Trusted relays only.**
9. **Not audited.** Nobody outside this repository has reviewed this code.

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
