package uninstall

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hobkeep/hobkeep/internal/install"
	"github.com/hobkeep/hobkeep/internal/manifest"
)

// These tests talk to a real Docker daemon and delete hobkeep-labelled
// objects, so they only run where HOBKEEP_DOCKER_TESTS=1 (the Linux CI job).
func realDocker(t *testing.T) *DockerCLI {
	t.Helper()
	if os.Getenv("HOBKEEP_DOCKER_TESTS") != "1" {
		t.Skip("set HOBKEEP_DOCKER_TESTS=1 to run against a real Docker daemon")
	}
	d, err := FindDocker(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func uniq(prefix string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func dockerRun(t *testing.T, d *DockerCLI, args ...string) {
	t.Helper()
	if out, err := exec.Command(d.path, args...).CombinedOutput(); err != nil { // #nosec G204 -- test helper
		t.Fatalf("docker %v: %v\n%s", args, err, out)
	}
}

func volumeExists(t *testing.T, d *DockerCLI, name string) bool {
	t.Helper()
	_, ok, err := d.Labels(context.Background(), manifest.KindVolume, name)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestRealDockerLeftoverVolume(t *testing.T) {
	d := realDocker(t)
	stray := uniq("hobkeep-it-stray-")
	foreign := uniq("not-hobkeep-")
	dockerRun(t, d, "volume", "create", "--label", LabelManaged+"=true", stray)
	dockerRun(t, d, "volume", "create", "--label", "app=other", foreign)
	t.Cleanup(func() { _ = d.Remove(context.Background(), manifest.KindVolume, foreign) })

	r, err := Run(context.Background(), filepath.Join(t.TempDir(), "nohome"), d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(r.Items, func(it Item) bool { return it.ID == stray })
	if i < 0 || !r.Items[i].Leftover || r.Items[i].Action != ActionRemoved {
		t.Fatalf("stray labelled volume not found and removed: %+v", r.Items)
	}
	if volumeExists(t, d, stray) {
		t.Error("stray volume still exists")
	}
	if !volumeExists(t, d, foreign) {
		t.Error("an unlabelled volume was removed")
	}
}

func TestRealDockerManifestRoundTrip(t *testing.T) {
	d := realDocker(t)
	root := filepath.Join(t.TempDir(), "hobkeep")
	_, m, err := install.PrepareHome(root)
	if err != nil {
		t.Fatal(err)
	}
	vol, net := uniq("hobkeep-it-vol-"), uniq("hobkeep-it-net-")
	_ = m.Record(manifest.KindVolume, vol, nil, func() error {
		dockerRun(t, d, "volume", "create", "--label", LabelManaged+"=true", vol)
		return nil
	})
	_ = m.Record(manifest.KindNetwork, net, nil, func() error {
		dockerRun(t, d, "network", "create", "--internal", "--label", LabelManaged+"=true", net)
		return nil
	})
	_ = m.Close()

	r, err := Run(context.Background(), root, d, Options{})
	if err != nil || !r.Complete {
		t.Fatalf("complete=%v err=%v items=%+v", r.Complete, err, r.Items)
	}
	if volumeExists(t, d, vol) {
		t.Error("volume still exists")
	}
	if _, ok, _ := d.Labels(context.Background(), manifest.KindNetwork, net); ok {
		t.Error("network still exists")
	}
}

func TestRealDockerRefusesOptionLikeNames(t *testing.T) {
	d := realDocker(t)
	for _, id := range []string{"--help", "-f", "a b", ""} {
		if _, _, err := d.Labels(context.Background(), manifest.KindVolume, id); err == nil {
			t.Errorf("%q was passed to docker", id)
		}
	}
}
