package uninstall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/manifest"
)

// dockerPaths are the only places the docker CLI is run from: never $PATH.
var dockerPaths = []string{
	"/usr/bin/docker", "/usr/local/bin/docker", "/opt/homebrew/bin/docker",
	`C:\Program Files\Docker\Docker\resources\bin\docker.exe`,
}

// dockerObjectID accepts container/volume/network names, IDs and image
// references. Anything else from the manifest is refused before it reaches
// the docker CLI.
var dockerObjectID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:@/+-]{0,254}$`)

// DockerCLI runs the docker command-line client.
type DockerCLI struct {
	path string
}

// FindDocker returns a DockerCLI if docker is installed and the daemon
// answers, or an error saying which.
func FindDocker(ctx context.Context) (*DockerCLI, error) {
	for _, p := range dockerPaths {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			d := &DockerCLI{path: p}
			if _, err := d.run(ctx, "version", "--format", "{{.Server.Version}}"); err != nil {
				return nil, fmt.Errorf("docker daemon not reachable: %w", err)
			}
			return d, nil
		}
	}
	return nil, errors.New("docker CLI not found")
}

func (d *DockerCLI) run(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	// #nosec G204 -- fixed absolute binary; object IDs are validated and passed after "--".
	cmd := exec.CommandContext(ctx, d.path, args...)
	cmd.Env = dockerEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, &dockerError{err: err, stderr: strings.TrimSpace(stderr.String())}
	}
	return stdout.Bytes(), nil
}

type dockerError struct {
	err    error
	stderr string
}

func (e *dockerError) Error() string { return fmt.Sprintf("docker: %v: %s", e.err, e.stderr) }

func isNotFound(err error) bool {
	var de *dockerError
	if !errors.As(err, &de) {
		return false
	}
	s := strings.ToLower(de.stderr)
	return strings.Contains(s, "no such") || strings.Contains(s, "not found")
}

// dockerEnv passes through only what the client needs to find the daemon
// (rootless Docker lives under XDG_RUNTIME_DIR).
func dockerEnv() []string {
	env := []string{"PATH=/usr/bin:/bin"}
	for _, k := range []string{"HOME", "USERPROFILE", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "XDG_RUNTIME_DIR", "SystemRoot", "TEMP", "TMP"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func objectArgs(kind manifest.Kind) (string, string, error) {
	switch kind {
	case manifest.KindContainer:
		return "container", "{{json .Config.Labels}}", nil
	case manifest.KindImage:
		return "image", "{{json .Config.Labels}}", nil
	case manifest.KindVolume:
		return "volume", "{{json .Labels}}", nil
	case manifest.KindNetwork:
		return "network", "{{json .Labels}}", nil
	}
	return "", "", fmt.Errorf("%s is not a Docker object", kind)
}

// Labels implements Docker.
func (d *DockerCLI) Labels(ctx context.Context, kind manifest.Kind, id string) (map[string]string, bool, error) {
	obj, format, err := objectArgs(kind)
	if err != nil {
		return nil, false, err
	}
	if !dockerObjectID.MatchString(id) {
		return nil, false, fmt.Errorf("refusing unusual Docker %s name %q", obj, id)
	}
	out, err := d.run(ctx, obj, "inspect", "--format", format, "--", id)
	if isNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	labels := map[string]string{}
	if t := bytes.TrimSpace(out); len(t) > 0 && !bytes.Equal(t, []byte("null")) {
		if err := json.Unmarshal(t, &labels); err != nil {
			return nil, true, fmt.Errorf("docker %s inspect: %w", obj, err)
		}
	}
	return labels, true, nil
}

// Remove implements Docker.
func (d *DockerCLI) Remove(ctx context.Context, kind manifest.Kind, id string) error {
	obj, _, err := objectArgs(kind)
	if err != nil {
		return err
	}
	if !dockerObjectID.MatchString(id) {
		return fmt.Errorf("refusing unusual Docker %s name %q", obj, id)
	}
	args := []string{obj, "rm"}
	if kind == manifest.KindContainer {
		args = append(args, "--force", "--volumes")
	}
	_, err = d.run(ctx, append(args, "--", id)...)
	if isNotFound(err) {
		return nil
	}
	return err
}

// ListManaged implements Docker.
func (d *DockerCLI) ListManaged(ctx context.Context, kind manifest.Kind) ([]string, error) {
	obj, _, err := objectArgs(kind)
	if err != nil {
		return nil, err
	}
	args := []string{obj, "ls", "--filter", "label=" + LabelManaged + "=true"}
	switch kind {
	case manifest.KindContainer:
		args = append(args, "--all", "--format", "{{.Names}}")
	case manifest.KindImage:
		args = append(args, "--format", "{{.ID}}")
	default:
		args = append(args, "--format", "{{.Name}}")
	}
	out, err := d.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" && dockerObjectID.MatchString(l) {
			ids = append(ids, l)
		}
	}
	return ids, nil
}
