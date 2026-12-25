#!/bin/bash
# Temporary: starts sandboxes with the vz backend, step by step.
set -x
D=$1; CPUS=$2; MEM=$3
export PATH="$SANDPIT_E2E_BIN:$PATH"
H=/tmp/vzd; mkdir -p $H/{c,d,s,r}; chmod 700 $H/r
export SANDPIT_CONFIG_DIR=$H/c SANDPIT_DATA_DIR=$H/d SANDPIT_STATE_DIR=$H/s SANDPIT_RUNTIME_DIR=$H/r
printf 'backend: vz\nresources:\n  cpus: %s\n  memory: %s\n' "$CPUS" "$MEM" > $H/c/settings.yaml
mkdir -p $H/ws; echo hello > $H/ws/f
logs() { mkdir -p "$D/logs"; cp $H/s/*.log $H/s/*/*.log "$D/logs/" 2>/dev/null; for f in $H/r/sb/*/vmm.log $H/d/sandboxes/*/*.log; do [ -f "$f" ] && cp "$f" "$D/logs/$(echo $f | tr / _)"; done; ls -lsR $H/d | head -60 > "$D/logs/data.txt"; }
t() { date -u +%T; ( "$@" ) & local p=$!; for i in $(seq 120); do kill -0 $p 2>/dev/null || break; sleep 1; logs; done; kill -9 $p 2>/dev/null; wait $p; echo "exit $?"; }
{
  : > $H/s/keep
  t sandpit daemon start
  t sandpit doctor
  t sandpit template pull alpine:3.22
  logs
  for n in 1 2 3 4; do
    mkdir -p $H/ws$n; echo hello > $H/ws$n/f
    mode=direct; [ $n -gt 2 ] && mode=mountless
    t sandpit create shell $H/ws$n --mode $mode --template alpine:3.22 --name s$n
    t sandpit exec s$n -- sh -c 'uname -a; nproc; free -m; date'
    t sandpit exec s$n -- sh -c 'dd if=/dev/zero of=/root/x bs=1M count=600; sync; ls -l /root'
    t sandpit ls
    logs
  done
  for n in 1 2 3 4; do t sandpit stop s$n; t sandpit rm -f s$n; done
  logs
  sandpit daemon stop
} > "$D/scenario.log" 2>&1
