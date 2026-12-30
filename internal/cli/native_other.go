//go:build !darwin

package cli

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/doctor"
	"github.com/hobkeep/hobkeep/internal/stack"
	"github.com/hobkeep/hobkeep/internal/uninstall"
)

func nativeServeCmds() []*cobra.Command { return nil }

func startNative(string) func(context.Context) error { return nil }

func nativeDoctor(*doctor.Env, string) {}

func nativeAgent() uninstall.Agent { return nil }

func stopNative(context.Context) error { return nil }

func nativeStatus(context.Context) (stack.ServiceStatus, bool) { return stack.ServiceStatus{}, false }
