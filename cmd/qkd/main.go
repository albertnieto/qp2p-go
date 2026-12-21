// Command qkd runs a simulated BB84 quantum key distribution between peers.
//
// Run "qkd help" for the list of commands.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/albertnieto/qp2p-go/internal/network"
	"github.com/albertnieto/qp2p-go/pkg/logger"
	"github.com/albertnieto/qp2p-go/pkg/mdi"
	"github.com/albertnieto/qp2p-go/pkg/psk"
	"github.com/albertnieto/qp2p-go/pkg/qkd"
)

const usage = `qkd - simulated quantum key distribution (BB84) between peers

Usage:
  qkd psk -out FILE     create a pre-shared key pool (copy it to both peers over a trusted path)
  qkd listen  [flags]   wait for a peer (plays Bob, who measures photons)
  qkd connect [flags]   connect to a peer (plays Alice, who sends photons)
  qkd eve     [flags]   run an eavesdropper between the two peers
  qkd demo    [flags]   run Alice, Bob and optionally Eve in one process
  qkd network [flags]   run a demo network with trusted relays
  qkd plan    [flags]   suggest pulse count and block sizes for a link (decoy source)
  qkd mdi     [flags]   EXPERIMENTAL: expected key of a measurement-device-independent link

Run "qkd <command> -h" for the flags of a command.

Example (three terminals, same computer):
  qkd psk -out alice.psk && cp alice.psk bob.psk
  qkd listen  -psk bob.psk
  qkd connect -psk alice.psk
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		logger.Error.Println(err)
		os.Exit(1)
	}
}

// run executes one command. It never calls os.Exit so tests can use it.
func run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return errors.New("missing command")
	}
	rest := args[1:]
	switch args[0] {
	case "psk":
		return runPSK(rest, stdout)
	case "listen":
		return runListen(ctx, rest, stdin, stdout)
	case "connect":
		return runConnect(ctx, rest, stdin, stdout)
	case "eve":
		return runEve(ctx, rest, stdout)
	case "demo":
		return runDemo(rest, stdout)
	case "network":
		return runNetwork(rest, stdout)
	case "plan":
		return runPlan(rest, stdout)
	case "mdi":
		return runMDI(rest, stdout)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	fmt.Fprint(stdout, usage)
	return fmt.Errorf("unknown command %q", args[0])
}

func newFlagSet(name string, out io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(out)
	return fs
}

// --- shared flags ---

type common struct {
	quantum, classical string
	psk                string
	noAuth             bool
	cipher             string
	timeout            time.Duration
	verbose, quiet     bool
	showKey            bool
	security           qkd.SecurityParams
}

func (c *common) add(fs *flag.FlagSet, quantum, classical string) {
	fs.StringVar(&c.quantum, "quantum", quantum, "address of the quantum channel")
	fs.StringVar(&c.classical, "classical", classical, "address of the classical channel")
	fs.StringVar(&c.psk, "psk", "", "pre-shared key pool file (authenticates the classical channel)")
	fs.BoolVar(&c.noAuth, "insecure-no-auth", false, "turn authentication off (INSECURE: for tests only)")
	fs.StringVar(&c.cipher, "cipher", "aes", "message encryption: aes (AES-256-GCM) or otp (one-time pad)")
	fs.DurationVar(&c.timeout, "timeout", qkd.DefaultTimeout, "how long to wait for each protocol message")
	fs.BoolVar(&c.verbose, "v", false, "show debug logs")
	fs.BoolVar(&c.quiet, "q", false, "hide info logs")
	fs.BoolVar(&c.showKey, "show-key", false, "print the key (for learning only)")
	fs.Float64Var(&c.security.MaxQBER, "max-qber", 0, "highest accepted error rate (default 5% single, 11% decoy)")
	fs.Float64Var(&c.security.EpsSec, "eps-sec", qkd.DefaultEpsSec, "secrecy parameter ε_sec")
	fs.Float64Var(&c.security.EpsCor, "eps-cor", qkd.DefaultEpsCor, "correctness parameter ε_cor")
}

func (c *common) config() (qkd.Config, error) {
	logger.SetVerbose(c.verbose)
	logger.SetQuiet(c.quiet)
	cfg := qkd.Config{Security: c.security, Cipher: qkd.Cipher(c.cipher), Timeout: c.timeout, NoAuth: c.noAuth}
	switch {
	case c.noAuth:
		logger.Warning.Println("authentication is OFF: a man-in-the-middle on the classical channel can break this session")
	case c.psk == "":
		return cfg, errors.New("a pre-shared key pool is needed: create one with `qkd psk -out FILE` and pass it with -psk (or use -insecure-no-auth for tests)")
	default:
		pool, err := psk.Load(c.psk)
		if err != nil {
			return cfg, err
		}
		cfg.PSK = pool
	}
	return cfg, nil
}

func addFiber(fs *flag.FlagSet, cfg *qkd.Config) {
	fs.IntVar(&cfg.Photons, "photons", 0, "number of pulses to send (default 131072, or 4194304 for -source decoy)")
	addShared(fs, cfg)
	fs.Var(&muFlag{&cfg.Decoy}, "mu", "decoy intensities μ1,μ2,μ3 (default 0.5,0.1,0)")
	fs.Float64Var(&cfg.Channel.DistanceKm, "km", 0, "fiber length in km")
	fs.Float64Var(&cfg.Channel.AttenuationDBPerKm, "loss", 0.2, "fiber loss in dB per km")
	fs.Float64Var(&cfg.Channel.Noise, "noise", 0, "chance (0-1) that the fiber flips a photon")
}

// addShared adds the settings that both peers of a session have.
func addShared(fs *flag.FlagSet, cfg *qkd.Config) {
	fs.Float64Var(&cfg.TestBasisProb, "test-prob", 0, "chance of the test basis (default 0.3)")
	bound := (*string)(&cfg.Bound)
	fs.StringVar(bound, "bound", "conservative", "decoy key length bound: conservative, sharp (tighter sampling bound) or paper (Lim et al. exactly)")
	fs.IntVar(&cfg.KeyBlock, "key-block", 0, "number of key-basis detections analysed (n_X; default 200000 for decoy, 0 = all for single)")
	fs.IntVar(&cfg.TestBlock, "test-block", 0, "number of test-basis detections analysed (n_Z; default 40000 for decoy, 0 = all for single)")
	fs.IntVar(&cfg.MaxPhotons, "max-photons", 0, "most pulses accepted in one session (default 33554432)")
	src := (*string)(&cfg.Source)
	fs.StringVar(src, "source", "single", "light source: single (ideal single photons) or decoy (weak laser with decoy states)")
	fs.Var(&fixedFlag{cfg}, "fixed", "fixed-length mode: settings as printed by `qkd plan` (both peers the same)")
}

// fixedFlag parses the fixed-length settings.
type fixedFlag struct{ cfg *qkd.Config }

func (f *fixedFlag) String() string {
	if f.cfg == nil || f.cfg.Fixed == nil {
		return ""
	}
	return f.cfg.Fixed.String()
}

func (f *fixedFlag) Set(s string) (err error) {
	f.cfg.Fixed, err = qkd.ParseFixed(s)
	return err
}

func addDetector(fs *flag.FlagSet, cfg *qkd.Config) {
	fs.Float64Var(&cfg.Detector.Efficiency, "efficiency", 1, "detector efficiency (0-1)")
	fs.Float64Var(&cfg.Detector.DarkCount, "dark", 0, "dark count probability per time slot")
	fs.Float64Var(&cfg.Detector.BasisMismatch, "basis-mismatch", 0, "make the detector favor one basis by this share (a flaw the monitor should catch)")
}

func addEve(fs *flag.FlagSet, cfg *qkd.EveConfig) {
	attack := (*string)(&cfg.Attack)
	fs.StringVar(attack, "attack", "intercept", "attack: none, intercept, breidbart or pns (photon-number splitting, needs -source decoy)")
	fs.Float64Var(&cfg.Fraction, "fraction", 1, "share of photons Eve attacks (0-1)")
	fs.BoolVar(&cfg.Tamper, "tamper", false, "also change one public message (shows why authentication is needed)")
}

// --- commands ---

func runPSK(args []string, stdout io.Writer) error {
	fs := newFlagSet("psk", stdout)
	out := fs.String("out", "", "file to write (required)")
	size := fs.Int("size", 4096, "pool size in bytes (each key exchange uses 48 and refills 48)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("-out is required")
	}
	if _, err := os.Stat(*out); err == nil {
		return fmt.Errorf("%s already exists (refusing to overwrite a key file)", *out)
	}
	pool, err := psk.Generate(*size)
	if err != nil {
		return err
	}
	if err := pool.SaveAs(*out); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Created pool %s (%d bytes) in %s.\nCopy it to the other peer over a trusted path (USB stick, in person). Keep it secret.\n", pool.ID(), *size, *out)
	return nil
}

func runListen(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := newFlagSet("listen", stdout)
	var c common
	c.add(fs, ":9000", ":9001")
	var cfg qkd.Config
	addShared(fs, &cfg)
	addDetector(fs, &cfg)
	if err := fs.Parse(args); err != nil {
		return err
	}
	base, err := c.config()
	if err != nil {
		return err
	}
	cfg.Security, cfg.Cipher, cfg.Timeout, cfg.NoAuth, cfg.PSK = base.Security, base.Cipher, base.Timeout, base.NoAuth, base.PSK

	ln, err := qkd.Listen(c.quantum, c.classical)
	if err != nil {
		return err
	}
	defer ln.Close()
	logger.Info.Printf("waiting for a peer (quantum %s, classical %s)", ln.QuantumAddr(), ln.ClassicalAddr())
	q, cl, err := ln.Accept(ctx)
	if err != nil {
		return err
	}
	ln.Close()
	sess, err := qkd.Accept(q, cl, cfg)
	if err != nil {
		closeBoth(q, cl)
		return err
	}
	defer sess.Close()
	printStats(stdout, sess, c.showKey)
	return chat(ctx, sess, stdin, stdout)
}

func runConnect(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := newFlagSet("connect", stdout)
	var c common
	c.add(fs, "127.0.0.1:9000", "127.0.0.1:9001")
	var cfg qkd.Config
	addFiber(fs, &cfg)
	wait := fs.Duration("wait", 30*time.Second, "how long to wait for the peer to appear")
	if err := fs.Parse(args); err != nil {
		return err
	}
	base, err := c.config()
	if err != nil {
		return err
	}
	cfg.Security, cfg.Cipher, cfg.Timeout, cfg.NoAuth, cfg.PSK = base.Security, base.Cipher, base.Timeout, base.NoAuth, base.PSK

	dctx, cancel := context.WithTimeout(ctx, *wait)
	q, cl, err := qkd.Dial(dctx, c.quantum, c.classical)
	cancel()
	if err != nil {
		return err
	}
	sess, err := qkd.Initiate(q, cl, cfg)
	if err != nil {
		closeBoth(q, cl)
		return err
	}
	defer sess.Close()
	printStats(stdout, sess, c.showKey)
	return chat(ctx, sess, stdin, stdout)
}

func runEve(ctx context.Context, args []string, stdout io.Writer) error {
	fs := newFlagSet("eve", stdout)
	listenQ := fs.String("listen-quantum", ":9000", "where Alice connects (quantum)")
	listenC := fs.String("listen-classical", ":9001", "where Alice connects (classical)")
	toQ := fs.String("to-quantum", "127.0.0.1:9100", "Bob's quantum address")
	toC := fs.String("to-classical", "127.0.0.1:9101", "Bob's classical address")
	verbose := fs.Bool("v", false, "show debug logs")
	var ec qkd.EveConfig
	addEve(fs, &ec)
	if err := fs.Parse(args); err != nil {
		return err
	}
	logger.SetVerbose(*verbose)
	eve, err := qkd.NewEve(ec)
	if err != nil {
		return err
	}
	ln, err := qkd.Listen(*listenQ, *listenC)
	if err != nil {
		return err
	}
	defer ln.Close()
	logger.Info.Printf("[Eve] waiting for Alice on %s / %s, forwarding to Bob at %s / %s", ln.QuantumAddr(), ln.ClassicalAddr(), *toQ, *toC)
	aq, ac, err := ln.Accept(ctx)
	if err != nil {
		return err
	}
	bq, bc, err := qkd.Dial(ctx, *toQ, *toC)
	if err != nil {
		closeBoth(aq, ac)
		return err
	}
	err = eve.Relay(aq, ac, bq, bc)
	printEve(stdout, eve.Stats())
	return err
}

func runDemo(args []string, stdout io.Writer) error {
	fs := newFlagSet("demo", stdout)
	var c common
	var cfg qkd.Config
	var ec qkd.EveConfig
	addFiber(fs, &cfg)
	addDetector(fs, &cfg)
	addEve(fs, &ec)
	withEve := fs.Bool("eve", false, "put an eavesdropper on the quantum channel")
	fs.StringVar(&c.cipher, "cipher", "aes", "message encryption: aes or otp")
	fs.BoolVar(&c.noAuth, "insecure-no-auth", false, "turn authentication off (INSECURE)")
	fs.BoolVar(&c.verbose, "v", false, "show debug logs")
	fs.BoolVar(&c.quiet, "q", false, "hide info logs")
	fs.Float64Var(&c.security.MaxQBER, "max-qber", 0, "highest accepted error rate (default 5% single, 11% decoy)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	logger.SetVerbose(c.verbose)
	logger.SetQuiet(c.quiet)
	cfg.Security, cfg.Cipher, cfg.NoAuth = c.security, qkd.Cipher(c.cipher), c.noAuth
	alice, bob := cfg, cfg
	alice.Detector = qkd.DetectorOptions{}
	bob.Channel, bob.Photons = qkd.ChannelOptions{}, 0
	if !c.noAuth {
		pool, err := psk.Generate(1024)
		if err != nil {
			return err
		}
		alice.PSK, bob.PSK = pool, pool.Clone()
	}
	var ecp *qkd.EveConfig
	if *withEve || ec.Tamper {
		ecp = &ec
	}
	return demo(stdout, alice, bob, ecp)
}

func demo(stdout io.Writer, alice, bob qkd.Config, ec *qkd.EveConfig) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	bobLn, err := qkd.Listen("127.0.0.1:0", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer bobLn.Close()
	target := bobLn
	var eve *qkd.Eve
	if ec != nil {
		if eve, err = qkd.NewEve(*ec); err != nil {
			return err
		}
		eveLn, err := qkd.Listen("127.0.0.1:0", "127.0.0.1:0")
		if err != nil {
			return err
		}
		defer eveLn.Close()
		target = eveLn
		go func() {
			aq, ac, err := eveLn.Accept(ctx)
			if err != nil {
				return
			}
			bq, bc, err := qkd.Dial(ctx, bobLn.QuantumAddr().String(), bobLn.ClassicalAddr().String())
			if err != nil {
				closeBoth(aq, ac)
				return
			}
			eve.Relay(aq, ac, bq, bc)
		}()
	}
	type res struct {
		s   *qkd.Session
		err error
	}
	bobCh := make(chan res, 1)
	go func() {
		q, c, err := bobLn.Accept(ctx)
		if err != nil {
			bobCh <- res{nil, err}
			return
		}
		s, err := qkd.Accept(q, c, bob)
		if err != nil {
			closeBoth(q, c)
		}
		bobCh <- res{s, err}
	}()
	q, c, err := qkd.Dial(ctx, target.QuantumAddr().String(), target.ClassicalAddr().String())
	if err != nil {
		return err
	}
	as, aerr := qkd.Initiate(q, c, alice)
	if aerr != nil {
		closeBoth(q, c)
	}
	br := <-bobCh
	if eve != nil {
		defer printEve(stdout, eve.Stats())
	}
	if aerr != nil || br.err != nil {
		fmt.Fprintln(stdout)
		switch {
		case errors.Is(aerr, qkd.ErrEavesdropperDetected):
			fmt.Fprintln(stdout, "RESULT: the error rate was above the tolerance, so Alice and Bob threw the key away.")
			fmt.Fprintln(stdout, "        This is how BB84 detects a spy on the quantum channel.")
		case errors.Is(aerr, qkd.ErrAuthFailed) || errors.Is(br.err, qkd.ErrAuthFailed):
			fmt.Fprintln(stdout, "RESULT: authentication failed, so Alice and Bob threw the key away.")
			fmt.Fprintln(stdout, "        Someone changed the public messages.")
		default:
			return errors.Join(aerr, br.err)
		}
		return nil
	}
	defer as.Close()
	defer br.s.Close()
	fmt.Fprintln(stdout)
	printStats(stdout, as, true)
	printStats(stdout, br.s, false)
	same := bytes.Equal(as.Key(), br.s.Key())
	fmt.Fprintf(stdout, "Alice and Bob have the same key: %v\n", same)
	if !same {
		return errors.New("keys differ")
	}
	const text = "Hello Bob, this message is protected by our quantum key!"
	errc := make(chan error, 1)
	go func() { errc <- as.Send([]byte(text)) }()
	got, err := br.s.Receive()
	if err != nil {
		return err
	}
	if err := <-errc; err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Alice sent an encrypted message (%s). Bob decrypted: %q\n", as.Cipher, got)
	return nil
}

func runNetwork(args []string, stdout io.Writer) error {
	fs := newFlagSet("network", stdout)
	km := fs.Float64("km", 10, "length of every fiber link in km")
	noise := fs.Float64("noise", 0.01, "fiber noise")
	size := fs.Int("size", 32, "end-to-end key size in bytes")
	quiet := fs.Bool("q", true, "hide protocol logs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	logger.SetQuiet(*quiet)
	n := network.New()
	defer n.Close()
	cfg := network.LinkConfig{Channel: qkd.ChannelOptions{DistanceKm: *km, AttenuationDBPerKm: 0.2, Noise: *noise}, Photons: 1 << 18}
	fmt.Fprintln(stdout, "Building the network: alice - relay1 - relay2 - bob, and relay1 - carol")
	for _, e := range [][2]string{{"alice", "relay1"}, {"relay1", "relay2"}, {"relay2", "bob"}, {"relay1", "carol"}} {
		st, err := n.AddLink(e[0], e[1], cfg)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "  link %-6s - %-6s  error rate %.2f%%, %d secret bits\n", e[0], e[1], 100*st.QBER, st.SecretBits)
	}
	for _, p := range [][2]string{{"alice", "bob"}, {"carol", "bob"}} {
		d, err := n.DistributeKey(p[0], p[1], *size)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "\nKey %s -> %s over %s\n  key: %s\n  seen in clear text by relays: %v\n",
			p[0], p[1], strings.Join(d.Path, " -> "), hex.EncodeToString(d.Key), d.SeenBy)
	}
	fmt.Fprintln(stdout, "\nNote: with trusted relays, every relay on the path knows the key.")
	return nil
}

// runPlan suggests settings for a decoy-state link.
func runPlan(args []string, stdout io.Writer) error {
	fs := newFlagSet("plan", stdout)
	var in qkd.PlanInput
	fs.Float64Var(&in.Channel.DistanceKm, "km", 10, "fiber length in km")
	fs.Float64Var(&in.Channel.AttenuationDBPerKm, "loss", 0.2, "fiber loss in dB per km")
	fs.Float64Var(&in.Channel.Noise, "noise", 0.01, "chance (0-1) that the fiber flips a photon")
	fs.Float64Var(&in.Detector.Efficiency, "efficiency", 1, "detector efficiency (0-1)")
	fs.Float64Var(&in.Detector.DarkCount, "dark", 0, "dark count probability per time slot")
	bound := (*string)(&in.Bound)
	fs.StringVar(bound, "bound", "conservative", "conservative, sharp or paper")
	fs.IntVar(&in.MaxPulses, "max-pulses", 0, "most pulses to consider (default 33554432)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	r, err := qkd.Plan(in)
	if err != nil {
		return err
	}
	bf := ""
	if in.Bound != "" && in.Bound != qkd.BoundConservative {
		bf = " -bound " + string(in.Bound)
	}
	fmt.Fprintf(stdout, "Suggested settings for %.0f km (expected values; real runs vary):\n", in.Channel.DistanceKm)
	fmt.Fprintf(stdout, "  connect/demo: -source decoy -photons %d -test-prob %g -key-block %d -test-block %d -mu %g,%g,%g%s\n",
		r.Photons, r.TestBasisProb, r.KeyBlock, r.TestBlock, r.Decoy.Mu[0], r.Decoy.Mu[1], r.Decoy.Mu[2], bf)
	fmt.Fprintf(stdout, "  listen:       -source decoy -test-prob %g -max-photons %d -key-block %d -test-block %d%s\n",
		r.TestBasisProb, r.Photons, r.KeyBlock, r.TestBlock, bf)
	fmt.Fprintf(stdout, "  expected secret key: about %d bits, phase error bound %.1f%%\n", r.ExpectedSecretBits, 100*r.ExpectedPhaseBound)
	if r.Fixed != nil {
		fmt.Fprintf(stdout, "  fixed-length mode: add to both peers\n    -fixed %s\n  for a key of exactly %d bits, or no key if a threshold is missed\n",
			r.Fixed, r.FixedSecretBits)
	}
	return nil
}

// runMDI prints what the experimental MDI-QKD estimate gives for the expected
// counts of a long run with a toy model of an honest relay.
func runMDI(args []string, stdout io.Writer) error {
	fs := newFlagSet("mdi", stdout)
	p := mdi.DefaultParams()
	pulses := fs.Float64("pulses", 1e12, "number of pulse pairs sent")
	fs.Float64Var(&p.EtaA, "eta", 0.3, "transmittance from each sender to the relay (0-1)")
	fs.Float64Var(&p.ZProb, "z-prob", p.ZProb, "chance that a sender uses the key basis")
	eff := fs.Float64("efficiency", 0.8, "relay detector efficiency (0-1)")
	dark := fs.Float64("dark", 1e-6, "dark count probability per detector")
	ed := fs.Float64("misalign", 0.015, "error rate of single-photon pairs from misalignment")
	if err := fs.Parse(args); err != nil {
		return err
	}
	p.EtaB = p.EtaA
	if !(*pulses >= 1 && *pulses <= 1e15) {
		return fmt.Errorf("pulses must be between 1 and 1e15")
	}
	p.Pulses = int(*pulses)
	c, err := mdi.Expected(p, mdi.HonestModel(*eff, *dark, *ed))
	if err != nil {
		return err
	}
	if c.N[mdi.Z][0][0] < 2 {
		return fmt.Errorf("almost no successes: raise pulses or eta")
	}
	r, err := mdi.Estimate(c, p, mdi.DefaultSecurity(), c.N[mdi.Z][0][0]/2)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "EXPERIMENTAL: expected counts, toy relay model, own derivation, no outside review.")
	fmt.Fprintf(stdout, "  intensities %v, probabilities %v\n", p.Decoy.Mu, p.Decoy.Probs())
	if r.Phase.Lo != nil {
		fmt.Fprintf(stdout, "  phase error bound (<=):  %.2f%%\n", 100*r.Phase.HiFloat())
	}
	if !r.OK {
		fmt.Fprintf(stdout, "  no key: %s\n", r.Why)
		return nil
	}
	fmt.Fprintf(stdout, "  certified secret key:    %d bits\n", r.KeyBits)
	return nil
}

// --- output helpers ---

func closeBoth(a, b net.Conn) {
	a.Close()
	b.Close()
}

func printStats(w io.Writer, s *qkd.Session, showKey bool) {
	st := s.Stats
	fmt.Fprintf(w, "=== %s: quantum key exchange finished ===\n", s.Role)
	fmt.Fprintf(w, "  Pulses sent:                %d\n", st.Photons)
	fmt.Fprintf(w, "  Detected by Bob:            %d\n", st.Detected)
	fmt.Fprintf(w, "  Raw key bits (n):           %d\n", st.RawKeyBits)
	fmt.Fprintf(w, "  Test bits (k):              %d (%d errors, error rate %.2f%%)\n", st.TestBits, st.TestErrors, 100*st.QBER)
	if st.Source == qkd.SourceDecoy {
		fmt.Fprintf(w, "  Light source:               weak laser with decoy states\n")
		fmt.Fprintf(w, "  Single-photon events (≥):   %.0f of %d key bits\n", st.SingleBound, st.RawKeyBits)
		fmt.Fprintf(w, "  Phase error bound (≤):      %.2f%%\n", 100*st.PhaseErrBound)
	} else {
		fmt.Fprintf(w, "  Statistical margin (μ):     %.2f%%\n", 100*st.Margin)
	}
	if s.Role == qkd.RoleBob {
		fmt.Fprintf(w, "  Bits fixed by Cascade:      %d\n", st.Corrected)
	}
	fmt.Fprintf(w, "  Parity bits revealed:       %d (limit fixed in advance: %d)\n", st.LeakEC, st.LeakBudget)
	fmt.Fprintf(w, "  Key check hash bits:        %d\n", st.VerifyBits)
	fmt.Fprintf(w, "  Secret key length (ℓ):      %d bits\n", st.SecretBits)
	if st.Authenticated {
		fmt.Fprintf(w, "  Used to refill PSK pool:    %d bytes\n", st.PSKUsed)
	} else {
		fmt.Fprintln(w, "  Authentication:             OFF (insecure)")
	}
	fmt.Fprintf(w, "  Key for messages:           %d bytes (%s)\n", st.KeyBytes, s.Cipher)
	if showKey {
		k := s.Key()
		more := ""
		if len(k) > 16 {
			k, more = k[:16], fmt.Sprintf("... (%d more bytes)", len(k)-16)
		}
		fmt.Fprintf(w, "  Key (start):                %s%s\n", hex.EncodeToString(k), more)
	}
	fmt.Fprintln(w)
}

func printEve(w io.Writer, st qkd.EveStats) {
	fmt.Fprintf(w, "=== Eve ===\n  Photons seen: %d, attacked: %d\n", st.Photons, st.Attacked)
	if st.TestBitsAttacked > 0 {
		fmt.Fprintf(w, "  Of the revealed test bits she had attacked: guessed %d of %d (%.1f%%)\n",
			st.TestBitsGuessed, st.TestBitsAttacked, 100*float64(st.TestBitsGuessed)/float64(st.TestBitsAttacked))
	}
	if st.KeyBitsAttacked > 0 {
		fmt.Fprintf(w, "  Sifted key-basis slots whose photon she held: %d\n", st.KeyBitsAttacked)
	}
	if st.Tampered {
		fmt.Fprintln(w, "  She changed one public message.")
	}
	fmt.Fprintln(w)
}

// chat reads lines from stdin and sends them; received messages are printed.
// It ends on /quit, end of input, or when the peer leaves.
func chat(ctx context.Context, s *qkd.Session, stdin io.Reader, stdout io.Writer) error {
	fmt.Fprintln(stdout, "Secure chat ready. Type a message and press Enter. Type /quit to leave.")
	recvErr := make(chan error, 1)
	recvDone := make(chan struct{})
	go func() {
		defer close(recvDone)
		for {
			msg, err := s.Receive()
			if err != nil {
				recvErr <- err
				return
			}
			fmt.Fprintf(stdout, "peer> %s\n", msg)
		}
	}()
	// Before returning, close the session (this unblocks Receive) and wait
	// for the receiving goroutine, so nothing writes to stdout afterwards.
	defer func() {
		s.Close()
		<-recvDone
	}()
	lines := make(chan string)
	go func() {
		sc := bufio.NewScanner(stdin)
		sc.Buffer(nil, qkd.MaxChatMessage)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-recvErr:
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) {
				fmt.Fprintln(stdout, "The peer left the chat.")
				return nil
			}
			return err
		case line, ok := <-lines:
			if !ok {
				return nil
			}
			if line = strings.TrimSpace(line); line == "" {
				continue
			}
			if line == "/quit" {
				return nil
			}
			if err := s.Send([]byte(line)); err != nil {
				return err
			}
		}
	}
}

// muFlag parses -mu "0.5,0.1,0" into the decoy intensities.
type muFlag struct{ d *qkd.DecoyParams }

func (m muFlag) String() string { return "" }
func (m muFlag) Set(v string) error {
	parts := strings.Split(v, ",")
	if len(parts) != 3 {
		return errors.New("expected three comma-separated numbers")
	}
	for i, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil {
			return err
		}
		m.d.Mu[i] = f
	}
	if m.d.P == ([3]float64{}) {
		m.d.P = qkd.DefaultDecoyParams().P
	}
	return nil
}
