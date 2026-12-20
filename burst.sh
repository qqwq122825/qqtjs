#!/bin/sh
# Run inside a fresh isolated VM with the Linux binaries already built.
set -eu
cd "$(dirname "$0")"
# Ephemeral credential shared by this isolated test and its local inspector.
if [ -z "${PANEL_PASSWORD:-}" ]; then
  PANEL_PASSWORD=$(od -An -N 24 -tx1 /dev/urandom | tr -d ' \n')
  [ "${#PANEL_PASSWORD}" -eq 48 ] || exit 1
  export PANEL_PASSWORD
fi
export NO_BUILD=1 GOMAXPROCS=4
./run.sh start
trap './run.sh stop' EXIT
echo 'warmup, post, 1000/s, 3s'
bin/qqtjs bench -rate 1000 -duration 3s
echo 'test, post, 10000/s, small, max parallel 256, 10s'
bin/qqtjs bench -mode post -rate 10000 -duration 10s -conns 256 &
job=$!
for sec in 1 2 3; do
 sleep 3
 bin/qqtjs bench -inspect stats | sed 's/,"history":.*/}/'
done
wait "$job"
sleep 2
./run.sh smoke
