/// Keeping the covers pinned for offline at the version the server
/// serves, and pinning the cover of a download held with none.
library;

import 'dart:async';
import 'dart:math' as math;

import 'package:waxdeck_api/waxdeck_api.dart' show itemLookupCap;
import 'package:waxdeck_data/waxdeck_data.dart';

/// What fetching one size of a cover came to.
enum PinAnswer {
  /// The bytes are pinned.
  pinned,

  /// Nothing was asked, or what came was not kept: the item is not one
  /// the device holds any more, or the account signed out meanwhile.
  skipped,

  /// The server has no cover there now.
  gone,

  /// The server answered and would not give this cover: asked again at
  /// the next pass.
  refused,

  /// The server could not be asked, or would not hear this session.
  unanswered,
}

/// The art URL each of [pids] has now, by the pid asked: null for an
/// item with no cover, left out for one the server did not answer for.
/// At most [itemLookupCap] pids a call.
typedef CoverVersions = Future<Map<String, String?>> Function(
  List<String> pids,
);

/// The version an art URL names, null for an unversioned one.
String? coverVersionOf(String artUrl) =>
    Uri.tryParse(artUrl)?.queryParameters['v'];

/// Keeps the pinned covers at the version the server serves.
///
/// After the catalog moves ([request]), every pinned item is looked up,
/// [itemLookupCap] a request, and only a size whose pin names another
/// version than the answer's art URL is fetched again, under that URL.
/// An item answered with no cover has its pins dropped; one not answered
/// for (out of sight, or gone) keeps them. A download held with a size
/// unpinned ([want]) is looked up and fetched the same way, so one with
/// no cover costs no fetch.
///
/// One request at a time with [pace] between two. A lookup is a small
/// read and waits only for the server to be in reach; a fetch waits at
/// [gate]. The version each answer names is [servedVersion] until the
/// catalog moves again, so what draws a pinned item draws the cover the
/// server serves while its fetch waits, and is told through [landed]. A
/// lookup or fetch the server does not answer, a lookup with the server
/// out of reach, or a fetch the gate holds back, stops the pass, which is
/// made again from the top when the gate opens or [retryAfter] later;
/// what it already looked up or brought up to date asks nothing then. A
/// cover the server refuses keeps its pin until the next pass. Whether a
/// compare is owed is told to [remember], so a session that ends first
/// leaves it to the next start.
class PinRefresh {
  PinRefresh({
    required this._pins,
    required this._gate,
    this._reachable = _anywhere,
    required this._versions,
    required this._fetch,
    required this._drop,
    required this._remember,
    required this.rungs,
    this._landed,
    this.pace = const Duration(milliseconds: 250),
    this.retryAfter = const Duration(minutes: 2),
  });

  /// How many pins one read of them all takes at a time.
  static const int _page = 512;

  final ArtworkPinStore _pins;
  final TransferGate _gate;

  /// Whether the server is known to be reachable: a lookup waits for it.
  final bool Function() _reachable;
  static bool _anywhere() => true;

  final CoverVersions _versions;

  /// Fetches one size of a cover at the art URL given, and pins it.
  final Future<PinAnswer> Function(PinCursor at, String artUrl) _fetch;

  /// Drops the pins read for an item that has no cover now.
  final Future<void> Function(String pid, List<ArtworkPinRecord> pins) _drop;

  /// Told whether a compare is owed, each time that changes.
  final Future<void> Function(bool owed) _remember;

  /// Hears each pid whose pins a pass changed, once a pass.
  final void Function(String pid)? _landed;

  /// The sizes a cover is pinned at.
  final List<int> rungs;

  /// The least time between two requests.
  final Duration pace;

  /// How long a stopped pass waits before it is made again unprompted.
  final Duration retryAfter;

  /// Whether every pin is owed a compare, and how often the catalog has
  /// moved: a compare covers only the moves before it set out.
  bool _owed = false;
  int _moves = 0;

  /// Owed by [owe] and not yet [request]ed: no pass compares for it.
  bool _ahead = false;

  /// The downloads held, as [want] last named them.
  Set<String> _held = const <String>{};

  /// Those of them the server answered have no cover, until the catalog
  /// moves: not looked up again at every reach.
  final Set<String> _bare = <String>{};

  /// The art URL each item was last answered with, null for no cover.
  final Map<String, String?> _served = <String, String?>{};

  /// The items answered since the catalog last moved: not looked up
  /// again until it moves.
  final Set<String> _answered = <String>{};

  bool _running = false;

  /// Asked for while a pass was under way: one more follows it.
  bool _again = false;

  /// Moves when everything is dropped. A pass from before that goes no
  /// further than the step it is on.
  int _era = 0;
  bool _disposed = false;

  Future<void> _loop = Future<void>.value();

  /// A stopped pass's wait, which the gate opening ends.
  Timer? _waiting;
  StreamSubscription<bool>? _gateSaid;

  /// What the gate was last known to say, and how many words it has had.
  bool? _open;
  int _said = 0;

  /// Whether a request has been made, which the next waits [pace] behind.
  bool _asked = false;
  Completer<void>? _pausing;
  Timer? _paced;

  /// The catalog moved: every pin is compared with the server's version.
  /// During a pass this starts no second one; one more follows it.
  void request() {
    if (_disposed) return;
    _ahead = false;
    _moves++;
    // An item that had no cover may have one now.
    _bare.clear();
    _answered.clear();
    if (!_owed) {
      _owed = true;
      unawaited(_tell());
    }
    _go();
  }

  /// The catalog is moving: a compare is owed from now, and made at the
  /// [request] that follows. Nothing is asked here.
  void owe() {
    if (_disposed) return;
    _ahead = true;
    if (!_owed) {
      _owed = true;
      unawaited(_tell());
    }
  }

  /// [held] are every download there is: each with a size it has no pin
  /// at gets one. Which are held is not remembered across a restart:
  /// this says again.
  void want(Set<String> held) {
    if (_disposed) return;
    _held = Set<String>.of(held);
    _bare.retainAll(_held);
    _go();
  }

  /// Drops everything: nothing pinned or held is asked about any more,
  /// and no compare is owed.
  void forget() {
    _era++;
    _owed = false;
    _ahead = false;
    _held = const <String>{};
    _bare.clear();
    _served.clear();
    _answered.clear();
    _quiet();
  }

  /// The version of [pid]'s cover the server last named, null where it
  /// has named none or no cover.
  String? servedVersion(String pid) => switch (_served[pid]) {
    final artUrl? => coverVersionOf(artUrl),
    null => null,
  };

  /// Done when the pass is over or has stopped to wait.
  Future<void> get settled => _loop;

  void dispose() {
    _disposed = true;
    _era++;
    _quiet();
  }

  void _quiet() {
    _waiting?.cancel();
    _waiting = null;
    _paced?.cancel();
    _paced = null;
    _pausing?.complete();
    _pausing = null;
    unawaited(_gateSaid?.cancel());
    _gateSaid = null;
  }

  void _go() {
    if (_disposed) return;
    if (_running) {
      _again = true;
      return;
    }
    _waiting?.cancel();
    _waiting = null;
    // Listened to afresh each time: what the gate reads may have been
    // built since the last pass.
    unawaited(_gateSaid?.cancel());
    _gateSaid = _gate.changes.listen((open) {
      _said++;
      final was = _open;
      _open = open;
      // Only an opening is news: a new listener's first word repeats
      // what is known, or says what a stop from before any look did not.
      if (open && was == false && _waiting != null) _go();
    }, onError: (Object _) {});
    _running = true;
    _loop = _run();
  }

  Future<void> _run() async {
    final era = _era;
    bool gone() => _disposed || era != _era;
    _asked = false;
    try {
      do {
        _again = false;
        final moves = _moves;
        final compare = _owed && !_ahead;
        final todo = await _todo(compare);
        if (gone()) return;
        if (!await _pass(todo, gone) || gone()) return;
        if (compare && moves == _moves && !_ahead) {
          _owed = false;
          await _tell();
        }
      } while (!gone() && (_again || (_owed && !_ahead)));
      if (!gone()) {
        // Nothing to wait at the gate for.
        unawaited(_gateSaid?.cancel());
        _gateSaid = null;
      }
    } catch (_) {
      // The pin store, or an answer, could not be kept: made again later.
      if (!gone()) _wait();
    } finally {
      _running = false;
      // Asked for after everything was dropped, while this was finishing.
      if (era != _era && _again) _go();
    }
  }

  /// Every pinned item where [compare], and each held download with a
  /// size unpinned, with the pins each has.
  Future<Map<String, List<ArtworkPinRecord>>> _todo(bool compare) async {
    final todo = <String, List<ArtworkPinRecord>>{};
    if (!compare && _held.isEmpty) return todo;
    final pinned = <String, List<ArtworkPinRecord>>{};
    PinCursor? after;
    while (true) {
      final page = await _pins.pinsAfter(after, limit: _page);
      for (final pin in page) {
        (pinned[pin.pid] ??= <ArtworkPinRecord>[]).add(pin);
        after = (pid: pin.pid, sizePx: pin.sizePx);
      }
      if (page.length < _page) break;
    }
    if (compare) todo.addAll(pinned);
    for (final pid in _held) {
      if (_bare.contains(pid)) continue;
      final have = pinned[pid] ?? const <ArtworkPinRecord>[];
      if (rungs.every((rung) => have.any((pin) => pin.sizePx == rung))) {
        continue;
      }
      todo[pid] = have;
    }
    return todo;
  }

  /// Looks up each item in [todo] and brings its pins up to date. False
  /// where the pass stopped to wait, or was dropped.
  Future<bool> _pass(
    Map<String, List<ArtworkPinRecord>> todo,
    bool Function() gone,
  ) async {
    final pids = todo.keys.toList();
    // Whether the gate was looked at this pass, and whether it held a
    // fetch back: the lookups go on, the fetches wait.
    var looked = false;
    var held = false;
    for (var from = 0; from < pids.length; from += itemLookupCap) {
      final batch = pids.sublist(
        from,
        math.min(from + itemLookupCap, pids.length),
      );
      final ask = [
        for (final pid in batch)
          if (!_answered.contains(pid)) pid,
      ];
      // Those whose answer names another cover than before.
      final moved = <String>{};
      if (ask.isNotEmpty) {
        // Not worth a request that cannot be answered.
        if (!_reachable()) return _wait();
        await _next();
        if (gone()) return false;
        final Map<String, String?> now;
        try {
          now = await _versions(ask);
        } on Object {
          return gone() ? false : _wait();
        }
        if (gone()) return false;
        final asked = ask.toSet();
        for (final MapEntry(key: pid, value: artUrl) in now.entries) {
          if (!asked.contains(pid)) continue;
          final before = _served.containsKey(pid)
              ? _served[pid]
              : todo[pid]!.lastOrNull?.artUrl;
          if (artUrl != null &&
              coverVersionOf(artUrl) !=
                  (before == null ? null : coverVersionOf(before))) {
            moved.add(pid);
          }
          _served[pid] = artUrl;
          _answered.add(pid);
        }
      }
      for (final (at, pid) in batch.indexed) {
        // Not answered for: what is pinned stays.
        if (!_answered.contains(pid)) continue;
        final have = todo[pid]!;
        final artUrl = _served[pid];
        if (artUrl == null) {
          if (have.isEmpty) {
            _bare.add(pid);
            continue;
          }
          await _drop(pid, have);
          if (gone()) return false;
          _tellLanded(pid);
          continue;
        }
        final version = coverVersionOf(artUrl);
        var landed = false;
        for (final rung in rungs) {
          final pin = have.where((pin) => pin.sizePx == rung).firstOrNull;
          if (pin != null && coverVersionOf(pin.artUrl) == version) continue;
          if (!held && !looked) {
            looked = true;
            await _look();
            if (gone()) return false;
          }
          if (held || _open != true) {
            held = true;
            break;
          }
          await _next();
          if (gone()) return false;
          final answer = await _fetch((pid: pid, sizePx: rung), artUrl);
          if (gone()) return false;
          if (answer == PinAnswer.pinned) landed = true;
          if (answer == PinAnswer.unanswered) {
            for (final told in [pid, ...batch.skip(at + 1)]) {
              if ((told == pid && landed) ||
                  (moved.contains(told) && todo[told]!.isNotEmpty)) {
                _tellLanded(told);
              }
            }
            return _wait();
          }
        }
        // Held back with pins of another version: what draws it reads
        // the version served.
        if (landed || (moved.contains(pid) && have.isNotEmpty)) {
          _tellLanded(pid);
        }
      }
    }
    return held ? _wait() : true;
  }

  /// A full look at the gate. A word said while it was being asked is
  /// newer.
  Future<bool> _look() async {
    final said = _said;
    final open = await _gate.isOpen();
    if (_said == said) _open = open;
    return _open == true;
  }

  /// Stops the pass, to be made again [retryAfter] later or when the
  /// gate opens. False, for the pass to answer with.
  bool _wait() {
    if (_disposed) return false;
    _waiting?.cancel();
    _waiting = Timer(retryAfter, () {
      _waiting = null;
      _go();
    });
    return false;
  }

  /// Waits [pace] after the request before.
  Future<void> _next() async {
    if (_asked) await _pause();
    _asked = true;
  }

  Future<void> _pause() {
    final pausing = _pausing = Completer<void>();
    _paced = Timer(pace, () {
      _paced = null;
      _pausing = null;
      pausing.complete();
    });
    return pausing.future;
  }

  void _tellLanded(String pid) {
    try {
      _landed?.call(pid);
    } catch (_) {
      // What hears it may be gone, a container torn down.
    }
  }

  Future<void> _tell() async {
    try {
      await _remember(_owed);
    } catch (_) {
      // A compare that cannot be remembered is owed for the session.
    }
  }
}

/// What holds the pinned covers' fetches back: the server out of reach,
/// the network the download setting does not allow, a download in
/// flight, or playback waiting on the network. Background work with
/// nobody waiting for it yields to all four.
class PinRefreshGate implements TransferGate {
  PinRefreshGate({
    required this._reachable,
    required this._playbackWaiting,
    required this._transfers,
    required this._downloading,
    required this._moved,
  });

  final bool Function() _reachable;
  final bool Function() _playbackWaiting;

  /// The gate downloads themselves wait at.
  final TransferGate Function() _transfers;
  final Future<bool> Function() _downloading;

  /// Streams that say one of the others may have moved.
  final List<Stream<void>> Function() _moved;

  @override
  Future<bool> isOpen() async {
    try {
      if (!_reachable() || _playbackWaiting()) return false;
      if (!await _transfers().isOpen()) return false;
      return !await _downloading();
    } catch (_) {
      // Read off providers that may be gone: shut is the safe answer.
      return false;
    }
  }

  @override
  Stream<bool> get changes {
    final heard = <StreamSubscription<Object?>>[];
    late final StreamController<bool> out;
    // Only the latest answer is said, as the wifi gate's is.
    var asked = 0;
    Future<void> say() async {
      final ask = ++asked;
      final open = await isOpen();
      if (ask == asked && !out.isClosed) out.add(open);
    }

    out = StreamController<bool>(
      onListen: () {
        try {
          for (final stream in <Stream<Object?>>[
            ..._moved(),
            _transfers().changes,
          ]) {
            heard.add(
              stream.listen((_) => unawaited(say()), onError: (Object _) {}),
            );
          }
        } catch (_) {
          // Nothing to hear from: a stopped pass is made again
          // [PinRefresh.retryAfter] later.
          unawaited(out.close());
        }
      },
      onCancel: () => Future.wait([for (final sub in heard) sub.cancel()]),
    );
    return out.stream.distinct();
  }
}

/// The moments a download starts or stops moving, out of a manager's
/// progress: the only ones that can shut the gate or open it. The rest
/// (a transfer reporting how far it has got) would have the gate asked
/// as often as the transfers report.
Stream<void> downloadTurns(Stream<DownloadProgress> progress) {
  final moving = <String>{};
  return progress.where((event) {
    if (event.complete || event.failed || event.stopped || event.paused) {
      moving.remove(event.pid);
      return true;
    }
    return moving.add(event.pid);
  });
}
