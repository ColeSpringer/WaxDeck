import 'dart:async';
import 'dart:typed_data';

import 'package:flutter/rendering.dart' show RenderParagraph;
import 'package:flutter/semantics.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/podcasts/podcasts_screen.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/auth/oidc_flow.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/metadata/artwork_manager.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/player/playback_session.dart';
import 'package:waxdeck/src/podcasts/episode_actions.dart';
import 'package:waxdeck/src/podcasts/episode_row.dart';
import 'package:waxdeck/src/podcasts/episode_screen.dart';
import 'package:waxdeck/src/podcasts/podcasts_controller.dart';
import 'package:waxdeck/src/podcasts/show_actions.dart';
import 'package:waxdeck/src/podcasts/show_screen.dart';
import 'package:waxdeck/src/podcasts/subscription_settings_sheet.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/settings/client_prefs.dart';
import 'package:waxdeck/src/shell/async_sliver_face.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/uploads/file_picker_port.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'entity_header_bar.dart';
import 'fakes.dart';
import 'left_page.dart';
import 'player_host.dart';
import 'router_stack.dart';
import 'scroll_lane.dart';
import 'secondary_click.dart';
import 'sheet_notes.dart';
import 'wax_finders.dart';

const showPid = 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01';
const downloadedPid = 'tr-01JZX5N8QW3F4V9T2B7KDEP0001';
const remotePid = 'tr-01JZX5N8QW3F4V9T2B7KDEP0002';

FakeRepository _repo() => FakeRepository()
  ..addSubscription(testShow(showPid))
  ..episodesByShow[showPid] = <EpisodeSummary>[
    testEpisode(downloadedPid, title: 'Fetched Episode'),
    testEpisode(remotePid, title: 'Remote Episode', downloaded: false),
  ];

Future<ProviderContainer> _pump(
  WidgetTester tester,
  FakeRepository repo, {
  Size size = const Size(900, 1800),
  UrlOpenerPort? opener,
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return pumpApp(
    tester,
    const ShowScreen(pid: showPid),
    container: appContainer(
      repo: repo,
      extra: [if (opener != null) urlOpenerProvider.overrideWithValue(opener)],
    ),
  );
}

/// A show of [count] parts, the last one out the only one fetched.
const _oldest = SubscriptionSettings(episodeOrder: EpisodeOrder.oldest);

FakeRepository _serial({
  int count = 60,
  SubscriptionSettings? settings = const SubscriptionSettings(),
  bool fetched = true,
}) {
  final show = testShow(showPid);
  final repo = FakeRepository()..shows[showPid] = show;
  if (settings != null) repo.addSubscription(show, settings: settings);
  return repo
    ..episodesByShow[showPid] = <EpisodeSummary>[
      for (var part = count; part > 0; part--)
        testEpisode(
          'tr-part$part',
          title: 'Part $part',
          publishedAt: DateTime.utc(2026).add(Duration(days: part)),
          downloaded: fetched && part == count,
          season: part > count ~/ 2 ? 2 : 1,
        ),
    ];
}

/// Puts the show's episodes in [order], a wire name, from their control.
Future<void> _order(WidgetTester tester, String order) async {
  await tester.tap(
    find.bySemanticsIdentifier(SemanticsIds.listSort('episodes')),
  );
  await tester.pumpAndSettle();
  await tester.tap(
    find.bySemanticsIdentifier(SemanticsIds.listSortOption(order)),
  );
  await tester.pumpAndSettle();
}

String _firstRow(WidgetTester tester) =>
    tester.widget<EpisodeRow>(find.byType(EpisodeRow).first).episode.title;

/// Stops what a test started: a playing engine keeps a ticker running,
/// and a pending timer fails at teardown rather than where it began.
Future<void> _stop(WidgetTester tester, ProviderContainer container) async {
  container.read(queueControllerProvider.notifier).clear();
  await tester.pumpAndSettle();
}

/// Refuses to fetch the episodes in [refused].
class _RefusedFetches extends FakeRepository {
  _RefusedFetches(this.refused);

  final Set<String> refused;

  @override
  Future<void> fetchEpisode(String pid) async {
    if (refused.contains(pid)) {
      throw const WaxDeckApiException(code: 'unavailable', message: 'busy');
    }
    await super.fetchEpisode(pid);
  }
}

void main() {
  group('the order of the episodes', () {
    testWidgets('Oldest first is asked for and kept on the show', (
      tester,
    ) async {
      final repo = _serial();
      await _pump(tester, repo);
      expect(_firstRow(tester), 'Part 60');

      await _order(tester, 'oldest');

      expect(repo.listEpisodesSorts.last, EpisodeOrder.oldest);
      expect(_firstRow(tester), 'Part 1');
      expect(find.text('Oldest first'), findsOneWidget);
      expect(
        repo.subscriptions[showPid]?.settings.episodeOrder,
        EpisodeOrder.oldest,
      );
    });

    testWidgets('a show kept oldest first opens in it and pages on in it', (
      tester,
    ) async {
      final repo = _serial(
        settings: const SubscriptionSettings(episodeOrder: EpisodeOrder.oldest),
      );
      await _pump(tester, repo);
      expect(_firstRow(tester), 'Part 1');

      await tester.scrollUntilVisible(
        find.text('Part 60'),
        600,
        scrollable: find.byType(Scrollable).first,
      );
      expect(repo.listEpisodesSorts.last, EpisodeOrder.oldest);
    });

    testWidgets('changes at once, drawing no row in the order before', (
      tester,
    ) async {
      final repo = _serial();
      await _pump(tester, repo);
      final save = repo.putSubscriptionSettingsGate = Completer<void>();
      final read = repo.listEpisodesGate = Completer<void>();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.listSort('episodes')),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.listSortOption('oldest')),
      );
      await tester.pump();
      await tester.pump(const Duration(seconds: 1));
      expect(find.text('Oldest first'), findsOneWidget);
      expect(find.byType(EpisodeRow), findsNothing);

      read.complete();
      await tester.pumpAndSettle();
      expect(_firstRow(tester), 'Part 1');
      expect(repo.subscriptions[showPid]?.settings.episodeOrder, isNull);
      save.complete();
      await tester.pumpAndSettle();
      expect(_firstRow(tester), 'Part 1');
    });

    testWidgets('a change of the order leaves the show\'s other settings as '
        'they are on the server', (tester) async {
      final repo = _serial();
      await _pump(tester, repo);
      // Another device's, made since this page read the show.
      await repo.putSubscriptionSettings(
        showPid,
        const SubscriptionSettings(
          retentionKeep: 5,
          autoDownload: true,
          folder: 'Serials',
          speed: 1.5,
          skipIntroSeconds: 30,
        ),
      );

      await _order(tester, 'oldest');

      final kept = repo.subscriptions[showPid]!.settings;
      expect(kept.episodeOrder, EpisodeOrder.oldest);
      expect(kept.retentionKeep, 5);
      expect(kept.autoDownload, isTrue);
      expect(kept.folder, 'Serials');
      expect(kept.speed, 1.5);
      expect(kept.skipIntroSeconds, 30);
    });

    testWidgets('of a show that is not followed lasts the session', (
      tester,
    ) async {
      final repo = _serial(settings: null);
      final container = await _pump(tester, repo);
      await _order(tester, 'oldest');
      expect(_firstRow(tester), 'Part 1');
      expect(repo.putSubscriptionSettingsCalls, isEmpty);

      // Left, and opened again.
      await pumpApp(tester, const SizedBox.shrink(), container: container);
      await pumpApp(
        tester,
        const ShowScreen(pid: showPid),
        container: container,
      );
      expect(_firstRow(tester), 'Part 1');

      // Followed, it stays put and is kept with the follow.
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.podcastSubscribe),
      );
      await tester.pumpAndSettle();
      expect(repo.subscriptions, contains(showPid));
      expect(_firstRow(tester), 'Part 1');
      expect(repo.putSubscriptionSettingsCalls, hasLength(1));
      expect(
        repo.subscriptions[showPid]!.settings.episodeOrder,
        EpisodeOrder.oldest,
      );
    });

    testWidgets('an order that could not be saved goes back', (tester) async {
      final repo = _serial()
        ..putSubscriptionSettingsError = const WaxDeckApiException(
          code: 'internal',
          message: 'boom',
          statusCode: 500,
        );
      tester.view.physicalSize = const Size(900, 1800);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final container = await openPushed(
        tester,
        const ShowScreen(pid: showPid),
        repo,
      );
      await _order(tester, 'oldest');

      expect(find.text('Newest first'), findsOneWidget);
      expect(_firstRow(tester), 'Part 60');
      expect(
        shellMessageText(raisedMessage(tester)),
        'The server ran into a problem it could not handle.',
      );
      expect(bellRows(container), hasLength(1));

      repo.putSubscriptionSettingsError = null;
      await _order(tester, 'oldest');
      expect(_firstRow(tester), 'Part 1');
      expect(bellRows(container), isEmpty);
    });

    testWidgets('unfollowing a show read from its oldest end still asks about '
        'its downloads', (tester) async {
      final repo = _serial(
        settings: const SubscriptionSettings(episodeOrder: EpisodeOrder.oldest),
      );
      await _pump(tester, repo);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.podcastUnsubscribe),
      );
      await tester.pumpAndSettle();
      expect(repo.unsubscribeCalls, isEmpty);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.unsubscribeRemoveFiles),
      );
      await tester.pumpAndSettle();
      expect(repo.unsubscribeRemoveDownloadsCalls, <String>[showPid]);
    });

    testWidgets('a season chosen before it changed can still be left', (
      tester,
    ) async {
      await _pump(tester, _serial(count: 120));
      final season = find.bySemanticsIdentifier(
        SemanticsIds.showEpisodeFilter('season-2'),
      );
      await tester.tap(season);
      await tester.pumpAndSettle();
      await _order(tester, 'oldest');

      // The oldest page is all season 1.
      expect(find.byType(EpisodeRow), findsNothing);
      await tester.tap(season);
      await tester.pumpAndSettle();
      expect(_firstRow(tester), 'Part 1');
    });

    testWidgets('its control and the search share one row on a phone', (
      tester,
    ) async {
      await _pump(tester, _serial(), size: const Size(360, 780));
      final sort = tester.getRect(
        find.bySemanticsIdentifier(SemanticsIds.listSort('episodes')),
      );
      final search = tester.getRect(
        find.bySemanticsIdentifier(SemanticsIds.showEpisodeSearch),
      );
      expect(sort.center.dy, closeTo(search.center.dy, 1));
      expect(sort.right, lessThanOrEqualTo(360));
      expect(sort.left, greaterThan(search.right));
    });

    testWidgets('the search has all of the row its control leaves', (
      tester,
    ) async {
      await _pump(tester, _serial(), size: const Size(800, 1000));
      final sort = tester.getRect(
        find.bySemanticsIdentifier(SemanticsIds.listSort('episodes')),
      );
      final search = tester.getRect(
        find.bySemanticsIdentifier(SemanticsIds.showEpisodeSearch),
      );
      // The field's own inset, then the gap.
      expect(sort.left - search.right, lessThan(32));
      expect(search.width, greaterThan(400));
    });
  });

  group('what was said of a show', () {
    Future<ProviderContainer> open(WidgetTester tester, FakeRepository repo) {
      tester.view.physicalSize = const Size(900, 1800);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      return openPushed(tester, const ShowScreen(pid: showPid), repo);
    }

    testWidgets('a play refused from its card is settled by an episode of it '
        'played from its page', (tester) async {
      final container = await open(tester, _repo());
      keepProblems(container, ShellChannel.podcasts, ['play:$showPid']);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.episode(downloadedPid)),
      );
      await frames(tester);
      expect(container.read(queueControllerProvider).pids, [downloadedPid]);
      expect(bellRows(container), isEmpty);
      await _stop(tester, container);
    });

    testWidgets('a follow from its page settles the feed an import could not '
        'add', (tester) async {
      final show = testShow(showPid);
      final repo = FakeRepository()
        ..shows[showPid] = show
        ..episodesByShow[showPid] = <EpisodeSummary>[];
      final container = await open(tester, repo);
      keepProblems(container, ShellChannel.opml, [show.feedUrl!]);
      keepProblems(container, ShellChannel.podcasts, [show.feedUrl!]);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.podcastSubscribe),
      );
      await tester.pumpAndSettle();
      expect(bellRows(container), isEmpty);
    });

    testWidgets('goes with it as it is unfollowed', (tester) async {
      final repo = FakeRepository()
        ..addSubscription(testShow(showPid))
        ..episodesByShow[showPid] = <EpisodeSummary>[
          testEpisode(remotePid, downloaded: false),
        ];
      final container = await open(tester, repo);
      keepProblems(container, ShellChannel.podcasts, [
        for (final verb in const ['refresh', 'play', 'settings', 'follow'])
          '$verb:$showPid',
        'refresh:pc-other',
      ]);
      keepProblems(container, ShellChannel.markOlder, [showPid]);
      keepProblems(container, ShellChannel.episodes, [
        for (final verb in const ['fetch', 'queue', 'played', 'remove'])
          '$verb:$remotePid',
      ]);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.podcastUnsubscribe),
      );
      await tester.pumpAndSettle();
      expect(bellWords(container), ['podcasts refresh:pc-other']);
    });

    testWidgets('a voice boost the player could not store is settled by the '
        'settings sheet that stores it', (tester) async {
      final container = await open(tester, _repo());
      keepProblems(container, ShellChannel.spokenEffects, [showPid]);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.podcastSettingsOpen),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.descendant(
          of: find.byKey(const Key('podcast-settings-boost')),
          matching: find.byType(WaxSwitch),
        ),
      );
      await tester.pump();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.podcastSettingsSave),
      );
      await tester.pumpAndSettle();
      expect(bellRows(container), isEmpty);
    });

    testWidgets('with no episode, its card says so', (tester) async {
      final repo = FakeRepository()
        ..addSubscription(testShow(showPid))
        ..episodesByShow[showPid] = <EpisodeSummary>[];
      final container = await openPushed(tester, const PodcastsScreen(), repo);
      final card = tester.widget<MediaCard>(find.byType(MediaCard).first);
      card.onPlay!();
      await tester.pumpAndSettle();
      expect(bellWords(container), [
        'There is nothing to play in ${testShow(showPid).title}.',
      ]);
    });
  });

  testWidgets('a refresh redraws the header and the episodes it has', (
    tester,
  ) async {
    // Two faces on this screen, both deciding from the value rather
    // than from the state's runtime type: a reload carries what it had.
    final repo = _repo();
    final container = await _pump(tester, repo);
    expect(find.byType(AsyncSliverFace<PodcastDetail>), findsOneWidget);
    expect(find.byType(AsyncSliverFace<EpisodeListState>), findsOneWidget);
    final episode = find.bySemanticsIdentifier(
      SemanticsIds.episode(downloadedPid),
    );
    expect(episode, findsOneWidget);

    final detailGate = Completer<void>();
    final episodesGate = Completer<void>();
    repo.podcastGate = detailGate;
    repo.listEpisodesGate = episodesGate;
    container
      ..invalidate(podcastDetailProvider(showPid))
      ..invalidate(episodesProvider(showPid));
    await tester.pump();
    await tester.pump();

    expect(find.text('The Prancing Pony Hour'), findsWidgets);
    expect(episode, findsOneWidget);
    expect(
      find.byType(SkeletonShapes),
      findsNothing,
      reason: 'a reload must not blank the show it already holds',
    );
    detailGate.complete();
    episodesGate.complete();
    repo
      ..podcastGate = null
      ..listEpisodesGate = null;
    await tester.pumpAndSettle();
  });

  testWidgets('the header row is one action bar holding every verb', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(
        testShow(
          showPid,
          funding: const PodcastFunding(url: 'https://pony.example/give'),
        ),
      )
      ..episodesByShow[showPid] = <EpisodeSummary>[];
    final opener = _Opener();
    await _pump(tester, repo, opener: opener);

    expectHeaderOnActionBar();
    for (final id in <String>[
      SemanticsIds.podcastUnsubscribe,
      SemanticsIds.podcastSupport,
      SemanticsIds.podcastSettingsOpen,
      SemanticsIds.showOverflow,
    ]) {
      expect(inActionBar(id), findsOneWidget, reason: id);
    }
    final support = tester.widget<WaxButton>(
      waxControl<WaxButton>(SemanticsIds.podcastSupport),
    );
    expect(
      support.icon,
      WaxIcons.openExternal,
      reason: 'it leaves the app; the star means rating',
    );

    await tester.tap(waxControl<WaxButton>(SemanticsIds.podcastSupport));
    await tester.pump();
    expect(opener.opened, ['https://pony.example/give']);
  });

  testWidgets('Follow and Following are one pill that keeps its place', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..shows[showPid] = testShow(showPid)
      ..episodesByShow[showPid] = <EpisodeSummary>[];
    await _pump(tester, repo);

    Key? keyOf(String id) =>
        tester.widget<WaxButton>(waxControl<WaxButton>(id)).key;
    final follow = keyOf(SemanticsIds.podcastSubscribe);
    expect(follow, isNotNull);
    final element = tester.element(
      waxControl<WaxButton>(SemanticsIds.podcastSubscribe),
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastSubscribe));
    await tester.pumpAndSettle();

    expect(keyOf(SemanticsIds.podcastUnsubscribe), follow);
    expect(
      tester.element(waxControl<WaxButton>(SemanticsIds.podcastUnsubscribe)),
      same(element),
      reason: 'the element survives the flip',
    );
  });

  testWidgets('renders the header and the episode list', (tester) async {
    await _pump(tester, _repo());

    expect(find.text('The Prancing Pony Hour'), findsWidgets);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.episode(downloadedPid)),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.episode(remotePid)),
      findsOneWidget,
    );
    // Only the undownloaded row offers a fetch button, and only the
    // downloaded one offers removal.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.episodeFetch(remotePid)),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.episodeFetch(downloadedPid)),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.episodeRemove(downloadedPid)),
      findsOneWidget,
    );
  });

  testWidgets('the fetch button queues a server fetch optimistically', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.episodeFetch(remotePid)),
    );
    await tester.pumpAndSettle();

    expect(repo.fetchEpisodeCalls, <String>[remotePid]);
    expect(find.text('Queued for download'), findsOneWidget);
    expect(shellMessageText(raisedMessage(tester)), 'Fetching to server');
  });

  testWidgets('a fetch answered once the show was left is said in the '
      'shell', (tester) async {
    final repo = _repo();
    final container = await _pump(tester, repo);
    final gate = repo.fetchEpisodeGate = Completer<void>();

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.episodeFetch(remotePid)),
    );
    await tester.pump();
    await leaveScreen(tester, container);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'Fetching to server',
    );
  });

  testWidgets('the header says its latest no closer than it is known', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(
        testShow(
          showPid,
          lastPublishedAt: DateTime.utc(2024, 3, 3, 12),
          lastPublishedPrecision: DatePrecision.year,
        ),
      );
    await _pump(tester, repo);

    expect(find.textContaining('Latest 2024'), findsOneWidget);
  });

  testWidgets('a row says its date no closer than it is known', (tester) async {
    final repo = _repo();
    repo.episodesByShow[showPid]!.addAll([
      testEpisode(
        'tr-month',
        title: 'Some Month',
        publishedAt: DateTime.utc(2025, 10, 9, 12),
        precision: DatePrecision.month,
      ),
      testEpisode(
        'tr-year',
        title: 'Some Year',
        publishedAt: DateTime.utc(2024, 3, 3, 12),
        precision: DatePrecision.year,
      ),
      testEpisode('tr-undated', title: 'Undated Episode', dated: false),
    ]);
    await _pump(tester, repo);

    String? leadingOf(String title) => tester
        .widget<MediaListRow>(
          find.ancestor(
            of: find.text(title),
            matching: find.byType(MediaListRow),
          ),
        )
        .leadingText;
    expect(leadingOf('Fetched Episode'), 'Jul 10');
    expect(leadingOf('Some Month'), 'Oct 2025');
    expect(leadingOf('Some Year'), '2024');
    expect(leadingOf('Undated Episode'), '');
  });

  testWidgets('the remove button reclaims a downloaded episode', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.episodeRemove(downloadedPid)),
    );
    await tester.pumpAndSettle();

    expect(repo.removeDownloadCalls, <String>[downloadedPid]);
    // The refetched list shows the row undownloaded: the remove control
    // is gone and the fetch control is back.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.episodeRemove(downloadedPid)),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.episodeFetch(downloadedPid)),
      findsOneWidget,
    );
    expect(
      shellMessageText(raisedMessage(tester)),
      contains('progress is kept'),
    );
  });

  testWidgets('an unfetched episode with an enclosure plays rather than '
      'queueing a fetch', (tester) async {
    // The passthrough contract: `downloaded` no longer decides whether an
    // episode plays. This row streams relayed from the feed's own host.
    final repo = _repo();
    final container = await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.episode(remotePid)),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));

    expect(repo.fetchEpisodeCalls, isEmpty);
    expect(
      container.read(queueControllerProvider).entries.map((e) => e.pid),
      <String>[remotePid],
    );
    await _stop(tester, container);
  });

  // Said by a fetch that only queues the download: nothing plays when it
  // lands.
  const fetchingSaid =
      'This episode has no audio to stream until the server fetches it, '
      'which it is doing now. Play it again once it has downloaded.';

  testWidgets('an episode with no audio to relay falls back to fetching', (
    tester,
  ) async {
    // No enclosure, one that is not http, or one the feed calls a
    // playlist or a stream manifest: the listing says only that there is
    // nothing to relay, so the row's words hold for every one of them.
    final repo = FakeRepository()
      ..addSubscription(testShow(showPid))
      ..episodesByShow[showPid] = <EpisodeSummary>[
        testEpisode(
          remotePid,
          title: 'Silent Feed',
          downloaded: false,
          hasEnclosure: false,
        ),
      ];
    final container = await _pump(tester, repo);

    expect(find.text('No audio to stream'), findsOneWidget);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.episode(remotePid)),
    );
    await tester.pumpAndSettle();

    expect(repo.fetchEpisodeCalls, <String>[remotePid]);
    expect(container.read(queueControllerProvider).entries, isEmpty);
    expect(shellMessageText(raisedMessage(tester)), fetchingSaid);
  });

  testWidgets('a YouTube episode reads the same as any other with nothing '
      'to relay', (tester) async {
    // A YouTube show's enclosure is a watch page, which the listing
    // reports as no audio to relay, like any other cause.
    final repo = FakeRepository()
      ..addSubscription(
        const PodcastShow(
          pid: showPid,
          title: 'The Prancing Pony Channel',
          sourceType: 'youtube',
        ),
      )
      ..episodesByShow[showPid] = <EpisodeSummary>[
        testEpisode(
          remotePid,
          title: 'A Video',
          downloaded: false,
          hasEnclosure: false,
        ),
        testEpisode(
          downloadedPid,
          title: 'A Fetched Video',
          hasEnclosure: false,
        ),
      ];
    final container = await _pump(tester, repo);

    expect(find.text('No audio to stream'), findsOneWidget);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.episode(remotePid)),
    );
    await tester.pumpAndSettle();

    expect(repo.fetchEpisodeCalls, <String>[remotePid]);
    expect(container.read(queueControllerProvider).entries, isEmpty);
    expect(shellMessageText(raisedMessage(tester)), fetchingSaid);
  });

  testWidgets('the unplayed filter hides what the caller has heard', (
    tester,
  ) async {
    final repo = _repo()
      // Played is server-derived from the position reached, so a finished
      // pid is what the fake reports played.
      ..finishedPids.add(downloadedPid);
    await _pump(tester, repo);

    expect(find.text('Fetched Episode'), findsOneWidget);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.showEpisodeFilter('unplayed')),
    );
    await tester.pumpAndSettle();

    expect(find.text('Fetched Episode'), findsNothing);
    expect(find.text('Remote Episode'), findsOneWidget);
  });

  testWidgets('the unplayed filter means never started', (tester) async {
    final repo = _repo()
      ..finishedPids.add(downloadedPid)
      // Five minutes into the other episode: in progress, which the
      // server's unplayed shelf excludes, so this chip must too.
      ..playPositions[remotePid] = 300000;
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.showEpisodeFilter('unplayed')),
    );
    await tester.pumpAndSettle();

    expect(find.text('Fetched Episode'), findsNothing);
    expect(find.text('Remote Episode'), findsNothing);
  });

  testWidgets('search within the show narrows the loaded pages', (
    tester,
  ) async {
    await _pump(tester, _repo());

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.showEpisodeSearch),
      'remote',
    );
    await tester.pumpAndSettle();

    expect(find.text('Fetched Episode'), findsNothing);
    expect(find.text('Remote Episode'), findsOneWidget);
  });

  testWidgets('the unplayed filter means never started', (tester) async {
    final repo = _repo()
      ..finishedPids.add(downloadedPid)
      // Five minutes into the other episode: in progress, which the
      // server's unplayed shelf excludes, so this chip must too.
      ..playPositions[remotePid] = 300000;
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.showEpisodeFilter('unplayed')),
    );
    await tester.pumpAndSettle();

    expect(find.text('Fetched Episode'), findsNothing);
    expect(find.text('Remote Episode'), findsNothing);
  });

  testWidgets('no season chip where the feed numbers none', (tester) async {
    await _pump(tester, _repo());
    expect(find.text('Season 2'), findsNothing);
  });

  testWidgets('a season chip narrows to its own season', (tester) async {
    final repo = FakeRepository()
      ..addSubscription(testShow(showPid))
      ..episodesByShow[showPid] = <EpisodeSummary>[
        testEpisode(downloadedPid, title: 'S1', season: 1, episodeNumber: 1),
        testEpisode(remotePid, title: 'S2', season: 2, episodeNumber: 1),
      ];
    await _pump(tester, repo);

    expect(find.text('Season 2'), findsOneWidget);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.showEpisodeFilter('season-2')),
    );
    await tester.pumpAndSettle();
    expect(find.text('S1'), findsNothing);
    expect(find.text('S2'), findsOneWidget);
  });

  testWidgets('a long press starts a selection and the batch marks played', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);

    await tester.longPress(
      find.bySemanticsIdentifier(SemanticsIds.episode(remotePid)),
    );
    await tester.pumpAndSettle();

    expect(find.text('1 selected'), findsOneWidget);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.selectionMarkPlayed),
    );
    await tester.pumpAndSettle();

    // Played is a position at the full duration; there is no flag to set.
    expect(repo.putPlayStateCalls, hasLength(1));
    expect(repo.putPlayStateCalls.single.pid, remotePid);
    expect(repo.putPlayStateCalls.single.positionMs, 214000);
    expect(shellMessageText(raisedMessage(tester)), '1 marked played');
  });

  testWidgets('a batch mark on the episode playing stands', (tester) async {
    final repo = _repo();
    final container = await _pump(tester, repo);
    final playing = repo.findEpisode(remotePid)!;
    container.read(nowPlayingProvider.notifier).play([
      playing,
    ], source: playedAlone(playing));
    await tester.pumpAndSettle();
    final engine = container.read(audioEngineProvider) as FakeEngine
      ..advance(const Duration(seconds: 40));
    await tester.pump();

    await tester.longPress(
      find.bySemanticsIdentifier(SemanticsIds.episode(remotePid)),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.selectionMarkPlayed),
    );
    await tester.pumpAndSettle();
    await engine.pause();
    await tester.pumpAndSettle();

    expect(repo.playPositions[remotePid], 214000);
  });

  for (final (landed, said) in [
    (1, '1 marked played. the server is restarting'),
    (0, 'the server is restarting'),
  ]) {
    testWidgets('a batch that failed with $landed marked says both', (
      tester,
    ) async {
      final repo = _repo();
      repo.episodesByShow[showPid] = <EpisodeSummary>[
        testEpisode(downloadedPid, title: 'Fetched Episode'),
        testEpisode(remotePid, title: 'Remote Episode', downloaded: false),
      ];
      await _pump(tester, repo);
      await tester.longPress(
        find.bySemanticsIdentifier(SemanticsIds.episode(downloadedPid)),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.episode(remotePid)),
      );
      await tester.pumpAndSettle();

      final gate = Completer<void>();
      repo.putPlayStateHolds.addAll([if (landed > 0) null, gate]);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.selectionMarkPlayed),
      );
      await tester.pump();
      repo.putPlayStateError = const WaxDeckApiException(
        code: 'unavailable',
        message: 'the server is restarting',
      );
      gate.complete();
      await tester.pumpAndSettle();

      expect(shellMessageText(raisedMessage(tester)), said);
    });
  }

  testWidgets('an episode row opens the item menu from its kebab', (
    tester,
  ) async {
    await _pump(tester, _repo());

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.episodeMore(remotePid)),
    );
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuSheet(remotePid)),
      findsOneWidget,
    );
    expect(find.text('Share link'), findsOneWidget);
    // The row's info and fetch buttons are the doors to those.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuOpenEpisode),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuFetch),
      findsNothing,
    );
  });

  testWidgets('on a phone an episode row keeps its buttons in its menu', (
    tester,
  ) async {
    // Beside the date, the duration and the menu, the fetch and info
    // buttons would leave a phone's title next to no room.
    final repo = _repo();
    await _pump(tester, repo, size: const Size(360, 1800));
    for (final id in <String>[
      SemanticsIds.episodeFetch(remotePid),
      SemanticsIds.episodeInfo(remotePid),
      SemanticsIds.episodeRemove(downloadedPid),
    ]) {
      expect(find.bySemanticsIdentifier(id), findsNothing);
    }

    Future<void> openMenu(String pid) async {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.episodeMore(pid)),
      );
      await tester.pumpAndSettle();
    }

    await openMenu(remotePid);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.itemMenuFetch));
    await tester.pumpAndSettle();
    expect(repo.fetchEpisodeCalls, <String>[remotePid]);

    await openMenu(downloadedPid);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuRemoveDownload),
    );
    await tester.pumpAndSettle();
    expect(repo.removeDownloadCalls, <String>[downloadedPid]);

    // Queued now: nothing to ask, and the row's facts say so.
    await openMenu(remotePid);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuFetch),
      findsNothing,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuOpenEpisode),
    );
    await tester.pumpAndSettle();
    expect(find.byType(EpisodeScreen), findsOneWidget);
  });

  testWidgets('a phone row menu retries a failed fetch and says why', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(testShow(showPid))
      ..episodesByShow[showPid] = <EpisodeSummary>[
        testEpisode(
          remotePid,
          title: 'Remote Episode',
          downloaded: false,
          fetchState: 'failed',
          // The longest reason the server gives.
          fetchError:
              'This server does not download from private or local network '
              'addresses.',
        ),
      ];
    await _pump(tester, repo, size: const Size(360, 1800));

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.episodeMore(remotePid)),
    );
    await tester.pumpAndSettle();
    expect(find.text('Retry download'), findsOneWidget);
    // In square glyphs about twice the bundled faces' width: what is
    // whole here is whole at Android's largest text.
    final why = find.text(
      'The server could not fetch this episode: This server does not '
      'download from private or local network addresses.',
    );
    expect(
      tester.renderObject<RenderParagraph>(why).didExceedMaxLines,
      isFalse,
      reason: 'the reason is read to its end',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.itemMenuFetch));
    await tester.pumpAndSettle();
    expect(repo.fetchEpisodeCalls, <String>[remotePid]);
  });

  testWidgets('a right click on an episode row opens the same menu', (
    tester,
  ) async {
    await _pump(tester, _repo());

    await rightClick(
      tester,
      find.bySemanticsIdentifier(SemanticsIds.episode(remotePid)),
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuSheet(remotePid)),
      findsOneWidget,
    );
  });

  testWidgets('a long press selects, in a selection too, and opens no menu', (
    tester,
  ) async {
    await _pump(tester, _repo());

    await tester.longPress(
      find.bySemanticsIdentifier(SemanticsIds.episode(remotePid)),
    );
    await tester.pumpAndSettle();
    expect(find.text('1 selected'), findsOneWidget);

    await tester.longPress(
      find.bySemanticsIdentifier(SemanticsIds.episode(downloadedPid)),
    );
    await tester.pumpAndSettle();
    expect(find.text('2 selected'), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.itemMenuSheet(downloadedPid)),
      findsNothing,
    );
  });

  testWidgets('add to queue appends and does not touch what is playing', (
    tester,
  ) async {
    final repo = _repo();
    final container = await _pump(tester, repo);

    // Something is already playing, started the way the app starts it:
    // through the play verb, which records the summary the session
    // resolves from. Writing straight to the queue would leave the
    // session fetching a pid the fake's item table has never heard of.
    container.read(nowPlayingProvider.notifier).play(<ItemSummary>[
      testEpisode(downloadedPid),
    ], source: QueueSource.none);
    await tester.pumpAndSettle();

    await tester.longPress(
      find.bySemanticsIdentifier(SemanticsIds.episode(remotePid)),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.selectionQueue));
    await tester.pumpAndSettle();

    // Appended, and the entry that was playing is still the current one:
    // the replace-and-start verb would have thrown it away.
    final queue = container.read(queueControllerProvider);
    expect(queue.entries.map((e) => e.pid), <String>[downloadedPid, remotePid]);
    expect(queue.currentEntry?.pid, downloadedPid);
    expect(shellMessageText(raisedMessage(tester)), '1 added to the queue');
    await _stop(tester, container);
  });

  testWidgets('an episode with no audio is refused rather than queued', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(testShow(showPid))
      ..episodesByShow[showPid] = <EpisodeSummary>[
        testEpisode(
          remotePid,
          title: 'Silent Feed',
          downloaded: false,
          hasEnclosure: false,
        ),
      ];
    final container = await _pump(tester, repo);

    await tester.longPress(
      find.bySemanticsIdentifier(SemanticsIds.episode(remotePid)),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.selectionQueue));
    await tester.pumpAndSettle();

    expect(container.read(queueControllerProvider).entries, isEmpty);
    expect(
      shellMessageText(raisedMessage(tester)),
      contains('had no audio to stream yet'),
    );
  });

  testWidgets('a filter that empties the loaded pages can still reach the '
      'rest', (tester) async {
    // The trap: a list with no rows does not scroll, so the notification
    // that pages the next one can never fire. The way out has to be a
    // control.
    final repo = FakeRepository()..addSubscription(testShow(showPid));
    repo.episodesByShow[showPid] = <EpisodeSummary>[
      // A first page's worth, all played, with one unplayed behind it.
      for (var i = 0; i < EpisodesController.pageSize; i++)
        testEpisode('tr-old$i', showPid: showPid, title: 'Heard $i'),
      testEpisode('tr-fresh', showPid: showPid, title: 'Unheard'),
    ];
    for (var i = 0; i < EpisodesController.pageSize; i++) {
      repo.finishedPids.add('tr-old$i');
    }
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.showEpisodeFilter('unplayed')),
    );
    await tester.pumpAndSettle();
    expect(find.text('Nothing matches yet'), findsOneWidget);

    await tester.tap(find.text('Load more episodes'));
    await tester.pumpAndSettle();
    expect(find.text('Unheard'), findsOneWidget);
  });

  testWidgets('the fetch an empty filter offers stays, busy, while it pages', (
    tester,
  ) async {
    final repo = FakeRepository()..addSubscription(testShow(showPid));
    repo.episodesByShow[showPid] = <EpisodeSummary>[
      for (var i = 0; i < EpisodesController.pageSize; i++)
        testEpisode('tr-old$i', showPid: showPid, title: 'Heard $i'),
      testEpisode('tr-fresh', showPid: showPid, title: 'Unheard'),
    ];
    for (var i = 0; i < EpisodesController.pageSize; i++) {
      repo.finishedPids.add('tr-old$i');
    }
    await _pump(tester, repo);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.showEpisodeFilter('unplayed')),
    );
    await tester.pumpAndSettle();

    repo.listEpisodesGate = Completer<void>();
    final button = find.widgetWithText(WaxButton, 'Load more episodes');
    final pressed = await pressWithKeyboard(tester, button);
    await tester.pump(const Duration(milliseconds: 400));

    expect(tester.widget<WaxButton>(button).busy, isTrue);
    expect(pressed.hasFocus, isTrue);
    repo.listEpisodesGate!.complete();
    await tester.pumpAndSettle();
    expect(find.text('Unheard'), findsOneWidget);
  });

  testWidgets('a filter that leaves one of fifty can still reach the rest', (
    tester,
  ) async {
    // One step short of empty, and worse: a row reads as an answer, and
    // is still too short to scroll the next page in.
    final repo = FakeRepository()..addSubscription(testShow(showPid));
    repo.episodesByShow[showPid] = <EpisodeSummary>[
      for (var i = 0; i < EpisodesController.pageSize; i++)
        testEpisode('tr-old$i', showPid: showPid, title: 'Cassette $i'),
      testEpisode('tr-fresh', showPid: showPid, title: 'Cassette later'),
    ];
    await _pump(tester, repo);

    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.showEpisodeSearch),
      'sette 7',
    );
    await tester.pumpAndSettle();
    expect(find.text('Cassette 7'), findsOneWidget);

    await tester.tap(find.text('Load more episodes'));
    await tester.pumpAndSettle();

    // Out of pages, so the control goes: what is on screen is the whole
    // answer now.
    expect(find.text('Load more episodes'), findsNothing);
  });

  testWidgets('a pressed Load more stays, busy, over the ghost row', (
    tester,
  ) async {
    final repo = FakeRepository()..addSubscription(testShow(showPid));
    repo.episodesByShow[showPid] = <EpisodeSummary>[
      for (var i = 0; i < EpisodesController.pageSize; i++)
        testEpisode('tr-old$i', showPid: showPid, title: 'Cassette $i'),
      testEpisode('tr-fresh', showPid: showPid, title: 'Cassette later'),
    ];
    await _pump(tester, repo);
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.showEpisodeSearch),
      'sette 7',
    );
    await tester.pumpAndSettle();

    repo.listEpisodesGate = Completer<void>();
    final button = find.widgetWithText(WaxButton, 'Load more episodes');
    final pressed = await pressWithKeyboard(tester, button);
    await tester.pump(const Duration(milliseconds: 400));

    expect(tester.widget<WaxButton>(button).busy, isTrue);
    expect(pressed.hasFocus, isTrue);
    expect(find.byType(SkeletonShapes), findsOneWidget);
    expect(
      tester.getTopLeft(find.byType(SkeletonShapes)).dy,
      greaterThanOrEqualTo(tester.getBottomLeft(button).dy),
    );
    repo.listEpisodesGate!.complete();
    await tester.pumpAndSettle();
    expect(find.text('Load more episodes'), findsNothing);
  });

  testWidgets('a pressed Load more stays busy through a filter change', (
    tester,
  ) async {
    // The footer moves with the rows above it, and keeps its press.
    final repo = FakeRepository()..addSubscription(testShow(showPid));
    repo.episodesByShow[showPid] = <EpisodeSummary>[
      for (var i = 0; i < EpisodesController.pageSize; i++)
        testEpisode('tr-old$i', showPid: showPid, title: 'Cassette $i'),
      testEpisode('tr-fresh', showPid: showPid, title: 'Cassette later'),
    ];
    await _pump(tester, repo);
    final search = find.bySemanticsIdentifier(SemanticsIds.showEpisodeSearch);
    await tester.enterText(search, 'sette 7');
    await tester.pumpAndSettle();

    repo.listEpisodesGate = Completer<void>();
    final button = find.widgetWithText(WaxButton, 'Load more episodes');
    await pressWithKeyboard(tester, button);
    await tester.pump(const Duration(milliseconds: 400));
    expect(tester.widget<WaxButton>(button).busy, isTrue);

    await tester.enterText(search, 'sette 1');
    await tester.pump(const Duration(milliseconds: 400));
    await tester.scrollUntilVisible(
      find.byType(SkeletonShapes),
      400,
      scrollable: find.byType(Scrollable).first,
    );

    expect(button, findsOneWidget);
    expect(tester.widget<WaxButton>(button).busy, isTrue);
    repo.listEpisodesGate!.complete();
    await tester.pumpAndSettle();
  });

  testWidgets('an unnarrowed list pages by scrolling alone', (tester) async {
    final repo = FakeRepository()..addSubscription(testShow(showPid));
    repo.episodesByShow[showPid] = <EpisodeSummary>[
      for (var i = 0; i < EpisodesController.pageSize + 1; i++)
        testEpisode('tr-$i', showPid: showPid, title: 'Episode $i'),
    ];
    await _pump(tester, repo);
    expect(find.text('Load more episodes'), findsNothing);
  });

  testWidgets('the next page on its way is one ghost row, not a spinner', (
    tester,
  ) async {
    final repo = FakeRepository()..addSubscription(testShow(showPid));
    repo.episodesByShow[showPid] = <EpisodeSummary>[
      for (var i = 0; i < EpisodesController.pageSize + 5; i++)
        testEpisode('tr-$i', showPid: showPid, title: 'Episode $i'),
    ];
    final container = await _pump(tester, repo);
    final row = tester
        .getTopLeft(find.byKey(ValueKey(SemanticsIds.episode('tr-0'))))
        .dx;

    repo.listEpisodesGate = Completer<void>();
    final loading = container
        .read(episodesProvider(showPid).notifier)
        .loadMore();
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 400));
    await tester.scrollUntilVisible(
      find.byType(SkeletonShapes),
      400,
      scrollable: find.byType(Scrollable).first,
    );

    expect(find.byType(SkeletonShapes), findsOneWidget);
    expect(find.byType(WaxSpinner), findsNothing);
    // The ghost stands where a row stands, edge to edge with it.
    expect(tester.getTopLeft(find.byType(SkeletonShapes)).dx, row);
    repo.listEpisodesGate!.complete();
    await loading;
    await tester.pumpAndSettle();
  });

  testWidgets('paging reads the play states of the new page only', (
    tester,
  ) async {
    // Keyed by the whole loaded list, page five would cost five pages of
    // play states; keyed by window, it costs one.
    final repo = FakeRepository()..addSubscription(testShow(showPid));
    repo.episodesByShow[showPid] = <EpisodeSummary>[
      for (var i = 0; i < EpisodesController.pageSize + 5; i++)
        testEpisode('tr-$i', showPid: showPid, title: 'Episode $i'),
    ];
    final container = await _pump(tester, repo);
    final afterFirst = repo.playStateBatches.length;
    expect(afterFirst, greaterThan(0));

    await container.read(episodesProvider(showPid).notifier).loadMore();
    await tester.pumpAndSettle();

    // The window that just arrived, not everything before it: five rows
    // rather than the fifty-five now loaded.
    expect(repo.playStateBatches.length, greaterThan(afterFirst));
    expect(repo.playStateBatches.last, hasLength(5));
  });

  testWidgets('the settings sheet saves the complete settings object', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsOpen),
    );
    await tester.pumpAndSettle();

    await tester.tap(
      find.descendant(
        of: find.byKey(const Key('podcast-settings-trim')),
        matching: find.byType(WaxSwitch),
      ),
    );
    await tester.pump();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsRetention),
      '5',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsSave),
    );
    await tester.pumpAndSettle();

    expect(repo.putSubscriptionSettingsCalls, hasLength(1));
    final saved = repo.putSubscriptionSettingsCalls.single;
    expect(saved.pid, showPid);
    expect(saved.settings.trimSilence, isTrue);
    expect(saved.settings.retentionKeep, 5);
    expect(saved.settings.speed, isNull, reason: 'not moved: none stored');
    // The sheet closed on success.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsSave),
      findsNothing,
    );
  });

  for (final field in _sheetFields.where((f) => f != 'speed')) {
    testWidgets('a speed the player stored while the settings sheet stood '
        'open survives the sheet saving its $field', (tester) async {
      final repo = _repo()
        ..addSubscription(
          testShow(showPid),
          settings: const SubscriptionSettings(autoDownload: true),
        );
      await _pump(tester, repo);
      await _openSettings(tester);

      await _playerStores(tester, repo, 1.5);
      expect(repo.subscriptions[showPid]?.settings.speed, 1.5);
      await _editSheet(tester, field);
      await _saveSettings(tester);

      final saved = repo.putSubscriptionSettingsCalls.last.settings;
      expect(saved.speed, 1.5);
      _expectEdited(saved, field);
    });
  }

  for (final field in _sheetFields) {
    testWidgets('a change another device made while the settings sheet '
        'stood open survives the sheet saving its $field', (tester) async {
      final repo = _repo()
        ..addSubscription(
          testShow(showPid),
          settings: const SubscriptionSettings(autoDownload: true),
        );
      await _pump(tester, repo);
      await _openSettings(tester);

      await repo.putSubscriptionSettings(showPid, _elsewhere(but: field));
      await _editSheet(tester, field);
      await _saveSettings(tester);

      expect(repo.putSubscriptionSettingsCalls, hasLength(2));
      final saved = repo.putSubscriptionSettingsCalls.last.settings;
      _expectEdited(saved, field);
      final kept = _elsewhere(but: field);
      expect(saved.folder, kept.folder);
      expect(saved.private, kept.private);
      for (final other in _sheetFields.where((f) => f != field)) {
        _expectElsewhere(saved, other);
      }
    });
  }

  testWidgets('the settings sheet shows the stored settings once they are '
      'read, what the screen had drawn until then', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);
    final semantics = tester.ensureSemantics();
    await _playerStores(tester, repo, 1.5);
    final read = repo.podcastGate = Completer<void>();
    await _openSettings(tester);
    expect(
      _shownSpeed(tester),
      AppLocalizationsEn().formatSpeed(1.0),
      reason: 'nothing waits on the read',
    );

    read.complete();
    await tester.pumpAndSettle();
    expect(_shownSpeed(tester), AppLocalizationsEn().formatSpeed(1.5));
    semantics.dispose();
  });

  for (final moved in [false, true]) {
    testWidgets('with nothing stored the settings sheet draws the device '
        'defaults playback uses, and stores '
        '${moved ? 'what was moved' : 'nothing for them left alone'}', (
      tester,
    ) async {
      final repo = _repo();
      final container = await _pump(tester, repo);
      container.read(podcastSpeedProvider.notifier).set(1.5);
      container.read(trimSilenceDefaultProvider.notifier).set(true);
      container.read(voiceBoostDefaultProvider.notifier).set(true);
      final semantics = tester.ensureSemantics();
      await _openSettings(tester);
      Finder toggle(String key) => find.descendant(
        of: find.byKey(Key(key)),
        matching: find.byType(WaxSwitch),
      );
      expect(_shownSpeed(tester), AppLocalizationsEn().formatSpeed(1.5));
      expect(
        tester.widget<WaxSwitch>(toggle('podcast-settings-trim')).value,
        isTrue,
      );
      expect(
        tester.widget<WaxSwitch>(toggle('podcast-settings-boost')).value,
        isTrue,
      );

      if (moved) {
        final slider = find.bySemanticsIdentifier(
          SemanticsIds.podcastSettingsSpeed,
        );
        for (var i = 0; i < 10; i++) {
          tester.binding.performSemanticsAction(
            SemanticsActionEvent(
              type: SemanticsAction.decrease,
              nodeId: tester.getSemantics(slider).id,
              viewId: tester.view.viewId,
            ),
          );
          await tester.pump();
        }
        expect(_shownSpeed(tester), AppLocalizationsEn().formatSpeed(1.0));
        await tester.tap(toggle('podcast-settings-trim'));
        await tester.pump();
      }
      await _saveSettings(tester);

      final saved = repo.putSubscriptionSettingsCalls.single.settings;
      if (moved) {
        expect(saved.speed, closeTo(1.0, 0.001));
        expect(saved.trimSilence, isFalse);
      } else {
        expect(saved.speed, isNull);
        expect(saved.trimSilence, isNull);
      }
      expect(saved.voiceBoost, isNull);
      semantics.dispose();
    });
  }

  testWidgets('a settings field changed before the stored settings are read '
      'keeps what was chosen there; the others take what is stored', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);
    final semantics = tester.ensureSemantics();
    await _playerStores(tester, repo, 1.5);
    await repo.putSubscriptionSettings(
      showPid,
      const SubscriptionSettings(
        speed: 1.5,
        retentionKeep: 3,
        skipIntroSeconds: 30,
      ),
    );
    final read = repo.podcastGate = Completer<void>();
    await _openSettings(tester);
    await _editSheet(tester, 'speed');
    await _editSheet(tester, 'retention');

    read.complete();
    await tester.pumpAndSettle();
    expect(_shownSpeed(tester), AppLocalizationsEn().formatSpeed(1.05));
    expect(
      _fieldText(
        tester,
        find.bySemanticsIdentifier(SemanticsIds.podcastSettingsRetention),
      ),
      '7',
    );
    expect(
      _fieldText(tester, find.byKey(const Key('podcast-settings-skip-intro'))),
      '30',
    );
    semantics.dispose();
  });

  testWidgets('a settings save that cannot read the stored settings writes '
      'nothing, keeps the sheet up and says why', (tester) async {
    const unreachable = WaxDeckApiException(
      code: 'transport',
      message: 'connection refused',
    );
    final repo = _ShowReadFails()
      ..addSubscription(testShow(showPid))
      ..episodesByShow[showPid] = <EpisodeSummary>[
        testEpisode(downloadedPid, title: 'Fetched Episode'),
      ];
    final container = await _pump(tester, repo);
    await _openSettings(tester);

    repo.podcastReadError = unreachable;
    await _editSheet(tester, 'trim');
    await _saveSettings(tester);

    expect(repo.putSubscriptionSettingsCalls, isEmpty);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsSave),
      findsOneWidget,
    );
    expectSaidIn(
      tester,
      find.byType(SubscriptionSettingsSheet),
      explainRefusal(AppLocalizationsEn(), unreachable),
    );
    expect(container.read(shellMessagesProvider), isNull);
  });

  testWidgets('the keyword filter is dimmed while auto-download is off', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(
        testShow(showPid),
        settings: const SubscriptionSettings(),
      )
      ..episodesByShow[showPid] = <EpisodeSummary>[testEpisode(downloadedPid)];
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsOpen),
    );
    await tester.pumpAndSettle();

    final include = find.descendant(
      of: find.bySemanticsIdentifier(SemanticsIds.podcastSettingsInclude),
      matching: find.byType(TextField),
    );
    expect(tester.widget<TextField>(include).enabled, isFalse);
  });

  testWidgets('the keyword filter round-trips through the settings sheet', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(
        testShow(showPid),
        settings: const SubscriptionSettings(
          autoDownload: true,
          autoDownloadFilter: EpisodeFilter(include: <String>['mailbag']),
        ),
      )
      ..episodesByShow[showPid] = <EpisodeSummary>[testEpisode(downloadedPid)];
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsOpen),
    );
    await tester.pumpAndSettle();

    // The stored filter is what the field shows.
    expect(find.text('mailbag'), findsOneWidget);
    expect(find.byType(WaxSlider), findsOneWidget);
    expect(
      tester.widget(find.byKey(const Key('podcast-settings-skip-intro'))),
      isA<WaxTextField>(),
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsExclude),
      'rerun, trailer',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsSave),
    );
    await tester.pumpAndSettle();

    final saved = repo.putSubscriptionSettingsCalls.single.settings;
    expect(saved.autoDownloadFilter?.include, <String>['mailbag']);
    expect(saved.autoDownloadFilter?.exclude, <String>['rerun', 'trailer']);
  });

  testWidgets('an empty filter is saved as absent, not as empty lists', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(
        testShow(showPid),
        settings: const SubscriptionSettings(autoDownload: true),
      )
      ..episodesByShow[showPid] = <EpisodeSummary>[testEpisode(downloadedPid)];
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsOpen),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsSave),
    );
    await tester.pumpAndSettle();

    expect(
      repo.putSubscriptionSettingsCalls.single.settings.autoDownloadFilter,
      isNull,
    );
  });

  testWidgets('the settings sheet dismissed as it saves leaves the show up', (
    tester,
  ) async {
    // Answered while the sheet is on its way out, still mounted.
    tester.view.physicalSize = const Size(900, 1800);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final gate = Completer<void>();
    final repo = FakeRepository()
      ..addSubscription(
        testShow(showPid),
        settings: const SubscriptionSettings(autoDownload: true),
      )
      ..episodesByShow[showPid] = <EpisodeSummary>[testEpisode(downloadedPid)]
      ..putSubscriptionSettingsGate = gate;
    await pumpApp(
      tester,
      const ShowScreen(pid: showPid),
      container: appContainer(repo: repo),
      pushed: true,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsOpen),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsSave),
    );
    await tester.pump();

    await tester.tapAt(const Offset(4, 4));
    await tester.pump();
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(find.byType(ShowScreen), findsOneWidget);
    expect(repo.putSubscriptionSettingsCalls, hasLength(1));
  });

  testWidgets('the numeric settings are held to what the contract takes', (
    tester,
  ) async {
    // A number keyboard still offers a minus sign, and a refusal from
    // the server for something the field could have prevented is a
    // round trip spent telling a listener off for typing.
    final repo = _repo();
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsOpen),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.byKey(const Key('podcast-settings-skip-intro')),
      '-10',
    );
    await tester.enterText(
      find.byKey(const Key('podcast-settings-skip-outro')),
      '9000',
    );
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsRetention),
      '-5',
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastSettingsSave),
    );
    await tester.pumpAndSettle();

    final saved = repo.putSubscriptionSettingsCalls.single.settings;
    expect(saved.skipIntroSeconds, 0);
    expect(saved.skipOutroSeconds, 600);
    expect(saved.retentionKeep, 0);
  });

  testWidgets('unfollow and follow flip the button', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);

    // A downloaded episode exists, so unfollowing asks about the files
    // first; keeping them leaves the download in place.
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastUnsubscribe),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.unsubscribeKeepFiles),
    );
    await tester.pumpAndSettle();
    expect(repo.unsubscribeCalls, <String>[showPid]);
    expect(repo.unsubscribeRemoveDownloadsCalls, isEmpty);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.podcastSubscribe),
      findsOneWidget,
    );

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastSubscribe));
    await tester.pumpAndSettle();
    expect(repo.subscribeCalls, hasLength(1));
    expect(
      find.bySemanticsIdentifier(SemanticsIds.podcastUnsubscribe),
      findsOneWidget,
    );
  });

  testWidgets('Follow draws busy while it is sent, and takes one press', (
    tester,
  ) async {
    final follow = Completer<void>();
    final repo = FakeRepository()
      ..shows[showPid] = testShow(showPid)
      ..episodesByShow[showPid] = <EpisodeSummary>[]
      ..subscribeGate = follow;
    await _pump(tester, repo);
    bool busy(String id) =>
        tester.widget<WaxButton>(waxControl<WaxButton>(id)).busy;

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastSubscribe));
    await tester.pump();
    expect(busy(SemanticsIds.podcastSubscribe), isTrue);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastSubscribe));
    await tester.pump();
    expect(repo.subscribeCalls, hasLength(1));

    follow.complete();
    await tester.pumpAndSettle();
    expect(busy(SemanticsIds.podcastUnsubscribe), isFalse);
  });

  testWidgets('Following draws busy for its request, not for its question', (
    tester,
  ) async {
    final repo = _repo();
    final unfollow = repo.unsubscribeGate = Completer<void>();
    await _pump(tester, repo);
    bool busy(String id) =>
        tester.widget<WaxButton>(waxControl<WaxButton>(id)).busy;

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastUnsubscribe),
    );
    await tester.pumpAndSettle();
    // Asking about the files is the listener's turn, not work in flight.
    expect(busy(SemanticsIds.podcastUnsubscribe), isFalse);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.unsubscribeKeepFiles),
    );
    // Pumped rather than settled: a busy pill spins.
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 300));
    expect(busy(SemanticsIds.podcastUnsubscribe), isTrue);

    unfollow.complete();
    await tester.pumpAndSettle();
    expect(busy(SemanticsIds.podcastSubscribe), isFalse);
    expect(repo.unsubscribeCalls, <String>[showPid]);
  });

  testWidgets('following a private show says to follow it by its own '
      'address', (tester) async {
    // The server gives a private show's address to its followers alone,
    // so there is nothing here to follow it by.
    final repo = FakeRepository()
      ..shows[showPid] = testShow(showPid, feedUrl: null)
      ..episodesByShow[showPid] = <EpisodeSummary>[];
    await _pump(tester, repo);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.podcastSubscribe));
    await tester.pumpAndSettle();

    expect(repo.subscribeCalls, isEmpty);
    expect(
      shellMessageText(raisedMessage(tester)),
      'This show is private. Follow it by the address you were given, '
      'with Add subscription.',
    );
  });

  testWidgets('unfollowing can reclaim the server downloads', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastUnsubscribe),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.unsubscribeRemoveFiles),
    );
    await tester.pumpAndSettle();

    expect(repo.unsubscribeCalls, <String>[showPid]);
    expect(repo.unsubscribeRemoveDownloadsCalls, <String>[showPid]);
    // The refreshed list shows the episode undownloaded.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.episodeFetch(downloadedPid)),
      findsOneWidget,
    );
  });

  testWidgets('unfollow skips the file question when nothing is fetched', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..addSubscription(testShow(showPid))
      ..episodesByShow[showPid] = <EpisodeSummary>[
        testEpisode(remotePid, title: 'Remote Episode', downloaded: false),
      ];
    await _pump(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastUnsubscribe),
    );
    await tester.pumpAndSettle();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.unsubscribeKeepFiles),
      findsNothing,
    );
    expect(repo.unsubscribeCalls, <String>[showPid]);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.podcastSubscribe),
      findsOneWidget,
    );
  });

  for (final fetched in <bool>[true, false]) {
    testWidgets('unfollowing a long show asks for none of its episodes, '
        '${fetched ? 'one fetched' : 'none fetched'}', (tester) async {
      // The show says itself how many of them the server holds.
      final repo = _serial(count: 1200, settings: _oldest, fetched: fetched);
      await _pump(tester, repo);
      final before = repo.listEpisodesCalls.length;

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.podcastUnsubscribe),
      );
      await tester.pumpAndSettle();

      // An unfollow that landed has the page itself read again, once.
      expect(repo.listEpisodesCalls, hasLength(before + (fetched ? 0 : 1)));
      expect(repo.unsubscribeCalls, hasLength(fetched ? 0 : 1));
      expect(
        find.bySemanticsIdentifier(SemanticsIds.unsubscribeKeepFiles),
        fetched ? findsOneWidget : findsNothing,
      );
    });
  }

  testWidgets('an unfollow only asked about leaves what the last one said', (
    tester,
  ) async {
    final container = await openPushed(
      tester,
      const ShowScreen(pid: showPid),
      _serial(settings: _oldest),
    );
    keepProblems(container, ShellChannel.podcasts, ['follow:$showPid']);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.podcastUnsubscribe),
    );
    await tester.pumpAndSettle();
    await tester.tapAt(const Offset(5, 5));
    await tester.pumpAndSettle();

    expect(find.text('Following'), findsOneWidget);
    expect(bellRows(container), hasLength(1));
  });

  testWidgets('a show kept oldest first is read so at once from the hub', (
    tester,
  ) async {
    final repo = _serial(settings: _oldest);
    final container = appContainer(repo: repo);
    await pumpApp(tester, const PodcastsScreen(), container: container);
    repo.listEpisodesSorts.clear();
    await pumpApp(tester, const ShowScreen(pid: showPid), container: container);

    expect(_firstRow(tester), 'Part 1');
    expect(repo.listEpisodesSorts, <EpisodeOrder>[EpisodeOrder.oldest]);
  });

  testWidgets('opening a show reads no list of follows again', (tester) async {
    final repo = _serial(settings: _oldest);
    final container = appContainer(repo: repo);
    await container.read(subscriptionsProvider.future);
    final reads = repo.listSubscriptionsCalls;
    // As a play on another page leaves it, with nobody looking.
    container.invalidate(subscriptionsProvider);
    await pumpApp(tester, const ShowScreen(pid: showPid), container: container);
    expect(_firstRow(tester), 'Part 1');
    expect(repo.listEpisodesSorts, <EpisodeOrder>[EpisodeOrder.oldest]);
    expect(repo.listSubscriptionsCalls, reads);
  });

  testWidgets('explicit shows and episodes say so', (tester) async {
    final repo = FakeRepository()
      ..addSubscription(testShow(showPid, explicit: true))
      ..episodesByShow[showPid] = <EpisodeSummary>[
        testEpisode(downloadedPid, title: 'Marked Episode', explicit: true),
        testEpisode(remotePid, title: 'Clean Episode', downloaded: false),
      ];
    await _pump(tester, repo);

    // Once in the header's metadata line, once on the row that carries it.
    expect(find.textContaining('Explicit'), findsNWidgets(2));
  });

  testWidgets('the overflow offers the cover manager to a podcast curator', (
    tester,
  ) async {
    await _pump(tester, _curatorRepo(managePodcasts: true));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.showOverflow));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.showSetCover));
    await tester.pumpAndSettle();

    // The sheet hosts the artwork manager on the show's own pid, in its
    // entity branch (set, clear, and pin ride the podcast entity
    // endpoints).
    expect(find.byType(ShowCoverSheet), findsOneWidget);
    final manager = tester.widget<ArtworkManager>(find.byType(ArtworkManager));
    expect(manager.pid, showPid);
    expect(manager.entityType, 'podcast');
    // One cover, in a cover's words, and none of a release's other slots.
    expect(manager.form, ArtworkForm.cover);
    expect(find.text('Cover'), findsOneWidget);
    expect(find.text('Choose cover'), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.artSlot('back')),
      findsNothing,
    );
  });

  for (final (name, doors) in <(String, List<String>)>[
    ('settings', <String>[SemanticsIds.podcastSettingsOpen]),
    ('cover', <String>[SemanticsIds.showOverflow, SemanticsIds.showSetCover]),
  ]) {
    testWidgets(
      "nothing on the $name sheet lies under its scrollbar in a short window",
      (tester) async {
        await _pump(
          tester,
          _curatorRepo(managePodcasts: true),
          size: const Size(1280, 500),
        );
        for (final door in doors) {
          await tester.tap(find.bySemanticsIdentifier(door));
          await tester.pumpAndSettle();
        }
        expect(
          find.byType(
            name == 'cover' ? ShowCoverSheet : SubscriptionSettingsSheet,
          ),
          findsOneWidget,
        );
        expectScrollLanesClear(tester, name);
      },
      variant: const TargetPlatformVariant(<TargetPlatform>{
        TargetPlatform.linux,
      }),
    );
  }

  testWidgets('a cover cleared as its sheet is closed reads the show again, '
      'and throws nothing', (tester) async {
    final repo = _curatorRepo(managePodcasts: true)
      ..artRoles.add(const ArtRoleInfo(role: 'front', format: 'jpeg'))
      ..entityArtworkGate = Completer<void>();
    await _pump(tester, repo);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.showOverflow));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.showSetCover));
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.artSlotClear('front')),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.bySemanticsIdentifier(SemanticsIds.confirmField),
      'remove',
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmAccept));
    // Frames rather than settling: the button draws busy while it writes.
    await tester.pump(const Duration(milliseconds: 500));

    Navigator.of(tester.element(find.byType(ShowCoverSheet))).pop();
    await tester.pumpAndSettle();
    expect(find.byType(ShowCoverSheet), findsNothing);
    final asked = repo.getPodcastCalls.length;
    repo.entityArtworkGate!.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.clearEntityArtworkCalls.single.entityType, 'podcast');
    expect(repo.getPodcastCalls.length, greaterThan(asked));
  });

  testWidgets('the overflow hides the cover entry without the permission', (
    tester,
  ) async {
    await _pump(tester, _curatorRepo(managePodcasts: false));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.showOverflow));
    await tester.pumpAndSettle();

    expect(find.bySemanticsIdentifier(SemanticsIds.showSetCover), findsNothing);
  });

  // Both sheets lie over the page the shell draws its bar on, so what they
  // have to say they say themselves.
  group('what the cover sheet says for itself', () {
    final en = AppLocalizationsEn();
    const refusal = WaxDeckApiException(
      code: 'internal',
      message: 'boom',
      statusCode: 500,
    );
    Finder sheet() => find.byType(ShowCoverSheet);
    Finder byId(String id) => find.bySemanticsIdentifier(id);

    Future<ProviderContainer> open(
      WidgetTester tester,
      FakeRepository repo, {
      int size = 64,
      bool readable = true,
      String name = 'cover.png',
    }) async {
      tester.view.physicalSize = const Size(400, 900);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final container = await pumpApp(
        tester,
        const ShowScreen(pid: showPid),
        container: appContainer(
          repo: repo,
          extra: [
            filePickerProvider.overrideWithValue(
              _OneFile(
                PickedAudioFile(
                  name: name,
                  size: size,
                  openRead: readable
                      ? ([int? start, int? end]) =>
                            Stream<List<int>>.value(Uint8List(64))
                      : null,
                ),
              ),
            ),
          ],
        ),
      );
      await tester.tap(byId(SemanticsIds.showOverflow));
      await tester.pumpAndSettle();
      await tester.tap(byId(SemanticsIds.showSetCover));
      await tester.pumpAndSettle();
      return container;
    }

    Future<void> set(WidgetTester tester) async {
      await tester.tap(byId(SemanticsIds.artSlotSet('front')));
      await tester.pumpAndSettle();
    }

    for (final (what, size, readable, said) in <(String, int, bool, String)>[
      (
        'too large',
        kArtworkMaxBytes + 1,
        true,
        en.artworkTooLarge('cover.png'),
      ),
      ('unreadable', 64, false, en.artworkUnreadable('cover.png')),
    ]) {
      testWidgets('an image that is $what', (tester) async {
        final repo = _curatorRepo(managePodcasts: true);
        final container = await open(
          tester,
          repo,
          size: size,
          readable: readable,
        );
        final raised = _heard(container);

        await set(tester);

        expectSaidIn(tester, sheet(), said);
        expect(raised.map(shellMessageText), [said], reason: 'and kept');
      });
    }

    testWidgets('a refused image until the next try replaces it', (
      tester,
    ) async {
      final repo = _curatorRepo(managePodcasts: true);
      final container = await open(tester, repo);
      final raised = _heard(container);
      repo.metadataError = refusal;

      await set(tester);
      expectSaidIn(tester, sheet(), explainError(en, refusal));

      repo
        ..metadataError = null
        ..entityArtworkGate = Completer<void>();
      await tester.tap(byId(SemanticsIds.artSlotSet('front')));
      await tester.pump(const Duration(milliseconds: 100));
      expect(find.text(explainError(en, refusal)), findsNothing);
      repo.entityArtworkGate!.complete();
      await tester.pumpAndSettle();

      expectSaidIn(tester, sheet(), en.artworkCoverReplaced);
      expect(raised, hasLength(1), reason: 'the refusal, now settled');
      expect(reportedOnBell(container), isEmpty);
    });

    testWidgets('a refused removal', (tester) async {
      final repo = _curatorRepo(managePodcasts: true)
        ..artRoles.add(const ArtRoleInfo(role: 'front', format: 'jpeg'));
      final container = await open(tester, repo);
      final raised = _heard(container);
      repo.metadataError = refusal;

      await tester.tap(byId(SemanticsIds.artSlotClear('front')));
      await tester.pumpAndSettle();
      await tester.enterText(byId(SemanticsIds.confirmField), 'remove');
      await tester.pumpAndSettle();
      await tester.tap(byId(SemanticsIds.confirmAccept));
      await tester.pumpAndSettle();

      expectSaidIn(tester, sheet(), explainError(en, refusal));
      expect(raised.map(shellMessageText), [explainError(en, refusal)]);
    });

    testWidgets('a refused pin, and one that took', (tester) async {
      final repo = _curatorRepo(managePodcasts: true);
      final container = await open(tester, repo);
      final raised = _heard(container);
      repo.metadataError = refusal;

      await tester.ensureVisible(byId(SemanticsIds.artLock));
      await tester.pumpAndSettle();
      await tester.tap(byId(SemanticsIds.artLock));
      await tester.pumpAndSettle();
      expectSaidIn(tester, sheet(), explainError(en, refusal));

      repo.metadataError = null;
      await tester.tap(byId(SemanticsIds.artLock));
      await tester.pumpAndSettle();
      // The switch shows the pin, so nothing is said of it.
      expect(find.text(explainError(en, refusal)), findsNothing);
      expect(
        tester
            .widget<WaxSwitch>(
              find.ancestor(
                of: byId(SemanticsIds.artLock),
                matching: find.byType(WaxSwitch),
              ),
            )
            .value,
        isTrue,
      );
      expect(raised, hasLength(1), reason: 'the refusal, now settled');
      expect(reportedOnBell(container), isEmpty);
    });

    const held = ArtRoleInfo(
      role: 'front',
      format: 'jpeg',
      width: 600,
      height: 600,
      source: 'user',
    );

    testWidgets('a cover removed says so, and stays removed', (tester) async {
      final repo = _curatorRepo(managePodcasts: true)..artRoles.add(held);
      await open(tester, repo);

      await tester.tap(byId(SemanticsIds.artSlotClear('front')));
      await tester.pumpAndSettle();
      expect(find.text(en.artworkCoverRemoveTitle), findsOneWidget);
      expect(find.text(en.artworkCoverRemoveBody), findsOneWidget);
      await tester.enterText(byId(SemanticsIds.confirmField), 'remove');
      await tester.pumpAndSettle();
      await tester.tap(byId(SemanticsIds.confirmAccept));
      await tester.pumpAndSettle();

      expect(repo.entityArtworkLocks['podcast/$showPid/front'], isTrue);
      expectSaidIn(tester, sheet(), en.artworkCoverRemoved);
      expect(find.text(en.artworkCoverNone), findsOneWidget);
      expect(find.text(en.artworkKeepEmpty), findsOneWidget);
    });

    for (final (what, outcome, said) in <(String, String, String)>[
      ('in place', 'found', en.artworkCoverFound),
      ('not named', 'none', en.artworkCoverNotFound),
      ('not loading', 'unanswered', en.artworkCoverUnanswered),
      ('answered in a word not known', 'later', en.artworkCoverNotFound),
    ]) {
      testWidgets('the feed\'s image $what', (tester) async {
        final repo = _curatorRepo(managePodcasts: true)
          ..artRoles.add(held)
          ..artworkRefreshOutcome = outcome;
        final container = await open(tester, repo);
        final raised = _heard(container);
        expect(find.text(en.artworkCoverFromFeed), findsOneWidget);

        await tester.ensureVisible(byId(SemanticsIds.artAutomatic));
        await tester.pumpAndSettle();
        await tester.tap(byId(SemanticsIds.artAutomatic));
        await tester.pumpAndSettle();

        expect(repo.refreshEntityArtworkCalls.single, (
          entityType: 'podcast',
          entityPid: showPid,
          replace: true,
          writeBack: false,
        ));
        expectSaidIn(tester, sheet(), said);
        expect(raised.map(shellMessageText), [
          if (outcome == 'unanswered') said,
        ]);
      });
    }

    testWidgets('a look for an empty cover, and a feed that did not answer', (
      tester,
    ) async {
      const unreachable = WaxDeckApiException(
        code: 'feed-unreachable',
        message: 'boom',
        statusCode: 502,
      );
      final repo = _curatorRepo(managePodcasts: true)
        ..artworkRefreshError = unreachable;
      final container = await open(tester, repo);
      final raised = _heard(container);

      await tester.tap(byId(SemanticsIds.artLookAgain));
      await tester.pumpAndSettle();

      expect(repo.refreshEntityArtworkCalls.single.replace, isFalse);
      expectSaidIn(tester, sheet(), explainError(en, unreachable));
      expect(raised.map(shellMessageText), [explainError(en, unreachable)]);
    });

    for (final scale in [1.0, 2.0]) {
      testWidgets('fits a phone at ${scale}x text, buttons under the cover', (
        tester,
      ) async {
        tester.platformDispatcher.textScaleFactorTestValue = scale;
        addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
        final repo = _curatorRepo(managePodcasts: true)..artRoles.add(held);
        await open(tester, repo);
        tester.view.physicalSize = const Size(390, 900);
        await tester.pumpAndSettle();

        expect(tester.takeException(), isNull);
        final art = tester.getRect(
          find.descendant(of: sheet(), matching: find.byType(ArtworkImage)),
        );
        expect(art.width, 128);
        for (final id in [
          SemanticsIds.artSlotSet('front'),
          SemanticsIds.artSlotClear('front'),
          SemanticsIds.artAutomatic,
        ]) {
          await tester.ensureVisible(byId(id));
          await tester.pumpAndSettle();
          final button = tester.getRect(byId(id));
          final picture = tester.getRect(
            find.descendant(of: sheet(), matching: find.byType(ArtworkImage)),
          );
          expect(button.top, greaterThan(picture.bottom));
          expect(button.right, lessThanOrEqualTo(390));
        }
        expect(tester.takeException(), isNull);
      });
    }

    testWidgets('a refusal that lands once it was dismissed is on the bell', (
      tester,
    ) async {
      final repo = _curatorRepo(managePodcasts: true)
        ..entityArtworkGate = Completer<void>();
      final container = await open(tester, repo);
      await tester.tap(byId(SemanticsIds.artSlotSet('front')));
      await tester.pump(const Duration(milliseconds: 100));

      Navigator.of(tester.element(sheet())).pop();
      await tester.pumpAndSettle();
      repo.metadataError = refusal;
      repo.entityArtworkGate!.complete();
      await tester.pumpAndSettle();

      expect(reportedOnBell(container), [
        '${explainError(en, refusal)}\nThe Prancing Pony Hour',
      ]);
    });
  });

  group('what the settings sheet says for itself', () {
    final en = AppLocalizationsEn();
    const refusal = WaxDeckApiException(
      code: 'invalid-request',
      message: 'a filter term is too long',
      statusCode: 400,
    );
    Finder sheet() => find.byType(SubscriptionSettingsSheet);
    Finder save() =>
        find.bySemanticsIdentifier(SemanticsIds.podcastSettingsSave);

    Future<ProviderContainer> open(
      WidgetTester tester,
      FakeRepository repo,
    ) async {
      final container = await _pump(tester, repo, size: const Size(400, 640));
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.podcastSettingsOpen),
      );
      await tester.pumpAndSettle();
      await tester.ensureVisible(save());
      await tester.pumpAndSettle();
      return container;
    }

    testWidgets('a refused save, until the next try', (tester) async {
      final repo = _curatorRepo(managePodcasts: false)
        ..putSubscriptionSettingsError = refusal;
      final container = await open(tester, repo);
      final raised = _heard(container);

      await tester.tap(save());
      await tester.pumpAndSettle();
      final said = explainRefusal(en, refusal);
      expectSaidIn(tester, sheet(), said);
      expect(raised, isEmpty);

      repo
        ..putSubscriptionSettingsError = null
        ..putSubscriptionSettingsGate = Completer<void>();
      await tester.ensureVisible(save());
      await tester.pumpAndSettle();
      await tester.tap(save());
      await tester.pump();
      expect(find.text(said), findsNothing);
      repo.putSubscriptionSettingsGate!.complete();
      await tester.pumpAndSettle();
      expect(sheet(), findsNothing);
    });

    testWidgets('a refusal that lands once it was dismissed is on the bell', (
      tester,
    ) async {
      final repo = _curatorRepo(managePodcasts: false)
        ..putSubscriptionSettingsError = refusal
        ..putSubscriptionSettingsGate = Completer<void>();
      final container = await open(tester, repo);
      await tester.tap(save());
      await tester.pump();

      Navigator.of(tester.element(sheet())).pop();
      await tester.pumpAndSettle();
      repo.putSubscriptionSettingsGate!.complete();
      await tester.pumpAndSettle();

      expect(reportedOnBell(container), [
        '${explainRefusal(en, refusal)}\nThe Prancing Pony Hour',
      ]);
    });
  });

  testWidgets('the batch download retries failures and skips what is queued, '
      'unknown states included', (tester) async {
    const failedPid = 'tr-01JZX5N8QW3F4V9T2B7KDEP0003';
    const runningPid = 'tr-01JZX5N8QW3F4V9T2B7KDEP0004';
    final repo = FakeRepository()
      ..addSubscription(testShow(showPid))
      ..episodesByShow[showPid] = <EpisodeSummary>[
        testEpisode(remotePid, title: 'Remote Episode', downloaded: false),
        testEpisode(
          failedPid,
          title: 'Failed Episode',
          downloaded: false,
          fetchState: 'failed',
        ),
        testEpisode(
          runningPid,
          title: 'Running Episode',
          downloaded: false,
          fetchState: 'running',
        ),
      ];
    await _pump(tester, repo);

    await tester.longPress(
      find.bySemanticsIdentifier(SemanticsIds.episode(remotePid)),
    );
    await tester.pumpAndSettle();
    for (final pid in <String>[failedPid, runningPid]) {
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.episode(pid)));
      await tester.pumpAndSettle();
    }
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.selectionDownload),
    );
    await tester.pumpAndSettle();

    expect(repo.fetchEpisodeCalls, <String>[remotePid, failedPid]);
    expect(shellMessageText(raisedMessage(tester)), '2 queued for download');
  });

  testWidgets('a batch fetch refused in part names what it left out, until '
      'each is fetched', (tester) async {
    const others = [
      'tr-01JZX5N8QW3F4V9T2B7KDEP0003',
      'tr-01JZX5N8QW3F4V9T2B7KDEP0004',
    ];
    final repo = _RefusedFetches(others.toSet())
      ..sessionState = testListenerSession()
      ..addSubscription(testShow(showPid))
      ..episodesByShow[showPid] = <EpisodeSummary>[
        testEpisode(remotePid, title: 'One', downloaded: false),
        testEpisode(others[0], title: 'Two', downloaded: false),
        testEpisode(others[1], title: 'Three', downloaded: false),
      ];
    final container = await _pump(tester, repo);
    await container.read(authControllerProvider.future);
    Finder row(String pid) =>
        find.bySemanticsIdentifier(SemanticsIds.episode(pid));
    await tester.longPress(row(remotePid));
    await tester.pumpAndSettle();
    for (final pid in others) {
      await tester.tap(row(pid));
      await tester.pumpAndSettle();
    }
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.selectionDownload),
    );
    await tester.pumpAndSettle();

    final kept = bellRows(container).single;
    expect(kept.text, startsWith('1 queued. '));
    expect(kept.detailOf(AppLocalizationsEn()), '${kept.text}\nTwo\nThree');
    expect(container.read(unseenNotificationsProvider), 1);

    // By its own verb, which the batch's row is settled from.
    repo.refused.clear();
    for (final (index, pid) in others.indexed) {
      final screen = tester.element(find.byType(ShowScreen));
      await EpisodeActions(
        ref: screen as WidgetRef,
        showPid: showPid,
      ).fetch(screen, testEpisode(pid, downloaded: false));
      await tester.pumpAndSettle();
      expect(
        [
          for (final row in bellRows(container))
            row.detailOf(AppLocalizationsEn()),
        ],
        [if (index == 0) '${kept.text}\nThree'],
      );
    }
  });

  testWidgets('a batch fetch answered once the show was left is confirmed '
      'in the shell', (tester) async {
    final repo = _repo()..sessionState = testListenerSession();
    final container = await _pump(tester, repo);
    final gate = repo.fetchEpisodeGate = Completer<void>();

    await tester.longPress(
      find.bySemanticsIdentifier(SemanticsIds.episode(remotePid)),
    );
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.selectionDownload),
    );
    await tester.pump();
    await container.read(authControllerProvider.future);
    routerOf(tester).go(WaxRoute.notifications);
    await tester.pumpAndSettle();
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.fetchEpisodeCalls, <String>[remotePid]);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      '1 queued for download',
    );
    expect(reportedOnBell(container), isEmpty);
  });

  for (final (durationMs, said, reported) in [
    (214000, '1 marked played', false),
    (0, null, true),
  ]) {
    testWidgets('a batch marked played once the show was left is '
        '${reported ? 'on the bell where some were skipped' : 'an answer'}', (
      tester,
    ) async {
      final repo = _repo()..sessionState = testListenerSession();
      repo.episodesByShow[showPid] = <EpisodeSummary>[
        testEpisode(downloadedPid, title: 'Fetched Episode'),
        testEpisode(
          remotePid,
          title: 'Remote Episode',
          durationMs: durationMs,
          downloaded: false,
        ),
      ];
      final container = await _pump(tester, repo);
      await container.read(authControllerProvider.future);
      for (final pid in [remotePid, if (reported) downloadedPid]) {
        final row = find.bySemanticsIdentifier(SemanticsIds.episode(pid));
        pid == remotePid ? await tester.longPress(row) : await tester.tap(row);
        await tester.pumpAndSettle();
      }
      final gate = Completer<void>();
      repo.putPlayStateHolds.add(gate);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.selectionMarkPlayed),
      );
      await tester.pump();
      routerOf(tester).go(WaxRoute.notifications);
      await tester.pumpAndSettle();
      gate.complete();
      await tester.pumpAndSettle();

      final raised = shellMessageText(container.read(shellMessagesProvider));
      expect(raised, said ?? startsWith('1 marked played'));
      expect(bellWords(container), reported ? [raised] : isEmpty);
      if (reported) {
        expect(
          bellRows(container).single.detailOf(AppLocalizationsEn()),
          '$raised\nRemote Episode',
        );
      }
    });
  }

  for (final (found, said, reported) in [
    (0, 'No new episodes', false),
    (2, null, true),
  ]) {
    testWidgets('a feed read once its page was left is '
        '${reported ? 'on the bell with what it found' : 'no news with '
                  'nothing new'}', (tester) async {
      final repo = _repo()
        ..sessionState = testListenerSession()
        ..refreshNewEpisodes[showPid] = found;
      final container = await _pump(tester, repo);
      await container.read(authControllerProvider.future);
      final gate = repo.refreshPodcastGate = Completer<void>();
      final screen = tester.element(find.byType(ShowScreen));
      final running = runShowAction(
        screen,
        screen as WidgetRef,
        ShowAction.refresh,
        pid: showPid,
        title: 'Show',
        hasArtwork: false,
      );
      routerOf(tester).go(WaxRoute.notifications);
      await tester.pumpAndSettle();
      gate.complete();
      await running;
      await tester.pumpAndSettle();

      final raised = shellMessageText(container.read(shellMessagesProvider));
      if (said != null) expect(raised, said);
      expect(reportedOnBell(container), reported ? [raised] : isEmpty);
    });
  }
}

/// A signed-in non-admin session whose podcast-curation right is the
/// server's effective answer, which is all the overflow gates on.
FakeRepository _curatorRepo({required bool managePodcasts}) =>
    FakeRepository(
        sessionState: SessionState(
          authenticated: true,
          user: WaxDeckUser(
            id: 'us-1',
            username: 'curator',
            roles: const <String>['member'],
            managePodcasts: managePodcasts,
          ),
        ),
      )
      ..addSubscription(testShow(showPid))
      ..episodesByShow[showPid] = <EpisodeSummary>[
        testEpisode(downloadedPid, title: 'Fetched Episode'),
      ];

/// The rate the sheet's slider reads out.
String? _shownSpeed(WidgetTester tester) => tester
    .getSemantics(find.bySemanticsIdentifier(SemanticsIds.podcastSettingsSpeed))
    .value;

/// The text in the field under [field].
String _fieldText(WidgetTester tester, Finder field) => tester
    .widget<TextField>(
      find.descendant(of: field, matching: find.byType(TextField)),
    )
    .controller!
    .text;

/// The settings sheet's own fields, each one control.
const _sheetFields = [
  'speed',
  'trim',
  'boost',
  'intro',
  'outro',
  'autoDownload',
  'include',
  'exclude',
  'retention',
];

Future<void> _openSettings(WidgetTester tester) async {
  await tester.tap(
    find.bySemanticsIdentifier(SemanticsIds.podcastSettingsOpen),
  );
  await tester.pumpAndSettle();
}

Future<void> _saveSettings(WidgetTester tester) async {
  await tester.tap(
    find.bySemanticsIdentifier(SemanticsIds.podcastSettingsSave),
  );
  await tester.pumpAndSettle();
}

/// Changes [field] in the open sheet, from a show stored with auto-download
/// on and nothing else.
Future<void> _editSheet(WidgetTester tester, String field) async {
  Finder toggle(String key) => find.descendant(
    of: find.byKey(Key(key)),
    matching: find.byType(WaxSwitch),
  );
  final target = switch (field) {
    'speed' => find.bySemanticsIdentifier(SemanticsIds.podcastSettingsSpeed),
    'trim' => toggle('podcast-settings-trim'),
    'boost' => toggle('podcast-settings-boost'),
    'intro' => find.byKey(const Key('podcast-settings-skip-intro')),
    'outro' => find.byKey(const Key('podcast-settings-skip-outro')),
    'autoDownload' => toggle('podcast-settings-autodownload'),
    'include' => find.bySemanticsIdentifier(
      SemanticsIds.podcastSettingsInclude,
    ),
    'exclude' => find.bySemanticsIdentifier(
      SemanticsIds.podcastSettingsExclude,
    ),
    _ => find.bySemanticsIdentifier(SemanticsIds.podcastSettingsRetention),
  };
  await tester.ensureVisible(target);
  await tester.pumpAndSettle();
  switch (field) {
    case 'speed':
      final semantics = tester.ensureSemantics();
      await tester.pump();
      tester.binding.performSemanticsAction(
        SemanticsActionEvent(
          type: SemanticsAction.increase,
          nodeId: tester.getSemantics(target).id,
          viewId: tester.view.viewId,
        ),
      );
      semantics.dispose();
    case 'trim' || 'boost' || 'autoDownload':
      await tester.tap(target);
    case 'intro':
      await tester.enterText(target, '12');
    case 'outro':
      await tester.enterText(target, '13');
    case 'include':
      await tester.enterText(target, 'news');
    case 'exclude':
      await tester.enterText(target, 'rerun');
    default:
      await tester.enterText(target, '7');
  }
  await tester.pump();
}

/// [field] as [_editSheet] left it.
void _expectEdited(SubscriptionSettings saved, String field) {
  switch (field) {
    case 'speed':
      expect(saved.speed, closeTo(1.05, 0.001));
    case 'trim':
      expect(saved.trimSilence, isTrue);
    case 'boost':
      expect(saved.voiceBoost, isTrue);
    case 'intro':
      expect(saved.skipIntroSeconds, 12);
    case 'outro':
      expect(saved.skipOutroSeconds, 13);
    case 'autoDownload':
      expect(saved.autoDownload, isFalse);
    case 'include':
      expect(saved.autoDownloadFilter?.include, ['news']);
    case 'exclude':
      expect(saved.autoDownloadFilter?.exclude, ['rerun']);
    default:
      expect(saved.retentionKeep, 7);
  }
}

/// What another device stored while the sheet stood open: every field
/// changed but [but], which it leaves as the sheet opened on it.
SubscriptionSettings _elsewhere({required String but}) => SubscriptionSettings(
  retentionKeep: but == 'retention' ? null : 3,
  autoDownload: but == 'autoDownload',
  autoDownloadFilter: EpisodeFilter(
    include: but == 'include' ? const [] : const ['interview'],
    exclude: but == 'exclude' ? const [] : const ['trailer'],
  ),
  folder: 'News',
  private: true,
  speed: but == 'speed' ? null : 1.5,
  trimSilence: but == 'trim' ? null : true,
  voiceBoost: but == 'boost' ? null : true,
  skipIntroSeconds: but == 'intro' ? null : 30,
  skipOutroSeconds: but == 'outro' ? null : 45,
);

/// [field] as [_elsewhere] stored it.
void _expectElsewhere(SubscriptionSettings saved, String field) {
  switch (field) {
    case 'speed':
      expect(saved.speed, 1.5);
    case 'trim':
      expect(saved.trimSilence, isTrue);
    case 'boost':
      expect(saved.voiceBoost, isTrue);
    case 'intro':
      expect(saved.skipIntroSeconds, 30);
    case 'outro':
      expect(saved.skipOutroSeconds, 45);
    case 'autoDownload':
      expect(saved.autoDownload, isFalse);
    case 'include':
      expect(saved.autoDownloadFilter?.include, ['interview']);
    case 'exclude':
      expect(saved.autoDownloadFilter?.exclude, ['trailer']);
    default:
      expect(saved.retentionKeep, 3);
  }
}

/// The player's own writer storing [speed] for the show, as a tap on its
/// speed sheet does.
Future<void> _playerStores(
  WidgetTester tester,
  FakeRepository repo,
  double speed,
) async {
  final session = PlaybackSession(
    repository: repo,
    engine: FakeEngine(),
    item: testEpisode(downloadedPid, showPid: showPid),
    clientId: 'test',
  );
  await session.start(autoplay: false);
  await session.setSpeed(speed);
  for (var i = 0; i < 10; i++) {
    await tester.pump();
  }
  await session.dispose();
}

/// A server whose show read fails while [podcastReadError] is set.
/// Every message raised to the shell over [container] from here on.
List<ShellMessage> _heard(ProviderContainer container) {
  final heard = <ShellMessage>[];
  final watch = container.listen(shellMessagesProvider, (_, next) {
    if (next != null) heard.add(next);
  });
  addTearDown(watch.close);
  return heard;
}

/// Hands back [file] whatever is asked for.
class _OneFile implements FilePickerPort {
  const _OneFile(this.file);

  final PickedAudioFile file;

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
  }) async => file;
}

class _ShowReadFails extends FakeRepository {
  WaxDeckApiException? podcastReadError;

  @override
  Future<PodcastDetail> getPodcast(String pid) async {
    if (podcastReadError case final error?) throw error;
    return super.getPodcast(pid);
  }
}

/// Records what the app asked the platform to open.
class _Opener implements UrlOpenerPort {
  final opened = <String>[];

  @override
  Future<void> open(String url) async => opened.add(url);
}
