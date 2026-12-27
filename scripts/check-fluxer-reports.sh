#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Requires a disposable cluster populated by website's check-queue.sh.
set -euo pipefail
cd "$(dirname "$0")/.."
[[ ${PGDATABASE:-} == pakka_queue_test ]] || { echo "Use a disposable pakka_queue_test database" >&2; exit 1; }
dir=$(mktemp -d "${TMPDIR:?}/pakka-queue.XXXXXX")
trap 'rm -rf -- "$dir"' EXIT
psql -Xqw -v ON_ERROR_STOP=1 <<'SQL'
ALTER ROLE queue_test_reader LOGIN;
INSERT INTO public.fluxer_kv
SELECT table_name, row_data || '{"category":"child_safety","report_id":{"value":"777"},"reported_channel_id":{"value":"999"}}'
FROM public.fluxer_kv WHERE row_data #>> '{report_id,value}' = '9';
SQL
export PGUSER=queue_test_reader
scripts/refresh-fluxer-reports.sh "$dir/current"
cp "$dir/current" "$dir/before"
if scripts/refresh-fluxer-reports.sh "$dir/current" false; then exit 1; fi
cmp "$dir/current" "$dir/before"
PAKKA_TEST_QUEUE_FIXTURE="$dir/current" GOWORK=off go test -count=1 -run '^TestFluxerQueueExport$' ./internal/server
