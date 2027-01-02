import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:drift/drift.dart' hide isNull;
import 'package:drift/native.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

/// A scripted server: serves canned sync pages, records replayed
/// mutations, and can fail transiently to exercise crash-safe flushing.
class ScriptedRepository implements WaxDeckRepository {
  @override
  String? authToken;

  @override
  String baseUrl = 'http://server.test';

  final catalogPages = <CatalogSyncPage>[];
  final serverPages = <ServerSyncPage>[];
  int catalogCalls = 0;
  bool resetCatalogOnce = false;

  /// Thrown by every catalog walk while set: a failure that is not the
  /// server's answer.
  Object? catalogFault;

  /// With [catalogFault] set, the only catalog read (counting from 1 over
  /// [catalogAsks]) that fails; every read when null.
  int? catalogFaultOnCall;

  /// Every catalog read asked, failed ones included.
  int catalogAsks = 0;

  final replayed = <String>[];
  final reportedSessions = <String>{};

  /// What each reported session claimed it saved, so a replay from the
  /// outbox can be checked for carrying the field at all.
  final reportedSkippedMs = <String, int?>{};
  int duplicateListens = 0;
  int failNextMutations = 0;

  /// What each of [failNextMutations] fails with.
  WaxDeckApiException mutationFailure = const WaxDeckApiException(
    code: 'internal',
    message: 'transient',
    statusCode: 500,
  );

  ItemSummary item(
    String pid,
    String title, {
    MediaType mediaType = MediaType.music,
    String? sortKey,
    (int, int)? span,
  }) => ItemSummary(
    pid: pid,
    mediaType: mediaType,
    title: title,
    durationMs: span == null ? 1000 : span.$2 - span.$1,
    sortKey: sortKey,
    spanStartMs: span?.$1,
    spanEndMs: span?.$2,
  );

  /// When set, a catalog read answers only once this completes.
  Completer<void>? catalogGate;

  @override
  Future<CatalogSyncPage> syncCatalog({
    String? since,
    String? cursor,
    int? limit,
  }) async {
    catalogAsks++;
    if (catalogFault case final fault?
        when catalogFaultOnCall == null || catalogFaultOnCall == catalogAsks) {
      throw fault;
    }
    await catalogGate?.future;
    if (since != null && resetCatalogOnce) {
      resetCatalogOnce = false;
      throw const WaxDeckApiException(
        code: 'sync-reset',
        message: 'reset',
        statusCode: 410,
      );
    }
    catalogCalls++;
    if (catalogPages.isEmpty) {
      return const CatalogSyncPage(nextSince: 'cur-0');
    }
    return catalogPages.removeAt(0);
  }

  /// The pids the server can never put back, of those it is asked about,
  /// and every question it has had. [removedError] answers instead while
  /// set.
  final removedForGood = <String>{};
  final removedAsked = <List<String>>[];
  Object? removedError;

  /// With [removedError] set, the only question (counting from 1) it
  /// fails; every question when null.
  int? removedErrorOnCall;

  /// Pids named whether or not they were asked about: a server gone wrong.
  final removedUnasked = <String>[];

  @override
  Future<List<String>> syncCatalogRemoved(List<String> pids) async {
    removedAsked.add([...pids]);
    final failing = removedErrorOnCall;
    if (removedError case final error?
        when failing == null || failing == removedAsked.length) {
      throw error;
    }
    return [
      for (final pid in pids)
        if (removedForGood.contains(pid)) pid,
      ...removedUnasked,
    ];
  }

  /// Each pid's download-info, which a pid without one answers not-found;
  /// every pid it was asked for. [downloadInfoError] answers instead while
  /// set.
  final downloadInfos = <String, DownloadInfo>{};
  final downloadInfoAsked = <String>[];
  WaxDeckApiException? downloadInfoError;

  /// Serves [pid] as one file per entry of [essences], in order.
  void serveFiles(String pid, List<String> essences) =>
      downloadInfos[pid] = DownloadInfo(
        pid: pid,
        files: [
          for (final (i, essence) in essences.indexed)
            DownloadFileInfo(
              url: '/media/download?pid=$pid&f=$i',
              mimeType: 'audio/mpeg',
              sizeBytes: 1024,
              fileName: '$pid-$i.mp3',
              essenceHash: essence,
              etag: 'x',
            ),
        ],
        expiresAt: DateTime.utc(2030),
      );

  @override
  Future<DownloadInfo> getDownloadInfo(String pid, {int? maxKbps}) async {
    downloadInfoAsked.add(pid);
    if (downloadInfoError case final error?) throw error;
    final info = downloadInfos[pid];
    if (info == null) {
      throw const WaxDeckApiException(
        code: 'not-found',
        message: 'no item',
        statusCode: 404,
      );
    }
    return info;
  }

  /// The cursor each server walk was asked from; null mints a fresh one.
  final serverSinces = <String?>[];

  /// Answers the next walk from a cursor with a sync-reset.
  bool resetServerOnce = false;

  /// Holds every mint (a walk from no cursor) until completed, when set.
  Completer<void>? mintGate;

  @override
  Future<ServerSyncPage> syncServer({String? since, int? limit}) async {
    serverSinces.add(since);
    if (since == null) await mintGate?.future;
    if (since != null && resetServerOnce) {
      resetServerOnce = false;
      throw const WaxDeckApiException(
        code: 'sync-reset',
        message: 'reset',
        statusCode: 410,
      );
    }
    if (serverPages.isEmpty) {
      return const ServerSyncPage(userId: 'us-1', nextSince: 'scur-0');
    }
    return serverPages.removeAt(0);
  }

  @override
  Future<void> putPlayState(
    String pid,
    int positionMs, {
    DateTime? recordedAt,
  }) async {
    _maybeFail();
    replayed.add('position:$pid:$positionMs:${recordedAt != null}');
  }

  @override
  Future<PlayState> setStar(
    String pid,
    bool starred, {
    DateTime? recordedAt,
  }) async {
    _maybeFail();
    replayed.add('star:$pid:$starred:${recordedAt != null}');
    return PlayState(
      pid: pid,
      positionMs: 0,
      played: false,
      finished: false,
      playCount: 0,
      starred: starred,
    );
  }

  @override
  Future<PlayState> setRating(
    String pid,
    int? rating, {
    DateTime? recordedAt,
  }) async {
    _maybeFail();
    if (pid == 'tr-GONE') {
      throw const WaxDeckApiException(
        code: 'not-found',
        message: 'gone',
        statusCode: 404,
      );
    }
    replayed.add('rating:$pid:$rating:${recordedAt != null}');
    return PlayState(
      pid: pid,
      positionMs: 0,
      played: false,
      finished: false,
      playCount: 0,
      starred: false,
      rating: rating,
    );
  }

  @override
  Future<ListenOutcome> reportListens(List<ListenSession> sessions) async {
    var accepted = 0;
    for (final s in sessions) {
      reportedSkippedMs[s.sessionId] = s.skippedMs;
      if (!reportedSessions.add(s.sessionId)) {
        duplicateListens++;
      } else {
        accepted++;
      }
    }
    return ListenOutcome(accepted: accepted, duplicates: 0);
  }

  @override
  Future<List<PlayState>> listPlayStates(List<String> pids) async => const [];

  /// The account's preference document as the server holds it.
  Prefs prefs = const Prefs();

  /// Every preference document written, in order.
  final prefsWrites = <Prefs>[];

  /// Thrown by every preference write while set.
  WaxDeckApiException? prefsWriteError;

  /// Holds every preference read until completed, when set.
  Completer<void>? prefsReadGate;

  @override
  Future<Prefs> getPrefs() async {
    await prefsReadGate?.future;
    return prefs;
  }

  @override
  Future<Prefs> putPrefs(Prefs next) async {
    final error = prefsWriteError;
    if (error != null) throw error;
    prefsWrites.add(next);
    return prefs = next;
  }

  /// Bookmarks the server holds, per book, as creates and deletes left
  /// them; and every create and delete sent, in order.
  final bookmarks = <String, List<Bookmark>>{};
  final bookmarkCalls = <String>[];

  /// Thrown by the next bookmark write while set.
  WaxDeckApiException? bookmarkError;

  /// Holds every bookmark create until completed, when set.
  Completer<void>? bookmarkGate;

  /// What reading one book's marks throws, per book.
  final listBookmarksErrors = <String, WaxDeckApiException>{};

  @override
  Future<List<Bookmark>> listBookmarks(String pid) async {
    bookmarkCalls.add('list:$pid');
    if (listBookmarksErrors[pid] case final error?) throw error;
    return [...?bookmarks[pid]];
  }

  @override
  Future<Bookmark> createBookmark(
    String pid,
    int positionMs, {
    String? note,
    String? id,
  }) async {
    bookmarkCalls.add('create:$pid:$id:$positionMs');
    await bookmarkGate?.future;
    final error = bookmarkError;
    if (error != null) throw error;
    final mark = Bookmark(
      id: id ?? 'bm-SERVER',
      positionMs: positionMs,
      note: note,
      createdAt: DateTime.utc(2026, 9, 27),
    );
    (bookmarks[pid] ??= []).add(mark);
    return mark;
  }

  @override
  Future<void> deleteBookmark(String pid, String bookmarkId) async {
    bookmarkCalls.add('delete:$pid:$bookmarkId');
    final error = bookmarkError;
    if (error != null) throw error;
    bookmarks[pid]?.removeWhere((m) => m.id == bookmarkId);
  }

  void _maybeFail() {
    if (failNextMutations > 0) {
      failNextMutations--;
      throw mutationFailure;
    }
  }

  @override
  dynamic noSuchMethod(Invocation invocation) =>
      throw UnimplementedError('${invocation.memberName}');
}

/// A channel factory whose connections never come up: the engine under
/// test is driven directly, not over a socket.
EventsChannelFactory neverConnects() {
  return ({required onFrame, required onDone, required subscribe}) {
    return EventsChannel(
      url: 'ws://unused',
      authToken: null,
      onFrame: onFrame,
      onDone: onDone,
      subscribe: subscribe,
    );
  };
}

/// Same, but hands the frame sink back so a test can deliver one: the
/// engine's frame routing is otherwise reachable only over a socket.
EventsChannelFactory capturingFrames(
  void Function(void Function(String)) sink,
) {
  return ({required onFrame, required onDone, required subscribe}) {
    sink(onFrame);
    return EventsChannel(
      url: 'ws://unused',
      authToken: null,
      onFrame: onFrame,
      onDone: onDone,
      subscribe: subscribe,
    );
  };
}

/// The account the preference tests queue for.
const _owner = 'us-1';

/// A channel factory whose connections come up at once and carry
/// nothing: the engine is online, with no server frames to drive it.
EventsChannelFactory _connects() {
  return ({required onFrame, required onDone, required subscribe}) =>
      _QuietChannel(onFrame: onFrame, onDone: onDone, subscribe: subscribe);
}

class _QuietChannel extends EventsChannel {
  _QuietChannel({
    required super.onFrame,
    required super.onDone,
    required super.subscribe,
  }) : super(url: 'ws://unused', authToken: null);

  @override
  Future<void> connect() async {}

  @override
  Future<void> close() async {}
}

/// A socket that comes up while its [_Link] can be reached and goes down
/// when the test says so, closed with the code it names.
class _LinkedChannel extends EventsChannel {
  _LinkedChannel(
    this.link, {
    required super.onFrame,
    required super.onDone,
    required super.subscribe,
  }) : super(url: 'ws://linked', authToken: null);

  final _Link link;
  int? _code;
  bool _up = false;

  @override
  int? get closeCode => _code;

  @override
  Future<void> connect() async {
    await link.gate?.future;
    if (link.refusal case final refusal?) throw refusal;
    if (!link.reachable) throw Exception('unreachable');
    _up = true;
    final subscribed = jsonDecode(await subscribe()) as Map<String, Object?>;
    final topics = [
      if (subscribed['catalogSince'] != null) 'catalog',
      if (subscribed['serverSince'] != null) 'user',
    ];
    // Decided as the subscribe is read.
    var catalogAnswer = link.catalogAnswer;
    link.subscribed.add(subscribed['catalogSince'] as String?);
    if (subscribed['catalogSince'] case final String since) {
      link.presented.add(since);
      catalogAnswer = link.answerFor?.call(since) ?? catalogAnswer;
    }
    // Over the wire, so after the connect has resolved.
    if (topics.isEmpty || !link.answers) return;
    Timer.run(() {
      for (final topic in topics) {
        if (!_up) continue;
        onFrame(
          jsonEncode({
            'type': 'invalidate',
            'topic': topic,
            if (topic == 'catalog') ...catalogAnswer,
          }),
        );
      }
    });
  }

  @override
  bool send(String frame) => _up;

  @override
  Future<void> close() async {
    await link.closeGate?.future;
    _up = false;
  }

  void drop(int? code) {
    _code = code;
    _up = false;
    onDone();
  }
}

/// The network under an engine: each connect attempt opens a channel over
/// it. The server behind it answers a subscribe that presents a cursor as
/// WaxDeck's does, with an invalidation of each topic it presents one for.
class _Link {
  bool reachable = true;

  /// What each attempt fails with while set, as a server that answers the
  /// upgrade without taking it.
  Object? refusal;

  /// Holds each attempt until completed, when set.
  Completer<void>? gate;

  /// Holds each close until completed, when set.
  Completer<void>? closeGate;

  /// What the server says of the catalog in answer to a cursor, beside the
  /// frame's type and topic: nothing by default, the bare answer.
  Map<String, Object?> catalogAnswer = const {};

  /// When set, what the server says of the catalog in answer to the
  /// cursor presented, in place of [catalogAnswer].
  Map<String, Object?> Function(String presented)? answerFor;

  /// Every catalog cursor a subscribe presented, in order.
  final presented = <String>[];

  /// What each subscribe presented of the catalog, null for none.
  final subscribed = <String?>[];

  /// False drops each socket's answers on the way: the socket goes before
  /// they arrive.
  bool answers = true;

  final attempts = <_LinkedChannel>[];

  EventsChannelFactory get factory =>
      ({required onFrame, required onDone, required subscribe}) {
        final channel = _LinkedChannel(
          this,
          onFrame: onFrame,
          onDone: onDone,
          subscribe: subscribe,
        );
        attempts.add(channel);
        return channel;
      };
}

/// Counts what reaches the database, for what a sync costs rather than
/// what it leaves.
class _Counter extends QueryInterceptor {
  final selects = <String>[];
  final deletes = <String>[];
  var transactions = 0;

  void reset() {
    selects.clear();
    deletes.clear();
    transactions = 0;
  }

  @override
  TransactionExecutor beginTransaction(QueryExecutor parent) {
    transactions++;
    return super.beginTransaction(parent);
  }

  @override
  Future<List<Map<String, Object?>>> runSelect(
    QueryExecutor executor,
    String statement,
    List<Object?> args,
  ) {
    selects.add(statement);
    return super.runSelect(executor, statement, args);
  }

  @override
  Future<int> runDelete(
    QueryExecutor executor,
    String statement,
    List<Object?> args,
  ) {
    deletes.add(statement);
    return super.runDelete(executor, statement, args);
  }
}

/// Refuses the write of a pending free once armed, as a full disk does.
class _FailsFreeWrites extends QueryInterceptor {
  bool armed = false;

  @override
  Future<int> runInsert(
    QueryExecutor executor,
    String statement,
    List<Object?> args,
  ) {
    if (armed &&
        args.any((a) => a is String && a.startsWith('waxdeck.sync.free.'))) {
      throw StateError('the disk is full');
    }
    return super.runInsert(executor, statement, args);
  }
}

/// For a test whose scenario is a second mirror open beside the one its
/// group holds. Each is its own in-memory database, so drift's warning
/// about two databases sharing an executor does not apply here.
///
/// Only for that: a construction while the flag is set resets drift's
/// count of open databases, so the closes that follow leave it one short
/// and the check misses one overlap in every later test. The flag itself
/// is put back when the test ends.
void allowSecondMirror() {
  final before = driftRuntimeOptions.dontWarnAboutMultipleDatabases;
  driftRuntimeOptions.dontWarnAboutMultipleDatabases = true;
  addTearDown(
    () => driftRuntimeOptions.dontWarnAboutMultipleDatabases = before,
  );
}

void main() {
  late MirrorDatabase db;
  late ScriptedRepository repo;
  late SyncEngine engine;

  setUp(() {
    db = MirrorDatabase(DatabaseConnection(NativeDatabase.memory()));
    repo = ScriptedRepository();
    engine = SyncEngine(
      db: db,
      repository: repo,
      channelFactory: neverConnects(),
    )..account = _owner;
  });

  tearDown(() async {
    engine.dispose();
    await db.close();
  });

  Future<List<MirrorItem>> mirror() => (db.select(
    db.mirrorItems,
  )..orderBy([(t) => OrderingTerm.asc(t.sortKey)])).get();

  test('snapshot pages fill the mirror and store the FIRST cursor', () async {
    // The server repeats the frozen cursor on every page, but a server
    // racing its own feed could differ; the client must keep the first
    // page's cursor, the one captured before anything was read, or a
    // mid-snapshot change falls between the two cursors and is lost.
    repo.catalogPages.addAll([
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-A',
            item: repo.item('tr-A', 'Alpha'),
          ),
        ],
        nextCursor: 'page2',
        nextSince: 'cur-1',
      ),
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-B',
            item: repo.item('tr-B', 'Bravo'),
          ),
        ],
        nextSince: 'cur-2-later',
      ),
    ]);
    await engine.pullCatalog();
    final rows = await mirror();
    expect(rows.map((r) => r.title), ['Alpha', 'Bravo']);
    final cursors = await db.select(db.syncCursors).getSingle();
    expect(cursors.catalogSince, 'cur-1');
  });

  test('the mirror files items under the key the server sorts by', () async {
    // A bare lowercase would file "The Zebra Song" under T and "Track 10"
    // before "Track 2"; the server's key is what keeps offline browsing in
    // the order the online listing has.
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-Z',
            item: repo.item('tr-Z', 'The Zebra Song', sortKey: 'zebra song'),
          ),
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-10',
            item: repo.item('tr-10', 'Track 10', sortKey: 'track 0000000010'),
          ),
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-2',
            item: repo.item('tr-2', 'Track 2', sortKey: 'track 0000000002'),
          ),
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-A',
            item: repo.item('tr-A', 'apple tune', sortKey: 'apple tune'),
          ),
          // From a server that sent no key: the lowercase title stands in.
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-M',
            item: repo.item('tr-M', 'Mango'),
          ),
        ],
        nextSince: 'cur-1',
      ),
    );
    await engine.pullCatalog();

    final page = await mirrorItemsPage(db);
    expect(page.items.map((i) => i.title), [
      'apple tune',
      'Mango',
      'Track 2',
      'Track 10',
      'The Zebra Song',
    ]);
    expect(page.items.map((i) => i.sortKey), [
      'apple tune',
      'mango',
      'track 0000000002',
      'track 0000000010',
      'zebra song',
    ]);
    expect((await mirrorItemByPid(db, 'tr-Z'))!.sortKey, 'zebra song');
  });

  test(
    'deltas upsert, tombstones match on the ULID, unknown ops drop',
    () async {
      repo.catalogPages.add(
        CatalogSyncPage(
          entries: [
            CatalogSyncEntry(
              op: 'upsert',
              pid: 'tr-AAA',
              item: repo.item('tr-AAA', 'Alpha'),
            ),
            CatalogSyncEntry(
              op: 'upsert',
              pid: 'bk-BBB',
              item: repo.item('bk-BBB', 'Book'),
            ),
          ],
          nextSince: 'cur-1',
        ),
      );
      await engine.pullCatalog();

      repo.catalogPages.add(
        const CatalogSyncPage(
          entries: [
            // The tombstone carries the track prefix although the item
            // was mirrored as a book: the ULID is what matters.
            CatalogSyncEntry(op: 'delete', pid: 'tr-BBB'),
            CatalogSyncEntry(op: 'sideways', pid: 'tr-AAA'),
          ],
          nextSince: 'cur-2',
        ),
      );
      await engine.pullCatalog();

      final rows = await mirror();
      expect(rows.map((r) => r.pid), ['tr-AAA']);
    },
  );

  test('an item whose kind changed replaces its old row', () async {
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-CCC',
            item: repo.item('tr-CCC', 'Chapter One'),
          ),
        ],
        nextSince: 'cur-1',
      ),
    );
    await engine.pullCatalog();

    // Treat as audiobook: the same ULID comes back under the book's
    // prefix, with no tombstone for the old one.
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'bk-CCC',
            item: repo.item(
              'bk-CCC',
              'The Loose Chapters',
              mediaType: MediaType.audiobook,
            ),
          ),
        ],
        nextSince: 'cur-2',
      ),
    );
    await engine.pullCatalog();

    final rows = await mirror();
    expect(rows.map((r) => (r.pid, r.title)), [
      ('bk-CCC', 'The Loose Chapters'),
    ]);
    expect(
      (await db.select(db.syncCursors).getSingle()).catalogSince,
      'cur-2',
      reason: 'the page applied and the cursor moved past it',
    );
  });

  test('a kind change moves what the device keeps for the item', () async {
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'bk-CCC',
            item: repo.item(
              'bk-CCC',
              'Chapter One',
              mediaType: MediaType.audiobook,
            ),
          ),
        ],
        nextSince: 'cur-1',
      ),
    );
    await engine.pullCatalog();
    final at = DateTime.utc(2026, 10, 1);
    await db
        .into(db.downloadRecords)
        .insert(
          DownloadRecordsCompanion.insert(
            pid: 'bk-CCC',
            fileIndex: 0,
            essenceHash: 'e1',
            etag: 'x',
            fileName: 'chapter-one.mp3',
            localPath: '/downloads/chapter-one.mp3',
            sizeBytes: 1024,
            state: 'complete',
          ),
        );
    await db
        .into(db.mirrorPlayStates)
        .insert(
          const MirrorPlayStatesCompanion(
            pid: Value('bk-CCC'),
            positionMs: Value(61000),
          ),
        );
    await db
        .into(db.queueEntries)
        .insert(
          QueueEntriesCompanion.insert(
            queueId: 'q1',
            pid: 'bk-CCC',
            position: 0,
            sourceRank: 0,
          ),
        );
    await db
        .into(db.artworkPins)
        .insert(
          ArtworkPinsCompanion.insert(
            pid: 'bk-CCC',
            sizePx: 300,
            artUrl: '/media/art?pid=bk-CCC',
            etag: 'a',
            localPath: '/art/ccc.jpg',
            sizeBytes: 2048,
            pinnedAt: at,
          ),
        );

    // Treat as music: the same ULID, under the track's prefix. A track
    // is one file, so the one the device holds is all of it.
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-CCC',
            item: repo.item('tr-CCC', 'Chapter One'),
          ),
        ],
        nextSince: 'cur-2',
      ),
    );
    await engine.pullCatalog();

    expect((await db.select(db.downloadRecords).get()).map((r) => r.pid), [
      'tr-CCC',
    ], reason: 'the download plays offline under the new pid');
    final state = await db.select(db.mirrorPlayStates).getSingle();
    expect((state.pid, state.positionMs), ('tr-CCC', 61000));
    expect((await db.select(db.queueEntries).get()).map((r) => r.pid), [
      'tr-CCC',
    ]);
    expect((await db.select(db.artworkPins).get()).map((r) => r.pid), [
      'tr-CCC',
    ]);
  });

  /// What a device keeps for one item: a download of [files] files in
  /// [state] with its pinned cover, a play state, and a queue entry.
  Future<void> keepFor(
    String pid, {
    int files = 1,
    String state = 'complete',
  }) async {
    for (var i = 0; i < files; i++) {
      await db
          .into(db.downloadRecords)
          .insert(
            DownloadRecordsCompanion.insert(
              pid: pid,
              fileIndex: i,
              essenceHash: '$pid-e$i',
              etag: 'x',
              fileName: '$pid-$i.mp3',
              localPath: state == 'complete' ? '/downloads/$pid-$i.mp3' : '',
              sizeBytes: 1024,
              state: state,
              server: Value(repo.baseUrl),
            ),
          );
    }
    await db
        .into(db.mirrorPlayStates)
        .insert(
          MirrorPlayStatesCompanion(
            pid: Value(pid),
            positionMs: const Value(61000),
          ),
        );
    await db
        .into(db.queueEntries)
        .insert(
          QueueEntriesCompanion.insert(
            queueId: 'q-$pid',
            pid: pid,
            position: 0,
            sourceRank: 0,
          ),
        );
    await db
        .into(db.artworkPins)
        .insert(
          ArtworkPinsCompanion.insert(
            pid: pid,
            sizePx: 300,
            artUrl: '/media/art?pid=$pid',
            etag: 'a',
            localPath: '/art/$pid.jpg',
            sizeBytes: 2048,
            pinnedAt: DateTime.utc(2026, 10, 1),
          ),
        );
  }

  Future<List<String>> pidsIn(TableInfo<Table, dynamic> table) async => [
    for (final row
        in await db
            .customSelect(
              'SELECT pid FROM ${table.actualTableName} ORDER BY pid',
              readsFrom: {table},
            )
            .get())
      row.read<String>('pid'),
  ];

  /// What the downloads store does with a pid published to reclaim: takes
  /// its files and covers, then says the free is done.
  Future<void> freed(String pid) async {
    await (db.delete(db.downloadRecords)..where((t) => t.pid.equals(pid))).go();
    await (db.delete(db.artworkPins)..where((t) => t.pid.equals(pid))).go();
    expect(await engine.settleFree(pid), isTrue);
  }

  test('a re-mirror moves what the device keeps for an item whose kind '
      'changed', () async {
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-CCC',
            item: repo.item('tr-CCC', 'Chapter One'),
          ),
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'bk-DDD',
            item: repo.item('bk-DDD', 'Delta', mediaType: MediaType.audiobook),
          ),
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'bk-EEE',
            item: repo.item('bk-EEE', 'Echo', mediaType: MediaType.audiobook),
          ),
        ],
        nextSince: 'cur-1',
      ),
    );
    await engine.pullCatalog();
    await keepFor('tr-CCC');
    await keepFor('bk-DDD', files: 3);
    await keepFor('bk-EEE');
    final reclaimed = <String>[];
    final sub = engine.itemsRemoved.listen(reclaimed.add);

    // Away while a track became a book of two files and both books became
    // tracks, long enough that the server answers the cursor with a reset:
    // the mirror comes back whole, with no delta naming any change.
    repo.serveFiles('bk-CCC', ['tr-CCC-e0', 'other-e1']);
    repo.resetCatalogOnce = true;
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'bk-CCC',
            item: repo.item(
              'bk-CCC',
              'The Loose Chapters',
              mediaType: MediaType.audiobook,
            ),
          ),
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-DDD',
            item: repo.item('tr-DDD', 'Delta, Part One'),
          ),
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-EEE',
            item: repo.item('tr-EEE', 'Echo'),
          ),
        ],
        nextSince: 'cur-9',
      ),
    );
    await engine.pullCatalog();
    await pumpEventQueue();
    await sub.cancel();

    expect(
      (await mirror()).map((r) => r.pid),
      unorderedEquals(['bk-CCC', 'tr-DDD', 'tr-EEE']),
    );
    // The one-file book's download plays offline as the track; the
    // track's one file is a part of its book, and the book's three files
    // any part of its track, so both stay put to be reclaimed.
    expect(await pidsIn(db.downloadRecords), [
      'bk-DDD',
      'bk-DDD',
      'bk-DDD',
      'tr-CCC',
      'tr-EEE',
    ]);
    expect(reclaimed, ['tr-CCC', 'bk-DDD']);
    expect(await pidsIn(db.artworkPins), ['bk-DDD', 'tr-CCC', 'tr-EEE']);
    // What was queued and how far it got stay with a download that is to
    // be reclaimed, whose bytes still play, and follow the item once the
    // free is done.
    expect(await pidsIn(db.mirrorPlayStates), ['bk-DDD', 'tr-CCC', 'tr-EEE']);
    expect(await pidsIn(db.queueEntries), ['bk-DDD', 'tr-CCC', 'tr-EEE']);
    for (final pid in reclaimed) {
      await freed(pid);
    }
    expect(await pidsIn(db.mirrorPlayStates), ['bk-CCC', 'tr-DDD', 'tr-EEE']);
    expect(await pidsIn(db.queueEntries), ['bk-CCC', 'tr-DDD', 'tr-EEE']);
  });

  test(
    'a book download of several files is not moved onto one track',
    () async {
      repo.catalogPages.add(
        CatalogSyncPage(
          entries: [
            CatalogSyncEntry(
              op: 'upsert',
              pid: 'bk-DDD',
              item: repo.item(
                'bk-DDD',
                'Delta',
                mediaType: MediaType.audiobook,
              ),
            ),
          ],
          nextSince: 'cur-1',
        ),
      );
      await engine.pullCatalog();
      await keepFor('bk-DDD', files: 3);
      final reclaimed = <String>[];
      final sub = engine.itemsRemoved.listen(reclaimed.add);

      // Treat as music: the book's primary part keeps the ULID as a track,
      // and nothing on this device says which of the three files that is.
      repo.catalogPages.add(
        CatalogSyncPage(
          entries: [
            CatalogSyncEntry(
              op: 'upsert',
              pid: 'tr-DDD',
              item: repo.item('tr-DDD', 'Delta, Part Two'),
            ),
          ],
          nextSince: 'cur-2',
        ),
      );
      await engine.pullCatalog();
      await pumpEventQueue();
      await sub.cancel();

      expect((await mirror()).map((r) => r.pid), ['tr-DDD']);
      expect(await pidsIn(db.downloadRecords), ['bk-DDD', 'bk-DDD', 'bk-DDD']);
      // Published for the downloads store, which frees the files and the
      // cover pinned with them.
      expect(reclaimed, ['bk-DDD']);
      expect(await pidsIn(db.artworkPins), ['bk-DDD']);
      expect(await pidsIn(db.mirrorPlayStates), ['bk-DDD']);
      expect(await pidsIn(db.queueEntries), ['bk-DDD']);
      await freed('bk-DDD');
      expect(await pidsIn(db.mirrorPlayStates), ['tr-DDD']);
      expect(await pidsIn(db.queueEntries), ['tr-DDD']);
    },
  );

  var cursor = 0;

  /// The stretch each download plays, by pid.
  Future<Map<String, (int?, int?)>> spans() async => {
    for (final r in await db.select(db.downloadRecords).get())
      r.pid: (r.spanStartMs, r.spanEndMs),
  };

  /// One page that lists [pid] playing [span] of its file.
  CatalogSyncPage playing(
    String pid,
    (int, int)? span, {
    MediaType mediaType = MediaType.music,
  }) => CatalogSyncPage(
    entries: [
      CatalogSyncEntry(
        op: 'upsert',
        pid: pid,
        item: repo.item(pid, 'Alpha', mediaType: mediaType, span: span),
      ),
    ],
    nextSince: 'cur-${++cursor}',
  );

  for (final again in ['a delta', 'a re-mirror']) {
    test('a download plays the stretch of its file its item does, as $again '
        'brings it', () async {
      repo.catalogPages.add(playing('tr-AAA', null));
      await engine.pullCatalog();
      await keepFor('tr-AAA');

      // Trimmed, trimmed again or its cue sheet corrected, and whole again.
      for (final span in [(12340, 226340), (0, 200000), null]) {
        repo.catalogPages.add(playing('tr-AAA', span));
        if (again == 'a delta') {
          await engine.pullCatalog();
        } else {
          await engine.resyncCatalog();
        }

        expect(await spans(), {'tr-AAA': (span?.$1, span?.$2)});
        final row = (await mirrorItemByPid(db, 'tr-AAA'))!;
        expect((row.spanStartMs, row.spanEndMs), (span?.$1, span?.$2));
      }
      expect(repo.downloadInfoAsked, isEmpty, reason: 'nothing fetched again');
    });
  }

  test('a download plays the stretch given to it here at once, and what the '
      'sync brings of other items leaves it', () async {
    repo.catalogPages
      ..add(playing('tr-AAA', null))
      ..add(playing('tr-BBB', (0, 9000)));
    await engine.pullCatalog();
    await engine.pullCatalog();
    await keepFor('tr-AAA');
    await keepFor('tr-BBB');

    await engine.playStretch('tr-AAA', startMs: 12340, endMs: 226340);
    expect((await spans())['tr-AAA'], (12340, 226340));
    repo.catalogPages.add(playing('tr-BBB', (0, 8000)));
    await engine.pullCatalog();
    expect(await spans(), {'tr-AAA': (12340, 226340), 'tr-BBB': (0, 8000)});

    await engine.playStretch('tr-AAA', startMs: null, endMs: null);
    expect((await spans())['tr-AAA'], (null, null));
  });

  for (final (was, span, answered) in [
    ('trimmed', (12340, 226340), 'at once'),
    ('trimmed', (12340, 226340), 'at the next connect'),
    ('carved out of a rip', (0, 60000), 'at once'),
  ]) {
    test('a one-file download of a track $was moves onto the book that is '
        'that file, and plays it whole, the server answering '
        '$answered', () async {
      repo.catalogPages.add(playing('tr-CCC', span));
      await engine.pullCatalog();
      await keepFor('tr-CCC');
      repo.catalogPages.add(playing('tr-CCC', span));
      await engine.pullCatalog();
      expect(await spans(), {'tr-CCC': span});

      // Treat as audiobook, which takes the stretch off.
      repo.serveFiles('bk-CCC', ['tr-CCC-e0']);
      if (answered != 'at once') {
        repo.downloadInfoError = const WaxDeckApiException(
          code: 'internal',
          message: 'no',
          statusCode: 500,
        );
      }
      repo.catalogPages.add(
        playing('bk-CCC', null, mediaType: MediaType.audiobook),
      );
      await engine.pullCatalog();
      if (answered != 'at once') {
        expect(await spans(), {'tr-CCC': span});
        repo.downloadInfoError = null;
        await engine.reconcile();
      }

      expect(await spans(), {'bk-CCC': (null, null)});
      expect(await engine.pendingFrees(), isEmpty);
    });
  }

  test('a one-file download is not moved onto a book, which may hold '
      'more', () async {
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          for (final (pid, title) in [
            ('tr-AAA', 'Chapter One'),
            ('tr-BBB', 'Chapter Two'),
            ('tr-CCC', 'Chapter Three'),
          ])
            CatalogSyncEntry(
              op: 'upsert',
              pid: pid,
              item: repo.item(pid, title),
            ),
        ],
        nextSince: 'cur-1',
      ),
    );
    await engine.pullCatalog();
    await keepFor('tr-AAA');
    final reclaimed = <String>[];
    final sub = engine.itemsRemoved.listen(reclaimed.add);

    // Treat album as one audiobook: the first track's ULID comes back as
    // the book, and the other two are folded into it, as its three files.
    repo.serveFiles('bk-AAA', ['tr-AAA-e0', 'tr-BBB-e0', 'tr-CCC-e0']);
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'bk-AAA',
            item: repo.item(
              'bk-AAA',
              'The Album',
              mediaType: MediaType.audiobook,
            ),
          ),
          const CatalogSyncEntry(
            op: 'delete',
            pid: 'tr-BBB',
            reason: 'removed',
          ),
          const CatalogSyncEntry(
            op: 'delete',
            pid: 'tr-CCC',
            reason: 'removed',
          ),
        ],
        nextSince: 'cur-2',
      ),
    );
    await engine.pullCatalog();
    await pumpEventQueue();
    await sub.cancel();

    expect((await mirror()).map((r) => r.pid), ['bk-AAA']);
    // The book's first part is not the book: left to be reclaimed, so it
    // shows as not downloaded rather than downloaded and one part long.
    expect(await pidsIn(db.downloadRecords), ['tr-AAA']);
    expect(reclaimed, ['tr-AAA', 'tr-BBB', 'tr-CCC']);
    expect(await pidsIn(db.artworkPins), ['tr-AAA']);
    expect(await pidsIn(db.mirrorPlayStates), ['tr-AAA']);
    expect(await pidsIn(db.queueEntries), ['tr-AAA']);
    await freed('tr-AAA');
    expect(await pidsIn(db.mirrorPlayStates), ['bk-AAA']);
    expect(await pidsIn(db.queueEntries), ['bk-AAA']);
  });

  test('a one-file download moves onto a book that is that file and no '
      'other', () async {
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-CCC',
            item: repo.item('tr-CCC', 'Chapter'),
          ),
        ],
        nextSince: 'cur-1',
      ),
    );
    await engine.pullCatalog();
    await keepFor('tr-CCC');
    final reclaimed = <String>[];
    final sub = engine.itemsRemoved.listen(reclaimed.add);

    // Treat as audiobook: the book's download-info is the track's one file.
    repo.serveFiles('bk-CCC', ['tr-CCC-e0']);
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'bk-CCC',
            item: repo.item(
              'bk-CCC',
              'Chapter',
              mediaType: MediaType.audiobook,
            ),
          ),
        ],
        nextSince: 'cur-2',
      ),
    );
    await engine.pullCatalog();
    await pumpEventQueue();
    await sub.cancel();

    expect(repo.downloadInfoAsked, ['bk-CCC']);
    expect(reclaimed, isEmpty);
    expect(await pidsIn(db.downloadRecords), ['bk-CCC']);
    expect(await pidsIn(db.artworkPins), ['bk-CCC']);
    expect(await pidsIn(db.mirrorPlayStates), ['bk-CCC']);
    expect(await pidsIn(db.queueEntries), ['bk-CCC']);
  });

  for (final onePage in [false, true]) {
    test('a download outliving its mirror row moves with an item back under '
        'another kind${onePage ? ', in one page' : ''}', () async {
      repo.catalogPages.add(
        CatalogSyncPage(
          entries: [
            CatalogSyncEntry(
              op: 'upsert',
              pid: 'tr-HHH',
              item: repo.item('tr-HHH', 'Hotel'),
            ),
          ],
          nextSince: 'cur-1',
        ),
      );
      await engine.pullCatalog();
      await keepFor('tr-HHH');
      repo.serveFiles('bk-HHH', ['tr-HHH-e0']);
      // Out of this account's sight for a while, its bytes kept for its
      // return, which is under the book's prefix.
      const hidden = CatalogSyncEntry(
        op: 'delete',
        pid: 'tr-HHH',
        reason: 'hidden',
      );
      final back = CatalogSyncEntry(
        op: 'upsert',
        pid: 'bk-HHH',
        item: repo.item('bk-HHH', 'Hotel', mediaType: MediaType.audiobook),
      );
      repo.catalogPages.addAll([
        if (onePage)
          CatalogSyncPage(entries: [hidden, back], nextSince: 'cur-2')
        else ...[
          const CatalogSyncPage(
            entries: [hidden],
            nextSince: 'cur-2',
            more: true,
          ),
          CatalogSyncPage(entries: [back], nextSince: 'cur-3'),
        ],
      ]);
      await engine.pullCatalog();

      expect((await mirror()).map((r) => r.pid), ['bk-HHH']);
      expect(await pidsIn(db.downloadRecords), ['bk-HHH']);
      expect(await pidsIn(db.artworkPins), ['bk-HHH']);
      expect(await pidsIn(db.mirrorPlayStates), ['bk-HHH']);
      expect(await pidsIn(db.queueEntries), ['bk-HHH']);
      expect(await engine.pendingFrees(), isEmpty);
    });
  }

  group('a delta page with a book its server cannot answer for', () {
    CatalogSyncEntry upsert(
      String pid,
      String title, {
      MediaType type = MediaType.music,
    }) => CatalogSyncEntry(
      op: 'upsert',
      pid: pid,
      item: repo.item(pid, title, mediaType: type),
    );

    /// A downloaded track the next page lists as a book, ahead of another
    /// item, with [failure] answering every look at the book's files.
    Future<void> holding(WaxDeckApiException failure) async {
      repo.catalogPages.add(
        CatalogSyncPage(entries: [upsert('tr-XXX', 'Ex')], nextSince: 'cur-1'),
      );
      await engine.pullCatalog();
      await keepFor('tr-XXX');
      repo
        ..downloadInfoError = failure
        ..catalogPages.add(
          CatalogSyncPage(
            entries: [
              upsert('bk-XXX', 'Ex', type: MediaType.audiobook),
              upsert('tr-AAA', 'Alpha'),
            ],
            nextSince: 'cur-2',
          ),
        );
      await engine.pullCatalog();
    }

    test('goes past it, the book asked about again at each connect', () async {
      await holding(
        const WaxDeckApiException(
          code: 'internal',
          message: 'no',
          statusCode: 500,
        ),
      );

      expect(
        (await mirror()).map((r) => r.pid),
        unorderedEquals(['bk-XXX', 'tr-AAA']),
      );
      expect(
        (await db.select(db.syncCursors).getSingle()).catalogSince,
        'cur-2',
      );
      expect(await pidsIn(db.downloadRecords), ['tr-XXX']);
      expect(await pidsIn(db.queueEntries), ['tr-XXX']);
      expect(await engine.pendingFrees(), isEmpty);

      await engine.reconcile();
      expect(repo.downloadInfoAsked, ['bk-XXX', 'bk-XXX']);
      expect(await pidsIn(db.downloadRecords), ['tr-XXX']);

      repo
        ..downloadInfoError = null
        ..serveFiles('bk-XXX', ['tr-XXX-e0']);
      await engine.reconcile();
      expect(await pidsIn(db.downloadRecords), ['bk-XXX']);
      expect(await pidsIn(db.queueEntries), ['bk-XXX']);
    });

    test('goes past a 401 in no words of the server\'s, as past any other '
        'failure', () async {
      // A proxy's own sign-in in front of the server.
      await holding(
        const WaxDeckApiException(
          code: 'transport',
          message: 'Unauthorized',
          statusCode: 401,
        ),
      );

      expect(
        (await mirror()).map((r) => r.pid),
        unorderedEquals(['bk-XXX', 'tr-AAA']),
      );
      expect(
        (await db.select(db.syncCursors).getSingle()).catalogSince,
        'cur-2',
      );
      expect(await pidsIn(db.downloadRecords), ['tr-XXX']);
    });

    test('stops at a lapsed session, writing nothing for it', () async {
      await holding(
        const WaxDeckApiException(
          code: 'unauthenticated',
          message: 'no',
          statusCode: 401,
        ),
      );

      expect((await mirror()).map((r) => r.pid), ['tr-XXX']);
      expect(
        (await db.select(db.syncCursors).getSingle()).catalogSince,
        'cur-1',
      );
      expect(await pidsIn(db.downloadRecords), ['tr-XXX']);
      expect(await pidsIn(db.queueEntries), ['tr-XXX']);
    });
  });

  for (final state in ['pending', 'paused']) {
    test('a $state download stays with the pid its transfer runs under, '
        'to be reclaimed', () async {
      repo.catalogPages.add(
        CatalogSyncPage(
          entries: [
            CatalogSyncEntry(
              op: 'upsert',
              pid: 'bk-DDD',
              item: repo.item(
                'bk-DDD',
                'Delta',
                mediaType: MediaType.audiobook,
              ),
            ),
          ],
          nextSince: 'cur-1',
        ),
      );
      await engine.pullCatalog();
      await keepFor('bk-DDD', state: state);
      final reclaimed = <String>[];
      final sub = engine.itemsRemoved.listen(reclaimed.add);

      repo.catalogPages.add(
        CatalogSyncPage(
          entries: [
            CatalogSyncEntry(
              op: 'upsert',
              pid: 'tr-DDD',
              item: repo.item('tr-DDD', 'Delta'),
            ),
          ],
          nextSince: 'cur-2',
        ),
      );
      await engine.pullCatalog();
      await pumpEventQueue();
      await sub.cancel();

      // The download manager holds the transfer under the old pid, so
      // that is where it is stopped and its rows dropped.
      expect(await pidsIn(db.downloadRecords), ['bk-DDD']);
      expect(reclaimed, ['bk-DDD']);
      expect(await pidsIn(db.artworkPins), ['bk-DDD']);
      expect(await pidsIn(db.mirrorPlayStates), ['bk-DDD']);
      await freed('bk-DDD');
      expect(await pidsIn(db.mirrorPlayStates), ['tr-DDD']);
    });
  }

  test('a download moves only onto a pid that holds none', () async {
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'bk-DDD',
            item: repo.item('bk-DDD', 'Delta', mediaType: MediaType.audiobook),
          ),
        ],
        nextSince: 'cur-1',
      ),
    );
    await engine.pullCatalog();
    await keepFor('bk-DDD');
    // Fetched again under its new pid before the delta said it moved.
    await db
        .into(db.downloadRecords)
        .insert(
          DownloadRecordsCompanion.insert(
            pid: 'tr-DDD',
            fileIndex: 0,
            essenceHash: 'bk-DDD-e0',
            etag: 'x',
            fileName: 'tr-DDD-0.mp3',
            localPath: '/downloads/tr-DDD-0.mp3',
            sizeBytes: 1024,
            state: 'complete',
          ),
        );
    final reclaimed = <String>[];
    final sub = engine.itemsRemoved.listen(reclaimed.add);

    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-DDD',
            item: repo.item('tr-DDD', 'Delta'),
          ),
        ],
        nextSince: 'cur-2',
      ),
    );
    await engine.pullCatalog();
    await pumpEventQueue();
    await sub.cancel();

    expect(await pidsIn(db.downloadRecords), ['bk-DDD', 'tr-DDD']);
    expect(reclaimed, ['bk-DDD'], reason: 'nothing else frees the old one');
  });

  test(
    "a snapshot that meets one item under two pids keeps the later page's",
    () async {
      // The item changed kind between the two page reads, and its new
      // title sorts it past the cursor, so it is read twice.
      repo.catalogPages.addAll([
        CatalogSyncPage(
          entries: [
            CatalogSyncEntry(
              op: 'upsert',
              pid: 'tr-AAA',
              item: repo.item('tr-AAA', 'Alpha'),
            ),
            CatalogSyncEntry(
              op: 'upsert',
              pid: 'tr-XXX',
              item: repo.item('tr-XXX', 'Chapter One'),
            ),
          ],
          nextCursor: 'page2',
          nextSince: 'cur-1',
        ),
        CatalogSyncPage(
          entries: [
            CatalogSyncEntry(
              op: 'upsert',
              pid: 'bk-XXX',
              item: repo.item(
                'bk-XXX',
                'The Loose Chapters',
                mediaType: MediaType.audiobook,
              ),
            ),
          ],
          nextSince: 'cur-1',
        ),
      ]);
      await engine.pullCatalog();

      expect((await mirror()).map((r) => (r.pid, r.title)), [
        ('tr-AAA', 'Alpha'),
        ('bk-XXX', 'The Loose Chapters'),
      ]);
      expect(
        (await db.select(db.syncCursors).getSingle()).catalogSince,
        'cur-1',
      );
    },
  );

  test(
    'a play state moved by a kind change still answers to the old pid',
    () async {
      repo.catalogPages.add(
        CatalogSyncPage(
          entries: [
            CatalogSyncEntry(
              op: 'upsert',
              pid: 'bk-CCC',
              item: repo.item(
                'bk-CCC',
                'Chapter',
                mediaType: MediaType.audiobook,
              ),
            ),
          ],
          nextSince: 'cur-1',
        ),
      );
      await engine.pullCatalog();
      await keepFor('bk-CCC');
      repo.catalogPages.add(
        CatalogSyncPage(
          entries: [
            CatalogSyncEntry(
              op: 'upsert',
              pid: 'tr-CCC',
              item: repo.item('tr-CCC', 'Chapter'),
            ),
          ],
          nextSince: 'cur-2',
        ),
      );
      await engine.pullCatalog();

      // A queue entry saved before the delta still names the book.
      expect((await engine.localPlayState('bk-CCC'))?.positionMs, 61000);
      expect((await engine.localPlayState('tr-CCC'))?.positionMs, 61000);
      expect(await engine.localPlayState('tr-ZZZ'), isNull);
    },
  );

  test('ordinary upserts read the mirror once a page, and land', () async {
    allowSecondMirror();
    final counter = _Counter();
    final counted = MirrorDatabase(
      DatabaseConnection(NativeDatabase.memory().interceptWith(counter)),
    );
    final quiet = SyncEngine(
      db: counted,
      repository: repo,
      channelFactory: neverConnects(),
    );
    addTearDown(() async {
      quiet.dispose();
      await counted.close();
    });
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-AAA',
            item: repo.item('tr-AAA', 'Alpha'),
          ),
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-BBB',
            item: repo.item('tr-BBB', 'Bravo'),
          ),
        ],
        nextSince: 'cur-1',
      ),
    );
    await quiet.pullCatalog();
    counter.reset();

    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-AAA',
            item: repo.item('tr-AAA', 'Alpha (Remastered)'),
          ),
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-CCC',
            item: repo.item('tr-CCC', 'Charlie'),
          ),
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-DDD',
            item: repo.item('tr-DDD', 'Delta'),
          ),
        ],
        nextSince: 'cur-2',
      ),
    );
    await quiet.pullCatalog();

    // The rare kind change is looked for once for the page, not paid
    // for per item in a transaction of its own.
    expect(
      counter.selects.where((s) => s.contains('"mirror_items"')),
      hasLength(1),
    );
    expect(counter.transactions, 0);
    expect(counter.deletes, isEmpty);
    final rows = await (counted.select(
      counted.mirrorItems,
    )..orderBy([(t) => OrderingTerm.asc(t.sortKey)])).get();
    expect(rows.map((r) => (r.pid, r.title)), [
      ('tr-AAA', 'Alpha (Remastered)'),
      ('tr-BBB', 'Bravo'),
      ('tr-CCC', 'Charlie'),
      ('tr-DDD', 'Delta'),
    ]);
  });

  test('only an unrecoverable delete publishes a pid to reclaim', () async {
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-AAA',
            item: repo.item('tr-AAA', 'Alpha'),
          ),
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-BBB',
            item: repo.item('tr-BBB', 'Bravo'),
          ),
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-CCC',
            item: repo.item('tr-CCC', 'Charlie'),
          ),
        ],
        nextSince: 'cur-1',
      ),
    );
    await engine.pullCatalog();

    final reclaimed = <String>[];
    final sub = engine.itemsRemoved.listen(reclaimed.add);

    repo.catalogPages.add(
      const CatalogSyncPage(
        entries: [
          // Trashed: the row goes, the bytes stay, because a restore
          // would otherwise cost the whole download again.
          CatalogSyncEntry(op: 'delete', pid: 'tr-AAA', reason: 'hidden'),
          // Deleted outright: nothing on the server can put it back.
          CatalogSyncEntry(op: 'delete', pid: 'tr-BBB', reason: 'removed'),
          // A server too old to say, or a value this build does not
          // know, is treated as the half that reclaims nothing.
          CatalogSyncEntry(op: 'delete', pid: 'tr-CCC'),
        ],
        nextSince: 'cur-2',
      ),
    );
    await engine.pullCatalog();
    await pumpEventQueue();
    await sub.cancel();

    // Every one of them left the mirror; only one freed anything.
    expect(await mirror(), isEmpty);
    expect(reclaimed, ['tr-BBB']);
  });

  test('reclaim names the pid the mirror stored, not the wire pid', () async {
    // A tombstone for an item that is genuinely gone cannot know its
    // kind, so it carries the track prefix whatever the item was. A
    // download and an artwork pin for an audiobook were written under
    // `bk-`, so publishing the wire pid reclaims nothing at all.
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'bk-DDD',
            item: repo.item('bk-DDD', 'Delta', mediaType: MediaType.audiobook),
          ),
        ],
        nextSince: 'cur-1',
      ),
    );
    await engine.pullCatalog();

    final reclaimed = <String>[];
    final sub = engine.itemsRemoved.listen(reclaimed.add);
    repo.catalogPages.add(
      const CatalogSyncPage(
        entries: [
          CatalogSyncEntry(op: 'delete', pid: 'tr-DDD', reason: 'removed'),
        ],
        nextSince: 'cur-2',
      ),
    );
    await engine.pullCatalog();
    await pumpEventQueue();
    await sub.cancel();

    expect(await mirror(), isEmpty, reason: 'the ULID still matches');
    expect(reclaimed, ['bk-DDD']);
  });

  test('a book its mirror row had already left is freed by the pid its '
      'download is under', () async {
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'bk-DDD',
            item: repo.item('bk-DDD', 'Delta', mediaType: MediaType.audiobook),
          ),
        ],
        nextSince: 'cur-1',
      ),
    );
    await engine.pullCatalog();
    await keepFor('bk-DDD', files: 2);
    final reclaimed = <String>[];
    final sub = engine.itemsRemoved.listen(reclaimed.add);

    // Trashed, which drops the row and keeps the bytes, then purged: the
    // tombstone carries the track prefix, and the mirror has no row left
    // to name the book.
    for (final (reason, since) in [('hidden', 'cur-2'), ('removed', 'cur-3')]) {
      repo.catalogPages.add(
        CatalogSyncPage(
          entries: [
            CatalogSyncEntry(op: 'delete', pid: 'tr-DDD', reason: reason),
          ],
          nextSince: since,
        ),
      );
      await engine.pullCatalog();
    }
    await pumpEventQueue();
    await sub.cancel();

    expect(reclaimed, ['bk-DDD']);
    expect(await engine.pendingFrees(), ['bk-DDD']);
  });

  test(
    'upsert-show entries are dropped without corrupting the mirror',
    () async {
      repo.catalogPages.add(
        CatalogSyncPage(
          entries: [
            CatalogSyncEntry(
              op: 'upsert',
              pid: 'tr-AAA',
              item: repo.item('tr-AAA', 'Alpha'),
            ),
          ],
          nextSince: 'cur-1',
        ),
      );
      await engine.pullCatalog();

      // Podcast milestone servers emit upsert-show entries carrying a show
      // payload and no item; mirrors that do not track shows drop them.
      repo.catalogPages.add(
        const CatalogSyncPage(
          entries: [
            CatalogSyncEntry(
              op: 'upsert-show',
              pid: 'pc-SHOW',
              show: PodcastShow(
                pid: 'pc-SHOW',
                title: 'The Prancing Pony Hour',
                sourceType: 'rss',
              ),
            ),
          ],
          nextSince: 'cur-2',
        ),
      );
      await engine.pullCatalog();

      final rows = await mirror();
      expect(rows.map((r) => r.pid), ['tr-AAA']);
      final cursors = await db.select(db.syncCursors).getSingle();
      expect(cursors.catalogSince, 'cur-2');
    },
  );

  test('a sync-reset drops the mirror and re-snapshots', () async {
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-OLD',
            item: repo.item('tr-OLD', 'Old'),
          ),
        ],
        nextSince: 'cur-1',
      ),
    );
    await engine.pullCatalog();

    repo.resetCatalogOnce = true;
    repo.catalogPages.add(
      CatalogSyncPage(
        entries: [
          CatalogSyncEntry(
            op: 'upsert',
            pid: 'tr-NEW',
            item: repo.item('tr-NEW', 'New'),
          ),
        ],
        nextSince: 'cur-9',
      ),
    );
    await engine.pullCatalog();

    final rows = await mirror();
    expect(rows.map((r) => r.pid), ['tr-NEW']);
    final cursors = await db.select(db.syncCursors).getSingle();
    expect(cursors.catalogSince, 'cur-9');
  });

  group('a server walk that lost its place', () {
    test('says so once it has minted again', () async {
      var resets = 0;
      final heard = engine.serverResets.listen((_) => resets++);
      addTearDown(heard.cancel);
      // A first walk mints, and nothing was walked before it to lose.
      await engine.pullServer();
      await engine.pullServer();
      expect(resets, 0);

      repo.resetServerOnce = true;
      await engine.pullServer();
      await pumpEventQueue();

      expect(resets, 1);
      expect(repo.serverSinces.last, isNull, reason: 'it minted again');
    });

    test('says nothing once signed out during the mint', () async {
      await engine.pullServer();
      final gate = repo.mintGate = Completer<void>();
      repo.resetServerOnce = true;
      final pulling = engine.pullServer();
      await pumpEventQueue();
      expect(repo.serverSinces.last, isNull, reason: 'the mint is under way');

      engine.dispose();
      gate.complete();
      await expectLater(pulling, completes);
    });

    test('says so when the server asks for a resync of it', () async {
      late void Function(String) deliver;
      final framed = SyncEngine(
        db: db,
        repository: repo,
        channelFactory: capturingFrames((sink) => deliver = sink),
      )..account = _owner;
      addTearDown(framed.dispose);
      var resets = 0;
      final heard = framed.serverResets.listen((_) => resets++);
      addTearDown(heard.cancel);
      framed.start();
      await pumpEventQueue();

      deliver(jsonEncode({'type': 'resync', 'topic': 'catalog'}));
      await pumpEventQueue();
      expect(resets, 0, reason: 'the catalog has its own news');

      deliver(jsonEncode({'type': 'resync', 'topic': 'user'}));
      await pumpEventQueue();
      expect(resets, 1);
    });
  });

  group('a snapshot, which carries no tombstones,', () {
    CatalogSyncEntry up(
      String pid,
      String title, {
      MediaType type = MediaType.music,
    }) => CatalogSyncEntry(
      op: 'upsert',
      pid: pid,
      item: repo.item(pid, title, mediaType: type),
    );

    Future<void> pinOnly(String pid) => db
        .into(db.artworkPins)
        .insert(
          ArtworkPinsCompanion.insert(
            pid: pid,
            sizePx: 300,
            artUrl: '/media/art?pid=$pid',
            etag: 'a',
            localPath: '/art/$pid.jpg',
            sizeBytes: 2048,
            pinnedAt: DateTime.utc(2026, 10, 1),
          ),
        );

    /// Mirrors [first], then answers the next pull with a sync-reset and
    /// [again] as the snapshot, and returns the pids published to reclaim.
    Future<List<String>> remirror(
      List<CatalogSyncEntry> first,
      List<CatalogSyncEntry> again, {
      required Future<void> Function() away,
    }) async {
      repo.catalogPages.add(
        CatalogSyncPage(entries: first, nextSince: 'cur-1'),
      );
      await engine.pullCatalog();
      await away();
      final reclaimed = <String>[];
      final sub = engine.itemsRemoved.listen(reclaimed.add);
      repo.resetCatalogOnce = true;
      repo.catalogPages.add(
        CatalogSyncPage(entries: again, nextSince: 'cur-9'),
      );
      await engine.pullCatalog();
      await pumpEventQueue();
      await sub.cancel();
      return reclaimed;
    }

    test('frees what the server can never put back', () async {
      final reclaimed = await remirror(
        [
          up('tr-AAA', 'Alpha'),
          up('tr-BBB', 'Bravo'),
          up('bk-EEE', 'Echo', type: MediaType.audiobook),
          up('tr-FFF', 'Foxtrot'),
        ],
        [up('tr-AAA', 'Alpha'), up('tr-FFF', 'Foxtrot')],
        away: () async {
          await keepFor('tr-AAA');
          await keepFor('tr-BBB');
          await keepFor('bk-EEE', files: 3);
          await keepFor('tr-FFF');
          // A cover pinned for an item whose download is already gone.
          await pinOnly('tr-DDD');
          // Deleted outright while the device was away: Bravo, the book,
          // and the one with only its cover left.
          repo.removedForGood.addAll(['tr-BBB', 'bk-EEE', 'tr-DDD']);
        },
      );

      // The delta's outcome for a `removed` tombstone: the pid is
      // published, once, for the downloads store to free the files and the
      // cover together. Alpha and Foxtrot are in the snapshot, and stay. A
      // cover with no download beside it names no server, so it is not
      // asked about; a sign-out takes it.
      expect(repo.removedAsked.single, ['bk-EEE', 'tr-BBB']);
      expect(reclaimed, ['bk-EEE', 'tr-BBB']);
      expect(await pidsIn(db.artworkPins), contains('tr-DDD'));
      expect((await mirror()).map((r) => r.pid), ['tr-AAA', 'tr-FFF']);
      expect(
        (await db.select(db.syncCursors).getSingle()).catalogSince,
        'cur-9',
      );
    });

    test('keeps what the server could put back', () async {
      final reclaimed = await remirror(
        [up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo'), up('tr-CCC', 'Charlie')],
        [up('tr-AAA', 'Alpha')],
        away: () async {
          await keepFor('tr-AAA');
          // Trashed with its undo journal, or out of this caller's sight:
          // the delta calls both hidden, and so does the server's answer,
          // which does not name them.
          await keepFor('tr-BBB');
          await keepFor('tr-CCC', files: 2);
          repo.removedForGood.clear();
        },
      );

      expect(repo.removedAsked.single, ['tr-BBB', 'tr-CCC']);
      expect(reclaimed, isEmpty);
      // The rows left the mirror either way; the bytes and the cover are
      // where they were, for a restore to find.
      expect((await mirror()).map((r) => r.pid), ['tr-AAA']);
      expect(await pidsIn(db.downloadRecords), [
        'tr-AAA',
        'tr-BBB',
        'tr-CCC',
        'tr-CCC',
      ]);
      expect(await pidsIn(db.artworkPins), ['tr-AAA', 'tr-BBB', 'tr-CCC']);
    });

    test(
      'asks only about what it holds and the snapshot does not list',
      () async {
        await remirror(
          [
            up('tr-AAA', 'Alpha'),
            up('bk-BBB', 'Bravo', type: MediaType.audiobook),
            up('tr-CCC', 'Charlie'),
          ],
          // Alpha is listed; Bravo is listed under its new prefix (the kind
          // changed while the device was away); Charlie is not.
          [up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo'), up('tr-DDD', 'Delta')],
          away: () async {
            await keepFor('tr-AAA');
            await keepFor('bk-BBB');
            await keepFor('tr-CCC');
            // Held and listed: asking would only invite a wrong answer. Not
            // held at all (Delta is new): nothing to free.
          },
        );

        expect(repo.removedAsked, [
          ['tr-CCC'],
        ]);
      },
    );

    /// Says [pid]'s download came from [server] (null: from before the
    /// device kept where a download came from).
    Future<void> fetchedFrom(String pid, String? server) =>
        (db.update(db.downloadRecords)..where((t) => t.pid.equals(pid))).write(
          DownloadRecordsCompanion(server: Value(server)),
        );

    test('asks a server only about the downloads that came from it', () async {
      final reclaimed = await remirror(
        [up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo')],
        [up('tr-CCC', 'Charlie')],
        away: () async {
          await keepFor('tr-AAA');
          // From a server this device was pointed at before, whose items
          // this one never held, and from before the device kept where a
          // download came from.
          await keepFor('tr-BBB');
          await fetchedFrom('tr-BBB', 'http://elsewhere.test');
          await keepFor('tr-DDD');
          await fetchedFrom('tr-DDD', null);
          // A server that would call every one of them gone.
          repo.removedForGood.addAll(['tr-AAA', 'tr-BBB', 'tr-DDD']);
        },
      );

      expect(repo.removedAsked, [
        ['tr-AAA'],
      ]);
      expect(reclaimed, ['tr-AAA']);
      expect(await pidsIn(db.artworkPins), ['tr-AAA', 'tr-BBB', 'tr-DDD']);
    });

    test('adopts a download it lists, whatever address fetched it', () async {
      // The same catalog reached at another address, and a download from
      // before the device kept where one came from: listed, so this
      // server's to answer for from now on.
      await keepFor('tr-AAA');
      await fetchedFrom('tr-AAA', 'http://old-address.test');
      await keepFor('tr-BBB');
      await fetchedFrom('tr-BBB', null);
      await keepFor('tr-CCC');
      await fetchedFrom('tr-CCC', 'http://elsewhere.test');
      repo.catalogPages.add(
        CatalogSyncPage(
          entries: [up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo')],
          nextSince: 'cur-1',
        ),
      );
      await engine.pullCatalog();

      final stamps = {
        for (final r in await db.select(db.downloadRecords).get())
          r.pid: r.server,
      };
      expect(stamps, {
        'tr-AAA': repo.baseUrl,
        'tr-BBB': repo.baseUrl,
        'tr-CCC': 'http://elsewhere.test',
      });

      // Gone for good by the next re-mirror, which asks about both.
      repo.removedForGood.addAll(['tr-AAA', 'tr-BBB', 'tr-CCC']);
      final reclaimed = <String>[];
      final sub = engine.itemsRemoved.listen(reclaimed.add);
      repo.resetCatalogOnce = true;
      repo.catalogPages.add(const CatalogSyncPage(nextSince: 'cur-9'));
      await engine.pullCatalog();
      await pumpEventQueue();
      await sub.cancel();
      expect(repo.removedAsked, [
        ['tr-AAA', 'tr-BBB'],
      ]);
      expect(reclaimed, ['tr-AAA', 'tr-BBB']);
    });

    for (final (server, rows) in [
      (null, 'name no server'),
      ('http://old-address.test', 'name another address of it'),
    ]) {
      test('moves a one-file download whose rows $rows with its item into a '
          'book, where it plays offline', () async {
        final reclaimed = await remirror(
          [up('tr-XXX', 'Ex')],
          [up('bk-XXX', 'Ex', type: MediaType.audiobook)],
          away: () async {
            await keepFor('tr-XXX');
            await fetchedFrom('tr-XXX', server);
            // The book is the track's one file, as its download-info says.
            repo.serveFiles('bk-XXX', ['tr-XXX-e0']);
          },
        );

        expect(reclaimed, isEmpty);
        expect(await engine.pendingFrees(), isEmpty);
        final file = await db.select(db.downloadRecords).getSingle();
        expect(
          (file.pid, file.server, file.state, file.localPath),
          ('bk-XXX', repo.baseUrl, 'complete', '/downloads/tr-XXX-0.mp3'),
        );
        expect(await mirrorDownloadedPids(db), ['bk-XXX']);
        expect(await pidsIn(db.artworkPins), ['bk-XXX']);
        expect(await pidsIn(db.queueEntries), ['bk-XXX']);
        expect(await pidsIn(db.mirrorPlayStates), ['bk-XXX']);
      });
    }

    for (final book in ['one part of several', 'other audio']) {
      test('reclaims whole a one-file download the book holds as $book, '
          'what was queued staying with it until it is freed', () async {
        final reclaimed = await remirror(
          [up('tr-XXX', 'Ex')],
          [up('bk-XXX', 'Ex', type: MediaType.audiobook)],
          away: () async {
            await keepFor('tr-XXX');
            await db
                .update(db.downloadRecords)
                .write(const DownloadRecordsCompanion(server: Value(null)));
            repo.serveFiles('bk-XXX', switch (book) {
              'one part of several' => ['tr-XXX-e0', 'other-e1'],
              _ => ['other-e0'],
            });
          },
        );

        expect(reclaimed, ['tr-XXX']);
        expect(await engine.pendingFrees(), ['tr-XXX']);
        expect(await pidsIn(db.downloadRecords), ['tr-XXX']);
        expect(await pidsIn(db.artworkPins), ['tr-XXX']);
        // The queue and the position stay with the bytes they play until
        // the free takes those; online the server answers either prefix.
        expect(await pidsIn(db.queueEntries), ['tr-XXX']);
        expect(await pidsIn(db.mirrorPlayStates), ['tr-XXX']);

        await freed('tr-XXX');

        expect(await pidsIn(db.queueEntries), ['bk-XXX']);
        expect(await pidsIn(db.mirrorPlayStates), ['bk-XXX']);
      });
    }

    test('what stayed with a reclaimed download stays while the device '
        'holds bytes under its pid again', () async {
      await remirror(
        [up('tr-XXX', 'Ex')],
        [up('bk-XXX', 'Ex', type: MediaType.audiobook)],
        away: () async {
          await keepFor('tr-XXX');
          repo.serveFiles('bk-XXX', ['tr-XXX-e0', 'other-e1']);
        },
      );
      // The free takes what it was owed; a file taken up since is the
      // device's own.
      await (db.delete(
        db.downloadRecords,
      )..where((t) => t.pid.equals('tr-XXX'))).go();
      await (db.delete(
        db.artworkPins,
      )..where((t) => t.pid.equals('tr-XXX'))).go();
      await db
          .into(db.downloadRecords)
          .insert(
            DownloadRecordsCompanion.insert(
              pid: 'tr-XXX',
              fileIndex: 1,
              essenceHash: 'again',
              etag: 'x',
              fileName: 'again.mp3',
              localPath: '/downloads/again.mp3',
              sizeBytes: 1024,
              state: 'complete',
            ),
          );

      expect(await engine.settleFree('tr-XXX'), isTrue);

      expect(await pidsIn(db.queueEntries), ['tr-XXX']);
      expect(await pidsIn(db.mirrorPlayStates), ['tr-XXX']);
    });

    test('stops at a lapsed session, writing nothing', () async {
      repo.catalogPages.add(
        CatalogSyncPage(entries: [up('tr-XXX', 'Ex')], nextSince: 'cur-1'),
      );
      await engine.pullCatalog();
      await keepFor('tr-XXX');
      await fetchedFrom('tr-XXX', null);
      repo
        ..downloadInfoError = const WaxDeckApiException(
          code: 'unauthenticated',
          message: 'no',
          statusCode: 401,
        )
        ..resetCatalogOnce = true
        ..catalogPages.add(
          CatalogSyncPage(
            entries: [up('bk-XXX', 'Ex', type: MediaType.audiobook)],
            nextSince: 'cur-9',
          ),
        );

      await expectLater(
        engine.pullCatalog(),
        throwsA(isA<WaxDeckApiException>()),
      );

      expect((await mirror()).map((r) => r.pid), ['tr-XXX']);
      final file = await db.select(db.downloadRecords).getSingle();
      expect((file.pid, file.server), ('tr-XXX', null));
      expect(await pidsIn(db.queueEntries), ['tr-XXX']);
      expect(await engine.pendingFrees(), isEmpty);

      // The next sync snapshots again, and is answered.
      repo
        ..downloadInfoError = null
        ..serveFiles('bk-XXX', ['tr-XXX-e0'])
        ..catalogPages.add(
          CatalogSyncPage(
            entries: [up('bk-XXX', 'Ex', type: MediaType.audiobook)],
            nextSince: 'cur-10',
          ),
        );
      await engine.pullCatalog();
      expect(await pidsIn(db.downloadRecords), ['bk-XXX']);
      expect(await pidsIn(db.queueEntries), ['bk-XXX']);
    });

    for (final (book, files) in [
      ('that file alone', ['tr-XXX-e0']),
      ('more than that file', ['tr-XXX-e0', 'other-e1']),
    ]) {
      test('commits past a book its server cannot answer for, asking again at '
          'each connect until it says the book is $book', () async {
        repo.catalogPages.add(
          CatalogSyncPage(entries: [up('tr-XXX', 'Ex')], nextSince: 'cur-1'),
        );
        await engine.pullCatalog();
        await keepFor('tr-XXX');
        await fetchedFrom('tr-XXX', null);
        final reclaimed = <String>[];
        final sub = engine.itemsRemoved.listen(reclaimed.add);
        addTearDown(sub.cancel);
        // The book's details fail on the server, every time.
        repo
          ..downloadInfoError = const WaxDeckApiException(
            code: 'internal',
            message: 'no',
            statusCode: 500,
          )
          ..resetCatalogOnce = true
          ..catalogPages.add(
            CatalogSyncPage(
              entries: [
                up('bk-XXX', 'Ex', type: MediaType.audiobook),
                up('tr-AAA', 'Alpha'),
              ],
              nextSince: 'cur-9',
            ),
          );

        await engine.pullCatalog();

        Future<void> untouched() async {
          await pumpEventQueue();
          final file = await db.select(db.downloadRecords).getSingle();
          expect((file.pid, file.server), ('tr-XXX', repo.baseUrl));
          expect(await pidsIn(db.artworkPins), ['tr-XXX']);
          expect(await pidsIn(db.queueEntries), ['tr-XXX']);
          expect(await pidsIn(db.mirrorPlayStates), ['tr-XXX']);
          expect(await engine.pendingFrees(), isEmpty);
          expect(reclaimed, isEmpty);
        }

        expect(
          (await mirror()).map((r) => r.pid),
          unorderedEquals(['bk-XXX', 'tr-AAA']),
        );
        expect(
          (await db.select(db.syncCursors).getSingle()).catalogSince,
          'cur-9',
        );
        await untouched();
        expect(repo.downloadInfoAsked, ['bk-XXX']);

        // The next connect asks again, and gets no further.
        await engine.reconcile();
        expect(repo.downloadInfoAsked, ['bk-XXX', 'bk-XXX']);
        await untouched();

        // A connect that mirrors afresh asks in the snapshot, and only there.
        repo
          ..resetCatalogOnce = true
          ..catalogPages.add(
            CatalogSyncPage(
              entries: [
                up('bk-XXX', 'Ex', type: MediaType.audiobook),
                up('tr-AAA', 'Alpha'),
              ],
              nextSince: 'cur-10',
            ),
          );
        await engine.reconcile();
        expect(repo.downloadInfoAsked, hasLength(3));
        await untouched();

        // The one after is answered, and the kind change goes as it would
        // have gone.
        repo
          ..downloadInfoError = null
          ..serveFiles('bk-XXX', files);
        await engine.reconcile();
        await pumpEventQueue();
        expect(repo.downloadInfoAsked, hasLength(4));
        if (files.length == 1) {
          expect(await pidsIn(db.downloadRecords), ['bk-XXX']);
          expect(await pidsIn(db.queueEntries), ['bk-XXX']);
          expect(reclaimed, isEmpty);
        } else {
          expect(await pidsIn(db.downloadRecords), ['tr-XXX']);
          expect(reclaimed, ['tr-XXX']);
          expect(await engine.pendingFrees(), ['tr-XXX']);
        }

        // Decided, it is not asked about again.
        await engine.reconcile();
        expect(repo.downloadInfoAsked, hasLength(4));
      });
    }

    test('moves a download outliving its mirror row with an item back under '
        'another kind', () async {
      final reclaimed = await remirror(
        [up('tr-HHH', 'Hotel')],
        [up('bk-HHH', 'Hotel', type: MediaType.audiobook)],
        away: () async {
          await keepFor('tr-HHH');
          // Out of this account's sight, its bytes kept for its return.
          repo.catalogPages.add(
            const CatalogSyncPage(
              entries: [
                CatalogSyncEntry(op: 'delete', pid: 'tr-HHH', reason: 'hidden'),
              ],
              nextSince: 'cur-2',
            ),
          );
          await engine.pullCatalog();
          repo.serveFiles('bk-HHH', ['tr-HHH-e0']);
        },
      );

      expect(repo.removedAsked, isEmpty, reason: 'its item is listed');
      expect(reclaimed, isEmpty);
      expect(await pidsIn(db.downloadRecords), ['bk-HHH']);
      expect(await pidsIn(db.artworkPins), ['bk-HHH']);
      expect(await pidsIn(db.queueEntries), ['bk-HHH']);
      expect(await pidsIn(db.mirrorPlayStates), ['bk-HHH']);
    });

    test('leaves a download whose ULID it does not list where it is, '
        'untouched', () async {
      final reclaimed = await remirror(
        [up('tr-AAA', 'Alpha'), up('tr-YYY', 'Yankee'), up('tr-ZZZ', 'Zulu')],
        [up('tr-AAA', 'Alpha')],
        away: () async {
          await keepFor('tr-YYY');
          await fetchedFrom('tr-YYY', 'http://elsewhere.test');
          await keepFor('tr-ZZZ');
          await fetchedFrom('tr-ZZZ', null);
          // A server that would call both gone.
          repo.removedForGood.addAll(['tr-YYY', 'tr-ZZZ']);
        },
      );

      expect(repo.removedAsked, isEmpty);
      expect(reclaimed, isEmpty);
      expect(await engine.pendingFrees(), isEmpty);
      expect(
        {
          for (final r in await db.select(db.downloadRecords).get())
            r.pid: r.server,
        },
        {'tr-YYY': 'http://elsewhere.test', 'tr-ZZZ': null},
      );
      expect(await pidsIn(db.artworkPins), ['tr-YYY', 'tr-ZZZ']);
      expect(await pidsIn(db.queueEntries), ['tr-YYY', 'tr-ZZZ']);
      expect(await pidsIn(db.mirrorPlayStates), ['tr-YYY', 'tr-ZZZ']);
    });

    test('asks at each connect about what it holds and the mirror no longer '
        'lists, until the server calls it gone', () async {
      repo.catalogPages.add(
        CatalogSyncPage(
          entries: [up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo')],
          nextSince: 'cur-1',
        ),
      );
      await engine.pullCatalog();
      await keepFor('tr-AAA');
      await keepFor('tr-BBB');
      final reclaimed = <String>[];
      final sub = engine.itemsRemoved.listen(reclaimed.add);
      addTearDown(sub.cancel);

      // Back in review: hidden, and its bytes are kept for its return.
      repo.catalogPages.add(
        const CatalogSyncPage(
          entries: [
            CatalogSyncEntry(op: 'delete', pid: 'tr-BBB', reason: 'hidden'),
          ],
          nextSince: 'cur-2',
        ),
      );
      await engine.reconcile();
      await pumpEventQueue();
      expect(repo.removedAsked, [
        ['tr-BBB'],
      ]);
      expect(reclaimed, isEmpty);

      // Its entry was discarded since, which is no change of the catalog.
      repo.removedForGood.add('tr-BBB');
      await engine.reconcile();
      await pumpEventQueue();
      expect(repo.removedAsked, hasLength(2));
      expect(reclaimed, ['tr-BBB']);
      expect(await engine.pendingFrees(), ['tr-BBB']);
    });

    test('hands a download it lists under another kind to itself, whichever '
        'address fetched it, and then the kind change decides', () async {
      // A book fetched at another address, and this server's catalog (a
      // restore of that one is the same catalog) listing it as a track: the
      // ULID makes it this catalog's item, and three files are not a track.
      final reclaimed = await remirror(
        [up('bk-XXX', 'Ex', type: MediaType.audiobook)],
        [up('tr-XXX', 'Ex')],
        away: () async {
          await keepFor('bk-XXX', files: 3);
          await fetchedFrom('bk-XXX', 'http://elsewhere.test');
        },
      );

      expect(reclaimed, ['bk-XXX']);
      expect(await engine.pendingFrees(), ['bk-XXX']);
      expect(
        {for (final r in await db.select(db.downloadRecords).get()) r.server},
        {repo.baseUrl},
      );
    });

    test('a round trip between two addresses of one catalog keeps a one-file '
        'download, under whichever kind it has', () async {
      final reclaimed = await remirror(
        [up('bk-YYY', 'Why', type: MediaType.audiobook)],
        [up('tr-YYY', 'Why')],
        away: () async {
          await keepFor('bk-YYY');
          await fetchedFrom('bk-YYY', 'http://elsewhere.test');
        },
      );
      expect(reclaimed, isEmpty);
      expect(await pidsIn(db.downloadRecords), [
        'tr-YYY',
      ], reason: 'a track is one file');

      // At the other address, which lists the book again: its one file, as
      // its download-info says.
      repo.baseUrl = 'http://elsewhere.test';
      repo.serveFiles('bk-YYY', ['bk-YYY-e0']);
      final again = <String>[];
      final sub = engine.itemsRemoved.listen(again.add);
      repo.resetCatalogOnce = true;
      repo.catalogPages.add(
        CatalogSyncPage(
          entries: [up('bk-YYY', 'Why', type: MediaType.audiobook)],
          nextSince: 'cur-20',
        ),
      );
      await engine.pullCatalog();
      await pumpEventQueue();
      await sub.cancel();

      expect(again, isEmpty);
      expect(await engine.pendingFrees(), isEmpty);
      expect(await pidsIn(db.downloadRecords), ['bk-YYY']);
      expect(await pidsIn(db.artworkPins), ['bk-YYY']);
      expect(await pidsIn(db.queueEntries), ['bk-YYY']);
    });

    test('ask nothing when every pid it holds is listed', () async {
      allowSecondMirror();
      await remirror(
        [up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo')],
        [up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo')],
        away: () async {
          await keepFor('tr-AAA');
          await pinOnly('tr-BBB');
        },
      );
      expect(repo.removedAsked, isEmpty);

      // And a device with nothing downloaded has nothing to ask.
      final fresh = ScriptedRepository();
      final other = SyncEngine(
        db: MirrorDatabase(DatabaseConnection(NativeDatabase.memory())),
        repository: fresh,
        channelFactory: neverConnects(),
      );
      addTearDown(() async {
        other.dispose();
        await other.db.close();
      });
      fresh.catalogPages.add(
        CatalogSyncPage(entries: [up('tr-AAA', 'Alpha')], nextSince: 'cur-1'),
      );
      await other.pullCatalog();
      expect(fresh.removedAsked, isEmpty);
    });

    test('asks in pages of 500', () async {
      final reclaimed = await remirror(
        [up('tr-AAA', 'Alpha')],
        [up('tr-AAA', 'Alpha')],
        away: () async {
          await db.batch(
            (b) => b.insertAll(db.downloadRecords, [
              for (var i = 0; i < 1001; i++)
                DownloadRecordsCompanion.insert(
                  pid: 'tr-X${i.toString().padLeft(4, '0')}',
                  fileIndex: 0,
                  essenceHash: 'e$i',
                  etag: 'x',
                  fileName: 'x$i.mp3',
                  localPath: '/downloads/x$i.mp3',
                  sizeBytes: 1,
                  state: 'complete',
                  server: Value(repo.baseUrl),
                ),
            ]),
          );
          repo.removedForGood.addAll([
            for (var i = 0; i < 1001; i++)
              'tr-X${i.toString().padLeft(4, '0')}',
          ]);
        },
      );

      expect(repo.removedAsked.map((a) => a.length), [500, 500, 1]);
      expect(reclaimed, hasLength(1001));
      expect(reclaimed.toSet(), hasLength(1001));
    });

    test('believes only the answer to what it asked', () async {
      final reclaimed = await remirror(
        [up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo')],
        [up('tr-AAA', 'Alpha')],
        away: () async {
          await keepFor('tr-AAA');
          await keepFor('tr-BBB');
          // A server naming a pid that is in the snapshot, and one never
          // asked about, must not free either.
          repo.removedUnasked.addAll(['tr-AAA', 'tr-ZZZ']);
        },
      );

      expect(reclaimed, isEmpty);
    });

    for (final (name, error) in [
      (
        'a server that does not know the question',
        const WaxDeckApiException(
          code: 'not-found',
          message: 'no such route',
          statusCode: 404,
        ),
      ),
      (
        'a catalog in maintenance',
        const WaxDeckApiException(
          code: 'catalog-maintenance',
          message: 'busy',
          statusCode: 503,
        ),
      ),
      (
        'a dropped connection',
        const WaxDeckApiException(code: 'transport', message: 'reset'),
      ),
    ]) {
      test('keeps every byte against $name, and still mirrors', () async {
        final reclaimed = await remirror(
          [up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo')],
          [up('tr-AAA', 'Alpha')],
          away: () async {
            await keepFor('tr-BBB');
            repo.removedForGood.add('tr-BBB');
            repo.removedError = error;
          },
        );

        expect(reclaimed, isEmpty);
        expect((await mirror()).map((r) => r.pid), ['tr-AAA']);
        expect(
          (await db.select(db.syncCursors).getSingle()).catalogSince,
          'cur-9',
        );
        expect(await pidsIn(db.downloadRecords), ['tr-BBB']);
      });
    }

    test('stops where the session ended, like any other request', () async {
      var expired = 0;
      final other = SyncEngine(
        db: db,
        repository: repo,
        channelFactory: neverConnects(),
        onAuthExpired: () => expired++,
      )..account = _owner;
      addTearDown(other.dispose);
      await keepFor('tr-BBB');
      repo.removedError = const WaxDeckApiException(
        code: 'unauthenticated',
        message: 'sign in',
        statusCode: 401,
      );
      repo.catalogPages.add(
        CatalogSyncPage(entries: [up('tr-AAA', 'Alpha')], nextSince: 'cur-1'),
      );

      await other.reconcile();

      expect(expired, 1);
      // Nothing was committed: the snapshot is taken again after sign-in.
      expect(await mirror(), isEmpty);
      expect(await db.select(db.syncCursors).get(), isEmpty);
      // Nor does a question wait to be asked again: it is asked afresh.
      expect(await db.select(db.clientSettings).get(), isEmpty);
    });

    group('that could not be answered', () {
      const unavailable = WaxDeckApiException(
        code: 'catalog-maintenance',
        message: 'busy',
        statusCode: 503,
      );

      /// A later launch of the app: a new engine over the same database,
      /// so whatever waits is in the database and not in the engine.
      SyncEngine relaunch({void Function()? onAuthExpired}) {
        final next = SyncEngine(
          db: db,
          repository: repo,
          channelFactory: neverConnects(),
          onAuthExpired: onAuthExpired,
        )..account = _owner;
        addTearDown(next.dispose);
        return next;
      }

      /// One sync after connecting, and the pids it published to free.
      Future<List<String>> syncAgain(SyncEngine on) async {
        final reclaimed = <String>[];
        final sub = on.itemsRemoved.listen(reclaimed.add);
        await on.reconcile();
        await pumpEventQueue();
        await sub.cancel();
        return reclaimed;
      }

      /// A re-mirror after Bravo was deleted outright and Charlie went to
      /// the trash, when the server cannot be asked which. Leaves the
      /// question as it was put and clears the record of it.
      Future<void> failedQuestion() async {
        final freed = await remirror(
          [
            up('tr-AAA', 'Alpha'),
            up('tr-BBB', 'Bravo'),
            up('tr-CCC', 'Charlie'),
          ],
          [up('tr-AAA', 'Alpha')],
          away: () async {
            await keepFor('tr-AAA');
            await keepFor('tr-BBB');
            await keepFor('tr-CCC');
            repo.removedForGood.add('tr-BBB');
            repo.removedError = unavailable;
          },
        );
        expect(freed, isEmpty);
        expect(repo.removedAsked, [
          ['tr-BBB', 'tr-CCC'],
        ]);
        repo.removedAsked.clear();
        repo.removedError = null;
      }

      test(
        'is asked again at a later sync, and what it names is freed',
        () async {
          await failedQuestion();

          final reclaimed = await syncAgain(relaunch());

          expect(repo.removedAsked, [
            ['tr-BBB', 'tr-CCC'],
          ]);
          expect(reclaimed, ['tr-BBB']);
          // Bravo is owed his free by now, and Charlie can still go for good.
          repo.removedAsked.clear();
          expect(await syncAgain(relaunch()), isEmpty);
          expect(repo.removedAsked, [
            ['tr-CCC'],
          ]);
        },
      );

      test('is asked again while the server still cannot answer', () async {
        await failedQuestion();
        repo.removedError = unavailable;

        expect(await syncAgain(relaunch()), isEmpty);
        expect(repo.removedAsked, [
          ['tr-BBB', 'tr-CCC'],
        ]);

        repo.removedAsked.clear();
        repo.removedError = null;
        expect(await syncAgain(relaunch()), ['tr-BBB']);
      });

      test('is not asked twice in one sync', () async {
        // The snapshot of a first sync puts the question, and it fails;
        // the end of the same sync does not put it again.
        await keepFor('tr-BBB');
        repo.removedForGood.add('tr-BBB');
        repo.removedError = unavailable;
        repo.catalogPages.add(
          CatalogSyncPage(entries: [up('tr-AAA', 'Alpha')], nextSince: 'cur-1'),
        );

        await engine.reconcile();
        expect(repo.removedAsked, hasLength(1));

        repo.removedError = null;
        expect(await syncAgain(engine), ['tr-BBB']);
        expect(repo.removedAsked, hasLength(2));
      });

      test('is replaced by a snapshot that answers it', () async {
        await failedQuestion();

        // Away again; this time the server answers the re-mirror's question.
        repo.resetCatalogOnce = true;
        repo.catalogPages.add(
          CatalogSyncPage(
            entries: [up('tr-AAA', 'Alpha')],
            nextSince: 'cur-20',
          ),
        );
        final freed = <String>[];
        final sub = engine.itemsRemoved.listen(freed.add);
        await engine.pullCatalog();
        await pumpEventQueue();
        await sub.cancel();
        expect(freed, ['tr-BBB']);

        repo.removedAsked.clear();
        expect(await syncAgain(relaunch()), isEmpty);
        expect(repo.removedAsked, [
          ['tr-CCC'],
        ]);
      });

      test('skips a pid the mirror lists again by then', () async {
        await failedQuestion();
        // Charlie came back from the trash, and were he asked about the
        // server would not call him gone; Bravo is still gone.
        repo.removedForGood.add('tr-CCC');
        repo.catalogPages.add(
          CatalogSyncPage(
            entries: [up('tr-CCC', 'Charlie')],
            nextSince: 'cur-10',
          ),
        );

        final reclaimed = await syncAgain(relaunch());

        expect(repo.removedAsked, [
          ['tr-BBB'],
        ]);
        expect(reclaimed, ['tr-BBB']);

        // Trashed again, he is asked after, and not called gone.
        repo.removedForGood.remove('tr-CCC');
        repo.removedAsked.clear();
        repo.catalogPages.add(
          const CatalogSyncPage(
            entries: [
              CatalogSyncEntry(op: 'delete', pid: 'tr-CCC', reason: 'hidden'),
            ],
            nextSince: 'cur-11',
          ),
        );
        expect(await syncAgain(relaunch()), isEmpty);
        expect(repo.removedAsked, [
          ['tr-CCC'],
        ]);
      });

      test('asks about what was only held later as well', () async {
        await failedQuestion();
        // Downloaded since, from an item the mirror does not list either.
        await keepFor('tr-NEW');
        repo.removedForGood.add('tr-NEW');

        final reclaimed = await syncAgain(relaunch());

        expect(repo.removedAsked, [
          ['tr-BBB', 'tr-CCC', 'tr-NEW'],
        ]);
        expect(reclaimed, ['tr-BBB', 'tr-NEW']);
      });

      test('still asks about a pid that gained a pin meanwhile', () async {
        await failedQuestion();
        // Charlie's cover was pinned again at another size, after the
        // failure; the server's answer is still what decides.
        await db
            .into(db.artworkPins)
            .insert(
              ArtworkPinsCompanion.insert(
                pid: 'tr-CCC',
                sizePx: 600,
                artUrl: '/media/art?pid=tr-CCC&size=600',
                etag: 'b',
                localPath: '/art/tr-CCC-600.jpg',
                sizeBytes: 4096,
                pinnedAt: DateTime.utc(2026, 10, 2),
              ),
            );

        final reclaimed = await syncAgain(relaunch());

        expect(repo.removedAsked, [
          ['tr-BBB', 'tr-CCC'],
        ]);
        expect(reclaimed, ['tr-BBB']);
        expect(await pidsIn(db.artworkPins), [
          'tr-AAA',
          'tr-BBB',
          'tr-CCC',
          'tr-CCC',
        ]);
      });

      test('is not put to another server', () async {
        await failedQuestion();
        // "Change server": the engine of another address, over the same
        // database, and one that would call every pid gone.
        final other = ScriptedRepository()
          ..baseUrl = 'http://elsewhere.test'
          ..removedForGood.addAll(['tr-BBB', 'tr-CCC']);
        final elsewhere = SyncEngine(
          db: db,
          repository: other,
          channelFactory: neverConnects(),
        )..account = _owner;
        addTearDown(elsewhere.dispose);

        expect(await syncAgain(elsewhere), isEmpty);
        expect(other.removedAsked, isEmpty);
        expect(await elsewhere.pendingFrees(), isEmpty);
      });

      test('forgets a pid the device no longer holds', () async {
        await failedQuestion();
        // The listener removed Bravo's download themselves.
        await (db.delete(
          db.downloadRecords,
        )..where((t) => t.pid.equals('tr-BBB'))).go();
        await (db.delete(
          db.artworkPins,
        )..where((t) => t.pid.equals('tr-BBB'))).go();

        final reclaimed = await syncAgain(relaunch());

        expect(repo.removedAsked, [
          ['tr-CCC'],
        ]);
        expect(reclaimed, isEmpty);
      });

      test('when refused with a 401 in no words of the server\'s, waits as '
          'it does for any other failure', () async {
        // A proxy's own sign-in in front of the server.
        final freed = await remirror(
          [up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo')],
          [up('tr-AAA', 'Alpha')],
          away: () async {
            await keepFor('tr-AAA');
            await keepFor('tr-BBB');
            repo
              ..removedForGood.add('tr-BBB')
              ..removedError = const WaxDeckApiException(
                code: 'transport',
                message: 'Unauthorized',
                statusCode: 401,
              );
          },
        );
        expect(freed, isEmpty);
        expect((await mirror()).map((r) => r.pid), ['tr-AAA']);

        repo
          ..removedError = null
          ..removedAsked.clear();
        expect(await syncAgain(relaunch()), ['tr-BBB']);
        expect(repo.removedAsked, [
          ['tr-BBB'],
        ]);
      });

      test('survives a lapsed session, which writes nothing', () async {
        await failedQuestion();
        var expired = 0;
        repo.removedError = const WaxDeckApiException(
          code: 'unauthenticated',
          message: 'sign in',
          statusCode: 401,
        );

        await relaunch(onAuthExpired: () => expired++).reconcile();

        expect(expired, 1);
        repo.removedError = null;
        repo.removedAsked.clear();
        expect(await syncAgain(relaunch()), ['tr-BBB']);
        expect(repo.removedAsked, [
          ['tr-BBB', 'tr-CCC'],
        ]);
      });

      List<String> manyPids() => [
        for (var i = 0; i < 1001; i++) 'tr-X${i.toString().padLeft(4, '0')}',
      ];

      Future<void> holdMany() => db.batch(
        (b) => b.insertAll(db.downloadRecords, [
          for (final pid in manyPids())
            DownloadRecordsCompanion.insert(
              pid: pid,
              fileIndex: 0,
              essenceHash: pid,
              etag: 'x',
              fileName: '$pid.mp3',
              localPath: '/downloads/$pid.mp3',
              sizeBytes: 1,
              state: 'complete',
              server: Value(repo.baseUrl),
            ),
        ]),
      );

      test('stops asking pages once one fails', () async {
        await remirror(
          [up('tr-AAA', 'Alpha')],
          [up('tr-AAA', 'Alpha')],
          away: () async {
            await holdMany();
            repo.removedError = unavailable;
          },
        );

        // 1001 candidates are three pages; the first failed, so the others
        // are not tried.
        expect(repo.removedAsked.map((a) => a.length), [500]);

        // Every one of them still waits.
        repo.removedAsked.clear();
        repo.removedError = null;
        repo.removedForGood.addAll(manyPids());
        final reclaimed = await syncAgain(relaunch());
        expect(repo.removedAsked.map((a) => a.length), [500, 500, 1]);
        expect(reclaimed, manyPids());
      });

      test('keeps only the pages a failure part-way did not reach', () async {
        final freed = await remirror(
          [up('tr-AAA', 'Alpha')],
          [up('tr-AAA', 'Alpha')],
          away: () async {
            await holdMany();
            repo.removedForGood.addAll(manyPids());
            repo.removedError = unavailable;
            repo.removedErrorOnCall = 2;
          },
        );

        // The first page was answered and freed; the second failed and the
        // third was not tried.
        expect(repo.removedAsked.map((a) => a.length), [500, 500]);
        expect(freed, manyPids().sublist(0, 500));

        repo.removedAsked.clear();
        repo.removedError = null;
        final later = await syncAgain(relaunch());
        expect(repo.removedAsked.map((a) => a.length), [500, 1]);
        expect(later, manyPids().sublist(500));
      });
    });
  });

  group('what a drop from the mirror owes the device', () {
    CatalogSyncEntry up(
      String pid,
      String title, {
      MediaType type = MediaType.music,
    }) => CatalogSyncEntry(
      op: 'upsert',
      pid: pid,
      item: repo.item(pid, title, mediaType: type),
    );

    /// The run after a kill: a new engine over the same database.
    SyncEngine relaunch() {
      final next = SyncEngine(
        db: db,
        repository: repo,
        channelFactory: neverConnects(),
      )..account = _owner;
      addTearDown(next.dispose);
      return next;
    }

    Future<void> mirrored(List<CatalogSyncEntry> entries) async {
      repo.catalogPages.add(
        CatalogSyncPage(entries: entries, nextSince: 'cur-1'),
      );
      await engine.pullCatalog();
    }

    Future<void> delta(
      List<CatalogSyncEntry> entries, {
      String since = 'cur-2',
    }) async {
      repo.catalogPages.add(
        CatalogSyncPage(entries: entries, nextSince: since),
      );
      await engine.pullCatalog();
    }

    CatalogSyncEntry tombstone(String pid, String reason) =>
        CatalogSyncEntry(op: 'delete', pid: pid, reason: reason);

    /// A download of one file and a pinned cover, in [target].
    Future<void> holdIn(MirrorDatabase target, String pid) async {
      await target
          .into(target.downloadRecords)
          .insert(
            DownloadRecordsCompanion.insert(
              pid: pid,
              fileIndex: 0,
              essenceHash: '$pid-e0',
              etag: 'x',
              fileName: '$pid-0.mp3',
              localPath: '/downloads/$pid-0.mp3',
              sizeBytes: 1024,
              state: 'complete',
              server: Value(repo.baseUrl),
            ),
          );
      await target
          .into(target.artworkPins)
          .insert(
            ArtworkPinsCompanion.insert(
              pid: pid,
              sizePx: 300,
              artUrl: '/media/art?pid=$pid',
              etag: 'a',
              localPath: '/art/$pid.jpg',
              sizeBytes: 2048,
              pinnedAt: DateTime.utc(2026, 10, 1),
            ),
          );
    }

    /// Bravo's book, downloaded in two files with a cover, then dropped
    /// from the mirror by a `removed` tombstone, and the run ends there.
    Future<void> owedBook() async {
      await mirrored([up('bk-DDD', 'Delta', type: MediaType.audiobook)]);
      await keepFor('bk-DDD', files: 2);
      await delta([tombstone('tr-DDD', 'removed')]);
    }

    test('a removed tombstone owes the free from its commit', () async {
      await owedBook();

      // Nothing freed it, nothing listened: the run was killed. The wire
      // pid said `tr-`; the promise is for the pid the bytes are under.
      expect(await relaunch().pendingFrees(), ['bk-DDD']);
    });

    test(
      'a hidden tombstone owes nothing, nor does one for no bytes',
      () async {
        await mirrored([up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo')]);
        await keepFor('tr-AAA');
        await delta([
          tombstone('tr-AAA', 'hidden'),
          tombstone('tr-BBB', 'removed'),
        ]);

        expect(await relaunch().pendingFrees(), isEmpty);
      },
    );

    test('a re-mirror owes what the server named', () async {
      await mirrored([up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo')]);
      await keepFor('tr-BBB');
      repo.removedForGood.add('tr-BBB');
      repo.resetCatalogOnce = true;
      await delta([up('tr-AAA', 'Alpha')], since: 'cur-9');

      expect(await relaunch().pendingFrees(), ['tr-BBB']);
    });

    test('a re-mirror owes what a kind change left, and a delta too', () async {
      await mirrored([
        up('bk-DDD', 'Delta', type: MediaType.audiobook),
        up('bk-EEE', 'Echo', type: MediaType.audiobook),
      ]);
      await keepFor('bk-DDD', files: 3);
      await keepFor('bk-EEE', files: 3);

      // Echo becomes a track in a delta, Delta in a snapshot.
      await delta([up('tr-EEE', 'Echo')]);
      expect(await relaunch().pendingFrees(), ['bk-EEE']);
      repo.resetCatalogOnce = true;
      await delta([
        up('tr-DDD', 'Delta'),
        up('tr-EEE', 'Echo'),
      ], since: 'cur-9');
      expect(await relaunch().pendingFrees(), ['bk-DDD', 'bk-EEE']);
    });

    test('a kind change that carries the download over owes nothing', () async {
      await mirrored([up('bk-FFF', 'Foxtrot', type: MediaType.audiobook)]);
      await keepFor('bk-FFF');

      await delta([up('tr-FFF', 'Foxtrot')]);

      expect(await relaunch().pendingFrees(), isEmpty);
    });

    test('what a retried question names is owed at once', () async {
      await mirrored([up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo')]);
      await keepFor('tr-BBB');
      repo
        ..removedForGood.add('tr-BBB')
        ..removedError = const WaxDeckApiException(
          code: 'catalog-maintenance',
          message: 'busy',
          statusCode: 503,
        )
        ..resetCatalogOnce = true;
      await delta([up('tr-AAA', 'Alpha')], since: 'cur-9');
      expect(await relaunch().pendingFrees(), isEmpty);

      repo.removedError = null;
      await relaunch().reconcile();

      expect(await relaunch().pendingFrees(), ['tr-BBB']);
    });

    test('a pid the mirror lists again is no longer owed', () async {
      await owedBook();

      // The item came back, as a kind change flipping twice can bring one.
      await delta([
        up('bk-DDD', 'Delta', type: MediaType.audiobook),
      ], since: 'cur-3');

      expect(await relaunch().pendingFrees(), isEmpty);
      // Forgotten for good, not hidden: it is not owed if it goes again.
      await db.delete(db.mirrorItems).go();
      expect(await relaunch().pendingFrees(), isEmpty);
    });

    group('bytes taken up after the commit', () {
      test('a file at an index it did not hold takes the pid out', () async {
        await owedBook();
        await db
            .into(db.downloadRecords)
            .insert(
              DownloadRecordsCompanion.insert(
                pid: 'bk-DDD',
                fileIndex: 7,
                essenceHash: 'bk-DDD-e7',
                etag: 'x',
                fileName: 'bk-DDD-7.mp3',
                localPath: '/downloads/bk-DDD-7.mp3',
                sizeBytes: 1024,
                state: 'complete',
              ),
            );

        expect(await relaunch().pendingFrees(), isEmpty);
      });

      test('a file replaced by other audio takes the pid out', () async {
        await owedBook();
        await (db.update(db.downloadRecords)
              ..where((t) => t.pid.equals('bk-DDD') & t.fileIndex.equals(1)))
            .write(const DownloadRecordsCompanion(essenceHash: Value('new')));

        expect(await relaunch().pendingFrees(), isEmpty);
      });

      test('a cover pinned at another size is no take-up', () async {
        await owedBook();
        await db
            .into(db.artworkPins)
            .insert(
              ArtworkPinsCompanion.insert(
                pid: 'bk-DDD',
                sizePx: 600,
                artUrl: '/media/art?pid=bk-DDD&size=600',
                etag: 'b',
                localPath: '/art/bk-DDD-600.jpg',
                sizeBytes: 4096,
                pinnedAt: DateTime.utc(2026, 10, 2),
              ),
            );

        // The free still comes; what it takes is what the promise lists.
        expect(await relaunch().pendingFrees(), ['bk-DDD']);
      });

      test('a cover pinned again is no take-up either', () async {
        await owedBook();
        await (db.update(
          db.artworkPins,
        )..where((t) => t.pid.equals('bk-DDD'))).write(
          ArtworkPinsCompanion(pinnedAt: Value(DateTime.utc(2026, 10, 2))),
        );

        expect(await relaunch().pendingFrees(), ['bk-DDD']);
      });
    });

    test('bytes already gone are not owed, and half gone still are', () async {
      await owedBook();
      await (db.delete(
        db.downloadRecords,
      )..where((t) => t.pid.equals('bk-DDD'))).go();

      // The files went and the cover has not: what is left is owed.
      expect(await relaunch().pendingFrees(), ['bk-DDD']);

      await (db.delete(
        db.artworkPins,
      )..where((t) => t.pid.equals('bk-DDD'))).go();
      expect(await relaunch().pendingFrees(), isEmpty);
    });

    test(
      'a promise this build cannot read is forgotten, not trusted',
      () async {
        await db
            .into(db.clientSettings)
            .insert(
              ClientSettingsCompanion.insert(
                key: 'waxdeck.sync.free.tr-ODD',
                value: 'not json at all',
              ),
            );

        expect(await engine.pendingFrees(), isEmpty);
        expect(await db.select(db.clientSettings).get(), isEmpty);
      },
    );

    group('settling', () {
      test('waits for the recorded bytes to be gone', () async {
        await owedBook();

        expect(await engine.settleFree('bk-DDD'), isFalse);
        expect(await engine.pendingFrees(), ['bk-DDD']);

        await (db.delete(
          db.downloadRecords,
        )..where((t) => t.pid.equals('bk-DDD'))).go();
        await (db.delete(
          db.artworkPins,
        )..where((t) => t.pid.equals('bk-DDD'))).go();
        expect(await engine.settleFree('bk-DDD'), isTrue);
        expect(await engine.pendingFrees(), isEmpty);
      });

      test('is not held open by bytes taken up since', () async {
        await owedBook();
        await (db.delete(
          db.downloadRecords,
        )..where((t) => t.pid.equals('bk-DDD'))).go();
        await (db.delete(
          db.artworkPins,
        )..where((t) => t.pid.equals('bk-DDD'))).go();
        // The listener downloads it again after the free: theirs, not owed.
        await db
            .into(db.downloadRecords)
            .insert(
              DownloadRecordsCompanion.insert(
                pid: 'bk-DDD',
                fileIndex: 0,
                essenceHash: 'again',
                etag: 'x',
                fileName: 'again.mp3',
                localPath: '/downloads/again.mp3',
                sizeBytes: 1024,
                state: 'complete',
              ),
            );

        expect(await engine.settleFree('bk-DDD'), isTrue);
        expect(await engine.pendingFrees(), isEmpty);
        expect(await pidsIn(db.downloadRecords), ['bk-DDD']);
      });

      test('a pid nothing is owed for settles at once', () async {
        expect(await engine.settleFree('tr-NONE'), isTrue);
      });
    });

    group('is written with the commit', () {
      late _FailsFreeWrites fails;
      late MirrorDatabase flaky;
      late SyncEngine eng;

      setUp(() {
        allowSecondMirror();
        fails = _FailsFreeWrites();
        flaky = MirrorDatabase(
          DatabaseConnection(NativeDatabase.memory().interceptWith(fails)),
        );
        eng = SyncEngine(
          db: flaky,
          repository: repo,
          channelFactory: neverConnects(),
        );
      });

      tearDown(() async {
        eng.dispose();
        await flaky.close();
      });

      test('a tombstone commits with its promise or not at all', () async {
        repo.catalogPages.add(
          CatalogSyncPage(entries: [up('tr-AAA', 'Alpha')], nextSince: 'cur-1'),
        );
        await eng.pullCatalog();
        await holdIn(flaky, 'tr-AAA');

        fails.armed = true;
        repo.catalogPages.add(
          CatalogSyncPage(
            entries: [tombstone('tr-AAA', 'removed')],
            nextSince: 'cur-2',
          ),
        );
        await expectLater(eng.pullCatalog(), throwsStateError);
        expect(
          (await flaky.select(flaky.mirrorItems).get()).map((r) => r.pid),
          ['tr-AAA'],
          reason: 'the drop went with the promise that could not be kept',
        );

        // The cursor did not move, so the tombstone comes again, and lands.
        fails.armed = false;
        repo.catalogPages.add(
          CatalogSyncPage(
            entries: [tombstone('tr-AAA', 'removed')],
            nextSince: 'cur-2',
          ),
        );
        await eng.pullCatalog();
        expect(await flaky.select(flaky.mirrorItems).get(), isEmpty);
        expect(await eng.pendingFrees(), ['tr-AAA']);
      });

      test('a snapshot commits with its promises or not at all', () async {
        repo.catalogPages.add(
          CatalogSyncPage(
            entries: [up('tr-AAA', 'Alpha'), up('tr-BBB', 'Bravo')],
            nextSince: 'cur-1',
          ),
        );
        await eng.pullCatalog();
        await holdIn(flaky, 'tr-BBB');
        repo.removedForGood.add('tr-BBB');

        fails.armed = true;
        repo
          ..resetCatalogOnce = true
          ..catalogPages.add(
            CatalogSyncPage(
              entries: [up('tr-AAA', 'Alpha')],
              nextSince: 'cur-9',
            ),
          );
        await expectLater(eng.pullCatalog(), throwsStateError);

        expect(
          (await flaky.select(flaky.mirrorItems).get()).map((r) => r.pid),
          unorderedEquals(['tr-AAA', 'tr-BBB']),
        );
        expect(
          (await flaky.select(flaky.syncCursors).getSingle()).catalogSince,
          isNull,
          reason: 'the snapshot is taken again',
        );
      });
    });

    test('work given to beforeSync finishes before a frame pulls', () async {
      late void Function(String) deliver;
      final framed = SyncEngine(
        db: db,
        repository: repo,
        channelFactory: capturingFrames((sink) => deliver = sink),
      );
      addTearDown(framed.dispose);
      framed.start();
      final gate = Completer<void>();
      var ran = false;
      unawaited(
        framed.beforeSync(() async {
          await gate.future;
          ran = true;
        }),
      );

      deliver(jsonEncode({'type': 'invalidate', 'topic': 'catalog'}));
      await pumpEventQueue();
      expect(ran, isFalse);
      expect(repo.catalogCalls, 0, reason: 'the pull waits behind it');

      gate.complete();
      await pumpEventQueue();
      expect(ran, isTrue);
      expect(repo.catalogCalls, greaterThan(0));
    });
  });

  group('a delta that held nothing', () {
    // An artist's portrait or an album's cover is in no delta entry, so
    // the server's word that the catalog moved is all a client gets.
    test('is still a change when the server said the catalog moved', () async {
      late void Function(String) deliver;
      final framed = SyncEngine(
        db: db,
        repository: repo,
        channelFactory: capturingFrames((sink) => deliver = sink),
      );
      addTearDown(framed.dispose);
      await framed.pullCatalog();
      framed.start();
      await pumpEventQueue();
      var changes = 0;
      final sub = framed.catalogChanged.listen((_) => changes++);
      addTearDown(sub.cancel);
      final pulls = repo.catalogCalls;

      deliver(jsonEncode({'type': 'invalidate', 'topic': 'catalog'}));
      await pumpEventQueue();
      expect(repo.catalogCalls, pulls + 1, reason: 'the frame pulled');
      expect(changes, 1);

      deliver(jsonEncode({'type': 'invalidate', 'topic': 'user'}));
      await pumpEventQueue();
      expect(changes, 1, reason: 'another topic says nothing of the catalog');
    });

    // The server answers a subscribe that presents a cursor with a
    // catalog invalidation saying what changed after it. What changed while
    // the socket was down may be in no entry, so every answer is a change
    // but the one saying nothing in the catalog changed.

    /// A connect the server answers with [answer]: the catalog changes it
    /// reported and the catalog requests it made.
    Future<({int changes, int pulls})> connectAnswered(
      Map<String, Object?> answer,
    ) async {
      final link = _Link()..catalogAnswer = answer;
      final live = SyncEngine(
        db: db,
        repository: repo,
        channelFactory: link.factory,
      )..account = _owner;
      addTearDown(live.dispose);
      await live.pullCatalog();
      var changes = 0;
      final sub = live.catalogChanged.listen((_) => changes++);
      addTearDown(sub.cancel);
      final pulls = repo.catalogCalls;

      await live.start();
      await pumpEventQueue();
      expect(live.current.online, isTrue);
      expect(
        repo.catalogCalls,
        greaterThan(pulls),
        reason: 'every delta read was empty',
      );
      return (changes: changes, pulls: repo.catalogCalls - pulls);
    }

    Future<int> changesOnConnect(Map<String, Object?> answer) async =>
        (await connectAnswered(answer)).changes;

    // The connect's own walk pulls from the cursor it presented, so an
    // answer saying nothing changed after it asks for nothing more.
    test('pulls nothing more on a connect the server answers with nothing '
        'changed than the connect\'s own walk', () async {
      expect((await connectAnswered({'unchanged': true})).pulls, 1);
    });

    test('pulls again on a connect the server answers with nothing named, '
        'as for a genre', () async {
      expect((await connectAnswered(const {})).pulls, 2);
    });

    group('the cursor a subscribe presents', () {
      /// An engine over [link] with a mirror, counting from its start the
      /// passes it reports and the answers it says left all current. The
      /// catalog's reads hand out [cursors] in turn, the first to the
      /// snapshot that takes the mirror.
      Future<({SyncEngine live, List<int> changes, List<int> currents})>
      started(_Link link, List<String> cursors) async {
        repo.catalogPages.addAll([
          for (final since in cursors) CatalogSyncPage(nextSince: since),
        ]);
        final live = SyncEngine(
          db: db,
          repository: repo,
          channelFactory: link.factory,
        )..account = _owner;
        addTearDown(live.dispose);
        await live.pullCatalog();
        final changes = [0];
        final currents = [0];
        final subs = [
          live.catalogChanged.listen((_) => changes[0]++),
          live.catalogCurrent.listen((_) => currents[0]++),
        ];
        addTearDown(() => subs.forEach((sub) => sub.cancel()));
        await live.start();
        await pumpEventQueue();
        return (live: live, changes: changes, currents: currents);
      }

      /// The socket goes, and the next one is up and walked.
      Future<void> again(_Link link, SyncEngine live) async {
        if (link.attempts.last.closeCode == null && live.current.online) {
          link.attempts.last.drop(null);
        }
        await pumpEventQueue();
        await Future<void>.delayed(const Duration(milliseconds: 1200));
        await live.beforeSync(() async {});
        await pumpEventQueue();
        expect(live.current.online, isTrue);
      }

      /// A server whose catalog stands at [head]: a cursor there is told
      /// nothing changed, an older one that something did.
      _Link serving(String Function() head) => _Link()
        ..answerFor = (since) => since == head()
            ? {'unchanged': true, 'since': head()}
            : {'since': head()};

      test('is the one whose answer was lost when the socket before it went '
          'before its answer came', () async {
        final link = serving(() => 'cur-1')..answers = false;
        final e = await started(link, ['cur-0', 'cur-1', 'cur-1', 'cur-1']);
        expect(e.changes.single, 0);
        link.answers = true;
        await again(link, e.live);
        expect(link.attempts, hasLength(2));
        expect(e.changes.single, 1);
        expect(link.presented, ['cur-0', 'cur-0']);
        expect(e.currents.single, 0);
      });

      test('is the one whose answer was not acted on when the pull that '
          'answer prompted failed', () async {
        final link = serving(() => 'cur-1');
        repo
          ..catalogFault = const WaxDeckApiException(
            code: 'internal',
            message: 'down',
            statusCode: 503,
          )
          // The snapshot, the connect's walk, then the answer's pull.
          ..catalogFaultOnCall = repo.catalogAsks + 3;
        final e = await started(link, ['cur-0', 'cur-1', 'cur-1', 'cur-1']);
        expect(e.changes.single, 0, reason: 'the answer\'s pull failed');
        await again(link, e.live);
        expect(link.attempts, hasLength(2));
        expect(e.changes.single, 1);
        expect(link.presented, ['cur-0', 'cur-0']);
      });

      test('is where the answer before it covered once that answer was acted '
          'on', () async {
        final link = serving(() => 'cur-1');
        final e = await started(link, ['cur-0', 'cur-1', 'cur-1', 'cur-1']);
        expect(e.changes.single, 1, reason: 'the answer\'s pull');
        await again(link, e.live);
        expect(link.attempts, hasLength(2));
        expect(e.changes.single, 1);
        expect(e.currents.single, 1);
        expect(link.presented, ['cur-0', 'cur-1']);
      });

      test('is where an answer saying nothing changed covered, past rows '
          'of users\' own state', () async {
        final link = _Link()
          ..answerFor = (_) => {'unchanged': true, 'since': 'cur-9'};
        final e = await started(link, ['cur-0', 'cur-1', 'cur-1']);
        await again(link, e.live);
        expect(e.changes.single, 0);
        expect(link.presented, ['cur-0', 'cur-9']);
      });

      /// The session ends and [next] signs in on the same engine, as the
      /// app does it: stopped, the account cleared, then named and started.
      Future<void> signIn(SyncEngine live, String next) async {
        await live.stop();
        live.account = null;
        live.account = next;
        await live.start();
        await pumpEventQueue();
        expect(live.current.online, isTrue);
      }

      test('is none for an account that signs in after another, and its own '
          'once its first walk has run', () async {
        var head = 'cur-1';
        final link = serving(() => head);
        final e = await started(link, [
          'cur-0',
          'cur-1',
          'cur-1',
          'cur-2',
          'cur-2',
        ]);
        expect(link.subscribed, ['cur-0']);
        head = 'cur-2';
        await signIn(e.live, 'us-2');
        expect(link.subscribed, ['cur-0', null]);
        await again(link, e.live);
        expect(link.subscribed, ['cur-0', null, 'cur-2']);
        expect(e.currents.single, 1, reason: 'answered nothing changed');
      });

      test('is where the snapshot stands for an account whose first walk '
          're-mirrors', () async {
        final link = serving(() => 'cur-5');
        final e = await started(link, [
          'cur-0',
          'cur-1',
          'cur-1',
          'cur-5',
          'cur-5',
        ]);
        repo.resetCatalogOnce = true;
        await signIn(e.live, 'us-2');
        await again(link, e.live);
        expect(link.subscribed, ['cur-0', null, 'cur-5']);
        expect(e.currents.single, 1);
      });

      /// A second engine over the same mirror for [owner], as a process
      /// that starts again.
      SyncEngine relaunched(_Link link, String owner) {
        final live = SyncEngine(
          db: db,
          repository: repo,
          channelFactory: link.factory,
        )..account = owner;
        addTearDown(live.dispose);
        return live;
      }

      test('is none for a process that starts on a mirror another account '
          'walked last, and its own once its first walk has run', () async {
        var head = 'cur-1';
        final link = serving(() => head);
        final e = await started(link, [
          'cur-0',
          'cur-1',
          'cur-1',
          'cur-2',
          'cur-2',
        ]);
        await e.live.stop();
        head = 'cur-2';
        final next = relaunched(link, 'us-2');
        await next.start();
        await pumpEventQueue();
        expect(link.subscribed, ['cur-0', null]);
        await again(link, next);
        expect(link.subscribed, ['cur-0', null, 'cur-2']);
      });

      test('is the mirror\'s for a process that starts on a mirror the same '
          'account walked last', () async {
        final link = serving(() => 'cur-1');
        final e = await started(link, ['cur-0', 'cur-1', 'cur-1', 'cur-1']);
        await e.live.stop();
        final next = relaunched(link, _owner);
        await next.start();
        await pumpEventQueue();
        expect(link.subscribed, ['cur-0', 'cur-1']);
      });

      test('is not seeded by a walk the last account left queued when the '
          'next signs in', () async {
        final link = serving(() => 'cur-b')..answers = false;
        repo.catalogPages.addAll([
          for (final since in ['cur-0', 'cur-a', 'cur-b', 'cur-b'])
            CatalogSyncPage(nextSince: since),
        ]);
        final live = relaunched(link, _owner);
        await live.pullCatalog();
        repo.catalogGate = Completer<void>();
        await live.start();
        await pumpEventQueue();
        // The last account's walk waits on its catalog read.
        await signIn(live, 'us-2');
        repo.catalogGate!.complete();
        await pumpEventQueue();
        await live.beforeSync(() async {});
        link.answers = true;
        await again(link, live);
        expect(link.subscribed, ['cur-0', null, 'cur-b']);
      });

      test('is not seeded by a re-mirror the last account left queued when '
          'the next signs in', () async {
        final link = serving(() => 'cur-b')..answers = false;
        repo.catalogPages.addAll([
          for (final since in ['cur-0', 'cur-a', 'cur-b', 'cur-b'])
            CatalogSyncPage(nextSince: since),
        ]);
        final live = relaunched(link, _owner);
        await live.pullCatalog();
        repo
          ..catalogGate = Completer<void>()
          ..resetCatalogOnce = true;
        await live.start();
        await pumpEventQueue();
        await signIn(live, 'us-2');
        repo.catalogGate!.complete();
        await pumpEventQueue();
        await live.beforeSync(() async {});
        link.answers = true;
        await again(link, live);
        expect(link.subscribed, ['cur-0', null, 'cur-b']);
      });

      test('is kept through a stop and start under one account, as a '
          'session in doubt restarts the engine', () async {
        final link = serving(() => 'cur-1');
        final e = await started(link, ['cur-0', 'cur-1', 'cur-1', 'cur-1']);
        await e.live.stop();
        // The preference controller names the account on every build.
        e.live.account = _owner;
        await e.live.start();
        await pumpEventQueue();
        expect(link.subscribed, ['cur-0', 'cur-1']);
        expect(e.currents.single, 1);
      });

      // Its own position: the server binds a cursor to its account's grants,
      // so this one is still servable, and what it answers is at worst a
      // pass over lists the sign-in read afresh.
      test(
        'is the account\'s own when the same account signs in again',
        () async {
          final link = serving(() => 'cur-1');
          final e = await started(link, ['cur-0', 'cur-1', 'cur-1', 'cur-1']);
          await signIn(e.live, _owner);
          expect(link.subscribed, ['cur-0', 'cur-1']);
          expect(e.currents.single, 1);
        },
      );

      test('is not where a walk pulled to past a change whose frame the '
          'socket went before', () async {
        var head = 'cur-0';
        final link = serving(() => head);
        // The connect's walk pulls past an artist's row, which no entry
        // carries.
        final e = await started(link, ['cur-0', 'cur-1', 'cur-1', 'cur-1']);
        expect(e.currents.single, 1, reason: 'answered nothing changed');
        expect(e.changes.single, 0, reason: 'the walk saw no entry');
        head = 'cur-1';
        await again(link, e.live);
        expect(link.attempts, hasLength(2));
        expect(e.changes.single, 1);
        expect(link.presented, ['cur-0', 'cur-0']);
      });
    });

    test('is no change on a connect the server answers with nothing changed '
        'after the cursor', () async {
      expect(await changesOnConnect({'unchanged': true}), 0);
    });

    test('is a change on a connect the server answers with a change, as for '
        'a genre', () async {
      expect(await changesOnConnect(const {}), 1);
    });

    test('is a change on a connect the server answers with unchanged that '
        'does not read as true', () async {
      expect(await changesOnConnect({'unchanged': 'true'}), 1);
    });

    test(
      'is a change for a frame after an answer with nothing changed',
      () async {
        final link = _Link()..catalogAnswer = {'unchanged': true};
        final live = SyncEngine(
          db: db,
          repository: repo,
          channelFactory: link.factory,
        )..account = _owner;
        addTearDown(live.dispose);
        await live.pullCatalog();
        var changes = 0;
        final sub = live.catalogChanged.listen((_) => changes++);
        addTearDown(sub.cancel);
        await live.start();
        await pumpEventQueue();
        expect(changes, 0);

        link.attempts.last.onFrame(
          jsonEncode({'type': 'invalidate', 'topic': 'catalog'}),
        );
        await pumpEventQueue();
        expect(changes, 1);
      },
    );

    test('is no change after a pull no frame prompted', () async {
      await engine.pullCatalog();
      var changes = 0;
      final sub = engine.catalogChanged.listen((_) => changes++);
      addTearDown(sub.cancel);

      await engine.pullCatalog();
      await engine.reconcile();
      await pumpEventQueue();
      expect(changes, 0);
    });
  });

  test('the outbox replays in order with recorded times', () async {
    await engine.queueCheckpoint('tr-A', 5000);
    await engine.queueStar('tr-A', true);
    await engine.queueRating('tr-B', 80);
    await engine.flushOutbox();
    expect(repo.replayed, [
      'position:tr-A:5000:true',
      'star:tr-A:true:true',
      'rating:tr-B:80:true',
    ]);
    final left = await db.select(db.outboxMutations).get();
    expect(left, isEmpty);
  });

  test('offline mutations land in the local mirror immediately', () async {
    await engine.queueCheckpoint('tr-A', 5000);
    await engine.queueStar('tr-A', true);
    final st = await db.select(db.mirrorPlayStates).getSingle();
    expect(st.positionMs, 5000);
    expect(st.starred, isTrue);
  });

  test('a finished item played again offline keeps its place', () async {
    Future<void> finished(String pid) => db
        .into(db.mirrorPlayStates)
        .insertOnConflictUpdate(
          MirrorPlayStatesCompanion.insert(
            pid: pid,
            positionMs: const Value(14400000),
            played: const Value(true),
            finished: const Value(true),
            playCount: const Value(1),
          ),
        );
    await finished('bk-A');
    await engine.queueCheckpoint('bk-A', 7200000, playedAgain: true);
    var st = (await engine.localPlayState('bk-A'))!;
    expect(st.positionMs, 7200000);
    expect(st.finished, isFalse);
    expect(st.played, isTrue);
    expect(st.playCount, 1);

    // Not yet far enough in to be one: the flag stands.
    await finished('bk-A');
    await engine.queueCheckpoint('bk-A', 5000);
    st = (await engine.localPlayState('bk-A'))!;
    expect(st.positionMs, 5000);
    expect(st.finished, isTrue);
  });

  test('a place saved offline carries its own time, until the server '
      'answers', () async {
    final heard = DateTime.now().subtract(const Duration(days: 3));
    for (final pid in ['bk-A', 'bk-B']) {
      await db
          .into(db.mirrorItems)
          .insert(
            MirrorItemsCompanion.insert(
              pid: pid,
              ulid: pid.substring(3),
              mediaType: 'audiobook',
              title: pid,
              durationMs: 14400000,
              sortKey: pid,
            ),
          );
    }
    await db.batch(
      (b) => b.insertAll(db.mirrorPlayStates, [
        MirrorPlayStatesCompanion.insert(
          pid: 'bk-A',
          positionMs: const Value(1000),
          starred: const Value(true),
          updatedAt: Value(heard),
        ),
        MirrorPlayStatesCompanion.insert(
          pid: 'bk-B',
          positionMs: const Value(1000),
          updatedAt: Value(heard.add(const Duration(days: 1))),
        ),
      ]),
    );

    await engine.queueCheckpoint('bk-A', 60000);
    // And one never heard before.
    await engine.queueCheckpoint('bk-C', 60000);
    for (final pid in ['bk-A', 'bk-C']) {
      final at = (await engine.localPlayState(pid))!.updatedAt;
      expect(
        at != null && DateTime.now().difference(at).inMinutes == 0,
        isTrue,
        reason: '$pid at $at',
      );
    }
    expect((await engine.localPlayState('bk-A'))!.starred, isTrue);
    expect(
      [
        for (final row in await mirrorInProgress(
          db,
          longTrack: const Duration(minutes: 30),
        ))
          row.item.pid,
      ],
      ['bk-A', 'bk-B'],
    );

    // The server's answer replaces it, whichever clock is ahead.
    final answered = DateTime.utc(2026, 7, 18);
    repo.serverPages.add(
      const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
    );
    await engine.pullServer(); // mints
    repo.serverPages.add(
      ServerSyncPage(
        userId: 'us-1',
        events: [
          ServerSyncEvent(
            kind: 'play-state',
            pid: 'bk-A',
            playState: PlayState(
              pid: 'bk-A',
              positionMs: 90000,
              played: false,
              finished: false,
              playCount: 0,
              starred: true,
              updatedAt: answered,
            ),
          ),
        ],
        nextSince: 'scur-2',
      ),
    );
    await engine.pullServer();
    final now = (await engine.localPlayState('bk-A'))!;
    expect(now.positionMs, 90000);
    expect(now.updatedAt!.isAtSameMomentAs(answered), isTrue);
  });

  test('a transient failure keeps the entry; the retry replays it', () async {
    await engine.queueCheckpoint('tr-A', 1000);
    await engine.queueStar('tr-B', true);
    repo.failNextMutations = 1;
    await expectLater(engine.flushOutbox(), throwsA(isA<Object>()));
    // The first entry failed transiently and stayed queued.
    expect(await db.select(db.outboxMutations).get(), hasLength(2));
    await engine.flushOutbox();
    expect(repo.replayed, ['position:tr-A:1000:true', 'star:tr-B:true:true']);
    expect(await db.select(db.outboxMutations).get(), isEmpty);
  });

  test('a permanently rejected entry is dropped, not wedged', () async {
    await engine.queueRating('tr-GONE', 50);
    await engine.queueStar('tr-A', true);
    await engine.flushOutbox();
    expect(repo.replayed, ['star:tr-A:true:true']);
    expect(await db.select(db.outboxMutations).get(), isEmpty);
  });

  test('queued listens flush once even when the flush repeats', () async {
    final session = ListenSession(
      sessionId: 'S1',
      pid: 'tr-A',
      startedAt: DateTime.utc(2026, 7, 18),
      msPlayed: 4000,
      finished: true,
    );
    await engine.queueListen(session);
    await engine.queueListen(session); // duplicate queue attempt
    await engine.flushOutbox();
    await engine.queueListen(session); // replay after a crash
    await engine.flushOutbox();
    expect(repo.reportedSessions, {'S1'});
    expect(repo.duplicateListens, 1); // absorbed by idempotency server-side
    expect(await db.select(db.outboxListens).get(), isEmpty);
  });

  group('a preference patch', () {
    test('lands over the document as it stands', () async {
      // Another device moved the timezone and the pins while this one
      // was offline; the patch carries only what this one changed.
      repo.prefs = const Prefs(timezone: 'Europe/Madrid', pinned: ['AL-1']);
      final flushed = engine.prefsFlushed.first;
      await engine.queuePrefsPatch({'locale': 'es'}, owner: _owner);

      await engine.flushOutbox();
      await flushed;

      expect(repo.prefsWrites, hasLength(1));
      expect(repo.prefs.timezone, 'Europe/Madrid');
      expect(repo.prefs.pinned, ['AL-1']);
      expect(repo.prefs.locale, 'es');
      expect(await engine.pendingPrefsPatch(_owner), isNull);
    });

    test('the server refuses is dropped and reported', () async {
      repo.prefsWriteError = const WaxDeckApiException(
        code: 'invalid-request',
        message: 'unknown timezone',
        statusCode: 400,
      );
      final refused = engine.prefsRefused.first;
      await engine.queuePrefsPatch({'timezone': 'Mars/Olympus'}, owner: _owner);

      await engine.flushOutbox();
      final refusal = await refused;

      expect(refusal.owner, _owner);
      expect(refusal.patch, {'timezone': 'Mars/Olympus'});
      expect(await engine.pendingPrefsPatch(_owner), isNull);
    });

    test('that fails in passing waits for the next flush', () async {
      repo.prefsWriteError = const WaxDeckApiException(
        code: 'internal',
        message: 'transient',
        statusCode: 500,
      );
      await engine.queuePrefsPatch({'locale': 'es'}, owner: _owner);

      await expectLater(
        engine.flushOutbox(),
        throwsA(isA<WaxDeckApiException>()),
      );
      expect(await engine.pendingPrefsPatch(_owner), {'locale': 'es'});

      repo.prefsWriteError = null;
      await engine.flushOutbox();
      expect(repo.prefs.locale, 'es');
    });

    test('that no longer reads is dropped, not wedged', () async {
      // Written by a build that spelled a field some other way. Nothing
      // will ever read it, and a flush that threw on it would never get
      // past it to the rest of the queue.
      await db
          .into(db.outboxMutations)
          .insert(
            OutboxMutationsCompanion.insert(
              kind: 'prefs',
              pid: _owner,
              recordedAt: DateTime.utc(2026, 9, 27),
              payload: const Value('{"crossfadeSeconds": "loud"}'),
            ),
          );
      await engine.queueCheckpoint('tr-A', 1000);
      final refused = engine.prefsRefused.first;

      await engine.flushOutbox();
      await refused;

      expect(repo.prefsWrites, isEmpty);
      expect(repo.replayed, ['position:tr-A:1000:true']);
      expect(await db.select(db.outboxMutations).get(), isEmpty);
    });

    test('queued while connected is sent without a reconnect', () async {
      // A patch queued with the socket up would otherwise wait for the
      // next reconnect, and every write after it would queue behind it.
      final live = SyncEngine(
        db: db,
        repository: repo,
        channelFactory: _connects(),
      )..account = _owner;
      addTearDown(live.dispose);
      await live.start();
      await pumpEventQueue();
      expect(live.current.online, isTrue);

      final flushed = live.prefsFlushed.first;
      await live.queuePrefsPatch({'locale': 'es'}, owner: _owner);
      await flushed;

      expect(repo.prefs.locale, 'es');
    });

    test('a change queued while one is out waits for the next flush', () async {
      // The flush sends what it read; a change made while it was out is
      // merged into the waiting entry and is not answered by it.
      await engine.queuePrefsPatch({
        'pinned': ['AL-1'],
      }, owner: _owner);
      final gate = repo.prefsReadGate = Completer<void>();
      final flushing = engine.flushOutbox();
      await pumpEventQueue();

      await engine.queuePrefsPatch({'locale': 'es'}, owner: _owner);
      gate.complete();
      await flushing;

      expect(repo.prefs.pinned, ['AL-1']);
      expect(await engine.pendingPrefsPatch(_owner), {'locale': 'es'});
    });

    test('a refusal keeps what was queued while it was out', () async {
      await engine.queuePrefsPatch({'timezone': 'Mars/Olympus'}, owner: _owner);
      repo.prefsWriteError = const WaxDeckApiException(
        code: 'invalid-request',
        message: 'unknown timezone',
        statusCode: 400,
      );
      final gate = repo.prefsReadGate = Completer<void>();
      final flushing = engine.flushOutbox();
      await pumpEventQueue();

      await engine.queuePrefsPatch({'locale': 'es'}, owner: _owner);
      gate.complete();
      await flushing;

      expect(await engine.pendingPrefsPatch(_owner), {'locale': 'es'});
    });

    test('that is not an object reads as nothing waiting', () async {
      await db
          .into(db.outboxMutations)
          .insert(
            OutboxMutationsCompanion.insert(
              kind: 'prefs',
              pid: _owner,
              recordedAt: DateTime.utc(2026, 9, 27),
              payload: const Value('not json'),
            ),
          );

      expect(await engine.pendingPrefsPatch(_owner), isNull);
      await engine.queuePrefsPatch({'locale': 'es'}, owner: _owner);
      expect(await engine.pendingPrefsPatch(_owner), {'locale': 'es'});
    });

    test('sent after the mirror closed raises nothing', () async {
      allowSecondMirror();
      // Teardown can close the mirror under a flush a write scheduled;
      // an error escaping that unawaited flush has no handler.
      final mirror = MirrorDatabase(
        DatabaseConnection(NativeDatabase.memory()),
      );
      final live = SyncEngine(
        db: mirror,
        repository: repo,
        channelFactory: _connects(),
      )..account = _owner;
      addTearDown(live.dispose);
      await live.start();
      await pumpEventQueue();
      final gate = repo.prefsReadGate = Completer<void>();
      await live.queuePrefsPatch({'locale': 'es'}, owner: _owner);
      await pumpEventQueue();

      await mirror.close();
      gate.complete();
      await pumpEventQueue();
    });

    test('waits for its own account', () async {
      // The outbox outlives a session, so a patch one account left behind
      // is not the next account's to send: it goes out when its own
      // account is back.
      await engine.queuePrefsPatch({'locale': 'es'}, owner: _owner);
      engine.account = 'us-2';

      await engine.flushOutbox();
      expect(repo.prefsWrites, isEmpty);
      expect(await engine.pendingPrefsPatch('us-2'), isNull);

      engine.account = _owner;
      await engine.flushOutbox();
      expect(repo.prefs.locale, 'es');
    });

    test('a flush hands over what the server stored', () async {
      repo.prefs = const Prefs(timezone: 'Europe/Madrid');
      final flushed = engine.prefsFlushed.first;
      await engine.queuePrefsPatch({'locale': 'es'}, owner: _owner);

      await engine.flushOutbox();
      final flush = await flushed;

      expect(flush.owner, _owner);
      expect(flush.stored.timezone, 'Europe/Madrid');
      expect(flush.stored.locale, 'es');
      expect(flush.waiting, isNull);
    });

    test('sent now, does not wait for the socket', () async {
      // The server can answer while the socket is down: a caller with a
      // reason to think so sends the waiting patch itself.
      await engine.queuePrefsPatch({'locale': 'es'}, owner: _owner);

      await engine.sendPrefs(_owner);

      expect(repo.prefs.locale, 'es');
      expect(await engine.pendingPrefsPatch(_owner), isNull);
    });

    test('sent now and failing in passing, still waits', () async {
      await engine.queuePrefsPatch({'locale': 'es'}, owner: _owner);
      repo.prefsWriteError = const WaxDeckApiException(
        code: 'transport',
        message: 'no route to host',
      );

      await expectLater(
        engine.sendPrefs(_owner),
        throwsA(isA<WaxDeckApiException>()),
      );

      expect(await engine.pendingPrefsPatch(_owner), {'locale': 'es'});
    });

    test('two sort changes queued keep both', () async {
      await engine.queuePrefsPatch({
        'listOrders': {'year': 'name'},
      }, owner: _owner);
      await engine.queuePrefsPatch({
        'listOrders': {'genre': 'count'},
      }, owner: _owner);

      expect(await engine.pendingPrefsPatch(_owner), {
        'listOrders': {'year': 'name', 'genre': 'count'},
      });
    });
  });

  test('server deltas hydrate mirrored play states', () async {
    repo.serverPages.addAll([
      const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
    ]);
    await engine.pullServer(); // mints
    repo.serverPages.add(
      const ServerSyncPage(
        userId: 'us-1',
        events: [
          ServerSyncEvent(
            kind: 'play-state',
            pid: 'tr-A',
            playState: PlayState(
              pid: 'tr-A',
              positionMs: 7000,
              played: false,
              finished: false,
              playCount: 0,
              starred: true,
            ),
          ),
          ServerSyncEvent(kind: 'mystery'),
        ],
        nextSince: 'scur-2',
      ),
    );
    await engine.pullServer();
    final st = await db.select(db.mirrorPlayStates).getSingle();
    expect(st.positionMs, 7000);
    expect(st.starred, isTrue);
    final cursors = await db.select(db.syncCursors).getSingle();
    expect(cursors.serverSince, 'scur-2');
  });

  test('a mirrored play state is announced with the state it stored', () async {
    // What the announcement is for is reacting to the state, and a
    // listener that had to read the mirror back for it paid a read per
    // checkpoint, every few seconds a player runs.
    repo.serverPages.addAll([
      const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
    ]);
    await engine.pullServer(); // mints
    final announced = <PlayStateChange>[];
    final sub = engine.playStateChanged.listen(announced.add);
    repo.serverPages.add(
      const ServerSyncPage(
        userId: 'us-1',
        events: [
          ServerSyncEvent(
            kind: 'play-state',
            pid: 'tr-A',
            playState: PlayState(
              pid: 'tr-A',
              positionMs: 7000,
              played: false,
              finished: false,
              playCount: 0,
              starred: true,
            ),
          ),
        ],
        nextSince: 'scur-2',
      ),
    );
    await engine.pullServer();
    await Future<void>.delayed(Duration.zero);
    await sub.cancel();

    expect(announced.single.pid, 'tr-A');
    expect(announced.single.state?.positionMs, 7000);
    expect(announced.single.state?.starred, isTrue);
  });

  test('entity-state markers announce their pid without mirroring', () async {
    repo.serverPages.addAll([
      const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
    ]);
    await engine.pullServer(); // mints
    final announced = <PlayStateChange>[];
    final sub = engine.playStateChanged.listen(announced.add);
    repo.serverPages.add(
      const ServerSyncPage(
        userId: 'us-1',
        events: [
          ServerSyncEvent(kind: 'entity-state', pid: 'al-A'),
          ServerSyncEvent(kind: 'entity-state', pid: 'ar-B'),
        ],
        nextSince: 'scur-2',
      ),
    );
    await engine.pullServer();
    await Future<void>.delayed(Duration.zero);
    await sub.cancel();

    // The marker is the whole payload: it invalidates the entity views
    // and writes nothing to the item mirror.
    expect(announced.map((change) => change.pid), ['al-A', 'ar-B']);
    expect(announced.map((change) => change.state), everyElement(isNull));
    expect(await db.select(db.mirrorPlayStates).get(), isEmpty);
    final cursors = await db.select(db.syncCursors).getSingle();
    expect(cursors.serverSince, 'scur-2');
  });

  test('subscription and book-settings events are skipped cleanly', () async {
    repo.serverPages.addAll([
      const ServerSyncPage(userId: 'us-1', nextSince: 'scur-1'),
    ]);
    await engine.pullServer(); // mints
    repo.serverPages.add(
      ServerSyncPage(
        userId: 'us-1',
        events: [
          ServerSyncEvent(
            kind: 'subscription',
            pid: 'pc-SHOW',
            subscription: Subscription(
              show: const PodcastShow(
                pid: 'pc-SHOW',
                title: 'The Prancing Pony Hour',
                sourceType: 'rss',
              ),
              settings: const SubscriptionSettings(),
              subscribedAt: DateTime.utc(2026, 7, 1),
            ),
          ),
          const ServerSyncEvent(
            kind: 'book-settings',
            pid: 'bk-BOOK',
            bookSettings: BookSettings(speed: 1.5),
          ),
        ],
        nextSince: 'scur-2',
      ),
    );
    await engine.pullServer();
    // Neither event touches the play-state mirror; the cursor advances.
    expect(await db.select(db.mirrorPlayStates).get(), isEmpty);
    final cursors = await db.select(db.syncCursors).getSingle();
    expect(cursors.serverSince, 'scur-2');
  });

  test('a radio frame nudges the radio listener and nothing else', () async {
    late void Function(String) deliver;
    final radioEngine = SyncEngine(
      db: db,
      repository: repo,
      channelFactory: capturingFrames((sink) => deliver = sink),
    );
    addTearDown(radioEngine.dispose);
    var radio = 0, player = 0;
    radioEngine.onRadioInvalidate = () => radio++;
    radioEngine.onPlayerInvalidate = () => player++;
    radioEngine.start();

    deliver(jsonEncode({'type': 'invalidate', 'topic': 'radio'}));
    await pumpEventQueue();

    expect(radio, 1);
    expect(player, 0, reason: 'a radio frame is not a player frame');
    // No cursor and no mirror half: the frame says a cover landed, and
    // the listener re-reads play-info rather than pulling a stream.
    expect(repo.catalogCalls, 0);
  });

  test('a failed call drops the link it was made over', () async {
    // Closing the channel cancels its own done callback, so nothing else
    // would ever say the link went: connected, and never reconnecting.
    final live = SyncEngine(
      db: db,
      repository: repo,
      channelFactory: _connects(),
    )..account = _owner;
    addTearDown(live.dispose);
    await live.queueCheckpoint('tr-A', 1000);
    repo.failNextMutations = 1;

    await live.start();
    await pumpEventQueue();

    expect(live.current.connection, isNot(SyncConnection.connected));
  });

  test('a call refused for an account the client no longer holds leaves the '
      'link up, and what it carried waits', () async {
    // The flush outlived the account it began for; the socket is the next
    // account's.
    final live = SyncEngine(
      db: db,
      repository: repo,
      channelFactory: _connects(),
    )..account = _owner;
    addTearDown(live.dispose);
    await live.queueCheckpoint('tr-A', 1000);
    repo
      ..failNextMutations = 1
      ..mutationFailure = const AccountNotHeldException();

    await live.start();
    await pumpEventQueue();

    expect(live.current.connection, SyncConnection.connected);
    expect(await db.select(db.outboxMutations).get(), hasLength(1));
  });

  test('what one account left waiting is sent only for it', () async {
    await engine.queueCheckpoint('tr-A', 1000);
    await engine.queueListen(
      ListenSession(
        sessionId: 's-1',
        pid: 'tr-A',
        startedAt: DateTime.utc(2026, 9, 1),
        msPlayed: 1000,
      ),
    );
    engine.account = 'us-2';

    await engine.flushOutbox();
    expect(repo.replayed, isEmpty);
    expect(repo.reportedSessions, isEmpty);

    engine.account = _owner;
    await engine.flushOutbox();
    expect(repo.replayed, ['position:tr-A:1000:true']);
    expect(repo.reportedSessions, {'s-1'});
  });

  group('the session the socket rides', () {
    late _Link link;
    late SyncEngine live;
    late int doubts;

    setUp(() {
      link = _Link();
      doubts = 0;
      live = SyncEngine(db: db, repository: repo, channelFactory: link.factory)
        ..account = _owner
        ..onSessionInDoubt = (() => doubts++);
    });

    tearDown(() => live.dispose());

    Future<void> connected() async {
      await live.start();
      await pumpEventQueue();
      expect(live.current.online, isTrue);
    }

    /// What an earlier sync could not get answered, and every walk asks
    /// again at its end: whether the server can put back [pid], whose
    /// download the device holds and the mirror does not list.
    Future<void> questionWaits(String pid) async {
      await keepFor(pid);
      await db
          .into(db.clientSettings)
          .insert(
            ClientSettingsCompanion.insert(
              key: 'waxdeck.sync.removedUnanswered',
              value: jsonEncode([pid]),
            ),
          );
    }

    test('a socket the server closes as ended puts it in doubt at once, and '
        'the engine keeps reconnecting', () async {
      await connected();
      expect(doubts, 0, reason: 'a first connect rides the session just read');

      link.reachable = false;
      link.attempts.last.drop(sessionEndedCloseCode);

      expect(doubts, 1, reason: 'the server said the session ended');
      expect(live.started, isTrue, reason: 'the auth layer decides that');
    });

    test('a drop and a return put nothing in doubt: the connect is reported '
        'and the walk runs at once', () async {
      var connects = 0;
      live.onConnected = () => connects++;
      await connected();
      await live.beforeSync(() async {});
      final (catalog, server) = (repo.catalogCalls, repo.serverSinces.length);

      link.attempts.last.drop(null);
      await pumpEventQueue();
      expect(live.current.online, isFalse);
      // The first reconnect is a second away.
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      await live.beforeSync(() async {});

      expect(link.attempts, hasLength(2));
      expect(
        doubts,
        0,
        reason: 'a bearer token cannot change hands across a drop',
      );
      expect(connects, 2);
      expect(live.current.online, isTrue);
      // The walk, and the pulls of what the server invalidates on the
      // resubscribe.
      expect(repo.catalogCalls, catalog + 2);
      expect(repo.serverSinces, hasLength(server + 2));
    });

    test('a reconnect the server refuses for want of a session puts it in '
        'doubt at once', () async {
      await connected();

      link.refusal = const UpgradeRefused(401);
      link.attempts.last.drop(null);
      await pumpEventQueue();
      expect(doubts, 0, reason: 'a drop says nothing about the session');

      await Future<void>.delayed(const Duration(milliseconds: 1200));
      expect(link.attempts, hasLength(2));
      expect(doubts, 1, reason: 'the server said there is no session');
      expect(live.started, isTrue, reason: 'the auth layer decides that');
    });

    for (final (failure, why) in <(Object, String)>[
      (
        const SocketException('connection refused'),
        'a link that reached nobody',
      ),
      (
        TimeoutException('the sync channel did not finish connecting'),
        'an upgrade that never finished',
      ),
      (const UpgradeRefused(403), 'a refusal that is not about the session'),
      (const UpgradeRefused(502), 'a proxy whose server is down'),
    ]) {
      test('a reconnect that fails with $failure says nothing of the '
          'session', () async {
        await connected();

        link.refusal = failure;
        link.attempts.last.drop(null);
        await Future<void>.delayed(const Duration(milliseconds: 1200));
        expect(link.attempts, hasLength(2));
        await Future<void>.delayed(const Duration(milliseconds: 2200));
        expect(link.attempts, hasLength(3));

        expect(doubts, 0, reason: why);
        expect(live.started, isTrue);
      });
    }

    for (final failure in const [
      WaxDeckApiException(
        code: 'internal',
        message: 'the database is locked',
        statusCode: 500,
      ),
      // A proxy's own sign-in in front of the server.
      WaxDeckApiException(
        code: 'transport',
        message: 'Unauthorized',
        statusCode: 401,
      ),
    ]) {
      test('a server that takes the socket and fails every pull with '
          '${failure.statusCode} is tried again after 1, 2 and 4 seconds, '
          'not every second', () async {
        await connected();
        await live.beforeSync(() async {});

        repo.catalogFault = failure;
        link.attempts.last.drop(null);
        // The link had carried a whole walk, so the first wait is a second.
        await Future<void>.delayed(const Duration(milliseconds: 1200));
        expect(link.attempts, hasLength(2));
        await Future<void>.delayed(const Duration(milliseconds: 2200));
        expect(link.attempts, hasLength(3), reason: 'two seconds on');
        await Future<void>.delayed(const Duration(milliseconds: 3200));
        expect(link.attempts, hasLength(3), reason: 'not yet four seconds on');
        await Future<void>.delayed(const Duration(milliseconds: 800));
        expect(link.attempts, hasLength(4));
        expect(live.started, isTrue);
      });
    }

    test('the network back while it waits to reconnect connects now, and '
        'its waits start over', () async {
      link.reachable = false;
      await live.start();
      await pumpEventQueue();
      // A second, then two: the next wait would be four.
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      expect(link.attempts, hasLength(2));

      live.networkBack();
      await pumpEventQueue();
      expect(link.attempts, hasLength(3), reason: 'at once');
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      expect(link.attempts, hasLength(4), reason: 'a second on, not four');

      link.reachable = true;
      live.networkBack();
      await pumpEventQueue();
      expect(link.attempts, hasLength(5));
      expect(live.current.online, isTrue);
    });

    test(
      'the network back leaves a socket that is up, or on its way, be',
      () async {
        await connected();
        live.networkBack();
        await pumpEventQueue();
        expect(link.attempts, hasLength(1));

        final gate = link.gate = Completer<void>();
        link.attempts.last.drop(null);
        await Future<void>.delayed(const Duration(milliseconds: 1200));
        expect(link.attempts, hasLength(2), reason: 'its reconnect, held');
        live.networkBack();
        await pumpEventQueue();
        expect(link.attempts, hasLength(2));
        link.gate = null;
        gate.complete();
        await pumpEventQueue();
        expect(live.current.online, isTrue);
      },
    );

    test(
      'the network back says whether the socket stood up through it',
      () async {
        await connected();
        expect(live.networkBack(), isTrue, reason: 'nothing comes to catch up');

        link.reachable = false;
        link.attempts.last.drop(null);
        await pumpEventQueue();
        expect(live.networkBack(), isFalse, reason: 'it tries now');
        await pumpEventQueue();
        expect(link.attempts, hasLength(2));

        final gate = link.gate = Completer<void>();
        link.reachable = true;
        expect(live.networkBack(), isFalse, reason: 'it tries now');
        await pumpEventQueue();
        expect(live.networkBack(), isFalse, reason: 'it is on its way up');
        link.gate = null;
        gate.complete();
        await pumpEventQueue();
        expect(live.current.online, isTrue);
        expect(live.networkBack(), isTrue);
      },
    );

    test('a walk that goes through starts the waits over: the next drop is '
        'tried again a second later', () async {
      await connected();
      await live.beforeSync(() async {});

      // A link whose walk fails, so the next wait is two seconds; the walk
      // over the one after goes through.
      repo.catalogFault = const WaxDeckApiException(
        code: 'internal',
        message: 'the database is locked',
        statusCode: 500,
      );
      link.attempts.last.drop(null);
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      expect(link.attempts, hasLength(2));
      repo.catalogFault = null;
      await Future<void>.delayed(const Duration(milliseconds: 2200));
      expect(link.attempts, hasLength(3));
      await live.beforeSync(() async {});
      expect(live.current.online, isTrue);

      link.attempts.last.drop(null);
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      expect(link.attempts, hasLength(4), reason: 'a second on, not four');
      expect(live.current.online, isTrue);
    });

    test('a walk that breaks on the question it puts last is tried again '
        'after 1, 2 and 4 seconds, not every second', () async {
      await connected();
      await live.beforeSync(() async {});
      await questionWaits('tr-BBB');

      repo.removedError = StateError('a reply that does not parse');
      link.attempts.last.drop(null);
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      expect(link.attempts, hasLength(2));
      expect(repo.removedAsked, hasLength(1), reason: 'the walk reached it');
      await Future<void>.delayed(const Duration(milliseconds: 2200));
      expect(link.attempts, hasLength(3), reason: 'two seconds on');
      await Future<void>.delayed(const Duration(milliseconds: 3200));
      expect(link.attempts, hasLength(3), reason: 'not yet four seconds on');
      await Future<void>.delayed(const Duration(milliseconds: 800));
      expect(link.attempts, hasLength(4));
      expect(live.started, isTrue);
    });

    test('a walk is reported through once the question it puts last is '
        'answered, and not when that question is refused', () async {
      // How many questions the server had when each walk was reported.
      final through = <int>[];
      live.onReconciled = () => through.add(repo.removedAsked.length);
      await connected();
      await live.beforeSync(() async {});
      expect(through, [0], reason: 'nothing waited to be asked');

      await questionWaits('tr-BBB');
      // The server cannot say yet, so the question waits for the next walk.
      repo.removedError = const WaxDeckApiException(
        code: 'catalog-maintenance',
        message: 'busy',
        statusCode: 503,
      );
      await live.beforeSync(live.reconcile);
      expect(through, [0, 1], reason: 'once it was put, not before');

      repo.removedError = const WaxDeckApiException(
        code: 'unauthenticated',
        message: 'no valid session or token was presented',
        statusCode: 401,
      );
      await live.beforeSync(live.reconcile);
      expect(repo.removedAsked, hasLength(2));
      expect(live.started, isFalse);
      expect(through, [0, 1]);
    });

    test('a walk whose pull fails leaves the engine offline until the next '
        'attempt, and its last sync time where it was', () async {
      await connected();
      await live.beforeSync(() async {});
      final synced = live.current.lastSyncAt;
      expect(synced, isA<DateTime>());

      repo.catalogFault = const WaxDeckApiException(
        code: 'internal',
        message: 'the database is locked',
        statusCode: 500,
      );
      link.attempts.last.drop(null);
      // The reconnect a second on comes up, and its walk fails.
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      await live.beforeSync(() async {});
      await pumpEventQueue();
      expect(link.attempts, hasLength(2));
      expect((live.current.online, live.current.lastSyncAt), (false, synced));

      // The attempt after it, two seconds on, goes through.
      repo.catalogFault = null;
      await Future<void>.delayed(const Duration(milliseconds: 1500));
      expect(link.attempts, hasLength(2));
      expect(live.current.online, isFalse, reason: 'until that attempt');
      await Future<void>.delayed(const Duration(milliseconds: 700));
      await live.beforeSync(() async {});
      expect(link.attempts, hasLength(3));
      expect(live.current.online, isTrue);
      expect(live.current.lastSyncAt!.isAfter(synced!), isTrue);
    });

    test('started again after a stop, its first failed connect waits a '
        'second, not the delay the outage had grown to', () async {
      link.reachable = false;
      await live.start();
      await pumpEventQueue();
      // Down a while: the waits between attempts grow to four seconds, and
      // the one after the third failure would be eight.
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      await Future<void>.delayed(const Duration(milliseconds: 2200));
      expect(link.attempts, hasLength(3));

      await live.stop();
      await live.start();
      await pumpEventQueue();
      expect(link.attempts, hasLength(4));

      await Future<void>.delayed(const Duration(milliseconds: 1200));
      expect(link.attempts, hasLength(5), reason: 'a second after, not eight');
    });

    test('a pull the server refuses for want of a session says so, and '
        'stops', () async {
      var expired = 0;
      live.onAuthExpired = () => expired++;
      await connected();
      await live.beforeSync(() async {});

      repo.catalogFault = const WaxDeckApiException(
        code: 'unauthenticated',
        message: 'no valid session or token was presented',
        statusCode: 401,
      );
      await live.pullCatalog();
      await pumpEventQueue();

      expect(expired, 1);
      expect(live.started, isFalse);
    });

    test('a pull refused with a 401 in no words of the server\'s is a '
        'failure like any other: offline, and connecting again', () async {
      var expired = 0;
      live.onAuthExpired = () => expired++;
      await connected();
      await live.beforeSync(() async {});

      // A proxy's own sign-in in front of the server.
      repo.catalogFault = const WaxDeckApiException(
        code: 'transport',
        message: 'Unauthorized',
        statusCode: 401,
      );
      await live.pullCatalog();
      await pumpEventQueue();
      expect(expired, 0);
      expect(live.started, isTrue);
      expect(live.current.online, isFalse);

      repo.catalogFault = null;
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      expect(link.attempts, hasLength(2));
      expect(live.current.online, isTrue);
    });

    test('a sync that breaks on connect gives up the socket it came up on, '
        'and comes back on another', () async {
      repo.catalogFault = StateError('the disk is full');

      await live.start();
      await pumpEventQueue();
      expect(live.current.online, isFalse);
      expect(
        link.attempts.single.send('{}'),
        isFalse,
        reason: 'a socket given up on is closed, not left to deliver frames',
      );

      repo.catalogFault = null;
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      expect(link.attempts, hasLength(2));
      expect(live.current.online, isTrue);
    });

    test('a connect that resolves after stop() reports nothing', () async {
      final gate = link.gate = Completer<void>();
      var connects = 0;
      live.onConnected = () => connects++;

      await live.start();
      await live.stop();
      gate.complete();
      await pumpEventQueue();

      expect(live.current.online, isFalse);
      expect(connects, 0);
      expect(repo.serverSinces, isEmpty, reason: 'and syncs nothing');
      expect(
        link.attempts.single.send('{}'),
        isFalse,
        reason: 'the socket that came up for nobody is closed',
      );
    });

    test('an engine started again while its stop still closes the socket '
        'keeps the new one', () async {
      await connected();
      final closing = link.closeGate = Completer<void>();

      final stopped = live.stop();
      // The session stood after all.
      link.closeGate = null;
      await live.start();
      closing.complete();
      await stopped;
      await pumpEventQueue();

      expect(live.started, isTrue);
      expect(link.attempts, hasLength(2));
      expect(live.current.online, isTrue);
      expect(live.sendControl(const {'type': 'ping'}), isTrue);
    });
  });

  group('whether the engine is past a failure', () {
    late _Link link;
    late SyncEngine live;
    late List<(SyncConnection, bool)> said;
    late StreamSubscription<SyncStatus> heard;

    (SyncConnection, bool) now() =>
        (live.current.connection, live.current.retrying);

    setUp(() {
      link = _Link();
      said = [];
      live = SyncEngine(db: db, repository: repo, channelFactory: link.factory)
        ..account = _owner;
      heard = live.status.listen(
        (status) => said.add((status.connection, status.retrying)),
      );
    });

    tearDown(() async {
      await heard.cancel();
      live.dispose();
    });

    /// The reconnect a second after a failure, held at its connect.
    Future<Completer<void>> retryHeld() async {
      final gate = link.gate = Completer<void>();
      final before = link.attempts.length;
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      expect(link.attempts, hasLength(before + 1));
      return gate;
    }

    test('a first connect still out has failed nothing', () async {
      final gate = link.gate = Completer<void>();
      expect(now(), (SyncConnection.offline, false), reason: 'never started');

      await live.start();
      await pumpEventQueue();
      expect(now(), (SyncConnection.connecting, false));

      gate.complete();
      await pumpEventQueue();
      expect(now(), (SyncConnection.connected, false));
      expect(said.where((status) => status.$2), isEmpty);
    });

    test('a connect that fails is one through the wait and the retry, until '
        'a connect answers', () async {
      link.reachable = false;
      await live.start();
      await pumpEventQueue();
      expect(now(), (SyncConnection.offline, true));

      final gate = await retryHeld();
      expect(now(), (SyncConnection.connecting, true));

      link.reachable = true;
      gate.complete();
      await pumpEventQueue();
      expect(now(), (SyncConnection.connected, false));
      // Nothing between the failure and the connect said otherwise.
      final failed = said.indexOf((SyncConnection.offline, true));
      final up = said.indexOf((SyncConnection.connected, false));
      expect(failed, greaterThan(-1));
      expect(
        said.sublist(failed, up),
        everyElement(
          isA<(SyncConnection, bool)>().having((s) => s.$2, 'retrying', true),
        ),
      );
    });

    test('a link that drops goes straight to offline, and is one until the '
        'socket is up again', () async {
      await live.start();
      await pumpEventQueue();
      expect(now(), (SyncConnection.connected, false));

      link.attempts.last.drop(null);
      expect(now(), (SyncConnection.offline, true));

      final gate = await retryHeld();
      expect(now(), (SyncConnection.connecting, true));

      gate.complete();
      await pumpEventQueue();
      expect(now(), (SyncConnection.connected, false));
    });

    test('a socket the server closes as ended is none: the server answered, '
        'and the session is put in doubt all the same', () async {
      var doubts = 0;
      live.onSessionInDoubt = () => doubts++;
      await live.start();
      await pumpEventQueue();
      expect(now(), (SyncConnection.connected, false));

      link.attempts.last.drop(sessionEndedCloseCode);
      expect(now(), (SyncConnection.offline, false));
      expect(doubts, 1);

      final gate = await retryHeld();
      expect(now(), (SyncConnection.connecting, false));
      expect(said.where((status) => status.$2), isEmpty);

      gate.complete();
      await pumpEventQueue();
      expect(now(), (SyncConnection.connected, false));
    });

    test('a reconnect refused for want of a session is none, and ends the '
        'one the drop before it began', () async {
      var doubts = 0;
      live.onSessionInDoubt = () => doubts++;
      await live.start();
      await pumpEventQueue();

      link.attempts.last.drop(null);
      expect(now(), (SyncConnection.offline, true));
      expect(doubts, 0);

      link.refusal = const UpgradeRefused(401);
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      expect(link.attempts, hasLength(2));
      expect(now(), (SyncConnection.offline, false));
      expect(doubts, 1);
      expect(live.started, isTrue);
    });

    test('a start told the server was out of reach, whose connect the server '
        'refuses for want of a session, is none from that answer', () async {
      var doubts = 0;
      live.onSessionInDoubt = () => doubts++;
      link.refusal = const UpgradeRefused(401);
      await live.start(unreached: true);
      await pumpEventQueue();
      expect(said, [
        (SyncConnection.connecting, true),
        (SyncConnection.offline, false),
      ]);
      expect(doubts, 1);
    });

    for (final (failure, what) in <(Object, String)>[
      (const SocketException('connection refused'), 'refused'),
      (
        TimeoutException('the sync channel did not finish connecting'),
        'timed out',
      ),
      (const UpgradeRefused(502), 'answered by a proxy whose server is down'),
    ]) {
      test('a link that drops and a reconnect $what are one, through the '
          'wait, until a connect answers', () async {
        var doubts = 0;
        live.onSessionInDoubt = () => doubts++;
        await live.start();
        await pumpEventQueue();

        link.attempts.last.drop(null);
        expect(now(), (SyncConnection.offline, true));

        link.refusal = failure;
        await Future<void>.delayed(const Duration(milliseconds: 1200));
        expect(link.attempts, hasLength(2));
        expect(now(), (SyncConnection.offline, true));

        // The next wait is two seconds.
        link.refusal = null;
        final gate = link.gate = Completer<void>();
        await Future<void>.delayed(const Duration(milliseconds: 2200));
        expect(link.attempts, hasLength(3));
        expect(now(), (SyncConnection.connecting, true));
        gate.complete();
        await pumpEventQueue();
        expect(now(), (SyncConnection.connected, false));
        expect(doubts, 0);
      });

      test('a first connect $what is one', () async {
        link.refusal = failure;
        await live.start();
        await pumpEventQueue();
        expect(now(), (SyncConnection.offline, true));
      });
    }

    test('a stop is none, and the start after it has failed nothing', () async {
      link.reachable = false;
      await live.start();
      await pumpEventQueue();
      expect(now(), (SyncConnection.offline, true));

      await live.stop();
      expect(now(), (SyncConnection.offline, false));

      link.gate = Completer<void>();
      await live.start();
      expect(now(), (SyncConnection.connecting, false));
    });

    test('a start in the turn of a stop has failed nothing either', () async {
      link.reachable = false;
      await live.start();
      await pumpEventQueue();
      expect(now(), (SyncConnection.offline, true));

      link.gate = Completer<void>();
      final stopped = live.stop();
      await live.start();
      expect(now(), (SyncConnection.connecting, false));
      await stopped;
      await pumpEventQueue();
      expect(now(), (SyncConnection.connecting, false));
    });

    test('a start told the server was already found out of reach is one '
        'from that start, until a connect answers', () async {
      final gate = link.gate = Completer<void>();
      await live.start(unreached: true);
      expect(now(), (SyncConnection.connecting, true));
      await pumpEventQueue();
      expect(now(), (SyncConnection.connecting, true));
      expect(said, [(SyncConnection.connecting, true)]);

      gate.complete();
      await pumpEventQueue();
      expect(now(), (SyncConnection.connected, false));
    });

    test('a start told so whose connect fails stays one, and a stop ends '
        'it: the start after it is told afresh', () async {
      link.reachable = false;
      await live.start(unreached: true);
      await pumpEventQueue();
      expect(said, [
        (SyncConnection.connecting, true),
        (SyncConnection.offline, true),
      ]);

      await live.stop();
      expect(now(), (SyncConnection.offline, false));

      link.gate = Completer<void>();
      await live.start();
      expect(now(), (SyncConnection.connecting, false));
    });

    test(
      'an engine already running is told nothing by a second start',
      () async {
        await live.start();
        await pumpEventQueue();
        expect(now(), (SyncConnection.connected, false));

        await live.start(unreached: true);
        // A walk, which says the status again.
        said.clear();
        await live.reconcile();
        await pumpEventQueue();
        expect(said, [(SyncConnection.connected, false)]);
      },
    );

    test('ends at the upgrade, not at a walk that went through: a socket '
        'that comes up over a server failing every pull reads up, then '
        'failed, at each attempt', () async {
      repo.catalogFault = const WaxDeckApiException(
        code: 'internal',
        message: 'the database is locked',
        statusCode: 500,
      );
      await live.start();
      await pumpEventQueue();
      expect(said, [
        (SyncConnection.connecting, false),
        (SyncConnection.connected, false),
        (SyncConnection.offline, true),
      ]);

      said.clear();
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      await pumpEventQueue();
      expect(link.attempts, hasLength(2));
      expect(said, [
        (SyncConnection.connecting, true),
        (SyncConnection.connected, false),
        (SyncConnection.offline, true),
      ]);
    });
  });

  test('mirrors open at once still warn after the tests that flag it off', () {
    // allowSecondMirror leaves drift's count short; this fails if the
    // check has gone blind altogether.
    final warnings = <String>[];
    final printed = driftRuntimeOptions.debugPrint;
    driftRuntimeOptions.debugPrint = warnings.add;
    addTearDown(() => driftRuntimeOptions.debugPrint = printed);
    final extra = [
      for (var i = 0; i < 3; i++)
        MirrorDatabase(DatabaseConnection(NativeDatabase.memory())),
    ];
    for (final mirror in extra) {
      addTearDown(mirror.close);
    }

    expect(warnings, isNotEmpty);
  });
}
