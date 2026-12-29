#!/bin/sh
# Starts what the demo records (docs/DEMO.md): the fake backends of
# demo/feed, two Target Allocator instances, peers of which the one on
# 127.0.0.1:8090 leads and the one on 127.0.0.2:8090 follows, and two
# exporters. Everything listens on the loopback addresses 127.0.0.1 and
# 127.0.0.2 (Linux answers on all of 127.0.0.0/8). The exporters reach the
# allocator by the name pue-allocator, which /etc/hosts gives both
# addresses, so they heartbeat both instances, as with a headless Service. The
# demo's Postgres must already answer on 127.0.0.1:55432 with demo/conf/init.sql
# loaded, its MySQL on 127.0.0.1:53306 with demo/conf/init-mysql.sql and its
# MongoDB on 127.0.0.1:57017 with demo/conf/init-mongo.js (CI runs them as
# service containers). The dispatch job's textfiles go to /tmp/pue-demo-files,
# the root of the dispatch_textfile and
# dispatch_directory collectors. BIN is the folder with the
# prometheus-universal-exporter and pue-allocator binaries, built with the
# discovery_rules tag; OUT gets the logs.
#
# The fake cluster's service account goes where Kubernetes mounts it, so the
# allocator and the exporters find the cluster as a pod does. That folder,
# and the lines of /etc/hosts, need root, as CI's runner has. The exporters
# get their Google access token from the feed's metadata server, as on
# Google Cloud: GCE_METADATA_HOST names it. The access key of the feed's S3
# bucket is in the environment, where the AWS SDK looks for one first.
set -eu
cd "$(dirname "$0")"
BIN=${BIN:?BIN is the folder of the binaries}
OUT=${OUT:-/tmp/pue-demo}
SA=/var/run/secrets/kubernetes.io/serviceaccount
mkdir -p "$OUT"
sudo mkdir -p "$SA"
sudo chown "$(id -u)" "$SA"
export KUBERNETES_SERVICE_HOST=127.0.0.1 KUBERNETES_SERVICE_PORT=8443
export GCE_METADATA_HOST=127.0.0.1:8190 GOOGLE_APPLICATION_CREDENTIALS=
export AWS_ACCESS_KEY_ID=demo AWS_SECRET_ACCESS_KEY=demo AWS_EC2_METADATA_DISABLED=true
for ip in 127.0.0.1 127.0.0.2; do
  grep -q "^$ip pue-allocator\$" /etc/hosts || echo "$ip pue-allocator" | sudo tee -a /etc/hosts >/dev/null
done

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

# Servers left from an earlier start hold the ports, and the new ones would
# end at once: the old feed would then serve a certificate that is no longer
# the one beside it.
for url in http://127.0.0.1:8190/ http://127.0.0.1:8090/health http://127.0.0.2:8090/health http://127.0.0.1:8181/health http://127.0.0.1:8182/health; do
  if curl -sS -o /dev/null --max-time 2 "$url" 2>/dev/null; then
    echo "error: $url answers already: stop the servers of an earlier start first" >&2
    exit 1
  fi
done

rm -rf /tmp/pue-demo-files
go run ./feed -kube-dir "$SA" -files-dir /tmp/pue-demo-files >"$OUT/feed.log" 2>&1 &
wait_for http://127.0.0.1:8190/sd/nodes 120 "$OUT/feed.log"
cd conf
# Both vote for the instance with the lowest address, 127.0.0.1:8090, which
# leads about 11 seconds after they start.
# The follower takes what the leader's discovery sources found from its
# snapshot, so both serve the same bundles and service discovery answers.
for role in leader follower; do
  ip=127.0.0.1
  [ "$role" = follower ] && ip=127.0.0.2
  "$BIN/pue-allocator" --config.file=config.yaml \
    --static-targets.file=static-targets.yaml --probe-targets.file=probe-targets.yaml \
    --web.listen-address="$ip:8090" --members.settle=3s --members.heartbeat-interval=3s \
    --peers=127.0.0.1:8090,127.0.0.2:8090 --self-metrics.file=allocator-self-metrics.yaml \
    >"$OUT/allocator-$role.log" 2>&1 &
done
cd ..
for i in 1 2; do
  # A bundle cached by an earlier run would serve old collectors until the
  # allocator answers.
  rm -rf "$OUT/cache$i"
  mkdir -p "$OUT/cache$i"
  "$BIN/prometheus-universal-exporter" --allocator.url=http://pue-allocator:8090 \
    --allocator.member="exporter-$i" --allocator.cache-dir="$OUT/cache$i" \
    --allocator.advertise="127.0.0.1:818$i" --web.listen-address="127.0.0.1:818$i" \
    --web.debug=full --web.status-refresh=30s --probe.max-concurrent=64 >"$OUT/exporter-$i.log" 2>&1 &
done
wait_for http://127.0.0.1:8090/ready 60 "$OUT/allocator-leader.log"
wait_for http://127.0.0.2:8090/ready 60 "$OUT/allocator-follower.log"
wait_for http://127.0.0.1:8181/ready 60 "$OUT/exporter-1.log"
wait_for http://127.0.0.1:8182/ready 60 "$OUT/exporter-2.log"
echo "the demo is up: the allocator leader on 127.0.0.1:8090, its follower on 127.0.0.2:8090, exporters on 127.0.0.1:8181 and 127.0.0.1:8182"
