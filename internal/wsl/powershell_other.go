//go:build !windows

package wsl

import (
	"context"
	"errors"
)

// SystemPowerShell is only available on Windows.
type SystemPowerShell struct{}

// Run always fails off Windows.
func (SystemPowerShell) Run(context.Context, string) ([]byte, error) {
	return nil, errors.New("the Hyper-V firewall is managed from Windows")
}
