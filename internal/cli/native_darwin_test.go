//go:build darwin

package cli

import (
	"testing"

	"github.com/hobkeep/hobkeep/internal/native"
	"github.com/hobkeep/hobkeep/internal/stack"
	"github.com/hobkeep/hobkeep/internal/uninstall"
)

// up records, the native runtime runs and uninstall removes one label.
func TestOneLaunchAgentLabel(t *testing.T) {
	if native.AgentLabel != stack.NativeAgentLabel || stack.NativeAgentLabel != uninstall.AgentLabel {
		t.Fatalf("%q %q %q", native.AgentLabel, stack.NativeAgentLabel, uninstall.AgentLabel)
	}
}
