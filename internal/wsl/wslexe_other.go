//go:build !windows

package wsl

import (
	"context"
	"errors"
	"io"
)

// SystemWSL is only available on Windows.
type SystemWSL struct{}

var errNotWindows = errors.New("WSL distros are managed from Windows")

// Run always fails off Windows.
func (SystemWSL) Run(context.Context, ...string) ([]byte, error) { return nil, errNotWindows }

// Attach always fails off Windows.
func (SystemWSL) Attach(context.Context, io.Reader, io.Writer, io.Writer, ...string) error {
	return errNotWindows
}

// Background always fails off Windows.
func (SystemWSL) Background(...string) error { return errNotWindows }
