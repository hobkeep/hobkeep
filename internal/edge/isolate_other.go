//go:build !linux

package edge

import "errors"

// Isolate runs inside a Linux container only.
func Isolate() error { return errors.New("isolate runs inside hobkeep-edge's Linux network namespace") }
