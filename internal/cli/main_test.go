package cli

import (
	"os"
	"testing"
)

// TestMain makes the tests behave the same on every OS: on a Windows
// machine the stack commands would otherwise go to the WSL distro. Tests of
// that path set hostOS to "windows" themselves.
func TestMain(m *testing.M) {
	if hostOS == "windows" {
		hostOS = "linux"
	}
	startWatcher = func() error { return nil } // it would start this test binary
	os.Exit(m.Run())
}
