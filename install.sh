#!/usr/bin/env bash
# Builds Tiramisu from this checkout and installs it for the current user.
# For Debian-based Linux (Ubuntu, Mint, ...). Safe to run again to update.
set -euo pipefail

APP_ID=com.tiramisu.app
ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
DATA=${XDG_DATA_HOME:-$HOME/.local/share}
BIN_DIR=$HOME/.local/bin
BIN=$BIN_DIR/tiramisu
ICON=$DATA/icons/hicolor/256x256/apps/$APP_ID.png
DESKTOP=$DATA/applications/$APP_ID.desktop
GO_DIR=$DATA/tiramisu-go   # only used when there is no recent enough Go

usage() {
  cat <<USAGE
Usage: ./install.sh [option]

  (none)        install missing packages, build, and install Tiramisu
  --yes         the same, without apt asking for confirmation
  --no-deps     don't install system packages (no sudo needed)
  --uninstall   remove what this script installed, except system packages;
                your sessions and settings in ~/.tiramisu are kept
  --help        show this help

Set GO_VERSION (for example GO_VERSION=1.24.2) to choose which Go is
downloaded when yours is missing or too old. The default is the latest.
USAGE
}

say()  { printf '\n==> %s\n' "$*"; }
die()  { printf 'Error: %s\n' "$*" >&2; exit 1; }
have() { command -v "$1" >/dev/null 2>&1; }

refresh_menu() {
  if have update-desktop-database; then
    update-desktop-database "$DATA/applications" 2>/dev/null || true
  fi
  if have gtk-update-icon-cache; then
    gtk-update-icon-cache -qtf "$DATA/icons/hicolor" 2>/dev/null || true
  fi
}

install_packages() {
  have apt-get || die "this needs apt. Install the packages listed in README.md yourself, then use --no-deps."
  local missing=() p
  for p in gcc libc6-dev pkg-config libgl1-mesa-dev xorg-dev libxxf86vm-dev curl ca-certificates git; do
    [[ $(dpkg-query -W -f='${Status}' "$p" 2>/dev/null) == "install ok installed" ]] || missing+=("$p")
  done
  # Used at run time; these may have been installed without apt.
  have nvim  || missing+=(neovim)
  have rg    || missing+=(ripgrep)
  have xclip || missing+=(xclip)

  if ((${#missing[@]} == 0)); then
    say "System packages are already installed"
    return
  fi
  say "Installing system packages: ${missing[*]}"
  sudo apt-get update
  sudo apt-get install "${APT_ARGS[@]}" "${missing[@]}"
}

# Is the Go at $1 at least the version go.mod asks for?
go_ok() {
  local v
  v=$(cd / && GOTOOLCHAIN=local "$1" env GOVERSION 2>/dev/null) || return 1
  v=${v#go}
  [[ -n $v && $(printf '%s\n' "$NEED_GO" "${v%% *}" | sort -V | head -n1) == "$NEED_GO" ]]
}

find_go() {
  local c
  NEED_GO=$(awk '$1 == "go" { print $2; exit }' "$ROOT/go.mod")
  for c in "$(command -v go || true)" /usr/local/go/bin/go "$GO_DIR/bin/go"; do
    if [[ -n $c && -x $c ]] && go_ok "$c"; then
      GO=$c
      return
    fi
  done
  download_go
}

download_go() {
  local arch version file sum
  have curl || die "curl is needed to download Go"
  case $(uname -m) in
    x86_64)        arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) die "no automatic Go download for $(uname -m). Install Go $NEED_GO or newer first." ;;
  esac
  version=${GO_VERSION:-}
  if [[ -z $version ]]; then
    version=$(curl -fsSL 'https://go.dev/VERSION?m=text')
    version=${version%%$'\n'*}
  fi
  version=${version#go}
  [[ $version =~ ^[0-9]+(\.[0-9]+)+$ ]] || die "unexpected Go version: $version"

  file=go$version.linux-$arch.tar.gz
  say "Downloading Go $version (this project needs $NEED_GO or newer)"
  curl -fL --progress-bar -o "$TMP/$file" "https://dl.google.com/go/$file"
  sum=$(curl -fsSL "https://dl.google.com/go/$file.sha256")
  echo "${sum%% *}  $TMP/$file" | sha256sum --check --quiet || die "the Go download is damaged"

  tar -C "$TMP" -xzf "$TMP/$file"
  go_ok "$TMP/go/bin/go" || die "Go $version is older than $NEED_GO, or doesn't run here"
  mkdir -p "$DATA"
  rm -rf -- "$GO_DIR"
  mv "$TMP/go" "$GO_DIR"
  GO=$GO_DIR/bin/go
}

build_and_install() {
  say "Building with $("$GO" version) (the first time takes a few minutes)"
  (cd "$ROOT" && CGO_ENABLED=1 "$GO" build -ldflags='-s -w' -o "$TMP/tiramisu" .)

  say "Installing"
  install -Dm755 "$TMP/tiramisu" "$BIN"
  install -Dm644 "$ROOT/build/appicon.png" "$ICON"
  mkdir -p "$(dirname "$DESKTOP")"
  cat > "$DESKTOP" <<ENTRY
[Desktop Entry]
Type=Application
Name=Tiramisu
Comment=AI coding session manager
Exec="$BIN"
Icon=$ICON
Terminal=false
Categories=Development;
StartupWMClass=$APP_ID
ENTRY
  refresh_menu
}

uninstall() {
  rm -f -- "$BIN" "$ICON" "$DESKTOP"
  rm -rf -- "$GO_DIR"
  refresh_menu
  say "Tiramisu is removed. Your sessions and settings are still in ~/.tiramisu"
}

main() {
  local deps=1 remove=0
  APT_ARGS=()
  while (($#)); do
    case $1 in
      --yes|-y)    APT_ARGS=(-y) ;;
      --no-deps)   deps=0 ;;
      --uninstall) remove=1 ;;
      --help|-h)   usage; exit 0 ;;
      *) usage >&2; die "unknown option: $1" ;;
    esac
    shift
  done

  [[ $(uname -s) == Linux ]] || die "this script is for Linux"
  ((EUID != 0)) || die "run this as yourself, without sudo; it asks for your password when needed"

  if ((remove)); then
    uninstall
    exit 0
  fi

  TMP=$(mktemp -d)
  trap 'rm -rf -- "$TMP"' EXIT

  if ((deps)); then install_packages; fi
  find_go
  build_and_install

  say "Done. Start Tiramisu from the applications menu, or run: $BIN"
  case ":$PATH:" in
    *":$BIN_DIR:"*) ;;
    *) echo "$BIN_DIR is not on your PATH; log out and back in, or add it to your shell's settings." ;;
  esac
  have claude || echo "The Claude CLI wasn't found; you need it for Claude chat tabs."
  echo "To let Claude test your apps (Stages), see \"Stages\" in README.md."
}

main "$@"
