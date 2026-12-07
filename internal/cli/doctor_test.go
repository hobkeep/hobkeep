package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/doctor"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/stack"
)

type doctorDocker struct{ fail bool }

func (d doctorDocker) Run(_ context.Context, _ time.Duration, args ...string) ([]byte, error) {
	switch args[0] {
	case "info":
		return []byte(`["name=rootless"]`), nil
	case "ps":
		if d.fail {
			return []byte(stack.ServiceWebUI), nil
		}
		return nil, nil
	case "inspect":
		// A privileged Open WebUI.
		return []byte(`[{"Name":"/open-webui","Config":{"Image":"x@sha256:1"},"HostConfig":{"Privileged":true,"CapDrop":["ALL"],"ReadonlyRootfs":true,"SecurityOpt":["no-new-privileges:true"]}}]`), nil
	case "network":
		return []byte(`[]`), nil
	}
	return nil, nil
}

func TestDoctorCommand(t *testing.T) {
	t.Setenv(home.EnvHome, filepath.Join(t.TempDir(), "hobkeep"))
	old := stackDocker
	t.Cleanup(func() { stackDocker = old })

	stackDocker = func(context.Context) (stack.Docker, error) { return doctorDocker{}, nil }
	out, _, err := runCLI(t, "doctor")
	if err != nil || !strings.Contains(out, "ok    Docker is rootless") || !strings.Contains(out, "0 failed") {
		t.Fatalf("%s %v", out, err)
	}

	stackDocker = func(context.Context) (stack.Docker, error) { return doctorDocker{fail: true}, nil }
	out, _, err = runCLI(t, "doctor", "--json", "--skip-egress")
	if err == nil {
		t.Fatal("a failed check exited zero")
	}
	var rep doctor.Report
	if jerr := json.Unmarshal([]byte(out), &rep); jerr != nil || !rep.Failed() {
		t.Fatalf("json: %v %s", jerr, out)
	}
}
