package doctor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hobkeep/hobkeep/internal/hardware"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

// CheckGPU reports whether hobkeep can use the GPUs hardware detection
// found. It warns rather than fails: models still run on the CPU.
func CheckGPU(gpus []hardware.GPU) Result {
	const id, title = "gpu", "GPU"
	if len(gpus) == 0 {
		return result(id, title, Skip, "no GPU found; models run on the CPU", "")
	}
	var usable, unusable []string
	nvidia := false
	for _, g := range gpus {
		name := strings.TrimSpace(g.Vendor + " " + g.Model)
		if strings.EqualFold(g.Vendor, "nvidia") {
			nvidia = true
		}
		if g.Usable {
			d := name
			switch {
			case g.Driver != "" && g.CUDAVersion != "":
				d += fmt.Sprintf(" (driver %s, CUDA %s)", g.Driver, g.CUDAVersion)
			case g.Metal != "":
				d += " (" + g.Metal + ")"
			}
			usable = append(usable, d)
			continue
		}
		r := g.Reason
		if r == "" {
			r = "not usable"
		}
		unusable = append(unusable, name+": "+r)
	}
	if len(unusable) == 0 {
		return result(id, title, Pass, joinMax(usable, 3), "")
	}
	fix := "update the GPU driver"
	if nvidia {
		fix = "install or update the NVIDIA driver; under WSL install it on Windows only (WSL passes it through), never inside the distro"
	}
	detail := joinMax(unusable, 3)
	if len(usable) > 0 {
		detail = "using " + joinMax(usable, 3) + "; not usable: " + detail
		return result(id, title, Warn, detail, fix)
	}
	return result(id, title, Warn, detail+"; models will run on the CPU", fix)
}

// CheckWindows checks, from Windows, that the hobkeep WSL distro exists
// and that inbound connections to the WSL VM are blocked.
func CheckWindows(ctx context.Context, w wsl.WSL, ps wsl.PowerShell) []Result {
	var out []Result
	switch ok, err := wsl.Installed(ctx, w); {
	case err != nil:
		out = append(out, result("wsl-distro", "WSL distro", Warn, err.Error(), "check that WSL 2 is installed: wsl --status"))
	case !ok:
		out = append(out, result("wsl-distro", "WSL distro", Warn, "the hobkeep distro is not installed", "hobkeep wsl install --image FILE"))
	default:
		out = append(out, result("wsl-distro", "WSL distro", Pass, "hobkeep is registered", ""))
	}
	a, err := wsl.InboundAction(ctx, ps)
	switch {
	case errors.Is(err, wsl.ErrNoHyperVFirewall):
		out = append(out, result("hyperv-firewall", "WSL VM inbound", Skip, err.Error(), ""))
	case err != nil:
		out = append(out, result("hyperv-firewall", "WSL VM inbound", Warn, err.Error(), ""))
	case a == wsl.ActionBlock:
		out = append(out, result("hyperv-firewall", "WSL VM inbound", Pass, "blocked", ""))
	default:
		out = append(out, result("hyperv-firewall", "WSL VM inbound", Warn,
			"inbound default is "+a+": the LAN can reach anything listening in WSL",
			"as administrator: hobkeep wsl firewall block-inbound"))
	}
	return out
}
