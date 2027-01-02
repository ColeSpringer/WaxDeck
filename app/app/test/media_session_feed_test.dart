import 'dart:async';

import 'package:flutter/widgets.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auto/media_session_feed.dart';
import 'package:waxdeck/src/auto/media_session_init.dart';
import 'package:waxdeck/src/connect/remote_session.dart';
import 'package:waxdeck/src/l10n/off_tree.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_recheck.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/radio/radio_controller.dart';
import 'package:waxdeck/src/settings/prefs_controller.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

import 'app_host.dart';
import 'fakes.dart';

/// A session that records everything published to it, which is the whole
/// of what the OS surfaces would show.
class _RecordingSession implements MediaSessionPort {
  final List<MediaSessionItem?> published = <MediaSessionItem?>[];
  final List<(List<MediaSessionItem>, int)> queues =
      <(List<MediaSessionItem>, int)>[];

  MediaSessionItem? get last => published.isEmpty ? null : published.last;

  @override
  void publish(MediaSessionItem? item) => published.add(item);

  @override
  void publishQueue(List<MediaSessionItem> items, {int index = 0}) =>
      queues.add((items, index));

  /// Recorded apart from [publishQueue], because which of the two a
  /// track advance uses is the point.
  final List<int> indexMoves = <int>[];

  @override
  void publishQueueIndex(int index) => indexMoves.add(index);

  @override
  void showExtra(MediaSessionExtra? extra) {}

  @override
  void publishPosition() {}

  /// Every opening said, in order.
  final List<bool> openings = <bool>[];

  @override
  void publishOpening(bool opening) => openings.add(opening);
}

ItemSummary _item(
  String pid, {
  String title = 'Track',
  String? artist = 'Artist',
  String? album = 'Album',
  int durationMs = 180000,
  String? artUrl,
}) => ItemSummary(
  pid: pid,
  mediaType: MediaType.music,
  title: title,
  durationMs: durationMs,
  artist: artist,
  album: album,
  artUrl: artUrl,
);

QueueState _queue(List<String> pids, {int index = 0}) => QueueState(
  entries: <QueueEntry>[
    for (var i = 0; i < pids.length; i++)
      QueueEntry(queueId: '$i', pid: pids[i]),
  ],
  sourceOrder: <String>[for (var i = 0; i < pids.length; i++) '$i'],
  currentIndex: index,
  shuffled: false,
  repeat: QueueRepeat.off,
  source: const QueueSource(kind: QueueSourceKind.album, label: 'Album'),
  nextQueueId: pids.length,
);

RadioStation _station() => RadioStation(
  pid: 'rs-1',
  name: 'Fixture FM',
  streamUrl: 'https://example.invalid/stream',
  createdAt: DateTime.utc(2026),
  logoUrl: 'https://example.invalid/logo.png',
);

void main() {
  late _RecordingSession session;
  late MediaSessionFeed feed;
  late List<String?> artworkAsked;

  setUp(() {
    session = _RecordingSession();
    artworkAsked = <String?>[];
    feed = MediaSessionFeed(
      session: session,
      artwork: (artUrl) async {
        artworkAsked.add(artUrl);
        return artUrl == null ? null : Uri.parse('file:///covers/cover');
      },
      stationLogoUrl: (pid) => '/api/v1/radio/stations/$pid/logo',
      standInTitle: l10nFor(const [Locale('en')]).autoQueuedItem,
    );
  });

  void update({
    RadioPlayback radio = const RadioPlayback(),
    NowPlaying now = NowPlaying.nothing,
    QueueState? queue,
    Map<String, ItemSummary> known = const <String, ItemSummary>{},
  }) => feed.update(
    radio: radio,
    now: now,
    queue: queue ?? _queue(const <String>[]),
    summaryFor: (pid) => known[pid],
  );

  test('an item is published with what an OS surface can draw', () async {
    final item = _item('tr-1', artUrl: '/api/v1/items/tr-1/art');
    update(
      now: NowPlaying(
        entry: const QueueEntry(queueId: '0', pid: 'tr-1'),
        item: item,
      ),
      queue: _queue(const <String>['tr-1']),
      known: <String, ItemSummary>{'tr-1': item},
    );

    final published = session.published.first!;
    expect(published.id, 'tr-1');
    expect(published.title, 'Track');
    expect(published.artist, 'Artist');
    expect(published.album, 'Album');
    expect(published.duration, const Duration(minutes: 3));
    expect(published.live, isFalse);
    // The cover is fetched off the critical path and published behind
    // the metadata, so the lock screen is never blank while it lands.
    expect(published.artUri, isNull);
    await Future<void>.delayed(Duration.zero);
    expect(session.last!.artUri, Uri.parse('file:///covers/cover'));
    expect(artworkAsked, <String>['/api/v1/items/tr-1/art']);
  });

  test('the queue is published whole, in play order, with its index', () {
    final items = <String, ItemSummary>{
      'tr-1': _item('tr-1', title: 'One'),
      'tr-2': _item('tr-2', title: 'Two'),
    };
    update(
      now: NowPlaying(
        entry: const QueueEntry(queueId: '1', pid: 'tr-2'),
        item: items['tr-2'],
      ),
      queue: _queue(const <String>['tr-1', 'tr-2', 'tr-3'], index: 1),
      known: items,
    );

    final (rows, index) = session.queues.single;
    expect(index, 1);
    expect(rows.map((r) => r.id), <String>['tr-1', 'tr-2', 'tr-3']);
    // A row nothing has named yet keeps its place: the OS steps to a row
    // by index, so closing the gap would skip to the wrong item.
    expect(rows.map((r) => r.title), <String>['One', 'Two', 'Queued item']);
    // Rows carry no artwork; only what is playing does.
    expect(rows.every((r) => r.artUri == null), isTrue);
  });

  test('a station is live, named by its logo, and has no queue', () {
    update(
      radio: RadioPlayback(station: _station(), nowPlaying: 'Song - Band'),
      queue: _queue(const <String>['tr-1']),
    );

    final published = session.published.first!;
    expect(published.title, 'Fixture FM');
    expect(published.artist, 'Song - Band');
    expect(published.live, isTrue);
    expect(published.duration, isNull);
    expect(artworkAsked, <String>['/api/v1/radio/stations/rs-1/logo']);
    // Nothing to step through, so the last queue published is cleared
    // rather than left offering rows a skip cannot reach.
    expect(session.queues.single.$1, isEmpty);
  });

  test('a station outranks the item whose queue is still standing', () {
    final item = _item('tr-1');
    update(
      radio: RadioPlayback(station: _station()),
      now: NowPlaying(
        entry: const QueueEntry(queueId: '0', pid: 'tr-1'),
        item: item,
      ),
      queue: _queue(const <String>['tr-1']),
      known: <String, ItemSummary>{'tr-1': item},
    );
    expect(session.published.single!.title, 'Fixture FM');
  });

  test('a station ending republishes the item underneath it', () {
    final item = _item('tr-1');
    final now = NowPlaying(
      entry: const QueueEntry(queueId: '0', pid: 'tr-1'),
      item: item,
    );
    final queue = _queue(const <String>['tr-1']);
    final known = <String, ItemSummary>{'tr-1': item};
    update(
      radio: RadioPlayback(station: _station()),
      now: now,
      queue: queue,
      known: known,
    );
    update(now: now, queue: queue, known: known);

    expect(session.published.map((p) => p?.title), <String?>[
      'Fixture FM',
      'Track',
    ]);
    expect(session.queues.last.$1.map((r) => r.id), <String>['tr-1']);
  });

  /// The feed as the app binds it, over a playback container where this
  /// client also drives a session on another endpoint.
  Future<({ProviderContainer container, _RecordingSession recorded})>
  drivingElsewhere(String pid) async {
    final container = appContainer(
      repo: FakeRepository(items: [testItem(pid)]),
      extra: [
        localeOverrideProvider.overrideWithValue(null),
        remoteSessionProvider.overrideWithBuild(
          (ref, _) => RemoteSession(
            session: PlaybackSessionInfo(
              id: 'ps-kitchen',
              endpointId: 'pe-kitchen',
              endpointName: 'Kitchen speaker',
              mine: true,
              authority: 'remote',
              playing: true,
              index: 0,
              positionMs: 0,
              positionAt: DateTime.utc(2026, 7, 25),
              rate: 1,
              queueVersion: 1,
              entries: const [],
            ),
            entries: const [],
          ),
        ),
      ],
    );
    container.read(systemLocalesProvider.notifier).locales = const [
      Locale('en'),
    ];
    final recorded = _RecordingSession();
    container.read(mediaSessionProvider).bind(recorded);
    final subscription = container.listen(mediaSessionFeedProvider, (_, _) {});
    addTearDown(subscription.close);
    await container.read(nowPlayingProvider.notifier).playPids([
      pid,
    ], source: const QueueSource(kind: QueueSourceKind.album, label: 'Album'));
    await pumpEventQueue();
    return (container: container, recorded: recorded);
  }

  test(
    'a session driven elsewhere leaves the item playing here named',
    () async {
      const pid = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';
      final h = await drivingElsewhere(pid);

      // The local item outranks the remote session, as on the deck bar:
      // it is what is coming out of this device.
      expect(h.recorded.last?.id, pid);
      expect(h.recorded.queues.last.$1.map((r) => r.id), [pid]);
      h.container.read(queueControllerProvider.notifier).clear();
      await pumpEventQueue();
    },
  );

  test('handing playback away clears what was published', () async {
    const pid = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';
    final h = await drivingElsewhere(pid);
    expect(h.recorded.last?.id, pid);

    // A handoff empties the local queue, which leaves the remote session.
    h.container.read(queueControllerProvider.notifier).clear();
    await pumpEventQueue();

    expect(h.recorded.published.last, isNull);
    expect(h.recorded.queues.last.$1, isEmpty);
  });

  test('an entry still resolving keeps the queue standing', () {
    final first = _item('tr-1', title: 'One');
    final known = <String, ItemSummary>{'tr-1': first};
    update(
      now: NowPlaying(
        entry: const QueueEntry(queueId: '0', pid: 'tr-1'),
        item: first,
      ),
      queue: _queue(const <String>['tr-1', 'tr-2']),
      known: known,
    );
    update(
      now: const NowPlaying(
        entry: QueueEntry(queueId: '1', pid: 'tr-2'),
        loading: true,
      ),
      queue: _queue(const <String>['tr-1', 'tr-2'], index: 1),
      known: known,
    );

    // Emptied and sent again, a head unit's list blanked and refilled.
    expect(session.queues, hasLength(1));
    expect(session.indexMoves, <int>[1]);
    expect(session.last!.title, 'Queued item');
  });

  test('an unchanged item is not republished', () {
    final item = _item('tr-1');
    final now = NowPlaying(
      entry: const QueueEntry(queueId: '0', pid: 'tr-1'),
      item: item,
    );
    final queue = _queue(const <String>['tr-1']);
    final known = <String, ItemSummary>{'tr-1': item};
    for (var i = 0; i < 5; i++) {
      update(now: now, queue: queue, known: known);
    }
    // The position ticks several times a second and each one reaches
    // here; MPRIS and the Windows controls emit a change signal per
    // publish, so this guard is what keeps that from being a signal
    // storm.
    expect(session.published, hasLength(1));
    expect(session.queues, hasLength(1));
  });

  test('a cover that lands after the track changed is dropped', () async {
    final first = _item('tr-1', artUrl: '/art/1');
    final second = _item('tr-2', title: 'Second', artUrl: null);
    update(
      now: NowPlaying(
        entry: const QueueEntry(queueId: '0', pid: 'tr-1'),
        item: first,
      ),
      queue: _queue(const <String>['tr-1']),
      known: <String, ItemSummary>{'tr-1': first},
    );
    update(
      now: NowPlaying(
        entry: const QueueEntry(queueId: '1', pid: 'tr-2'),
        item: second,
      ),
      queue: _queue(const <String>['tr-2']),
      known: <String, ItemSummary>{'tr-2': second},
    );
    await Future<void>.delayed(Duration.zero);

    expect(session.last!.id, 'tr-2');
    expect(session.last!.artUri, isNull);
  });
  test('a new stand-in resends the rows it named', () {
    final one = _item('tr-1', title: 'One');
    void play() => update(
      now: NowPlaying(
        entry: const QueueEntry(queueId: '0', pid: 'tr-1'),
        item: one,
      ),
      queue: _queue(const <String>['tr-1', 'tr-2']),
      known: <String, ItemSummary>{'tr-1': one},
    );
    play();

    feed.standInTitle = 'Elemento en cola';
    play();

    expect(session.queues, hasLength(2));
    expect(session.queues.last.$1.map((r) => r.title), <String>[
      'One',
      'Elemento en cola',
    ]);
  });

  test('the rows follow the app language', () async {
    const known = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';
    const unknown = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKB';
    final container = appContainer(
      repo: FakeRepository(items: [testItem(known)]),
      extra: [localeOverrideProvider.overrideWithValue(null)],
    );
    container.read(systemLocalesProvider.notifier).locales = const [
      Locale('en'),
    ];
    final recorded = _RecordingSession();
    container.read(mediaSessionProvider).bind(recorded);
    final subscription = container.listen(mediaSessionFeedProvider, (_, _) {});
    addTearDown(subscription.close);
    container.read(nowPlayingProvider.notifier);
    container.read(queueControllerProvider.notifier).playNow([
      known,
      unknown,
    ], source: const QueueSource(kind: QueueSourceKind.album, label: 'Album'));
    await pumpEventQueue();
    expect(recorded.queues.last.$1.last.title, 'Queued item');

    container.read(systemLocalesProvider.notifier).locales = const [
      Locale('es'),
    ];
    await pumpEventQueue();

    expect(recorded.queues.last.$1.last.title, 'Elemento en cola');
    container.read(queueControllerProvider.notifier).clear();
    await pumpEventQueue();
  });

  test(
    'a start that means to play is said as opening until it lands',
    () async {
      const pid = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';
      final repo = FakeRepository(items: [testItem(pid)]);
      final container = appContainer(
        repo: repo,
        extra: [localeOverrideProvider.overrideWithValue(null)],
      );
      container.read(systemLocalesProvider.notifier).locales = const [
        Locale('en'),
      ];
      final recorded = _RecordingSession();
      container.read(mediaSessionProvider).bind(recorded);
      final subscription = container.listen(
        mediaSessionFeedProvider,
        (_, _) {},
      );
      addTearDown(subscription.close);
      final gate = Completer<void>();
      repo.playInfoGate = gate;
      final starting = container.read(nowPlayingProvider.notifier).playPids(
        [pid],
        source: const QueueSource(kind: QueueSourceKind.album, label: 'Album'),
      );
      await pumpEventQueue();
      expect(recorded.openings.last, isTrue);

      repo.playInfoGate = null;
      gate.complete();
      await starting;
      await pumpEventQueue();
      expect(recorded.openings.last, isFalse);
      container.read(queueControllerProvider.notifier).clear();
      await pumpEventQueue();
    },
  );

  test('a book that ran on into its next part shows its place there', () async {
    const pid = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK01';
    final engine = FakeEngine(mediaDuration: const Duration(minutes: 1))
      ..timelinesReady = false;
    final container = appContainer(
      repo: FakeRepository()
        ..books[pid] = testBook(pid, durationMs: 180000, partCount: 3),
      engine: engine,
    );
    late final playback = container.read(nowPlayingProvider.notifier);
    // Ahead of the controller, as at a launch: it hears the crossing first.
    final handler = WaxDeckAudioHandler(
      engine: engine,
      onPlayFromMediaId: (_) async {},
      position: () => playback.liveSession?.displayPosition ?? engine.position,
      controlLabels: mediaControlLabels(l10nFor(const [Locale('en')])),
    );
    container.read(mediaSessionProvider).bind(handler);
    final feeding = container.listen(mediaSessionFeedProvider, (_, _) {});
    addTearDown(feeding.close);
    playback.play([
      testItem(pid, mediaType: MediaType.audiobook, durationMs: 180000),
    ], source: const QueueSource(kind: QueueSourceKind.book, label: 'Book'));
    await pumpEventQueue();

    engine.advance(const Duration(seconds: 40));
    await pumpEventQueue();
    engine.advance(const Duration(seconds: 25));
    await pumpEventQueue();
    expect(engine.loadedUrls, hasLength(1), reason: 'nothing was loaded');
    expect(
      handler.playbackState.value.updatePosition,
      const Duration(seconds: 65),
    );
  });

  test('a track trimmed while it plays is published at its new length, where '
      'it then stands', () async {
    const pid = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';
    final repo = FakeRepository(items: [testItem(pid)]);
    final engine = FakeEngine(mediaDuration: const Duration(seconds: 214));
    final container = appContainer(repo: repo, engine: engine);
    final playback = container.read(nowPlayingProvider.notifier);
    final handler = WaxDeckAudioHandler(
      engine: engine,
      onPlayFromMediaId: (_) async {},
      position: () => playback.liveSession?.displayPosition ?? engine.position,
      controlLabels: mediaControlLabels(l10nFor(const [Locale('en')])),
    );
    container.read(mediaSessionProvider).bind(handler);
    final feeding = container.listen(mediaSessionFeedProvider, (_, _) {});
    addTearDown(feeding.close);
    playback.play([
      testItem(pid),
    ], source: const QueueSource(kind: QueueSourceKind.single, label: ''));
    await pumpEventQueue();
    engine.advance(const Duration(seconds: 60));
    await pumpEventQueue();

    trimOnServer(repo, pid, (12000, 200000));
    await container.read(queueRecheckProvider).redraw();
    await pumpEventQueue();
    expect(handler.mediaItem.value?.duration, const Duration(seconds: 188));
    expect(
      handler.playbackState.value.updatePosition,
      const Duration(seconds: 48),
    );
  });

  test('a station stopped over a parked queue publishes nothing', () async {
    const pid = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';
    final container = appContainer(
      repo: FakeRepository(items: [testItem(pid)]),
      extra: [localeOverrideProvider.overrideWithValue(null)],
    );
    container.read(systemLocalesProvider.notifier).locales = const [
      Locale('en'),
    ];
    final recorded = _RecordingSession();
    container.read(mediaSessionProvider).bind(recorded);
    final subscription = container.listen(mediaSessionFeedProvider, (_, _) {});
    addTearDown(subscription.close);
    await container.read(nowPlayingProvider.notifier).playPids([
      pid,
    ], source: const QueueSource(kind: QueueSourceKind.album, label: 'Album'));
    await pumpEventQueue();
    expect(recorded.last?.id, pid);

    final radio = container.read(radioPlaybackProvider.notifier);
    await radio.play(_station());
    await pumpEventQueue();
    expect(recorded.last?.title, 'Fixture FM');

    await radio.stop();
    await pumpEventQueue();
    expect(recorded.published.last, isNull);
    expect(recorded.queues.last.$1, isEmpty);
    container.read(queueControllerProvider.notifier).clear();
    await pumpEventQueue();
  });
}
