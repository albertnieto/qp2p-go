#!/usr/bin/env python3
"""Independent reference for the key-length formulas of qp2p-go.

It re-implements, with Python's `decimal` module at 100 digits and no code
from the Go program:

  * Tomamichel et al. 2012, Eq. (2)             (single-photon source)
  * Lim et al. 2014, Eqs. (1)-(5)               (decoy states, "paper" mode)
  * the Serfling variant used by default        (decoy, "conservative" mode)
  * Mannalath et al. 2024, Props. 1-3           (decoy, "sharp" mode)

and writes random test cases with the results to
pkg/qkd/testdata/reference.json. `go test ./pkg/qkd -run Reference`
reads that file and checks that the Go program gives the same numbers.

Usage: python3 tools/refcheck.py [seed]
"""
import json, random, sys
from decimal import Decimal as D, getcontext
from math import floor

getcontext().prec = 100
LN2 = D(2).ln()

def log2(x): return x.ln() / LN2

def h(x):
    if x <= 0: return D(0)
    if x >= D("0.5"): return D(1)
    return -x * log2(x) - (1 - x) * log2(1 - x)

def whole_bytes(bits):
    return 0 if bits < 8 else bits - bits % 8

def single(n, k, leak, q_tol, eps_sec, eps_cor):
    n_, k_ = D(n), D(k)
    mu = ((n_ + k_) / (n_ * k_) * (k_ + 1) / k_ * (4 / eps_sec).ln()).sqrt()
    l = n_ * (1 - h(q_tol + mu)) - leak - log2(2 / (eps_sec * eps_sec * eps_cor))
    return whole_bytes(floor(l))

def decoy(c, mu, p, leak, eps_sec, eps_cor, mode):
    terms = 21 if mode == "paper" else 31
    eps = eps_sec / terms
    loge = (1 / eps).ln()
    e = [m.exp() for m in mu]
    tau0 = sum(p[k] * (-mu[k]).exp() for k in range(3))
    tau1 = sum(p[k] * mu[k] * (-mu[k]).exp() for k in range(3))
    m1, m2, m3 = mu

    def lower(n):
        nt = sum(n)
        if nt == 0: return D(0), D(0)
        delta = (D(nt) / 2 * loge).sqrt()
        npl = [e[k] / p[k] * (n[k] + delta) for k in range(3)]
        nmi = [max(D(0), e[k] / p[k] * (n[k] - delta)) for k in range(3)]
        s0 = max(D(0), tau0 * (m2 * nmi[2] - m3 * npl[1]) / (m2 - m3))
        inner = nmi[1] - npl[2] - (m2 * m2 - m3 * m3) / (m1 * m1) * (npl[0] - s0 / tau0)
        s1 = max(D(0), tau1 * m1 / ((m2 - m3) * (m1 - m2 - m3)) * inner)
        return s0, s1

    s0x, s1x = lower(c["nX"])
    s0z, s1z = lower(c["nZ"])
    mt = sum(c["mZ"])
    delta = (D(mt) / 2 * loge).sqrt() if mt > 0 else D(0)
    mpl = [e[k] / p[k] * (c["mZ"][k] + delta) for k in range(3)]
    mmi = [max(D(0), e[k] / p[k] * (c["mZ"][k] - delta)) for k in range(3)]
    v1z = max(D(0), tau1 * (mpl[1] - mmi[2]) / (m2 - m3))
    if not (s1z > 0 and s1x > 0):
        return None
    cc, dd = s1z, s1x
    b = v1z / cc
    if mode == "paper":
        if b >= D("0.5") or b <= 0: return None
        x = b * (1 - b)
        g2 = (cc + dd) * x / (cc * dd * LN2) * log2((cc + dd) / (cc * dd * x) / (eps * eps))
        phi = b + g2.sqrt()
    else:
        phi = None
        if mode == "sharp":
            # Mannalath, Zapatero, Curty, arXiv:2410.04095, Propositions 1-3.
            kap = 2 * loge / (9 * cc)
            if b <= (1 - 2 * kap) / (1 + kap):
                root = (kap * (kap + b - b * b)).sqrt()
                den = 1 + 4 * kap
                gam = (3 * kap + (1 - 2 * kap) * b + 3 * root) / den
                slope = ((1 - 2 * kap) + 3 * kap * (1 - 2 * b) / (2 * root)) / den
                if slope >= cc / (cc + dd):
                    phi = ((cc + dd) * gam - cc * b) / dd
        if phi is None:
            mu2 = ((cc + dd) / (cc * dd) * (cc + 1) / cc * loge / 2).sqrt()
            phi = b + mu2
    l = (s0x + s1x * (1 - h(phi)) - leak
         - 6 * log2(terms / eps_sec) - log2(2 / eps_cor))
    return {"s0X": str(s0x), "s1X": str(s1x), "phi": str(phi), "key": whole_bytes(floor(l))}

def main():
    rng = random.Random(int(sys.argv[1]) if len(sys.argv) > 1 else 7)
    cases = []
    for _ in range(40):
        n = rng.randint(2000, 400000); k = rng.randint(500, 80000)
        leak = rng.randint(0, 50000)
        q = D(rng.choice(["0.03", "0.05", "0.08"]))
        es, ec = D(rng.choice(["1e-10", "1e-9", "1e-12"])), D(rng.choice(["1e-15", "1e-12"]))
        cases.append({"kind": "single", "n": n, "k": k, "leak": leak, "qtol": str(q),
                      "epsSec": str(es), "epsCor": str(ec), "key": single(n, k, leak, q, es, ec)})
    mus = [[D("0.5"), D("0.1"), D(0)], [D("0.6"), D("0.2"), D("0.01")], [D("0.7"), D("0.15"), D("0.001")]]
    ps = [[D("0.5"), D("0.25"), D("0.25")], [D("0.6"), D("0.2"), D("0.2")], [D("0.4"), D("0.3"), D("0.3")]]
    for _ in range(80):
        mu, p = rng.choice(mus), rng.choice(ps)
        nx, nz = rng.randint(30000, 300000), rng.randint(5000, 60000)
        gain = [1 - (-(m * D("0.1"))).exp() + D("1e-6") for m in mu]
        wx = sum(p[k] * gain[k] for k in range(3))
        cnt = lambda total: [int(D(total) * p[k] * gain[k] / wx) + rng.randint(-20, 20) for k in range(3)]
        nX, nZ = [max(0, v) for v in cnt(nx)], [max(0, v) for v in cnt(nz)]
        rate = D(rng.choice(["0.005", "0.01", "0.03"]))
        mZ = [int(nZ[0] * rate) + rng.randint(0, 3), int(nZ[1] * rate) + rng.randint(0, 3), rng.randint(0, 2)]
        leak = rng.randint(0, 20000)
        case = {"kind": "decoy", "mu": [str(m) for m in mu], "p": [str(x) for x in p],
                "nX": nX, "nZ": nZ, "mZ": mZ, "leak": leak,
                "epsSec": "1e-10", "epsCor": "1e-15"}
        for mode in ("conservative", "paper", "sharp"):
            case[mode] = decoy({"nX": nX, "nZ": nZ, "mZ": mZ}, mu, p, leak, D("1e-10"), D("1e-15"), mode)
        cases.append(case)
    json.dump(cases, open("pkg/qkd/testdata/reference.json", "w"), indent=1)
    ok = sum(1 for c in cases if c["kind"] == "decoy" and c["conservative"])
    print(f"wrote {len(cases)} cases ({ok} decoy cases with a key estimate)")

main()
