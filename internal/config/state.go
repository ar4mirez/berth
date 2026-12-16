package config

import (
	"errors"
	"fmt"
)

// ErrReadOnly is returned by every mutating operation while --read-only is set.
var ErrReadOnly = errors.New("read-only mode")

// State is what every command runs against: the resolved state root and the read-only switch.
type State struct {
	Home     Home
	ReadOnly bool
	// Engine is this machine's container engine ("" is Docker; #57).
	Engine string
	// Bind is this machine's default BIND_ADDR for new orgs ("": ccenv's default; #58).
	Bind string
	// MirrorGoHosts are the Go module hosts config.yaml adds to the package mirror's list.
	MirrorGoHosts string // comma-separated
}

// Writable returns nil when mutations are allowed, else an ErrReadOnly naming op
// (e.g. "run up", "write org.env"). Anything that changes org state calls this first.
func (s State) Writable(op string) error {
	if s.ReadOnly {
		return fmt.Errorf("%w (--read-only): refusing to %s", ErrReadOnly, op)
	}
	return nil
}
