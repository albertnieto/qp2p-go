# Related work

Open-source software close to what this project does. Searched on 2026-12-22
(GitHub, crates.io, web). A search can miss things, so this list is not complete.

"Read" means documentation or parts of the source were opened. "Listed" means
only the repository or package description was seen.

## Closest

| Project | Language, license | What it offers | Difference from this project | Checked |
| --- | --- | --- | --- | --- |
| [plutoniumm/qkd](https://github.com/plutoniumm/qkd) (PyPI `qkd`) | Rust core, Python API; MIT | Simulator and key-rate calculator for many CV and DV protocols: decoy BB84 with the Lim et al. 2014 finite key, MDI, Cascade simulation, composable ε accounting | We found no code in it that runs a session between two programs over a connection. It states that the Lim bound it uses is evaluated as published, without a fix for the step Tupkary et al. call not a true bound | Read |
| [jdanielescanez/qkd](https://github.com/jdanielescanez/qkd) (crates.io `qkd`) | Rust; MIT | Simulation of BB84, six-state, B92 and user-defined protocols | Its description names no decoy states or finite-key analysis | Listed, crate readme |
| [qcrypto](https://github.com/jorgegardiaz/qcrypto) | Rust | Framework to design and simulate quantum cryptographic protocols | Its readme shows protocol simulation; we saw no finite-key analysis | Crate readme |
| [openQKDsecurity](https://github.com/nlutkenhaus/openQKDsecurity) | MATLAB; MIT | Numerical security proofs and key rates, from the Lütkenhaus group | For computing rates, not for running a protocol | Listed |
| AIT QKD R10 | C++; LGPL/GPL | Post-processing software for real QKD links | Its project site says public download was shut down | Web search only |

## Partial

| Project | Language | What it covers | Checked |
| --- | --- | --- | --- |
| [KlenM/Finite-key-Decoy-state-QKD](https://github.com/KlenM/Finite-key-Decoy-state-QKD) | Python | Decoy finite-key formulas (used here as a cross-check) | Read |
| [gftea/cascade-protocol](https://github.com/gftea/cascade-protocol) | Rust | Cascade error correction only | Listed |
| [ibqkd-postproc](https://github.com/raoyizhou/ibqkd-postproc) | C++ | Cascade and privacy amplification only | Listed |
| [randextract](https://github.com/cryptohslu/randextract) | Python | Reference privacy amplification for testing | Listed |
| [whyujjwal/qkd-sim](https://github.com/whyujjwal/qkd-sim), [varunswaika/quantum-key-exchange](https://github.com/varunswaika/quantum-key-exchange) | Rust | BB84 simulators with Cascade | Listed |
| ETSI GS QKD 014 clients and servers, e.g. [qkd_kme_server](https://github.com/thomasarmel/qkd_kme_server) | Rust | Deliver keys that QKD hardware already made | Listed |
