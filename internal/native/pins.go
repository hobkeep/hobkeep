// Package native runs the model runtime outside Docker, for macOS, where
// Docker has no GPU: llama-swap and llama-server from pinned upstream
// releases, inside a deny-by-default macOS sandbox, on 127.0.0.1 only.
//
// The versions match the runtime image on Linux (internal/stack/lock.json),
// so the same models and flags behave the same.
package native

import (
	"fmt"
	"runtime"

	"github.com/hobkeep/hobkeep/internal/download"
)

// Pin is one upstream release archive.
type Pin struct {
	Name    string // the folder it is unpacked into
	File    string // the archive's file name
	URL     string // GitHub release asset
	SHA256  string
	Size    int64
	Created string // upstream release date, for the adoption cooldown
	// Exec is the program inside the folder.
	Exec string
}

// Pins are the native runtime's archives for this machine. Upstream signs
// neither (both binaries carry only an ad-hoc signature), so the hash is
// the only link to the release.
func Pins() ([]Pin, error) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return nil, fmt.Errorf("the native runtime is for macOS on Apple Silicon, not %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	return darwinArm64, nil
}

var darwinArm64 = []Pin{
	{
		Name:    "llama-swap",
		File:    "llama-swap_275_darwin_arm64.tar.gz",
		URL:     "https://github.com/mostlygeek/llama-swap/releases/download/v275/llama-swap_275_darwin_arm64.tar.gz",
		SHA256:  "0591c89b482459ccfea46b62db5c80830d8bebcbece6ca7dcb2873a96fc683e1",
		Size:    23187196,
		Created: "2026-11-20",
		Exec:    "llama-swap",
	},
	{
		Name:    "llama.cpp",
		File:    "llama-b12464-bin-macos-arm64.tar.gz",
		URL:     "https://github.com/ggml-org/llama.cpp/releases/download/b12464/llama-b12464-bin-macos-arm64.tar.gz",
		SHA256:  "95cb3cf68c5534bebe598c4f95576fcca28444627de2373293512759e3ffa925",
		Size:    17065398,
		Created: "2026-11-17",
		Exec:    "llama-b12464/llama-server",
	},
}

// ReleaseHosts are the hosts a GitHub release download touches.
var ReleaseHosts = []string{"github.com", "release-assets.githubusercontent.com"}

func (p Pin) file() download.File {
	return download.File{Name: p.File, URL: p.URL, SHA256: p.SHA256, Size: p.Size}
}
