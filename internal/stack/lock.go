// Package stack generates and runs hobkeep's container stack: the stack
// lock (which images, by digest), the Compose file with the container
// baseline, and the runtime's model config.
package stack

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

//go:embed lock.json
var lockJSON []byte

// Image is one upstream image in the stack lock.
type Image struct {
	// Ref is name:tag@sha256:digest. Compose pulls by digest; the tag is
	// only for humans.
	Ref string `json:"ref"`
	// Created is the image build date, checked against the adoption
	// cooldown.
	Created string `json:"created"`
	// User is the image's default user, for the record. The Compose file
	// always sets its own.
	User string `json:"user"`
	// Signature is how the image is verified beyond its digest:
	// "unsigned-upstream" until upstream signs.
	Signature string `json:"signature"`
}

// Lock is the stack lock: every third-party image the stack runs.
type Lock struct {
	Schema int              `json:"schema"`
	Images map[string]Image `json:"images"`
}

// Cooldown is how old an upstream release must be before the lock adopts
// it. Both LiteLLM compromises in 2026 were pulled within hours.
const Cooldown = 14 * 24 * time.Hour

var refRE = regexp.MustCompile(`^[a-z0-9.-]+(/[a-z0-9._-]+)+:[A-Za-z0-9._-]+@sha256:[0-9a-f]{64}$`)

// LoadLock returns the embedded lock, validated.
func LoadLock() (*Lock, error) {
	var l Lock
	if err := json.Unmarshal(lockJSON, &l); err != nil {
		return nil, err
	}
	if l.Schema != 1 {
		return nil, fmt.Errorf("stack lock: unsupported schema %d", l.Schema)
	}
	for _, name := range []string{ServiceRuntime, imageRuntimeCUDA, imageRuntimeVulkan, ServiceWebUI, ServicePrometheus, ServiceGrafana} {
		im, ok := l.Images[name]
		if !ok {
			return nil, fmt.Errorf("stack lock: no image for %s", name)
		}
		if !refRE.MatchString(im.Ref) {
			return nil, fmt.Errorf("stack lock: %s: image must be pinned as name:tag@sha256:digest", name)
		}
		if _, err := time.Parse("2006-01-02", im.Created); err != nil {
			return nil, fmt.Errorf("stack lock: %s: bad created date", name)
		}
	}
	return &l, nil
}
