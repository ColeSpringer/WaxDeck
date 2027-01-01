import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:drift/drift.dart';
import 'package:path/path.dart' as p;
import 'package:waxdeck_api/waxdeck_api.dart';

import 'database.dart';
import 'downloads_port.dart';
import 'media_url_life.dart';
import 'mirror_pages.dart';
import 'pending_frees.dart';
import 'transfer_engine.dart';
import 'transfer_engine_io.dart'
    if (dart.library.js_interop) 'transfer_engine_stub.dart';

/// Where one file of an item stands. Only the manager moves a file between
/// stages: the engine's reports of pausing and running say what happened,
/// not who holds the file now.
enum _Stage {
  /// In the manager's queue; the engine has not seen it.
  queued,

  /// Handed to the engine.
  running,

  /// Paused by the gate, which wakes it.
  parked,

  /// Paused by the listener, who wakes it.
  stopped,
}

/// One unfinished file of an item.
class _Part {
  _Part(this.index, this.fileName);

  final int index;
  final String fileName;
  var stage = _Stage.queued;
  String? taskId;

  /// Whether it was told to stop, and nobody has waited for that since.
  var stopping = false;

  /// The speed its transfer's URL is held to, in kbit/s; null for none.
  int? maxKbps;

  /// The furthest it got since it last began as a transfer of its own, and how
  /// often it has failed since.
  var reached = 0.0;
  var failures = 0;

  /// Whether a byte has come since it last set out, and how often the
  /// platform has stopped it in the background after one had.
  var came = false;
  var stops = 0;
}

/// An item with files still to fetch.
class _Item {
  _Item(this.pid);

  final String pid;

  /// Its unfinished files, in file order.
  final parts = <_Part>[];

  var files = 0;
  var title = '';

  /// The listener's pause, which the rows keep across a restart.
  var paused = false;

  /// How far along it last said it was, which a pause and a resume repeat.
  var fraction = 0.0;

  DownloadInfo? info;

  /// Until when [info] is started from. Null once a file of it has stopped
  /// by itself: what takes that up again asks the server first.
  DateTime? staleAt;

  /// The speed [info]'s URLs are held to.
  int? maxKbps;

  var fetching = false;
  var failures = 0;
  Timer? retry;

  /// What the server was last asked for in vain, for the item or for a file,
  /// where it is to be asked again.
  DownloadWait? waiting;

  /// Whether the platform keeps stopping it, so that it waits for a charger
  /// or for the app in front.
  var benched = false;

  /// The server whose not-found left the item waiting. It is not asked
  /// again: another server, or the next start, reads the item.
  String? parkedOn;
}

/// The download manager: a queue of files handed to a [TransferEnginePort]
/// one per item, a few items at a time, and the records of what is on
/// disk. Files are named by essence hash, so a retag never costs a fetch.
class BackgroundDownloadManager implements DownloadManagerPort {
  /// An essence hash (`sha256/mp3-frames-v1:<hex>`) as a portable file
  /// name stem. Percent-escaped, `%` included, so two hashes can never
  /// share a name and so a file that [_discard] thinks nobody else holds.
  static String _safeStem(String essenceHash) {
    final out = StringBuffer();
    for (final byte in utf8.encode(essenceHash)) {
      if (_portableNameByte(byte)) {
        out.writeCharCode(byte);
      } else {
        out.write('%${byte.toRadixString(16).toUpperCase().padLeft(2, '0')}');
      }
    }
    return out.toString();
  }

  /// Whether [byte] is an ASCII character every filesystem WaxDeck runs
  /// on accepts in a name. `%` is deliberately absent: it is the escape
  /// character above, so it has to escape itself.
  static bool _portableNameByte(int byte) =>
      (byte >= 0x30 && byte <= 0x39) || // 0-9
      (byte >= 0x41 && byte <= 0x5A) || // A-Z
      (byte >= 0x61 && byte <= 0x7A) || // a-z
      byte == 0x2E || // .
      byte == 0x5F || // _
      byte == 0x2D; // -

  BackgroundDownloadManager({
    required this.db,
    required this.repository,
    TransferEnginePort? engine,
    required this.copy,
    this.gate = const OpenGate(),
    this.clock = DateTime.now,
    this.maxRunning = 3,
    this.timer = Timer.new,
    this.maxKbps = _noLimit,
    this.wake = _awake,
    bool Function(List<File> files)? foldsCase,
  }) : engine = engine ?? BackgroundTransferEngine(),
       foldsCase = foldsCase ?? _foldsCase {
    _events = this.engine.events.listen(
      (event) => _later(() => _onEvent(event)),
    );
    _gateChanges = gate.changes.listen((open) {
      _open = open;
      _later(open ? _opened : _shut);
    });
  }

  static int? _noLimit() => null;

  static void _awake(WakeFor what, Duration wait) {}

  final MirrorDatabase db;

  /// The speed this device downloads at, in kbit/s; null for no limit.
  /// The server holds the URLs it answers to it (the engine cannot slow a
  /// transfer), so another speed takes new URLs ([speedChanged]).
  final int? Function() maxKbps;

  /// Has the platform run the app again for something, once a wait is over
  /// and there is a connection, and say so ([woken]). The latest asked for
  /// is the one that comes, of each kind.
  final void Function(WakeFor what, Duration wait) wake;

  /// Holds transfers back while it is shut: nothing starts, what runs
  /// parks, and both go on when it opens.
  final TransferGate gate;

  /// A notice's words, asked for as each item starts so they follow the
  /// app's language.
  final DownloadCopy Function() copy;

  final DateTime Function() clock;

  /// How many items fetch at once, each one file at a time.
  final int maxRunning;

  /// Schedules a retry; a seam for tests.
  final Timer Function(Duration, void Function()) timer;

  /// Whether the media directory takes names that differ only in case for
  /// one file, asked of the files listed in it; a seam for tests, whose
  /// filesystem does not fold.
  final bool Function(List<File> files) foldsCase;

  /// Resolved per call, never captured: the manager outlives a server
  /// switch on purpose (it owns every in-flight transfer), so the
  /// repository it would have captured can go stale under it.
  final WaxDeckRepository Function() repository;

  final TransferEnginePort engine;

  final _progress = StreamController<DownloadProgress>.broadcast();
  late final StreamSubscription<TransferEvent> _events;
  late final StreamSubscription<bool> _gateChanges;

  /// The gate's last answer; null until it has given one.
  bool? _open;

  /// Items with files to fetch, in the order they were asked for.
  final _items = <String, _Item>{};

  /// The part behind each transfer the engine holds, and its item.
  final _byTask = <String, (_Item, _Part)>{};

  /// Download-info reads under way, which [settled] waits for.
  final _reads = <Future<void>>{};

  /// How long an answer is started from: its URLs work for longer, but the
  /// files behind them may change.
  static const _infoLife = Duration(minutes: 15);

  /// How often a file the server refuses is asked for again.
  static const _refusals = 3;

  /// Whether the app is in front.
  var _front = false;

  /// When the wake asked for to try again is due, until it has come.
  DateTime? _wakeDue;

  var _askedForNotifications = false;
  final _rationale = StreamController<void>.broadcast();
  Future<void>? _asking;

  /// The tail of the bookkeeping chain, which every read-then-write over
  /// the records and the parts runs through one at a time: two discards
  /// together would each see the other's row and keep the bytes.
  Future<void> _work = Future<void>.value();

  /// Runs [work] once everything queued has finished. Its error goes to
  /// the caller alone, so the chain's tail stays clean.
  Future<T> _serialize<T>(Future<T> Function() work) {
    final queued = _work.then((_) => work());
    _work = queued.then<void>((_) {}, onError: (Object _, StackTrace __) {});
    return queued;
  }

  /// Queues [work] with nobody waiting on it, so its error is reported
  /// rather than lost.
  void _later(Future<void> Function() work) {
    _serialize(work).catchError((Object e, StackTrace s) {
      Zone.current.handleUncaughtError(e, s);
    });
  }

  /// Completes once all bookkeeping queued so far has finished, reads of
  /// download-info included.
  Future<void> get settled async {
    while (true) {
      final work = _work;
      await Future.wait(<Future<void>>[work, ..._reads]);
      if (identical(work, _work) && _reads.isEmpty) return;
    }
  }

  @override
  Stream<DownloadProgress> get progress => _progress.stream;

  void dispose() {
    _events.cancel();
    _gateChanges.cancel();
    for (final item in _items.values) {
      item.retry?.cancel();
    }
    _rationale.close();
    engine.dispose();
    _progress.close();
  }

  @override
  Future<void> download(String pid) async {
    final server = repository();
    final speed = maxKbps();
    final DownloadInfo info;
    try {
      info = await server.getDownloadInfo(pid, maxKbps: speed);
    } on WaxDeckApiException catch (e) {
      // One held here that waits for an answer has to hear a no as well.
      const no = ['forbidden', 'not-found'];
      if (no.contains(e.code) && _items.containsKey(pid)) askAgain();
      rethrow;
    }
    final received = clock();
    if (info.files.isEmpty) {
      // Nothing to fetch ends what was held of an item not on disk whole,
      // as a cancel would: a stop keeps nothing.
      await _serialize(() async {
        if (await isComplete(pid)) return;
        await _discard(pid);
        _stopped(pid);
      });
      return;
    }
    unawaited(_ensureNotifications());
    await _serialize(() async {
      await _adopt(pid, info, received, speed, from: server.baseUrl);
      await _pump();
    });
  }

  /// Takes an item's download-info, which the server at [from] answered for
  /// [speed]: files already on disk catch their records up, and the rest are
  /// recorded and queued. Either way the records name that server.
  Future<void> _adopt(
    String pid,
    DownloadInfo info,
    DateTime received,
    int? speed, {
    required String from,
  }) async {
    final item = _items[pid] ?? _Item(pid);
    final title =
        (await mirrorItemByPid(db, pid))?.title ?? info.files.first.fileName;
    final parts = <_Part>[];
    for (var i = 0; i < info.files.length; i++) {
      final f = info.files[i];
      final existing =
          await (db.select(db.downloadRecords)
                ..where((t) => t.pid.equals(pid) & t.fileIndex.equals(i)))
              .getSingleOrNull();
      if (existing != null &&
          existing.state == 'complete' &&
          existing.essenceHash == f.essenceHash) {
        // Same audio on disk; a retag changes nothing about the bytes. The
        // record still catches up, which is how an item downloaded before
        // durations existed gains them without re-fetching, and how a
        // corrected cue sheet moves its window.
        if (existing.durationMs != f.durationMs ||
            existing.etag != f.etag ||
            existing.server != from ||
            existing.title != title ||
            existing.spanStartMs != info.spanStartMs ||
            existing.spanEndMs != info.spanEndMs) {
          await (db.update(
            db.downloadRecords,
          )..where((t) => t.pid.equals(pid) & t.fileIndex.equals(i))).write(
            DownloadRecordsCompanion(
              durationMs: Value(f.durationMs),
              etag: Value(f.etag),
              server: Value(from),
              title: Value(title),
              spanStartMs: Value(info.spanStartMs),
              spanEndMs: Value(info.spanEndMs),
            ),
          );
        }
        continue;
      }
      final fileName = '${_safeStem(f.essenceHash)}${p.extension(f.fileName)}';
      final known = item.parts
          .where((part) => part.index == i && part.fileName == fileName)
          .firstOrNull;
      if (known != null) {
        if (existing != null &&
            (existing.server != from ||
                existing.spanStartMs != info.spanStartMs ||
                existing.spanEndMs != info.spanEndMs)) {
          await (db.update(
            db.downloadRecords,
          )..where((t) => t.pid.equals(pid) & t.fileIndex.equals(i))).write(
            DownloadRecordsCompanion(
              server: Value(from),
              spanStartMs: Value(info.spanStartMs),
              spanEndMs: Value(info.spanEndMs),
            ),
          );
        }
        parts.add(known);
        continue;
      }
      await db
          .into(db.downloadRecords)
          .insertOnConflictUpdate(
            DownloadRecordsCompanion.insert(
              pid: pid,
              fileIndex: i,
              essenceHash: f.essenceHash,
              etag: f.etag,
              fileName: fileName,
              localPath: '',
              sizeBytes: f.sizeBytes,
              durationMs: Value(f.durationMs),
              state: item.paused ? 'paused' : 'pending',
              spanStartMs: Value(info.spanStartMs),
              spanEndMs: Value(info.spanEndMs),
              server: Value(from),
              title: Value(title),
            ),
          );
      parts.add(_Part(i, fileName));
    }
    // Parts whose audio changed under them.
    await _drop([
      for (final part in item.parts)
        if (!parts.contains(part)) part,
    ]);
    item.parts
      ..clear()
      ..addAll(parts);
    if (parts.isEmpty) {
      _forget(item);
      return;
    }
    item
      ..info = info
      ..staleAt = _staleAt(info, received)
      ..maxKbps = speed
      ..files = info.files.length
      ..title = title
      ..failures = 0
      ..parkedOn = null
      ..retry?.cancel();
    _items[pid] = item;
    await _describe(item);
  }

  /// Until when [info] is started from, on this device's clock.
  DateTime _staleAt(DownloadInfo info, DateTime received) {
    final expiry = mediaUrlStaleAt(info.expiresAt, now: received);
    final old = received.add(_infoLife);
    return old.isBefore(expiry) ? old : expiry;
  }

  bool _fresh(DateTime? staleAt) =>
      staleAt != null && clock().isBefore(staleAt);

  /// Says how the item's transfers are announced: a notice a file, titled
  /// by the item, and only its last file says it is done.
  Future<void> _describe(_Item item) async {
    final words = copy();
    await engine.describe(TransferGroup(id: item.pid, copy: words));
    if (item.files > 1) {
      await engine.describe(
        TransferGroup(id: _partsOf(item.pid), copy: words, announceDone: false),
      );
    }
  }

  static String _partsOf(String pid) => '$pid.parts';

  Future<bool> _gateIsOpen() async => _open ??= await gate.isOpen();

  /// Whether the item takes one of the [maxRunning] places: a file of it
  /// moves, or its download-info is being read.
  static bool _moving(_Item item) =>
      item.fetching || item.parts.any((part) => part.stage == _Stage.running);

  /// Moves the queue while the gate is open: wakes what it parked and
  /// starts files, one per item and [maxRunning] items at a time. [first]
  /// goes ahead of the queue, keeping the place its read held.
  Future<void> _pump({_Item? first}) async {
    if (!await _gateIsOpen()) return _awaitGate();
    var moving = _items.values.where(_moving).length;
    for (final item in [?first, ..._items.values.where((i) => i != first)]) {
      if (moving >= maxRunning) break;
      if (item.paused || item.benched || _moving(item)) continue;
      if (_items[item.pid] != item) continue;
      final part =
          item.parts.where((p) => p.stage == _Stage.parked).firstOrNull ??
          item.parts.where((p) => p.stage == _Stage.queued).firstOrNull;
      if (part != null && await _go(item, part)) moving++;
    }
    // One that moves now, or only wants a place, has done with waiting.
    for (final item in _items.values) {
      if (!item.fetching && !(item.retry?.isActive ?? false)) {
        _wait(item, null);
      }
    }
  }

  /// Wakes [part] or starts it, reading download-info first where the last
  /// answer is old, came before the part stopped or was for another speed. A
  /// server that is away costs that read, and not what the part had fetched.
  /// Answers whether the item now takes a place.
  Future<bool> _go(_Item item, _Part part) async {
    final info = item.info;
    if (info == null ||
        part.stopping ||
        !_fresh(item.staleAt) ||
        item.maxKbps != maxKbps()) {
      return _read(item);
    }
    final file = info.files[part.index];
    try {
      if (part.taskId case final taskId?) {
        if (!await engine.resume(
          taskId,
          url: file.url,
          maxKbps: item.maxKbps,
        )) {
          // Only this file starts over, as a transfer of its own.
          await _requeue(item, part);
          return await _go(item, part);
        }
      } else {
        final id = await engine.start(
          TransferRequest(
            url: file.url,
            fileName: part.fileName,
            pid: item.pid,
            group: part.index == item.files - 1 ? item.pid : _partsOf(item.pid),
            displayName: item.files > 1
                ? copy().part(item.title, part.index + 1, item.files)
                : file.fileName,
            maxKbps: item.maxKbps,
          ),
        );
        part.taskId = id;
        _byTask[id] = (item, part);
      }
    } on Object {
      await _giveUp(item.pid, DownloadFailure.interrupted);
      return false;
    }
    part
      ..stage = _Stage.running
      ..maxKbps = item.maxKbps
      ..came = false;
    return true;
  }

  /// Reads an item's download-info off the chain, unless a failed read is
  /// waiting out its backoff or a not-found from the server the app still
  /// reaches parked the item. Answers whether a read is under way.
  bool _read(_Item item) {
    if (item.fetching) return true;
    if (item.retry?.isActive ?? false) return false;
    if (item.parkedOn case final server?) {
      if (server == repository().baseUrl) return false;
      item.parkedOn = null;
    }
    item.fetching = true;
    // For an app put to sleep before the read has failed.
    wake(WakeFor.reading, const Duration(minutes: 1));
    final done = _readInfo(item);
    _reads.add(done);
    unawaited(done.whenComplete(() => _reads.remove(done)));
    return true;
  }

  /// An answer for an item dropped meanwhile is thrown away; a failure
  /// other than not-found is asked again later, less often each time.
  ///
  /// A not-found gives the item up when its rows name the server that
  /// answered, or name none (written before rows named one) and that
  /// server's removed-check names it gone for good. Any other not-found
  /// says nothing of the item - another server's download, after a server
  /// change - and giving up would delete the parts already landed, so the
  /// item waits for another server or the next start ([_Item.parkedOn]).
  Future<void> _readInfo(_Item item) async {
    final server = repository();
    final speed = maxKbps();
    DownloadInfo? info;
    Object? error;
    try {
      info = await server.getDownloadInfo(item.pid, maxKbps: speed);
    } on Object catch (e) {
      error = e;
    }
    final received = clock();
    // Nothing goes on that a pause has still to stop, so that is waited for off
    // the chain too.
    if (info != null) {
      for (final part in [...item.parts]) {
        if (part.taskId case final id? when part.stopping) {
          await engine.stopped(id);
          part.stopping = false;
        }
      }
    }
    final code = error is WaxDeckApiException ? error.code : null;
    final missing = code == 'not-found';
    // Off the chain, like the read itself.
    final gone =
        missing &&
        (await _serversOf(item.pid)).every((s) => s == null) &&
        await _goneForGood(server, item.pid);
    await _serialize(() async {
      item.fetching = false;
      if (_items[item.pid] != item) return;
      if (info != null) {
        await _adopt(item.pid, info, received, speed, from: server.baseUrl);
        return _pump(first: item);
      }
      if (missing) {
        final from = await _serversOf(item.pid);
        if (from.contains(server.baseUrl) ||
            (gone && from.every((s) => s == null))) {
          await _giveUp(item.pid, DownloadFailure.gone);
          return _pump();
        }
        _wait(item, null);
        item.parkedOn = server.baseUrl;
        return _pump();
      }
      // An account without leave to download may be another than the one that
      // asked for the item, so what is there of it stays.
      final leave = code == 'forbidden';
      _tryLater(
        item,
        ++item.failures,
        waits: leave ? DownloadWait.leave : DownloadWait.server,
      );
    });
  }

  /// The servers [pid]'s rows name as the one they came from; null for a
  /// row written before rows named one.
  Future<Set<String?>> _serversOf(String pid) async {
    final t = db.downloadRecords;
    final query = db.selectOnly(t, distinct: true)
      ..addColumns([t.server])
      ..where(t.pid.equals(pid));
    return {for (final row in await query.get()) row.read(t.server)};
  }

  /// Whether [server]'s removed-check names [pid], which it does only for
  /// an item it holds deleted for good. A failure names nothing.
  static Future<bool> _goneForGood(WaxDeckRepository server, String pid) async {
    try {
      return (await server.syncCatalogRemoved([pid])).contains(pid);
    } on Object {
      return false;
    }
  }

  /// Says the app reaches another server now: an item a not-found left
  /// waiting is read again, there.
  void serverChanged() => _later(_pump);

  /// Says that what waits may ask at once: the device has a connection again
  /// after it had none, or somebody has signed in.
  void askAgain() => _later(_opened);

  /// Says whether the app is in front, where a listener who comes to look
  /// finds what waited being tried.
  void inFront(bool front) => _later(() async {
    _front = front;
    await engine.inFront(front);
    if (!front) return;
    _unbench();
    await _opened();
  });

  void _unbench() {
    for (final item in _items.values) {
      item.benched = false;
    }
  }

  /// Says the platform runs the app again for [what], as [wake] had asked.
  /// The waits are over by it, whatever the timers say: they stood still while
  /// the device slept. Completes once that has led to a transfer or to the
  /// next wait, and what was being read is in, so that the app is kept running
  /// for as long.
  Future<void> woken(WakeFor what) {
    if (what == WakeFor.retry) _wakeDue = null;
    // For a read to come to its end nothing more is wanted.
    if (what != WakeFor.reading) {
      _later(() async {
        if (what == WakeFor.charger) _unbench();
        _open = await gate.isOpen();
        if (_open!) return _opened();
        // An hour where it is unmetered to the platform and not to the gate,
        // which may yet open.
        const hour = Duration(hours: 1);
        _awaitGate(what == WakeFor.wifi ? hour : Duration.zero);
      });
    }
    return settled;
  }

  /// A gate opening is a new connection too: reads waiting out a failure go
  /// at once.
  Future<void> _opened() async {
    for (final item in _items.values) {
      item.retry?.cancel();
    }
    await _pump();
  }

  /// Tries [item] again after a wait that [failures] in a row double, from
  /// two seconds: up to ten minutes in an app that runs, and a little over an
  /// hour before one that does not is woken for it. The first such wake tries
  /// them all, so one that is due sooner is left to come.
  void _tryLater(
    _Item item,
    int failures, {
    DownloadWait waits = DownloadWait.server,
  }) {
    final wait = Duration(seconds: 2 << (failures - 1).clamp(0, 11));
    const most = Duration(minutes: 10);
    item.retry = timer(wait < most ? wait : most, () => _later(_pump));
    final now = clock();
    final due = now.add(wait);
    final asked = _wakeDue;
    if (asked == null || !asked.isAfter(now) || due.isBefore(asked)) {
      _wakeDue = due;
      wake(WakeFor.retry, wait);
    }
    _wait(item, waits);
  }

  /// Notes what [item] waits for, and says so where that shows.
  void _wait(_Item item, DownloadWait? waiting) {
    final said = _waiting(item);
    item.waiting = waiting;
    if (_waiting(item) != said) _say(item);
  }

  /// Says the device's download speed changed: what runs on a URL held to
  /// another goes on at a fresh one. A part at the speed asked is left
  /// alone, as the stored speed, read a moment after launch, often finds
  /// what the last run left.
  void speedChanged() => _later(() async {
    final speed = maxKbps();
    await _park((part) => part.maxKbps != speed);
    await _pump();
  });

  /// A shut gate means nothing moves.
  Future<void> _shut() async {
    await _park((_) => true);
    _awaitGate();
  }

  /// The gate is heard to open only while the app runs, so where something
  /// waits for that the app is woken when it may have.
  void _awaitGate([Duration wait = Duration.zero]) {
    if (_items.values.any((item) => !item.paused)) {
      wake(WakeFor.wifi, wait);
    }
  }

  /// Parks what runs and [which] picks.
  Future<void> _park(bool Function(_Part part) which) async {
    for (final item in _items.values.toList()) {
      for (final part in item.parts.toList()) {
        if (part.stage != _Stage.running || !which(part)) continue;
        await _halt(part, _Stage.parked);
      }
    }
  }

  /// Stops the transfers behind [parts], forgetting them first so their
  /// cancellations do not read as the item failing.
  Future<void> _drop(Iterable<_Part> parts) async {
    final ids = <String>[];
    for (final part in parts) {
      final id = part.taskId;
      if (id == null) continue;
      _byTask.remove(id);
      ids.add(id);
      part
        ..taskId = null
        ..stopping = false
        ..maxKbps = null;
    }
    if (ids.isNotEmpty) await engine.cancel(ids);
  }

  /// Tells [part] to stop where it is, to go on from there.
  Future<void> _halt(_Part part, _Stage stage) async {
    await engine.pause(part.taskId!);
    part
      ..stage = stage
      ..stopping = true;
  }

  /// Puts [part] back in the queue, to start over as another transfer.
  Future<void> _requeue(_Item item, _Part part) async {
    await _drop([part]);
    part.stage = _Stage.queued;
    _sayGone(item, part);
    part.reached = 0;
  }

  void _forget(_Item item) {
    if (_items[item.pid] == item) _items.remove(item.pid);
    item.retry?.cancel();
  }

  /// Once a run, at the first download: the OS asks where it never has,
  /// and where it was refused but may ask again, the app says why first.
  Future<void> _ensureNotifications() async {
    if (_askedForNotifications) return;
    _askedForNotifications = true;
    switch (await engine.notificationPermission()) {
      case NotificationPermission.undetermined:
        await requestNotificationPermission();
      case NotificationPermission.deniedExplainable:
        if (!_rationale.isClosed) _rationale.add(null);
      case NotificationPermission.granted:
      case NotificationPermission.denied:
        break;
    }
  }

  @override
  Stream<void> get notificationRationale => _rationale.stream;

  /// One at a time: a second request while one is up fails on Android.
  @override
  Future<void> requestNotificationPermission() => _asking ??= engine
      .requestNotificationPermission()
      .whenComplete(() => _asking = null);

  /// Picks up what a previous run left, before the engine replays it: the
  /// rows say what is unfinished and what the listener paused, the
  /// plugin's records which transfers are still behind them. Then, once
  /// per run, it sweeps the media directory of what no record names (see
  /// [_sweepMedia]), before the plugin starts and while the chain is its.
  Future<void> recover() => _serialize(() async {
    try {
      var tracked = const <TrackedTransfer>[];
      try {
        tracked = await engine.trackedTransfers();
      } on Object {
        // Unreadable records: the rows alone say what to fetch.
      }
      final rows = await (db.select(
        db.downloadRecords,
      )..orderBy([(t) => OrderingTerm.asc(t.fileIndex)])).get();
      final held = _items.keys.toSet();
      // What a commit promised to free and a kill left unfinished is not
      // resumed: its item is gone, and the free ends it. Left out of the
      // items, its plugin transfer is no one's and goes below with the
      // other strays, once a file it finished has been recorded.
      final owed = (await PendingFrees(db).due()).toSet();
      for (final row in rows) {
        if (held.contains(row.pid) || owed.contains(row.pid)) continue;
        final item = _items.putIfAbsent(row.pid, () => _Item(row.pid));
        item.files++;
        if (row.state == 'complete') continue;
        if (row.state == 'paused') item.paused = true;
        item.parts.add(_Part(row.fileIndex, row.fileName));
      }
      _items.removeWhere((_, item) => item.parts.isEmpty);
      final stale = <String>[];
      for (final t in tracked) {
        // An owed pid's transfer is no one's and goes with the strays, but
        // a file the plugin finished while the app was down sits where the
        // plugin puts it with no row naming it, and the free unlinks only
        // what a row names: so the row learns the path first.
        if (owed.contains(t.pid)) {
          if (t.state == TransferState.complete) {
            await _land(t.pid, t.fileName, t.path, announce: false);
          }
          stale.add(t.taskId);
          continue;
        }
        final item = _items[t.pid];
        final part = item?.parts
            .where((p) => p.fileName == t.fileName && p.taskId == null)
            .firstOrNull;
        if (item == null || part == null) {
          stale.add(t.taskId);
          continue;
        }
        if (t.state == TransferState.complete) {
          stale.add(t.taskId);
          item.parts.remove(part);
          await _land(t.pid, t.fileName, t.path);
          continue;
        }
        part
          ..taskId = t.taskId
          ..maxKbps = t.maxKbps
          ..stage = t.state != TransferState.paused
              ? _Stage.running
              : item.paused
              ? _Stage.stopped
              : _Stage.parked;
        _byTask[t.taskId] = (item, part);
      }
      if (stale.isNotEmpty) await engine.cancel(stale);
      _items.removeWhere((_, item) => item.parts.isEmpty);
      await _sweepMedia();
      for (final item in _items.values) {
        await _describe(item);
      }
    } finally {
      // Whatever the records said, the plugin still has to start.
      await engine.recover();
    }
    // A pause from before the restart holds what the OS went on with.
    for (final item in _items.values.where((item) => item.paused)) {
      await _hold(item);
    }
    if (await _gateIsOpen()) {
      await _pump();
    } else {
      await _shut();
    }
  });

  var _swept = false;

  /// Deletes what a completion left in the media directory with no record
  /// to name it: the file a transfer finished after its item was removed,
  /// which nothing would ever name again. Once, at the start of a run, here
  /// in the recovery: the plugin has not started, nothing can write to the
  /// directory but a transfer that finished with its record still there,
  /// and the manager's own chain, which holds every download, free and
  /// removal back, is this one. Later in a run the directory is not quiet:
  /// a finished file can be waiting for its completion to be landed.
  ///
  /// What stays, by what is live. A file a record names, by the path it
  /// holds or by the destination it was started for (a transfer's row is
  /// written before the transfer starts, so one that finishes has its name
  /// there before its path): that is every file a running, paused or just
  /// finished transfer will leave. The plugin's own temporary files, which
  /// it keeps in the cache, support or temporary directory and falls back
  /// to keeping beside the destination, hidden or not, when it cannot:
  /// they are named for the plugin. Anything that is not a file, and
  /// anything outside the directory, which is never walked into. Anything
  /// that goes wrong leaves the rest to the next start.
  Future<void> _sweepMedia() async {
    if (_swept) return;
    _swept = true;
    try {
      final path = await engine.mediaDirectory();
      if (path == null) return;
      final directory = Directory(path);
      if (!directory.existsSync()) return;
      final rows = await db.select(db.downloadRecords).get();
      // Listed in full before anything is deleted, and without blocking
      // the isolate on a directory of thousands.
      final files = [
        for (final entity in await directory.list(followLinks: false).toList())
          if (entity is File) entity,
      ];
      // Where two spellings of a name are one file, a row names it in
      // either: two items of one recording share a file whose spelling is
      // the first transfer's.
      final folds = foldsCase(files);
      String key(String name) => folds ? name.toLowerCase() : name;
      final named = {for (final r in rows) key(r.fileName)};
      final placed = {
        for (final r in rows)
          if (r.localPath.isNotEmpty) key(p.normalize(r.localPath)),
      };
      for (final file in files) {
        final name = p.basename(file.path);
        if (named.contains(key(name)) ||
            placed.contains(key(p.normalize(file.path))) ||
            _isPluginTemp(name)) {
          continue;
        }
        try {
          await file.delete();
        } on FileSystemException {
          // Gone already, or held open: the next start tries again.
        }
      }
    } on Object {
      // Housekeeping: an unreadable directory is the next start's.
    }
  }

  /// Whether the directory [files] were listed from takes names that
  /// differ only in case for one file, read off the first whose name has a
  /// letter: its name in the other case reaching the same file says so.
  /// With nothing to read it off, or a read that fails, it is taken to: a
  /// file kept for nothing costs less than one a row still names.
  static bool _foldsCase(List<File> files) {
    for (final file in files) {
      final name = p.basename(file.path);
      final upper = name.toUpperCase();
      final other = upper == name ? name.toLowerCase() : upper;
      if (other == name) continue;
      try {
        final twin = p.join(p.dirname(file.path), other);
        return File(twin).existsSync() &&
            FileSystemEntity.identicalSync(file.path, twin);
      } on FileSystemException {
        return true;
      }
    }
    return true;
  }

  /// The name `background_downloader` gives its temporary files, with the
  /// dot it adds when it keeps one beside the destination.
  static bool _isPluginTemp(String name) =>
      name.startsWith('.com.bbflight.background_downloader') ||
      name.startsWith('com.bbflight.background_downloader');

  /// What the engine reports. A transfer this run holds no part for is
  /// placed by its own record: enough to land a completion, never to drop
  /// an item.
  Future<void> _onEvent(TransferEvent event) async {
    final held = _byTask[event.taskId];
    if (held == null) {
      final pid = event.pid;
      final fileName = event.fileName;
      if (event.state == TransferState.complete &&
          pid != null &&
          fileName != null) {
        await _land(pid, fileName, event.path);
      }
      return;
    }
    final (item, part) = held;
    switch (event.state) {
      case TransferState.complete:
        _byTask.remove(event.taskId);
        item.parts.remove(part);
        if (item.parts.isEmpty) _forget(item);
        await _land(item.pid, part.fileName, event.path);
        await _pump();
      case TransferState.failed:
        await _failed(item, part, event);
      // Its own cancels are forgotten first, so this came from outside:
      // the notification's cancel.
      case TransferState.canceled:
        await _stop(item.pid);
      // Nobody's failure, so nothing is given up for it.
      case TransferState.evicted:
        await _requeue(item, part);
        if (!part.came) {
          // The network went as it connected.
          item.staleAt = null;
          _tryLater(item, 1);
        } else if (!_front && ++part.stops > 1) {
          // Each stop costs what had come in, and Android gives an app in the
          // background minutes in every few hours, until the phone charges.
          item.benched = true;
          wake(WakeFor.charger, Duration.zero);
        }
        await _pump(first: item);
      // Nobody told this one to, so it goes on.
      case TransferState.paused when part.stage == _Stage.running:
        part.stage = _Stage.parked;
        item.staleAt = null;
        await _pump(first: item);
      case TransferState.paused:
      case TransferState.running:
        break;
      case null:
        final fraction = event.fraction ?? 0;
        part.came = part.came || fraction > 0;
        if (fraction > part.reached) {
          part
            ..reached = fraction
            ..failures = 0;
        }
        _sayAt(item, fraction);
    }
  }

  /// Says that what [part] had fetched is gone.
  void _sayGone(_Item item, _Part part) {
    if (part.reached > 0) _sayAt(item, 0);
  }

  /// Says how far [item] is, at [fraction] of the file it is on.
  void _sayAt(_Item item, double fraction) {
    final done = item.files - item.parts.length;
    item.fraction = (done + fraction) / item.files;
    _say(item);
  }

  /// Says how [item] stands.
  void _say(_Item item) => _emit(
    DownloadProgress(
      pid: item.pid,
      fraction: item.fraction,
      complete: false,
      paused: item.paused,
      waiting: _waiting(item),
    ),
  );

  /// A file that failed on the way is tried again for as long as it is wanted,
  /// from where it stopped, or from the start where nothing is left of it: at
  /// once the first time, then less and less soon until it gets further than
  /// it had. So is one the server, or what stands before it, refused, where
  /// the item has something to lose: whether that is gone, download-info says.
  /// With nothing to lose it is asked for a few times. A failure of this
  /// device's own gives the item up. A file already told to stop has only
  /// stopped.
  Future<void> _failed(_Item item, _Part part, TransferEvent event) async {
    final status = event.httpStatus;
    if (part.stage == _Stage.running) {
      part.failures++;
      final some = event.kept || item.parts.length < item.files;
      final again =
          event.passing ||
          status != null && (some || part.failures <= _refusals);
      if (!again) {
        await _giveUp(item.pid, switch (status) {
          null => DownloadFailure.device,
          404 || 410 => DownloadFailure.gone,
          401 || 403 => DownloadFailure.refused,
          _ => DownloadFailure.interrupted,
        });
        // Where this device has no room, the next would only fail as well.
        if (status != null) await _pump();
        return;
      }
      if (part.failures > 1) _tryLater(item, part.failures - 1);
      part.stage = _Stage.parked;
    }
    if (!event.kept) _sayGone(item, part);
    item.staleAt = null;
    await _pump(first: item);
  }

  /// Whole or not at all: a left-behind `pending` row reads as a transfer
  /// forever, and dropping it alone would leave the parts that landed
  /// answering `isComplete`.
  Future<void> _giveUp(String pid, DownloadFailure why) async {
    await _discard(pid);
    _emit(
      DownloadProgress(pid: pid, fraction: 0, complete: false, failure: why),
    );
  }

  /// Drops [pid] by request, and says so when there was anything to drop:
  /// a watcher waiting on it settles, and nothing reads it as a failure. Its
  /// place, or the room it took, is the next one's.
  Future<void> _stop(String pid) async {
    if (!await _discard(pid)) return;
    _stopped(pid);
    await _pump();
  }

  void _stopped(String pid) => _emit(
    DownloadProgress(pid: pid, fraction: 0, complete: false, stopped: true),
  );

  /// Marks a file on disk, and says so once the item is whole, unless
  /// [announce] is off: the record of an item that is going is kept without
  /// telling a screen it has arrived.
  Future<void> _land(
    String pid,
    String fileName,
    String? path, {
    bool announce = true,
  }) async {
    await (db.update(
      db.downloadRecords,
    )..where((t) => t.pid.equals(pid) & t.fileName.equals(fileName))).write(
      DownloadRecordsCompanion(
        state: const Value('complete'),
        localPath: Value(path ?? ''),
      ),
    );
    if (announce && await isComplete(pid)) {
      _emit(DownloadProgress(pid: pid, fraction: 1, complete: true));
    }
  }

  void _emit(DownloadProgress progress) {
    if (!_progress.isClosed) _progress.add(progress);
  }

  @override
  Future<bool> isComplete(String pid) async {
    final rows = await _recordsOf(pid);
    return rows.isNotEmpty && rows.every((r) => r.state == 'complete');
  }

  /// [pid]'s records in file order or, where it holds none, those of the
  /// pid a kind change has given its item since: a queue saved or a
  /// summary read before the change still names the old one.
  Future<List<DownloadRecord>> _recordsOf(String pid) async {
    Future<List<DownloadRecord>> of(String pid) =>
        (db.select(db.downloadRecords)
              ..where((t) => t.pid.equals(pid))
              ..orderBy([(t) => OrderingTerm.asc(t.fileIndex)]))
            .get();
    final rows = await of(pid);
    if (rows.isNotEmpty) return rows;
    final now = await mirrorRenamedPid(db, pid);
    return now == null ? rows : of(now);
  }

  @override
  Future<LocalPlayback?> localFor(String pid) async {
    final rows = await _recordsOf(pid);
    if (rows.isEmpty || rows.any((r) => r.state != 'complete')) {
      return null;
    }
    for (final r in rows) {
      if (!await File(r.localPath).exists()) {
        return null; // evicted outside our control; treat as absent
      }
    }
    return LocalPlayback(
      parts: <LocalPart>[
        for (final r in rows)
          LocalPart(path: r.localPath, durationMs: r.durationMs),
      ],
      spanStartMs: rows.first.spanStartMs,
      spanEndMs: rows.first.spanEndMs,
    );
  }

  /// On the chain, for the reason [storedItem] is.
  @override
  Future<List<DownloadedItem>> stored() => _serialize(() async {
    final rows = await (db.select(
      db.downloadRecords,
    )..orderBy([(t) => OrderingTerm.asc(t.fileIndex)])).get();
    final byPid = <String, List<DownloadRecord>>{};
    for (final r in rows) {
      (byPid[r.pid] ??= <DownloadRecord>[]).add(r);
    }
    return <DownloadedItem>[
      for (final MapEntry(key: pid, value: files) in byPid.entries)
        DownloadedItem(
          pid: pid,
          sizeBytes: files.fold(0, (sum, r) => sum + r.sizeBytes),
          files: files.length,
          complete: files.every((r) => r.state == 'complete'),
          title: files.first.title,
          paused: files.any((r) => r.state == 'paused'),
          active: _active(pid),
          waiting: _waiting(_items[pid]),
        ),
    ];
  });

  /// On the chain, so an item a previous run left reads as the recovery
  /// that takes it up leaves it, not as rows nothing holds yet.
  @override
  Future<DownloadedItem?> storedItem(String pid) => _serialize(() async {
    final rows = await _recordsOf(pid);
    if (rows.isEmpty) return null;
    return DownloadedItem(
      pid: pid,
      sizeBytes: rows.fold(0, (sum, r) => sum + r.sizeBytes),
      files: rows.length,
      complete: rows.every((r) => r.state == 'complete'),
      title: rows.first.title,
      paused: rows.any((r) => r.state == 'paused'),
      // The rows' own pid: a kind change keys the item by the new one.
      active: _active(rows.first.pid),
      waiting: _waiting(_items[rows.first.pid]),
    );
  });

  /// What [item] waits for of its server, where it does not wait for the
  /// listener or for another server.
  static DownloadWait? _waiting(_Item? item) =>
      item == null || item.paused || item.parkedOn != null
      ? null
      : item.waiting;

  /// Whether [pid] is an item this run moves or will on its own.
  bool _active(String pid) => switch (_items[pid]) {
    final item? => !item.paused && item.parkedOn == null,
    null => false,
  };

  /// Two verbs on the port because the manager has two affordances (one
  /// on a transfer, one on bytes), one operation underneath: a
  /// half-downloaded item is not a downloaded item.
  @override
  Future<void> cancel(String pid) => _serialize(() => _stop(pid));

  @override
  Future<void> remove(String pid) => _serialize(() => _stop(pid));

  /// Frees what a commit promised to free for [pid], and decides in this
  /// manager's own chain whether it still is: a request queued ahead of it
  /// has written its rows by the time it runs, and takes the pid out of the
  /// promise (every byte kept). What it frees is the rows the promise lists
  /// and no others, so a row that lands between the decision and the
  /// delete is left alone. Answers null when nothing was owed, else the
  /// covers the promise lists, which are the artwork store's to take.
  @override
  Future<List<OwedPin>?> freeOwed(String pid) => _serialize(() async {
    final owed = await PendingFrees(db).owed(pid);
    if (owed == null) return null;
    // A screen showing the item downloaded settles, as after a removal.
    if (await _discard(pid, only: owed.files) && !await isComplete(pid)) {
      _stopped(pid);
    }
    await _pump();
    return owed.pins;
  });

  /// Holds the item until [resume]: its running file pauses and nothing
  /// more starts. The rows keep the pause across a restart.
  @override
  Future<bool> pause(String pid) => _serialize(() async {
    final item = _items[pid];
    if (item == null) return false;
    item.paused = true;
    await _hold(item);
    await _mark(pid, 'paused');
    _say(item);
    await _pump();
    return true;
  });

  /// Stops what of [item] moves, and takes what the gate parked from it.
  Future<void> _hold(_Item item) async {
    for (final part in item.parts.toList()) {
      switch (part.stage) {
        case _Stage.running:
          await _halt(part, _Stage.stopped);
        case _Stage.parked:
          part.stage = _Stage.stopped;
        case _Stage.queued:
        case _Stage.stopped:
          break;
      }
    }
  }

  /// Lifts the listener's pause: its file goes on once the gate lets it and
  /// the server answers.
  @override
  Future<void> resume(String pid) => _serialize(() async {
    final item = _items[pid];
    if (item == null || !item.paused) return;
    item
      ..paused = false
      ..waiting = null
      ..retry?.cancel();
    for (final part in item.parts) {
      if (part.stage == _Stage.stopped) part.stage = _Stage.parked;
    }
    await _mark(pid, 'pending');
    _say(item);
    await _pump();
  });

  /// Sets the state of the item's unfinished rows.
  Future<void> _mark(String pid, String state) =>
      (db.update(
            db.downloadRecords,
          )..where((t) => t.pid.equals(pid) & t.state.equals('complete').not()))
          .write(DownloadRecordsCompanion(state: Value(state)));

  /// Drops what this device holds for [pid]: the transfers in flight, the
  /// bytes on disk, and the records naming them. Everything, or with [only]
  /// the files listed and no others. Answers whether it held anything.
  Future<bool> _discard(String pid, {List<OwedFile>? only}) async {
    // Before anything is read or unlinked: a transfer still running would
    // write its file back after the unlink and report completion against
    // a row that no longer exists.
    final item = _items[pid];
    if (item != null) {
      _forget(item);
      await _drop(item.parts);
    }
    final held = await (db.select(
      db.downloadRecords,
    )..where((t) => t.pid.equals(pid))).get();
    final rows = only == null
        ? held
        : [
            for (final r in held)
              if (only.contains((index: r.fileIndex, essence: r.essenceHash)))
                r,
          ];
    // One at a time: the unlink asks whether another row holds the same
    // essence (CUE siblings share an image), which rows removed together
    // would each answer yes.
    for (final r in rows) {
      final shared =
          await (db.select(db.downloadRecords)..where(
                (t) =>
                    t.essenceHash.equals(r.essenceHash) &
                    t.pid.equals(pid).not(),
              ))
              .get();
      if (shared.isEmpty && r.localPath.isNotEmpty) {
        final f = File(r.localPath);
        if (f.existsSync()) {
          await f.delete();
        }
      }
    }
    // The rows last, so a free cut short leaves rows the retry can find.
    if (only == null) {
      await (db.delete(
        db.downloadRecords,
      )..where((t) => t.pid.equals(pid))).go();
      return item != null || held.isNotEmpty;
    }
    for (final r in rows) {
      await (db.delete(db.downloadRecords)..where(
            (t) =>
                t.pid.equals(pid) &
                t.fileIndex.equals(r.fileIndex) &
                t.essenceHash.equals(r.essenceHash),
          ))
          .go();
    }
    return item != null || rows.isNotEmpty;
  }
}
