package qkd

import (
	"encoding/json"
	"math"
	"math/big"
	"os"
	"strconv"
	"testing"
)

// The reference file is produced by tools/refcheck.py, an independent
// implementation of the same formulas in 100-digit decimal arithmetic.

type refCase struct {
	Kind         string   `json:"kind"`
	N, K, Leak   int      `json:"n,k,leak"`
	QTol         string   `json:"qtol"`
	EpsSec       string   `json:"epsSec"`
	EpsCor       string   `json:"epsCor"`
	Key          int      `json:"key"`
	Mu           []string `json:"mu"`
	P            []string `json:"p"`
	NX           [3]int   `json:"nX"`
	NZ           [3]int   `json:"nZ"`
	MZ           [3]int   `json:"mZ"`
	Conservative *refOut  `json:"conservative"`
	Paper        *refOut  `json:"paper"`
}

type refOut struct {
	S0X string `json:"s0X"`
	S1X string `json:"s1X"`
	Phi string `json:"phi"`
	Key int    `json:"key"`
}

func mustFloat(t *testing.T, s string) float64 {
	t.Helper()
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func relClose(got *big.Float, want string, tol float64) bool {
	w, _, err := big.ParseFloat(want, 10, 300, big.ToNearestEven)
	if err != nil {
		return false
	}
	if w.Sign() == 0 {
		return got.Sign() == 0 || math.Abs(f64(got)) < 1e-12
	}
	d := new(big.Float).Sub(got, w)
	d.Quo(d, w)
	return math.Abs(f64(d)) < tol
}

func f64(x *big.Float) float64 { v, _ := x.Float64(); return v }

func TestMatchesIndependentReference(t *testing.T) {
	data, err := os.ReadFile("testdata/reference.json")
	if err != nil {
		t.Fatal(err)
	}
	// The struct tags above use one field for several names; decode by hand.
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) < 100 {
		t.Fatalf("only %d cases", len(raw))
	}
	single, decoyN := 0, 0
	for i, m := range raw {
		var c refCase
		b, _ := json.Marshal(m)
		json.Unmarshal(b, &c)
		get := func(k string, v any) { json.Unmarshal(m[k], v) }
		get("n", &c.N)
		get("k", &c.K)
		get("leak", &c.Leak)
		switch c.Kind {
		case "single":
			sec := SecurityParams{MaxQBER: mustFloat(t, c.QTol), EpsSec: mustFloat(t, c.EpsSec), EpsCor: mustFloat(t, c.EpsCor)}
			if got := secretKeyLength(c.N, c.K, c.Leak, sec); got != c.Key {
				t.Errorf("case %d (single): Go %d, reference %d", i, got, c.Key)
			}
			single++
		case "decoy":
			var dp DecoyParams
			for k := 0; k < 3; k++ {
				dp.Mu[k] = mustFloat(t, c.Mu[k])
			}
			dp.P = [3]float64{mustFloat(t, c.P[0]), mustFloat(t, c.P[1]), 0}
			if err := dp.Validate(); err != nil {
				t.Fatal(err)
			}
			sec := SecurityParams{MaxQBER: 1, EpsSec: mustFloat(t, c.EpsSec), EpsCor: mustFloat(t, c.EpsCor)}
			counts := decoyCounts{nX: c.NX, nZ: c.NZ, mZ: c.MZ}
			for mode, want := range map[DecoyBound]*refOut{BoundConservative: c.Conservative, BoundPaper: c.Paper} {
				r := decoyEstimate(counts, dp, sec, mode)
				if want == nil {
					if r.ok {
						t.Errorf("case %d (%s): Go accepts, reference refuses", i, mode)
					}
					continue
				}
				if !r.ok {
					t.Errorf("case %d (%s): Go refuses (%s), reference accepts", i, mode, r.why)
					continue
				}
				if !relClose(r.s0X.Lo, want.S0X, 1e-9) && f64(r.s0X.Lo) > 1e-6 {
					t.Errorf("case %d (%s): s0 %v vs %s", i, mode, r.s0X.Lo, want.S0X)
				}
				if !relClose(r.s1X.Lo, want.S1X, 1e-9) {
					t.Errorf("case %d (%s): s1 %v vs %s", i, mode, r.s1X.Lo, want.S1X)
				}
				if !relClose(r.phi.Hi, want.Phi, 1e-9) {
					t.Errorf("case %d (%s): phi %v vs %s", i, mode, r.phi.Hi, want.Phi)
				}
				got := r.keyLength(c.Leak, sec.EpsCor)
				// The Go program rounds towards the safe side by at most the
				// last bits of the intervals; the key must never be longer
				// than the reference and at most one byte shorter.
				if got > want.Key || want.Key-got > 8 {
					t.Errorf("case %d (%s): key %d vs reference %d", i, mode, got, want.Key)
				}
				decoyN++
			}
		}
	}
	t.Logf("%d single and %d decoy checks agree with the reference", single, decoyN)
}
