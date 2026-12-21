package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runCmd(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run(context.Background(), args, strings.NewReader(stdin), &out)
	return out.String(), err
}

func TestDemoVariants(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"demo", "-q"}, "same key: true"},
		{[]string{"demo", "-q", "-noise", "0.03", "-cipher", "otp", "-photons", "262144"}, "(otp)"},
		{[]string{"demo", "-q", "-eve"}, "threw the key away"},
		{[]string{"demo", "-q", "-eve", "-attack", "breidbart"}, "threw the key away"},
		{[]string{"demo", "-q", "-tamper", "-attack", "none"}, "authentication failed"},
		{[]string{"demo", "-q", "-insecure-no-auth", "-tamper", "-attack", "none"}, "same key: true"},
	}
	for _, c := range cases {
		out, err := runCmd(t, "", c.args...)
		if err != nil || !strings.Contains(out, c.want) {
			t.Fatalf("%v: err=%v, output does not contain %q:\n%s", c.args, err, c.want, out)
		}
	}
}

func TestPSKCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.psk")
	if _, err := runCmd(t, "", "psk", "-out", path); err != nil {
		t.Fatal(err)
	}
	if _, err := runCmd(t, "", "psk", "-out", path); err == nil {
		t.Fatal("overwrote an existing key file")
	}
	if _, err := runCmd(t, "", "psk"); err == nil {
		t.Fatal("missing -out accepted")
	}
}

func TestUsageAndErrors(t *testing.T) {
	if out, err := runCmd(t, "", "help"); err != nil || !strings.Contains(out, "Usage") {
		t.Fatal("help failed")
	}
	if _, err := runCmd(t, ""); err == nil {
		t.Fatal("no command accepted")
	}
	if _, err := runCmd(t, "", "nonsense"); err == nil {
		t.Fatal("unknown command accepted")
	}
	if _, err := runCmd(t, "", "connect", "-q"); err == nil || !strings.Contains(err.Error(), "pre-shared") {
		t.Fatalf("expected a pre-shared key error, got %v", err)
	}
	if _, err := runCmd(t, "", "demo", "-eve", "-attack", "x"); err == nil {
		t.Fatal("bad attack accepted")
	}
}

func TestNetworkCommand(t *testing.T) {
	out, err := runCmd(t, "", "network")
	if err != nil || !strings.Contains(out, "alice -> relay1 -> relay2 -> bob") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// Two commands talk over TCP through the files and flags a user would use.
func TestListenConnectChat(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.psk"), filepath.Join(dir, "b.psk")
	if _, err := runCmd(t, "", "psk", "-out", a); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(a)
	os.WriteFile(b, data, 0o600)

	q, c := "127.0.0.1:19400", "127.0.0.1:19401"
	type res struct {
		out string
		err error
	}
	bobCh := make(chan res, 1)
	go func() {
		// Bob types after Alice's message arrives, then quits.
		out, err := runCmd(t, "hi from bob\n/quit\n", "listen", "-q", "-psk", b, "-quantum", q, "-classical", c)
		bobCh <- res{out, err}
	}()
	time.Sleep(300 * time.Millisecond)
	aliceOut, err := runCmd(t, "hello from alice\n", "connect", "-q", "-psk", a, "-quantum", q, "-classical", c, "-noise", "0.01")
	if err != nil {
		t.Fatal(err)
	}
	r := <-bobCh
	if r.err != nil {
		t.Fatal(r.err)
	}
	if !strings.Contains(aliceOut, "Secure chat ready") || !strings.Contains(r.out, "Secure chat ready") {
		t.Fatalf("no chat started:\nalice:\n%s\nbob:\n%s", aliceOut, r.out)
	}
}

func TestPlanCommand(t *testing.T) {
	out, err := runCmd(t, "", "plan", "-km", "5", "-efficiency", "0.5", "-max-pulses", "8388608")
	if err != nil || !strings.Contains(out, "-source decoy -photons") || !strings.Contains(out, "expected secret key") {
		t.Fatalf("plan output %q, %v", out, err)
	}
	if _, err := runCmd(t, "", "plan", "-km", "500"); err == nil {
		t.Fatal("expected no plan for 500 km")
	}
}

func TestDecoyDemoWithMuFlag(t *testing.T) {
	out, err := runCmd(t, "", "demo", "-q", "-source", "decoy", "-km", "5", "-noise", "0.01", "-mu", "0.5,0.1,0")
	if err != nil || !strings.Contains(out, "same key: true") {
		t.Fatalf("%q, %v", out, err)
	}
}

func TestMDICommand(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"mdi", "-pulses", "1e12"}, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "certified secret key") {
		t.Fatalf("no key reported:\n%s", out.String())
	}
	out.Reset()
	if err := run(context.Background(), []string{"mdi", "-pulses", "1e9"}, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no key") {
		t.Fatalf("expected no key:\n%s", out.String())
	}
}

func TestFixedLengthDemo(t *testing.T) {
	out, err := runCmd(t, "", "demo", "-q", "-source", "decoy", "-km", "10", "-noise", "0.01",
		"-fixed", "leak=25484,vacuum=0,single=109044,test-single=13000,test-error=0.072")
	if err != nil || !strings.Contains(out, "same key: true") {
		t.Fatalf("%q, %v", out, err)
	}
	if _, err := runCmd(t, "", "demo", "-fixed", "leak=x"); err == nil {
		t.Fatal("bad -fixed accepted")
	}
}
