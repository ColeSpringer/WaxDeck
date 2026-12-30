import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/admin/backups_screen.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/tools/tasks_screen.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'admin_backups_support.dart';
import 'app_host.dart';
import 'dialog_surface.dart';
import 'fakes.dart';
import 'wax_finders.dart';
import 'scroll_lane.dart';

/// A backup whose archives hold the databases and [libraries].
Backup _holding(List<String> libraries, {List<BackupPart>? parts}) => backupOf(
  'ba-1',
  parts: parts ?? [databasesPart(), for (final l in libraries) audioPart(l)],
);

Future<void> _openRestore(WidgetTester tester) async {
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')));
  await tester.pumpAndSettle();
  await tester.tap(find.text('Restore files...'));
  await tester.pumpAndSettle();
}

WaxSwitch _row(WidgetTester tester, String library) => tester.widget<WaxSwitch>(
  waxControl<WaxSwitch>(SemanticsIds.restoreFilesLibrary(library)),
);

WaxButton _confirm(WidgetTester tester) => tester.widget<WaxButton>(
  waxControl<WaxButton>(SemanticsIds.restoreFilesConfirm),
);

Future<void> _send(WidgetTester tester) async {
  await tester.tap(
    find.bySemanticsIdentifier(SemanticsIds.restoreFilesConfirm),
  );
  await tester.pumpAndSettle();
}

Future<(FakeRepository, ProviderContainer)> _pumpRestore(
  WidgetTester tester, {
  required List<BackupLibrary> libraries,
  required Backup backup,
  Size size = const Size(1200, 4000),
  double textScale = 1,
}) async {
  final repo = FakeRepository()..backupComponents = componentsOf(libraries);
  repo.backupsById[backup.id] = backup;
  final container = await pumpBackups(
    tester,
    repo,
    size: size,
    textScale: textScale,
  );
  await _openRestore(tester);
  return (repo, container);
}

List<(String, String?)> _targets(FakeRepository repo) => [
  for (final target in repo.restoreFilesCalls.single.$2)
    (target.library, target.into),
];

ToolTask _restore(
  String id, {
  String state = 'done',
  ToolTaskActivity? activity,
  List<Map<String, Object?>>? libraries,
  String? error,
}) => ToolTask(
  id: id,
  type: 'restore-files',
  state: state,
  activity: activity,
  error: error,
  createdAt: DateTime.utc(2026, 7, 20, 13),
  summary: {
    'backup': 'ba-1',
    'fileName': 'waxdeck-ba-1.zip',
    'libraries': ?libraries,
  },
);

void main() {
  testWidgets(
    'a library of the same name is where the files go, and on alone',
    (tester) async {
      final (repo, _) = await _pumpRestore(
        tester,
        libraries: [
          libraryOf('Music'),
          libraryOf('Books', media: 'audiobook'),
        ],
        backup: _holding(['Music']),
      );

      expect(
        find.text(
          'Puts back missing files, including any deleted since the backup, on '
          'purpose or not. Files that are there stay, and nothing is deleted.',
        ),
        findsOneWidget,
      );
      expect(
        find.text('1200 files, 8.0 MB. Goes to /srv/music'),
        findsOneWidget,
      );
      expect(_row(tester, 'Music').value, isTrue);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.restoreFilesTarget('Music')),
        findsNothing,
      );

      await _send(tester);

      expect(repo.restoreFilesCalls.single.$1, 'ba-1');
      expect(_targets(repo), [('Music', null)]);
      expect(shellMessageText(raisedMessage(tester)), 'Restoring files');
    },
  );

  testWidgets('a library says what its archive lacks, and to restore from '
      'the older one too', (tester) async {
    await _pumpRestore(
      tester,
      libraries: [libraryOf('Music')],
      backup: backupOf(
        'ba-1',
        parts: [
          databasesPart(),
          audioPart(
            'Music',
            reason: 'shrunk',
            lostFiles: 240,
            olderAt: DateTime.utc(2026, 3, 3, 12),
            olderKept: true,
            unreadFiles: 12,
            unread: const ['a.flac'],
          ),
        ],
      ),
    );
    final dialog = find.byType(AlertDialog);
    for (final line in const [
      '12 files or folders of Music could not be read',
      'Music lacks 240 files its archive of Mar 3, 2026 holds, which is kept '
          'for them. Restore the files from that one too',
    ]) {
      expect(
        find.descendant(of: dialog, matching: find.text(line)),
        findsOneWidget,
        reason: line,
      );
    }
  });

  testWidgets('restore files looks at the folders again as it opens', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..backupComponents = componentsOf([
        libraryOf('Music', unreachable: true, unreachableReason: 'missing'),
      ]);
    repo.backupsById['ba-1'] = _holding(['Music']);
    await pumpBackups(tester, repo);
    // The drive is connected while the screen stands open.
    repo.backupComponents = componentsOf([libraryOf('Music')]);

    await _openRestore(tester);

    expect(_row(tester, 'Music').onChanged, isNotNull);
    expect(_row(tester, 'Music').value, isTrue);
    expect(find.textContaining('Its folder is out of reach'), findsNothing);
  });

  testWidgets('with several archives every row starts off', (tester) async {
    final (repo, _) = await _pumpRestore(
      tester,
      libraries: [
        libraryOf('Music'),
        libraryOf('Books', media: 'audiobook'),
      ],
      backup: _holding(['Music', 'Books']),
    );

    expect(_row(tester, 'Music').value, isFalse);
    expect(_row(tester, 'Books').value, isFalse);
    expect(_confirm(tester).onPressed, isNull);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.restoreFilesLibrary('Books')),
    );
    await tester.pumpAndSettle();
    await _send(tester);
    expect(_targets(repo), [('Books', null)]);
  });

  testWidgets('an archive with no library of its name waits for one', (
    tester,
  ) async {
    final (repo, _) = await _pumpRestore(
      tester,
      libraries: [
        libraryOf('Tracks'),
        libraryOf('Podcasts', media: 'podcast'),
      ],
      backup: _holding(['Music']),
    );

    expect(_row(tester, 'Music').value, isFalse);
    expect(_row(tester, 'Music').onChanged, isNull);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.restoreFilesTarget('Music')),
    );
    await tester.pumpAndSettle();
    // The podcast downloads take the podcast archive alone, so the menu
    // does not offer them: the one mention is the card's, behind it.
    expect(find.text('Podcast downloads'), findsOneWidget);
    await tester.tap(find.text('Tracks').last);
    await tester.pumpAndSettle();
    expect(_row(tester, 'Music').value, isTrue);
    expect(find.text('Goes to /srv/tracks'), findsOneWidget);

    await _send(tester);
    expect(_targets(repo), [('Music', 'Tracks')]);
  });

  testWidgets('the podcast archive goes into the podcast library only', (
    tester,
  ) async {
    final (repo, _) = await _pumpRestore(
      tester,
      libraries: [
        libraryOf('Music'),
        libraryOf('Podcasts', media: 'podcast'),
      ],
      backup: _holding(['Podcasts']),
    );

    expect(
      find.bySemanticsIdentifier(SemanticsIds.restoreFilesTarget('Podcasts')),
      findsNothing,
    );
    expect(_row(tester, 'Podcasts').value, isTrue);
    await _send(tester);
    expect(_targets(repo), [('Podcasts', null)]);
  });

  testWidgets('another server may call its podcast downloads otherwise, and '
      'a library what they are called here', (tester) async {
    final (repo, _) = await _pumpRestore(
      tester,
      libraries: [
        libraryOf('Music'),
        libraryOf('Podcasts', media: 'podcast'),
      ],
      backup: backupOf(
        'ba-1',
        parts: [
          databasesPart(),
          audioPart('Pods', media: 'podcast'),
          audioPart('Podcasts', media: 'music'),
        ],
      ),
    );

    // The plain library of that name has none here, and waits for one.
    expect(_row(tester, 'Podcasts').onChanged, isNull);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.restoreFilesTarget('Pods')),
      findsNothing,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.restoreFilesLibrary('Pods')),
    );
    await tester.pumpAndSettle();
    await _send(tester);
    expect(_targets(repo), [('Pods', 'Podcasts')]);
  });

  testWidgets('with podcasts turned off their archive has nowhere to go', (
    tester,
  ) async {
    await _pumpRestore(
      tester,
      libraries: [libraryOf('Music')],
      backup: _holding(['Podcasts']),
    );

    expect(_row(tester, 'Podcasts').onChanged, isNull);
    expect(
      find.textContaining('Podcasts are turned off on this server'),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.restoreFilesTarget('Podcasts')),
      findsNothing,
    );
  });

  testWidgets('a read-only library and a folder out of reach take nothing', (
    tester,
  ) async {
    await _pumpRestore(
      tester,
      libraries: [
        libraryOf('Music', readOnly: true),
        libraryOf('Nas', unreachable: true, unreachableReason: 'gone'),
      ],
      backup: _holding(['Music', 'Nas']),
    );

    expect(_row(tester, 'Music').onChanged, isNull);
    expect(_row(tester, 'Nas').onChanged, isNull);
    expect(find.textContaining('That library is read-only'), findsOneWidget);
    expect(find.textContaining('Its folder is out of reach'), findsOneWidget);
    expect(_confirm(tester).onPressed, isNull);
  });

  testWidgets('an empty folder is taken, with a warning', (tester) async {
    final (repo, _) = await _pumpRestore(
      tester,
      libraries: [
        libraryOf('Music', unreachable: true, unreachableReason: 'empty'),
      ],
      backup: _holding(['Music']),
    );

    expect(
      find.text(
        'This folder is empty. If its drive is not connected, '
        'connect it first.',
      ),
      findsOneWidget,
    );
    expect(
      find.byWidgetPredicate(
        (w) => w is WaxIcon && w.glyph == WaxIcons.warning,
      ),
      findsOneWidget,
    );
    expect(_row(tester, 'Music').value, isTrue);
    await _send(tester);
    expect(_targets(repo), [('Music', null)]);
  });

  testWidgets('a refusal is said, naming the library', (tester) async {
    final (repo, _) = await _pumpRestore(
      tester,
      libraries: [libraryOf('Music')],
      backup: _holding(['Music']),
    );
    repo.adminError = const WaxDeckApiException(
      code: 'conflict',
      message: 'library out of reach',
      statusCode: 409,
      params: {'reason': 'library-unreachable', 'library': 'Music'},
    );

    await _send(tester);

    expect(
      shellMessageText(raisedMessage(tester)),
      'The folder of Music is out of reach on the server, so nothing was '
      'changed. Check that its drive is connected.',
    );
  });

  testWidgets('a restore while another runs says so', (tester) async {
    final (repo, _) = await _pumpRestore(
      tester,
      libraries: [libraryOf('Music')],
      backup: _holding(['Music']),
    );
    repo.adminError = const WaxDeckApiException(
      code: 'conflict',
      message: 'a restore is running',
      statusCode: 409,
      params: {'reason': 'task-running', 'task': 'tk-1'},
    );

    await _send(tester);

    expect(
      shellMessageText(raisedMessage(tester)),
      'Another file restore is still running. Try again once it has '
      'finished.',
    );
  });

  testWidgets('the answer opens Tasks', (tester) async {
    final repo = FakeRepository()
      ..backupComponents = componentsOf([libraryOf('Music')]);
    repo.backupsById['ba-1'] = _holding(['Music']);
    tester.view.physicalSize = const Size(1200, 4000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(
      tester,
      const BackupsScreen(),
      container: appContainer(repo: repo),
    );
    await _openRestore(tester);
    await _send(tester);

    raisedMessage(tester)!.onAction!();
    await tester.pumpAndSettle();
    expect(find.byType(TasksScreen), findsOneWidget);
  });

  testWidgets('the dialog holds at phone width with large text', (
    tester,
  ) async {
    await _pumpRestore(
      tester,
      libraries: [
        libraryOf('Tracks'),
        libraryOf('A library with a rather long name', readOnly: true),
        libraryOf(
          'Books',
          media: 'audiobook',
          unreachable: true,
          unreachableReason: 'empty',
        ),
      ],
      backup: _holding(['Music', 'A library with a rather long name', 'Books']),
      // Tall, to reach the row under the card and open its menu.
      size: const Size(360, 10000),
      textScale: 2,
    );
    // Then as short as a phone is, so the dialog has to scroll.
    tester.view.physicalSize = const Size(360, 760);
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.restoreFilesTarget('Music')),
      findsOneWidget,
    );
  });

  testWidgets('the rows hold at phone width with large text', (tester) async {
    final repo = FakeRepository()
      ..backupComponents = componentsOf([libraryOf('Music')]);
    repo.backupsById['ba-1'] = backupOf(
      'ba-1',
      parts: [
        databasesPart(),
        audioPart('A library with a rather long name'),
        audioPart(
          'B',
          state: 'skipped',
          reason: 'no-room',
          needBytes: 8 * 1024 * 1024 * 1024,
          freeBytes: 1024,
        ),
      ],
    );
    repo.backupsById['ba-2'] = backupOf(
      'ba-2',
      state: 'running',
      progress: const BackupProgress(
        phase: 'audio',
        library: 'A library with a rather long name',
        filesDone: 100000,
        filesTotal: 120000,
        bytesDone: 800 * 1024 * 1024 * 1024,
        bytesTotal: 1200 * 1024 * 1024 * 1024,
      ),
    );

    await pumpBackupsStill(
      tester,
      repo,
      size: const Size(360, 4000),
      textScale: 2,
    );

    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('the staged restore says what it holds and what it does not', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..backupComponents = componentsOf([libraryOf('Music')]);
    repo.backupsById['ba-1'] = _holding(['Music']);
    repo.restorePlans['ba-1'] = RestorePlan(
      backupId: 'ba-1',
      stagedAt: DateTime.utc(2026, 7, 20, 13),
      keyfilePresent: true,
      keyfileMatches: true,
      parts: [
        databasesPart(),
        audioPart('Music', writtenAt: DateTime.utc(2026, 7, 1, 12)),
      ],
      leftOut: const ['Books', 'Podcasts'],
    );
    await pumpBackups(tester, repo);
    Future<void> stage() async {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text('Restore databases...'));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('backup-restore-confirm')));
      await tester.pumpAndSettle();
    }

    await stage();
    final dialog = find.byKey(const Key('restore-plan-dialog'));
    Finder inDialog(String text) =>
        find.descendant(of: dialog, matching: find.text(text));
    for (final line in const [
      'This backup holds',
      'Databases 3.0 MB',
      'Music: 1200 files, 8.0 MB, archived Jul 1, 2026',
      'After the restart, put those files back with Restore files.',
      'Not in this backup',
      'Books, Podcasts',
      'Their files have to be on the disk already.',
    ]) {
      expect(inDialog(line), findsOneWidget, reason: line);
    }
  });

  testWidgets('the staged restore says what each library lacks, and the key '
      'what to do about it', (tester) async {
    for (final (present, matches, words) in const [
      (
        true,
        true,
        "This server's key opens the stored passwords and tokens, so they "
            'survive. There is no key to copy.',
      ),
      (
        true,
        false,
        "This server's key does not open the stored passwords and tokens. "
            'Before the restart, set WAXDECK_SECRET_KEY to the old '
            "server's key (its variable, or the text in its secret.key), or, "
            'with no variable set here, copy its secret.key into this data '
            'directory. Otherwise what is listed is lost and has to be '
            'entered again.',
      ),
      (
        false,
        false,
        'This server has no secrets key. Before the restart, set '
            "WAXDECK_SECRET_KEY to the old server's key (its variable, or the "
            'text in its secret.key), or copy its secret.key into this data '
            'directory. Otherwise stored passwords and tokens are lost and '
            'have to be entered again.',
      ),
    ]) {
      final repo = FakeRepository();
      repo.backupsById['ba-1'] = _holding(['Pods', 'Music']);
      repo.restorePlans['ba-1'] = RestorePlan(
        backupId: 'ba-1',
        stagedAt: DateTime.utc(2026, 7, 20, 13),
        keyfilePresent: present,
        keyfileMatches: matches,
        parts: [
          databasesPart(),
          audioPart('Pods', media: 'podcast', unreadFiles: 1),
          audioPart('Music', unreadFiles: 12),
        ],
      );
      await pumpBackups(tester, repo);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text('Restore databases...'));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('backup-restore-confirm')));
      await tester.pumpAndSettle();

      final dialog = find.byKey(const Key('restore-plan-dialog'));
      Finder inDialog(Pattern text) =>
          find.descendant(of: dialog, matching: find.textContaining(text));
      expect(inDialog(words), findsOneWidget, reason: '$present $matches');
      // With a key that matches there is nothing to do about one.
      expect(
        inDialog('The encryption key file is never in a backup'),
        matches ? findsNothing : findsOneWidget,
        reason: '$present $matches',
      );
      expect(inDialog('Podcast downloads: 1200 files'), findsOneWidget);
      expect(
        inDialog('1 file or folder of Podcast downloads could not be read'),
        findsOneWidget,
      );
      expect(
        inDialog('12 files or folders of Music could not be read'),
        findsOneWidget,
      );
      await tester.pumpWidget(const SizedBox());
    }
  });

  testWidgets('the staged restore says which library an older archive holds '
      'more of', (tester) async {
    final older = DateTime.utc(2026, 3, 3, 12);
    final repo = FakeRepository();
    repo.backupsById['ba-1'] = _holding(['Music']);
    repo.restorePlans['ba-1'] = RestorePlan(
      backupId: 'ba-1',
      stagedAt: DateTime.utc(2026, 7, 20, 13),
      keyfilePresent: true,
      keyfileMatches: true,
      parts: [
        databasesPart(),
        audioPart(
          'Music',
          reason: 'shrunk',
          lostFiles: 240,
          olderAt: older,
          olderKept: true,
        ),
        audioPart('Books', reason: 'shrunk', lostFiles: 1, olderAt: older),
        audioPart('Mixed', unreadFiles: 2, olderAt: older, olderKept: true),
        audioPart(
          'Old',
          reason: 'shrunk',
          lostFiles: 7,
          olderAt: older,
          olderKept: true,
          olderArchives: 3,
          olderBytes: 1024,
        ),
      ],
    );
    await pumpBackups(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('Restore databases...'));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('backup-restore-confirm')));
    await tester.pumpAndSettle();

    final dialog = find.byKey(const Key('restore-plan-dialog'));
    Finder inDialog(String text) =>
        find.descendant(of: dialog, matching: find.text(text));
    for (final line in const [
      'Music lacks 240 files its archive of Mar 3, 2026 holds, which is kept '
          'for them. Restore the files from that one too',
      'Books lacks 1 file its archive of Mar 3, 2026 holds. Restore the file '
          'from that one too',
      '2 files or folders of Mixed could not be read',
      'Some of them are in its archive of Mar 3, 2026, which is kept for '
          'them. Restore the files from that one too',
      'Old lacks 7 files that 3 older archives hold, which are kept for them. '
          'Restore the files from those too',
    ]) {
      expect(inDialog(line), findsOneWidget, reason: line);
    }
  });

  testWidgets('a file restore that waits for the drive asks about the drive', (
    tester,
  ) async {
    for (final (locale, words) in const [
      (
        Locale('en'),
        "Waiting for the library's folder. Is its drive connected?",
      ),
      (
        Locale('es'),
        'Esperando la carpeta de la biblioteca. ¿Está conectado su disco?',
      ),
    ]) {
      final repo = FakeRepository();
      repo.toolTasksById['tk-1'] = ToolTask(
        id: 'tk-1',
        type: 'restore-files',
        state: 'running',
        waitReason: 'library-unavailable',
        createdAt: DateTime.utc(2026, 7, 20, 13),
        summary: const {'backup': 'ba-1'},
      );
      await pumpApp(
        tester,
        const TasksScreen(),
        container: appContainer(repo: repo),
        locale: locale,
      );

      expect(find.text(words), findsOneWidget);
      expect(find.textContaining('audio engine'), findsNothing);
      await tester.pumpWidget(const SizedBox());
    }
  });

  testWidgets('a staged restore of databases alone says nothing of files', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.backupsById['ba-1'] = backupOf('ba-1');
    repo.restorePlans['ba-1'] = RestorePlan(
      backupId: 'ba-1',
      stagedAt: DateTime.utc(2026, 7, 20, 13),
      keyfilePresent: true,
      keyfileMatches: true,
      parts: [databasesPart()],
    );
    await pumpBackups(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('Stage restore...'));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('backup-restore-confirm')));
    await tester.pumpAndSettle();

    expect(find.text('This backup holds'), findsOneWidget);
    expect(find.text('Not in this backup'), findsNothing);
    expect(find.textContaining('put those files back'), findsNothing);
    expect(
      find.textContaining('The encryption key file is never in a backup'),
      findsWidgets,
    );
  });

  testWidgets('a Tasks row says what each library came to', (tester) async {
    final repo = FakeRepository();
    repo.toolTasksById['tk-1'] = _restore(
      'tk-1',
      libraries: [
        {
          'library': 'Music',
          'into': 'Music',
          'files': 1200,
          'restored': 8,
          'kept': 1192,
          'failed': 0,
          'scanStarted': true,
        },
        {
          'library': 'Books',
          'into': 'Spoken',
          'files': 3,
          'restored': 1,
          'kept': 0,
          'failed': 2,
          'failures': [
            {'name': 'a/long.m4b', 'error': 'file name too long'},
            {'name': 'b.m4b', 'error': 'bad checksum'},
          ],
          'scanStarted': false,
        },
        // Not worked on: nothing to say of it.
        {'library': 'Podcasts', 'into': 'Podcasts'},
      ],
    );
    await pumpApp(
      tester,
      const TasksScreen(),
      container: appContainer(repo: repo),
    );

    final row = find.bySemanticsIdentifier(SemanticsIds.taskRow('tk-1'));
    Finder inRow(String text) =>
        find.descendant(of: row, matching: find.text(text));
    expect(inRow('Restore files'), findsOneWidget);
    expect(
      inRow('Music: 8 put back, 1192 there already. A scan follows'),
      findsOneWidget,
    );
    expect(
      inRow('Books into Spoken: 1 put back, 0 there already. 2 failed'),
      findsOneWidget,
    );
    expect(inRow('a/long.m4b: file name too long'), findsOneWidget);
    expect(inRow('b.m4b: bad checksum'), findsOneWidget);
    expect(find.textContaining('Podcasts'), findsNothing);
  });

  testWidgets('a restore that broke off says how far it got, and not that '
      'nothing was changed', (tester) async {
    const libraries = <Map<String, Object?>>[
      {
        'library': 'Music',
        'into': 'Music',
        'files': 40000,
        'restored': 1200,
        'kept': 0,
        'failed': 0,
      },
      {'library': 'Books', 'into': 'Books'},
    ];
    const figures = {'needBytes': '8388608', 'freeBytes': '1048576'};
    for (final (code, params, words) in <(String, Map<String, String>, String)>[
      (
        'conflict',
        {'reason': 'library-unreachable', 'library': 'Music'},
        'The folder of Music is out of reach on the server, so the restore '
            'stopped. Check that its drive is connected.',
      ),
      (
        'storage-unwritable',
        {'library': 'Music'},
        'The server cannot write to the folder of Music, so the restore '
            'stopped. Check its ownership, permissions and mount.',
      ),
      (
        'storage-full',
        {'library': 'Music', ...figures},
        'There is no room in Music for the files still missing: they need '
            '8.0 MB and 1.0 MB is free.',
      ),
      (
        'storage-full',
        {'library': 'Music'},
        'There is no room in Music for the files still missing.',
      ),
    ]) {
      final repo = FakeRepository();
      repo.toolTasksById['tk-1'] = ToolTask(
        id: 'tk-1',
        type: 'restore-files',
        state: 'failed',
        errorCode: code,
        errorParams: params,
        error: 'the server said why',
        createdAt: DateTime.utc(2026, 7, 20, 13),
        summary: const {'backup': 'ba-1', 'libraries': libraries},
      );
      await pumpApp(
        tester,
        const TasksScreen(),
        container: appContainer(repo: repo),
      );

      expect(find.text(words), findsOneWidget, reason: '$code $params');
      expect(find.textContaining('nothing was changed'), findsNothing);
      expect(
        find.text('Music: 1200 of 40000 put back, 0 there already'),
        findsOneWidget,
      );
      expect(find.text('Books: not reached'), findsOneWidget);
      await tester.pumpWidget(const SizedBox());
    }
  });

  testWidgets('a canceled and a waiting restore say how far they are', (
    tester,
  ) async {
    final repo = FakeRepository();
    ToolTask of(String id, String state, {String? waitReason}) => ToolTask(
      id: id,
      type: 'restore-files',
      state: state,
      waitReason: waitReason,
      createdAt: DateTime.utc(2026, 7, 20, 13),
      summary: {
        'backup': 'ba-1',
        'libraries': [
          {
            'library': 'Music',
            'into': 'Music',
            'files': 100,
            'restored': 10,
            'kept': 50,
            'failed': 0,
          },
          {'library': 'Books', 'into': 'Spoken'},
        ],
      },
    );
    repo.toolTasksById['tk-1'] = of('tk-1', 'canceled');
    repo.toolTasksById['tk-2'] = of(
      'tk-2',
      'running',
      waitReason: 'backup-unavailable',
    );
    await mountApp(
      tester,
      const TasksScreen(),
      container: appContainer(repo: repo),
    );
    await tester.pump();
    await tester.pump();

    Finder inRow(String id, String text) => find.descendant(
      of: find.bySemanticsIdentifier(SemanticsIds.taskRow(id)),
      matching: find.text(text),
    );
    const counts = 'Music: 10 of 100 put back, 50 there already';
    expect(inRow('tk-1', counts), findsOneWidget);
    expect(inRow('tk-1', 'Books into Spoken: not reached'), findsOneWidget);
    // A task that waits keeps its counts beside why.
    expect(inRow('tk-2', counts), findsOneWidget);
    expect(
      inRow(
        'tk-2',
        'Waiting for the backup folder, which is out of reach or lacks the '
            'archive.',
      ),
      findsOneWidget,
    );
    // One still going may yet come to the rest.
    expect(inRow('tk-2', 'Books into Spoken: not reached'), findsNothing);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('a running restore says it is putting files back', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.toolTasksById['tk-1'] = _restore(
      'tk-1',
      state: 'running',
      activity: ToolTaskActivity(phase: 'restoring', at: DateTime.now()),
    );
    repo.toolTasksById['tk-2'] = _restore(
      'tk-2',
      state: 'running',
      activity: ToolTaskActivity(
        phase: 'restoring',
        itemTitle: 'Music',
        at: DateTime.now(),
      ),
    );
    await mountApp(
      tester,
      const TasksScreen(),
      container: appContainer(repo: repo),
    );
    await tester.pump();
    await tester.pump();

    expect(find.text('Putting files back'), findsOneWidget);
    expect(find.text('Putting files back: Music'), findsOneWidget);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('a restore that ran out of room gives both figures', (
    tester,
  ) async {
    final repo = FakeRepository();
    repo.toolTasksById['tk-1'] = ToolTask(
      id: 'tk-1',
      type: 'restore-files',
      state: 'failed',
      errorCode: 'storage-full',
      errorParams: const {'needBytes': '8388608', 'freeBytes': '1048576'},
      error: 'no room',
      createdAt: DateTime.utc(2026, 7, 20, 13),
      summary: const {'backup': 'ba-1'},
    );
    await pumpApp(
      tester,
      const TasksScreen(),
      container: appContainer(repo: repo),
    );

    expect(
      find.text(
        'The server has no room for this: it needs 8.0 MB and 1.0 MB is free.',
      ),
      findsOneWidget,
    );
    // Queued detail only: no report to open.
    expect(find.bySemanticsLabel('Open report'), findsNothing);
  });

  /// Three archives: one with a library of its name, standing empty, one
  /// with none, and the podcast downloads, each short of some files.
  Backup lacking() => _holding(
    const [],
    parts: [
      databasesPart(),
      for (final name in const ['Music', 'Audiobooks'])
        audioPart(name, unreadFiles: 3),
      audioPart('Podcasts'),
    ],
  );

  testWidgets('restore files keeps clear of its scrollbar', (tester) async {
    await _pumpRestore(
      tester,
      libraries: [
        libraryOf('Music', unreachable: true, unreachableReason: 'empty'),
        libraryOf('Books', media: 'audiobook', readOnly: true),
        libraryOf('Podcasts', media: 'podcast'),
      ],
      backup: lacking(),
    );
    tester.view.physicalSize = const Size(1280, 600);
    await tester.pumpAndSettle();
    expectScrollLanesClear(tester, 'the rows');
    await tester.ensureVisible(
      find.bySemanticsIdentifier(SemanticsIds.restoreFilesTarget('Audiobooks')),
    );
    await tester.pumpAndSettle();
    expectScrollLanesClear(tester, 'the chooser');
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

  testWidgets("choosing where a library's files go leaves the chooser where "
      'it is', (tester) async {
    await _pumpRestore(
      tester,
      libraries: [
        libraryOf('Tracks', unreachable: true, unreachableReason: 'empty'),
      ],
      backup: _holding(['Music']),
      size: const Size(1280, 900),
    );
    final chooser = find.bySemanticsIdentifier(
      SemanticsIds.restoreFilesTarget('Music'),
    );
    final before = tester.getTopLeft(chooser);
    await tester.tap(chooser);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Tracks').last);
    await tester.pumpAndSettle();

    final where = find.textContaining('Goes to /srv/tracks');
    expect(tester.getTopLeft(chooser), before);
    expect(
      tester.getTopLeft(where).dy,
      greaterThan(tester.getBottomLeft(chooser).dy),
    );
  });

  testWidgets('with nowhere to choose, the dialog stands in the middle', (
    tester,
  ) async {
    await _pumpRestore(
      tester,
      libraries: [libraryOf('Music')],
      backup: _holding(['Music']),
      size: const Size(1280, 900),
    );
    expect(dialogSurface(tester).center.dy, 450);
  });

  testWidgets('the restore plan keeps clear of its scrollbar', (tester) async {
    final repo = FakeRepository()
      ..backupComponents = componentsOf([libraryOf('Music')]);
    repo.backupsById['ba-1'] = _holding(['Music']);
    repo.restorePlans['ba-1'] = RestorePlan(
      backupId: 'ba-1',
      stagedAt: DateTime.utc(2026, 7, 20, 13),
      keyfilePresent: true,
      keyfileMatches: false,
      sealedCasualties: [
        for (var i = 0; i < 6; i++)
          SealedCasualty(kind: 'notification target', name: 'phone $i'),
      ],
      warnings: const [
        'the archive was written by an older server version than this one',
      ],
      parts: [
        databasesPart(),
        audioPart('Music', writtenAt: DateTime.utc(2026, 7, 1, 12)),
      ],
      leftOut: const ['Books', 'Podcasts'],
    );
    await pumpBackups(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.backupMenu('ba-1')),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('Restore databases...'));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('backup-restore-confirm')));
    await tester.pumpAndSettle();
    tester.view.physicalSize = const Size(1280, 600);
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('restore-plan-dialog')), findsOneWidget);
    expectScrollLanesClear(tester, 'the plan');
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));
}
