import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/admin/backups_screen.dart';
import 'package:waxdeck/src/admin/invite_link.dart';
import 'package:waxdeck/src/admin/libraries_screen.dart';
import 'package:waxdeck/src/admin/people_screen.dart';
import 'package:waxdeck/src/admin/people_sheet.dart';
import 'package:waxdeck/src/admin/schedules_screen.dart';
import 'package:waxdeck/src/admin/server_settings_screen.dart';
import 'package:waxdeck/src/admin/trash_screen.dart';
import 'package:waxdeck/src/health/health_controller.dart';
import 'package:waxdeck/src/health/health_labels.dart';
import 'package:waxdeck/src/health/health_screen.dart';
import 'package:waxdeck/src/l10n/explain_error.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/organize/organize_screen.dart';
import 'package:waxdeck/src/settings/listening_sections.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/tools/tasks_screen.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'left_page.dart';

/// What administration, settings and upkeep could not do is an unread row
/// on the bell while the page that asked is still open, and the same work
/// done after it takes the row away: one of each kind of path.
const _refusal = WaxDeckApiException(
  code: 'unavailable',
  message: 'the server is restarting',
);

final _l10n = AppLocalizationsEn();
final _said = explainError(_l10n, _refusal);

/// A share that stopped answering: the server waits for it, then refuses.
class _SlowLibrary extends FakeRepository {
  _SlowLibrary()
    : super(
        sessionState: const SessionState(
          authenticated: true,
          user: WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']),
        ),
      );

  final gate = Completer<void>();

  @override
  Future<LibraryInfo> createLibrary({
    required String name,
    required String path,
    String? media,
    bool? managed,
    bool? allowAbsent,
  }) async {
    await gate.future;
    throw const WaxDeckApiException(
      code: 'invalid-request',
      message: 'the folder at /mnt/nas/music did not answer',
      statusCode: 400,
    );
  }
}

Future<ProviderContainer> _open(
  WidgetTester tester,
  Widget screen,
  FakeRepository repo, {
  double width = 1300,
}) {
  tester.view.physicalSize = Size(width, 3000);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return openPushed(tester, screen, repo);
}

Future<void> _tap(WidgetTester tester, String id) async {
  final target = find.bySemanticsIdentifier(id);
  await tester.ensureVisible(target);
  await tester.tap(target);
  await tester.pumpAndSettle();
}

Future<void> _type(WidgetTester tester, String id, String text) async {
  await tester.enterText(find.bySemanticsIdentifier(id), text);
  await tester.pumpAndSettle();
}

/// What the bell has unread.
List<String> _unread(ProviderContainer container) => [
  for (final row in bellRows(container))
    if (!row.read) row.detailOf(_l10n),
];

Finder _underField(String id, String text) => find.descendant(
  of: find.ancestor(
    of: find.bySemanticsIdentifier(id),
    matching: find.byType(WaxTextField),
  ),
  matching: find.text(text),
);

TrashEntry _trashed(String id, {String library = 'lb-1'}) => TrashEntry(
  id: id,
  itemPid: 'tr-1',
  name: 'Music/$id.flac',
  reason: 'delete',
  sizeBytes: 1024,
  trashedAt: DateTime.utc(2026, 7, 10),
  libraryPid: library,
  libraryName: library,
);

ToolTask _done(String id) => ToolTask(
  id: id,
  type: 'merge',
  state: 'done',
  createdAt: DateTime.utc(2026, 7, 1),
  finishedAt: DateTime.utc(2026, 7, 1, 1),
);

Future<void> _emptyTrash(WidgetTester tester) async {
  await _tap(tester, SemanticsIds.trashEmpty);
  await _type(tester, SemanticsIds.confirmField, 'EMPTY');
  await _tap(tester, SemanticsIds.confirmAccept);
}

void main() {
  testWidgets('a library removed takes what was said of it with it', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..libraries.addAll(const [
        LibraryInfo(pid: 'lb-1', name: 'music', path: '/srv/music'),
        LibraryInfo(pid: 'lb-2', name: 'spare', path: '/srv/spare'),
      ]);
    final container = await _open(tester, const LibrariesScreen(), repo);
    repo.adminError = _refusal;
    await _tap(tester, SemanticsIds.libraryReadOnly('lb-2'));
    expect(_unread(container), ['$_said\nRead-only: spare']);
    for (final pid in const ['lb-2', 'lb-1']) {
      keepProblems(container, ShellChannel.libraries, [
        for (final verb in const [
          'reconcile',
          'remove',
          'media',
          'matching',
          'profile',
          'streaming',
        ])
          '$verb:$pid',
        SemanticsIds.libraryFolderFallback(pid),
      ]);
    }

    repo.adminError = null;
    await _tap(tester, SemanticsIds.libraryMenu('lb-2'));
    await _tap(tester, SemanticsIds.libraryRemove('lb-2'));
    await _type(tester, SemanticsIds.confirmField, 'spare');
    await _tap(tester, SemanticsIds.libraryRemoveConfirm);
    expect(repo.removeLibraryCalls, ['lb-2']);
    expect(_unread(container), hasLength(7));
    expect(_unread(container), everyElement(endsWith('lb-1')));
  });

  testWidgets('a library that lands settles its own path alone', (
    tester,
  ) async {
    final repo = FakeRepository();
    final container = await _open(tester, const LibrariesScreen(), repo);
    Future<void> add(String name) async {
      await _type(tester, SemanticsIds.libraryName, name);
      await _type(tester, SemanticsIds.libraryPath, '/srv/$name');
      await _tap(tester, SemanticsIds.librarySubmit);
    }

    repo.createLibraryError = _refusal;
    await add('music');
    expect(_unread(container), ['$_said\nmusic: Create library']);
    repo.createLibraryError = null;
    await add('books');
    expect(_unread(container), [
      '$_said\nmusic: Create library',
    ], reason: 'another folder');
    await add('music');
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a link that lands settles the one with its note alone', (
    tester,
  ) async {
    final repo = FakeRepository();
    final container = await _open(
      tester,
      const PeopleScreen(show: PeopleShow.invites),
      repo,
    );
    // Refused once its sheet was closed, or made, as [error] says.
    Future<void> invite(String note, {WaxDeckApiException? error}) async {
      final gate = repo.createInviteGate = Completer<void>();
      repo.createInviteError = error;
      await _tap(tester, SemanticsIds.personAdd);
      await _type(tester, SemanticsIds.inviteNote, note);
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.inviteCreate));
      await frames(tester);
      Navigator.of(tester.element(find.byType(PeopleSheet))).pop();
      await frames(tester);
      gate.complete();
      await tester.pumpAndSettle();
      if (error == null) {
        Navigator.of(tester.element(find.byType(InviteLinkDialog))).pop();
        await tester.pumpAndSettle();
      }
    }

    await invite('For Sam', error: _refusal);
    expect(_unread(container), hasLength(1));
    await invite('For Rosie');
    expect(_unread(container), hasLength(1), reason: "Sam's was not made");
    await invite('For Sam');
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a backup deleted takes what was said of it with it', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..backupsById['ba-1'] = Backup(
        id: 'ba-1',
        state: 'done',
        trigger: 'manual',
        fileName: 'one.zip',
        sizeBytes: 1024,
        createdAt: DateTime.utc(2026, 7, 20),
      );
    final container = await _open(tester, const BackupsScreen(), repo);
    keepProblems(container, ShellChannel.backups, [
      'restore:ba-1',
      'restore-files:ba-1',
      'cancel:ba-1',
      'restore:ba-2',
    ]);
    await _tap(tester, SemanticsIds.backupMenu('ba-1'));
    await tester.tap(find.text('Delete...'));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('backup-delete-confirm')));
    await tester.pumpAndSettle();
    expect(_unread(container), ['backups restore:ba-2']);
  });

  testWidgets("a rule's fix settles that of each item it fails", (
    tester,
  ) async {
    final repo =
        FakeRepository(
            sessionState: const SessionState(
              authenticated: true,
              user: WaxDeckUser(id: 'us-1', username: 'ada', roles: ['admin']),
            ),
          )
          ..healthSummary = const HealthSummary(
            score: 87,
            totalItems: 9,
            evaluatedItems: 9,
            rules: [
              HealthRuleCount(
                rule: 'missing-art',
                label: 'Missing artwork',
                failing: 2,
                fixable: true,
                fixing: false,
              ),
            ],
          );
    final container = await _open(tester, const HealthScreen(), repo);
    keepProblems(container, ShellChannel.health, [
      'fix:missing-art:tr-1',
      'fix:missing-art:tr-2',
      'fix:other:tr-1',
    ]);
    await _tap(tester, SemanticsIds.healthFix('missing-art'));
    expect(repo.fixHealthCalls, hasLength(1));
    expect(_unread(container), ['health fix:other:tr-1']);
  });

  testWidgets('a run that left nothing out of place settles the moves that '
      'were refused one at a time', (tester) async {
    final repo = FakeRepository()
      ..organizePlanResult = const OrganizePlan(
        profile: 'default',
        totalActions: 1,
        actions: [OrganizeAction(itemPid: 'tr-1', from: 'a', to: 'b')],
      )
      ..organizeReportResult = const OrganizeReport(
        jobPid: 'jb-1',
        moved: 1,
        skipped: 0,
        failed: 0,
        held: 1,
      );
    final container = await _open(tester, const OrganizeScreen(), repo);
    keepProblems(container, ShellChannel.health, ['fix:path-mismatch:tr-1']);
    Future<void> apply() async {
      await _tap(tester, SemanticsIds.organizePreview);
      await _tap(tester, SemanticsIds.organizeApply);
    }

    await apply();
    expect(_unread(container), hasLength(1), reason: 'a file was held back');
    repo.organizeReportResult = const OrganizeReport(
      jobPid: 'jb-2',
      moved: 1,
      skipped: 0,
      failed: 0,
    );
    await apply();
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a profile deleted takes the runs refused by it with it', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..organizeProfiles = const [
        OrganizeProfile(name: 'default', builtIn: true),
        OrganizeProfile(name: 'flat'),
      ];
    final container = await _open(tester, const OrganizeScreen(), repo);
    keepProblems(container, ShellChannel.organize, [
      'preview:flat',
      'apply:flat',
      'save:flat',
      'apply:default',
    ]);
    await _tap(tester, SemanticsIds.organizeProfileOption('flat'));
    await _tap(tester, SemanticsIds.organizeProfileEdit('flat'));
    await _tap(tester, SemanticsIds.organizeProfileDelete('flat'));
    await _tap(tester, SemanticsIds.organizeProfileDeleteConfirm);
    expect(repo.deleteOrganizeProfileCalls, ['flat']);
    expect(_unread(container), ['organize apply:default']);
  });

  testWidgets('a server switch refused stays until that switch is saved', (
    tester,
  ) async {
    final repo = FakeRepository();
    final container = await _open(tester, const ServerSettingsScreen(), repo);
    repo.adminError = _refusal;
    await _tap(tester, SemanticsIds.settingReadOnly);
    await _tap(tester, SemanticsIds.settingRadioExternalArt);
    final [readOnly, art] = [
      _l10n.adminServerReadOnlyTitle,
      _l10n.adminServerRadioArtTitle,
    ];
    expect(_unread(container), ['$_said (2 times)\n$art\n$readOnly']);

    repo.adminError = null;
    await _tap(tester, SemanticsIds.settingRadioExternalArt);
    expect(_unread(container), ['$_said\n$readOnly']);
    await _tap(tester, SemanticsIds.settingReadOnly);
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a restore refused stays until the entry is out of the trash, '
      'emptying included', (tester) async {
    final repo = FakeRepository()..trashEntries.add(_trashed('ts-1'));
    final container = await _open(
      tester,
      const TrashScreen(),
      repo,
      width: 800,
    );
    repo.adminError = _refusal;
    await _tap(tester, SemanticsIds.trashRestore('ts-1'));
    expect(_unread(container), ['$_said\nRestore Music/ts-1.flac']);

    repo.adminError = null;
    await _emptyTrash(tester);
    expect(repo.trashEntries, isEmpty);
    expect(bellRows(container), isEmpty);
  });

  testWidgets('files the trash kept are a problem until it empties', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..readOnlyTrashLibraries.add('lb-2')
      ..trashEntries.addAll([
        _trashed('ts-1'),
        _trashed('ts-2', library: 'lb-2'),
      ]);
    final container = await _open(
      tester,
      const TrashScreen(),
      repo,
      width: 800,
    );
    await _emptyTrash(tester);
    expect(_unread(container).single, contains('read-only libraries'));

    repo.readOnlyTrashLibraries.clear();
    await _emptyTrash(tester);
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a backup not deleted stays until it is, which says nothing', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..backupsById['ba-1'] = Backup(
        id: 'ba-1',
        state: 'done',
        trigger: 'manual',
        fileName: 'one.zip',
        sizeBytes: 1024,
        createdAt: DateTime.utc(2026, 7, 20),
      );
    final container = await _open(tester, const BackupsScreen(), repo);
    Future<void> delete() async {
      await _tap(tester, SemanticsIds.backupMenu('ba-1'));
      await tester.tap(find.text('Delete...'));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('backup-delete-confirm')));
      await tester.pumpAndSettle();
    }

    repo.adminError = _refusal;
    await delete();
    expect(_unread(container), ['$_said\none.zip: Delete']);

    repo.adminError = null;
    await delete();
    expect(repo.deleteBackupCalls, ['ba-1']);
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a task not dismissed is settled by the sweep that clears it', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..toolTasksById['tk-1'] = _done('tk-1')
      ..deleteToolTaskError = _refusal;
    final container = await _open(tester, const TasksScreen(), repo);
    await _tap(tester, SemanticsIds.taskDismiss('tk-1'));
    expect(_unread(container), ['$_said\nDismiss merge']);

    repo.deleteToolTaskError = null;
    await _tap(tester, SemanticsIds.tasksClearFinished);
    expect(repo.toolTasksById, isEmpty);
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a scan refused on the libraries page is settled by one that '
      'starts', (tester) async {
    final repo = FakeRepository()
      ..libraries.add(
        const LibraryInfo(
          pid: 'lb-1',
          name: 'music',
          media: 'music',
          path: '/srv/media/music',
        ),
      )
      ..rescanError = const WaxDeckApiException(
        code: 'conflict',
        message: 'a job is running',
        statusCode: 409,
      );
    final container = await _open(tester, const LibrariesScreen(), repo);
    await _tap(tester, SemanticsIds.libraryRescan('lb-1'));
    await _tap(tester, SemanticsIds.libraryRescanConfirm);
    expect(_unread(container), ['${_l10n.adminScanBusy}\nScan library']);

    repo.rescanError = null;
    await _tap(tester, SemanticsIds.libraryRescan('lb-1'));
    await _tap(tester, SemanticsIds.libraryRescanConfirm);
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a library the player cannot reach yet is a problem, said with '
      'its creation', (tester) async {
    final repo = FakeRepository()
      ..createLibraryWarning = 'streaming is not available yet: refused';
    final container = await _open(tester, const LibrariesScreen(), repo);
    await _type(tester, SemanticsIds.libraryName, 'shelf');
    await _type(tester, SemanticsIds.libraryPath, '/srv/shelf');
    await _tap(tester, SemanticsIds.librarySubmit);
    expect(
      _unread(container).single,
      allOf(contains('"shelf" created'), contains('not available yet')),
    );
  });

  testWidgets('a path the server refuses is said under it, a server that is '
      'away on the bell until the library is added', (tester) async {
    final repo = FakeRepository()..createLibraryError = _refusal;
    final container = await _open(tester, const LibrariesScreen(), repo);
    await _type(tester, SemanticsIds.libraryName, 'shelf');
    await _type(tester, SemanticsIds.libraryPath, 'shelf');
    await _tap(tester, SemanticsIds.librarySubmit);
    expect(_unread(container), ['$_said\nshelf: Create library']);

    repo.createLibraryError = const WaxDeckApiException(
      code: 'invalid-request',
      message: 'the library path must be absolute',
      statusCode: 400,
    );
    await _tap(tester, SemanticsIds.librarySubmit);
    expect(
      _underField(
        SemanticsIds.libraryPath,
        'the library path must be absolute',
      ),
      findsOneWidget,
    );
    expect(_unread(container), [
      '$_said\nshelf: Create library',
    ], reason: 'the field has the refusal');

    repo.createLibraryError = null;
    await _type(tester, SemanticsIds.libraryPath, '/srv/shelf');
    expect(find.text('the library path must be absolute'), findsNothing);
    await _tap(tester, SemanticsIds.librarySubmit);
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a cron the server refuses is said under it alone', (
    tester,
  ) async {
    final container = await _open(
      tester,
      const SchedulesScreen(),
      FakeRepository(),
    );
    await _type(tester, SemanticsIds.scheduleCron('scan'), 'whenever');
    await _tap(tester, SemanticsIds.scheduleSave('scan'));
    expect(
      _underField(SemanticsIds.scheduleCron('scan'), 'invalid cron expression'),
      findsOneWidget,
    );
    expect(container.read(shellMessagesProvider), isNull);
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a page of failing items that did not come is settled by one '
      'that does', (tester) async {
    final repo = FakeRepository()
      ..healthIssues = [
        for (var i = 0; i <= HealthIssuesController.pageSize; i++)
          HealthIssue(
            pid: 'tr-$i',
            title: 'Stray $i',
            mediaType: MediaType.music,
            rules: const ['path-mismatch'],
          ),
      ];
    final container = await _open(
      tester,
      const HealthIssuesScreen(rule: 'path-mismatch'),
      repo,
    );
    final issues = container.read(
      healthIssuesProvider('path-mismatch').notifier,
    );
    repo.healthError = _refusal;
    await issues.loadMore();
    await tester.pumpAndSettle();
    expect(_unread(container), [
      '${_l10n.healthLoadMoreFailed}\n'
          '${healthRuleName(_l10n, 'path-mismatch')}',
    ]);

    repo.healthError = null;
    await issues.loadMore();
    await tester.pumpAndSettle();
    expect(bellRows(container), isEmpty);
  });

  testWidgets('files a pass could not move are named, until a pass moves '
      'every one', (tester) async {
    const moves = OrganizePlan(
      profile: 'default',
      totalActions: 1,
      actions: [
        OrganizeAction(itemPid: 'tr-1', from: 'in/a.flac', to: 'm/a.flac'),
      ],
    );
    final repo = FakeRepository()
      ..organizePlanResult = moves
      ..organizeReportResult = const OrganizeReport(
        jobPid: 'jb-1',
        moved: 1,
        skipped: 0,
        failed: 1,
        failures: [OrganizeFailure(path: 'in/b.flac', reason: 'disk full')],
      );
    final container = await _open(tester, const OrganizeScreen(), repo);
    await _tap(tester, SemanticsIds.organizePreview);
    await _tap(tester, SemanticsIds.organizeApply);
    expect(_unread(container), hasLength(1));
    expect(_unread(container).single, endsWith('\nin/b.flac: disk full'));

    repo.organizeReportResult = const OrganizeReport(
      jobPid: 'jb-2',
      moved: 1,
      skipped: 1,
      failed: 0,
    );
    await _tap(tester, SemanticsIds.organizePreview);
    await _tap(tester, SemanticsIds.organizeApply);
    expect(bellRows(container), isEmpty);
  });

  testWidgets('a library refused once its page is behind another tab is on '
      'the bell', (tester) async {
    tester.view.physicalSize = const Size(1300, 3000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = _SlowLibrary();
    final container = await pumpWholeApp(
      tester,
      container: appContainer(repo: repo),
      disableAnimations: true,
    );
    final router = container.read(routerProvider)..go(WaxRoute.libraries);
    await tester.pumpAndSettle();
    await _type(tester, SemanticsIds.libraryName, 'NAS');
    await _type(tester, SemanticsIds.libraryPath, '/mnt/nas/music');
    await _tap(tester, SemanticsIds.librarySubmit);

    router.go(WaxRoute.music);
    await frames(tester);
    expect(
      find.byType(LibrariesScreen, skipOffstage: false),
      findsOneWidget,
      reason: 'mounted behind the other tab',
    );
    await answer(tester, repo.gate);
    expect(find.textContaining('did not answer'), findsOneWidget);
    expect(_unread(container).single, contains('did not answer'));
    await tester.pump(const Duration(seconds: 10));
    await tester.pumpAndSettle();
  });

  testWidgets('a save refused once its dialog was closed is settled by the '
      'next one', (tester) async {
    final repo = FakeRepository()
      ..putPrefsGate = Completer<void>()
      ..putPrefsError = _refusal;
    final container = await _open(
      tester,
      const Scaffold(body: ListeningSection()),
      repo,
    );
    Future<void> save() async {
      await _tap(tester, SemanticsIds.timezoneEdit);
      await tester.enterText(
        find.byKey(const Key('timezone-field')),
        'Europe/Madrid',
      );
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.timezoneSave));
      await frames(tester);
    }

    await save();
    Navigator.of(tester.element(find.byType(AlertDialog))).pop();
    await frames(tester);
    await answer(tester, repo.putPrefsGate!);
    expect(_unread(container), ['$_said\nTimezone']);

    repo.putPrefsError = null;
    await save();
    expect(repo.prefs.timezone, 'Europe/Madrid');
    expect(bellRows(container), isEmpty);
  });
}
