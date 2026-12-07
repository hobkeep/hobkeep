package uninstall

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/dockercli"
	"github.com/hobkeep/hobkeep/internal/manifest"
)

// dockerObjectID accepts container/volume/network names, IDs and image
// references. Anything else from the manifest is refused before it reaches
// the docker CLI.
var dockerObjectID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:@/+-]{0,254}$`)

// DockerCLI runs the docker command-line client.
type DockerCLI struct {
	c *dockercli.Client
}

// FindDocker returns a DockerCLI if docker is installed and the daemon
// answers, or an error saying which.
func FindDocker(ctx context.Context) (*DockerCLI, error) {
	c, err := dockercli.Find(ctx)
	if err != nil {
		return nil, err
	}
	return &DockerCLI{c: c}, nil
}

func (d *DockerCLI) run(ctx context.Context, args ...string) ([]byte, error) {
	return d.c.Run(ctx, 60*time.Second, args...)
}

func isNotFound(err error) bool { return dockercli.IsNotFound(err) }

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
