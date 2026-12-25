#!/bin/bash
# Temporary: runs the end-to-end tests one by one with a time limit.
D=$1; SHARD=$2
cd test/e2e
export SANDPIT_E2E_BACKEND=vz SANDPIT_E2E_REQUIRE=1 SANDPIT_E2E_SSHD=/usr/sbin/sshd
mkdir -p "$D/tests"
for t in $("$RUNNER_TEMP/e2e.test" -test.list . | grep '^Test' | grep -v '^TestSDK' | awk -v s="$SHARD" 'NR % 5 == s % 5'); do
  s=$(date +%s)
  echo "$(date -u +%T) start $t" >> "$D/results.txt"
  "$RUNNER_TEMP/e2e.test" -test.v -test.count=1 -test.timeout 6m -test.run "^$t\$" > "$D/tests/$t.log" 2>&1
  c=$?
  r=$(grep -oE -- "^--- (PASS|FAIL|SKIP): $t " "$D/tests/$t.log" | awk '{print $2}')
  echo "$(date -u +%T) end $t ${r:-DIED} code $c $(( $(date +%s) - s )) s" >> "$D/results.txt"
  pkill -9 -f sandpit-vmm; pkill -9 -f "$SANDPIT_E2E_BIN/sandpitd"
  rm -rf /tmp/spe2e-* /tmp/sandpit-e2e-*
done
