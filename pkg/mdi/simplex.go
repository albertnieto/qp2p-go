package mdi

import "math/big"

// lpMax maximizes c·x subject to A x ≤ b, x ≥ 0 with a dense two-phase simplex
// method in exact rational arithmetic (Bland's rule, so it cannot cycle). The
// inputs are float64 numbers, which are converted exactly. Exactness matters
// here: with floating point the tiny reduced costs of long runs stop the
// method too early. Everything the solver returns is in any case re-checked
// in interval arithmetic by dualBound.
func lpMax(c []float64, A [][]float64, b []float64) (x []float64, ok bool) {
	m, n := len(b), len(c)
	rat := func(f float64) *big.Rat {
		r := new(big.Rat)
		r.SetFloat64(f)
		return r
	}
	D := make([][]*big.Rat, m+2)
	for i := range D {
		D[i] = make([]*big.Rat, n+2)
		for j := range D[i] {
			D[i][j] = new(big.Rat)
		}
	}
	B := make([]int, m)
	N := make([]int, n+1)
	for i := 0; i < m; i++ {
		for j := 0; j < n; j++ {
			D[i][j] = rat(A[i][j])
		}
		B[i] = n + i
		D[i][n].SetInt64(-1)
		D[i][n+1] = rat(b[i])
	}
	for j := 0; j < n; j++ {
		N[j] = j
		D[m][j] = rat(-c[j])
	}
	N[n] = -1
	D[m+1][n].SetInt64(1)

	tmp := new(big.Rat)
	pivot := func(r, s int) {
		inv := new(big.Rat).Inv(D[r][s])
		for i := 0; i < m+2; i++ {
			if i == r || D[i][s].Sign() == 0 {
				continue
			}
			f := new(big.Rat).Mul(D[i][s], inv)
			for j := 0; j < n+2; j++ {
				if j != s && D[r][j].Sign() != 0 {
					D[i][j].Sub(D[i][j], tmp.Mul(D[r][j], f))
				}
			}
		}
		for j := 0; j < n+2; j++ {
			if j != s {
				D[r][j].Mul(D[r][j], inv)
			}
		}
		for i := 0; i < m+2; i++ {
			if i != r {
				D[i][s].Mul(D[i][s], inv).Neg(D[i][s])
			}
		}
		D[r][s].Set(inv)
		B[r], N[s] = N[s], B[r]
	}
	simplex := func(phase int) bool {
		xr := m
		if phase == 1 {
			xr = m + 1
		}
		for iter := 0; iter < 100000; iter++ {
			s := -1
			for j := 0; j <= n; j++ {
				if phase == 2 && N[j] == -1 {
					continue
				}
				if D[xr][j].Sign() < 0 && (s == -1 || N[j] < N[s]) {
					s = j
				}
			}
			if s == -1 {
				return true
			}
			r := -1
			var best *big.Rat
			for i := 0; i < m; i++ {
				if D[i][s].Sign() <= 0 {
					continue
				}
				q := new(big.Rat).Quo(D[i][n+1], D[i][s])
				if r == -1 || q.Cmp(best) < 0 || (q.Cmp(best) == 0 && B[i] < B[r]) {
					r, best = i, q
				}
			}
			if r == -1 {
				return false
			}
			pivot(r, s)
		}
		return false
	}

	r := 0
	for i := 1; i < m; i++ {
		if D[i][n+1].Cmp(D[r][n+1]) < 0 {
			r = i
		}
	}
	if D[r][n+1].Sign() < 0 {
		pivot(r, n)
		if !simplex(1) || D[m+1][n+1].Sign() < 0 {
			return nil, false
		}
		for i := 0; i < m; i++ {
			if B[i] == -1 {
				s := -1
				for j := 0; j <= n; j++ {
					if s == -1 || D[i][j].Cmp(D[i][s]) < 0 || (D[i][j].Cmp(D[i][s]) == 0 && N[j] < N[s]) {
						s = j
					}
				}
				pivot(i, s)
			}
		}
	}
	if !simplex(2) {
		return nil, false
	}
	x = make([]float64, n)
	for i := 0; i < m; i++ {
		if B[i] < n {
			x[B[i]], _ = D[i][n+1].Float64()
		}
	}
	return x, true
}

// solveLambda finds multipliers for dualBound by solving the dual linear
// program: maximize Σ t_i + τ with t_i ≤ λ_i·lo_i, t_i ≤ λ_i·hi_i,
// τ ≤ λ0·totLo, τ ≤ λ0·totHi and λ0 + Σ λ_i c_i(n,m) ≤ o(n,m). All counts are
// divided by `scale` so the numbers are of order one.
func solveLambda(o [nPhot][nPhot]float64, c *[3][3][nPhot][nPhot]float64,
	lo, hi [3][3]float64, totLo, totHi, scale float64) ([9]float64, bool) {
	// variable layout (each free variable x = x⁺ − x⁻):
	// λ: 0..8, λ0: 9, t: 10..18, τ: 19; positive part at index v, negative at v+20.
	const nv = 20
	idx := func(v int, neg bool) int {
		if neg {
			return v + nv
		}
		return v
	}
	var rows [][]float64
	var rhs []float64
	add := func(coef map[int]float64, b float64) {
		row := make([]float64, 2*nv)
		for v, k := range coef {
			row[idx(v, false)] += k
			row[idx(v, true)] -= k
		}
		rows = append(rows, row)
		rhs = append(rhs, b)
	}
	for i := 0; i < 9; i++ {
		a, b := i/3, i%3
		add(map[int]float64{10 + i: 1, i: -lo[a][b] / scale}, 0)
		add(map[int]float64{10 + i: 1, i: -hi[a][b] / scale}, 0)
	}
	add(map[int]float64{19: 1, 9: -totLo / scale}, 0)
	add(map[int]float64{19: 1, 9: -totHi / scale}, 0)
	for n := 0; n < nPhot; n++ {
		for m := 0; m < nPhot; m++ {
			coef := map[int]float64{9: 1}
			for i := 0; i < 9; i++ {
				coef[i] += c[i/3][i%3][n][m]
			}
			add(coef, o[n][m])
		}
	}
	obj := make([]float64, 2*nv)
	for v := 10; v <= 19; v++ {
		obj[idx(v, false)] = 1
		obj[idx(v, true)] = -1
	}
	x, ok := lpMax(obj, rows, rhs)
	if !ok {
		return [9]float64{}, false
	}
	var lam [9]float64
	for i := 0; i < 9; i++ {
		lam[i] = x[idx(i, false)] - x[idx(i, true)]
	}
	return lam, true
}
