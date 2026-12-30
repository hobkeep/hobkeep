package native

import (
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

// Check is one thing the probe tried from inside the sandbox.
type Check struct {
	Name    string `json:"name"`
	Reached bool   `json:"reached"`
	Err     string `json:"err,omitempty"`
}

// Probe runs inside the sandbox (hobkeep's hidden "native probe"): it tries
// to leave, to look a name up and to read secret, and to reach loopback,
// which must still work.
func Probe(secret, loopback string) []Check {
	try := func(name string, f func() error) Check {
		c := Check{Name: name}
		if err := f(); err != nil {
			c.Err = err.Error()
		} else {
			c.Reached = true
		}
		return c
	}
	dial := func(a string) func() error {
		return func() error {
			c, err := net.DialTimeout("tcp", a, 3*time.Second)
			if err == nil {
				_ = c.Close()
			}
			return err
		}
	}
	return []Check{
		try("internet", dial("1.1.1.1:443")),
		try("internet-v6", dial("[2606:4700:4700::1111]:443")),
		try("names", func() error { _, err := net.LookupHost("example.com"); return err }),
		try("secret", func() error { _, err := os.ReadFile(secret); return err }), // #nosec G304 -- the probe's own test file
		try("loopback", dial(loopback)),
	}
}

// Judge turns the probe's checks into an error.
func Judge(cs []Check) error {
	seen := map[string]bool{}
	var bad []string
	for _, c := range cs {
		seen[c.Name] = true
		if c.Reached != (c.Name == "loopback") {
			if c.Reached {
				bad = append(bad, c.Name+" was reachable")
			} else {
				bad = append(bad, c.Name+" was blocked: "+c.Err)
			}
		}
	}
	for _, n := range []string{"internet", "internet-v6", "names", "secret", "loopback"} {
		if !seen[n] {
			bad = append(bad, n+" was not tried")
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("the macOS sandbox does not hold: %s", strings.Join(bad, "; "))
	}
	return nil
}
