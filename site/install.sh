#!/bin/sh
# prr installer: https://github.com/andreujuanc/prr
#
#   curl -fsSL https://andreujuanc.github.io/prr/install.sh | sh
#
# What it does
#   1. Resolves the release tag: $PRR_VERSION if set, else the latest release.
#   2. Downloads prr-linux-<arch>, SHA256SUMS and SHA256SUMS.sig from that
#      GitHub release, and the release public key(s) from the repo at that tag.
#   3. Verifies the signature of SHA256SUMS with openssl, then the binary's
#      checksum with sha256sum, exactly as the README's manual install does.
#      Any failure aborts; nothing is installed unverified, and there is no
#      way to skip the checks.
#   4. Installs the binary with mode 0755 as $PRR_INSTALL_DIR/prr.
#
# Environment
#   PRR_VERSION      release tag to install (e.g. v1.16.0); default: latest
#   PRR_INSTALL_DIR  install directory; default: $HOME/.local/bin
#
# Requirements: Linux (amd64 or arm64), curl, sha256sum, openssl >= 3.
# Releases before v1.16.0 are not signed and cannot be installed this way.
#
# Trust note
#   The release key is fetched from the same GitHub repository as the release,
#   so this protects against corrupted or swapped release files, not against a
#   compromised repository. To check the release against the key in your own
#   clone instead, follow the README:
#   https://github.com/andreujuanc/prr#install
#   After install, `prr update` verifies new releases against the key built
#   into prr itself.
#
# The whole script runs from `main` on the last line, so a truncated download
# does nothing.

set -eu

REPO=andreujuanc/prr
GH=https://github.com/$REPO
RAW=https://raw.githubusercontent.com/$REPO

say() { for l in "$@"; do printf '%s\n' "$l"; done; }
warn() { printf 'prr install: warning: %s\n' "$*" >&2; }
err() { printf 'prr install: error: %s\n' "$*" >&2; exit 1; }

fetch() { # url dest
	curl --proto '=https' --tlsv1.2 -fsSL --retry 2 -o "$2" "$1" ||
		err "download failed: $1 (missing from the release, or a network error); nothing installed"
}

need() {
	command -v "$1" >/dev/null 2>&1 || err "$1 is required but was not found on PATH (verification cannot be skipped)"
}

main() {
	[ "$(uname -s)" = Linux ] || err "prr release binaries are Linux only (this is $(uname -s)); elsewhere: go install github.com/andreujuanc/prr/cmd/prr@latest"
	case "$(uname -m)" in
		x86_64 | amd64) arch=amd64 ;;
		aarch64 | arm64) arch=arm64 ;;
		*) err "unsupported architecture: $(uname -m) (prr ships linux amd64 and arm64)" ;;
	esac

	need curl
	need sha256sum
	need openssl
	need awk
	need install
	need mktemp
	ossl=$(openssl version 2>/dev/null || true)
	case "$ossl" in
		"OpenSSL "[3-9].* | "OpenSSL "[1-9][0-9].*) ;;
		*) err "openssl >= 3 is required to verify the release signature (found: ${ossl:-unknown})" ;;
	esac

	if [ -n "${PRR_VERSION:-}" ]; then
		tag=$PRR_VERSION
	else
		loc=$(curl --proto '=https' --tlsv1.2 -fsS -o /dev/null -w '%{redirect_url}' "$GH/releases/latest") ||
			err "could not resolve the latest release"
		case "$loc" in
			*/releases/tag/*) tag=${loc##*/releases/tag/} ;;
			*) err "could not resolve the latest release tag (no release published yet?)" ;;
		esac
	fi
	printf '%s\n' "$tag" | grep -Eq '^v[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}$' ||
		err "unexpected release tag: $tag (expected vMAJOR.MINOR.PATCH, e.g. v1.16.0)"
	ver=${tag#v}
	major=${ver%%.*}
	minor=${ver#*.}
	minor=${minor%%.*}
	if [ "$major" -lt 1 ] || { [ "$major" -eq 1 ] && [ "$minor" -lt 16 ]; }; then
		err "prr $tag predates signed releases (v1.16.0 is the first); this installer only installs signed releases. Pick v1.16.0 or later, or build it with: go install github.com/andreujuanc/prr/cmd/prr@$tag"
	fi

	dir=${PRR_INSTALL_DIR:-$HOME/.local/bin}
	case "$dir" in
		/*) ;;
		*) dir=$PWD/$dir ;; # the work below runs in a temp dir
	esac
	bin=prr-linux-$arch

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 130' INT
	trap 'exit 143' TERM
	cd "$tmp"

	say "prr install: release $tag, linux/$arch"
	for f in "$bin" SHA256SUMS SHA256SUMS.sig; do
		fetch "$GH/releases/download/$tag/$f" "$f"
	done
	fetch "$RAW/$tag/internal/update/release-key.pub" release-key.pub

	# 1. signature over "prr release <tag>\n" + SHA256SUMS (as in the README).
	#    release-key.pub may hold several keys (during a rotation): openssl
	#    reads one key per file, so split it and accept any key that verifies.
	{ printf 'prr release %s\n' "$tag"; cat SHA256SUMS; } >signed
	mkdir keys
	awk '
		/-----BEGIN PUBLIC KEY-----/ { n++; f = "keys/pub" n ".pem" }
		f { print > f }
		/-----END PUBLIC KEY-----/ { close(f); f = "" }
	' release-key.pub
	verified=
	out=
	for pub in keys/pub*.pem; do
		[ -e "$pub" ] || err "no public key found in release-key.pub at $tag; nothing installed"
		if out=$(openssl pkeyutl -verify -pubin -inkey "$pub" -rawin -in signed -sigfile SHA256SUMS.sig 2>&1); then
			case "$out" in
				*"Signature Verified Successfully"*) verified=1 && break ;;
			esac
		fi
	done
	if [ -z "$verified" ]; then
		printf '%s\n' "$out" >&2
		err "signature verification FAILED for SHA256SUMS of $tag; nothing installed"
	fi
	say "  signature: $out"

	# 2. checksum; --ignore-missing would pass on an empty match, so require our line
	grep -Eq "^[0-9a-f]{64}  \*?$bin\$" SHA256SUMS || err "$bin is not listed in SHA256SUMS; nothing installed"
	if ! sums=$(sha256sum --check --ignore-missing SHA256SUMS 2>&1); then
		printf '%s\n' "$sums" >&2
		err "checksum verification FAILED for $bin; nothing installed"
	fi
	printf '%s\n' "$sums" | grep -qx "$bin: OK" || { printf '%s\n' "$sums" >&2; err "checksum of $bin not confirmed; nothing installed"; }
	say "  checksum:  $bin: OK"

	mkdir -p "$dir"
	install -m 0755 "$bin" "$dir/prr"
	say "prr install: installed $dir/prr"
	say "  $("$dir/prr" --version 2>&1 || echo 'prr --version failed')"

	case ":$PATH:" in
		*":$dir:"*) ;;
		*) say "" "warning: $dir is not on your PATH. Add it, e.g.:" "  export PATH=\"$dir:\$PATH\"" ;;
	esac

	# Runtime prerequisites: not needed to install, but prr needs them to run.
	missing=
	command -v gh >/dev/null 2>&1 || missing="$missing gh (GitHub CLI, https://cli.github.com/)"
	command -v delta >/dev/null 2>&1 || missing="$missing${missing:+;} delta (git-delta, https://github.com/dandavison/delta)"
	[ -z "$missing" ] || { say ""; warn "prr needs these on PATH to run, install them:$missing"; }

	say "" "Next steps:" \
		"  gh auth login             # if gh is not logged in yet" \
		"  cd <your clone> && prr    # pick an open PR (first run writes ~/.config/prr/config.json)" \
		"  prr update                # later: install the latest release, verified" \
		"" "Setup and details: $GH#readme"
}

main "$@"
