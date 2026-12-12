#!/usr/bin/env bash
set -euo pipefail
host=${1:?usage: scripts/deploy.sh <ssh-host>   (needs root ssh access to the host)}
cd "$(dirname "$0")/.."
bin=$(mktemp)
trap 'rm -f "$bin"' EXIT
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$bin" .
ssh "$host" 'set -e; d=$(mktemp -d); trap "rm -rf $d" EXIT; cat > $d/bin; install -m 755 $d/bin /usr/local/bin/solax-relay' < "$bin"
ssh "$host" 'set -e; d=$(mktemp -d); trap "rm -rf $d" EXIT; cat > $d/unit; install -m 644 $d/unit /etc/systemd/system/solax-relay.service; systemctl daemon-reload; systemctl restart solax-relay; sleep 2; systemctl is-active solax-relay' < deploy/solax-relay.service
