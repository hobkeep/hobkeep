package system

import (
	"fmt"
	"strings"
)

// dockerUserUnit is the rootless Docker daemon for the service user. It is
// a systemd user unit installed system-wide, with ConditionUser so no other
// user's manager can start it. The settings mirror the unit that
// dockerd-rootless-setuptool.sh writes.
func dockerUserUnit(dockerdRootless string) string {
	return fmt.Sprintf(`# Written by hobkeep system install. Removed by hobkeep system uninstall.
[Unit]
Description=Rootless Docker for hobkeep
Documentation=https://github.com/hobkeep/hobkeep/blob/main/docs/service-user.md
ConditionUser=%s
StartLimitBurst=3
StartLimitIntervalSec=60s

[Service]
Environment=PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin
# Set from the manager's own specifiers, never inherited: a global
# /etc/environment can point XDG_* at the login user's home.
Environment=XDG_RUNTIME_DIR=%%t
Environment=HOME=%%h
Environment=XDG_CONFIG_HOME=%%h/.config
Environment=XDG_DATA_HOME=%%h/.local/share
Environment=XDG_STATE_HOME=%%h/.local/state
Environment=XDG_CACHE_HOME=%%h/.cache
ExecStart=%s
ExecReload=/bin/kill -s HUP $MAINPID
TimeoutSec=0
RestartSec=2
Restart=always
LimitNOFILE=infinity
LimitNPROC=infinity
LimitCORE=infinity
TasksMax=infinity
Delegate=yes
Type=notify
NotifyAccess=all
KillMode=mixed

[Install]
WantedBy=default.target
`, User, dockerdRootless)
}

// tmpfiles makes the folder for GPU descriptions (CDI) early at every boot.
// Rootless Docker sees only what is in /run when it starts, so a folder
// that NVIDIA's service creates later would stay invisible to it.
const tmpfiles = `# Written by hobkeep system install. Removed by hobkeep system uninstall.
d /run/cdi 0755 root root -
`

// engineUnit is the engine, a system service running as the service user.
// The socket directory is group-owned by Group (0750), so members of Group
// can reach the engine and no one else can. The sandbox hides /home,
// /root and other users' runtime directories from the engine and every
// process it starts.
func engineUnit(uid int) string {
	run := fmt.Sprintf("/run/user/%d", uid)
	lines := []string{
		"# Written by hobkeep system install. Removed by hobkeep system uninstall.",
		"[Unit]",
		"Description=hobkeep engine",
		"Documentation=https://github.com/hobkeep/hobkeep/blob/main/docs/service-user.md",
		fmt.Sprintf("Requires=user@%d.service", uid),
		fmt.Sprintf("After=user@%d.service", uid),
		// NVIDIA's service that describes the GPU to Docker, where it is
		// installed: up must not run before it and settle for the CPU.
		"After=nvidia-cdi-refresh.service",
		"",
		"[Service]",
		"Type=simple",
		"User=" + User,
		// The primary group makes systemd create the socket directory as
		// _hobkeep:hobkeep.
		"Group=" + Group,
		"ExecStart=" + BinaryPath + " engine",
		"Restart=on-failure",
		"RestartSec=2",
		"UMask=0077",
		"Environment=HOME=" + HomeDir,
		"Environment=XDG_CONFIG_HOME=" + HomeDir + "/.config",
		"Environment=XDG_DATA_HOME=" + HomeDir + "/.local/share",
		"Environment=XDG_CACHE_HOME=" + HomeDir + "/.cache",
		"Environment=HOBKEEP_HOME=" + DataDir,
		"Environment=HOBKEEP_SOCKET=" + SocketPath,
		"Environment=HOBKEEP_SOCKET_GROUP=" + Group,
		"Environment=XDG_RUNTIME_DIR=" + run,
		"Environment=DOCKER_HOST=unix://" + run + "/docker.sock",
		"RuntimeDirectory=hobkeep",
		"RuntimeDirectoryMode=0750",
		// Sandbox.
		"NoNewPrivileges=yes",
		"CapabilityBoundingSet=",
		"AmbientCapabilities=",
		"ProtectSystem=strict",
		"ReadWritePaths=" + HomeDir,
		// /home, /root and /run/user become empty; only the service user's
		// own runtime directory (its Docker socket) is put back.
		"ProtectHome=tmpfs",
		"BindPaths=" + run,
		"PrivateTmp=yes",
		// Not PrivateDevices: hardware detection reads GPU device nodes.
		"ProtectKernelTunables=yes",
		"ProtectKernelModules=yes",
		"ProtectKernelLogs=yes",
		"ProtectControlGroups=yes",
		"ProtectClock=yes",
		"ProtectHostname=yes",
		"ProtectProc=invisible",
		"RestrictNamespaces=yes",
		"RestrictRealtime=yes",
		"RestrictSUIDSGID=yes",
		"LockPersonality=yes",
		"MemoryDenyWriteExecute=yes",
		"RemoveIPC=yes",
		"SystemCallArchitectures=native",
		"SystemCallFilter=@system-service",
		"SystemCallFilter=~@privileged",
		// A refused call fails with EPERM instead of killing the process.
		"SystemCallErrorNumber=EPERM",
		"RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK",
		"",
		"[Install]",
		"WantedBy=multi-user.target",
		"",
	}
	return strings.Join(lines, "\n")
}
