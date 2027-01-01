import 'dart:async';
import 'dart:io';

import 'package:flutter/gestures.dart' show kLongPressTimeout;
import 'package:flutter/rendering.dart' show RenderParagraph;
import 'package:flutter/semantics.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:intl/date_symbol_data_local.dart';
import 'package:waxdeck/src/playlists/playlist_play.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/diagnostics/defect_log.dart';
import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/playlists/add_to_playlist_sheet.dart';
import 'package:waxdeck/src/playlists/playlist_create.dart';
import 'package:waxdeck/src/playlists/playlist_screen.dart';
import 'package:waxdeck/src/playlists/playlists_screen.dart';
import 'package:waxdeck/src/playlists/rule_editor_screen.dart';
import 'package:waxdeck/src/playlists/rule_vocabulary.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/playlists/playlists_controller.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/shell/async_sliver_face.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/uploads/file_picker_port.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'bundled_type.dart';
import 'dialog_surface.dart';
import 'entity_header_bar.dart';
import 'fakes.dart';
import 'left_page.dart';
import 'player_host.dart';
import 'scroll_lane.dart';
import 'secondary_click.dart';
import 'wax_finders.dart';

const _track = ItemSummary(
  pid: 'tr-01JZX5N8QW3F4V9T2B7KD3M9R6',
  mediaType: MediaType.music,
  title: 'Prancing Pony Blues',
  artist: 'The Bree Trio',
  durationMs: 214000,
);

const _second = ItemSummary(
  pid: 'tr-01JZX5N8QW3F4V9T2B7KD3M9R7',
  mediaType: MediaType.music,
  title: 'Barliman Reel',
  artist: 'The Bree Trio',
  durationMs: 180000,
);

const _third = ItemSummary(
  pid: 'tr-01JZX5N8QW3F4V9T2B7KD3M9R8',
  mediaType: MediaType.music,
  title: 'Weathertop Waltz',
  artist: 'The Bree Trio',
  durationMs: 150000,
);

/// The port is real on the host running these tests, so pin it: null hides
/// every pick affordance, a fake proves one shows.
ProviderContainer _container(
  FakeRepository repo, {
  FilePickerPort? picker,
  FakeArtworkStore? artwork,
  bool signedIn = false,
}) => appContainer(
  repo: repo,
  artwork: artwork,
  extra: [
    filePickerProvider.overrideWithValue(picker),
    if (signedIn) signedInAccountProvider.overrideWith((ref) => 'us-1'),
  ],
);

/// Mounts [screen] over [repo] and settles. Every screen here is pushed in
/// the app, and some pop themselves on save or delete, so it mounts with
/// `pushed: true`.
Future<ProviderContainer> _pump(
  WidgetTester tester,
  FakeRepository repo,
  Widget screen, {
  FilePickerPort? picker,
  FakeArtworkStore? artwork,
  bool signedIn = false,
}) => pumpApp(
  tester,
  screen,
  container: _container(
    repo,
    picker: picker,
    artwork: artwork,
    signedIn: signedIn,
  ),
  pushed: true,
);

/// Playlist listings that fail as a restarting server's do while [down].
class _ListsDown extends FakeRepository {
  _ListsDown() : super(items: const [_track]);

  var down = true;

  @override
  Future<PlaylistPage> listPlaylists({
    String? cursor,
    int? limit,
    String? containsItem,
  }) async {
    if (down) {
      throw const WaxDeckApiException(
        code: 'internal',
        message: 'boom',
        statusCode: 500,
      );
    }
    return super.listPlaylists(
      cursor: cursor,
      limit: limit,
      containsItem: containsItem,
    );
  }
}

/// A repository whose rule previews fail with [error] while it is set.
class _PreviewFails extends FakeRepository {
  _PreviewFails(this.error) : super(items: const [_track]);

  Object? error;

  @override
  Future<PlaylistPreview> previewSmartRule(SmartRule rule, {int? limit}) async {
    if (error case final failure?) throw failure;
    return super.previewSmartRule(rule, limit: limit);
  }
}

/// Mounts the rule editor over a repository whose previews fail, in
/// whatever layout the view is set to, and checks what it says at each
/// turn: the headline over the count says the preview failed rather than
/// that it is pending, and the pane's sentence says why, announced as it
/// appears.
Future<void> _expectRefusedPreviews(WidgetTester tester) async {
  final semantics = tester.ensureSemantics();
  final repo = _PreviewFails(
    const WaxDeckApiException(
      code: 'invalid-request',
      message: 'rating takes a whole number',
      statusCode: 400,
    ),
  );
  await _pump(tester, repo, const RuleEditorScreen(createName: 'Refused'));
  final headline = find.descendant(
    of: find.bySemanticsIdentifier(SemanticsIds.rulePreviewTotal),
    matching: find.text('Preview unavailable'),
  );
  Future<void> askAgain() async {
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddCondition));
    await tester.pump(const Duration(seconds: 1));
    await tester.pumpAndSettle();
  }

  await tester.pump(const Duration(seconds: 1));
  await tester.pumpAndSettle();
  expect(find.text('rating takes a whole number'), findsOneWidget);
  expect(
    tester
        .getSemantics(find.text('rating takes a whole number'))
        .flagsCollection
        .isLiveRegion,
    isTrue,
    reason: 'a screen reader hears why without moving to the pane',
  );
  expect(find.text('Working it out\u2026'), findsNothing);
  expect(headline, findsOneWidget);
  expect(find.text('Preview pending'), findsNothing);

  // Any other failure reads from the table, not from the server.
  repo.error = const WaxDeckApiException(
    code: 'internal',
    message: 'boom',
    statusCode: 500,
  );
  await askAgain();
  expect(
    find.text('The server ran into a problem it could not handle.'),
    findsOneWidget,
  );
  expect(
    tester
        .getSemantics(
          find.text('The server ran into a problem it could not handle.'),
        )
        .flagsCollection
        .isLiveRegion,
    isTrue,
  );
  expect(find.text('boom'), findsNothing);
  expect(find.text('rating takes a whole number'), findsNothing);
  expect(headline, findsOneWidget);

  // An answer takes the failure away.
  repo
    ..error = null
    ..previewResult = const PlaylistPreview(items: [_track], total: 3);
  await askAgain();
  expect(find.text('Matches 3 items'), findsOneWidget);
  expect(headline, findsNothing);
  expect(
    find.text('The server ran into a problem it could not handle.'),
    findsNothing,
  );
  // Disposed here rather than in a teardown: the framework verifies
  // handles before teardowns run.
  semantics.dispose();
}

/// A picker that resolves pickFile to one fixed image.
class _CoverPicker implements FilePickerPort {
  _CoverPicker(this.image);

  final PickedAudioFile? image;

  @override
  bool get canPickFolders => false;

  @override
  Future<List<PickedAudioFile>> pickAudioFiles({
    String audioLabel = '',
    String anyLabel = '',
    UploadFormatSets formats = const UploadFormatSets(),
  }) async => const [];

  @override
  Future<FolderPick> pickAudioFolder({
    UploadFormatSets formats = const UploadFormatSets(),
  }) async => const FolderPick();

  @override
  Future<PickedAudioFile?> pickFile({
    required Set<String> extensions,
    required String label,
    String anyLabel = '',
  }) async => image;
}

/// A playlist carrying a cover. The wire says only that one exists; the
/// repository layer turns that into the art endpoint's URL under the
/// playlist's own pid.
Playlist _covered({
  String pid = 'pl-COVERED',
  String? artUrl = '/api/v1/items/pl-COVERED/art',
}) => Playlist(
  pid: pid,
  name: 'Covered',
  kind: 'static',
  visibility: 'private',
  ownerName: 'me',
  isOwner: true,
  itemCount: 1,
  artUrl: artUrl,
  createdAt: DateTime.utc(2026),
  updatedAt: DateTime.utc(2026),
);

/// Somebody else's shared list, which this caller may open and not edit.
Playlist _theirs({String pid = 'pl-THEIRS'}) => Playlist(
  pid: pid,
  name: 'House Mix',
  kind: 'static',
  visibility: 'shared',
  ownerName: 'Rosie',
  isOwner: false,
  itemCount: 1,
  createdAt: DateTime.utc(2026),
  updatedAt: DateTime.utc(2026),
);

/// The container the pumped tree is running in, for a test that has to
/// invalidate a provider from outside the widgets.
ProviderContainer _containerOf(WidgetTester tester) =>
    ProviderScope.containerOf(tester.element(find.byType(WaxScaffold).first));

/// A card's play and shuffle of the playlist [pid].
class _PlayCard extends ConsumerWidget {
  const _PlayCard(this.pid);

  final String pid;

  @override
  Widget build(BuildContext context, WidgetRef ref) => Column(
    children: [
      for (final shuffle in const [false, true])
        WaxButton(
          label: shuffle ? 'shuffle' : 'play',
          onPressed: () =>
              unawaited(playPlaylistPid(ref, pid, shuffle: shuffle)),
        ),
    ],
  );
}

/// A list of the caller's own, or one shared with them.
Playlist _named(String pid, String name, {int day = 1, bool mine = true}) =>
    Playlist(
      pid: pid,
      name: name,
      kind: 'static',
      visibility: mine ? 'private' : 'shared',
      ownerName: mine ? 'me' : 'Rosie',
      isOwner: mine,
      itemCount: 1,
      createdAt: DateTime.utc(2026),
      updatedAt: DateTime.utc(2026, 1, day),
    );

void main() {
  testWidgets('a list past one page shows every row', (tester) async {
    final repo = FakeRepository();
    for (var i = 1; i <= 201; i++) {
      final at = '$i'.padLeft(3, '0');
      repo.playlistsByPid['pl-$at'] = _named('pl-$at', 'List $at');
    }
    await _pump(tester, repo, const PlaylistsScreen());

    expect(find.text('201 playlists'), findsOneWidget);
    await tester.scrollUntilVisible(
      find.text('List 201'),
      600,
      scrollable: find.byType(Scrollable).first,
    );
    expect(find.text('List 201'), findsOneWidget);
  });

  testWidgets('Recently changed leads with the playlist changed last', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(900, 1800);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository();
    for (final list in <Playlist>[
      _named('pl-a', 'Ale'),
      _named('pl-b', 'Barley', day: 9),
      _named('pl-c', 'Cellar', day: 5, mine: false),
      _named('pl-d', 'Dregs', day: 20, mine: false),
    ]) {
      repo.playlistsByPid[list.pid] = list;
    }
    await _pump(tester, repo, const PlaylistsScreen());
    List<String> drawn() => <String>[
      for (final card in tester.widgetList<MediaCard>(find.byType(MediaCard)))
        card.data.title,
    ];
    expect(drawn(), <String>['Ale', 'Barley', 'Cellar', 'Dregs']);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.listSort('playlists')),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.listSortOption('updated')),
    );
    await tester.pumpAndSettle();

    expect(drawn(), <String>['Barley', 'Ale', 'Dregs', 'Cellar']);
    expect(repo.prefs.listOrders, <String, String>{'playlists': 'updated'});
  });

  for (final road in const ['its Play', 'a row']) {
    testWidgets('a play refused from a card is settled by $road on the page '
        'its row leads to', (tester) async {
      tester.view.physicalSize = const Size(1300, 1200);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final repo = FakeRepository(items: const [_track]);
      final list = await repo.createPlaylist(
        name: 'Morning',
        kind: 'static',
        itemPids: [_track.pid],
      );
      final container = _container(repo, signedIn: true);
      await mountApp(tester, _PlayCard(list.pid), container: container);
      repo.getPlaylistError = const WaxDeckApiException(
        code: 'transport',
        message: 'away',
      );
      await tester.tap(find.text('play'));
      await tester.pumpAndSettle();
      expect(bellRows(container), hasLength(1));

      repo.getPlaylistError = null;
      await leaveScreen(tester, container);
      await mountApp(
        tester,
        PlaylistScreen(pid: list.pid),
        container: container,
      );
      await tester.pumpAndSettle();
      await tester.tap(
        road == 'a row'
            ? find.text(_track.title)
            : find.bySemanticsIdentifier(SemanticsIds.entityPlay),
      );
      await frames(tester);
      expect(container.read(queueControllerProvider).pids, [_track.pid]);
      expect(bellRows(container), isEmpty);
      container.read(queueControllerProvider.notifier).clear();
      await tester.pumpAndSettle();
    });
  }

  testWidgets('a playlist whose tracks are all gone says so from its card, '
      'which is no play', (tester) async {
    final repo = FakeRepository();
    final list = await repo.createPlaylist(name: 'Morning', kind: 'static');
    final container = _container(repo, signedIn: true);
    await mountApp(tester, _PlayCard(list.pid), container: container);
    for (final press in const ['play', 'shuffle']) {
      await tester.tap(find.text(press));
      await tester.pumpAndSettle();
      expect(bellWords(container), ['There is nothing to play in Morning.']);
    }
  });

  testWidgets('a deleted playlist takes what was said of it with it', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(1300, 1200);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository(items: const [_track]);
    final list = await repo.createPlaylist(
      name: 'Morning',
      kind: 'static',
      itemPids: [_track.pid],
    );
    final other = await repo.createPlaylist(name: 'Evening', kind: 'static');
    final container = await openPushed(tester, const PlaylistsScreen(), repo);
    for (final pid in [list.pid, other.pid]) {
      keepProblems(container, ShellChannel.playlists, [
        for (final verb in const [
          'edit',
          'visibility',
          'delete',
          'm3u',
          'nsp',
          'portable',
          'cover',
          'cover-reset',
          'reorder',
          'rule',
          'remove:tr-1',
          'add:tr-1',
        ])
          '$verb:$pid',
      ]);
      keepProblems(container, ShellChannel.playlistSync, [
        '${SemanticsIds.playlistSyncSave}:$pid',
        '${SemanticsIds.playlistSyncNow}:$pid',
        '${SemanticsIds.playlistSyncPreview}:$pid',
        '${SemanticsIds.playlistSyncUnbind}:$pid',
        'past-cap:$pid',
      ]);
      keepProblems(container, ShellChannel.playback, [pid]);
      keepProblems(container, ShellChannel.pins, [pid]);
      keepProblems(container, ShellChannel.shares, [pid]);
    }
    final held = bellWords(container);

    await rightClick(
      tester,
      find.bySemanticsIdentifier(SemanticsIds.playlist(list.pid)),
    );
    await tester.pumpAndSettle();
    final delete = find.bySemanticsIdentifier(SemanticsIds.playlistDelete);
    await tester.ensureVisible(delete);
    await tester.pumpAndSettle();
    await tester.tap(delete);
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistDeleteConfirm),
    );
    await tester.pumpAndSettle();
    expect(repo.playlistsByPid.keys, [other.pid]);
    expect(bellWords(container), [
      for (final words in held)
        if (words.endsWith(other.pid)) words,
    ]);
  });

  testWidgets('a refresh redraws the playlists it already has', (tester) async {
    // Through the shared face, which decides from the value rather than
    // from the state's runtime type: a reload carries what it had, and a
    // switch on the type blanks the screen the reader was reading.
    final repo = FakeRepository(items: const [_track]);
    await repo.createPlaylist(name: 'Road Trip', kind: 'static');
    await _pump(tester, repo, const PlaylistsScreen());
    expect(find.byType(AsyncSliverFace<List<Playlist>>), findsOneWidget);
    expect(find.text('Road Trip'), findsOneWidget);

    final gate = Completer<void>();
    repo.listPlaylistsGate = gate;
    _containerOf(tester).invalidate(playlistsProvider);
    await tester.pump();
    await tester.pump();

    expect(find.text('Road Trip'), findsOneWidget);
    expect(
      find.byType(SkeletonShapes),
      findsNothing,
      reason: 'a reload must not blank the list it already holds',
    );
    gate.complete();
    repo.listPlaylistsGate = null;
    await tester.pumpAndSettle();
  });

  testWidgets('a playlist redraws its members through a refresh', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    final playlist = await repo.createPlaylist(
      name: 'Road Trip',
      kind: 'static',
      itemPids: [_track.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: playlist.pid));
    expect(find.byType(AsyncSliverFace<PlaylistView>), findsOneWidget);
    expect(find.text('Prancing Pony Blues'), findsOneWidget);

    final gate = Completer<void>();
    repo.getPlaylistGate = gate;
    _containerOf(tester).invalidate(playlistDetailProvider(playlist.pid));
    await tester.pump();
    await tester.pump();

    expect(find.text('Prancing Pony Blues'), findsOneWidget);
    expect(find.byType(SkeletonShapes), findsNothing);
    gate.complete();
    repo.getPlaylistGate = null;
    await tester.pumpAndSettle();
  });

  testWidgets('members wear their play counts, tracks only, from a read of '
      'the window drawn, and a refresh reads none again', (tester) async {
    // Heard all the same, but an episode and a book part are not tracks,
    // and only a track carries a count.
    final members = <ItemSummary>[
      testItem('ep-heard', mediaType: MediaType.podcast, title: 'Episode'),
      testItem('bk-heard', mediaType: MediaType.audiobook, title: 'Part'),
      for (var i = 0; i < 58; i++)
        testItem('tr-${i.toString().padLeft(3, '0')}', title: 'Track $i'),
    ];
    final repo = FakeRepository(items: members)
      ..finishedPids.addAll(<String>['ep-heard', 'bk-heard', 'tr-000']);
    final playlist = await repo.createPlaylist(
      name: 'Mixed',
      kind: 'static',
      itemPids: <String>[for (final member in members) member.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: playlist.pid));

    // Sixty members, and only the first window's rows are built.
    expect(repo.playStateBatches.map((batch) => batch.length), <int>[50]);
    MediaTileData row(String title) => tester
        .widgetList<MediaListRow>(find.byType(MediaListRow))
        .singleWhere((row) => row.data.title == title)
        .data;
    expect(row('Track 0').playCount, 1);
    expect(row('Track 0').playCountLabel, 'played once');
    expect(row('Track 1').playCount, 0);
    expect(row('Track 1').playCountLabel, isNull);
    expect(row('Episode').playCount, isNull);
    expect(row('Part').playCount, isNull);

    // The same members again are the same windows, already answered.
    final gate = Completer<void>();
    repo.getPlaylistGate = gate;
    _containerOf(tester).invalidate(playlistDetailProvider(playlist.pid));
    await tester.pump();
    await tester.pump();
    gate.complete();
    repo.getPlaylistGate = null;
    await tester.pumpAndSettle();

    expect(repo.playStateBatches, hasLength(1));
    expect(row('Track 0').playCount, 1);
  });

  testWidgets('a smart list reads the counts of the window it draws, not of '
      'every member', (tester) async {
    final members = <ItemSummary>[
      for (var i = 0; i < 60; i++)
        testItem('tr-${i.toString().padLeft(3, '0')}', title: 'Track $i'),
    ];
    final repo = FakeRepository(items: members)
      ..finishedPids.add('tr-002')
      ..previewResult = PlaylistPreview(items: members, total: 60);
    final created = await repo.createPlaylist(
      name: 'Everything',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'genre', op: 'is', value: 'Rock'),
        ]),
      ),
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    expect(repo.playStateBatches, <List<String>>[
      <String>[for (final member in members.take(50)) member.pid],
    ]);
    expect(
      tester
          .widgetList<MediaListRow>(find.byType(MediaListRow))
          .singleWhere((row) => row.data.title == 'Track 2')
          .data
          .playCount,
      1,
    );
  });

  testWidgets('removing the first member reads again only the window drawn, '
      'and every count drawn stays through the read', (tester) async {
    // Windows are positional, so a removal at the top moves every row
    // into a window not yet read.
    final members = <ItemSummary>[
      for (var i = 0; i < 60; i++)
        testItem('tr-${i.toString().padLeft(3, '0')}', title: 'Track $i'),
    ];
    const heard = <String>['Track 1', 'Track 3', 'Track 5'];
    final repo = FakeRepository(items: members)
      ..finishedPids.addAll(<String>['tr-001', 'tr-003', 'tr-005']);
    final playlist = await repo.createPlaylist(
      name: 'Long',
      kind: 'static',
      itemPids: <String>[for (final member in members) member.pid],
    );
    // Tall enough that the heard rows are on screen, short of row fifty.
    tester.view.physicalSize = const Size(800, 1200);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await _pump(tester, repo, PlaylistScreen(pid: playlist.pid));
    expect(repo.playStateBatches, hasLength(1));
    Iterable<int?> counts() => <int?>[
      for (final title in heard)
        tester
            .widgetList<MediaListRow>(find.byType(MediaListRow))
            .singleWhere((row) => row.data.title == title)
            .data
            .playCount,
    ];
    expect(counts(), <int>[1, 1, 1]);

    final gate = Completer<void>();
    repo.playStatesGate = gate;
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistEntryRemove(0)),
    );
    for (var frame = 0; frame < 4; frame++) {
      await tester.pump();
      expect(counts(), <int>[1, 1, 1], reason: 'frame $frame');
    }
    expect(find.text('1'), findsNWidgets(3), reason: 'still drawn');

    gate.complete();
    repo.playStatesGate = null;
    await tester.pumpAndSettle();
    expect(find.text('Track 0'), findsNothing);
    // The members now at 0..49, the drawn window; not the one past it.
    expect(repo.playStateBatches.skip(1), <List<String>>[
      <String>[for (final member in members.skip(1).take(50)) member.pid],
    ]);
    expect(counts(), <int>[1, 1, 1]);
  });

  testWidgets('a move over the line between two windows reads both again, '
      'and every count drawn stays through the read', (tester) async {
    // Windows are positional, so the move changes what both of them hold.
    final members = <ItemSummary>[
      for (var i = 0; i < 60; i++)
        testItem('tr-${i.toString().padLeft(3, '0')}', title: 'Track $i'),
    ];
    const heard = <String>['Track 10', 'Track 49', 'Track 50', 'Track 55'];
    final repo = FakeRepository(items: members)
      ..finishedPids.addAll(<String>['tr-010', 'tr-049', 'tr-050', 'tr-055']);
    final playlist = await repo.createPlaylist(
      name: 'Long',
      kind: 'static',
      itemPids: <String>[for (final member in members) member.pid],
    );
    // Tall enough that every row is built, so both windows are drawn.
    tester.view.physicalSize = const Size(800, 4800);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await _pump(tester, repo, PlaylistScreen(pid: playlist.pid));
    expect(repo.playStateBatches.map((batch) => batch.length), <int>[50, 10]);
    Iterable<MediaTileData> rows() => tester
        .widgetList<MediaListRow>(find.byType(MediaListRow))
        .map((row) => row.data);
    Iterable<int?> counts() => <int?>[
      for (final title in heard)
        rows().singleWhere((row) => row.title == title).playCount,
    ];
    String titleAt(int index) => rows()
        .singleWhere(
          (row) => row.semanticsId == SemanticsIds.playlistEntry(index),
        )
        .title;
    expect(counts(), <int>[1, 1, 1, 1]);

    final gate = Completer<void>();
    repo.playStatesGate = gate;
    // Row fifty up one, as a screen reader moves it.
    final row = tester.widget<Semantics>(
      find
          .ancestor(
            of: find.bySemanticsIdentifier(SemanticsIds.playlistEntry(50)),
            matching: find.byWidgetPredicate(
              (widget) =>
                  widget is Semantics &&
                  widget.properties.customSemanticsActions != null,
            ),
          )
          .first,
    );
    row.properties.customSemanticsActions!.entries
        .singleWhere((action) => action.key.label == 'Move up')
        .value();
    for (var frame = 0; frame < 6; frame++) {
      await tester.pump();
      expect(counts(), <int>[1, 1, 1, 1], reason: 'frame $frame');
    }
    expect(titleAt(49), 'Track 50', reason: 'the new order is drawn');
    expect(repo.playStateBatches, hasLength(4), reason: 'both read again');

    gate.complete();
    repo.playStatesGate = null;
    await tester.pumpAndSettle();
    final order = <String>[for (final member in members) member.pid]
      ..insert(49, 'tr-050');
    order.removeAt(51);
    expect(
      repo.playStateBatches.skip(2),
      unorderedEquals(<List<String>>[
        order.take(50).toList()..sort(),
        order.skip(50).toList()..sort(),
      ]),
    );
    expect(counts(), <int>[1, 1, 1, 1]);
  });

  testWidgets('the header row is one action bar with the playlist menu', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    final playlist = await repo.createPlaylist(
      name: 'Road Trip',
      kind: 'static',
      itemPids: [_track.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: playlist.pid));

    expectHeaderOnActionBar();
    for (final id in <String>[
      SemanticsIds.entityPlay,
      SemanticsIds.entityShuffle,
      SemanticsIds.playlistOverflow,
    ]) {
      expect(inActionBar(id), findsOneWidget, reason: id);
    }
  });

  testWidgets('lists playlists and opens the detail screen', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    await repo.createPlaylist(
      name: 'Road Trip',
      kind: 'static',
      itemPids: [_track.pid],
    );
    await _pump(tester, repo, const PlaylistsScreen());

    expect(find.text('Road Trip'), findsOneWidget);
    await tester.tap(find.text('Road Trip'));
    await tester.pumpAndSettle();

    expect(find.text('Prancing Pony Blues'), findsOneWidget);
    // The header says what the list is, how much is in it, and how long
    // it runs, summed from the members the wire never totals.
    expect(
      find.textContaining('Manual playlist · 1 item · 3 min'),
      findsOneWidget,
    );
  });

  testWidgets('a playlist card opens its menu, owner rows for the owner', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    final mine = await repo.createPlaylist(
      name: 'Road Trip',
      kind: 'static',
      itemPids: [_track.pid],
    );
    repo.playlistsByPid['pl-THEIRS'] = _theirs();
    repo.playlistMembers['pl-THEIRS'] = [_track.pid];
    await _pump(tester, repo, const PlaylistsScreen());

    await rightClick(
      tester,
      find.bySemanticsIdentifier(SemanticsIds.playlist(mine.pid)),
    );
    for (final row in const <String>[
      'Play',
      'Shuffle',
      'Pin playlist to Home',
      'Share link',
      'Edit details',
      'Delete',
    ]) {
      expect(find.text(row), findsOneWidget, reason: row);
    }
    await tester.tapAt(const Offset(5, 5));
    await tester.pumpAndSettle();

    await rightClick(
      tester,
      find.bySemanticsIdentifier(SemanticsIds.playlist('pl-THEIRS')),
    );
    expect(find.text('Pin playlist to Home'), findsOneWidget);
    expect(find.text('Edit details'), findsNothing);
    expect(find.text('Delete'), findsNothing);
  });

  testWidgets('a playlist made in a dialog dismissed as it saves leaves the '
      'page under it up', (tester) async {
    // Answered while the dialog is on its way out, still mounted: nothing
    // is gone to, and the list exists all the same.
    final gate = Completer<void>();
    final repo = FakeRepository(items: const [_track])
      ..createPlaylistGate = gate;
    await _pump(
      tester,
      repo,
      Builder(
        builder: (context) => Center(
          child: WaxButton(
            label: 'Open',
            onPressed: () => unawaited(showCreatePlaylistDialog(context)),
          ),
        ),
      ),
    );
    await tester.tap(find.text('Open'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistNameField),
      'Road Trip',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistCreateConfirm),
    );
    await tester.pump();

    await tester.tapAt(const Offset(4, 4));
    await tester.pump();
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(find.text('Open'), findsOneWidget);
    expect(find.byType(PlaylistScreen), findsNothing);
    expect(
      repo.playlistsByPid.values.where((p) => p.name == 'Road Trip'),
      hasLength(1),
    );
  });

  for (final gone in <bool>[false, true]) {
    testWidgets('a playlist made in a dialog dismissed while it saves, then '
        'refused, is said in the shell '
        '${gone ? 'once the dialog has gone' : 'as it leaves'}', (
      tester,
    ) async {
      final gate = Completer<void>();
      final repo = FakeRepository(items: const [_track])
        ..createPlaylistGate = gate
        ..createPlaylistError = const WaxDeckApiException(
          code: 'invalid-request',
          message: 'a playlist name is at most 200 characters',
        );
      final container = await _pump(
        tester,
        repo,
        Builder(
          builder: (context) => Center(
            child: WaxButton(
              label: 'Open',
              onPressed: () => unawaited(showCreatePlaylistDialog(context)),
            ),
          ),
        ),
        signedIn: true,
      );
      await tester.tap(find.text('Open'));
      await tester.pumpAndSettle();
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistNameField),
        'Road Trip',
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistCreateConfirm),
      );
      await tester.pump();

      await tester.tapAt(const Offset(4, 4));
      if (gone) {
        await tester.pumpAndSettle();
      } else {
        await tester.pump();
      }
      gate.complete();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(find.text('Open'), findsOneWidget);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playlistNameField),
        findsNothing,
      );
      expect(
        shellMessageText(raisedMessage(tester)),
        'a playlist name is at most 200 characters',
      );

      // Asked for again and made, it leaves nothing said of the first try.
      expect(bellWords(container), [
        'a playlist name is at most 200 characters',
      ]);
      repo
        ..createPlaylistGate = null
        ..createPlaylistError = null;
      await tester.tap(find.text('Open'));
      await tester.pumpAndSettle();
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistNameField),
        'Road Trip',
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistCreateConfirm),
      );
      await tester.pumpAndSettle();
      expect(bellWords(container), isEmpty);
    });
  }

  testWidgets('a playlist made in a dialog still up when it is refused says '
      'so under the name', (tester) async {
    final repo = FakeRepository(items: const [_track])
      ..createPlaylistError = const WaxDeckApiException(
        code: 'invalid-request',
        message: 'a playlist name is at most 200 characters',
      );
    await _pump(
      tester,
      repo,
      Builder(
        builder: (context) => Center(
          child: WaxButton(
            label: 'Open',
            onPressed: () => unawaited(showCreatePlaylistDialog(context)),
          ),
        ),
      ),
    );
    await tester.tap(find.text('Open'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistNameField),
      'Road Trip',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistCreateConfirm),
    );
    await tester.pumpAndSettle();

    expect(
      find.text('a playlist name is at most 200 characters'),
      findsOneWidget,
    );
    expect(raisedMessage(tester), isNull, reason: 'under the field');
  });

  testWidgets('a card renames its playlist from the menu', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    final mine = await repo.createPlaylist(
      name: 'Road Trip',
      description: 'For the drive',
      kind: 'static',
      itemPids: [_track.pid],
    );
    await _pump(tester, repo, const PlaylistsScreen());

    await rightClick(
      tester,
      find.bySemanticsIdentifier(SemanticsIds.playlist(mine.pid)),
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistEditDetails),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistNameField),
      'Long Drive',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistCreateConfirm),
    );
    await tester.pumpAndSettle();

    expect(repo.playlistsByPid[mine.pid]!.name, 'Long Drive');
    expect(repo.playlistsByPid[mine.pid]!.description, 'For the drive');
    expect(find.text('Long Drive'), findsOneWidget);
  });

  testWidgets('edit details sets the description the header shows, and an '
      'empty one clears it', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    final mine = await repo.createPlaylist(
      name: 'Road Trip',
      kind: 'static',
      itemPids: [_track.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: mine.pid));

    Future<void> edit(String text) async {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistOverflow),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistEditDetails),
      );
      await tester.pumpAndSettle();
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playlistDescriptionField),
        text,
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistCreateConfirm),
      );
      await tester.pumpAndSettle();
    }

    await edit('  Windows down.  ');
    expect(repo.playlistsByPid[mine.pid]!.description, 'Windows down.');
    expect(repo.playlistsByPid[mine.pid]!.name, 'Road Trip');
    expect(find.text('Windows down.'), findsOneWidget);

    await edit('');
    expect(repo.playlistsByPid[mine.pid]!.description, isNull);
    expect(find.text('Windows down.'), findsNothing);
  });

  testWidgets('the create dialog sends the description', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    await _pump(
      tester,
      repo,
      Builder(
        builder: (context) => Center(
          child: WaxButton(
            label: 'Open',
            onPressed: () => unawaited(showCreatePlaylistDialog(context)),
          ),
        ),
      ),
    );
    await tester.tap(find.text('Open'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistNameField),
      'Road Trip',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistDescriptionField),
      'For the drive',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistCreateConfirm),
    );
    await tester.pumpAndSettle();

    final made = repo.playlistsByPid.values.single;
    expect((made.name, made.description), ('Road Trip', 'For the drive'));
  });

  testWidgets('a delete the server refuses says so and keeps the card', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    final mine = await repo.createPlaylist(
      name: 'Road Trip',
      kind: 'static',
      itemPids: [_track.pid],
    );
    repo.deletePlaylistError = const WaxDeckApiException(
      code: 'forbidden',
      message: 'not yours',
      statusCode: 403,
    );
    await _pump(tester, repo, const PlaylistsScreen());

    await rightClick(
      tester,
      find.bySemanticsIdentifier(SemanticsIds.playlist(mine.pid)),
    );
    final delete = find.bySemanticsIdentifier(SemanticsIds.playlistDelete);
    await tester.ensureVisible(delete);
    await tester.pumpAndSettle();
    await tester.tap(delete);
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistDeleteConfirm),
    );
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(raisedMessage(tester), isNotNull);
    expect(find.text('Road Trip'), findsOneWidget);
  });

  testWidgets('a playlist card plays from its cover', (tester) async {
    final repo = FakeRepository(items: const [_track, _second]);
    final mine = await repo.createPlaylist(
      name: 'Road Trip',
      kind: 'static',
      itemPids: [_track.pid, _second.pid],
    );
    final container = playbackContainer(repo: repo, engine: FakeEngine());
    await pumpApp(
      tester,
      const PlaylistsScreen(),
      container: container,
      pushed: true,
    );

    await hoverPlay(tester, find.byType(MediaCard), label: 'Play Road Trip');
    final queue = container.read(queueControllerProvider);
    expect(queue.source.kind, QueueSourceKind.playlist);
    expect(queue.source.pid, mine.pid);
    expect(
      <String>[for (final e in queue.entries) e.pid],
      <String>[_track.pid, _second.pid],
    );
  });

  testWidgets('the empty state invites the first playlist', (tester) async {
    final repo = FakeRepository();
    await _pump(tester, repo, const PlaylistsScreen());

    expect(find.text('No playlists yet'), findsOneWidget);
    expect(find.textContaining('Make one'), findsNothing);
    // The invitation carries its action: the button opens the create
    // dialog rather than pointing at the plus somewhere else.
    await tester.tap(find.text('New playlist'));
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistNameField),
      findsOneWidget,
    );
  });

  testWidgets('yours and the server\'s are separate sections', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    await repo.createPlaylist(name: 'Mine', kind: 'static');
    repo.playlistsByPid['pl-THEIRS'] = _theirs();
    repo.playlistMembers['pl-THEIRS'] = [_track.pid];
    await _pump(tester, repo, const PlaylistsScreen());

    expect(find.text('Yours'), findsOneWidget);
    expect(find.text('Shared with the server'), findsOneWidget);
    expect(find.text('Shared by Rosie'), findsOneWidget);
  });

  testWidgets('one section on its own carries no header', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    await repo.createPlaylist(name: 'Mine', kind: 'static');
    await _pump(tester, repo, const PlaylistsScreen());

    // A header over the whole screen names nothing.
    expect(find.text('Yours'), findsNothing);
    expect(find.text('Shared with the server'), findsNothing);
  });

  testWidgets('a smart list wears its badge on the card', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    await repo.createPlaylist(
      name: 'Best of',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'genre', op: 'is', value: 'Rock'),
        ]),
      ),
    );
    await _pump(tester, repo, const PlaylistsScreen());

    expect(find.text('Smart'), findsOneWidget);
  });

  testWidgets('creates a manual playlist through the dialog', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    await _pump(tester, repo, const PlaylistsScreen());

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistAdd));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistNameField),
      'Evening',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistCreateConfirm),
    );
    await tester.pumpAndSettle();

    expect(repo.playlistsByPid.values.map((p) => p.name), contains('Evening'));
  });

  testWidgets('removes a member through the row affordance', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    final created = await repo.createPlaylist(
      name: 'Trim me',
      kind: 'static',
      itemPids: [_track.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistEntryRemove(0)),
    );
    await tester.pumpAndSettle();

    expect(repo.playlistMembers[created.pid], isEmpty);
  });

  testWidgets('removing members in turn names each by position and item', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track, _second]);
    final created = await repo.createPlaylist(
      name: 'Twice',
      kind: 'static',
      itemPids: [_track.pid, _second.pid, _track.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    for (var i = 0; i < 2; i++) {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistEntryRemove(0)),
      );
      await tester.pumpAndSettle();
    }

    expect(repo.removedPlaylistEntries, [
      (position: 0, itemPid: _track.pid),
      (position: 0, itemPid: _second.pid),
    ]);
    expect(repo.playlistMembers[created.pid], [_track.pid]);
  });

  testWidgets('a removal from a stale list says so and reloads it', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track, _second, _third]);
    final created = await repo.createPlaylist(
      name: 'Stale',
      kind: 'static',
      itemPids: [_track.pid, _second.pid, _third.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));
    // Another device took the first member out after this screen read
    // the list, so the last row here is past the server's end.
    repo.playlistMembers[created.pid]!.removeAt(0);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistEntryRemove(2)),
    );
    await tester.pumpAndSettle();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistConflict),
      findsOneWidget,
    );
    // The server's sentence and the banner's own read as two sentences.
    expect(find.textContaining('retry. Nothing was changed'), findsOneWidget);
    expect(repo.playlistMembers[created.pid], [_second.pid, _third.pid]);
    // The server's list, not the optimistic one that kept the first.
    expect(find.text(_track.title), findsNothing);
    expect(find.text(_third.title), findsOneWidget);
  });

  testWidgets('a removal refused after the screen closed touches nothing, '
      'and is said in the shell', (tester) async {
    final repo = FakeRepository(items: const [_track, _second]);
    final created = await repo.createPlaylist(
      name: 'Left',
      kind: 'static',
      itemPids: [_track.pid, _second.pid],
    );
    final container = appContainer(repo: repo);
    final keepAlive = container.listen(
      playlistDetailProvider(created.pid),
      (_, _) {},
    );
    addTearDown(keepAlive.close);
    await pumpApp(
      tester,
      PlaylistScreen(pid: created.pid),
      container: container,
      pushed: true,
    );
    final gate = repo.removePlaylistItemGate = Completer<void>();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistEntryRemove(0)),
    );
    await tester.pump();
    await leaveScreen(tester, container);
    repo.playlistMembers[created.pid]!.removeAt(0);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.playlistMembers[created.pid], [_second.pid]);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      contains('changed since'),
      reason: 'a race lost once the banner has gone',
    );
  });

  testWidgets('a member row opens the item menu from its kebab', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    final created = await repo.createPlaylist(
      name: 'Menu me',
      kind: 'static',
      itemPids: [_track.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistEntryMore(0)),
    );
    await tester.pumpAndSettle();
    // The track carries no entity handles, so the menu holds what a
    // bare music pid supports.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuMix),
      findsOneWidget,
    );
    expect(find.text('Go to album'), findsNothing);
  });

  testWidgets('swiping a member away drops it', (tester) async {
    final repo = FakeRepository(items: const [_track, _second]);
    final created = await repo.createPlaylist(
      name: 'Swipe me',
      kind: 'static',
      itemPids: [_track.pid, _second.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    // The row has to leave the tree with the gesture rather than with the
    // round trip: a Dismissible still built after its own dismissal
    // throws, which is what an awaited removal would have left it doing.
    await tester.drag(
      find.bySemanticsIdentifier(SemanticsIds.playlistEntry(0)),
      const Offset(500, 0),
    );
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.playlistMembers[created.pid], [_second.pid]);
  });

  testWidgets('dragging a member sends the new order', (tester) async {
    final repo = FakeRepository(items: const [_track, _second]);
    final created = await repo.createPlaylist(
      name: 'Reorder me',
      kind: 'static',
      itemPids: [_track.pid, _second.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    await _dragUp(tester, 1);

    expect(repo.replacedPlaylistOrders.single, [_second.pid, _track.pid]);
    expect(repo.playlistMembers[created.pid], [_second.pid, _track.pid]);
  });

  testWidgets('a row carries the move actions a drag is not', (tester) async {
    final repo = FakeRepository(items: const [_track, _second]);
    final created = await repo.createPlaylist(
      name: 'Reachable',
      kind: 'static',
      itemPids: [_track.pid, _second.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    // SliverReorderableList adds none of the move actions
    // ReorderableListView gives itself, so the rows declare them: a
    // screen reader and a switch can move an entry without dragging.
    expect(_moveActionLabels(tester), containsAll(['Move up', 'Move down']));
  });

  testWidgets('a lost reorder race says so and puts the order back', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track, _second])
      ..playlistReplaceConflict = true;
    final created = await repo.createPlaylist(
      name: 'Contested',
      kind: 'static',
      itemPids: [_track.pid, _second.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    await _dragUp(tester, 1);

    // The banner carries the server's own sentence: `conflict` covers
    // three different refusals and only it says which.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistConflict),
      findsOneWidget,
    );
    expect(find.textContaining('changed since'), findsOneWidget);
    expect(repo.playlistMembers[created.pid], [_track.pid, _second.pid]);
  });

  testWidgets('the add row searches and appends what is chosen', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track, _second]);
    repo.searchResults['reel'] = SearchResults(
      query: 'reel',
      tracks: [
        SearchHit(
          pid: _second.pid,
          kind: 'track',
          title: 'Barliman Reel',
          subtitle: 'The Bree Trio',
        ),
      ],
    );
    final created = await repo.createPlaylist(
      name: 'Growing',
      kind: 'static',
      itemPids: [_track.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistAddField),
      'reel',
    );
    // The search is debounced by 300ms.
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistAddResult(0)),
    );
    await tester.pumpAndSettle();

    expect(repo.playlistMembers[created.pid], [_track.pid, _second.pid]);
  });

  testWidgets('an add answered once the screen was left is confirmed in the '
      'shell', (tester) async {
    final repo = FakeRepository(items: const [_track, _second]);
    repo.searchResults['reel'] = SearchResults(
      query: 'reel',
      tracks: [
        SearchHit(
          pid: _second.pid,
          kind: 'track',
          title: 'Barliman Reel',
          subtitle: 'The Bree Trio',
        ),
      ],
    );
    final created = await repo.createPlaylist(
      name: 'Growing',
      kind: 'static',
      itemPids: [_track.pid],
    );
    final container = _container(repo);
    await pumpApp(
      tester,
      PlaylistScreen(pid: created.pid),
      container: container,
      pushed: true,
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistAddField),
      'reel',
    );
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();
    final gate = repo.addPlaylistItemsGate = Completer<void>();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistAddResult(0)),
    );
    await tester.pump();
    await leaveScreen(tester, container);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.playlistMembers[created.pid], [_track.pid, _second.pid]);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      AppLocalizationsEn().playlistAdded('Barliman Reel'),
    );
  });

  testWidgets('a search that finds nothing playable says so', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    // An artist hit and nothing else: a real answer that this row has
    // nothing to offer from, which is different from not having asked.
    repo.searchResults['bree'] = const SearchResults(
      query: 'bree',
      artists: [SearchHit(pid: 'ar-1', kind: 'artist', title: 'The Bree Trio')],
    );
    final created = await repo.createPlaylist(
      name: 'Empty answer',
      kind: 'static',
      itemPids: [_track.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistAddField),
      'bree',
    );
    // Nothing while the debounce is still out: an unasked search is not
    // a search that found nothing.
    await tester.pump(const Duration(milliseconds: 100));
    expect(find.textContaining('Nothing to add'), findsNothing);

    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();
    expect(find.textContaining('Nothing to add'), findsOneWidget);
  });

  testWidgets('a membership write reads the playlist again for the cover '
      'it changed, and evicts nothing', (tester) async {
    final repo = FakeRepository(items: const [_track, _second]);
    repo.playlistsByPid['pl-COVERED'] = _covered();
    repo.playlistMembers['pl-COVERED'] = [_track.pid, _second.pid];
    final store = FakeArtworkStore();
    await _pump(
      tester,
      repo,
      const PlaylistScreen(pid: 'pl-COVERED'),
      artwork: store,
    );
    repo.playlistItemPageCalls.clear();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistEntryRemove(0)),
    );
    await tester.pumpAndSettle();

    // The server draws the cover again from the new members, under a new
    // version the playlist read again carries.
    expect(repo.playlistItemPageCalls, isNotEmpty);
    expect(store.evicted, isEmpty);
  });

  testWidgets('the add-to-playlist sheet appends without opening the list', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    final target = await repo.createPlaylist(name: 'Target', kind: 'static');
    repo.playlistsByPid[target.pid] = Playlist(
      pid: target.pid,
      name: target.name,
      kind: 'static',
      visibility: 'private',
      ownerName: 'me',
      isOwner: true,
      itemCount: 0,
      artUrl: '/api/v1/items/${target.pid}/art',
      createdAt: DateTime.utc(2026),
      updatedAt: DateTime.utc(2026),
    );
    final store = FakeArtworkStore();
    await _pump(
      tester,
      repo,
      const AddToPlaylistSheet(item: _track),
      artwork: store,
    );
    repo.playlistItemPageCalls.clear();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.addToPlaylistTarget(target.pid)),
    );
    await tester.pumpAndSettle();

    expect(repo.playlistMembers[target.pid], [_track.pid]);
    // Through the listing rather than the detail: building that notifier
    // would read the playlist and page its members to add one track.
    expect(repo.playlistItemPageCalls, isEmpty);
    // The cover it changed comes with the listing read again, under a new
    // version: nothing is evicted.
    expect(store.evicted, isEmpty);
  });

  testWidgets('a smart list shows its rules and no way to reorder', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    final created = await repo.createPlaylist(
      name: 'Recent rock',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'genre', op: 'is', value: 'Rock'),
          RuleNode.condition(field: 'addedAt', op: 'inTheLast', value: '90'),
        ]),
        limit: 50,
      ),
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    expect(find.text('Genre is Rock'), findsOneWidget);
    expect(find.text('Added at is in the last 90 days'), findsOneWidget);
    expect(find.text('Limit 50'), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistRuleSummary),
      findsOneWidget,
    );
    expect(find.textContaining('Evaluated live'), findsNothing);
    // Membership is the rule's, so there is nothing to drag and nothing
    // to remove.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistEntryRemove(0)),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistAddField),
      findsNothing,
    );
  });

  testWidgets('a smart list nothing answers says so once, in its title', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    final created = await repo.createPlaylist(
      name: 'Nothing yet',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'genre', op: 'is', value: 'Polka'),
        ]),
      ),
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    expect(find.text('Nothing matches yet'), findsOneWidget);
    expect(
      tester
          .widget<EmptyState>(emptyStateTitled('Nothing matches yet'))
          .message,
      isNull,
    );
  });

  testWidgets('somebody else\'s list offers no edits', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    repo.playlistsByPid['pl-THEIRS'] = _theirs();
    repo.playlistMembers['pl-THEIRS'] = [_track.pid];
    await _pump(tester, repo, const PlaylistScreen(pid: 'pl-THEIRS'));

    expect(find.text('Shared by Rosie'), findsOneWidget);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistEditDetails),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistDelete),
      findsNothing,
    );
    // Exporting somebody else's list is reading it, which this caller may
    // already do.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportM3u),
      findsOneWidget,
    );
  });

  testWidgets('rule editor builds a rule, previews, and saves', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 42);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Best of'));
    await _dropMusicStart(tester);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddCondition));
    await tester.pumpAndSettle();

    // The default condition is the first vocabulary field with its first
    // operator; switch it to a user-state rule.
    await _pick(tester, SemanticsIds.ruleField(0), 'Rating');
    await _pick(tester, SemanticsIds.ruleOp(0), 'is at least');
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.ruleValue(0)),
      '80',
    );

    // The preview debounce is half a second.
    await tester.pump(const Duration(seconds: 1));
    await tester.pumpAndSettle();
    expect(find.text('Matches 42 items'), findsOneWidget);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();

    final saved = repo.playlistsByPid.values.singleWhere(
      (p) => p.name == 'Best of',
    );
    expect(saved.isSmart, isTrue);
    final condition = saved.rule!.root.nodes.single;
    expect(condition.field, 'rating');
    expect(condition.op, 'gte');
    expect(condition.value, '80');
  });

  testWidgets('a new rule set is saved as music', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Fresh'));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();
    final condition = repo.playlistsByPid.values
        .singleWhere((p) => p.name == 'Fresh')
        .rule!
        .root
        .nodes
        .single;
    expect(
      [condition.field, condition.op, condition.value],
      ['mediaType', 'is', 'music'],
    );
  });

  testWidgets('a new smart list is saved with the description it was given', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    await _pump(
      tester,
      repo,
      const RuleEditorScreen(
        createName: 'Described',
        createDescription: 'Everything, newest first',
      ),
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();
    final saved = repo.playlistsByPid.values.singleWhere(
      (p) => p.name == 'Described',
    );
    expect(saved.description, 'Everything, newest first');
  });

  testWidgets('a new rule set\'s music condition is removable', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Bare'));

    expect(
      find.bySemanticsIdentifier(SemanticsIds.ruleConditionRemove(0)),
      findsOneWidget,
    );
    await _dropMusicStart(tester);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.ruleConditionRemove(0)),
      findsNothing,
    );
  });

  testWidgets('editing a rule without the music condition does not add it', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    final created = await repo.createPlaylist(
      name: 'Rated',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'rating', op: 'gte', value: '60'),
        ]),
      ),
    );
    await _pump(tester, repo, RuleEditorScreen(editing: created));

    // Saved untouched, the rule set is the one it opened with.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();
    final root = repo.playlistsByPid[created.pid]!.rule!.root;
    expect(root.type, 'all');
    expect(
      [
        for (final node in root.nodes)
          (node.type, node.field, node.op, node.value),
      ],
      [('condition', 'rating', 'gte', '60')],
    );
  });

  testWidgets('editing a rule pops with the updated playlist in place', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    final created = await repo.createPlaylist(
      name: 'Smart',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'rating', op: 'gte', value: '60'),
        ]),
      ),
    );
    Playlist? popped;
    await mountApp(
      tester,
      Builder(
        builder: (context) => Scaffold(
          body: Center(
            child: ElevatedButton(
              onPressed: () async {
                popped = await context.push<Playlist>(
                  WaxRoute.playlistEdit(created.pid),
                  extra: created,
                );
              },
              child: const Text('edit'),
            ),
          ),
        ),
      ),
      container: appContainer(repo: repo),
    );
    await tester.tap(find.text('edit'));
    await tester.pumpAndSettle();

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.ruleValue(0)),
      '90',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();

    expect(popped, isNotNull);
    expect(popped!.pid, created.pid);
    expect(repo.playlistsByPid.containsKey(created.pid), isTrue);
    expect(popped!.rule!.root.nodes.single.value, '90');
  });

  testWidgets('a negated group round-trips through the not node', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [], total: 0);
    final created = await repo.createPlaylist(
      name: 'Not spoken word',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode(
          type: 'not',
          node: RuleNode.any([
            RuleNode.condition(
              field: 'mediaType',
              op: 'is',
              value: 'audiobook',
            ),
          ]),
        ),
      ),
    );
    await _pump(tester, repo, RuleEditorScreen(editing: created));

    // It opens as an editable group rather than read-only, which is what
    // a `not` used to get.
    expect(find.textContaining('read-only'), findsNothing);
    expect(find.text('None of'), findsWidgets);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();

    final saved = repo.playlistsByPid[created.pid]!;
    expect(saved.rule!.root.type, 'not');
    expect(saved.rule!.root.node!.type, 'any');
    expect(saved.rule!.root.node!.nodes.single.value, 'audiobook');
  });

  testWidgets('rule editor sets a random limit mode', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 5);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Shuffle'));

    await _pick(tester, SemanticsIds.ruleLimitMode, 'at random');
    await _typeLimit(tester, '10');

    // The sorts card collapses to its random-mode note.
    expect(find.text('A random limit draws its own order.'), findsOneWidget);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();

    final saved = repo.playlistsByPid.values.singleWhere(
      (p) => p.name == 'Shuffle',
    );
    expect(saved.rule!.limitMode, 'random');
    expect(saved.rule!.limit, 10);
  });

  testWidgets('pinning a budget limit drops its sort order', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 3);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Hour'));

    await _pick(tester, SemanticsIds.ruleLimitMode, 'by minutes');
    await _typeLimit(tester, '60');

    // A budget without a pinned seed may sort; add one.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddSort));
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.ruleAddSort),
      findsOneWidget,
    );

    // Pinning the selection makes the seed supply the order, so the sort
    // card collapses and the staged sort is dropped: the saved rule can
    // never carry the seed and sort pair the server rejects.
    await tester.tap(
      find.descendant(
        of: find.byKey(const Key(SemanticsIds.ruleLimitSeed)),
        matching: find.byType(WaxSwitch),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('A pinned budget draws its own order.'), findsOneWidget);
    expect(find.bySemanticsIdentifier(SemanticsIds.ruleAddSort), findsNothing);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();

    final saved = repo.playlistsByPid.values.singleWhere(
      (p) => p.name == 'Hour',
    );
    expect(saved.rule!.limitMode, 'minutes');
    expect(saved.rule!.limitSeed, isNot(0));
    expect(saved.rule!.sorts, isEmpty);
  });

  testWidgets('the rule editor\'s save spins while it saves', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Saving'));
    final gate = repo.createPlaylistGate = Completer<void>();
    final save = waxControl<WaxButton>(SemanticsIds.ruleSave);
    await tester.tap(save);
    await tester.pump();

    expect(tester.widget<WaxButton>(save).busy, isTrue);
    gate.complete();
    await tester.pumpAndSettle();
  });

  testWidgets('a random limit with no count disables save', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Blank'));

    await _pick(tester, SemanticsIds.ruleLimitMode, 'at random');

    // A random draw needs a positive count; leaving it blank blocks the
    // save so the missing limit is caught here, not as a 400.
    WaxButton saveButton() => tester.widget<WaxButton>(
      find.ancestor(
        of: find.bySemanticsIdentifier(SemanticsIds.ruleSave),
        matching: find.byType(WaxButton),
      ),
    );
    expect(saveButton().onPressed, isNull);

    await _typeLimit(tester, '10');
    expect(saveButton().onPressed, isNotNull);
  });

  testWidgets('the limit takes digits only, so it is never negative', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Below'));

    // A count reads blank as no limit; a minus sign is refused as typed,
    // so there is no negative count to catch.
    await _typeLimit(tester, '-5');
    expect(_limitText(tester), '5');
    await _typeLimit(tester, '2a0');
    expect(_limitText(tester), '20');
    await _typeLimit(tester, '');
    expect(
      tester
          .widget<WaxButton>(waxControl<WaxButton>(SemanticsIds.ruleSave))
          .onPressed,
      isNotNull,
    );
    expect(repo.previewedRules.where((r) => r.limit < 0), isEmpty);
  });

  testWidgets('a condition on a number or a count of days takes digits only', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Digits'));

    // A number-kind field, on its own and as a range: no minus, no point.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddCondition));
    await tester.pumpAndSettle();
    await _pick(tester, SemanticsIds.ruleField(0), 'Rating');
    await _pick(tester, SemanticsIds.ruleOp(0), 'is more than');
    await _typeInto(tester, SemanticsIds.ruleValue(0), '-5');
    expect(_boxText(tester, SemanticsIds.ruleValue(0)), '5');
    await _typeInto(tester, SemanticsIds.ruleValue(0), '2.5');
    expect(_boxText(tester, SemanticsIds.ruleValue(0)), '25');

    await _pick(tester, SemanticsIds.ruleOp(0), 'is between');
    await _typeInto(tester, SemanticsIds.ruleValue(0), '-1.5');
    expect(_boxText(tester, SemanticsIds.ruleValue(0)), '15');
    await _typeInto(tester, SemanticsIds.ruleValueHigh(0), '-3.5');
    expect(_boxText(tester, SemanticsIds.ruleValueHigh(0)), '35');

    // A date measured back from now counts whole days.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddCondition));
    await tester.pumpAndSettle();
    await _pick(tester, SemanticsIds.ruleField(1), 'Added at');
    await _pick(tester, SemanticsIds.ruleOp(1), 'is in the last');
    await _typeInto(tester, SemanticsIds.ruleValue(1), '-3.5');
    expect(_boxText(tester, SemanticsIds.ruleValue(1)), '35');
  });

  testWidgets('changing a condition\'s field starts its value box afresh', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Fresh'));
    await _dropMusicStart(tester);

    // Title and Rating both open on "is", so the operator cannot tell the
    // box it is a new one; the draft's value goes with the field, and the
    // box has to show what the draft holds.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddCondition));
    await tester.pumpAndSettle();
    await _typeInto(tester, SemanticsIds.ruleValue(0), 'Beatles');
    await _pick(tester, SemanticsIds.ruleField(0), 'Rating');
    expect(_boxText(tester, SemanticsIds.ruleValue(0)), isEmpty);

    await _typeInto(tester, SemanticsIds.ruleValue(0), '8x0');
    expect(_boxText(tester, SemanticsIds.ruleValue(0)), '80');
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();

    final saved = repo.playlistsByPid.values.singleWhere(
      (p) => p.name == 'Fresh',
    );
    final condition = saved.rule!.root.nodes.single;
    expect(condition.field, 'rating');
    expect(condition.value, '80');
  });

  testWidgets('typing beside a stored number leaves what is there alone', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    final created = await repo.createPlaylist(
      name: 'Fast',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'rating', op: 'gt', value: '120.5'),
        ]),
      ),
    );
    await _pump(tester, repo, RuleEditorScreen(editing: created));
    expect(_boxText(tester, SemanticsIds.ruleValue(0)), '120.5');

    // A digit joins the stored text; the point it holds is not refiltered
    // away, and a letter is refused where it is typed.
    await _typeInto(tester, SemanticsIds.ruleValue(0), '120.50');
    expect(_boxText(tester, SemanticsIds.ruleValue(0)), '120.50');
    await _typeInto(tester, SemanticsIds.ruleValue(0), '120.50x');
    expect(_boxText(tester, SemanticsIds.ruleValue(0)), '120.50');
  });

  testWidgets('the limit box stops where a count still reads as one', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Long'));

    // The contract sets no ceiling, so the box holds what every int.parse
    // reads: eighteen digits, and a nineteenth is refused where it is typed
    // rather than turning the whole count into nothing.
    await _pick(tester, SemanticsIds.ruleLimitMode, 'at random');
    await _typeLimit(tester, '9' * 19);
    expect(_limitText(tester), '9' * 18);
    expect(repo.previewedRules.last.limit, int.parse('9' * 18));
    expect(
      tester
          .widget<WaxButton>(waxControl<WaxButton>(SemanticsIds.ruleSave))
          .onPressed,
      isNotNull,
    );
  });

  testWidgets('a limit no count can hold is invalid, not no limit', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Huge'));

    // Text the formatters never saw, such as a value set around them: a
    // count that cannot be read must not pass for a blank box.
    final box = tester.widget<WaxTextField>(
      waxControl<WaxTextField>(SemanticsIds.ruleLimitValue),
    );
    box.controller!.text = '9' * 20;
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddSort));
    await tester.pumpAndSettle();

    expect(
      tester
          .widget<WaxButton>(waxControl<WaxButton>(SemanticsIds.ruleSave))
          .onPressed,
      isNull,
    );
    expect(
      find.text('Give the limit a number above zero to see what matches.'),
      findsOneWidget,
    );
  });

  testWidgets('a preview the server refuses says why, in its own words', (
    tester,
  ) async {
    await _expectRefusedPreviews(tester);
  });

  testWidgets('a refused preview says so over the two-pane count as well', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(1280, 900);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await _expectRefusedPreviews(tester);
  });

  testWidgets('a limit that is missing is said so in the preview, and asked '
      'for nothing', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 7);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Blank'));
    await tester.pump(const Duration(seconds: 1));
    await tester.pumpAndSettle();
    expect(find.text('Matches 7 items'), findsOneWidget);
    const missing = 'Give the limit a number above zero to see what matches.';
    const barMissing = 'Limit needs a number above zero';
    expect(find.text(missing), findsNothing);
    expect(find.text(barMissing), findsNothing);

    // At random with no count: the stale answer goes at once, the pane
    // says what is missing rather than that it is working, and no request
    // follows. The match bar below the tree says it too, not that a
    // preview is pending.
    final asked = repo.previewedRules.length;
    await _pick(tester, SemanticsIds.ruleLimitMode, 'at random');
    expect(find.text(missing), findsOneWidget);
    expect(find.text(barMissing), findsOneWidget);
    expect(find.text('Matches 7 items'), findsNothing);
    await tester.pump(const Duration(seconds: 1));
    await tester.pumpAndSettle();
    expect(find.text(missing), findsOneWidget);
    expect(find.text(barMissing), findsOneWidget);
    expect(find.text('Preview pending'), findsNothing);
    expect(find.text('Working it out\u2026'), findsNothing);
    expect(repo.previewedRules.length, asked);

    // Zero is no count either.
    await _typeLimit(tester, '0');
    expect(find.text(missing), findsOneWidget);
    expect(find.text(barMissing), findsOneWidget);
    expect(repo.previewedRules.length, asked);

    // A count brings the preview back.
    await _typeLimit(tester, '10');
    expect(find.text(missing), findsNothing);
    expect(find.text(barMissing), findsNothing);
    expect(find.text('Matches 7 items'), findsOneWidget);
    expect(repo.previewedRules.length, greaterThan(asked));
    expect(repo.previewedRules.last.limit, 10);
  });

  testWidgets('a limit that is missing heads the two-pane preview with it', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(1280, 900);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 7);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Blank'));
    await tester.pump(const Duration(seconds: 1));
    await tester.pumpAndSettle();
    expect(find.text('Matches 7 items'), findsOneWidget);
    const headline = 'Limit needs a number above zero';

    // The headline over the pane says what is missing, not that a preview
    // is pending; there is no bar below the tree to say it instead.
    await _pick(tester, SemanticsIds.ruleLimitMode, 'at random');
    await tester.pump(const Duration(seconds: 1));
    await tester.pumpAndSettle();
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.rulePreviewTotal),
        matching: find.text(headline),
      ),
      findsOneWidget,
    );
    expect(find.text(headline), findsOneWidget);
    expect(find.text('Preview pending'), findsNothing);
    expect(find.text('Matches 7 items'), findsNothing);

    await _typeLimit(tester, '10');
    expect(find.text(headline), findsNothing);
    expect(find.text('Matches 7 items'), findsOneWidget);
  });

  testWidgets('a sort on a field the vocabulary cannot sort still builds', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track])
      ..ruleFields = const RuleFields(
        fields: [
          RuleField(
            name: 'title',
            kind: 'text',
            ops: ['is'],
            userState: false,
            sortable: false,
          ),
        ],
        tagKeys: [],
      );
    final stale = await repo.createPlaylist(
      name: 'Stale sort',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'title', op: 'is', value: 'x'),
        ]),
        sorts: [RuleSort(field: 'title', desc: false)],
      ),
    );
    await _pump(tester, repo, RuleEditorScreen(editing: stale));

    expect(tester.takeException(), isNull);
    final picker = find.bySemanticsIdentifier(SemanticsIds.ruleSortField(0));
    expect(picker, findsOneWidget);
    // Outside the options it is drawn as the stored name, not dropped.
    expect(tester.getSemantics(picker).label, 'Field, title');
  });

  testWidgets('a rule with an unknown limit mode opens read-only', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    final future = await repo.createPlaylist(
      name: 'Future',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'rating', op: 'gte', value: '60'),
        ]),
        limitMode: 'weekly-rotation',
      ),
    );
    await _pump(tester, repo, RuleEditorScreen(editing: future));

    // The condition tree is representable, but the future limit mode is
    // not, so the whole rule opens read-only instead of crashing the
    // mode picker.
    expect(find.text('This rule opens read-only'), findsOneWidget);
  });

  testWidgets('rule editor picks a playlist by name', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    // One static list to pick and one smart one that must not appear:
    // a smart list stores no membership for the field to test.
    final archive = await repo.createPlaylist(name: 'Archive', kind: 'static');
    await repo.createPlaylist(
      name: 'Rules elsewhere',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'rating', op: 'gte', value: '60'),
        ]),
      ),
    );
    await _pump(tester, repo, const RuleEditorScreen(createName: 'The rest'));
    await _dropMusicStart(tester);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddCondition));
    await tester.pumpAndSettle();
    await _pick(tester, SemanticsIds.ruleField(0), 'Playlist');
    await _pick(tester, SemanticsIds.ruleOp(0), 'is not');
    await tester.pumpAndSettle();

    // The picker offers the static list and not the smart one.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleValue(0)));
    await tester.pumpAndSettle();
    expect(find.text('Rules elsewhere'), findsNothing);
    await tester.tap(find.text('Archive').last);
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();

    final saved = repo.playlistsByPid.values.singleWhere(
      (p) => p.name == 'The rest',
    );
    final condition = saved.rule!.root.nodes.single;
    expect(condition.field, 'playlist');
    expect(condition.op, 'isNot');
    // The pid rides, not the name: the name is presentation.
    expect(condition.value, archive.pid);
  });

  testWidgets('rule editor keeps a playlist value it cannot resolve', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    await repo.createPlaylist(name: 'Archive', kind: 'static');
    // A rule naming a list the fetch does not carry: deleted since the
    // rule was saved, or beyond the first page. The editor must show it
    // as unavailable, not silently repoint it at somebody's first list.
    final orphan = await repo.createPlaylist(
      name: 'Elsewhere',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(
            field: 'playlist',
            op: 'isNot',
            value: 'pl-departed',
          ),
        ]),
      ),
    );
    await _pump(tester, repo, RuleEditorScreen(editing: orphan));

    expect(find.text('Unavailable list'), findsOneWidget);

    // Saving untouched persists the stored pid, which the server
    // accepts and matches nothing - the rule means what it meant.
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();
    final saved = repo.playlistsByPid[orphan.pid]!;
    expect(saved.rule!.root.nodes.single.value, 'pl-departed');
  });

  testWidgets('rule editor builds a relative-date condition', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 7);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Recent'));
    await _dropMusicStart(tester);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddCondition));
    await tester.pumpAndSettle();
    await _pick(tester, SemanticsIds.ruleField(0), 'Added at');
    await _pick(tester, SemanticsIds.ruleOp(0), 'is in the last');
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.ruleValue(0)),
      '30',
    );
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();

    final saved = repo.playlistsByPid.values.singleWhere(
      (p) => p.name == 'Recent',
    );
    final condition = saved.rule!.root.nodes.single;
    expect(condition.field, 'addedAt');
    expect(condition.op, 'inTheLast');
    expect(condition.value, '30');
  });

  testWidgets('a yes-or-no and a media type are chosen from segments', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.previewResult = const PlaylistPreview(items: [_track], total: 1);
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Segments'));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddCondition));
    await tester.pumpAndSettle();
    await _pick(tester, SemanticsIds.ruleField(0), 'Starred');
    expect(find.byType(WaxSegmented), findsOneWidget);
    // Normalised to yes on arrival; choosing no rewrites the rule.
    await tester.tap(find.text('no'));
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddCondition));
    await tester.pumpAndSettle();
    await _pick(tester, SemanticsIds.ruleField(1), 'Media type');
    expect(find.byType(WaxSegmented), findsNWidgets(2));
    await tester.tap(find.text('podcast'));
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();

    final saved = repo.playlistsByPid.values.singleWhere(
      (p) => p.name == 'Segments',
    );
    final conditions = saved.rule!.root.nodes;
    expect(conditions[0].field, 'starred');
    expect(conditions[0].value, 'false');
    expect(conditions[1].field, 'mediaType');
    expect(conditions[1].value, 'podcast');
  });

  testWidgets('a partial date is typed as a year, a month or a day', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track])
      ..ruleFields = _dateAndAdvisoryFields;
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Since'));
    await _dropMusicStart(tester);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddCondition));
    await tester.pumpAndSettle();
    await _pick(tester, SemanticsIds.ruleField(0), 'Release date');
    await _pick(tester, SemanticsIds.ruleOp(0), 'is after');
    expect(find.text('2019 or 2019-03-08'), findsOneWidget);
    await _typeInto(tester, SemanticsIds.ruleValue(0), '2019-03');

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddCondition));
    await tester.pumpAndSettle();
    await _pick(tester, SemanticsIds.ruleField(1), 'Original date');
    await _pick(tester, SemanticsIds.ruleOp(1), 'is between');
    await _typeInto(tester, SemanticsIds.ruleValue(1), '1980');
    await _typeInto(tester, SemanticsIds.ruleValueHigh(1), '1989-12-31');

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();

    final saved = repo.playlistsByPid.values.singleWhere(
      (p) => p.name == 'Since',
    );
    final conditions = saved.rule!.root.nodes;
    expect(conditions[0].field, 'releaseDate');
    expect(conditions[0].op, 'after');
    expect(conditions[0].value, '2019-03');
    expect(conditions[1].field, 'originalDate');
    expect(conditions[1].values, <String>['1980', '1989-12-31']);
  });

  testWidgets('an advisory is chosen from three, not typed', (tester) async {
    final repo = FakeRepository(items: const [_track])
      ..ruleFields = _dateAndAdvisoryFields;
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Words'));
    await _dropMusicStart(tester);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddCondition));
    await tester.pumpAndSettle();
    await _pick(tester, SemanticsIds.ruleField(0), 'Advisory');
    // Starts on explicit, not on the empty choice.
    expect(
      tester.widget<WaxSegmented>(find.byType(WaxSegmented)).selected,
      'explicit',
    );
    await _pick(tester, SemanticsIds.ruleOp(0), 'is not');

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();

    final saved = repo.playlistsByPid.values.singleWhere(
      (p) => p.name == 'Words',
    );
    expect(saved.rule!.root.nodes.single.value, 'explicit');
  });

  testWidgets('a rule on neither marking opens and saves as it is', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track])
      ..ruleFields = _dateAndAdvisoryFields;
    final created = await repo.createPlaylist(
      name: 'Unmarked',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([RuleNode.condition(field: 'advisory', op: 'is')]),
      ),
    );
    await _pump(tester, repo, RuleEditorScreen(editing: created));
    expect(
      tester.widget<WaxSegmented>(find.byType(WaxSegmented)).selected,
      'none',
    );
    expect(find.text('not marked'), findsOneWidget);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleSave));
    await tester.pumpAndSettle();

    final saved = repo.playlistsByPid[created.pid]!;
    expect(saved.rule!.root.nodes.single.value, '');
  });

  test('a rule chip words the advisory', () {
    final l10n = AppLocalizationsEn();
    String chip(String? value) => describeCondition(
      l10n,
      RuleNode.condition(field: 'advisory', op: 'is', value: value),
    );
    expect(chip('explicit'), 'Advisory is explicit');
    expect(chip(null), 'Advisory is not marked');
  });

  testWidgets('exports a playlist as M3U with a copy affordance', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track])
      ..exportM3uResult =
          '#EXTM3U\n#EXTINF:214,Prancing Pony Blues\npony.flac\n';
    final created = await repo.createPlaylist(
      name: 'Road Trip',
      kind: 'static',
      itemPids: [_track.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    // Clipboard rides the platform channel, which has no host in widget
    // tests; without a mock the copy await never completes.
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async => null,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportM3u),
    );
    await tester.pumpAndSettle();

    expect(repo.exportedM3uPids, [created.pid]);
    expect(find.textContaining('Prancing Pony Blues'), findsWidgets);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportCopy),
    );
    await tester.pumpAndSettle();
    expect(shellMessageText(raisedMessage(tester)), 'Playlist copied as M3U');
  });

  testWidgets('a lossless NSP export goes straight to the document', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track])
      ..nspExport = const <String, Object?>{
        'name': 'Rock',
        'all': <Object?>[
          <String, Object?>{
            'is': <String, Object?>{'genre': 'Rock'},
          },
        ],
      };
    final created = await repo.createPlaylist(
      name: 'Rock',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'genre', op: 'is', value: 'Rock'),
        ]),
      ),
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async => null,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNsp),
    );
    await tester.pumpAndSettle();

    // Nothing to ask about, so nothing is asked: the loss dialog never
    // appears and the export is the strict one.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspLoss),
      findsNothing,
    );
    expect(repo.nspReports, [created.pid]);
    expect(repo.nspExports, [
      (pid: created.pid, partial: false, ruleHash: null),
    ]);
    expect(find.textContaining('"genre"'), findsWidgets);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportCopy),
    );
    await tester.pumpAndSettle();
    expect(shellMessageText(raisedMessage(tester)), 'Playlist copied as NSP');
  });

  testWidgets('a lossy NSP export lists the loss and can be backed out of', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track])
      ..nspReport = const NspReport(
        direction: 'export',
        gaps: [
          NspGap(
            kind: 'field',
            code: 'unsupported_field',
            path: '/root/nodes/0',
            reason: 'nsp: unsupported field: kind',
            field: 'mediaType',
          ),
          NspGap(
            kind: 'sort',
            code: 'extra_sort_term',
            path: '/sorts/1',
            reason: 'nsp: the sort term title has no .nsp representation',
            field: 'title',
          ),
        ],
        notes: [
          NspGap(
            kind: 'entity',
            code: 'entity_widens',
            path: '/entity',
            reason: 'nsp: .nsp has no track/book distinction',
            value: 'tracks',
          ),
        ],
        rule: SmartRule(
          root: RuleNode.all([
            RuleNode.condition(field: 'genre', op: 'is', value: 'Rock'),
          ]),
        ),
      );
    final created = await repo.createPlaylist(
      name: 'Music only',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'mediaType', op: 'is', value: 'music'),
        ]),
      ),
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    Future<void> openMenu() async {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistOverflow),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistExportNsp),
      );
      await tester.pumpAndSettle();
    }

    await openMenu();

    // Gaps and a note in the app's words, worded from their codes, each
    // under the rule editor's name for its field.
    expect(find.text('NSP has no field for Media type.'), findsOneWidget);
    expect(
      find.text(
        'NSP sorts by one field only, so the later sort by Title goes.',
      ),
      findsOneWidget,
    );
    expect(find.textContaining('does not tell tracks from'), findsOneWidget);
    expect(find.textContaining('nsp:'), findsNothing);
    expect(find.text('Media type'), findsOneWidget);
    expect(find.text('Title'), findsOneWidget);
    // One row per gap rather than one paragraph of all of them.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspLossRow(2)),
      findsOneWidget,
    );
    // Counts what has no NSP form, not what the export drops: one of
    // the three is a note, which is a loss the format makes either way
    // and that a partial export does not drop.
    expect(find.text('3 parts of this rule have no NSP form.'), findsOneWidget);

    // Cancel exports nothing at all.
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(repo.nspExports, isEmpty);

    // Proceeding asks for the lossy one, which is the only way that
    // parameter is ever true.
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async => null,
    );
    await openMenu();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspProceed),
    );
    await tester.pumpAndSettle();
    expect(repo.nspExports, [
      (pid: created.pid, partial: true, ruleHash: null),
    ]);
  });

  testWidgets('a refused NSP export keeps the server\'s sentence', (
    tester,
  ) async {
    // The reachable refusal: the report answers, the person accepts the
    // loss, and then nothing survives - so the export 501s with a
    // sentence about the rule. `feature-unavailable` translated says
    // "this server is not running the feature that request needs", which
    // is both unhelpful and untrue.
    final repo = FakeRepository(items: const [_track])
      ..nspReport = const NspReport(
        direction: 'export',
        gaps: [
          NspGap(
            kind: 'field',
            code: 'unsupported_field',
            path: '/root/nodes/0',
            reason: 'nsp: unsupported field: mediaType',
            field: 'mediaType',
          ),
        ],
        rule: SmartRule(
          root: RuleNode.all([
            RuleNode.condition(field: 'genre', op: 'is', value: 'Rock'),
          ]),
        ),
      )
      ..nspExportError = const WaxDeckApiException(
        code: 'feature-unavailable',
        message:
            'nsp: nothing in this rule has an .nsp form, so a partial '
            'export would match the whole library',
      );
    final created = await repo.createPlaylist(
      name: 'Music only',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'mediaType', op: 'is', value: 'music'),
        ]),
      ),
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNsp),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspProceed),
    );
    await tester.pumpAndSettle();

    expect(repo.nspExports, [
      (pid: created.pid, partial: true, ruleHash: null),
    ]);
    expect(
      shellMessageText(raisedMessage(tester)),
      contains('nothing in this rule'),
    );
  });

  NspReport lossyReport(String hash, String genre) => NspReport(
    direction: 'export',
    ruleHash: hash,
    gaps: const [
      NspGap(
        kind: 'field',
        code: 'unsupported_field',
        path: '/root/nodes/1',
        reason: 'nsp: unsupported field: mediaType',
        field: 'mediaType',
      ),
    ],
    rule: SmartRule(
      root: RuleNode.all([
        RuleNode.condition(field: 'genre', op: 'is', value: genre),
      ]),
    ),
  );

  Future<Playlist> lossyPlaylist(FakeRepository repo) => repo.createPlaylist(
    name: 'Mostly exportable',
    kind: 'smart',
    rule: const SmartRule(
      root: RuleNode.all([
        RuleNode.condition(field: 'genre', op: 'is', value: 'Rock'),
        RuleNode.condition(field: 'mediaType', op: 'is', value: 'music'),
      ]),
    ),
  );

  Future<void> exportAsNsp(WidgetTester tester) async {
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNsp),
    );
    await tester.pumpAndSettle();
  }

  testWidgets('a rule that only reads differently is offered as it is', (
    tester,
  ) async {
    // Notes drop nothing: the file says the same rule, which re-imports
    // wider. "Cannot be exported" and "without them" would both be false.
    final repo = FakeRepository(items: const [_track])
      ..nspReport = const NspReport(
        direction: 'export',
        notes: [
          NspGap(
            kind: 'entity',
            code: 'entity_widens',
            path: '/entity',
            reason:
                'nsp: .nsp has no track/book distinction, so this rule '
                're-imports as one over every kind of item',
          ),
        ],
      );
    final created = await lossyPlaylist(repo);
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async => null,
    );

    await exportAsNsp(tester);

    expect(find.text('Some of this rule cannot be exported'), findsNothing);
    expect(find.text('This rule exports with a difference'), findsOneWidget);
    expect(find.textContaining('no NSP form'), findsNothing);
    expect(find.text('Export anyway'), findsOneWidget);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspProceed),
    );
    await tester.pumpAndSettle();
    expect(repo.nspExports, [
      (pid: created.pid, partial: false, ruleHash: null),
    ]);
  });

  testWidgets('the NSP loss dialog shows what the export keeps', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track])
      ..nspReport = lossyReport('00000000000000aa', 'Rock');
    final created = await lossyPlaylist(repo);
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async => null,
    );

    await exportAsNsp(tester);

    final keeps = find.bySemanticsIdentifier(
      SemanticsIds.playlistExportNspKeeps,
    );
    expect(keeps, findsOneWidget);
    expect(
      find.descendant(of: keeps, matching: find.text('What the export keeps')),
      findsOneWidget,
    );
    expect(
      find.descendant(of: keeps, matching: find.text('Genre is Rock')),
      findsOneWidget,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspProceed),
    );
    await tester.pumpAndSettle();
    expect(repo.nspExports, [
      (pid: created.pid, partial: true, ruleHash: '00000000000000aa'),
    ]);
  });

  testWidgets('an NSP loss past the cap says there is more', (tester) async {
    final repo = FakeRepository(items: const [_track])
      ..nspReport = lossyReport('00000000000000aa', 'Rock').copyTruncated();
    final created = await lossyPlaylist(repo);
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    await exportAsNsp(tester);

    expect(
      find.text('More than one part of this rule has no NSP form.'),
      findsOneWidget,
    );
  });

  testWidgets('a loss with nothing kept draws no keeps section', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track])
      ..nspReport = const NspReport(
        direction: 'export',
        ruleHash: '00000000000000aa',
        gaps: [
          NspGap(
            kind: 'field',
            code: 'unsupported_field',
            path: '/root/nodes/0',
            reason: 'nsp: unsupported field: mediaType',
            field: 'mediaType',
          ),
        ],
      );
    final created = await lossyPlaylist(repo);
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    await exportAsNsp(tester);

    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspLoss),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspKeeps),
      findsNothing,
    );
    // A partial export would refuse, so it is not offered.
    expect(
      find.text(
        'Nothing in this rule has an NSP form, so there is nothing to export.',
      ),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspProceed),
      findsNothing,
    );
  });

  testWidgets('a rule edited under the dialog is asked about again, once', (
    tester,
  ) async {
    const stale = WaxDeckApiException(
      code: 'conflict',
      message: 'the rule changed since the report was read; ask again',
    );
    final repo = FakeRepository(items: const [_track])
      ..nspReportQueue.addAll([
        lossyReport('00000000000000aa', 'Rock'),
        lossyReport('00000000000000bb', 'Jazz'),
      ])
      ..nspExportFailures.add(stale);
    final created = await lossyPlaylist(repo);
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async => null,
    );

    await exportAsNsp(tester);
    // In the dialog, not the header chip under it.
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.playlistExportNspKeeps),
        matching: find.text('Genre is Rock'),
      ),
      findsOneWidget,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspProceed),
    );
    await tester.pumpAndSettle();

    // The refusal re-reads the report and asks about the new rule.
    expect(repo.nspReports, [created.pid, created.pid]);
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.playlistExportNspKeeps),
        matching: find.text('Genre is Jazz'),
      ),
      findsOneWidget,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspProceed),
    );
    await tester.pumpAndSettle();

    expect(repo.nspExports, [
      (pid: created.pid, partial: true, ruleHash: '00000000000000aa'),
      (pid: created.pid, partial: true, ruleHash: '00000000000000bb'),
    ]);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportCopy),
      findsOneWidget,
    );
  });

  testWidgets('a second stale refusal stops and says so', (tester) async {
    const stale = WaxDeckApiException(
      code: 'conflict',
      message: 'the rule changed since the report was read; ask again',
    );
    final repo = FakeRepository(items: const [_track])
      ..nspReportQueue.addAll([
        lossyReport('00000000000000aa', 'Rock'),
        lossyReport('00000000000000bb', 'Jazz'),
      ])
      ..nspExportFailures.addAll([stale, stale]);
    final created = await lossyPlaylist(repo);
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    await exportAsNsp(tester);
    for (var i = 0; i < 2; i++) {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playlistExportNspProceed),
      );
      await tester.pumpAndSettle();
    }

    expect(repo.nspExports, hasLength(2));
    expect(repo.nspReports, hasLength(2));
    expect(
      shellMessageText(raisedMessage(tester)),
      'Something else changed this first. Take another look and try again.',
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspLoss),
      findsNothing,
    );
  });

  testWidgets('a report this playlist cannot answer never exports', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track])
      ..nspReportError = const WaxDeckApiException(
        code: 'catalog-maintenance',
        message: 'the catalog is temporarily under maintenance',
      );
    final created = await repo.createPlaylist(
      name: 'Unreachable',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'genre', op: 'is', value: 'Rock'),
        ]),
      ),
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNsp),
    );
    await tester.pumpAndSettle();

    // A code the table has a sentence for reads from the table, and
    // nothing is exported behind the failed question.
    expect(repo.nspExports, isEmpty);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspLoss),
      findsNothing,
    );
  });

  testWidgets('a manual playlist is not offered an NSP export', (tester) async {
    // There is no rule to write, and the server answers 501 for one:
    // offering the row would be an affordance that only ever refuses.
    final repo = FakeRepository(items: const [_track]);
    final created = await repo.createPlaylist(
      name: 'Road Trip',
      kind: 'static',
      itemPids: [_track.pid],
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNsp),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportM3u),
      findsOneWidget,
      reason: 'the other two exports are unchanged',
    );
  });

  testWidgets('a playlist without a cover falls back to the monogram', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.playlistsByPid['pl-BARE'] = _covered(pid: 'pl-BARE', artUrl: null);
    repo.playlistMembers['pl-BARE'] = [_track.pid];
    await _pump(tester, repo, const PlaylistsScreen());

    // The card is handed no artwork at all, which is what draws the
    // monogram rather than a broken image.
    final card = tester.widget<MediaCard>(find.byType(MediaCard));
    expect(card.data.artwork?.call(64), isNull);
  });

  testWidgets('resetting a cover hands the slot back to the generated one', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.playlistsByPid['pl-COVERED'] = _covered();
    repo.playlistMembers['pl-COVERED'] = [_track.pid];
    await _pump(tester, repo, const PlaylistScreen(pid: 'pl-COVERED'));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistResetCover),
    );
    await tester.pumpAndSettle();

    expect(
      repo.clearEntityArtworkCalls,
      contains((entityType: 'playlist', entityPid: 'pl-COVERED')),
    );
  });

  testWidgets('the set-cover action hides without a file picker', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.playlistsByPid['pl-COVERED'] = _covered();
    repo.playlistMembers['pl-COVERED'] = [_track.pid];
    await _pump(tester, repo, const PlaylistScreen(pid: 'pl-COVERED'));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    // The hide-when-null port contract is what keeps a platform with no
    // picker from offering a dead action; reset needs no picker and
    // stays.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistSetCover),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistResetCover),
      findsOneWidget,
    );
  });

  testWidgets('a picked image is uploaded as the playlist cover', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.playlistsByPid['pl-COVERED'] = _covered();
    repo.playlistMembers['pl-COVERED'] = [_track.pid];
    final bytes = Uint8List.fromList(List<int>.filled(64, 7));
    final picker = _CoverPicker(
      PickedAudioFile(
        name: 'cover.png',
        size: bytes.length,
        openRead: ([int? start, int? end]) => Stream.value(bytes),
      ),
    );
    await _pump(
      tester,
      repo,
      const PlaylistScreen(pid: 'pl-COVERED'),
      picker: picker,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSetCover));
    await tester.pumpAndSettle();

    expect(
      repo.entityArtworkCalls,
      contains((
        entityType: 'playlist',
        entityPid: 'pl-COVERED',
        byteCount: bytes.length,
      )),
    );
  });

  testWidgets('an unreadable image reports instead of throwing', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    repo.playlistsByPid['pl-COVERED'] = _covered();
    repo.playlistMembers['pl-COVERED'] = [_track.pid];
    // A file that vanished between the dialog and the read, or one the
    // process cannot open: the platform throws, not the API.
    final picker = _CoverPicker(
      PickedAudioFile(
        name: 'gone.png',
        size: 10,
        openRead: ([int? start, int? end]) =>
            Stream<List<int>>.error(const FileSystemException('no such file')),
      ),
    );
    final container = await _pump(
      tester,
      repo,
      const PlaylistScreen(pid: 'pl-COVERED'),
      picker: picker,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistSetCover));
    await tester.pumpAndSettle();

    expect(
      shellMessageText(raisedMessage(tester)),
      'Could not read that image. Choose it again, or another one.',
    );
    final defect = container.read(defectLogProvider).single;
    expect(defect.summary, contains('no such file'));
    expect(repo.entityArtworkCalls, isEmpty);
  });

  testWidgets('the add-to-playlist sheet waits within a short window', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(360, 300);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final gate = Completer<void>();
    final repo = FakeRepository(items: const [_track])
      ..listPlaylistsGate = gate;
    // Opened as the app opens it, so the sheet's own height bound and
    // its transition are what the wait has to fit.
    await _pump(
      tester,
      repo,
      Builder(
        builder: (context) => Center(
          child: WaxButton(
            label: 'Open',
            onPressed: () =>
                unawaited(showAddToPlaylistSheet(context, item: _track)),
          ),
        ),
      ),
    );
    await tester.tap(find.text('Open'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 400));

    expect(find.byType(AddToPlaylistSheet), findsOneWidget);
    expect(find.byType(SkeletonShapes), findsOneWidget);
    expect(tester.takeException(), isNull);
    gate.complete();
    await tester.pumpAndSettle();
  });

  testWidgets('the add-to-playlist sheet marks the lists already holding it', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    await repo.createPlaylist(
      name: 'Holds it',
      kind: 'static',
      itemPids: [_track.pid],
    );
    final empty = await repo.createPlaylist(name: 'Empty', kind: 'static');
    await _pump(tester, repo, const AddToPlaylistSheet(item: _track));

    expect(find.text('Already in this list'), findsOneWidget);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.addToPlaylistTarget(empty.pid)),
    );
    await tester.pumpAndSettle();

    expect(repo.playlistMembers[empty.pid], [_track.pid]);
  });

  testWidgets('a sheet whose lists fail to load says why, and asking again '
      'lists them', (tester) async {
    final repo = _ListsDown();
    await repo.createPlaylist(name: 'Empty', kind: 'static');
    await mountApp(
      tester,
      const AddToPlaylistSheet(item: _track),
      container: _container(repo),
      pushed: true,
    );
    // Past the default ladder's ten attempts: the failure is final.
    await tester.pump(const Duration(seconds: 40));
    await tester.pump();

    expect(
      find.text('The server ran into a problem it could not handle.'),
      findsOneWidget,
    );
    repo.down = false;
    await tester.tap(find.widgetWithText(WaxButton, 'Try again'));
    await tester.pumpAndSettle();
    expect(find.text('Empty'), findsOneWidget);
  });

  // A toast would sit under the sheet, which stays open.
  testWidgets('a refused add is said inside the sheet', (tester) async {
    final repo = FakeRepository(items: const [_track]);
    final gone = await repo.createPlaylist(name: 'Gone', kind: 'static');
    await _pump(tester, repo, const AddToPlaylistSheet(item: _track));
    repo.playlistsByPid.remove(gone.pid);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.addToPlaylistTarget(gone.pid)),
    );
    await tester.pumpAndSettle();
    expect(
      find.descendant(
        of: find.byType(AddToPlaylistSheet),
        matching: find.text('That is not here any more.'),
      ),
      findsOneWidget,
    );
  });

  // Answered while the sheet is on its way out, still mounted: the page
  // under it stays.
  for (final create in <bool>[false, true]) {
    testWidgets('the sheet dismissed as it '
        '${create ? 'makes a list' : 'adds'} leaves the page under it up', (
      tester,
    ) async {
      final gate = Completer<void>();
      final repo = FakeRepository(items: const [_track]);
      final target = await repo.createPlaylist(name: 'Mix', kind: 'static');
      if (create) {
        repo.createPlaylistGate = gate;
      } else {
        repo.addPlaylistItemsGate = gate;
      }
      await _pump(
        tester,
        repo,
        Builder(
          builder: (context) => Center(
            child: WaxButton(
              label: 'Open',
              onPressed: () =>
                  unawaited(showAddToPlaylistSheet(context, item: _track)),
            ),
          ),
        ),
      );
      await tester.tap(find.text('Open'));
      await tester.pumpAndSettle();
      if (create) {
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.addToPlaylistNew),
        );
        await tester.pumpAndSettle();
        await tester.enterText(
          find.bySemanticsIdentifier(SemanticsIds.playlistNameField),
          'From the player',
        );
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.playlistCreateConfirm),
        );
        await tester.pumpAndSettle();
      } else {
        await tester.tap(
          find.bySemanticsIdentifier(
            SemanticsIds.addToPlaylistTarget(target.pid),
          ),
        );
        await tester.pump();
      }

      await tester.tapAt(const Offset(4, 4));
      await tester.pump();
      gate.complete();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(find.text('Open'), findsOneWidget);
      expect(find.byType(AddToPlaylistSheet), findsNothing);
    });

    // Mounted until it has gone, with nobody left to read it.
    testWidgets('the sheet dismissed as it '
        '${create ? 'makes a list' : 'adds'}, then refused, is said in the '
        'shell', (tester) async {
      final gate = Completer<void>();
      final repo = FakeRepository(items: const [_track]);
      final target = await repo.createPlaylist(name: 'Mix', kind: 'static');
      if (create) {
        repo
          ..createPlaylistGate = gate
          ..createPlaylistError = const WaxDeckApiException(
            code: 'invalid-request',
            message: 'a playlist name is at most 200 characters',
          );
      } else {
        repo.addPlaylistItemsGate = gate;
      }
      await _pump(
        tester,
        repo,
        Builder(
          builder: (context) => Center(
            child: WaxButton(
              label: 'Open',
              onPressed: () =>
                  unawaited(showAddToPlaylistSheet(context, item: _track)),
            ),
          ),
        ),
      );
      await tester.tap(find.text('Open'));
      await tester.pumpAndSettle();
      if (create) {
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.addToPlaylistNew),
        );
        await tester.pumpAndSettle();
        await tester.enterText(
          find.bySemanticsIdentifier(SemanticsIds.playlistNameField),
          'From the player',
        );
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.playlistCreateConfirm),
        );
        await tester.pumpAndSettle();
      } else {
        await tester.tap(
          find.bySemanticsIdentifier(
            SemanticsIds.addToPlaylistTarget(target.pid),
          ),
        );
        await tester.pump();
        // Deleted elsewhere while the add is out.
        repo.playlistsByPid.remove(target.pid);
      }

      await tester.tapAt(const Offset(4, 4));
      await tester.pump();
      gate.complete();
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(find.text('Open'), findsOneWidget);
      expect(find.byType(AddToPlaylistSheet), findsNothing);
      expect(
        shellMessageText(raisedMessage(tester)),
        create
            ? 'a playlist name is at most 200 characters'
            : 'That is not here any more.',
      );
    });
  }

  testWidgets('the sheet makes a new list and drops the item in it', (
    tester,
  ) async {
    final repo = FakeRepository(items: const [_track]);
    await _pump(tester, repo, const AddToPlaylistSheet(item: _track));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.addToPlaylistNew));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.playlistNameField),
      'From the player',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistCreateConfirm),
    );
    await tester.pumpAndSettle();

    final made = repo.playlistsByPid.values.singleWhere(
      (p) => p.name == 'From the player',
    );
    expect(repo.playlistMembers[made.pid], [_track.pid]);
  });

  // The guard is the item the caller names, never the one the
  // controller's own state holds at that position.
  test(
    'a removal names the item the caller saw, not the one held now',
    () async {
      final repo = FakeRepository(items: const [_track, _second]);
      final created = await repo.createPlaylist(
        name: 'Raced',
        kind: 'static',
        itemPids: [_track.pid, _second.pid],
      );
      final container = appContainer(repo: repo);
      await container.read(playlistDetailProvider(created.pid).future);

      await expectLater(
        container
            .read(playlistDetailProvider(created.pid).notifier)
            .removeAt(0, itemPid: _second.pid),
        throwsA(isA<WaxDeckApiException>()),
      );
      expect(repo.removedPlaylistEntries, [
        (position: 0, itemPid: _second.pid),
      ]);
      expect(repo.playlistMembers[created.pid], [_track.pid, _second.pid]);
    },
  );

  group('rule summaries', () {
    // The date symbols come with it: nothing here loads the global
    // Material delegate that normally supplies them.
    late AppLocalizations l10n;

    setUpAll(() async {
      await initializeDateFormatting();
      l10n = await AppLocalizations.delegate.load(const Locale('en'));
    });

    test('read as phrases rather than as field names', () {
      expect(
        describeRule(
          l10n,
          const SmartRule(
            root: RuleNode.all([
              RuleNode.condition(
                field: 'albumArtist',
                op: 'isNot',
                value: 'Various',
              ),
              RuleNode.condition(field: 'starred', op: 'is', value: 'true'),
            ]),
            sorts: [RuleSort(field: 'playCount', desc: true)],
            limit: 25,
            limitMode: 'random',
          ),
        ),
        [
          'Album artist is not Various',
          'Starred is yes',
          // The field's own label: lower-casing a noun mid-phrase is
          // an English rule, and the chip is a label.
          'By Play count, highest first',
          '25 at random',
        ],
      );
    });

    test('the fields an NSP import brings have names of their own', () async {
      final es = await AppLocalizations.delegate.load(const Locale('es'));
      const fields = <String>[
        'relPath',
        'composer',
        'recordingMbid',
        'albumMbid',
        'releaseGroupMbid',
      ];
      expect(
        [for (final f in fields) ruleFieldLabel(l10n, f)],
        <String>[
          'Path in library',
          'Composer',
          'Recording MBID',
          'Album MBID',
          'Release group MBID',
        ],
      );
      expect(
        [for (final f in fields) ruleFieldLabel(es, f)],
        <String>[
          'Ruta en la biblioteca',
          'Compositor',
          'MBID de grabación',
          'MBID del álbum',
          'MBID del grupo de lanzamiento',
        ],
      );
    });

    test('the audiobook fields have names in both languages', () async {
      final es = await AppLocalizations.delegate.load(const Locale('es'));
      const fields = <String>['author', 'narrator', 'series'];
      expect(
        [for (final f in fields) ruleFieldLabel(l10n, f)],
        <String>['Author', 'Narrator', 'Series'],
      );
      expect(
        [for (final f in fields) ruleFieldLabel(es, f)],
        <String>['Autor', 'Narrador', 'Serie'],
      );
    });

    test('a date value reads as a day, not as an instant', () {
      expect(
        describeCondition(
          l10n,
          const RuleNode.condition(
            field: 'addedAt',
            op: 'after',
            value: '2026-01-15T00:00:00.000Z',
          ),
        ),
        startsWith('Added at is after Jan 1'),
      );
    });

    test('a tag key keeps the word its owner typed', () {
      expect(
        describeCondition(
          l10n,
          const RuleNode.condition(
            field: 'tag.mood',
            op: 'contains',
            value: 'rainy',
          ),
        ),
        'Tag: mood contains rainy',
      );
    });

    test('a negated group leads with what it excludes', () {
      expect(
        describeRule(
          l10n,
          const SmartRule(
            root: RuleNode(
              type: 'not',
              node: RuleNode.any([
                RuleNode.condition(
                  field: 'mediaType',
                  op: 'is',
                  value: 'audiobook',
                ),
                RuleNode.condition(
                  field: 'mediaType',
                  op: 'is',
                  value: 'podcast',
                ),
              ]),
            ),
          ),
        ),
        ['None of', 'Media type is audiobook', 'Media type is podcast'],
      );
    });

    test('a negation over one condition says so rather than heading it', () {
      expect(
        describeRule(
          l10n,
          const SmartRule(
            root: RuleNode(
              type: 'not',
              node: RuleNode.any([
                RuleNode.condition(field: 'genre', op: 'is', value: 'Ambient'),
              ]),
            ),
          ),
        ),
        ['Not', 'Genre is Ambient'],
      );
    });

    test('a shape the chip row cannot draw says so instead of lying', () {
      expect(
        describeRule(
          l10n,
          const SmartRule(
            root: RuleNode.all([
              RuleNode.any([
                RuleNode.condition(field: 'genre', op: 'is', value: 'Rock'),
              ]),
            ]),
          ),
        ),
        ['Nested conditions'],
      );
    });

    test('a playlist value reads as its name, and as its pid without one', () {
      const node = RuleNode.condition(
        field: 'playlist',
        op: 'isNot',
        value: 'pl-archive',
      );
      expect(
        describeCondition(
          l10n,
          node,
          playlistName: (pid) => pid == 'pl-archive' ? 'Archive' : null,
        ),
        'Playlist is not Archive',
      );
      // A rule pointing at a list this reader cannot see still has to
      // say something true.
      expect(describeCondition(l10n, node), 'Playlist is not pl-archive');
    });
  });

  group('the create dialog', () {
    Finder id(String id) => find.bySemanticsIdentifier(id);

    Future<void> open(WidgetTester tester, Size size) async {
      setWindow(tester, size);
      final repo = FakeRepository(items: const [_track])
        ..createPlaylistError = const WaxDeckApiException(
          code: 'invalid-request',
          message: 'a playlist with that name already exists',
          statusCode: 400,
        );
      await _pump(tester, repo, const PlaylistsScreen());
      await tester.tap(id(SemanticsIds.playlistAdd));
      await tester.pumpAndSettle();
    }

    testWidgets('choosing smart does not move the chips', (tester) async {
      await open(tester, const Size(1280, 900));
      final chip = id(SemanticsIds.playlistCreateKind('smart'));
      final before = tester.getRect(chip);
      await tester.tap(chip);
      await tester.pumpAndSettle();
      expect(
        find.text(AppLocalizationsEn().playlistKindSmartHelp),
        findsOneWidget,
      );
      expect(tester.getRect(chip), before);
    });

    testWidgets('scrolls over a keyboard', (tester) async {
      await open(tester, const Size(375, 667));
      await tester.tap(id(SemanticsIds.playlistCreateKind('smart')));
      tester.view.viewInsets = const FakeViewPadding(bottom: 260);
      await tester.pumpAndSettle();
      expect(tester.takeException(), isNull);

      final shared = id(SemanticsIds.playlistCreateShared);
      await tester.ensureVisible(shared);
      await tester.pumpAndSettle();
      expect(shared.hitTestable(), findsOneWidget);
      expect(
        id(SemanticsIds.playlistCreateConfirm).hitTestable(),
        findsOneWidget,
      );

      // Nameless, so refused: the line shows over the keyboard.
      await tester.tap(id(SemanticsIds.playlistCreateConfirm));
      await tester.pumpAndSettle();
      expect(
        find.text(AppLocalizationsEn().playlistNameRequired).hitTestable(),
        findsOneWidget,
      );
    });

    testWidgets('keeps out of its scrollbar', (tester) async {
      await tester.runAsync(loadBundledType);
      await open(tester, const Size(1280, 600));
      await tester.tap(id(SemanticsIds.playlistCreateKind('smart')));
      await tester.pumpAndSettle();
      await tester.tap(id(SemanticsIds.playlistCreateConfirm));
      await tester.pumpAndSettle();
      expectScrollLanesClear(tester, 'the create form');
      await expectTallest(tester);
    }, variant: TargetPlatformVariant.only(TargetPlatform.linux));
  });

  testWidgets('the details and name dialogs keep out of their scrollbar', (
    tester,
  ) async {
    setWindow(tester, const Size(1280, 600));
    final repo = FakeRepository(items: const [_track]);
    final mine = await repo.createPlaylist(name: 'Road Trip', kind: 'static');
    await _pump(
      tester,
      repo,
      Builder(
        builder: (context) => Column(
          children: <Widget>[
            WaxButton(
              label: 'Details',
              onPressed: () => unawaited(promptPlaylistDetails(context, mine)),
            ),
            WaxButton(
              label: 'Name',
              onPressed: () => unawaited(
                promptPlaylistName(
                  context,
                  title: 'New playlist',
                  confirmLabel: 'Create',
                ),
              ),
            ),
          ],
        ),
      ),
    );
    for (final dialog in const <String>['Details', 'Name']) {
      await tester.tap(find.text(dialog));
      await tester.pumpAndSettle();
      expect(find.byType(WaxFormDialog), findsOneWidget);
      expectScrollLanesClear(tester, dialog);
      await tester.tap(find.text('Cancel'));
      await tester.pumpAndSettle();
    }
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

  testWidgets('the NSP loss report keeps clear of its scrollbar', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..nspReport = NspReport(
        direction: 'export',
        ruleHash: 'h1',
        gaps: [
          for (var i = 0; i < 12; i++)
            NspGap(
              kind: 'field',
              code: 'unsupported_field',
              path: '/root/nodes/$i',
              reason: 'nsp: unsupported field: mediaType',
              field: 'mediaType',
            ),
        ],
        rule: const SmartRule(
          root: RuleNode.all([
            RuleNode.condition(field: 'genre', op: 'is', value: 'Rock'),
          ]),
        ),
      );
    final created = await repo.createPlaylist(
      name: 'Mostly exportable',
      kind: 'smart',
      rule: const SmartRule(
        root: RuleNode.all([
          RuleNode.condition(field: 'genre', op: 'is', value: 'Rock'),
        ]),
      ),
    );
    await _pump(tester, repo, PlaylistScreen(pid: created.pid));
    tester.view.devicePixelRatio = 1;
    tester.view.physicalSize = const Size(1280, 600);
    addTearDown(tester.view.reset);
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playlistOverflow));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNsp),
    );
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.playlistExportNspLoss),
      findsOneWidget,
    );
    expectScrollLanesClear(tester, 'the gaps');
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

  testWidgets('a range keeps both its boxes on a narrow screen, and a date box '
      'its hint', (tester) async {
    tester.view.physicalSize = const Size(390, 844);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await tester.runAsync(loadBundledType);
    final repo = FakeRepository(items: const [_track])
      ..ruleFields = _dateAndAdvisoryFields;
    await _pump(tester, repo, const RuleEditorScreen(createName: 'Since'));
    await _dropMusicStart(tester);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.ruleAddCondition));
    await tester.pumpAndSettle();
    await _pick(tester, SemanticsIds.ruleField(0), 'Release date');
    final hint = tester.renderObject<RenderParagraph>(
      find.descendant(
        of: find.text('2019 or 2019-03-08'),
        matching: find.byType(RichText),
      ),
    );
    expect(hint.didExceedMaxLines, isFalse);
    expect(
      hint.size.width,
      greaterThanOrEqualTo(hint.getMaxIntrinsicWidth(20)),
    );

    await _pick(tester, SemanticsIds.ruleOp(0), 'is between');
    for (final id in [
      SemanticsIds.ruleValue(0),
      SemanticsIds.ruleValueHigh(0),
    ]) {
      final box = tester.getRect(find.bySemanticsIdentifier(id));
      expect(box.left, greaterThanOrEqualTo(0));
      expect(box.right, lessThanOrEqualTo(390));
    }
  });
}

/// Drags the row at [index] onto the row above it by its handle.
///
/// The target comes from where that row actually is rather than from a
/// guessed offset: row height moves with the density and the text scale,
/// and a drag that falls short of the next row reorders nothing.
Future<void> _dragUp(WidgetTester tester, int index) async {
  Offset handleAt(int at) => tester.getCenter(
    find.bySemanticsIdentifier(SemanticsIds.playlistEntryDrag(at)),
  );
  final from = handleAt(index);
  final to = handleAt(index - 1);
  final gesture = await tester.startGesture(from);
  // The listener starts the drag on pointer down; the pump lets the list
  // take it before the move, and the steps let it settle each frame the
  // way a finger would.
  await tester.pump(kLongPressTimeout);
  for (var step = 1; step <= 4; step++) {
    await gesture.moveTo(Offset.lerp(from, to, step / 4)!);
    await tester.pump(const Duration(milliseconds: 16));
  }
  await gesture.up();
  await tester.pumpAndSettle();
}

/// Every custom action label the rows declare.
///
/// Read off the widgets rather than off the semantics tree: the actions
/// are what the rows promise, and a test that walks the compiled tree
/// would be testing the merge rules instead.
Set<String> _moveActionLabels(WidgetTester tester) => <String>{
  for (final widget in tester.widgetList<Semantics>(find.byType(Semantics)))
    for (final action
        in widget.properties.customSemanticsActions?.keys ??
            const <CustomSemanticsAction>[])
      if (action.label != null) action.label!,
};

/// Chooses [label] in the picker wearing [semanticsId].
///
/// A dropdown menu opens into an overlay, so the entry is tapped by its
/// text; the picker itself is found by its handle, which is what keeps
/// two pickers on one row apart.
Future<void> _pick(
  WidgetTester tester,
  String semanticsId,
  String label,
) async {
  await tester.tap(find.bySemanticsIdentifier(semanticsId));
  await tester.pumpAndSettle();
  await tester.tap(find.text(label).last);
  await tester.pumpAndSettle();
}

/// Removes the music condition a new rule set opens with.
Future<void> _dropMusicStart(WidgetTester tester) async {
  await tester.tap(
    find.bySemanticsIdentifier(SemanticsIds.ruleConditionRemove(0)),
  );
  await tester.pumpAndSettle();
}

/// What the box wearing [semanticsId] holds.
String _boxText(WidgetTester tester, String semanticsId) => tester
    .widget<WaxTextField>(waxControl<WaxTextField>(semanticsId))
    .controller!
    .text;

/// Types [text] into the box wearing [semanticsId], then lets the preview
/// debounce and its answer land.
Future<void> _typeInto(
  WidgetTester tester,
  String semanticsId,
  String text,
) async {
  await tester.enterText(find.bySemanticsIdentifier(semanticsId), text);
  await tester.pump(const Duration(seconds: 1));
  await tester.pumpAndSettle();
}

/// What the rule editor's limit box holds.
String _limitText(WidgetTester tester) =>
    _boxText(tester, SemanticsIds.ruleLimitValue);

/// Types [text] into the rule editor's limit box and settles.
Future<void> _typeLimit(WidgetTester tester, String text) =>
    _typeInto(tester, SemanticsIds.ruleLimitValue, text);

extension on NspReport {
  /// This report as one that stopped at the server's cap.
  NspReport copyTruncated() => NspReport(
    direction: direction,
    gaps: gaps,
    notes: notes,
    truncated: true,
    ruleHash: ruleHash,
    rule: rule,
  );
}

const _dateAndAdvisoryFields = RuleFields(
  fields: [
    RuleField(
      name: 'releaseDate',
      kind: 'partialDate',
      ops: ['is', 'startsWith', 'before', 'after', 'inTheRange'],
      userState: false,
      sortable: true,
    ),
    RuleField(
      name: 'originalDate',
      kind: 'partialDate',
      ops: ['is', 'startsWith', 'before', 'after', 'inTheRange'],
      userState: false,
      sortable: true,
    ),
    RuleField(
      name: 'advisory',
      kind: 'advisory',
      ops: ['is', 'isNot'],
      userState: false,
      sortable: true,
    ),
  ],
  tagKeys: [],
);
