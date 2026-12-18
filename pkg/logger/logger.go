// Package logger provides small leveled loggers used across the project.
//
// The loggers are ready to use without calling Init. Debug output is off by
// default; turn it on with SetVerbose(true).
package logger

import (
	"io"
	"log"
	"os"
)

const flags = log.Ldate | log.Ltime | log.Lmicroseconds

var (
	Debug   = log.New(io.Discard, "DEBUG: ", flags)
	Info    = log.New(os.Stderr, "INFO: ", flags)
	Warning = log.New(os.Stderr, "WARNING: ", flags)
	Error   = log.New(os.Stderr, "ERROR: ", flags)
)

// Init resets the loggers to their default outputs. It is kept for backward
// compatibility; calling it is optional.
func Init() {
	SetVerbose(false)
	Info.SetOutput(os.Stderr)
	Warning.SetOutput(os.Stderr)
	Error.SetOutput(os.Stderr)
}

// SetVerbose turns debug output on or off.
func SetVerbose(on bool) {
	if on {
		Debug.SetOutput(os.Stderr)
	} else {
		Debug.SetOutput(io.Discard)
	}
}

// SetQuiet hides info and debug output (warnings and errors are still shown).
func SetQuiet(on bool) {
	if on {
		Info.SetOutput(io.Discard)
		Debug.SetOutput(io.Discard)
	} else {
		Info.SetOutput(os.Stderr)
	}
}
