// Package qkdrs runs the key exchange with the Rust library qkd-rust
// (https://github.com/albertnieto/qkd-rust) in place of the Go code in pkg/qkd.
//
// It needs cgo and the built library, so it is only compiled with the
// "qkdrust" build tag:
//
//	git clone https://github.com/albertnieto/qkd-rust
//	cargo build --release -p qkd-ffi --manifest-path qkd-rust/Cargo.toml
//	CGO_CFLAGS="-I$PWD/qkd-rust/ffi/include" \
//	CGO_LDFLAGS="-L$PWD/qkd-rust/target/release" \
//	go test -tags qkdrust ./pkg/qkdrs
package qkdrs
