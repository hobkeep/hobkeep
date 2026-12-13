package stack

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestRealDockerAlertRules runs testdata/alerts/tests.json against the rules
// with the promtool of the pinned Prometheus image.
func TestRealDockerAlertRules(t *testing.T) {
	if os.Getenv("HOBKEEP_DOCKER_TESTS") == "" {
		t.Skip("set HOBKEEP_DOCKER_TESTS=1 to run")
	}
	rules, err := alertRules()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { // the image has its own user
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alerts.json"), rules, 0o644); err != nil {
		t.Fatal(err)
	}
	tests, err := filepath.Abs("testdata/alerts")
	if err != nil {
		t.Fatal(err)
	}
	lock, err := LoadLock()
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("docker", "run", "--rm", "--network", "none",
		"-v", dir+":/rules:ro", "-v", tests+":/tests:ro", "--entrypoint", "/bin/promtool",
		lock.Images[ServicePrometheus].Ref, "test", "rules", "/tests/tests.json").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
