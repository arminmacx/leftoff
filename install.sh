#!/bin/sh
# leftoff installer for macOS and Linux.
#   curl -fsSL https://raw.githubusercontent.com/arminmacx/leftoff/main/install.sh | sh
# Downloads the right build from the latest GitHub Release, checks it
# against the published checksums, puts it in ~/.local/bin (or $LEFTOFF_BIN)
# and starts `leftoff install`, which asks a few questions.
# LEFTOFF_VERSION=v1.2.3 picks a release; LEFTOFF_BASE_URL a mirror.
set -eu

# LEFTOFF_PLUGIN=1: run by leftoff's Claude Code plugin when it's
# installed. Claude Code reads one line of output, the plugin's folder, and
# shows anything on stderr as a message to check, so progress is dropped
# and only problems are written there.
plugin="${LEFTOFF_PLUGIN:-}"
if [ "$plugin" = 1 ]; then exec 3>&1 1>/dev/null; fi
repo="arminmacx/leftoff"
bin_dir="${LEFTOFF_BIN:-$HOME/.local/bin}"
if [ -n "${LEFTOFF_BASE_URL:-}" ]; then
  base="$LEFTOFF_BASE_URL"
elif [ -n "${LEFTOFF_VERSION:-}" ]; then
  base="https://github.com/$repo/releases/download/$LEFTOFF_VERSION"
else
  base="https://github.com/$repo/releases/latest/download"
fi

fail() { echo "leftoff install: $*" >&2; exit 1; }

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) fail "this script is for macOS and Linux; on Windows use install.ps1 (see the README)" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) fail "no build for this processor ($(uname -m)) yet" ;;
esac

# get_big shows a progress bar while someone watches a terminal.
watched=
if [ "$plugin" != 1 ] && [ -t 2 ]; then watched=1; fi
if command -v curl >/dev/null 2>&1; then
  get() { curl -fsSL "$1" -o "$2"; }
  if [ -n "$watched" ]; then get_big() { curl -fL --progress-bar "$1" -o "$2"; }; else get_big() { get "$1" "$2"; }; fi
elif command -v wget >/dev/null 2>&1; then
  get() { wget -q "$1" -O "$2"; }
  if [ -n "$watched" ] && wget --help 2>&1 | grep -q -- --show-progress; then
    get_big() { wget -q --show-progress "$1" -O "$2"; }
  else get_big() { get "$1" "$2"; }; fi
else
  fail "needs curl or wget"
fi
if command -v sha256sum >/dev/null 2>&1; then
  sum() { sha256sum "$1" | cut -d' ' -f1; }
elif command -v shasum >/dev/null 2>&1; then
  sum() { shasum -a 256 "$1" | cut -d' ' -f1; }
else
  fail "needs sha256sum or shasum to check the download"
fi

name="leftoff_${os}_${arch}"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

echo "Downloading leftoff for ${os}/${arch}…"
get_big "$base/$name.tar.gz" "$tmp/$name.tar.gz" || fail "download failed ($base/$name.tar.gz)"
get "$base/SHA256SUMS" "$tmp/SHA256SUMS" || fail "download failed ($base/SHA256SUMS)"
want="$(grep " $name.tar.gz\$" "$tmp/SHA256SUMS" | cut -d' ' -f1)"
[ -n "$want" ] || fail "the checksum file doesn't list $name.tar.gz"
[ "$(sum "$tmp/$name.tar.gz")" = "$want" ] || fail "the download doesn't match its checksum; nothing was installed"

tar -xzf "$tmp/$name.tar.gz" -C "$tmp"
mkdir -p "$bin_dir"
# Replace by rename, so a running leftoff keeps working until it restarts.
cp "$tmp/$name/leftoff" "$bin_dir/leftoff.new"
chmod 755 "$bin_dir/leftoff.new"
mv "$bin_dir/leftoff.new" "$bin_dir/leftoff"
# leftoff-index reads code into leftoff's code map (versions that have it).
if [ -f "$tmp/$name/leftoff-index" ]; then
  cp "$tmp/$name/leftoff-index" "$bin_dir/leftoff-index.new"
  chmod 755 "$bin_dir/leftoff-index.new"
  mv "$bin_dir/leftoff-index.new" "$bin_dir/leftoff-index"
fi
echo "Installed $("$bin_dir/leftoff" version) in $bin_dir"

# `leftoff install` puts the folder on the PATH; without it, say how.
path_note() {
  case ":$PATH:" in
    *":$bin_dir:"*) ;;
    *) echo "Note: $bin_dir isn't on your PATH yet. Add this line to your shell's profile (~/.profile, ~/.zshrc):"
       echo "  export PATH=\"$bin_dir:\$PATH\"" ;;
  esac
}

if [ "$plugin" = 1 ]; then
  # Memory on this computer, no questions, no other tools touched; the
  # plugin is Claude Code's connection.
  # 3>&-: the helper it starts must not hold Claude Code's output open,
  # or Claude Code waits for it until the install times out.
  if ! LEFTOFF_INSTALL_RELAUNCHED=1 "$bin_dir/leftoff" install -mode local -tools none -yes </dev/null >"$tmp/install.log" 2>&1 3>&-; then
    cat "$tmp/install.log" >&2
    exit 1
  fi
  "$bin_dir/leftoff" claude-plugin -welcome >&3
  exit 0
fi
if [ "${LEFTOFF_SKIP_SETUP:-}" = 1 ]; then
  path_note
  exit 0
fi
# Run piped from curl, this script's input is the download; the questions
# need the terminal.
# leftoff is already in its chosen folder: the installer must not copy it again.
export LEFTOFF_INSTALL_RELAUNCHED=1
if (exec </dev/tty) 2>/dev/null; then
  "$bin_dir/leftoff" install </dev/tty
else
  path_note
  echo "Now run: $bin_dir/leftoff install"
fi
