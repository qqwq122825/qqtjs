#!/bin/sh
set -eu
cd "$(dirname "$0")"
base=$(pwd -P)
mkdir -p .run bin
edge=${EDGE_PORT:-8090}
worker=${WORKER_PORT:-8081}
url=${WORKER_URL:-http://127.0.0.1:$worker}
port() { case "$1" in ''|*[!0-9]*) return 1;; esac; [ "$1" -gt 0 ] && [ "$1" -le 65535 ]; }
port "$edge" && port "$worker" || { echo 'invalid port' >&2; exit 2; }
build(){
  go build -trimpath -tags mockworker -o bin/qqtjs .
  go build -trimpath -o bin/qqtjs-gateway ./gateway
  go build -trimpath -tags mockworker -o bin/qqtjs-worker ./mock-worker
  go build -trimpath -o bin/qqtjs-alt-worker ./alt-worker
}
own(){
  [ -f ".run/$1.pid" ] || return 1
  read -r pid exe < ".run/$1.pid" || return 1
  case "$pid" in ''|*[!0-9]*|0|1) return 1;; esac
  case "$exe" in qqtjs-gateway|qqtjs-worker|qqtjs-alt-worker) :;; *) return 1;; esac
  kill -0 "$pid" 2>/dev/null || return 1
  if [ -d /proc/"$pid" ]; then
    path=$(readlink /proc/"$pid"/exe 2>/dev/null || :)
  else
    path=$(ps -p "$pid" -o command= 2>/dev/null || :)
  fi
  case "$path" in "$base/bin/$exe"|"$base/bin/$exe "*) return 0;; *) return 1;; esac
}
stop_one(){
  if own "$1"; then
    kill -TERM "$pid" 2>/dev/null || :
    i=0
    while own "$1"; do
      i=$((i+1)); [ "$i" -lt 125 ] || { echo "$1 stop timeout" >&2;return 1; }
      sleep .1
    done
  fi
  rm -f ".run/$1.pid"
}
ready(){
  if command -v curl >/dev/null 2>&1; then
    curl --noproxy '*' -fsS --max-time 1 "$1/healthz" >/dev/null 2>&1
  else
    wget -q -T 1 -O /dev/null "$1/healthz" 2>/dev/null
  fi
}
launch(){
  role=$1; program=$2; addr=$3; shift 3
  nohup "$base/bin/$program" "$@" < /dev/null > ".run/$role.log" 2>&1 &
  child=$!
  echo "$child $program" > ".run/$role.pid"
  i=0
  while [ "$i" -lt 125 ]; do
     sleep .1
     kill -0 "$child" 2>/dev/null || break
     if ready "$addr" && own "$role"; then echo "$role pid=$child $addr ($program)";return 0;fi
     i=$((i+1))
  done
  cat ".run/$role.log" >&2; stop_one "$role"; return 1
}
start_worker(){
  case "$1" in mock-worker) worker_exe=qqtjs-worker;; alt-worker) worker_exe=qqtjs-alt-worker;; *) echo 'expected mock-worker or alt-worker' >&2;return 1;; esac
  launch worker "$worker_exe" "$url" -listen "127.0.0.1:$worker" -slots "${SLOTS:-32}" -timeout "${WORKER_TIMEOUT:-5s}" -sessions "${SESSIONS:-512}" -body "${BODY:-16384}" -message "${MESSAGE:-65536}" -connections "${CONNECTIONS:-4096}" -idle "${IDLE:-30s}" -lifetime "${LIFETIME:-5m}"
}
# No fixed core count on normal starts. Bench fixtures may explicitly set GOMAXPROCS.
# Reduce a high file descriptor ceiling; never raise a system-wide setting.
if [ "$(ulimit -n)" = unlimited ] || [ "$(ulimit -n)" -gt 16384 ]; then ulimit -n 16384;fi
case "${1:-start}" in
 build) build;;
 start)
  if own gateway || own worker;then echo 'already running; use ./run.sh stop first' >&2;exit 1;fi
  if [ "${NO_BUILD:-0}" != 1 ];then build;fi
  if [ -z "${WORKER_URL:-}" ];then start_worker "${WORKER_BIN:-mock-worker}";else ready "$url" || { echo 'Worker not ready' >&2;exit 1; };fi
  if ! launch gateway qqtjs-gateway "http://127.0.0.1:$edge" -listen "127.0.0.1:$edge" -worker "$url" -max-inflight "${INFLIGHT:-0}" -timeout "${EDGE_TIMEOUT:-6s}" -sessions "${EDGE_SESSIONS:-0}" -body "${BODY:-16384}" -message "${MESSAGE:-65536}" -connections "${CONNECTIONS:-4096}" -idle "${IDLE:-30s}" -lifetime "${LIFETIME:-5m}"; then stop_one worker; exit 1;fi
  echo "panel http://127.0.0.1:$edge/panel";;
 stop) stop_one gateway;stop_one worker;echo stopped;;
 swap)
  [ -z "${WORKER_URL:-}" ] && own gateway && own worker || { echo 'managed services required' >&2;exit 1; }
  case "${2:-alt-worker}" in alt-worker|mock-worker) :;; *) exit 2;; esac
  stop_one worker;start_worker "${2:-alt-worker}";;
 smoke)
  for mode in post ws;do bin/qqtjs bench -url "http://127.0.0.1:$edge" -mode "$mode" -once;done;;
 bench)
  for mode in post ws;do bin/qqtjs bench -url "http://127.0.0.1:$edge" -mode "$mode" -rate "${RATE:-100}" -duration "${DURATION:-10s}" -conns "${CONNS:-64}" -workload "${WORKLOAD:-small}" -delay-ms "${DELAY_MS:-0}";done;;
 *) echo "usage: $0 {build|start|smoke|bench|swap [alt-worker|mock-worker]|stop}" >&2;exit 2;;
esac
