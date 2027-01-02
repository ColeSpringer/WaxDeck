import 'dart:async';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:path/path.dart' as p;
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

import 'sync_engine_test.dart' show ScriptedRepository, neverConnects;

const _book = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK01';
const _track = 'tr-01JZX5N8QW3F4V9T2B7KDTRACK1';

/// A transfer engine that moves no bytes and records everything: every
/// transfer starts, pauses, and finishes on the test's schedule.
class FakeTransferEngine implements TransferEnginePort {
  final _events = StreamController<TransferEvent>.broadcast();

  final started = <TransferRequest>[];
  final canceled = <String>[];
  final paused = <String>[];
  final resumed = <String>[];

  /// The URL each resume was handed.
  final resumedWith = <String>[];

  /// The speed each resume's URL was said to be at.
  final resumedAt = <int?>[];
  final described = <TransferGroup>[];

  /// Every call that touches a transfer or its notification, in order.
  final calls = <String>[];

  /// What a previous run left in the plugin's records.
  List<TrackedTransfer> tracked = <TrackedTransfer>[];
  Object? trackedError;
  var recovered = 0;

  NotificationPermission permission = NotificationPermission.granted;
  var permissionRequests = 0;

  /// Held open, a permission request waits on it.
  Completer<void>? requestGate;

  /// Ids handed out, in order.
  final ids = <String>[];

  /// Set, a paused transfer never says it stopped.
  bool stuck = false;

  /// Held open, a paused transfer has not said that it stopped yet.
  Completer<void>? stopGate;

  /// Those told to pause that nobody has waited for since.
  final _unasked = <String>{};

  /// Set, a start is refused.
  bool refuse = false;

  /// Awaited by [report] once the event has been delivered, so a test
  /// asserts against bookkeeping the manager has finished.
  Future<void> Function()? settle;

  /// Held open, [describe] waits on it: the manager's chain stops there.
  Completer<void>? describeGate;

  /// Run inside [cancel], as a writer outside the manager's chain would
  /// land: something taken up while a free is under way.
  Future<void> Function()? onCancel;

  /// The directory finished files land in, when the test has one; null, as
  /// for an engine with none. Asking for it is a call, once it is set.
  String? mediaDir;

  /// Held open, [mediaDirectory] waits on it: the manager's chain stops
  /// there.
  Completer<void>? mediaGate;

  var _next = 0;

  @override
  Stream<TransferEvent> get events => _events.stream;

  @override
  Future<List<TrackedTransfer>> trackedTransfers() async {
    calls.add('tracked');
    final error = trackedError;
    if (error != null) throw error;
    return tracked;
  }

  @override
  Future<String?> mediaDirectory() async {
    if (mediaGate case final gate?) await gate.future;
    if (mediaDir != null) calls.add('media');
    return mediaDir;
  }

  @override
  Future<void> recover() async {
    calls.add('recover');
    recovered++;
  }

  /// What it was last told of the app's place.
  bool? front;

  @override
  Future<void> inFront(bool front) async => this.front = front;

  @override
  Future<void> describe(TransferGroup group) async {
    if (describeGate case final gate?) await gate.future;
    calls.add('describe:${group.id}');
    described.add(group);
  }

  @override
  Future<String> start(TransferRequest request) async {
    if (refuse) throw StateError('refused');
    started.add(request);
    final id = 'task-${_next++}';
    calls.add('start:$id');
    ids.add(id);
    return id;
  }

  @override
  Future<void> pause(String taskId) async {
    paused.add(taskId);
    _unasked.add(taskId);
  }

  @override
  Future<void> stopped(String taskId) async {
    await stopGate?.future;
    _unasked.remove(taskId);
  }

  @override
  Future<bool> resume(
    String taskId, {
    required String url,
    int? maxKbps,
  }) async {
    if (stuck || _unasked.contains(taskId)) return false;
    resumed.add(taskId);
    resumedWith.add(url);
    resumedAt.add(maxKbps);
    return true;
  }

  @override
  Future<void> cancel(List<String> taskIds) async {
    canceled.addAll(taskIds);
    if (onCancel case final hook?) await hook();
  }

  @override
  Future<NotificationPermission> notificationPermission() async => permission;

  @override
  Future<NotificationPermission> requestNotificationPermission() async {
    permissionRequests++;
    await requestGate?.future;
    return permission = NotificationPermission.granted;
  }

  /// Reports an event and waits for the manager to act on it.
  Future<void> report(
    String taskId, {
    TransferState? state,
    double? fraction,
    String? path,
    String? pid,
    String? fileName,
    int? httpStatus,
    bool passing = false,
    bool kept = false,
  }) async {
    _events.add(
      TransferEvent(
        taskId: taskId,
        state: state,
        fraction: fraction,
        path: path,
        pid: pid,
        fileName: fileName,
        httpStatus: httpStatus,
        passing: passing,
        kept: kept,
      ),
    );
    await pumpEventQueue();
    await settle?.call();
    await pumpEventQueue();
  }

  @override
  void dispose() => _events.close();
}

/// A repository answering download-info per pid.
class _DownloadRepository extends ScriptedRepository {
  final Map<String, DownloadInfo> infoByPid = <String, DownloadInfo>{};
  final fetched = <String>[];

  /// Held open, a download-info read waits on it.
  Completer<void>? infoGate;

  /// Held open, a download-info read for that pid waits on it.
  final holdFor = <String, Completer<void>>{};

  /// Set, a download-info read fails with it.
  Object? infoError;

  @override
  Future<DownloadInfo> getDownloadInfo(String pid, {int? maxKbps}) async {
    fetched.add(pid);
    speeds.add(maxKbps);
    await (holdFor[pid] ?? infoGate)?.future;
    final error = infoError;
    if (error != null) throw error;
    final info = infoByPid[pid];
    if (info == null) {
      throw const WaxDeckApiException(code: 'not-found', message: 'no item');
    }
    return maxKbps == null ? info : _held(info, maxKbps);
  }

  /// The speed each download-info read asked for.
  final speeds = <int?>[];
}

/// [info] as the server answers it for a speed: URLs of its own.
DownloadInfo _held(DownloadInfo info, int maxKbps) => DownloadInfo(
  pid: info.pid,
  files: <DownloadFileInfo>[
    for (final f in info.files)
      DownloadFileInfo(
        url: '${f.url}?maxKbps=$maxKbps',
        mimeType: f.mimeType,
        sizeBytes: f.sizeBytes,
        fileName: f.fileName,
        essenceHash: f.essenceHash,
        etag: f.etag,
        durationMs: f.durationMs,
      ),
  ],
  expiresAt: info.expiresAt,
);

DownloadInfo _info(
  String pid, {
  required int parts,
  String hashPrefix = 'ess',
  int? durationMs = 60000,
  String etag = '1-1',
  DateTime? expiresAt,
}) => DownloadInfo(
  pid: pid,
  files: <DownloadFileInfo>[
    for (var i = 0; i < parts; i++)
      DownloadFileInfo(
        url: 'https://example.test/$pid/$i',
        mimeType: 'audio/mp4',
        sizeBytes: 4194304,
        fileName: 'part$i.m4b',
        essenceHash: '$hashPrefix$i',
        etag: etag,
        durationMs: durationMs,
      ),
  ],
  expiresAt: expiresAt ?? DateTime.utc(2026, 7, 30),
);

/// A track of a cue rip: the whole file and its window in it.
DownloadInfo _carved({int? startMs, int? endMs}) => DownloadInfo(
  pid: _track,
  files: <DownloadFileInfo>[
    const DownloadFileInfo(
      url: 'https://example.test/rip',
      mimeType: 'audio/flac',
      sizeBytes: 100,
      fileName: 'rip.flac',
      essenceHash: 'rip',
      etag: '1-1',
    ),
  ],
  spanStartMs: startMs,
  spanEndMs: endMs,
  expiresAt: DateTime.utc(2026, 7, 30),
);

const _copy = DownloadCopy(
  downloading: _downloading,
  downloaded: 'Done',
  failed: 'Failed',
  part: _part,
);

String _downloading(String progress) => 'Getting $progress';

String _part(String title, int number, int total) => '$title ($number/$total)';

/// An unfinished record for one file, as a previous run left it.
Future<void> _pending(
  MirrorDatabase db,
  String pid,
  int index, {
  String state = 'pending',
  String? server,
}) => db
    .into(db.downloadRecords)
    .insert(
      DownloadRecordsCompanion.insert(
        pid: pid,
        fileIndex: index,
        essenceHash: 'ess$index',
        etag: '1-1',
        fileName: 'ess$index.m4b',
        localPath: '',
        sizeBytes: 1,
        state: state,
        server: Value(server),
      ),
    );

/// A finished record for one file, its bytes in a file of its own.
Future<File> _complete(
  MirrorDatabase db,
  Directory dir,
  String pid,
  int index,
  String essence,
) async {
  final file = File('${dir.path}/$essence.m4b')..writeAsStringSync('audio');
  await db
      .into(db.downloadRecords)
      .insertOnConflictUpdate(
        DownloadRecordsCompanion.insert(
          pid: pid,
          fileIndex: index,
          essenceHash: essence,
          etag: '1-1',
          fileName: '$essence.m4b',
          localPath: file.path,
          sizeBytes: 5,
          state: 'complete',
        ),
      );
  return file;
}

/// A gate a test opens and shuts.
class _FakeGate implements TransferGate {
  bool opened = true;
  final _changes = StreamController<bool>.broadcast();

  /// Waited on after a move, so the manager has acted on it.
  Future<void> Function()? settle;

  @override
  Future<bool> isOpen() async => opened;

  @override
  Stream<bool> get changes => _changes.stream;

  Future<void> move({required bool open}) async {
    opened = open;
    _changes.add(open);
    await pumpEventQueue();
    await settle?.call();
  }

  void dispose() => _changes.close();
}

/// Retries a test fires by hand.
class _Timers {
  final pending = <_FakeTimer>[];

  Timer call(Duration wait, void Function() fire) {
    final timer = _FakeTimer(wait, fire);
    pending.add(timer);
    return timer;
  }
}

/// A server out of reach.
const _away = WaxDeckApiException(code: 'transport', message: 'offline');

class _FakeTimer implements Timer {
  _FakeTimer(this.wait, this._fire);

  final Duration wait;
  final void Function() _fire;
  var _active = true;

  void fire() {
    if (!_active) return;
    _active = false;
    _fire();
  }

  @override
  void cancel() => _active = false;

  @override
  bool get isActive => _active;

  @override
  int get tick => 0;
}

void main() {
  late MirrorDatabase db;
  late FakeTransferEngine engine;
  late _FakeGate gate;
  late _DownloadRepository repo;
  late _Timers timers;
  late BackgroundDownloadManager manager;
  late Directory tmp;

  /// Before the default download-info's URLs expire.
  var now = DateTime.utc(2026, 7, 29, 12);

  /// The device's download speed, in kbit/s; null for no limit.
  int? speed;

  /// When the platform was told to run the app again, and on what.
  late List<(WakeFor, Duration)> wakes;

  BackgroundDownloadManager build({
    int maxRunning = 3,
    bool Function(List<File> files)? foldsCase,
  }) {
    final built = BackgroundDownloadManager(
      db: db,
      repository: () => repo,
      engine: engine,
      gate: gate,
      copy: () => _copy,
      clock: () => now,
      maxRunning: maxRunning,
      timer: timers.call,
      maxKbps: () => speed,
      wake: (what, wait) => wakes.add((what, wait)),
      foldsCase: foldsCase,
    );
    engine.settle = () => built.settled;
    gate.settle = () => built.settled;
    return built;
  }

  setUp(() {
    db = inMemoryMirrorDatabase();
    engine = FakeTransferEngine();
    gate = _FakeGate();
    repo = _DownloadRepository();
    timers = _Timers();
    now = DateTime.utc(2026, 7, 29, 12);
    speed = null;
    wakes = [];
    manager = build();
    tmp = Directory.systemTemp.createTempSync('waxdeck-downloads-test');
  });

  tearDown(() async {
    manager.dispose();
    gate.dispose();
    await db.close();
    if (tmp.existsSync()) tmp.deleteSync(recursive: true);
  });

  /// Finishes an item's transfers one after another, with real files.
  Future<List<String>> completeAll(String pid) async {
    final paths = <String>[];
    final done = <String>{};
    while (true) {
      final i = [
        for (var i = 0; i < engine.ids.length; i++)
          if (engine.started[i].pid == pid &&
              !done.contains(engine.ids[i]) &&
              !engine.canceled.contains(engine.ids[i]))
            i,
      ].firstOrNull;
      if (i == null) return paths;
      done.add(engine.ids[i]);
      final file = File('${tmp.path}/${engine.started[i].fileName}')
        ..writeAsStringSync('bytes');
      paths.add(file.path);
      await engine.report(
        engine.ids[i],
        state: TransferState.complete,
        fraction: 1,
        path: file.path,
      );
    }
  }

  /// Lands [taskId] with a real file behind it.
  Future<void> land(String taskId, String fileName) => engine.report(
    taskId,
    state: TransferState.complete,
    path: (File('${tmp.path}/$fileName')..writeAsStringSync('a')).path,
  );

  /// The running transfer [taskId], or the last one started, is cut off.
  Future<void> lose({
    String? taskId,
    bool kept = true,
    bool settled = true,
  }) async {
    if (!settled) engine.settle = null;
    await engine.report(
      taskId ?? engine.ids.last,
      state: TransferState.failed,
      passing: true,
      kept: kept,
    );
    if (settled) await manager.settled;
  }

  /// Runs out every wait there is.
  Future<void> waitOut() async {
    final waits = [
      for (final timer in timers.pending)
        if (timer.isActive) timer.wait,
    ]..sort();
    if (waits.isNotEmpty) now = now.add(waits.last);
    for (final timer in [...timers.pending]) {
      timer.fire();
    }
    await manager.settled;
    await pumpEventQueue();
  }

  /// What the manager says from here on.
  List<DownloadProgress> listen() {
    final said = <DownloadProgress>[];
    final sub = manager.progress.listen(said.add);
    addTearDown(sub.cancel);
    return said;
  }

  Future<List<String>> states() async => [
    for (final row in await db.select(db.downloadRecords).get()) row.state,
  ];

  group('download', () {
    test('records every file and fetches them one at a time', () async {
      repo.infoByPid[_book] = _info(_book, parts: 3);
      await manager.download(_book);

      expect(await states(), ['pending', 'pending', 'pending']);
      expect(engine.started.map((r) => r.fileName), ['ess0.m4b']);

      await land(engine.ids.single, 'ess0.m4b');

      expect(engine.started.map((r) => r.fileName), ['ess0.m4b', 'ess1.m4b']);
    });

    test('a server change partway through an item keeps what landed, and '
        'back on the first server the rest comes', () async {
      final first = repo
        ..baseUrl = 'http://first.test'
        ..infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      await land(engine.ids.single, 'ess0.m4b');
      final landed = File('${tmp.path}/ess0.m4b');
      expect(engine.started.map((r) => r.fileName), ['ess0.m4b', 'ess1.m4b']);

      // "Change server": the second part is cut off, and the read before it
      // goes on reaches a server that never had the item.
      repo = _DownloadRepository()..baseUrl = 'http://second.test';
      manager.serverChanged();
      await lose();

      expect(repo.fetched, [_book], reason: 'the read went to the new server');
      expect(await states(), ['complete', 'pending']);
      expect(landed.existsSync(), isTrue);
      // It waits for another server rather than asking this one again.
      expect(repo.removedAsked, isEmpty, reason: 'the rows name the first');
      expect(timers.pending.where((t) => t.isActive), isEmpty);

      // Back on the first server, the item is read there, and the second
      // part goes on at the fresh URL.
      repo = first;
      manager.serverChanged();
      await manager.settled;

      expect(first.fetched, [_book, _book]);
      expect(engine.resumed, [engine.ids.last]);
      expect(engine.resumedWith, [first.infoByPid[_book]!.files[1].url]);
      expect(await states(), ['complete', 'pending']);
    });

    test('a refusal from the server the item came from still gives it '
        'up', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      await land(engine.ids.single, 'ess0.m4b');
      repo.infoByPid.remove(_book);
      await engine.report(
        engine.ids.last,
        state: TransferState.failed,
        httpStatus: 401,
      );
      await manager.settled;

      expect(await db.select(db.downloadRecords).get(), isEmpty);
    });

    test('records the server each file came from', () async {
      Future<List<String?>> servers() async => [
        for (final row in await db.select(db.downloadRecords).get()) row.server,
      ];
      repo
        ..baseUrl = 'http://first.test'
        ..infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      await completeAll(_book);
      expect(await servers(), ['http://first.test', 'http://first.test']);

      // Asked for again where another address answers for the same item:
      // the bytes on disk stand, and the records name the one that answered.
      repo.baseUrl = 'http://second.test';
      await manager.download(_book);
      expect(engine.started, hasLength(2), reason: 'nothing is fetched again');
      expect(await servers(), ['http://second.test', 'http://second.test']);
    });

    test('names a file safely from a structured essence hash', () async {
      repo.infoByPid[_book] = _info(
        _book,
        parts: 1,
        hashPrefix: 'sha256/mp3-frames-v1:beef',
      );
      await manager.download(_book);

      final name = engine.started.single.fileName;
      expect(
        name,
        isNot(anyOf(contains('/'), contains(r'\'), contains(':'))),
        reason: 'a file name may not carry separators or a Windows colon',
      );
      expect(p.extension(name), '.m4b');
      expect(p.basenameWithoutExtension(name), contains('beef'));
    });

    test(
      'two essences that differ only in punctuation keep two names',
      () async {
        repo.infoByPid[_book] = _info(
          _book,
          parts: 1,
          hashPrefix: 'sha256/a:b',
        );
        await manager.download(_book);
        repo.infoByPid[_track] = _info(
          _track,
          parts: 1,
          hashPrefix: 'sha256:a/b',
        );
        await manager.download(_track);

        final names = engine.started.map((r) => r.fileName).toSet();
        expect(names, hasLength(2));
      },
    );

    test('keeps bytes it already holds and refreshes the record', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1, durationMs: null);
      await manager.download(_book);
      await completeAll(_book);

      repo.infoByPid[_book] = _info(
        _book,
        parts: 1,
        durationMs: 90000,
        etag: '2-2',
      );
      await manager.download(_book);

      expect(engine.started, hasLength(1));
      final row = await db.select(db.downloadRecords).getSingle();
      expect(row.durationMs, 90000);
      expect(row.etag, '2-2');
      expect(row.state, 'complete');
    });

    test('re-fetches a file whose audio changed', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await completeAll(_book);

      repo.infoByPid[_book] = _info(_book, parts: 1, hashPrefix: 'other');
      await manager.download(_book);

      expect(engine.started, hasLength(2));
      final row = await db.select(db.downloadRecords).getSingle();
      expect(row.state, 'pending');
      expect(row.essenceHash, 'other0');
    });

    test('items past the running limit wait their turn', () async {
      const pids = <String>[
        'tr-01JZX5N8QW3F4V9T2B7KDTRACKA',
        'tr-01JZX5N8QW3F4V9T2B7KDTRACKB',
        'tr-01JZX5N8QW3F4V9T2B7KDTRACKC',
      ];
      for (final pid in pids) {
        repo.infoByPid[pid] = _info(pid, parts: 1, hashPrefix: pid);
      }
      manager.dispose();
      engine = FakeTransferEngine();
      manager = build(maxRunning: 2);
      for (final pid in pids) {
        await manager.download(pid);
      }
      expect(engine.started.map((r) => r.pid), pids.take(2));

      await completeAll(pids.first);

      expect(engine.started.map((r) => r.pid), pids);
    });

    group('a place that comes free is the next one\'s', () {
      final pids = [for (var i = 0; i < 4; i++) 'tr-$i'];

      setUp(() async {
        for (final pid in pids) {
          repo.infoByPid[pid] = _info(pid, parts: 1, hashPrefix: pid);
          await manager.download(pid);
        }
        expect(engine.started, hasLength(3), reason: 'the last one waits');
      });

      Future<void> refused(int status) => engine.report(
        'task-0',
        state: TransferState.failed,
        httpStatus: status,
      );

      for (final (way, free) in <(String, Future<void> Function())>[
        ('canceled', () => manager.cancel(pids.first)),
        ('removed', () => manager.remove(pids.first)),
        ('paused', () => manager.pause(pids.first)),
        (
          'canceled in its notice',
          () => engine.report('task-0', state: TransferState.canceled),
        ),
        (
          'refused',
          () async {
            for (var i = 0; i < 4; i++) {
              await refused(403);
              await waitOut();
            }
          },
        ),
        (
          'gone from the server',
          () async {
            repo.infoByPid.remove(pids.first);
            await refused(404);
          },
        ),
      ]) {
        test('where one is $way', () async {
          await free();
          await manager.settled;
          expect(engine.started.last.pid, pids.last);
          expect(engine.started, hasLength(4));
        });
      }

      test('where one is freed after a commit', () async {
        await db.transaction(() => PendingFrees(db).condemn(pids.first));
        await manager.freeOwed(pids.first);
        expect(engine.started.last.pid, pids.last);
      });

      test('but not where this device has no room, until some is '
          'made', () async {
        final kept = await _complete(db, tmp, 'tr-kept', 0, 'kept');
        for (var i = 0; i < 3; i++) {
          await engine.report('task-$i', state: TransferState.failed);
        }
        expect(engine.started, hasLength(3), reason: 'it would fail too');
        expect(await states(), ['pending', 'complete']);

        await manager.remove('tr-kept');

        expect(kept.existsSync(), isFalse);
        expect(engine.started.last.pid, pids.last);
      });
    });

    test('asking again for an item on its way starts nothing new', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      await engine.report(engine.ids.single, fraction: 0.5);

      await manager.download(_book);

      expect(engine.started, hasLength(1));
      expect(engine.canceled, isEmpty);
    });

    test('a start the engine refuses gives the item up', () async {
      engine.refuse = true;
      repo.infoByPid[_book] = _info(_book, parts: 1);
      final seen = <DownloadProgress>[];
      manager.progress.listen(seen.add);

      await manager.download(_book);
      await pumpEventQueue();

      expect(await db.select(db.downloadRecords).get(), isEmpty);
      expect(seen.single.failed, isTrue);
    });
  });

  group('a not-found from a server the rows do not name', () {
    Iterable<_FakeTimer> waiting() => timers.pending.where((t) => t.isActive);

    /// An item a previous run left part-way, its first file on disk, its
    /// rows naming [server] (none: written before rows named one).
    Future<File> partWay({String? server}) async {
      final landed = await _complete(db, tmp, _book, 0, 'ess0');
      await _pending(db, _book, 1);
      await (db.update(db.downloadRecords)..where((t) => t.pid.equals(_book)))
          .write(DownloadRecordsCompanion(server: Value(server)));
      return landed;
    }

    group('with rows that name no server', () {
      test(
        'gives the item up once that server names it gone for good',
        () async {
          final landed = await partWay();
          repo.removedForGood.add(_book);

          await manager.recover();
          await manager.settled;

          expect(repo.removedAsked, [
            [_book],
          ]);
          expect(await db.select(db.downloadRecords).get(), isEmpty);
          expect(landed.existsSync(), isFalse);
          expect(waiting(), isEmpty);
        },
      );

      test('parks one it does not name, read again by nothing on this '
          'server', () async {
        final landed = await partWay();

        await manager.recover();
        await manager.settled;
        // A new connection is not another server.
        await gate.move(open: false);
        await gate.move(open: true);
        await manager.settled;

        expect(repo.fetched, [_book]);
        expect(repo.removedAsked, [
          [_book],
        ]);
        expect(waiting(), isEmpty, reason: 'no timer asks again');
        expect(await states(), ['complete', 'pending']);
        expect(landed.existsSync(), isTrue);
      });

      test('reads it again at the next start', () async {
        await partWay();
        await manager.recover();
        await manager.settled;

        // Back in this server's sight by the next launch.
        repo.infoByPid[_book] = _info(_book, parts: 2);
        manager.dispose();
        engine = FakeTransferEngine();
        manager = build();
        await manager.recover();
        await manager.settled;

        expect(repo.fetched, [_book, _book]);
        expect(engine.started.map((r) => r.fileName), ['ess1.m4b']);
      });

      test('reads it again once the app reaches another server', () async {
        await partWay();
        await manager.recover();
        await manager.settled;

        final other = _DownloadRepository()
          ..baseUrl = 'http://other.test'
          ..infoByPid[_book] = _info(_book, parts: 2);
        repo = other;
        manager.serverChanged();
        await manager.settled;

        expect(other.fetched, [_book]);
        expect(engine.started.map((r) => r.fileName), ['ess1.m4b']);
        expect(
          {for (final r in await db.select(db.downloadRecords).get()) r.server},
          {'http://other.test'},
          reason: 'the server that answered owns the rows',
        );
      });
    });

    test('ends a wait for the server, and gives the place to the '
        'next', () async {
      const next = 'tr-next';
      manager.dispose();
      engine = FakeTransferEngine();
      manager = build(maxRunning: 1);
      repo
        ..baseUrl = 'http://first.test'
        ..infoByPid[_book] = _info(_book, parts: 1)
        ..infoByPid[next] = _info(next, parts: 1, hashPrefix: 'next');
      await manager.download(_book);
      await manager.download(next);
      repo.infoError = _away;
      await lose();
      expect((await manager.storedItem(_book))!.waiting, isNotNull);
      final said = listen();

      repo
        ..infoError = null
        ..infoByPid.remove(_book)
        ..baseUrl = 'http://second.test';
      await waitOut();

      expect(said.first.waiting, isNull);
      final item = (await manager.storedItem(_book))!;
      expect((item.waiting, item.active), (null, false));
      expect(engine.started.last.pid, next);
    });

    test('parks an item whose rows name another address, never asking '
        'about it and never deleting it', () async {
      final landed = await partWay(server: 'http://elsewhere.test');
      repo.removedForGood.add(_book);

      await manager.recover();
      await manager.settled;
      await gate.move(open: false);
      await gate.move(open: true);
      await manager.settled;

      expect(repo.fetched, [_book]);
      expect(repo.removedAsked, isEmpty);
      expect(waiting(), isEmpty);
      expect(await states(), ['complete', 'pending']);
      expect(landed.existsSync(), isTrue);
    });
  });

  group('progress', () {
    test("a fraction is the item's, across its files", () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      final seen = <double>[];
      manager.progress.listen((p) => seen.add(p.fraction));

      await engine.report(engine.ids[0], fraction: 0.5);
      await land(engine.ids[0], 'ess0.m4b');
      await engine.report(engine.ids[1], fraction: 0.5);

      expect(seen, [0.25, 0.75]);
    });

    test('completion waits for every file of the item', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      final seen = <DownloadProgress>[];
      manager.progress.listen(seen.add);

      await land(engine.ids[0], 'ess0.m4b');
      expect(seen.where((p) => p.complete), isEmpty);
      expect(await manager.isComplete(_book), isFalse);

      await land(engine.ids[1], 'ess1.m4b');
      expect(seen.where((p) => p.complete), hasLength(1));
      expect(await manager.isComplete(_book), isTrue);
    });

    test('a failure is reported so a waiter stops waiting', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      final seen = <DownloadProgress>[];
      manager.progress.listen(seen.add);

      await engine.report(engine.ids.single, state: TransferState.failed);

      expect(seen.single.failed, isTrue);
    });

    test('a failed file discards the whole item', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      await land(engine.ids[0], 'ess0.m4b');

      await engine.report(engine.ids[1], state: TransferState.failed);

      expect(await db.select(db.downloadRecords).get(), isEmpty);
      expect(File('${tmp.path}/ess0.m4b').existsSync(), isFalse);
    });

    test('a pause from outside is not an ending', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      final seen = <DownloadProgress>[];
      manager.progress.listen(seen.add);

      await engine.report(engine.ids.single, state: TransferState.paused);
      expect(seen, isEmpty);

      await land(engine.ids.single, 'ess0.m4b');
      expect(await manager.isComplete(_book), isTrue);
    });
  });

  group('remove', () {
    test(
      'stops the transfer in flight before deleting rows or files',
      () async {
        repo.infoByPid[_book] = _info(_book, parts: 2);
        await manager.download(_book);

        await manager.remove(_book);

        expect(engine.canceled, engine.ids);
        expect(await db.select(db.downloadRecords).get(), isEmpty);
      },
    );

    test('a canceled transfer reporting late touches nothing', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      final id = engine.ids.first;
      await manager.remove(_book);

      final seen = <DownloadProgress>[];
      manager.progress.listen(seen.add);
      await land(id, 'ess0.m4b');

      expect(seen, isEmpty);
      expect(await db.select(db.downloadRecords).get(), isEmpty);
    });

    test('unlinks the bytes it held', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      final paths = await completeAll(_book);
      expect(paths.every((p) => File(p).existsSync()), isTrue);

      await manager.remove(_book);

      expect(paths.any((p) => File(p).existsSync()), isFalse);
      expect(await manager.localFor(_book), isNull);
    });

    test('leaves a file a second item still holds', () async {
      repo.infoByPid[_track] = _info(_track, parts: 1, hashPrefix: 'shared');
      await manager.download(_track);
      final shared = File('${tmp.path}/shared0.m4b')..writeAsStringSync('a');
      await engine.report(
        engine.ids.first,
        state: TransferState.complete,
        path: shared.path,
      );
      const sibling = 'tr-01JZX5N8QW3F4V9T2B7KDTRACK2';
      repo.infoByPid[sibling] = _info(sibling, parts: 1, hashPrefix: 'shared');
      await manager.download(sibling);
      await engine.report(
        engine.ids.last,
        state: TransferState.complete,
        path: shared.path,
      );

      await manager.remove(_track);
      expect(shared.existsSync(), isTrue, reason: 'the sibling points at it');

      await manager.remove(sibling);
      expect(shared.existsSync(), isFalse, reason: 'that was the last one');
    });

    test('two items removed at once still unlink what they shared', () async {
      repo.infoByPid[_track] = _info(_track, parts: 1, hashPrefix: 'shared');
      await manager.download(_track);
      final shared = File('${tmp.path}/shared0.m4b')..writeAsStringSync('a');
      await engine.report(
        engine.ids.first,
        state: TransferState.complete,
        path: shared.path,
      );
      const sibling = 'tr-01JZX5N8QW3F4V9T2B7KDTRACK2';
      repo.infoByPid[sibling] = _info(sibling, parts: 1, hashPrefix: 'shared');
      await manager.download(sibling);
      await engine.report(
        engine.ids.last,
        state: TransferState.complete,
        path: shared.path,
      );

      await Future.wait([manager.remove(_track), manager.remove(sibling)]);

      expect(shared.existsSync(), isFalse, reason: 'nothing holds it now');
      expect(await db.select(db.downloadRecords).get(), isEmpty);
    });
  });

  group('cancel', () {
    test('stops the transfer and drops the pending rows', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);

      await manager.cancel(_book);

      expect(engine.canceled, hasLength(1));
      expect(await db.select(db.downloadRecords).get(), isEmpty);
    });

    test(
      'discards the parts that did land, not just the pending rows',
      () async {
        repo.infoByPid[_book] = _info(_book, parts: 3);
        await manager.download(_book);
        await land(engine.ids[0], 'ess0.m4b');

        await manager.cancel(_book);

        expect(await db.select(db.downloadRecords).get(), isEmpty);
        expect(await manager.localFor(_book), isNull);
        expect(File('${tmp.path}/ess0.m4b').existsSync(), isFalse);
        expect(engine.canceled, [engine.ids[1]]);
      },
    );
  });

  group('pause', () {
    test('answers false for an item it does not hold', () async {
      expect(await manager.pause(_book), isFalse);
      expect(engine.paused, isEmpty);
    });

    test('holds the item: its part stops and the rest wait', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);

      expect(await manager.pause(_book), isTrue);
      expect(engine.paused, [engine.ids.single]);
      await land(engine.ids.single, 'ess0.m4b');

      expect(engine.started, hasLength(1), reason: 'the item is paused');
    });

    test('resume goes on where it stopped, on a fresh URL', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await manager.pause(_book);

      await manager.resume(_book);
      await manager.settled;

      expect(repo.fetched, [_book, _book]);
      expect(engine.resumed, ['task-0']);
      expect(engine.resumedWith, ['https://example.test/$_book/0']);
      expect(engine.canceled, isEmpty, reason: 'its bytes are kept');
    });

    test('Download on a paused item waits for the pause as well', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await manager.pause(_book);

      // As the button on its page does.
      await manager.download(_book);
      await manager.resume(_book);
      await manager.settled;

      expect(engine.resumed, ['task-0']);
      expect(engine.canceled, isEmpty, reason: 'its bytes are kept');
    });

    test('a transfer that stops though nobody told it to goes on', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);

      await engine.report('task-0', state: TransferState.paused);
      await manager.settled;

      expect(engine.resumed, ['task-0']);
    });

    test('resume waits for a server that is away', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await manager.pause(_book);
      repo.infoError = _away;

      await manager.resume(_book);
      await manager.settled;
      expect(engine.resumed, isEmpty, reason: 'it would lose its bytes');

      repo.infoError = null;
      await waitOut();
      expect(engine.resumed, ['task-0']);
    });

    test('a pause is remembered until it is lifted', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);

      await manager.pause(_book);
      expect(await states(), ['paused', 'paused']);
      expect((await manager.stored()).single.paused, isTrue);

      await manager.resume(_book);
      await manager.settled;
      expect(await states(), ['pending', 'pending']);
    });
  });

  group('wifi hold', () {
    test('a transfer the lost connection left hanging is replaced once the '
        'gate opens, and the item kept', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await gate.move(open: false);
      engine.stuck = true;
      await gate.move(open: true);

      expect(engine.canceled, ['task-0']);
      expect(engine.started, hasLength(2));
      expect(await states(), ['pending']);
    });

    test('nothing starts while the gate is shut', () async {
      await gate.move(open: false);
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);

      expect(engine.started, isEmpty);
      expect(await states(), ['pending', 'pending']);
    });

    test('the queue moves once it opens', () async {
      await gate.move(open: false);
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);

      await gate.move(open: true);

      expect(engine.started.map((r) => r.fileName), ['ess0.m4b']);
    });

    test(
      'a running part parks when it shuts and goes on when it opens',
      () async {
        repo.infoByPid[_book] = _info(_book, parts: 2);
        await manager.download(_book);

        await gate.move(open: false);
        expect(engine.paused, ['task-0']);

        await gate.move(open: true);
        expect(engine.resumed, ['task-0']);
        expect(engine.resumedWith, ['https://example.test/$_book/0']);
      },
    );

    test('one the platform stops as the gate shuts starts over once it '
        'opens', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);

      await gate.move(open: false);
      await engine.report('task-0', state: TransferState.evicted);
      await gate.move(open: true);

      expect(engine.started, hasLength(2));
      expect(repo.fetched, hasLength(lessThan(4)));
    });

    test("the gate leaves the listener's pause alone", () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await manager.pause(_book);

      await gate.move(open: false);
      await gate.move(open: true);

      expect(engine.paused, ['task-0']);
      expect(engine.resumed, isEmpty);
    });

    test('a resume while shut waits for the gate', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await manager.pause(_book);
      await gate.move(open: false);

      await manager.resume(_book);
      expect(engine.resumed, isEmpty);

      await gate.move(open: true);
      expect(engine.resumed, ['task-0']);
    });

    test('a cancel drops what the gate was holding', () async {
      await gate.move(open: false);
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);

      await manager.cancel(_book);
      await gate.move(open: true);

      expect(engine.started, isEmpty);
      expect(await db.select(db.downloadRecords).get(), isEmpty);
    });

    test('a parked part its pause failed starts over once it opens', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await gate.move(open: false);

      await engine.report('task-0', state: TransferState.failed);
      expect(await states(), ['pending'], reason: 'not given up');
      expect(engine.resumed, isEmpty);

      await gate.move(open: true);
      expect(engine.resumed, ['task-0']);
    });

    test('a late report of running strands nothing', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await gate.move(open: false);

      await engine.report('task-0', state: TransferState.running);
      await engine.report('task-0', state: TransferState.paused);
      await gate.move(open: true);

      expect(engine.resumed, ['task-0']);
    });

    test('a gate that opens while a download is asked for starts it', () async {
      await gate.move(open: false);
      repo
        ..infoByPid[_book] = _info(_book, parts: 1)
        ..infoGate = Completer<void>();
      final asked = manager.download(_book);
      await pumpEventQueue();

      await gate.move(open: true);
      repo.infoGate!.complete();
      await asked;
      await manager.settled;

      expect(engine.started, hasLength(1));
    });
  });

  group('the server first', () {
    for (final status in [401, 404, 410]) {
      test('a URL refused with $status is asked for anew', () async {
        repo.infoByPid[_book] = _info(_book, parts: 2);
        await manager.download(_book);
        await land('task-0', 'ess0.m4b');

        await engine.report(
          'task-1',
          state: TransferState.failed,
          httpStatus: status,
        );
        await manager.settled;

        expect(repo.fetched, [_book, _book]);
        expect(engine.resumed, ['task-1']);
        expect(engine.resumedWith, ['https://example.test/$_book/1']);
        expect(await states(), ['complete', 'pending']);
      });
    }

    test(
      'a file started long after its item was read reads it again',
      () async {
        repo.infoByPid[_book] = _info(_book, parts: 3);
        await manager.download(_book);
        now = now.add(const Duration(minutes: 14));
        await land('task-0', 'ess0.m4b');
        expect(repo.fetched, [_book], reason: 'read a moment ago');

        now = now.add(const Duration(minutes: 2));
        await land('task-1', 'ess1.m4b');
        await manager.settled;

        expect(repo.fetched, [_book, _book]);
        expect(engine.started, hasLength(3));
      },
    );

    test('a download-info that fails is asked again later', () async {
      await _pending(db, _book, 0);
      repo.infoError = const WaxDeckApiException(
        code: 'transport',
        message: 'offline',
      );

      await manager.recover();
      await manager.settled;
      expect(timers.pending, hasLength(1));
      expect(engine.started, isEmpty);

      repo
        ..infoError = null
        ..infoByPid[_book] = _info(_book, parts: 1);
      timers.pending.single.fire();
      await manager.settled;

      expect(engine.started.single.fileName, 'ess0.m4b');
    });

    test('a cancel wins over a download-info still on its way', () async {
      await _pending(db, _book, 0);
      repo
        ..infoByPid[_book] = _info(_book, parts: 1)
        ..infoGate = Completer<void>();
      await manager.recover();
      await pumpEventQueue();

      await manager.cancel(_book);
      repo.infoGate!.complete();
      await manager.settled;

      expect(engine.started, isEmpty);
      expect(await db.select(db.downloadRecords).get(), isEmpty);
    });

    test('a failed read waits out its backoff while others move', () async {
      await _pending(db, _book, 0);
      repo.infoError = const WaxDeckApiException(
        code: 'transport',
        message: 'offline',
      );
      await manager.recover();
      await manager.settled;
      repo
        ..infoError = null
        ..infoByPid[_track] = _info(_track, parts: 1);

      await manager.download(_track);
      await completeAll(_track);
      await manager.settled;

      expect(repo.fetched, [_book, _track]);
    });

    test('a gate that opens asks again at once', () async {
      await _pending(db, _book, 0);
      repo.infoError = const WaxDeckApiException(
        code: 'transport',
        message: 'offline',
      );
      await manager.recover();
      await manager.settled;
      repo
        ..infoError = null
        ..infoByPid[_book] = _info(_book, parts: 1);

      await gate.move(open: false);
      await gate.move(open: true);
      await manager.settled;

      expect(engine.started.single.fileName, 'ess0.m4b');
    });

    test('reads wait their turn like transfers', () async {
      const pids = <String>[
        'tr-01JZX5N8QW3F4V9T2B7KDTRACKA',
        'tr-01JZX5N8QW3F4V9T2B7KDTRACKB',
        'tr-01JZX5N8QW3F4V9T2B7KDTRACKC',
      ];
      for (final pid in pids) {
        await _pending(db, pid, 0);
        repo.infoByPid[pid] = _info(pid, parts: 1);
      }
      manager.dispose();
      engine = FakeTransferEngine();
      manager = build(maxRunning: 2);

      await manager.recover();
      await manager.settled;

      expect(repo.fetched, pids.take(2));
    });

    test('a read in flight holds its place against a resume', () async {
      const other = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';
      await _pending(db, _book, 0, state: 'paused');
      await _pending(db, other, 0);
      repo
        ..infoByPid[_book] = _info(_book, parts: 1)
        ..infoByPid[other] = _info(other, parts: 1)
        ..holdFor[other] = Completer<void>();
      manager.dispose();
      engine = FakeTransferEngine();
      manager = build(maxRunning: 1);
      await manager.recover();
      await pumpEventQueue();

      await manager.resume(_book);
      await pumpEventQueue();
      expect(engine.started, isEmpty, reason: 'the read holds the one place');

      repo.holdFor[other]!.complete();
      await manager.settled;
      expect(engine.started.map((r) => r.pid), [other]);
    });
  });

  group('trouble that passes', () {
    Future<void> evict() async {
      await engine.report(engine.ids.last, state: TransferState.evicted);
      await manager.settled;
    }

    test('the file goes on from where it stopped, once the server '
        'answers', () async {
      final said = listen();
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      await land('task-0', 'ess0.m4b');
      await engine.report('task-1', fraction: 0.6);
      repo.infoError = _away;

      await lose();
      await waitOut();

      expect(engine.resumed, isEmpty, reason: 'nothing to go on from there');
      expect(await states(), ['complete', 'pending']);
      expect(File('${tmp.path}/ess0.m4b').existsSync(), isTrue);
      expect(timers.pending, hasLength(2));
      expect(timers.pending.last.wait, greaterThan(timers.pending.first.wait));

      repo.infoError = null;
      await waitOut();

      expect(engine.resumed, ['task-1']);
      expect(engine.resumedWith, ['https://example.test/$_book/1']);
      expect(engine.started, hasLength(2));
      expect(engine.canceled, isEmpty);
      expect(said.where((p) => p.failed || p.stopped), isEmpty);
      expect(said.last.fraction, 0.8);
      await completeAll(_book);
      expect(await manager.isComplete(_book), isTrue);
    });

    test('a file whose bytes are gone says so', () async {
      final said = listen();
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      await land('task-0', 'ess0.m4b');
      await engine.report('task-1', fraction: 0.6);

      await lose(kept: false);

      expect(said.last.fraction, 0.5, reason: 'the one file it has');
      // Under its own id still, so that its notice goes on with it.
      expect(engine.resumed, ['task-1']);
      expect(engine.canceled, isEmpty);
    });

    test('a file that gets no further is tried less and less soon, for as '
        'long as it is wanted', () async {
      final said = listen();
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await engine.report('task-0', fraction: 0.4);

      for (var i = 0; i < 20; i++) {
        await lose();
        await waitOut();
        // Where it is, said as it goes on: no further than before.
        await engine.report('task-0', fraction: 0.4);
      }

      expect(engine.resumed, hasLength(20));
      final waits = [for (final timer in timers.pending) timer.wait];
      expect(waits, hasLength(19), reason: 'at once the first time');
      expect(waits.first, const Duration(seconds: 2));
      for (var i = 1; i < waits.length; i++) {
        expect(waits[i], greaterThanOrEqualTo(waits[i - 1]));
      }
      expect(waits.last, const Duration(minutes: 10));
      expect(await states(), ['pending']);
      expect(said.where((p) => p.failed || p.stopped), isEmpty);
    });

    test('the same bytes again and again are no way further', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);

      for (var i = 0; i < 5; i++) {
        await engine.report('task-0', fraction: 0.1);
        await engine.report('task-0', fraction: 0.3);
        await lose(kept: i.isEven);
        await waitOut();
      }

      expect(engine.resumed, hasLength(5));
      expect(timers.pending, hasLength(4));
    });

    test('a file thrown back to its start may come in as many pieces as any '
        'other', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await engine.report('task-0', fraction: 0.8);
      await evict();

      for (var i = 1; i <= 10; i++) {
        await engine.report('task-1', fraction: i / 20);
        await lose();
      }

      expect(engine.resumed, hasLength(10));
      expect(timers.pending, isEmpty, reason: 'it gets further each time');
    });

    test('a file cut off again and again goes on while it gets '
        'further', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);

      for (var i = 1; i <= 20; i++) {
        await engine.report('task-0', fraction: i / 25);
        await lose();
      }

      expect(engine.resumed, hasLength(20));
      expect(timers.pending, isEmpty);
      expect(await states(), ['pending']);
    });

    test('a connection come back ends the wait', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      repo.infoError = _away;
      await lose();
      repo.infoError = null;

      manager.askAgain();
      await manager.settled;

      expect(engine.resumed, ['task-0']);
    });

    test('a file the platform stops part way starts over at once, and stopped '
        'again it waits for a charger or for the app in front', () async {
      final said = listen();
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      await land('task-0', 'ess0.m4b');
      await engine.report('task-1', fraction: 0.3);
      await evict();
      expect(engine.started, hasLength(3));
      // The platform would start it again by itself.
      expect(engine.canceled, ['task-1']);

      wakes.clear();
      await engine.report('task-2', fraction: 0.4);
      await evict();
      expect(wakes, [(WakeFor.charger, Duration.zero)]);
      expect(timers.pending, isEmpty);
      manager.askAgain();
      await manager.woken(WakeFor.retry);
      expect(engine.started, hasLength(3), reason: 'neither is a charger');

      await manager.woken(WakeFor.charger);
      expect(engine.started, hasLength(4));

      await engine.report('task-3', fraction: 0.5);
      await evict();
      expect(engine.started, hasLength(4));
      manager.inFront(true);
      await manager.settled;
      expect(engine.started, hasLength(5));

      expect(await states(), ['complete', 'pending']);
      expect(said.where((p) => p.failed || p.stopped), isEmpty);
    });

    test('a file stopped with the app in front starts over each time: there '
        'it was the network that went', () async {
      manager.inFront(true);
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);

      for (var i = 0; i < 5; i++) {
        await engine.report(engine.ids.last, fraction: 0.3);
        await evict();
        expect(engine.started, hasLength(i + 2));
      }
      manager.inFront(false);
      await engine.report(engine.ids.last, fraction: 0.3);
      await evict();
      expect(engine.started, hasLength(7), reason: 'the first in its back');

      await engine.report(engine.ids.last, fraction: 0.3);
      await evict();
      expect(engine.started, hasLength(7));
      expect(wakes.last, (WakeFor.charger, Duration.zero));
    });

    test('one stopped before a byte came starts over a moment later, however '
        'often', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);

      for (var i = 0; i < 10; i++) {
        await evict();
        expect(engine.started, hasLength(i + 1));
        expect(timers.pending.last.wait, const Duration(seconds: 2));
        await waitOut();
      }

      expect(engine.started, hasLength(11));
      expect(await states(), ['pending']);
    });

    test('every wait wakes the app too, which may be put to sleep', () async {
      const reading = (WakeFor.reading, Duration(minutes: 1));
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      expect(wakes, isEmpty);

      repo.infoGate = Completer<void>();
      await lose(settled: false);
      expect(wakes, [reading], reason: 'asleep before the read has failed');

      repo
        ..infoError = _away
        ..infoGate!.complete();
      await manager.settled;
      expect(wakes, [reading, (WakeFor.retry, const Duration(seconds: 2))]);

      repo
        ..infoError = null
        ..infoGate = null;
      await waitOut();
      wakes.clear();
      await lose();
      expect(wakes, [
        (WakeFor.retry, const Duration(seconds: 2)),
      ], reason: 'cut again');
    });

    test('of several waits the app is woken for the one over first', () async {
      const other = 'tr-other';
      Future<void> runOut() async {
        now = now.add(timers.pending.last.wait);
        timers.pending.last.fire();
        await manager.settled;
      }

      List<int> asked() => [
        for (final (what, wait) in wakes)
          if (what == WakeFor.retry) wait.inSeconds,
      ];
      repo
        ..infoByPid[_book] = _info(_book, parts: 1)
        ..infoByPid[other] = _info(other, parts: 1, hashPrefix: 'other');
      await manager.download(_book);
      await manager.download(other);
      repo.infoError = _away;
      await lose(taskId: 'task-0');
      for (var i = 0; i < 4; i++) {
        await runOut();
      }
      expect(asked(), [2, 4, 8, 16, 32]);

      // One that is cut off later waits less, and is not put off again by
      // the first.
      wakes.clear();
      await lose(taskId: 'task-1');
      expect(asked(), [2]);
      final first = timers.pending[4];
      expect(first.wait, const Duration(seconds: 32));
      first.fire();
      await manager.settled;
      expect(timers.pending.last.wait, const Duration(seconds: 64));
      expect(asked(), [2]);

      // It has come, so the next is asked for.
      wakes.clear();
      await manager.woken(WakeFor.retry);
      expect(asked(), isNotEmpty);
    });

    test(
      'an app that is woken tries at once, whatever its timers say',
      () async {
        repo.infoByPid[_book] = _info(_book, parts: 1);
        await manager.download(_book);
        repo.infoError = _away;
        await lose();
        repo.infoError = null;

        await manager.woken(WakeFor.reading);
        expect(engine.resumed, isEmpty, reason: 'that was for a read to end');

        await manager.woken(WakeFor.retry);

        expect(engine.resumed, ['task-0']);
      },
    );

    test('and is kept running until a read still out has ended', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      repo.infoGate = Completer<void>();
      await lose(settled: false);

      for (final what in [WakeFor.reading, WakeFor.retry]) {
        var through = false;
        unawaited(manager.woken(what).then((_) => through = true));
        await pumpEventQueue();
        expect(through, isFalse, reason: '$what');
      }
      repo.infoGate!.complete();
      await manager.woken(WakeFor.reading);

      expect(engine.resumed, ['task-0']);
    });

    test('one woken away from wifi for something else is still woken for '
        'wifi', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      repo.infoError = _away;
      await lose();
      await gate.move(open: false);
      expect(wakes.last, (WakeFor.wifi, Duration.zero));

      for (final what in [WakeFor.retry, WakeFor.charger]) {
        await manager.woken(what);
        expect(
          wakes.lastWhere((wake) => wake.$1 == WakeFor.wifi).$2,
          Duration.zero,
          reason: '$what',
        );
      }
    });

    test('one woken behind a gate still shut asks again in an hour', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await gate.move(open: false);
      wakes.clear();

      await manager.woken(WakeFor.wifi);
      expect(wakes, [(WakeFor.wifi, const Duration(hours: 1))]);
      expect(engine.resumed, isEmpty);

      // Opened while it slept, and not heard yet.
      gate.opened = true;
      await manager.woken(WakeFor.wifi);
      expect(engine.resumed, ['task-0']);
    });

    test('one its account may not download is kept, and says that it waits '
        'for leave', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      await land('task-0', 'ess0.m4b');
      await engine.report('task-1', fraction: 0.4);
      final said = listen();
      Future<DownloadWait?> waits() async =>
          (await manager.storedItem(_book))!.waiting;

      // The leave is taken away, or somebody without it has signed in.
      repo.infoError = const WaxDeckApiException(
        code: 'forbidden',
        message: 'downloads are off for this account',
      );
      await engine.report(
        'task-1',
        state: TransferState.failed,
        httpStatus: 403,
        kept: true,
      );
      await manager.settled;
      await pumpEventQueue();
      expect(said.last.waiting, DownloadWait.leave);
      expect(await waits(), DownloadWait.leave);
      expect(await states(), ['complete', 'pending']);
      expect(File('${tmp.path}/ess0.m4b').existsSync(), isTrue);

      repo.infoError = _away;
      await waitOut();
      expect(said.last.waiting, DownloadWait.server);
      expect(await waits(), DownloadWait.server);

      repo.infoError = null;
      await waitOut();
      expect(said.last.waiting, isNull);
      expect(engine.resumed, ['task-1']);
    });

    test('asking for one that waits tells it what the server says '
        'now', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      repo.infoError = _away;
      await lose();
      expect((await manager.storedItem(_book))!.waiting, DownloadWait.server);

      const no = WaxDeckApiException(code: 'forbidden', message: 'no');
      repo.infoError = no;
      await expectLater(manager.download(_book), throwsA(no));
      await manager.settled;
      expect((await manager.storedItem(_book))!.waiting, DownloadWait.leave);

      repo
        ..infoError = null
        ..infoByPid.remove(_book);
      final said = listen();
      await expectLater(
        manager.download(_book),
        throwsA(isA<WaxDeckApiException>()),
      );
      await manager.settled;
      await pumpEventQueue();
      expect(said.last.failure, DownloadFailure.gone);
      expect(await states(), isEmpty);
    });

    test('it is said to wait for the server until it goes on', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await engine.report('task-0', fraction: 0.6);
      final said = listen();
      Future<DownloadWait?> waits() async {
        final one = (await manager.storedItem(_book))!.waiting;
        expect((await manager.stored()).single.waiting, one);
        return one;
      }

      const server = DownloadWait.server;
      expect(await waits(), isNull);
      repo.infoError = _away;
      await lose();
      expect((said.single.waiting, said.single.fraction), (server, 0.6));
      expect(await waits(), server);
      await waitOut();
      expect(said, hasLength(1), reason: 'once');

      await manager.pause(_book);
      expect(said.last.waiting, isNull, reason: 'for the listener now');
      expect(await waits(), isNull);
      await manager.resume(_book);
      expect(said.last.waiting, isNull, reason: 'it asks at once');
      await manager.settled;
      expect(await waits(), server);

      repo.infoError = null;
      await waitOut();
      expect((said.last.waiting, said.last.fraction), (null, 0.6));
      expect(await waits(), isNull);
    });

    test('one that only waits for a place does not wait for the '
        'server', () async {
      final pids = [for (var i = 0; i < 5; i++) 'tr-$i'];
      for (final pid in pids) {
        repo.infoByPid[pid] = _info(pid, parts: 1, hashPrefix: pid);
        await manager.download(pid);
      }
      // What was read of the last two is too old to start from.
      now = now.add(const Duration(minutes: 20));
      Future<List<String>> waiting() async => [
        for (final item in await manager.stored())
          if (item.waiting != null) item.pid,
      ];
      repo.infoError = _away;
      for (final id in [...engine.ids]) {
        await lose(taskId: id);
      }
      // One after another, as they do: the last two have their turn between.
      for (final timer in [...timers.pending]) {
        timer.fire();
        await manager.settled;
      }
      expect(await waiting(), pids);

      repo.infoError = null;
      manager.askAgain();
      await manager.settled;

      expect(engine.resumed, hasLength(3));
      expect(await waiting(), isEmpty);

      // One held while the server was away, taken up with every place taken.
      repo.infoError = _away;
      await lose(taskId: 'task-0');
      expect(await waiting(), contains(pids.first));
      await manager.pause(pids.first);
      repo.infoError = null;
      await waitOut();
      await manager.resume(pids.first);
      expect(await waiting(), isEmpty);
    });

    test('an app that comes in front tries at once, and the engine hears '
        'where it is', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      repo.infoError = _away;
      await lose();
      repo.infoError = null;

      manager.inFront(false);
      await manager.settled;
      expect(engine.front, isFalse);
      expect(engine.resumed, isEmpty);

      manager.inFront(true);
      await manager.settled;
      expect(engine.front, isTrue);
      expect(engine.resumed, ['task-0']);
    });

    test('a server away for long is asked every ten minutes by an app that '
        'runs, and wakes one that does not about once an hour', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      repo.infoError = _away;
      await lose();
      for (var i = 0; i < 20; i++) {
        await waitOut();
      }

      expect(timers.pending.last.wait, const Duration(minutes: 10));
      final wake = wakes.lastWhere((wake) => wake.$1 == WakeFor.retry);
      expect(wake.$2.inMinutes, 68);
      expect(await states(), ['pending']);
    });

    test('a shut gate wakes the app when there is wifi, for what waits on '
        'it', () async {
      await gate.move(open: false);
      expect(wakes, isEmpty, reason: 'nothing waits');

      repo.infoByPid[_book] = _info(_book, parts: 1);
      await gate.move(open: true);
      await manager.download(_book);
      await gate.move(open: false);
      expect(wakes, [(WakeFor.wifi, Duration.zero)]);

      await gate.move(open: true);
      await manager.pause(_book);
      wakes.clear();
      await gate.move(open: false);
      expect(wakes, isEmpty, reason: 'the listener holds it');
    });

    test('one asked for behind a shut gate waits for wifi too', () async {
      await gate.move(open: false);
      repo.infoByPid[_book] = _info(_book, parts: 1);

      await manager.download(_book);

      expect(wakes, [(WakeFor.wifi, Duration.zero)]);
    });

    test('one cut off as the gate shut waits for it, bytes kept', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await gate.move(open: false);
      await lose();
      expect(engine.resumed, isEmpty);

      await gate.move(open: true);
      await manager.settled;

      expect(engine.resumed, ['task-0']);
      expect(engine.canceled, isEmpty);
    });
  });

  group('download speed', () {
    const other = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';

    String url(String pid, [int? kbps]) =>
        'https://example.test/$pid/0${kbps == null ? '' : '?maxKbps=$kbps'}';

    Future<void> change(int? kbps) async {
      speed = kbps;
      manager.speedChanged();
      await manager.settled;
    }

    test('download-info is asked for it, and for none at no limit', () async {
      repo
        ..infoByPid[_book] = _info(_book, parts: 1)
        ..infoByPid[other] = _info(other, parts: 1);

      await manager.download(_book);
      speed = 2000;
      await manager.download(other);

      expect(repo.speeds, [null, 2000]);
      expect(engine.started.map((r) => r.maxKbps), [null, 2000]);
      expect(engine.started.last.url, url(other, 2000));
    });

    test('a change gives what runs a new URL, bytes kept, and what waits '
        'starts at the new speed', () async {
      manager.dispose();
      engine = FakeTransferEngine();
      manager = build(maxRunning: 1);
      repo
        ..infoByPid[_book] = _info(_book, parts: 1)
        ..infoByPid[other] = _info(other, parts: 1);
      await manager.download(_book);
      await manager.download(other);

      await change(2000);

      expect(engine.paused, ['task-0']);
      expect(engine.resumed, ['task-0']);
      expect(engine.resumedWith, [url(_book, 2000)]);
      expect(engine.resumedAt, [2000]);
      expect(engine.canceled, isEmpty);
      expect(engine.started, hasLength(1), reason: 'a resume, not a start');

      await land('task-0', 'ess0.m4b');
      await manager.settled;

      expect(engine.started.last.url, url(other, 2000));
      expect(engine.started.last.maxKbps, 2000);
    });

    test('lifting the limit gives new URLs too', () async {
      speed = 2000;
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);

      await change(null);

      expect(engine.resumedWith, [url(_book)]);
      expect(engine.resumedAt, [null]);
    });

    test('a pause that takes its time to take hold holds nothing else '
        'up', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      final gate = engine.stopGate = Completer<void>();

      speed = 2000;
      manager.speedChanged();
      await pumpEventQueue();
      expect(engine.paused, ['task-0']);
      expect(engine.resumed, isEmpty);
      final stored = manager.stored().timeout(const Duration(seconds: 1));
      expect((await stored).single.active, isTrue);

      gate.complete();
      await manager.settled;
      expect(engine.resumed, ['task-0']);
      expect(engine.resumedAt, [2000]);
    });

    test('a transfer that never stops where it was told to is replaced, and '
        'the item kept', () async {
      final said = <DownloadProgress>[];
      final watch = manager.progress.listen(said.add);
      addTearDown(watch.cancel);
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      engine.stuck = true;

      await change(2000);

      expect(engine.canceled, ['task-0'], reason: 'or both would write it');
      expect(engine.started, hasLength(2));
      expect(engine.started.last.url, url(_book, 2000));
      expect(engine.started.last.fileName, engine.started.first.fileName);
      expect(said, isEmpty, reason: 'nothing stopped or failed');
      expect(await states(), ['pending', 'pending']);

      // What it says as the new one runs is nobody's.
      await engine.report('task-0', state: TransferState.canceled);
      expect(await states(), ['pending', 'pending']);
      engine.stuck = false;
      await completeAll(_book);
      expect(await manager.isComplete(_book), isTrue);
    });

    test('a part already at the speed asked is left running', () async {
      speed = 2000;
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);

      await change(2000);

      expect(engine.paused, isEmpty);
      expect(repo.speeds, [2000]);
    });

    test('a change while download-info is being read is caught', () async {
      repo
        ..infoByPid[_book] = _info(_book, parts: 1)
        ..infoGate = Completer<void>();
      final asked = manager.download(_book);
      await pumpEventQueue();

      speed = 2000;
      manager.speedChanged();
      repo.infoGate!.complete();
      await asked;
      await manager.settled;

      expect(repo.speeds, [null, 2000]);
      expect(engine.started.single.url, url(_book, 2000));
    });

    test('a change during the read a part waits on is caught', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      repo.infoGate = Completer<void>();
      speed = 2000;
      manager.speedChanged();
      await pumpEventQueue();

      speed = 5000;
      manager.speedChanged();
      repo.infoGate!.complete();
      await manager.settled;

      expect(repo.speeds, [null, 2000, 5000]);
      expect(engine.resumedWith, [url(_book, 5000)]);
    });

    test('a part the listener paused stays paused, and takes the new speed '
        'when resumed', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await manager.pause(_book);

      await change(2000);

      expect(engine.paused, ['task-0']);
      expect(engine.resumed, isEmpty);
      expect(repo.speeds, [null]);

      await manager.resume(_book);
      await manager.settled;

      expect(engine.resumedWith, [url(_book, 2000)]);
    });

    test('a change while the gate is shut waits for it', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await gate.move(open: false);

      await change(2000);
      expect(engine.resumed, isEmpty);
      expect(repo.speeds, [null]);

      await gate.move(open: true);
      await manager.settled;

      expect(engine.resumedWith, [url(_book, 2000)]);
    });

    test('what a previous run left at the stored speed is left running when '
        'the setting loads late', () async {
      await _pending(db, _book, 0);
      engine.tracked = [
        TrackedTransfer(
          taskId: 'old-0',
          pid: _book,
          fileName: 'ess0.m4b',
          maxKbps: 2000,
        ),
      ];
      await manager.recover();

      await change(2000);

      expect(engine.paused, isEmpty);
      expect(repo.fetched, isEmpty);
    });

    test('what a previous run left at another speed gets a new URL', () async {
      await _pending(db, _book, 0);
      repo.infoByPid[_book] = _info(_book, parts: 1);
      engine.tracked = [
        TrackedTransfer(
          taskId: 'old-0',
          pid: _book,
          fileName: 'ess0.m4b',
          state: TransferState.paused,
          maxKbps: 2000,
        ),
      ];

      await manager.recover();
      await manager.settled;

      expect(engine.resumedWith, [url(_book)]);
    });
  });

  group('start', () {
    test(
      'a transfer the OS killed is picked up and lands on its record',
      () async {
        await _pending(db, _book, 0);
        engine.tracked = const [
          TrackedTransfer(taskId: 'old-0', pid: _book, fileName: 'ess0.m4b'),
        ];

        await manager.recover();
        await land('old-0', 'ess0.m4b');

        expect(await manager.isComplete(_book), isTrue);
        expect(engine.calls, ['tracked', 'describe:$_book', 'recover']);
      },
    );

    test(
      'a completion that beats the pickup lands through its record',
      () async {
        await _pending(db, _book, 0);

        await engine.report(
          'old-0',
          state: TransferState.complete,
          path: (File('${tmp.path}/ess0.m4b')..writeAsStringSync('b')).path,
          pid: _book,
          fileName: 'ess0.m4b',
        );

        expect(await manager.isComplete(_book), isTrue);
      },
    );

    test('a failure it has no mapping for discards nothing', () async {
      await _pending(db, _book, 0, state: 'complete');

      await engine.report(
        'stale',
        state: TransferState.canceled,
        pid: _book,
        fileName: 'ess0.m4b',
      );

      expect(await manager.isComplete(_book), isTrue);
    });

    test('a pending record with nothing behind it is fetched afresh', () async {
      await _pending(db, _book, 0);
      repo.infoByPid[_book] = _info(_book, parts: 1);

      await manager.recover();
      await manager.settled;

      expect(repo.fetched, [_book]);
      expect(engine.started.single.fileName, 'ess0.m4b');
    });

    test('a pending record the server no longer has is dropped', () async {
      await _pending(db, _book, 0, server: repo.baseUrl);

      await manager.recover();
      await manager.settled;

      expect(await db.select(db.downloadRecords).get(), isEmpty);
    });

    test(
      'a part in flight keeps its transfer; the rest wait behind it',
      () async {
        await _pending(db, _book, 0);
        await _pending(db, _book, 1);
        repo.infoByPid[_book] = _info(_book, parts: 2);
        engine.tracked = const [
          TrackedTransfer(taskId: 'old-0', pid: _book, fileName: 'ess0.m4b'),
        ];

        await manager.recover();
        await manager.settled;
        expect(engine.canceled, isEmpty);
        expect(engine.started, isEmpty);

        await land('old-0', 'ess0.m4b');
        await manager.settled;
        expect(engine.started.single.fileName, 'ess1.m4b');
      },
    );

    test('records it cannot read leave the rows to go on from', () async {
      await _pending(db, _book, 0);
      repo.infoByPid[_book] = _info(_book, parts: 1);
      engine.trackedError = StateError('undecodable record');

      await manager.recover();
      await manager.settled;

      expect(engine.recovered, 1);
      expect(engine.started.single.fileName, 'ess0.m4b');
    });

    test('a transfer that finished while the app was away lands', () async {
      await _pending(db, _book, 0);
      final file = File('${tmp.path}/ess0.m4b')..writeAsStringSync('bytes');
      engine.tracked = [
        TrackedTransfer(
          taskId: 'old-0',
          pid: _book,
          fileName: 'ess0.m4b',
          state: TransferState.complete,
          path: file.path,
        ),
      ];

      await manager.recover();

      expect(await manager.isComplete(_book), isTrue);
      expect(engine.canceled, ['old-0'], reason: 'its record is forgotten');
    });

    test('a transfer for nothing this device holds is stopped', () async {
      engine.tracked = const [
        TrackedTransfer(taskId: 'old-0', pid: _book, fileName: 'ess0.m4b'),
      ];

      await manager.recover();

      expect(engine.canceled, ['old-0']);
    });

    test('a parked transfer goes on at start where the gate is open', () async {
      await _pending(db, _book, 0);
      repo.infoByPid[_book] = _info(_book, parts: 1);
      engine.tracked = const [
        TrackedTransfer(
          taskId: 'old-0',
          pid: _book,
          fileName: 'ess0.m4b',
          state: TransferState.paused,
        ),
      ];

      await manager.recover();
      await manager.settled;

      expect(engine.resumed, ['old-0']);
      expect(engine.resumedWith, ['https://example.test/$_book/0']);
      expect(engine.canceled, isEmpty);
    });

    test('a transfer that runs behind a shut gate is parked', () async {
      await gate.move(open: false);
      await _pending(db, _book, 0);
      engine.tracked = const [
        TrackedTransfer(taskId: 'old-0', pid: _book, fileName: 'ess0.m4b'),
      ];

      await manager.recover();

      expect(engine.paused, ['old-0']);
    });

    test('a pause from before the restart still holds', () async {
      await _pending(db, _book, 0, state: 'paused');
      repo.infoByPid[_book] = _info(_book, parts: 1);
      engine.tracked = const [
        TrackedTransfer(
          taskId: 'old-0',
          pid: _book,
          fileName: 'ess0.m4b',
          state: TransferState.paused,
        ),
      ];

      await manager.recover();
      await manager.settled;

      expect(engine.resumed, isEmpty);
      await manager.resume(_book);
      await manager.settled;
      expect(engine.resumed, ['old-0']);
    });

    test('the pickup never asks for notifications', () async {
      engine.permission = NotificationPermission.undetermined;
      await _pending(db, _book, 0);
      repo.infoByPid[_book] = _info(_book, parts: 1);

      await manager.recover();
      await manager.settled;

      expect(engine.started, hasLength(1));
      expect(engine.permissionRequests, 0);
    });

    test('a transfer whose free is owed is not fetched again', () async {
      // The commit that dropped the item promised to free what is held and
      // a kill came first: resuming would fetch for an item the server has
      // taken away, ahead of the free that ends it.
      await _pending(db, _book, 0);
      await db.transaction(() => PendingFrees(db).condemn(_book));
      repo.infoByPid[_book] = _info(_book, parts: 1);

      await manager.recover();
      await manager.settled;

      expect(repo.fetched, isEmpty);
      expect(engine.started, isEmpty);
    });

    test('the plugin lets go of a transfer whose free is owed', () async {
      await _pending(db, _book, 0);
      await db.transaction(() => PendingFrees(db).condemn(_book));
      engine.tracked = const [
        TrackedTransfer(taskId: 'old-0', pid: _book, fileName: 'ess0.m4b'),
      ];

      await manager.recover();
      await manager.settled;

      expect(engine.canceled, ['old-0']);
      expect(engine.resumed, isEmpty);
    });

    test('a transfer whose item the mirror lists again is picked up', () async {
      await _pending(db, _book, 0);
      await db.transaction(() => PendingFrees(db).condemn(_book));
      await db
          .into(db.mirrorItems)
          .insert(
            MirrorItemsCompanion.insert(
              pid: _book,
              ulid: _book.substring(3),
              mediaType: 'audiobook',
              title: 'The Book',
              durationMs: 1,
              sortKey: 'book',
            ),
          );
      repo.infoByPid[_book] = _info(_book, parts: 1);

      await manager.recover();
      await manager.settled;

      expect(engine.started.single.fileName, 'ess0.m4b');
    });
  });

  group('freeOwed', () {
    Future<void> promise(String pid) =>
        db.transaction(() => PendingFrees(db).condemn(pid));

    test('takes the files the promise lists and answers its covers', () async {
      final f0 = await _complete(db, tmp, _book, 0, 'ess0');
      final f1 = await _complete(db, tmp, _book, 1, 'ess1');
      await db
          .into(db.artworkPins)
          .insert(
            ArtworkPinsCompanion.insert(
              pid: _book,
              sizePx: 300,
              artUrl: '/art',
              etag: 'a',
              localPath: '/art/book.img',
              sizeBytes: 1,
              pinnedAt: DateTime.utc(2026, 10, 1),
            ),
          );
      await promise(_book);

      final pins = await manager.freeOwed(_book);

      expect(pins!.map((p) => p.sizePx), [300]);
      expect(f0.existsSync(), isFalse);
      expect(f1.existsSync(), isFalse);
      expect(await db.select(db.downloadRecords).get(), isEmpty);
      // The covers are the artwork store's: the promise holds until they go.
      expect(await db.select(db.artworkPins).get(), hasLength(1));
      expect(await PendingFrees(db).settle(_book), isFalse);
    });

    test('owed nothing, it frees nothing', () async {
      final file = await _complete(db, tmp, _book, 0, 'ess0');

      expect(await manager.freeOwed(_book), isNull);

      expect(file.existsSync(), isTrue);
      expect(await db.select(db.downloadRecords).get(), hasLength(1));
    });

    test('a free that leaves an item incomplete says it stopped', () async {
      await _complete(db, tmp, _book, 0, 'ess0');
      await _complete(db, tmp, _book, 1, 'ess1');
      await promise(_book);
      final seen = <DownloadProgress>[];
      manager.progress.listen(seen.add);

      await manager.freeOwed(_book);
      await pumpEventQueue();

      expect(seen.single.stopped, isTrue);
      expect(seen.single.failed, isFalse);
    });

    test('owed nothing, it says nothing', () async {
      await _complete(db, tmp, _book, 0, 'ess0');
      final seen = <DownloadProgress>[];
      manager.progress.listen(seen.add);

      await manager.freeOwed(_book);
      await pumpEventQueue();

      expect(seen, isEmpty);
    });

    test('a pid the mirror lists again keeps every byte', () async {
      final file = await _complete(db, tmp, _book, 0, 'ess0');
      await promise(_book);
      await db
          .into(db.mirrorItems)
          .insert(
            MirrorItemsCompanion.insert(
              pid: _book,
              ulid: _book.substring(3),
              mediaType: 'audiobook',
              title: 'The Book',
              durationMs: 1,
              sortKey: 'book',
            ),
          );

      expect(await manager.freeOwed(_book), isNull);

      expect(file.existsSync(), isTrue);
      expect(await db.select(db.downloadRecords).get(), hasLength(1));
    });

    test(
      'a request queued ahead of it is seen by it, and keeps the lot',
      () async {
        // The gap between a check made outside the chain and a delete made
        // inside it: a request already waiting writes its rows first.
        final f0 = await _complete(db, tmp, _book, 0, 'ess0');
        await promise(_book);
        repo
          ..infoByPid[_track] = _info(_track, parts: 1)
          ..infoByPid[_book] = _info(_book, parts: 2);
        engine.describeGate = Completer<void>();
        final holding = manager.download(_track);
        await pumpEventQueue();
        final request = manager.download(_book);
        await pumpEventQueue();
        final freeing = manager.freeOwed(_book);
        await pumpEventQueue();

        engine.describeGate!.complete();
        await Future.wait([holding, request]);
        final freed = await freeing;

        // Its second file is a new row, taken up after the commit, so the
        // free finds the pid no longer owed and takes nothing of it.
        expect(freed, isNull);
        expect(f0.existsSync(), isTrue);
        expect(
          (await db.select(db.downloadRecords).get())
              .where((r) => r.pid == _book)
              .map((r) => r.fileIndex),
          unorderedEquals([0, 1]),
        );
        expect(engine.canceled, isEmpty);
        expect(await PendingFrees(db).due(), isEmpty, reason: 'forgotten');
      },
    );

    test(
      'a file taken up after the check is not deleted with the rest',
      () async {
        // A writer outside the chain (a kind change moving a download in)
        // can land between the decision and the delete: the free takes the
        // rows the promise lists, and no others.
        repo.infoByPid[_book] = _info(_book, parts: 1);
        await manager.download(_book);
        expect(engine.started, hasLength(1));
        await promise(_book);
        final late = File('${tmp.path}/late.m4b')..writeAsStringSync('late');
        engine.onCancel = () => db
            .into(db.downloadRecords)
            .insert(
              DownloadRecordsCompanion.insert(
                pid: _book,
                fileIndex: 5,
                essenceHash: 'late',
                etag: '1-1',
                fileName: 'late.m4b',
                localPath: late.path,
                sizeBytes: 4,
                state: 'complete',
              ),
            );

        final pins = await manager.freeOwed(_book);

        expect(pins, isEmpty);
        expect(engine.canceled, ['task-0'], reason: 'its transfer is stopped');
        final rows = await db.select(db.downloadRecords).get();
        expect(rows.map((r) => r.fileIndex), [5]);
        expect(late.existsSync(), isTrue);
      },
    );

    test('a download that landed after the commit is still freed', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await promise(_book);
      // It finishes before the free comes round.
      final landed = File('${tmp.path}/ess0.m4b')..writeAsStringSync('b');
      await engine.report(
        'task-0',
        state: TransferState.complete,
        path: landed.path,
        pid: _book,
        fileName: 'ess0.m4b',
      );
      expect(await manager.isComplete(_book), isTrue);

      final pins = await manager.freeOwed(_book);

      expect(pins, isEmpty);
      expect(await manager.isComplete(_book), isFalse);
      expect(await db.select(db.downloadRecords).get(), isEmpty);
      expect(await PendingFrees(db).settle(_book), isTrue);
    });

    test('a transfer that finished while the app was down is unlinked by '
        'the free', () async {
      // The commit promised the free while the transfer was going, the run
      // ended before the free, and the plugin finished the file with no
      // one to say so: it sits where the plugin puts it, and no row names
      // it until recovery has read the plugin's record.
      await _pending(db, _book, 0);
      await promise(_book);
      final file = File('${tmp.path}/ess0.m4b')..writeAsStringSync('audio');
      engine.tracked = [
        TrackedTransfer(
          taskId: 'old-0',
          pid: _book,
          fileName: 'ess0.m4b',
          state: TransferState.complete,
          path: file.path,
        ),
      ];

      final said = <DownloadProgress>[];
      final sub = manager.progress.listen(said.add);
      addTearDown(sub.cancel);

      await manager.recover();
      await manager.settled;
      final pins = await manager.freeOwed(_book);

      expect(pins, isEmpty);
      expect(file.existsSync(), isFalse, reason: 'no file left behind');
      expect(await db.select(db.downloadRecords).get(), isEmpty);
      expect(await PendingFrees(db).settle(_book), isTrue);
      // Not resumed, the plugin's record goes with the other strays, and
      // no screen is told an item that is going has arrived.
      expect(repo.fetched, isEmpty);
      expect(engine.canceled, ['old-0']);
      expect(said.where((p) => p.complete), isEmpty);
    });

    test('a file another pid holds stays for it', () async {
      await _complete(db, tmp, _book, 0, 'shared');
      final theirs = await _complete(db, tmp, _track, 0, 'shared');
      await promise(_book);

      await manager.freeOwed(_book);

      final rows = await db.select(db.downloadRecords).get();
      expect(rows.map((r) => r.pid), [_track]);
      expect(theirs.existsSync(), isTrue, reason: 'still referenced');
    });
  });

  group('the media sweep', () {
    late Directory media;

    setUp(() {
      media = Directory('${tmp.path}/media')..createSync();
      engine.mediaDir = media.path;
    });

    File put(String name, {Directory? in_}) =>
        File('${(in_ ?? media).path}/$name')..writeAsStringSync('bytes');

    Future<void> record(String pid, int index, File file) => db
        .into(db.downloadRecords)
        .insert(
          DownloadRecordsCompanion.insert(
            pid: pid,
            fileIndex: index,
            essenceHash: 'ess$index',
            etag: '1-1',
            fileName: 'ess$index.m4b',
            localPath: file.path,
            sizeBytes: 5,
            state: 'complete',
          ),
        );

    List<String> left() =>
        media
            .listSync()
            .map((e) => e.uri.pathSegments.where((s) => s.isNotEmpty).last)
            .toList()
          ..sort();

    test('removes a file no record names', () async {
      final kept = put('ess0.m4b');
      await record(_book, 0, kept);
      put('orphan.m4b');
      put('another.flac');

      await manager.recover();
      await manager.settled;

      expect(left(), ['ess0.m4b']);
    });

    test('keeps a file a record names, whether or not it holds the path '
        'yet', () async {
      await record(_book, 0, put('ess0.m4b'));
      // A transfer that finished and has not been landed: its row is
      // there, naming the destination it was started for, and its path is
      // not.
      await _pending(db, _track, 1);
      put('ess1.m4b');

      await manager.recover();
      await manager.settled;

      expect(left(), ['ess0.m4b', 'ess1.m4b']);
    });

    test('keeps a file a record names by its path alone', () async {
      // A record written under another naming: its destination name is not
      // the file's, its path is.
      final legacy = put('older-name.m4b');
      await db
          .into(db.downloadRecords)
          .insert(
            DownloadRecordsCompanion.insert(
              pid: _book,
              fileIndex: 0,
              essenceHash: 'ess0',
              etag: '1-1',
              fileName: 'ess0.m4b',
              localPath: legacy.path,
              sizeBytes: 5,
              state: 'complete',
            ),
          );
      put('orphan.m4b');

      await manager.recover();
      await manager.settled;

      expect(left(), ['older-name.m4b']);
    });

    /// The row of an item downloaded under [fileName], at [path].
    Future<void> recordAs(String pid, String fileName, String path) => db
        .into(db.downloadRecords)
        .insert(
          DownloadRecordsCompanion.insert(
            pid: pid,
            fileIndex: 0,
            essenceHash: 'ess0',
            etag: '1-1',
            fileName: fileName,
            localPath: path,
            sizeBytes: 5,
            state: 'complete',
          ),
        );

    test('where names differing in case are one file, keeps the file a '
        'record names in another case', () async {
      // Two items of one recording, each named with the extension as the
      // server spells it, hold one file there, in the spelling of the
      // transfer that made it. The first item's row went with it, and the
      // file stayed for the second, whose row spells it otherwise.
      final shared = put('ess0.flac');
      await recordAs(_track, 'ess0.FLAC', '${media.path}/ess0.FLAC');
      manager.dispose();
      manager = build(foldsCase: (_) => true);

      await manager.recover();
      await manager.settled;

      expect(shared.existsSync(), isTrue);
    });

    test('where they are two files, the one no record names goes', () async {
      final played = put('ess0.FLAC');
      await recordAs(_track, 'ess0.FLAC', played.path);
      // What the removed item left: its own file, by its own spelling.
      final left0 = put('ess0.flac');
      if (FileSystemEntity.identicalSync(played.path, left0.path)) {
        markTestSkipped('this filesystem folds case');
        return;
      }

      await manager.recover();
      await manager.settled;

      expect(left(), ['ess0.FLAC']);
    });

    test('keeps what a live transfer is writing', () async {
      await _pending(db, _book, 1);
      put('ess1.m4b');
      // Where the plugin falls back to when it cannot keep its temporary
      // file elsewhere, hidden or not, beside the destination.
      put('.com.bbflight.background_downloader123456');
      put('com.bbflight.background_downloader654321');
      put('orphan.m4b');
      engine.tracked = const [
        TrackedTransfer(taskId: 'old-0', pid: _book, fileName: 'ess1.m4b'),
      ];

      await manager.recover();
      await manager.settled;

      expect(left(), [
        '.com.bbflight.background_downloader123456',
        'com.bbflight.background_downloader654321',
        'ess1.m4b',
      ]);
    });

    test('keeps anything outside the media directory, and a directory in '
        'it', () async {
      final outside = put('orphan.m4b', in_: tmp);
      final nested = Directory('${media.path}/nested')..createSync();
      final inner = put('inner.m4b', in_: nested);
      Directory('${media.path}/empty').createSync();
      put('orphan.m4b');

      await manager.recover();
      await manager.settled;

      expect(outside.existsSync(), isTrue);
      expect(inner.existsSync(), isTrue);
      expect(left(), ['empty', 'nested']);
    });

    test('a directory that is not there is no error', () async {
      engine.mediaDir = '${tmp.path}/never-made';

      await manager.recover();
      await manager.settled;

      expect(engine.recovered, 1, reason: 'the start went on');
    });

    test('an engine with no directory is not asked to sweep', () async {
      engine.mediaDir = null;
      put('orphan.m4b');

      await manager.recover();
      await manager.settled;

      expect(left(), ['orphan.m4b']);
      expect(engine.calls, isNot(contains('media')));
    });

    test('runs once per start', () async {
      put('first.m4b');
      await manager.recover();
      await manager.settled;
      expect(left(), isEmpty);

      // Later in the run the directory is no longer quiet: a completion
      // can be waiting to be landed.
      put('later.m4b');
      await manager.recover();
      await manager.settled;

      expect(left(), ['later.m4b']);
    });

    test('runs ahead of anything that could write, and holds the rest of '
        'the manager back', () async {
      repo.infoByPid[_track] = _info(_track, parts: 1);
      await _pending(db, _book, 0);
      repo.infoByPid[_book] = _info(_book, parts: 1);
      engine.mediaGate = Completer<void>();

      final recovering = manager.recover();
      await pumpEventQueue();
      // A request and a free arrive while the directory is being read.
      final downloading = manager.download(_track);
      final freeing = manager.freeOwed(_track);
      await pumpEventQueue();
      expect(engine.started, isEmpty, reason: 'nothing writes meanwhile');
      expect(engine.recovered, 0, reason: 'nor has the plugin started');

      engine.mediaGate!.complete();
      await Future.wait([recovering, downloading, freeing]);
      await manager.settled;

      final order = engine.calls;
      expect(order.indexOf('media'), lessThan(order.indexOf('recover')));
      expect(
        order.indexOf('media'),
        lessThan(order.indexWhere((c) => c.startsWith('start:'))),
      );
    });

    test('a finished file an owed pid left is named by its row until the '
        'free unlinks it', () async {
      await _pending(db, _book, 0);
      await db.transaction(() => PendingFrees(db).condemn(_book));
      final file = put('ess0.m4b');
      engine.tracked = [
        TrackedTransfer(
          taskId: 'old-0',
          pid: _book,
          fileName: 'ess0.m4b',
          state: TransferState.complete,
          path: file.path,
        ),
      ];

      await manager.recover();
      await manager.settled;
      expect(file.existsSync(), isTrue, reason: 'a row names it');
      await manager.freeOwed(_book);

      expect(left(), isEmpty);
    });

    test('a completion that landed after its row was gone is swept at the '
        'next start', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      // The listener removes it, and the transfer finishes anyway: the
      // plugin puts the file in place, and its event finds no row.
      await manager.remove(_book);
      final stranded = put('ess0.m4b');
      await engine.report(
        'task-0',
        state: TransferState.complete,
        path: stranded.path,
        pid: _book,
        fileName: 'ess0.m4b',
      );
      expect(stranded.existsSync(), isTrue, reason: 'nothing names it');
      expect(await db.select(db.downloadRecords).get(), isEmpty);

      // The next start.
      manager.dispose();
      engine = FakeTransferEngine()..mediaDir = media.path;
      manager = build();
      await manager.recover();
      await manager.settled;

      expect(stranded.existsSync(), isFalse);
    });
  });

  group('notifications', () {
    test('an item describes its notices before its first part', () async {
      await db
          .into(db.mirrorItems)
          .insert(
            MirrorItemsCompanion.insert(
              pid: _book,
              ulid: 'BOOK01',
              mediaType: 'audiobook',
              title: 'There And Back Again',
              durationMs: 1000,
              sortKey: 'there',
            ),
          );
      repo.infoByPid[_book] = _info(_book, parts: 20);

      await manager.download(_book);

      expect(engine.calls, [
        'describe:$_book',
        'describe:$_book.parts',
        'start:task-0',
      ]);
      expect(engine.described.map((g) => g.announceDone), [true, false]);
      final first = engine.started.single;
      expect(first.displayName, 'There And Back Again (1/20)');
      expect(first.group, '$_book.parts');
    });

    test('only the last part announces the item', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      await land('task-0', 'ess0.m4b');

      expect(engine.started.last.group, _book);
      expect(engine.started.last.displayName, 'part0.m4b (2/2)');
    });

    test("a one-file item keeps its file's own name", () async {
      repo.infoByPid[_track] = _info(_track, parts: 1);

      await manager.download(_track);

      expect(engine.started.single.displayName, 'part0.m4b');
      expect(engine.started.single.group, _track);
      expect(engine.described.map((g) => g.id), [_track]);
    });

    test('an undetermined permission is asked of the OS once a run', () async {
      engine.permission = NotificationPermission.undetermined;
      repo.infoByPid[_book] = _info(_book, parts: 1);
      repo.infoByPid[_track] = _info(_track, parts: 1);

      await manager.download(_book);
      await manager.download(_track);

      expect(engine.permissionRequests, 1);
    });

    test('a denial with a rationale asks the app before the OS', () async {
      engine.permission = NotificationPermission.deniedExplainable;
      final asks = <void>[];
      manager.notificationRationale.listen(asks.add);
      repo.infoByPid[_book] = _info(_book, parts: 1);
      repo.infoByPid[_track] = _info(_track, parts: 1);

      await manager.download(_book);
      await manager.download(_track);
      await pumpEventQueue();

      expect(asks, hasLength(1));
      expect(engine.permissionRequests, 0);
      await manager.requestNotificationPermission();
      expect(engine.permissionRequests, 1);
    });

    test('a plain denial is taken as the answer', () async {
      engine.permission = NotificationPermission.denied;
      final asks = <void>[];
      manager.notificationRationale.listen(asks.add);
      repo.infoByPid[_book] = _info(_book, parts: 1);

      await manager.download(_book);
      await pumpEventQueue();

      expect(asks, isEmpty);
      expect(engine.permissionRequests, 0);
    });

    test('a download does not wait on the permission prompt', () async {
      engine
        ..permission = NotificationPermission.undetermined
        ..requestGate = Completer<void>();
      repo.infoByPid[_book] = _info(_book, parts: 1);

      await manager.download(_book);

      expect(engine.started, hasLength(1));
      engine.requestGate!.complete();
    });

    test('two asks at once reach the OS once', () async {
      engine.requestGate = Completer<void>();

      final first = manager.requestNotificationPermission();
      final second = manager.requestNotificationPermission();
      engine.requestGate!.complete();
      await Future.wait([first, second]);

      expect(engine.permissionRequests, 1);
    });
  });

  group('bookkeeping', () {
    test('an item with nothing left has nothing to act on', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await completeAll(_book);

      expect(await manager.pause(_book), isFalse);
      await manager.resume(_book);
      expect(engine.resumed, isEmpty);
      await manager.cancel(_book);
      expect(engine.canceled, isEmpty);
    });

    test('a second report for a finished transfer is ignored', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      final id = engine.ids.single;
      final real = File('${tmp.path}/ess0.m4b')..writeAsStringSync('a');
      await engine.report(id, state: TransferState.complete, path: real.path);

      final seen = <DownloadProgress>[];
      manager.progress.listen(seen.add);
      final elsewhere = File('${tmp.path}/elsewhere.m4b')
        ..writeAsStringSync('b');
      await engine.report(
        id,
        state: TransferState.complete,
        path: elsewhere.path,
      );

      expect(seen, isEmpty);
      final row = await db.select(db.downloadRecords).getSingle();
      expect(row.localPath, real.path);
    });

    test('a failed transfer is forgotten too', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      final id = engine.ids.single;
      await engine.report(id, state: TransferState.failed);

      final seen = <DownloadProgress>[];
      manager.progress.listen(seen.add);
      await engine.report(id, state: TransferState.failed);
      expect(seen, isEmpty);
    });
  });

  group('localFor', () {
    test('answers the parts in reading order, with their durations', () async {
      repo.infoByPid[_book] = _info(_book, parts: 3);
      await manager.download(_book);
      final paths = await completeAll(_book);

      final local = await manager.localFor(_book);
      expect(local!.parts.map((p) => p.path), paths);
      expect(local.parts.map((p) => p.durationMs), [60000, 60000, 60000]);
      expect(local.sequenced, isTrue);
    });

    test('parts with no stored duration cannot be sequenced', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2, durationMs: null);
      await manager.download(_book);
      await completeAll(_book);

      final local = await manager.localFor(_book);
      expect(local!.parts, hasLength(2));
      expect(local.sequenced, isFalse);
    });

    test('answers nothing while a part is still pending', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      await land(engine.ids[0], 'ess0.m4b');

      expect(await manager.localFor(_book), isNull);
    });

    test('answers nothing when the bytes were evicted behind us', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      final paths = await completeAll(_book);
      File(paths.single).deleteSync();

      expect(await manager.localFor(_book), isNull);
    });

    test('carries a carved track its window', () async {
      repo.infoByPid[_track] = _carved(startMs: 60000, endMs: 240000);
      await manager.download(_track);
      await completeAll(_track);

      final local = await manager.localFor(_track);
      expect(local!.spanStartMs, 60000);
      expect(local.spanEndMs, 240000);
    });

    test('a held file takes a changed window without downloading '
        'again', () async {
      repo.infoByPid[_track] = _carved(startMs: 60000, endMs: 240000);
      await manager.download(_track);
      await completeAll(_track);

      // The cue sheet was corrected, and then taken away.
      for (final (startMs, endMs) in <(int?, int?)>[
        (62000, 238000),
        (null, null),
      ]) {
        repo.infoByPid[_track] = _carved(startMs: startMs, endMs: endMs);
        await manager.download(_track);

        final local = await manager.localFor(_track);
        expect((local!.spanStartMs, local.spanEndMs), (startMs, endMs));
      }
      expect(engine.started, hasLength(1), reason: 'nothing is fetched again');
    });

    test('a held file, and one still downloading, play the window the sync '
        'brings', () async {
      final sync = SyncEngine(
        db: db,
        repository: repo,
        channelFactory: neverConnects(),
      );
      addTearDown(sync.dispose);
      Future<void> trimmed((int, int)? span) async {
        repo.catalogPages.add(
          CatalogSyncPage(
            entries: [
              CatalogSyncEntry(
                op: 'upsert',
                pid: _track,
                item: repo.item(_track, 'Track', span: span),
              ),
            ],
            nextSince: 'cur-1',
          ),
        );
        await sync.pullCatalog();
      }

      repo.infoByPid[_track] = _info(_track, parts: 1);
      await manager.download(_track);
      await trimmed((12340, 48340));
      await completeAll(_track);
      for (final span in [(12340, 48340), (0, 50000), null]) {
        await trimmed(span);

        final local = await manager.localFor(_track);
        expect((local!.spanStartMs, local.spanEndMs), (span?.$1, span?.$2));
      }
      expect(engine.started, hasLength(1), reason: 'nothing is fetched again');
    });

    test('a file still downloading takes a changed window', () async {
      repo.infoByPid[_track] = _carved(startMs: 60000, endMs: 240000);
      await manager.download(_track);

      repo.infoByPid[_track] = _carved(startMs: 62000, endMs: 238000);
      await manager.download(_track);
      await completeAll(_track);

      final local = await manager.localFor(_track);
      expect((local!.spanStartMs, local.spanEndMs), (62000, 238000));
      expect(engine.started, hasLength(1), reason: 'the transfer goes on');
    });
  });

  group('an item whose kind changed', () {
    const ulid = '01JZX5N8QW3F4V9T2B7KDKIND01';

    /// The mirror's row for the item as it is now, and one complete file
    /// on disk under [heldAs].
    Future<String> mirrored(String now, {required String heldAs}) async {
      await db
          .into(db.mirrorItems)
          .insert(
            MirrorItemsCompanion.insert(
              pid: now,
              ulid: ulid,
              mediaType: now.startsWith('bk-') ? 'audiobook' : 'music',
              title: 'Kind',
              durationMs: 60000,
              sortKey: 'kind',
            ),
          );
      final file = File(p.join(tmp.path, 'kind.mp3'))..writeAsStringSync('x');
      await db
          .into(db.downloadRecords)
          .insert(
            DownloadRecordsCompanion.insert(
              pid: heldAs,
              fileIndex: 0,
              essenceHash: 'kind',
              etag: '1-1',
              fileName: 'kind.mp3',
              localPath: file.path,
              sizeBytes: 1,
              state: 'complete',
            ),
          );
      return file.path;
    }

    test('is found under the pid it had', () async {
      // A queue entry saved before the delta still names the book.
      final path = await mirrored('tr-$ulid', heldAs: 'tr-$ulid');

      expect((await manager.localFor('bk-$ulid'))!.parts.single.path, path);
      expect(await manager.isComplete('bk-$ulid'), isTrue);
    });

    test('never takes what its old pid left for its new one', () async {
      // A track folded into a book, its file not yet reclaimed: the book
      // is more than that file.
      final path = await mirrored('bk-$ulid', heldAs: 'tr-$ulid');

      expect(await manager.localFor('bk-$ulid'), isNull);
      expect(await manager.isComplete('bk-$ulid'), isFalse);
      expect((await manager.localFor('tr-$ulid'))!.parts.single.path, path);
    });
  });

  group('stored', () {
    test('is per item, with its files summed', () async {
      repo.infoByPid[_book] = _info(_book, parts: 3);
      await manager.download(_book);
      await completeAll(_book);
      repo.infoByPid[_track] = _info(_track, parts: 1, hashPrefix: 'tr');
      await manager.download(_track);

      final rows = await manager.stored();
      final book = rows.firstWhere((r) => r.pid == _book);
      expect(book.files, 3);
      expect(book.sizeBytes, 3 * 4194304);
      expect(book.complete, isTrue);
      expect(book.title, repo.infoByPid[_book]!.files.first.fileName);
      final track = rows.firstWhere((r) => r.pid == _track);
      expect(track.complete, isFalse);
      expect(track.paused, isFalse);
      expect(track.active, isTrue);
    });

    test(
      'reads an item a previous run left as the recovery leaves it',
      () async {
        await _pending(db, _book, 0);
        repo.infoByPid[_book] = _info(_book, parts: 1);
        final recovered = manager.recover();

        expect((await manager.stored()).single.active, isTrue);
        await recovered;
        await manager.settled;
      },
    );
  });

  test('a record survives a schema upgrade with its duration null', () async {
    await db
        .into(db.downloadRecords)
        .insert(
          DownloadRecordsCompanion.insert(
            pid: _book,
            fileIndex: 0,
            essenceHash: 'old',
            etag: '1-1',
            fileName: 'old.m4b',
            localPath: '${tmp.path}/old.m4b',
            sizeBytes: 10,
            state: 'complete',
            durationMs: const Value(null),
          ),
        );
    File('${tmp.path}/old.m4b').writeAsStringSync('x');

    final local = await manager.localFor(_book);
    expect(local!.parts.single.durationMs, isNull);
    expect(local.sequenced, isFalse);
  });

  group('endings', () {
    Future<List<DownloadProgress>> watch() async {
      final seen = <DownloadProgress>[];
      manager.progress.listen(seen.add);
      return seen;
    }

    test("a failure of this device's own is told as one", () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      final seen = await watch();

      await engine.report(engine.ids.single, state: TransferState.failed);

      expect(seen.single.failure, DownloadFailure.device);
      expect(seen.single.failed, isTrue);
      expect(seen.single.stopped, isFalse);
    });

    for (final (status, reason) in <(int, DownloadFailure)>[
      (401, DownloadFailure.refused),
      (403, DownloadFailure.refused),
      (404, DownloadFailure.gone),
      (410, DownloadFailure.gone),
      (416, DownloadFailure.interrupted),
    ]) {
      test('a file answered $status on every fresh URL is taken at its word: '
          '${reason.name}', () async {
        repo.infoByPid[_book] = _info(_book, parts: 1);
        await manager.download(_book);
        final seen = await watch();

        for (var i = 0; i < 4; i++) {
          expect(await states(), ['pending']);
          await engine.report(
            'task-0',
            state: TransferState.failed,
            httpStatus: status,
          );
          await manager.settled;
          await waitOut();
        }

        expect(engine.resumed, hasLength(3));
        expect(await states(), isEmpty);
        expect(seen.where((p) => p.failed).single.failure, reason);
      });
    }

    for (final status in [401, 403, 404, 408, 410]) {
      test('but not where the item has something to lose: a file answered '
          '$status is asked for on and on', () async {
        repo.infoByPid[_book] = _info(_book, parts: 2);
        await manager.download(_book);
        Future<void> refuse(String taskId, {bool kept = false}) async {
          for (var i = 0; i < 10; i++) {
            await engine.report(
              taskId,
              state: TransferState.failed,
              httpStatus: status,
              kept: kept,
            );
            await manager.settled;
            await waitOut();
          }
        }

        await engine.report('task-0', fraction: 0.4);
        await refuse('task-0', kept: true);
        expect(engine.resumed, hasLength(10));
        await land('task-0', 'ess0.m4b');
        await refuse('task-1');
        expect(engine.resumed, hasLength(20));
        expect(await states(), ['complete', 'pending']);

        // The server's word that the item is gone ends it.
        repo.infoByPid.remove(_book);
        final seen = await watch();
        await refuse('task-1');
        expect(await states(), isEmpty);
        expect(seen.last.failure, DownloadFailure.gone);
      });
    }

    test('an item the server no longer has is gone', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      final seen = await watch();
      repo.infoByPid.remove(_book);

      await engine.report(
        engine.ids.single,
        state: TransferState.failed,
        httpStatus: 401,
      );
      await manager.settled;

      expect(seen.single.failure, DownloadFailure.gone);
    });

    test('a start the engine refuses is an interruption', () async {
      engine.refuse = true;
      repo.infoByPid[_book] = _info(_book, parts: 1);
      final seen = await watch();

      await manager.download(_book);
      await pumpEventQueue();

      expect(seen.single.failure, DownloadFailure.interrupted);
    });

    test('a cancel from the notification is a stop, not a failure', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      final seen = await watch();

      await engine.report(engine.ids.single, state: TransferState.canceled);

      expect(seen.single.stopped, isTrue);
      expect(seen.single.failed, isFalse);
      expect(seen.single.complete, isFalse);
      expect(await db.select(db.downloadRecords).get(), isEmpty);
    });

    test('a cancel says the item stopped', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      final seen = await watch();

      await manager.cancel(_book);
      await pumpEventQueue();

      expect(seen.single.stopped, isTrue);
      expect(seen.single.failed, isFalse);
    });

    test('a removal says the item stopped', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await completeAll(_book);
      final seen = await watch();

      await manager.remove(_book);
      await pumpEventQueue();

      expect(seen.single.stopped, isTrue);
    });

    test('removing what it does not hold says nothing', () async {
      final seen = await watch();

      await manager.remove(_book);
      await pumpEventQueue();

      expect(seen, isEmpty);
    });

    test('a refresh with nothing to fetch leaves a whole item be', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await completeAll(_book);
      repo.infoByPid[_book] = _info(_book, parts: 0);
      final seen = await watch();

      await manager.download(_book);
      await pumpEventQueue();

      expect(seen, isEmpty);
      expect(await manager.isComplete(_book), isTrue);
    });

    test('an item with nothing to fetch says it stopped', () async {
      repo.infoByPid[_book] = _info(_book, parts: 0);
      final seen = await watch();

      await manager.download(_book);
      await pumpEventQueue();

      expect(seen.single.stopped, isTrue);
      expect(engine.started, isEmpty);
    });

    test('nothing to fetch for an item part way drops what it held, then '
        'says it stopped', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      await land(engine.ids.single, 'ess0.m4b');
      repo.infoByPid[_book] = _info(_book, parts: 0);
      final seen = await watch();

      await manager.download(_book);
      await manager.settled;

      expect(seen.single.stopped, isTrue);
      expect(await db.select(db.downloadRecords).get(), isEmpty);
      expect(engine.canceled, [engine.ids.last]);
      expect(await manager.pause(_book), isFalse, reason: 'nothing held');
    });
  });

  group('storedItem', () {
    test('answers null for an item it does not hold', () async {
      expect(await manager.storedItem(_book), isNull);
    });

    test("answers one item's holding as stored() lists it", () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);

      final running = await manager.storedItem(_book);
      expect(running!.pid, _book);
      expect(running.files, 2);
      expect(running.complete, isFalse);
      expect(running.paused, isFalse);

      await manager.pause(_book);
      expect((await manager.storedItem(_book))!.paused, isTrue);

      await manager.resume(_book);
      await completeAll(_book);
      expect((await manager.storedItem(_book))!.complete, isTrue);
    });

    test(
      'an item it is moving reads active, held by the gate or not',
      () async {
        repo.infoByPid[_book] = _info(_book, parts: 1);
        await manager.download(_book);
        expect((await manager.storedItem(_book))!.active, isTrue);

        await gate.move(open: false);
        expect((await manager.storedItem(_book))!.active, isTrue);
      },
    );

    test('a paused item does not read active', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      await manager.pause(_book);

      expect((await manager.storedItem(_book))!.active, isFalse);
    });

    test('rows nothing moves do not read active', () async {
      await _pending(db, _book, 0);

      final item = await manager.storedItem(_book);
      expect(item!.complete, isFalse);
      expect(item.active, isFalse);
    });

    test(
      'an item a previous run left reads active once it is picked up',
      () async {
        await _pending(db, _book, 0);
        repo.infoByPid[_book] = _info(_book, parts: 1);
        final recovered = manager.recover();

        expect((await manager.storedItem(_book))!.active, isTrue);
        await recovered;
        await manager.settled;
      },
    );

    test('an item a not-found parked does not read active', () async {
      await _complete(db, tmp, _book, 0, 'ess0');
      await _pending(db, _book, 1, server: 'http://elsewhere.test');
      await manager.recover();
      await manager.settled;

      final item = await manager.storedItem(_book);
      expect(item!.complete, isFalse);
      expect(item.active, isFalse);
    });
  });

  group('pause and resume', () {
    test('say so on the progress stream, keeping how far it got', () async {
      repo.infoByPid[_book] = _info(_book, parts: 2);
      await manager.download(_book);
      await engine.report(engine.ids.single, fraction: 0.5);
      final seen = <DownloadProgress>[];
      manager.progress.listen(seen.add);

      await manager.pause(_book);
      await pumpEventQueue();
      expect(seen.single.paused, isTrue);
      expect(seen.single.fraction, 0.25);
      expect(seen.single.complete, isFalse);
      expect(seen.single.stopped, isFalse);

      await manager.resume(_book);
      await pumpEventQueue();
      expect(seen, hasLength(2));
      expect(seen.last.paused, isFalse);
      expect(seen.last.fraction, 0.25);
    });

    test('a resume of an item not paused says nothing', () async {
      repo.infoByPid[_book] = _info(_book, parts: 1);
      await manager.download(_book);
      final seen = <DownloadProgress>[];
      manager.progress.listen(seen.add);

      await manager.resume(_book);
      await pumpEventQueue();

      expect(seen, isEmpty);
    });
  });
}
