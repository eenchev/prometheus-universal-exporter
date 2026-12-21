#!/bin/sh
# Starts what the demo records (docs/DEMO.md): the fake backends of
# demo/feed, one Target Allocator and two exporters, all on 127.0.0.1. The
# demo's Postgres must already answer on 127.0.0.1:55432 with demo/conf/init.sql
# loaded, its MySQL on 127.0.0.1:53306 with demo/conf/init-mysql.sql and its
# MongoDB on 127.0.0.1:57017 with demo/conf/init-mongo.js (CI runs them as
# service containers). The dispatch job's textfiles go to /tmp/pue-demo-files,
# the dispatch_textfile collector's root. BIN is the folder with the
# prometheus-universal-exporter and pue-allocator binaries, built with the
# discovery_rules tag; OUT gets the logs.
#
# The fake cluster's service account goes where Kubernetes mounts it, so the
# allocator and the exporters find the cluster as a pod does. That folder
# needs root, as CI's runner has.
set -eu
cd "$(dirname "$0")"
BIN=${BIN:?BIN is the folder of the binaries}
OUT=${OUT:-/tmp/pue-demo}
SA=/var/run/secrets/kubernetes.io/serviceaccount
mkdir -p "$OUT"
sudo mkdir -p "$SA"
sudo chown "$(id -u)" "$SA"
export KUBERNETES_SERVICE_HOST=127.0.0.1 KUBERNETES_SERVICE_PORT=8443

# wait_for URL SECONDS LOG waits until URL answers 2xx, retrying once a
# second. A refused connection, or the 503 of /ready while an instance
# settles or waits for its bundle, is expected on the way: each retry says
# so in one line. If it never answers, it says so with the end of the log,
# and the script fails.
wait_for() {
  i=1
  while ! curl -fsS -o /dev/null "$1" 2>"$OUT/curl.err"; do
    if [ "$i" -ge "$2" ]; then
      echo "error: $1 did not answer within $2 s ($(cat "$OUT/curl.err")); the end of $3:" >&2
      tail -n 40 "$3" >&2
      exit 1
    fi
    echo "retry $i of $2, expected while it starts: $1 is not ready yet ($(cat "$OUT/curl.err"))"
    i=$((i + 1))
    sleep 1
  done
  echo "ready: $1"
}

rm -rf /tmp/pue-demo-files
go run ./feed -kube-dir "$SA" -files-dir /tmp/pue-demo-files >"$OUT/feed.log" 2>&1 &
wait_for http://127.0.0.1:8190/sd/nodes 120 "$OUT/feed.log"
cd conf
"$BIN/pue-allocator" --config.file=config.yaml \
  --static-targets-file=static-targets.yaml --probe-targets-file=probe-targets.yaml \
  --web.listen-address=127.0.0.1:8090 --settle=3s --heartbeat.interval=3s \
  >"$OUT/allocator.log" 2>&1 &
cd ..
for i in 1 2; do
  # A bundle cached by an earlier run would serve old collectors until the
  # allocator answers.
  rm -rf "$OUT/cache$i"
  mkdir -p "$OUT/cache$i"
  "$BIN/prometheus-universal-exporter" --allocator.url=http://127.0.0.1:8090 \
    --allocator.member="exporter-$i" --allocator.cache-dir="$OUT/cache$i" \
    --allocator.advertise="127.0.0.1:818$i" --web.listen-address="127.0.0.1:818$i" \
    --web.debug=full --web.status-refresh=5s >"$OUT/exporter-$i.log" 2>&1 &
done
wait_for http://127.0.0.1:8090/ready 60 "$OUT/allocator.log"
wait_for http://127.0.0.1:8181/ready 60 "$OUT/exporter-1.log"
wait_for http://127.0.0.1:8182/ready 60 "$OUT/exporter-2.log"
echo "the demo is up: allocator on 127.0.0.1:8090, exporters on 127.0.0.1:8181 and 127.0.0.1:8182"
