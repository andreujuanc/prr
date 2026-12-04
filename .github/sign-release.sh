#!/bin/sh
# sign-release.sh KEY TAG SUMS SIG PUBKEYS
# sign-release.sh --verify TAG SUMS SIG PUBKEYS
#
# Signs a release (release.yml, sign job): writes to SIG the Ed25519
# signature, made with the private key in file KEY (PEM), of
# "prr release TAG\n" followed by the file SUMS (the message `prr update`
# verifies). Then checks the signature against the public keys in PUBKEYS
# (the internal/update/release-key.pub prr is built with) and fails unless
# one of them verifies it: a release prr would refuse is never published.
#
# With --verify (release.yml, publish job) it only does the check: SIG must
# be a signature of TAG and SUMS by one of the keys in PUBKEYS.
set -eu
usage() {
	echo "usage: sign-release.sh KEY TAG SUMS SIG PUBKEYS" >&2
	echo "       sign-release.sh --verify TAG SUMS SIG PUBKEYS" >&2
	exit 2
}
if [ "${1-}" = --verify ]; then
	[ $# -eq 5 ] || usage
	key='' tag=$2 sums=$3 sig=$4 pubkeys=$5
else
	[ $# -eq 5 ] || usage
	key=$1 tag=$2 sums=$3 sig=$4 pubkeys=$5
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
{
	printf 'prr release %s\n' "$tag"
	cat "$sums"
} > "$tmp/msg"
if [ -n "$key" ]; then
	openssl pkeyutl -sign -inkey "$key" -rawin -in "$tmp/msg" -out "$sig"
fi

# openssl reads one key per file: split PUBKEYS into its PEM blocks.
awk -v d="$tmp" '
	/-----BEGIN PUBLIC KEY-----/ { n++; f = d "/pub" n ".pem" }
	f { print > f }
	/-----END PUBLIC KEY-----/ { close(f); f = "" }
' "$pubkeys"
for pub in "$tmp"/pub*.pem; do
	[ -e "$pub" ] || break
	if openssl pkeyutl -verify -pubin -inkey "$pub" -rawin -in "$tmp/msg" -sigfile "$sig" > /dev/null 2>&1; then
		if [ -n "$key" ]; then
			echo "signed $tag; the signature checks out with $(basename "$pubkeys")"
		else
			echo "$(basename "$sig") is a valid signature of $tag and $(basename "$sums") by a key in $(basename "$pubkeys")"
		fi
		exit 0
	fi
done
if [ -n "$key" ]; then
	rm -f "$sig"
	echo "sign-release.sh: the signing key matches no public key in $pubkeys: prr would refuse this release" >&2
else
	echo "sign-release.sh: $sig is not a signature of $tag and $sums by any key in $pubkeys" >&2
fi
exit 1
