package broker

import (
	"context"
	"sync/atomic"

	"github.com/s00500/openscope-cli/internal/device"
)

// Call is one Do waiting for the device goroutine. A host queues it, and its
// device goroutine runs it (or fails it when there is no device); Do waits
// on it.
type Call struct {
	fn    func(device.Scope) error
	state atomic.Int32 // callPending, callRunning or callOver
	done  chan error
}

const (
	callPending int32 = iota
	callRunning
	callOver // failed, or dropped because the caller gave up first
)

// NewCall wraps fn.
func NewCall(fn func(device.Scope) error) *Call {
	return &Call{fn: fn, done: make(chan error, 1)}
}

// Run runs the call on d, unless its caller has already given up.
func (c *Call) Run(d device.Scope) {
	if c.state.CompareAndSwap(callPending, callRunning) {
		c.done <- c.fn(d)
	}
}

// Fail answers the call with err without running it.
func (c *Call) Fail(err error) {
	if c.state.CompareAndSwap(callPending, callOver) {
		c.done <- err
	}
}

// Wait returns the call's result. When ctx ends before the call starts, it
// is dropped and never runs; once it has started, Wait waits for it.
func (c *Call) Wait(ctx context.Context) error {
	select {
	case err := <-c.done:
		return err
	case <-ctx.Done():
		if c.state.CompareAndSwap(callPending, callOver) {
			return ctx.Err()
		}
		return <-c.done
	}
}
