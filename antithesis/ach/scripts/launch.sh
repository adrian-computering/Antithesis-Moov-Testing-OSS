#!/bin/sh
# Build, validate and launch the ach workload on Antithesis.
# Usage: scripts/launch.sh <max-compute-hours> [extra snouty launch args]
set -eu
here=$(cd "$(dirname "$0")/.." && pwd)
hours=${1:?max compute hours}
shift
cd "$here/config"
docker compose build
snouty validate "$here/config"
snouty launch --launcher basic_test \
  --config "$here/config" \
  --fault-tolerance resilient \
  --fault-exclusions '^driver$' \
  --max-compute-hours "$hours" \
  --param attrs.workload=moov-ach \
  --param attrs.sut_version=v1.71.2 \
  --param attrs.plugin_version=0.3.0 \
  "$@"
