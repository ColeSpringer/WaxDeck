import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:background_downloader/background_downloader.dart';
import 'package:flutter/foundation.dart';
import 'package:path/path.dart' as p;
import 'package:path_provider/path_provider.dart';

import 'transfer_engine.dart';

/// Where downloaded originals go, under the application-support
/// directory. An engine decision, not the manager's: the manager names
/// files, this owns the directory.
const _directory = 'waxdeck/media';

/// The directory a finished download lands in, resolved as the plugin
/// resolves a completion's path, so that it is the one it writes to.
Future<String> mediaDirectoryPath() async {
  final probe = DownloadTask(
    url: 'https://unused.invalid/',
    filename: 'probe',
    directory: _directory,
    baseDirectory: BaseDirectory.applicationSupport,
  );
  return p.dirname(await probe.filePath());
}

/// The plugin's records, in which what a transfer had fetched is found while
/// it stands still and only then. The plugin lets go of it as a transfer
/// fails for the last time, which here is the first: when it is tried again
/// is the manager's to say.
mixin KeepsPartials on PersistentStorage {
  /// What the transfers that run set out from.
  final _from = <String, ResumeData>{};

  /// What the plugin calls as a transfer ends. [forget] does it instead.
  @override
  Future<void> removeResumeData(String? taskId) async {}

  Future<bool> holds(String taskId) async =>
      await retrieveResumeData(taskId) != null;

  /// Says [taskId] runs, on what was found here.
  Future<void> setsOut(String taskId) async {
    final data = await retrieveResumeData(taskId);
    if (data == null) return;
    _from[taskId] = data;
    await super.removeResumeData(taskId);
  }

  /// Says [taskId] stopped where it had set out from, if its file still is as
  /// it was then.
  Future<void> putBack(String taskId) async {
    final data = _from[taskId];
    if (data == null) return;
    final file = File(data.tempFilepath);
    if (!file.existsSync() || file.lengthSync() != data.requiredStartByte) {
      return;
    }
    _from.remove(taskId);
    await storeResumeData(data);
  }

  /// Drops what [taskId] had fetched, the plugin's temporary file included.
  Future<void> forget(String taskId) async {
    final data = await retrieveResumeData(taskId) ?? _from[taskId];
    _from.remove(taskId);
    if (data == null) return;
    await super.removeResumeData(taskId);
    try {
      await File(data.tempFilepath).delete();
    } on FileSystemException {
      // The plugin moved or deleted it.
    }
  }
}

class _PluginRecords = LocalStorePersistentStorage with KeepsPartials;

/// One transfer the plugin has, and what was heard of it.
class _Transfer {
  _Transfer(this.task);

  /// The plugin's task object, which pause and resume need and the port
  /// never carries.
  DownloadTask task;

  /// Set from being told to pause until it says it stopped. The plugin
  /// answers a pause first and reports how far it got when its worker next
  /// looks: resumed before that, a transfer starts over.
  Completer<void>? stopping;

  /// Whether the plugin had nobody to tell of that yet: a desktop has not
  /// before the transfer runs.
  var untold = false;

  /// Whether it was heard to stop or to fail, and has not set out since.
  var still = false;

  /// Whether a pause is to come that nobody wants kept: told to pause it
  /// failed, and Android holds that against the next one under its id, or it
  /// is to set out again. It goes on as it honours the pause.
  var passingPause = false;

  /// Whether it was taken back from the plugin's own hold, and its canceled
  /// is not yet heard.
  var takenBack = false;

  /// Whether it was heard to run here, and whether that was without a
  /// foreground service.
  var running = false;
  var unserved = false;

  /// Whether a byte has come since it last set out.
  var moved = false;

  /// Whether its record ends in paused with nothing kept. One of Android's
  /// workers handed it to the next, unless it was paused before it had
  /// anything.
  var unsettled = false;

  void stopped() {
    stopping?.complete();
    stopping = null;
  }
}

/// The transfer engine over `background_downloader`: everything
/// plugin-shaped lives here, from its tasks and statuses to its
/// notification placeholders and the directory files land in.
class BackgroundTransferEngine implements TransferEnginePort {
  BackgroundTransferEngine({this.stopWait = const Duration(seconds: 65)}) {
    _updates = _plugin.updates.listen((update) {
      // Cut off with no connection left, which the plugin waits for itself
      // however often a transfer is tried, and wakes no sleeping app for.
      // Taken back at once, or it is under way again as one returns.
      if (update is TaskStatusUpdate &&
          update.status == TaskStatus.waitingToRetry) {
        unawaited(_plugin.cancelTaskWithId(update.task.taskId));
      }
      _inTurn(() => _onUpdate(update));
    });
  }

  /// The last of the plugin's reports to be gone through. One at a time, as
  /// what is kept of a transfer is read and written in the order it was said.
  Future<void> _turn = Future<void>.value();

  Future<void> _inTurn(Future<void> Function() work) => _turn = _turn
      .then((_) => work())
      .catchError(
        (Object e, StackTrace s) => Zone.current.handleUncaughtError(e, s),
      );

  /// Where the plugin keeps its records, which it takes as it is first
  /// called: a test sets its own before that.
  @visibleForTesting
  static KeepsPartials records = _PluginRecords();

  static final _plugin = FileDownloader(persistentStorage: records);

  final _events = StreamController<TransferEvent>.broadcast();

  /// The transfers by id. A failed one is kept: the manager may resume it on
  /// a fresh URL.
  final _transfers = <String, _Transfer>{};

  /// How long a transfer told to pause has to say that it stopped. Android's
  /// says so within a tenth of a second and a desktop's with the next bytes.
  /// Where none come, as over a connection that has died, the plugin gives
  /// that up a minute after the last ones, every byte kept.
  final Duration stopWait;

  /// Whether the app is in front, and whether a transfer begun now gets a
  /// foreground service.
  var _front = false;
  var _served = false;

  late final StreamSubscription<TaskUpdate> _updates;

  @override
  Stream<TransferEvent> get events => _events.stream;

  /// Where the plugin moves a finished file ([mediaDirectoryPath]).
  /// In-flight bytes are not here: it writes them to a temporary file of
  /// its own (`com.bbflight.background_downloader` and a number, in the
  /// cache, the support or the temporary directory) and moves it into place
  /// when the transfer is whole. The one exception is a desktop whose
  /// temporary directory cannot be written, where it falls back to a
  /// hidden file of that name beside the destination.
  @override
  Future<String?> mediaDirectory() => mediaDirectoryPath();

  /// The plugin's own records, which it keeps from [recover] on. A failed
  /// one is forgotten here, unless it left something to go on from.
  @override
  Future<List<TrackedTransfer>> trackedTransfers() async {
    await _plugin.ready;
    final database = _plugin.database;
    final out = <TrackedTransfer>[];
    for (final record in await database.allRecords()) {
      final task = record.task;
      final placed = _placed(task);
      if (task is! DownloadTask || placed == null) continue;
      final state = switch (record.status) {
        TaskStatus.enqueued ||
        TaskStatus.running ||
        TaskStatus.waitingToRetry => null,
        TaskStatus.paused ||
        TaskStatus.failed ||
        TaskStatus.notFound ||
        TaskStatus.canceled when await records.holds(task.taskId) =>
          TransferState.paused,
        TaskStatus.paused => null,
        TaskStatus.complete => TransferState.complete,
        TaskStatus.notFound ||
        TaskStatus.failed ||
        TaskStatus.canceled => TransferState.failed,
      };
      if (state == TransferState.failed) {
        await database.deleteRecordWithId(task.taskId);
        continue;
      }
      _transfers[task.taskId] = _Transfer(task)
        ..moved = record.progress > 0
        ..unsettled = record.status == TaskStatus.paused && state == null;
      out.add(
        TrackedTransfer(
          taskId: task.taskId,
          pid: placed.pid,
          fileName: placed.fileName,
          state: state,
          path: state == TransferState.complete ? await task.filePath() : null,
          maxKbps: placed.maxKbps,
        ),
      );
    }
    return out;
  }

  /// Starts tracking, replays what the OS held for a suspended app, and
  /// reschedules what it killed.
  @override
  Future<void> recover() async {
    await _plugin.start();
    // Behind the replay, which says what ended while the app was away.
    await Future<void>.delayed(Duration.zero);
    _inTurn(_settle);
    await _sweepPartials();
  }

  /// Deletes the partial files the plugin has lost sight of, as it does of
  /// each a killed app or a restarted phone was writing, and of some that
  /// Android stopped. An hour untouched tells them from one that a worker
  /// writes without the app. On Android alone, where both places are the
  /// app's own.
  Future<void> _sweepPartials() async {
    if (defaultTargetPlatform != TargetPlatform.android) return;
    try {
      final resumes = await records.retrieveAllResumeData();
      // What the platform still has to run goes on from a file that only it
      // can name.
      final ids = {for (final data in resumes) data.taskId};
      if (!ids.containsAll(_transfers.keys)) return;
      final held = {for (final data in resumes) data.tempFilepath};
      final before = DateTime.now().subtract(const Duration(hours: 1));
      for (final place in [
        await getApplicationSupportDirectory(),
        await getTemporaryDirectory(),
      ]) {
        if (!place.existsSync()) continue;
        await for (final entity in place.list(followLinks: false)) {
          if (entity is! File || held.contains(entity.path)) continue;
          if (!p.basename(entity.path).startsWith(_partialName)) continue;
          if ((await entity.lastModified()).isAfter(before)) continue;
          await entity.delete();
        }
      }
    } on Object {
      // Housekeeping: the next start tries again.
    }
  }

  /// What the plugin's names for them begin with.
  static const _partialName = 'com.bbflight.background_downloader';

  /// Reports as cut off what the record left unsettled, has not ended since
  /// and is not with the platform either: nothing else would move it.
  Future<void> _settle() async {
    final left = [
      for (final MapEntry(key: id, value: transfer) in _transfers.entries)
        if (transfer.unsettled) id,
    ];
    if (left.isEmpty) return;
    // The plugin lists its paused ones with the platform's.
    for (final id in left) {
      await records.removePausedTask(id);
    }
    final had = await _plugin.allTaskIds(allGroups: true);
    for (final id in left) {
      final transfer = _transfers[id]?..unsettled = false;
      if (had.contains(id)) continue;
      transfer?.still = true;
      _emit(
        TransferEvent(taskId: id, state: TransferState.failed, passing: true),
      );
    }
  }

  /// Has the plugin ask for a foreground service only where Android grants
  /// one: to an app that may post notices and, from Android 12 on, is in
  /// front. Without one a worker is stopped after some ten minutes, and the
  /// plugin hands over to another before that, every byte kept. Refused one
  /// it had asked for it does not: it counts on it all the same.
  @override
  Future<void> inFront(bool front) async {
    _front = front;
    await _askForService();
  }

  Future<void> _askForService() async {
    if (defaultTargetPlatform != TargetPlatform.android) return;
    final level = int.tryParse(await _plugin.platformVersion()) ?? 31;
    final served =
        (_front || level < 31) &&
        await notificationPermission() == NotificationPermission.granted;
    await _plugin.configure(
      androidConfig: [
        (Config.runInForeground, served ? Config.always : Config.never),
      ],
    );
    final gained = served && !_served;
    _served = served;
    if (!gained) return;
    // What runs without one sets out again.
    for (final transfer in _transfers.values.toList()) {
      if (!transfer.unserved) continue;
      transfer.passingPause = true;
      await _plugin.pause(transfer.task);
    }
  }

  /// A notice a transfer, under its display name. A group that does not
  /// announce the end drops its notice as the transfer finishes.
  @override
  Future<void> describe(TransferGroup group) async {
    final copy = group.copy;
    _plugin.configureNotificationForGroup(
      group.id,
      running: TaskNotification(
        '{displayName}',
        copy.downloading('{progress}'),
      ),
      complete: group.announceDone
          ? TaskNotification('{displayName}', copy.downloaded)
          : null,
      error: TaskNotification('{displayName}', copy.failed),
      progressBar: true,
    );
  }

  @override
  Future<String> start(TransferRequest request) async {
    final task = DownloadTask(
      url: request.url,
      filename: request.fileName,
      displayName: request.displayName,
      directory: _directory,
      baseDirectory: BaseDirectory.applicationSupport,
      group: request.group,
      metaData: _metaData(request.pid, request.fileName, request.maxKbps),
      updates: Updates.statusAndProgress,
      // Never again by the plugin, which does not ask whether the server is
      // back: a try that cannot connect loses what the last had fetched.
      retries: 0,
      allowPause: true,
      // Never the plugin's: from 9.6.1 it means the Wi-Fi transport and
      // would hold an Ethernet device. The manager's gate holds instead.
      requiresWiFi: false,
    );
    if (!await _plugin.enqueue(task)) {
      throw StateError('the platform refused ${task.taskId}');
    }
    _transfers[task.taskId] = _Transfer(task);
    return task.taskId;
  }

  /// What places the task when the manager holds no mapping for it.
  static String _metaData(String pid, String fileName, int? maxKbps) =>
      jsonEncode(<String, Object>{
        'pid': pid,
        'fileName': fileName,
        'maxKbps': ?maxKbps,
      });

  /// In turn with the reports, as one that has come in may say that nothing is
  /// left to pause: Android would hold that against the next run.
  @override
  Future<void> pause(String taskId) => _inTurn(() async {
    final transfer = _transfers[taskId];
    if (transfer == null || transfer.still) return;
    transfer.stopping = Completer<void>();
    transfer.untold = !await _plugin.pause(transfer.task);
  });

  @override
  Future<void> stopped(String taskId) async =>
      _transfers[taskId]?.stopping?.future.timeout(stopWait, onTimeout: () {});

  @override
  Future<bool> resume(
    String taskId, {
    required String url,
    int? maxKbps,
  }) async {
    final transfer = _transfers[taskId];
    if (transfer == null) throw StateError('no transfer $taskId to resume');
    // Taken up under the same id, it would be cancelled by the plugin, which
    // still has the first.
    if (transfer.stopping != null) return false;
    final placed = _placed(transfer.task);
    transfer.task = transfer.task.copyWith(
      url: url,
      metaData: placed == null
          ? null
          : _metaData(placed.pid, placed.fileName, maxKbps),
    );
    await _setOut(transfer);
    return true;
  }

  /// Sets [transfer] going from where it stopped or, with nothing to go on
  /// from, from the start, under the same name.
  Future<void> _setOut(_Transfer transfer) async {
    final task = transfer.task;
    transfer
      ..still = false
      ..untold = false
      ..moved = false;
    if (!await _plugin.resume(task) && !await _plugin.enqueue(task)) {
      throw StateError('the platform refused ${task.taskId}');
    }
    // Canceled as it was being set out.
    if (!_transfers.containsKey(task.taskId)) {
      await _plugin.cancelTaskWithId(task.taskId);
    }
  }

  @override
  Future<void> cancel(List<String> taskIds) async {
    if (taskIds.isEmpty) return;
    await _plugin.cancelTasksWithIds(taskIds);
    for (final id in taskIds) {
      _transfers.remove(id)?.stopped();
      await records.forget(id);
      await _plugin.database.deleteRecordWithId(id);
    }
  }

  @override
  Future<NotificationPermission> notificationPermission() async {
    try {
      final permissions = _plugin.permissions;
      return switch (await permissions.status(PermissionType.notifications)) {
        PermissionStatus.granted ||
        PermissionStatus.partial => NotificationPermission.granted,
        PermissionStatus.undetermined => NotificationPermission.undetermined,
        PermissionStatus.denied || PermissionStatus.requestError =>
          await permissions.shouldShowRationale(PermissionType.notifications)
              ? NotificationPermission.deniedExplainable
              : NotificationPermission.denied,
      };
    } on Object {
      // Platforms with no such permission answer by throwing.
      return NotificationPermission.granted;
    }
  }

  @override
  Future<NotificationPermission> requestNotificationPermission() async {
    try {
      await _plugin.permissions.request(PermissionType.notifications);
    } on Object {
      // Nothing to ask for on this platform.
    }
    await _askForService();
    return notificationPermission();
  }

  Future<void> _onUpdate(TaskUpdate update) async {
    final task = update.task;
    if (task is! DownloadTask) return;
    final id = task.taskId;
    // One already let go of is heard out all the same.
    final transfer = _transfers[id] ?? _Transfer(task);
    if (update is TaskProgressUpdate) {
      // Below zero is a status in progress's clothes, reported on its own.
      if (update.progress < 0) return;
      if (update.progress > 0) {
        transfer
          ..running = true
          ..moved = true;
      }
      _emit(TransferEvent(taskId: id, fraction: update.progress.clamp(0, 1)));
      return;
    }
    if (update is! TaskStatusUpdate) return;
    if (update.status != TaskStatus.paused) transfer.unsettled = false;
    final told = transfer.stopping != null;
    var lost = false;
    switch (update.status) {
      case TaskStatus.enqueued:
        transfer
          ..running = false
          ..moved = false;
      case TaskStatus.running:
        transfer
          ..running = true
          ..unserved = !_served;
        await records.setsOut(id);
        if (transfer.untold) transfer.untold = !await _plugin.pause(task);
      case TaskStatus.paused when await records.holds(id):
        final passing = transfer.passingPause;
        transfer.passingPause = false;
        if (passing && !told && _transfers.containsKey(id)) {
          return _setOut(transfer);
        }
      case TaskStatus.paused when !transfer.running:
        // One of Android's workers hands it over to the next, which honours a
        // pause that came meanwhile. The plugin files it among its paused
        // ones, where a cancel would find it and not ask the platform.
        return records.removePausedTask(id);
      case TaskStatus.paused:
        // It could not connect and, told to pause, Android left it at that.
        transfer.passingPause = true;
        await records.putBack(id);
        lost = !told;
      case TaskStatus.waitingToRetry:
        lost = true;
        transfer.takenBack = true;
      case TaskStatus.canceled when transfer.takenBack:
        transfer.takenBack = false;
        return;
      default:
        break;
    }
    final state = switch (update.status) {
      _ when lost => TransferState.failed,
      TaskStatus.complete => TransferState.complete,
      _ when _evicted(update, transfer) => TransferState.evicted,
      TaskStatus.failed || TaskStatus.notFound => TransferState.failed,
      TaskStatus.canceled => TransferState.canceled,
      TaskStatus.paused => TransferState.paused,
      TaskStatus.running => TransferState.running,
      TaskStatus.enqueued || TaskStatus.waitingToRetry => null,
    };
    if (state == null) return;
    // Resolved here because it is a platform call (the app-support
    // directory) and because the directory is this class's own.
    final path = state == TransferState.complete ? await task.filePath() : null;
    if (state != TransferState.running) {
      transfer
        ..running = false
        ..unserved = false;
    }
    // A desktop's try that fails before a byte has come leaves the file it set
    // out from as it was, and says nothing of it.
    if (state == TransferState.failed &&
        !await records.holds(id) &&
        !_noMore(update.exception)) {
      await records.putBack(id);
    }
    final kept = state == TransferState.failed && await records.holds(id);
    final over =
        state != TransferState.paused && state != TransferState.running;
    if (over && !kept) await records.forget(id);
    // The plugin's record stays until the next start forgets it: deleted
    // here, a crash before the manager lands the file would lose it.
    if (over && state != TransferState.failed) _transfers.remove(id);
    final placed = _placed(task);
    _emit(
      TransferEvent(
        taskId: id,
        state: state,
        fraction: state == TransferState.complete ? 1 : null,
        path: path,
        pid: placed?.pid,
        fileName: placed?.fileName,
        httpStatus: switch (update) {
          TaskStatusUpdate(status: TaskStatus.notFound) => 404,
          TaskStatusUpdate(exception: final TaskHttpException e) =>
            e.httpResponseCode,
          _ => null,
        },
        passing:
            lost ||
            update.status == TaskStatus.failed && _passes(update.exception),
        kept: kept,
      ),
    );
    // After it is dropped and has been told of: who waits for this goes on, and
    // would take the report for one on what comes next.
    if (state != TransferState.running) {
      if (told && state == TransferState.failed) transfer.passingPause = true;
      transfer
        ..still = true
        ..stopped();
    }
  }

  /// Whether the platform stopped the transfer. The plugin says canceled of
  /// that, as of the notice's cancel, but as the transfer's own report: with
  /// what the server had answered it. Stopped before any answer it has none
  /// and the two read alike. That is taken for the platform's, as the other
  /// mistake would delete what nobody had canceled. Stopped before it asked,
  /// it is said to have failed.
  static bool _evicted(
    TaskStatusUpdate update,
    _Transfer transfer,
  ) => switch (update.status) {
    TaskStatus.canceled => update.responseHeaders != null || !transfer.moved,
    TaskStatus.failed =>
      update.exception?.description.contains('CancellationException') ?? false,
    _ => false,
  };

  /// Whether the server has nothing to add to what was begun: another file by
  /// now, in the plugin's words, or no more of it.
  static bool _noMore(TaskException? e) => switch (e) {
    TaskHttpException(:final httpResponseCode) => httpResponseCode == 416,
    _ => e?.description.startsWith('Cannot resume') ?? false,
  };

  /// Whether a failure is one that passes. The plugin files a lost connection
  /// under its file system on some platforms, so what does not pass is known
  /// by its words.
  static bool _passes(TaskException? e) => switch (e) {
    TaskConnectionException() => true,
    TaskHttpException(:final httpResponseCode) =>
      httpResponseCode == 429 || httpResponseCode >= 500,
    TaskUrlException() => false,
    _ => !_ofThisDevice.hasMatch(e?.description ?? ''),
  };

  /// No room for the file, or no leave to write it, in the plugin's words, in
  /// Android's and by the numbers a desktop's sentence ends in.
  static final _ofThisDevice = RegExp(
    r'(?:insufficient|enough) space|space left|permission denied|'
    r'ENOSPC|EACCES|EROFS|errno = (?:5|13|28|30|69|112|122)\b',
    caseSensitive: false,
  );

  /// The item and file a task was started for, and the speed its URL is held
  /// to, from its metadata.
  static ({String pid, String fileName, int? maxKbps})? _placed(Task task) {
    try {
      final meta = jsonDecode(task.metaData);
      if (meta case {'pid': final String pid, 'fileName': final String name}) {
        final maxKbps = meta['maxKbps'];
        return (
          pid: pid,
          fileName: name,
          maxKbps: maxKbps is int ? maxKbps : null,
        );
      }
    } on FormatException {
      // A task this engine did not start.
    }
    return null;
  }

  void _emit(TransferEvent event) {
    if (!_events.isClosed) _events.add(event);
  }

  @override
  void dispose() {
    _updates.cancel();
    _events.close();
  }
}
