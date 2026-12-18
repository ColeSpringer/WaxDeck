#!/usr/bin/env bash
# Pulls a compose file's images (or the named services'), three tries in
# all. Docker's containerd image store resumes a layer download that the
# registry ends cleanly but not one it resets, and one reset fails `up`.
#
#   compose-pull.sh <compose-file> [service...]
set -euo pipefail

[ $# -ge 1 ] || {
  echo "usage: compose-pull.sh <compose-file> [service...]" >&2
  exit 2
}
file=$1
shift
for attempt in 1 2 3; do
  if docker compose -f "$file" pull "$@"; then
    exit 0
  fi
  if [ "$attempt" -eq 3 ]; then
    echo "::error::$file's images did not pull in three tries"
    exit 1
  fi
  echo "compose-pull: the pull failed (try $attempt of 3); retrying in 10s" >&2
  sleep 10
done
