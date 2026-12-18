#!/usr/bin/env bash
# The server with matching on, for the review journeys that need
# candidates: the main stack identifies nothing, so no entry there ever
# has one. Its own sourceserv is the acquisition source, MusicBrainz and
# the Cover Art Archive at once, answering a fixed table of releases.
# No sidecar and no IdP.
set -euo pipefail

E2E_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RUN_DIR="$E2E_DIR/.run-matching"

# Native form for the server's env paths, as in run-stack.sh.
RUN_DIR_NATIVE="$RUN_DIR"
command -v cygpath >/dev/null 2>&1 && RUN_DIR_NATIVE="$(cygpath -m "$RUN_DIR")"

rm -rf "$RUN_DIR"
mkdir -p "$RUN_DIR"/{library,waxdeck-data,source}

# A managed root holding what a household's first scan finds: its entries
# are the queue the downloads join, and the fixtures' libraryReady waits
# for these four items.
(cd "$E2E_DIR/../fixtures" && go run ./cmd/fixturegen -out "$RUN_DIR_NATIVE/library" -preset upload >/dev/null)
(cd "$E2E_DIR/../fixtures" && go build -o "$RUN_DIR_NATIVE/sourceserv" ./cmd/sourceserv)

"$RUN_DIR/sourceserv" -addr 127.0.0.1:4433 -dir "$RUN_DIR_NATIVE/source" -generate &
SOURCESERV=$!

# Not exec: the script stays alive to forward its death to the children,
# as run-stack.sh does.
SERVER=
cleanup() {
	kill ${SERVER:+"$SERVER"} "$SOURCESERV" 2>/dev/null || true
}
trap cleanup EXIT INT TERM HUP

# The scan's entries ask MusicBrainz as soon as the server is up, so the
# stub answers first. The hit counts are not themselves counted.
for _ in $(seq 1 300); do
	curl -fsS http://127.0.0.1:4433/coverart/hits >/dev/null 2>&1 && break
	sleep 0.1
done

# The private-hosts switch lets an acquisition name the stub's loopback
# address, which the server refuses for a source link otherwise.
WAXDECK_ADDR=127.0.0.1:4432 \
WAXDECK_DATA_DIR="$RUN_DIR_NATIVE/waxdeck-data" \
WAXDECK_LIBRARY_ROOTS="lib=$RUN_DIR_NATIVE/library" \
WAXDECK_MANAGED_ROOTS="lib" \
WAXDECK_MATCHING=true \
WAXDECK_MUSICBRAINZ_BASE=http://127.0.0.1:4433/ws/2 \
WAXDECK_COVERART_BASE=http://127.0.0.1:4433/coverart \
WAXDECK_SOURCE_STUB_URL=http://127.0.0.1:4433 \
WAXDECK_ALLOW_PRIVATE_FEED_HOSTS=true \
WAXDECK_YOUTUBE=false \
WAXDECK_ARTIST_ART=false \
WAXDECK_SONIC_ANALYSIS=false \
WAXDECK_PUBLIC_BASE=http://localhost:4432 \
	"$E2E_DIR/../server/waxdeck" &
SERVER=$!
wait "$SERVER"
