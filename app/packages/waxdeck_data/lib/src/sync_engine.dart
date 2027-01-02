import 'dart:async';
import 'dart:convert';
import 'dart:math' as math;

import 'package:drift/drift.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import 'backoff.dart';
import 'database.dart';
import 'events_channel.dart';
import 'mirror_pages.dart';
import 'pending_frees.dart';

/// How the engine currently reaches the server.
enum SyncConnection { connected, connecting, offline }

/// A preference patch the server took (see [SyncEngine.prefsFlushed]).
typedef PrefsFlush = ({
  String owner,
  Prefs stored,
  Map<String, Object?>? waiting,
});

/// A queued preference patch that was dropped (see
/// [SyncEngine.prefsRefused]), empty where it no longer read.
typedef PrefsRefusal = ({String owner, Map<String, Object?> patch});

/// Where a mirrored bookmark stands with the server.
enum BookmarkSync { synced, pending, refused }

/// What a kind change's look at a book came to: whether the server could
/// answer, and the essence of a one-file download it listed alone.
typedef _Sole = ({bool answered, String? essence});

/// One bookmark as this device holds it.
class LocalBookmark {
  const LocalBookmark(
    this.mark, {
    this.sync = BookmarkSync.synced,
    this.refusal,
  });

  final Bookmark mark;
  final BookmarkSync sync;

  /// What the server answered, on a refused mark.
  final WaxDeckApiException? refusal;
}

/// One frame of engine status for the UI.
class SyncStatus {
  const SyncStatus({
    required this.connection,
    this.lastSyncAt,
    this.retrying = false,
  });

  final SyncConnection connection;

  /// When a walk last caught the mirror up; an upgrade alone is no sync.
  final DateTime? lastSyncAt;

  /// Whether the engine is past a failure: a connect failed, or the link
  /// dropped, since the socket was last up, or it was started with the
  /// server already found out of reach ([SyncEngine.start]). Holds through
  /// the wait and each retry's [SyncConnection.connecting], until a connect
  /// answers: the upgrade, not a walk that went through. Any other first
  /// connect still out has failed nothing, and a stop is no failure; nor is
  /// the server's word that the session ended (the socket closed as ended,
  /// an upgrade refused with 401), which ends one as a connect does.
  final bool retrying;

  bool get online => connection == SyncConnection.connected;
}

/// One per-user playback state that moved: an item's, with the [state]
/// the mirror stored for it, or an artist's or album's, whose star or
/// rating lives on the server alone ([state] null).
typedef PlayStateChange = ({String pid, PlayState? state});

/// The delta-sync engine: mirrors the catalog and the user's own play
/// states into the local database, follows the server's WebSocket
/// invalidations, queues mutations while offline, and replays them with
/// their recorded times on reconnect so the server can reconcile per
/// medium. A `sync-reset` from either stream drops the affected mirror
/// half and re-mirrors; the full resync is an ordinary code path here,
/// not an emergency.
class SyncEngine {
  SyncEngine({
    required this.db,
    required this.repository,
    required EventsChannelFactory channelFactory,
    this.onAuthExpired,
  }) : _channelFactory = channelFactory;

  final MirrorDatabase db;
  final WaxDeckRepository repository;
  final EventsChannelFactory _channelFactory;

  /// Called when the server refuses a request for want of a session
  /// (`unauthenticated`): credentials are gone and the engine stops; the
  /// auth layer owns what happens next. Settable, so the session that
  /// starts the engine can say where it goes.
  void Function()? onAuthExpired;

  /// Called when the session the socket rides may have ended: the server
  /// closed it as ended, or refused a reconnect for want of one (401). The
  /// engine keeps reconnecting; the auth layer reads the session and
  /// decides. A drop and a return say nothing: a bearer token cannot change
  /// hands across one.
  void Function()? onSessionInDoubt;

  final _status = StreamController<SyncStatus>.broadcast();
  final _catalogChanged = StreamController<void>.broadcast();
  final _catalogCurrent = StreamController<void>.broadcast();
  final _playStateChanged = StreamController<PlayStateChange>.broadcast();
  final _serverEvents = StreamController<ServerSyncEvent>.broadcast();
  final _serverResets = StreamController<void>.broadcast();

  SyncStatus _current = const SyncStatus(connection: SyncConnection.offline);
  EventsChannel? _channel;
  Timer? _reconnect;
  bool _running = false;

  /// What [SyncStatus.retrying] says. Kept here and not folded from
  /// [status] by a reader: one that listens late, or between two
  /// listeners, has missed the failure.
  bool _retrying = false;

  /// The waits between reconnects, started over by a walk that goes
  /// through ([reconcile]), and by [stop].
  final _backoff = Backoff();

  Future<void> _work = Future.value();

  /// Engine status, replayed to new listeners via [current].
  Stream<SyncStatus> get status => _status.stream;
  SyncStatus get current => _current;

  /// Whether [start] has been called (and [stop] has not). An engine
  /// that never started reports offline without meaning it.
  bool get started => _running;

  /// Fires after mirror rows changed, and after a pull the server's
  /// catalog invalidation prompted whatever it held (drift watches also
  /// work; these are for invalidating server-backed views).
  Stream<void> get catalogChanged => _catalogChanged.stream;

  /// Fires when the server answers the cursor a subscribe presented with
  /// nothing changed in the catalog after it: what was read is current,
  /// and only reads that failed want asking again.
  Stream<void> get catalogCurrent => _catalogCurrent.stream;

  /// The catalog position presented on each subscribe: how far this
  /// engine has acted on what the catalog said, the `since` of the last
  /// invalidation whose pass it reported or of an answer saying nothing
  /// changed, or where a snapshot it reported stands. Never the mirror's
  /// cursor alone, which a pull moves past changes no entry carries
  /// without reporting them. Held across sockets, and seeded from the
  /// mirror's cursor at the first subscribe: a process that starts reads
  /// every list afresh.
  ///
  /// Another account signing in drops it: the server binds a position to
  /// its account's grants. That account presents none until its first
  /// walk has run, and is then seeded from the mirror's cursor, for the
  /// same reason: a sign-in reads every list afresh. So does a process
  /// that starts on a mirror another account walked last.
  String? _actedSince;
  var _actedSeeded = false;

  /// The account [_actedSince] is held for, the last one named.
  String? _actedFor;

  /// Whether the next walk's pull seeds [_actedSince].
  var _seedOnWalk = false;

  void _acted(String since) {
    _actedSince = since;
    _actedSeeded = true;
    _seedOnWalk = false;
  }

  /// Per-user playback states that moved: an item's own, announced with
  /// the state the mirror now holds, or an artist's or album's star or
  /// rating, which the mirror does not keep (its state is null).
  Stream<PlayStateChange> get playStateChanged => _playStateChanged.stream;

  /// Every server-state change this engine pulled *while running*, as it
  /// arrived.
  ///
  /// The engine already reads and discriminates these to keep its mirror
  /// current; publishing them costs nothing and saves a second consumer
  /// (the notifications bell) from running its own cursor over the same
  /// stream. Broadcast and not replayed: a listener attached later hears
  /// what happens next, which is what a session-scoped surface means.
  ///
  /// The catch-up walk is deliberately silent. This engine's cursor is
  /// persisted, so its first pull of a session covers everything since
  /// the last launch - a week of it, if the app has been closed a week -
  /// and announcing that as it arrives would report a backlog as though
  /// it had just happened. A client with no engine mints its cursor and
  /// reports nothing from its first pull for exactly the same reason;
  /// this is that rule on the other transport, rather than a difference
  /// decided by which build somebody is running.
  Stream<ServerSyncEvent> get serverEvents => _serverEvents.stream;

  /// The server walk lost its place (a sync-reset, or a resync the server
  /// asked for): what fell between the cursor it held and the one minted
  /// in its stead was never walked, so a reader of [serverEvents] reads
  /// again what it holds. Not a first walk's mint, which lost nothing.
  Stream<void> get serverResets => _serverResets.stream;

  /// Pids whose downloads are to be reclaimed: audio the server cannot
  /// give back, mostly.
  ///
  /// A `delete` entry means one of two things and the server says which:
  /// `removed` is audio deleted outright or a catalog row dropped,
  /// `hidden` is a transition this caller can come back from (deleted to
  /// the trash, a grant they lost). Only the first is published, because
  /// the one thing anybody does with it is reclaim what was downloaded,
  /// and doing that on a `hidden` would cost the whole transfer again the
  /// moment somebody restored the item.
  ///
  /// The pids are the mirror's own, not the wire's: a tombstone for a
  /// vanished item cannot name its kind and carries the track prefix
  /// whatever it was.
  ///
  /// A snapshot carries no tombstones, so a re-mirror gets the same by
  /// asking the server which of the pids it holds downloads from that
  /// server for, and the snapshot no longer lists, are gone for good, and
  /// publishes those. What the server cannot answer is asked again at a
  /// later sync.
  ///
  /// One more pid is published: one a kind change retired whose download
  /// cannot stand in for the item under its new pid - several files, one
  /// file the server does not list as the whole of a book, or a transfer
  /// still under way - so it is reclaimed whole.
  ///
  /// Published rather than acted on: the mirror is this package's job,
  /// and the downloads store and the artwork pins are the app's. An
  /// unrecognised reason is treated as `hidden` and stays unpublished,
  /// which is the half that reclaims nothing. **Consumers must reclaim
  /// one pid at a time**: removing two downloads concurrently lets each
  /// see the other's row and conclude a shared file is still referenced,
  /// which leaves it on disk with nothing pointing at it.
  ///
  /// A pid is published after the commit that dropped it, and a run can
  /// end between the two, so the commit also records the free as owed
  /// when the device holds anything for the pid (see [pendingFrees]). A
  /// consumer frees through [DownloadManagerPort.freeOwed], which decides
  /// there whether it is still owed and takes what the record lists and
  /// no more, and says so with [settleFree] once the bytes are gone; what
  /// a run left owed is the next start's to finish.
  Stream<String> get itemsRemoved => _itemsRemoved.stream;

  final _itemsRemoved = StreamController<String>.broadcast();

  /// The signed-in account: whose queued writes a flush sends and whose
  /// marks a pull mirrors. The outbox outlives a session, so what an
  /// account queued waits for it. Set by the app as a session begins,
  /// and cleared as one ends.
  String? get account => _account;
  String? _account;
  set account(String? value) {
    _account = value;
    // Cleared between sessions: the position waits for whoever signs in.
    if (value == null) return;
    final held = _actedFor;
    _actedFor = value;
    if (held == null || held == value) return;
    _actedSince = null;
    _actedSeeded = true;
    _seedOnWalk = true;
  }

  /// Fires when a queued preference patch reached the server: whose it
  /// was, the document the server stored, and what of the patch still
  /// waits (a change merged in while it was out).
  Stream<PrefsFlush> get prefsFlushed => _prefsFlushed.stream;

  /// Fires when the server refused a queued preference patch, which is
  /// dropped: the changes made offline that it carried are not coming.
  Stream<PrefsRefusal> get prefsRefused => _prefsRefused.stream;

  final _prefsFlushed = StreamController<PrefsFlush>.broadcast();
  final _prefsRefused = StreamController<PrefsRefusal>.broadcast();

  /// Fires with a book whose mirrored bookmarks changed.
  Stream<String> get bookmarksChanged => _bookmarksChanged.stream;

  final _bookmarksChanged = StreamController<String>.broadcast();

  /// Whether the first walk of this session has been made, after which
  /// what arrives is news rather than backlog.
  bool _caughtUp = false;

  /// Starts the engine: reconcile now, then follow invalidations.
  ///
  /// [unreached] is the app having already found the server out of reach
  /// (a session opened from memory): [SyncStatus.retrying] then holds from
  /// here, with no failure of the engine's own, until a connect answers.
  Future<void> start({bool unreached = false}) async {
    if (_running) return;
    _running = true;
    _retrying = unreached;
    _connect();
  }

  /// The device's network came back: a socket waiting out its backoff
  /// tries now, and from the first wait again. One up, or on its way, is
  /// left be. True when the socket stood up through it, so no connect is
  /// coming to catch up.
  bool networkBack() {
    if (_channel != null) return _current.online;
    _reconnect?.cancel();
    _backoff.reset();
    _connect();
    return false;
  }

  Future<void> stop() async {
    _running = false;
    // Here, not with the status below: a start() meanwhile begins clean.
    _retrying = false;
    _reconnect?.cancel();
    // A start after this connects from the first wait.
    _backoff.reset();
    // Let go of the socket before waiting on it: a start() meanwhile opens
    // its own, which this must not drop.
    final channel = _channel;
    _channel = null;
    await channel?.close();
    if (!_running) _setStatus(SyncConnection.offline);
  }

  void dispose() {
    stop();
    _status.close();
    _catalogChanged.close();
    _catalogCurrent.close();
    _playStateChanged.close();
    _serverEvents.close();
    _serverResets.close();
    _itemsRemoved.close();
    _prefsFlushed.close();
    _prefsRefused.close();
    _bookmarksChanged.close();
  }

  void _setStatus(SyncConnection c, {bool synced = false}) {
    _current = SyncStatus(
      connection: c,
      lastSyncAt: synced ? DateTime.now() : _current.lastSyncAt,
      retrying: _retrying,
    );
    if (!_status.isClosed) _status.add(_current);
  }

  /// Serializes sync work: reconcile, pulls, and flushes never overlap.
  Future<T> _serialized<T>(Future<T> Function() body) {
    final next = _work.then((_) => body());
    _work = next.then((_) {}, onError: (_) {});
    return next;
  }

  /// Control-plane frames (anything that is not invalidate/resync)
  /// hand off here: the app's Connect layer speaks the player command
  /// bus over this same socket.
  void Function(Map<String, Object?> frame)? onControlFrame;

  /// Player-topic invalidations: endpoint and session lists changed.
  /// No cursor and no mirror half; the lists always answer current
  /// truth, so the hint is all there is.
  void Function()? onPlayerInvalidate;

  /// Radio-topic invalidations: artwork the server was fetching for an
  /// announced title landed. No cursor and no mirror half; a listener
  /// re-reads play-info, and one not tuned to a station ignores it.
  void Function()? onRadioInvalidate;

  /// Fires after each successful (re)connect, once the subscribe frame
  /// is on the wire; the Connect layer re-registers its endpoint and
  /// re-watches here.
  void Function()? onConnected;

  /// Fires when a walk ([reconcile]) has run out, its last questions
  /// included, with the engine still running on the link it began on:
  /// nothing dropped or refused it.
  void Function()? onReconciled;

  /// Sends one control frame on the live socket. False when offline.
  bool sendControl(Map<String, Object?> frame) {
    final channel = _channel;
    if (channel == null) return false;
    return channel.send(jsonEncode(frame));
  }

  void _connect() {
    if (!_running) return;
    _setStatus(SyncConnection.connecting);
    final channel = _channel = _channelFactory(
      onFrame: _onFrame,
      onDone: _onChannelDown,
      subscribe: () async {
        final cursors = await _cursors();
        if (!_actedSeeded) {
          _actedSeeded = true;
          // A mirror another account walked last holds that account's
          // position: none is presented, and the first walk seeds one.
          final walkedFor = cursors.serverAccount;
          if (walkedFor == null || walkedFor == account) {
            _actedSince = cursors.catalogSince;
          } else {
            _seedOnWalk = true;
          }
        }
        final catalogSince = _actedSince;
        return jsonEncode({
          'catalogSince': ?catalogSince,
          if (cursors.serverSince != null) 'serverSince': cursors.serverSince,
        });
      },
    );
    var up = false;
    channel
        .connect()
        .then((_) async {
          // Resolved after stop(), or after a newer attempt took its
          // place: nobody listens to this socket, so it goes.
          if (!_running || !identical(_channel, channel)) {
            unawaited(channel.close());
            return;
          }
          up = true;
          _retrying = false;
          _setStatus(SyncConnection.connected);
          onConnected?.call();
          await _serialized(reconcile);
        })
        .catchError((Object e) {
          if (!identical(_channel, channel)) return;
          // Only a connect that failed is a word about the session, and only
          // the server's refusal for want of one; a throw from the body
          // above is not. A socket given up on after it came up is closed,
          // or its frames and its own close would still arrive beside the
          // next one's.
          if (up) unawaited(channel.close());
          _down(inDoubt: !up && e is UpgradeRefused && e.status == 401);
        });
  }

  void _onChannelDown() =>
      _down(inDoubt: _channel?.closeCode == sessionEndedCloseCode);

  void _down({required bool inDoubt}) {
    if (!_running) return;
    _channel = null;
    // A session in doubt is the server answering, not a link that failed:
    // a sign-out ends this way, and its screens must not read offline.
    _retrying = !inDoubt;
    _setStatus(SyncConnection.offline);
    _reconnect?.cancel();
    _reconnect = Timer(_backoff.take(), _connect);
    if (inDoubt) onSessionInDoubt?.call();
  }

  void _onFrame(String data) {
    Map<String, Object?> frame;
    try {
      frame = jsonDecode(data) as Map<String, Object?>;
    } on FormatException {
      return;
    }
    switch (frame['type']) {
      case 'invalidate':
        switch (frame['topic']) {
          case 'catalog':
            final since = catalogFrameSince(frame);
            // An answer saying nothing changed after the cursor presented
            // asks for no pull: the connect's own walk pulls from it.
            if (catalogFrameUnchanged(frame)) {
              if (since != null) _acted(since);
              if (!_catalogCurrent.isClosed) _catalogCurrent.add(null);
            } else {
              _serialized(() => _pullCatalog(hinted: true, heard: since));
            }
          case 'user':
            _serialized(pullServer);
          case 'player':
            onPlayerInvalidate?.call();
          case 'radio':
            onRadioInvalidate?.call();
        }
      case 'resync':
        final topic = frame['topic'];
        _serialized(() async {
          if (topic == null || topic == 'catalog') await resyncCatalog();
          if (topic == null || topic == 'user') {
            await _remintServer();
            if (!_serverResets.isClosed) _serverResets.add(null);
          }
        });
      default:
        // Command-bus frames route to the Connect layer; anything it
        // does not recognize either is ignored by contract.
        onControlFrame?.call(frame);
    }
  }

  /// Reconcile after (re)connecting: flush the offline queues first so
  /// the pulls that follow already see the winners, then catch both
  /// mirror halves up, then ask what became of the downloads the mirror does
  /// not list ([_askAgainRemoved]) and look again at any book the server could
  /// not answer about ([_checkKindsAgain]).
  Future<void> reconcile() async {
    // The link this walk runs over. An upgrade alone proves nothing: a
    // server can take the socket and fail every pull.
    final link = _channel;
    // No failure on the way dropped the link or stopped the engine.
    bool held() => _running && link != null && identical(_channel, link);
    try {
      _askedRemoved = false;
      _kindsAsked.clear();
      await flushOutbox();
      await _ensureCatalogMirror();
      await pullServer();
      if (held()) _setStatus(SyncConnection.connected, synced: true);
      // Last, so a question the server sits on holds up nothing else.
      if (!_askedRemoved) await _askAgainRemoved();
      await _checkKindsAgain();
      // Through, those questions too: the reconnect waits start over.
      if (held()) {
        _backoff.reset();
        onReconciled?.call();
      }
    } on WaxDeckApiException catch (e) {
      _handleApiFailure(e);
    }
  }

  Future<({String? catalogSince, String? serverSince, String? serverAccount})>
  _cursors() async {
    final row = await db.select(db.syncCursors).getSingleOrNull();
    return (
      catalogSince: row?.catalogSince,
      serverSince: row?.serverSince,
      serverAccount: row?.serverAccount,
    );
  }

  Future<void> _saveCatalogCursor(String since) async {
    await db
        .into(db.syncCursors)
        .insertOnConflictUpdate(
          SyncCursorsCompanion(id: const Value(1), catalogSince: Value(since)),
        );
  }

  Future<void> _saveServerCursor(String since, String? owner) async {
    await db
        .into(db.syncCursors)
        .insertOnConflictUpdate(
          SyncCursorsCompanion(
            id: const Value(1),
            serverSince: Value(since),
            serverAccount: Value(owner),
          ),
        );
  }

  /// Snapshot when the mirror has no cursor yet; delta otherwise.
  Future<void> _ensureCatalogMirror() async {
    final cursors = await _cursors();
    if (cursors.catalogSince == null) {
      await _snapshotCatalog(account);
    } else {
      await _pullCatalog(hinted: false, walk: true);
    }
  }

  /// [owner] is the account the work began for.
  Future<void> _snapshotCatalog(String? owner) async {
    String? cursor;
    String? since;
    // By ULID: an item whose kind changed between two page reads comes
    // back under both pids, and the later read is the current one.
    final rows = <String, MirrorItemsCompanion>{};
    while (true) {
      final page = await repository.syncCatalog(cursor: cursor, limit: 500);
      // Sync from the FIRST page's cursor: it is the one captured
      // before anything was read, so a change landing mid-snapshot
      // falls inside the first delta instead of between two cursors.
      since ??= page.nextSince;
      for (final e in page.entries) {
        final item = e.item;
        if (e.op != 'upsert' || item == null) continue;
        rows[ulidOf(item.pid)] = _itemRow(item);
      }
      if (page.nextCursor == null) break;
      cursor = page.nextCursor;
    }
    final gone = await _removedForGood(rows.keys.toSet());
    final sole = await _soleFiles(rows);
    final reclaim = <String>[];
    await db.transaction(() async {
      final mirrored = await _mirroredPids();
      final held = await _heldUnder();
      final waiting = <String, Set<String>>{};
      for (final pid in await _pidsAt(_kindsKey)) {
        (waiting[ulidOf(pid)] ??= <String>{}).add(pid);
      }
      await db.delete(db.mirrorItems).go();
      await db.batch(
        (b) => b.insertAllOnConflictUpdate(db.mirrorItems, [...rows.values]),
      );
      // A download whose item this server lists, under any prefix, is this
      // server's to answer for, whichever address fetched it or none did:
      // ULIDs never repeat across catalogs, so the item's ULID is where the
      // rows came from (a restored copy of this catalog is this catalog).
      await db.customUpdate(
        'UPDATE download_records SET server = ? WHERE server IS NOT ? '
        "AND substr(pid, instr(pid, '-') + 1) IN (SELECT ulid FROM mirror_items)",
        variables: [
          Variable.withString(repository.baseUrl),
          Variable.withString(repository.baseUrl),
        ],
        updates: {db.downloadRecords},
      );
      // An item whose kind changed while this device was away is in the
      // snapshot under its new prefix and nowhere else: the old mirror,
      // what the device holds and the changes still undecided, matched on
      // the new one by ULID, are all that tell. What the device keeps moves
      // as a delta's upsert moves it.
      final unsure = <String>[];
      for (final row in rows.values) {
        final ulid = row.ulid.value;
        final track = row.mediaType.value == MediaType.music.wireName;
        final was = {?mirrored[ulid], ...?held[ulid], ...?waiting[ulid]}
          ..remove(row.pid.value);
        for (final old in was) {
          final check = sole[old];
          if (check != null && !check.answered) {
            unsure.add(old);
          } else if (await _rekey(
            old,
            row.pid.value,
            track: track,
            sole: check?.essence,
          )) {
            reclaim.add(old);
          }
        }
      }
      await _spansFromMirror();
      // With the mirror, so a pid is never left waiting for a snapshot
      // that did not commit, nor lost to one that did.
      await _savePidsAt(_kindsKey, unsure..sort());
      // The same for what the commit gives up on: the downloads a kind
      // change left behind and the pids the server named are owed a free
      // from here, whether or not this run lives to do it.
      for (final pid in [...reclaim, ...gone]) {
        await _pending.condemn(pid);
      }
    });
    await _saveCatalogCursor(since);
    _reportCatalogChange(acted: since, owner: owner);
    reclaim.forEach(_itemsRemoved.add);
    gone.forEach(_itemsRemoved.add);
  }

  /// Of the pids the device holds a download from this server for that the
  /// snapshot [listed] no longer lists, those the server can never put
  /// back: a delta's `removed` tombstone, for a snapshot that carries none.
  /// Without it an item deleted while the device was away looks like one
  /// the server merely hid, whose bytes are worth keeping.
  ///
  /// Only held pids the snapshot lacks are asked about, so the ordinary
  /// re-mirror asks nothing; an item listed under another prefix (its
  /// kind changed) is the kind change's to move or reclaim. A download
  /// from another server is never asked about: this one cannot know it,
  /// and the bytes play again back there. A cover goes with its pid's
  /// download, and one pinned with no download beside it names no server.
  /// The snapshot does not wait on the answer: see [_askRemoved] for what a
  /// question that fails leaves behind.
  Future<List<String>> _removedForGood(Set<String> listed) async {
    final unlisted = [
      for (final pid in await _downloadedHere())
        if (!listed.contains(ulidOf(pid))) pid,
    ]..sort();
    return _askRemoved(unlisted);
  }

  /// Puts [pids] to the server in pages of 500 and answers the ones it
  /// named, never one that was not asked. A page the request failed on ends
  /// it: the pages after it are not tried once the server has shown it
  /// cannot say, and the next connect asks again ([_askAgainRemoved]).
  ///
  /// Anything but a clear answer keeps the bytes, as an unrecognised
  /// reason does: a server that does not know the question, a request that
  /// failed. Only a lapsed session raises, as it would anywhere else, and
  /// it discards what earlier pages named, so a retry starts clean.
  Future<List<String>> _askRemoved(List<String> pids) async {
    _askedRemoved = true;
    final gone = <String>[];
    for (var i = 0; i < pids.length; i += 500) {
      final page = pids.sublist(i, math.min(i + 500, pids.length)).toSet();
      try {
        final named = await repository.syncCatalogRemoved([...page]);
        gone.addAll(named.where(page.contains));
      } on WaxDeckApiException catch (e) {
        if (e.code == 'unauthenticated') rethrow;
        break;
      }
    }
    return gone;
  }

  /// Asks, at the sync after connecting, about every download from this
  /// server the mirror does not list. What hid one can end with it gone for
  /// good and no tombstone to say so: a song back in review whose entry is
  /// discarded is no change of the catalog, and an earlier question may have
  /// met a server that could not answer. What the server names is published.
  Future<void> _askAgainRemoved() async {
    final owed = (await pendingFrees()).toSet();
    final held = [
      for (final pid in await _downloadedHere())
        if (!owed.contains(pid)) pid,
    ]..sort();
    final listed = <String>{};
    for (var i = 0; i < held.length; i += 500) {
      listed.addAll(
        (await _mirroredPids([
          for (final pid in held.skip(i).take(500)) ulidOf(pid),
        ])).keys,
      );
    }
    final gone = await _askRemoved([
      for (final pid in held)
        if (!listed.contains(ulidOf(pid))) pid,
    ]);
    if (gone.isEmpty) return;
    await db.transaction(() async {
      for (final pid in gone) {
        await _pending.condemn(pid);
      }
    });
    gone.forEach(_itemsRemoved.add);
  }

  /// Whether this sync has already put the removed-check, so a reconcile
  /// that took a snapshot does not put it a second time at its end.
  bool _askedRemoved = false;

  late final _pending = PendingFrees(db);

  /// The pids whose bytes a commit promised to free and nothing has yet
  /// freed ([only] one pid's): the downloads and pinned covers of an item
  /// dropped for good, in pid order. What is owed is what the device held
  /// when the commit ran, and a free takes those rows and no others. A pid
  /// the mirror lists again, or one the device holds a download for beyond
  /// them (a file taken up after the commit), is no longer owed and is
  /// forgotten here, every byte kept; a cover pinned since is no take-up,
  /// and is not listed, so the free leaves it.
  Future<List<String>> pendingFrees({String? only}) => _pending.due(only: only);

  /// Says [pid]'s bytes are gone, and clears the promise once nothing the
  /// commit recorded is still held, which is when the free is done. Bytes
  /// taken up since do not hold it open. Answers whether it cleared.
  ///
  /// What a kind change left with a download it reclaimed, the play state
  /// and the queue's entries, follows the item to its pid now, unless the
  /// device holds a download under [pid] again.
  Future<bool> settleFree(String pid) async {
    if (!await _pending.settle(pid)) return false;
    await db.transaction(() async {
      final now = await mirrorRenamedPid(db, pid);
      if (now == null) return;
      final held =
          await (db.select(db.downloadRecords)
                ..where((t) => t.pid.equals(pid))
                ..limit(1))
              .getSingleOrNull();
      if (held == null) await _move(pid, now);
    });
    return true;
  }

  /// Runs [work] ahead of every sync not yet started, and after any under
  /// way: what an earlier run left to finish goes first.
  Future<void> beforeSync(Future<void> Function() work) => _serialized(work);

  /// Where the kind changes whose book the server could not show wait, a JSON
  /// list of old pids under its key of the settings table, in the database so
  /// a later launch asks again.
  static const _kindsKey = 'waxdeck.sync.kindUnanswered';

  Future<List<String>> _pidsAt(String key) async {
    final row = await (db.select(
      db.clientSettings,
    )..where((t) => t.key.equals(key))).getSingleOrNull();
    if (row == null) return const [];
    try {
      return [...(jsonDecode(row.value) as List<Object?>).cast<String>()];
    } on Object {
      // Not a list this build wrote; nothing to ask, and the next write
      // replaces it.
      return const [];
    }
  }

  Future<void> _savePidsAt(String key, List<String> pids) async {
    if (pids.isEmpty) {
      await (db.delete(
        db.clientSettings,
      )..where((t) => t.key.equals(key))).go();
      return;
    }
    await db
        .into(db.clientSettings)
        .insertOnConflictUpdate(
          ClientSettingsCompanion.insert(key: key, value: jsonEncode(pids)),
        );
  }

  /// Takes [decided] off the kind changes still waiting on a look at their
  /// book, and puts [unsure] on.
  Future<void> _settleKinds({
    Iterable<String> decided = const [],
    Iterable<String> unsure = const [],
  }) async {
    final before = (await _pidsAt(_kindsKey)).toSet();
    final after = {...before}
      ..removeAll(decided)
      ..addAll(unsure);
    if (after.length == before.length && after.containsAll(before)) return;
    await _savePidsAt(_kindsKey, after.toList()..sort());
  }

  /// The old pids whose book this sync has put to the server already, so
  /// [_checkKindsAgain] does not put the same question twice.
  final _kindsAsked = <String>{};

  /// Puts again to the server, at the sync after connecting, the looks at a
  /// book it could not answer, and decides each kind change it now answers
  /// for as the sync would have ([_rekey]), each in a commit of its own
  /// that also takes it off the list. One with no change left to decide
  /// (the mirror lists the old pid itself again, or not the item at all)
  /// is forgotten.
  Future<void> _checkKindsAgain() async {
    for (final old in await _pidsAt(_kindsKey)) {
      if (_kindsAsked.contains(old)) continue;
      final now = await mirrorRenamedPid(db, old);
      final item = now == null ? null : await mirrorItemByPid(db, now);
      final track = item?.mediaType == MediaType.music;
      _Sole? check;
      if (item != null && !track) {
        check = await _soleFileOf(old, item.pid);
        if (!check.answered) continue;
      }
      final reclaim = await db.transaction(() async {
        final left =
            item != null &&
            await _rekey(old, item.pid, track: track, sole: check?.essence);
        await _spansFromMirror();
        if (left) await _pending.condemn(old);
        await _settleKinds(decided: [old]);
        return left;
      });
      if (reclaim) _itemsRemoved.add(old);
    }
  }

  /// Pulls catalog deltas to the tail. A sync-reset drops the mirror
  /// and snapshots again.
  ///
  /// [hinted] is a pull the server's catalog invalidation prompted. It
  /// reports a change even when the delta held nothing: what moved may
  /// be an entity no entry carries (a portrait, a cover, a name).
  /// The invalidation the server answers a subscribe with counts: an
  /// entity changed while the socket was down is in no delta, so that
  /// frame is the only word a returning client gets, unless it says
  /// nothing in the catalog changed after the cursor: that one prompts no
  /// pull. A pull no frame prompted stays silent on an empty delta.
  Future<void> pullCatalog({bool hinted = false}) =>
      _pullCatalog(hinted: hinted);

  /// [pullCatalog], for a frame that said the catalog stood at [heard]
  /// when it was sent: a pass this reports has acted on it. [walk] is a
  /// connect's own pull.
  Future<void> _pullCatalog({
    required bool hinted,
    String? heard,
    bool walk = false,
  }) async {
    final owner = account;
    final cursors = await _cursors();
    var since = cursors.catalogSince;
    if (since == null) {
      await _snapshotCatalog(owner);
      return;
    }
    try {
      var changed = false;
      while (true) {
        final page = await repository.syncCatalog(since: since);
        // An item whose kind changed comes back under its new prefix
        // with no tombstone for the old one: the same ULID under another
        // pid is that item, whether the mirror still holds the old pid or
        // only a download does. Rare, so it is looked for once a page and
        // the ordinary upsert stays one write; kept current as the page
        // applies, since one page can carry the same item twice.
        final upserted = [
          for (final e in page.entries)
            if (e.op == 'upsert' && e.item != null) ulidOf(e.item!.pid),
        ];
        final mirrored = await _mirroredPids(upserted);
        final held = await _heldUnder([
          ...upserted,
          for (final e in page.entries)
            if (e.op == 'delete' && e.reason == 'removed') ulidOf(e.pid),
        ]);
        for (final e in page.entries) {
          switch (e.op) {
            case 'upsert':
              final item = e.item;
              if (item == null) continue;
              final ulid = ulidOf(item.pid);
              final was = {?mirrored[ulid], ...?held.remove(ulid)}
                ..remove(item.pid);
              mirrored[ulid] = item.pid;
              if (was.isEmpty) {
                await db
                    .into(db.mirrorItems)
                    .insertOnConflictUpdate(_itemRow(item));
              } else {
                // What the device keeps under an old pid moves to the new
                // one, and the old row goes first, or the mirror's unique
                // ULID refuses the insert. An old pid whose book the server
                // could not say anything of stays as it is, to be asked
                // about again at the next connect.
                final track = item.mediaType == MediaType.music;
                final checks = {
                  for (final old in was)
                    old: track ? null : await _soleFileOf(old, item.pid),
                };
                final reclaim = await db.transaction(() async {
                  final left = <String>[];
                  final unsure = <String>[];
                  for (final old in was) {
                    final check = checks[old];
                    if (check != null && !check.answered) {
                      unsure.add(old);
                    } else if (await _rekey(
                      old,
                      item.pid,
                      track: track,
                      sole: check?.essence,
                    )) {
                      left.add(old);
                    }
                  }
                  await (db.delete(
                    db.mirrorItems,
                  )..where((t) => t.ulid.equals(ulid))).go();
                  await db
                      .into(db.mirrorItems)
                      .insertOnConflictUpdate(_itemRow(item));
                  for (final pid in left) {
                    await _pending.condemn(pid);
                  }
                  await _settleKinds(decided: was, unsure: unsure);
                  return left;
                });
                reclaim.forEach(_itemsRemoved.add);
              }
              changed = true;
            case 'delete':
              // Tombstones match on the ULID; the prefix carries no
              // meaning once the item is gone.
              final ulid = ulidOf(e.pid);
              mirrored.remove(ulid);
              if (e.reason != 'removed') {
                // The row goes either way; the bytes only when the catalog
                // has genuinely dropped it. `hidden` is the common
                // tombstone - it is what trashing sends - so it reads
                // nothing: reading a row to discard it costs one round
                // trip per item, two hundred of them for a discography.
                await (db.delete(
                  db.mirrorItems,
                )..where((t) => t.ulid.equals(ulid))).go();
              } else {
                // The mirror row is what knows the pid everything else
                // stored, so it is read before it goes, and so are the
                // downloads under the same ULID, which outlive the row
                // while the item is out of sight. A tombstone for an
                // item that is genuinely gone cannot name its kind, so it
                // carries the track prefix whatever the item was - and a
                // download or an artwork pin for an audiobook was written
                // under `bk-`. Reclaiming on the wire pid would miss every
                // one of them. The wire pid stands when nothing was
                // mirrored or held under that ULID, which is not the same
                // as nothing to reclaim: a cover can be pinned with no
                // download beside it. A reclaim for a pid this client never
                // downloaded is a no-op, so the fallback costs nothing and
                // rescues the case where the stored pid did carry the
                // track prefix.
                //
                // One transaction with the free it owes, so a kill between
                // the two cannot drop the row and lose the bytes.
                final kept = held.remove(ulid) ?? const <String>{};
                final gone = await db.transaction(() async {
                  final rows = await (db.select(
                    db.mirrorItems,
                  )..where((t) => t.ulid.equals(ulid))).get();
                  await (db.delete(
                    db.mirrorItems,
                  )..where((t) => t.ulid.equals(ulid))).go();
                  final pids = {for (final row in rows) row.pid, ...kept};
                  if (pids.isEmpty) pids.add(e.pid);
                  for (final pid in pids) {
                    await _pending.condemn(pid);
                  }
                  return pids;
                });
                gone.forEach(_itemsRemoved.add);
              }
              changed = true;
            // Unrecognized ops are dropped by contract.
          }
        }
        if (upserted.isNotEmpty) await _spansFromMirror();
        since = page.nextSince;
        if (!page.more) break;
      }
      await _saveCatalogCursor(since);
      if (walk && _seedOnWalk && account == owner) _acted(since);
      if (changed || hinted) _reportCatalogChange(acted: heard, owner: owner);
    } on WaxDeckApiException catch (e) {
      if (e.code == 'sync-reset') {
        await _resyncCatalog(owner);
        return;
      }
      _handleApiFailure(e);
    }
  }

  /// Drops the catalog mirror and re-mirrors from a fresh snapshot.
  Future<void> resyncCatalog() => _resyncCatalog(account);

  Future<void> _resyncCatalog(String? owner) async {
    await db
        .into(db.syncCursors)
        .insertOnConflictUpdate(
          const SyncCursorsCompanion(id: Value(1), catalogSince: Value(null)),
        );
    await _snapshotCatalog(owner);
  }

  /// Pulls the caller's server-state deltas; play states land in the
  /// mirror. A sync-reset re-mints and re-hydrates downloaded items.
  Future<void> pullServer() async {
    final cursors = await _cursors();
    final owner = account;
    var since = cursors.serverSince;
    // Another account's walk moved past this one's events.
    if (since == null || cursors.serverAccount != owner) {
      await _remintServer();
      return;
    }
    try {
      while (true) {
        final page = await repository.syncServer(since: since);
        for (final ev in page.events) {
          if (_caughtUp) _serverEvents.add(ev);
          if (ev.kind == 'play-state' && ev.playState != null) {
            final state = ev.playState!;
            await _storePlayState(state);
            _playStateChanged.add((pid: state.pid, state: state));
          } else if (ev.kind == 'bookmarks' &&
              ev.pid != null &&
              ev.bookmarks != null) {
            if (owner != null) {
              await storeBookmarks(ev.pid!, ev.bookmarks!, owner: owner);
            }
          } else if (ev.kind == 'entity-state' && ev.pid != null) {
            // A marker: an artist or album star or rating moved. There
            // is nothing to mirror (entity state is a live read, and the
            // mirror is item-scoped), so it only announces the pid to
            // refetch.
            _playStateChanged.add((pid: ev.pid!, state: null));
          }
          // Every other kind reaches the app through [serverEvents]; the
          // mirror keeps play states and bookmarks only.
        }
        since = page.nextSince;
        if (!page.more) break;
      }
      await _saveServerCursor(since, owner);
      _caughtUp = true;
    } on WaxDeckApiException catch (e) {
      if (e.code == 'sync-reset') {
        await _remintServer();
        if (!_serverResets.isClosed) _serverResets.add(null);
        return;
      }
      _handleApiFailure(e);
    }
  }

  /// Mints a fresh server cursor for the signed-in account and
  /// re-hydrates what this device holds offline: play states, and the
  /// marks in its books. Saved last, so one cut short mints again.
  Future<void> _remintServer() async {
    final owner = account;
    final page = await repository.syncServer();
    // A minted cursor has nothing behind it, so everything after this is
    // news: without this the walk *after* a fresh install or a reset
    // would be swallowed as though it were the backlog.
    _caughtUp = true;
    final held = await _downloadedPids();
    for (var i = 0; i < held.length; i += 500) {
      final batch = held.sublist(i, math.min(i + 500, held.length));
      final states = await repository.listPlayStates(batch);
      for (final st in states) {
        await _storePlayState(st);
        _playStateChanged.add((pid: st.pid, state: st));
      }
    }
    if (owner != null) {
      await _fillBookmarks([
        for (final pid in held)
          if (pid.startsWith('bk-')) pid,
      ], owner);
    }
    await _saveServerCursor(page.nextSince, owner);
  }

  /// The mirrored play state for one item, or null when never synced.
  /// Offline resume reads this instead of the server.
  ///
  /// A pid a kind change retired answers with the state it moved to: a
  /// queue saved before the change still names the old one.
  Future<PlayState?> localPlayState(String pid) async {
    Future<MirrorPlayState?> of(String pid) => (db.select(
      db.mirrorPlayStates,
    )..where((t) => t.pid.equals(pid))).getSingleOrNull();
    var row = await of(pid);
    if (row == null) {
      final now = await mirrorRenamedPid(db, pid);
      if (now != null) row = await of(now);
    }
    if (row == null) return null;
    return PlayState(
      pid: row.pid,
      positionMs: row.positionMs,
      played: row.played,
      finished: row.finished,
      playCount: row.playCount,
      lastPlayedAt: row.lastPlayedAt,
      starred: row.starred,
      rating: row.rating,
      updatedAt: row.updatedAt,
    );
  }

  Future<void> _storePlayState(PlayState st) async {
    await db
        .into(db.mirrorPlayStates)
        .insertOnConflictUpdate(
          MirrorPlayStatesCompanion(
            pid: Value(st.pid),
            positionMs: Value(st.positionMs),
            played: Value(st.played),
            finished: Value(st.finished),
            playCount: Value(st.playCount),
            lastPlayedAt: Value(st.lastPlayedAt),
            starred: Value(st.starred),
            rating: Value(st.rating),
            updatedAt: Value(st.updatedAt),
          ),
        );
  }

  // --- the offline outbox ----------------------------------------------------

  /// Runs one outbox write, dropped once the mirror is closed: a
  /// playback session's unawaited shutdown checkpoint can arrive after
  /// container teardown has closed the database, and a position with
  /// nowhere left to land is not worth an uncaught error on the way
  /// out. The gate is the mirror's own lifetime, not this engine's - a
  /// server address change rebuilds the engine while the mirror stays
  /// open, and a session holding the old engine must keep queueing.
  /// While the mirror is open, every failure still surfaces; drift does
  /// not export its closed-channel exception type, so the narrowing is
  /// this state check rather than an `on` clause.
  Future<void> _outboxWrite(Future<void> Function() body) async {
    if (db.closed) return;
    try {
      await body();
    } catch (_) {
      if (!db.closed) rethrow;
    }
  }

  /// Replaces any queued mutation of the same kind for the same item:
  /// the outbox carries final intents, not history, so an hour of
  /// offline checkpoints replays as one write, not seven hundred.
  Future<void> _coalesce(String kind, String pid, String? owner) async {
    await (db.delete(db.outboxMutations)..where(
          (t) =>
              t.kind.equals(kind) & t.pid.equals(pid) & _heldBy(t.owner, owner),
        ))
        .go();
  }

  /// Whether a queued row is [owner]'s: its own, or one an older build
  /// queued for nobody in particular.
  static Expression<bool> _heldBy(
    GeneratedColumn<String> column,
    String? owner,
  ) => owner == null ? column.isNull() : column.isNull() | column.equals(owner);

  /// Queues a position checkpoint for [owner], [account] by default (also
  /// applied to the local mirror so offline UI reflects it immediately,
  /// when it is the account's whose marks the mirror holds, with the time
  /// it was saved: an offline resume rewinds by how long ago that was).
  /// [playedAgain]
  /// is a place part way through an item that may have been finished
  /// before: the mirror's `finished` goes, as the server's does once the
  /// place is sent, so the next offline start resumes there.
  Future<void> queueCheckpoint(
    String pid,
    int positionMs, {
    String? owner,
    bool playedAgain = false,
  }) => _outboxWrite(() async {
    final whose = owner ?? account;
    final now = DateTime.now();
    await _coalesce('position', pid, whose);
    await db
        .into(db.outboxMutations)
        .insert(
          OutboxMutationsCompanion.insert(
            kind: 'position',
            pid: pid,
            owner: Value(whose),
            positionMs: Value(positionMs),
            recordedAt: now,
          ),
        );
    if (whose != account) return;
    final place = MirrorPlayStatesCompanion(
      pid: Value(pid),
      positionMs: Value(positionMs),
      finished: playedAgain ? const Value(false) : const Value.absent(),
      updatedAt: Value(now),
    );
    await db
        .into(db.mirrorPlayStates)
        .insert(place, onConflict: DoUpdate((_) => place));
  });

  /// Queues a star for [owner], [account] by default; applied to the
  /// mirror only when it is [account]'s, as [queueCheckpoint] is.
  Future<void> queueStar(String pid, bool starred, {String? owner}) =>
      _outboxWrite(() async {
        final whose = owner ?? account;
        await _coalesce('star', pid, whose);
        await db
            .into(db.outboxMutations)
            .insert(
              OutboxMutationsCompanion.insert(
                kind: 'star',
                pid: pid,
                owner: Value(whose),
                starred: Value(starred),
                recordedAt: DateTime.now(),
              ),
            );
        if (whose != account) return;
        await db.customStatement(
          'INSERT INTO mirror_play_states (pid, starred) VALUES (?, ?) '
          'ON CONFLICT(pid) DO UPDATE SET starred = excluded.starred',
          [pid, starred ? 1 : 0],
        );
      });

  /// Queues a rating for [owner]; see [queueStar].
  Future<void> queueRating(String pid, int? rating, {String? owner}) =>
      _outboxWrite(() async {
        final whose = owner ?? account;
        await _coalesce('rating', pid, whose);
        await db
            .into(db.outboxMutations)
            .insert(
              OutboxMutationsCompanion.insert(
                kind: 'rating',
                pid: pid,
                owner: Value(whose),
                rating: Value(rating),
                recordedAt: DateTime.now(),
              ),
            );
        if (whose != account) return;
        await db.customStatement(
          'INSERT INTO mirror_play_states (pid, rating) VALUES (?, ?) '
          'ON CONFLICT(pid) DO UPDATE SET rating = excluded.rating',
          [pid, rating],
        );
      });

  /// Queues a star on a catalog entity (an artist or an album), for
  /// [owner], [account] by default.
  ///
  /// No mirror write: mirror_play_states is the item play-state cache,
  /// and an entity star is its own fact, not a member's. The winning
  /// value comes back through the server stream on reconnect.
  Future<void> queueEntityStar(String pid, bool starred, {String? owner}) =>
      _outboxWrite(() async {
        final whose = owner ?? account;
        await _coalesce('entity-star', pid, whose);
        await db
            .into(db.outboxMutations)
            .insert(
              OutboxMutationsCompanion.insert(
                kind: 'entity-star',
                pid: pid,
                owner: Value(whose),
                starred: Value(starred),
                recordedAt: DateTime.now(),
              ),
            );
      });

  /// Queues a rating on a catalog entity; see [queueEntityStar].
  Future<void> queueEntityRating(String pid, int? rating, {String? owner}) =>
      _outboxWrite(() async {
        final whose = owner ?? account;
        await _coalesce('entity-rating', pid, whose);
        await db
            .into(db.outboxMutations)
            .insert(
              OutboxMutationsCompanion.insert(
                kind: 'entity-rating',
                pid: pid,
                owner: Value(whose),
                rating: Value(rating),
                recordedAt: DateTime.now(),
              ),
            );
      });

  /// Queues [owner]'s changed preference fields, merged into one entry and
  /// sent (at once while connected, only while [owner] is [account]) as the
  /// document read with the patch laid over it, so other changes survive.
  Future<void> queuePrefsPatch(
    Map<String, Object?> patch, {
    required String owner,
  }) async {
    if (patch.isEmpty) return;
    await _outboxWrite(
      () => db.transaction(() async {
        final waiting = await pendingPrefsPatch(owner);
        await _coalesce(_prefsKind, owner, owner);
        await db
            .into(db.outboxMutations)
            .insert(
              OutboxMutationsCompanion.insert(
                kind: _prefsKind,
                pid: owner,
                owner: Value(owner),
                payload: Value(
                  jsonEncode(
                    waiting == null ? patch : mergePrefsPatches(waiting, patch),
                  ),
                ),
                recordedAt: DateTime.now(),
              ),
            );
      }),
    );
    _flushWhileConnected();
  }

  /// Sends what was just queued when there is a connection to send it on:
  /// nothing else would before the next reconnect.
  void _flushWhileConnected() {
    if (!_running || !_current.online) return;
    unawaited(
      _serialized(() async {
        try {
          await flushOutbox();
        } on WaxDeckApiException catch (e) {
          _handleApiFailure(e);
        }
      }),
    );
  }

  /// [owner]'s preference patch waiting to be sent, or null when none
  /// is, or when what is stored does not read as one.
  Future<Map<String, Object?>?> pendingPrefsPatch(String owner) async =>
      _payloadOf((await _prefsRow(owner))?.payload);

  Future<OutboxMutation?> _prefsRow(String owner) =>
      (db.select(db.outboxMutations)
            ..where((t) => t.kind.equals(_prefsKind) & t.pid.equals(owner)))
          .getSingleOrNull();

  /// Sends [owner]'s waiting preference patch now, off the reconnect
  /// path: for a caller with reason to think the server answers while
  /// the socket is down. A refusal is settled as a flush settles one;
  /// any other failure is thrown, the patch still waiting.
  Future<void> sendPrefs(String owner) => _serialized(
    () => madeFor(owner, () async {
      final row = await _prefsRow(owner);
      if (row != null) await _flushPrefs(row);
    }),
  );

  static Map<String, Object?>? _payloadOf(String? payload) {
    if (payload == null) return null;
    try {
      final decoded = jsonDecode(payload);
      return decoded is Map ? decoded.cast<String, Object?>() : null;
    } on FormatException {
      return null;
    }
  }

  /// A preference entry, one per account, keyed by the account's id.
  static const _prefsKind = 'prefs';

  /// Bookmark writes, keyed by the book; never coalesced.
  static const _bookmarkCreate = 'bookmark-create';
  static const _bookmarkDelete = 'bookmark-delete';

  // --- bookmarks -------------------------------------------------------------

  /// [owner]'s bookmarks in [bookPid] as this device holds them, in
  /// timeline order.
  Future<List<LocalBookmark>> localBookmarks(
    String bookPid, {
    required String owner,
  }) async {
    final rows =
        await (db.select(db.mirrorBookmarks)
              ..where((t) => t.bookPid.equals(bookPid) & t.owner.equals(owner))
              ..orderBy([
                (t) => OrderingTerm.asc(t.positionMs),
                (t) => OrderingTerm.asc(t.id),
              ]))
            .get();
    return [
      for (final r in rows)
        LocalBookmark(
          Bookmark(
            id: r.id,
            positionMs: r.positionMs,
            note: r.note,
            createdAt: r.createdAt,
          ),
          sync: BookmarkSync.values.byName(r.syncState),
          refusal: r.syncState == BookmarkSync.refused.name
              ? WaxDeckApiException(
                  code: r.refusalCode ?? 'unknown',
                  message: r.refusal ?? '',
                )
              : null,
        ),
    ];
  }

  /// Mirrors [marks] as [owner]'s whole list for [bookPid] on the server:
  /// synced marks are replaced, those not yet sent or refused stay, and a
  /// mark whose delete waits is not brought back. Says so only on a change.
  Future<void> storeBookmarks(
    String bookPid,
    List<Bookmark> marks, {
    required String owner,
  }) async {
    var changed = false;
    await _outboxWrite(
      () => db.transaction(() async {
        final deleting = {
          for (final w in await _bookmarkWrites(_bookmarkDelete, bookPid))
            if (w.row.owner == owner) w.payload?['id'],
        };
        Expression<bool> synced(MirrorBookmarks t) =>
            t.bookPid.equals(bookPid) &
            t.owner.equals(owner) &
            t.syncState.equals(BookmarkSync.synced.name);
        final next = [
          for (final m in marks)
            if (!deleting.contains(m.id)) m,
        ];
        final held = await (db.select(db.mirrorBookmarks)..where(synced)).get();
        String key(String id, int positionMs, String? note) =>
            '$id|$positionMs|${note ?? ''}';
        final before = {for (final r in held) key(r.id, r.positionMs, r.note)};
        final after = {for (final m in next) key(m.id, m.positionMs, m.note)};
        if (before.length == after.length && before.containsAll(after)) return;
        changed = true;
        await (db.delete(db.mirrorBookmarks)..where(synced)).go();
        await db.batch(
          (b) => b.insertAllOnConflictUpdate(db.mirrorBookmarks, [
            for (final m in next)
              _bookmarkRow(bookPid, m, owner, BookmarkSync.synced),
          ]),
        );
      }),
    );
    if (changed) _announceBookmarks(bookPid);
  }

  /// Mirrors [bookPid]'s marks now, for a book this device just fetched
  /// for offline listening: its later changes arrive as bookmarks events.
  Future<void> fillBookmarks(String bookPid) async {
    final owner = account;
    if (owner == null) return;
    await _serialized(() => _fillBookmarks([bookPid], owner));
  }

  /// Reads and mirrors [owner]'s marks in [books], a few at a time. A book
  /// the server refuses has none to hold; any other failure is thrown.
  Future<void> _fillBookmarks(List<String> books, String owner) async {
    for (var i = 0; i < books.length; i += 8) {
      final batch = books.sublist(i, math.min(i + 8, books.length));
      final lists = await Future.wait([
        for (final pid in batch) _bookmarksOrNone(pid),
      ]);
      for (final (j, marks) in lists.indexed) {
        if (marks != null) await storeBookmarks(batch[j], marks, owner: owner);
      }
    }
  }

  Future<List<Bookmark>?> _bookmarksOrNone(String bookPid) async {
    try {
      return await repository.listBookmarks(bookPid);
    } on WaxDeckApiException catch (e) {
      if (_permanent(e) || e.code == 'forbidden') return null;
      rethrow;
    }
  }

  /// Holds [owner]'s [mark] as not yet sent and queues its create under
  /// the id the client minted; [sendBookmarks] sends it.
  Future<void> queueBookmarkCreate(
    String bookPid,
    Bookmark mark, {
    required String owner,
  }) async {
    await _outboxWrite(
      () => db.transaction(() async {
        await db
            .into(db.mirrorBookmarks)
            .insertOnConflictUpdate(
              _bookmarkRow(bookPid, mark, owner, BookmarkSync.pending),
            );
        await _queueBookmarkWrite(_bookmarkCreate, bookPid, owner, {
          'id': mark.id,
          'positionMs': mark.positionMs,
          'note': ?mark.note,
        });
      }),
    );
    _announceBookmarks(bookPid);
  }

  /// Removes [owner]'s mark [id], taking any create of it still waiting.
  /// A refused one is only forgotten; any other is queued for deletion too,
  /// since its create may be out, or have landed.
  Future<void> queueBookmarkDelete(
    String bookPid,
    String id, {
    required String owner,
  }) async {
    await _outboxWrite(
      () => db.transaction(() async {
        final mine =
            db.mirrorBookmarks.id.equals(id) &
            db.mirrorBookmarks.owner.equals(owner);
        final row = await (db.select(
          db.mirrorBookmarks,
        )..where((_) => mine)).getSingleOrNull();
        await (db.delete(db.mirrorBookmarks)..where((_) => mine)).go();
        for (final w in await _bookmarkWrites(_bookmarkCreate, bookPid)) {
          if (w.payload?['id'] == id && w.row.owner == owner) {
            await (db.delete(
              db.outboxMutations,
            )..where((t) => t.id.equals(w.row.id))).go();
          }
        }
        if (row?.syncState == BookmarkSync.refused.name) return;
        await _queueBookmarkWrite(_bookmarkDelete, bookPid, owner, {'id': id});
      }),
    );
    _announceBookmarks(bookPid);
  }

  /// Sends [bookPid]'s waiting bookmark writes now, whether or not the
  /// socket is up. Refusals settle as a flush settles them; any other
  /// failure is thrown, the writes still waiting.
  Future<void> sendBookmarks(String bookPid) => _serialized(() async {
    final owner = account;
    if (owner == null) return;
    await madeFor(owner, () => _sendBookmarksOf(bookPid, owner));
  });

  Future<void> _sendBookmarksOf(String bookPid, String owner) async {
    final waiting =
        await (db.select(db.outboxMutations)
              ..where(
                (t) =>
                    t.pid.equals(bookPid) &
                    t.kind.isIn([_bookmarkCreate, _bookmarkDelete]) &
                    t.owner.equals(owner),
              )
              ..orderBy([(t) => OrderingTerm.asc(t.id)]))
            .get();
    try {
      for (final m in waiting) {
        await _sendBookmarkWrite(m);
      }
    } on WaxDeckApiException catch (e) {
      _handleApiFailure(e);
      rethrow;
    }
  }

  Future<void> _queueBookmarkWrite(
    String kind,
    String bookPid,
    String owner,
    Map<String, Object?> write,
  ) => db
      .into(db.outboxMutations)
      .insert(
        OutboxMutationsCompanion.insert(
          kind: kind,
          pid: bookPid,
          owner: Value(owner),
          payload: Value(jsonEncode(write)),
          recordedAt: DateTime.now(),
        ),
      );

  /// The waiting bookmark writes of [kind] for [bookPid], decoded.
  Future<List<({OutboxMutation row, Map<String, Object?>? payload})>>
  _bookmarkWrites(String kind, String bookPid) async => [
    for (final row in await (db.select(
      db.outboxMutations,
    )..where((t) => t.kind.equals(kind) & t.pid.equals(bookPid))).get())
      (row: row, payload: _payloadOf(row.payload)),
  ];

  MirrorBookmarksCompanion _bookmarkRow(
    String bookPid,
    Bookmark mark,
    String owner,
    BookmarkSync sync,
  ) => MirrorBookmarksCompanion.insert(
    id: mark.id,
    owner: owner,
    bookPid: bookPid,
    positionMs: mark.positionMs,
    note: Value(mark.note),
    createdAt: mark.createdAt,
    syncState: sync.name,
  );

  void _announceBookmarks(String bookPid) {
    if (!_bookmarksChanged.isClosed) _bookmarksChanged.add(bookPid);
  }

  /// Sends one waiting bookmark write; one that no longer reads is dropped.
  Future<void> _sendBookmarkWrite(OutboxMutation m) async {
    final write = _payloadOf(m.payload);
    if (write == null) {
      await (db.delete(
        db.outboxMutations,
      )..where((t) => t.id.equals(m.id))).go();
      return;
    }
    await _flushBookmark(m, write);
  }

  /// Sends one waiting bookmark write. A refused create keeps what the
  /// listener wrote, marked refused with the server's sentence, unless it
  /// was removed on another device; any other failure is thrown.
  Future<void> _flushBookmark(
    OutboxMutation m,
    Map<String, Object?> write,
  ) async {
    final id = write['id'] as String? ?? '';
    final owner = m.owner ?? '';
    try {
      if (m.kind == _bookmarkCreate) {
        final stored = await repository.createBookmark(
          m.pid,
          (write['positionMs'] as num?)?.toInt() ?? 0,
          note: write['note'] as String?,
          id: id,
        );
        await _settleBookmark(stored, owner);
      } else {
        await repository.deleteBookmark(m.pid, id);
      }
    } on WaxDeckApiException catch (e) {
      if (!_permanent(e) && e.code != 'conflict') rethrow;
      if (m.kind == _bookmarkCreate) {
        final mark =
            db.mirrorBookmarks.id.equals(id) &
            db.mirrorBookmarks.owner.equals(owner);
        if (e.params?['reason'] == 'removed') {
          await (db.delete(db.mirrorBookmarks)..where((_) => mark)).go();
        } else {
          await (db.update(db.mirrorBookmarks)..where((_) => mark)).write(
            MirrorBookmarksCompanion(
              syncState: Value(BookmarkSync.refused.name),
              refusal: Value(e.message),
              refusalCode: Value(e.code),
            ),
          );
        }
      }
    }
    await (db.delete(db.outboxMutations)..where((t) => t.id.equals(m.id))).go();
    _announceBookmarks(m.pid);
  }

  /// Marks a landed create synced. One removed while it was out has no
  /// row left to settle; its removal was queued with it.
  Future<void> _settleBookmark(Bookmark stored, String owner) =>
      (db.update(
        db.mirrorBookmarks,
      )..where((t) => t.id.equals(stored.id) & t.owner.equals(owner))).write(
        MirrorBookmarksCompanion(
          positionMs: Value(stored.positionMs),
          note: Value(stored.note),
          createdAt: Value(stored.createdAt),
          syncState: Value(BookmarkSync.synced.name),
        ),
      );

  /// Queues a finished listen session for [owner], [account] by default;
  /// the session id is the idempotency key, so a duplicate flush can never
  /// double-count.
  Future<void> queueListen(ListenSession session, {String? owner}) =>
      _outboxWrite(() async {
        await db
            .into(db.outboxListens)
            .insert(
              OutboxListensCompanion.insert(
                sessionId: session.sessionId,
                pid: session.pid,
                startedAt: session.startedAt,
                msPlayed: session.msPlayed,
                finished: Value(session.finished),
                client: Value(session.client ?? ''),
                skippedMs: Value(session.skippedMs),
                owner: Value(owner ?? account),
              ),
              mode: InsertMode.insertOrIgnore,
            );
      });

  /// Replays the queues in recorded order. Mutations carry their
  /// recorded times; the server reconciles per medium and the winning
  /// state comes back through [pullServer]. Entries are deleted only
  /// after their replay succeeds, so a crash mid-flush retries safely.
  ///
  /// Made for the account it began for, which is whose rows it sends: what
  /// is left of it once the client holds another is refused unsent, and
  /// waits for its own account.
  Future<void> flushOutbox() {
    final flushing = account;
    return madeFor(flushing, () => _flushOutboxFor(flushing));
  }

  Future<void> _flushOutboxFor(String? flushing) async {
    final mutations = await (db.select(
      db.outboxMutations,
    )..orderBy([(t) => OrderingTerm.asc(t.id)])).get();
    for (final m in mutations) {
      // What an account queued waits for it; see [account].
      if (m.owner != null && m.owner != flushing) continue;
      if (m.kind == _prefsKind) {
        if (m.pid == flushing) await _flushPrefs(m);
        continue;
      }
      if (m.kind == _bookmarkCreate || m.kind == _bookmarkDelete) {
        await _sendBookmarkWrite(m);
        continue;
      }
      try {
        switch (m.kind) {
          case 'position':
            await repository.putPlayState(
              m.pid,
              m.positionMs ?? 0,
              recordedAt: m.recordedAt,
            );
          case 'star':
            await repository.setStar(
              m.pid,
              m.starred ?? false,
              recordedAt: m.recordedAt,
            );
          case 'rating':
            await repository.setRating(
              m.pid,
              m.rating,
              recordedAt: m.recordedAt,
            );
          case 'entity-star':
            await repository.setEntityStar(
              m.pid,
              m.starred ?? false,
              recordedAt: m.recordedAt,
            );
          case 'entity-rating':
            await repository.setEntityRating(
              m.pid,
              m.rating,
              recordedAt: m.recordedAt,
            );
        }
      } on WaxDeckApiException catch (e) {
        if (!_permanent(e)) rethrow;
        // The item is gone or the write is invalid forever; keeping the
        // entry would wedge the queue.
      }
      await (db.delete(
        db.outboxMutations,
      )..where((t) => t.id.equals(m.id))).go();
    }

    final listens = await (db.select(
      db.outboxListens,
    )..where((t) => _heldBy(t.owner, flushing))).get();
    if (listens.isNotEmpty) {
      for (var i = 0; i < listens.length; i += 500) {
        final batch = listens.sublist(i, math.min(i + 500, listens.length));
        await repository.reportListens([
          for (final l in batch)
            ListenSession(
              sessionId: l.sessionId,
              pid: l.pid,
              startedAt: l.startedAt,
              msPlayed: l.msPlayed,
              skippedMs: l.skippedMs,
              finished: l.finished,
              client: l.client.isEmpty ? null : l.client,
            ),
        ]);
        for (final l in batch) {
          await (db.delete(
            db.outboxListens,
          )..where((t) => t.sessionId.equals(l.sessionId))).go();
        }
      }
    }
  }

  /// Sends one waiting preference patch and settles it. A refusal, or a
  /// patch that no longer reads, drops it and is reported; any other
  /// failure is thrown, the patch still waiting.
  Future<void> _flushPrefs(OutboxMutation m) async {
    final sent = _payloadOf(m.payload);
    Prefs? stored;
    if (sent != null) {
      try {
        stored = await _sendPrefs(sent);
      } on WaxDeckApiException catch (e) {
        if (!_permanent(e)) rethrow;
      }
    }
    final waiting = await _settlePrefs(m, sent);
    if (stored == null) {
      if (!_prefsRefused.isClosed) {
        _prefsRefused.add((owner: m.pid, patch: sent ?? const {}));
      }
    } else if (!_prefsFlushed.isClosed) {
      _prefsFlushed.add((owner: m.pid, stored: stored, waiting: waiting));
    }
  }

  /// Sends one queued preference patch over the document as it stands,
  /// answering what the server stored. Null when the patch no longer
  /// makes a document (written by a build that spelled a field some
  /// other way), which is as final as a refusal.
  Future<Prefs?> _sendPrefs(Map<String, Object?> patch) async {
    final current = await repository.getPrefs();
    final Prefs next;
    try {
      next = applyPrefsPatch(current, patch);
    } on Object {
      return null;
    }
    return repository.putPrefs(next);
  }

  /// Takes what [m] carried out of the waiting entry, landed or refused,
  /// answering what still waits.
  ///
  /// By value, not by row: a change merged in while [m] was out replaced
  /// its row, and what is left of the merge (the fields [sent] does not
  /// name, or names at an older value) still waits.
  Future<Map<String, Object?>?> _settlePrefs(
    OutboxMutation m,
    Map<String, Object?>? sent,
  ) => db.transaction(() async {
    if (sent == null) {
      await (db.delete(
        db.outboxMutations,
      )..where((t) => t.id.equals(m.id))).go();
      return pendingPrefsPatch(m.pid);
    }
    final waiting = await pendingPrefsPatch(m.pid);
    await _coalesce(_prefsKind, m.pid, m.pid);
    if (waiting == null) return null;
    final left = unsettledPrefsPatch(waiting, sent);
    if (left.isEmpty) return null;
    await db
        .into(db.outboxMutations)
        .insert(
          OutboxMutationsCompanion.insert(
            kind: _prefsKind,
            pid: m.pid,
            owner: Value(m.pid),
            payload: Value(jsonEncode(left)),
            recordedAt: DateTime.now(),
          ),
        );
    return left;
  });

  bool _permanent(WaxDeckApiException e) {
    return e.code == 'not-found' || e.code == 'invalid-request';
  }

  /// A pass, which reads everything again: what was said up to [acted],
  /// when known, has been acted on, for [owner], the account the pass
  /// began for. One begun for an account since gone moves no position.
  void _reportCatalogChange({String? acted, required String? owner}) {
    if (acted != null && owner == account) _acted(acted);
    _catalogChanged.add(null);
  }

  void _handleApiFailure(WaxDeckApiException e) {
    // Work made for an account the client no longer holds, refused unsent:
    // the link is the next account's and is fine.
    if (e is AccountNotHeldException) return;
    // The server words every 401 of its own so; one in no words of its own
    // is something in front of it, and as transient as any other failure.
    if (e.code == 'unauthenticated') {
      onAuthExpired?.call();
      stop();
      return;
    }
    // Transient: drop to offline; the reconnect loop retries. Said here,
    // since closing the channel cancels its own done callback.
    final channel = _channel;
    if (channel == null) return;
    unawaited(channel.close());
    _down(inDoubt: false);
  }

  MirrorItemsCompanion _itemRow(ItemSummary item) {
    return MirrorItemsCompanion.insert(
      pid: item.pid,
      ulid: ulidOf(item.pid),
      mediaType: item.mediaType.wireName,
      title: item.title,
      artist: Value(item.artist),
      album: Value(item.album),
      durationMs: item.durationMs,
      sortKey: item.titleOrderKey,
      artistPid: Value(item.artistPid),
      albumPid: Value(item.albumPid),
      showPid: Value(item.showPid),
      spanStartMs: Value(item.spanStartMs),
      spanEndMs: Value(item.spanEndMs),
    );
  }

  /// Has every download play the stretch of its file its item now plays, by
  /// the mirror's rows: a track trimmed, or whose cue sheet was corrected,
  /// since it was downloaded. The bytes are the whole file's either way.
  Future<void> _spansFromMirror() => db.customUpdate(
    'UPDATE download_records SET span_start_ms = m.span_start_ms, '
    'span_end_ms = m.span_end_ms FROM mirror_items AS m '
    'WHERE m.pid = download_records.pid '
    'AND (download_records.span_start_ms IS NOT m.span_start_ms '
    'OR download_records.span_end_ms IS NOT m.span_end_ms)',
    updates: {db.downloadRecords},
  );

  /// Has the downloads of [pid] play [startMs] to [endMs] of their file, the
  /// stretch just given to it on this device, ahead of the sync that brings
  /// it. Its row takes it too, or the next sync would put the old one back.
  Future<void> playStretch(
    String pid, {
    required int? startMs,
    required int? endMs,
  }) => db.transaction(() async {
    final (start, end) = (Value(startMs), Value(endMs));
    await (db.update(db.mirrorItems)..where((t) => t.pid.equals(pid))).write(
      MirrorItemsCompanion(spanStartMs: start, spanEndMs: end),
    );
    await (db.update(db.downloadRecords)..where((t) => t.pid.equals(pid)))
        .write(DownloadRecordsCompanion(spanStartMs: start, spanEndMs: end));
  });

  /// Every pid the device holds a download for.
  Future<List<String>> _downloadedPids() =>
      (db.selectOnly(db.downloadRecords, distinct: true)
            ..addColumns([db.downloadRecords.pid]))
          .map((r) => r.read(db.downloadRecords.pid)!)
          .get();

  /// Every pid the device holds a download from this engine's server for.
  Future<List<String>> _downloadedHere() =>
      (db.selectOnly(db.downloadRecords, distinct: true)
            ..addColumns([db.downloadRecords.pid])
            ..where(db.downloadRecords.server.equals(repository.baseUrl)))
          .map((r) => r.read(db.downloadRecords.pid)!)
          .get();

  /// The pids the device holds downloads under, by ULID, for [ulids] or
  /// for every ULID when null. A download outlives its mirror row (an item
  /// out of this account's sight keeps its bytes for its return), so these
  /// name an item's pid where the mirror no longer can.
  Future<Map<String, Set<String>>> _heldUnder([List<String>? ulids]) async {
    if (ulids != null && ulids.isEmpty) return {};
    final wanted = ulids?.toSet();
    final held = <String, Set<String>>{};
    for (final pid in await _downloadedPids()) {
      final ulid = ulidOf(pid);
      if (wanted == null || wanted.contains(ulid)) {
        (held[ulid] ??= <String>{}).add(pid);
      }
    }
    return held;
  }

  /// The pid the mirror holds under each of [ulids], or under every
  /// ULID when null, keyed by ULID.
  Future<Map<String, String>> _mirroredPids([List<String>? ulids]) async {
    if (ulids != null && ulids.isEmpty) return {};
    final t = db.mirrorItems;
    final query = db.selectOnly(t)..addColumns([t.ulid, t.pid]);
    if (ulids != null) query.where(t.ulid.isIn(ulids));
    return {
      for (final row in await query.get()) row.read(t.ulid)!: row.read(t.pid)!,
    };
  }

  /// Moves the device's own rows for an item from [from] to [to], its
  /// pid after a kind change: the mirrored play state, the queue's
  /// entries, and a download (which plays offline by pid) with the
  /// artwork pinned for it. A row the new pid already holds is kept, and
  /// the old one with it.
  ///
  /// A download moves only when it is certainly all of the item: one
  /// file on disk onto a pid holding none, for a [track] (one file by
  /// kind) or where the server listed that file and no other as the item
  /// under [to] ([sole] is its essence, from [_soleFileOf]): a book's
  /// summary does not say how many parts it has, so one file may be the
  /// first of several. A transfer still under way is the download
  /// manager's under [from]. Any other download stays, its pin with it,
  /// and this answers true for the caller to publish [from] on
  /// [itemsRemoved] once the write lands, so the downloads store stops
  /// what still moves and reclaims the files and the cover together.
  ///
  /// The play state and the queue's entries go where the download goes:
  /// with it, or alone where the device holds none. Left with a download
  /// that is to be reclaimed, they play its bytes, online or not (a
  /// stream, where one is wanted, answered for either prefix of a track or
  /// a book), and follow the item once its free settles ([settleFree]).
  Future<bool> _rekey(
    String from,
    String to, {
    required bool track,
    String? sole,
  }) async {
    SimpleSelectStatement<$DownloadRecordsTable, DownloadRecord> filesOf(
      String pid,
    ) => db.select(db.downloadRecords)..where((t) => t.pid.equals(pid));
    final files = await filesOf(from).get();
    final moves =
        files.isEmpty ||
        (files.length == 1 &&
            files.single.state == 'complete' &&
            (track || files.single.essenceHash == sole) &&
            await (filesOf(to)..limit(1)).getSingleOrNull() == null);
    if (moves) await _move(from, to, download: true);
    return !moves;
  }

  /// Moves [from]'s play state and queue entries to [to], and with
  /// [download] its download and pinned covers too. A row [to] already
  /// holds is kept, and [from]'s with it.
  Future<void> _move(String from, String to, {bool download = false}) async {
    final pids = [Variable.withString(to), Variable.withString(from)];
    // Named for the watchers: a raw statement tells drift's streams
    // nothing of what it touched otherwise.
    for (final (table, name) in <(TableInfo<Table, Object?>, String)>[
      if (download) (db.downloadRecords, 'download_records'),
      (db.mirrorPlayStates, 'mirror_play_states'),
      if (download) (db.artworkPins, 'artwork_pins'),
    ]) {
      await db.customUpdate(
        'UPDATE OR IGNORE $name SET pid = ? WHERE pid = ?',
        variables: pids,
        updates: {table},
      );
    }
    await db.customUpdate(
      'UPDATE queue_entries SET pid = ? WHERE pid = ?',
      variables: pids,
      updates: {db.queueEntries},
    );
  }

  /// [_soleFileOf] for each download the device holds whose item [rows]
  /// list under a new pid, as anything but a track, keyed by the old pid.
  Future<Map<String, _Sole>> _soleFiles(
    Map<String, MirrorItemsCompanion> rows,
  ) async {
    final checks = <String, _Sole>{};
    for (final pid in await _downloadedPids()) {
      final row = rows[ulidOf(pid)];
      if (row == null ||
          row.pid.value == pid ||
          row.mediaType.value == MediaType.music.wireName) {
        continue;
      }
      checks[pid] = await _soleFileOf(pid, row.pid.value);
    }
    return checks;
  }

  /// What the server's download-info for [to], its item's pid after a kind
  /// change, says of the one finished file [from] holds: its essence when
  /// that file is listed and no other, which makes it all of the item. No
  /// essence when [from] holds anything else, when [to] holds a download
  /// already, or when the server lists more or other audio or refuses to
  /// say. A server that cannot answer leaves it unanswered, for the kind
  /// change to wait on rather than the sync; a lapsed session throws, as a
  /// page read does.
  Future<_Sole> _soleFileOf(String from, String to) async {
    const none = (answered: true, essence: null);
    final files = await (db.select(
      db.downloadRecords,
    )..where((t) => t.pid.equals(from))).get();
    if (files.length != 1 || files.single.state != 'complete') return none;
    final held = files.single;
    final taken =
        await (db.select(db.downloadRecords)
              ..where((t) => t.pid.equals(to))
              ..limit(1))
            .getSingleOrNull();
    if (taken != null) return none;
    _kindsAsked.add(from);
    final DownloadInfo info;
    try {
      info = await repository.getDownloadInfo(to);
    } on WaxDeckApiException catch (e) {
      if (e.code == 'unauthenticated') rethrow;
      return e.isRefusal ? none : (answered: false, essence: null);
    }
    final file = info.files.singleOrNull;
    return file != null && file.essenceHash == held.essenceHash
        ? (answered: true, essence: held.essenceHash)
        : none;
  }
}
