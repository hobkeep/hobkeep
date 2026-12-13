package hardware

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// Probe is one fixed command hobkeep runs to learn about the hardware.
//
// Probes are the only commands detection runs. They are resolved from a
// fixed list of absolute paths (never $PATH, so a planted binary earlier in
// PATH is ignored), run without a shell, with a minimal environment, a
// timeout and a cap on output size. Their arguments are constants.
type Probe struct {
	// ID names the probe and its fixture file (testdata/<machine>/<ID>.out).
	ID string
	// Paths are candidate absolute paths, tried in order.
	Paths []string
	Args  []string
}

// Probe IDs.
const (
	ProbeNvidiaQuery    = "nvidia-smi-query"
	ProbeNvidiaVersion  = "nvidia-smi-version"
	ProbeNvidiaLoad     = "nvidia-smi-load"
	ProbeLsblk          = "lsblk"
	ProbeDf             = "df"
	ProbeSysctl         = "sysctl"
	ProbeVMStat         = "vm_stat"
	ProbeSPDisplays     = "system_profiler-displays"
	ProbeSPStorage      = "system_profiler-storage"
	ProbeWindowsInvent  = "powershell-inventory"
	nvidiaQueryFields   = "index,name,memory.total,memory.free,driver_version,compute_cap"
	windowsSystemRoot   = `C:\Windows`
	maxProbeOutputBytes = 8 << 20
	probeTimeout        = 24 * time.Second // a first PowerShell start can take over 15 s
)

// windowsInventoryScript gathers everything Windows-side in one PowerShell
// call and emits JSON. It reads only; it changes nothing.
// Importing Storage explicitly matters: left to autoload, Get-PhysicalDisk,
// Get-Volume and Get-Partition each took 13-45 s on a GitHub Windows runner
// with a minimal environment; imported up front the whole script takes ~2.5 s.
const windowsInventoryScript = `$ErrorActionPreference='Stop';` +
	`$ProgressPreference='SilentlyContinue';Import-Module Storage;` +
	`$p=Get-CimInstance Win32_Processor|Select-Object Name,NumberOfCores,NumberOfLogicalProcessors;` +
	`$o=Get-CimInstance Win32_OperatingSystem|Select-Object TotalVisibleMemorySize,FreePhysicalMemory;` +
	`$g=Get-CimInstance Win32_VideoController|Select-Object Name,AdapterCompatibility,DriverVersion;` +
	`$d=Get-PhysicalDisk|Select-Object DeviceId,FriendlyName,MediaType,BusType,Size;` +
	`$v=Get-Volume|Where-Object DriveLetter|Select-Object DriveLetter,FileSystemLabel,FileSystem,Size,SizeRemaining,DriveType;` +
	`$t=Get-Partition|Where-Object DriveLetter|Select-Object DriveLetter,DiskNumber;` +
	`[pscustomobject]@{cpu=@($p);os=$o;gpus=@($g);disks=@($d);volumes=@($v);partitions=@($t)}|ConvertTo-Json -Depth 4 -Compress`

func winPath(rel string) string { return windowsSystemRoot + `\` + rel }

var (
	probeNvidiaQuery = Probe{
		ID: ProbeNvidiaQuery,
		Paths: []string{
			"/usr/bin/nvidia-smi", "/usr/lib/wsl/lib/nvidia-smi", "/usr/local/bin/nvidia-smi",
			winPath(`System32\nvidia-smi.exe`), `C:\Program Files\NVIDIA Corporation\NVSMI\nvidia-smi.exe`,
		},
		Args: []string{"--query-gpu=" + nvidiaQueryFields, "--format=csv,noheader,nounits"},
	}
	probeNvidiaVersion = Probe{ID: ProbeNvidiaVersion, Paths: probeNvidiaQuery.Paths, Args: []string{"--version"}}
	probeNvidiaLoad    = Probe{ID: ProbeNvidiaLoad, Paths: probeNvidiaQuery.Paths, Args: []string{"--query-gpu=index,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw", "--format=csv,noheader,nounits"}}
	probeLsblk         = Probe{
		ID:    ProbeLsblk,
		Paths: []string{"/usr/bin/lsblk", "/bin/lsblk"},
		Args:  []string{"--json", "--bytes", "--output", "NAME,PKNAME,TYPE,ROTA,TRAN,RM,SIZE,MOUNTPOINT,MODEL"},
	}
	probeDf = Probe{
		ID:    ProbeDf,
		Paths: []string{"/usr/bin/df", "/bin/df"},
		Args:  []string{"--portability", "--print-type", "--block-size=1"},
	}
	probeSysctl = Probe{
		ID:    ProbeSysctl,
		Paths: []string{"/usr/sbin/sysctl"},
		Args: []string{"-i", "hw.memsize", "hw.physicalcpu", "hw.logicalcpu", "hw.perflevel0.physicalcpu",
			"machdep.cpu.brand_string", "hw.optional.arm64", "hw.optional.neon",
			"hw.optional.avx2_0", "hw.optional.avx512f"},
	}
	probeVMStat     = Probe{ID: ProbeVMStat, Paths: []string{"/usr/bin/vm_stat"}}
	probeSPDisplays = Probe{ID: ProbeSPDisplays, Paths: []string{"/usr/sbin/system_profiler"}, Args: []string{"SPDisplaysDataType", "-json"}}
	probeSPStorage  = Probe{ID: ProbeSPStorage, Paths: []string{"/usr/sbin/system_profiler"}, Args: []string{"SPStorageDataType", "-json"}}
	probeWindows    = Probe{
		ID: ProbeWindowsInvent,
		Paths: []string{
			winPath(`System32\WindowsPowerShell\v1.0\powershell.exe`),
			// Reached through WSL2 interop to see the Windows host from inside
			// WSL. Only run when Detect has established it is inside WSL2.
			"/mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe",
		},
		Args: []string{"-NoProfile", "-NonInteractive", "-NoLogo", "-Command", windowsInventoryScript},
	}
)

// ErrProbeUnavailable means the probe's tool is not installed.
var ErrProbeUnavailable = errors.New("probe tool not installed")

// Runner runs probes. ExecRunner runs them for real; tests use fixtures.
type Runner interface {
	Run(ctx context.Context, p Probe) ([]byte, error)
}

// ExecRunner runs probes as real processes.
type ExecRunner struct {
	// Stat is used to find a probe's binary; defaults to os.Stat.
	Stat func(string) (fs.FileInfo, error)
}

// Run executes the first existing candidate path of p.
func (r ExecRunner) Run(ctx context.Context, p Probe) ([]byte, error) {
	path, err := r.resolve(p)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	// #nosec G204 -- path comes from the probe's fixed absolute list and args are constants; no shell.
	cmd := exec.CommandContext(ctx, path, p.Args...)
	cmd.Env = probeEnv()
	cmd.Stdin = nil
	stdout := &cappedBuffer{max: maxProbeOutputBytes}
	stderr := &cappedBuffer{max: 4 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = time.Second

	runErr := cmd.Run()
	if stdout.overflow {
		return nil, fmt.Errorf("%s: output larger than %d bytes", p.ID, maxProbeOutputBytes)
	}
	if runErr != nil {
		// sysctl -i and friends may exit non-zero after printing useful
		// output; let the parser decide if what we got is usable.
		if stdout.Len() > 0 && ctx.Err() == nil {
			return stdout.Bytes(), nil
		}
		msg := bytes.TrimSpace(stderr.Bytes())
		return nil, fmt.Errorf("%s: %w: %s", p.ID, runErr, msg)
	}
	return stdout.Bytes(), nil
}

func (r ExecRunner) resolve(p Probe) (string, error) {
	stat := r.Stat
	if stat == nil {
		stat = os.Stat
	}
	for _, c := range p.Paths {
		if !filepath.IsAbs(c) {
			continue
		}
		if fi, err := stat(c); err == nil && fi.Mode().IsRegular() {
			return c, nil
		}
	}
	return "", fmt.Errorf("%s: %w", p.ID, ErrProbeUnavailable)
}

// probeEnv is a minimal, predictable environment: C locale so numbers and
// headers parse, and a fixed PATH for any helper the tool itself execs.
func probeEnv() []string {
	env := []string{"LC_ALL=C", "LANG=C"}
	if runtime.GOOS == "windows" {
		env = append(env, "PATH="+winPath("System32"))
	} else {
		env = append(env, "PATH=/usr/bin:/bin:/usr/sbin:/sbin")
	}
	// PowerShell and nvidia-smi.exe need these on Windows.
	for _, k := range []string{
		"SystemRoot", "SystemDrive", "windir", "TEMP", "TMP", "ProgramFiles", "ProgramData",
		"PSModulePath", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "HOMEDRIVE", "HOMEPATH",
		"PROCESSOR_ARCHITECTURE", "NUMBER_OF_PROCESSORS", "ComSpec", "PATHEXT",
	} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

type cappedBuffer struct {
	bytes.Buffer
	max      int
	overflow bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); len(p) > room {
		b.overflow = true
		if room > 0 {
			b.Buffer.Write(p[:room])
		}
		return len(p), nil // keep draining so the child never blocks
	}
	return b.Buffer.Write(p)
}
