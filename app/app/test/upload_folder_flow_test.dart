import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/formats.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/uploads/add_to_library.dart';
import 'package:waxdeck/src/uploads/file_picker_port.dart';
import 'package:waxdeck/src/uploads/uploads_controller.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';

/// The folder flow's honesty: what its filter dropped is said rather
/// than silent, and an identify-on upload says it is identifying and
/// offers review.

final _l10n = AppLocalizationsEn();

const _user = WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']);

PickedAudioFile _file(String name) {
  final bytes = Uint8List.fromList(List<int>.filled(8, 7));
  return PickedAudioFile(
    name: name,
    size: bytes.length,
    openRead: ([int? start, int? end]) => Stream.value(
      Uint8List.sublistView(bytes, start ?? 0, end ?? bytes.length),
    ),
  );
}

class _FolderPicker implements FilePickerPort {
  _FolderPicker(this.pick);

  final FolderPick pick;

  @override
  bool get canPickFolders => true;

  @override
  Future<List<PickedAudioFile>> pickAudioFiles({
    String audioLabel = '',
    String anyLabel = '',
    UploadFormatSets formats = const UploadFormatSets(),
  }) async => const [];

  @override
  Future<FolderPick> pickAudioFolder({
    UploadFormatSets formats = const UploadFormatSets(),
  }) async => pick;

  @override
  Future<PickedAudioFile?> pickFile({
    required Set<String> extensions,
    required String label,
    String anyLabel = '',
  }) async => null;
}

/// Answers a file pick with [files] once [picked] completes, as the
/// native sheet answers whenever somebody is done with it.
class _FilesPicker extends _FolderPicker {
  _FilesPicker(this.picked) : super(const FolderPick());

  final Future<List<PickedAudioFile>> picked;

  @override
  Future<List<PickedAudioFile>> pickAudioFiles({
    String audioLabel = '',
    String anyLabel = '',
    UploadFormatSets formats = const UploadFormatSets(),
  }) => picked;
}

/// Answers a folder pick with what [picked] completes with.
class _HeldFolderPicker extends _FolderPicker {
  _HeldFolderPicker(this.picked) : super(const FolderPick());

  final Future<FolderPick> picked;

  @override
  Future<FolderPick> pickAudioFolder({
    UploadFormatSets formats = const UploadFormatSets(),
  }) => picked;
}

class _ThrowingFolderPicker extends _FolderPicker {
  _ThrowingFolderPicker() : super(const FolderPick());

  @override
  Future<FolderPick> pickAudioFolder({
    UploadFormatSets formats = const UploadFormatSets(),
  }) async => throw PlatformException(code: 'no-picker');
}

/// Mounts a button over [container] that runs [open]; leaving the screen
/// takes the button's widget, and its `ref`, away.
Future<void> _mountOpener(
  WidgetTester tester,
  ProviderContainer container,
  Future<void> Function(BuildContext, WidgetRef) open,
) => mountApp(
  tester,
  Consumer(
    builder: (context, ref, _) => Scaffold(
      body: Center(
        child: WaxButton(label: 'Open', onPressed: () => open(context, ref)),
      ),
    ),
  ),
  container: container,
);

/// Mounts a button that runs [open] over a container whose file picker is
/// [picker], taps it and settles. Returns the container.
Future<ProviderContainer> _openPick(
  WidgetTester tester,
  FakeRepository repo,
  FilePickerPort picker,
  Future<void> Function(BuildContext, WidgetRef, FilePickerPort) open,
) async {
  final container = appContainer(
    repo: repo,
    extra: [filePickerProvider.overrideWithValue(picker)],
  );
  await _mountOpener(
    tester,
    container,
    (context, ref) => open(context, ref, picker),
  );
  await tester.tap(find.text('Open'));
  await tester.pumpAndSettle();
  return container;
}

FakeRepository _repo() =>
    FakeRepository()
      ..sessionState = const SessionState(authenticated: true, user: _user);

void main() {
  testWidgets('a folder of Audible files says why nothing uploads', (
    tester,
  ) async {
    final container = await _openPick(
      tester,
      _repo(),
      _FolderPicker(const FolderPick(skippedDrm: 3, skippedUnsupported: 0)),
      pickFolderAndUpload,
    );

    final message = container.read(shellMessagesProvider);
    expect(message?.resolve(_l10n), contains('Audible'));
    expect(message?.resolve(_l10n), contains('DRM'));
    // Nothing survived the filter, so the media-type question never
    // opens over an upload of nothing.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.uploadMediaType),
      findsNothing,
    );
  });

  testWidgets('a pick that itself failed is said, not swallowed', (
    tester,
  ) async {
    // A ROM without a documents picker, or a provider that errored
    // mid-walk: the exception must reach a sentence, or the folder
    // tile just does nothing.
    final container = await _openPick(
      tester,
      _repo(),
      _ThrowingFolderPicker(),
      pickFolderAndUpload,
    );

    expect(
      container.read(shellMessagesProvider)?.resolve(_l10n),
      _l10n.uploadsPickFolderFailed,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.uploadMediaType),
      findsNothing,
    );
  });

  testWidgets('a folder of only non-audio explains the empty pick', (
    tester,
  ) async {
    final container = await _openPick(
      tester,
      _repo(),
      _FolderPicker(const FolderPick(skippedUnsupported: 3)),
      pickFolderAndUpload,
    );

    expect(
      container.read(shellMessagesProvider)?.resolve(_l10n),
      'Skipped 3 unsupported files',
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.uploadMediaType),
      findsNothing,
    );
  });

  testWidgets('expected album cruft is shed without commentary', (
    tester,
  ) async {
    // The cover image and the rip log are left behind by design;
    // announcing them on every folder would teach people to ignore the
    // report that matters.
    final container = await _openPick(
      tester,
      _repo(),
      _FolderPicker(
        FolderPick(files: [_file('a.flac')], skippedUnsupported: 2),
      ),
      pickFolderAndUpload,
    );

    expect(find.bySemanticsIdentifier(SemanticsIds.uploadMediaType), findsOne);
    final raised = <String>[];
    container.listen(shellMessagesProvider, (_, next) {
      if (next != null) raised.add(next.resolve(_l10n));
    });
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.uploadMediaConfirm),
    );
    await tester.pumpAndSettle();
    expect(raised, hasLength(1));
    expect(raised.single, contains('Uploaded 1 file'));
  });

  testWidgets('DRM files are named even when audio uploads beside them', (
    tester,
  ) async {
    final container = await _openPick(
      tester,
      _repo(),
      _FolderPicker(
        FolderPick(
          files: [_file('a.flac')],
          skippedUnsupported: 1,
          skippedDrm: 2,
        ),
      ),
      pickFolderAndUpload,
    );
    // The report holds until the dialog is gone: a toast raised under
    // a modal is hidden from the semantics tree and can expire there.
    expect(container.read(shellMessagesProvider), isNull);

    final raised = <String>[];
    container.listen(shellMessagesProvider, (_, next) {
      if (next != null) raised.add(next.resolve(_l10n));
    });
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.uploadMediaConfirm),
    );
    await tester.pumpAndSettle();
    // Identify first (the messenger queues in order), the DRM report
    // after it; the cover image's skip says nothing.
    expect(raised, hasLength(2));
    expect(raised.first, contains('Uploaded 1 file'));
    expect(raised.last, contains('Skipped 2 Audible files'));
  });

  testWidgets('an Audible file picked beside audio is named after the flow', (
    tester,
  ) async {
    final container = await _openPick(
      tester,
      _repo(),
      _FilesPicker(Future.value([_file('book.aax'), _file('song.mp3')])),
      pickAndUpload,
    );
    // Held until the dialog is gone, as the folder flow holds it.
    expect(find.bySemanticsIdentifier(SemanticsIds.uploadMediaType), findsOne);
    expect(container.read(shellMessagesProvider), isNull);

    final raised = <String>[];
    container.listen(shellMessagesProvider, (_, next) {
      if (next != null) raised.add(next.resolve(_l10n));
    });
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.uploadMediaConfirm),
    );
    await tester.pumpAndSettle();
    expect(raised, hasLength(2));
    expect(raised.first, contains('Uploaded 1 file'));
    expect(raised.last, contains('Skipped 1 Audible file'));
  });

  testWidgets('AppleDouble forks in a multi-pick are neither uploaded nor '
      'counted as DRM', (tester) async {
    final container = await _openPick(
      tester,
      _repo(),
      _FilesPicker(
        Future.value([
          _file('._song.mp3'),
          _file('song.mp3'),
          _file('.DS_Store'),
        ]),
      ),
      pickAndUpload,
    );
    final raised = <String>[];
    container.listen(shellMessagesProvider, (_, next) {
      if (next != null) raised.add(next.resolve(_l10n));
    });
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.uploadMediaConfirm),
    );
    await tester.pumpAndSettle();
    expect(raised, hasLength(1));
    expect(raised.single, contains('Uploaded 1 file'));
  });

  testWidgets('a pick answered after its host left still names what it '
      'dropped', (tester) async {
    final container = appContainer(repo: _repo());
    final picked = Completer<List<PickedAudioFile>>();
    final picker = _FilesPicker(picked.future);
    await _mountOpener(
      tester,
      container,
      (context, ref) => pickAndUpload(context, ref, picker),
    );
    await tester.tap(find.text('Open'));
    await tester.pump();
    // Signed out, or the route replaced, while the native sheet was up.
    await leaveScreen(tester, container);

    picked.complete([_file('book.aax'), _file('song.mp3')]);
    await tester.pumpAndSettle();
    expect(
      container.read(shellMessagesProvider)?.resolve(_l10n),
      contains('Skipped 1 Audible file'),
    );
  });

  testWidgets('a folder pick answered after its host left still names what '
      'it dropped', (tester) async {
    final container = appContainer(repo: _repo());
    final picked = Completer<FolderPick>();
    final picker = _HeldFolderPicker(picked.future);
    await _mountOpener(
      tester,
      container,
      (context, ref) => pickFolderAndUpload(context, ref, picker),
    );
    await tester.tap(find.text('Open'));
    await tester.pump();
    await leaveScreen(tester, container);

    picked.complete(FolderPick(files: [_file('a.flac')], skippedDrm: 2));
    await tester.pumpAndSettle();
    expect(
      container.read(shellMessagesProvider)?.resolve(_l10n),
      contains('Skipped 2 Audible files'),
    );
  });

  testWidgets('a refusal after its host left is still said, and the rest '
      'of the batch still goes', (tester) async {
    final gate = Completer<void>();
    final repo = _repo()
      ..uploadPageQuota = const UploadQuota(bytesInUse: 0, quotaBytes: 4)
      ..createUploadGate = gate
      ..onCreateUpload = (name) {
        if (name == 'a.flac') {
          throw const WaxDeckApiException(
            code: 'quota-exceeded',
            message: 'over quota',
            statusCode: 413,
          );
        }
      };
    final container = appContainer(repo: repo);
    // Loaded, as on the Uploads screen, so the allowance is known.
    await container.read(uploadsProvider.future);
    await _mountOpener(
      tester,
      container,
      (context, ref) =>
          uploadPickedFiles(context, ref, [_file('a.flac'), _file('b.flac')]),
    );
    await tester.tap(find.text('Open'));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.uploadMediaConfirm),
    );
    await tester.pumpAndSettle();
    // Navigated away while the first file was on its way.
    GoRouter.of(tester.element(find.text('Open'))).go(WaxRoute.radio);
    await tester.pumpAndSettle();
    expect(find.text('Open'), findsNothing);
    final raised = <String>[];
    container.listen(shellMessagesProvider, (_, next) {
      if (next != null) raised.add(next.resolve(_l10n));
    });

    gate.complete();
    await tester.pumpAndSettle();

    expect(
      raised.first,
      _l10n.uploadsFileFailed(
        'a.flac',
        _l10n.uploadsFileOverQuota(_l10n.formatBytes(4)),
      ),
    );
    expect(repo.uploadsById.values.map((u) => u.fileName), ['b.flac']);
    expect(repo.completedBatchIds, hasLength(1));
    expect(raised.last, contains('Uploaded 1 file'));
    // The refusal alone: what identifying comes to is the inbox's to say.
    expect(reportedOnBell(container), [raised.first]);
    final row = container.read(notificationsViewProvider).rows.single;
    expect(row.kind, NotificationKind.uploads);
    expect(row.location, WaxRoute.uploads);
  });

  testWidgets('an upload leaves one row, whatever it could not send, and '
      'the next one a row of its own', (tester) async {
    final repo = _repo()
      ..onCreateUpload = (name) {
        if (name.startsWith('good')) return;
        throw const WaxDeckApiException(
          code: 'storage-full',
          message: 'refused',
          statusCode: 507,
        );
      };
    final container = appContainer(repo: repo);
    await container.read(uploadsProvider.future);
    var files = <PickedAudioFile>[
      _file('good.flac'),
      for (var i = 1; i <= 12; i++) _file('bad $i.flac'),
    ];
    await _mountOpener(
      tester,
      container,
      (context, ref) => uploadPickedFiles(context, ref, files),
    );
    final raised = <String>[];
    container.listen(shellMessagesProvider, (_, next) {
      if (next != null) raised.add(next.resolve(_l10n));
    });
    Future<void> upload() async {
      await tester.tap(find.text('Open'));
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.uploadMediaConfirm),
      );
      await tester.pumpAndSettle();
    }

    await upload();
    String failed(int i) =>
        _l10n.uploadsFileFailed('bad $i.flac', _l10n.errorStorageFull);
    final row = container.read(notificationsViewProvider).rows.single;
    expect(row.bellLineOf(_l10n), '12 files were not uploaded');
    expect(row.detailOf(_l10n).split('\n'), [
      '12 files were not uploaded',
      for (var i = 1; i <= 10; i++) failed(i),
      'and 2 more',
    ]);
    expect(raised.take(2), [failed(1), '2 files were not uploaded']);
    expect(raised, contains('12 files were not uploaded'));

    files = [_file('bad 1.flac')];
    await upload();
    expect(
      [
        for (final row in container.read(notificationsViewProvider).rows)
          row.bellLineOf(_l10n),
      ],
      [failed(1), '12 files were not uploaded'],
    );
    expect(reportedOnBell(container).first, failed(1));
  });

  testWidgets('a run carried on past an account change sends the rest of '
      'its files as the account that picked them, never the next one', (
    tester,
  ) async {
    final gate = Completer<void>();
    final ann = _repo()..createUploadGate = gate;
    final ben = _repo();
    // One repository per account, as the app's client hands out a view per
    // account: what the next account's view is asked is what it would send.
    final container = appContainer(
      repo: ann,
      extra: [
        repositoryProvider.overrideWith(
          (ref) => ref.watch(signedInAccountProvider) == 'us-ben' ? ben : ann,
        ),
      ],
    );
    await container.read(uploadsProvider.future);
    await _mountOpener(
      tester,
      container,
      (context, ref) =>
          uploadPickedFiles(context, ref, [_file('a.flac'), _file('b.flac')]),
    );
    await tester.tap(find.text('Open'));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.uploadMediaConfirm),
    );
    await tester.pumpAndSettle();

    // Ben's session takes Ann's place while her first file is opening.
    ann.sessionState = const SessionState(
      authenticated: true,
      user: WaxDeckUser(id: 'us-ben', username: 'ben', roles: ['admin']),
    );
    container.read(authControllerProvider.notifier).refreshSession().ignore();
    await tester.pumpAndSettle();
    expect(container.read(signedInAccountProvider), 'us-ben');
    gate.complete();
    await tester.pumpAndSettle();

    expect(ben.uploadsById, isEmpty);
    expect(ben.putUploadDataCalls, isEmpty);
    expect(ann.uploadsById.values.map((u) => u.fileName), ['a.flac', 'b.flac']);
  });

  testWidgets('a link queued after its host left still says so', (
    tester,
  ) async {
    final gate = Completer<void>();
    final repo = _repo()..createAcquisitionGate = gate;
    final container = appContainer(repo: repo);
    await _mountOpener(
      tester,
      container,
      (context, ref) => acquireFromUrl(context, ref),
    );
    await tester.tap(find.text('Open'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.acquireUrl),
      'https://tube.example/watch?v=one',
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.acquireSubmit));
    // The dialog waits on the check with a spinner, which never settles.
    await tester.pump();
    await leaveScreen(tester, container);

    gate.complete();
    await tester.pumpAndSettle();

    expect(repo.acquisitionCalls, hasLength(1));
    expect(
      container.read(shellMessagesProvider)?.resolve(_l10n),
      _l10n.uploadsAcquireQueued,
    );
  });

  testWidgets('a refused link keeps its error until the text changes', (
    tester,
  ) async {
    final container = appContainer(repo: _repo());
    await _mountOpener(
      tester,
      container,
      (context, ref) => acquireFromUrl(context, ref),
    );
    await tester.tap(find.text('Open'));
    await tester.pumpAndSettle();
    final field = find.bySemanticsIdentifier(SemanticsIds.acquireUrl);
    await tester.enterText(field, 'tube.example/watch?v=x');
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.acquireSubmit));
    await tester.pumpAndSettle();
    expect(find.text(_l10n.uploadsSourceUrlInvalid), findsOne);

    // Back into the field: the caret moves, the text stays as refused.
    tester
        .widget<EditableText>(find.byType(EditableText))
        .controller
        .selection = const TextSelection.collapsed(
      offset: 4,
    );
    await tester.pumpAndSettle();
    expect(find.text(_l10n.uploadsSourceUrlInvalid), findsOne);

    await tester.enterText(field, 'https://tube.example/watch?v=x');
    await tester.pumpAndSettle();
    expect(find.text(_l10n.uploadsSourceUrlInvalid), findsNothing);
  });

  testWidgets(
    'an identify-on upload says it is identifying and offers review',
    (tester) async {
      final repo = _repo();
      final container = await _openPick(
        tester,
        repo,
        _FolderPicker(FolderPick(files: [_file('a.flac'), _file('b.flac')])),
        pickFolderAndUpload,
      );

      // Identification defaults on; confirming the dialog runs the batch.
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.uploadMediaConfirm),
      );
      await tester.pumpAndSettle();

      final message = container.read(shellMessagesProvider);
      expect(message?.resolve(_l10n), contains('Uploaded 2 files'));
      expect(message?.actionLabel, 'Open review');
      expect(message?.actionSemanticsId, SemanticsIds.uploadIdentifyingReview);
      expect(reportedOnBell(container), isEmpty);
    },
  );

  testWidgets('an identify-off upload raises no review message', (
    tester,
  ) async {
    final repo = _repo()..prefs = const Prefs(identifyOptOut: true);
    final container = await _openPick(
      tester,
      repo,
      _FolderPicker(FolderPick(files: [_file('a.flac')])),
      pickFolderAndUpload,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.uploadMediaConfirm),
    );
    await tester.pumpAndSettle();

    // Identify was off by account default: the import is synchronous
    // and the shelves move on their own, so a "waiting in review"
    // message would be a lie.
    expect(container.read(shellMessagesProvider), isNull);
  });
}
