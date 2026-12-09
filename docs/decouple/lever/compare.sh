#!/usr/bin/env bash
# compare.sh <baseline> <candidate>: diff every captured artifact except binaries and live tick data.
B=$1; C=$2; rc=0
for f in $(cd "$B" && ls | grep -Ev '^(factory|airrec)$'); do
  case $f in *.tick-dry.json) continue;; esac
  if ! diff -q "$B/$f" "$C/$f" >/dev/null 2>&1; then echo "DIFF $f"; rc=1; fi
done
for f in $(cd "$C" && ls | grep -Ev '^(factory|airrec)$'); do [ -e "$B/$f" ] || { echo "NEW $f"; rc=1; }; done
exit $rc
