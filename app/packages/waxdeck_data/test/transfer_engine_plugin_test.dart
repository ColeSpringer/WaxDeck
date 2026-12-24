import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:background_downloader/background_downloader.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_data/src/transfer_engine_io.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

const _native = MethodChannel('com.bbflight.background_downloader');
const _fromNative = 'com.bbflight.background_downloader.background';
const _connectivity = MethodChannel('dev.fluttercommunity.plus/connectivity');
const _paths = MethodChannel('plugins.flutter.io/path_provider');

/// The plugin's records, held in memory: its own store runs on an isolate
/// that a test has no platform for.
class _Memory implements PersistentStorage {
  final _records = <String, TaskRecord>{};
  final _paused = <String, Task>{};
  final _resume = <String, ResumeData>{};

  @override
  Future<void> initialize() async {}

  @override
  (String, int) get currentDatabaseVersion => ('memory', 1);

  @override
  Future<(String, int)> get storedDatabaseVersion async => ('memory', 1);

  @override
  Future<void> storeTaskRecord(TaskRecord record) async =>
      _records[record.taskId] = record;

  @override
  Future<TaskRecord?> retrieveTaskRecord(String taskId) async =>
      _records[taskId];

  @override
  Future<List<TaskRecord>> retrieveAllTaskRecords() async => [
    ..._records.values,
  ];

  @override
  Future<void> removeTaskRecord(String? taskId) async =>
      taskId == null ? _records.clear() : _records.remove(taskId);

  @override
  Future<void> storePausedTask(Task task) async => _paused[task.taskId] = task;

  @override
  Future<Task?> retrievePausedTask(String taskId) async => _paused[taskId];

  @override
  Future<List<Task>> retrieveAllPausedTasks() async => [..._paused.values];

  @override
  Future<void> removePausedTask(String? taskId) async =>
      taskId == null ? _paused.clear() : _paused.remove(taskId);

  @override
  Future<void> storeResumeData(ResumeData resumeData) async =>
      _resume[resumeData.task.taskId] = resumeData;

  @override
  Future<ResumeData?> retrieveResumeData(String taskId) async =>
      _resume[taskId];

  @override
  Future<List<ResumeData>> retrieveAllResumeData() async => [..._resume.values];

  @override
  Future<void> removeResumeData(String? taskId) async =>
      taskId == null ? _resume.clear() : _resume.remove(taskId);
}

class _Records = _Memory with KeepsPartials, _Slow;

/// A store that takes its time while [_Slow.until] is set.
mixin _Slow on PersistentStorage {
  Future<void>? until;

  @override
  Future<List<Task>> retrieveAllPausedTasks() async {
    await until;
    return super.retrieveAllPausedTasks();
  }

  @override
  Future<ResumeData?> retrieveResumeData(String taskId) async {
    await until;
    return super.retrieveResumeData(taskId);
  }
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  final messenger =
      TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;

  /// What each enqueue handed the platform: the task, and after it what a
  /// resume goes on from.
  final enqueued = <List<Object?>>[];

  /// Set, a paused transfer never says it stopped, as over a connection
  /// that went silent.
  var silent = false;

  /// Set, there is nobody to tell of a pause, as on a desktop before a
  /// transfer runs.
  var deaf = false;

  late Directory tmp;

  /// What the plugin was told of the foreground service: -1 for never.
  final service = <Object?>[];

  /// What the platform was told to pause and to cancel.
  final pauses = <Object?>[];
  final cancels = <Object?>[];

  /// The platform's API level.
  var level = 34;

  /// What the platform has in its queue.
  final queued = <DownloadTask>[];

  /// What it kept to say while the app was away, by the plugin's name for it.
  final kept = <String, Map<String, String>>{};

  /// What the platform answers of the leave to post notices.
  var notices = PermissionStatus.granted;

  Future<void> say(String method, List<Object?> args) =>
      messenger.handlePlatformMessage(
        _fromNative,
        const StandardMethodCodec().encodeMethodCall(MethodCall(method, args)),
        (_) {},
      );

  /// As the Android worker: a pause is answered at once, and the transfer
  /// says how far it got and that it stopped only when next it looks.
  Future<Object?> platform(MethodCall call) async {
    switch (call.method) {
      case 'enqueue':
        enqueued.add(call.arguments as List<Object?>);
        return true;
      case 'cancelTasksWithIds':
        cancels.add(call.arguments);
        return true;
      case 'platformVersion':
        return '$level';
      case 'allTasks':
        return [for (final task in queued) jsonEncode(task.toJson())];
      case 'popResumeData' || 'popStatusUpdates' || 'popProgressUpdates':
        return jsonEncode(kept[call.method] ?? const <String, String>{});
      case 'pause':
        pauses.add(call.arguments);
        if (deaf) return false;
        if (silent) return true;
        final task = enqueued.last.first! as String;
        Timer(const Duration(milliseconds: 100), () async {
          await say('resumeData', [task, '/partial', 4096, '"one"']);
          await say('statusUpdate', [task, TaskStatus.paused.index]);
        });
        return true;
      case 'configForegroundFileSize':
        service.add(call.arguments);
      case 'permissionStatus':
        return notices.index;
    }
    return null;
  }

  const request = TransferRequest(
    url: 'http://wax.test/unheld',
    fileName: 'one.bin',
    pid: 'tr-1',
    group: 'tr-1',
  );

  setUpAll(() {
    messenger.setMockMethodCallHandler(_native, platform);
    // The plugin asks what the network is as it starts.
    messenger.setMockMethodCallHandler(
      _connectivity,
      (_) async => <String>['wifi'],
    );
    // And where files go, as it starts.
    messenger.setMockMethodCallHandler(
      _paths,
      (call) async => call.method == 'getTemporaryDirectory'
          ? '${tmp.path}/cache'
          : '${tmp.path}/files',
    );
    BackgroundTransferEngine.records = _Records();
  });

  setUp(() async {
    // Tracked from the first recovery on, whatever a test starts.
    await BackgroundTransferEngine.records.removeTaskRecord(null);
    enqueued.clear();
    service.clear();
    pauses.clear();
    cancels.clear();
    queued.clear();
    kept.clear();
    level = 34;
    notices = PermissionStatus.granted;
    silent = false;
    deaf = false;
    tmp = Directory.systemTemp.createTempSync('waxdeck-engine-test');
    addTearDown(() => tmp.deleteSync(recursive: true));
    // One downloader serves the file, and one engine at a time listens.
    addTearDown(() => FileDownloader().resetUpdates());
  });

  /// The transfer enqueued last fails, saying first how far it got where it
  /// left something behind.
  Future<void> fail({
    File? partial,
    String type = 'TaskFileSystemException',
    String words = 'java.net.ProtocolException: unexpected end of stream',
    int status = 0,
  }) async {
    final task = enqueued.last.first! as String;
    if (partial != null) {
      partial.writeAsBytesSync(List.filled(4096, 1));
      await say('resumeData', [task, partial.path, 4096, '"one"']);
    }
    await say('statusUpdate', [
      task,
      TaskStatus.failed.index,
      type,
      words,
      status,
      null,
    ]);
  }

  /// The transfer enqueued last says where it stands.
  Future<void> status(TaskStatus status) async {
    await say('statusUpdate', [enqueued.last.first, status.index]);
    await pumpEventQueue();
  }

  /// One of Android's workers hands it over to the next, in its words.
  Future<void> handOver() async {
    await status(TaskStatus.enqueued);
    await status(TaskStatus.paused);
  }

  Future<TransferEvent> next(BackgroundTransferEngine engine) =>
      engine.events.firstWhere((event) => event.state != null);

  test('a transfer that never says it stopped is not taken up again', () async {
    silent = true;
    final engine = BackgroundTransferEngine(
      stopWait: const Duration(milliseconds: 50),
    );
    addTearDown(engine.dispose);

    final id = await engine.start(request);
    await engine.pause(id);
    await engine.stopped(id);

    expect(await engine.resume(id, url: 'http://wax.test/held'), isFalse);
    // The plugin cancels a second transfer under an id that still runs.
    expect(enqueued, hasLength(1));
  });

  test('a pause taken long after it was made is waited for all the '
      'same', () async {
    silent = true;
    final engine = BackgroundTransferEngine(
      stopWait: const Duration(milliseconds: 200),
    );
    addTearDown(engine.dispose);
    final id = await engine.start(request);
    await engine.pause(id);
    // As on a phone with no network, where nothing runs that could take it.
    await engine.stopped(id);
    await Future<void>.delayed(const Duration(milliseconds: 50));

    var over = false;
    final stopped = engine.stopped(id).then((_) => over = true);
    await Future<void>.delayed(const Duration(milliseconds: 50));
    expect(over, isFalse, reason: 'it has its time from now on');
    await say('resumeData', [enqueued.last.first, '/partial', 4096, '"one"']);
    await status(TaskStatus.paused);
    await stopped;

    expect(await engine.resume(id, url: 'http://wax.test/held'), isTrue);
    expect(enqueued.last.skip(2), contains('/partial'));
  });

  test('one that has not stopped yet is refused with no wait', () async {
    silent = true;
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final id = await engine.start(request);
    await engine.pause(id);

    final taken = engine.resume(id, url: 'http://wax.test/held');
    expect(await taken.timeout(const Duration(seconds: 1)), isFalse);
  });

  test('one told to pause over a dead connection has until the plugin lets go '
      'of that, a minute after the last byte', () {
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    expect(engine.stopWait, greaterThan(const Duration(seconds: 60)));
  });

  test('one that fails as it is told to pause says so before whoever waits '
      'for it to stop goes on', () async {
    silent = true;
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final id = await engine.start(request);
    await status(TaskStatus.running);
    final heard = <String>[];
    final sub = engine.events.listen((event) => heard.add(event.state!.name));
    addTearDown(sub.cancel);
    await engine.pause(id);
    unawaited(engine.stopped(id).then((_) => heard.add('goes on')));

    await fail(partial: File('${tmp.path}/partial'));
    await pumpEventQueue();

    expect(heard, ['failed', 'goes on']);
  });

  for (final kept in [true, false]) {
    test(
      'one that has failed already has nothing to stop, '
      '${kept ? 'and goes on from there' : 'with nothing left as well'}',
      () async {
        silent = true;
        final engine = BackgroundTransferEngine();
        addTearDown(engine.dispose);
        final partial = File('${tmp.path}/partial');
        final id = await engine.start(request);
        await status(TaskStatus.running);
        final failed = next(engine);
        await fail(partial: kept ? partial : null);
        expect((await failed).kept, kept);

        await engine.pause(id);
        expect(pauses, isEmpty);
        final taken = engine.resume(id, url: 'http://wax.test/again');
        expect(await taken.timeout(const Duration(seconds: 1)), isTrue);
        expect(enqueued, hasLength(2));
        expect(enqueued.last.skip(2), kept ? contains(partial.path) : isEmpty);

        // Under way again, it is told as any other.
        await status(TaskStatus.running);
        await engine.pause(id);
        expect(pauses, hasLength(1));
      },
    );
  }

  /// The plugin's own words for a failure, by platform.
  for (final (passing, type, words, status) in <(bool, String, String, int)>[
    (
      true,
      'TaskConnectionException',
      'java.net.ConnectException: Failed to connect to /10.0.0.2:4420',
      0,
    ),
    (
      true,
      'TaskFileSystemException',
      'java.net.ProtocolException: unexpected end of stream',
      0,
    ),
    (
      true,
      'TaskFileSystemException',
      'java.net.UnknownHostException: Unable to resolve host "wax.test"',
      0,
    ),
    (
      true,
      'TaskConnectionException',
      'java.net.SocketException: socket failed: EACCES (Permission denied)',
      0,
    ),
    (
      true,
      'TaskFileSystemException',
      'ClientException with SocketException: Connection refused (OS Error: '
          'Connection refused, errno = 111), address = myspace.test, port = 28',
      0,
    ),
    (true, 'TaskHttpException', 'Bad Gateway', 502),
    (true, 'TaskHttpException', 'Service Unavailable', 503),
    (true, 'TaskHttpException', 'Tunnel error', 530),
    (true, 'TaskHttpException', 'Internal Server Error', 500),
    (false, 'TaskHttpException', 'Gone', 410),
    (
      false,
      'TaskFileSystemException',
      'Insufficient space to store the file to be downloaded',
      0,
    ),
    (
      false,
      'TaskFileSystemException',
      'java.io.IOException: write failed: ENOSPC (No space left on device)',
      0,
    ),
    (
      false,
      'TaskFileSystemException',
      "FileSystemException: writeFrom failed, path = 'C:\\one' (OS Error: Es "
          'steht nicht genug Speicherplatz zur Verfügung., errno = 112)',
      0,
    ),
    (
      false,
      'TaskFileSystemException',
      "FileSystemException: Cannot open file, path = '/one' (OS Error: "
          'Permission denied, errno = 13)',
      0,
    ),
    (
      false,
      'TaskFileSystemException',
      "FileSystemException: writeFrom failed, path = '/one' (OS Error: "
          'Disk quota exceeded, errno = 122)',
      0,
    ),
  ]) {
    test('${passing ? 'passes' : 'stays'}: $words', () async {
      final engine = BackgroundTransferEngine();
      addTearDown(engine.dispose);
      final failed = next(engine);
      await engine.start(request);

      await fail(type: type, words: words, status: status);

      expect((await failed).passing, passing);
    });
  }

  test('a file the server cannot find is no trouble that passes', () async {
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final failed = next(engine);
    await engine.start(request);

    // The plugin has a word of its own for it, and no exception.
    await say('statusUpdate', [
      enqueued.last.first,
      TaskStatus.notFound.index,
      'no such file',
      null,
      404,
      null,
      null,
    ]);

    final event = await failed;
    expect(event.httpStatus, 404);
    expect(event.passing, isFalse);
  });

  test('a transfer cut off is heard of at once, and goes on from where it '
      'stopped', () async {
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final id = await engine.start(request);
    final partial = File('${tmp.path}/partial');

    final failed = next(engine);
    await fail(partial: partial);
    expect((await failed).kept, isTrue);

    expect(await engine.resume(id, url: 'http://wax.test/again'), isTrue);
    expect(enqueued, hasLength(2));
    final task = jsonDecode(enqueued.last.first! as String) as Map;
    expect(task['url'], 'http://wax.test/again');
    expect(enqueued.last.skip(2), [partial.path, 4096, '"one"']);

    // Cut off again before it got anywhere, it goes on from the same place.
    await say('statusUpdate', [enqueued.last.first, TaskStatus.running.index]);
    await pumpEventQueue();
    final again = next(engine);
    await fail();
    expect((await again).kept, isTrue);

    await engine.resume(id, url: 'http://wax.test/again');
    expect(enqueued, hasLength(3));
    expect(enqueued.last.skip(2), [partial.path, 4096, '"one"']);
  });

  test('one cut off with no connection left is not held by the plugin, which '
      'would wake no sleeping app for it', () async {
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final id = await engine.start(request);
    final seen = <TransferEvent>[];
    final sub = engine.events.listen(seen.add);
    addTearDown(sub.cancel);
    FileDownloader().isConnected = false;
    addTearDown(() => FileDownloader().isConnected = true);

    await fail(partial: File('${tmp.path}/partial'));
    await pumpEventQueue();

    expect(seen.where((event) => event.state != null).map((e) => e.state), [
      TransferState.failed,
    ], reason: 'and nothing of the way it was taken back');
    final event = seen.lastWhere((event) => event.state != null);
    expect((event.passing, event.kept), (true, true));
    expect(FileDownloader().downloaderForTesting.tasksWaitingToRetry, isEmpty);

    await engine.resume(id, url: 'http://wax.test/again');
    expect(enqueued, hasLength(2));
    expect(enqueued.last[2], '${tmp.path}/partial');
  });

  test('nor is one the plugin would take up itself as the network returns '
      'the next moment', () async {
    final records = BackgroundTransferEngine.records as _Records;
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final ids = [
      for (final name in ['one', 'two'])
        await engine.start(
          TransferRequest(
            url: 'http://wax.test/$name',
            fileName: '$name.bin',
            pid: 'tr-$name',
            group: 'tr-$name',
          ),
        ),
    ];
    final failed = <String>[];
    final sub = engine.events.listen((event) {
      if (event.state == TransferState.failed) failed.add(event.taskId);
    });
    addTearDown(sub.cancel);
    final downloader = FileDownloader()..isConnected = false;
    addTearDown(() => downloader.isConnected = true);
    final busy = Completer<void>();
    records.until = busy.future;
    addTearDown(() => records.until = null);

    for (final [task, ...] in [...enqueued]) {
      await say('statusUpdate', [
        task,
        TaskStatus.failed.index,
        'TaskConnectionException',
        'java.net.SocketException: Software caused connection abort',
        0,
        null,
      ]);
    }
    await pumpEventQueue();
    expect(downloader.downloaderForTesting.tasksWaitingToRetry, isEmpty);
    busy.complete();
    await pumpEventQueue();

    expect(failed, ids);
    expect(enqueued, hasLength(2));
  });

  group('a try that fails before a byte has come', () {
    /// One cut off part way and taken up again fails once more, in these
    /// words and with nothing said of what it had; [whole] unless that is
    /// gone. Answers what is heard, and whether the next goes on from there.
    Future<({TransferEvent event, bool goesOn, bool there})> again(
      String type,
      String words, {
      int code = 0,
      bool whole = true,
    }) async {
      final engine = BackgroundTransferEngine();
      addTearDown(engine.dispose);
      final partial = File('${tmp.path}/partial')
        ..writeAsBytesSync(List.filled(4096, 1));
      final id = await engine.start(request);
      await status(TaskStatus.running);
      final cut = next(engine);
      await say('resumeData', [
        enqueued.last.first,
        partial.path,
        4096,
        '"one"',
      ]);
      await fail(words: 'Connection closed while receiving data');
      expect((await cut).kept, isTrue);
      await engine.resume(id, url: 'http://wax.test/again');
      expect(enqueued.last[2], partial.path);
      await status(TaskStatus.running);

      if (!whole) partial.deleteSync();
      final failed = next(engine);
      await fail(type: type, words: words, status: code);
      final event = await failed;
      final there = partial.existsSync();
      await engine.resume(id, url: 'http://wax.test/once-more');
      return (
        event: event,
        goesOn: enqueued.last.length > 2 && enqueued.last[2] == partial.path,
        there: there,
      );
    }

    for (final (type, words, code) in [
      ('TaskConnectionException', 'TimeoutException after 0:01:00', 0),
      ('TaskFileSystemException', 'SocketException: Connection refused', 0),
      ('TaskHttpException', 'Bad Gateway', 502),
      ('TaskHttpException', 'Unauthorized', 401),
    ]) {
      test('goes on from where the last one got to: $words', () async {
        final after = await again(type, words, code: code);
        expect(after.event.kept, isTrue);
        expect((after.there, after.goesOn), (true, true));
      });
    }

    for (final (type, words, code) in [
      ('TaskException', 'Cannot resume: ETag is not identical, or is weak', 0),
      ('TaskHttpException', 'Range Not Satisfiable', 416),
    ]) {
      test('starts over where the server has nothing to add to it: '
          '$words', () async {
        final after = await again(type, words, code: code);
        expect(after.event.kept, isFalse);
        expect((after.there, after.goesOn), (false, false));
      });
    }

    test('starts over where the platform has deleted it, as Android '
        'does', () async {
      final after = await again(
        'TaskConnectionException',
        'java.net.ConnectException: Failed to connect',
        whole: false,
      );
      expect(after.event.kept, isFalse);
      expect(after.goesOn, isFalse);
    });
  });

  test('a cancel takes what a failed transfer left behind', () async {
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final id = await engine.start(request);
    final partial = File('${tmp.path}/partial');
    final failed = next(engine);
    await fail(partial: partial);
    await failed;

    await engine.cancel([id]);

    expect(partial.existsSync(), isFalse);
  });

  /// A canceled transfer in the plugin's words: from the notice, or from the
  /// transfer itself, which has what the server had answered it, if it had.
  for (final (headers, moved, state)
      in <(Map<String, String>?, bool, TransferState)>[
        (null, true, TransferState.canceled),
        (null, false, TransferState.evicted),
        ({'etag': '"one"'}, true, TransferState.evicted),
      ]) {
    test('a stop with ${headers ?? 'nothing'} heard, '
        '${moved ? 'part way' : 'before a byte'}, is ${state.name}', () async {
      final engine = BackgroundTransferEngine();
      addTearDown(engine.dispose);
      final id = await engine.start(request);
      final task = enqueued.last.first;
      await say('progressUpdate', [task, 0.4, 8192, -1.0, -1]);
      // Set out again, a transfer has moved nothing yet.
      if (!moved) {
        await fail(partial: File('${tmp.path}/partial'));
        await pumpEventQueue();
        await engine.resume(id, url: 'http://wax.test/again');
      }
      final stopped = next(engine);

      await say('statusUpdate', [
        task,
        TaskStatus.canceled.index,
        null,
        headers,
        null,
        null,
        null,
      ]);

      expect((await stopped).state, state);
    });
  }

  test('a foreground service is asked for by an app in front that may post '
      'notices, and by no other', () async {
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);

    await engine.inFront(true);
    await engine.inFront(false);
    notices = PermissionStatus.denied;
    await engine.inFront(true);
    expect(service, [0, -1, -1]);

    notices = PermissionStatus.granted;
    await engine.requestNotificationPermission();
    expect(service.last, 0);
  });

  test('a pause that came as the transfer failed does not stop the next '
      'one', () async {
    silent = true;
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final partial = File('${tmp.path}/partial');
    final id = await engine.start(request);
    await engine.pause(id);
    await fail(partial: partial);
    await pumpEventQueue();
    await engine.resume(id, url: 'http://wax.test/again');
    expect(enqueued, hasLength(2));
    final seen = <TransferState?>[];
    final sub = engine.events.listen((event) => seen.add(event.state));
    addTearDown(sub.cancel);

    // Android holds the pause against it all the same.
    final task = enqueued.last.first;
    await say('statusUpdate', [task, TaskStatus.running.index]);
    await say('resumeData', [task, partial.path, 5000, '"one"']);
    await say('statusUpdate', [task, TaskStatus.paused.index]);
    await pumpEventQueue();

    expect(enqueued, hasLength(3));
    expect(enqueued.last.skip(2), [partial.path, 5000, '"one"']);
    expect(seen, [TransferState.running], reason: 'nobody paused it');
  });

  test('one that could not connect under a pause goes on from where it had '
      'been', () async {
    silent = true;
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final partial = File('${tmp.path}/partial');
    final id = await engine.start(request);
    await fail(partial: partial);
    await pumpEventQueue();
    await engine.resume(id, url: 'http://wax.test/again');
    final task = enqueued.last.first;
    await say('statusUpdate', [task, TaskStatus.running.index]);
    await engine.pause(id);

    // Paused, by its word, with nothing of how far.
    await say('statusUpdate', [task, TaskStatus.paused.index]);
    await pumpEventQueue();
    await engine.resume(id, url: 'http://wax.test/third');

    expect(partial.existsSync(), isTrue);
    expect(enqueued.last.skip(2), [partial.path, 4096, '"one"']);
  });

  group("a hand-over from one of Android's workers to the next", () {
    test('is left to them, and can still be canceled', () async {
      final engine = BackgroundTransferEngine();
      addTearDown(engine.dispose);
      final id = await engine.start(request);
      final seen = <TransferState?>[];
      final sub = engine.events.listen((event) => seen.add(event.state));
      addTearDown(sub.cancel);
      await status(TaskStatus.running);

      await handOver();
      await status(TaskStatus.running);
      expect(enqueued, hasLength(1));
      expect(seen, everyElement(TransferState.running));

      // The plugin keeps it among its paused ones, which it cancels without
      // a word to the platform.
      await engine.cancel([id]);
      expect(cancels, [
        [id],
      ]);
    });

    test('can be canceled before the next has begun', () async {
      final engine = BackgroundTransferEngine();
      addTearDown(engine.dispose);
      final id = await engine.start(request);
      await status(TaskStatus.running);
      await handOver();

      await engine.cancel([id]);

      expect(cancels, [
        [id],
      ]);
    });

    test('that is told only as the app opens is left to them too', () async {
      final task = DownloadTask(
        taskId: 'long',
        url: 'http://wax.test/long',
        metaData: jsonEncode({'pid': 'tr-long', 'fileName': 'long.bin'}),
      );
      final records = BackgroundTransferEngine.records;
      await records.storeTaskRecord(
        TaskRecord(task, TaskStatus.running, 0.5, 8192),
      );
      addTearDown(() => records.removeTaskRecord('long'));
      final engine = BackgroundTransferEngine();
      addTearDown(engine.dispose);
      final seen = <TransferState?>[];
      final sub = engine.events.listen((event) => seen.add(event.state));
      addTearDown(sub.cancel);
      expect((await engine.trackedTransfers()).single.state, isNull);

      // Its last word, which is all the plugin keeps without the app.
      await say('statusUpdate', [
        jsonEncode(task.toJson()),
        TaskStatus.paused.index,
      ]);
      await pumpEventQueue();

      expect(seen, isEmpty);
      expect(enqueued, isEmpty);
      await engine.cancel(['long']);
      expect(cancels, [
        ['long'],
      ]);
    });

    test('that Android stops as the next connects is not canceled', () async {
      final engine = BackgroundTransferEngine();
      addTearDown(engine.dispose);
      await engine.start(request);
      final task = enqueued.last.first;
      await status(TaskStatus.running);
      await say('progressUpdate', [task, 0.4, 8192, -1.0, -1]);
      await handOver();
      await status(TaskStatus.running);
      final stopped = next(engine);

      await say('statusUpdate', [
        task,
        TaskStatus.canceled.index,
        null,
        null,
        null,
        null,
        null,
      ]);

      expect((await stopped).state, TransferState.evicted);
    });

    test('that a pause meets leaves the pause to the next', () async {
      silent = true;
      final engine = BackgroundTransferEngine();
      addTearDown(engine.dispose);
      final partial = File('${tmp.path}/partial');
      final id = await engine.start(request);
      final seen = <TransferState?>[];
      final sub = engine.events.listen((event) => seen.add(event.state));
      addTearDown(sub.cancel);
      await status(TaskStatus.running);
      await engine.pause(id);

      await handOver();
      expect(seen, isNot(contains(TransferState.paused)));
      await status(TaskStatus.running);
      await say('resumeData', [enqueued.last.first, partial.path, 4096, '"1"']);
      await status(TaskStatus.paused);

      expect(seen.last, TransferState.paused);
      expect(enqueued, hasLength(1), reason: 'and paused it stays');
    });
  });

  group('a transfer the record leaves with nothing kept', () {
    final task = DownloadTask(
      taskId: 'left',
      url: 'http://wax.test/left',
      metaData: jsonEncode({'pid': 'tr-left', 'fileName': 'left.bin'}),
    );

    /// Opens the app on it, [left] between two of Android's workers unless
    /// said otherwise, and answers the one thing heard of it, or null where
    /// there is to be nothing. [then] is what the manager does next.
    Future<TransferEvent?> open({
      (TaskStatus, double) left = (TaskStatus.paused, 0),
      bool silent = false,
      Future<void> Function(BackgroundTransferEngine engine)? then,
    }) async {
      final records = BackgroundTransferEngine.records;
      final (status, progress) = left;
      await records.storeTaskRecord(TaskRecord(task, status, progress, 8192));
      if (status == TaskStatus.paused) await records.storePausedTask(task);
      addTearDown(() => records.removeTaskRecord('left'));
      addTearDown(() => records.removePausedTask('left'));
      addTearDown(() => records.forget('left'));
      // Each start of the app hears it once.
      FileDownloader().downloaderForTesting.retrievedLocallyStoredData = false;
      final engine = BackgroundTransferEngine();
      addTearDown(engine.dispose);
      final heard = <TransferEvent>[];
      final sub = engine.events.listen((event) {
        if (event.state != null) heard.add(event);
      });
      addTearDown(sub.cancel);
      expect((await engine.trackedTransfers()).single.state, isNull);
      await engine.recover();
      // Part of the replay is read off the main isolate, in its own time.
      final waited = Stopwatch()..start();
      final most = silent ? 200 : 8000;
      while (heard.isEmpty && waited.elapsedMilliseconds < most) {
        await Future<void>.delayed(const Duration(milliseconds: 5));
      }
      await pumpEventQueue();
      expect(heard, hasLength(silent ? 0 : 1));
      await then?.call(engine);
      return heard.firstOrNull;
    }

    void ended(TaskStatus status) => kept['popStatusUpdates'] = {
      'left': jsonEncode(TaskStatusUpdate(task, status).toJson()),
    };

    test('is with the next of the workers', () async {
      queued.add(task);
      expect(await open(silent: true), isNull);
    });

    test('had nothing yet, where the platform has none, and is to be tried '
        'again', () async {
      final event = await open();
      expect(event?.state, TransferState.failed);
      expect(event?.passing, isTrue);
      expect(event?.kept, isFalse);
    });

    test('has nothing to pause where the platform has none', () async {
      silent = true;
      await open(
        then: (engine) async {
          await engine.pause('left');
          await engine.stopped('left').timeout(const Duration(seconds: 1));
        },
      );
      expect(pauses, isEmpty);
    });

    test('was canceled in its notice after the app had gone', () async {
      ended(TaskStatus.canceled);
      final event = await open(left: (TaskStatus.running, 0.4));
      expect(event?.state, TransferState.canceled);
    });

    test('was stopped after the app had gone, or canceled: the two read '
        'alike, and it is kept', () async {
      ended(TaskStatus.canceled);
      expect((await open())?.state, TransferState.evicted);
    });

    test(
      'was cut off while the app was away, and goes on from there',
      () async {
        ended(TaskStatus.failed);
        kept['popResumeData'] = {
          'left': jsonEncode(
            ResumeData(task, '/partial', 4096, '"1"').toJson(),
          ),
        };
        final event = await open();
        expect(event?.state, TransferState.failed);
        expect(event?.kept, isTrue);
      },
    );
  });

  test('partial files that nothing goes on from are swept away', () async {
    final records = BackgroundTransferEngine.records;
    final old = DateTime.now().subtract(const Duration(hours: 2));
    File partial(String place, DateTime? touched) {
      final file = File('${tmp.path}/$place')
        ..createSync(recursive: true)
        ..writeAsStringSync('half');
      if (touched != null) file.setLastModifiedSync(touched);
      return file;
    }

    const name = 'com.bbflight.background_downloader';
    final gone = [
      partial('files/${name}1', old),
      partial('cache/$name-2', old),
    ];
    final held = partial('files/${name}3', old);
    final stays = [
      held,
      // As a worker still writes it.
      partial('files/${name}4', null),
      partial('files/another.db', old),
    ];
    final task = DownloadTask(taskId: 'held', url: 'http://wax.test/held');
    await records.storeResumeData(ResumeData(task, held.path, 4096, '"1"'));
    addTearDown(() => records.forget('held'));
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);

    // Its places are shared: another app's may have the same names.
    debugDefaultTargetPlatformOverride = TargetPlatform.linux;
    addTearDown(() => debugDefaultTargetPlatformOverride = null);
    await engine.recover();
    expect(gone.map((file) => file.existsSync()), everyElement(isTrue));

    debugDefaultTargetPlatformOverride = null;
    final running = DownloadTask(
      taskId: 'running',
      url: 'http://wax.test/running',
      metaData: jsonEncode({'pid': 'tr-running', 'fileName': 'running.bin'}),
    );
    await records.storeTaskRecord(
      TaskRecord(running, TaskStatus.running, 0.5, 8192),
    );
    addTearDown(() => records.removeTaskRecord('running'));
    await engine.trackedTransfers();
    await engine.recover();
    expect(
      gone.map((file) => file.existsSync()),
      everyElement(isTrue),
      reason: 'one of them may be what it goes on from',
    );

    await engine.cancel(['running']);
    await engine.recover();
    expect(gone.map((file) => file.existsSync()), everyElement(isFalse));
    expect(stays.map((file) => file.existsSync()), everyElement(isTrue));
  });

  group('a transfer without a foreground service', () {
    test('sets out again with one as the app comes in front, every byte '
        'kept', () async {
      silent = true;
      final engine = BackgroundTransferEngine();
      addTearDown(engine.dispose);
      final partial = File('${tmp.path}/partial');
      await engine.inFront(false);
      final id = await engine.start(request);
      await status(TaskStatus.running);
      final seen = <TransferState?>[];
      final sub = engine.events.listen((event) => seen.add(event.state));
      addTearDown(sub.cancel);

      await engine.inFront(true);
      expect(pauses, [id]);
      await say('resumeData', [enqueued.last.first, partial.path, 4096, '"1"']);
      await status(TaskStatus.paused);
      expect(enqueued, hasLength(2));
      expect(enqueued.last.skip(2), [partial.path, 4096, '"1"']);
      expect(seen, isEmpty, reason: 'nobody paused it');

      // It has one now, and keeps it.
      await status(TaskStatus.running);
      await engine.inFront(false);
      await engine.inFront(true);
      expect(pauses, hasLength(1));
    });

    test('that cannot connect as it is to set out again has failed', () async {
      silent = true;
      final engine = BackgroundTransferEngine();
      addTearDown(engine.dispose);
      final partial = File('${tmp.path}/partial');
      await engine.inFront(false);
      final id = await engine.start(request);
      await fail(partial: partial);
      await pumpEventQueue();
      await engine.resume(id, url: 'http://wax.test/again');
      await status(TaskStatus.running);
      final failed = next(engine);

      await engine.inFront(true);
      await status(TaskStatus.paused);

      final event = await failed;
      expect(event.state, TransferState.failed);
      expect(event.passing, isTrue);
      expect(event.kept, isTrue);
    });
  });

  test('Android 11 grants a service to an app in the background too', () async {
    level = 30;
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);

    await engine.inFront(false);
    expect(service.last, 0);

    notices = PermissionStatus.denied;
    await engine.inFront(false);
    expect(service.last, -1);
  });

  test('a pause that comes as a failure is gone through is not told, and so '
      'not held against the next one', () async {
    silent = true;
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final partial = File('${tmp.path}/partial');
    final id = await engine.start(request);
    await status(TaskStatus.running);
    final records = BackgroundTransferEngine.records as _Slow;
    final busy = Completer<void>();
    records.until = busy.future;
    addTearDown(() => records.until = null);
    await fail(partial: partial);
    await pumpEventQueue();

    final paused = engine.pause(id);
    await pumpEventQueue();
    busy.complete();
    await paused;
    await engine.stopped(id);

    expect(pauses, isEmpty);
    expect(await engine.resume(id, url: 'http://wax.test/again'), isTrue);
    expect(enqueued.last.skip(2), contains(partial.path));
  });

  test('nor does one that came as the server could not find the '
      'file', () async {
    silent = true;
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final id = await engine.start(request);
    await status(TaskStatus.running);
    await engine.pause(id);
    await status(TaskStatus.notFound);
    await engine.stopped(id);
    await engine.resume(id, url: 'http://wax.test/again');

    await status(TaskStatus.running);
    await say('resumeData', [enqueued.last.first, '/partial', 5000, '"1"']);
    await status(TaskStatus.paused);

    expect(enqueued, hasLength(3));
  });

  test('one told to pause before it runs is told again as it does', () async {
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final id = await engine.start(request);
    deaf = true;
    await engine.pause(id);
    deaf = false;

    await status(TaskStatus.running);
    expect(pauses, hasLength(2));
    await engine.stopped(id);
    expect(await engine.resume(id, url: 'http://wax.test/again'), isTrue);
    expect(enqueued.last.skip(2), contains('/partial'));

    await status(TaskStatus.running);
    expect(pauses, hasLength(2), reason: 'and no more than that');
  });

  test('one that failed before it could be told runs on once it sets out '
      'again', () async {
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final id = await engine.start(request);
    deaf = true;
    await engine.pause(id);
    deaf = false;
    await fail(partial: File('${tmp.path}/partial'));
    await engine.stopped(id);
    await engine.resume(id, url: 'http://wax.test/again');

    await status(TaskStatus.running);
    expect(pauses, hasLength(1));
  });

  test('a pause that came as the connection went for good does not stop the '
      'next one either', () async {
    silent = true;
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final partial = File('${tmp.path}/partial');
    final id = await engine.start(request);
    await engine.pause(id);
    FileDownloader().isConnected = false;
    addTearDown(() => FileDownloader().isConnected = true);
    await fail(partial: partial);
    await pumpEventQueue();
    await engine.resume(id, url: 'http://wax.test/again');

    await status(TaskStatus.running);
    await say('resumeData', [enqueued.last.first, partial.path, 5000, '"1"']);
    await status(TaskStatus.paused);

    expect(enqueued, hasLength(3));
  });

  test('a transfer Android stopped as it began is evicted too', () async {
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final stopped = next(engine);
    await engine.start(request);

    await fail(
      type: 'TaskException',
      words: 'kotlinx.coroutines.JobCancellationException: Job was cancelled',
    );

    expect((await stopped).state, TransferState.evicted);
  });

  test('a transfer that failed as the app went away is one to go on with, '
      'where it left something', () async {
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);
    final records = BackgroundTransferEngine.records;
    DownloadTask task(String id) => DownloadTask(
      taskId: id,
      url: 'http://wax.test/$id',
      metaData: jsonEncode({'pid': 'tr-$id', 'fileName': '$id.bin'}),
    );
    for (final (id, status) in [
      ('half', TaskStatus.failed),
      // As one taken back from the plugin's own hold reads.
      ('held', TaskStatus.canceled),
      // As one does whose file the server could not find for a while.
      ('missing', TaskStatus.notFound),
      ('none', TaskStatus.failed),
      // As one does that Android's workers hand from one to the next.
      ('relay', TaskStatus.paused),
    ]) {
      await records.storeTaskRecord(TaskRecord(task(id), status, 0.5, 8192));
      addTearDown(() => records.removeTaskRecord(id));
      if (id == 'none' || id == 'relay') continue;
      await records.storeResumeData(
        ResumeData(task(id), '${tmp.path}/$id', 4096, '"one"'),
      );
      addTearDown(() => records.forget(id));
    }

    final tracked = await engine.trackedTransfers();

    // One canceled in its notice while the app was away was well on its way.
    final canceled = next(engine);
    await say('statusUpdate', [
      jsonEncode(task('relay').toJson()),
      TaskStatus.canceled.index,
      null,
      null,
      null,
      null,
      null,
    ]);
    expect((await canceled).state, TransferState.canceled);

    expect(tracked.map((t) => (t.taskId, t.state)), [
      ('half', TransferState.paused),
      ('held', TransferState.paused),
      ('missing', TransferState.paused),
      ('relay', null),
    ], reason: 'what stands still is taken up, and what runs is not');
    expect(await records.retrieveTaskRecord('none'), isNull);
  });

  test('a resume on a new URL right after a pause keeps the bytes', () async {
    final engine = BackgroundTransferEngine();
    addTearDown(engine.dispose);

    final id = await engine.start(request);
    await engine.pause(id);
    await engine.stopped(id);
    expect(
      await engine.resume(id, url: 'http://wax.test/held', maxKbps: 1000),
      isTrue,
    );

    expect(enqueued, hasLength(2));
    final task = jsonDecode(enqueued.last.first! as String) as Map;
    expect(task['url'], 'http://wax.test/held');
    expect(jsonDecode(task['metaData'] as String)['maxKbps'], 1000);
    expect(enqueued.last.skip(2), [
      '/partial',
      4096,
      '"one"',
    ], reason: 'from where it stopped, not from the start');
  });
}
