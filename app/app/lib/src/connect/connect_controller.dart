import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import '../queue/queue_state.dart';
import 'connect_bus.dart';
import 'queue_gateway.dart';

/// This client's half of "every client is a controllable endpoint":
/// registers over the command bus, executes routed commands against
/// the local queue, and mirrors whatever plays locally back to the
/// server as session reports (on state change plus a five second
/// heartbeat while playing).
///
/// It holds no queue of its own. A queue handed here by another device
/// becomes the local queue, so the deck bar, the queue screen, and a
/// head unit are all looking at the same one.
class ConnectEndpointController {
  ConnectEndpointController({
    required this.bus,
    required this.engine,
    required this.queue,
    required this.deviceName,
  });

  final ConnectBus bus;
  final AudioEnginePort engine;

  /// The local queue and the playback following it.
  final QueueGateway queue;

  final String deviceName;

  /// This client's endpoint id once registered; pickers use it to
  /// transfer sessions here and to hide this device from its own list.
  final ValueNotifier<String?> endpointId = ValueNotifier(null);

  /// The server-assigned id of the mirror session this client's local
  /// playback reports under, when one is live. The device picker
  /// transfers this session for a position-keeping handoff.
  String? mirrorSessionId;

  /// The session last taken from this client by a terminal answer. The
  /// `stop` that ends its playback here can come after that answer, when a
  /// report crossed the transfer, and is honoured all the same.
  String? _endedSessionId;

  /// The queue as last reported, which is what a change is measured
  /// against: `itemPids` rides only the reports where the queue itself
  /// changed. Null means the next report carries it whatever it says.
  QueueSnapshot? _reported;
  int _queueVersion = 0;
  Timer? _reportTimer;
  Timer? _queueSettle;
  StreamSubscription<bool>? _playingSub;
  ValueListenable<bool>? _opening;
  bool _lastPlaying = false;
  bool _disposed = false;

  /// Whether a seek landed that no report has carried yet.
  bool _seeked = false;

  /// How long a queue edit or a seek waits before it is reported. A drag
  /// emits one per frame and no frame of one is worth a socket write.
  static const Duration _queueSettleDelay = Duration(milliseconds: 400);

  /// Wires the bus callbacks without registering (frames can arrive
  /// the moment the socket lives, before registration resolves).
  void wire() {
    bus.onEndpointCommand = _onEndpointCommand;
    bus.onSessionAnswer = _onSessionAnswer;
  }

  /// Wires the bus callbacks and registers. Safe to call again after
  /// a reconnect; registration replaces itself server-side.
  Future<void> start() async {
    wire();
    await register();
  }

  /// (Re)registers this connection as a controllable endpoint.
  Future<void> register() async {
    try {
      endpointId.value = await bus.registerEndpoint(name: deviceName);
      // A fresh connection means a fresh mirror session server-side;
      // the next report must carry the queue again.
      _reported = null;
      _report();
    } on Exception {
      // The socket dropped mid-registration; the reconnect hook runs
      // this again.
    }
  }

  /// Playback changed hands: a session took the engine, or the last one
  /// let go of it. Reports follow whatever owns it, so this is where
  /// they start and stop.
  void onPlaybackChanged() {
    if (_disposed) return;
    if (queue.snapshot() == null) {
      _nothingPlaying();
      return;
    }
    _watchEngine();
    _report();
  }

  /// The queue moved under playback: a reorder, an add, a removal, a
  /// shuffle. The mirror carries it on the next report, which is
  /// scheduled rather than sent: the edit that matters is where the
  /// gesture leaves the queue, not where each frame of it does.
  void onQueueChanged() {
    if (_disposed) return;
    if (!queue.hasQueue) _reportEmptied();
    final snapshot = queue.snapshot();
    if (snapshot == null || _nothingNewToReport(snapshot)) return;
    _reportSettled();
  }

  /// A seek landed, playing or paused. Paused, nothing else would say so:
  /// the mirror would keep the place the pause left, and the queue come
  /// back there.
  void onSeeked() {
    if (_disposed || queue.snapshot() == null) return;
    _seeked = true;
    _reportSettled();
  }

  /// The entry that was to play, or was playing, failed and nothing takes
  /// its place: the mirror stops where it stands, on the queue that start
  /// was of. Nothing to say where no session is reported here: nothing
  /// shows this device playing.
  void onPlaybackFailed() {
    if (_disposed || _reported == null) return;
    final standing = queue.standing();
    if (standing == null) return;
    _lastPlaying = false;
    _send(standing, playing: false);
  }

  void _reportSettled() {
    // Restarted on each edit, not held from the first: a drag that
    // reported on a timer from its first frame would put every
    // intermediate order on the wire and leave the last one to the
    // heartbeat. What the gesture settles on is what the mirror wants.
    _queueSettle?.cancel();
    _queueSettle = Timer(_queueSettleDelay, () {
      _queueSettle = null;
      // Re-read rather than trusted from arming time: a queue edited
      // and put back inside the window has nothing to say.
      final settled = queue.snapshot();
      if (settled == null || !_seeked && _nothingNewToReport(settled)) return;
      _report();
    });
  }

  void _watchEngine() {
    _playingSub ??= engine.playingStream.listen((_) => _onTransport());
    // What the app means, beside what the engine does: a load of its own
    // reads stopped at the engine, and the mirror shows the intent.
    _opening ??= queue.opening..addListener(_onTransport);
    _scheduleHeartbeat();
  }

  void _onTransport() {
    // The subscription lives for the controller's lifetime, but it only
    // acts while some playback is attached: after a detach the engine
    // may keep flipping (radio, another surface) and neither reports nor
    // the heartbeat should follow it.
    if (_disposed) return;
    if (queue.snapshot() == null) {
      _nothingPlaying();
      return;
    }
    final playing = queue.playing;
    if (playing != _lastPlaying) {
      _lastPlaying = playing;
      _report();
    }
    _scheduleHeartbeat();
  }

  void _scheduleHeartbeat() {
    _reportTimer?.cancel();
    _reportTimer = Timer.periodic(const Duration(seconds: 5), (_) {
      if (queue.playing) _report();
    });
  }

  /// Nothing local is playing: the queue emptied, a station has the
  /// engine, or one entry let go before the next took over.
  void _nothingPlaying() {
    final over = !queue.hasQueue;
    if (over) _reportEmptied();
    _stopReporting(sessionOver: over);
  }

  /// Tells the mirror the queue it was last sent is gone from here: an
  /// empty one, which ends the session where it stood. Without it every
  /// other device goes on seeing that queue play until this one
  /// disconnects.
  ///
  /// Once, and only for a queue still being reported: one that moved to
  /// another device, was stopped from one or gave way to a station has
  /// had its reports ended first.
  void _reportEmptied() {
    final last = _reported;
    if (last == null) return;
    _reported = null;
    mirrorSessionId = null;
    _queueSettle?.cancel();
    _queueSettle = null;
    _lastPlaying = false;
    // The queue empties before playback lets its session go, so the
    // position is usually still there to read.
    final session = queue.session;
    bus.sessionReport(
      playing: false,
      positionMs: session != null && session.isLoaded
          ? session.displayPosition.inMilliseconds
          : last.positionMs,
      index: last.index,
      rate: engine.speed,
      volume: engine.volume,
      repeat: last.repeat.wireName,
      shuffle: last.shuffled,
      itemPids: const <String>[],
    );
  }

  /// Stops the heartbeat.
  ///
  /// [sessionOver] also forgets what was reported, because the next
  /// report then creates a session and the server cannot read a creating
  /// report that carries no queue: playing the same album twice in a
  /// row must not come back as a queue that looks unchanged. False for
  /// the gap between two items of one queue, where the mirror is the
  /// same session throughout and re-sending its queue would have the
  /// server re-hydrate every entry at every track.
  void _stopReporting({bool sessionOver = true}) {
    _reportTimer?.cancel();
    _reportTimer = null;
    if (sessionOver) _reported = null;
  }

  /// Whether [snapshot] says nothing a report has not already carried,
  /// which is what decides whether one is worth scheduling. Wider than
  /// [_queueChanged] on purpose: the toggles ride every report as
  /// steady fields, while the queue itself rides only the reports where
  /// it changed. The current index is in neither, because what moves it
  /// is playback changing hands, which reports for itself.
  bool _nothingNewToReport(QueueSnapshot snapshot) {
    final reported = _reported;
    return reported != null &&
        reported.repeat == snapshot.repeat &&
        reported.shuffled == snapshot.shuffled &&
        !_queueChanged(snapshot);
  }

  /// Whether the queue itself moved since the last report, which is
  /// what `itemPids` rides. The same items from another source are another
  /// queue.
  bool _queueChanged(QueueSnapshot snapshot) {
    final reported = _reported;
    return reported == null ||
        !listEquals(reported.pids, snapshot.pids) ||
        !reported.source.sameAs(snapshot.source);
  }

  void _report() {
    if (_disposed) return;
    final snapshot = queue.snapshot();
    if (snapshot != null) _send(snapshot, playing: queue.playing);
  }

  void _send(QueueSnapshot snapshot, {required bool playing}) {
    // Everything waiting to settle is in this frame.
    _queueSettle?.cancel();
    _queueSettle = null;
    _seeked = false;
    final withQueue = _queueChanged(snapshot);
    if (withQueue) _queueVersion++;
    _reported = snapshot;
    bus.sessionReport(
      playing: playing,
      positionMs: snapshot.positionMs,
      index: snapshot.index,
      rate: engine.speed,
      volume: engine.volume,
      repeat: snapshot.repeat.wireName,
      shuffle: snapshot.shuffled,
      itemPids: withQueue ? snapshot.pids : null,
      source: withQueue ? snapshot.source.wire : null,
      queueVersion: withQueue ? _queueVersion : null,
    );
  }

  void _onSessionAnswer(PlaybackSessionInfo session) {
    // Session frames arrive for anything this connection watches, not
    // only for what it reports under: a controller screen following
    // another device's playback receives that session here too. Taking
    // it would make another endpoint's session this one's, so a later
    // "play on the kitchen speaker" would transfer someone else's
    // playback, and that session ending would stop the reports for
    // playback still running here.
    final own = endpointId.value;
    if (own != null && session.endpointId != own) return;
    if (session.ended) {
      // What this client reported is not its session any more: it was moved
      // or deleted, another tab took it over, or the server had none to
      // read the report against. An explicit stop command arrives
      // separately when playback itself must halt, so what still plays by
      // the next heartbeat is reported on, its queue first. Not sooner:
      // that stop may be on its way.
      if (mirrorSessionId == session.id) {
        mirrorSessionId = null;
        _endedSessionId = session.id;
      }
      _reported = null;
      return;
    }
    mirrorSessionId = session.id;
    _endedSessionId = null;
  }

  Future<void> _onEndpointCommand(Map<String, Object?> frame) async {
    final id = frame['id'] as String? ?? '';
    final verb = frame['verb'] as String? ?? '';
    final forSession = frame['sessionId'] as String? ?? '';
    try {
      // A transport verb is for the session this client is mirroring,
      // and for no other. Two things route a command at a session this
      // device has already let go of: the server's own teardown, which
      // sends a `stop` back to the client whose session it is ending -
      // so a station that just took the engine would be released by
      // the end of the item session it replaced - and a controller
      // acting on a stale list. `load` and `set-queue` are outside the
      // rule by contract: they install the session they name, which is
      // how a device with nothing playing is given something.
      final ours =
          forSession == mirrorSessionId ||
          verb == 'stop' && forSession == _endedSessionId;
      if (_transportVerbs.contains(verb) && !ours) {
        throw const _Refused(
          'no-session',
          'this device is not playing that session',
        );
      }
      switch (verb) {
        case 'load':
        case 'set-queue':
          final pids = _pids(frame);
          // The sender's frame is this controller's to validate: it is
          // the half that has a sender to answer.
          if (pids.isEmpty) {
            throw const _Refused(
              'invalid-request',
              'the load carried no items',
            );
          }
          await queue.load(
            pids,
            source: QueueSource.fromWire(_source(frame)),
            index: (frame['index'] as num?)?.toInt() ?? 0,
            positionMs: (frame['positionMs'] as num?)?.toInt() ?? 0,
            // A set-queue is the controller replacing what plays here,
            // never a queue parked in silence.
            play: verb == 'set-queue' || (frame['play'] as bool? ?? true),
          );
          // The command names the session this playback now reports
          // under; adopting it here is what makes a later transfer
          // from this device target the right session. Assigned rather
          // than merged: the frame carries one by contract, and a queue
          // loaded without one is not the session the last id named, so
          // holding that id would aim a transfer at playback this
          // client no longer drives. The next report re-establishes it.
          final sessionId = frame['sessionId'] as String?;
          mirrorSessionId = sessionId != null && sessionId.isNotEmpty
              ? sessionId
              : null;
          _endedSessionId = null;
          // The modes the queue was playing at where it came from. A
          // handoff that dropped them arrived at 1.0 and repeat-off,
          // and the first report wrote that back over the server's own
          // record - so a book being read at 1.5x lost it twice.
          // Shuffle is not among them: the frame's order is already the
          // play order, and turning the toggle on here would reorder
          // the tail this device was just handed.
          final repeat = frame['repeat'] as String?;
          if (repeat != null && repeat.isNotEmpty) {
            queue.setRepeat(QueueRepeat.fromWire(repeat));
          }
          final loadRate = (frame['rate'] as num?)?.toDouble();
          if (loadRate != null && loadRate != 1) {
            // Not persisted: the device that handed it over already
            // wrote the show's or book's speed, and this is the
            // carry-over for the item now playing.
            await _applyRate(loadRate, persist: false);
          }
        // The three transport verbs go through the gateway rather than
        // at the engine, which is what the gateway is for and what the
        // media session already does. Straight at the engine, `play`
        // could not restart a queue whose start failed - the case
        // `QueueGateway.play` was written for - and neither `pause` nor
        // `stop` let go of a tuned station, so a routed stop during
        // live radio left the face and the deck bar naming a station
        // nothing was playing.
        case 'play':
          if (!await queue.play()) throw _nothingToPlay();
        case 'pause':
          await queue.pause();
        case 'stop':
          // The sender ended this session, so the queue emptying here is
          // not news.
          _stopReporting();
          queue.clear();
          // Both, and in this order. `clear` first because the
          // checkpoint it takes reads the engine's live position and a
          // stopped engine has none; `stop` after it because
          // `QueueGateway.stop` deliberately leaves the queue standing,
          // and a routed stop means the end of both. The engine is
          // silenced here rather than left to the session's teardown,
          // which flushes a checkpoint and a listen report before it
          // gets there: on a slow link that is two round trips of audio
          // after the sender was told it stopped.
          await queue.stop();
          // And the session is over here: a controller elsewhere moved
          // it away, so there is nothing left for this device to report
          // under and no id for it to aim a transfer at.
          mirrorSessionId = null;
          _endedSessionId = null;
        case 'next':
          if (!await queue.next()) throw _nowhereToGo(forward: true);
        case 'previous':
          if (!await queue.previous()) throw _nowhereToGo(forward: false);
        case 'seek':
          final positionMs = (frame['positionMs'] as num?)?.toInt() ?? 0;
          await _activeSeek(Duration(milliseconds: positionMs));
        case 'set-volume':
          await engine.setVolume(
            ((frame['volume'] as num?)?.toDouble() ?? 1).clamp(0.0, 1.0),
          );
        case 'set-rate':
          // Persisted, because a routed change is the listener's own
          // tap: the speed sheet on this device writes the show's or
          // book's stored speed, and a phone in another room setting
          // the same thing must mean the same thing. Music has no
          // stored speed, so a rate set on a track lapses at the next
          // track exactly as a local one does.
          await _applyRate((frame['rate'] as num?)?.toDouble() ?? 1);
        case 'set-repeat':
          queue.setRepeat(
            QueueRepeat.fromWire(frame['repeat'] as String? ?? 'off'),
          );
        case 'set-shuffle':
          queue.setShuffle(frame['shuffle'] as bool? ?? false);
        default:
          bus.sendCommandResult(id, ok: false, message: 'unknown verb $verb');
          return;
      }
      bus.sendCommandResult(id, ok: true);
      _report();
    } on _Refused catch (e) {
      bus.sendCommandResult(id, ok: false, code: e.code, message: e.message);
    } on Exception catch (e) {
      // Not a refusal this controller decided, so it reached here from
      // the gateway, the engine, or this device's own server calls.
      // Whichever it was, the sender asked for something well formed
      // and this endpoint could not do it, which is one code. The
      // message is rendered by whoever sent the command, so an API
      // failure travels as itself rather than as a stringified
      // exception.
      bus.sendCommandResult(
        id,
        ok: false,
        code: 'endpoint-failed',
        message: e is WaxDeckApiException ? e.message : e.toString(),
      );
    }
  }

  /// A play with nothing behind it, which is what a play after a pause
  /// during live radio is: the pause let the station go, and there is
  /// no session and no queue to fall back on. Refused rather than
  /// answered `ok`, so the sender sees a button that did nothing as a
  /// button that did nothing.
  ///
  /// These go out over the socket to whoever sent the command, which
  /// words them in its own language by code; the message is for a log.
  _Refused _nothingToPlay() => const _Refused(
    'endpoint-idle',
    'there is nothing to play on this device',
  );

  /// Why a skip moved nothing: no local playback at all (an empty queue,
  /// or live radio holding the engine) is one thing, and an end of the
  /// queue is another.
  _Refused _nowhereToGo({required bool forward}) {
    if (queue.snapshot() == null) {
      return const _Refused(
        'endpoint-idle',
        'nothing is playing on this device',
      );
    }
    return forward
        ? const _Refused('queue-end', 'already at the end of the queue')
        : const _Refused('queue-start', 'already at the start of the queue');
  }

  /// Sets the speed through the session where there is one, so a book
  /// timeline and the stored per-show speed are both accounted for, and
  /// straight at the engine where there is not.
  Future<void> _applyRate(double rate, {bool persist = true}) async {
    final session = queue.session;
    if (session == null) {
      await engine.setSpeed(rate);
      return;
    }
    await session.setSpeed(rate, persist: persist);
  }

  List<String> _pids(Map<String, Object?> frame) =>
      (frame['itemPids'] as List<dynamic>? ?? const [])
          .whereType<String>()
          .toList(growable: false);

  /// What a load's queue was built from; a `set-queue` never says.
  PlaybackQueueSource? _source(Map<String, Object?> frame) =>
      switch (frame['source']) {
        {'kind': final String kind} && final Map<String, Object?> source =>
          PlaybackQueueSource(
            kind: kind,
            label: source['label'] as String?,
            pid: source['pid'] as String?,
          ),
        _ => null,
      };

  Future<void> _activeSeek(Duration position) async {
    if (!await queue.seek(position)) {
      // The session announced the failure and is being let go; an ok
      // here would tell the remote its seek worked while this device
      // stands an error pane where the transport was.
      throw const _Refused(
        'endpoint-failed',
        'the seek could not load that part of the item',
      );
    }
  }

  /// This device handed its playback to another endpoint.
  ///
  /// Called by the picker once the create or the transfer has
  /// answered. It does what a routed `stop` would, and does not wait
  /// for one: the client that most needs a handoff is the one whose
  /// command bus is down, and no stop can reach it at all.
  Future<void> handedOff() async {
    mirrorSessionId = null;
    // First, so the queue emptying says nothing about playback that
    // carries on elsewhere.
    _stopReporting();
    queue.clear();
    await queue.stop();
  }

  /// Live radio took the engine.
  ///
  /// A station is not a session and does not travel: it plays on the
  /// device that tuned it. The item session this replaces is ended
  /// here rather than left standing, or another device would list a
  /// paused queue on this one as something to pull, and the picker
  /// would offer to transfer a queue the engine no longer plays.
  ///
  /// In this order: forget the id first, so the `stop` the server
  /// routes back as it ends the session falls foul of the session
  /// guard rather than releasing the station that just started.
  Future<void> onRadioTookEngine(WaxDeckRepository repository) async {
    final ending = mirrorSessionId;
    mirrorSessionId = null;
    _endedSessionId = null;
    _stopReporting();
    if (ending == null) return;
    try {
      await repository.deletePlaybackSession(ending);
    } on Exception {
      // Best effort. A session the server has already forgotten, or one
      // this client cannot reach, is not something a listener who just
      // tuned a station needs to hear about; the disconnect teardown
      // ends it either way.
    }
  }

  void dispose() {
    _disposed = true;
    _stopReporting();
    _queueSettle?.cancel();
    _playingSub?.cancel();
    _opening?.removeListener(_onTransport);
    endpointId.dispose();
  }
}

/// The verbs that belong to a session, as the contract lists them.
///
/// Everything but `load` and `set-queue`, which install the session
/// they name rather than acting on one already held - and an unknown
/// verb, which is answered as unknown rather than as somebody else's.
const _transportVerbs = <String>{
  'play',
  'pause',
  'stop',
  'next',
  'previous',
  'seek',
  'set-volume',
  'set-rate',
  'set-repeat',
  'set-shuffle',
};

/// A cmd-result this controller words itself: it knows both what
/// refused and that a controller is reading it, so it names the wire
/// code. Anything else that reaches the handler is a failure that
/// happened to this endpoint, and answers `endpoint-failed` - which is
/// why the gateway below it deals in exceptions and not in codes: the
/// media session shares it and has no wire to word.
class _Refused implements Exception {
  const _Refused(this.code, this.message);

  final String code;
  final String message;

  @override
  String toString() => '_Refused($code): $message';
}
