// Command qkd runs a simulated Quantum Key Distribution (BB84) session between
// two peers and then lets them chat with messages encrypted by the shared key.
//
// Usage:
//
//	qkd listen  [flags]   wait for a peer (plays Bob, who measures photons)
//	qkd connect [flags]   connect to a peer (plays Alice, who sends photons)
//	qkd demo    [flags]   run both peers in one process and print the result
package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/albertnieto/qp2p-go/internal/qkd"
	"github.com/albertnieto/qp2p-go/pkg/logger"
)

const usage = `qkd - simulated quantum key distribution (BB84) between two peers

Usage:
  qkd listen  [flags]   wait for a peer to connect (this side plays Bob)
  qkd connect [flags]   connect to a waiting peer (this side plays Alice)
  qkd demo    [flags]   run both peers in this process and show the result

Run "qkd <command> -h" to see the flags of a command.

Example (two terminals on the same computer):
  qkd listen
  qkd connect
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var err error
	switch os.Args[1] {
	case "listen":
		err = runListen(ctx, os.Args[2:])
	case "connect":
		err = runConnect(ctx, os.Args[2:])
	case "demo":
		err = runDemo(os.Args[2:])
	case "-h", "--help", "help":
		fmt.Print(usage)
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil {
		logger.Error.Println(err)
		os.Exit(1)
	}
}

type commonFlags struct {
	quantum   string
	classical string
	verbose   bool
	quiet     bool
	showKey   bool
}

func addCommon(fs *flag.FlagSet, c *commonFlags, quantumDefault, classicalDefault string) {
	fs.StringVar(&c.quantum, "quantum", quantumDefault, "address of the quantum channel")
	fs.StringVar(&c.classical, "classical", classicalDefault, "address of the classical channel")
	fs.BoolVar(&c.verbose, "v", false, "show debug logs")
	fs.BoolVar(&c.quiet, "q", false, "hide info logs")
	fs.BoolVar(&c.showKey, "show-key", false, "print the shared key (for learning only; never do this with real keys)")
}

func (c commonFlags) applyLogging() {
	logger.SetVerbose(c.verbose)
	logger.SetQuiet(c.quiet)
}

func addAliceFlags(fs *flag.FlagSet, cfg *qkd.Config) {
	fs.IntVar(&cfg.Photons, "photons", qkd.DefaultPhotons, "number of photons to send")
	fs.Float64Var(&cfg.SampleFraction, "sample", qkd.DefaultSampleFraction, "share of sifted bits used to check the error rate")
	fs.Float64Var(&cfg.MaxQBER, "max-qber", qkd.DefaultMaxQBER, "highest accepted error rate")
	fs.Float64Var(&cfg.Channel.Noise, "noise", 0, "chance (0-1) that the channel flips a photon")
	fs.BoolVar(&cfg.Channel.Eavesdropper, "eve", false, "simulate a spy (intercept-resend attack) on the quantum channel")
}

func runListen(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("listen", flag.ExitOnError)
	var c commonFlags
	addCommon(fs, &c, ":9000", ":9001")
	fs.Parse(args)
	c.applyLogging()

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
	ln.Close() // only one peer per session
	sess, err := qkd.Accept(q, cl)
	if err != nil {
		q.Close()
		cl.Close()
		return err
	}
	defer sess.Close()
	printStats(sess, c.showKey)
	return chat(ctx, sess)
}

func runConnect(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("connect", flag.ExitOnError)
	var c commonFlags
	var cfg qkd.Config
	addCommon(fs, &c, "127.0.0.1:9000", "127.0.0.1:9001")
	addAliceFlags(fs, &cfg)
	timeout := fs.Duration("timeout", 30*time.Second, "how long to wait for the peer")
	fs.Parse(args)
	c.applyLogging()

	dctx, cancel := context.WithTimeout(ctx, *timeout)
	q, cl, err := qkd.Dial(dctx, c.quantum, c.classical)
	cancel()
	if err != nil {
		return err
	}
	sess, err := qkd.Initiate(q, cl, cfg)
	if err != nil {
		q.Close()
		cl.Close()
		return err
	}
	defer sess.Close()
	printStats(sess, c.showKey)
	return chat(ctx, sess)
}

func runDemo(args []string) error {
	fs := flag.NewFlagSet("demo", flag.ExitOnError)
	var cfg qkd.Config
	addAliceFlags(fs, &cfg)
	verbose := fs.Bool("v", false, "show debug logs")
	fs.Parse(args)
	logger.SetVerbose(*verbose)

	ln, err := qkd.Listen("127.0.0.1:0", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()

	type bobResult struct {
		sess *qkd.Session
		err  error
	}
	bobCh := make(chan bobResult, 1)
	go func() {
		q, c, err := ln.Accept(context.Background())
		if err != nil {
			bobCh <- bobResult{nil, err}
			return
		}
		s, err := qkd.Accept(q, c)
		if err != nil {
			q.Close()
			c.Close()
		}
		bobCh <- bobResult{s, err}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	q, c, err := qkd.Dial(ctx, ln.QuantumAddr().String(), ln.ClassicalAddr().String())
	if err != nil {
		return err
	}
	alice, aliceErr := qkd.Initiate(q, c, cfg)
	if aliceErr != nil {
		q.Close()
		c.Close()
	}
	bob := <-bobCh
	if aliceErr != nil {
		if errors.Is(aliceErr, qkd.ErrEavesdropperDetected) {
			fmt.Println()
			fmt.Println("RESULT: the error rate was too high, so Alice and Bob threw the key away.")
			fmt.Println("        This is how BB84 detects a spy on the quantum channel.")
			return nil
		}
		return aliceErr
	}
	if bob.err != nil {
		return bob.err
	}
	defer alice.Close()
	defer bob.sess.Close()

	fmt.Println()
	printStats(bob.sess, true)
	same := hex.EncodeToString(alice.Key()) == hex.EncodeToString(bob.sess.Key())
	fmt.Printf("Alice and Bob have the same key: %v\n", same)
	if !same {
		return errors.New("keys differ")
	}

	// Send one encrypted message to show the key in use.
	const text = "Hello Bob, this message is encrypted with our quantum key!"
	if err := alice.Send(text); err != nil {
		return err
	}
	got, err := bob.sess.Receive()
	if err != nil {
		return err
	}
	fmt.Printf("Alice sent an encrypted message. Bob decrypted: %q\n", got)
	return nil
}

func printStats(s *qkd.Session, showKey bool) {
	st := s.Stats
	fmt.Println("=== Quantum key exchange finished ===")
	fmt.Printf("  Role:                     %s\n", s.Role)
	fmt.Printf("  Photons sent:             %d\n", st.Photons)
	fmt.Printf("  Kept after sifting:       %d\n", st.Sifted)
	fmt.Printf("  Used to check errors:     %d (%d errors, error rate %.2f%%)\n", st.Sampled, st.Errors, 100*st.QBER)
	fmt.Printf("  Raw key bits:             %d\n", st.RawKeyBits)
	if s.Role == qkd.RoleBob {
		fmt.Printf("  Bits fixed by Cascade:    %d\n", st.Corrected)
	}
	fmt.Printf("  Bits revealed in public:  %d\n", st.Leaked)
	fmt.Printf("  Estimated secret bits:    %d\n", st.SecureBits)
	fmt.Printf("  Final key size:           %d bits\n", qkd.KeySize*8)
	if showKey {
		fmt.Printf("  Key:                      %s\n", hex.EncodeToString(s.Key()))
	}
	fmt.Println()
}

// chat reads lines from stdin and sends them encrypted; received messages are
// printed. It ends when the user types /quit, stdin closes, or the peer leaves.
func chat(ctx context.Context, s *qkd.Session) error {
	fmt.Println("Secure chat ready. Type a message and press Enter. Type /quit to leave.")

	recvErr := make(chan error, 1)
	go func() {
		for {
			msg, err := s.Receive()
			if err != nil {
				recvErr <- err
				return
			}
			fmt.Printf("peer> %s\n", msg)
		}
	}()

	lines := make(chan string)
	go func() {
		sc := bufio.NewScanner(os.Stdin)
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
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				fmt.Println("The peer left the chat.")
				return nil
			}
			return err
		case line, ok := <-lines:
			if !ok {
				return nil
			}
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if line == "/quit" || line == "exit" {
				return nil
			}
			if err := s.Send(line); err != nil {
				return err
			}
		}
	}
}
