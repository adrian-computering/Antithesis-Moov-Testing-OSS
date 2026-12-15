#!/bin/sh
# Run the workload locally for SECONDS (default 180) and report the assertions that would fail.
# Output goes to ../runs/local-<timestamp>/.
set -eu
here=$(cd "$(dirname "$0")/.." && pwd)
secs=${1:-180}
out="$here/runs/local-$(date +%Y%m%d-%H%M%S)"
mkdir -p "$out"
export COMPOSE_FILE="$here/config/docker-compose.yaml:$here/local/docker-compose.local.yaml"
export COMPOSE_PROJECT_NAME=achlocal
docker compose down -v >/dev/null 2>&1 || true
docker compose up -d --build
docker compose exec -T driver /opt/antithesis/test/v1/main/first_start_workload
timeout 300 sh -c 'until docker compose exec -T driver grep -qs antithesis_setup /tmp/sdk.jsonl; do sleep 2; done'
sleep "$secs"
docker compose cp driver:/tmp/sdk.jsonl "$out/sdk.jsonl"
docker compose logs > "$out/compose.log" 2>&1
docker compose exec -T driver jq --version
docker compose down -v
"$here/scripts/report-local.sh" "$out/sdk.jsonl"
echo "evidence in $out"
