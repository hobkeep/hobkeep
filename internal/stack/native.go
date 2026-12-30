package stack

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/hobkeep/hobkeep/internal/edge"
	"github.com/hobkeep/hobkeep/internal/home"
)

// NativeFile is the file in the config folder that tells hobkeep's native
// runtime (macOS) what to run.
const NativeFile = "native.json"

// NativeConfig is written by Up when models run outside Docker.
type NativeConfig struct {
	// EdgePort is hobkeep-edge's published port on 127.0.0.1, where the
	// runtime's link dials in; RuntimePort is the runtime's own loopback
	// port.
	EdgePort    int     `json:"edge_port"`
	RuntimePort int     `json:"runtime_port"`
	Models      []Model `json:"models"`
	// Image is hobkeep's runtime image, which runs the isolate helper.
	Image string `json:"image"`
}

// ReadNative reads the native runtime's config.
func ReadNative(l home.Layout) (*NativeConfig, error) {
	b, err := os.ReadFile(filepath.Join(l.Config, NativeFile)) // #nosec G304 -- fixed name in the config folder
	if err != nil {
		return nil, err
	}
	var c NativeConfig
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", NativeFile, err)
	}
	return &c, nil
}

// IsolateEdge deletes the default routes of hobkeep-edge's network
// namespace, from a one-shot helper that joins it with NET_ADMIN and
// nothing else. Docker Desktop gives every network that is not internal a
// way out, whatever enable_ip_masquerade says; the edge refuses to work
// until this has run, and again after each restart of its container.
func IsolateEdge(ctx context.Context, d Docker, image string) error {
	_, err := d.Run(ctx, time.Minute, "run", "--rm", "--network", "container:"+ServiceEdge,
		"--cap-drop", "ALL", "--cap-add", "NET_ADMIN", "--user", "0:0", "--read-only",
		"--security-opt", "no-new-privileges:true", "--label", LabelManaged+"=true",
		"--", image, "edge", "isolate")
	if err != nil {
		return fmt.Errorf("closing hobkeep-edge's way out: %w", err)
	}
	return nil
}

// DefaultPort is hobkeep-edge's default port: 7000, but 7100 on macOS,
// where AirPlay Receiver holds 7000.
func DefaultPort() int {
	if runtime.GOOS == "darwin" {
		return 7100
	}
	return edge.DefaultPort
}
