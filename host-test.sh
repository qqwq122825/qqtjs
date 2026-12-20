#!/bin/sh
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
sample(){ ./bin/qqtjs bench -inspect stats | sed 's/,"history":.*/}/'; }
echo 'IDLE';sample
./bin/qqtjs bench -once -mode post
./bin/qqtjs bench -once -mode ws
echo 'SLOW: 250 ms delay, 16 req/s'
./bin/qqtjs bench -rate 16 -duration 6s -delay-ms 250 &
job=$!
sleep 4;sample
wait "$job"
echo 'HEAVY: 200 req/s large'
./bin/qqtjs bench -rate 200 -duration 6s -workload large -conns 12 &
job=$!
sleep 4;sample
wait "$job"
echo 'POST small: 10500/s, 60s, conns=512'
./bin/qqtjs bench -mode post -rate 10500 -duration 60s -conns 512 &
job=$!
for i in 1 2 3 4 5;do sleep 10;sample;done
wait "$job"
sleep 2;sample
