import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/admin/genres_screen.dart';
import 'package:waxdeck/src/admin/server_settings_screen.dart';
import 'package:waxdeck/src/admin/trash_screen.dart';
import 'package:waxdeck/src/admin/person_edit_screen.dart';
import 'package:waxdeck/src/admin/people_screen.dart';
import 'package:waxdeck/src/admin/people_sheet.dart';
import 'package:waxdeck/src/l10n/explain_error.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/player/deck_bar_host.dart';
import 'package:waxdeck/src/player/entity_star_rating_row.dart';
import 'package:waxdeck/src/player/item_star_rating_row.dart';
import 'package:waxdeck/src/playlists/playlist_screen.dart';
import 'package:waxdeck/src/radio/radio_controller.dart';
import 'package:waxdeck/src/review/review_entry_screen.dart';
import 'package:waxdeck/src/review/review_screen.dart';
import 'package:waxdeck/src/shell/commands.dart';
import 'package:waxdeck/src/shell/router.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/tools/tasks_screen.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'left_page.dart';
import 'player_host.dart';
import 'review_entry_harness.dart';

/// A refused write whose page was left while the server answered is a row
/// on the bell, not only a bar: one of each family of writes.
const _refusal = WaxDeckApiException(
  code: 'unavailable',
  message: 'the server is restarting',
);

final _said = explainError(AppLocalizationsEn(), _refusal);

class _RefusedRestore extends FakeRepository {
  final gate = Completer<void>();

  @override
  Future<void> restoreTrashEntry(String trashId) async {
    await gate.future;
    throw _refusal;
  }
}

class _RefusedGenres extends FakeRepository {
  final gate = Completer<void>();

  @override
  Future<GenreTree> putGenreTree(List<GenreNode> genres) async {
    await gate.future;
    throw _refusal;
  }
}

class _RefusedDelete extends FakeRepository {
  final gate = Completer<void>();

  @override
  Future<void> deleteUser(
    String userId, {
    String playlists = 'transfer',
  }) async {
    await gate.future;
    throw _refusal;
  }
}

class _RefusedSettings extends FakeRepository {
  final gate = Completer<void>();

  @override
  Future<AdminSettings> putAdminSettings(AdminSettingsChange change) async {
    await gate.future;
    throw _refusal;
  }
}

class _RefusedVisibility extends FakeRepository {
  final gate = Completer<void>();

  @override
  Future<Playlist> updatePlaylist(
    String pid, {
    String? name,
    String? description,
    String? visibility,
    SmartRule? rule,
  }) async {
    await gate.future;
    throw _refusal;
  }
}

class _RefusedCancel extends FakeRepository {
  final gate = Completer<void>();

  @override
  Future<ToolTask> cancelToolTask(String taskId) async {
    await gate.future;
    throw _refusal;
  }
}

class _RefusedUsers extends FakeRepository {
  final gate = Completer<void>();

  @override
  Future<void> declineJoinRequest(String requestId, {String? reason}) async {
    await gate.future;
    throw _refusal;
  }

  @override
  Future<InviteCreated> createInvite({
    String? note,
    List<String>? roles,
    LibraryAccess? libraryAccess,
    Permissions? permissions,
    bool? uploadEnabled,
    int? uploadQuotaBytes,
    int? maxUses,
    int? expiresInDays,
  }) async {
    await gate.future;
    throw _refusal;
  }

  @override
  Future<void> revokeInvite(String inviteId) async {
    await gate.future;
    throw _refusal;
  }
}

class _RefusedScan extends FakeRepository {
  final gate = Completer<void>();

  @override
  Future<Job> rescanLibrary({bool force = false}) async {
    await gate.future;
    throw _refusal;
  }
}

/// Runs the command palette's scan from whatever page this is on.
class _RunScan extends ConsumerWidget {
  const _RunScan();

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    // Watched, as the palette does: the command is an administrator's.
    final commands = ref.watch(commandRegistryProvider);
    return WaxButton(
      label: 'run',
      onPressed: () => commands
          .singleWhere((command) => command.id == 'scan-library')
          .run(context, ref),
    );
  }
}

/// The deck bar at the foot of an otherwise blank page.
const _deck = Scaffold(
  body: Align(alignment: Alignment.bottomCenter, child: DeckBarHost()),
);

/// Wide enough for the three-zone bar, the one with a star and a heart.
void _wide(WidgetTester tester) {
  tester.view.physicalSize = const Size(1400, 900);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
}

const _admin = SessionState(
  authenticated: true,
  user: WaxDeckUser(id: 'us-0', username: 'admin', roles: ['admin']),
);

void main() {
  testWidgets('a trash restore', (tester) async {
    final repo = _RefusedRestore()
      ..trashEntries.add(
        TrashEntry(
          id: 'ts-1',
          itemPid: 'tr-1',
          name: 'Music/pony.flac',
          reason: 'delete',
          sizeBytes: 1024,
          trashedAt: DateTime.utc(2026, 7, 10),
          libraryPid: 'lb-1',
          libraryName: 'music',
        ),
      );
    final container = await openPushed(tester, const TrashScreen(), repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.trashRestore('ts-1')),
    );
    await tester.pump();
    await leavePage(tester, TrashScreen);
    await answer(tester, repo.gate);

    final row = bellRows(container).single;
    expect(row.text, _said);
    expect(row.kind, NotificationKind.administration);
  });

  testWidgets('a genre save', (tester) async {
    final repo = _RefusedGenres();
    final container = await openPushed(tester, const GenreTreeScreen(), repo);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.genreAdd));
    await tester.pump();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.genreSave));
    await tester.pump();
    await leavePage(tester, GenreTreeScreen);
    await answer(tester, repo.gate);

    expect(bellWords(container), [_said]);
  });

  testWidgets('an account delete', (tester) async {
    final user = UserAccount(
      id: 'us-3',
      username: 'merry',
      roles: const ['user'],
      createdAt: DateTime.utc(2026, 7, 1),
      libraryAccess: const LibraryAccess(mode: 'all'),
    );
    final repo = _RefusedDelete()..usersById['us-3'] = user;
    tester.view.physicalSize = const Size(1200, 4000);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final container = await openPushed(
      tester,
      PersonEditScreen(user: user),
      repo,
    );

    final delete = find.bySemanticsIdentifier(SemanticsIds.userDelete);
    await tester.ensureVisible(delete);
    await tester.pumpAndSettle();
    tester.takeException();
    await tester.tap(delete);
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('user-confirm')));
    await tester.pumpAndSettle();
    await leavePage(tester, PersonEditScreen);
    await answer(tester, repo.gate);

    final row = bellRows(container).single;
    expect(row.text, _said);
    // The editor holds its account only as it was opened, so the row
    // leads to the list.
    expect(row.leadsTo, WaxRoute.people);
  });

  testWidgets('a server setting', (tester) async {
    final repo = _RefusedSettings();
    tester.view.physicalSize = const Size(1200, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final container = await openPushed(
      tester,
      const ServerSettingsScreen(),
      repo,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.settingJoinRequests),
    );
    await tester.pump();
    await leavePage(tester, ServerSettingsScreen);
    await answer(tester, repo.gate);

    expect(bellWords(container), [_said]);
  });

  testWidgets('a playlist edit', (tester) async {
    final repo = _RefusedVisibility();
    final playlist = await repo.createPlaylist(
      name: 'Road Trip',
      kind: 'static',
    );
    final container = await openPushed(
      tester,
      PlaylistScreen(pid: playlist.pid),
      repo,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistVisibility),
    );
    await tester.pumpAndSettle();
    await leavePage(tester, PlaylistScreen);
    await answer(tester, repo.gate);

    final row = bellRows(container).single;
    expect(row.text, _said);
    expect(row.kind, NotificationKind.playlists);
  });

  testWidgets('a task cancel', (tester) async {
    final repo = _RefusedCancel();
    repo.toolTasksById['tt-a'] = ToolTask(
      id: 'tt-a',
      type: 'genre-normalize',
      state: 'queued',
      createdAt: DateTime.utc(2026, 7, 1),
    );
    final container = await openPushed(
      tester,
      const TasksScreen(),
      repo,
      settles: false,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.taskCancel('tt-a')),
    );
    await tester.pump();
    await leavePage(tester, TasksScreen);
    await answer(tester, repo.gate);

    final row = bellRows(container).single;
    expect(row.text, _said);
    expect(row.kind!.token, 'tasks');
    expect(row.kind!.location, WaxRoute.tasks);
  });

  testWidgets('a star', (tester) async {
    const pid = 'tr-01JZX5N8QW3F4V9T2B7KD3M9R6';
    final gate = Completer<void>();
    final repo = FakeRepository()
      ..mutationGate = gate.future
      ..playStateError = const WaxDeckApiException(
        code: 'forbidden',
        message: 'not yours to star',
        statusCode: 403,
      );
    final container = await openPushed(
      tester,
      const Scaffold(
        body: ItemStarRatingRow(pid: pid, title: 'So What'),
      ),
      repo,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.starButton('')));
    await tester.pump();
    await leavePage(tester, ItemStarRatingRow);
    await answer(tester, gate);

    expect(bellWords(container), [AppLocalizationsEn().playerRatingFailed]);
  });

  testWidgets('two songs and an album, one row that says which', (
    tester,
  ) async {
    const song = 'tr-01JZX5N8QW3F4V9T2B7KD3M9R6';
    const album = 'al-01JZX5N8QW3F4V9T2B7KDEXAMPLE';
    final repo = FakeRepository();
    final container = await openPushed(
      tester,
      const Scaffold(
        body: Column(
          children: [
            ItemStarRatingRow(pid: song, title: 'So What'),
            EntityStarRatingRow(
              pid: album,
              title: 'Kind of Blue',
              label: 'album',
            ),
          ],
        ),
      ),
      repo,
    );
    Future<void> tap(String id) async {
      await tester.tap(find.bySemanticsIdentifier(id));
      await tester.pumpAndSettle();
    }

    repo.playStateError = const WaxDeckApiException(
      code: 'transport',
      message: 'away',
    );
    await tap(SemanticsIds.starButton(''));
    await tap(SemanticsIds.rating('', 4));
    await tap(SemanticsIds.rating('entity-', 5));
    final said = AppLocalizationsEn().playerRatingFailed;
    expect(reportedOnBell(container), [
      '$said (3 times)\nKind of Blue: Rating\nSo What: Rating\nSo What: Star',
    ]);

    repo.playStateError = null;
    await tap(SemanticsIds.rating('', 4));
    expect(reportedOnBell(container), [
      '$said (2 times)\nKind of Blue: Rating\nSo What: Star',
    ]);
  });

  testWidgets('a refused decline leads to the requests', (tester) async {
    final repo = _RefusedUsers()..fileJoinRequest('wormtongue');
    final container = await openPushed(
      tester,
      const PeopleScreen(show: PeopleShow.requests),
      repo,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.requestDecline('jr-FAKE0')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.requestDeclineConfirm),
    );
    await frames(tester);
    Navigator.of(tester.element(find.byType(AlertDialog))).pop();
    await frames(tester);
    await leavePage(tester, PeopleScreen);
    await answer(tester, repo.gate);

    expect(bellRows(container).single.location, WaxRoute.peopleRequests);
  });

  testWidgets('a refused invite leads to the invites', (tester) async {
    final repo = _RefusedUsers();
    final container = await openPushed(
      tester,
      const PeopleScreen(show: PeopleShow.invites),
      repo,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.personAdd));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.inviteCreate));
    await frames(tester);
    Navigator.of(tester.element(find.byType(PeopleSheet))).pop();
    await frames(tester);
    await leavePage(tester, PeopleScreen);
    await answer(tester, repo.gate);

    expect(bellRows(container).single.location, WaxRoute.peopleInvites);
  });

  testWidgets('a refused revoke leads to the invites', (tester) async {
    final repo = _RefusedUsers();
    repo.invitesById['iv-1'] = Invite(
      id: 'iv-1',
      note: 'Old invite',
      roles: const ['user'],
      maxUses: 5,
      usedCount: 2,
      createdAt: DateTime.utc(2026, 7, 1),
    );
    final container = await openPushed(
      tester,
      const PeopleScreen(show: PeopleShow.invites),
      repo,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.inviteMenu('iv-1')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(
        SemanticsIds.inviteMenuAction('revoke', 'iv-1'),
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.inviteConfirm));
    await frames(tester);
    await leavePage(tester, PeopleScreen);
    await answer(tester, repo.gate);

    expect(bellRows(container).single.location, WaxRoute.peopleInvites);
  });

  testWidgets('a star from the deck bar leads to the player', (tester) async {
    _wide(tester);
    const pid = 'tr-01JZX5N8QW3F4V9T2B7KD3M9R6';
    final gate = Completer<void>();
    final repo = FakeRepository(items: [testItem(pid)])
      ..mutationGate = gate.future
      ..playStateError = _refusal;
    final container = await openPushed(tester, _deck, repo, settles: false);
    PlayerHarness(container).play([testItem(pid)]);
    await frames(tester);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.deckStar));
    await tester.pump();
    await leavePage(tester, DeckBarHost);
    await answer(tester, gate);

    expect(bellRows(container).single.location, WaxRoute.nowPlaying);
  });

  testWidgets("a heart from the deck bar leads to the saved songs", (
    tester,
  ) async {
    _wide(tester);
    final gate = Completer<void>();
    final station = RadioStation(
      pid: 'ra-1',
      name: 'Coastal FM',
      streamUrl: 'https://radio.example/stream',
      createdAt: DateTime.utc(2026, 7, 1),
    );
    final repo = FakeRepository()
      ..saveSongGate = gate.future
      ..saveSongError = _refusal
      ..radioStationsByPid[station.pid] = station
      ..radioNowPlaying[station.pid] = 'Salt Harbour - The Bree Trio';
    final container = await openPushed(tester, _deck, repo, settles: false);
    unawaited(container.read(radioPlaybackProvider.notifier).play(station));
    await frames(tester);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.deckSaveSong));
    await tester.pump();
    await leavePage(tester, DeckBarHost);
    await answer(tester, gate);

    final row = bellRows(container).single;
    expect(row.location, WaxRoute.radioSaved);
  });

  testWidgets('a scan from the command palette leads to the console', (
    tester,
  ) async {
    final repo = _RefusedScan()..sessionState = _admin;
    final container = await openPushed(tester, const _RunScan(), repo);

    await tester.tap(find.text('run'));
    await tester.pump();
    await leavePage(tester, _RunScan);
    await answer(tester, repo.gate);

    expect(bellRows(container).single.location, WaxRoute.admin);
  });

  testWidgets('a search run again on a review entry', (tester) async {
    tester.view.physicalSize = const Size(700, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final gate = Completer<void>();
    final repo = reviewRepoWith(
      reviewDetail(
        identifyOverride: const ReviewOverride(artist: 'Nas'),
        candidates: const [],
      ),
    )..reidentifyGate = gate;
    final container = await openPushed(
      tester,
      const ReviewEntryScreen(entryId: 'rv-1'),
      repo,
    );

    repo.reviewError = _refusal;
    final submit = find.bySemanticsIdentifier(
      SemanticsIds.reviewIdentifySubmit,
    );
    await Scrollable.ensureVisible(tester.element(submit), alignment: 0.5);
    await tester.pumpAndSettle();
    await tester.tap(submit);
    await frames(tester);
    await leavePage(tester, ReviewEntryScreen);
    await answer(tester, gate);

    final row = bellRows(container).single;
    expect(row.text, _refusal.message);
    expect(row.location, WaxRoute.reviewEntry('rv-1'));
    expect(row.kind, NotificationKind.reviewQueue);
  });

  // A sheet opens on its tab's own navigator, so the sidebar beside it
  // still works, and the tab it is on can be left with it up.
  testWidgets('a sheet whose tab was left for another', (tester) async {
    tester.view.physicalSize = const Size(1400, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final gate = Completer<void>();
    final container = await pumpWholeApp(
      tester,
      container: appContainer(
        repo: FakeRepository(sessionState: _admin)
          ..createInviteGate = gate
          ..createInviteError = _refusal,
      ),
      disableAnimations: true,
    );
    container.read(routerProvider).go(WaxRoute.peopleInvites);
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.personAdd));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.inviteCreate));
    await frames(tester);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.navDestination('music')),
    );
    await frames(tester);
    await answer(tester, gate);

    expect(find.byType(PeopleSheet), findsNothing);
    expect(bellRows(container).single.text, _said);
  });

  testWidgets('a failed lookup run again on a review entry', (tester) async {
    tester.view.physicalSize = const Size(700, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final gate = Completer<void>();
    final repo = reviewRepoWith(
      reviewDetail(identifyFailure: 'exhausted', candidates: const []),
    )..reidentifyGate = gate;
    final container = await openPushed(
      tester,
      const ReviewEntryScreen(entryId: 'rv-1'),
      repo,
    );

    repo.reviewError = _refusal;
    await tester.tap(find.text(AppLocalizationsEn().reviewSearchAgain));
    await frames(tester);
    await leavePage(tester, ReviewEntryScreen);
    await answer(tester, gate);

    final row = bellRows(container).single;
    expect(row.text, _said);
    expect(row.location, WaxRoute.reviewEntry('rv-1'));
    expect(row.kind, NotificationKind.reviewQueue);
  });

  for (final (name, option) in [
    ('a matching mode', SemanticsIds.matchingOption('lb-1', 'review')),
    ('the singles switch', SemanticsIds.matchingSingles('lb-1')),
  ]) {
    testWidgets(name, (tester) async {
      tester.view.physicalSize = const Size(700, 1400);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final gate = Completer<void>();
      final repo = FakeRepository(sessionState: _admin)
        ..setLibraryMatchingGate = gate
        ..setLibraryMatchingError = _refusal;
      repo.libraries.add(const LibraryInfo(pid: 'lb-1', name: 'Music'));
      final container = await openPushed(tester, const ReviewScreen(), repo);

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.matchingMenu));
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(option));
      await tester.pumpAndSettle();
      await leavePage(tester, ReviewScreen);
      await answer(tester, gate);

      final row = bellRows(container).single;
      expect(row.text, _said);
      expect(row.location, WaxRoute.review);
      expect(row.kind, NotificationKind.reviewQueue);
    });
  }
}
