#!/bin/sh
# Isolated single-host test. Does not start any other service.
set -eu
cd "$(dirname "$0")"
# Ephemeral credential shared by this isolated test and its local inspector.
if [ -z "${PANEL_PASSWORD:-}" ]; then
  PANEL_PASSWORD=$(od -An -N 24 -tx1 /dev/urandom | tr -d ' \n')
  [ "${#PANEL_PASSWORD}" -eq 48 ] || exit 1
  export PANEL_PASSWORD
fi
./reception > /tmp/reception-single.log 2>&1 &
pid=$!
trap 'kill -TERM "$pid" 2>/dev/null || :' EXIT
sleep 2
kill -0 "$pid"
cat /tmp/reception-single.log
./reception bench -once -mode post
./reception bench -once -mode ws
sample(){ ./reception bench -inspect stats | sed 's/,"history":.*/}/'; }
trial(){
 echo "START: $*"
 ./reception bench "$@" &
 job=$!
 sleep 3
 sample
 wait "$job"
}
./reception bench -rate 1000 -duration 3s
trial -mode post -workload small -rate 10000 -duration 30s -conns 256
trial -mode post -workload small -rate 12000 -duration 10s -conns 256
trial -mode ws -workload small -rate 300 -duration 8s -conns 64
trial -mode post -workload medium -rate 500 -duration 6s -conns 16
trial -mode post -workload large -rate 200 -duration 8s -conns 12
sleep 2
sample
