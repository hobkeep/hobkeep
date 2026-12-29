package edge

import (
	"errors"
	"fmt"
	"io/fs"
	"math/bits"
	"os"
	"strconv"
	"strings"
)

// Route flags from the kernel's route.h.
const (
	rtfGateway = 0x2
	rtfReject  = 0x200
)

// checkOffline reports an error unless the routing tables under dir
// (/proc/net) have no way off the networks the container is attached to. That
// is any route through a gateway, not only the default one, and any network
// wider than /8, which no container network is. What it cannot read or understand counts as a way
// out.
func checkOffline(dir string) error {
	b, err := os.ReadFile(dir + "/route") // #nosec G304 -- /proc/net, or a test's directory
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for _, l := range lines[1:] { // after the header
		f := strings.Fields(l)
		if len(f) < 8 {
			return fmt.Errorf("unknown route %q", l)
		}
		if err := checkRoute(f[0], f[1], f[7], f[3], false); err != nil {
			return err
		}
	}
	b, err = os.ReadFile(dir + "/ipv6_route") // #nosec G304 -- as above
	if errors.Is(err, fs.ErrNotExist) {
		return nil // no IPv6
	}
	if err != nil {
		return err
	}
	for l := range strings.Lines(string(b)) {
		f := strings.Fields(l)
		if len(f) != 10 {
			return fmt.Errorf("unknown route %q", l)
		}
		if err := checkRoute(f[9], f[0], f[1], f[8], true); err != nil {
			return err
		}
	}
	return nil
}

// checkRoute looks at one route. The mask is a netmask for IPv4 and a prefix
// length for IPv6.
func checkRoute(iface, dst, mask, flags string, v6 bool) error {
	fl, err := strconv.ParseUint(flags, 16, 32)
	if err != nil {
		return fmt.Errorf("route flags %q: %w", flags, err)
	}
	m, err := strconv.ParseUint(mask, 16, 32)
	if err != nil {
		return fmt.Errorf("route mask %q: %w", mask, err)
	}
	if fl&rtfReject != 0 {
		return nil
	}
	prefix := m
	if !v6 {
		prefix = uint64(bits.OnesCount64(m)) // #nosec G115 -- 0 to 64
	}
	if fl&rtfGateway != 0 || prefix < 8 {
		return fmt.Errorf("route to %s/%s through %s", dst, mask, iface)
	}
	return nil
}
