#!/usr/bin/env bash
# CI test for `hobkeep system install` (issue #17) on a real Ubuntu runner:
# the engine runs as _hobkeep with its own rootless Docker, the login user
# reaches it through the group socket without sudo, nothing runs as the
# login user, the service user and its containers cannot read the login
# user's files, and uninstall leaves nothing behind.
set -euo pipefail

bin=$1
fail() { echo "FAIL: $*" >&2; exit 1; }
step() { echo; echo "== $*"; }

step "install"
id "$USER"; getent passwd "$USER"; grep -c "^$USER:" /etc/passwd || true
sudo "$bin" system install --login-user "$USER"

step "accounts and sockets"
id _hobkeep
getent group hobkeep | grep -qw "$USER" || fail "$USER not in the hobkeep group"
[ "$(getent passwd _hobkeep | cut -d: -f7)" = /usr/sbin/nologin ] || fail "_hobkeep has a login shell"
systemctl is-active --quiet hobkeep-engine || fail "engine not active"
[ "$(stat -c '%U:%G %a' /run/hobkeep)" = "_hobkeep:hobkeep 750" ] || fail "socket dir: $(stat -c '%U:%G %a' /run/hobkeep)"
s=$(sudo stat -c "%U:%G %a" /run/hobkeep/engine.sock); [ "$s" = "_hobkeep:hobkeep 660" ] || fail "socket: $s"
[ "$(stat -c '%U %a' /usr/local/lib/hobkeep/hobkeep)" = "root 755" ] || fail "binary not root-owned"

step "the login user reaches the engine without sudo"
out=$(sg hobkeep -c "$bin version --json")
echo "$out"
echo "$out" | grep -q '"api_version"' || fail "engine not reachable through the group socket"

step "a user outside the group is refused"
sudo useradd --no-create-home --shell /usr/sbin/nologin hk-outsider
out=$(sudo -u hk-outsider /usr/local/lib/hobkeep/hobkeep version --json --socket /run/hobkeep/engine.sock)
echo "$out"
echo "$out" | grep -q '"api_version"' && fail "outsider reached the engine"
echo "$out" | grep -q '"engine_error"' || fail "outsider check did not run"
sudo userdel hk-outsider

step "nothing hobkeep runs as $USER"
if pgrep -u "$USER" -af 'hobkeep engine|dockerd|rootlesskit|containerd'; then
  fail "a hobkeep process runs as $USER"
fi
pgrep -u _hobkeep -af 'rootlesskit|dockerd' || fail "rootless Docker not running as _hobkeep"
pgrep -u _hobkeep -af 'hobkeep engine' || fail "engine not running as _hobkeep"

uid=$(id -u _hobkeep)
asvc() { sudo -u _hobkeep env -i HOME=/var/lib/hobkeep PATH=/usr/bin:/bin XDG_RUNTIME_DIR=/run/user/$uid DOCKER_HOST=unix:///run/user/$uid/docker.sock "$@"; }

step "rootless Docker for _hobkeep"
asvc docker info --format '{{json .SecurityOptions}}' | tee /dev/stderr | grep -q rootless || fail "Docker for _hobkeep is not rootless"

step "escape checks: a planted file in $USER's home"
canary="$HOME/hobkeep-canary"
echo "canary $(date +%s)" > "$canary"
chmod 600 "$canary"
if asvc cat "$canary" 2>/dev/null; then fail "_hobkeep can read $canary"; fi
if asvc docker run --rm --pull missing -v "$HOME:/h:ro" busybox:1.37 cat /h/hobkeep-canary 2>/dev/null; then
  fail "a container of _hobkeep read $canary"
fi
if asvc docker run --rm --privileged -v /:/host:ro busybox:1.37 cat "/host$canary" 2>/dev/null; then
  fail "a privileged container of _hobkeep read $canary through /"
fi
pid=$(systemctl show -p MainPID --value hobkeep-engine)
[ -z "$(sudo ls -A "/proc/$pid/root/home")" ] || fail "/home is visible to the engine"
rm -f "$canary"

step "uninstall"
sudo "$bin" system uninstall --yes
! id _hobkeep 2>/dev/null || fail "_hobkeep still exists"
! getent group hobkeep >/dev/null || fail "hobkeep group still exists"
! grep -q '^_hobkeep:' /etc/subuid /etc/subgid || fail "subordinate ids left"
for p in /etc/systemd/system/hobkeep-engine.service /etc/systemd/user/hobkeep-docker.service /usr/local/lib/hobkeep /etc/hobkeep /var/lib/hobkeep /run/hobkeep; do
  [ ! -e "$p" ] || fail "$p left behind"
done
! systemctl is-enabled --quiet hobkeep-engine 2>/dev/null || fail "engine unit still enabled"
echo; echo "PASS"
