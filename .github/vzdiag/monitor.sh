#!/bin/bash
# Temporary: writes the state of the Mac to $1 every 5 seconds.
while :; do
  {
    echo "=== $(date -u +%T) $(uptime)"
    vm_stat | grep -E "free|active|wired|compressor|Swap|page size" | tr -s ' ' | tr '\n' ';'; echo
    sysctl vm.swapusage kern.memorystatus_vm_pressure_level kern.memorystatus_level 2>/dev/null | tr '\n' ';'; echo
    df -m / /System/Volumes/Data | tail -2
    ps -axo pid,pcpu,rss,etime,comm | sort -k3 -n -r | head -8
    ps -axo pid,pcpu,rss,etime,comm | sort -k2 -n -r | head -5
  } >> "$1" 2>&1
  sync
  sleep 5
done
