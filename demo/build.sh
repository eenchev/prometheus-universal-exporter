#!/bin/sh
# Builds the exporter and the Target Allocator that the demo records
# (docs/DEMO.md) into BIN: the checked-out commit, with every request type
# of the default build, the opt-in mongodb, modbus, mqtt, opcua,
# gcpmonitoring and kafka, and the discovery_rules feature, stamped with its
# version (git describe of the newest exporter tag) and revision. Run it
# from the repository root.
set -eu
BIN=${BIN:?BIN is the folder for the binaries}
rev=$(git rev-parse HEAD)
version=$(git describe --tags --match 'exporter/*' "$rev" 2>/dev/null || echo "0.0.0-dev")
version=${version#exporter/prometheus-universal-exporter-v}
tags=$(sh tools/request-type-tags.sh '' '' mongodb,modbus,mqtt,opcua,gcpmonitoring,kafka discovery_rules)
flags="-s -w -X main.version=$version -X main.revision=$rev"
mkdir -p "$BIN"
go build -trimpath -buildvcs=false -ldflags="$flags" -tags "$tags" -o "$BIN/prometheus-universal-exporter" .
go build -trimpath -buildvcs=false -ldflags="$flags" -tags "$tags" -o "$BIN/pue-allocator" ./cmd/pue-allocator
"$BIN/pue-allocator" --version
