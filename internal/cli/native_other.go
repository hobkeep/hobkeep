//go:build !darwin

package cli

import (
	"context"

	"github.com/spf13/cobra"
)

func nativeServeCmds() []*cobra.Command { return nil }

func startNative(string) func(context.Context) error { return nil }
