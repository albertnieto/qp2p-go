// Package qkd simulates BB84 quantum key distribution between two peers and
// accounts for its security with finite-key bounds.
//
// It is a simulation: the "photons" are numbers sent over an ordinary
// connection, so it gives no physical security. It follows the protocol and the
// security accounting of real QKD so they can be studied. Read DESIGN.md and
// THREAT_MODEL.md in the repository before relying on any number.
//
// # Running an exchange
//
// Alice calls [Initiate] and Bob calls [Accept]. Each gets a quantum and a
// classical connection (any io.ReadWriteCloser; deadlines are used when the
// connection supports them, as net.Conn does) and a [Config]. Both peers must
// share a pre-shared key pool ([github.com/albertnieto/qp2p-go/pkg/psk]) that
// authenticates the classical channel, or turn authentication off with
// Config.NoAuth for experiments only.
//
// The result is a [Session] with the secret key ([Session.Key]), statistics
// ([Session.Stats]) and encrypted messaging ([Session.Send], [Session.Receive]).
//
// # Light sources
//
// [SourceSingle] sends exactly one photon per pulse and uses the finite-key
// bound of Tomamichel et al. (2012). [SourceDecoy] sends weak laser pulses with
// three random intensities and uses the decoy-state bound of Lim et al.
// (2014), selected with [Config.Bound]. [Plan] suggests pulse counts and block
// sizes for a link.
//
// # Attacks
//
// [NewEve] builds a man-in-the-middle that relays both channels and can run an
// intercept-resend, Breidbart or photon-number-splitting attack, and tamper
// with a classical message.
//
// # Errors
//
// Failures are reported with the sentinel errors such as
// [ErrEavesdropperDetected], [ErrNotEnoughKey], [ErrAuthFailed],
// [ErrKeyMismatch], [ErrDetectorMismatch] and [ErrIncompatible]; use errors.Is.
// An error always means that no key was produced.
package qkd
