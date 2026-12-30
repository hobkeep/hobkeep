package wsl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The stack runs inside the distro as the system service (internal/system),
// the same way it does on a Linux PC. From Windows, hobkeep.exe puts the
// matching Linux binary in the distro, installs the service, and passes
// stack commands to it.

const (
	// CLIUser is the account in the distro that commands from Windows run
	// as: a member of the hobkeep group with no password, shell or rights of
	// its own.
	CLIUser = "hobkeep-cli"

	linuxBinary  = "/usr/local/lib/hobkeep/hobkeep" // system.BinaryPath
	engineSocket = "/run/hobkeep/engine.sock"       // paths.SystemSocket
	stagedBinary = "/root/hobkeep"
)

// linuxPin is set when a release is built: "SHA256:SIZE" of the Linux
// binary of the same release and architecture. The signed hobkeep.exe
// vouches for it, as it does for the image; so does the macOS build, which
// bakes that binary into the containers.
var linuxPin = ""

// BinaryPin is the Linux binary that belongs to this hobkeep.exe.
type BinaryPin struct {
	File   string
	SHA256 string
	Size   int64
}

var linuxPinRE = regexp.MustCompile(`^([0-9a-f]{64}):([0-9]{1,10})$`)

// LinuxBinary returns the pin for arch, or false in a development build.
func LinuxBinary(arch string) (BinaryPin, bool, error) {
	if linuxPin == "" {
		return BinaryPin{}, false, nil
	}
	m := linuxPinRE.FindStringSubmatch(linuxPin)
	if m == nil {
		return BinaryPin{}, false, fmt.Errorf("bad Linux binary pin %q", linuxPin)
	}
	n, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return BinaryPin{}, false, err
	}
	return BinaryPin{File: "hobkeep-linux-" + arch, SHA256: m[1], Size: n}, true, nil
}

// Session runs programs inside the distro with their own input and output.
type Session interface {
	// Attach runs wsl.exe and waits for it.
	Attach(ctx context.Context, in io.Reader, out, errOut io.Writer, args ...string) error
	// Background starts wsl.exe hidden and leaves it running.
	Background(args ...string) error
}

// inside is the wsl.exe argument list that runs a program in the distro
// directly, without a shell.
func inside(user string, args ...string) []string {
	return append([]string{"--distribution", DistroName, "--user", user, "--cd", "/", "--exec"}, args...)
}

func runInside(ctx context.Context, w WSL, args ...string) (string, error) {
	out, err := w.Run(ctx, inside("root", args...)...)
	s := strings.TrimSpace(decodeWSL(out))
	if err != nil {
		return s, fmt.Errorf("in the hobkeep distro: %s: %w: %s", args[0], err, s)
	}
	return s, nil
}

// poll is how long to wait between checks; tests shorten it.
var poll = time.Second

// waitInside runs a check in the distro until it passes.
func waitInside(ctx context.Context, w WSL, limit time.Duration, what string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		_, err := runInside(ctx, w, args...)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s did not start in the hobkeep distro: %w", what, err)
		case <-time.After(poll):
		}
	}
}

// ServiceBinary returns the SHA-256 of the hobkeep binary the distro's
// service runs, or "" when the service is not installed.
func ServiceBinary(ctx context.Context, w WSL) string {
	s, err := runInside(ctx, w, "/usr/bin/sha256sum", linuxBinary)
	if err != nil {
		return ""
	}
	sum, _, _ := strings.Cut(s, " ")
	return sum
}

// InstallService copies the Linux hobkeep binary into the distro, checks
// its hash there, and installs the system service with it. Running it again
// with another binary updates the service.
func InstallService(ctx context.Context, w WSL, s Session, binary, sha256 string, out io.Writer) error {
	if !sha256RE.MatchString(sha256) {
		return fmt.Errorf("bad SHA-256 %q", sha256)
	}
	if err := waitInside(ctx, w, 2*time.Minute, "systemd", "/usr/bin/test", "-d", "/run/systemd/system"); err != nil {
		return err
	}
	f, err := os.Open(binary) // #nosec G304 -- inside the private hobkeep folder; its hash is checked in the distro
	if err != nil {
		return err
	}
	defer f.Close()
	var msg strings.Builder
	if err := s.Attach(ctx, f, &msg, &msg, inside("root", "/usr/bin/dd", "of="+stagedBinary, "bs=1M", "iflag=fullblock", "status=none")...); err != nil {
		return fmt.Errorf("copying hobkeep into the distro: %w: %s", err, strings.TrimSpace(msg.String()))
	}
	defer func() { _, _ = runInside(context.WithoutCancel(ctx), w, "/usr/bin/rm", "-f", stagedBinary) }()
	got, err := runInside(ctx, w, "/usr/bin/sha256sum", stagedBinary)
	if err != nil {
		return err
	}
	if sum, _, _ := strings.Cut(got, " "); sum != sha256 {
		return fmt.Errorf("the hobkeep binary in the distro has SHA-256 %s, want %s", sum, sha256)
	}
	if _, err := runInside(ctx, w, "/usr/bin/chmod", "0700", stagedBinary); err != nil {
		return err
	}
	if _, err := runInside(ctx, w, "/usr/bin/id", CLIUser); err != nil {
		if _, err := runInside(ctx, w, "/usr/sbin/useradd", "--system", "--user-group", "--no-create-home",
			"--home-dir", "/nonexistent", "--shell", "/usr/sbin/nologin", CLIUser); err != nil {
			return err
		}
	}
	if err := s.Attach(ctx, nil, out, out, inside("root", stagedBinary, "system", "install", "--login-user", CLIUser)...); err != nil {
		return fmt.Errorf("installing the hobkeep service in the distro: %w", err)
	}
	return nil
}

// Ready boots the distro if needed and waits up to limit for the engine.
func Ready(ctx context.Context, w WSL, limit time.Duration) error {
	return waitInside(ctx, w, limit, "the hobkeep engine", "/usr/bin/test", "-S", engineSocket)
}

// BootState describes a distro that did not come up, for a bug report. A
// wedged distro hangs some commands, so each has a limit: one inside, and
// one on the Windows side, because wsl.exe itself can hang.
func BootState(ctx context.Context, w WSL) string {
	var b strings.Builder
	for _, c := range [][]string{
		{"/usr/bin/systemctl", "is-system-running"},
		{"/usr/bin/systemctl", "list-jobs", "--no-pager"},
		{"/usr/bin/ps", "-eo", "pid,user,stat,wchan:20,etime,args"},
		{"/usr/bin/journalctl", "-b", "--no-pager", "-n", "120"},
		{"/usr/bin/dmesg"},
	} {
		cctx, cancel := context.WithTimeout(ctx, probeLimit)
		out, err := runInside(cctx, w, append([]string{"/usr/bin/timeout", "-k", "2", "15"}, c...)...)
		cancel()
		fmt.Fprintf(&b, "--- %s (%v)\n%s\n", strings.Join(c, " "), err, out)
	}
	return b.String()
}

// Replaced in tests.
var (
	probeLimit = 20 * time.Second // one command of BootState
	stopLimit  = time.Minute      // wsl --terminate, normally a second or two
)

// Hobkeep runs a hobkeep command inside the distro. An exit code other
// than zero comes back as *exec.ExitError.
func Hobkeep(ctx context.Context, s Session, in io.Reader, out, errOut io.Writer, args ...string) error {
	return s.Attach(ctx, in, out, errOut, inside(CLIUser, append([]string{linuxBinary}, args...)...)...)
}

// KeepRunning holds the distro open. WSL stops a distro seconds after its
// last Windows-side process ends, whatever its services are doing.
func KeepRunning(s Session) error {
	return s.Background(inside(CLIUser, "/usr/bin/sleep", "infinity")...)
}

// Stop shuts the distro down, which ends KeepRunning too and gives its
// memory back to Windows when no other distro is running.
func Stop(ctx context.Context, w WSL) error {
	tctx, cancel := context.WithTimeout(ctx, stopLimit)
	defer cancel()
	out, err := w.Run(tctx, "--terminate", DistroName)
	if err != nil && tctx.Err() != nil && ctx.Err() == nil {
		// Not done for the user: it stops their other distros too.
		return errors.New("WSL does not respond; save your work in other WSL distros, run wsl --shutdown, and try again")
	}
	if err != nil {
		return fmt.Errorf("wsl --terminate: %w: %s", err, strings.TrimSpace(decodeWSL(out)))
	}
	return nil
}

// ExitCode returns a failed command's own exit code.
func ExitCode(err error) (int, bool) {
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() > 0 {
		return ee.ExitCode(), true
	}
	return 0, false
}
