package wsl

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

// The hobkeep distro is a minimal Debian rootfs that hobkeep builds itself
// (distro/wsl), reproducibly, in release CI. Its SHA-256 is pinned here and
// compiled into hobkeep.exe, so the signed binary is what vouches for the
// image: a rootfs whose hash differs is never imported, wherever it came
// from. Release CI rebuilds the image from the pinned inputs, fails unless
// the hash matches this pin, and cosign-signs it for anyone who wants to
// check it independently.

//go:embed rootfs.json
var rootfsJSON []byte

// RootfsPin is one pinned image.
type RootfsPin struct {
	// Arch is the Debian architecture: amd64 or arm64.
	Arch string `json:"arch"`
	// Snapshot is the snapshot.debian.org timestamp it was built from.
	Snapshot string `json:"snapshot"`
	// File is the release asset name.
	File string `json:"file"`
	// SHA256 is the tarball's hash, lowercase hex.
	SHA256 string `json:"sha256"`
	// Size is its exact size in bytes.
	Size int64 `json:"size"`
}

var (
	sha256RE   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	snapshotRE = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z$`)
)

// maxRootfs caps the tarball; the image is a few hundred MB.
const maxRootfs = 2 << 30

// Validate checks a pin.
func (p RootfsPin) Validate() error {
	switch {
	case p.Arch != "amd64" && p.Arch != "arm64":
		return fmt.Errorf("rootfs pin: bad arch %q", p.Arch)
	case !snapshotRE.MatchString(p.Snapshot):
		return fmt.Errorf("rootfs pin: bad snapshot %q", p.Snapshot)
	case p.File != "hobkeep-wsl-rootfs-"+p.Arch+".tar.gz":
		return fmt.Errorf("rootfs pin: bad file name %q", p.File)
	case !sha256RE.MatchString(p.SHA256):
		return fmt.Errorf("rootfs pin: bad SHA-256 %q", p.SHA256)
	case p.Size <= 0 || p.Size > maxRootfs:
		return fmt.Errorf("rootfs pin: bad size %d", p.Size)
	}
	return nil
}

// ErrNoRootfs means this build has no pinned image for the architecture.
var ErrNoRootfs = errors.New("this build has no pinned WSL image for that architecture")

// Rootfs returns the pinned image for a Debian architecture.
func Rootfs(arch string) (RootfsPin, error) {
	var pins []RootfsPin
	if err := json.Unmarshal(rootfsJSON, &pins); err != nil {
		return RootfsPin{}, fmt.Errorf("rootfs.json: %w", err)
	}
	for _, p := range pins {
		if p.Arch == arch {
			return p, p.Validate()
		}
	}
	return RootfsPin{}, fmt.Errorf("%w (%s)", ErrNoRootfs, arch)
}

// VerifyRootfs checks a downloaded tarball against the pin: exact size,
// then SHA-256 of every byte.
func VerifyRootfs(path string, p RootfsPin) error {
	if err := p.Validate(); err != nil {
		return err
	}
	f, err := os.Open(path) // #nosec G304 -- the caller's download path; only read and hashed
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	if st.Size() != p.Size {
		return fmt.Errorf("%s is %d bytes, the pin says %d", path, st.Size(), p.Size)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, p.Size+1))
	if err != nil {
		return err
	}
	if n != p.Size {
		return fmt.Errorf("%s changed while it was read", path)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != p.SHA256 {
		return fmt.Errorf("%s: SHA-256 %s does not match the pin %s", path, got, p.SHA256)
	}
	return nil
}

// ImportArgs is the wsl.exe argument list that creates the distro from a
// verified tarball, as WSL 2, with its virtual disk in installDir.
//
// The tarball is verified and imported from a folder only the user (and
// administrators) can write, so it cannot be swapped between the check
// and the import.
func ImportArgs(installDir, tarball string) ([]string, error) {
	for _, p := range []string{installDir, tarball} {
		if !filepath.IsAbs(p) && !winPathRE.MatchString(p) {
			return nil, fmt.Errorf("%q is not an absolute path", p)
		}
	}
	return []string{"--import", DistroName, installDir, tarball, "--version", "2"}, nil
}
