#!/bin/sh
# Installs or upgrades stremio-cliuwu on Linux and macOS:
#
#   curl -fsSL https://raw.githubusercontent.com/ilovealienz/stremio-cliuwu/main/install.sh | sh
#
# STREMIO_CLIUWU_INSTALL_DIR sets the folder (default ~/.local/bin) and
# STREMIO_CLIUWU_VERSION a release tag to install instead of the latest.
# Everything is in main so a cut-off download runs nothing.

set -eu

main() {
	repo=https://github.com/ilovealienz/stremio-cliuwu
	name=stremio-cliuwu

	case "$(uname -s)" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) die "no build for $(uname -s) (Windows has install.ps1)" ;;
	esac

	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) die "no build for $(uname -m)" ;;
	esac

	if [ "$os" = darwin ]; then
		# A shell running under Rosetta reports x86_64 on Apple Silicon.
		[ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ] && arch=arm64
		[ "$arch" = arm64 ] || die "only Apple Silicon Macs have a build; Intel Macs can build from source"
	fi

	asset=$name-$os-$arch

	version=${STREMIO_CLIUWU_VERSION:-}
	case "$version" in
	"") base=$repo/releases/latest/download ;;
	v*) base=$repo/releases/download/$version ;;
	*) base=$repo/releases/download/v$version ;;
	esac

	dir=${STREMIO_CLIUWU_INSTALL_DIR:-${XDG_BIN_HOME:-$HOME/.local/bin}}
	case "$dir" in
	/) ;;
	/*) dir=${dir%/} ;;
	*) die "the install folder must be an absolute path, not $dir" ;;
	esac
	bin=$dir/$name

	command -v sha256sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1 ||
		die "sha256sum or shasum is needed to check the download"

	mkdir -p "$dir" || die "couldn't create $dir; set STREMIO_CLIUWU_INSTALL_DIR to a folder you can write to"
	[ -w "$dir" ] || die "can't write to $dir; set STREMIO_CLIUWU_INSTALL_DIR to a folder you can write to"

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp" "$dir/.$name.new"' EXIT
	trap 'exit 1' HUP INT TERM

	fetch "$base/checksums.txt" "$tmp/checksums.txt" ||
		die "couldn't download $base/checksums.txt"
	want=$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1; exit }' "$tmp/checksums.txt")
	is_sha256 "$want" || die "checksums.txt has no entry for $asset"

	if [ -f "$bin" ] && [ "$(sha256 "$bin")" = "$want" ]; then
		say "$bin is already ${version:-up to date}."
	else
		say "Downloading $asset..."
		fetch "$base/$asset" "$tmp/$asset" || die "couldn't download $base/$asset"
		got=$(sha256 "$tmp/$asset")
		[ "$got" = "$want" ] || die "checksum mismatch for $asset (expected $want, got $got)"

		chmod 755 "$tmp/$asset"
		# Rename over the old file rather than writing into it: a running
		# copy keeps working, and macOS kills signed binaries changed in place.
		cp "$tmp/$asset" "$dir/.$name.new"
		mv -f "$dir/.$name.new" "$bin"
		say "Installed $("$bin" --version </dev/null 2>/dev/null || echo "$name") to $bin."
	fi

	check_path
	check_mpv
}

say() { printf '%s\n' "$*"; }

die() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}

fetch() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --proto '=https' --tlsv1.2 --retry 3 -o "$2" "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1"
	else
		die "curl or wget is needed"
	fi
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		set -- "$(sha256sum <"$1")"
	else
		set -- "$(shasum -a 256 <"$1")"
	fi
	printf '%s\n' "${1%% *}"
}

is_sha256() {
	[ ${#1} -eq 64 ] || return 1
	case "$1" in *[!0-9a-f]*) return 1 ;; esac
}

check_path() {
	found=$(command -v "$name" 2>/dev/null || true)
	if [ -n "$found" ] && [ "$found" != "$bin" ]; then
		say "Note: $name currently runs another copy, $found. Remove it so $bin is used."
	fi
	case ":$PATH:" in *":$dir:"*) return ;; esac

	say ""
	say "$dir isn't in your PATH. To add it:"
	if [ -e /etc/NIXOS ] && [ "$dir" = "$HOME/.local/bin" ]; then
		say "  set environment.localBinInPath = true; in your NixOS config"
	else
		case "${SHELL:-}" in
		*/fish) say "  fish_add_path $dir" ;;
		*/zsh) say "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.zshrc" ;;
		*/bash)
			rc=.bashrc
			[ "$os" = darwin ] && rc=.bash_profile
			say "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/$rc"
			;;
		*) say "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.profile" ;;
		esac
	fi
	say "then open a new terminal. Until then, run it as $bin"
}

check_mpv() {
	command -v mpv >/dev/null 2>&1 && return
	[ -e /Applications/mpv.app ] && return
	[ -e /var/lib/flatpak/exports/bin/io.mpv.Mpv ] && return

	say ""
	say "$name plays everything through mpv, which wasn't found. To install it:"
	if [ "$os" = darwin ]; then
		say "  brew install mpv"
	elif [ -e /etc/NIXOS ]; then
		say "  add mpv to environment.systemPackages (or home.packages)"
	else
		for pm in "apt-get install" "dnf install" "pacman -S" "zypper install" "apk add" "xbps-install"; do
			if command -v "${pm%% *}" >/dev/null 2>&1; then
				say "  sudo $pm mpv"
				return
			fi
		done
		say "  use your package manager, or see https://mpv.io/installation/"
	fi
}

main "$@"
