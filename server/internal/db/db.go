// Package db owns waxdeck.db: WaxDeck's own state beside (never inside)
// the WaxBin catalog. One dedicated write connection and a small read
// pool, WAL with synchronous=NORMAL, and a busy timeout as
// belt-and-braces; intra-process SQLITE_BUSY is structurally avoided
// rather than retried.
package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"

	_ "modernc.org/sqlite"
)

// DB is the open database pair: w serializes every write, r serves
// concurrent reads.
type DB struct {
	w *sql.DB
	r *sql.DB
	// transcriptEvictions counts transcript cache eviction passes, which a
	// store under the bound never runs.
	transcriptEvictions atomic.Int64
	// gpodderWrites are the stamps of the writes gpodder reads that have
	// not committed yet.
	gpodderWrites writesInFlight
}

// migrations are applied in order; user_version tracks the last applied
// index + 1.
//
// Pre-release policy: the schema ships as the single baseline script
// below, and every schema change edits that script in place.
// user_version stays 1, the change's PR notes "delete
// data/waxdeck.db", and the fingerprint guard in migrate turns a stale
// dev database into a clear boot-time refusal instead of a latent "no
// such column" error. testdata/schema.golden mirrors the baseline as a
// normalized dump so each edit shows up as a reviewable semantic diff
// (regenerate with UPDATE_GOLDEN=1). At first release the baseline
// freezes and append-only migrations resume from index 1.
var migrations = []string{baselineSchema}

const baselineSchema = `
	-- Listen sessions: WaxDeck's listening record and the stats
	-- source. skipped_ms carries the client-reported silence-trim and
	-- speed-up savings behind the time-saved counter, and the time
	-- index serves the stats range scans.
	--
	-- mark_state is how a row says whether the played-mark it owes the
	-- catalog ever landed: 0 claimed, 1 landed, 2 not owed (the mark
	-- did not cross, could never apply, or the row is a radio tune-in,
	-- which is not an item). Ingest writes the outcome right after the
	-- marks, so a crash between the two leaves a 0 for the sweep to
	-- retry. The partial index is what keeps that sweep off the whole
	-- log, which is the largest table here, and it is keyed on arrival
	-- rather than on the play's own time: the sweep's age bound exists
	-- to leave a batch still being marked alone, and a replayed or
	-- imported play is backdated by design, so started_at would leave
	-- exactly those rows unprotected.
	--
	-- counted is whether the listen counted, decided once as the row is
	-- first written, from the item's length then.
	CREATE TABLE listen_sessions (
		id            INTEGER PRIMARY KEY,
		user_id       TEXT    NOT NULL,
		session_id    TEXT    NOT NULL,
		item_pid      TEXT    NOT NULL,
		media_type    TEXT    NOT NULL,
		started_at_ns INTEGER NOT NULL,
		ms_played     INTEGER NOT NULL,
		skipped_ms    INTEGER NOT NULL DEFAULT 0,
		finished      INTEGER NOT NULL DEFAULT 0,
		client        TEXT    NOT NULL DEFAULT '',
		source        TEXT    NOT NULL DEFAULT 'live',
		received_at_ns INTEGER NOT NULL,
		mark_state    INTEGER NOT NULL DEFAULT 0,
		counted       INTEGER NOT NULL DEFAULT 0,
		UNIQUE (user_id, session_id)
	);
	CREATE INDEX listen_sessions_by_item ON listen_sessions (user_id, item_pid, started_at_ns);
	CREATE INDEX listen_sessions_by_time ON listen_sessions (user_id, started_at_ns, id);
	CREATE INDEX listen_sessions_unmarked ON listen_sessions (received_at_ns) WHERE mark_state = 0;

	-- Accounts, sessions, and per-user server state. The catalog user
	-- (waxbin_user_pid) is created at provisioning; WaxDeck is the sole
	-- identity authority and WaxBin stores no credentials. username_ci
	-- carries the case-insensitive uniqueness the login path matches
	-- on. The perm_ block is the granular permission set; upload rights
	-- live on the user row (quota use derives from live upload rows);
	-- tag_rules is a JSON {allow, deny} document read whole, like prefs.
	CREATE TABLE users (
		id                 TEXT    PRIMARY KEY,
		username           TEXT    NOT NULL,
		username_ci        TEXT    NOT NULL UNIQUE,
		display_name       TEXT    NOT NULL DEFAULT '',
		password_hash      TEXT    NOT NULL DEFAULT '',
		roles              TEXT    NOT NULL DEFAULT 'user',
		disabled           INTEGER NOT NULL DEFAULT 0,
		library_access     TEXT    NOT NULL DEFAULT 'all',
		perm_download      INTEGER NOT NULL DEFAULT 1,
		perm_delete        INTEGER NOT NULL DEFAULT 0,
		perm_explicit      INTEGER NOT NULL DEFAULT 1,
		perm_shared_outputs INTEGER NOT NULL DEFAULT 1,
		perm_podcasts      INTEGER NOT NULL DEFAULT 1,
		max_transcode_kbps INTEGER NOT NULL DEFAULT 0,
		max_serve_kbps     INTEGER NOT NULL DEFAULT 0,
		upload_enabled     INTEGER NOT NULL DEFAULT 0,
		upload_quota_bytes INTEGER NOT NULL DEFAULT 0,
		tag_rules          TEXT    NOT NULL DEFAULT '',
		waxbin_user_pid    TEXT    NOT NULL,
		created_at_ns      INTEGER NOT NULL,
		updated_at_ns      INTEGER NOT NULL
	);
	CREATE TABLE identities (
		id            INTEGER PRIMARY KEY,
		user_id       TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		provider      TEXT    NOT NULL,
		subject       TEXT    NOT NULL,
		email         TEXT    NOT NULL DEFAULT '',
		created_at_ns INTEGER NOT NULL,
		UNIQUE (provider, subject)
	);
	CREATE INDEX identities_by_user ON identities (user_id);
	CREATE TABLE sessions (
		id              TEXT    PRIMARY KEY,
		user_id         TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		kind            TEXT    NOT NULL,
		token_hash      BLOB    NOT NULL UNIQUE,
		prev_token_hash BLOB,
		rotated_at_ns   INTEGER NOT NULL DEFAULT 0,
		csrf_token      TEXT    NOT NULL,
		device_name     TEXT    NOT NULL DEFAULT '',
		client          TEXT    NOT NULL DEFAULT '',
		created_at_ns   INTEGER NOT NULL,
		last_seen_ns    INTEGER NOT NULL,
		expires_at_ns   INTEGER NOT NULL
	);
	CREATE INDEX sessions_by_user ON sessions (user_id, created_at_ns);
	CREATE INDEX sessions_by_prev ON sessions (prev_token_hash) WHERE prev_token_hash IS NOT NULL;
	CREATE TABLE library_grants (
		user_id     TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		library_pid TEXT NOT NULL,
		PRIMARY KEY (user_id, library_pid)
	);
	CREATE TABLE prefs (
		user_id       TEXT    PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
		json          TEXT    NOT NULL,
		updated_at_ns INTEGER NOT NULL
	);
	CREATE TABLE job_clears (
		user_id       TEXT    PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
		cleared_at_ns INTEGER NOT NULL
	);
	-- Ended catalog jobs an account cleared one at a time; the ones at or
	-- below job_clears' mark are dropped as it moves.
	CREATE TABLE job_hides (
		user_id  TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		job_pid  TEXT    NOT NULL,
		ended_ns INTEGER NOT NULL,
		PRIMARY KEY (user_id, job_pid)
	);
	-- Which starter playlist each account was seeded with, and whether
	-- they threw it away. The seeded list is an ordinary owned playlist
	-- once it exists -- editable, renameable, deletable -- so this row
	-- is the only thing that distinguishes it, and it exists to answer
	-- one question: has this account already been offered this starter?
	-- dismissed is what makes a deletion stick, since the boot-time
	-- reconcile would otherwise mint it again on the next start.
	CREATE TABLE starter_playlists (
		user_id       TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		kind          TEXT    NOT NULL,
		playlist_pid  TEXT    NOT NULL DEFAULT '',
		dismissed     INTEGER NOT NULL DEFAULT 0,
		created_at_ns INTEGER NOT NULL,
		PRIMARY KEY (user_id, kind)
	);
	CREATE TABLE oauth_state (
		state         TEXT    PRIMARY KEY,
		provider      TEXT    NOT NULL,
		mode          TEXT    NOT NULL,
		code_verifier TEXT    NOT NULL,
		redirect_uri  TEXT    NOT NULL,
		redirect_to   TEXT    NOT NULL DEFAULT '',
		challenge     TEXT    NOT NULL DEFAULT '',
		loopback_port INTEGER NOT NULL DEFAULT 0,
		created_at_ns INTEGER NOT NULL,
		expires_at_ns INTEGER NOT NULL
	);
	-- A code is for an account, or for the request to join of somebody
	-- who may not have one yet, which its exchange then says.
	CREATE TABLE oidc_codes (
		code_hash     BLOB    PRIMARY KEY,
		user_id       TEXT    REFERENCES users(id) ON DELETE CASCADE,
		request_id    TEXT    REFERENCES join_requests(id) ON DELETE CASCADE,
		challenge     TEXT    NOT NULL DEFAULT '',
		created_at_ns INTEGER NOT NULL,
		expires_at_ns INTEGER NOT NULL
	);

	-- Sync and compatibility-API state. event_log is the server change
	-- stream (the serverSeq cursor): one row per user-scoped state
	-- change, written by the sole writer (the service) at mutation
	-- time. play_state_stamps holds when each user last moved an item's
	-- position, which orders an offline position replay against the
	-- observation it competes with, and when the server saw its play
	-- state change (seen_ns), which is what the gpodder surface reports
	-- as new unless an uploaded gpodder action made that change
	-- (gpodder_action, its id) and the action log still keeps it to say
	-- so. WaxBin's play_state row has only one UpdatedAt, which position
	-- checkpoints bump constantly. Star and rating stamps used to live
	-- here too; the catalog orders those itself now, by the recorded time
	-- its writes carry. sync_state is a small key-value
	-- table for stream generations, floors, cursors, per-user grant
	-- epochs, and the schema baseline fingerprint. app_passwords hold
	-- the recoverable per-client secrets the Subsonic scheme demands,
	-- sealed with the server key; secret_hash serves apiKey lookup.
	-- subsonic_music_folders gives each music library the stable folder
	-- id a Subsonic client keeps, assigned the first time it is listed;
	-- subsonic_bookmarks hold the protocol's bookmarks for any kind of
	-- item, beside the spoken-word resume positions the catalog keeps.
	CREATE TABLE event_log (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id       TEXT    NOT NULL,
		kind          TEXT    NOT NULL,
		item_pid      TEXT    NOT NULL DEFAULT '',
		created_at_ns INTEGER NOT NULL
	);
	CREATE INDEX event_log_by_user ON event_log (user_id, id);
	CREATE TABLE play_state_stamps (
		user_id     TEXT    NOT NULL,
		item_pid    TEXT    NOT NULL,
		position_ns    INTEGER NOT NULL DEFAULT 0,
		seen_ns        INTEGER NOT NULL DEFAULT 0,
		gpodder_action INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (user_id, item_pid)
	);
	CREATE INDEX play_state_stamps_seen ON play_state_stamps (user_id, seen_ns, item_pid);
	CREATE TABLE sync_state (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);

	-- The library each item sat in as the catalog's change log moved,
	-- taken from each change row's own library, so the catalog delta
	-- tells an item a caller may hold from one only ever in libraries
	-- outside its grants. A change's rows name where the item sat from
	-- that change on, more than one where its trash rows name several;
	-- '' marks the change that dropped it. The service's markers stand
	-- for the podcast library, no library, and a library it could not
	-- follow. Rows superseded at or below the change log's floor go with
	-- it; where the journal stands is sync_state's.
	CREATE TABLE item_library_journal (
		item_pid    TEXT    NOT NULL,
		seq         INTEGER NOT NULL,
		library_pid TEXT    NOT NULL,
		PRIMARY KEY (item_pid, seq, library_pid)
	) WITHOUT ROWID;
	CREATE TABLE app_passwords (
		id            TEXT    PRIMARY KEY,
		user_id       TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		label         TEXT    NOT NULL,
		secret_enc    BLOB    NOT NULL,
		secret_hash   BLOB    NOT NULL UNIQUE,
		created_at_ns INTEGER NOT NULL,
		last_used_ns  INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX app_passwords_by_user ON app_passwords (user_id, created_at_ns);
	CREATE TABLE subsonic_music_folders (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		library_pid TEXT    NOT NULL UNIQUE
	);
	CREATE TABLE subsonic_bookmarks (
		user_id       TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		item_pid      TEXT    NOT NULL,
		position_ms   INTEGER NOT NULL,
		comment       TEXT    NOT NULL DEFAULT '',
		created_at_ns INTEGER NOT NULL,
		updated_at_ns INTEGER NOT NULL,
		PRIMARY KEY (user_id, item_pid)
	);

	-- Podcasts and audiobooks. Shows, episodes, and files are
	-- cataloged globally in waxbin.db; everything per user lives here.
	-- NULL in a settings column always means "server default", which
	-- is distinct from an explicit 0 or false. Retention resolves
	-- across a show's subscribers as the most generous union, so
	-- sweeps read podcast_subscriptions by show. A subscription's
	-- feed_url is the URL the account last subscribed the show by, and
	-- feed_login its own login: the catalog keeps one address and login
	-- per show, the feed_holder's, which the others take over when the
	-- show holds a credential and its stored access lapsed or its holder
	-- left. feed_state carries the refresh scheduler's per-feed failure
	-- accounting (the catalog keeps none), the last failure's reason
	-- among it. silence_maps cache the streaming sidecar's silence
	-- analysis keyed by audio essence, so retags and moves never
	-- invalidate a map but a re-encode or a detector revision does.
	-- The three queue tables are durable work queues drained by
	-- supervised workers with row leases; the gpodder tables serve the
	-- compatibility adapter, whose protocol speaks feed URLs and epoch
	-- seconds. A gpodder session is the cookie of one login, or of one
	-- request signed with Basic credentials (basic), gone with its app
	-- password or its account; presented marks one whose cookie came
	-- back. gpodder_holds say who keeps a show subscribed - holder ''
	-- for the first-party apps, else a device id - so one device's list
	-- releases only its own holds;
	-- gpodder_pending parks a feed a device added that could not be
	-- fetched for a reason that may pass, for a supervised retry: a row
	-- per device that asked, sharing one schedule. gpodder_sub_events
	-- keeps each show's latest subscription change, with the account's
	-- URL for the show at the time; removal numbers the account's
	-- removals in the order made, and the log keeps those within 10,000
	-- of the newest. gpodder_device_urls is what each device calls a
	-- show: the URL it last sent for it, or was last sent; removed_sec
	-- marks one a read told the device the show's removal under, with
	-- the second from which its reads let the URL go.
	-- gpodder_actions keeps each uploaded episode action once, seq
	-- numbering the account's in the order stored, and the log keeps the
	-- newest 20,000, trimming once a tenth more have piled up.
	-- gpodder_notices is what the account was told of a device's failed
	-- adds, by feed and reason, which it is not told again for a month
	-- whatever becomes of the inbox row that told it.
	CREATE TABLE podcast_subscriptions (
		user_id          TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		show_pid         TEXT    NOT NULL,
		folder           TEXT    NOT NULL DEFAULT '',
		private          INTEGER NOT NULL DEFAULT 0,
		-- The order the account reads the episodes in; '' for the default.
		episode_order    TEXT    NOT NULL DEFAULT '',
		retention_keep   INTEGER,
		auto_download    INTEGER NOT NULL DEFAULT 0,
		speed            REAL,
		trim_silence     INTEGER,
		voice_boost      INTEGER,
		skip_intro_secs  INTEGER,
		skip_outro_secs  INTEGER,
		-- The auto-download keyword filter, as JSON string arrays of
		-- title terms. NULL means unset, which admits everything.
		auto_dl_include  TEXT,
		auto_dl_exclude  TEXT,
		created_at_ns    INTEGER NOT NULL,
		updated_at_ns    INTEGER NOT NULL,
		feed_url         TEXT    NOT NULL DEFAULT '',
		-- The account's own feed login, sealed and bound to the account
		-- and the show; NULL when it gave none.
		feed_login       BLOB,
		-- Set on the one follower whose address and login the show is
		-- fetched with.
		feed_holder      INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (user_id, show_pid)
	);
	CREATE INDEX podcast_subscriptions_by_show ON podcast_subscriptions (show_pid);
	CREATE UNIQUE INDEX podcast_subscriptions_feed_holder ON podcast_subscriptions (show_pid) WHERE feed_holder = 1;
	CREATE TABLE book_settings (
		user_id       TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		book_pid      TEXT    NOT NULL,
		speed         REAL,
		voice_boost   INTEGER,
		trim_silence  INTEGER,
		updated_at_ns INTEGER NOT NULL,
		PRIMARY KEY (user_id, book_pid)
	);
	-- Places a listener marked in a book on purpose, which is a
	-- different thing from the resume point in play_state: a book has
	-- one position and any number of bookmarks, and nothing here moves
	-- as playback does. The index is the read: every query is one
	-- user's marks in one book, in timeline order.
	CREATE TABLE book_bookmarks (
		id            TEXT    PRIMARY KEY,
		user_id       TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		book_pid      TEXT    NOT NULL,
		position_ms   INTEGER NOT NULL,
		note          TEXT    NOT NULL DEFAULT '',
		created_at_ns INTEGER NOT NULL
	);
	CREATE INDEX book_bookmarks_by_book ON book_bookmarks (user_id, book_pid, position_ms, id);
	-- Ids of removed marks: a create replayed after its mark was
	-- removed (the first answer lost) must not bring it back.
	CREATE TABLE book_bookmark_tombstones (
		id            TEXT    PRIMARY KEY,
		user_id       TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		removed_at_ns INTEGER NOT NULL
	);
	CREATE TABLE feed_state (
		show_pid             TEXT    PRIMARY KEY,
		consecutive_failures INTEGER NOT NULL DEFAULT 0,
		disabled             INTEGER NOT NULL DEFAULT 0,
		last_error           TEXT    NOT NULL DEFAULT '',
		last_reason          TEXT    NOT NULL DEFAULT '',
		last_attempt_ns      INTEGER NOT NULL DEFAULT 0,
		last_synced_ns       INTEGER NOT NULL DEFAULT 0
	);
	-- Live and upcoming YouTube entries a subscription's listing passed
	-- over, keyed by the listing's playlist id. The listing's cursor
	-- moves past them once a newer upload lands, so each poll looks at
	-- a few again, least recently probed first, until one can be
	-- cataloged, a verdict says it never will, or 90 days pass after a
	-- listing last showed it live (seen_ns): then the read stops listing
	-- it and the daily prune deletes it. One that aired is handed to the
	-- catalog under a token the poll's answer also carries in its cursor
	-- (handover, 0 until then); the next poll's cursor confirms it, and
	-- until then it is held.
	CREATE TABLE youtube_pending (
		source_id      TEXT    NOT NULL,
		video_id       TEXT    NOT NULL,
		seen_ns        INTEGER NOT NULL,
		last_probed_ns INTEGER NOT NULL,
		handover       INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (source_id, video_id)
	);
	CREATE TABLE silence_maps (
		essence_hash     TEXT    PRIMARY KEY,
		detector_version TEXT    NOT NULL,
		threshold_db     REAL    NOT NULL,
		min_seconds      REAL    NOT NULL,
		spans            TEXT    NOT NULL,
		duration_ms      INTEGER NOT NULL DEFAULT 0,
		integrated_lufs  REAL,
		true_peak_db     REAL,
		created_at_ns    INTEGER NOT NULL
	);
	CREATE TABLE analysis_queue (
		essence_hash   TEXT    PRIMARY KEY,
		item_pid       TEXT    NOT NULL,
		enqueued_at_ns INTEGER NOT NULL,
		attempts       INTEGER NOT NULL DEFAULT 0,
		lease_until_ns INTEGER NOT NULL DEFAULT 0,
		last_error     TEXT    NOT NULL DEFAULT ''
	);
	CREATE TABLE fetch_queue (
		episode_pid    TEXT    PRIMARY KEY,
		enqueued_at_ns INTEGER NOT NULL,
		attempts       INTEGER NOT NULL DEFAULT 0,
		lease_until_ns INTEGER NOT NULL DEFAULT 0,
		last_error     TEXT    NOT NULL DEFAULT ''
	);
	-- Who asked for a queued fetch, each told when it lands; an
	-- automatic fetch has nobody.
	CREATE TABLE fetch_requesters (
		episode_pid TEXT NOT NULL,
		user_id     TEXT NOT NULL,
		PRIMARY KEY (episode_pid, user_id)
	);
	-- A download somebody asked for, which retention keeps for them
	-- until they finish the episode after held_at_ns or stop following
	-- its show.
	CREATE TABLE fetch_holds (
		episode_pid TEXT    NOT NULL,
		user_id     TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		show_pid    TEXT    NOT NULL,
		held_at_ns  INTEGER NOT NULL,
		PRIMARY KEY (episode_pid, user_id)
	);
	CREATE INDEX fetch_holds_by_show ON fetch_holds (show_pid);
	CREATE TABLE retention_queue (
		show_pid       TEXT    PRIMARY KEY,
		enqueued_at_ns INTEGER NOT NULL
	);
	-- The display transcript cache. Its size, the sum of row_bytes, is
	-- kept in transcript_cache_size with every store and eviction; past
	-- its bound the rows read longest ago (read_at_ns) go first, read
	-- through transcript_cache_by_read.
	CREATE TABLE transcript_cache (
		episode_pid   TEXT    PRIMARY KEY,
		format        TEXT    NOT NULL DEFAULT '',
		cues          TEXT    NOT NULL DEFAULT '',
		negative      INTEGER NOT NULL DEFAULT 0,
		fail_reason   TEXT    NOT NULL DEFAULT '',
		fetched_at_ns INTEGER NOT NULL,
		read_at_ns    INTEGER NOT NULL DEFAULT 0,
		row_bytes     INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX transcript_cache_by_read ON transcript_cache (read_at_ns, episode_pid, row_bytes);
	CREATE TABLE transcript_cache_size (
		id    INTEGER PRIMARY KEY CHECK (id = 1),
		bytes INTEGER NOT NULL
	);
	-- sub_cursor_sec is the timestamp the device's last subscription read
	-- was answered with, 0 before it reads.
	CREATE TABLE gpodder_devices (
		user_id        TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		device_id      TEXT    NOT NULL,
		caption        TEXT    NOT NULL DEFAULT '',
		type           TEXT    NOT NULL DEFAULT 'other',
		created_at_ns  INTEGER NOT NULL,
		updated_at_ns  INTEGER NOT NULL,
		sub_cursor_sec INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (user_id, device_id)
	);
	CREATE TABLE gpodder_sub_events (
		id        INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id   TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		show_pid  TEXT    NOT NULL,
		feed_url  TEXT    NOT NULL,
		action    TEXT    NOT NULL,
		device_id TEXT    NOT NULL DEFAULT '',
		ts_sec    INTEGER NOT NULL,
		removal   INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX gpodder_sub_events_by_user ON gpodder_sub_events (user_id, id);
	CREATE UNIQUE INDEX gpodder_sub_events_by_show ON gpodder_sub_events (user_id, show_pid);
	CREATE INDEX gpodder_sub_events_removals ON gpodder_sub_events (user_id, removal) WHERE action = 'remove';
	CREATE TABLE gpodder_device_urls (
		user_id     TEXT    NOT NULL,
		device_id   TEXT    NOT NULL,
		show_pid    TEXT    NOT NULL,
		feed_url    TEXT    NOT NULL,
		removed_sec INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (user_id, device_id, show_pid),
		FOREIGN KEY (user_id, device_id) REFERENCES gpodder_devices (user_id, device_id) ON DELETE CASCADE
	);
	CREATE INDEX gpodder_device_urls_by_show ON gpodder_device_urls (user_id, show_pid);
	CREATE TABLE gpodder_actions (
		id           INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id      TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		seq          INTEGER NOT NULL,
		podcast_url  TEXT    NOT NULL,
		episode_url  TEXT    NOT NULL,
		device_id    TEXT    NOT NULL DEFAULT '',
		action       TEXT    NOT NULL,
		action_ts    TEXT    NOT NULL DEFAULT '',
		started_sec  INTEGER,
		position_sec INTEGER,
		total_sec    INTEGER,
		uploaded_sec INTEGER NOT NULL
	);
	CREATE INDEX gpodder_actions_by_user ON gpodder_actions (user_id, seq);
	CREATE INDEX gpodder_actions_by_episode ON gpodder_actions (user_id, episode_url);
	CREATE TABLE gpodder_notices (
		user_id   TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		device_id TEXT    NOT NULL,
		feed_key  TEXT    NOT NULL,
		reason    TEXT    NOT NULL,
		said_ns   INTEGER NOT NULL,
		PRIMARY KEY (user_id, device_id, feed_key, reason)
	);
	CREATE INDEX gpodder_notices_said ON gpodder_notices (said_ns);
	CREATE TABLE gpodder_sessions (
		id              TEXT    PRIMARY KEY,
		user_id         TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		app_password_id TEXT    NOT NULL REFERENCES app_passwords(id) ON DELETE CASCADE,
		token_hash      BLOB    NOT NULL UNIQUE,
		created_at_ns   INTEGER NOT NULL,
		expires_at_ns   INTEGER NOT NULL,
		basic           INTEGER NOT NULL DEFAULT 0,
		presented       INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX gpodder_sessions_by_user ON gpodder_sessions (user_id);
	CREATE INDEX gpodder_sessions_by_password ON gpodder_sessions (app_password_id, basic, created_at_ns);
	CREATE TABLE gpodder_holds (
		user_id  TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		show_pid TEXT NOT NULL,
		holder   TEXT NOT NULL,
		PRIMARY KEY (user_id, show_pid, holder)
	);
	CREATE INDEX gpodder_holds_by_holder ON gpodder_holds (user_id, holder);
	CREATE TABLE gpodder_pending (
		user_id       TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		feed_url      TEXT    NOT NULL,
		device_id     TEXT    NOT NULL,
		created_at_ns INTEGER NOT NULL,
		attempts      INTEGER NOT NULL DEFAULT 0,
		next_try_ns   INTEGER NOT NULL,
		last_error    TEXT    NOT NULL DEFAULT '',
		PRIMARY KEY (user_id, feed_url, device_id)
	);
	CREATE INDEX gpodder_pending_due ON gpodder_pending (next_try_ns);

	-- Internet radio stations, scrobbling connections and their
	-- durable delivery queue, notification targets with their outbox,
	-- and a small settings store for runtime-editable server
	-- configuration. A notification target is one delivery
	-- destination: scope server rows (user_id NULL) are
	-- administrator-managed and receive server-operations events,
	-- scope user rows belong to their creator; config is sealed with
	-- the server key, enabled_events is a JSON name array, and the
	-- health triple mirrors scrobble_connections. UnifiedPush
	-- registrations are kind unifiedpush rows deduped per owner on
	-- the endpoint via dedupe_key (NULL for every other kind, so the
	-- partial unique index sees only them; user_id COALESCEs to ''
	-- inside it because UNIQUE treats NULLs as always distinct, which
	-- would exempt server-scope rows). Outbox rows reference
	-- their target; config is read at delivery time so edits and
	-- revocations win, and deleting a target cascades its queue away.
	CREATE TABLE radio_stations (
		id            TEXT    PRIMARY KEY,
		name          TEXT    NOT NULL,
		stream_url    TEXT    NOT NULL UNIQUE,
		homepage_url  TEXT    NOT NULL DEFAULT '',
		logo_url      TEXT    NOT NULL DEFAULT '',
		created_by    TEXT    NOT NULL DEFAULT '',
		created_at_ns INTEGER NOT NULL
	);
	-- Songs a listener caught on the air and means to hunt down.
	-- Deliberately not items: nothing here is in the library, so
	-- nothing here plays, and the rows exist to be acquired and
	-- crossed off. identity_key is what makes the heart idempotent
	-- and what one indexed read per play-info poll asks for; the
	-- station and the announced line are snapshots, so a row outlives
	-- the station being renamed or removed. The cover is a snapshot
	-- too: whatever the artwork ladder held at save time, copied into
	-- the row so the list never turns into a pile of lookups against
	-- a rung an operator may have switched off. It is excluded from
	-- every listing SELECT, so only the art endpoint pays for it.
	CREATE TABLE radio_saved_songs (
		id            TEXT    PRIMARY KEY,
		user_id       TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		identity_key  TEXT    NOT NULL,
		raw_line      TEXT    NOT NULL,
		artist        TEXT    NOT NULL DEFAULT '',
		title         TEXT    NOT NULL DEFAULT '',
		station_pid   TEXT    NOT NULL DEFAULT '',
		station_name  TEXT    NOT NULL DEFAULT '',
		art           BLOB,
		art_mime      TEXT    NOT NULL DEFAULT '',
		art_etag      TEXT    NOT NULL DEFAULT '',
		created_at_ns INTEGER NOT NULL,
		UNIQUE (user_id, identity_key)
	);
	CREATE INDEX radio_saved_songs_by_user ON radio_saved_songs (user_id, id DESC);
	CREATE TABLE scrobble_connections (
		user_id            TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		service            TEXT    NOT NULL,
		sealed_secret      BLOB    NOT NULL,
		username           TEXT    NOT NULL DEFAULT '',
		api_url            TEXT    NOT NULL DEFAULT '',
		created_at_ns      INTEGER NOT NULL,
		updated_at_ns      INTEGER NOT NULL,
		last_success_at_ns INTEGER NOT NULL DEFAULT 0,
		last_error         TEXT    NOT NULL DEFAULT '',
		last_error_at_ns   INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (user_id, service)
	);
	CREATE TABLE scrobble_outbox (
		id             INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id        TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		service        TEXT    NOT NULL,
		item_pid       TEXT    NOT NULL,
		artist         TEXT    NOT NULL DEFAULT '',
		title          TEXT    NOT NULL DEFAULT '',
		album          TEXT    NOT NULL DEFAULT '',
		duration_ms    INTEGER NOT NULL DEFAULT 0,
		listened_at_ns INTEGER NOT NULL,
		enqueued_at_ns INTEGER NOT NULL,
		attempts       INTEGER NOT NULL DEFAULT 0,
		lease_until_ns INTEGER NOT NULL DEFAULT 0,
		last_error     TEXT    NOT NULL DEFAULT ''
	);
	CREATE INDEX scrobble_outbox_ready ON scrobble_outbox (lease_until_ns, enqueued_at_ns);
	CREATE TABLE notification_targets (
		id                 TEXT    PRIMARY KEY,
		kind               TEXT    NOT NULL,
		scope              TEXT    NOT NULL,
		user_id            TEXT    REFERENCES users(id) ON DELETE CASCADE,
		label              TEXT    NOT NULL DEFAULT '',
		sealed_config      BLOB    NOT NULL,
		enabled_events     TEXT    NOT NULL DEFAULT '[]',
		dedupe_key         TEXT,
		last_success_at_ns INTEGER NOT NULL DEFAULT 0,
		last_error         TEXT    NOT NULL DEFAULT '',
		last_error_at_ns   INTEGER NOT NULL DEFAULT 0,
		-- A pause that keeps the configuration, and the shortest gap
		-- between two deliveries (0 paces nothing). Per-target tests
		-- ignore both: they are how somebody checks a destination they
		-- have just muted or slowed down.
		muted              INTEGER NOT NULL DEFAULT 0,
		min_interval_s     INTEGER NOT NULL DEFAULT 0,
		-- The pacing clock, which is deliberately not last_success_at_ns:
		-- a per-target test is exempt from pacing, and stamping the same
		-- column would let pressing the test button park every real
		-- delivery for the length of the interval.
		last_paced_at_ns   INTEGER NOT NULL DEFAULT 0,
		created_at_ns      INTEGER NOT NULL
	);
	CREATE INDEX notification_targets_owner ON notification_targets (user_id, created_at_ns DESC, id);
	CREATE UNIQUE INDEX notification_targets_dedupe ON notification_targets (COALESCE(user_id, ''), kind, dedupe_key) WHERE dedupe_key IS NOT NULL;
	CREATE TABLE notify_outbox (
		id             INTEGER PRIMARY KEY AUTOINCREMENT,
		target_id      TEXT    NOT NULL REFERENCES notification_targets(id) ON DELETE CASCADE,
		event          TEXT    NOT NULL,
		title          TEXT    NOT NULL DEFAULT '',
		body           TEXT    NOT NULL DEFAULT '',
		-- What the event is about, so the delivery can carry a link to
		-- it. Held on the row rather than resolved at drain time: the
		-- thing may be gone by then, and the link is still where it
		-- was.
		target_pid     TEXT,
		enqueued_at_ns INTEGER NOT NULL,
		attempts       INTEGER NOT NULL DEFAULT 0,
		lease_until_ns INTEGER NOT NULL DEFAULT 0,
		last_error     TEXT    NOT NULL DEFAULT ''
	);
	CREATE INDEX notify_outbox_ready ON notify_outbox (lease_until_ns, enqueued_at_ns);
	-- The per-account inbox: what happened, whether or not a delivery
	-- target existed to carry it anywhere. Written on every emit and
	-- pruned by age and per-account cap, so it is recent history rather
	-- than an audit log (the audit log is its own table).
	-- A keyed event folds into the account's one unresolved row for its
	-- dedupe_key, which keeps its id, counts and moves bumped_at_ns.
	CREATE TABLE notifications (
		id             TEXT    PRIMARY KEY,
		user_id        TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		event          TEXT    NOT NULL,
		title          TEXT    NOT NULL DEFAULT '',
		body           TEXT    NOT NULL DEFAULT '',
		target_pid     TEXT,
		dedupe_key     TEXT,
		count          INTEGER NOT NULL DEFAULT 1,
		created_at_ns  INTEGER NOT NULL,
		bumped_at_ns   INTEGER NOT NULL,
		read_at_ns     INTEGER,
		resolved_at_ns INTEGER
	);
	-- The listing's order and keyset: latest occurrence first, the id
	-- breaking ties.
	CREATE INDEX notifications_owner ON notifications (user_id, bumped_at_ns DESC, id DESC);
	CREATE INDEX notifications_unread ON notifications (user_id) WHERE read_at_ns IS NULL;
	-- Key first, so a resolve by key across accounts reads it too.
	CREATE UNIQUE INDEX notifications_keyed ON notifications (dedupe_key, user_id)
		WHERE dedupe_key IS NOT NULL AND resolved_at_ns IS NULL;
	CREATE INDEX notifications_target ON notifications (target_pid)
		WHERE target_pid IS NOT NULL AND resolved_at_ns IS NULL;
	CREATE TABLE settings (
		key        TEXT PRIMARY KEY,
		value      TEXT NOT NULL,
		updated_at_ns INTEGER NOT NULL
	);
	-- Names of the library roots added at runtime; the catalog owns
	-- each root's policy. organize_profiles are the admin's layout
	-- profiles, handed to the catalog at open; a NULL
	-- compilation_folder takes the catalog's default, and an empty one
	-- files compilations under their tagged album artist.
	CREATE TABLE library_roots (
		path          TEXT    PRIMARY KEY,
		name          TEXT    NOT NULL,
		created_at_ns INTEGER NOT NULL
	);
	CREATE TABLE organize_profiles (
		name          TEXT    PRIMARY KEY,
		music         TEXT    NOT NULL DEFAULT '',
		audiobook     TEXT    NOT NULL DEFAULT '',
		podcast       TEXT    NOT NULL DEFAULT '',
		tag_write     INTEGER NOT NULL DEFAULT 0,
		updated_at_ns INTEGER NOT NULL,
		compilation_folder TEXT
	);

	-- Player endpoints and playback sessions. Device endpoints (cast,
	-- DLNA, jukebox) persist across discovery sweeps under a stable
	-- per-device key; client endpoints live only as long as their
	-- WebSocket and are never written here. Session rows are the crash
	-- and restore record of the in-memory session manager: the live
	-- truth is in memory, rows carry the last checkpointed state, and
	-- ended sessions keep their final row as queue-restore history
	-- until pruned.
	CREATE TABLE player_endpoints (
		id            TEXT    PRIMARY KEY,
		kind          TEXT    NOT NULL,
		device_key    TEXT    NOT NULL,
		name          TEXT    NOT NULL,
		address       TEXT    NOT NULL DEFAULT '',
		details       TEXT    NOT NULL DEFAULT '',
		shared        INTEGER NOT NULL DEFAULT 1,
		last_seen_ns  INTEGER NOT NULL DEFAULT 0,
		created_at_ns INTEGER NOT NULL,
		UNIQUE (kind, device_key)
	);
	CREATE TABLE playback_sessions (
		id            TEXT    NOT NULL PRIMARY KEY,
		user_id       TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		endpoint_id   TEXT    NOT NULL,
		authority     TEXT    NOT NULL,
		state         TEXT    NOT NULL,
		active        INTEGER NOT NULL DEFAULT 1,
		created_at_ns INTEGER NOT NULL,
		updated_at_ns INTEGER NOT NULL,
		-- What the queue was built from, so that a user's ended rows
		-- hold each queue once.
		source_key    TEXT    NOT NULL DEFAULT '',
		-- Whether it stands on a track. A user keeps so many ended rows
		-- that do and so many that do not.
		music         INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX playback_sessions_user ON playback_sessions (user_id, active, updated_at_ns);

	-- Uploaded account data exports waiting for the import that reads
	-- them. The file lives under the staging directory; the row is what
	-- the import addresses it by, and both go when the import finishes
	-- or the expiry sweep runs.
	CREATE TABLE migration_exports (
		id            TEXT    PRIMARY KEY,
		user_id       TEXT    NOT NULL,
		file_name     TEXT    NOT NULL,
		size_bytes    INTEGER NOT NULL,
		source        TEXT    NOT NULL,
		files_json    TEXT    NOT NULL,
		created_at_ns INTEGER NOT NULL,
		expires_at_ns INTEGER NOT NULL,
		-- The tool task currently reading this upload, empty for one
		-- nobody holds. An import reads the archive over minutes and
		-- deletes it when it is done, so two tasks naming the same
		-- upload would have one destroy what the other is reading and
		-- the second report a successful import as a missing file.
		-- A claim left behind by a task that is no longer live is
		-- stale, which is what makes a crashed run reclaimable.
		claimed_by    TEXT    NOT NULL DEFAULT ''
	);
	CREATE INDEX migration_exports_expiry ON migration_exports (expires_at_ns);

	-- Minted gapless timelines. The HLS proxy reconstructs the signed
	-- upstream master URL for a key a client presents; without a row
	-- here every live timeline URL dies with the process. The key is the
	-- sidecar's digest and the rendering asked of it, because the digest
	-- names the sources and the seams and nothing about the encoder: the
	-- same queue is live in AAC for a cast receiver and in FLAC for a
	-- browser that cannot decode AAC. Rows are swept by expiry on load
	-- as well as on each mint, so a server that was down past every
	-- stored expiry does not carry dead rows until the next mint happens
	-- to sweep them.
	-- The id is what a client releases the rendering by: the key
	-- carries a slash and cannot be a path segment, and a client that
	-- stopped playing should not have to wait out the idle sweep.
	CREATE TABLE timeline_stash (
		tl_key        TEXT    PRIMARY KEY,
		id            TEXT    NOT NULL UNIQUE,
		signed_master TEXT    NOT NULL,
		expires_at_ns INTEGER NOT NULL
	);
	CREATE INDEX timeline_stash_expiry ON timeline_stash (expires_at_ns);

	-- The curation surface: the matching review queue with its durable
	-- identify work queue, resumable uploads, tool tasks (book merge
	-- and split, cue splits), the health sweep index, and the fix
	-- dispatch queue. Review payloads (tracks, candidates, the
	-- pre-apply snapshot for revert) are JSON documents: they are read
	-- and written whole, never queried into, and their shape belongs
	-- to the service layer.
	CREATE TABLE review_entries (
		id             TEXT    PRIMARY KEY,
		kind           TEXT    NOT NULL,
		status         TEXT    NOT NULL,
		media_type     TEXT    NOT NULL,
		origin         TEXT    NOT NULL,
		library_pid    TEXT    NOT NULL DEFAULT '',
		uploaded_by    TEXT    NOT NULL DEFAULT '',
		title          TEXT    NOT NULL DEFAULT '',
		artist         TEXT    NOT NULL DEFAULT '',
		track_count    INTEGER NOT NULL DEFAULT 0,
		identifying    INTEGER NOT NULL DEFAULT 1,
		-- Why the last identification ended with no answer: empty for
		-- none, 'exhausted' when every attempt failed.
		identify_failure TEXT  NOT NULL DEFAULT '',
		best_mbid      TEXT    NOT NULL DEFAULT '',
		best_title     TEXT    NOT NULL DEFAULT '',
		best_artist    TEXT    NOT NULL DEFAULT '',
		best_year      INTEGER NOT NULL DEFAULT 0,
		best_similarity REAL   NOT NULL DEFAULT 0,
		applied_mbid   TEXT    NOT NULL DEFAULT '',
		auto           INTEGER NOT NULL DEFAULT 0,
		-- An auto apply the submission asked for (accept its best
		-- match) rather than the matcher's own threshold: calibration
		-- counts leave it out.
		accepted_best  INTEGER NOT NULL DEFAULT 0,
		-- Whether a decision of the entry was taken back, and one the
		-- matcher made at its own threshold, whatever it reads now.
		undone         INTEGER NOT NULL DEFAULT 0,
		auto_undone    INTEGER NOT NULL DEFAULT 0,
		payload        TEXT    NOT NULL DEFAULT '{}',
		snapshot       TEXT    NOT NULL DEFAULT '',
		created_at_ns  INTEGER NOT NULL,
		decided_at_ns  INTEGER NOT NULL DEFAULT 0,
		decided_by     TEXT    NOT NULL DEFAULT '',
		-- The unit's picture: empty for none, pending while its opener
		-- reads it, the rendition the cover store keeps for the entry,
		-- or its first file's item once the files are in the library.
		art_ref        TEXT    NOT NULL DEFAULT ''
	);
	CREATE INDEX review_entries_status ON review_entries (status, created_at_ns DESC, id);
	CREATE INDEX review_entries_uploader ON review_entries (uploaded_by, created_at_ns DESC, id);
	CREATE INDEX review_entries_decided ON review_entries (decided_at_ns);
	-- The front an approval wrote on an item, by its content hash: the
	-- one locked front a later approval may replace.
	CREATE TABLE approval_art (
		item_pid TEXT PRIMARY KEY,
		art_hash TEXT NOT NULL
	);
	-- What an approval still owes an item: the release's cover, or its
	-- credits and genres (what), asked for again at next_at_ns. entry_id is
	-- the approval, release_mbid what it applied and album_mbid the id the
	-- item's album held just after, which another release's takes the place
	-- of. last_source is the source that did not answer last, empty while
	-- none was asked or all answered, and last_error what it said.
	CREATE TABLE owed_lookups (
		item_pid      TEXT    NOT NULL,
		what          TEXT    NOT NULL,
		entry_id      TEXT    NOT NULL,
		release_mbid  TEXT    NOT NULL,
		album_mbid    TEXT    NOT NULL DEFAULT '',
		attempts      INTEGER NOT NULL DEFAULT 0,
		next_at_ns    INTEGER NOT NULL DEFAULT 0,
		last_source   TEXT    NOT NULL DEFAULT '',
		last_error    TEXT    NOT NULL DEFAULT '',
		created_at_ns INTEGER NOT NULL,
		PRIMARY KEY (item_pid, what)
	) WITHOUT ROWID;
	CREATE INDEX owed_lookups_due ON owed_lookups (what, next_at_ns);
	CREATE INDEX owed_lookups_entry ON owed_lookups (entry_id);
	-- The fields a person locked with the lock button, by item. WaxBin
	-- keeps a provider as the source of its value's lock, so without
	-- this a person's lock there reads as an approval's. It counts only
	-- while the field is locked.
	CREATE TABLE hand_locks (
		item_pid TEXT NOT NULL,
		field    TEXT NOT NULL,
		PRIMARY KEY (item_pid, field)
	) WITHOUT ROWID;
	CREATE TABLE match_queue (
		id             INTEGER PRIMARY KEY,
		entry_id       TEXT    NOT NULL UNIQUE,
		-- 0 is interactive work (an upload, a download, a rematch, a typed
		-- search, a reopen), 1 is background work (a scan); the worker
		-- leases by priority, then age.
		priority       INTEGER NOT NULL DEFAULT 1,
		attempts       INTEGER NOT NULL DEFAULT 0,
		lease_until_ns INTEGER NOT NULL DEFAULT 0,
		next_at_ns     INTEGER NOT NULL DEFAULT 0,
		last_error     TEXT    NOT NULL DEFAULT ''
	);
	CREATE TABLE uploads (
		id             TEXT    PRIMARY KEY,
		user_id        TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		file_name      TEXT    NOT NULL,
		size_bytes     INTEGER NOT NULL,
		received_bytes INTEGER NOT NULL DEFAULT 0,
		-- When bytes last arrived: the session's creation, then each chunk
		-- stored, or one whose bytes arrived and were not kept. What a
		-- session's idleness counts from.
		received_at_ns INTEGER NOT NULL DEFAULT 0,
		media_type     TEXT    NOT NULL,
		library_pid    TEXT    NOT NULL DEFAULT '',
		batch_id       TEXT    NOT NULL DEFAULT '',
		batch_path     TEXT    NOT NULL DEFAULT '',
		sha256         TEXT    NOT NULL DEFAULT '',
		state          TEXT    NOT NULL DEFAULT 'receiving',
		staging_path   TEXT    NOT NULL DEFAULT '',
		review_entry_id TEXT   NOT NULL DEFAULT '',
		track_doc      TEXT    NOT NULL DEFAULT '',
		duplicate_pid  TEXT    NOT NULL DEFAULT '',
		duplicate_kind TEXT    NOT NULL DEFAULT '',
		item_pid       TEXT    NOT NULL DEFAULT '',
		-- Whether the review entry this session opens is queued for
		-- identification. Resolved from the submission and the account
		-- default when the session is created, and held here because
		-- the entry opens later: a preference changed mid-transfer must
		-- not move a file already on the wire. Default 1 is the
		-- unchanged behaviour.
		identify       INTEGER NOT NULL DEFAULT 1,
		-- Whether that entry takes its best match without review,
		-- resolved and held the way identify is.
		accept_best    INTEGER NOT NULL DEFAULT 0,
		created_at_ns  INTEGER NOT NULL,
		expires_at_ns  INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX uploads_user ON uploads (user_id, created_at_ns DESC, id);
	CREATE INDEX uploads_item ON uploads (item_pid, user_id);
	-- Edit rights on items no upload session names: the parts a kind
	-- change split out of a book its uploader brought in. Read beside
	-- uploads.item_pid wherever that grants the right to curate.
	CREATE TABLE item_grants (
		user_id       TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		item_pid      TEXT    NOT NULL,
		created_at_ns INTEGER NOT NULL,
		PRIMARY KEY (user_id, item_pid)
	) WITHOUT ROWID;
	CREATE INDEX item_grants_item ON item_grants (item_pid);
	CREATE INDEX uploads_batch ON uploads (batch_id) WHERE batch_id != '';
	CREATE INDEX uploads_entry ON uploads (review_entry_id) WHERE review_entry_id != '';
	-- The pending-upload sum, over exactly the rows it charges. Partial
	-- rather than (user_id, state): the predicate is a negated set, so a
	-- state column could not be seeked on anyway, and the population
	-- this indexes is bounded by retention while the table it lives in
	-- is not. An account that imports steadily accumulates imported rows
	-- for good - they stopped being charged, which is the point - and
	-- summing over uploads_user would make every new session's quota
	-- check walk all of them.
	CREATE INDEX uploads_staged ON uploads (user_id, size_bytes)
		WHERE state NOT IN ('discarded', 'imported');

	-- Upload batches group several sessions into review units by a
	-- declared grouping intent (one album, separate tracks, or
	-- auto-clustering over tags and batch-relative paths). A member's
	-- parsed track document waits in uploads.track_doc until the batch
	-- finalizes; review_entry_ids records what finalization opened.
	CREATE TABLE upload_batches (
		id               TEXT    PRIMARY KEY,
		user_id          TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		grouping         TEXT    NOT NULL,
		media_type       TEXT    NOT NULL,
		library_pid      TEXT    NOT NULL DEFAULT '',
		state            TEXT    NOT NULL DEFAULT 'open',
		review_entry_ids TEXT    NOT NULL DEFAULT '[]',
		-- Decided once for the whole batch, for uploads.identify's
		-- reason; a member's own value is ignored.
		identify         INTEGER NOT NULL DEFAULT 1,
		accept_best      INTEGER NOT NULL DEFAULT 0,
		created_at_ns    INTEGER NOT NULL,
		expires_at_ns    INTEGER NOT NULL
	);
	CREATE INDEX upload_batches_state ON upload_batches (state, expires_at_ns);
	CREATE TABLE tool_tasks (
		id             TEXT    PRIMARY KEY,
		type           TEXT    NOT NULL,
		state          TEXT    NOT NULL DEFAULT 'queued',
		item_pid       TEXT    NOT NULL,
		item_title     TEXT    NOT NULL DEFAULT '',
		user_id        TEXT    NOT NULL DEFAULT '',
		params         TEXT    NOT NULL DEFAULT '{}',
		progress_pct   REAL    NOT NULL DEFAULT 0,
		summary        TEXT    NOT NULL DEFAULT '',
		error          TEXT    NOT NULL DEFAULT '',
		result_pids    TEXT    NOT NULL DEFAULT '[]',
		attempts       INTEGER NOT NULL DEFAULT 0,
		lease_until_ns INTEGER NOT NULL DEFAULT 0,
		created_at_ns  INTEGER NOT NULL,
		finished_at_ns INTEGER NOT NULL DEFAULT 0,
		-- What one live task may hold at a time (a book, a rip): a second
		-- task with the key is refused while the first is queued, running,
		-- parked, or canceled keeping it (see ReleaseToolTaskLock).
		lock_key       TEXT    NOT NULL DEFAULT '',
		-- Set once a run has put work into the library that only finishing
		-- the run settles: the task is then leased past its attempts and
		-- never retired for running out of them.
		resumable      INTEGER NOT NULL DEFAULT 0,
		-- Why a running task waits to try again, '' when it does not.
		wait_reason    TEXT    NOT NULL DEFAULT '',
		-- Why it failed or waits as a client words it: an API error code
		-- and its params (a JSON object), '' for none.
		error_code     TEXT    NOT NULL DEFAULT '',
		error_params   TEXT    NOT NULL DEFAULT '',
		-- Set once the task was asked to cancel: a run it reaches stops,
		-- and the task ends canceled unless it finished first.
		cancel_requested INTEGER NOT NULL DEFAULT 0,
		-- Set by a cancel's or a retire's state change (1) until what that
		-- end settles beyond the row (entries, discards, the lock) is done,
		-- and by a run's own terminal write (2, or 3 for a park) until its
		-- end steps are: a startup pass finishes one a stop cut short.
		settle_pending INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX tool_tasks_user ON tool_tasks (user_id, created_at_ns DESC, id);
	CREATE INDEX tool_tasks_state ON tool_tasks (state, lease_until_ns);
	CREATE INDEX tool_tasks_lock ON tool_tasks (lock_key) WHERE lock_key <> '' AND state IN ('queued', 'running', 'parked', 'canceled');
	-- The files a book merge or split's trash took, by book and the path
	-- they were taken from, until the run that took them finished (its new
	-- files hold them) or put them back. It outlives the task's row: while
	-- one is still in the trash, a merge or split of what remains of the
	-- book would leave it out.
	CREATE TABLE tool_trash (
		book_pid  TEXT NOT NULL,
		orig_path TEXT NOT NULL,
		task_id   TEXT NOT NULL,
		PRIMARY KEY (book_pid, orig_path)
	);
	-- Who started a catalog job, and for a health fix the rule it fixes:
	-- the job's end is announced to them. A row lives until that
	-- announcement, so a restart between the two still makes it;
	-- settling_at_ns is when a process took the job's end in hand, and
	-- cancel_asked is set once somebody asked the job to cancel.
	CREATE TABLE job_origins (
		pid            TEXT    PRIMARY KEY,
		user_id        TEXT    NOT NULL,
		rule           TEXT    NOT NULL DEFAULT '',
		detail         TEXT    NOT NULL DEFAULT '',
		created_at_ns  INTEGER NOT NULL,
		settling_at_ns INTEGER NOT NULL DEFAULT 0,
		cancel_asked   INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE health_index (
		item_pid    TEXT    PRIMARY KEY,
		media_type  TEXT    NOT NULL,
		title       TEXT    NOT NULL DEFAULT '',
		artist      TEXT    NOT NULL DEFAULT '',
		rules       TEXT    NOT NULL DEFAULT '[]',
		rule_count  INTEGER NOT NULL DEFAULT 0,
		swept_at_ns INTEGER NOT NULL,
		detail      TEXT    NOT NULL DEFAULT ''
	);
	CREATE INDEX health_index_worst ON health_index (rule_count DESC, title, item_pid);

	-- The administration surface. Invites store only a token hash (the
	-- token itself is shown once, when it is made) plus the account shape
	-- they admit; lifetime_days is how long a new link of one works, and
	-- invite_redemptions who joined by it, under the name they took, which
	-- outlives their account. join_requests are people without an account:
	-- one is made only when a request is approved. A waiting request has
	-- its name to itself, against accounts too, which the account insert
	-- asks. A declined one keeps its password hash, so its owner is told
	-- at sign-in, and a decided one goes after a while.
	-- join_request_secrets are what the person reads the outcome by, one
	-- for each page a single sign-on landed them on. audit_log is the
	-- admin-action record: actor and target names are denormalized at
	-- write time so entries outlive renames and deletions, and it is
	-- deliberately separate from event_log (which is the per-user sync
	-- stream; admin actions must never leak into client sync deltas).
	-- backups catalogs the archive
	-- files in the backup folder, one row a run ("origin" because
	-- "trigger" is an SQL keyword); contents is the JSON of what the run
	-- was asked for and what became of each part, whose file an earlier
	-- run may have written.
	CREATE TABLE invites (
		id                 TEXT    PRIMARY KEY,
		token_hash         BLOB    NOT NULL UNIQUE,
		note               TEXT    NOT NULL DEFAULT '',
		roles              TEXT    NOT NULL DEFAULT 'user',
		library_access     TEXT    NOT NULL DEFAULT 'all',
		library_grants     TEXT    NOT NULL DEFAULT '[]',
		perms              TEXT    NOT NULL DEFAULT '',
		upload_enabled     INTEGER NOT NULL DEFAULT 0,
		upload_quota_bytes INTEGER NOT NULL DEFAULT 0,
		max_uses           INTEGER NOT NULL DEFAULT 1,
		used_count         INTEGER NOT NULL DEFAULT 0,
		revoked            INTEGER NOT NULL DEFAULT 0,
		lifetime_days      INTEGER NOT NULL DEFAULT 0,
		expires_at_ns      INTEGER NOT NULL DEFAULT 0,
		created_by_id      TEXT    NOT NULL DEFAULT '',
		created_by         TEXT    NOT NULL DEFAULT '',
		created_at_ns      INTEGER NOT NULL
	);
	CREATE TABLE invite_redemptions (
		id           INTEGER PRIMARY KEY,
		invite_id    TEXT    NOT NULL REFERENCES invites(id) ON DELETE CASCADE,
		user_id      TEXT    NOT NULL,
		username     TEXT    NOT NULL,
		joined_at_ns INTEGER NOT NULL
	);
	CREATE INDEX invite_redemptions_invite ON invite_redemptions (invite_id, id);
	CREATE TABLE join_requests (
		id            TEXT    PRIMARY KEY,
		username      TEXT    NOT NULL,
		username_ci   TEXT    NOT NULL,
		display_name  TEXT    NOT NULL DEFAULT '',
		password_hash TEXT    NOT NULL DEFAULT '',
		note          TEXT    NOT NULL DEFAULT '',
		provider      TEXT    NOT NULL DEFAULT '',
		subject       TEXT    NOT NULL DEFAULT '',
		email         TEXT    NOT NULL DEFAULT '',
		state         TEXT    NOT NULL DEFAULT 'waiting',
		reason        TEXT    NOT NULL DEFAULT '',
		user_id       TEXT    REFERENCES users(id) ON DELETE CASCADE,
		decided_by    TEXT    NOT NULL DEFAULT '',
		created_at_ns INTEGER NOT NULL,
		decided_at_ns INTEGER NOT NULL DEFAULT 0
	);
	CREATE UNIQUE INDEX join_requests_name ON join_requests (username_ci) WHERE state = 'waiting';
	CREATE UNIQUE INDEX join_requests_identity ON join_requests (provider, subject) WHERE provider <> '';
	CREATE INDEX join_requests_state ON join_requests (state, created_at_ns, id);
	CREATE INDEX join_requests_user ON join_requests (user_id) WHERE user_id IS NOT NULL;
	CREATE TABLE join_request_secrets (
		id          INTEGER PRIMARY KEY,
		request_id  TEXT    NOT NULL REFERENCES join_requests(id) ON DELETE CASCADE,
		secret_hash BLOB    NOT NULL UNIQUE
	);
	CREATE INDEX join_request_secrets_request ON join_request_secrets (request_id, id);
	CREATE TABLE audit_log (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		actor_id      TEXT    NOT NULL DEFAULT '',
		actor_name    TEXT    NOT NULL DEFAULT '',
		action        TEXT    NOT NULL,
		target_kind   TEXT    NOT NULL DEFAULT '',
		target_pid    TEXT    NOT NULL DEFAULT '',
		target_name   TEXT    NOT NULL DEFAULT '',
		detail        TEXT    NOT NULL DEFAULT '{}',
		created_at_ns INTEGER NOT NULL
	);
	CREATE INDEX audit_log_actor ON audit_log (actor_id, id);
	CREATE INDEX audit_log_action ON audit_log (action, id);
	CREATE INDEX audit_log_target ON audit_log (target_pid, id);
	CREATE TABLE backups (
		id             TEXT    PRIMARY KEY,
		state          TEXT    NOT NULL DEFAULT 'running',
		origin         TEXT    NOT NULL DEFAULT 'manual',
		file_name      TEXT    NOT NULL,
		size_bytes     INTEGER NOT NULL DEFAULT 0,
		error          TEXT    NOT NULL DEFAULT '',
		contents       TEXT    NOT NULL DEFAULT '{}',
		created_at_ns  INTEGER NOT NULL,
		finished_at_ns INTEGER NOT NULL DEFAULT 0
	);

	-- Sonic similarity and public shares. Embeddings and the neighbor
	-- graph are keyed by analysis key: the audio essence (tag-stable,
	-- identical across re-rips of the same bytes), or essence@window for
	-- a cue-carved track, so a retag or a move never re-analyzes and a
	-- bare essence join misses carved tracks; item_pid is a pointer for joins and
	-- display, refreshed at ingest. similarity_queue is the analysis
	-- work queue on the standard lease shape; similarity_backfill
	-- names graph nodes that lost neighbor edges to a deletion and
	-- await the lazy repair sweep. shares hold no secret at rest: the
	-- capability token is derived from the share id with the server
	-- key, so the owner's list can always show full URLs, revocation
	-- is row state, and a leaked database exposes no share URLs.
	CREATE TABLE embeddings (
		essence       TEXT    PRIMARY KEY,
		item_pid      TEXT    NOT NULL,
		model         TEXT    NOT NULL,
		dims          INTEGER NOT NULL,
		vector        BLOB    NOT NULL,
		created_at_ns INTEGER NOT NULL
	);
	CREATE INDEX embeddings_item ON embeddings (item_pid);
	CREATE TABLE similarity_graph (
		essence  TEXT    NOT NULL,
		rank     INTEGER NOT NULL,
		neighbor TEXT    NOT NULL,
		distance REAL    NOT NULL,
		PRIMARY KEY (essence, rank)
	);
	CREATE INDEX similarity_graph_neighbor ON similarity_graph (neighbor);
	CREATE TABLE similarity_queue (
		essence        TEXT    PRIMARY KEY,
		item_pid       TEXT    NOT NULL,
		enqueued_at_ns INTEGER NOT NULL,
		attempts       INTEGER NOT NULL DEFAULT 0,
		lease_until_ns INTEGER NOT NULL DEFAULT 0,
		last_error     TEXT    NOT NULL DEFAULT ''
	);
	CREATE INDEX similarity_queue_ready ON similarity_queue (lease_until_ns, enqueued_at_ns);
	CREATE TABLE similarity_backfill (
		essence TEXT PRIMARY KEY
	);
	CREATE TABLE shares (
		id             TEXT    PRIMARY KEY,
		user_id        TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		target_pid     TEXT    NOT NULL,
		target_kind    TEXT    NOT NULL,
		allow_download INTEGER NOT NULL DEFAULT 0,
		position_ms    INTEGER NOT NULL DEFAULT 0,
		plays          INTEGER NOT NULL DEFAULT 0,
		created_at_ns  INTEGER NOT NULL,
		expires_at_ns  INTEGER NOT NULL DEFAULT 0,
		revoked        INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX shares_user ON shares (user_id, created_at_ns DESC, id);

	-- Playlist covers. The catalog stores the image and cannot tell a
	-- user's upload from a generated mosaic: both are a front-role art
	-- row on the playlist entity, and both set its ArtHash. This table is
	-- the provenance the catalog has no place for. origin says which
	-- one it is, so clearing a custom cover falls back to the mosaic
	-- instead of leaving the playlist bare; fingerprint is over the
	-- member list the mosaic was built from and each member's cover
	-- hash, so a membership change or a member's cover changing
	-- regenerates it and an unrelated read does not. sources
	-- names the members a generated cover's tiles came from (a JSON
	-- array of item pids, '' where that is not known), so a reader who
	-- cannot see one of them is not shown it.
	CREATE TABLE playlist_cover (
		playlist_pid  TEXT    PRIMARY KEY,
		origin        TEXT    NOT NULL,
		fingerprint   TEXT    NOT NULL DEFAULT '',
		updated_at_ns INTEGER NOT NULL DEFAULT 0,
		sources       TEXT    NOT NULL DEFAULT ''
	);

	-- Synced external playlists. playlist_source binds a manual playlist
	-- to an external source and carries the sync settings the owner
	-- stored, the source identity the bind resolved, the last stored
	-- source thumbnail, and the same health record feed_state keeps for
	-- podcast feeds: attempts, failures, and the auto-disable that stops
	-- a scheduled sync from failing forever. live says whether the
	-- server can re-fetch the source itself (a YouTube URL) or only
	-- re-match a stored export (refs_json, normalized portable refs).
	-- copy_task_id is the download a one-time copy fills from, '' on a
	-- playlist its owner bound. download_opts is the JSON (library, format,
	-- identify, accept-best) its downloads follow, '' for the owner's own.
	-- downloads_after_ns is until when a scheduled sync downloads nothing,
	-- the owner having canceled a download: 0 for no such hold.
	CREATE TABLE playlist_source (
		playlist_pid         TEXT    PRIMARY KEY,
		source               TEXT    NOT NULL,
		live                 INTEGER NOT NULL DEFAULT 0,
		url                  TEXT    NOT NULL DEFAULT '',
		identity_key         TEXT    NOT NULL DEFAULT '',
		source_id            TEXT    NOT NULL DEFAULT '',
		title                TEXT    NOT NULL DEFAULT '',
		refs_json            TEXT    NOT NULL DEFAULT '',
		mode                 TEXT    NOT NULL,
		interval_hours       INTEGER NOT NULL DEFAULT 0,
		cover_url            TEXT    NOT NULL DEFAULT '',
		copy_task_id         TEXT    NOT NULL DEFAULT '',
		download_opts        TEXT    NOT NULL DEFAULT '',
		downloads_after_ns   INTEGER NOT NULL DEFAULT 0,
		consecutive_failures INTEGER NOT NULL DEFAULT 0,
		disabled             INTEGER NOT NULL DEFAULT 0,
		last_error           TEXT    NOT NULL DEFAULT '',
		last_attempt_ns      INTEGER NOT NULL DEFAULT 0,
		last_synced_ns       INTEGER NOT NULL DEFAULT 0,
		last_added           INTEGER NOT NULL DEFAULT 0,
		last_removed         INTEGER NOT NULL DEFAULT 0,
		last_trashed         INTEGER NOT NULL DEFAULT 0,
		last_queued          INTEGER NOT NULL DEFAULT 0,
		last_unavailable     INTEGER NOT NULL DEFAULT 0,
		last_missing         INTEGER NOT NULL DEFAULT 0,
		created_at_ns        INTEGER NOT NULL,
		updated_at_ns        INTEGER NOT NULL
	);

	-- What each download of a source entry became in the library, by the
	-- source's own entry id (a video id), the account and its upload: a
	-- video can be downloaded again while the first still waits in review.
	-- Every account and playlist reads them all: what one brought another
	-- who can see it need not download, while what one threw away says
	-- nothing to another. Rows are written when an acquisition downloads
	-- an entry (item_pid still empty) and completed when the settle path
	-- resolves the item, and they outlive their account, as the items do.
	-- The provenance tag in the
	-- file is a reserved key the catalog never lifts into a queryable
	-- column, so this map is the reverse lookup.
	-- essence is the item's audio-essence hash, kept so a pid that
	-- vanishes in a merge re-resolves through the portable-ref ladder
	-- instead of re-downloading.
	CREATE TABLE playlist_source_map (
		source        TEXT    NOT NULL,
		entry_id      TEXT    NOT NULL,
		user_id       TEXT    NOT NULL DEFAULT '',
		upload_id     TEXT    NOT NULL DEFAULT '',
		item_pid      TEXT    NOT NULL DEFAULT '',
		essence       TEXT    NOT NULL DEFAULT '',
		updated_at_ns INTEGER NOT NULL,
		PRIMARY KEY (source, entry_id, user_id, upload_id)
	);
	CREATE INDEX playlist_source_map_upload ON playlist_source_map (upload_id);

	-- Per-playlist sync bookkeeping the reconciler cannot infer from
	-- membership alone: attached records that a sync added the entry, so
	-- its later absence reads as the owner removing it by hand (append
	-- mode tombstones it instead of re-adding; mirror-trash trashes only
	-- files it attached itself), while an entry with no row is one no
	-- run has recorded yet. tombstoned rows are append mode's
	-- do-not-re-add memory; mirror re-adds by design and ignores them.
	-- position is its place in the source, on a one-time copy. A waiting
	-- row is an entry whose download something else queued, and whose
	-- landing the playlist waits for.
	CREATE TABLE playlist_source_entries (
		playlist_pid TEXT    NOT NULL,
		entry_id     TEXT    NOT NULL,
		state        TEXT    NOT NULL,
		at_ns        INTEGER NOT NULL,
		position     INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (playlist_pid, entry_id)
	);

	-- The canonical genre vocabulary, when this instance replaced the
	-- shipped default. Empty is the normal state and means "use the
	-- embedded tree", so a default that improves keeps reaching
	-- instances that never took ownership of their own; the admin edit
	-- writes the whole document at once and clearing every row goes back
	-- to the default. name is the canonical display spelling, parent
	-- groups it under a top-level genre ('' for one of those), and
	-- aliases is a JSON string array of the synonyms that resolve to it
	-- (read whole, never queried into, like prefs and tag_rules).
	CREATE TABLE genre_tree (
		name    TEXT PRIMARY KEY,
		parent  TEXT NOT NULL DEFAULT '',
		aliases TEXT NOT NULL DEFAULT '[]'
	);
`

// Open opens (creating if needed) the database at path and applies
// pending migrations.
func Open(ctx context.Context, path string) (*DB, error) {
	dsn := "file:" + path +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=busy_timeout(10000)" +
		"&_pragma=foreign_keys(ON)"

	w, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("db: opening %s: %w", path, err)
	}
	w.SetMaxOpenConns(1)

	r, err := sql.Open("sqlite", dsn)
	if err != nil {
		w.Close()
		return nil, fmt.Errorf("db: opening read pool: %w", err)
	}
	r.SetMaxOpenConns(8)

	d := &DB{w: w, r: r}
	if err := d.migrate(ctx); err != nil {
		d.Close()
		return nil, err
	}
	if err := d.recountTranscriptCache(ctx); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func (d *DB) migrate(ctx context.Context) error {
	s, err := readStamps(ctx, d.w)
	if err != nil {
		return err
	}
	if err := baselineVerdict(len(migrations), s); err != nil {
		return err
	}
	baselineHash := baselineFingerprint()
	if s.version >= 1 && !s.found {
		// Adopted rather than refused, so the guard cannot brick a
		// database it has simply never seen before.
		if _, err := d.w.ExecContext(ctx,
			"INSERT INTO sync_state (key, value) VALUES (?, ?)", baselineFingerprintKey, baselineHash); err != nil {
			return fmt.Errorf("db: storing baseline fingerprint: %w", err)
		}
	}
	for i := s.version; i < len(migrations); i++ {
		tx, err := d.w.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("db: migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("db: migration %d: %w", i+1, err)
		}
		if i == 0 {
			// The fingerprint commits with the baseline: there is no
			// state where user_version is 1 but the hash is missing.
			if _, err := tx.ExecContext(ctx,
				"INSERT OR REPLACE INTO sync_state (key, value) VALUES (?, ?)",
				baselineFingerprintKey, baselineHash); err != nil {
				tx.Rollback()
				return fmt.Errorf("db: migration %d: %w", i+1, err)
			}
		}
		// PRAGMA cannot be parameterized; the value is a trusted integer.
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return fmt.Errorf("db: migration %d: %w", i+1, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("db: migration %d: %w", i+1, err)
		}
	}
	return nil
}

// baselineFingerprintKey is the sync_state row holding the sha256 of
// the baseline script that created this database. Pre-release the
// baseline is edited in place with user_version pinned at 1, so the
// version alone cannot tell a current schema from a stale one; the
// hash can. The guard goes away at first release, when the baseline
// freezes.
const baselineFingerprintKey = "schema.baseline"

// baselineFingerprint is the sha256 of the baseline script, which a
// database records when the script creates it.
func baselineFingerprint() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(migrations[0])))
}

// stamps is what a database records about the schema that made it.
type stamps struct {
	version   int
	syncState bool // the sync_state table exists
	stored    string
	found     bool // stored holds a baseline fingerprint
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func readStamps(ctx context.Context, q queryer) (stamps, error) {
	var s stamps
	if err := q.QueryRowContext(ctx, "PRAGMA user_version").Scan(&s.version); err != nil {
		return s, fmt.Errorf("db: reading schema version: %w", err)
	}
	var n int
	if err := q.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'sync_state'").Scan(&n); err != nil {
		return s, fmt.Errorf("db: checking baseline fingerprint: %w", err)
	}
	if s.syncState = n > 0; !s.syncState {
		return s, nil
	}
	err := q.QueryRowContext(ctx,
		"SELECT value FROM sync_state WHERE key = ?", baselineFingerprintKey).Scan(&s.stored)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return s, fmt.Errorf("db: checking baseline fingerprint: %w", err)
	default:
		s.found = true
	}
	return s, nil
}

// baselineVerdict is Open's answer to a database's stamps under a build
// with n migrations: nil to open it, ErrStaleBaseline or ErrNewerSchema.
func baselineVerdict(n int, s stamps) error {
	switch {
	case s.version > n && n == 1:
		// No build stamps above 1 while the schema is one in-place-edited
		// baseline, so this is the old pre-squash chain, not a newer build.
		return ErrStaleBaseline
	case s.version > n:
		return fmt.Errorf("%w (version %d, this build %d)", ErrNewerSchema, s.version, n)
	case s.version == 0:
		return nil
	case !s.syncState || s.found && s.stored != baselineFingerprint():
		return ErrStaleBaseline
	}
	return nil
}

// CheckBaseline answers without writing whether Open would refuse the
// database at path: nil, ErrStaleBaseline, ErrNewerSchema, or what kept
// it from reading the file.
func CheckBaseline(ctx context.Context, path string) error {
	conn, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return fmt.Errorf("db: opening %s: %w", path, err)
	}
	defer conn.Close()
	s, err := readStamps(ctx, conn)
	if err != nil {
		return err
	}
	return baselineVerdict(len(migrations), s)
}

// ErrStaleBaseline is the delete-and-restart refusal every stale
// pre-release database lands on: a version from the old migration chain,
// no sync_state table, or another baseline script's fingerprint.
var ErrStaleBaseline = errors.New("db: this database was created by a different pre-release schema baseline; delete the waxdeck.db file (with its -wal and -shm siblings) and restart to recreate it")

// ErrNewerSchema refuses a database a newer build migrated.
var ErrNewerSchema = errors.New("db: this database's schema is newer than this build understands; refusing to open")

// Writer returns the single-connection write handle.
func (d *DB) Writer() *sql.DB { return d.w }

// Reader returns the read pool.
func (d *DB) Reader() *sql.DB { return d.r }

// Close closes both handles.
func (d *DB) Close() error {
	rerr := d.r.Close()
	werr := d.w.Close()
	if werr != nil {
		return werr
	}
	return rerr
}
