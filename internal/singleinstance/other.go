//go:build !linux

package singleinstance

import (
	"errors"
	"time"
)

// Acquire returns an inert Instance off Linux, so every launch opens its
// own window.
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
