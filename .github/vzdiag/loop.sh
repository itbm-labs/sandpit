#!/bin/bash
# Temporary: starts VMs in a loop until the Mac dies.
D=$1; CPUS=$2; MEM=$3; KIND=$4
export PATH="$SANDPIT_E2E_BIN:$PATH"
H=/tmp/vzd; mkdir -p $H/{c,d,s,r}; chmod 700 $H/r
export SANDPIT_CONFIG_DIR=$H/c SANDPIT_DATA_DIR=$H/d SANDPIT_STATE_DIR=$H/s SANDPIT_RUNTIME_DIR=$H/r
printf 'backend: vz\nresources:\n  cpus: %s\n  memory: %s\n' "$CPUS" "$MEM" > $H/c/settings.yaml
say() { echo "$(date -u +%T) $*"; sync; }
{
  sandpit daemon start && sandpit template pull alpine:3.22
  if [ "$KIND" = hold ]; then
    sandpit create shell --mode mountless --template alpine:3.22 --name h
    for n in $(seq 2000); do
      say "exec $n"
      sandpit exec h -- sh -c 'dd if=/dev/zero of=/root/x bs=1M count=200 2>/dev/null; sync; i=0; while [ $i -lt 300000 ]; do i=$((i+1)); done; cat /proc/uptime'
    done
  fi
  for n in $(seq 400); do
    say "boot $n create"
    sandpit create shell --mode mountless --template alpine:3.22 --name s$n >/dev/null 2>&1
    tail -n +1 -F $H/r/sb/*/vmm.log > "$D/vmm-$n.log" 2>/dev/null & T=$!
    say "boot $n exec"
    sandpit exec s$n -- cat /proc/uptime
    case $KIND in
      kill) say "boot $n kill"; pkill -9 -f sandpit-vmm; pkill -9 -f com.apple.Virtualization.VirtualMachine; sleep 2 ;;
      slow) say "boot $n wait"; sleep 20 ;;
    esac
    say "boot $n rm"
    sandpit rm -f s$n >/dev/null
    say "boot $n gone"
    [ "$KIND" = slow ] && sleep 20
    kill $T; rm -f "$D/vmm-$((n-3)).log"
  done
} > "$D/loop.log" 2>&1
