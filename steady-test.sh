#!/bin/sh
# Run only inside a fresh local test VM, not alongside an existing service.
set -eu
cd "$(dirname "$0")"
# Ephemeral credential shared by this isolated test and its local inspector.
if [ -z "${PANEL_PASSWORD:-}" ]; then
  PANEL_PASSWORD=$(od -An -N 24 -tx1 /dev/urandom | tr -d ' \n')
  [ "${#PANEL_PASSWORD}" -eq 48 ] || exit 1
  export PANEL_PASSWORD
fi
./bin/qqtjs &
pid=$!
trap 'kill -TERM "$pid" 2>/dev/null || :' EXIT
sleep 2
kill -0 "$pid"
./bin/qqtjs bench -rate 2000 -duration 5s
echo "POST small 10500/s, 60s, conns=512; service and generator on same VM"
./bin/qqtjs bench -mode post -workload small -rate 10500 -duration 60s -conns 512 &
job=$!
for sample in 1 2 3 4 5 6;do
 sleep 10
 ./bin/qqtjs bench -inspect stats | sed 's/,"history":.*/}/'
done
wait "$job"
sleep 2
./bin/qqtjs bench -inspect stats | sed 's/,"history":.*/}/'
