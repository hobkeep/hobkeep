//go:build !windows

package wsl

import (
	"context"
	"errors"
)

// SystemWSL is only available on Windows.
type SystemWSL struct{}

// Run always fails off Windows.
func (SystemWSL) Run(context.Context, ...string) ([]byte, error) {
	return nil, errors.New("WSL distros are managed from Windows")
}
