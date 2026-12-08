#!/bin/sh
# Downloads the Speakeasy ceremony app for this computer, checks its
# SHA-256 against the release's SHA256SUMS, and runs it.
#   curl -fsSL @BASE_URL@/install.sh | sh
set -eu
BASE=@BASE_URL@
case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) echo "This installer is for macOS and Linux. On Windows use install.ps1." >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) echo "Unsupported processor: $(uname -m)" >&2; exit 1 ;;
esac
bin=speakeasy-ceremony-$os-$arch
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
echo "Downloading the Speakeasy ceremony app (@VERSION@, $os $arch)..."
curl -fsSL -o "$dir/$bin" "$BASE/$bin"
curl -fsSL -o "$dir/SHA256SUMS" "$BASE/SHA256SUMS"
want=$(grep " $bin\$" "$dir/SHA256SUMS" | cut -d' ' -f1)
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$dir/$bin" | cut -d' ' -f1)
else
  got=$(shasum -a 256 "$dir/$bin" | cut -d' ' -f1)
fi
if [ -z "$want" ] || [ "$want" != "$got" ]; then
  echo "The download does not match SHA256SUMS; not running it." >&2
  exit 1
fi
chmod +x "$dir/$bin"
# Read answers from the keyboard even when this script came through a pipe.
if [ -r /dev/tty ]; then
  "$dir/$bin" "$@" </dev/tty
else
  "$dir/$bin" "$@"
fi
