#!/usr/bin/env bash
# Judges WaxSeal in a compose stack that is already up. YouTube does not
# serve every runner's address: a daemon it refuses at start serves anyway
# and turns healthy. That refusal is a warning; everything else about the
# daemon not coming up fails:
#
#   - neither healthy nor "startup checks failed" in its log: it never got
#     past its flags, its port or its browser's launch
#   - "startup checks failed": its browser failed twice running, or the
#     session it attested could not mint
#   - a refused warm-up that could not reach YouTube while this runner can
#     (its first background retry decides: a hiccup at boot that the retry
#     clears is no failure)
#
# The daemon restarts itself after a failed start, so two failures are
# waited for.
#
#   waxseal-starts.sh <compose-file>
set -euo pipefail

[ $# -eq 1 ] || {
  echo "usage: waxseal-starts.sh <compose-file>" >&2
  exit 2
}
file=$1
compose() { docker compose -f "$file" "$@"; }

id=$(compose ps -aq waxseal)
[ -n "$id" ] || {
  echo "::error::the stack has no WaxSeal container"
  exit 1
}

# Twice the daemon's own budget for a verdict: its warm-up is cut at 120s.
deadline=$((SECONDS + 240))
failed=()
while (( SECONDS < deadline )); do
  health=$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{end}}' "$id" 2> /dev/null || true)
  if [ "$health" = healthy ]; then
    # A daemon that serves after a refused warm-up has logged it by now
    # (it logs the verdict before it serves), and retries it in the
    # background: the first retry's verdict is what counts. It comes a
    # retry's wait (15s at first) plus at most one attempt (120s) later.
    refused=$(compose logs --no-color waxseal 2>&1 | grep -F 'startup warm-up failed; serving' | tail -n 1 || true)
    if [ -z "$refused" ]; then
      echo "WaxSeal is healthy"
      exit 0
    fi
    verdict=
    retry_deadline=$((SECONDS + 150))
    while (( SECONDS < retry_deadline )); do
      verdict=$(compose logs --no-color waxseal 2>&1 | grep -E 'background warm-up (attested a session|attempt failed|failed in the browser itself)' | tail -n 1 || true)
      [ -n "$verdict" ] && break
      sleep 2
    done
    case $verdict in
      *'attested a session'*)
        echo "WaxSeal is healthy: its warm-up failed at start and attested on a retry"
        exit 0
        ;;
      '')
        echo "::warning::WaxSeal serves, but YouTube did not serve it at start on this runner and no retry answered in time: ${refused##*err=}"
        exit 0
        ;;
    esac
    cause=${verdict##*err=}
    case $cause in
      *'net::ERR_'*)
        # The daemon runs on the host's network: what it cannot reach,
        # this runner cannot either, unless the fault is the daemon's.
        if curl -sS -o /dev/null --max-time 15 https://www.youtube.com/; then
          echo "::error::WaxSeal cannot reach YouTube and this runner can: $cause"
          exit 1
        fi
        ;;
    esac
    echo "::warning::WaxSeal serves, but YouTube did not serve it on this runner: $cause"
    exit 0
  fi
  mapfile -t failed < <(compose logs --no-color waxseal 2>&1 | grep 'startup checks failed' || true)
  (( ${#failed[@]} < 2 )) || break
  sleep 2
done
if (( ${#failed[@]} == 0 )); then
  echo "::error::WaxSeal neither turned healthy nor reached its startup checks"
  exit 1
fi

printf '%s\n' "${failed[@]}"
echo "::error::WaxSeal's startup checks failed: ${failed[-1]##*err=}"
exit 1
