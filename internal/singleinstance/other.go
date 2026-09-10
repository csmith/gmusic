//go:build !linux

// Package singleinstance keeps one gmusic window alive per OS user. See
// the Linux implementation for the full mechanism.
package singleinstance

import "errors"

// Acquire is only implemented on Linux (kernel flock + unix sockets).
// Elsewhere gmusic behaves as before: every launch opens its own window.
// The returned Instance is inert.
func Acquire() (*Instance, error) {
	return &Instance{}, nil
}

// Notify is unavailable off Linux: activation requests have no transport.
func Notify(time.Duration) error {
	return errors.New("singleinstance: window activation requires Linux")
}

// Instance is inert off Linux.
type Instance struct{}

// Activations returns nil: there is no activation transport off Linux.
func (*Instance) Activations() <-chan struct{} { return nil }

// Close is a no-op off Linux.
func (*Instance) Close() {}
