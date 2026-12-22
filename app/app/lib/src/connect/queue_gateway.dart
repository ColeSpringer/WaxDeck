import 'package:flutter/foundation.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../player/autoplay_gate.dart';
import '../player/now_playing_controller.dart';
import '../player/now_playing_slot.dart';
import '../player/playback_session.dart';
import '../providers.dart';
import '../queue/queue_continuation.dart';
import '../queue/queue_controller.dart';
import '../queue/queue_state.dart';
import '../radio/radio_controller.dart';

/// The queue as the mirror contract reports it: the ordered pids, where
/// the listener stands in them, and the toggles a controller renders.
class QueueSnapshot {
  const QueueSnapshot({
    required this.pids,
    required this.index,
    required this.positionMs,
    required this.repeat,
    required this.shuffled,
    required this.source,
  });

  final List<String> pids;
  final int index;

  /// Position within the current entry, on its display timeline (the
  /// book timeline for audiobooks).
  final int positionMs;

  final QueueRepeat repeat;
  final bool shuffled;

  /// What the entry playing came from: the queue's own source, or a mix
  /// with no name once playback is on what was added to keep it going.
  final QueueSource source;
}

/// The local queue and the playback following it, for the surfaces that
/// live outside the widget tree: the Connect endpoint, which executes
/// commands routed here from another device, and the media session,
/// which drives playback from a head unit or a lock screen.
///
/// One seam, so those two and the UI cannot disagree about what is
/// queued. Before it existed the endpoint kept a queue of its own for
/// remotely loaded ones: a queue handed over from another device played
/// through something no screen could see, and a skip on the head unit
/// stepped that queue rather than the one on screen.
abstract class QueueGateway {
  /// What is queued and where it stands, or null when nothing local is
  /// playing: an empty queue, or an engine live radio has taken.
  QueueSnapshot? snapshot();

  /// [snapshot] for a queue that stands with no session driving it, its
  /// entry having failed: what was to play, and where it was to start or
  /// broke off.
  QueueSnapshot? standing();

  /// Whether anything is queued at all.
  ///
  /// What tells the end of a session from the gap inside one: at a
  /// gapless crossing the live session is briefly nobody's while the
  /// queue stands, and a mirror that treated that as the end would
  /// re-introduce itself, whole queue and all, at every track.
  bool get hasQueue;

  /// The session driving playback, for the verbs that have to go
  /// through it rather than at the engine: seek reads the book
  /// timeline, and a rate is remembered per show and per book.
  PlaybackSession? get session;

  /// Whether playback means to be running: the engine, or a load of the
  /// app's own that lands playing (a start, a stream reopened where it
  /// stood), which the engine reads as stopped.
  bool get playing;

  /// Changes when a load of the app's own begins or ends meaning to play,
  /// which moves [playing] without the engine moving.
  ValueListenable<bool> get opening;

  /// Replaces the queue with [pids], built from [source], and plays the
  /// entry at [index] from [positionMs]. Throws when that entry cannot
  /// start, so a routed command answers for it.
  Future<void> load(
    List<String> pids, {
    required QueueSource source,
    required int index,
    required int positionMs,
    required bool play,
  });

  /// Plays one item by itself, for a browse-tree leaf tapped on a head
  /// unit. Throws when it cannot start.
  Future<void> playItem(String pid);

  /// Starts what is already loaded, for a play raised outside the app:
  /// the lock screen, a headset button, a head unit, a routed command.
  ///
  /// Exists because the play verb is the one that cannot go straight at
  /// the engine. A play arriving after the item ended is a replay, and
  /// only the session resets the per-play bookkeeping and rewinds a
  /// book to its first part.
  ///
  /// False when there was nothing to start, the way [next] and
  /// [previous] answer for a queue with nowhere to go - so a routed
  /// command can refuse instead of reporting a success nobody heard.
  /// The reachable cases are a play that follows a pause during live
  /// radio (pause lets the station go, which leaves no station, no
  /// session, and an empty queue behind it) and a queue a station holds
  /// back, which only the press that takes it back plays.
  Future<bool> play();

  /// Silences what is playing, for a pause raised outside a session's own
  /// controls: the sleep timer, a lock screen, a headset, a routed
  /// command. An item pauses so it resumes where it stood, an item still
  /// starting lands paused, and a start that failed waits for a press
  /// rather than the server's return; a station has no pause worth the
  /// name and is let go of.
  Future<void> pause();

  /// Pauses where it stands, for the pause on an OS surface (a lock
  /// screen, a desktop media key), whose own play is what resumes it: a
  /// station stays tuned with its stream paused, and an item pauses as
  /// [pause] pauses it.
  Future<void> pauseInPlace();

  /// Ends what is playing, for a stop raised outside the app. Radio is
  /// let go of; an item lets its media go, queue still standing, and lands
  /// paused if it was still loading.
  Future<void> stop();

  /// Moves playback to [position] on the timeline the screens show (a
  /// whole book, not the part loaded), for a seek raised outside the app.
  /// Answers whether it landed: a seek a session could not have (a part it
  /// could not load) says no, so a routed command does not ack it.
  Future<bool> seek(Duration position);

  /// Steps to the next entry. False when the queue has nowhere to go.
  Future<bool> next();

  /// Steps back an entry, or starts the current one over when already
  /// at the front. False when nothing is queued.
  Future<bool> previous();

  /// Jumps to a row of the queue by its index, for an up-next list
  /// tapped on a head unit. By index because that is what the media
  /// session round-trips: the same item queued twice is ordinary, and a
  /// pid would step to the wrong one of the pair.
  Future<void> jumpTo(int index);

  /// Ends playback and the queue with it: a controller's `stop` ends
  /// the session, and the local queue is what that session is.
  /// Named apart from [stop], which silences what is playing and leaves
  /// the queue standing.
  void clear();

  void setRepeat(QueueRepeat repeat);

  void setShuffle(bool shuffle);
}

/// [QueueGateway] over the two controllers that actually hold this: the
/// queue, and the playback that follows its current entry.
///
/// Providers are read per call rather than held, because playback is
/// built on top of Connect (the endpoint controller is one of its
/// dependencies) and reading it back at construction would close the
/// loop.
class LocalQueueGateway implements QueueGateway {
  LocalQueueGateway(this._ref);

  final Ref _ref;

  QueueController get _queue => _ref.read(queueControllerProvider.notifier);

  NowPlayingController get _playback => _ref.read(nowPlayingProvider.notifier);

  @override
  PlaybackSession? get session => _playback.liveSession;

  @override
  bool get hasQueue => _ref.read(queueControllerProvider).isNotEmpty;

  @override
  bool get playing => _playback.meansToPlay;

  @override
  ValueListenable<bool> get opening => _playback.opening;

  bool get _onAir => _ref.read(nowPlayingSlotProvider) is StationSlot;

  /// Only an item up has a queue to step through: a station never
  /// queues, and nothing steps a parked queue but taking it back.
  bool get _itemUp => _ref.read(nowPlayingSlotProvider) is ItemSlot;

  @override
  QueueSnapshot? snapshot() =>
      _playback.liveSession == null ? null : standing();

  @override
  QueueSnapshot? standing() {
    final queue = _ref.read(queueControllerProvider);
    if (queue.isEmpty) return null;
    return QueueSnapshot(
      pids: queue.pids,
      index: queue.currentIndex,
      positionMs: _playback.currentPositionMs,
      repeat: queue.repeat,
      shuffled: queue.shuffled,
      source: _onMix(queue)
          ? const QueueSource(kind: QueueSourceKind.mix, label: '')
          : queue.source,
    );
  }

  /// Whether playback is on the mix behind the queue. Behind a tapped item
  /// everything is, which tells a queue put back with its mix already in it
  /// too; behind any other, what the continuation says it added here. That
  /// is asked only where the shell has it bound: reading it would start it.
  bool _onMix(QueueState queue) {
    final entry = queue.currentEntry;
    final QueueSource(:kind, :pid) = queue.source;
    if (kind == QueueSourceKind.single || kind == QueueSourceKind.search) {
      if (pid != null && pid != entry?.pid) return true;
    }
    return _ref.exists(queueContinuationProvider) &&
        _ref.read(queueContinuationProvider).contains(entry);
  }

  @override
  Future<void> load(
    List<String> pids, {
    required QueueSource source,
    required int index,
    required int positionMs,
    required bool play,
  }) async {
    // An empty load is refused by whoever read the frame it came in:
    // this gateway also answers the media session, which has no sender
    // to refuse. Asserted rather than checked, so a caller that skips
    // its own check fails loudly here in debug.
    assert(pids.isNotEmpty, 'load with no pids');
    final began = _playback.startGeneration;
    // The order in the frame is the order the controlling device is
    // showing, and shuffle is its own verb: a standing local preference
    // must not reorder what was handed over, or the two ends disagree
    // about what plays next.
    _queue.setShuffle(false);
    // The one start here with no gesture behind it. Off declines the
    // audio, not the handover: the queue still arrives.
    final start =
        play && await _ref.read(autoplayBlockedProvider.notifier).claimStart();
    await _playback.playPids(
      pids,
      source: source,
      startIndex: index.clamp(0, pids.length - 1),
      positionMs: positionMs > 0 ? positionMs : null,
      autoplay: start,
    );
    _throwOnFailedStart(began);
  }

  @override
  Future<void> playItem(String pid) async {
    final began = _playback.startGeneration;
    await _playback.playPids([
      pid,
    ], source: QueueSource(kind: QueueSourceKind.single, label: '', pid: pid));
    _throwOnFailedStart(began);
  }

  /// The same three answers `NowPlayingController.togglePlayback` gives
  /// a play, so the button on a lock screen means what the one on the
  /// deck means. They used to disagree: this went straight at the
  /// engine, which starts a station and restarts a finished item but has
  /// nothing to start when a restored queue was never begun.
  @override
  Future<bool> play() async {
    // A station is playing, or paused with its stream still loaded.
    // Radio keeps no session of ours, and the engine is what holds it.
    if (_onAir) {
      await _ref.read(audioEngineProvider).play();
      return true;
    }
    // The rest is playback's: a start in flight, a live session, or a
    // queue left standing by a start that failed and is waiting to be
    // asked again, which is what the deck's own play does in that state
    // and the only reading of a play from a car or a headset that is not
    // a button doing nothing.
    return _playback.transportPlay();
  }

  @override
  Future<bool> next() async {
    if (!_itemUp) return false;
    final began = _playback.startGeneration;
    final moved = await _playback.next();
    _throwOnFailedStart(began);
    return moved;
  }

  @override
  Future<bool> previous() async {
    if (!_itemUp) return false;
    final began = _playback.startGeneration;
    final moved = await _playback.previous();
    _throwOnFailedStart(began);
    return moved;
  }

  @override
  Future<void> jumpTo(int index) async {
    final began = _playback.startGeneration;
    _queue.jumpTo(index);
    // The queue notified its listeners as it moved, so the start this
    // landed on is already in flight; waiting on it is what lets a
    // failure be answered for rather than swallowed.
    await _playback.settled;
    _throwOnFailedStart(began);
  }

  /// Lets a tuned station go, if one holds the engine. True when it did,
  /// so both verbs below share one answer to "what does radio mean here"
  /// rather than keeping two that can drift apart.
  Future<bool> _releaseStation() async {
    if (!_onAir) return false;
    await _ref.read(radioPlaybackProvider.notifier).stop();
    return true;
  }

  @override
  Future<void> pause() async {
    if (await _releaseStation()) return;
    // Through playback, so neither a start nor a load in flight starts
    // again what this stopped.
    await _playback.transportPause();
  }

  @override
  Future<void> pauseInPlace() async {
    if (_onAir) {
      await _ref.read(audioEngineProvider).pause();
      return;
    }
    await _playback.transportPause();
  }

  @override
  Future<void> stop() async {
    if (await _releaseStation()) return;
    await _playback.transportStop();
  }

  @override
  Future<bool> seek(Duration position) => _playback.transportSeek(position);

  @override
  void clear() => _queue.clear();

  @override
  void setRepeat(QueueRepeat repeat) => _queue.setRepeat(repeat);

  @override
  void setShuffle(bool shuffle) => _queue.setShuffle(shuffle);

  /// Playback records a failed start on its state rather than throwing
  /// (the error pane and its retry are what a listener gets), so a
  /// caller that has to answer for the start reads it back here.
  ///
  /// [began] is the start generation when the call began. Not every
  /// verb starts something (a skip at the front replays what is
  /// loaded), and answering one of those with a failure left there by
  /// something else would blame this command for it.
  void _throwOnFailedStart(int began) {
    if (_playback.startGeneration == began) return;
    final error = _ref.read(nowPlayingProvider).error;
    if (error == null) return;
    // Whatever the start threw, unchanged: this gateway answers the
    // media session as well as a routed command, and only the Connect
    // side has a wire code to say. An Error is wrapped because it is
    // not catchable as an Exception, and both callers catch by that.
    if (error is Exception) throw error;
    throw Exception(error.toString());
  }
}

/// The one gateway onto local playback.
final queueGatewayProvider = Provider<QueueGateway>(LocalQueueGateway.new);
