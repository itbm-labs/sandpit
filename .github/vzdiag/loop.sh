#!/bin/bash
# Temporary: starts VMs in a loop until the Mac dies.
D=$1; CPUS=$2; MEM=$3; KIND=$4
export PATH="$SANDPIT_E2E_BIN:$PATH"
H=/tmp/vzd; mkdir -p $H/{c,d,s,r}; chmod 700 $H/r
export SANDPIT_CONFIG_DIR=$H/c SANDPIT_DATA_DIR=$H/d SANDPIT_STATE_DIR=$H/s SANDPIT_RUNTIME_DIR=$H/r
printf 'backend: vz\nresources:\n  cpus: %s\n  memory: %s\n' "$CPUS" "$MEM" > $H/c/settings.yaml
case $KIND in
  cmdline) echo "no_timer_check mitigations=off idle=halt nowatchdog" > /tmp/vzdiag.cmdline ;;
  devices) echo "disk-auto no-balloon" > /tmp/vzdiag.conf ;;
  idle) sudo mdutil -a -i off; for i in $(seq 40); do l=$(sysctl -n vm.loadavg | awk '{print int($2)}'); echo "load $l"; [ "$l" -lt 3 ] && break; sleep 10; done ;;
esac
{
  sandpit daemon start && sandpit template pull alpine:3.22
  for n in $(seq 400); do
    echo "$(date -u +%T) boot $n"
    sandpit create shell --mode mountless --template alpine:3.22 --name s$n >/dev/null && sandpit exec s$n -- cat /proc/uptime
    [ $n = 1 ] && sandpit exec s$n -- cat /proc/cmdline
    [ $n = 1 ] && cp $H/r/sb/*/vmm.log "$D/"
    sandpit rm -f s$n >/dev/null
  done
} > "$D/loop.log" 2>&1
