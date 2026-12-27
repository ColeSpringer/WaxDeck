import 'dart:async';
import 'dart:io';

import 'package:flutter_riverpod/misc.dart' show Override;
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/settings/client_settings_providers.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/uploads/share_intake.dart';
import 'package:waxdeck/src/uploads/share_intake_gate.dart';
import 'package:waxdeck/src/uploads/uploads_controller.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';

/// Hands out one queued payload, like MainActivity's share queue.
class FakeShareIntake implements ShareIntakePort {
  FakeShareIntake({this.intake});

  SharedIntake? intake;
  var consumeCalls = 0;

  @override
  Future<SharedIntake?> consumeShared() async {
    consumeCalls++;
    final queued = intake;
    intake = null;
    return queued;
  }
}

Future<void> _mount(
  WidgetTester tester,
  FakeRepository repo,
  FakeShareIntake port, {
  List<Override> extra = const [],
}) => mountApp(
  tester,
  const ShareIntakeGate(child: Scaffold(body: Text('library'))),
  container: appContainer(
    repo: repo,
    extra: [shareIntakeProvider.overrideWithValue(port), ...extra],
  ),
);

void main() {
  testWidgets('a shared URL opens the acquire dialog prefilled', (
    tester,
  ) async {
    final repo = FakeRepository();
    final port = FakeShareIntake(
      intake: const SharedUrlIntake('https://tube.example/watch?v=pony'),
    );
    await _mount(tester, repo, port);
    await tester.pumpAndSettle();

    expect(port.consumeCalls, 1);
    final url = find.bySemanticsIdentifier(SemanticsIds.acquireUrl);
    expect(url, findsOneWidget);
    final field = tester.widget<TextField>(
      find.descendant(of: url, matching: find.byType(TextField)),
    );
    expect(field.controller?.text, 'https://tube.example/watch?v=pony');

    // Submitting rides the normal acquisition path.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.acquireSubmit));
    await tester.pumpAndSettle();
    expect(
      repo.acquisitionCalls.single.url,
      'https://tube.example/watch?v=pony',
    );
  });

  testWidgets('shared audio files stream from disk to the library', (
    tester,
  ) async {
    // Real staged files, as MainActivity leaves them: the upload path
    // reads windows from disk and never holds a file whole. Setup and
    // teardown use the synchronous io calls (async io never completes
    // outside runAsync under the test binding - it hangs the test);
    // the upload flow itself runs under runAsync, where the real
    // event loop turns, with completion polled rather than
    // pump-settled.
    final dir = Directory.systemTemp.createTempSync('share-intake-test');
    addTearDown(() => dir.deleteSync(recursive: true));
    final pony = File('${dir.path}/share-1-pony.flac')
      ..writeAsBytesSync([1, 2, 3]);
    final bree = File('${dir.path}/share-2-bree.flac')
      ..writeAsBytesSync([4, 5]);

    final repo = FakeRepository();
    final port = FakeShareIntake(
      intake: SharedFilesIntake([
        SharedFile(path: pony.path, name: 'pony.flac'),
        SharedFile(path: bree.path, name: 'bree.flac'),
      ]),
    );
    await tester.runAsync(() async {
      await _mount(tester, repo, port);
      for (var waited = 0; waited < 5000; waited += 10) {
        if (repo.uploadsById.length == 2 &&
            repo.uploadsById.values.every((u) => u.state == 'staged')) {
          break;
        }
        await Future<void>.delayed(const Duration(milliseconds: 10));
      }
    });

    final names = repo.uploadsById.values.map((u) => u.fileName).toList();
    expect(names, containsAll(['pony.flac', 'bree.flac']));
    // Each upload ran to completion: bytes in, session sealed.
    for (final upload in repo.uploadsById.values) {
      expect(upload.state, 'staged');
      expect(upload.receivedBytes, upload.sizeBytes);
    }
  });

  /// Shares files named [names] (two bytes each, staged on disk as the
  /// platform side leaves them) and waits for every one to stage.
  Future<void> shareFiles(
    WidgetTester tester,
    FakeRepository repo,
    List<String> names, {
    List<Override> overrides = const [],
  }) async {
    final dir = Directory.systemTemp.createTempSync('share-intake-test');
    addTearDown(() => dir.deleteSync(recursive: true));
    final files = [
      for (final (i, name) in names.indexed)
        SharedFile(
          path: (File(
            '${dir.path}/share-$i-$name',
          )..writeAsBytesSync([i + 1, 2])).path,
          name: name,
        ),
    ];
    final port = FakeShareIntake(intake: SharedFilesIntake(files));
    await tester.runAsync(() async {
      await _mount(tester, repo, port, extra: overrides);
      for (var waited = 0; waited < 5000; waited += 10) {
        if (repo.uploadsById.length == names.length &&
            repo.uploadsById.values.every((u) => u.state == 'staged')) {
          break;
        }
        await Future<void>.delayed(const Duration(milliseconds: 10));
      }
    });
  }

  testWidgets('shared .m4b files upload as an audiobook batch', (tester) async {
    final repo = FakeRepository();
    await shareFiles(tester, repo, ['book-1.m4b', 'book-2.m4b']);

    expect(repo.batchesById.values.single.mediaType, MediaType.audiobook);
    expect(
      repo.uploadsById.values.map((u) => u.mediaType),
      everyElement(MediaType.audiobook),
    );
  });

  testWidgets('one .m4b among other audio makes the share an audiobook, '
      'grouped by auto-detection', (tester) async {
    final repo = FakeRepository();
    await shareFiles(tester, repo, ['book.m4b', 'bonus.flac']);

    final batch = repo.batchesById.values.single;
    expect(batch.mediaType, MediaType.audiobook);
    expect(batch.grouping, UploadGrouping.auto);
  });

  testWidgets('several shared files with no .m4b upload as music without '
      'a prompt', (tester) async {
    final repo = FakeRepository();
    await shareFiles(tester, repo, ['one.flac', 'two.flac', 'three.mp3']);

    expect(
      find.bySemanticsIdentifier(SemanticsIds.uploadMediaType),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.uploadMediaConfirm),
      findsNothing,
    );
    final batch = repo.batchesById.values.single;
    expect(batch.mediaType, MediaType.music);
    expect(batch.grouping, UploadGrouping.auto);
    expect(repo.uploadsById, hasLength(3));
  });

  group('the remembered library follows the shared kind', () {
    const music = UploadTarget(
      pid: 'lb-music',
      name: 'Music',
      mediaTypes: [MediaType.music],
      managed: true,
    );
    const bootlegs = UploadTarget(
      pid: 'lb-bootlegs',
      name: 'Bootlegs',
      mediaTypes: [MediaType.music],
      managed: false,
    );
    const books = UploadTarget(
      pid: 'lb-books',
      name: 'Books',
      mediaTypes: [MediaType.audiobook],
      managed: true,
    );

    Future<FakeRepository> shareWithMemory(
      WidgetTester tester,
      List<String> names,
    ) async {
      final repo = FakeRepository()
        ..uploadTargets.addAll([music, bootlegs, books]);
      final settings = MemoryClientSettingsStore();
      await settings.write(ClientSettingKeys.uploadTarget, bootlegs.pid);
      await shareFiles(
        tester,
        repo,
        names,
        overrides: [clientSettingsStoreProvider.overrideWithValue(settings)],
      );
      return repo;
    }

    testWidgets('a music share is filed where music last went', (tester) async {
      final repo = await shareWithMemory(tester, ['a.flac', 'b.flac']);

      expect(repo.batchesById.values.single.libraryPid, bootlegs.pid);
    });

    testWidgets('an audiobook share does not inherit a music library', (
      tester,
    ) async {
      final repo = await shareWithMemory(tester, ['a.m4b', 'b.m4b']);

      expect(repo.batchesById.values.single.libraryPid, isNull);
    });
  });

  testWidgets('a share whose batch completes after a sign-out finishes '
      'quietly', (tester) async {
    // The gate lives in the signed-in scope, so signing out takes it, and
    // its `ref`, away while the batch is still completing.
    final dir = Directory.systemTemp.createTempSync('share-intake-test');
    addTearDown(() => dir.deleteSync(recursive: true));
    final files = [
      for (final name in ['a.flac', 'b.flac'])
        SharedFile(
          path: (File(
            '${dir.path}/share-$name',
          )..writeAsBytesSync([1, 2])).path,
          name: name,
        ),
    ];
    final gate = Completer<void>();
    final repo = FakeRepository(sessionState: testUploaderSession())
      ..completeUploadBatchGate = gate;
    final port = FakeShareIntake(intake: SharedFilesIntake(files));
    final container = appContainer(
      repo: repo,
      extra: [shareIntakeProvider.overrideWithValue(port)],
    );
    final raised = <ShellMessage>[];
    await tester.runAsync(() async {
      await mountApp(
        tester,
        const ShareIntakeGate(child: Scaffold(body: Text('library'))),
        container: container,
      );
      for (var waited = 0; waited < 5000; waited += 10) {
        if (repo.completeUploadBatchCalls.isNotEmpty) break;
        await Future<void>.delayed(const Duration(milliseconds: 10));
      }
      expect(repo.completeUploadBatchCalls, hasLength(1));
      await container.read(authControllerProvider.notifier).logout();
    });
    await leaveScreen(tester, container);
    container.listen(shellMessagesProvider, (_, next) {
      if (next != null) raised.add(next);
    });
    await tester.runAsync(() async {
      gate.complete();
      await Future<void>.delayed(const Duration(milliseconds: 50));
    });
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(container.read(signedInAccountProvider), isNull);
    expect(repo.completedBatchIds, hasLength(1));
    expect(raised, isEmpty, reason: 'nothing for the next session to hear');
  });

  testWidgets('a share whose account changes before its files go sends '
      'them as the account that shared them, never the next one', (
    tester,
  ) async {
    final dir = Directory.systemTemp.createTempSync('share-intake-test');
    addTearDown(() => dir.deleteSync(recursive: true));
    final files = [
      for (final name in ['a.flac', 'b.flac'])
        SharedFile(
          path: (File(
            '${dir.path}/share-$name',
          )..writeAsBytesSync([1, 2])).path,
          name: name,
        ),
    ];
    final gate = Completer<void>();
    final ann = FakeRepository(sessionState: testUploaderSession())
      ..listUploadsGate = gate;
    final ben = FakeRepository(sessionState: testUploaderSession());
    final port = FakeShareIntake(intake: SharedFilesIntake(files));
    // One repository per account, as the app's client hands out a view per
    // account: what the next account's view is asked is what it would send.
    final container = appContainer(
      repo: ann,
      extra: [
        shareIntakeProvider.overrideWithValue(port),
        repositoryProvider.overrideWith(
          (ref) => ref.watch(signedInAccountProvider) == 'us-ben' ? ben : ann,
        ),
      ],
    );
    await tester.runAsync(() async {
      await mountApp(
        tester,
        const ShareIntakeGate(child: Scaffold(body: Text('library'))),
        container: container,
      );
      for (var waited = 0; waited < 5000; waited += 10) {
        if (ann.batchesById.isNotEmpty) break;
        await Future<void>.delayed(const Duration(milliseconds: 10));
      }
      expect(ann.batchesById, hasLength(1));
      // Ben's session takes Ann's place while her run waits to start.
      ann.sessionState = const SessionState(
        authenticated: true,
        user: WaxDeckUser(
          id: 'us-ben',
          username: 'ben',
          roles: ['user'],
          uploadEnabled: true,
        ),
      );
      await container.read(authControllerProvider.notifier).refreshSession();
      expect(container.read(signedInAccountProvider), 'us-ben');
      gate.complete();
      for (var waited = 0; waited < 5000; waited += 10) {
        if (ann.uploadsById.length == 2 || ben.uploadsById.isNotEmpty) break;
        await Future<void>.delayed(const Duration(milliseconds: 10));
      }
    });
    await tester.pumpAndSettle();

    expect(ben.uploadsById, isEmpty);
    expect(
      ann.uploadsById.values.map((u) => u.fileName),
      unorderedEquals(['a.flac', 'b.flac']),
    );
  });

  testWidgets('a share says once what it could not send, naming each file, '
      'and apart from a batch that would not finish', (tester) async {
    final dir = Directory.systemTemp.createTempSync('share-intake-test');
    addTearDown(() => dir.deleteSync(recursive: true));
    final files = [
      for (final name in ['a.flac', 'b.flac', 'c.flac'])
        SharedFile(
          path: (File('${dir.path}/$name')..writeAsBytesSync([1, 2])).path,
          name: name,
        ),
    ];
    final repo = FakeRepository(sessionState: testUploaderSession())
      ..onCreateUpload = (name) {
        if (name == 'c.flac') return;
        throw WaxDeckApiException(
          code: name == 'a.flac' ? 'storage-full' : 'unsupported-format',
          message: 'refused',
          statusCode: 400,
        );
      };
    final finish = repo.completeUploadBatchGate = Completer<void>();
    final container = appContainer(
      repo: repo,
      extra: [
        shareIntakeProvider.overrideWithValue(
          FakeShareIntake(intake: SharedFilesIntake(files)),
        ),
      ],
    );
    await tester.runAsync(() async {
      await container.read(authControllerProvider.future);
      await mountApp(
        tester,
        const ShareIntakeGate(child: Scaffold(body: Text('library'))),
        container: container,
      );
      for (var waited = 0; waited < 5000; waited += 10) {
        if (repo.completeUploadBatchCalls.isNotEmpty) break;
        await Future<void>.delayed(const Duration(milliseconds: 10));
      }
      finish.completeError(
        const WaxDeckApiException(
          code: 'internal',
          message: 'refused',
          statusCode: 500,
        ),
      );
    });
    await tester.pumpAndSettle();

    final l10n = AppLocalizationsEn();
    expect(reportedOnBell(container), [
      '${l10n.errorInternal}\nc.flac',
      '2 files were not uploaded\n'
          'a.flac: ${l10n.errorStorageFull}\n'
          'b.flac: ${l10n.errorUnsupportedFormat}',
    ]);
  });

  testWidgets('a share names its files where the server opens no batch, and '
      'the file whose copy has gone', (tester) async {
    final dir = Directory.systemTemp.createTempSync('share-intake-test');
    addTearDown(() => dir.deleteSync(recursive: true));
    final here = File('${dir.path}/share-1-here.flac')
      ..writeAsBytesSync([1, 2]);
    final repo = FakeRepository(sessionState: testUploaderSession());
    final port = FakeShareIntake();
    final container = appContainer(
      repo: repo,
      extra: [shareIntakeProvider.overrideWithValue(port)],
    );
    await tester.runAsync(() => container.read(uploadsProvider.future));

    /// Shares the two files, and waits for [told].
    Future<void> share(bool Function() told) => tester.runAsync(() async {
      port.intake = SharedFilesIntake([
        SharedFile(path: '${dir.path}/share-2-gone.flac', name: 'gone.flac'),
        SharedFile(path: here.path, name: 'here.flac'),
      ]);
      tester.binding
        ..handleAppLifecycleStateChanged(AppLifecycleState.inactive)
        ..handleAppLifecycleStateChanged(AppLifecycleState.resumed);
      for (var waited = 0; waited < 5000; waited += 10) {
        if (told()) break;
        await Future<void>.delayed(const Duration(milliseconds: 10));
      }
    });
    await mountApp(
      tester,
      const ShareIntakeGate(child: Scaffold(body: Text('library'))),
      container: container,
    );
    await tester.pumpAndSettle();

    repo.uploadError = const WaxDeckApiException(
      code: 'internal',
      message: 'no',
    );
    await share(() => reportedOnBell(container).isNotEmpty);
    final l10n = AppLocalizationsEn();
    expect(reportedOnBell(container), [
      '${l10n.errorInternal}\ngone.flac\nhere.flac',
    ]);

    repo.uploadError = null;
    await share(
      () => repo.uploadsById.values.any((upload) => upload.state == 'staged'),
    );
    expect(repo.uploadsById.values.single.fileName, 'here.flac');
    expect(reportedOnBell(container), [
      l10n.uploadsFileFailed('gone.flac', l10n.uploadsFileUnreadable),
    ]);
  });

  testWidgets('a shared file over the whole allowance is worded as a '
      'picked one is', (tester) async {
    // Staged on disk for the reason the test above gives; the share
    // and the picker are two ways in, and one refusal reads one way.
    final dir = Directory.systemTemp.createTempSync('share-intake-test');
    addTearDown(() => dir.deleteSync(recursive: true));
    final book = File('${dir.path}/share-1-book.flac')
      ..writeAsBytesSync(List<int>.filled(2048, 1));
    final repo = FakeRepository(sessionState: testUploaderSession())
      ..uploadPageQuota = const UploadQuota(bytesInUse: 0, quotaBytes: 1024)
      ..createUploadRefusal = const WaxDeckApiException(
        code: 'quota-exceeded',
        message:
            'uploads waiting for review may total 1024 bytes, 0 in use; '
            'this one needs 2048 more',
        statusCode: 413,
      );
    final port = FakeShareIntake(
      intake: SharedFilesIntake([
        SharedFile(path: book.path, name: 'book.flac'),
      ]),
    );
    final container = appContainer(
      repo: repo,
      extra: [shareIntakeProvider.overrideWithValue(port)],
    );
    // The allowance as the session list last read it.
    await tester.runAsync(() => container.read(uploadsProvider.future));
    await tester.runAsync(() async {
      await mountApp(
        tester,
        const ShareIntakeGate(child: Scaffold(body: Text('library'))),
        container: container,
      );
      for (var waited = 0; waited < 5000; waited += 10) {
        if (container.read(shellMessagesProvider) != null) break;
        await Future<void>.delayed(const Duration(milliseconds: 10));
      }
    });

    const refused =
        'book.flac: Larger than your whole upload limit of 1 KB, so clearing '
        'Past uploads cannot make room. An administrator can raise the limit.';
    expect(shellMessageText(container.read(shellMessagesProvider)), refused);
    // The share sheet is a gesture made in another app, so what became of
    // it stays on the bell.
    expect(reportedOnBell(container), [refused]);
  });
}
