#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# The optional command prefix can run psql in a private database container.
set -euo pipefail
umask 077
out=${1:?expected destination file}
shift
tmp=$(mktemp "$out.XXXXXX")
trap 'rm -f -- "$tmp"' EXIT
"$@" psql -XAtqw -v ON_ERROR_STOP=1 < "$(dirname "$0")/fluxer-reports.sql" > "$tmp"
test -s "$tmp"
mv -f -- "$tmp" "$out"
