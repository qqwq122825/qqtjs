#!/bin/sh
# Run against an isolated single host/VM. Writes only to stdout and .run/.
set -eu
cd "$(dirname "$0")"
# Ephemeral credential shared by this isolated test and its local inspector.
if [ -z "${PANEL_PASSWORD:-}" ]; then
  PANEL_PASSWORD=$(od -An -N 24 -tx1 /dev/urandom | tr -d ' \n')
  [ "${#PANEL_PASSWORD}" -eq 48 ] || exit 1
  export PANEL_PASSWORD
fi
export NO_BUILD=1 GOMAXPROCS=4
origin="http://127.0.0.1:${EDGE_PORT:-8090}"
get(){
 if command -v curl >/dev/null 2>&1;then curl -fsS --max-time 2 "$1";else wget -T 2 -q -O - "$1";fi
}
sample(){
 bin/qqtjs bench -url "$origin" -inspect stats | sed 's/,"history":.*/}/'
}
trial(){
 mode=$1;rate=$2;dur=$3;delay=$4
 echo "TRIAL mode=$mode rate=$rate duration=${dur}s delay_ms=$delay conns=64 workload=small"
 bin/qqtjs bench -url "$origin" -mode "$mode" -rate "$rate" -duration "${dur}s" -conns 64 -workload small -delay-ms "$delay" &
 job=$!
 sleep "$((dur / 2))"
 sample
 wait "$job"
}
./run.sh start
trap './run.sh stop' EXIT
./run.sh smoke
echo "GET /v3/client_info";get "$origin/v3/client_info";echo
for mode in post ws;do
 for level in medium large;do
    echo "VERIFY mode=$mode workload=$level"
    bin/qqtjs bench -url "$origin" -once -mode "$mode" -workload "$level"
 done
done
bin/qqtjs bench -url "$origin" -inspect panel | grep -m1 -o '<title>[^<]*</title>'
trial post 1000 10 0
trial ws 300 10 0
sleep 2
bin/qqtjs bench -url "$origin" -inspect metrics | grep -v "_bucket"
sha256sum bin/qqtjs bin/qqtjs-gateway bin/qqtjs-worker bin/qqtjs-alt-worker 2>/dev/null || shasum -a 256 bin/qqtjs bin/qqtjs-gateway bin/qqtjs-worker bin/qqtjs-alt-worker
echo "SWAP before: $(cat .run/gateway.pid)"
./run.sh swap alt-worker
./run.sh smoke
get "$origin/v3/client_info";echo
echo "SWAP after: $(cat .run/gateway.pid)"
SLOTS=4 ./run.sh swap mock-worker
trial post 200 4 100
trial ws 200 4 100
sleep 2
sample
./run.sh smoke
