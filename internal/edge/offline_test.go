package edge

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Captured in containers on Docker Desktop 28.1.1.
const (
	v4Header  = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"
	v4Default = "eth0\t00000000\t010011AC\t0003\t0\t0\t0\t00000000\t0\t0\t0\n"
	v4Local   = "eth0\t000011AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n"
	zero16    = "00000000000000000000000000000000"
	v6None    = zero16 + " 00 " + zero16 + " 00 " + zero16 + " ffffffff 00000001 00000000 00200200       lo\n" +
		"00000000000000000000000000000001 80 " + zero16 + " 00 " + zero16 + " 00000000 00000002 00000000 80200001       lo\n"
)

func routes(t *testing.T, v4, v6 string) string {
	t.Helper()
	dir := t.TempDir()
	for name, v := range map[string]string{"route": v4, "ipv6_route": v6} {
		if v == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestCheckOffline(t *testing.T) {
	gw6 := strings.Replace(zero16, "0000", "fd00", 1)
	for name, tc := range map[string]struct {
		v4, v6  string
		offline bool
	}{
		"no routes":          {v4Header, v6None, true},
		"own network only":   {v4Header + v4Local, v6None, true},
		"IPv6 off":           {v4Header + v4Local, "", true},
		"default":            {v4Header + v4Default + v4Local, v6None, false},
		"default, no gw":     {v4Header + "eth0\t00000000\t00000000\t0001\t0\t0\t0\t00000000\t0\t0\t0\n", v6None, false},
		"half the internet":  {v4Header + "eth0\t00000000\t010011AC\t0003\t0\t0\t0\t00000080\t0\t0\t0\n", v6None, false},
		"half, no gw":        {v4Header + "eth0\t00000000\t00000000\t0001\t0\t0\t0\t00000080\t0\t0\t0\n", v6None, false},
		"IPv6 default":       {v4Header + v4Local, v6None + zero16 + " 00 " + zero16 + " 00 " + gw6 + " 00000400 00000001 00000000 00000003     eth0\n", false},
		"unreadable":         {"", v6None, false},
		"unknown IPv4 line":  {v4Header + "eth0 what\n", v6None, false},
		"unknown IPv6 line":  {v4Header, "what\n", false},
		"unknown IPv4 flags": {v4Header + strings.Replace(v4Local, "\t0001\t", "\tzz\t", 1), v6None, false},
	} {
		if err := checkOffline(routes(t, tc.v4, tc.v6)); (err == nil) != tc.offline {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRefusesWithAWayOut(t *testing.T) {
	f := newFixture(t)
	f.srv.cfg.RequireOffline = true
	f.srv.procNet = routes(t, v4Header+v4Default+v4Local, v6None)
	for _, r := range []req{
		{host: chatHost, path: "/"},
		{host: apiHost, path: "/v1/models"},
		{host: adminHost, path: "/metrics", hdr: auth(f.adminTok)},
	} {
		if w := f.do(r); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "way to the internet") {
			t.Errorf("%s: %d %s", r.host, w.Code, w.Body)
		}
	}
	// It serves as soon as the route is gone, without a restart.
	f.srv.procNet = routes(t, v4Header+v4Local, v6None)
	if w := f.do(req{host: adminHost, path: "/metrics", hdr: auth(f.adminTok)}); w.Code != http.StatusOK {
		t.Errorf("offline: %d", w.Code)
	}
}
