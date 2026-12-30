import 'dart:async';
import 'dart:typed_data';

import 'package:flutter/rendering.dart' show RenderParagraph;
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/admin/admin_providers.dart';
import 'package:waxdeck/src/admin/backups_screen.dart';
import 'package:waxdeck/src/l10n/formats.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/uploads/audio_drop_area.dart';
import 'package:waxdeck/src/uploads/file_picker_port.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'admin_backups_support.dart';
import 'app_host.dart';
import 'fakes.dart';
import 'wax_finders.dart';
import 'scroll_lane.dart';

WaxSwitch _switch(WidgetTester tester, String library) =>
    tester.widget<WaxSwitch>(
      waxControl<WaxSwitch>(SemanticsIds.backupLibrary(library)),
    );

Future<void> _flip(WidgetTester tester, String library) async {
  await tester.tap(
    find.bySemanticsIdentifier(SemanticsIds.backupLibrary(library)),
  );
  await tester.pump();
}

Future<void> _choose(WidgetTester tester, String id, String option) async {
  await tester.tap(find.bySemanticsIdentifier(id));
  await tester.pumpAndSettle();
  await tester.tap(find.text(option).last);
  await tester.pumpAndSettle();
}

/// The room line as drawn, or null without one.
String? _room(WidgetTester tester) {
  final node = find.bySemanticsIdentifier(SemanticsIds.backupRoom);
  if (node.evaluate().isEmpty) return null;
  return tester.getSemantics(node).label;
}

SettingsWrites _repo({
  List<BackupLibrary>? libraries,
  BackupPlan? plan,
  bool hold = false,
}) {
  final repo = SettingsWrites(hold: hold)
    ..backupComponents = componentsOf(
      libraries ??
          [libraryOf('Music'), libraryOf('Podcasts', media: 'podcast')],
    );
  if (plan != null) {
    repo.adminSettings = repo.adminSettings.copyWith(backupPlan: plan);
  }
  return repo;
}

/// The repository of whoever is signed in, which a test can change.
class _Current extends Notifier<FakeRepository> {
  _Current(this._first);

  final FakeRepository _first;

  @override
  FakeRepository build() => _first;

  void change(FakeRepository next) => state = next;
}

void main() {
  testWidgets('the default plan takes the databases and no library', (
    tester,
  ) async {
    await pumpBackups(tester, _repo());

    expect(find.text('What to back up'), findsOneWidget);
    expect(find.text('Databases'), findsOneWidget);
    expect(find.text('200.0 MB'), findsOneWidget);
    expect(
      infoTipHolding(
        'Always saved, with settings, accounts, playlists, artwork and lyrics.',
      ),
      findsOneWidget,
    );
    expect(find.text('Podcast downloads'), findsOneWidget);
    expect(_switch(tester, 'Music').value, isFalse);
    expect(_switch(tester, 'Podcasts').value, isFalse);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.backupDatabaseCompression),
      findsOneWidget,
    );
    // Nothing chosen: no audio to compress and nothing to leave out.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.backupAudioCompression),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.backupDatabasesOnly),
      findsNothing,
    );
    expect(
      find.text(
        'The encryption key file is never in a backup. '
        'Keep a copy of it elsewhere.',
      ),
      findsOneWidget,
    );
  });

  testWidgets('a switch stores the whole plan', (tester) async {
    final repo = _repo(plan: const BackupPlan(databaseCompression: 'small'));
    await pumpBackups(tester, repo);

    await _flip(tester, 'Podcasts');
    await tester.pumpAndSettle();
    await _flip(tester, 'Music');
    await tester.pumpAndSettle();

    final sent = repo.bodies.last.backupPlan!;
    expect(sent.libraries, ['Music', 'Podcasts']);
    expect(sent.databaseCompression, 'small');
    expect(sent.audioCompression, 'none');
    expect(_switch(tester, 'Music').value, isTrue);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.backupAudioCompression),
      findsOneWidget,
    );
    final tip = infoTipHolding(
      'Past None, only WAV and AIFF are worth the hours.',
    );
    expect(tip, findsOneWidget);
    expect(hasOwnSemanticsNode(tester, tip), isTrue);
  });

  testWidgets('a saved library this server has no more stays, with a row of '
      'its own, until it is turned off', (tester) async {
    final repo = _repo(plan: const BackupPlan(libraries: ['Gone', 'Music']));
    await pumpBackups(tester, repo);

    expect(_switch(tester, 'Gone').value, isTrue);
    expect(
      find.text(
        'This server has no library of that name. '
        'Each backup says so until this is off',
      ),
      findsOneWidget,
    );
    // It needs no room, and leaves nothing uncounted.
    expect(
      _room(tester),
      'Kept in /data/backups. Needs about 8.5 GB, 100.0 GB is free.',
    );

    // Anything else keeps it.
    await _flip(tester, 'Podcasts');
    await tester.pumpAndSettle();
    expect(repo.bodies.last.backupPlan!.libraries, [
      'Music',
      'Podcasts',
      'Gone',
    ]);
    await _choose(tester, SemanticsIds.backupDatabaseCompression, 'Small');
    expect(repo.bodies.last.backupPlan!.libraries, contains('Gone'));

    await _flip(tester, 'Gone');
    await tester.pumpAndSettle();
    expect(repo.bodies.last.backupPlan!.libraries, ['Music', 'Podcasts']);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.backupLibrary('Gone')),
      findsNothing,
    );
  });

  testWidgets('a library added elsewhere stays in the plan, and is read before '
      'it is said to be gone', (tester) async {
    final repo = _repo();
    await pumpBackups(tester, repo);
    final reads = repo.backupComponentReads;

    // Another device adds a library and turns it on there.
    repo.backupComponents = componentsOf([
      libraryOf('Music'),
      libraryOf('New'),
      libraryOf('Podcasts', media: 'podcast'),
    ]);
    repo.adminSettings = repo.adminSettings.copyWith(
      backupPlan: const BackupPlan(libraries: ['New']),
    );
    await _flip(tester, 'Music');
    await tester.pumpAndSettle();

    expect(repo.adminSettings.backupPlan.libraries, ['Music', 'New']);
    expect(repo.backupComponentReads, reads + 1);
    expect(_switch(tester, 'New').value, isTrue);
    expect(find.textContaining('no library of that name'), findsNothing);
    expect(find.text('/srv/new. 1200 files, 8.0 GB'), findsOneWidget);
  });

  testWidgets('a plan of a library that is gone alone can still take the '
      'databases only', (tester) async {
    final repo = _repo(plan: const BackupPlan(libraries: ['Gone']));
    await pumpBackupsStill(tester, repo);

    // No audio to compress, and yet something a backup would report.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.backupAudioCompression),
      findsNothing,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.backupDatabasesOnly),
    );
    await tester.pumpAndSettle();
    expect(repo.createBackupPlans.single!.libraries, isEmpty);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('two quick changes are both kept', (tester) async {
    final repo = _repo(hold: true);
    await pumpBackups(tester, repo);

    await _flip(tester, 'Music');
    await _flip(tester, 'Podcasts');
    // Both show before either write answered.
    expect(_switch(tester, 'Music').value, isTrue);
    expect(_switch(tester, 'Podcasts').value, isTrue);

    repo.release();
    await tester.pumpAndSettle();
    repo.release();
    await tester.pumpAndSettle();

    expect(repo.bodies.last.backupPlan!.libraries, ['Music', 'Podcasts']);
    expect(repo.adminSettings.backupPlan.libraries, ['Music', 'Podcasts']);
    expect(_switch(tester, 'Music').value, isTrue);
    expect(_switch(tester, 'Podcasts').value, isTrue);
  });

  testWidgets('a refused change puts the control back and says so', (
    tester,
  ) async {
    final repo = _repo();
    final container = await pumpBackups(tester, repo);
    repo.adminError = const WaxDeckApiException(
      code: 'forbidden',
      message: 'not an administrator',
      statusCode: 403,
    );

    await _flip(tester, 'Music');
    await tester.pumpAndSettle();

    expect(_switch(tester, 'Music').value, isFalse);
    expect(shellMessageText(container.read(shellMessagesProvider)), isNotEmpty);
  });

  testWidgets('compression is stored, and a value this build does not know '
      'shows as it came and stays', (tester) async {
    final repo = _repo(
      plan: const BackupPlan(
        libraries: ['Music'],
        databaseCompression: 'zstd-9',
      ),
    );
    await pumpBackups(tester, repo);
    expect(find.text('zstd-9'), findsOneWidget);

    await _choose(tester, SemanticsIds.backupAudioCompression, 'Fast');

    final sent = repo.bodies.single.backupPlan!;
    expect(sent.audioCompression, 'fast');
    expect(sent.databaseCompression, 'zstd-9');

    await _choose(tester, SemanticsIds.backupDatabaseCompression, 'Small');
    expect(repo.bodies.last.backupPlan!.databaseCompression, 'small');
  });

  testWidgets('a change is made on the plan the server holds, not the one the '
      'screen read', (tester) async {
    final repo = _repo();
    await pumpBackups(tester, repo);

    // Another device turns Music on while this screen stands open.
    repo.adminSettings = repo.adminSettings.copyWith(
      backupPlan: const BackupPlan(libraries: ['Music']),
    );
    await _choose(tester, SemanticsIds.backupDatabaseCompression, 'Small');

    expect(repo.adminSettings.backupPlan.libraries, ['Music']);
    expect(repo.adminSettings.backupPlan.databaseCompression, 'small');
    expect(_switch(tester, 'Music').value, isTrue);
  });

  testWidgets('opening the screen again reads the plan and the list again', (
    tester,
  ) async {
    final repo = _repo();
    final container = await pumpBackups(tester, repo);
    await leaveScreen(tester, container);
    // Meanwhile another device changes the plan, and the schedule starts a
    // backup.
    repo.adminSettings = repo.adminSettings.copyWith(
      backupPlan: const BackupPlan(libraries: ['Music']),
    );
    repo.backupsById['ba-1'] = backupOf('ba-1', state: 'running');
    tester.platformDispatcher.accessibilityFeaturesTestValue =
        const FakeAccessibilityFeatures(disableAnimations: true);
    addTearDown(tester.platformDispatcher.clearAccessibilityFeaturesTestValue);
    final reads = repo.backupReads;

    await pumpApp(
      tester,
      const BackupsScreen(),
      container: container,
      routed: false,
    );

    expect(_switch(tester, 'Music').value, isTrue);
    expect(repo.backupReads, reads + 1);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.backupCancel('ba-1')),
      findsOneWidget,
    );
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('a read again that failed comes back by itself', (tester) async {
    final repo = _repo();
    final container = await pumpBackups(tester, repo);
    await leaveScreen(tester, container);
    repo.adminSettingsError = const WaxDeckApiException(
      code: 'internal',
      message: 'restarting',
      statusCode: 500,
    );
    await mountApp(
      tester,
      const BackupsScreen(),
      container: container,
      routed: false,
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));
    expect(find.byType(WaxSwitch), findsNothing);

    repo.adminSettingsError = null;
    await tester.pump(const Duration(seconds: 10));
    await tester.pumpAndSettle();

    expect(find.byType(WaxSwitch), findsNWidgets(2));
    expect(find.byType(ErrorState), findsNothing);
    await tester.pumpWidget(const SizedBox());
  });

  test('a late answer stays with the account that asked', () async {
    final first = FakeRepository();
    first.adminSettings = first.adminSettings.copyWith(backupKeepCount: 3);
    final second = FakeRepository();
    second.adminSettings = second.adminSettings.copyWith(backupKeepCount: 7);
    final current = NotifierProvider<_Current, FakeRepository>(
      () => _Current(first),
    );
    final container = appContainer(
      extra: [repositoryProvider.overrideWith((ref) => ref.watch(current))],
    );
    container.listen(adminSettingsProvider, (_, _) {});
    await container.read(adminSettingsProvider.future);

    final held = Completer<void>();
    first.adminSettingsGate = held.future;
    final late = container.read(adminSettingsProvider.notifier).reread();
    container.read(current.notifier).change(second);
    await container.read(adminSettingsProvider.future);
    held.complete();
    await late;

    expect(container.read(adminSettingsProvider).value!.backupKeepCount, 7);
  });

  testWidgets('a first opening reads the list once', (tester) async {
    final repo = _repo();
    await pumpBackups(tester, repo);

    expect(repo.backupReads, 1);
    expect(repo.adminSettingsReads, 1);
  });

  testWidgets('a backup refused because one is running shows that one', (
    tester,
  ) async {
    final repo = _repo();
    await pumpBackupsStill(tester, repo);
    repo.backupsById['ba-1'] = backupOf('ba-1', state: 'running');
    repo.adminError = const WaxDeckApiException(
      code: 'conflict',
      message: 'a backup is running',
      statusCode: 409,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.backupCreate));
    await tester.pumpAndSettle();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.backupCancel('ba-1')),
      findsOneWidget,
    );
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('back up now waits for the plan to be stored', (tester) async {
    final repo = _repo(hold: true);
    await pumpBackupsStill(tester, repo);

    await _flip(tester, 'Music');
    await _flip(tester, 'Podcasts');
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.backupCreate));
    await tester.pump();
    expect(repo.createBackupCalls, 0);
    expect(
      tester
          .widget<WaxButton>(waxControl<WaxButton>(SemanticsIds.backupCreate))
          .busy,
      isTrue,
    );

    repo.release();
    await tester.pumpAndSettle();
    expect(repo.createBackupCalls, 0, reason: 'the second is still out');
    repo.release();
    await tester.pumpAndSettle();
    expect(repo.createBackupCalls, 1);
    expect(repo.adminSettings.backupPlan.libraries, ['Music', 'Podcasts']);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('a refused change stops the backup that waited on it', (
    tester,
  ) async {
    final repo = _repo(hold: true);
    final container = await pumpBackupsStill(tester, repo);

    await _flip(tester, 'Music');
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.backupCreate));
    await tester.pump();
    repo.refuse(
      const WaxDeckApiException(
        code: 'forbidden',
        message: 'not an administrator',
        statusCode: 403,
      ),
    );
    await tester.pumpAndSettle();

    expect(repo.createBackupCalls, 0);
    expect(_switch(tester, 'Music').value, isFalse);
    expect(shellMessageText(container.read(shellMessagesProvider)), isNotEmpty);
    expect(
      tester
          .widget<WaxButton>(waxControl<WaxButton>(SemanticsIds.backupCreate))
          .busy,
      isFalse,
    );
  });

  testWidgets('a stored compression change reads the libraries again', (
    tester,
  ) async {
    final repo = _repo(plan: const BackupPlan(libraries: ['Music']));
    await pumpBackups(tester, repo);
    final reads = repo.backupComponentReads;

    await _flip(tester, 'Podcasts');
    await tester.pumpAndSettle();
    expect(repo.backupComponentReads, reads, reason: 'what counts is the same');

    await _choose(tester, SemanticsIds.backupAudioCompression, 'Small');
    expect(repo.backupComponentReads, reads + 1);
    await _choose(tester, SemanticsIds.backupDatabaseCompression, 'Fast');
    expect(repo.backupComponentReads, reads + 2);
  });

  testWidgets('each library says where it is and how much it holds', (
    tester,
  ) async {
    await pumpBackups(
      tester,
      _repo(
        libraries: [
          libraryOf('Music'),
          libraryOf(
            'Books',
            media: 'audiobook',
            files: null,
            sizeBytes: null,
            needBytes: null,
            measuring: true,
          ),
          libraryOf(
            'Mixed',
            media: 'mixed',
            unchanged: true,
            needBytes: 0,
            archivedAt: DateTime.utc(2026, 7, 1, 12),
          ),
          libraryOf(
            'Nas',
            unreachable: true,
            unreachableReason: 'gone',
            archivedAt: DateTime.utc(2026, 7, 1, 12),
          ),
          libraryOf(
            'New',
            files: null,
            sizeBytes: null,
            needBytes: null,
            unreachable: true,
            unreachableReason: 'gone',
          ),
        ],
      ),
    );

    expect(find.text('/srv/music. 1200 files, 8.0 GB'), findsOneWidget);
    expect(find.text('/srv/books. Counting files...'), findsOneWidget);
    expect(
      find.text('/srv/mixed. 1200 files, 8.0 GB. Unchanged since Jul 1, 2026'),
      findsOneWidget,
    );
    expect(
      find.text(
        '/srv/nas. 1200 files, 8.0 GB. Folder out of reach. '
        'A backup passes it over and keeps its last archive',
      ),
      findsOneWidget,
    );
    // Nothing was ever saved of this one, so there is nothing to keep.
    expect(
      find.text('/srv/new. Folder out of reach. A backup passes it over'),
      findsOneWidget,
    );
    expect(_switch(tester, 'Nas').onChanged, isNotNull);
  });

  testWidgets('libraries are counted again while one is being counted', (
    tester,
  ) async {
    final repo = _repo(
      libraries: [libraryOf('Music', files: null, measuring: true)],
    );
    await pumpBackups(tester, repo);
    final reads = repo.backupComponentReads;

    await tester.pump(const Duration(seconds: 3));
    await tester.pump();
    expect(repo.backupComponentReads, reads + 1);

    repo.backupComponents = componentsOf([libraryOf('Music')]);
    await tester.pump(const Duration(seconds: 3));
    await tester.pumpAndSettle();
    expect(repo.backupComponentReads, reads + 2);
    expect(find.text('/srv/music. 1200 files, 8.0 GB'), findsOneWidget);

    await tester.pump(const Duration(seconds: 9));
    expect(repo.backupComponentReads, reads + 2, reason: 'all counted');
  });

  testWidgets('the libraries are read again when a backup ends', (
    tester,
  ) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf('ba-1', state: 'running');
    await pumpBackupsStill(tester, repo);
    final reads = repo.backupComponentReads;

    await tester.pump(const Duration(seconds: 5));
    await tester.pump();
    expect(repo.backupComponentReads, reads, reason: 'still running');

    repo.backupsById['ba-1'] = backupOf('ba-1');
    await tester.pump(const Duration(seconds: 5));
    await tester.pumpAndSettle();
    expect(repo.backupComponentReads, reads + 1);
  });

  testWidgets('the room line adds the chosen libraries to the databases', (
    tester,
  ) async {
    final repo = _repo(plan: const BackupPlan(libraries: ['Music']));
    await pumpBackups(tester, repo);

    // 512 MB for the databases and 8 GB for Music.
    expect(
      _room(tester),
      'Kept in /data/backups. Needs about 8.5 GB, 100.0 GB is free.',
    );
    await _flip(tester, 'Music');
    await tester.pumpAndSettle();
    expect(
      _room(tester),
      'Kept in /data/backups. Needs about 512.0 MB, 100.0 GB is free.',
    );
  });

  testWidgets('a library still being counted makes it at least', (
    tester,
  ) async {
    await pumpBackups(
      tester,
      _repo(
        libraries: [
          libraryOf('Music'),
          libraryOf(
            'Books',
            files: null,
            sizeBytes: null,
            needBytes: null,
            measuring: true,
          ),
        ],
        plan: const BackupPlan(libraries: ['Music', 'Books']),
      ),
    );

    expect(
      _room(tester),
      'Kept in /data/backups. Needs at least 8.5 GB, 100.0 GB is free.',
    );
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('a backup that does not fit is a warning, and the button stays', (
    tester,
  ) async {
    final repo = _repo(plan: const BackupPlan(libraries: ['Music']))
      ..backupComponents = componentsOf([
        libraryOf('Music'),
      ], freeBytes: 1024 * 1024 * 1024);
    await pumpBackups(tester, repo);

    expect(
      _room(tester),
      'Not enough room in /data/backups. Needs about 8.5 GB, 1.0 GB is free.',
    );
    expect(
      find.byWidgetPredicate(
        (w) => w is WaxIcon && w.glyph == WaxIcons.warning,
      ),
      findsOneWidget,
    );
    expect(
      tester
          .widget<WaxButton>(waxControl<WaxButton>(SemanticsIds.backupCreate))
          .onPressed,
      isNotNull,
    );
  });

  testWidgets('a server that cannot tell the free space names the need alone', (
    tester,
  ) async {
    final repo = _repo()
      ..backupComponents = componentsOf([libraryOf('Music')], freeBytes: null);
    await pumpBackups(tester, repo);

    expect(_room(tester), 'Kept in /data/backups. Needs about 512.0 MB.');
  });

  testWidgets('a backup folder that refuses the server is named', (
    tester,
  ) async {
    final repo = _repo()
      ..backupComponents = componentsOf([], folderWritable: false);
    await pumpBackups(tester, repo);

    expect(
      find.text(
        'The server cannot write to /data/backups. '
        'Check that its drive is connected and mounted, then its owner and '
        'permissions.',
      ),
      findsOneWidget,
    );
  });

  testWidgets('back up now sends no plan, databases only the plan without '
      'libraries', (tester) async {
    final repo = _repo(
      plan: const BackupPlan(
        libraries: ['Music'],
        databaseCompression: 'small',
        audioCompression: 'fast',
      ),
    );
    await pumpBackupsStill(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.backupDatabasesOnly),
    );
    await tester.pumpAndSettle();
    expect(repo.createBackupPlans.single!.libraries, isEmpty);
    expect(repo.createBackupPlans.single!.databaseCompression, 'small');
    expect(repo.createBackupPlans.single!.audioCompression, 'fast');

    repo.backupsById.clear();
    await pumpBackupsStill(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.backupCreate));
    await tester.pumpAndSettle();
    expect(repo.createBackupPlans.last, isNull);
  });

  testWidgets('the card holds at phone width with large text', (tester) async {
    await pumpBackups(
      tester,
      _repo(
        libraries: [
          libraryOf('Music', unchanged: true, archivedAt: DateTime.utc(2026)),
          libraryOf('A library with a rather long name', unreachable: true),
          libraryOf('Podcasts', media: 'podcast'),
        ],
        plan: const BackupPlan(libraries: ['Music']),
      ),
      picker: ZipPicker(null),
      size: const Size(360, 4000),
      textScale: 2,
    );

    expect(tester.takeException(), isNull);
    expect(find.text('What to back up'), findsOneWidget);
  });

  testWidgets('a running backup draws what it is doing', (tester) async {
    final repo = _repo();
    for (final (phase, library, line) in const [
      ('databases', null, 'Saving the databases'),
      ('counting', 'Music', 'Looking through Music'),
    ]) {
      repo.backupsById['ba-1'] = backupOf(
        'ba-1',
        state: 'running',
        parts: const [],
        progress: BackupProgress(phase: phase, library: library),
      );
      await pumpBackupsStill(tester, repo);
      expect(find.text(line), findsOneWidget);
      expect(
        tester.widget<WaxProgressBar>(find.byType(WaxProgressBar)).value,
        isNull,
      );
      await tester.pumpWidget(const SizedBox());
    }

    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      state: 'running',
      parts: [
        databasesPart(),
        audioPart('Music', state: 'pending'),
      ],
      progress: const BackupProgress(
        phase: 'audio',
        library: 'Music',
        filesDone: 120,
        filesTotal: 1200,
        bytesDone: 2 * 1024 * 1024 * 1024,
        bytesTotal: 8 * 1024 * 1024 * 1024,
      ),
    );
    await pumpBackupsStill(tester, repo);
    expect(find.text('Copying Music'), findsOneWidget);
    expect(
      find.text('120 of 1200 files in all, 2.0 GB of 8.0 GB'),
      findsOneWidget,
    );
    expect(
      tester.widget<WaxProgressBar>(find.byType(WaxProgressBar)).value,
      0.25,
    );
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets(
    'a running backup draws under the row text, not under its glyph',
    (tester) async {
      final repo = _repo();
      repo.backupsById['ba-1'] = backupOf(
        'ba-1',
        state: 'running',
        progress: const BackupProgress(phase: 'databases'),
      );
      await pumpBackupsStill(tester, repo);

      final text = tester.getTopLeft(find.text('waxdeck-ba-1.zip')).dx;
      for (final part in [
        find.byType(WaxProgressBar),
        find.text('Saving the databases'),
        waxControl<WaxButton>(SemanticsIds.backupCancel('ba-1')),
      ]) {
        expect(tester.getTopLeft(part).dx, text);
      }
      await tester.pumpWidget(const SizedBox());
    },
  );

  testWidgets('the key note and the room line stand apart', (tester) async {
    await pumpBackups(tester, _repo());

    final note = find.textContaining('The encryption key file is never');
    final room = find.bySemanticsIdentifier(SemanticsIds.backupRoom);
    expect(
      tester.getTopLeft(room).dy - tester.getBottomLeft(note).dy,
      greaterThanOrEqualTo(WaxSpace.s12),
    );
  });

  testWidgets('cancel stops a running backup, and reads so while it winds '
      'down', (tester) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf('ba-1', state: 'running');
    await pumpBackupsStill(tester, repo);
    final cancel = find.bySemanticsIdentifier(
      SemanticsIds.backupCancel('ba-1'),
    );
    expect(
      tester.getSemantics(cancel).label,
      'Cancel the backup waxdeck-ba-1.zip',
    );

    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      state: 'running',
      cancelRequested: true,
    );
    await tester.tap(cancel);
    await tester.pumpAndSettle();
    expect(repo.cancelBackupCalls, ['ba-1']);
    expect(find.text('Canceling...'), findsOneWidget);
    expect(
      tester
          .widget<WaxButton>(
            waxControl<WaxButton>(SemanticsIds.backupCancel('ba-1')),
          )
          .onPressed,
      isNull,
    );
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('a finished backup says what it holds and what it lacks', (
    tester,
  ) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [
        databasesPart(),
        audioPart('Music'),
        audioPart(
          'Podcasts',
          state: 'unchanged',
          writtenAt: DateTime.utc(2026, 7, 1, 12),
        ),
        audioPart('A', state: 'skipped', reason: 'unreachable'),
        audioPart('B', state: 'skipped', reason: 'empty'),
        audioPart(
          'C',
          state: 'skipped',
          reason: 'no-room',
          needBytes: 8 * 1024 * 1024,
          freeBytes: 1024 * 1024,
        ),
        audioPart('D', state: 'canceled'),
        audioPart('E', state: 'removed'),
        audioPart('F', state: 'missing'),
        audioPart('G', state: 'failed', error: 'disk went away'),
        audioPart('H', state: 'skipped', reason: 'no-library'),
        audioPart('I', state: 'skipped', reason: 'no-files'),
      ],
    );
    await pumpBackups(tester, repo);
    final row = find.byKey(const ValueKey('backup-row-ba-1'));
    String text() => tester
        .widgetList<Text>(find.descendant(of: row, matching: find.byType(Text)))
        .map((t) => t.data)
        .join('\n');

    expect(
      text(),
      contains(
        'manual, '
        '${AppLocalizationsEn().formatStamp(DateTime.utc(2026, 7, 18, 12))}',
      ),
    );
    expect(text(), isNot(contains('done')));
    for (final clause in const [
      'Databases 3.0 MB',
      'Music 8.0 MB',
      'Podcast downloads 8.0 MB, unchanged since Jul 1, 2026',
      'A: folder out of reach',
      'B: folder empty',
      'C: no room, it needed 8.0 MB with 1.0 MB free',
      'D: not reached',
      'E: archive removed',
      'F: archive missing from the backup folder',
      'G: disk went away',
      'H: no library of that name here any more',
      'I: nothing in it',
    ]) {
      expect(text(), contains(clause));
    }
    expect(
      find.descendant(
        of: row,
        matching: find.byWidgetPredicate(
          (w) => w is WaxIcon && w.glyph == WaxIcons.warning,
        ),
      ),
      findsOneWidget,
    );
  });

  testWidgets('a backup with files it could not read is a warning, and names '
      'three of them', (tester) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      error: 'the disk went away',
      parts: [
        databasesPart(),
        audioPart(
          'Music',
          unreadFiles: 20,
          unread: const ['a.mp3', 'Private/', 'c.mp3', 'd.mp3', 'e.mp3'],
        ),
      ],
    );
    await pumpBackups(tester, repo);
    final row = find.byKey(const ValueKey('backup-row-ba-1'));

    final drawn = tester
        .widgetList<Text>(find.descendant(of: row, matching: find.byType(Text)))
        .map((t) => t.data)
        .join('\n');
    expect(
      drawn,
      contains(
        '20 files or folders in Music could not be read: '
        'a.mp3, Private/, c.mp3 and 17 more',
      ),
    );
    expect(drawn, isNot(contains('d.mp3')));
    expect(
      drawn.indexOf('the disk went away'),
      lessThan(drawn.indexOf('could not be read')),
    );
    expect(
      find.descendant(
        of: row,
        matching: find.byWidgetPredicate(
          (w) => w is WaxIcon && w.glyph == WaxIcons.warning,
        ),
      ),
      findsOneWidget,
    );
  });

  testWidgets('a canceled part is one a person canceled only where the backup '
      'was', (tester) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      state: 'canceled',
      parts: [
        databasesPart(),
        audioPart('Music', state: 'canceled'),
      ],
    );
    repo.backupsById['ba-2'] = backupOf(
      'ba-2',
      state: 'failed',
      parts: [
        databasesPart(),
        audioPart('Books', state: 'canceled'),
      ],
    );
    await pumpBackups(tester, repo);

    expect(find.textContaining('Music: canceled'), findsOneWidget);
    expect(find.textContaining('Books: not reached'), findsOneWidget);
  });

  testWidgets('an imported library archive points at Restore files, the '
      'databases at a staged restore', (tester) async {
    for (final (parts, said) in [
      (
        [audioPart('Music')],
        'music.zip imported. Restore files from its menu.',
      ),
      ([databasesPart()], 'music.zip imported. Stage its restore.'),
    ]) {
      final repo = _repo()..importedParts = parts;
      final bytes = Uint8List.fromList(List.filled(8, 7));
      final container = await pumpBackups(
        tester,
        repo,
        picker: ZipPicker(
          PickedAudioFile(
            name: 'music.zip',
            size: bytes.length,
            openRead: ([int? start, int? end]) => Stream.value(bytes),
          ),
        ),
      );
      await tester.tap(find.byKey(const Key(SemanticsIds.backupImport)));
      await tester.pumpAndSettle();
      expect(shellMessageText(container.read(shellMessagesProvider)), said);
      await tester.pumpWidget(const SizedBox());
    }
  });

  testWidgets('a library that lost files says how many, and whether the older '
      'archive is kept for them', (tester) async {
    final repo = _repo();
    final older = DateTime.utc(2026, 3, 3, 12);
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [
        databasesPart(),
        audioPart(
          'Music',
          reason: 'shrunk',
          lostFiles: 240,
          olderAt: older,
          olderKept: true,
        ),
        audioPart(
          'Books',
          state: 'unchanged',
          reason: 'shrunk',
          lostFiles: 1,
          olderAt: older,
          olderKept: true,
          writtenAt: DateTime.utc(2026, 7, 1, 12),
        ),
        audioPart('Mixed', reason: 'shrunk', lostFiles: 3, olderAt: older),
      ],
    );
    await pumpBackups(tester, repo);
    final row = find.byKey(const ValueKey('backup-row-ba-1'));
    Finder says(String clause) =>
        find.descendant(of: row, matching: find.textContaining(clause));

    expect(
      says(
        'Music 8.0 MB, lacks 240 files its archive of Mar 3, 2026 holds, '
        'which is kept for them. Restore the files from it, or delete it if '
        'they were removed or renamed on purpose',
      ),
      findsOneWidget,
    );
    expect(
      says(
        'Books 8.0 MB, unchanged since Jul 1, 2026, lacks 1 file its archive '
        'of Mar 3, 2026 holds, which is kept for it. Restore the file from '
        'it, or delete it if it was removed or renamed on purpose',
      ),
      findsOneWidget,
    );
    // Said once, for somebody who keeps several copies anyway.
    final drawn = tester
        .widgetList<Text>(find.descendant(of: row, matching: find.byType(Text)))
        .map((t) => t.data)
        .join('\n');
    expect(
      drawn,
      contains('Mixed 8.0 MB, lacks 3 files its archive of Mar 3, 2026 holds'),
    );
    expect('which is kept'.allMatches(drawn), hasLength(2));
    // It has archives, and is still short of something.
    expect(
      find.descendant(
        of: row,
        matching: find.byWidgetPredicate(
          (w) => w is WaxIcon && w.glyph == WaxIcons.warning,
        ),
      ),
      findsOneWidget,
    );
  });

  testWidgets('both deletes say what nobody can tell of a damaged archive', (
    tester,
  ) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [databasesPart(), audioPart('Music', damaged: true)],
    );
    await pumpBackups(tester, repo);
    for (final item in ['Delete...', 'Delete archive of Music...']) {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text(item));
      await tester.pumpAndSettle();
      expect(
        find.text(
          'The archive of Music could not be read, so nothing tells whether '
          'it holds files the newer one lacks.',
        ),
        findsOneWidget,
        reason: item,
      );
      await tester.tap(find.text('Cancel'));
      await tester.pumpAndSettle();
    }
  });

  testWidgets('one shortfall is told in full on the newest backup alone', (
    tester,
  ) async {
    final repo = _repo();
    for (var i = 0; i < 5; i++) {
      repo.backupsById['ba-$i'] = backupOf(
        'ba-$i',
        trigger: 'scheduled',
        parts: [
          databasesPart(fileName: 'waxdeck-ba-$i.zip'),
          audioPart(
            'Music',
            state: i == 0 ? 'done' : 'unchanged',
            fileName: 'one.zip',
            reason: 'shrunk',
            lostFiles: 240,
            olderAt: DateTime.utc(2026, 3, 3, 12),
            olderKept: true,
            olderDamaged: 1,
            unreadFiles: 2,
            unread: const ['a.mp3', 'b.mp3'],
          ),
        ],
      );
    }
    await pumpBackups(tester, repo);

    // The newest is listed first: the last one in.
    Finder row(int i) => find.byKey(ValueKey('backup-row-ba-$i'));
    Finder says(int i, String clause) =>
        find.descendant(of: row(i), matching: find.textContaining(clause));
    expect(says(4, 'lacks 240 files its archive of'), findsOneWidget);
    expect(says(4, 'could not be read'), findsOneWidget);
    for (var i = 0; i < 4; i++) {
      expect(says(i, 'Music 8.0 MB'), findsOneWidget);
      expect(says(i, 'lacks files'), findsOneWidget, reason: '$i');
      expect(says(i, 'lacks 240'), findsNothing, reason: '$i');
      expect(says(i, 'Restore the files'), findsNothing, reason: '$i');
      expect(says(i, 'could not be read'), findsNothing, reason: '$i');
      // Still no good backup.
      expect(
        find.descendant(
          of: row(i),
          matching: find.byWidgetPredicate(
            (w) => w is WaxIcon && w.glyph == WaxIcons.warning,
          ),
        ),
        findsOneWidget,
      );
    }
  });

  testWidgets('the newest backup stands under the buttons, the one being made '
      'or else the last, and the others below Retention', (tester) async {
    for (final state in ['done', 'running']) {
      final repo = _repo();
      repo.backupsById['ba-1'] = backupOf('ba-1');
      repo.backupsById['ba-2'] = backupOf('ba-2');
      repo.backupsById['ba-3'] = backupOf('ba-3', state: state);
      await pumpBackupsStill(tester, repo);

      double top(Finder what) => tester.getTopLeft(what).dy;
      double row(int i) => top(find.byKey(ValueKey('backup-row-ba-$i')));
      expect(
        row(3),
        inInclusiveRange(
          top(find.bySemanticsIdentifier(SemanticsIds.backupCreate)),
          top(find.text('Retention')),
        ),
        reason: state,
      );
      expect(row(2), greaterThan(top(find.text('Earlier backups'))));
      expect(row(1), greaterThan(row(2)));
      await tester.pumpWidget(const SizedBox());
    }
  });

  testWidgets('with one backup there is no list of earlier ones', (
    tester,
  ) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf('ba-1');
    await pumpBackups(tester, repo);

    expect(find.byKey(const ValueKey('backup-row-ba-1')), findsOneWidget);
    expect(find.text('Earlier backups'), findsNothing);
  });

  testWidgets('the copies field says how far copies reach', (tester) async {
    await pumpBackups(tester, _repo());

    expect(
      tester
          .widget<WaxTextField>(
            waxControl<WaxTextField>(SemanticsIds.backupAudioKeepCount),
          )
          .helperText,
      'With nightly backups, 7 copies reach a week back. 0 keeps all',
    );
  });

  testWidgets('an archive too big to upload is refused before a byte is sent, '
      'picked or dropped', (tester) async {
    final file = PickedAudioFile(
      name: 'waxdeck-backup-20261201.audio-music.zip',
      size: 300 * 1024 * 1024 * 1024,
      openRead: ([int? start, int? end]) => Stream.value(Uint8List(8)),
    );
    const words =
        'waxdeck-backup-20261201.audio-music.zip is over 16.0 GB, the most '
        "that can be uploaded. Copy it into the server's backup folder "
        '(/data/backups, or what Docker mounts there)';
    final repo = _repo();
    final container = await pumpBackups(tester, repo, picker: ZipPicker(file));

    await tester.tap(find.byKey(const Key(SemanticsIds.backupImport)));
    await tester.pumpAndSettle();
    expect(shellMessageText(container.read(shellMessagesProvider)), words);
    expect(repo.importBackupByteCounts, isEmpty);

    await tester.widget<AudioDropArea>(find.byType(AudioDropArea)).onDropped([
      file,
    ]);
    await tester.pumpAndSettle();
    expect(shellMessageText(container.read(shellMessagesProvider)), words);
    expect(repo.importBackupByteCounts, isEmpty);
  });

  testWidgets('no room on the backup disk for a file of that size is said', (
    tester,
  ) async {
    for (final (locale, words) in const [
      (
        Locale('en'),
        'Music: the backup disk takes no file this big (FAT32 stops at 4 GB)',
      ),
      (
        Locale('es'),
        'Music: el disco de las copias no admite un archivo tan grande (FAT32 '
            'se queda en 4 GB)',
      ),
    ]) {
      final repo = _repo();
      repo.backupsById['ba-1'] = backupOf(
        'ba-1',
        parts: [
          databasesPart(),
          audioPart(
            'Music',
            state: 'skipped',
            reason: 'too-big',
            error: 'file too large; format it otherwise',
          ),
        ],
      );
      tester.view.physicalSize = const Size(1200, 4000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await pumpApp(
        tester,
        const BackupsScreen(),
        container: appContainer(repo: repo),
        routed: false,
        locale: locale,
      );

      expect(find.textContaining(words), findsOneWidget);
      await tester.pumpWidget(const SizedBox());
    }
  });

  testWidgets('files that could not be read and are in a kept older archive '
      'are said so', (tester) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [
        databasesPart(),
        audioPart(
          'Music',
          unreadFiles: 2,
          unread: const ['a.mp3', 'b.mp3'],
          olderAt: DateTime.utc(2026, 3, 3, 12),
          olderKept: true,
        ),
      ],
    );
    await pumpBackups(tester, repo);

    expect(
      find.textContaining(
        '2 files or folders in Music could not be read: a.mp3, b.mp3. '
        'Some of them are in its archive of Mar 3, 2026, which is kept for '
        'them',
      ),
      findsOneWidget,
    );
    // They are still on the disk, where a restore leaves them alone.
    expect(find.textContaining('Restore the files'), findsNothing);
  });

  testWidgets('several older archives kept for a library are told together', (
    tester,
  ) async {
    final repo = _repo();
    final older = DateTime.utc(2026, 3, 3, 12);
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [
        databasesPart(),
        audioPart(
          'Music',
          reason: 'shrunk',
          lostFiles: 240,
          olderAt: older,
          olderKept: true,
          olderArchives: 6,
          olderBytes: 18 * 1024 * 1024 * 1024,
        ),
        audioPart(
          'Books',
          unreadFiles: 1,
          unread: const ['a.m4b'],
          olderAt: older,
          olderKept: true,
          olderArchives: 2,
          olderBytes: 5 * 1024 * 1024 * 1024,
        ),
      ],
    );
    await pumpBackups(tester, repo);

    expect(
      find.textContaining(
        'Music 8.0 MB, lacks 240 files that 6 older archives hold, 18.0 GB, '
        'the oldest of Mar 3, 2026. They are kept for them. Restore the files '
        'from them, or delete those '
        'whose files were removed or renamed on purpose',
      ),
      findsOneWidget,
    );
    expect(
      find.textContaining(
        'Some of them are in 2 older archives, 5.0 GB, the oldest of '
        'Mar 3, 2026, which are kept for them',
      ),
      findsOneWidget,
    );
  });

  testWidgets('an older archive that could not be read is said to be kept, '
      'and warns on its own backup', (tester) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [
        databasesPart(),
        audioPart('Music', olderDamaged: 1),
        audioPart('Books', olderDamaged: 3),
      ],
    );
    repo.backupsById['ba-0'] = backupOf(
      'ba-0',
      parts: [
        databasesPart(fileName: 'waxdeck-ba-0.zip'),
        audioPart('Music', fileName: 'broken.zip', damaged: true),
      ],
    );
    await pumpBackups(tester, repo);

    expect(
      find.textContaining(
        'An older archive of Music could not be read, so nothing tells whether '
        'it holds files the newer one lacks. It is kept until you delete it',
      ),
      findsOneWidget,
    );
    expect(
      find.textContaining(
        '3 older archives of Books could not be read, so nothing tells whether '
        'they hold files the newer one lacks. They are kept until you delete '
        'them',
      ),
      findsOneWidget,
    );
    final warning = find.byWidgetPredicate(
      (w) => w is WaxIcon && w.glyph == WaxIcons.warning,
    );
    expect(
      find.descendant(
        of: find.byKey(const ValueKey('backup-row-ba-1')),
        matching: warning,
      ),
      findsNothing,
    );
    final broken = find.byKey(const ValueKey('backup-row-ba-0'));
    expect(
      find.descendant(
        of: broken,
        matching: find.textContaining('Music 8.0 MB, could not be read'),
      ),
      findsOneWidget,
    );
    expect(find.descendant(of: broken, matching: warning), findsOneWidget);
  });

  testWidgets('an archive that alone holds lost files says so, and both '
      'deletes warn of it', (tester) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [
        databasesPart(),
        audioPart('Music', fileName: 'old.zip', holdsLost: true),
      ],
    );
    await pumpBackups(tester, repo);
    final row = find.byKey(const ValueKey('backup-row-ba-1'));
    expect(
      find.descendant(
        of: row,
        matching: find.textContaining(
          'Music 8.0 MB, holds files the newer archive lacks',
        ),
      ),
      findsOneWidget,
    );
    // Why it is still there, and nothing it is short of.
    expect(
      find.descendant(
        of: row,
        matching: find.byWidgetPredicate(
          (w) => w is WaxIcon && w.glyph == WaxIcons.warning,
        ),
      ),
      findsNothing,
    );

    Future<void> open(String item) async {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text(item));
      await tester.pumpAndSettle();
    }

    const lost =
        'The archive of Music holds files the newer one lacks. They are lost '
        'with it.';
    for (final item in ['Delete...', 'Delete archive of Music...']) {
      await open(item);
      expect(find.text(lost), findsOneWidget, reason: item);
      await tester.tap(find.text('Cancel'));
      await tester.pumpAndSettle();
    }

    // Held by another backup too, it stays when this one goes.
    repo.backupsById['ba-2'] = backupOf(
      'ba-2',
      parts: [
        databasesPart(fileName: 'waxdeck-ba-2.zip'),
        audioPart(
          'Music',
          state: 'unchanged',
          fileName: 'old.zip',
          holdsLost: true,
        ),
      ],
    );
    await tester.pumpWidget(const SizedBox());
    await pumpBackups(tester, repo);
    await open('Delete...');
    expect(find.text(lost), findsNothing);
    expect(
      find.text('Another backup still uses these, so they stay: Music.'),
      findsOneWidget,
    );
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    await open('Delete archive of Music...');
    expect(find.text(lost), findsOneWidget);
  });

  testWidgets('a part without an archive says that, and nothing of what its '
      'archive lacked', (tester) async {
    final repo = _repo();
    final older = DateTime.utc(2026, 3, 3, 12);
    BackupPart gone(String library, String state) => audioPart(
      library,
      state: state,
      reason: 'shrunk',
      lostFiles: 240,
      olderAt: older,
      olderKept: true,
      unreadFiles: 2,
      unread: const ['a.mp3', 'b.mp3'],
    );
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [databasesPart(), gone('Books', 'removed')],
    );
    repo.backupsById['ba-2'] = backupOf(
      'ba-2',
      parts: [databasesPart(), gone('Music', 'missing')],
    );
    await pumpBackups(tester, repo);

    expect(find.textContaining('Books: archive removed'), findsOneWidget);
    expect(
      find.textContaining('Music: archive missing from the backup folder'),
      findsOneWidget,
    );
    expect(find.textContaining('could not be read'), findsNothing);
    expect(find.textContaining('kept for them'), findsNothing);
    // Retention took the one, which is no warning. The other is gone.
    Finder warning(String id) => find.descendant(
      of: find.byKey(ValueKey('backup-row-$id')),
      matching: find.byWidgetPredicate(
        (w) => w is WaxIcon && w.glyph == WaxIcons.warning,
      ),
    );
    expect(warning('ba-1'), findsNothing);
    expect(warning('ba-2'), findsOneWidget);
  });

  testWidgets('a row with a lot to say says all of it', (tester) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [
        databasesPart(),
        for (final library in ['Music', 'Books', 'Mixed', 'Old'])
          audioPart(
            library,
            reason: 'shrunk',
            lostFiles: 240,
            olderAt: DateTime.utc(2026, 3, 3, 12),
            olderKept: true,
            unreadFiles: 20,
            unread: const ['a/long/name.flac', 'b.flac', 'c.flac'],
          ),
      ],
    );
    await pumpBackups(tester, repo, size: const Size(360, 12000), textScale: 2);

    final said = tester.renderObject<RenderParagraph>(
      find.textContaining('Databases 3.0 MB'),
    );
    expect(said.didExceedMaxLines, isFalse);
    expect(said.size.height, greaterThan(20 * 20));
  });

  testWidgets('no room without figures is said in this app words', (
    tester,
  ) async {
    for (final (locale, words) in const [
      (Locale('en'), 'Music: no room for it where backups are kept'),
      (
        Locale('es'),
        'Music: no había sitio donde se guardan las copias de seguridad',
      ),
    ]) {
      final repo = _repo();
      repo.backupsById['ba-1'] = backupOf(
        'ba-1',
        parts: [
          databasesPart(),
          audioPart(
            'Music',
            state: 'skipped',
            reason: 'no-room',
            error: 'disk quota exceeded',
          ),
        ],
      );
      tester.view.physicalSize = const Size(1200, 4000);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await pumpApp(
        tester,
        const BackupsScreen(),
        container: appContainer(repo: repo),
        routed: false,
        locale: locale,
      );

      expect(find.textContaining(words), findsOneWidget);
      expect(find.textContaining('disk quota exceeded'), findsNothing);
      await tester.pumpWidget(const SizedBox());
    }
  });

  testWidgets('two backups of one day are told apart by their time', (
    tester,
  ) async {
    final repo = _repo();
    for (final (id, hour) in const [('ba-1', 9), ('ba-2', 15)]) {
      repo.backupsById[id] = Backup(
        id: id,
        state: 'done',
        trigger: 'manual',
        fileName: 'waxdeck-$id.zip',
        createdAt: DateTime(2026, 7, 18, hour, 4),
        parts: [databasesPart()],
      );
    }
    await pumpBackups(tester, repo);

    for (final (id, time) in const [('ba-1', '9:04'), ('ba-2', '3:04')]) {
      expect(
        find.descendant(
          of: find.byKey(ValueKey('backup-row-$id')),
          matching: find.textContaining('manual, Jul 18, 2026 $time'),
        ),
        findsOneWidget,
      );
    }
  });

  testWidgets('a failed backup gives its cause and keeps what landed', (
    tester,
  ) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      state: 'failed',
      error: 'no space left on device',
      parts: [
        databasesPart(),
        audioPart('Music', state: 'failed'),
      ],
    );
    await pumpBackups(tester, repo);

    expect(find.textContaining('failed, manual'), findsOneWidget);
    expect(find.textContaining('no space left on device'), findsOneWidget);
    expect(find.textContaining('Databases 3.0 MB'), findsOneWidget);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
    );
    await tester.pumpAndSettle();
    expect(find.text('Download'), findsOneWidget);
  });

  testWidgets('the menu goes by part, and a download names its library', (
    tester,
  ) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [databasesPart(), audioPart('Music'), audioPart('Podcasts')],
    );
    final opener = RecordingOpener();
    await pumpBackups(tester, repo, opener: opener);

    Future<void> open() async {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
      );
      await tester.pumpAndSettle();
    }

    await open();
    for (final label in const [
      'Download databases',
      'Download Music',
      'Download Podcast downloads',
      'Restore databases...',
      'Restore files...',
      'Delete archive of Music...',
      'Delete archive of Podcast downloads...',
      'Delete...',
    ]) {
      expect(find.text(label), findsOneWidget, reason: label);
    }
    await tester.tap(
      find.bySemanticsIdentifier(
        SemanticsIds.backupMenuAction('download-Music', 'ba-1'),
      ),
    );
    await tester.pumpAndSettle();
    await open();
    await tester.tap(find.text('Download databases'));
    await tester.pumpAndSettle();
    expect(opener.opened, [
      '/api/v1/admin/backups/ba-1/archive?library=Music',
      '/api/v1/admin/backups/ba-1/archive',
    ]);
  });

  testWidgets('a backup of the databases alone keeps three plain items, and a '
      'running one none to delete', (tester) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf('ba-1');
    await pumpBackups(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
    );
    await tester.pumpAndSettle();
    for (final label in const ['Download', 'Stage restore...', 'Delete...']) {
      expect(find.text(label), findsOneWidget, reason: label);
    }
    expect(find.text('Restore files...'), findsNothing);
    await tester.tapAt(Offset.zero);
    await tester.pumpAndSettle();
    await tester.pumpWidget(const SizedBox());

    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      state: 'running',
      parts: [
        databasesPart(),
        audioPart('Music', state: 'pending'),
      ],
    );
    await pumpBackupsStill(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
    );
    await tester.pumpAndSettle();
    expect(find.text('Download'), findsOneWidget);
    expect(find.text('Delete...'), findsNothing);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('a library archive two backups share is said to stay, and '
      'deleting it says who loses it', (tester) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [
        databasesPart(),
        audioPart('Music', fileName: 'm.zip'),
      ],
    );
    repo.backupsById['ba-2'] = backupOf(
      'ba-2',
      parts: [
        databasesPart(fileName: 'waxdeck-ba-2.zip'),
        audioPart('Music', state: 'unchanged', fileName: 'm.zip'),
      ],
    );
    await pumpBackups(tester, repo);
    Future<void> open(String item) async {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text(item));
      await tester.pumpAndSettle();
    }

    await open('Delete...');
    expect(
      find.text('Another backup still uses these, so they stay: Music.'),
      findsOneWidget,
    );
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();

    await open('Delete archive of Music...');
    expect(find.text('Delete the archive of Music?'), findsOneWidget);
    expect(
      find.text('2 backups use it, and all of them lose it. Frees 8.0 MB.'),
      findsOneWidget,
    );
    await tester.tap(find.byKey(const Key('backup-delete-confirm')));
    await tester.pumpAndSettle();
    expect(repo.deleteBackupCalls, ['ba-1']);
    expect(repo.deleteBackupLibraries, ['Music']);
  });

  testWidgets('deleting a backup says which library archives go with it', (
    tester,
  ) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [
        databasesPart(),
        audioPart('Music', fileName: 'm.zip'),
        audioPart('Books', sizeBytes: 300 * 1024 * 1024 * 1024),
        audioPart('Podcasts'),
        audioPart('Gone', state: 'removed'),
      ],
    );
    repo.backupsById['ba-2'] = backupOf(
      'ba-2',
      parts: [
        databasesPart(fileName: 'waxdeck-ba-2.zip'),
        audioPart('Music', state: 'unchanged', fileName: 'm.zip'),
      ],
    );
    await pumpBackups(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('Delete...'));
    await tester.pumpAndSettle();

    expect(
      find.text(
        'Its archives go too: Books 300.0 GB, Podcast downloads 8.0 MB.',
      ),
      findsOneWidget,
    );
    expect(
      find.text('Another backup still uses these, so they stay: Music.'),
      findsOneWidget,
    );
  });

  testWidgets('no switch is drawn until the plan is there', (tester) async {
    final repo = _repo();
    final settings = Completer<void>();
    repo.adminSettingsGate = settings.future;
    tester.view.physicalSize = const Size(1200, 4000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await mountApp(
      tester,
      const BackupsScreen(),
      container: appContainer(repo: repo),
      routed: false,
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 100));

    expect(find.text('Databases'), findsOneWidget);
    expect(find.byType(WaxSwitch), findsNothing);

    settings.complete();
    await tester.pumpAndSettle();
    expect(find.byType(WaxSwitch), findsNWidgets(2));
  });

  testWidgets('a plan that could not be read says so where the switches would '
      'be, and a backup can still be started', (tester) async {
    final repo = _repo()
      ..adminSettingsError = const WaxDeckApiException(
        code: 'forbidden',
        message: 'no',
        statusCode: 403,
      );
    await pumpBackupsStill(tester, repo);

    expect(find.byType(WaxSwitch), findsNothing);
    final retry = find.bySemanticsIdentifier(SemanticsIds.backupPlanRetry);
    expect(retry, findsOneWidget);
    expect(
      tester.getTopLeft(retry).dy,
      lessThan(
        tester
            .getTopLeft(find.bySemanticsIdentifier(SemanticsIds.backupCreate))
            .dy,
      ),
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.backupCreate));
    await tester.pumpAndSettle();
    expect(repo.createBackupCalls, 1);

    repo.adminSettingsError = null;
    await tester.tap(retry);
    await tester.pumpAndSettle();
    expect(find.byType(WaxSwitch), findsNWidgets(2));
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('retention keeps two numbers for each kind of archive', (
    tester,
  ) async {
    const gb = 1024 * 1024 * 1024;
    final repo = _repo();
    repo.adminSettings = repo.adminSettings.copyWith(
      backupAudioKeepCount: 1,
      // Half again over a whole gigabyte: set through the API.
      backupAudioKeepBytes: gb + gb ~/ 2,
    );
    await pumpBackups(tester, repo);
    for (final label in const [
      'Database backups to keep',
      'Space for database backups (MB)',
      'Copies of each library to keep',
      'Space for library copies (GB)',
    ]) {
      expect(find.text(label), findsOneWidget, reason: label);
    }
    String box(String id) => tester
        .widget<WaxTextField>(waxControl<WaxTextField>(id))
        .controller!
        .text;
    expect(box(SemanticsIds.backupAudioKeepCount), '1');
    expect(box(SemanticsIds.backupAudioKeepGb), '2');

    Future<void> type(String id, String value) => tester.enterText(
      find.descendant(
        of: waxControl<WaxTextField>(id),
        matching: find.byType(EditableText),
      ),
      value,
    );
    Future<void> save() async {
      await tester.tap(find.byKey(const Key('backup-retention-save')));
      await tester.pumpAndSettle();
    }

    await type(SemanticsIds.backupAudioKeepCount, '3');
    await save();
    expect(repo.bodies.last.backupAudioKeepCount, 3);
    expect(repo.bodies.last.backupAudioKeepBytes, isNull);
    expect(repo.adminSettings.backupAudioKeepBytes, gb + gb ~/ 2);

    await type(SemanticsIds.backupAudioKeepGb, '5');
    await save();
    expect(repo.bodies.last.backupAudioKeepBytes, 5 * gb);
    expect(repo.bodies.last.backupAudioKeepCount, isNull);
    expect(repo.bodies.last.backupKeepBytes, isNull);

    final sends = repo.bodies.length;
    await type(SemanticsIds.backupAudioKeepGb, 'lots');
    await save();
    expect(repo.bodies.length, sends);
    expect(
      find.text('A whole number, or 0 to keep every backup'),
      findsOneWidget,
    );
  });

  testWidgets('the delete confirmation keeps clear of its scrollbar', (
    tester,
  ) async {
    final repo = _repo();
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [
        databasesPart(),
        for (var i = 0; i < 12; i++)
          audioPart('Library $i', holdsLost: true, damaged: true),
      ],
    );
    await pumpBackups(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('Delete...'));
    await tester.pumpAndSettle();
    tester.view.physicalSize = const Size(1280, 600);
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('backup-delete-confirm')), findsOneWidget);
    expectScrollLanesClear(tester, 'what goes with it');
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));
}
