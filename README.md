# qp2p-go

Simulation of a P2P network using Quantum Key Distribution (QKD) over a quantum and a classical channel.

Two peers use the **BB84** protocol to agree on a secret 256-bit key, then use
that key to chat with encrypted messages (AES-256-GCM). The program can also
simulate a noisy channel and a spy ("Eve"), so you can see how BB84 detects
someone listening.

> This is a **simulation** for learning. The "photons" are numbers sent over a
> normal TCP connection, so a real attacker could simply read them. Do not use
> it to protect real secrets.

## Requirements

- [Go](https://go.dev/dl/) 1.23 or newer.

## Quick start

Run both peers in one process and see the result:

```sh
go run ./cmd/qkd demo
```

Try it with a noisy channel, or with a spy:

```sh
go run ./cmd/qkd demo -noise 0.03   # 3% of photons are flipped; errors get fixed
go run ./cmd/qkd demo -eve          # a spy measures every photon; the key is thrown away
```

## Chat between two terminals

Terminal 1 waits for a peer (this side plays **Bob**, who measures photons):

```sh
go run ./cmd/qkd listen
```

Terminal 2 connects (this side plays **Alice**, who sends photons):

```sh
go run ./cmd/qkd connect
```

When the key exchange is done, both terminals show a summary. Then you can type
messages. They are encrypted with the shared key. Type `/quit` to leave.

To use two different computers, start `listen` on one computer, then on the other run:

```sh
go run ./cmd/qkd connect -quantum 192.168.1.10:9000 -classical 192.168.1.10:9001
```

(Replace `192.168.1.10` with the first computer's IP address. Ports 9000 and 9001
must be open.)

### Flags

| Flag | Commands | Meaning |
| --- | --- | --- |
| `-quantum` | listen, connect | Address of the quantum channel (default `:9000` / `127.0.0.1:9000`) |
| `-classical` | listen, connect | Address of the classical channel (default `:9001` / `127.0.0.1:9001`) |
| `-photons` | connect, demo | How many photons Alice sends (default 4096) |
| `-noise` | connect, demo | Chance (0–1) that the channel flips a photon |
| `-eve` | connect, demo | Add a spy doing an intercept-resend attack |
| `-sample` | connect, demo | Share of bits used to check the error rate (default 0.25) |
| `-max-qber` | connect, demo | Highest accepted error rate (default 0.11) |
| `-timeout` | connect | How long to wait for the peer (default 30s) |
| `-show-key` | listen, connect | Print the key (for learning only) |
| `-v` / `-q` | all / listen, connect | More logs / fewer logs |

## How it works

Each peer opens two connections:

- **Quantum channel**: carries the simulated photons (Alice → Bob).
- **Classical channel**: carries normal public messages: the protocol steps and,
  later, the encrypted chat.

The key exchange has these steps:

1. **Send photons.** Alice picks a random bit and a random *basis* for each
   photon. There are two bases: `+` (0° = 0, 90° = 1) and `x` (45° = 0,
   135° = 1). She sends the photons.
2. **Measure.** Bob measures each photon in a random basis. If he picks the same
   basis as Alice, he gets her bit. If not, he gets a random bit.
3. **Sifting.** Bob tells Alice his bases (not his results) in public. Alice
   says which positions used the same basis. Both keep only those bits (about
   half).
4. **Error check.** They compare a random 25% of the kept bits in public and
   throw those away. The share of differences is the *error rate* (QBER). A
   spy who measures photons changes them, which causes about 25% errors. If the
   error rate is above 11%, they stop and throw everything away.
5. **Error correction (Cascade).** Some errors come from noise. Bob asks Alice
   for the parity (XOR) of groups of bits and uses binary search to find and fix
   his wrong bits.
6. **Check.** Alice sends a short hash of her bits. Bob checks that his bits
   give the same hash.
7. **Privacy amplification.** Every bit shown in public may help a spy. The
   program counts these bits, estimates how many truly secret bits are left,
   and compresses the bits into a 256-bit key with SHA-256. If fewer than 256
   secret bits are left, it stops and asks for more photons.

After this, chat messages are encrypted with **AES-256-GCM** using the key.
Each message has a counter, so changed, repeated or reordered messages are
rejected.

## Project layout

```
cmd/qkd/          command-line program (listen, connect, demo)
internal/qkd/     the protocol
  photon.go       photons, bases, measurement, channel noise and spy
  session.go      BB84 steps, privacy amplification, encrypted chat
  cascade.go      Cascade error correction
  wire.go         message format on the connections (JSON lines)
  net.go          opening the TCP connections
pkg/logger/       simple loggers
```

## Tests

```sh
go test ./...
go test -race ./...   # also checks for data races
```

## License

See [LICENSE](LICENSE).
