# qp2p-go

A simulation of **Quantum Key Distribution (QKD)** between peers, written in Go.
Two peers use the **BB84** protocol over a simulated quantum channel and a
classical channel to agree on a secret key. Then they chat with messages
encrypted by that key.

The project follows the security accounting of real QKD (finite-key analysis,
universal hashing, authenticated classical channel). You can also add noise,
fiber loss and an eavesdropper to see how the protocol reacts.

> This is a **simulation for learning and research**. The "photons" are numbers
> sent over TCP, so a real attacker could read them. Do not use it to protect
> real secrets. See [DESIGN.md](DESIGN.md) for exactly what is and is not
> modeled, the formulas, the references and the known limitations.

## Requirements

[Go](https://go.dev/dl/) 1.23 or newer.

## Quick start

Run Alice and Bob in one process:

```sh
go run ./cmd/qkd demo
```

Add noise, a long fiber, or a spy:

```sh
go run ./cmd/qkd demo -noise 0.02 -km 10 -photons 262144   # errors get fixed
go run ./cmd/qkd demo -eve                                 # the spy is detected, key discarded
go run ./cmd/qkd demo -eve -attack breidbart               # a smarter spy, also detected
go run ./cmd/qkd demo -eve -attack none -tamper            # spy changes a public message: caught by authentication
go run ./cmd/qkd demo -cipher otp                          # one-time-pad messages
```

A network with trusted relays (`alice - relay1 - relay2 - bob`):

```sh
go run ./cmd/qkd network
```

## Two programs, real TCP

Both peers need the same **pre-shared key file**. It authenticates the public
messages (without it, a man in the middle could impersonate both peers). Create
it once and copy it to the other peer over a trusted path (USB stick, in person):

```sh
go run ./cmd/qkd psk -out alice.psk
cp alice.psk bob.psk
```

Terminal 1 waits for a peer (plays **Bob**, who measures photons):

```sh
go run ./cmd/qkd listen -psk bob.psk
```

Terminal 2 connects (plays **Alice**, who sends photons):

```sh
go run ./cmd/qkd connect -psk alice.psk -noise 0.01
```

Then type messages in either terminal; `/quit` leaves. Each successful key
exchange refills the key file, so it does not run out.

To put an **eavesdropper** between them, start Bob on other ports and run Eve:

```sh
go run ./cmd/qkd listen  -psk bob.psk -quantum :9100 -classical :9101
go run ./cmd/qkd eve     -attack intercept            # listens on :9000/:9001, forwards to :9100/:9101
go run ./cmd/qkd connect -psk alice.psk
```

For two computers, use `-quantum host:port -classical host:port` on `connect`.
`-insecure-no-auth` skips the key file; use it only for experiments.

## Commands and flags

Run `go run ./cmd/qkd <command> -h` for all flags. The main ones:

| Flag | Commands | Meaning |
| --- | --- | --- |
| `-psk FILE` | listen, connect | pre-shared key pool |
| `-source single\|decoy` | connect, listen, demo | ideal single photons, or weak laser with decoy states (default single) |
| `-photons N` | connect, demo | pulses Alice sends (default 131072; 4194304 for decoy) |
| `-km`, `-loss` | connect, demo | fiber length and loss (dB/km, default 0.2) |
| `-noise P` | connect, demo | chance the fiber flips a photon |
| `-efficiency`, `-dark` | listen, demo | detector efficiency and dark counts |
| `-basis-mismatch P` | listen, demo | make the detector favor one basis (the monitor should catch it) |
| `-bound conservative\|sharp\|paper`, `-key-block`, `-test-block` | connect, listen, demo | decoy key length bound and the fixed sample sizes n_X, n_Z |
| `-fixed ...` | connect, listen, demo | fixed-length mode, with the settings `qkd plan` prints |
| `-max-qber`, `-eps-sec`, `-eps-cor` | listen, connect | security parameters (defaults 5% single / 11% decoy, 1e-10, 1e-15) |
| `-cipher aes\|otp` | listen, connect, demo | message encryption |
| `-attack`, `-fraction`, `-tamper` | eve, demo | spy behavior |

## Fixed key length

By default the key length depends on what was measured. Security proofs for that
case need extra arguments. With `-fixed` the length is agreed before the run:
you get exactly that many bits, or no key. `qkd plan` prints the settings. Give
the same ones to both peers. See DESIGN.md §1.

## Weak laser and the photon-number-splitting attack

A real laser sometimes sends two photons in one pulse. A spy can keep one and
learn the bit without causing any error. With `-source decoy`, Alice sends
pulses with three random brightness levels and Bob's detection rates per level
show how many detections could come from single photons. Only those are used
for the key.

```sh
go run ./cmd/qkd demo -source decoy -km 10 -noise 0.01          # works, shows the bounds
go run ./cmd/qkd demo -source decoy -km 10 -eve -attack pns     # the spy causes no errors, but no key is made
```

`-bound paper` uses the formulas of the paper exactly; the default is a more
conservative variant. `THREAT_MODEL.md` lists every assumption and which test
covers it.

Run `qkd plan -km 25 -efficiency 0.5` to get suggested `-photons`, `-test-prob`,
`-key-block`, `-test-block` and `-mu` for a link (both peers should use the same
`-test-prob`; the receiver needs `-max-photons` at least as large as `-photons`).

Decoy mode needs millions of pulses per session (about 4 million by default)
and gives no key at long distances. The analysis includes my own conservative
changes to the paper's bound (see DESIGN.md §3b), and the code has not been
reviewed by anyone else.

## How it works (short version)

1. Alice sends photons, each with a random bit in a random basis.
2. Bob measures each in a random basis. Same basis → same bit; different basis →
   random bit.
3. They reveal their bases in public and keep the bits where the bases matched.
   Bits from one basis make the key, bits from the other basis are used as a test.
4. They compare all test bits in public. If more than 5% differ (a spy
   disturbs photons and causes about 25%), they stop.
5. Cascade error correction fixes the remaining differences; a universal hash
   confirms both keys match.
6. Privacy amplification (random Toeplitz hash) removes everything a spy could
   know. The key length comes from the finite-key formula of Tomamichel et al.
   (2012).
7. Both peers tag the whole public conversation with Wegman–Carter
   authentication, using the pre-shared key.

Details and formulas: [DESIGN.md](DESIGN.md).

## Use as a Go library

```go
import (
    "github.com/albertnieto/qp2p-go/pkg/psk"
    "github.com/albertnieto/qp2p-go/pkg/qkd"
)
```

`qkd.Initiate` (Alice) and `qkd.Accept` (Bob) take two connections (quantum and
classical) and a `qkd.Config`, run the whole protocol and return a `*qkd.Session`
with `Key()`, `Stats`, and encrypted `Send` / `Receive`. See the runnable
examples in `pkg/qkd/example_test.go` and the package documentation
(`go doc ./pkg/qkd`). `qkd.Plan` suggests settings for a decoy-state link.

## The Rust core

The BB84 core now also exists as a Rust library,
[qkd-rust](https://github.com/albertnieto/qkd-rust). The package `pkg/qkdrs`
runs a key exchange with it (build tag `qkdrust`; see
[pkg/qkdrs/doc.go](pkg/qkdrs/doc.go) for the build steps). The `qkd` command
still uses the Go code in `pkg/qkd`.

## MDI-QKD (experimental)

`go run ./cmd/qkd mdi -pulses 1e12` prints the expected result. `pkg/mdi` is a model of measurement-device-independent QKD, where an untrusted relay does the measurement. It has a simulation and a key-length estimate that I derived myself. It has no network protocol and makes no real key. The estimate is safe in the tests (never too optimistic, and noisy or cheating relays get no key). With the default intensities and exact expected counts it certifies a key at about 3e11 pulses or more (5.7 Mbit at 1e12 pulses, 30% transmittance per arm). The honest-relay model is a toy, the Bell states are merged into one stream, and nobody outside has reviewed the derivation. Treat it as research code.

## Project layout

```
cmd/qkd/            command-line program
pkg/qkd/            protocol (photons, sessions, Cascade, finite-key bound, Eve, planner)
pkg/psk/            pre-shared key pool
pkg/mdi/            experimental MDI-QKD model and key estimate
pkg/logger/         loggers
internal/uhash/     Toeplitz hashing and polynomial (Wegman–Carter) tags
internal/otp/       one-time-pad messaging
internal/ival/      interval arithmetic
internal/network/   trusted-relay network
internal/bitutil/   bit packing
tools/refcheck.py   independent reference for the key-length formulas
```

## Tests

```sh
go test ./...
go test -race ./...
go test -run=^$ -fuzz=FuzzPeerInput -fuzztime=30s ./pkg/qkd/
```

The tests check, among others: the Malus law and attack error rates, the key
length formula against an independent calculation, the Toeplitz hash against its
definition and its collision probability, detection of eavesdroppers and of
tampering, and fuzzing of the protocol input.

## Contributing

Reviews from people who know QKD are especially welcome; see the list of known
limitations in [DESIGN.md](DESIGN.md#9-known-limitations).

## License

See [LICENSE](LICENSE).
