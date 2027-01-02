#!/usr/bin/env bash
set -euo pipefail

git config --global user.name "ludahomelab"
git config --global user.email "luda.homelab@gmail.com"
version=go1.26.12
sha=625e6b3f7170876645a980a9c5813c1bba8b3182ba2d06f002b8dcbb599b9f1f
dest="$HOME/.local/$version"

mkdir -p "$HOME/.local/bin"

if [[ ! -x "$dest/bin/go" ]]; then
  tmp=$(mktemp -d "$HOME/.local/go-install.XXXXXXXX")
  trap 'rm -rf "$tmp"' EXIT

  curl -fsSL --retry 3 \
    "https://go.dev/dl/$version.linux-amd64.tar.gz" \
    -o "$tmp/go.tgz"

  echo "$sha  $tmp/go.tgz" | sha256sum -c -
  tar -xzf "$tmp/go.tgz" -C "$tmp"
  mv -T "$tmp/go" "$dest"
fi

ln -sfn "$dest/bin/go" "$HOME/.local/bin/go"
ln -sfn "$dest/bin/gofmt" "$HOME/.local/bin/gofmt"

export PATH="$HOME/.local/bin:$PATH"

# Add ~/.local/bin to PATH for later shells; the check stops it being added twice
grep -qxF 'export PATH="$HOME/.local/bin:$PATH"' ~/.bashrc 2>/dev/null \
  || echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc

go version