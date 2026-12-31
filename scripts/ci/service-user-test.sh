#!/usr/bin/env bash
# CI test for `hobkeep system install` (issue #17) on a real Ubuntu runner:
# the engine runs as _hobkeep with its own rootless Docker, the login user
# reaches it through the group socket without sudo, nothing runs as the
# login user, the service user and its containers cannot read the login
# user's files, and uninstall leaves nothing behind.
#
# With HOBKEEP_FAKE_GPU=1, after wsl-gpu/setup.sh, it also checks that an
# NVIDIA GPU passed in the way WSL does it reaches the model runtime. With
# HOBKEEP_FAKE_GPU=amd or intel, after internal/stack/testdata/fake-vulkan.sh,
# it checks that the stand-in card's render node reaches it, through the
# udev rule's ACL entry.
set -euo pipefail

bin=$1
vulkan=
case "${HOBKEEP_FAKE_GPU:-}" in
amd)
  vulkan=1 node=/dev/dri/renderD128 card="AMD GPU (device 0x744c)"
  rule='ATTRS{vendor}=="0x1002", RUN+='
  ;;
intel)
  vulkan=1 node=/dev/dri/renderD129 card="Intel Arc B580"
  rule='ATTRS{vendor}=="0x8086", ATTRS{device}=="'
  ;;
esac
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

if [ "${HOBKEEP_FAKE_GPU:-}" = 1 ]; then
  step "NVIDIA's service describes the GPU after Docker started, as it may at boot"
  [ -z "$(ls -A /run/cdi)" ] || fail "/run/cdi is not empty before the refresh"
  sudo systemctl restart nvidia-cdi-refresh.service
  cat /run/cdi/nvidia.yaml
  for _ in $(seq 20); do
    asvc docker info --format '{{json .DiscoveredDevices}}' | grep -q 'nvidia.com/gpu=all' && break
    sleep 1
  done
  asvc docker info --format '{{json .DiscoveredDevices}}' | tee /dev/stderr | grep -q 'nvidia.com/gpu=all' || fail "rootless Docker does not see the GPU"
fi

if [ -n "$vulkan" ]; then
  step "system install wrote the rule that lets _hobkeep open the card's render node"
  hkuid=$(id -u _hobkeep)
  line=$(grep -F "$rule" /etc/udev/rules.d/70-hobkeep-gpu.rules) || fail "no GPU rule for $card"
  case "$line" in *'RUN+="/usr/bin/setfacl -m u:'"$hkuid"':rw $devnode"') ;; *) fail "the GPU rule is not for uid $hkuid: $line" ;; esac
  [ "${HOBKEEP_FAKE_GPU}" = amd ] || case "$line" in *'|0xe20b|'*) ;; *) fail "the Arc rule leaves out the B580: $line" ;; esac
  # The engine, which detects the hardware, sees the stand-in card.
  sudo mkdir -p /etc/systemd/system/hobkeep-engine.service.d
  printf '[Service]\nBindReadOnlyPaths=/run/hobkeep-fake-drm:/sys/class/drm\n' | sudo tee /etc/systemd/system/hobkeep-engine.service.d/fake-vulkan.conf
  sudo systemctl daemon-reload
  sudo systemctl restart hobkeep-engine
  for _ in $(seq 40); do [ -S /run/hobkeep/engine.sock ] && break; sleep 0.5; done
fi

step "hobkeep up through the service (as $USER, no sudo)"
port=7300
hk() { sg hobkeep -c "$bin $*"; }
hk up --port "$port" 2>&1 | tee "$RUNNER_TEMP/up1.txt"
grep -q "Password:" "$RUNNER_TEMP/up1.txt" || fail "first up printed no admin password"
if [ -n "$vulkan" ]; then
  # The stand-in node is root-only and, having no kernel device behind it,
  # gets no udev event: up must refuse it and use the CPU.
  grep -q "cannot open $node" "$RUNNER_TEMP/up1.txt" || fail "up did not say it cannot open the render node"
  grep -q "Runs on: the CPU" "$RUNNER_TEMP/up1.txt" || fail "up used a GPU it cannot open"
  # What the rule does when a real card appears.
  sudo setfacl -m "u:$hkuid:rw" "$node"
fi
pgrep -u "$USER" -af 'docker compose|llama-swap|open-webui' && fail "stack processes run as $USER"

step "pull the test model through the service (verified download, no sudo)"
model=stories15M-q4_0
hk models pull stories15m-q4_0
s=$(sudo stat -c "%U %a" "/var/lib/hobkeep/data/models/$model.gguf"); [ "$s" = "_hobkeep 600" ] || fail "model file: $s"
echo "66967fbece6dbe97886593fdbb73589584927e29119ec31f08090732d1861739  /var/lib/hobkeep/data/models/$model.gguf" | sudo sha256sum -c -
sudo sh -c 'cat /var/lib/hobkeep/data/logs/egress/egress-downloader-*.jsonl' | tee /dev/stderr | grep -q '"dest":"huggingface.co"' || fail "the download is not in the egress log"
# The same log through the engine, without sudo: the CLI cannot read it.
[ -r /var/lib/hobkeep/data/logs/egress ] && fail "the egress log is readable by $USER"
hk egress watch --all --follow=false --json | tee /dev/stderr | grep -q '"dest":"huggingface.co"' || fail "egress watch through the engine misses the download"
hk models list
hk models verify || fail "models verify failed on a fresh download"
hk storage
# Every check passes on the service install, the live egress probe
# included (rootless Docker as _hobkeep).
hk doctor || fail "hobkeep doctor found a failing check on the service install"
hk doctor --json | jq -e '.results[] | select(.id=="egress") | .status=="pass"' || fail "the live egress probe did not pass"
hk storage estimate stories15m-q4_0
hk up --port "$port" 2>&1 | tee "$RUNNER_TEMP/up2.txt"
if [ "${HOBKEEP_FAKE_GPU:-}" = 1 ]; then
  grep -q "Runs on: NVIDIA GeForce RTX 5060 Ti" "$RUNNER_TEMP/up2.txt" || fail "up did not pick the GPU"
  asvc docker exec llama-swap ls -l /dev/dxg || fail "no /dev/dxg in the runtime"
  # What CUDA programs look up by name: the cache NVIDIA's hook writes.
  asvc docker exec llama-swap ldconfig -p | tee /dev/stderr | grep -q 'libcuda.so.1 .*/usr/lib/wsl/drivers/' || fail "the runtime cannot find the driver's CUDA library"
  for c in hobkeep-dns hobkeep-edge open-webui; do
    r=$(asvc docker inspect --format '{{json .HostConfig.DeviceRequests}}' "$c")
    case "$r" in null | "[]") ;; *) fail "$c has devices: $r" ;; esac
  done
fi
if [ -n "$vulkan" ]; then
  grep -qF "Runs on: $card (Vulkan, experimental)" "$RUNNER_TEMP/up2.txt" || fail "up did not pick $card"
  asvc docker inspect --format '{{.Config.Image}}' llama-swap | grep -q 'llama-swap:v275-vulkan-' || fail "the runtime is not the Vulkan image"
  d=$(asvc docker inspect --format '{{json .HostConfig.Devices}}' llama-swap)
  [ "$d" = "[{\"PathOnHost\":\"$node\",\"PathInContainer\":\"$node\",\"CgroupPermissions\":\"rw\"}]" ] || fail "runtime devices: $d"
  for c in hobkeep-dns hobkeep-edge open-webui; do
    r=$(asvc docker inspect --format '{{json .HostConfig.Devices}}' "$c")
    case "$r" in null | "[]") ;; *) fail "$c has devices: $r" ;; esac
  done
fi

step "a per-app key through the service, and a chat completion through the edge"
key=$(hk keys create --label ci --models "$model" 2>/dev/null | head -n1)
case "$key" in hobkeep_*) ;; *) fail "no key: $key" ;; esac
hk keys list
sleep 1
out=$(curl -sS -m 300 -H "Host: api.hobkeep.localhost:$port" -H "Authorization: Bearer $key" -H 'Content-Type: application/json' \
  -d "{\"model\":\"$model\",\"messages\":[{\"role\":\"user\",\"content\":\"Once upon a time\"}],\"max_tokens\":16}" \
  "http://127.0.0.1:$port/v1/chat/completions")
echo "$out" | grep -q '"choices"' || fail "chat completion: $out"
code=$(curl -s -o /dev/null -w '%{http_code}' -H "Host: api.hobkeep.localhost:$port" "http://127.0.0.1:$port/v1/models")
[ "$code" = 401 ] || fail "no key: $code"
asvc curl -sS -H "Host: admin.hobkeep.localhost:$port" -H "Authorization: Bearer $(sudo cat /var/lib/hobkeep/data/secrets/edge-admin-token)" "http://127.0.0.1:$port/metrics" | tee /tmp/hobkeep-metrics | grep '^hobkeep_model_' | grep -v _bucket
awk '$1 ~ /^hobkeep_model_output_tokens_total/ && $2 > 0 {ok=1} END {exit !ok}' /tmp/hobkeep-metrics || fail "the answer's tokens were not counted"
hk status
n=$(hk status --json | grep -c '"state": "running"')
[ "$n" = 4 ] || fail "$n services running, want 4"
for c in hobkeep-dns hobkeep-edge llama-swap open-webui; do
  asvc docker inspect --format '{{.Name}} {{json .HostConfig.CapDrop}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.Privileged}}' "$c" | tee /dev/stderr | grep -q '\["ALL"\] true false' || fail "$c baseline"
done
if asvc docker exec open-webui curl -sS -m 5 -o /dev/null https://example.com/ 2>/dev/null; then fail "open-webui reached the internet"; fi

step "the dashboard's chat page: the engine's own key, a streamed answer"
page() { sg hobkeep -c "curl -sS -N -m 300 --unix-socket /run/hobkeep/engine.sock -H 'Content-Type: application/json' $*"; }
page http://hobkeep/v1/chat/models | tee /dev/stderr | grep -q "\"$model\"" || fail "the chat page has no models"
echo "{\"model\":\"$model\",\"messages\":[{\"role\":\"user\",\"content\":\"Once upon a time\"}]}" >/tmp/hobkeep-page.json
page -o /tmp/hobkeep-stream -d @/tmp/hobkeep-page.json http://hobkeep/v1/chat
head -c 600 /tmp/hobkeep-stream; echo
[ "$(grep -c '"delta"' /tmp/hobkeep-stream)" -gt 2 ] || fail "the chat page's answer did not stream"
grep -q '^data: \[DONE\]' /tmp/hobkeep-stream || fail "the chat page's answer has no end"
hk keys list | grep hobkeep-chat || fail "no key for the chat page"

step "game mode stops the runtime, refuses requests, and resumes"
ask() {
  curl -sS -m 300 -o /tmp/hobkeep-answer -w '%{http_code}' -H "Host: api.hobkeep.localhost:$port" -H "Authorization: Bearer $key" -H 'Content-Type: application/json' \
    -d "{\"model\":\"$model\",\"messages\":[{\"role\":\"user\",\"content\":\"Hi\"}],\"max_tokens\":4}" "http://127.0.0.1:$port/v1/chat/completions"
}
hk game on --reason cs2.exe
[ "$(asvc docker inspect -f '{{.State.Running}}' llama-swap)" = false ] || fail "the runtime still runs in game mode"
! pgrep -f llama-server >/dev/null || fail "a model is still loaded in game mode"
code=$(ask); [ "$code" = 503 ] || fail "request in game mode: $code"
page -d @/tmp/hobkeep-page.json http://hobkeep/v1/chat | tee /dev/stderr | grep -qi "game" || fail "the chat page does not say that game mode is on"
hk status | grep "Game mode is on" | grep -q cs2.exe || fail "status does not show game mode"
if hk up --port "$port"; then fail "up ended game mode"; fi
hk game off
code=$(ask); [ "$code" = 200 ] || fail "request after game mode: $code $(cat /tmp/hobkeep-answer)"

step "game mode follows a pretend game"
hk game add hobkeep-pretend-game
running() { [ "$(asvc docker inspect -f '{{.State.Running}}' llama-swap)" = "$1" ]; }
within() { for _ in $(seq "$1"); do if running "$2"; then return 0; fi; sleep 1; done; return 1; }
hk game watch & watcher=$!
sleep 5
running true || fail "game mode without a game"
(exec -a hobkeep-pretend-game python3 -c 'import time; time.sleep(25)') &
within 20 false || fail "the runtime still runs during the game"
hk game status
within 60 true || fail "the runtime did not come back after the game"
kill "$watcher" 2>/dev/null || true
code=$(ask); [ "$code" = 200 ] || fail "request after the game: $code $(cat /tmp/hobkeep-answer)"

step "dashboards: off by default, behind the edge with a login, no internet"
hk up --port "$port" --dashboards | tee /tmp/hobkeep-up
dash=$(awk '/Password:/ {print $2}' /tmp/hobkeep-up | tail -n1)
n=$(hk status --json | grep -c '"state": "running"')
[ "$n" = 6 ] || fail "$n services running with dashboards, want 6"
for c in hobkeep-prometheus hobkeep-grafana; do
  asvc docker inspect --format '{{.Name}} {{json .HostConfig.CapDrop}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.Privileged}} {{json .NetworkSettings.Ports}}' "$c" | tee /dev/stderr | grep '\["ALL"\] true false' | grep -vq HostPort || fail "$c baseline"
done
grafana() { curl -sS -m 10 -H "Host: dash.hobkeep.localhost:$port" "$@"; }
for _ in $(seq 60); do [ "$(grafana -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/api/health")" = 200 ] && break; sleep 2; done
code=$(grafana -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/api/search"); [ "$code" = 401 ] || fail "Grafana without a login: $code"
grafana -u "admin:$dash" "http://127.0.0.1:$port/api/search" | grep -q '"uid":"hobkeep"' || fail "no hobkeep dashboard"
code=$(ask); [ "$code" = 200 ] || fail "request with dashboards: $code"
for _ in $(seq 30); do
  tokens=$(grafana -u "admin:$dash" "http://127.0.0.1:$port/api/datasources/proxy/uid/hobkeep/api/v1/query?query=sum(hobkeep_model_output_tokens_total)")
  echo "$tokens" | grep -q '"value":\[' && break; sleep 2
done
echo "$tokens" | grep -q '"value":\[' || fail "Prometheus has no token counts: $tokens"
for _ in $(seq 30); do
  mem=$(grafana -u "admin:$dash" "http://127.0.0.1:$port/api/datasources/proxy/uid/hobkeep/api/v1/query?query=hobkeep_host_memory_available_bytes")
  echo "$mem" | grep -q '"value":\[' && break; sleep 2
done
echo "$mem" | grep -q '"value":\[' || fail "no load in Prometheus: $mem"
if [ "${HOBKEEP_FAKE_GPU:-}" = 1 ]; then
  sudo cat /var/lib/hobkeep/data/state/edge/load.json; echo
  sudo jq -e '.gpus[0].busy_percent == 42 and .gpus[0].celsius == 61' /var/lib/hobkeep/data/state/edge/load.json >/dev/null || fail "the GPU's load is missing"
fi
for _ in $(seq 25); do
  curl -sS -o /dev/null -H "Host: api.hobkeep.localhost:$port" -H "Authorization: Bearer $(head -c 12 /dev/urandom | base64)" "http://127.0.0.1:$port/v1/models"
done
code=$(curl -sS -o /dev/null -w '%{http_code}' -X POST -H "Host: dash.hobkeep.localhost:$port" -H "Origin: http://evil.example" "http://127.0.0.1:$port/login")
[ "$code" = 403 ] || fail "another website's request: $code"
for _ in $(seq 30); do
  alerts=$(grafana -u "admin:$dash" "http://127.0.0.1:$port/api/datasources/proxy/uid/hobkeep/api/v1/query?query=ALERTS")
  echo "$alerts" | grep "Another website" | grep -q "without a valid API key" && break; sleep 2
done
echo "$alerts"
echo "$alerts" | grep -q "Another website tried to use hobkeep" || fail "no alert for another website"
echo "$alerts" | grep -q "Many requests without a valid API key" || fail "no alert for wrong keys"
if asvc docker exec hobkeep-grafana curl -sS -m 5 -o /dev/null https://grafana.com/ 2>/dev/null; then fail "Grafana reached the internet"; fi
hk doctor || fail "doctor fails with the dashboards on"
hk up --port "$port" --dashboards=false
n=$(hk status --json | grep -c '"state": "running"')
[ "$n" = 4 ] || fail "$n services running after turning the dashboards off, want 4"

step "logs: readable without access to Docker"
for _ in $(seq 30); do code=$(ask); [ "$code" = 200 ] && break; sleep 2; done
[ "$code" = 200 ] || fail "request before reading the logs: $code"
hk logs edge -n 20 | tee /tmp/hobkeep-logs
grep -q '"host":"api"\|host=api' /tmp/hobkeep-logs || fail "no request in the edge's log"
for s in llama-swap open-webui dns; do hk logs "$s" -n 5 | head -5; done
if hk logs postgres; then fail "logs of an unknown service"; fi

step "web dashboard: one link, one tab, and no more than it needs"
hk ui --port 7099 >/tmp/hobkeep-ui & ui=$!
for _ in $(seq 20); do link=$(grep -o 'http://127.0.0.1:7099/#.*' /tmp/hobkeep-ui) && break; sleep 0.5; done
[ -n "$link" ] || fail "hobkeep ui printed no link"
uicode() { curl -sS -o /dev/null -w '%{http_code}' -m 20 "$@"; }
[ "$(uicode http://127.0.0.1:7099/v1/stack/status)" = 401 ] || fail "the web dashboard answers without a token"
tok=$(curl -sS --data "${link#*#}" http://127.0.0.1:7099/session | jq -r .token)
[ "$(uicode --data "${link#*#}" http://127.0.0.1:7099/session)" = 401 ] || fail "the link works twice"
curl -sS -H "Authorization: Bearer $tok" http://127.0.0.1:7099/v1/stack/status | jq -e 'map(select(.state == "running")) | length == 4' || fail "the web dashboard does not show the stack"
[ "$(uicode -H "Authorization: Bearer $tok" http://127.0.0.1:7099/v1/keys)" = 404 ] || fail "the web dashboard reaches API keys"
[ "$(uicode -H "Authorization: Bearer $tok" -H 'Host: evil.example:7099' http://127.0.0.1:7099/v1/stack/status)" = 421 ] || fail "the web dashboard answers to another name"
pkill -TERM -u "$USER" -x hobkeep || fail "hobkeep ui is not running"
wait "$ui" || fail "hobkeep ui did not stop cleanly"

hk down
[ -z "$(asvc docker ps -q --filter label=io.hobkeep.managed=true)" ] || fail "containers left after down"

step "uninstall"
if [ -n "$vulkan" ]; then
  sudo rm -r /etc/systemd/system/hobkeep-engine.service.d
fi
sudo "$bin" system uninstall --yes
! id _hobkeep 2>/dev/null || fail "_hobkeep still exists"
! getent group hobkeep >/dev/null || fail "hobkeep group still exists"
! grep -q '^_hobkeep:' /etc/subuid /etc/subgid || fail "subordinate ids left"
for p in /etc/systemd/system/hobkeep-engine.service /etc/systemd/user/hobkeep-docker.service /etc/tmpfiles.d/hobkeep.conf /usr/local/lib/hobkeep /etc/hobkeep /var/lib/hobkeep /run/hobkeep; do
  [ ! -e "$p" ] || fail "$p left behind"
done
! systemctl is-enabled --quiet hobkeep-engine 2>/dev/null || fail "engine unit still enabled"
if [ -n "$vulkan" ]; then
  [ ! -e /etc/udev/rules.d/70-hobkeep-gpu.rules ] || fail "the GPU rule is left behind"
  ! getfacl -n "$node" 2>/dev/null | grep -q "^user:$hkuid:" || fail "the render node keeps _hobkeep's ACL entry"
fi
echo; echo "PASS"
