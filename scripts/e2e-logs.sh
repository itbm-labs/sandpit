#!/bin/sh
# Copies the logs that a stopped run of the end-to-end tests left behind to
# the folder DIR.
#
#   sh scripts/e2e-logs.sh DIR
#
# The harness (test/e2e) removes the folders of each daemon at the end of a
# test. When the test program itself stops, for example at its time limit, the
# folders stay in the temporary folder. The script copies the output of
# sandpitd, the audit log and the logs of the microVM helpers and of the
# plug-ins, at most the last 16 MiB of each file. The CI runs it as root after
# a failed run, because some tests run as root, and then uploads DIR. All users
# can read DIR after the script.
set -eu

[ $# -eq 1 ] || { echo "usage: sh scripts/e2e-logs.sh DIR" >&2; exit 2; }
out="$1"
max=16777216

# copy SRC DST copies the end of a log. A file can go away at any time.
copy() {
  mkdir -p "$(dirname "$2")"
  tail -c "$max" "$1" > "$2" 2>/dev/null || true
}

mkdir -p "$out"
for base in "${TMPDIR:-/tmp}"/sandpit-e2e-[0-9]*; do
  [ -d "$base" ] || continue
  name="left-$(basename "$base")"
  [ ! -f "$base/sandpitd.out" ] || copy "$base/sandpitd.out" "$out/$name/sandpitd.log"
  [ ! -f "$base/state/audit.jsonl" ] || copy "$base/state/audit.jsonl" "$out/$name/audit.jsonl"
done
# The runtime folders are always in /tmp (runtimeBase of the harness).
for rt in /tmp/spe2e-[0-9]*; do
  [ -d "$rt" ] || continue
  find "$rt" -type f -name '*.log' 2>/dev/null | while IFS= read -r f; do
    copy "$f" "$out/left-$(basename "$rt")/${f#"$rt"/}"
  done
done
chmod -R a+rX "$out"
find "$out" -type f -exec ls -l {} +
