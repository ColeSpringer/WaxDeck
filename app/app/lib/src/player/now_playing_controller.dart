import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart'
    show DownloadManagerPort, DownloadProgress, LocalPlayback;
import 'package:waxdeck_player/waxdeck_player.dart';

import '../connect/connect_controller.dart';
import '../connect/connect_providers.dart';
import '../connectivity/connectivity_port.dart';
import '../l10n/explain_error.dart';
import '../notifications/notifications_controller.dart';
import '../podcasts/podcasts_controller.dart' show showPlaySubject;
import '../providers.dart';
import '../settings/client_prefs.dart';
import '../settings/transitions.dart';
import '../queue/queue_controller.dart';
import '../queue/queue_persistence.dart' show mediaTypeOfPid;
import '../queue/queue_recheck.dart' show playingGoneSubject;
import '../queue/queue_state.dart';
import '../radio/radio_controller.dart';
import '../shell/lifecycle_banners.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import '../sync/sync_providers.dart';
import 'listen_outbox.dart';
import 'playback_session.dart';
import 'seam_policy.dart';
import 'session_registry.dart';
import 'timeline_feeder.dart';
import 'sleep_timer.dart';
import 'stream_quality.dart';
import 'waveform.dart';

// The controller's sections live in the parts, as mixins over
// _NowPlayingCore, which holds the state: an extension cannot use a
// notifier's protected ref and state. A mixin reaches a member of one
// applied after it through an abstract declaration in the core.
part 'now_playing/now_playing_park.dart';
part 'now_playing/now_playing_transport.dart';
part 'now_playing/now_playing_failure.dart';
part 'now_playing/now_playing_preload.dart';
part 'now_playing/now_playing_install.dart';
part 'now_playing/now_playing_queue.dart';

/// What the engine holds behind the playing item: the queue's next entry, or
/// the next part of the book playing.
class _Armed {
  const _Armed(
    this.entry,
    this.item, {
    required this.at,
    this.seam,
    this.info,
    this.copy,
    this.session,
  }) : part = false;

  /// The next part of [entry], the book playing, whose session holds it.
  const _Armed.part(this.entry, this.item, {required this.at})
    : part = true,
      seam = null,
      info = null,
      copy = null,
      session = null;

  final QueueEntry entry;
  final ItemSummary item;
  final bool part;

  /// When it was prepared ([kPreparedKeeps]).
  final DateTime at;

  /// How the engine passes into it. Null for a member of the rendered queue,
  /// whose seams the server made, and for a part.
  final Seam? seam;

  /// What a track plays from: the stream [info] was minted from, or a device
  /// [copy].
  final PlayInfo? info;
  final LocalPlayback? copy;

  /// The session a spoken item prepared itself with, which takes over at the
  /// crossing and is let go of when it is dropped.
  final PlaybackSession? session;
}

/// How close to the end of the playing item the next one is prepared, and to
/// the end of a book's part the next part.
///
/// Long enough for the platform to have the next source ready before the
/// crossing, short enough that the stream URL the preload mints (a
/// fifteen minute media token, server side) cannot expire while the
/// current item plays out. Arming at the start of a long track would do
/// exactly that.
const Duration kPreloadLead = Duration(seconds: 30);

/// How long what was prepared stays what should follow. Reached only by a
/// pause: meanwhile the place it was prepared at can have moved on another
/// device, and its stream's token lapsed.
const Duration kPreparedKeeps = Duration(minutes: 2);

/// How long after a next item could not be prepared it is asked for again,
/// where the server or the network may answer yet.
const Duration kPrepareAgain = Duration(seconds: 5);

/// What a session leaves for the next one of its item: the entry it
/// played, the earlier place to hand on and where it stood, read as it let
/// go. The session itself says whether a mark holds its places, which one
/// made or undone since still changes.
typedef _LetGo = ({
  QueueEntry entry,
  PlaybackSession session,
  int? placeMs,
  int? atMs,
});

/// How a session lets go of the engine.
enum _Farewell {
  /// The item keeps its place (the queue emptied, the container going, a
  /// start that failed, the same item starting again): checkpoint where it
  /// stands, or where it ended, and stop the media.
  stop,

  /// Another entry takes its place: checkpoint what the item is left with
  /// ([PlaybackSession.placeIfLeft]), which for a track is its head, and
  /// stop the media.
  leave,

  /// The engine walked out of this item into the one prepared behind it:
  /// finalize as ended, not at the engine's position, and leave the stream
  /// running.
  boundary,

  /// Something else is taking the engine and will drive it directly
  /// (live radio): checkpoint where it stands, leave the media alone.
  handOver,
}

/// What the app is playing: the queue entry, the item behind it, and the
/// live session driving it.
class NowPlaying {
  const NowPlaying({
    this.entry,
    this.item,
    this.session,
    this.error,
    this.loading = false,
  });

  static const NowPlaying nothing = NowPlaying();

  /// The queue entry being played, or null when nothing is: an empty
  /// queue, or one a station holds back ([parkedEntryProvider]).
  final QueueEntry? entry;

  /// The item that entry names, once it has been resolved.
  final ItemSummary? item;

  /// The session driving playback, once it has started.
  final PlaybackSession? session;

  /// Why the entry could not start, when it could not.
  final Object? error;

  /// A start is under way: the entry is what plays next, not a stopped
  /// one, and [session] lands when it loads.
  final bool loading;

  /// What the entry is, before its item resolves too: a pid says.
  MediaType? get kind =>
      item?.mediaType ??
      switch (entry) {
        final entry? => mediaTypeOfPid(entry.pid),
        null => null,
      };
}

/// [NowPlayingController]'s state, and the members its mixins share.
abstract class _NowPlayingCore extends Notifier<NowPlaying> {
  // Read once and held: these are fixed for the container's life, and
  // this controller lets go of a session from its own disposal, where
  // reading a provider is not allowed.
  late final AudioEnginePort _engine;
  late final ConnectEndpointController _connect;
  late final CurrentSessionRegistry _registry;

  PlaybackSession? _session;

  /// The entry [_session] was installed for, where [_sessionEntryId] is
  /// already the one starting.
  QueueEntry? _liveEntry;

  /// The session let go with its item keeping its place, for the start that
  /// takes the item up again (a retry, a park given back). Null once one
  /// did, another item starts or the queue empties.
  _LetGo? _letGo;
  String? _sessionEntryId;

  /// Whether a session for [_sessionEntryId] has loaded since it became
  /// the entry: what a station takes from it then is displaced from
  /// playback, where one that never loaded parks fresh.
  bool _sessionEntryLoaded = false;

  /// Whether the latest start of [_sessionEntryId] meant to resume its
  /// checkpoint (a launch's queue, a queue standing when playback was
  /// built, a park taken back) rather than begin it: one a station holds
  /// back before it loaded still comes back to that place.
  bool _entryUseSaved = false;

  /// Armed across one synchronous queue call whose new current entry is
  /// parked fresh rather than started: by [NowPlayingController.dropCurrent]
  /// while parked, so what lands in the dropped one's place takes over the
  /// park, and by an add while a station plays, so an empty queue's new
  /// entry waits for it.
  bool _parkLanding = false;

  /// The start in flight, so a caller that has to answer for one can
  /// wait on it.
  Future<void>? _inFlight;

  StreamSubscription<void>? _boundarySub;
  StreamSubscription<void>? _lostSub;
  StreamSubscription<String>? _refusedSub;

  /// Keeps the queue rendered as one stream where a browser needs that
  /// to cross a boundary at all. Inert everywhere else: the flag is off
  /// and the engine plays no timelines.
  late final TimelineFeeder _feeder;

  /// The gapless rendering loaded right now, for a client that has to
  /// release it from outside this controller. Read off the notifier
  /// rather than published on [NowPlaying]: a rendering swaps at seams
  /// the listener is not told about, and every surface reading the
  /// state would rebuild for a fact none of them show.
  String? get loadedTimelinePid => _feeder.loadedPid;

  /// Every gapless rendering this session is holding, for the exit
  /// path: a queue edit mints a replacement beside the one playing, and
  /// the server counts the listener as being on both.
  List<String> get heldTimelinePids => _feeder.heldPids;
  StreamSubscription<SessionEnd>? _completedSub;
  StreamSubscription<Object>? _failedSub;
  StreamSubscription<Object>? _moveFailedSub;
  StreamSubscription<void>? _loadedSub;
  StreamSubscription<void>? _settingsSub;
  StreamSubscription<void>? _seekedSub;
  StreamSubscription<Duration>? _positionFeed;
  StreamSubscription<void>? _stopReachedSub;
  ProviderSubscription<int?>? _chapterEnd;

  /// Item summaries the callers already had in hand, so a queue built
  /// from a list on screen does not re-fetch what it just showed.
  final Map<String, ItemSummary> _known = {};

  /// Unplayable items skipped since the last item that loaded. Also
  /// what turns a stack of per-track messages into one line: the second
  /// and later skips in a run replace the first message rather than
  /// piling on top of it.
  int _skipRun = 0;

  /// Whether the library has none of the run's items any more, which words it
  /// otherwise than files that will not play.
  bool _runGone = false;

  /// The files the run's message is about, and the titles it names.
  final _skippedPids = <String>{};
  final _skippedTitles = <String, String>{};

  /// The entry standing on a file that will not play, for want of
  /// anything to skip to, and whether its start meant to play: it moves on
  /// as soon as the queue has another entry (a mix the continuation
  /// appends), landing the way the start would have.
  ({String entryId, bool play, bool gone})? _unplayable;

  /// What the engine was handed to play next; null when nothing is
  /// prepared. Let go of through [_forgetPreload].
  _Armed? _preload;

  /// The session preparing itself to be [_preload], and what tells the arm
  /// waiting for it that it was let go ([_dropPreparing]).
  ({String queueId, PlaybackSession session, Completer<bool> dropped})?
  _preparing;

  /// Bumped by [_forgetPreload]: an arm under way finds out that what it was
  /// for is gone.
  int _preloadEpoch = 0;

  /// The item that just ended and the silence owed after it, across the one
  /// queue call that can consume it: the start it lands on waits it out.
  /// [_rest] is the last one made, for the container's going.
  ({SeamBreak rest, ItemSummary after})? _pendingRest;
  SeamBreak? _rest;

  /// Set between a crossing and the queue catching up with it, so the
  /// entry change that follows adopts the playing media instead of
  /// loading over it.
  _Armed? _adopting;

  /// The token of the start that is still running, when one is. A start
  /// occupies the state with an entry and no session for as long as it
  /// takes to resolve and load, and that window is indistinguishable
  /// from the one an engine hand-over leaves behind unless it is
  /// recorded.
  int? _starting;

  bool _arming = false;

  /// Set when the queue moves while an arm is in flight, so the arm runs
  /// again against what the queue says now.
  bool _armAgain = false;

  /// The next entry that turned out not to be one to prepare. The answer
  /// does not change while it stays next, and the last thirty
  /// seconds of a track are hundreds of position ticks: without this,
  /// every one of them re-asks the server for a play state and mints a
  /// stream token for an item that will never be prepared.
  String? _refusedNext;

  /// The next entry that failed to be prepared (null for nothing next), and
  /// when it is worth asking for again: those hundreds of ticks once more, on
  /// a phone out of reach.
  ({String? queueId, DateTime until})? _failedNext;

  /// The next entry the download store holds no copy of, looked up once
  /// while it stays next, as [_refusedNext] is asked once, and again once
  /// its download completes.
  String? _uncopiedNext;

  /// The download of the next entry ([_watchedNext]), watched once it is
  /// armed from its copy or found without one: a removal or a refresh
  /// before the crossing re-arms the copy, and a download completing arms
  /// an entry that had none.
  StreamSubscription<DownloadProgress>? _downloadWatch;
  String? _watchedNext;

  /// The armed record that is no longer what it was made of (its download
  /// went, its show's settings changed), for the next reconcile to drop and
  /// arm again.
  _Armed? _spoiled;

  /// Whether a seek has landed since the last reconcile.
  bool _sought = false;
  int _startToken = 0;
  int? _pendingPositionMs;
  bool _pendingPaused = false;

  /// Whether the start in flight lands playing, while one is: a press
  /// made from outside meanwhile (a lock screen, the sleep countdown, a
  /// routed command) changes it. Null with no start in flight.
  bool? _startPlays;

  /// The start in flight has installed its session, which folds a press
  /// into its own load from then on.
  bool _startInstalled = false;

  /// A seek made from outside before the start in flight installed its
  /// session, and who is waiting to hear whether it landed: the target is
  /// the incoming item's, and the session still live is the one it
  /// replaces.
  Duration? _startSeek;
  Completer<bool>? _startSeekLanded;

  /// Armed by [NowPlayingController.restore], and by a play that carries a
  /// longer track on, across the one synchronous call that can consume it,
  /// so the start the queue's own notification lands on knows it is putting
  /// a listen back rather than beginning one.
  /// Every other caller says so with [_start]'s parameter; these cannot,
  /// because the start they mean happens inside the queue's own call.
  bool _pendingUseSaved = false;

  /// Where the entry being played was asked to start, so a retry asks
  /// for the same thing rather than falling back to the checkpoint.
  int? _entryPositionMs;

  /// The failed start standing on the pane was meant to play and failed
  /// for want of the server, so the server coming back starts it.
  bool _resumeOnReconnect = false;

  /// When a failure armed [_resumeOnReconnect] while the link read up, as
  /// it does for a moment after a stream breaks. The arm holds only if the
  /// link turns away from up within [_outageGrace] of it; otherwise it was
  /// no outage, and the pane waits for a press. Null once the link has
  /// turned, and for a failure it did not read up at: one met while it
  /// read down or had not answered yet has no clock, and stands.
  DateTime? _armedOnline;

  /// Whether the offer raised for the failed start standing said it will
  /// continue by itself. Read only while [_resumeOnReconnect] holds.
  bool _saidOffline = false;

  /// What that offer is about.
  String _offeredStart = '';

  /// Ends the wait for the server's return, any way but by the start being
  /// made ([_NowPlayingFailure._onServerBack]). An offer that promised to
  /// play on by itself goes with it, off the bar and the bell; one that
  /// said only what failed stays, as why the music stopped.
  void _endWait() {
    final promised = _resumeOnReconnect && _saidOffline;
    _resumeOnReconnect = false;
    _armedOnline = null;
    if (promised) {
      ref
          .read(shellMessengerProvider)
          .withdraw(ShellChannel.startRetry, _offeredStart);
    }
  }

  /// A load of the app's own is opening the item and means to play it:
  /// a start in flight, or the live session reopening its stream
  /// ([PlaybackSession.reopening]). The engine reads stopped through
  /// either, so a surface outside the app (the OS media session, a
  /// Connect report, the Discord presence) reads this beside it.
  final ValueNotifier<bool> opening = ValueNotifier(false);

  /// Whether playback means to be running: the engine, or a load of the
  /// app's own that lands playing ([opening]). What every transport draws,
  /// a start in flight included, and what
  /// [NowPlayingController.togglePlayback] reverses.
  bool get meansToPlay => _engine.playing || opening.value;

  void _republishOpening() {
    // A start still unwinding as the container goes has nobody to tell.
    if (!ref.mounted) return;
    opening.value = _startPlays ?? _session?.reopening.value ?? false;
  }

  /// Resolves when the start in flight has finished, or immediately when
  /// none is.
  ///
  /// A failed start is recorded on the state rather than thrown (the
  /// listener gets an error pane with a retry), so a caller that has to
  /// answer for one reads [NowPlaying.error] after awaiting this.
  Future<void> get settled => _inFlight ?? Future<void>.value();

  /// Whether a start begun under [token] still speaks for this
  /// controller: a newer one has taken over, or the container it lives in
  /// is gone (a sign-out, a closing app) and touching state or providers
  /// from here would throw.
  bool _superseded(int token) => token != _startToken || !ref.mounted;

  /// How the account's items pass into one another. Followed on the container
  /// ([NowPlayingController.build]), so always the current answer.
  Transitions get _transitions => ref.read(transitionsProvider);

  /// Whether a start is on its way to the engine with the item it replaces
  /// still on it: what that one does meanwhile, ending or passing into what
  /// was prepared behind it, no longer moves the queue.
  bool get _startOut => _startPlays != null && !_startInstalled;

  /// Whether live radio has taken the engine. Radio never queues, so
  /// nothing it does to the engine is a queue event.
  bool get _radioOwnsEngine => ref.read(radioPlaybackProvider).station != null;

  ParkedEntry? get parked;
  Future<void> _start(QueueEntry entry, {bool useSavedPosition, bool ordinary});
  Future<void> _adopt(QueueEntry entry, _Armed armed);
  Future<void> _release(PlaybackSession? session, _Farewell farewell);
  Future<void> _dropPreload();
  void _forgetPreload();
  void _letGoOf(_Armed? armed);
  void _startSettled(QueueEntry entry);
  void _moveSettled(QueueEntry entry);
  Future<void> _syncPreload();
  Future<void> _leaveRendering();
  PlaybackSession _build(ItemSummary item);
}

/// How many unplayable items a single run may skip past before
/// playback stops and says so.
///
/// A queue of broken files would otherwise walk itself to the end
/// with a toast per item, which is neither playback nor a report. The
/// count resets on any item that does load, so a bad file in the
/// middle of a good album costs one skip and nothing else.
const int _maxConsecutiveSkips = 3;

const _outageGrace = Duration(seconds: 30);

/// What the server's limit did to a queue rendered as one stream: stopped
/// it, or had its tracks play one at a time.
const _gaplessPaused = 'paused';
const _gaplessBusy = 'busy';

/// Owns playback. One [PlaybackSession] at a time, following the queue's
/// current entry: whatever puts an entry there (a tap, a skip, a
/// restored queue, an advance at the end of an item) is what starts
/// playing, and every surface that shows what is playing reads this.
///
/// Session lifecycle deliberately does not hang off a widget. A player
/// screen that owned its session could not survive being popped, which
/// is what a persistent deck bar needs; here the screens are viewers and
/// the session outlives all of them.
class NowPlayingController extends _NowPlayingCore
    with
        _NowPlayingPark,
        _NowPlayingTransport,
        _NowPlayingFailure,
        _NowPlayingPreload,
        _NowPlayingInstall,
        _NowPlayingQueue {
  @override
  NowPlaying build() {
    _engine = ref.read(audioEngineProvider);
    _connect = ref.read(connectControllerProvider);
    _registry = ref.read(currentSessionRegistryProvider);
    _boundarySub = _engine.itemBoundary.listen((_) => _onBoundary());
    _feeder = TimelineFeeder(
      // Per mint, not here: a native install's media session builds this
      // before the install has a server.
      repository: () => ref.read(repositoryProvider),
      queue: () => ref.read(queueControllerProvider),
      engine: _engine,
      enabled: () => _transitions.music != MusicTransition.standard,
      crossfadeSeconds: () => switch (_transitions) {
        Transitions(
          music: MusicTransition.crossfade,
          :final crossfadeSeconds,
        ) =>
          crossfadeSeconds,
        _ => 0,
      },
      maxBitrateKbps: () => ref.read(streamMaxBitrateKbpsProvider),
      resolve: (pid) async {
        try {
          return await _resolve(pid);
        } on Object {
          return null;
        }
      },
      onStatus: (reason) {
        if (ref.mounted) {
          ref.read(webGaplessStatusProvider.notifier).set(reason);
        }
      },
      standing: () => switch ((_liveEntry, _session)) {
        (final entry?, final session?) => (
          queueId: entry.queueId,
          position: session.displayPosition,
        ),
        _ => null,
      },
      onReshaped: () => unawaited(_session?.renderAnew()),
      onRefusal: (code, {required midStream}) {
        if (!ref.mounted || code != 'transcode-limited') return;
        ref
            .read(shellMessengerProvider)
            .problemLocalized(
              (l10n) =>
                  midStream ? l10n.playerGaplessPaused : l10n.playerGaplessBusy,
              about: NotificationKind.playback,
              channel: ShellChannel.gapless,
              subject: midStream ? _gaplessPaused : _gaplessBusy,
            );
      },
      onRendered: () {
        if (!ref.mounted) return;
        ref.read(shellMessengerProvider)
          ..withdraw(ShellChannel.gapless, _gaplessPaused)
          ..withdraw(ShellChannel.gapless, _gaplessBusy);
      },
    );
    final engine = _engine;
    if (engine is TimelineAudioEngine) {
      // A timeline that stopped being servable is the one thing that
      // reloads mid-track; a refusal met on a fetch is not, since the
      // ordinary path sits under the same server limit.
      _lostSub = engine.timelineLost.listen(_onTimelineLost);
      _refusedSub = engine.timelineRefused.listen(_feeder.onRefused);
    }
    ref.listen(queueControllerProvider, _onQueueChanged);
    // The server coming back is when a start that failed for want of it
    // is worth trying again, and when held listens can go. On the
    // container: nothing need be watching playback when it happens.
    //
    // Back is any turn to up, a session's first connect included: the
    // link reads no answer yet until then, and a press made meanwhile
    // failed for want of the server all the same. An outage is counted
    // from any turn away from up, so a link that goes quiet and comes
    // back without ever reading down (the engine stopped and started)
    // lapses an old failure as a drop does.
    final link = ref.container.listen<bool?>(liveConnectionProvider, (
      previous,
      next,
    ) {
      if (next != true) _outageBegan(down: next == false);
      if (next == true && previous != true) _onServerBack();
    });
    ref.onDispose(link.close);
    // On the container too: a change made mid-item applies at its end, with
    // no settings screen left watching.
    final transitions = ref.container.listen<Transitions>(transitionsProvider, (
      before,
      now,
    ) {
      final music = before?.music != now.music;
      if (music) _feeder.chosenAnew();
      unawaited(
        _transitionsChanged(
          seams: music || before?.crossfadeSeconds != now.crossfadeSeconds,
        ),
      );
    });
    ref.onDispose(transitions.close);
    // Radio drives the engine itself, so the item playing has to let go
    // of it rather than keep counting the station's stream as its own.
    // Gated on the station transition, not on every publish: the ICY
    // poll mints a fresh state per song change carrying the same
    // station, and each of those would otherwise reach the hand-over
    // and bump the start generation - which the Connect gateway reads
    // to decide whether a routed command owns a failure, so a title
    // change mid-verb would blame a stale error on an innocent command.
    ref.listen(radioPlaybackProvider, (previous, next) {
      if (next.station != null && previous?.station != next.station) {
        _handOverToRadio();
      }
    });
    final standing = ref.read(queueControllerProvider).currentEntry;
    if (standing != null) {
      // A queue built before playback was (a restore accepted through a
      // container that had never read this): start what it points at
      // rather than waiting for its next edit. Deferred because a
      // notifier cannot publish state from inside its own build, and
      // guarded on the token rather than on the session, which is not
      // set until a start is well underway.
      Future<void>.microtask(() {
        if (ref.mounted && _startToken == 0) {
          // A queue that was already standing when playback was built is
          // one that was put back, so it comes back where it stood.
          _inFlight = _start(standing, useSavedPosition: true);
        }
      });
    }
    ref.onDispose(() {
      unawaited(_boundarySub?.cancel());
      unawaited(_lostSub?.cancel());
      unawaited(_refusedSub?.cancel());
      unawaited(_downloadWatch?.cancel());
      _feeder.dispose();
      _forgetPreload();
      _letGoOf(_adopting);
      _rest?.end();
      unawaited(_release(_session, _Farewell.stop));
      // Not through _setSession: the container is going away, and there
      // is nothing left for Connect to report to.
      _session = null;
      opening.dispose();
    });
    return NowPlaying.nothing;
  }

  /// The session driving the engine, from the moment it is installed
  /// rather than from the moment it settles.
  ///
  /// [NowPlaying.session] is the one to render: it appears once the item
  /// is loaded and playing. This one is what owns the engine, which is
  /// what Connect mirrors and what a command routed here while an item
  /// is still loading belongs to.
  PlaybackSession? get liveSession => _session;

  /// Where the queue's current entry stands: its session's place once that
  /// has loaded, and until then the place its start was asked for, or the
  /// head for one that reads its own. Until it has, the engine is still at
  /// the outgoing item's position, and [liveSession] can be that item's.
  int get currentPositionMs {
    final session = _session;
    if (session != null &&
        session.isLoaded &&
        identical(_liveEntry, ref.read(queueControllerProvider).currentEntry)) {
      return session.displayPosition.inMilliseconds;
    }
    return _entryPositionMs ?? 0;
  }

  /// The queue's current entry while a station holds it back: not
  /// playing, and started again only through [playEntryAt].
  @override
  ParkedEntry? get parked =>
      _parkedOf(_park, ref.read(queueControllerProvider).currentEntry);

  /// [meansToPlay] as it changes; one stream per controller, so a widget
  /// that reads it on every build keeps its subscription.
  late final Stream<bool> meansToPlayStream = Stream<bool>.multi((out) {
    void emit() => out.add(meansToPlay);
    final playing = _engine.playingStream.listen((_) => emit());
    opening.addListener(emit);
    // Not awaited, for the reason the session's shutdown gives.
    out.onCancel = () {
      unawaited(playing.cancel());
      opening.removeListener(emit);
    };
  }, isBroadcast: true).distinct();

  /// The summary behind [pid], when this layer already has one.
  ///
  /// Every queue built from a list on screen seeds these, and every
  /// entry that plays resolves one, so a queue surface can name most of
  /// what it shows without asking the server again. Null means nobody
  /// has needed it yet, not that it does not exist.
  ItemSummary? summaryFor(String pid) => _known[pid];

  /// Keeps a summary a caller fetched, so its entry starts named. Not an
  /// episode's with no show: its settings hang off that.
  void noteSummary(ItemSummary item) {
    if (item.mediaType == MediaType.podcast && item.showPid == null) return;
    _known.putIfAbsent(item.pid, () => item);
    _parkFollowsKnown();
  }

  /// Forgets the summaries held for [ulids] (pids without their prefix),
  /// under either prefix: items a kind change converted in place, which
  /// start next time as what they are now.
  void forgetItems(Set<String> ulids) {
    if (ulids.isEmpty) return;
    _known.removeWhere((pid, _) => ulids.contains(ulidOf(pid)));
    _parkFollowsKnown();
  }

  /// Forgets every summary the queue does not need, for a caller that has
  /// just checked the queue's own against the server: what is left is
  /// what it checked, and what an undo would bring back.
  void forgetUnqueued() => _prune(ref.read(queueControllerProvider));

  /// Holds [item] for [pid], read again because the item changed kind:
  /// what was held under either prefix goes, and the fresh summary is kept
  /// under the pid the queue names it by, as a start would keep it.
  void refreshSummary(String pid, ItemSummary item) {
    final ulid = ulidOf(pid);
    _known.removeWhere((held, _) => ulidOf(held) == ulid);
    _known[pid] = item;
    _parkFollowsKnown();
  }

  /// Holds [item] for [pid], read again and drawn differently: the same
  /// item, renamed, credited anew or moved. An episode keeps what the
  /// lookup's row lacks, such as whether it is downloaded. The entry playing
  /// is named anew where it stands; its session keeps the summary it has,
  /// which [followWindows] replaces where it plays another stretch of its file.
  void redrawSummary(String pid, ItemSummary item) {
    final playing = state.entry?.pid == pid ? state.item : null;
    final held = _known[pid] ?? playing;
    final next = held is EpisodeSummary && item is! EpisodeSummary
        ? _episodeRedrawn(held, item)
        : item;
    _known[pid] = next;
    _parkFollowsKnown();
    if (held != null && !playsSameStretch(held, next)) _feeder.outdate(pid);
    if (playing != null) _drawAgain(next);
  }

  /// Publishes what plays anew, as [item] where it is named again.
  void _drawAgain([ItemSummary? item]) => state = NowPlaying(
    entry: state.entry,
    item: item ?? state.item,
    session: state.session,
    error: state.error,
    loading: state.loading,
  );

  /// Has what plays, and what is prepared to follow it, play the stretch of
  /// its file the server now says it does ([now], by ULID): a track trimmed,
  /// here or elsewhere, whole again, or whose cue sheet was corrected. Asked
  /// of what the media plays rather than of the summaries, since either can
  /// have been had before the change and the other after it. The playing
  /// track's waveform is asked for again with it.
  Future<void> followWindows(Map<String, ItemSummary> now) async {
    final armed = _preload;
    final next = armed == null ? null : now[ulidOf(armed.entry.pid)];
    if (next != null && _preparedOtherwise(armed!, next)) {
      _spoiled = armed;
      unawaited(_syncPreload());
    }
    final session = _session;
    final entry = _liveEntry;
    final playing = entry == null ? null : now[ulidOf(entry.pid)];
    if (session == null || playing == null) return;
    while (session.isMoving) {
      await session.landed;
    }
    if (!ref.mounted || !identical(_session, session) || _startOut) return;
    session.takeUp(playing);
    if (!session.playsOtherThan(playing)) return;
    final rendered = session.timeline != null;
    if (rendered) _feeder.outdate(entry!.pid);
    final opened = await session.followWindow(playing);
    if (!ref.mounted || !identical(_session, session)) return;
    if (rendered && session.timeline == null) _feeder.clear();
    if (!opened) return;
    ref.container.invalidate(trackWaveformProvider(entry!.pid));
    _drawAgain();
  }

  /// Reads the playing book's detail again and, where its chapter marks
  /// moved, publishes what plays anew so what draws them redraws. The
  /// session, its stream and its place are not touched.
  Future<void> rereadBook() async {
    final session = state.session;
    if (session == null || !await session.rereadBook()) return;
    if (!ref.mounted || !identical(state.session, session)) return;
    _drawAgain();
  }

  /// Counts the starts this controller has begun.
  ///
  /// A caller that has to answer for one reads this before and after:
  /// unchanged means nothing started (a skip at the front replays what
  /// is loaded), so an error left on the state belongs to something
  /// else. Comparing the errors themselves cannot tell those apart,
  /// because a repeated failure is often the very same object: an API
  /// exception is const-constructible, and a client that caches one
  /// hands back the same instance every time.
  int get startGeneration => _startToken;
}

/// Whether [a] and [b], two readings of one item, play the same stretch of its
/// file.
bool playsSameStretch(ItemSummary a, ItemSummary b) =>
    a.spanStartMs == b.spanStartMs && a.spanEndMs == b.spanEndMs;

/// Whether [armed] was prepared to play another stretch of its file than its
/// track does as [now] has it.
bool _preparedOtherwise(_Armed armed, ItemSummary now) {
  if (armed.part || armed.item.mediaType != MediaType.music) return false;
  final copy = armed.copy;
  if (copy != null) {
    return (copy.spanStartMs, copy.spanEndMs) !=
        (now.spanStartMs, now.spanEndMs);
  }
  final info = armed.info;
  return info?.spanStartMs == null
      ? !playsSameStretch(armed.item, now)
      : (info!.spanStartMs, info.spanEndMs) != (now.spanStartMs, now.spanEndMs);
}

/// [held] with the row [now] draws: an episode's own fields kept, and
/// any the generated model gains.
EpisodeSummary _episodeRedrawn(EpisodeSummary held, ItemSummary now) =>
    held.copyWith(
      mediaType: now.mediaType,
      title: now.title,
      durationMs: now.durationMs,
      artist: () => now.artist,
      album: () => now.album,
      artistPid: () => now.artistPid,
      albumPid: () => now.albumPid,
      trackNumber: () => now.trackNumber,
      discNumber: () => now.discNumber,
      sortKey: () => now.sortKey,
      artistSort: () => now.artistSort,
      artistSortKey: () => now.artistSortKey,
      artUrl: () => now.artUrl,
    );

/// The one playback owner.
final nowPlayingProvider = NotifierProvider<NowPlayingController, NowPlaying>(
  NowPlayingController.new,
);
