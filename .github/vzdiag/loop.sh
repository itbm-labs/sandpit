#!/bin/bash
# Temporary: starts VMs in a loop until the Mac dies.
D=$1; CPUS=$2; MEM=$3; KIND=$4
export PATH="$SANDPIT_E2E_BIN:$PATH"
H=/tmp/vzd; mkdir -p $H/{c,d,s,r}; chmod 700 $H/r
export SANDPIT_CONFIG_DIR=$H/c SANDPIT_DATA_DIR=$H/d SANDPIT_STATE_DIR=$H/s SANDPIT_RUNTIME_DIR=$H/r
printf 'backend: vz\nresources:\n  cpus: %s\n  memory: %s\n' "$CPUS" "$MEM" > $H/c/settings.yaml
say() { echo "$(date -u +%T) $*"; sync; }
touchmem() { # MiB seconds : writes to each page of a block of memory
  cat > /tmp/touch.c <<'C'
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include <sys/mman.h>
int main(int c, char **v) {
  size_t n = (size_t)atol(v[1]) << 20;
  char *p = mmap(0, n, PROT_READ | PROT_WRITE, MAP_ANON | MAP_PRIVATE, -1, 0);
  unsigned long x = 88172645463325252UL;
  for (size_t i = 0; i < n; i += 8) { x ^= x << 13; x ^= x >> 7; x ^= x << 17; *(unsigned long *)(p + i) = x; if ((i & ((1UL << 30) - 1)) == 0) { printf("touched %zu MiB\n", i >> 20); fflush(stdout); } }
  printf("touched all\n"); fflush(stdout);
  sleep(atoi(v[2]));
  return 0;
}
C
  cc -O1 -o /tmp/touch /tmp/touch.c && /tmp/touch "$1" "$2"
}
{
  case $KIND in
    mini|minidev)
      swiftc -O -o /tmp/mini .github/vzdiag/mini.swift && codesign -s - -f --entitlements packaging/macos/vz.entitlements /tmp/mini
      say "mini starts"
      if [ "$KIND" = mini ]; then /tmp/mini "$SANDPIT_E2E_BIN/lib/sandpit/bzImage" none; else /tmp/mini "$SANDPIT_E2E_BIN/lib/sandpit/bzImage" dev; fi
      exit ;;
    klog) log stream --style compact --predicate 'process == "kernel"' > "$D/kernel.log" 2>&1 &
      ( while :; do date -u +%T; sudo zprint -t 2>/dev/null | tail -3; sysctl kern.num_files kern.num_vnodes kern.num_tasks kern.num_threads; sleep 5; done > "$D/zones.log" 2>&1 ) & ;;
    mem) say "touch 11 GiB"; touchmem 11264 20; say "touch end" ;;
    memhold) say "hold 7 GiB"; touchmem 7168 7200 & sleep 40; say "hold on" ;;
  esac
  sandpit daemon start && sandpit template pull alpine:3.22
  if [ "$KIND" = execs ] || [ "$KIND" = writes ]; then
    sandpit create shell --mode mountless --template alpine:3.22 --name hold
    for n in $(seq 1 3000); do
      say "exec $n"
      if [ "$KIND" = execs ]; then sandpit exec hold -- cat /proc/uptime; else sandpit exec hold -- sh -c 'for i in $(seq 60); do dd if=/dev/zero of=/root/x bs=1M count=200 2>/dev/null; sync; done; cat /proc/uptime'; fi
    done
  fi
  if [ "$KIND" = hold ]; then
    sandpit create shell --mode mountless --template alpine:3.22 --name hold
    for n in $(seq 240); do
      say "exec $n"
      sandpit exec hold -- sh -c 'dd if=/dev/zero of=/root/x bs=1M count=200 2>/dev/null; sync; i=0; while [ $i -lt 300000 ]; do i=$((i+1)); done; cat /proc/uptime'
    done
  fi
  for n in $(seq 400); do
    say "boot $n create"
    sandpit create shell --mode mountless --template alpine:3.22 --name s$n >/dev/null 2>&1
    tail -n +1 -F $H/r/sb/*/vmm.log > "$D/vmm-$n.log" 2>/dev/null & T=$!
    say "boot $n exec"
    sandpit exec s$n -- cat /proc/uptime
    case $KIND in
      big) sandpit exec --user root s$n -- sh -c 'mount -t tmpfs -o size=2600m t /mnt && dd if=/dev/urandom of=/mnt/x bs=1M count=2500 2>&1 | tail -1' ;;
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
