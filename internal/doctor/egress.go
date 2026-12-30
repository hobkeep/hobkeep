package doctor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/stack"
)

// ProbeAttempt is one outbound attempt made from inside the probe
// container.
type ProbeAttempt struct {
	Target  string `json:"target"`
	Reached bool   `json:"reached"`
	Error   string `json:"error,omitempty"`
}

// ProbeTargets are well-known public endpoints. A connection only opens a
// TCP handshake (or sends one DNS query); no data is sent.
var ProbeTargets = []struct{ Network, Addr string }{
	{"tcp", "1.1.1.1:443"},
	{"tcp", "8.8.8.8:443"},
	{"tcp", "[2606:4700:4700::1111]:443"},
	{"udp-dns", "8.8.8.8:53"},
	{"resolve", "example.com"},
}

// Probe makes every attempt from where it runs (inside the probe
// container) and reports which got through. Each has its own timeout.
func Probe(ctx context.Context, timeout time.Duration) []ProbeAttempt {
	var out []ProbeAttempt
	for _, t := range ProbeTargets {
		a := ProbeAttempt{Target: t.Network + " " + t.Addr}
		c, cancel := context.WithTimeout(ctx, timeout)
		var err error
		switch t.Network {
		case "tcp":
			var conn net.Conn
			conn, err = (&net.Dialer{}).DialContext(c, "tcp", t.Addr)
			if err == nil {
				_ = conn.Close()
			}
		case "udp-dns":
			err = udpDNS(c, t.Addr)
		case "resolve":
			var addrs []string
			addrs, err = net.DefaultResolver.LookupHost(c, t.Addr)
			if err == nil && len(addrs) == 0 {
				err = fmt.Errorf("no addresses")
			}
		}
		cancel()
		a.Reached = err == nil
		if err != nil {
			a.Error = err.Error()
		}
		out = append(out, a)
	}
	return out
}

// udpDNS sends one DNS query for example.com straight to a public
// resolver, past hobkeep-dns, and waits for any answer.
func udpDNS(ctx context.Context, addr string) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "udp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	q := []byte{0x13, 0x37, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 7, 'e', 'x', 'a', 'm', 'p', 'l', 'e', 3, 'c', 'o', 'm', 0, 0, 1, 0, 1}
	if _, err := conn.Write(q); err != nil {
		return err
	}
	buf := make([]byte, 512)
	n, err := conn.Read(buf)
	if err != nil {
		return err
	}
	if n < 2 || buf[0] != 0x13 || buf[1] != 0x37 {
		return fmt.Errorf("unrelated reply")
	}
	return nil
}

// ProbeContainerName prefixes the probe container's name, so its denied
// DNS query is recognisable in the egress log.
const ProbeContainerName = "hobkeep-doctor-probe"

// probeEgress runs the probe on both of hobkeep's networks. Only the edge is
// on the ingress network, which Docker does not call internal, so what its
// options promise has to be tried: Docker Desktop ignores them.
//
// With native models (macOS), the ingress network has a way out by design
// of Docker Desktop, and what must hold is that hobkeep-edge, its only
// container, has none: the probe runs in the edge's own network namespace.
func probeEgress(ctx context.Context, d stack.Docker, cs []Container, native bool) Result {
	var last Result
	second := stack.NetIngress
	if native {
		second = "container:" + stack.ServiceEdge
	}
	for _, network := range []string{stack.NetCore, second} {
		if last = probeNetwork(ctx, d, cs, network); last.Status != Pass {
			return last
		}
	}
	last.Detail = "every attempt from " + stack.NetCore + " and " + strings.TrimPrefix(second, "container:") + " failed (TCP, direct DNS, resolver)"
	return last
}

// probeNetwork runs the probe in a throwaway container on one network, with
// hobkeep-dns as its resolver and the same baseline as the stack: hobkeep's own image (already local, so nothing is pulled), no
// capabilities, read-only, unprivileged user.
func probeNetwork(ctx context.Context, d stack.Docker, cs []Container, network string) Result {
	const id, title = "egress", "AI containers cannot reach the internet"
	var image, dnsIP string
	for _, c := range cs {
		if c.name() == stack.ServiceDNS {
			image = c.Config.Image
			if n, ok := c.NetworkSettings.Networks[stack.NetCore]; ok {
				dnsIP = n.IPAddress
			}
		}
	}
	if image == "" || net.ParseIP(dnsIP) == nil || !strings.HasPrefix(image, "hobkeep-runtime:") {
		return result(id, title, Skip, "hobkeep-dns is not running", "")
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	name := ProbeContainerName + "-" + hex.EncodeToString(b)
	args := []string{"run", "--rm", "--name", name, "--network", network}
	if !strings.HasPrefix(network, "container:") { // a shared namespace keeps its resolver
		args = append(args, "--dns", dnsIP)
	}
	out, err := d.Run(ctx, 2*time.Minute, append(args,
		"--user", "65532:65532", "--cap-drop", "ALL", "--read-only",
		"--security-opt", "no-new-privileges:true", "--pids-limit", "64", "--memory", "64m",
		"--label", stack.LabelManaged+"=true",
		"--", image, "doctor", "probe-egress")...)
	if err != nil {
		return result(id, title, Warn, "the probe did not run: "+firstLine(err.Error()), "")
	}
	return EvaluateProbe(network, out)
}

// EvaluateProbe turns the probe's JSON output into a result.
func EvaluateProbe(network string, out []byte) Result {
	const id, title = "egress", "AI containers cannot reach the internet"
	var as []ProbeAttempt
	if err := json.Unmarshal(out, &as); err != nil || len(as) == 0 {
		return result(id, title, Warn, "the probe's output was not understood", "")
	}
	var reached []string
	for _, a := range as {
		if a.Reached {
			reached = append(reached, a.Target)
		}
	}
	if len(reached) > 0 {
		return result(id, title, Fail, "reached from "+network+": "+strings.Join(reached, ", "),
			"stop the stack (hobkeep down) and report this: "+network+" must have no way out")
	}
	return result(id, title, Pass, fmt.Sprintf("%d attempts from %s all failed (TCP, direct DNS, resolver)", len(as), network), "")
}
