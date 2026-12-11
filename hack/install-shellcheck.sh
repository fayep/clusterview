#!/usr/bin/env bash
# Downloads a shellcheck release binary for this machine.
#
#   hack/install-shellcheck.sh VERSION DEST     e.g. v0.10.0 bin/shellcheck-v0.10.0
set -euo pipefail
version=${1:?usage: install-shellcheck.sh VERSION DEST}
dest=${2:?usage: install-shellcheck.sh VERSION DEST}

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$(uname -m)" in
  arm64 | aarch64) arch=aarch64 ;;
  x86_64 | amd64) arch=x86_64 ;;
  *) echo "unsupported architecture: $(uname -m)" >&2; exit 1 ;;
esac

tmp=$(mktemp -d)
trap 'rm -r -- "$tmp"' EXIT
curl -fsSL "https://github.com/koalaman/shellcheck/releases/download/${version}/shellcheck-${version}.${os}.${arch}.tar.xz" \
  | tar -xJ -C "$tmp"
install -m 0755 "$tmp/shellcheck-${version}/shellcheck" "$dest"
