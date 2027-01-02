import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import 'listen_outbox.dart';
import 'long_track.dart';
import 'smart_rewind.dart';

// Most of the session's private machinery lives in the parts, as extensions
// on it. A method handed to addListener or removeListener stays in the class:
// an extension tear-off is never equal to another tear-off of the same member.
part 'session/session_ahead.dart';
part 'session/session_events.dart';
part 'session/session_lifecycle.dart';
part 'session/session_listen.dart';
part 'session/session_media.dart';
part 'session/session_place.dart';
part 'session/session_recovery.dart';

/// One member of a minted timeline: the stream and which item of it
/// this session is.
///
/// A session handed one of these skips play-info resolution entirely -
/// the URL is already minted, and the member's own duration is already
/// known - and loads through the timeline engine, which crosses into
/// the next member without stopping.
class TimelineSlot {
  const TimelineSlot(this.media, this.member);

  final TimelineMedia media;
  final int member;

  /// The member's own duration, which is what this item reports and
  /// what a finished listen is credited with.
  int get durationMs => media.memberDurationMs(member);

  /// For how much of its head the member before it is still heard, fading
  /// out: what the stream's own crossing is to sound like, and a start is not.
  int get fadesInMs => media.fadesInMs(member);
}

/// How an item came to be over, for the layer that moves the queue.
enum SessionEnd {
  /// It played out, or reached its outro cutoff.
  played,

  /// A play pressed on an end an armed stop was holding: whatever follows
  /// it plays, and with nothing following, the item again.
  heldEndPlayed,
}

/// The silence owed after an item that ended, for the start that follows it
/// by itself. Counted from the end, so a load is part of it rather than on
/// top of it.
class SeamBreak {
  SeamBreak(Duration length) {
    _timer = Timer(length, end);
  }

  late final Timer _timer;
  final _over = Completer<void>();

  Future<void> get over => _over.future;

  void end() {
    _timer.cancel();
    if (!_over.isCompleted) _over.complete();
  }
}

/// How the item rests at its end, when it does.
enum _AtEnd {
  /// It does not.
  none,

  /// At its end, the engine perhaps a few milliseconds short of it: a play
  /// starts it over, as one after its own end does.
  rests,

  /// The last part ended at an armed stop: the item is over, and the end
  /// that would have moved the queue on is held for the next play.
  held,
}

/// How a move reached its target.
enum _Moved {
  /// A seek inside the loaded media.
  seeked,

  /// A load of the session's own, which ended playing or paused as asked.
  reloaded,

  /// It did not get there.
  not,
}

/// A failure a session could not get past, whether playback meant to be
/// running when it struck (what decides whether it may start again by
/// itself once the server is back), and where on the display timeline the
/// item stood, which a retry picks up from.
typedef SessionFailure = ({Object error, bool meantToPlay, int atMs});

/// Drives one item's playback through the engine port and owns the server
/// bookkeeping around it: resume on open, position checkpoints, and listen
/// session accounting.
///
/// Listen accounting counts media time actually heard, not wall clock:
/// position deltas are accumulated only while playing and only when small
/// enough to be normal playback progress, so pauses contribute nothing and
/// a seek's jump is never counted as listening.
///
/// Spoken-word items add item-scoped playback config on top: per-show and
/// per-book speed memory, silence trimming from server skip maps, episode
/// intro/outro skipping, and multi-part audiobooks. For books every
/// position this class reports to the server is a book-timeline
/// millisecond (part start plus the in-part engine position).
class PlaybackSession {
  PlaybackSession({
    required this.repository,
    required this.engine,
    required this._item,
    required this.clientId,
    this.sync,
    this.downloads,
    this.checkpointInterval = const Duration(seconds: 5),
    this.initialPositionMs,
    int? placeBeforeMs,
    bool marked = false,
    this.skipMapRetryDelay = const Duration(seconds: 30),
    this.defaultSpeed = 1.0,
    this.defaultTrimSilence = false,
    this.defaultVoiceBoost = false,
    this.smartRewind = SmartRewind.off,
    this.maxBitrateKbps,
    this._timeline,
    this.renderFrom,
    this.listenOutbox,
    DateTime Function()? clock,
  }) : _clock = clock ?? DateTime.now,
       _placeBefore = placeBeforeMs,
       _placeHeld = marked,
       _moved = initialPositionMs != null,
       _account = switch (repository) {
         AccountCredentials(:final boundAccount) => boundAccount,
         _ => null,
       };

  /// The account's view of the client this session began under: what it
  /// writes, its last checkpoint and listen report included, is made for
  /// that account, and none of it goes once the client holds another.
  final WaxDeckRepository repository;

  /// The account [repository] is for, null for one that names none.
  final String? _account;
  final AudioEnginePort engine;

  /// The item as this session took it up, or as [followWindow] was told of it
  /// since.
  ItemSummary get item => _item;
  ItemSummary _item;

  /// The timeline member this item is, when a whole queue is playing as
  /// one stream. Null is the ordinary path: one item, one stream URL, which
  /// a member left for it ([leaveTimeline]) is on from then.
  TimelineSlot? get timeline => _timeline;
  TimelineSlot? _timeline;

  /// Gives `load` a rendering that begins with this item, for a move to where
  /// the one it is in still sounds the item before, and for a listener who
  /// chose other seams ([renderAnew]). False where none could be had or
  /// loaded: the item then plays on its own from there.
  final Future<bool> Function(Future<void> Function(TimelineSlot slot) load)?
  renderFrom;
  final String clientId;

  /// The sync engine, when this platform runs one: offline mutations
  /// queue through it instead of being dropped.
  final SyncEngine? sync;

  /// Downloaded originals: an item with one plays it, online or not (see
  /// [start]).
  final DownloadManagerPort? downloads;

  /// Where a listen that could not be reported waits, when this platform
  /// runs no [sync] engine to queue it in.
  final ListenOutbox? listenOutbox;
  final Duration checkpointInterval;

  /// Overrides the saved resume position (book resume, chapter start).
  /// For books this is a book-timeline millisecond.
  final int? initialPositionMs;

  /// How long to wait before the single retry of a pending skip map.
  final Duration skipMapRetryDelay;

  /// The rate a show or a book plays at when it has none stored of its
  /// own: this device's Playback default. Never applied to music, which
  /// has no per-item rate to fall back from.
  ///
  /// Supplied by the caller rather than read here, because a session
  /// outlives the frame it was built in: a value read once at start is
  /// exactly the semantics wanted, since changing the default must not
  /// re-rate a book somebody is listening to.
  final double defaultSpeed;

  /// What the spoken-word effects do when the show or book has no
  /// stored choice of its own: this device's Playback defaults, read
  /// once at build for the same reason [defaultSpeed] is. Never applied
  /// to music, which has neither effect to default.
  final bool defaultTrimSilence;
  final bool defaultVoiceBoost;

  /// How far a resume steps back for context, per this device's
  /// Playback setting. Read once at build for the same reason
  /// [defaultSpeed] is: a session outlives the frame it was made in.
  final SmartRewind smartRewind;

  /// The bitrate cap every play-info this session mints asks for; null
  /// streams the original. Read once at build for the same reason
  /// [defaultSpeed] is: a changed quality setting applies from the next
  /// track, never mid-stream.
  final int? maxBitrateKbps;

  /// Wall clock behind the rewind's "how long ago", injectable so tests
  /// can put a pause in the past without waiting one out.
  final DateTime Function() _clock;

  /// When playback last stopped under this session, for the rewind on
  /// the next play. Null while playing, and while nothing has played
  /// yet: a session that has never started has no pause to measure.
  DateTime? _pausedAt;

  /// When the listener last left this item, for a session that loaded
  /// without playing (a queue put back at launch). Spent by the first
  /// play and null from then on, so the step is never applied twice and
  /// never applied to a checkpoint nobody listened past.
  DateTime? _restedSince;

  /// Position deltas above this are treated as seeks, not listening.
  static const maxCountedStep = Duration(seconds: 2);

  /// How long a start of a downloaded item waits on the server while
  /// nothing says whether it is in reach (the sync engine's first connect
  /// still out) before it plays the device copy. Half the wait a launch
  /// gives the server before opening on a remembered session: a press of
  /// play is heard as silence, and the item is already here.
  static const unansweredStartWait = Duration(milliseconds: 1500);

  /// How early before a silence span the trim jump may fire, absorbing
  /// position-stream granularity.
  static const trimWindowMs = 250;

  /// Which session currently owns each (shared) engine. A disposed
  /// session must not stop an engine a newer session has taken over.
  static final Expando<PlaybackSession> _engineOwners = Expando('engine owner');

  StreamSubscription<Duration>? _positionSub;
  StreamSubscription<bool>? _playingSub;
  StreamSubscription<void>? _completedSub;
  StreamSubscription<MediaFailure>? _failureSub;
  Timer? _checkpointTimer;
  Timer? _skipMapRetry;

  Duration _lastPosition = Duration.zero;
  String? _sessionId;
  DateTime? _startedAt;
  int _msPlayed = 0;

  /// How much was heard in this sitting, whatever listens were reported in
  /// it: from the start of the session, or its last replay.
  int _heardMs = 0;

  /// The place the item had before this sitting, for one left again after
  /// less than [_heardEnoughMs]. Null while nothing says. Given to the
  /// session that takes over from one of the same item, whose own writes a
  /// read would find.
  int? _placeBefore;

  /// How much of an item has to be heard for leaving it to move its place.
  static const _heardEnoughMs = 30000;

  /// The place last written, once the write landed: with the server, or in
  /// the sync engine's queue. Null after one that did not.
  _Place? _placeLanded;

  /// Counts what moves the item or changes whether it plays: two places
  /// read at the same count are the same rest.
  int _stirs = 0;

  /// Whether this session has a place of its own to write: it was asked to
  /// start at one, or it played or was sought from the stored one it was
  /// opened at.
  bool _moved;

  /// The item was marked played or finished while it played ([markedBy]),
  /// under this session or the one it carries on from: a place written
  /// after that would take the mark back.
  bool _placeHeld;

  /// How far a paused engine settles from where it stood as it paused.
  static const _settleSlackMs = 500;

  // The trimmed-milliseconds counter's value when the open listen
  // session began, so each session reports only its own.
  int _skippedAtSessionStart = 0;

  /// The other half of the time-saved sum: milliseconds of content this
  /// session heard but did not sit through, because it was playing
  /// faster than the recording.
  ///
  /// Accumulated per counted position delta at the rate that delta was
  /// heard at, so a rate changed mid-episode is priced from where it
  /// changed, and a rate below 1x adds nothing rather than owing time
  /// back.
  int _speedSavedMs = 0;

  /// The counter when the open listen session began, the same baseline
  /// [_skippedAtSessionStart] is.
  int _speedSavedAtSessionStart = 0;
  bool _finished = false;
  bool _disposed = false;

  // Item-scoped playback config, fetched on start and tolerated missing.
  SubscriptionSettings? _showSettings;
  BookDetail? _book;
  BookSettings? _bookSettings;

  // Multi-part book state. _partStartMs stays 0 for single-file items so
  // display arithmetic is uniform.
  int? _partIndex;
  int? _partCount;
  int _partStartMs = 0;

  /// The loaded media's own duration: one part's for a multi-part book,
  /// the whole item's otherwise.
  ///
  /// Filled by both load paths, so the part arithmetic below - where a
  /// seek leaves the loaded part, and where the next part starts - never
  /// has to know whether the server or the download store resolved it.
  /// Reading play-info for it was what made every one of those sums zero
  /// on the offline path.
  int _loadedDurationMs = 0;

  /// The downloaded parts this book is playing from, set where the device
  /// copy plays an item whose parts can be placed on its timeline.
  /// Non-null means part resolution runs against the download store
  /// rather than against play-info.
  LocalPlayback? _localParts;

  /// The downloaded copy of this item that stands in for the server's
  /// stream: one file, or parts that can be placed on its timeline. Null
  /// where there is none, for a timeline member, for a book's copy whose
  /// parts no longer match the server's, and once it failed to load or to
  /// play.
  LocalPlayback? _copy;

  /// A boost the server has just stored, which proves it answers: the next
  /// load passing the copy over mints, whatever the socket says.
  bool _boostServed = false;

  /// The boosted stream the server refused this session: the copy plays
  /// without it, and the boost waits for the next start.
  bool _boostRefused = false;

  /// Whether media ever reached the engine under this session. A start
  /// that failed before loading has no position of its own: the engine's
  /// is the previous item's, or zero.
  bool _loaded = false;

  /// The stretch of its file the loaded media plays, where the media says:
  /// null for a stream the server cut, whose length alone tells.
  _Window? _window;

  /// Whether the loaded media is a file players find a place in by estimate,
  /// and whether it was begun or moved anywhere but to its top.
  bool _byEstimate = false;
  bool _sought = false;

  /// Whether [displayPosition] can be seconds off what is heard: an MP3 or a
  /// bare AAC stream holds no index of its frames, so after a jump in one of a
  /// variable rate the player's clock says another place than its sound.
  bool get placeEstimated =>
      _byEstimate && (_sought || (_window?.startMs ?? 0) > 0);

  /// The play-info the loaded media was minted from. Null for a timeline
  /// member, which nothing here can mint again, and for a device copy.
  PlayInfo? _info;

  /// When the loaded stream reads stale on this device's clock, fixed as
  /// it loads (see [_hold]).
  DateTime? _staleAt;

  /// Whether the loaded stream's token has lapsed (or is about to), so a
  /// play from here would meet a refusal.
  bool get _streamStale {
    final staleAt = _staleAt;
    return _info != null && staleAt != null && !_clock().isBefore(staleAt);
  }

  /// A load of this session's own is under way: the first one, a reload
  /// where it stands, a move into another part, the stop at a part's end.
  /// A press made meanwhile changes what it ends with ([_resumeWanted])
  /// and a seek where it lands ([_pendingSeekMs]), so nothing starts a
  /// second load beside it: the engine fails an overtaken load, and a
  /// session that minted again for that failure fought itself.
  bool _busy = false;

  /// Whether the load under way ends playing.
  bool _resumeWanted = false;

  /// Effects only a fresh mint carries changed while a load was under
  /// way: it mints once more before it lets go.
  bool _remint = false;

  /// Settles with whether the load under way landed, which is what a seek
  /// folded into it answers.
  Completer<bool>? _landed;

  /// How the item rests at its end, when it does.
  _AtEnd _atEnd = _AtEnd.none;

  /// The newest seek made while a load was under way, applied once it
  /// lands. Only the newest: a cut is a whole encode of the rest of the
  /// item, so the targets in between are never worth loading.
  int? _pendingSeekMs;

  /// Where the served audio begins on the loaded media's own timeline,
  /// when the server cut a stream that answers no ranges; zero otherwise.
  /// The engine's clock starts at the cut, so this is added back to every
  /// position it reports.
  int _cutMs = 0;

  /// How far past what a cut stream has buffered a seek may still go
  /// without a reload: the media keeps arriving while the seek waits.
  static const _bufferSlackMs = 2000;

  /// Display-timeline position where playback rests on its own (the
  /// sleep timer's end of chapter); null when nothing is armed.
  int? _stopAtMs;

  /// The seam this item is prepared to be passed into by, from [prepare] until
  /// [takeOver]: its media goes behind the item playing, and the engine is
  /// that item's.
  Seam? _behind;

  /// The book's next part, once the engine holds it, and the part that could
  /// not be prepared, which is not asked for again.
  _NextPart? _nextPart;
  int? _unpreparedPart;

  /// The silence a start or a replay of this session is waiting out.
  SeamBreak? _rest;

  /// Whether the item stands paused, by the listener or an interruption,
  /// rather than stopped by its end or a failure.
  bool _paused = true;

  /// Where the item's audio ends as its player said while it played, for one
  /// whose length nothing else knows. At a crossing the player already
  /// speaks of the next item.
  int _playedEndMs = 0;

  /// A stop at the end of the loaded media is under way: the media's own
  /// end, arriving meanwhile, belongs to that stop and is no roll-over.
  bool _stopping = false;

  /// How near the end of the loaded media a boundary counts as that end.
  static const _stopSlackMs = 250;

  /// How near the end of the audio a checkpoint counts as that end: a
  /// listen heard through rather than a place to resume.
  static const _resumeSlackMs = 5000;

  /// Engine loads in flight. A load stops the outgoing media first, and
  /// the pause that publishes must not checkpoint: the engine's position
  /// is already the new media's while the timeline state is still the old.
  int _loading = 0;

  /// Loads begun under this session, ever: whether a failure came before
  /// the outgoing media was stopped or after.
  int _loadsBegun = 0;

  /// Where on the display timeline the load under way lands, which is the
  /// place to show and to record for a session let go meanwhile.
  int? _loadTarget;

  /// Where the item stood before a load that failed: the engine stopped
  /// the outgoing media first and now reads the incoming media's start,
  /// against a timeline that never moved. Cleared by a load that works.
  int? _stoodBeforeFailedLoad;

  /// Where the item stood when this session said it failed: what its
  /// release records, whatever the engine reads by then.
  int? _failedAtMs;

  /// Recoveries since playback last proved itself, and where the last one
  /// reloaded. A stream that fails again before it has played on for
  /// [_provenMs] spends the budget; one that keeps failing is said.
  int _recoveries = 0;
  int? _recoveredAtMs;
  static const _recoveryBudget = 2;
  static const _provenMs = 5000;

  /// Where on the display timeline this item ended, once it has ([_end]):
  /// the engine can stand short of it (an outro cutoff), or already be in
  /// the next item. Null again once a seek or a replay takes the item up.
  int? _endedMs;

  // Silence trimming. Spans are in the loaded file's own timeline.
  List<SkipSpan> _skipSpans = const [];
  int _lastJumpedSpan = -1;
  bool _skipMapRetried = false;

  // Whether the episode outro cutoff ([_outroCutoffMs]) has fired.
  bool _outroFired = false;

  /// Whether silence trimming is currently on, for the player chip.
  final ValueNotifier<bool> trimEnabled = ValueNotifier(false);

  /// Whether spoken-word loudness normalization is on, for its chip.
  ///
  /// Unlike trimming, this one is the server's to apply: the stream is
  /// minted with it, so the chip persists the setting and reopens the
  /// stream rather than changing anything locally.
  final ValueNotifier<bool> voiceBoost = ValueNotifier(false);

  /// A load of this session's own is opening the item to play it: the
  /// engine stands stopped for the load, and the transport still means to
  /// play.
  final ValueNotifier<bool> reopening = ValueNotifier(false);

  void _markReopening() {
    if (!_disposed) reopening.value = _busy && _resumeWanted;
  }

  /// Whether a play/pause control reads as playing: the engine, or a load
  /// under way that means to play ([reopening]). What every transport
  /// draws and what [toggle] reverses, so a press means what it shows.
  bool get meansToPlay => engine.playing || reopening.value;

  /// [meansToPlay] as it changes; one stream per session, so a widget
  /// that reads it on every build keeps its subscription.
  late final Stream<bool> meansToPlayStream = Stream<bool>.multi((out) {
    void emit() => out.add(meansToPlay);
    final playing = engine.playingStream.listen((_) => emit());
    final listening = !_disposed;
    if (listening) reopening.addListener(emit);
    // Not awaited, for the reason [_shutdown] gives.
    out.onCancel = () {
      unawaited(playing.cancel());
      if (listening) reopening.removeListener(emit);
    };
  }, isBroadcast: true).distinct();

  /// Milliseconds of silence skipped so far, for the trim chip's badge.
  ///
  /// Trimming only, which is what the control it feeds is about. The
  /// listen report adds what playing faster saved on top; a chip that
  /// counted both would credit the trim toggle with the speed chip's
  /// work.
  final ValueNotifier<int> hoursSavedMs = ValueNotifier(0);

  /// Prices [heard] milliseconds of content against the rate they were
  /// heard at.
  ///
  /// Content heard at 2x took half as long to sit through as the
  /// recording lasts, so half of it is time the listener got back. Rates
  /// at or below 1x save nothing: a listener slowing a lecture down is
  /// spending time, not saving it, and the counter this feeds only
  /// counts one direction.
  void _countSpeedSaving(int heard) {
    final rate = engine.speed;
    if (rate <= 1) return;
    _speedSavedMs += (heard * (1 - 1 / rate)).round();
  }

  final StreamController<SessionEnd> _sessionCompleted =
      StreamController<SessionEnd>.broadcast();

  /// Fires once when this item is truly over: the last part of a book
  /// ran out, or an episode reached its outro cutoff, or a play released
  /// an end an armed stop held. Rolling from one part of a book to the
  /// next is internal and never fires here, so the queue above cannot
  /// mistake a part boundary for the end of an item.
  Stream<SessionEnd> get sessionCompleted => _sessionCompleted.stream;

  final StreamController<void> _stopReached =
      StreamController<void>.broadcast();

  /// Fires when the stop [stopAt] armed is spent: playback reached it and
  /// rests there, or a seek moved past it.
  Stream<void> get stopReached => _stopReached.stream;

  /// Arms a stop at [displayMs] on the display timeline, or disarms it
  /// with null. Playback pauses there and parks on it, so a resume starts
  /// what follows at its head. Owned here rather than by whoever armed it,
  /// because a boundary at the end of a file races the file's own end,
  /// and only the session sees both.
  void stopAt(int? displayMs) {
    _stopAtMs = displayMs;
    // Armed after playback passed it (a sheet left open across a chapter
    // end): spent now rather than parked on behind the listener.
    if (displayMs != null &&
        _loaded &&
        !_busy &&
        displayMs < displayPosition.inMilliseconds) {
      _stopAtMs = null;
      _announceStopReached();
    }
  }

  /// A [stopAt] position past any the media can reach, so only its own
  /// end does: a stop there rests wherever the loaded media ends, for
  /// audio whose length nothing reports.
  static const mediaEndStopMs = 1 << 40;

  /// Where the loaded media ends on the display timeline as far as
  /// anything to be trusted says (see [_mediaEndMs]); null when nothing
  /// does.
  int? get knownEndMs => _mediaEndMs;

  final StreamController<SessionFailure> _sessionFailed =
      StreamController<SessionFailure>.broadcast();

  /// Fires when the session cannot do what its item needs mid-flight: a
  /// book part that would not load, a cross-part jump the server
  /// refused. The verbs that get here are unawaited at every call site
  /// (a chapter row, a bookmark, the roll off a part's end), so a
  /// rethrow would be an unhandled async error and a dead tap; this is
  /// where those failures land instead, for the layer above to surface
  /// the way it surfaces a failed start.
  Stream<SessionFailure> get sessionFailed => _sessionFailed.stream;

  final StreamController<Object> _moveFailed =
      StreamController<Object>.broadcast();

  /// Fires when a seek could not be had and playback went on as it was:
  /// nothing to let go of, only something to say. An effect that could
  /// not reopen the stream says nothing, since its stored setting is
  /// applied by the next load anyway.
  Stream<Object> get moveFailed => _moveFailed.stream;

  /// Synchronous, so whoever moved the session finds it told by the time
  /// the move answers.
  final StreamController<void> _seekLanded = StreamController<void>.broadcast(
    sync: true,
  );

  /// Fires as a seek or a replay lands, playing or paused: a jump the
  /// engine's transport says nothing of.
  Stream<void> get seekLanded => _seekLanded.stream;

  void _announceSeekLanded() {
    if (!_seekLanded.isClosed) _seekLanded.add(null);
  }

  /// The book detail behind an audiobook session (chapters, parts), when
  /// it could be fetched.
  BookDetail? get book => _book;

  /// Reads the book's detail again, for chapter marks an edit renamed or
  /// moved, and holds it while it is still the book this plays: the same
  /// parts on the same timeline. Answers whether the marks changed.
  Future<bool> rereadBook() async {
    final held = _book;
    if (!_isBook || held == null || _disposed) return false;
    final BookDetail fresh;
    try {
      fresh = await repository.getBook(item.pid);
    } on WaxDeckApiException {
      return false;
    }
    if (_disposed || !identical(_book, held)) return false;
    if (fresh.durationMs != held.durationMs ||
        !_sameParts(fresh.parts, held.parts) ||
        _sameMarks(fresh.chapters, held.chapters)) {
      return false;
    }
    _book = fresh;
    return true;
  }

  bool get _isBook => item.mediaType == MediaType.audiobook;

  /// Whether play-info's length can be a feed's word rather than the
  /// audio's: an episode not known to be downloaded, which the server
  /// streams from its feed with the length the feed declares.
  bool get _lengthMayBeDeclared {
    final it = item;
    return it.mediaType == MediaType.podcast &&
        !(it is EpisodeSummary && it.downloaded);
  }

  /// Whether this item carries spoken-word playback affordances.
  bool get isSpokenWord => item.mediaType != MediaType.music;

  /// Whether media has actually reached the engine under this session.
  /// Until it has, the engine's position and duration belong to whatever
  /// played before it, so nothing here reads as this item's.
  bool get isLoaded => _loaded;

  /// Current playback speed multiplier.
  double get speed => engine.speed;

  /// Duration to render the seek bar against: the whole book timeline
  /// for audiobooks, the loaded media otherwise.
  Duration get mediaDuration {
    if (_isBook) {
      final total = _book?.durationMs ?? item.durationMs;
      if (total > 0) return Duration(milliseconds: total);
    }
    // A cut stream's own clock covers only what is left of the item.
    if (_cutMs > 0) return Duration(milliseconds: _loadedDurationMs);
    return engine.duration ?? Duration(milliseconds: _loadedDurationMs);
  }

  /// Current position on the display timeline (book timeline for books),
  /// or, while a load of this session's own is under way, where it is
  /// taking the listener: the engine reads the media being replaced, or
  /// already the new media against the old timeline.
  Duration get displayPosition => _shown(engine.position);

  Duration _shown(Duration enginePosition) {
    final target = _pendingSeekMs ?? _loadTarget;
    if (_busy && target != null) return Duration(milliseconds: target);
    return _display(enginePosition);
  }

  /// Position updates on the display timeline, and one more each time the
  /// timeline itself moves under the engine (another part, another cut):
  /// the element reports the new media's position before its load
  /// answers, read against the old timeline, and a paused one says
  /// nothing after.
  Stream<Duration> get displayPositionStream => Stream<Duration>.multi((out) {
    final positions = engine.positionStream.listen(
      (position) => out.add(_shown(position)),
      onError: out.addError,
    );
    final moves = _timelineMoved.stream.listen((_) => out.add(displayPosition));
    // Not awaited, for the reason [_shutdown] gives.
    out.onCancel = () {
      unawaited(positions.cancel());
      unawaited(moves.cancel());
    };
  });

  final StreamController<void> _timelineMoved =
      StreamController<void>.broadcast();

  /// Fires as the display timeline moves under media that may play on
  /// through it, the next part of a book run into: where the item stands is
  /// another place, and nothing the engine says tells of it.
  Stream<void> get timelineMoves => _timelineMoved.stream;

  void _announceTimelineMoved() {
    if (!_timelineMoved.isClosed) _timelineMoved.add(null);
  }

  final StreamController<void> _settingsStored =
      StreamController<void>.broadcast();

  /// Fires once a rate or a boost the listener chose is stored, which another
  /// episode of the show starts with.
  Stream<void> get settingsStored => _settingsStored.stream;

  final StreamController<void> _mediaLoaded =
      StreamController<void>.broadcast();

  /// Fires each time this session puts media into the engine, the first
  /// load and every one after it: whatever the engine had prepared to
  /// follow the item went with what was replaced.
  Stream<void> get mediaLoaded => _mediaLoaded.stream;

  void _announceMediaLoaded() {
    if (!_mediaLoaded.isClosed) _mediaLoaded.add(null);
  }

  Duration _display(Duration enginePosition) => Duration(
    milliseconds: _partStartMs + _cutMs + enginePosition.inMilliseconds,
  );

  /// Fetches item config and saved state, loads the media at the resume
  /// position, and starts playing.
  ///
  /// What plays: the downloaded copy where the item has one, online or
  /// not, unless the boost is on (the listener's choice, else the stored
  /// setting, else this device's default) and the server answered, since
  /// only its minted stream carries the boost; a boosted stream the server
  /// will not mint leaves the copy playing without it. A book's copy whose
  /// parts no longer match the server's streams. A copy that will not
  /// load, or fails as it plays, turns to the server's stream; an item
  /// with no copy streams. The source is chosen at each load (a start, a
  /// part roll, a reload), and only the listener's own toggle switches it
  /// mid-play: a boost learned late, from an answer, or chosen with the
  /// server out of reach applies from the next load.
  ///
  /// Where the position and settings come from: the server's reads, or
  /// the mirror's position where the server is unreachable, known out of
  /// reach (the sync engine past a failure: only the config is asked,
  /// behind it), or not known either way and silent for
  /// [unansweredStartWait]. Those two apply to a start that will sound; a
  /// paused load waits for the server until play is pressed on it.
  ///
  /// [autoplay] false loads and stops there, for a queue put back at
  /// launch: the item stands at its checkpoint until someone presses
  /// play.
  ///
  /// [after] is what is left of the silence after the item before it, which
  /// the start waits out once loaded, as part of the load.
  Future<void> start({bool autoplay = true, SeamBreak? after}) {
    _engineOwners[engine] = this;
    // The first load is one under way like any other: a press made while
    // it resolves decides how it lands, and a seek waits for it.
    return _underway(
      initialPositionMs ?? 0,
      resume: autoplay,
      load: () async {
        await _open(autoplay: autoplay);
        await _waitOut(after);
      },
    );
  }

  /// Takes over media the engine is already playing: this item was
  /// preloaded behind the previous one and the engine has crossed into
  /// it. [info] is the play-info that preload was minted from, so
  /// nothing is resolved, loaded, or seeked here: the stream never
  /// stopped, and this session picks up accounting where it stands.
  ///
  /// For music, which starts at its head at 1x: a spoken item prepares
  /// itself instead ([SessionAhead.prepare]).
  Future<void> adopt(PlayInfo info) => _adopt(
    // A timeline member's info is the rendering's, which the feeder keeps
    // and nothing here can mint again.
    () => _moveTimeline(
      info: timeline == null ? info : null,
      cutMs: info.startOffsetMs,
      durationMs: info.durationMs,
    ),
  );

  /// [adopt] for a downloaded track the preload armed from [copy], its
  /// file on this device: held as a start's copy is, so a reload takes it
  /// again and nothing is minted.
  Future<void> adoptCopy(LocalPlayback copy) => _adopt(() {
    _copy = copy;
    _moveTimeline(durationMs: _fileLengthMs(copy), copy: copy);
  });

  Future<void> _adopt(void Function() moveTimeline) async {
    _engineOwners[engine] = this;
    // Crossed into at its head, whatever place it had.
    _moved = true;
    unawaited(_readPlaceBefore());
    await (_configLoad = _loadConfig());
    if (_disposed) return;
    await engine.setSpeed(_configuredSpeed());
    if (_disposed) return;
    moveTimeline();
    _lastPosition = engine.position;
    _loaded = true;
    _watchEngine();
    if (trimEnabled.value) unawaited(_loadSkipMap());
    // Nothing here starts playback, but the checkpoint timer hangs off a
    // play transition that already happened under the previous session,
    // so this one is told what it walked into.
    if (engine.playing) _onPlayingChanged(true);
    _hearLostFailure();
  }

  /// Takes an engine standing idle as it is taken over for the media having
  /// failed: ExoPlayer finds out that it cannot play a file as it crosses into
  /// it, and may have said so before anybody listened here.
  void _hearLostFailure() {
    if (engine.processingState != EngineProcessingState.idle) return;
    _onMediaFailed(
      const MediaFailure(
        MediaFault.transport,
        'the item failed as it was crossed into',
        wasPlaying: true,
      ),
    );
  }

  /// The in-flight (or finished) config load, so a write that arrives
  /// before it does can wait for it rather than run without it.
  Future<void>? _configLoad;

  /// Whether a rate was set on this session ([setSpeed]): one the server's
  /// config does not overrule when it lands late.
  bool _speedChosen = false;

  /// The same for trimming ([setTrimEnabled]) and voice boost
  /// ([setVoiceBoost]).
  bool _trimChosen = false;
  bool _boostChosen = false;

  /// Whether the server answered this session's config read: until it
  /// has, a downloaded part asks it for no skip map.
  bool _configAnswered = false;

  /// Whether the config was never answered and its last read failed for
  /// want of the server, which asks it again on the re-ask pace and at the
  /// sync engine's return ([_keepWaiting]).
  bool _configFailed = false;
  StreamSubscription<SyncStatus>? _serverBack;

  /// The rate and boost the listener chose and not yet stored
  /// ([_storeChoices]). Kept while the server is out of reach for this
  /// session only: one let go drops them.
  double? _speedToStore;
  bool? _boostToStore;

  /// The next ask for those, or for a config never answered, on the app's
  /// re-ask pace: the sync engine's return is not the only one, and there
  /// is none on the web or while a 503 leaves its socket up.
  Timer? _askAgain;
  final _askPace = Backoff();

  /// Settles with what became of the choices made since the server was last
  /// found out of reach or a write took them: true stored or kept, false
  /// refused. Null while there are none.
  Completer<bool>? _choicesMade;

  /// The settings reads and writes under way, one at a time, so an answer
  /// reported and the chip it leaves always agree.
  Future<void> _settingsTurn = Future<void>.value();

  /// Re-opens the same item on a freshly minted timeline, at the
  /// position it stands at.
  ///
  /// The one mid-track reload a timeline listener can hear, and only
  /// for a stream that stopped being servable underneath them. Modelled
  /// on the effects re-open: same listen session, same accounting, same
  /// resume, and the transport left as it was found.
  /// [resume] rather than the engine's own `playing`, which by this
  /// point always reads false: silencing the stream is part of losing
  /// it, so what the listener had asked for only survives in the loss
  /// itself.
  ///
  /// Spends the same budget a stream's recoveries do: a timeline lost
  /// again before playback proved itself is not re-minted for ever
  /// ([mayRecover]).
  Future<void> reloadTimeline(TimelineSlot slot, {required bool resume}) {
    final at = displayPosition;
    _recoveries++;
    _recoveredAtMs = at.inMilliseconds;
    return _underway(
      at.inMilliseconds,
      resume: resume,
      load: () async {
        // Let go while the mint was out: loading now would put this item
        // over whatever took the engine.
        if (_disposed) return;
        await _loadMember(slot, at);
      },
    );
  }

  /// Opens the item on its own where it stands, playing or paused as it was,
  /// for a listener who no longer has the queue played as one stream. The
  /// listen goes on. Still a member afterwards where the item could not be
  /// had, and at the end of one, with nothing left to hear.
  Future<void> leaveTimeline() => _reopenMember();

  /// The same in the rendering [renderFrom] now has for the item, for a
  /// listener who changed how the queue's tracks pass into each other.
  Future<void> renderAnew() => _reopenMember(rendered: true);

  Future<void> _reopenMember({bool rendered = false}) async {
    await landed;
    if (_disposed ||
        (rendered ? renderFrom : timeline) == null ||
        engine.processingState == EngineProcessingState.completed) {
      return;
    }
    await _reloadKeeping(
      atMs: _startAt(displayPosition.inMilliseconds),
      resume: engine.playing,
      rendered: rendered,
    );
  }

  /// Whether the loaded media plays another stretch of the file than the track
  /// does as [now] has it: trimmed meanwhile, whole again, or its cue sheet
  /// corrected. Not asked of an end held for the next play, which moves on.
  bool playsOtherThan(ItemSummary now) {
    if (!_isMusic || now.mediaType != MediaType.music) return false;
    if (_disposed || !_loaded || _atEnd == _AtEnd.held) return false;
    return _loadedWindow(now) != _windowIn(now);
  }

  /// Takes [now] for its item where the loaded media plays the stretch [now]
  /// does and the item names another: the media was asked for after a change
  /// this device had not heard of. Its place in the file, and where the next
  /// change is counted from, go by the item.
  void takeUp(ItemSummary now) {
    if (!_isMusic || now.mediaType != MediaType.music) return;
    if (!_loaded || _atEnd == _AtEnd.held) return;
    if (_windowIn(now) != _windowIn(_item) && !playsOtherThan(now)) _item = now;
  }

  /// Opens the track anew as [now] has it, where it plays another stretch of
  /// its file than the loaded media does ([playsOtherThan]): at the same place
  /// in the file, or at the edge of the stretch nearer to it, whose end is its
  /// last second, as of any load past one. One that had ended stands at its
  /// start. Playing or paused as it was, and the listen goes on. Media that
  /// cannot be had leaves what is loaded playing, for the next call to try
  /// again. Answers whether it was opened.
  Future<bool> followWindow(ItemSummary now) async {
    if (_busy || !playsOtherThan(now)) return false;
    final from = _loadedWindow(now);
    final to = _windowIn(now);
    final ended =
        _endedMs != null ||
        engine.processingState == EngineProcessingState.completed;
    int moved(int ms) => from.startMs + ms - to.startMs;
    bool inside(int ms) =>
        moved(ms) >= 0 && (now.durationMs <= 0 || moved(ms) < now.durationMs);
    final place = moved(displayPosition.inMilliseconds);
    final at = switch (place) {
      _ when ended || place < 0 => 0,
      _ when now.durationMs <= 0 || place < now.durationMs => place,
      _ => now.durationMs > 1000 ? now.durationMs - 1000 : 0,
    };
    final was = (item: _item, copy: _copy, before: _placeBefore);
    _item = now;
    if (was.copy case final copy?) {
      _copy = LocalPlayback(
        parts: copy.parts,
        spanStartMs: now.spanStartMs,
        spanEndMs: now.spanEndMs,
      );
    }
    if (was.before case final before?) {
      _placeBefore = inside(before) ? moved(before) : 0;
    }
    if (ended) _beginAgain();
    final opened = await _reloadKeeping(
      atMs: at,
      resume: !ended && engine.playing,
      rendered: timeline != null,
    );
    if (_disposed) return false;
    if (!opened) {
      _item = was.item;
      _copy = was.copy;
      _placeBefore = was.before;
      return false;
    }
    // Places by the old window say nothing any more.
    _placeLanded = null;
    _playedEndMs = 0;
    if (_recoveredAtMs != null) _recoveredAtMs = at;
    _announceSeekLanded();
    unawaited(_checkpoint());
    return true;
  }

  /// Whether a stream lost again may be reloaded again: not once reloads
  /// have kept failing before playback proved itself.
  bool get mayRecover => _recoveries < _recoveryBudget;

  /// Starts playback, whoever asked.
  ///
  /// Every play that reaches this session goes through here rather than
  /// at the engine, because a play after the item ended is a replay and
  /// [replay] is the only place the per-play bookkeeping resets. Left to
  /// `engine.play`, the item would restart while `_finished` still said
  /// the last play finished it, so the next report would call this play
  /// finished too, and `_lastJumpedSpan` would still be at the end of
  /// the list, suppressing the intro skip the replay should make again.
  /// It also rewinds a book to its first part rather than to the top of
  /// the part it ended on, which the engine alone cannot do.
  ///
  /// A pause is stamped from the engine's own transition, in
  /// [_onPlayingChanged], so that an interruption the platform made counts
  /// the same as a press; a press still comes through [pause], which is
  /// what folds it into a load under way.
  ///
  /// A stream whose token has lapsed (a long pause outlives one) is minted
  /// again and reloaded where the listener stands, rather than handed to
  /// an engine that would only meet the refusal.
  Future<void> play() async {
    if (_busy) {
      _resumeWanted = true;
      _markReopening();
      return;
    }
    if (engine.playing) return;
    if (_atEnd == _AtEnd.held) {
      // The end that would have moved the queue on under a sleeper.
      _atEnd = _AtEnd.rests;
      _announceCompleted(SessionEnd.heldEndPlayed);
      return;
    }
    if (_atEnd == _AtEnd.rests ||
        engine.processingState == EngineProcessingState.completed) {
      await replay();
      return;
    }
    if (_streamStale && _over) {
      // What waits behind it was asked for as long ago.
      _holdEnd();
      unawaited(_checkpoint());
      return play();
    }
    if (_streamStale) {
      // The rewind a long break earns is applied to the reload, so the
      // play that follows it does not seek a second time.
      final since = _pausedAt ?? _restedSince;
      _pausedAt = null;
      _restedSince = null;
      final at = _startAt(
        _rewound(displayPosition.inMilliseconds, since: since),
      );
      await _recover(at, resume: true);
      return;
    }
    await engine.play();
  }

  /// Whether the item was heard to its end, and the engine stands in the
  /// silence behind it.
  bool get _over {
    final length = engine.duration;
    return !_hasNextPart &&
        length != null &&
        length > Duration.zero &&
        engine.position >= length;
  }

  /// A press of the one play/pause control: it reverses what the control
  /// shows ([meansToPlay]), a load under way included.
  Future<void> toggle() => meansToPlay ? pause() : play();

  /// Pauses, folding into a load under way so it does not start what the
  /// listener stopped.
  Future<void> pause() async {
    if (_busy) {
      _resumeWanted = false;
      _markReopening();
    }
    await engine.pause();
  }

  /// Stops for a stop raised outside the app (a lock screen, a routed
  /// command): the media is let go and the item stays where it stood. A
  /// load under way lands paused instead, since stopping the engine under
  /// it would only fail the load.
  Future<void> stop() async {
    if (_busy) {
      _resumeWanted = false;
      _markReopening();
      if (_loading > 0) return;
    }
    await engine.stop();
  }

  /// Steps back a little when the play that just started followed a
  /// break long enough to have lost the thread.
  ///
  /// Hung off the engine's own play transition rather than off a
  /// control, for the reason the pause is: a play arrives from the lock
  /// screen, a headset button, a media key, and a routed Connect
  /// command as well as from a button on a WaxDeck screen, and the
  /// overnight resume this exists for is most often one of those. A
  /// control-side step would have covered the one path that is hardest
  /// to reach and none of the ones a phone in a pocket actually uses.
  ///
  /// The cost is a seek just after the sound starts rather than just
  /// before, which is the same shape the silence-trim jump already has.
  void _rewindForBreak() {
    final since = _pausedAt ?? _restedSince;
    _pausedAt = null;
    _restedSince = null;
    if (!isSpokenWord || since == null) return;
    final back = smartRewind.rewindFor(_clock().difference(since));
    if (back <= Duration.zero) return;
    final target = displayPosition - back;
    unawaited(_seekTo(target < Duration.zero ? Duration.zero : target));
  }

  /// The same for a resume that is a fresh start rather than a play:
  /// [positionMs] is the stored checkpoint and [since] is when it was
  /// written, which is when this listener stopped.
  ///
  /// Never past the head of the item, and never applied to an explicit
  /// position - a chapter tap or a shared timestamp is a request for a
  /// place, not a resume, and moving it would put the listener before
  /// the thing they asked for. That guard is the caller's: this only
  /// runs on the branch that read a checkpoint.
  int _rewound(int positionMs, {DateTime? since}) {
    if (!isSpokenWord || positionMs <= 0 || since == null) return positionMs;
    final back = smartRewind.rewindFor(_clock().difference(since));
    final rewound = positionMs - back.inMilliseconds;
    return rewound > 0 ? rewound : 0;
  }

  /// Seeks to a display-timeline position: the book timeline for books
  /// (crossing into another part re-resolves play-info), the media
  /// timeline otherwise.
  ///
  /// Answers whether the seek landed. A cross-part jump that fails is
  /// announced on [sessionFailed] rather than thrown - the UI call
  /// sites are unawaited (a chapter row, a bookmark, a transcript
  /// cue), so a rethrow would be an unhandled async error and a dead
  /// tap. The answer is for the caller that speaks for someone else (a
  /// routed Connect command): a session being torn down must not be
  /// acked to the remote as a seek that worked.
  ///
  /// A stream the server cuts (it answers no ranges) is seeked only
  /// inside what it has buffered; anywhere else is minted again, cut at
  /// the target. Seeks made while a reload is in flight fold into it.
  /// Every seek that lands is checkpointed, so a paused scrub followed by
  /// a closed tab keeps the place it chose.
  Future<bool> seek(Duration position) async {
    // A session that has let go must not move an engine a newer one is
    // driving. The same rule the shutdown follows for `stop`, and it
    // belongs here too: a surface built with this session can outlive
    // it - a sheet holding the track it was opened over, a routed
    // command in flight - and the answer for those is that the seek did
    // not land, not that somebody else's item jumped. Nor one that was
    // never started: there is no load for it to wait on. One made while
    // the first load is under way waits for it, below: the engine still
    // holds the item before it, and is no place to move.
    if (_disposed || !_loaded && !_busy) return false;
    // The listener's own move: what it reaches is a place again.
    _placeHeld = false;
    _moved = true;
    return _seekTo(position);
  }

  /// [seek], for a move of the session's own (the step back after a break)
  /// too, which takes back no mark the listener made.
  Future<bool> _seekTo(Duration position) async {
    _stirs++;
    _atEnd = _AtEnd.none;
    // The end belonged to the play that reached it; one moved back from
    // there is listening again.
    _endedMs = null;
    _finished = false;
    var targetMs = position.inMilliseconds < 0 ? 0 : position.inMilliseconds;
    final cutoff = _outroCutoffMs;
    if (cutoff != null && targetMs - _partStartMs < cutoff) _outroFired = false;
    // Past the end is the end (a skip near it, from here or the lock
    // screen): a part loaded beyond its own end fails on web. The end the
    // transport draws, which for an uncut stream is the audio's own: a
    // feed's declared length can fall short of it.
    final length = _knownLengthMs;
    if (length > 0 && targetMs > length) targetMs = length;
    final stop = _stopAtMs;
    if (stop != null && targetMs >= stop) {
      // Jumping past the boundary is not reaching it: spent, no pause.
      _stopAtMs = null;
      _announceStopReached();
    }
    if (_busy) {
      _pendingSeekMs = targetMs;
      final landed = await _landed!.future;
      if (landed) _announceSeekLanded();
      return landed;
    }
    // One that had ended and is taken up again stands paused like any other.
    _paused = !engine.playing;
    return await _moveTo(targetMs, resume: engine.playing) != _Moved.not;
  }

  /// Moves to [targetMs] on the display timeline: a seek inside the
  /// loaded media, or a load of its own where a seek cannot reach
  /// (another part, a cut stream past what it holds), ending as [resume]
  /// says. A move that lands is checkpointed, so a paused scrub followed
  /// by a closed tab keeps the place it chose.
  ///
  /// [keep] is a move away from media still worth hearing (see
  /// [_reloadKeeping]); a replay's is from an end, with nothing to keep,
  /// so a failure there is said.
  Future<_Moved> _moveTo(
    int targetMs, {
    required bool resume,
    bool keep = true,
  }) async {
    if (_withinPart(targetMs) && !_needsCut(targetMs)) {
      await engine.seek(_inMedia(targetMs));
      _sought = targetMs > 0;
      if (_disposed) return _Moved.not;
      _announceSeekLanded();
      unawaited(_checkpoint());
      return _Moved.seeked;
    }
    final landed = keep
        ? await _reloadKeeping(atMs: targetMs, resume: resume, say: true)
        : await _recover(targetMs, resume: resume);
    if (!landed) return _Moved.not;
    _announceSeekLanded();
    unawaited(_checkpoint());
    return _Moved.reloaded;
  }

  /// Whether [targetMs] lies in the loaded part. Half-open, as the server
  /// resolves parts: the first millisecond of the next part belongs to
  /// it, except at the very end of the book.
  bool _withinPart(int targetMs) {
    if (_partIndex == null) return true;
    final partEnd = _partStartMs + _loadedDurationMs;
    return targetMs >= _partStartMs &&
        (targetMs < partEnd || !_hasNextPart && targetMs <= partEnd);
  }

  /// Whether the loaded part has another after it.
  bool get _hasNextPart {
    final index = _partIndex;
    final count = _partCount;
    return index != null && count != null && index < count - 1;
  }

  /// Display position [displayMs] on the loaded media's own clock.
  Duration _inMedia(int displayMs) =>
      Duration(milliseconds: displayMs - _partStartMs - _cutMs);

  /// Whether the loaded stream answers no ranges on an engine that
  /// restarts such a stream at any seek.
  bool get _cantSeekHere =>
      _info?.seekable == false && !engine.seeksWithinUnrangedStream;

  /// Whether [targetMs] (display timeline) is out of the loaded media's
  /// reach by seeking: a cut stream answers no ranges, so it reaches only
  /// what it has buffered, and never back before where it was cut. Nor is a
  /// member's head reached where the one before it is heard fading out.
  bool _needsCut(int targetMs) {
    if (targetMs < (timeline?.fadesInMs ?? 0)) return true;
    final info = _info;
    if (info == null || info.seekable) return false;
    if (!engine.seeksWithinUnrangedStream) return true;
    final inMedia = _inMedia(targetMs).inMilliseconds;
    return inMedia < 0 ||
        inMedia > engine.bufferedPosition.inMilliseconds + _bufferSlackMs;
  }

  /// Sets the playback speed now and, for episodes and books, stores it as
  /// the item's remembered speed. Music never stores one. Answers once the
  /// rate changed, the store going on behind it: a routed command is
  /// answered on this.
  Future<void> setSpeed(double speed, {bool persist = true}) async {
    _speedChosen = true;
    if (persist && _keepsSettings) {
      unawaited(_choose(speed: speed));
      unawaited(_store());
    }
    await engine.setSpeed(speed);
  }

  /// Turns silence trimming on or off for this session.
  void setTrimEnabled(bool on) {
    _trimChosen = true;
    trimEnabled.value = on;
    if (on && _skipSpans.isEmpty) {
      unawaited(_loadSkipMap());
    }
  }

  /// Turns spoken-word loudness normalization on or off for this show or
  /// book, and reopens the stream where it stands so the change is
  /// audible now rather than next time.
  ///
  /// The reopen is the part that makes the control honest: the boost is
  /// applied when the server mints the stream, so persisting alone would
  /// be a toggle that does nothing until the item is loaded again. A
  /// downloaded original carries no boost at all, so the toggle switches
  /// the source where it stands, a load under way included: on with the
  /// socket up, a device play turns over to the server's stream; off, a
  /// stream of a downloaded item turns back to the copy. Chosen with the
  /// server out of reach, it applies from the next load: the reopen once
  /// the choice is stored, or a start.
  /// Answers whether the change took: false when the server refused it in
  /// its own words (a show nobody here follows among them); the chip is
  /// back on the stored setting then, rather than reporting a state nothing
  /// holds and a reload that changed nothing. With the server out of reach
  /// the choice is kept, the chip standing, and stored once it is back, for
  /// as long as this session lasts.
  Future<bool> setVoiceBoost(bool on) async {
    _boostChosen = true;
    voiceBoost.value = on;
    if (!_keepsSettings) {
      if (!_disposed) await _reopenForEffects();
      return true;
    }
    final took = _choose(boost: on);
    await _store();
    return took;
  }

  /// Whether this item keeps settings of its own: an episode its show's,
  /// a book its own.
  bool get _keepsSettings => _isBook || item.showPid != null;

  /// Reopens the loaded media where it stands, for a change only a
  /// freshly minted stream can carry: the server's stream, or the device
  /// copy once the boost is off. A timeline member has nothing to mint,
  /// and a device copy reopens only for a boost the server has not
  /// refused this session, with the socket up, no sync engine to say
  /// otherwise, or the boost just stored. A load under way loads once more
  /// instead, so its target and its intent to play stand.
  Future<void> _reopenForEffects() async {
    if (_busy) {
      _remint = true;
      return;
    }
    if (_info == null &&
        (_copy == null || _copyPlays || !(_socketUp || _boostServed))) {
      return;
    }
    await _reloadKeeping(
      atMs: _startAt(displayPosition.inMilliseconds),
      resume: engine.playing,
    );
  }

  /// Plays this item again from the top: repeat-one, or a transport
  /// asking for the start of what is already loaded. The finished
  /// session was reported when it completed, so the next counted
  /// position mints a fresh listen session id and the second play is
  /// accounted as its own rather than extending the first. A new sitting
  /// too: nothing heard yet, and no earlier place to go back to.
  ///
  /// [play] false leaves it where a paused listener put it. Repeat-one
  /// passes true, because the engine stopped at the end of the item and
  /// nothing else would start it; a press of previous passes whether
  /// the item was playing, since a skip is not a play command.
  ///
  /// A play from the end of the item can be a reload (the port's
  /// [AudioEnginePort.play]), and one that fails is announced on
  /// [sessionFailed] rather than thrown, for the reason [seek] gives:
  /// the transport's toggle and repeat-one both reach here unawaited.
  ///
  /// [after] is what is left of the silence after the play that ended, waited
  /// out at the top as [start] does.
  Future<void> replay({bool play = true, SeamBreak? after}) async {
    _beginAgain();
    if (_disposed || !_loaded) return;
    if (_busy) {
      // Joins the load under way: it lands at the top, as asked.
      _pendingSeekMs = 0;
      _resumeWanted = play;
      _markReopening();
      return;
    }
    if (after != null) {
      await _replayAfter(after);
      return;
    }
    // A stream whose token lapsed while the item sat at its end (a long
    // episode played out, repeat-one for a quarter hour) is minted again:
    // opening the held URL once more would only meet the refusal.
    if (_streamStale) {
      await _recover(0, resume: play);
      return;
    }
    // Through the display timeline, so a book on repeat-one goes back to
    // its first part rather than to the top of the part it ended on. A
    // move that failed is already on [sessionFailed], and one that loaded
    // ended playing or paused as asked.
    if (await _moveTo(0, resume: play, keep: false) != _Moved.seeked || !play) {
      return;
    }
    try {
      await engine.play();
    } on MediaLoadException catch (error) {
      _announceFailed(error, meantToPlay: true);
    }
  }

  /// What a play from the top owes the one before it: nothing.
  void _beginAgain() {
    _atEnd = _AtEnd.none;
    _outroFired = false;
    _lastJumpedSpan = -1;
    _finished = false;
    // The end belonged to that play. Left standing, the next checkpoint
    // would write it rather than where this play actually stopped.
    _endedMs = null;
    _stirs++;
    _heardMs = 0;
    _placeBefore = 0;
    _placeHeld = false;
    _moved = true;
  }

  /// Stops playback, flushing a final checkpoint and the listen report:
  /// the item keeps its place, where it stands or where it ended. What
  /// another item took the place of is let go with [leave] instead.
  ///
  /// The position is read here, synchronously: the engine is shared, and
  /// by the time the shutdown's awaits run a newer session may have
  /// loaded different media into it. The checkpoint must record where
  /// THIS item was, and stop() must not cut off the newer session.
  Future<void> dispose() =>
      _shutdown(atMs: _exitMs(), finished: _finished, stopEngine: true);

  /// [dispose], for an item another one took the place of (Next, Previous,
  /// a jump, a tap on something else): the place it is left with is
  /// [placeIfLeft].
  Future<void> leave() {
    final place = placeIfLeft;
    // A track put back at launch and never played is left like any other.
    if (_isShortTrack) _moved = true;
    return _shutdown(atMs: place, finished: _finished, stopEngine: true);
  }

  /// The place this item gets if another takes over from it now: its end
  /// where it has ended; where it stands for a book; the head for a track;
  /// and for an episode or a longer track where it stands once enough of it
  /// was heard this sitting, else the place it had before, as far as that
  /// is known.
  int get placeIfLeft {
    final standing = _exitMs();
    if (_endedMs != null || _isBook) return _placeAt(standing).ms;
    if (_isShortTrack) return 0;
    if (_heardMs >= _heardEnoughMs) return standing;
    return _placeBefore ?? standing;
  }

  /// The earlier place for the next session of this item: the head once it
  /// ended, what it had where nothing of it was loaded here, else
  /// [placeIfLeft]. Null while nothing says. One marked played hands on
  /// the head too ([marked]), which a mark can still change after this
  /// session let go.
  int? get placeToHandOn {
    if (_endedMs != null) return 0;
    return _loaded ? placeIfLeft : _placeBefore;
  }

  /// Where this session stands for one that carries on from it: the place
  /// it was asked to start at until it has loaded.
  int? get standsAtMs => _loaded ? _exitMs() : initialPositionMs;

  /// Whether a mark made on the item holds its places ([markedBy]), for a
  /// session that carries on from this one. One that ended has nothing to
  /// carry on.
  bool get marked => _placeHeld && _endedMs == null;

  /// Settles once the place last asked for is written, or its write
  /// failed.
  Future<void> get placeWritten => _checkpointRun ?? Future<void>.value();

  /// Runs [mark], a write from elsewhere in the app that says this item is
  /// played or finished, so that no place of this session's takes it back:
  /// the write under way lands first, and from here on none is made until
  /// the listener seeks, replays, or undoes the mark ([takeBackMark]). One
  /// that fails changes nothing.
  Future<T> markedBy<T>(Future<T> Function() mark) async {
    final held = _placeHeld;
    _placeHeld = true;
    try {
      await _checkpointRun;
      return await mark();
    } on Object {
      _placeHeld = held;
      rethrow;
    }
  }

  /// The mark [markedBy] made was undone: places are written again.
  void takeBackMark() => _placeHeld = false;

  /// Lets go of the engine without stopping it, for a hand-over to
  /// something that drives it directly (live radio). The item is
  /// checkpointed where it stands and its listen reported as unfinished;
  /// what plays next is the caller's business.
  Future<void> handOver() =>
      _shutdown(atMs: _exitMs(), finished: _finished, stopEngine: false);

  /// Finalizes this item because the engine walked out of it and into
  /// the item preloaded behind it. The checkpoint lands at this item's
  /// own end rather than at the engine's position, which already belongs
  /// to the next item, and for a track that means back at its head; the
  /// listen report says finished. The media is left running: the next
  /// item's session adopts it.
  Future<void> finishAtBoundary() {
    final end =
        _partStartMs +
        [
          _loadedDurationMs,
          item.durationMs,
          _playedEndMs,
        ].firstWhere((ms) => ms > 0, orElse: () => 0);
    _end(end);
    return _shutdown(atMs: end, finished: true, stopEngine: false);
  }

  /// What has to reach the server if this client vanishes right now,
  /// built without awaiting anything.
  ///
  /// The web build's answer to a closing tab. Every path that ends a
  /// session ordinarily - [dispose], [leave], [handOver],
  /// [finishAtBoundary] - is a sequence of awaited round trips, and there
  /// are none of those left once `pagehide` has fired. So the two facts a
  /// stop records are read off here synchronously and sent as they are.
  ///
  /// [ending] separates the two callers. A closing document is the end
  /// of the session and reports the listen; a tab merely going hidden
  /// is not, and reports only where the listener had got to - a tab
  /// switch that closed the session would end a listen the moment
  /// somebody checked their mail.
  ///
  /// No position where the last write that landed already says it, or the
  /// item never moved from the place it was opened at: a tab left paused
  /// for a day would otherwise put its old place over a newer one made
  /// elsewhere.
  ///
  /// Null when there is nothing to say: a session that never loaded has
  /// no position of its own, and the engine's belongs to whatever
  /// played before it.
  ({int? positionMs, ListenSession? listen})? exitReport({
    required bool ending,
  }) {
    if (_disposed || !_loaded) return null;
    // Read as `dispose` and `handOver` read it, an end first: an outro
    // cutoff pauses the engine before the credits and records the real
    // end, so reading the engine here would put the resume point back
    // before the cutoff and fire it again next time - the loop the held
    // end exists to break.
    final place = _placeAt(_exitMs());
    final positionMs = _nothingToWrite(place) ? null : place.ms;
    if (!ending) return (positionMs: positionMs, listen: null);
    final sessionId = _sessionId;
    final startedAt = _startedAt;
    if (sessionId == null || startedAt == null || _msPlayed <= 0) {
      return (positionMs: positionMs, listen: null);
    }
    final skipped = _timeSavedMs();
    return (
      positionMs: positionMs,
      listen: ListenSession(
        sessionId: sessionId,
        pid: item.pid,
        startedAt: startedAt,
        msPlayed: _msPlayed,
        skippedMs: skipped > 0 ? skipped : null,
        // A tab that closed mid-track did not finish it. The server
        // deduplicates on the session id, so a later report from a
        // path that knows better wins rather than double-counting.
        finished: _finished,
        client: clientId,
      ),
    );
  }

  /// The position waiting behind the checkpoint write in flight, and who
  /// is waiting on it. One write at a time, so a slow write of an older
  /// position can never land after a newer one and leave the server
  /// behind the listener; one waiting, the newest, since a stalled
  /// network would otherwise queue a write per tick and hold every exit
  /// behind all of them.
  _Place? _queuedPlace;
  Completer<void>? _queuedCheckpoint;
  bool _writingCheckpoint = false;

  /// The writes under way or last made, which never fail.
  Future<void>? _checkpointRun;
}

bool _sameParts(List<BookPart> a, List<BookPart> b) =>
    a.length == b.length &&
    [
      for (var i = 0; i < a.length; i++)
        a[i].index == b[i].index &&
            a[i].startMs == b[i].startMs &&
            a[i].durationMs == b[i].durationMs,
    ].every((same) => same);

bool _sameMarks(List<ChapterMark> a, List<ChapterMark> b) =>
    a.length == b.length &&
    [
      for (var i = 0; i < a.length; i++)
        a[i].index == b[i].index &&
            a[i].title == b[i].title &&
            a[i].startMs == b[i].startMs &&
            a[i].endMs == b[i].endMs,
    ].every((same) => same);
