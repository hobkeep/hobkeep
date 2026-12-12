#!/bin/sh
# Tests install.sh against a local stand-in for a release. A fake curl (and
# cosign) on PATH serve the files, so the script under test runs unmodified.
# Usage: test.sh DIST (a folder holding this host's hobkeep-OS-ARCH binary)
set -eu
here=$(cd "$(dirname "$0")" && pwd)
dist=$(cd "$1" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export FAKE_RELEASE="$work/release"
mkdir -p "$FAKE_RELEASE" "$work/bin" "$work/signed"
cp "$dist"/hobkeep-* "$FAKE_RELEASE/"
if command -v sha256sum >/dev/null 2>&1; then
	(cd "$FAKE_RELEASE" && sha256sum hobkeep-* >SHA256SUMS)
else
	(cd "$FAKE_RELEASE" && shasum -a 256 hobkeep-* >SHA256SUMS)
fi
echo bundle >"$FAKE_RELEASE/SHA256SUMS.sigstore.json"

cat >"$work/bin/curl" <<'SH'
#!/bin/sh
out= url=
while [ $# -gt 0 ]; do
	case $1 in
	-o) out=$2; shift ;;
	-w | --proto) shift ;;
	https://*) url=$1 ;;
	esac
	shift
done
case $url in
*/releases/latest) printf '%s' "https://github.com/hobkeep/hobkeep/releases/tag/v0.0.1" ;;
https://github.com/hobkeep/hobkeep/releases/download/v0.0.1/*) cp "$FAKE_RELEASE/${url##*/}" "$out" ;;
*) echo "unexpected URL $url" >&2; exit 22 ;;
esac
SH
cat >"$work/signed/cosign" <<'SH'
#!/bin/sh
case "$*" in
*"release.yml@refs/tags/v0.0.1 "*) ;;
*) exit 3 ;;
esac
echo "fake cosign: exit ${FAKE_COSIGN_EXIT:-0}" >&2
exit "${FAKE_COSIGN_EXIT:-0}"
SH
chmod +x "$work/bin/curl" "$work/signed/cosign"
plain="$work/bin:/usr/bin:/bin:/usr/sbin:/sbin"
signed="$work/signed:$plain"

fail() { echo "FAIL: $*" >&2; exit 1; }
n=0
run() { # run PATH args...: installs into a fresh folder
	n=$((n + 1))
	dir="$work/out$n"
	p=$1
	shift
	PATH="$p" sh "$here/install.sh" --dir "$dir" "$@" >"$work/log" 2>&1
}
refused() { # refused TEXT PATH args...
	want=$1
	shift
	if run "$@"; then fail "installed, want: $want"; fi
	grep -q "$want" "$work/log" || { cat "$work/log"; fail "no '$want'"; }
	[ ! -e "$dir/hobkeep" ] || fail "refused but left a binary"
}

run "$plain" || { cat "$work/log"; fail "install"; }
"$dir/hobkeep" version | grep -q v0.0.1 || fail "installed binary does not run"
run "$signed" --require-signature || { cat "$work/log"; fail "signed install"; }
grep -q "Signature verified" "$work/log" || fail "signature not checked"
export FAKE_COSIGN_EXIT=1
refused "does not verify" "$signed"
export FAKE_COSIGN_EXIT=0
refused "require-signature" "$plain" --require-signature
refused "bad version" "$plain" --version latest
for f in "$FAKE_RELEASE"/hobkeep-*; do printf x >>"$f"; done
refused "checksum mismatch" "$plain"
: >"$FAKE_RELEASE/SHA256SUMS"
refused "not in SHA256SUMS" "$plain"
echo "install.sh: all tests passed"
