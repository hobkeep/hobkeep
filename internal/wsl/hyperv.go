package wsl

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hobkeep/hobkeep/internal/manifest"
)

// VMCreatorID is WSL's Hyper-V firewall VM creator. Its settings apply to
// the whole WSL VM, so to every distro, not only hobkeep's.
const VMCreatorID = "{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}"

// Hyper-V firewall default actions.
const (
	ActionNotConfigured = "NotConfigured"
	ActionAllow         = "Allow"
	ActionBlock         = "Block"
)

// ErrNoHyperVFirewall means this Windows has no Hyper-V firewall (it
// arrived in Windows 11 22H2).
var ErrNoHyperVFirewall = errors.New("the Hyper-V firewall is not available (it needs Windows 11 22H2 or later)")

// PowerShell runs a script. Every script hobkeep passes is a constant or
// built only from validated values; nothing from outside is spliced in.
type PowerShell interface {
	Run(ctx context.Context, script string) ([]byte, error)
}

func validAction(a string) bool {
	switch a {
	case ActionNotConfigured, ActionAllow, ActionBlock:
		return true
	}
	return false
}

const getInbound = `$ErrorActionPreference = 'Stop'
if (-not (Get-Command Get-NetFirewallHyperVVMSetting -ErrorAction SilentlyContinue)) { Write-Output 'unavailable'; exit 0 }
(Get-NetFirewallHyperVVMSetting -PolicyStore PersistentStore -Name '` + VMCreatorID + `').DefaultInboundAction.ToString()`

// InboundAction returns the WSL VM's default inbound action as stored.
func InboundAction(ctx context.Context, ps PowerShell) (string, error) {
	out, err := ps.Run(ctx, getInbound)
	if err != nil {
		return "", fmt.Errorf("reading the Hyper-V firewall: %w", err)
	}
	a := strings.TrimSpace(string(out))
	if a == "unavailable" {
		return "", ErrNoHyperVFirewall
	}
	if !validAction(a) {
		return "", fmt.Errorf("unexpected Hyper-V firewall action %q", a)
	}
	return a, nil
}

func setInbound(a string) string {
	return `$ErrorActionPreference = 'Stop'
Set-NetFirewallHyperVVMSetting -PolicyStore PersistentStore -Name '` + VMCreatorID + `' -DefaultInboundAction ` + a
}

// Manifest attributes of the Hyper-V entry.
const (
	AttrType     = "type"
	AttrPrevious = "previous"
	TypeHyperV   = "hyperv-vm-inbound"
)

// HyperVEntryID is the manifest id of the inbound setting.
const HyperVEntryID = "hyperv:" + VMCreatorID + ":DefaultInboundAction"

// BlockInbound sets the WSL VM's default inbound action to Block, so
// nothing on the LAN (or the host, in mirrored networking) can open a
// connection into any WSL distro unless a rule allows it. The previous
// value is recorded in the manifest, before the change, for uninstall.
// It needs an elevated PowerShell.
func BlockInbound(ctx context.Context, ps PowerShell, man *manifest.Manifest) (previous string, err error) {
	prev, err := InboundAction(ctx, ps)
	if err != nil {
		return "", err
	}
	if prev == ActionBlock {
		return prev, nil
	}
	if man.Has(manifest.KindFirewallRule, HyperVEntryID) {
		// Recorded by an earlier run and changed back since: set it again,
		// keeping the first recorded previous value.
		_, err := ps.Run(ctx, setInbound(ActionBlock))
		return prev, err
	}
	attrs := map[string]string{AttrType: TypeHyperV, AttrPrevious: prev}
	err = man.Record(manifest.KindFirewallRule, HyperVEntryID, attrs, func() error {
		_, err := ps.Run(ctx, setInbound(ActionBlock))
		return err
	})
	if err != nil {
		return prev, fmt.Errorf("blocking inbound connections to WSL (run as administrator): %w", err)
	}
	return prev, nil
}

// RestoreInbound puts back a recorded previous value. The value comes
// from the manifest, a file on disk, so it is checked against the three
// valid actions before it goes anywhere near a script.
func RestoreInbound(ctx context.Context, ps PowerShell, previous string) error {
	if !validAction(previous) {
		return fmt.Errorf("refusing to restore Hyper-V firewall action %q: not a valid action; the manifest may have been tampered with", previous)
	}
	_, err := ps.Run(ctx, setInbound(previous))
	return err
}
