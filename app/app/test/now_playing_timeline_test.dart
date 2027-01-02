import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/player/sleep_timer.dart';
import 'package:waxdeck/src/player/now_playing_slot.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_recheck.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/radio/radio_controller.dart';
import 'package:waxdeck/src/settings/client_prefs.dart';
import 'package:waxdeck/src/settings/transitions.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'transitions_host.dart';

/// The gapless-in-a-browser path: a queue minted as one stream, its
/// members crossed inside media that never stops, and every way that
/// arrangement can be interrupted.
///
/// The engine here is the same [FakeEngine] the ordinary suite drives,
/// which implements the timeline half of the port; what is under test is
/// the feeder and the controller around it, not a browser.
const _a = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKA';
const _b = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKB';
const _c = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKC';
const _episode = 'tr-01JZX5N8QW3F4V9T2B7KDEP0001';

const _trackMs = 214000;

const _album = QueueSource(
  kind: QueueSourceKind.album,
  label: 'Kind of Blue',
  pid: 'al-1',
);

/// A queue of two kinds is one somebody built: a listing plays one.
const _playlist = QueueSource(
  kind: QueueSourceKind.playlist,
  label: 'Mixed',
  pid: 'pl-1',
);

/// Records which renderings were handed back while the engine was
/// still on the stream they replaced, which is the one moment a release
/// can take a listener's slot away from the stream about to use it.
class _TimingRepository extends FakeRepository {
  _TimingRepository(this.engine, {required super.items});

  final FakeEngine engine;

  /// The pids released while the engine had not yet loaded anything
  /// other than that same rendering.
  final releasedWhileLoading = <String>[];

  /// Holds every mint until completed.
  Completer<void>? mintGate;

  /// Holds what a mint answers, worked out as it was asked for: a server that
  /// measures the queue before it renders it.
  Completer<void>? answerGate;

  @override
  Future<QueueTimeline> createQueueTimeline(
    List<String> pids, {
    double? crossfadeSeconds,
    double? gainDb,
    List<String>? formats,
  }) async {
    await mintGate?.future;
    final answer = await super.createQueueTimeline(
      pids,
      crossfadeSeconds: crossfadeSeconds,
      gainDb: gainDb,
      formats: formats,
    );
    await answerGate?.future;
    return answer;
  }

  @override
  Future<void> releaseQueueTimeline(String pid) {
    final playing = engine.loadedTimeline?.url;
    if (playing != null && playing == _urlOf(pid)) {
      releasedWhileLoading.add(pid);
    }
    return super.releaseQueueTimeline(pid);
  }

  /// The URL the fake minted for one pid, so a release can be matched
  /// against what the engine is actually playing.
  String? _urlOf(String pid) {
    final n = int.tryParse(pid.replaceFirst('tl-fake', ''));
    if (n == null) return null;
    return timelineCalls.length >= n
        ? '/media/hls/master.m3u8?tl=${timelineCalls[n - 1].pids.join('.')}'
              '&rk=${timelineCalls[n - 1].formats?.firstOrNull ?? 'aac'}'
              '&mt=test-token-$n'
        : null;
  }
}

({ProviderContainer container, _TimingRepository repo, FakeEngine engine})
_harness({
  List<ItemSummary>? items,
  Transitions transitions = kGaplessMusic,
  bool signedIn = false,
}) {
  final engine = FakeEngine(
    mediaDuration: const Duration(milliseconds: _trackMs),
  );
  final repo = _TimingRepository(
    engine,
    items: items ?? [testItem(_a), testItem(_b), testItem(_c)],
  );
  final container = appContainer(
    repo: repo,
    engine: engine,
    extra: [
      transitionsAs(transitions),
      if (signedIn) signedInAccountProvider.overrideWithValue('us-1'),
    ],
  );
  return (container: container, repo: repo, engine: engine);
}

extension on ProviderContainer {
  NowPlayingController get playback => read(nowPlayingProvider.notifier);
  QueueController get queue => read(queueControllerProvider.notifier);
  QueueState get queueState => read(queueControllerProvider);
}

/// Runs the stream forward in steps small enough to count as listening,
/// letting the engine's events land between them.
/// All of a track, but for the tick its end comes with.
final _wholeTrack = inInclusiveRange(_trackMs - 500, _trackMs);

const _busy = WaxDeckApiException(
  statusCode: 429,
  code: 'transcode-limited',
  message: 'busy',
);

/// Waits out the moment a queue edit settles before it is rendered anew.
Future<void> _settleRemint() async {
  await Future<void>.delayed(const Duration(milliseconds: 900));
  await pumpEventQueue();
}

Future<void> _play(FakeEngine engine, int ms, {int stepMs = 2000}) async {
  for (var played = 0; played < ms; played += stepMs) {
    engine.advance(Duration(milliseconds: stepMs));
    await pumpEventQueue();
  }
}

/// One member per pid at 48 kHz, carrying the rendering the server
/// chose - which is not always one the caller asked for.
QueueTimeline _mint(List<String> pids, {required String format, String? pid}) {
  const samples = _trackMs * 48000 ~/ 1000;
  var offset = 0;
  final members = <QueueTimelineMember>[];
  for (final pid in pids) {
    members.add(
      QueueTimelineMember(
        pid: pid,
        offsetSamples: offset,
        durationSamples: samples,
      ),
    );
    offset += samples;
  }
  return QueueTimeline(
    pid: pid,
    url: '/media/hls/master.m3u8?tl=${pids.join('.')}&mt=t',
    mimeType: 'application/vnd.apple.mpegurl',
    durationMs: offset * 1000 ~/ 48000,
    expiresAt: DateTime.now().toUtc().add(const Duration(minutes: 30)),
    envelopeRate: 48000,
    format: format,
    members: members,
  );
}

final _l10n = AppLocalizationsEn();

void main() {
  test(
    'a music queue is minted once and started at its first member',
    () async {
      final h = _harness();
      h.container.playback.play([
        testItem(_a),
        testItem(_b),
        testItem(_c),
      ], source: _album);
      await pumpEventQueue();

      expect(h.repo.timelineCalls, hasLength(1));
      expect(h.repo.timelineCalls.single.pids, [_a, _b, _c]);
      // What the engine says it can decode rides the mint: a rendering it
      // cannot play is silence with nothing to explain it.
      expect(h.repo.timelineCalls.single.formats, h.engine.timelineFormats);
      expect(h.engine.loadedTimeline, isNotNull);
      expect(h.engine.currentMember, 0);
      expect(h.engine.playing, isTrue);
      expect(h.container.read(nowPlayingProvider).item?.pid, _a);
    },
  );

  test('a seam adopts the next member without minting again', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    final first = h.container.read(nowPlayingProvider).session;

    await _play(h.engine, _trackMs + 4000);

    expect(h.container.read(nowPlayingProvider).item?.pid, _b);
    expect(h.engine.currentMember, 1);
    expect(h.container.queueState.currentIndex, 1);
    expect(h.repo.timelineCalls, hasLength(1), reason: 'one mint, one stream');
    expect(
      h.container.read(nowPlayingProvider).session,
      isNot(same(first)),
      reason: 'the crossing is a new session over the same stream',
    );
    // The finished track is credited with its own duration, not with
    // wherever the stream stood when the session let go.
    final report = h.repo.reportedSessions.firstWhere((s) => s.pid == _a);
    expect(report.finished, isTrue);
    expect(h.repo.playPositions[_a], 0, reason: 'back at its head');
  });

  test('a long queue crosses every seam on the one stream', () async {
    const d = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKD';
    const e = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKE';
    final items = [
      testItem(_a),
      testItem(_b),
      testItem(_c),
      testItem(d),
      testItem(e),
    ];
    final h = _harness(items: items);
    h.container.playback.play(items, source: _album);
    await pumpEventQueue();

    for (final expected in [_b, _c, d, e]) {
      await _play(h.engine, _trackMs + 4000);
      expect(h.container.read(nowPlayingProvider).item?.pid, expected);
    }

    expect(h.repo.timelineCalls.map((c) => c.pids.length).toList(), [
      5,
    ], reason: 'one mint covers the run; a mint a track is the bug');
  });

  test('a skip inside the stream seeks rather than reloading', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    final url = h.engine.loadedUrl;

    await h.container.playback.next();
    await pumpEventQueue();

    expect(h.container.read(nowPlayingProvider).item?.pid, _b);
    expect(h.engine.currentMember, 1);
    expect(h.engine.loadedUrl, url, reason: 'the same stream is still loaded');
    expect(h.repo.timelineCalls, hasLength(1));

    await h.container.playback.previous();
    await pumpEventQueue();
    expect(h.engine.currentMember, 0);
    expect(h.repo.timelineCalls, hasLength(1));
  });

  test(
    'a podcast in the queue ends the run and plays its own stream',
    () async {
      final h = _harness(
        items: [
          testItem(_a),
          testItem(_episode, mediaType: MediaType.podcast),
          testItem(_c),
        ],
      );
      h.container.playback.play([
        testItem(_a),
        testItem(_episode, mediaType: MediaType.podcast),
      ], source: _playlist);
      await pumpEventQueue();

      expect(h.repo.timelineCalls.single.pids, [_a], reason: 'the run stops');

      h.container.queue.jumpTo(1);
      await pumpEventQueue();

      expect(h.engine.loadedTimeline, isNull);
      expect(h.engine.loadedUrl, contains(_episode));
    },
  );

  test('the end of a rendered run moves the queue on, and the end of the last '
      'one ends it', () async {
    final episode = testItem(_episode, mediaType: MediaType.podcast);
    final h = _harness(items: [testItem(_a), episode, testItem(_c)]);
    h.container.playback.play([
      testItem(_a),
      episode,
      testItem(_c),
    ], source: _playlist);
    await pumpEventQueue();
    expect(h.repo.timelineCalls.single.pids, [_a]);

    await _play(h.engine, _trackMs + 2000);
    // Held back for the pause a podcast has beside it, by a timer.
    await Future<void>.delayed(const Duration(milliseconds: 1100));
    await pumpEventQueue();
    expect(h.container.queueState.currentPid, _episode);
    expect(h.engine.playing, isTrue);

    h.container.queue.jumpTo(2);
    await pumpEventQueue();
    await _play(h.engine, _trackMs + 2000);
    expect(h.container.queueState.currentPid, _c);
    expect(h.engine.playing, isFalse);
    expect(h.engine.processingState, EngineProcessingState.completed);
  });

  test('a next item no timeline can hold is asked about once', () async {
    final h = _harness(
      items: [
        testItem(_a),
        testItem(_episode, mediaType: MediaType.podcast),
      ],
    );
    h.container.playback.play([
      testItem(_a),
      testItem(_episode, mediaType: MediaType.podcast),
    ], source: _playlist);
    await pumpEventQueue();
    expect(h.repo.timelineCalls, hasLength(1));

    // The rest of the track, with the arming rule running on every
    // position tick. A podcast will not become renderable, so asking
    // again would be a render a second - which is what this pins.
    await _play(h.engine, _trackMs ~/ 2, stepMs: 1000);
    await Future<void>.delayed(const Duration(milliseconds: 900));
    await pumpEventQueue();

    expect(h.repo.timelineCalls, hasLength(1));
  });

  test('a server that renders no timelines is asked once', () async {
    final h = _harness();
    h.repo.timelineError = const WaxDeckApiException(
      code: 'feature-unavailable',
      message: 'queue timelines need the streaming engine',
      statusCode: 501,
    );
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();

    expect(h.engine.loadedTimeline, isNull);
    expect(h.engine.loadedUrl, contains(_a));
    expect(
      h.container.read(webGaplessStatusProvider),
      'feature-unavailable',
      reason: 'the setting says why it is doing nothing',
    );

    h.container.queue.jumpTo(1);
    await pumpEventQueue();
    expect(
      h.repo.timelineCalls,
      hasLength(1),
      reason: 'the answer is about the server, not the queue',
    );
  });

  test('a timeline that is lost reloads where the listener stands', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    await _play(h.engine, 10000);
    final session = h.container.read(nowPlayingProvider).session;
    final at = h.engine.position;

    final was = h.engine.loadedTimeline!.url;

    h.engine.loseTimeline();
    await pumpEventQueue();

    expect(h.repo.timelineCalls, hasLength(2), reason: 're-minted');
    expect(h.engine.loadedTimeline, isNotNull);
    expect(
      h.engine.loadedTimeline!.url,
      isNot(was),
      reason: 'a re-mint is a different stream, so this is a real reload',
    );
    expect(h.engine.currentMember, 0);
    expect(h.engine.position, at);
    expect(
      h.engine.playing,
      isTrue,
      reason:
          'a listener who was listening is listening again; the '
          'engine silences itself as part of losing the stream, so the '
          'reload cannot read the answer back off it',
    );
    expect(
      h.container.read(nowPlayingProvider).session,
      same(session),
      reason: 'the same listen session carries across the reload',
    );
  });

  test(
    'a timeline lost with nothing to re-mint falls back to the item',
    () async {
      final h = _harness();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 10000);

      // The stream is gone whichever way the re-mint goes, so a mint the
      // server turns down has to leave the listener playing something.
      h.repo.timelineError = WaxDeckApiException(
        code: 'conflict',
        message: 'no',
        statusCode: 409,
      );
      h.engine.loseTimeline();
      await pumpEventQueue();

      expect(h.engine.loadedTimeline, isNull);
      expect(
        h.engine.loadedUrl,
        contains(_a),
        reason: 'the item the listener was on, played the ordinary way',
      );
      expect(h.engine.playing, isTrue);
    },
  );

  test('a timeline lost again before it proves itself starts the item the '
      'ordinary way', () async {
    // Each loss is a re-mint, a render and a slot on the server: a stream
    // that keeps failing at once gets two and then plays the item on its
    // own, rather than minting once per loss for as long as it fails.
    final h = _harness();
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    await _play(h.engine, 10000);

    for (var i = 0; i < 3; i++) {
      h.engine.loseTimeline();
      await pumpEventQueue();
    }

    expect(h.repo.timelineCalls, hasLength(3), reason: 'two re-mints');
    expect(h.engine.loadedTimeline, isNull);
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.playing, isTrue);
  });

  test('a rendering that will not load at the start plays the item the '
      'ordinary way', () async {
    // The rendering is what failed, not the track: a skip would spend the
    // queue on a stream every member shares, and a retry would be handed
    // the same rendering back.
    final h = _harness();
    h.engine
      ..failNextLoad = true
      ..loadFault = MediaFault.transport;
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    await pumpEventQueue();

    expect(h.repo.timelineCalls, hasLength(1));
    expect(h.engine.loadedTimeline, isNull);
    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.playing, isTrue);
    expect(h.container.read(nowPlayingProvider).error, isNull);
    expect(h.container.queueState.currentPid, _a);
  });

  group('a long track in a rendering that is given up', () {
    const longMs = 40 * 60000;
    final longSet = testItem(_b, title: 'Live Set', durationMs: longMs);

    Future<void> leftAtOnce(
      ({ProviderContainer container, _TimingRepository repo, FakeEngine engine})
      h,
    ) async {
      expect(h.engine.loadedTimeline, isNull);
      expect(h.engine.playing, isTrue);
      await _play(h.engine, 4000);
      h.container.playback.play([testItem(_c)], source: _album);
      await pumpEventQueue();
    }

    test('mid-play keeps the place it had before', () async {
      final h = _harness(items: [longSet, testItem(_c)]);
      h.repo.playPositions[_b] = 600000;
      h.container.playback.play([longSet], source: _album);
      await pumpEventQueue();
      expect(h.engine.loadedTimeline, isNotNull);
      await _play(h.engine, 6000);
      // A tick or a pause writes where it stands.
      await h.engine.pause();
      await pumpEventQueue();
      await h.engine.play();
      expect(h.repo.playPositions[_b], 6000);

      h.repo.timelineError = const WaxDeckApiException(
        code: 'conflict',
        message: 'no',
        statusCode: 409,
      );
      h.engine.loseTimeline();
      await pumpEventQueue();
      await leftAtOnce(h);
      expect(h.repo.playPositions[_b], 600000);
    });

    test('as it is started again keeps the place it had before', () async {
      final h = _harness(items: [longSet, testItem(_c)]);
      h.repo.playPositions[_b] = 600000;
      h.container.playback.play([longSet], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 6000);
      await h.engine.pause();
      await pumpEventQueue();

      h.engine
        ..failNextLoad = true
        ..loadFault = MediaFault.transport;
      h.container.playback.play([longSet], source: _album);
      await pumpEventQueue();
      await pumpEventQueue();
      await leftAtOnce(h);
      expect(h.repo.playPositions[_b], 600000);
    });
  });

  test('a rendering the transcode limit refused at its first fetch says '
      'the queue plays one track at a time', () async {
    // Nothing had played, so playback did not pause: the item starts the
    // ordinary way, which is what a refusal at the mint leads to as well.
    final h = _harness(signedIn: true);
    final raised = <ShellMessage>[];
    h.container.listen(shellMessagesProvider, (_, next) {
      if (next != null) raised.add(next);
    });
    h.engine
      ..failNextLoad = true
      ..loadFault = MediaFault.transport
      ..loadRefusal = const StreamRefusal(
        status: 429,
        code: 'transcode-limited',
      );
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    await pumpEventQueue();

    expect(h.engine.loadedUrl, contains(_a));
    expect(h.engine.playing, isTrue);
    expect(
      [for (final m in raised) m.resolve(_l10n)],
      [_l10n.playerGaplessBusy],
    );
    expect(h.container.read(webGaplessStatusProvider), 'transcode-limited');
    expect(reportedOnBell(h.container), [_l10n.playerGaplessBusy]);

    // The next rendering the server makes is the end of it.
    h.container.playback.play([testItem(_b), testItem(_c)], source: _album);
    await pumpEventQueue();
    await pumpEventQueue();
    expect(h.engine.loadedTimeline, isNotNull);
    expect(reportedOnBell(h.container), isEmpty);
  });

  test('an engine that cannot play a timeline is never asked to', () async {
    final h = _harness();
    // A browser whose player library never arrived, or whose media
    // source decodes none of the formats. Answered before the mint,
    // because a mint is a render and a transcode slot.
    h.engine.timelinesReady = false;
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();

    expect(h.repo.timelineCalls, isEmpty);
    expect(h.engine.loadedTimeline, isNull);
    expect(h.engine.loadedUrl, contains(_a));
    expect(
      h.container.read(webGaplessStatusProvider),
      'gapless-unsupported',
      reason: 'the setting says why it is doing nothing',
    );

    h.container.queue.jumpTo(1);
    await pumpEventQueue();
    expect(h.repo.timelineCalls, isEmpty, reason: 'asked once, not per track');
  });

  test(
    'a rendering this browser cannot decode is refused, not played',
    () async {
      final h = _harness();
      h.engine.timelineFormats = const <String>['flac'];
      // What the server actually rendered, which is what decides: with
      // none of the caller's formats producible it falls back to its own
      // ladder, and playing that is silence with nothing to explain it.
      h.repo.timelines = (pids) =>
          _mint(pids, format: 'aac', pid: 'tl-undecodable');
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();

      expect(h.repo.timelineCalls, hasLength(1));
      expect(h.engine.loadedTimeline, isNull);
      expect(h.engine.loadedUrl, contains(_a));
      expect(h.container.read(webGaplessStatusProvider), 'gapless-format');
      // And handed straight back. The server minted it: a slot is taken
      // and a rendering is stashed listing this listener, for a stream
      // nothing here will ever fetch. What plays instead is a
      // progressive stream per track, each wanting a slot of its own, so
      // at a cap of one the next track is refused by the rendering
      // nobody is on.
      expect(h.repo.timelineReleases, hasLength(1));
    },
  );

  test(
    'a mint the transcode limit turned down is said, and then cleared',
    () async {
      final h = _harness();
      h.repo.timelineError = WaxDeckApiException(
        code: 'transcode-limited',
        message: 'busy',
        statusCode: 429,
      );
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();

      expect(h.engine.loadedTimeline, isNull);
      expect(
        h.container.read(webGaplessStatusProvider),
        'transcode-limited',
        reason: 'a choice that does nothing has to explain itself',
      );

      // The cap is about how busy the server is, not about this queue, so
      // the next mint that lands has to take the notice down again.
      h.repo.timelineError = null;
      h.container.queue.jumpTo(1);
      await pumpEventQueue();

      expect(h.engine.loadedTimeline, isNotNull);
      expect(h.container.read(webGaplessStatusProvider), isNull);
    },
  );

  group('the music setting changed', () {
    test('drops what a busy server was last said to be', () async {
      final h = _harness();
      String? said() => h.container.read(webGaplessStatusProvider);
      h.repo.timelineError = const WaxDeckApiException(
        code: 'transcode-limited',
        message: 'busy',
        statusCode: 429,
      );
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();

      // The spoken one is no news about music.
      h.container.choose(
        const Transitions(
          music: MusicTransition.gapless,
          spoken: SpokenTransition.gapless,
        ),
      );
      await pumpEventQueue();
      expect(said(), 'transcode-limited');

      h.container.choose(const Transitions());
      await pumpEventQueue();
      expect(said(), isNull);
      h.container.choose(kGaplessMusic);
      await pumpEventQueue();
      expect(said(), isNull, reason: 'nobody has asked it since');

      h.container.queue.jumpTo(1);
      await pumpEventQueue();
      expect(said(), 'transcode-limited', reason: 'still busy, and said again');
    });

    test('leaves standing what this browser cannot do', () async {
      final h = _harness();
      h.engine.timelinesReady = false;
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      h.container.choose(const Transitions());
      h.container.choose(kGaplessMusic);
      await pumpEventQueue();
      expect(h.container.read(webGaplessStatusProvider), 'gapless-unsupported');
    });
  });

  test(
    'a mint the transcode limit turned down says so once on the shell',
    () async {
      final h = _harness();
      final raised = <ShellMessage>[];
      h.container.listen(shellMessagesProvider, (_, next) {
        if (next != null) raised.add(next);
      });
      h.repo.timelineError = WaxDeckApiException(
        code: 'transcode-limited',
        message: 'busy',
        statusCode: 429,
      );
      h.container.playback.play([
        testItem(_a),
        testItem(_b),
        testItem(_c),
      ], source: _album);
      await pumpEventQueue();
      h.container.queue.jumpTo(1);
      await pumpEventQueue();

      final busy = raised.where(
        (m) => m.resolve(_l10n) == _l10n.playerGaplessBusy,
      );
      expect(busy, hasLength(1), reason: 'said as it happens, not per track');
      expect(h.engine.playing, isTrue, reason: 'the ordinary path plays on');
      h.repo.timelineError = null;
    },
  );

  test('a member the stream will not reach next is never armed', () async {
    final h = _harness();
    h.container.playback.play([
      testItem(_a),
      testItem(_b),
      testItem(_c),
    ], source: _album);
    await pumpEventQueue();
    expect(h.repo.timelineCalls, hasLength(1));

    // The middle track leaves the queue. The stream still holds it as
    // member 1, so the seam ahead is the removed track's - and arming
    // the queue's next entry, which sits at member 2, would label that
    // crossing with a track the listener will not hear for minutes.
    h.container.queue.removeAt(1);
    await pumpEventQueue();

    await _play(h.engine, _trackMs + 4000);

    final now = h.container.read(nowPlayingProvider);
    expect(now.entry?.pid, _c);
    expect(
      h.engine.loadedTimeline!.members[h.engine.currentMember].pid,
      now.entry!.pid,
      reason: 'the member playing is the entry the deck names',
    );
  });

  test(
    'a refusal met on a fetch is published and nothing falls back',
    () async {
      final h = _harness();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();

      h.engine.refuseTimeline('transcode-limited');
      await pumpEventQueue();

      expect(h.container.read(webGaplessStatusProvider), 'transcode-limited');
      expect(h.repo.timelineCalls, hasLength(1), reason: 'no re-mint helps');
      expect(h.engine.playing, isFalse);
      expect(
        h.container.read(shellMessagesProvider)?.resolve(_l10n),
        _l10n.playerGaplessPaused,
        reason: 'playback stopped, and the listener is told why',
      );
    },
  );

  test(
    'a tail append re-mints behind the stream and never reloads it',
    () async {
      final h = _harness();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      final first = h.engine.loadedTimeline!.url;

      // Appended mid-track. The stream playing is still the right audio
      // all the way to its end, and nothing was minted yet: what follows
      // this track is still a member of the timeline already loaded.
      h.container.queue.addToEnd([_c]);
      await pumpEventQueue();
      await Future<void>.delayed(const Duration(milliseconds: 900));
      await pumpEventQueue();
      expect(
        h.engine.loadedTimeline!.url,
        first,
        reason: 'no mid-track reload',
      );
      expect(h.repo.timelineCalls, hasLength(1));

      // Crossing into the last member is where the append starts to
      // matter: what comes after it is not on this timeline, so a
      // replacement is minted from where the queue stands and waits.
      await _play(h.engine, _trackMs + 4000);
      expect(h.container.read(nowPlayingProvider).item?.pid, _b);
      expect(h.engine.loadedTimeline!.url, first);
      await Future<void>.delayed(const Duration(milliseconds: 900));
      await pumpEventQueue();
      expect(h.repo.timelineCalls, hasLength(2));
      expect(h.repo.timelineCalls.last.pids, [_c]);
      expect(h.engine.loadedTimeline!.url, first, reason: 'still waiting');

      // And it takes over as this one runs out.
      final outgoing = h.container.playback.loadedTimelinePid;
      await _play(h.engine, _trackMs + 4000);
      expect(h.container.read(nowPlayingProvider).item?.pid, _c);
      expect(h.engine.loadedTimeline!.url, isNot(first));
      expect(h.repo.timelineCalls, hasLength(2));

      // The rendering nobody is on any more goes back at the swap. The
      // server counts a listener as listening until it hears otherwise,
      // so one dropped silently keeps their slot alive for the minute
      // the release exists to save - including past the stop, where the
      // release for the stream they were actually on would find this
      // one still inside the idle window.
      expect(h.repo.timelineReleases, [outgoing]);
      expect(h.container.playback.loadedTimelinePid, isNot(outgoing));
      // And it goes back after the replacement is loaded, not before.
      // A slot is per listener, and a release only reaches the gate
      // when none of this listener's renderings has been fetched inside
      // the idle minute - which a replacement minted a track ago is.
      // Letting go first puts the slot back before the new stream asks
      // for its first fragment, and on a full server that fetch is
      // refused with a code the player is told not to recover from.
      expect(
        h.repo.releasedWhileLoading,
        isEmpty,
        reason: 'a rendering was handed back before its replacement loaded',
      );
    },
  );

  test(
    'a queue still being measured plays the ordinary way meanwhile',
    () async {
      final h = _harness();
      h.repo.timelineError = const WaxDeckApiException(
        code: 'timeline-measuring',
        message: 'the server is still measuring this queue',
        statusCode: 202,
        params: {'job': 'jb-1'},
      );
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();

      expect(
        h.engine.loadedTimeline,
        isNull,
        reason: 'this track plays plainly',
      );
      expect(h.engine.loadedUrl, contains(_a));

      // Re-requesting is the poll: once measurement finishes the same
      // request answers, and the timeline is swapped in at the seam.
      h.repo.timelineError = null;
      await Future<void>.delayed(const Duration(seconds: 4));
      await pumpEventQueue();
      expect(h.repo.timelineCalls.length, greaterThan(1));
      expect(h.engine.loadedTimeline, isNull, reason: 'nobody chose anything');

      await _play(h.engine, _trackMs + 4000);
      expect(h.container.read(nowPlayingProvider).item?.pid, _b);
      expect(h.engine.loadedTimeline, isNotNull);
    },
  );

  test(
    'the standard transition leaves the ordinary per-item path alone',
    () async {
      final h = _harness(transitions: const Transitions());
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();

      expect(h.repo.timelineCalls, isEmpty);
      expect(h.engine.loadedTimeline, isNull);
      expect(h.engine.loadedUrl, contains(_a));
    },
  );

  test('a rendering fades for as long as the account says, and not at all '
      'under gapless', () async {
    final faded = _harness(
      transitions: const Transitions(
        music: MusicTransition.crossfade,
        crossfadeSeconds: 8,
      ),
    );
    faded.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    expect(faded.repo.timelineCalls.single.crossfadeSeconds, 8);

    final joined = _harness();
    joined.container.playback.play([
      testItem(_a),
      testItem(_b),
    ], source: _album);
    await pumpEventQueue();
    expect(joined.repo.timelineCalls.single.crossfadeSeconds, 0);
  });

  group('standard chosen while a rendering plays', () {
    for (final playing in [true, false]) {
      test('opens the track on its own where it stands, '
          '${playing ? 'playing' : 'paused'}', () async {
        final h = _harness();
        h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
        await pumpEventQueue();
        await _play(h.engine, 60000);
        if (!playing) await h.container.playback.transportPause();
        final session = h.container.read(nowPlayingProvider).session;

        h.container.choose(const Transitions());
        await pumpEventQueue();

        expect(h.engine.loadedTimeline, isNull);
        expect(h.engine.loadedUrl, contains('pid=$_a'));
        expect(h.engine.position, const Duration(minutes: 1));
        expect(h.engine.playing, playing);
        expect(h.repo.timelineReleases, ['tl-fake1']);
        expect(h.container.read(nowPlayingProvider).session, same(session));
        expect(h.repo.reportedSessions, isEmpty, reason: 'one listen');

        // From here it is prepared as any other's is, with its pause.
        await h.engine.play();
        await _play(h.engine, 130000);
        expect(h.engine.preloadedUrl, contains(_b));
        expect(h.engine.preloadedSeam, const Seam.pause(kStandardPause));
        expect(h.repo.timelineCalls, hasLength(1));
      });
    }

    test('that cannot be had on its own plays on in the rendering', () async {
      final h = _harness();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 60000);
      h.repo.playInfoError = const WaxDeckApiException(
        code: 'transport',
        message: 'offline',
      );
      h.container.choose(const Transitions());
      await pumpEventQueue();
      expect(h.engine.loadedTimeline, isNotNull);
      expect(h.engine.playing, isTrue);
      expect(h.repo.timelineReleases, isEmpty);

      h.repo.playInfoError = null;
      await h.container.playback.next();
      await pumpEventQueue();
      expect(h.engine.loadedTimeline, isNull);
      expect(h.engine.loadedUrl, contains('pid=$_b'));
      expect(h.repo.timelineReleases, ['tl-fake1']);
    });
  });

  for (final lost in [false, true]) {
    test(
      'standard chosen ${lost ? 'with its one request lost' : 'just before '
                'a seam'} is had from the next track on',
      () async {
        final h = _harness();
        h.container.playback.play([
          testItem(_a),
          testItem(_b),
          testItem(_c),
        ], source: _album);
        await pumpEventQueue();
        if (lost) {
          await _play(h.engine, 100000);
          h.repo.playInfoFailures.add(
            const WaxDeckApiException(code: 'transport', message: 'offline'),
          );
          h.container.choose(const Transitions());
          await pumpEventQueue();
          await _play(h.engine, _trackMs - 100000 + 1000, stepMs: 1000);
        } else {
          await _play(h.engine, _trackMs - 500, stepMs: 500);
          final gate = h.repo.playInfoGate = Completer<void>();
          h.container.choose(const Transitions());
          await pumpEventQueue();
          await _play(h.engine, 1000, stepMs: 500);
          gate.complete();
          h.repo.playInfoGate = null;
          await pumpEventQueue();
        }
        expect(h.container.queueState.currentPid, _b);
        expect(h.engine.loadedTimeline, isNull);
        expect(h.engine.loadedUrl, contains('pid=$_b'));
        expect(h.engine.playing, isTrue);
        expect(h.repo.timelineReleases, ['tl-fake1']);

        final left = const Duration(milliseconds: _trackMs) - h.engine.position;
        await _play(h.engine, left.inMilliseconds + 500, stepMs: 500);
        expect(h.container.queueState.currentPid, _b, reason: 'its second');
        expect(h.engine.silenceLeft, isNotNull);
      },
    );
  }

  group('another length chosen while a rendering plays', () {
    const faded = Transitions(music: MusicTransition.crossfade);

    ({ProviderContainer container, _TimingRepository repo, FakeEngine engine})
    playing({Transitions transitions = kGaplessMusic}) {
      final h = _harness(transitions: transitions);
      h.container.playback.play([
        testItem(_a),
        testItem(_b),
        testItem(_c),
      ], source: _album);
      return h;
    }

    for (final paused in [false, true]) {
      test('is taken up where the track stands${paused ? ', paused' : ''}, for '
          'the seam it comes to', () async {
        final h = playing();
        await pumpEventQueue();
        await _play(h.engine, 60000);
        if (paused) h.container.playback.togglePlayback();
        final outgoing = h.engine.loadedUrl;

        h.container.choose(faded);
        await _settleRemint();
        expect(h.repo.timelineCalls.map((c) => c.crossfadeSeconds), [0, 6]);
        expect(h.engine.loadedUrl, isNot(outgoing));
        expect(h.engine.loadedTimeline?.fadesInMs(1), 6000);
        expect(h.engine.currentMember, 0);
        expect(h.engine.position.inMilliseconds, closeTo(60000, 500));
        expect(h.engine.playing, !paused);
        expect(h.repo.timelineReleases, ['tl-fake1']);
        expect(h.repo.releasedWhileLoading, isEmpty);

        if (paused) h.container.playback.togglePlayback();
        await _play(h.engine, 150000);
        expect(h.container.queueState.currentPid, _b);
        expect(h.engine.loadedTimeline?.url, contains('test-token-2'));
        expect(h.repo.reportedSessions.map((l) => (l.pid, l.finished)), [
          (_a, true),
        ]);
      });
    }

    test('and changed back asks for nothing', () async {
      final h = playing();
      await pumpEventQueue();
      await _play(h.engine, 60000);
      final url = h.engine.loadedUrl;
      h.container.choose(faded);
      h.container.choose(kGaplessMusic);
      await _settleRemint();
      expect(h.repo.timelineCalls, hasLength(1));
      expect(h.engine.loadedUrl, url);
    });

    test('in a track with less left than the fade is the seam\'s after '
        'it', () async {
      final h = playing();
      await pumpEventQueue();
      await _play(h.engine, _trackMs - 6000);
      final outgoing = h.engine.loadedUrl;
      h.container.choose(faded);
      await _settleRemint();
      expect(h.engine.loadedUrl, outgoing, reason: 'into the fade itself');
      expect(h.container.queueState.currentPid, _a);

      await _play(h.engine, 8000);
      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.loadedUrl, outgoing, reason: 'the seam it was to have');
      await _settleRemint();
      expect(h.repo.timelineCalls.last.pids, [_b, _c]);
      expect(h.engine.loadedTimeline?.fadesInMs(1), 6000);
      expect(h.engine.currentMember, 0);
      expect(h.engine.position.inMilliseconds, closeTo(2000, 500));
      expect(h.engine.playing, isTrue);
    });

    test('and the next track edited in the fade being heard, waits for '
        'that too', () async {
      final h = playing(transitions: faded);
      await pumpEventQueue();
      await _play(h.engine, _trackMs - 6000);
      await _play(h.engine, 2100, stepMs: 700);
      expect(h.container.queueState.currentPid, _b);
      final outgoing = h.engine.loadedUrl;
      h.container.choose(kGaplessMusic);
      await pumpEventQueue();
      h.container.playback.enqueueAt([testItem(_a)], 2);
      await _settleRemint();
      expect(h.engine.loadedUrl, outgoing, reason: 'the last track is heard');
    });

    test('as a fade is about to begin leaves it be', () async {
      final h = playing(transitions: faded);
      await pumpEventQueue();
      await _play(h.engine, _trackMs - 6000 - 800, stepMs: 400);
      final outgoing = h.engine.loadedUrl;
      expect(h.container.queueState.currentPid, _a);
      h.container.choose(kGaplessMusic);
      await _settleRemint();
      expect(h.repo.timelineCalls, hasLength(2));
      expect(h.engine.loadedUrl, outgoing);
    });

    test('and a skip made before it is rendered leaves nothing '
        'waiting', () async {
      final h = playing();
      await pumpEventQueue();
      h.container.choose(faded);
      await pumpEventQueue();
      await h.container.playback.next();
      await _settleRemint();
      expect(
        h.repo.timelineCalls.map((c) => (c.pids.length, c.crossfadeSeconds)),
        [(3, 0), (2, 6)],
      );
      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.loadedTimeline?.fadesInMs(1), 6000);
    });

    test('with nothing to pass into interrupts nothing', () async {
      final h = _harness();
      h.container.playback.play([testItem(_a)], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 60000);
      final url = h.engine.loadedUrl;
      h.container.choose(faded);
      await _settleRemint();
      expect(h.engine.loadedUrl, url);
      expect(h.engine.playing, isTrue);
      expect(h.repo.timelineCalls, hasLength(1));
    });

    test('and a stream lost before it is rendered is replaced once', () async {
      final h = playing();
      await pumpEventQueue();
      await _play(h.engine, 60000);
      h.container.choose(faded);
      await pumpEventQueue();
      h.engine.loseTimeline();
      await _settleRemint();
      expect(h.repo.timelineCalls.map((c) => c.crossfadeSeconds), [0, 6]);
      expect(h.engine.loadedTimeline?.fadesInMs(1), 6000);
      expect(h.engine.playing, isTrue);
    });

    test('is not taken up before the fade being heard is over', () async {
      final h = playing(transitions: faded);
      await pumpEventQueue();
      await _play(h.engine, _trackMs - 6000);
      await _play(h.engine, 4900, stepMs: 700);
      expect(h.container.queueState.currentPid, _b);
      final outgoing = h.engine.loadedUrl;
      h.container.choose(kGaplessMusic);
      await _settleRemint();
      expect(h.engine.loadedUrl, outgoing, reason: 'the last track is heard');

      await _play(h.engine, 1400, stepMs: 700);
      await _settleRemint();
      await _settleRemint();
      expect(h.engine.loadedUrl, isNot(outgoing));
      expect(h.repo.timelineCalls.last.pids, [_b, _c]);
      expect(h.repo.timelineCalls.last.crossfadeSeconds, 0);
      expect(h.container.queueState.currentPid, _b);
    });

    test('and rendered only once the next track plays is of that '
        'one', () async {
      final h = playing();
      await pumpEventQueue();
      await _play(h.engine, _trackMs - 10000);
      final outgoing = h.engine.loadedUrl;
      final gate = h.repo.mintGate = Completer<void>();
      h.container.choose(faded);
      await _settleRemint();
      await _play(h.engine, 12000);
      expect(h.container.queueState.currentPid, _b);
      h.repo.mintGate = null;
      gate.complete();
      await pumpEventQueue();
      expect(h.engine.loadedUrl, outgoing, reason: 'rendered for the last one');

      await _settleRemint();
      await _settleRemint();
      expect(h.repo.timelineCalls.last.pids, [_b, _c]);
      expect(h.engine.loadedTimeline?.fadesInMs(1), 6000);
      expect(h.engine.currentMember, 0);
      expect(h.engine.playing, isTrue);
      expect(h.container.queueState.currentPid, _b);
    });

    test('and not to be loaded leaves the track on its own', () async {
      final h = playing();
      await pumpEventQueue();
      await _play(h.engine, 60000);
      h.engine
        ..failNextLoad = true
        ..loadFault = MediaFault.transport;
      h.container.choose(faded);
      await _settleRemint();
      expect(h.engine.loadedUrl, contains('/media/stream?pid=$_a'));
      expect(h.engine.position.inMilliseconds, closeTo(60000, 500));
      expect(h.engine.playing, isTrue);
      expect(h.container.queueState.currentPid, _a);
    });
  });

  for (final music in [MusicTransition.crossfade, MusicTransition.gapless]) {
    test('${music.name} chosen from Standard, with a track playing on its own, '
        'is the seam\'s it comes to', () async {
      final h = _harness(transitions: const Transitions());
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 60000);
      expect(h.engine.loadedTimeline, isNull);

      h.container.choose(Transitions(music: music));
      await _settleRemint();
      expect(h.repo.timelineCalls.single.pids, [_a, _b]);
      expect(h.engine.loadedTimeline, isNotNull);
      expect(h.engine.currentMember, 0);
      expect(h.engine.position.inMilliseconds, closeTo(60000, 500));
      expect(h.engine.playing, isTrue);

      final loads = h.engine.loadedUrls.length;
      await _play(h.engine, 156000);
      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.loadedUrls, hasLength(loads));
      expect(h.repo.timelineCalls, hasLength(1));
      expect(h.repo.reportedSessions.map((l) => (l.pid, l.finished)), [
        (_a, true),
      ]);
    });
  }

  group('a transition chosen from Standard', () {
    const faded = Transitions(music: MusicTransition.crossfade);

    Future<
      ({ProviderContainer container, _TimingRepository repo, FakeEngine engine})
    >
    playing() async {
      final h = _harness(transitions: const Transitions());
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 60000);
      return h;
    }

    test('and taken back interrupts nothing, rendered by then or '
        'not', () async {
      final h = await playing();
      final loads = h.engine.loadedUrls.length;
      h.container.choose(faded);
      await pumpEventQueue();
      h.container.choose(const Transitions());
      await _settleRemint();
      expect(h.repo.timelineCalls, isEmpty);

      final gate = h.repo.mintGate = Completer<void>();
      h.container.choose(faded);
      await _settleRemint();
      h.container.choose(const Transitions());
      await pumpEventQueue();
      gate.complete();
      await _settleRemint();
      expect(h.engine.loadedUrls, hasLength(loads));
      expect(h.engine.loadedTimeline, isNull);
      expect(h.engine.playing, isTrue);
      expect(h.repo.timelineReleases, ['tl-fake1']);
    });

    for (final (what, next) in [
      ('an episode', testEpisode(_episode, showPid: 'pc-1')),
      ('the first of the queue again', null),
      ('a track nothing can say anything of', testItem(_c)),
    ]) {
      test('with $what next is asked for once', () async {
        final h = _harness(
          items: [testItem(_a), testItem(_b), ?(next?.pid == _c ? null : next)],
          transitions: const Transitions(),
        );
        h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
        await pumpEventQueue();
        if (next == null) {
          h.container.queue.setRepeat(QueueRepeat.all);
          h.container.queue.jumpTo(1);
        } else {
          h.container.queue.insertAt([next.pid], 1);
        }
        await pumpEventQueue();
        await _play(h.engine, 60000);
        expect(h.engine.loadedTimeline, isNull);

        h.container.choose(faded);
        for (var i = 0; i < 4; i++) {
          await _settleRemint();
        }
        expect(h.repo.timelineCalls, hasLength(1));
        expect(h.repo.timelineReleases, ['tl-fake1']);
        expect(h.engine.loadedTimeline, isNull);
        expect(h.engine.playing, isTrue);
      });
    }

    test('is of the queue as it stands by then', () async {
      final h = await playing();
      final gate = h.repo.mintGate = Completer<void>();
      h.container.choose(faded);
      await _settleRemint();
      h.repo.mintGate = null;
      h.container.playback.enqueueAt([testItem(_c)], 1);
      await pumpEventQueue();
      gate.complete();
      await _settleRemint();
      expect(h.repo.timelineCalls.map((c) => c.pids), [
        [_a, _b],
        [_a, _c, _b],
      ]);
      expect(h.engine.loadedTimeline?.members, hasLength(3));
      expect(h.engine.loadedTimeline?.fadesInMs(1), 6000);
      expect(h.engine.position.inMilliseconds, closeTo(60000, 500));
    });

    test('and taken back as the rendering loads ends on its own', () async {
      final h = await playing();
      final loading = h.engine.loadGate = Completer<void>();
      h.container.choose(faded);
      await _settleRemint();
      expect(h.engine.loadedTimeline, isNotNull);
      h.container.choose(const Transitions());
      await pumpEventQueue();
      loading.complete();
      await _settleRemint();
      expect(h.engine.loadedUrl, contains('/media/stream?pid=$_a'));
      expect(h.engine.position.inMilliseconds, closeTo(60000, 500));
      expect(h.engine.playing, isTrue);
      expect(h.repo.timelineCalls, hasLength(1));
    });

    test('and chosen again as the first of it loads is taken up', () async {
      final h = await playing();
      final loading = h.engine.loadGate = Completer<void>();
      h.container.choose(faded);
      await _settleRemint();
      h.container.choose(const Transitions());
      await pumpEventQueue();
      h.container.choose(faded);
      await pumpEventQueue();
      loading.complete();
      await _settleRemint();
      expect(h.engine.loadedTimeline?.fadesInMs(1), 6000);
      expect(h.engine.playing, isTrue);
    });

    test('and taken back while the server measures asks no more', () async {
      final h = await playing();
      h.repo.timelineError = const WaxDeckApiException(
        statusCode: 202,
        code: 'timeline-measuring',
        message: 'measuring',
      );
      final gate = h.repo.mintGate = Completer<void>();
      h.container.choose(faded);
      await _settleRemint();
      h.container.choose(const Transitions());
      await pumpEventQueue();
      gate.complete();
      await pumpEventQueue();
      h.repo.timelineError = null;
      await Future<void>.delayed(const Duration(milliseconds: 3100));
      await pumpEventQueue();
      expect(h.repo.timelineCalls, hasLength(1));
    });

    test('is taken up once the server has measured the queue', () async {
      final h = await playing();
      h.repo.timelineError = const WaxDeckApiException(
        statusCode: 202,
        code: 'timeline-measuring',
        message: 'measuring',
      );
      h.container.choose(faded);
      await _settleRemint();
      h.repo.timelineError = null;
      expect(h.engine.loadedTimeline, isNull);
      await Future<void>.delayed(const Duration(milliseconds: 3100));
      await pumpEventQueue();
      expect(h.engine.loadedTimeline?.fadesInMs(1), 6000);
      expect(h.engine.position.inMilliseconds, closeTo(60000, 500));
    });
  });

  for (final (music, transitions) in [
    ('joined', kGaplessMusic),
    ('faded', const Transitions(music: MusicTransition.crossfade)),
  ]) {
    group('a track trimmed while its queue plays as one $music stream', () {
      /// Plays a minute of the queue, and trims [pid].
      Future<
        ({
          ProviderContainer container,
          _TimingRepository repo,
          FakeEngine engine,
        })
      >
      trimmed(
        String pid, {
        bool paused = false,
        WaxDeckApiException? refusal,
      }) async {
        final h = _harness(transitions: transitions);
        h.container.playback.play(h.repo.libraryItems.toList(), source: _album);
        await pumpEventQueue();
        await _play(h.engine, 60000);
        if (paused) h.container.playback.togglePlayback();
        await pumpEventQueue();
        h.repo.timelineError = refusal;
        trimOnServer(h.repo, pid, (12000, 200000));
        await h.container.read(queueRecheckProvider).redraw();
        await pumpEventQueue();
        return h;
      }

      for (final paused in [false, true]) {
        test('before where it stands runs on into the next'
            '${paused ? ' once played' : ''}', () async {
          final h = _harness(transitions: transitions);
          h.container.playback.play(
            h.repo.libraryItems.toList(),
            source: _album,
          );
          await pumpEventQueue();
          await _play(h.engine, 204000);
          expect(h.container.queueState.currentPid, _a);
          if (paused) h.container.playback.togglePlayback();
          await pumpEventQueue();
          trimOnServer(h.repo, _a, (12000, 200000));
          await h.container.read(queueRecheckProvider).redraw();
          await pumpEventQueue();
          expect(h.engine.playing, !paused);
          if (paused) {
            expect(h.container.queueState.currentPid, _a);
            h.container.playback.togglePlayback();
            await pumpEventQueue();
          }

          await _play(h.engine, 4000);
          await _settleRemint();
          expect(h.container.queueState.currentPid, _b);
          expect(h.engine.playing, isTrue);
          final now = h.container.read(nowPlayingProvider);
          expect(now.error, isNull);
          expect(now.item?.pid, _b);
          expect(
            now.session!.displayPosition,
            lessThan(const Duration(seconds: 12)),
          );
          expect(h.repo.reportedSessions.map((l) => (l.pid, l.finished)), [
            (_a, true),
          ]);
        });
      }

      for (final (which, pid) in [('next', _b), ('after the next', _c)]) {
        test(
          '$which, as a rendering it is on is made, is heard trimmed',
          () async {
            final h = _harness(transitions: transitions);
            h.repo.timelineError = const WaxDeckApiException(
              statusCode: 202,
              code: 'timeline-measuring',
              message: 'measuring',
            );
            h.container.playback.play(
              h.repo.libraryItems.toList(),
              source: _album,
            );
            await pumpEventQueue();
            expect(h.engine.loadedTimeline, isNull);
            h.repo.timelineError = null;
            final rendering = h.repo.answerGate = Completer<void>();
            await Future<void>.delayed(const Duration(milliseconds: 3100));
            await pumpEventQueue();
            expect(h.repo.timelineCalls, hasLength(2));

            trimOnServer(h.repo, pid, (12000, 200000));
            await h.container.read(queueRecheckProvider).redraw();
            await pumpEventQueue();
            h.repo.answerGate = null;
            rendering.complete();
            await _settleRemint();

            for (var turn = 0; turn < (pid == _b ? 1 : 2); turn++) {
              await _play(h.engine, _trackMs + 2000);
              await _settleRemint();
            }
            expect(h.container.queueState.currentPid, pid);
            final timeline = h.engine.loadedTimeline!;
            expect(timeline.members[h.engine.currentMember].pid, pid);
            expect(timeline.memberDurationMs(h.engine.currentMember), 188000);
          },
        );
      }

      for (final paused in [false, true]) {
        test('goes on where it stood in a stream of its new '
            'stretch${paused ? ', paused' : ''}', () async {
          final h = await trimmed(_a, paused: paused);
          expect(h.repo.timelineCalls.map((c) => c.pids), [
            [_a, _b, _c],
            [_a, _b, _c],
          ]);
          final timeline = h.engine.loadedTimeline!;
          expect(timeline.url, contains('test-token-2'));
          expect(timeline.memberDurationMs(0), 188000);
          expect(h.engine.currentMember, 0);
          expect(h.engine.position.inMilliseconds, 48000);
          expect(h.engine.playing, !paused);
          expect(h.repo.timelineReleases, ['tl-fake1']);

          if (paused) h.container.playback.togglePlayback();
          await _play(h.engine, 142000);
          expect(h.container.queueState.currentPid, _b);
          expect(h.engine.loadedTimeline?.url, timeline.url);
          expect(h.repo.reportedSessions.map((l) => (l.pid, l.finished)), [
            (_a, true),
          ]);
        });
      }

      for (final (which, pid, turns) in [
        ('next', _b, 1),
        ('after the next', _c, 2),
      ]) {
        test('and waiting $which is heard trimmed, what plays left '
            'alone', () async {
          final h = await trimmed(pid);
          final playing = h.engine.loadedUrl;
          await _settleRemint();
          expect(h.engine.loadedUrl, playing);
          expect(h.engine.position.inMilliseconds, 60000);

          await _play(h.engine, 156000);
          await _settleRemint();
          for (var turn = 1; turn < turns; turn++) {
            await _play(h.engine, _trackMs);
            await _settleRemint();
          }
          expect(h.container.queueState.currentPid, pid);
          final timeline = h.engine.loadedTimeline!;
          final member = h.engine.currentMember;
          expect(timeline.members[member].pid, pid);
          expect(timeline.memberDurationMs(member), 188000);
        });
      }

      test('plays on its own where the new stream is refused', () async {
        final h = await trimmed(_a, refusal: _busy);
        expect(h.engine.loadedTimeline, isNull);
        expect(h.engine.loadedUrl, contains('pid=$_a'));
        expect(h.engine.loadedClipStart, const Duration(seconds: 12));
        expect(h.engine.position.inMilliseconds, 48000);
        expect(h.engine.playing, isTrue);
        expect(h.repo.timelineReleases, ['tl-fake1']);
      });
    });
  }

  test('a queue put back is not taken for the one playing', () async {
    final h = _harness();
    h.container.playback.play([
      testItem(_a),
      testItem(_b),
      testItem(_c),
    ], source: _album);
    await pumpEventQueue();
    await _play(h.engine, 4000);

    // Built elsewhere, so numbered from the start like the first of this run.
    h.container.playback.restore(
      QueueState.empty.copyWith(
        entries: const [
          QueueEntry(queueId: 'q0', pid: _c),
          QueueEntry(queueId: 'q1', pid: _b),
        ],
        sourceOrder: ['q0', 'q1'],
        nextQueueId: 2,
      ),
      positionMs: 30000,
      autoplay: true,
    );
    await pumpEventQueue();
    expect(h.repo.timelineCalls.last.pids, [_c, _b]);
    expect(h.repo.timelineCalls.last.gainDb, isNull);
    final timeline = h.engine.loadedTimeline!;
    expect(timeline.members[h.engine.currentMember].pid, _c);
    expect(h.engine.position.inMilliseconds, closeTo(30000, 500));
  });

  for (final (what, back) in [
    ('changed and changed back', true),
    ('changed, with no stream of the new kind to be had', false),
  ]) {
    test('a track put next is the one heard next, the setting $what '
        'meanwhile', () async {
      final h = _harness();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 60000);
      h.container.playback.enqueueAt([testItem(_c)], 1);
      await _settleRemint();
      await _play(h.engine, 2000);
      expect(h.repo.timelineCalls.last.pids, [_c, _b]);

      if (!back) h.repo.timelineError = _busy;
      h.container.choose(const Transitions(music: MusicTransition.crossfade));
      await pumpEventQueue();
      if (back) h.container.choose(kGaplessMusic);
      await _settleRemint();

      final heard = <String?>[];
      for (var turn = 0; turn < 3; turn++) {
        await _play(h.engine, turn == 0 ? 150000 : _trackMs);
        await _settleRemint();
        heard.add(h.container.queueState.currentPid);
        final timeline = h.engine.loadedTimeline;
        expect(
          timeline == null
              ? h.engine.loadedUrl
              : timeline.members[h.engine.currentMember].pid,
          contains(heard.last!),
          reason: 'the one named is the one sounding',
        );
      }
      expect(heard, [_a, _c, _b]);
      expect(h.repo.reportedSessions.map((l) => (l.pid, l.finished)), [
        (_a, true),
        (_c, true),
      ]);
    });
  }

  test('Standard chosen as the last of a run ends goes on after it', () async {
    final episode = testEpisode(
      'ep-01JZX5N8QW3F4V9T2B7KDEP0001',
      showPid: 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01',
    );
    final h = _harness(items: [testItem(_a), episode]);
    h.container.playback.play([testItem(_a), episode], source: _album);
    await pumpEventQueue();
    await _play(h.engine, _trackMs - 2000);
    final gate = h.repo.playInfoGate = Completer<void>();
    h.container.choose(const Transitions());
    await pumpEventQueue();
    await _play(h.engine, 2000);
    gate.complete();
    h.repo.playInfoGate = null;
    await pumpEventQueue();
    expect(h.engine.loadedUrl, contains('/media/stream?pid=$_a'));
    expect(h.engine.playing, isTrue);
  });

  test('a skip after the fade was chosen is on a stream that has it', () async {
    final h = _harness();
    h.container.playback.play([
      testItem(_a),
      testItem(_b),
      testItem(_c),
    ], source: _album);
    await pumpEventQueue();
    h.container.choose(const Transitions(music: MusicTransition.crossfade));
    await _settleRemint();
    expect(h.repo.timelineCalls.last.crossfadeSeconds, 6);
    await h.container.playback.next();
    await pumpEventQueue();
    expect(h.container.queueState.currentPid, _b);
    expect(h.repo.timelineCalls.last.pids, [_b, _c]);
    expect(h.repo.timelineCalls.last.crossfadeSeconds, 6);
    expect(h.engine.loadedTimeline?.fadesInMs(1), 6000);
    expect(h.engine.currentMember, 0);
  });

  test('a track on repeat is on its own before the next could be '
      'heard', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    h.container.queue.setRepeat(QueueRepeat.one);
    await _play(h.engine, 204000);
    expect(h.engine.loadedTimeline, isNotNull);
    for (var lap = 1; lap <= 2; lap++) {
      while (h.repo.reportedSessions.length < lap) {
        await _play(h.engine, 500, stepMs: 500);
        expect(h.container.queueState.currentPid, _a);
        if (h.engine.position > const Duration(seconds: 212)) {
          expect(h.engine.loadedUrl, contains('pid=$_a'));
        }
      }
      expect(h.engine.playing, isTrue);
      expect(h.repo.reportedSessions.last.msPlayed, _wholeTrack);
    }
    expect(h.repo.playInfoAsks, 1);
  });

  for (final music in [MusicTransition.gapless, MusicTransition.crossfade]) {
    test('a stop at the end of a track rests there, ${music.name}', () async {
      final h = _harness(transitions: Transitions(music: music));
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 60000);
      h.container
          .read(sleepTimerProvider.notifier)
          .startEndOfChapter(_trackMs, pid: _a);
      await pumpEventQueue();
      await _play(h.engine, 140000);
      await _play(h.engine, 16000, stepMs: 500);
      expect(h.container.queueState.currentPid, _a);
      expect(h.engine.playing, isFalse);
      expect(h.repo.reportedSessions.single.msPlayed, _wholeTrack);

      await h.container.playback.transportPlay();
      await pumpEventQueue();
      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.playing, isTrue);
    });
  }

  test('a skip stays in the joined stream where a faded one cannot be '
      'had', () async {
    final h = _harness();
    h.container.playback.play([
      testItem(_a),
      testItem(_b),
      testItem(_c),
    ], source: _album);
    await pumpEventQueue();
    h.repo.timelineError = _busy;
    h.container.choose(const Transitions(music: MusicTransition.crossfade));
    await _settleRemint();
    await h.container.playback.next();
    await pumpEventQueue();
    expect(h.container.queueState.currentPid, _b);
    expect(h.engine.loadedTimeline?.members, hasLength(3));
    expect(h.engine.currentMember, 1);
    expect(h.engine.position, Duration.zero);
    expect(h.engine.playing, isTrue);
  });

  group('under a crossfade', () {
    const fade = Transitions(music: MusicTransition.crossfade);

    Future<
      ({ProviderContainer container, _TimingRepository repo, FakeEngine engine})
    >
    playing() async {
      final h = _harness(transitions: fade);
      h.container.playback.play([
        testItem(_a),
        testItem(_b),
        testItem(_c),
      ], source: _album);
      await pumpEventQueue();
      expect(h.repo.timelineCalls.single.pids, [_a, _b, _c]);
      return h;
    }

    test('a skip opens a stream of its own, with nothing fading out under '
        'it', () async {
      final h = await playing();
      await h.container.playback.next();
      await pumpEventQueue();
      expect(h.container.queueState.currentPid, _b);
      expect(h.repo.timelineCalls.last.pids, [_b, _c]);
      expect(h.engine.currentMember, 0);
      expect(h.engine.position, Duration.zero);
      expect(h.engine.playing, isTrue);
      expect(h.repo.timelineReleases, ['tl-fake1']);

      await h.container.playback.previous();
      await pumpEventQueue();
      expect(h.repo.timelineCalls.last.pids, [_a, _b, _c]);
      expect(h.engine.currentMember, 0);
    });

    test(
      'a track started over is cut clean of the one before it too',
      () async {
        final h = await playing();
        await _play(h.engine, _trackMs + 2000);
        expect(h.container.queueState.currentPid, _b);
        expect(h.repo.timelineCalls, hasLength(1), reason: 'crossed into');
        expect(h.engine.currentMember, 1);

        h.container.queue.setRepeat(QueueRepeat.one);
        // With no stream of its own to play out on.
        h.repo.playInfoError = _busy;
        await pumpEventQueue();
        final gate = h.repo.mintGate = Completer<void>();
        await _play(h.engine, _trackMs);
        expect(h.engine.playing, isFalse, reason: 'its stream is not there');
        gate.complete();
        h.repo.mintGate = null;
        await pumpEventQueue();
        expect(h.container.queueState.currentPid, _b);
        expect(h.repo.timelineCalls.last.pids.first, _b);
        expect(h.engine.currentMember, 0);
        expect(h.engine.position, Duration.zero);
        expect(h.engine.playing, isTrue);
      },
    );

    test('keeps the level the queue is heard at, and another queue has its '
        'own', () async {
      final h = await playing();
      // Lowered for a loud track in what is left of it.
      h.repo.timelineGain = (asked) => asked == null ? null : asked - 2;
      await h.container.playback.next();
      await pumpEventQueue();
      h.engine.loseTimeline();
      await pumpEventQueue();
      expect(h.repo.timelineCalls.map((c) => (c.pids.length, c.gainDb)), [
        (3, null),
        (2, -3),
        (2, -3),
      ]);

      h.container.playback.play([testItem(_b), testItem(_c)], source: _album);
      await pumpEventQueue();
      expect(h.repo.timelineCalls.last.gainDb, isNull);
    });

    test('the first of a stream, started over, stays in it', () async {
      final h = await playing();
      await _play(h.engine, 60000);
      await h.container.playback.previous();
      await pumpEventQueue();
      expect(h.engine.position, Duration.zero);
      expect(h.engine.playing, isTrue);
      expect(h.repo.timelineCalls, hasLength(1));
    });

    test('a skip after another length was chosen begins a stream of that '
        'length', () async {
      final h = await playing();
      h.container.choose(
        const Transitions(
          music: MusicTransition.crossfade,
          crossfadeSeconds: 2,
        ),
      );
      await _settleRemint();
      expect(h.repo.timelineCalls.last.pids, [_a, _b, _c]);
      await h.container.playback.next();
      await pumpEventQueue();
      expect(h.repo.timelineCalls.last.pids, [_b, _c]);
      expect(h.repo.timelineCalls.last.crossfadeSeconds, 2);
      expect(h.engine.currentMember, 0);
    });

    test('a stream made for the queue as it was gives way to a skip '
        'since', () async {
      final h = _harness(transitions: fade);
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      h.container.playback.enqueueAt([testItem(_c)], 1);
      final gate = h.repo.mintGate = Completer<void>();
      await _settleRemint();
      h.repo.mintGate = null;
      await h.container.playback.next();
      await pumpEventQueue();
      expect(h.container.queueState.currentPid, _c);
      expect(h.repo.timelineCalls.last.pids, [_c, _b]);
      gate.complete();
      await pumpEventQueue();
      expect(h.repo.timelineCalls.last.pids, [_a, _c, _b]);
      expect(h.repo.timelineReleases, ['tl-fake1', 'tl-fake3']);

      // It fades into the next inside its own.
      await _play(h.engine, _trackMs + 2000);
      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.loadedTimeline?.members, hasLength(2));
      expect(h.engine.currentMember, 1);
    });

    test('a skip taken back before its stream is made leaves the one '
        'playing', () async {
      final h = await playing();
      final gate = h.repo.mintGate = Completer<void>();
      unawaited(h.container.playback.next());
      await pumpEventQueue();
      h.repo.mintGate = null;
      unawaited(h.container.playback.previous());
      await pumpEventQueue();
      gate.complete();
      await pumpEventQueue();
      expect(h.container.queueState.currentPid, _a);
      expect(h.engine.loadedTimeline?.members, hasLength(3));
      expect(h.engine.currentMember, 0);
      expect(h.engine.playing, isTrue);
      expect(h.repo.timelineReleases, ['tl-fake2']);
      expect(h.repo.releasedWhileLoading, isEmpty);

      // It crosses into the next as it would have.
      await _play(h.engine, _trackMs + 2000);
      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.currentMember, 1);
    });

    test('the last one, played again from the end of the queue, begins a '
        'stream too', () async {
      final h = await playing();
      await _play(h.engine, 3 * _trackMs + 2000);
      expect(h.engine.processingState, EngineProcessingState.completed);
      expect(h.container.queueState.currentPid, _c);
      await h.container.playback.transportPlay();
      await pumpEventQueue();
      expect(h.repo.timelineCalls.last.pids, [_c]);
      expect(h.engine.currentMember, 0);
      expect(h.engine.position, lessThan(const Duration(seconds: 1)));
      expect(h.engine.playing, isTrue);
    });

    test('a track moved back to its start is heard alone, and still fades '
        'into the next', () async {
      final h = await playing();
      await _play(h.engine, _trackMs + 60000);
      expect(h.container.queueState.currentPid, _b);
      final session = h.container.read(nowPlayingProvider).session!;
      expect(await session.seek(const Duration(seconds: 1)), isTrue);
      await pumpEventQueue();
      expect(h.repo.timelineCalls.last.pids, [_b, _c]);
      expect(h.engine.currentMember, 0);
      expect(h.engine.position, const Duration(seconds: 1));
      expect(h.engine.playing, isTrue);
      expect(h.repo.timelineReleases, ['tl-fake1']);

      // There now, it is moved about in as any other.
      expect(await session.seek(Duration.zero), isTrue);
      await pumpEventQueue();
      expect(h.repo.timelineCalls, hasLength(2));
      expect(h.container.read(nowPlayingProvider).session, same(session));
      await _play(h.engine, _trackMs + 1000);
      expect(h.container.queueState.currentPid, _c);
      expect(h.engine.currentMember, 1);
      expect(h.repo.timelineCalls, hasLength(2), reason: 'crossed into');
    });

    test('and paused, it stays paused there', () async {
      final h = await playing();
      await _play(h.engine, _trackMs + 60000);
      await h.container.playback.transportPause();
      expect(
        await h.container.read(nowPlayingProvider).session!.seek(Duration.zero),
        isTrue,
      );
      await pumpEventQueue();
      expect(h.repo.timelineCalls.last.pids, [_b, _c]);
      expect(h.engine.playing, isFalse);
      expect(h.engine.position, Duration.zero);
    });

    for (final (name, later) in [('first', false), ('last', true)]) {
      test('a second skip on the heels of the first has its stream, whichever '
          'is made $name', () async {
        final h = await playing();
        final gates = [Completer<void>(), Completer<void>()];
        for (final gate in gates) {
          h.repo.mintGate = gate;
          unawaited(h.container.playback.next());
          await pumpEventQueue();
        }
        h.repo.mintGate = null;
        for (final gate in later ? gates.reversed : gates) {
          gate.complete();
          await pumpEventQueue();
        }
        expect(h.container.queueState.currentPid, _c);
        expect(h.engine.loadedTimeline?.members.map((m) => m.pid), [_c]);
        expect(h.engine.playing, isTrue);
        final playing_ = h.repo.timelineCalls.indexWhere(
          (call) => call.pids.length == 1,
        );
        expect(h.repo.timelineReleases.toSet(), {
          'tl-fake1',
          playing_ == 1 ? 'tl-fake3' : 'tl-fake2',
        });
      });
    }

    test('a stream that will not load leaves the track on its own', () async {
      final h = await playing();
      await _play(h.engine, _trackMs + 60000);
      h.engine.failNextLoad = true;
      expect(
        await h.container.read(nowPlayingProvider).session!.seek(Duration.zero),
        isTrue,
      );
      await pumpEventQueue();
      expect(h.engine.loadedTimeline, isNull);
      expect(h.engine.loadedUrl, contains('pid=$_b'));
      expect(h.engine.playing, isTrue);
      expect(h.repo.timelineReleases.toSet(), {'tl-fake1', 'tl-fake2'});
    });

    group('with nothing to fade into, it is heard to its end', () {
      /// Plays the first to a second before its end, which is seconds after
      /// the stream would have gone on.
      Future<void> nearItsEnd(
        ({
          ProviderContainer container,
          _TimingRepository repo,
          FakeEngine engine,
        })
        h,
      ) async {
        await _play(h.engine, 200000 - h.engine.position.inMilliseconds);
        while (h.engine.position < const Duration(seconds: 213)) {
          final before = h.engine.position;
          await _play(h.engine, 500, stepMs: 500);
          expect(h.engine.position, greaterThan(before), reason: 'cut short');
        }
        expect(h.container.queueState.currentPid, _a);
        expect(h.engine.playing, isTrue);
      }

      test('on repeat one, and over again', () async {
        final h = await playing();
        h.container.queue.setRepeat(QueueRepeat.one);
        await pumpEventQueue();
        for (var lap = 1; lap <= 3; lap++) {
          await nearItsEnd(h);
          await _play(h.engine, 2000, stepMs: 500);
          expect(h.engine.position, lessThan(const Duration(seconds: 3)));
          expect(h.engine.playing, isTrue);
          expect(h.repo.reportedSessions, hasLength(lap));
          expect(h.repo.reportedSessions.last.msPlayed, _wholeTrack);
        }
        expect(h.repo.playInfoAsks, 1, reason: 'each on the same stream');
      });

      test('the queue emptied behind it', () async {
        final h = await playing();
        h.container.queue
          ..removeAt(2)
          ..removeAt(1);
        await pumpEventQueue();
        await nearItsEnd(h);
        await _play(h.engine, 2000, stepMs: 500);
        expect(h.engine.processingState, EngineProcessingState.completed);
        expect(h.repo.reportedSessions.single.msPlayed, _wholeTrack);
        expect(h.repo.reportedSessions.single.finished, isTrue);
      });

      test('an episode put next', () async {
        final episode = testEpisode(
          'ep-01JZX5N8QW3F4V9T2B7KDEP0001',
          showPid: 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01',
        );
        final h = await playing();
        h.container.playback.enqueueAt([episode], 1);
        await pumpEventQueue();
        await nearItsEnd(h);
        await _play(h.engine, 2000, stepMs: 500);
        await Future<void>.delayed(const Duration(milliseconds: 1100));
        await pumpEventQueue();
        expect(h.container.queueState.currentPid, episode.pid);
        expect(h.repo.reportedSessions.single.msPlayed, _wholeTrack);
        expect(h.engine.playing, isTrue);
      });

      test('or, its own stream refused, as far as the fade, asked for '
          'once', () async {
        final h = await playing();
        h.container.queue.setRepeat(QueueRepeat.one);
        h.repo.playInfoError = _busy;
        await _play(h.engine, 200000);
        await _play(h.engine, 7500, stepMs: 100);
        expect(h.repo.playInfoAsks, 1);
        expect(h.engine.currentMember, 0);
        expect(h.engine.playing, isTrue);
      });
    });

    test('moved past the fade it stays in the stream', () async {
      final h = await playing();
      await _play(h.engine, _trackMs + 60000);
      expect(
        await h.container
            .read(nowPlayingProvider)
            .session!
            .seek(const Duration(seconds: 7)),
        isTrue,
      );
      await pumpEventQueue();
      expect(h.repo.timelineCalls, hasLength(1));
      expect(h.engine.currentMember, 1);
      expect(h.engine.position, const Duration(seconds: 7));
    });

    test('with no stream to be had, it is moved to on its own', () async {
      final h = await playing();
      await _play(h.engine, _trackMs + 60000);
      h.repo.timelineError = const WaxDeckApiException(
        statusCode: 429,
        code: 'transcode-limited',
        message: 'busy',
      );
      expect(
        await h.container.read(nowPlayingProvider).session!.seek(Duration.zero),
        isTrue,
      );
      await pumpEventQueue();
      expect(h.engine.loadedTimeline, isNull);
      expect(h.engine.loadedUrl, contains('pid=$_b'));
      expect(h.engine.playing, isTrue);
    });

    test('and one put back where it stood stays in the stream', () async {
      final h = await playing();
      await _play(h.engine, _trackMs + 60000);
      expect(h.container.queueState.currentPid, _b);
      h.engine.loseTimeline();
      await pumpEventQueue();
      expect(h.engine.playing, isTrue);
      expect(h.engine.position, greaterThan(const Duration(seconds: 30)));
    });
  });

  test('a short track in a crossfaded queue is a member like any other, faded '
      'for a third of it', () async {
    final items = [testItem(_a), testItem(_b, durationMs: 6000), testItem(_c)];
    final h = _harness(
      items: items,
      transitions: const Transitions(music: MusicTransition.crossfade),
    );
    h.container.playback.play(items, source: _album);
    await pumpEventQueue();
    expect(h.repo.timelineCalls.single.pids, [_a, _b, _c]);
    final timeline = h.engine.loadedTimeline!;
    expect(
      [for (var i = 0; i < 3; i++) timeline.fadesInMs(i)],
      [0, 2000, 2000],
    );

    while (h.container.queueState.currentPid != _c) {
      await _play(h.engine, 1000, stepMs: 1000);
      expect(h.engine.playing, isTrue);
    }
    expect(h.repo.timelineCalls, hasLength(1));
    expect(h.engine.loadedTimeline, same(timeline));
  });

  group('the queue edited under a crossfade', () {
    const fade = Transitions(music: MusicTransition.crossfade);
    const d = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKD';
    const e = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKE';
    const f = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKF';
    const g = 'tr-01JZX5N8QW3F4V9T2B7KDTRACKG';
    final episode = testEpisode(
      'ep-01JZX5N8QW3F4V9T2B7KDEP0001',
      showPid: 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01',
    );
    final first = testItem(_a, albumPid: 'al-1', trackNumber: 1);
    final second = testItem(_b, albumPid: 'al-1', trackNumber: 2);
    final other = testItem(_c);
    final short = testItem(f, durationMs: 9000); // fades for 3 s
    final skit = testItem(g, durationMs: 3000); // and for 1 s

    /// [items] playing for a minute, on the one stream they were minted as.
    Future<
      ({ProviderContainer container, _TimingRepository repo, FakeEngine engine})
    >
    playing(List<ItemSummary> items, {Transitions transitions = fade}) async {
      final h = _harness(
        items: {
          for (final item in [
            first,
            second,
            other,
            testItem(d),
            testItem(e),
            short,
            skit,
            episode,
            ...items,
          ])
            item.pid: item,
        }.values.toList(),
        transitions: transitions,
      );
      h.container.playback.play(items, source: _playlist);
      await pumpEventQueue();
      await _play(h.engine, 60000);
      expect(h.repo.timelineCalls, hasLength(1));
      return h;
    }

    /// Plays on until [pid] is heard, a tick at a time.
    Future<void> until(
      FakeEngine engine,
      ProviderContainer container,
      String pid,
    ) async {
      for (var ms = 0; ms < 2 * _trackMs; ms += 500) {
        if (container.queueState.currentPid == pid) return;
        await _play(engine, 500, stepMs: 500);
      }
      fail('$pid never came');
    }

    test('a song put into an album is heard from its head, after all of the '
        'track before it', () async {
      final h = await playing([first, second]);
      final outgoing = h.engine.loadedUrl;
      expect(h.engine.loadedTimeline?.fadesInMs(1), 0);

      h.container.playback.enqueueAt([other], 1);
      await _settleRemint();
      expect(h.repo.timelineCalls.last.pids, [_c, _b]);
      expect(h.engine.loadedUrl, outgoing, reason: 'nothing is interrupted');

      await until(h.engine, h.container, _c);
      expect(h.repo.reportedSessions.single.msPlayed, _wholeTrack);
      expect(h.engine.loadedUrl, isNot(outgoing));
      expect(h.engine.currentMember, 0);
      expect(h.engine.position, lessThan(const Duration(milliseconds: 500)));
      expect(h.engine.playing, isTrue);
      expect(h.repo.timelineCalls, hasLength(2));

      // Out of the song it fades again, inside its own stream.
      await until(h.engine, h.container, _b);
      expect(h.engine.loadedTimeline?.fadesInMs(1), 6000);
      expect(h.engine.currentMember, 1);
      expect(h.repo.timelineCalls, hasLength(2));
    });

    test('the next of the album put after a track that was to fade out joins '
        'it, from where it stands', () async {
      final h = await playing([first, other]);
      final outgoing = h.engine.loadedUrl;
      expect(h.engine.loadedTimeline?.fadesInMs(1), 6000);

      h.container.playback.enqueueAt([second], 1);
      await _settleRemint();
      expect(h.repo.timelineCalls.last.pids, [_a, _b, _c]);
      expect(
        h.engine.loadedUrl,
        isNot(outgoing),
        reason:
            'at the seam it '
            'would be too late',
      );
      expect(h.engine.loadedTimeline?.fadesInMs(1), 0);
      expect(h.engine.currentMember, 0);
      expect(h.engine.position.inMilliseconds, closeTo(60000, 500));
      expect(h.engine.playing, isTrue);
      expect(h.repo.timelineReleases, ['tl-fake1']);
      expect(h.repo.releasedWhileLoading, isEmpty);

      await until(h.engine, h.container, _b);
      expect(h.repo.reportedSessions.single.msPlayed, _wholeTrack);
      expect(h.engine.currentMember, 1);
      expect(h.repo.timelineCalls, hasLength(2));
    });

    test('a song in the place of another is faded into as that was, at the '
        'seam', () async {
      final h = await playing([first, other]);
      final outgoing = h.engine.loadedUrl;
      h.container.playback.enqueueAt([testItem(d)], 1);
      await _settleRemint();
      expect(h.repo.timelineCalls.last.pids, [_a, d, _c]);
      expect(h.engine.loadedUrl, outgoing);

      await until(h.engine, h.container, d);
      expect(h.engine.loadedUrl, isNot(outgoing));
      expect(h.engine.currentMember, 1);
      expect(h.repo.timelineCalls, hasLength(2));
    });

    test('one taken back leaves the stream to run on', () async {
      final h = await playing([first, second]);
      final timeline = h.engine.loadedTimeline;
      h.container.playback.enqueueAt([other], 1);
      await _settleRemint();
      h.container.queue.removeAt(1);
      await pumpEventQueue();
      await until(h.engine, h.container, _b);
      expect(h.engine.loadedTimeline, same(timeline));
      expect(h.engine.currentMember, 1);
    });

    for (final (at, landed) in [
      ('before it is rendered', false),
      ('while it is rendered', true),
    ]) {
      /// [edit] made and taken back, once the server is at it where [landed].
      Future<void> takenBack(
        _TimingRepository repo,
        void Function() edit,
        void Function() back,
      ) async {
        final gate = repo.mintGate = Completer<void>();
        edit();
        landed ? await _settleRemint() : await pumpEventQueue();
        back();
        await pumpEventQueue();
        gate.complete();
        repo.mintGate = null;
        await _settleRemint();
        await _settleRemint();
      }

      test('a song put next and taken back $at leaves what another edit '
          'had made', () async {
        final h = await playing([other, testItem(d), testItem(e)]);
        h.container.queue.removeAt(1);
        await _settleRemint();
        expect(h.repo.timelineCalls.last.pids, [_c, e]);
        await takenBack(
          h.repo,
          () => h.container.playback.enqueueAt([first], 1),
          () => h.container.queue.removeAt(1),
        );
        await until(h.engine, h.container, e);
        final timeline = h.engine.loadedTimeline!;
        expect(
          [for (final member in timeline.members) member.pid],
          [_c, e],
          reason: 'what fades out under it is what was heard',
        );
        expect(h.engine.currentMember, 1);
      });

      test('a song that fades otherwise put next and taken back $at '
          'interrupts nothing', () async {
        final h = await playing([other, testItem(d)]);
        final timeline = h.engine.loadedTimeline;
        await takenBack(
          h.repo,
          () => h.container.playback.enqueueAt([short], 1),
          () => h.container.queue.removeAt(1),
        );
        expect(h.engine.loadedTimeline, same(timeline));
        expect(h.repo.timelineReleases, landed ? ['tl-fake2'] : isEmpty);
        await until(h.engine, h.container, d);
        expect(h.engine.loadedTimeline, same(timeline));
        expect(h.repo.timelineCalls, hasLength(landed ? 2 : 1));
      });
    }

    test('a track moved and moved back leaves the stream for a skip to go on '
        'in', () async {
      final third = testItem(_c, albumPid: 'al-1', trackNumber: 3);
      final h = await playing([first, second, third]);
      final timeline = h.engine.loadedTimeline;
      h.container.queue.reorder(2, 1);
      await _settleRemint();
      expect(h.repo.timelineCalls.last.pids, [_c, _b]);
      h.container.queue.reorder(2, 1);
      await pumpEventQueue();
      expect(h.repo.timelineReleases, ['tl-fake2']);

      h.container.queue.jumpTo(2);
      await pumpEventQueue();
      await _settleRemint();
      expect(h.container.queueState.currentPid, _c);
      expect(h.engine.loadedTimeline, same(timeline));
      expect(h.engine.currentMember, 2);
      expect(h.repo.timelineCalls, hasLength(2));
    });

    test('a track of seconds, the one after it changed, waits for the last to '
        'fade out', () async {
      final h = await playing([other, skit, testItem(d), testItem(e)]);
      h.container.queue.removeAt(2);
      await _settleRemint();
      final outgoing = h.engine.loadedUrl;
      while (h.container.queueState.currentPid != g) {
        await _play(h.engine, 200, stepMs: 200);
      }
      expect(h.engine.position, lessThan(const Duration(milliseconds: 400)));
      await _play(h.engine, 400, stepMs: 200);
      expect(h.engine.loadedUrl, outgoing, reason: 'the last one is heard');
      await _play(h.engine, 600, stepMs: 200);
      expect(h.engine.loadedUrl, isNot(outgoing));
      expect(h.container.queueState.currentPid, g);
      expect(h.engine.position.inMilliseconds, closeTo(1200, 400));
    });

    test('an edit made while paused in a fade leaves the rest of it to be '
        'heard', () async {
      final h = await playing(
        [other, testItem(d), testItem(e)],
        transitions: const Transitions(
          music: MusicTransition.crossfade,
          crossfadeSeconds: 2,
        ),
      );
      await until(h.engine, h.container, d);
      await _play(h.engine, 1000, stepMs: 200);
      await h.container.read(nowPlayingProvider).session!.pause();
      final outgoing = h.engine.loadedUrl;
      h.container.playback.enqueueAt([skit], 2);
      for (var i = 0; i < 3; i++) {
        await _settleRemint();
      }
      expect(h.engine.loadedUrl, outgoing);

      await h.container.read(nowPlayingProvider).session!.play();
      await _play(h.engine, 1200, stepMs: 200);
      await _settleRemint();
      await _settleRemint();
      expect(h.engine.loadedUrl, isNot(outgoing));
      expect(h.engine.loadedTimeline?.fadesInMs(1), 1000);
      expect(h.container.queueState.currentPid, d);
    });

    test('a second song put next while the first is rendered is the one '
        'heard', () async {
      final h = await playing([first, second]);
      final gate = h.repo.mintGate = Completer<void>();
      h.container.playback.enqueueAt([other], 1);
      await _settleRemint();
      h.repo.mintGate = null;
      h.container.playback.enqueueAt([testItem(d)], 1);
      await _settleRemint();
      gate.complete();
      await pumpEventQueue();
      await _settleRemint();
      expect(h.repo.timelineCalls.map((c) => c.pids).skip(1), [
        [_c, _b],
        [d, _c, _b],
      ]);
      await until(h.engine, h.container, d);
      expect(h.engine.currentMember, 0);
      expect(h.engine.loadedTimeline?.members, hasLength(3));
      expect(h.repo.reportedSessions.single.msPlayed, _wholeTrack);
      expect(h.repo.timelineCalls, hasLength(3));
    });

    test('a song in the place of the episode a run ended at begins the next '
        'run', () async {
      final h = await playing([first, episode]);
      expect(h.repo.timelineCalls.single.pids, [_a]);
      final outgoing = h.engine.loadedUrl;
      h.container.playback.enqueueAt([other], 1);
      await _settleRemint();
      expect(h.repo.timelineCalls.last.pids, [_c]);
      expect(h.engine.loadedUrl, outgoing);
      await until(h.engine, h.container, _c);
      expect(h.repo.reportedSessions.single.msPlayed, _wholeTrack);
      expect(h.engine.currentMember, 0);
      expect(h.engine.playing, isTrue);
      expect(h.repo.timelineCalls, hasLength(2), reason: 'it was waiting');
    });

    test('an episode put into an album is heard after all of the track before '
        'it', () async {
      final h = await playing([first, second]);
      h.container.playback.enqueueAt([episode], 1);
      await _settleRemint();
      final gate = h.repo.playInfoGate = Completer<void>();
      await until(h.engine, h.container, episode.pid);
      // The stream ran on into the track the queue has later, which is not to
      // sound while the episode is asked for.
      expect(h.engine.currentMember, 1);
      expect(h.engine.playing, isFalse);
      gate.complete();
      await pumpEventQueue();
      expect(h.engine.playing, isTrue);
      expect(h.repo.timelineCalls, hasLength(1));
      expect(h.repo.reportedSessions.single.msPlayed, _wholeTrack);
      expect(h.engine.loadedUrl, contains(episode.pid));
    });

    test('a skip to the next track of the album stays in the stream', () async {
      final h = await playing([first, second, other]);
      await h.container.playback.next();
      await pumpEventQueue();
      expect(h.container.queueState.currentPid, _b);
      expect(h.engine.currentMember, 1);
      expect(h.repo.timelineCalls, hasLength(1));
    });

    test('another length chosen while an album plays interrupts nothing, '
        'since it fades nowhere', () async {
      final h = await playing([first, second]);
      final timeline = h.engine.loadedTimeline;
      h.container.choose(
        const Transitions(
          music: MusicTransition.crossfade,
          crossfadeSeconds: 12,
        ),
      );
      await _settleRemint();
      await until(h.engine, h.container, _b);
      await _settleRemint();
      expect(h.engine.loadedTimeline, same(timeline));
      expect(h.repo.timelineCalls.map((c) => c.crossfadeSeconds), [6, 12]);
      expect(h.repo.timelineReleases, ['tl-fake2']);
    });
  });

  test('another length the server could not render yet is asked for again at '
      'the next track', () async {
    final h = _harness();
    h.container.playback.play([
      testItem(_a),
      testItem(_b),
      testItem(_c),
    ], source: _album);
    await pumpEventQueue();
    await _play(h.engine, 60000);

    h.repo.timelineError = const WaxDeckApiException(
      code: 'transport',
      message: 'offline',
    );
    h.container.choose(const Transitions(music: MusicTransition.crossfade));
    await Future<void>.delayed(const Duration(milliseconds: 900));
    await pumpEventQueue();
    h.repo.timelineError = null;

    await _play(h.engine, 156000);
    expect(h.container.queueState.currentPid, _b);
    await Future<void>.delayed(const Duration(milliseconds: 900));
    await pumpEventQueue();
    expect(h.repo.timelineCalls.map((c) => c.crossfadeSeconds), [0, 6, 6]);

    await _play(h.engine, _trackMs);
    expect(h.container.queueState.currentPid, _c);
    expect(h.engine.loadedTimeline?.url, contains('test-token-3'));
  });

  test('the spoken setting changed leaves a replacement waiting', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a)], source: _album);
    await pumpEventQueue();
    h.container.playback.enqueue([testItem(_b)]);
    await Future<void>.delayed(const Duration(milliseconds: 900));
    await pumpEventQueue();
    expect(h.repo.timelineCalls, hasLength(2));
    h.container.choose(
      const Transitions(
        music: MusicTransition.gapless,
        spoken: SpokenTransition.gapless,
      ),
    );
    await Future<void>.delayed(const Duration(milliseconds: 900));
    await pumpEventQueue();
    expect(h.repo.timelineCalls, hasLength(2));
    expect(h.repo.timelineCalls.last.pids, [_b]);
    expect(h.repo.timelineReleases, isEmpty);
  });

  test('gapless chosen while a track plays on its own keeps what follows for '
      'the rendering', () async {
    final h = _harness(transitions: const Transitions());
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    h.engine.advance(const Duration(seconds: 190));
    await pumpEventQueue();
    expect(h.engine.preloadedUrl, contains(_b));

    h.container.choose(kGaplessMusic);
    await pumpEventQueue();
    expect(h.engine.preloadedUrl, isNull);
    expect(h.repo.timelineCalls, isEmpty);

    await _play(h.engine, 26000);
    expect(h.container.queueState.currentPid, _b);
    expect(h.engine.loadedTimeline, isNotNull);
    expect(h.engine.playing, isTrue);
  });

  test('a lap of repeat one does not leak the track after it, where it '
      'cannot be had on its own', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    h.container.queue.setRepeat(QueueRepeat.one);
    h.repo.playInfoError = _busy;
    await pumpEventQueue();

    // Past the seam, which is the whole point: a timeline holds the
    // next track too, so an item ending is a position passing a number
    // and the stream runs straight on into music the listener did not
    // ask for.
    await _play(h.engine, _trackMs + 4000);

    expect(
      h.engine.timelineSeeks,
      contains(0),
      reason: 'the stream is put back on the repeating member',
    );
    expect(h.container.queueState.currentIndex, 0);
    expect(h.engine.currentMember, 0);
    expect(
      h.container.read(nowPlayingProvider).entry?.pid,
      _a,
      reason: 'still the track on repeat',
    );
  });

  test('a paused restore loads the member without playing it', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    await h.container.playback.goingAway();

    final resumed = _harness();
    resumed.container.playback.restore(
      QueueState(
        entries: const [
          QueueEntry(queueId: 'q1', pid: _a),
          QueueEntry(queueId: 'q2', pid: _b),
        ],
        sourceOrder: const ['q1', 'q2'],
        currentIndex: 1,
        shuffled: false,
        repeat: QueueRepeat.off,
        source: _album,
        nextQueueId: 3,
      ),
    );
    await pumpEventQueue();

    expect(resumed.engine.loadedTimeline, isNotNull);
    // Minted from where the queue stands rather than from its head: the
    // run starts at the entry being played, so the restored entry is
    // this timeline's first member.
    expect(resumed.repo.timelineCalls.single.pids, [_b]);
    expect(resumed.engine.currentMember, 0);
    expect(resumed.engine.playing, isFalse);
  });

  test('stopping hands the rendering back', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    expect(h.container.playback.loadedTimelinePid, isNotNull);
    final held = h.container.playback.loadedTimelinePid;
    expect(h.repo.timelineReleases, isEmpty);

    await h.container.playback.goingAway();
    await pumpEventQueue();

    // The slot goes back at the stop rather than a minute later, and
    // once: a rendering released twice is a second request for nothing.
    expect(h.repo.timelineReleases, [held]);
    expect(h.container.playback.loadedTimelinePid, isNull);
  });

  group('a station tuned while a lost timeline is re-minted', () {
    final station = RadioStation(
      pid: 'ra-1',
      name: 'Coastal FM',
      streamUrl: 'https://radio.example/stream',
      createdAt: DateTime.utc(2026, 7, 1),
    );

    /// A timeline playing, lost, and its re-mint held open.
    Future<
      ({
        ProviderContainer container,
        _TimingRepository repo,
        FakeEngine engine,
        Completer<void> mint,
      })
    >
    lostMidMint() async {
      final h = _harness();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      await _play(h.engine, 10000);
      expect(h.engine.loadedTimeline, isNotNull);
      final mint = h.repo.mintGate = Completer<void>();
      h.engine.loseTimeline();
      await pumpEventQueue();
      return (
        container: h.container,
        repo: h.repo,
        engine: h.engine,
        mint: mint,
      );
    }

    test('keeps the engine for the station', () async {
      final h = await lostMidMint();
      final radio = h.container.read(radioPlaybackProvider.notifier);
      await radio.play(station);
      await pumpEventQueue();

      h.mint.complete();
      await pumpEventQueue();

      expect(h.container.read(radioPlaybackProvider).station, isNotNull);
      expect(h.engine.loadedTimeline, isNull);
      expect(h.engine.loadedUrl, contains('/media/radio/'));
      // Neither rendering is anybody's now, so both slots go back.
      expect(
        h.repo.timelineReleases,
        containsAll(<String>['tl-fake1', 'tl-fake2']),
      );
      expect(h.container.playback.loadedTimelinePid, isNull);
      await radio.stop();
    });

    test(
      'and a still-measuring answer after it asks for nothing more',
      () async {
        final h = await lostMidMint();
        final radio = h.container.read(radioPlaybackProvider.notifier);
        await radio.play(station);
        await pumpEventQueue();

        h.repo.timelineError = const WaxDeckApiException(
          code: 'timeline-measuring',
          message: 'the server is still measuring this queue',
          statusCode: 202,
        );
        h.mint.complete();
        await pumpEventQueue();
        h.repo.timelineError = null;
        final asked = h.repo.timelineCalls.length;

        // Past the measuring poll's delay: a re-mint now would hold a
        // transcode slot for a queue the station has taken.
        await Future<void>.delayed(const Duration(seconds: 4));
        await pumpEventQueue();

        expect(h.repo.timelineCalls, hasLength(asked));
        expect(h.container.playback.heldTimelinePids, isEmpty);
        await radio.stop();
      },
    );

    test('and a transcode-limit answer after it says nothing', () async {
      final h = await lostMidMint();
      final raised = <ShellMessage>[];
      h.container.listen(shellMessagesProvider, (_, next) {
        if (next != null) raised.add(next);
      });
      final radio = h.container.read(radioPlaybackProvider.notifier);
      await radio.play(station);
      await pumpEventQueue();

      h.repo.timelineError = const WaxDeckApiException(
        code: 'transcode-limited',
        message: 'busy',
        statusCode: 429,
      );
      h.mint.complete();
      await pumpEventQueue();
      h.repo.timelineError = null;

      // The queue it asked about is the station's now: its limit is not
      // news for the listener.
      expect([
        for (final m in raised) m.resolve(_l10n),
      ], isNot(contains(_l10n.playerGaplessBusy)));
      expect(h.container.read(webGaplessStatusProvider), isNull);
      await radio.stop();
    });

    for (final mintFails in <bool>[true, false]) {
      test('and stopped, leaves the park standing whether the mint '
          '${mintFails ? 'fails' : 'lands'}', () async {
        final h = await lostMidMint();
        final radio = h.container.read(radioPlaybackProvider.notifier);
        await radio.play(station);
        await pumpEventQueue();
        await radio.stop();
        await pumpEventQueue();
        expect(h.container.read(nowPlayingSlotProvider), isA<ParkedSlot>());
        final loads = h.engine.loadedUrls.length;

        if (mintFails) h.repo.timelineError = StateError('transport');
        h.mint.complete();
        await pumpEventQueue();

        expect(h.container.read(nowPlayingSlotProvider), isA<ParkedSlot>());
        expect(h.engine.loadedUrls, hasLength(loads));
        expect(h.engine.loadedTimeline, isNull);
        expect(h.engine.playing, isFalse);
      });
    }
  });

  group("a start's own mint answering after", () {
    final station = RadioStation(
      pid: 'ra-1',
      name: 'Coastal FM',
      streamUrl: 'https://radio.example/stream',
      createdAt: DateTime.utc(2026, 7, 1),
    );

    /// A music start whose mint is held until [supersede] has run.
    Future<_TimingRepository> mintLandsAfter(
      Future<void> Function(ProviderContainer container) supersede,
    ) async {
      final h = _harness();
      final mint = h.repo.mintGate = Completer<void>();
      h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
      await pumpEventQueue();
      expect(h.engine.loadedTimeline, isNull);

      await supersede(h.container);
      await pumpEventQueue();
      mint.complete();
      await pumpEventQueue();

      expect(h.container.playback.loadedTimelinePid, isNull);
      expect(h.container.playback.heldTimelinePids, isEmpty);
      return h.repo;
    }

    test('a station tuned is handed back, not kept', () async {
      late RadioPlaybackController radio;
      final repo = await mintLandsAfter((container) {
        radio = container.read(radioPlaybackProvider.notifier);
        return radio.play(station);
      });
      expect(repo.timelineReleases, ['tl-fake1']);
      await radio.stop();
    });

    test('the queue went away is handed back, not kept', () async {
      final repo = await mintLandsAfter(
        (container) => container.playback.goingAway(),
      );
      expect(repo.timelineReleases, ['tl-fake1']);
    });
  });

  test('a lost rendering is released only when the re-mint differs', () async {
    final h = _harness();
    h.container.playback.play([testItem(_a), testItem(_b)], source: _album);
    await pumpEventQueue();
    final was = h.container.playback.loadedTimelinePid;

    h.engine.loseTimeline();
    await pumpEventQueue();

    expect(h.repo.timelineCalls, hasLength(2));
    expect(h.repo.timelineReleases, [was]);
    expect(h.container.playback.loadedTimelinePid, isNot(was));

    // A server that answers the same rendering back is not released:
    // that would hand back the slot the new stream is about to fetch on.
    final again = h.container.playback.loadedTimelinePid;
    h.repo.timelines = (pids) => _mint(pids, format: 'aac', pid: again);
    h.engine.loseTimeline();
    await pumpEventQueue();
    expect(h.repo.timelineReleases, [was]);
    expect(again, isNotNull);
  });
}
