#!/bin/sh
# Installs kblite (the `kb` binary) from the latest GitHub release.
#   curl -fsSL https://raw.githubusercontent.com/rateau/kblite/main/install.sh | sh
# KBLITE_VERSION=v0.10.0 picks a version, KBLITE_INSTALL_DIR the destination
# (default: ~/.local/bin).
set -eu

repo="rateau/kblite"
dest="${KBLITE_INSTALL_DIR:-$HOME/.local/bin}"

die() { echo "kblite: $*" >&2; exit 1; }

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) die "unsupported system $(uname -s); on Windows use install.ps1" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) die "unsupported processor $(uname -m)" ;;
esac

tag="${KBLITE_VERSION:-}"
if [ -z "$tag" ]; then
  tag=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" |
    sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1)
  [ -n "$tag" ] || die "no release found"
fi

name="kblite_${tag#v}_${os}_${arch}"
base="https://github.com/$repo/releases/download/$tag"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

echo "Downloading kblite $tag for $os/$arch..."
curl -fsSL -o "$tmp/$name.tar.gz" "$base/$name.tar.gz" || die "download failed: $base/$name.tar.gz"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt" || die "checksums download failed"

expected=$(grep " $name.tar.gz\$" "$tmp/checksums.txt" | cut -d ' ' -f 1)
[ -n "$expected" ] || die "no checksum for $name.tar.gz"
if command -v sha256sum >/dev/null 2>&1; then
  actual=$(sha256sum "$tmp/$name.tar.gz" | cut -d ' ' -f 1)
else
  actual=$(shasum -a 256 "$tmp/$name.tar.gz" | cut -d ' ' -f 1)
fi
[ "$expected" = "$actual" ] || die "checksum mismatch, aborting"

tar -xzf "$tmp/$name.tar.gz" -C "$tmp"
mkdir -p "$dest"
cp "$tmp/$name/kb" "$dest/kb"
chmod 755 "$dest/kb"
echo "Installed $dest/kb"

case ":$PATH:" in
  *":$dest:"*) ;;
  *) echo "Add $dest to your PATH, for example: echo 'export PATH=\"$dest:\$PATH\"' >> ~/.profile" ;;
esac

cat <<'NEXT'

Next steps:
  mkdir my-kb && cd my-kb
  kb init            # create a knowledge base here (kb init -encrypt to encrypt it)
  kb model pull      # optional: local embeddings, no API key needed
  kb setup           # connect it to Claude Desktop, Claude Code and Cursor
  kb doctor          # check everything
NEXT
