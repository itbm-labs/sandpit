#!/bin/sh
# completions.sh writes the shell completion files of the sandpit CLI for
# the Linux packages.
#
# Usage:
#   scripts/completions.sh OUTDIR
#
# The script writes OUTDIR/sandpit.bash, OUTDIR/_sandpit (zsh) and
# OUTDIR/sandpit.fish. It runs "sandpit completion <shell>" from the source
# tree with "go run", so it works on all build hosts.

set -eu

[ "$#" -eq 1 ] || {
	echo "usage: $0 OUTDIR" >&2
	exit 2
}
OUTDIR=$1
GO="${GO:-go}"

cd "$(dirname "$0")/.."
mkdir -p "$OUTDIR"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

# Build the CLI for the build host one time, then run it for each shell.
CGO_ENABLED=0 "$GO" build -trimpath -o "$tmp/sandpit" ./cmd/sandpit

"$tmp/sandpit" completion bash >"$OUTDIR/sandpit.bash"
"$tmp/sandpit" completion zsh >"$OUTDIR/_sandpit"
"$tmp/sandpit" completion fish >"$OUTDIR/sandpit.fish"

for f in sandpit.bash _sandpit sandpit.fish; do
	[ -s "$OUTDIR/$f" ] || {
		echo "completions: $OUTDIR/$f is empty" >&2
		exit 1
	}
done
echo "completions: wrote $OUTDIR"
