package stack

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/hobkeep/hobkeep/internal/home"
)

// Settings is config/stack.json: choices that hold until they are changed.
type Settings struct {
	// Dashboards runs Prometheus and Grafana too.
	Dashboards bool `json:"dashboards"`
}

func settingsPath(l home.Layout) string { return filepath.Join(l.Config, "stack.json") }

func loadSettings(l home.Layout) (Settings, error) {
	var s Settings
	b, err := os.ReadFile(settingsPath(l)) // #nosec G304 -- our own config dir
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("%s: %w", settingsPath(l), err)
	}
	return s, nil
}

// DashboardsOn reports whether the dashboards are switched on.
func DashboardsOn(root string) bool {
	s, err := loadSettings(home.At(root))
	return err == nil && s.Dashboards
}

func (s Settings) save(l home.Layout) error {
	b, err := marshal(s)
	if err != nil {
		return err
	}
	return os.WriteFile(settingsPath(l), b, 0o600)
}
