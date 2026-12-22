import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/connect/connect_providers.dart';
import 'package:waxdeck/src/home/home_screen.dart';
import 'package:waxdeck/src/home/home_shelves.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/radio/radio_controller.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/sync/streamed_play_states.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'player_host.dart';

const _book = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK01';
const _episode = 'ep-01JZX5N8QW3F4V9T2B7KDEPISOD';

const _album = PlaybackQueueSource(
  kind: 'album',
  label: 'Kind of Blue',
  pid: 'al-1',
);

/// A book left off on the third and an episode on the first.
FakeRepository _repo() =>
    FakeRepository(
        items: <ItemSummary>[
          testItem('tr-1', title: 'So What', artist: 'Miles Davis'),
          testItem('tr-2', title: 'Blue in Green', artist: 'Miles Davis'),
          testItem(
            _book,
            title: 'There And Back Again',
            mediaType: MediaType.audiobook,
            durationMs: 3600000,
          ),
          testItem(
            _episode,
            title: 'Second Breakfast',
            mediaType: MediaType.podcast,
            durationMs: 1800000,
          ),
        ],
      )
      ..playPositions[_book] = 1800000
      ..playStateUpdatedAt[_book] = DateTime.utc(2026, 10, 3)
      ..playPositions[_episode] = 600000
      ..playStateUpdatedAt[_episode] = DateTime.utc(2026, 10, 1);

/// An album stopped on its second track, on the second at noon.
PlaybackSessionHistoryEntry _session(
  String id, {
  List<(String, String)> entries = const [
    ('tr-1', 'So What'),
    ('tr-2', 'Blue in Green'),
  ],
  int index = 1,
  int positionMs = 42000,
  int durationMs = 214000,
  String? repeat,
  PlaybackQueueSource? source = _album,
  DateTime? at,
}) => PlaybackSessionHistoryEntry(
  id: id,
  endpointId: 'pe-1',
  authority: 'mirror',
  index: index,
  positionMs: positionMs,
  positionAt: at ?? DateTime.utc(2026, 10, 2, 12),
  rate: 1,
  repeat: repeat,
  source: source,
  artUrl: '/art/$id',
  entries: <PlaybackSessionEntry>[
    for (final (pid, title) in entries)
      PlaybackSessionEntry(
        pid: pid,
        title: title,
        artist: 'Miles Davis',
        durationMs: durationMs,
      ),
  ],
);

RadioStation _station() => RadioStation(
  pid: 'rs-1',
  name: 'Prancing Pony FM',
  streamUrl: 'https://pony.example/stream',
  createdAt: DateTime.utc(2026, 7, 25),
);

/// The newest listen, ended at [ended] after an hour.
ListenLogEntry _listen(StatsMediaType type, String pid, {DateTime? ended}) =>
    ListenLogEntry(
      sessionId: 'ls-1',
      pid: pid,
      mediaType: type,
      startedAt: (ended ?? DateTime.utc(2026, 10, 2, 18)).subtract(
        const Duration(hours: 1),
      ),
      msPlayed: 3600000,
      finished: false,
      client: '',
      source: type == StatsMediaType.radio ? 'radio' : 'live',
    );

FakeRepository _tunedLast({DateTime? ended}) => _repo()
  ..radioStationsByPid['rs-1'] = _station()
  ..listenLog = [_listen(StatsMediaType.radio, 'rs-1', ended: ended)];

Finder _card(String id) =>
    find.bySemanticsIdentifier(SemanticsIds.shelfCard('continue', id));

List<MediaCard> _cards(WidgetTester tester) => <MediaCard>[
  for (final card in tester.widgetList<MediaCard>(find.byType(MediaCard)))
    if (card.data.semanticsId?.startsWith(
          SemanticsIds.shelfCard('continue', ''),
        ) ??
        false)
      card,
];

/// What the shelf holds, in its order.
List<String> _order(WidgetTester tester) => <String>[
  for (final card in _cards(tester))
    card.data.semanticsId!.substring(
      SemanticsIds.shelfCard('continue', '').length,
    ),
];

MediaCard _cardOf(WidgetTester tester, String id) => _cards(tester).singleWhere(
  (card) => card.data.semanticsId == SemanticsIds.shelfCard('continue', id),
);

Future<ProviderContainer> _pump(
  WidgetTester tester,
  FakeRepository repo, {
  Locale locale = const Locale('en'),
}) async {
  tester.view.physicalSize = const Size(4000, 1400);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return pumpApp(
    tester,
    const HomeScreen(),
    container: playbackContainer(
      repo: repo,
      engine: FakeEngine(mediaDuration: const Duration(milliseconds: 214000)),
    ),
    locale: locale,
  );
}

void main() {
  testWidgets('a queue left part way stands among the items by its age', (
    tester,
  ) async {
    await _pump(tester, _repo()..sessionHistory = [_session('ps-1')]);

    expect(_order(tester), <String>[_book, 'ps-1', _episode]);
    final card = _cardOf(tester, 'ps-1');
    expect(card.data.title, 'Kind of Blue');
    expect(card.data.subtitle, 'Blue in Green');
    expect(card.data.artwork, isNotNull);
    expect(card.data.progress, isNull);
  });

  testWidgets('a queue newer than every item leads, and an older one ends '
      'the row', (tester) async {
    await _pump(
      tester,
      _repo()
        ..sessionHistory = [
          _session('ps-new', at: DateTime.utc(2026, 10, 9)),
          _session('ps-old', at: DateTime.utc(2026, 9, 9)),
        ],
    );
    expect(_order(tester), <String>['ps-new', _book, _episode, 'ps-old']);
  });

  testWidgets('a queue is named by what it was built from', (tester) async {
    Future<void> drawn(
      PlaybackSessionHistoryEntry session,
      Locale locale,
      (String, String?, String?) want,
    ) async {
      await _pump(tester, _repo()..sessionHistory = [session], locale: locale);
      final data = _cardOf(tester, session.id).data;
      expect((data.title, data.subtitle, data.trailingText), want);
      await tester.pumpWidget(const SizedBox());
    }

    const en = Locale('en');
    const es = Locale('es');
    const library = PlaybackQueueSource(kind: 'library');
    const mix = PlaybackQueueSource(kind: 'mix');
    await drawn(_session('ps-1', source: library), en, (
      'Your library',
      'Blue in Green',
      null,
    ));
    await drawn(_session('ps-1', source: library), es, (
      'Tu biblioteca',
      'Blue in Green',
      null,
    ));
    await drawn(_session('ps-1', source: mix), en, (
      'Instant mix',
      'Blue in Green',
      null,
    ));
    await drawn(
      _session(
        'ps-1',
        source: const PlaybackQueueSource(kind: 'mix', label: 'Jazz'),
      ),
      en,
      ('Jazz', 'Blue in Green', null),
    );
    // Put together by hand: nothing to name it by but where it stopped.
    await drawn(_session('ps-1', source: null), en, (
      'Blue in Green',
      'Miles Davis',
      '2 tracks',
    ));
    // Grown out of one tapped song: the rest is the mix the app added, which
    // is no number of the listener's.
    for (final source in <PlaybackQueueSource>[
      const PlaybackQueueSource(kind: 'single', label: 'So What', pid: 'tr-1'),
      const PlaybackQueueSource(kind: 'search', label: 'So What', pid: 'tr-1'),
    ]) {
      await drawn(_session('ps-1', source: source), en, (
        'Blue in Green',
        'Miles Davis',
        null,
      ));
    }
    await drawn(
      _session('ps-1', entries: const [('tr-1', 'So What')], index: 0),
      en,
      ('So What', 'Miles Davis', null),
    );
  });

  testWidgets('a queue stopped on a track that is gone goes by its name, or '
      'not at all', (tester) async {
    const gone = <(String, String)>[('tr-1', 'So What'), ('tr-9', '')];
    await _pump(
      tester,
      _repo()
        ..sessionHistory = [
          for (var i = 0; i < 3; i++)
            _session('ps-hand-$i', entries: gone, source: null),
          _session('ps-album', entries: gone),
        ],
    );
    expect(_order(tester), <String>[_book, 'ps-album', _episode]);
    final data = _cardOf(tester, 'ps-album').data;
    expect((data.title, data.subtitle), ('Kind of Blue', null));
    expect(data.tooltip, 'Kind of Blue');
  });

  testWidgets('only a queue stopped part way on a track is one to carry on', (
    tester,
  ) async {
    Future<void> check(
      String why,
      PlaybackSessionHistoryEntry session, {
      required bool held,
    }) async {
      await _pump(tester, _repo()..sessionHistory = [session]);
      expect(
        _card(session.id),
        held ? findsOneWidget : findsNothing,
        reason: why,
      );
      await tester.pumpWidget(const SizedBox());
    }

    await check(
      'never got anywhere',
      _session('ps-1', index: 0, positionMs: 0),
      held: false,
    );
    await check(
      'moved to its second track',
      _session('ps-1', positionMs: 0),
      held: true,
    );
    await check(
      'played out',
      _session('ps-1', positionMs: 214000),
      held: false,
    );
    await check(
      'three seconds from the end',
      _session('ps-1', positionMs: 211000),
      held: false,
    );
    await check(
      'the end of a track with more behind it',
      _session('ps-1', index: 0, positionMs: 214000),
      held: true,
    );
    await check(
      'a repeating queue has no end',
      _session('ps-1', positionMs: 214000, repeat: 'all'),
      held: true,
    );
    await check(
      'stopped on a long track, which has a card of its own',
      _session('ps-1', durationMs: 1800000),
      held: false,
    );
    await check(
      'stopped on an episode, which has one too',
      _session('ps-1', entries: const [('tr-1', 'So What'), (_episode, 'E')]),
      held: false,
    );
  });

  testWidgets('three queues at most, and the row keeps its length', (
    tester,
  ) async {
    final many = <ItemSummary>[
      for (var i = 10; i < 22; i++)
        testItem(
          'ep-$i',
          title: 'Episode $i',
          mediaType: MediaType.podcast,
          durationMs: 1800000,
        ),
    ];
    final repo = _repo()
      ..libraryItems.addAll(many)
      ..sessionHistory = [
        for (var i = 1; i <= 5; i++)
          _session('ps-$i', at: DateTime.utc(2026, 10, 20 - i)),
      ];
    for (final item in many) {
      repo.playPositions[item.pid] = 600000;
      repo.playStateUpdatedAt[item.pid] = DateTime.utc(2026, 10, 2);
    }
    await _pump(tester, repo);
    expect(_order(tester), hasLength(kHomeShelfCards));
    expect(_order(tester).take(4), <String>['ps-1', 'ps-2', 'ps-3', _book]);
    expect(_card('ps-4'), findsNothing);
  });

  for (final (how, press) in <(String, Future<void> Function(WidgetTester))>[
    ('a tap on the card', (tester) => tester.tap(_card('ps-1'))),
    ('the cover\'s play', (tester) async => _cardOf(tester, 'ps-1').onPlay!()),
  ]) {
    testWidgets('$how puts the queue back exactly, playing', (tester) async {
      // Leaving a track clears its checkpoint, so the queue's own place is
      // the only one there is.
      final container = await _pump(
        tester,
        _repo()
          ..playPositions['tr-2'] = 0
          ..sessionHistory = [_session('ps-1')],
      );
      await press(tester);
      await tester.pumpAndSettle();

      final queue = container.read(queueControllerProvider);
      expect(queue.pids, <String>['tr-1', 'tr-2']);
      expect(queue.currentIndex, 1);
      expect(queue.source.kind, QueueSourceKind.album);
      expect(queue.source.pid, 'al-1');
      final engine = container.read(audioEngineProvider);
      expect(engine.position, const Duration(seconds: 42));
      expect(engine.playing, isTrue);
    });
  }

  testWidgets('a queue\'s play says Resume, and it has no menu', (
    tester,
  ) async {
    await _pump(tester, _repo()..sessionHistory = [_session('ps-1')]);
    final card = _cardOf(tester, 'ps-1');
    expect(card.playLabel, 'Resume Kind of Blue');
    expect(card.onMore, isNull);
    expect(_cardOf(tester, _book).onMore, isNotNull);
  });

  testWidgets('a history or a log that cannot be read is left out quietly', (
    tester,
  ) async {
    const refused = WaxDeckApiException(code: 'internal', message: 'no');
    await _pump(
      tester,
      _repo()
        ..sessionHistoryError = refused
        ..statsError = refused,
    );
    expect(_order(tester), <String>[_book, _episode]);
  });

  testWidgets('a queue alone draws the shelf, and nothing at all hides it', (
    tester,
  ) async {
    final repo = _repo()..playPositions.clear();
    await _pump(tester, repo);
    expect(find.text('Continue listening'), findsNothing);
    await tester.pumpWidget(const SizedBox());

    repo.sessionHistory = [_session('ps-1')];
    await _pump(tester, repo);
    expect(find.text('Continue listening'), findsOneWidget);
    expect(_order(tester), <String>['ps-1']);
  });

  testWidgets('an item left from its start goes until the next read', (
    tester,
  ) async {
    final repo = _repo();
    final container = await _pump(tester, repo);
    PlayState report(int positionMs, int day) => PlayState(
      pid: _episode,
      positionMs: positionMs,
      played: false,
      finished: false,
      playCount: 0,
      starred: false,
      updatedAt: DateTime.utc(2026, 10, day),
    );
    final streamed = container.read(streamedPlayStatesProvider.notifier);
    streamed.record(report(0, 5));
    await tester.pumpAndSettle();
    expect(_order(tester), <String>[_book]);

    // Played on: a position again, and progress newer than the book's.
    streamed.record(report(5000, 6));
    await tester.pumpAndSettle();
    expect(_order(tester), <String>[_episode, _book]);

    // The read that lists it knows better than the report did.
    streamed.record(report(0, 7));
    repo.playStateUpdatedAt[_episode] = DateTime.utc(2026, 10, 8);
    container.invalidate(continueListeningShelfProvider);
    await tester.pumpAndSettle();
    expect(_order(tester), <String>[_episode, _book]);
  });

  testWidgets('the last station stands by when it was left, and tunes', (
    tester,
  ) async {
    final container = await _pump(
      tester,
      _tunedLast()..sessionHistory = [_session('ps-1')],
    );
    // Tuned in an hour before it was left, which is what counts.
    expect(_order(tester), <String>[_book, 'rs-1', 'ps-1', _episode]);
    final card = _cardOf(tester, 'rs-1');
    expect(card.data.title, 'Prancing Pony FM');
    expect(card.data.domain, WaxDomain.radio);
    expect(card.data.artwork, isNotNull);
    expect(card.playLabel, 'Tune in Prancing Pony FM');
    expect(card.onMore, isNull);

    await tester.tap(_card('rs-1'));
    await tester.pumpAndSettle();
    expect(container.read(radioPlaybackProvider).station?.pid, 'rs-1');

    // On the air already: a second press leaves it playing.
    final engine = container.read(audioEngineProvider) as FakeEngine;
    final loads = engine.loadedUrls.length;
    await tester.tap(_card('rs-1'));
    await tester.pumpAndSettle();
    expect(container.read(radioPlaybackProvider).station?.pid, 'rs-1');
    expect(engine.playing, isTrue);
    expect(engine.loadedUrls, hasLength(loads));
    await container.read(radioPlaybackProvider.notifier).stop();
    await tester.pumpAndSettle();
  });

  testWidgets('a station that cannot be tuned says so', (tester) async {
    final repo = _tunedLast();
    final container = await _pump(tester, repo);
    final raised = <ShellMessage>[];
    container.listen(shellMessagesProvider, (_, next) {
      if (next != null) raised.add(next);
    });
    (container.read(audioEngineProvider) as FakeEngine).failNextLoad = true;
    await tester.tap(_card('rs-1'));
    await tester.pumpAndSettle();
    expect(
      raised.map(shellMessageText),
      contains('Could not tune Prancing Pony FM'),
    );
  });

  testWidgets('no station where music came after it, or where it has gone', (
    tester,
  ) async {
    await _pump(
      tester,
      _tunedLast()..listenLog.insert(0, _listen(StatsMediaType.music, 'tr-1')),
    );
    expect(_card('rs-1'), findsNothing);
    expect(_card('tr-1'), findsNothing);
    await tester.pumpWidget(const SizedBox());

    await _pump(tester, _tunedLast()..radioStationsByPid.clear());
    expect(_card('rs-1'), findsNothing);
  });

  testWidgets('the player topic reads the queues again, and a refresh reads '
      'everything', (tester) async {
    final repo = _repo();
    final container = await _pump(tester, repo);
    expect(_order(tester), <String>[_book, _episode]);

    repo.sessionHistory = [_session('ps-1')];
    container.read(connectBinderProvider).onPlayerInvalidate();
    await tester.pumpAndSettle();
    expect(_order(tester), <String>[_book, 'ps-1', _episode]);

    repo
      ..sessionHistory = [_session('ps-2')]
      ..radioStationsByPid['rs-1'] = _station()
      ..listenLog = [_listen(StatsMediaType.radio, 'rs-1')];
    await tester.widget<WaxScaffold>(find.byType(WaxScaffold)).onRefresh!();
    await tester.pumpAndSettle();
    expect(_order(tester), <String>[_book, 'rs-1', 'ps-2', _episode]);
  });
}
