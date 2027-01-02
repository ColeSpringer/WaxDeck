import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import '../queue/queue_state.dart';
import 'playback_session.dart';

/// How many members one mint covers. The server takes 500, but a
/// timeline is immutable and every edit past its end costs another
/// mint, so a long queue is rendered in runs: one reload every fifty
/// tracks against a render the server has to hold for the whole queue's
/// duration.
const int kTimelineMembers = 50;

/// How far ahead of its seam a track is still moved to a rendering with other
/// seams: about what the load takes.
const kTakeOverLead = Duration(seconds: 1);

/// How long before a rendered queue would run on into what is not to be heard
/// the item playing is given a stream of its own. Long enough for that to
/// load, short enough for a queue just edited to have been rendered anew.
const Duration kPlayOutLead = Duration(seconds: 3);

/// One minted timeline and the queue entries it was minted for.
///
/// Queue ids rather than pids: the same pid can sit in a queue twice,
/// and what a member has to answer is "is *this* entry the one playing",
/// which only the id can.
class _Minted {
  const _Minted(this.media, this.queueIds, this.pid, this.server, this.fade);

  final TimelineMedia media;
  final List<String> queueIds;

  /// The rendering's own id, for handing its transcode slot back when
  /// this stops being played. Null from a server that mints none.
  final String? pid;

  /// Who minted it, and so who the slot goes back to.
  final WaxDeckRepository server;

  /// The crossfade it was asked for with, in seconds.
  final double fade;

  int indexOf(String queueId) => queueIds.indexOf(queueId);

  /// How long the entry [queueId] is heard under the one after it, fading out:
  /// none where the two join, nor where the stream ends with it.
  int fadesOutMs(String queueId) => media.fadesInMs(indexOf(queueId) + 1);

  /// Whether [other] goes on from [queueId] as this does, to the end of this
  /// one: the same entries, passing into each other alike.
  bool goesOnLike(_Minted other, String queueId) {
    final here = indexOf(queueId);
    final there = other.indexOf(queueId);
    if (here < 0 || there < 0) return false;
    final rest = queueIds.sublist(here);
    return listEquals(
          rest,
          other.queueIds.skip(there).take(rest.length).toList(),
        ) &&
        rest.every((id) => fadesOutMs(id) == other.fadesOutMs(id));
  }

  /// Whether [without] took an entry out.
  bool get holdsOutdated => queueIds.contains('');

  /// The same rendering, holding none of the entries [gone] any more.
  _Minted without(Set<String> gone) => _Minted(
    media,
    [for (final id in queueIds) gone.contains(id) ? '' : id],
    pid,
    server,
    fade,
  );

  /// The same rendering, for a listener who now asks for a fade of [seconds].
  _Minted askedFor(double seconds) =>
      _Minted(media, queueIds, pid, server, seconds);
}

/// Keeps a queue rendered as one gapless stream, and hands the player
/// the member it should be playing.
///
/// Owned by the now-playing controller, which is the only thing that
/// knows when a start, a crossing, or a queue edit happened. The feeder
/// itself holds one loaded timeline, at most one freshly minted
/// replacement waiting for a seam to swap at, and the reason it gave up
/// when a server cannot render one at all.
///
/// Nothing here ever reloads mid-track except a timeline that stopped being
/// servable, one whose seams the listener changed, and one that would fade the
/// track playing out for longer or shorter than what an edit put after it asks
/// for. Any other queue edit mints a replacement and waits: the listener hears
/// the swap at the seam they were going to hear anyway.
class TimelineFeeder {
  TimelineFeeder({
    required this.repository,
    required this.queue,
    required this.engine,
    required this.enabled,
    required this.crossfadeSeconds,
    required this.maxBitrateKbps,
    required this.resolve,
    required this.standing,
    this.onStatus,
    this.onRefusal,
    this.onRendered,
    this.onReshaped,
    this.remintDelay = const Duration(milliseconds: 750),
    this.measuringDelay = const Duration(seconds: 3),
  });

  /// Read at each mint rather than held: the controller that owns this is
  /// built before a native install has a server, and outlives a change of
  /// one.
  final WaxDeckRepository Function() repository;
  final AudioEnginePort engine;

  /// Whether the listener's music runs on from track to track, gaplessly or
  /// in a crossfade, which is what a rendering is for.
  final bool Function() enabled;

  /// The listener's queue as it stands: a rendering is of what it was when
  /// that was asked for, and is held against what it is by then.
  final QueueState Function() queue;

  /// How long a track is to fade into the next, zero for not. The server says
  /// which seams get how much of it.
  final double Function() crossfadeSeconds;

  /// The quality ceiling this listener chose, null for unlimited. Not
  /// sent to the mint - a timeline has no bitrate parameter - but
  /// applied to the formats offered, because asking for lossless is
  /// how a rendering gets to be lossless.
  final int? Function() maxBitrateKbps;

  /// Resolves a queue pid to its summary, so a run stops where the
  /// music does. The controller's own resolver, cache included.
  final Future<ItemSummary?> Function(String pid) resolve;

  /// The entry playing, and how far into it playback is.
  final ({String queueId, Duration position})? Function() standing;

  /// Told what to say about gapless on this device: null when it is
  /// working, a reason when it is not.
  final void Function(String? reason)? onStatus;

  /// The server's cap turned a rendering down: at the mint, where the
  /// queue plays one track at a time instead ([midStream] false), or
  /// partway through, where playback stopped. Told as it happens, not
  /// per track, so the listener hears it once.
  final void Function(String code, {required bool midStream})? onRefusal;

  /// The server made a rendering, so what [onRefusal] told of is over.
  final void Function()? onRendered;

  /// A rendering that passes out of the item playing as is now wanted is here,
  /// and that is to go on in it from where it stands, which [slotFor] then
  /// answers.
  final void Function()? onReshaped;

  /// How long a queue edit settles before a replacement is minted. A
  /// drag across a queue screen is many edits, and each one would
  /// otherwise cost a render.
  final Duration remintDelay;

  /// How long to wait before asking again while the server measures.
  /// Re-requesting is the poll: the contract says a mint answers
  /// immediately once measurement finishes.
  final Duration measuringDelay;

  _Minted? _loaded;
  _Minted? _pending;

  /// A rendering a promote handed off, held until the one that replaced
  /// it is being fetched. See the promote in [slotFor].
  _Minted? _handedOff;

  Timer? _retry;

  /// The mints that are out, each with the entries [outdate] named since it
  /// was asked for, which the server renders by what it knew then. A
  /// replacement waits for them; what is to play now does not, and makes them
  /// stale ([_starts]).
  final _mints = <Set<String>>[];
  int _starts = 0;

  /// Bumped by every teardown. A mint already awaiting cannot be
  /// cancelled, so the callback that installed it compares this and
  /// hands the rendering back instead of storing it somewhere nothing
  /// will ever look again.
  int _generation = 0;

  /// The queue id a replacement is being minted to reach. Asked once
  /// per entry: an entry no timeline can hold - a podcast, a book, an
  /// item the server refuses - will not become one, and re-asking on
  /// every position tick would be a render a second for the rest of the
  /// track.
  String? _wanted;

  /// How often the seams were changed ([reshape]): a mint begun before that is
  /// of the old ones.
  int _shape = 0;

  /// Whether a listener whose track plays on its own chose to have the queue
  /// rendered, and that has not been taken up yet.
  bool _chosen = false;

  /// Whether what is minted next is for the item playing to go on in at once.
  bool get _takesUp {
    final loaded = _loaded;
    return loaded == null ? _chosen : loaded.fade != crossfadeSeconds();
  }

  /// How loud the queue is rendered and the entries it last was for, kept past
  /// their rendering: a skip that begins another is not to change it.
  ({Set<String> entries, double gainDb})? _level;

  /// What was last said about gapless on this device, so the same
  /// answer is not published twice.
  String? _reason;

  /// Whether to stop asking for the life of this container. Set when an
  /// answer is about this pair of ends rather than about a queue - a
  /// server that renders no timelines, a browser that plays none, a
  /// server whose renderings this browser cannot decode - since asking
  /// again every track would be a request per track for an answer that
  /// will not change.
  bool _off = false;

  /// Whether the engine can play a timeline at all, once it has been
  /// asked. Null until the first music start, because the answer costs
  /// a script fetch and a listener who never plays music never pays it.
  bool? _engineReady;

  TimelineAudioEngine? get _timelineEngine {
    final engine = this.engine;
    return engine is TimelineAudioEngine ? engine : null;
  }

  /// Whether this session is playing a member rather than its own
  /// stream, which is what decides who arms the next item.
  bool holds(PlaybackSession session) =>
      _loaded != null && session.timeline != null;

  /// Whether a start of [item] would ask for a timeline, so that preparing
  /// it any other way would keep it off one.
  bool takes(ItemSummary item) => _admits(item);

  /// The member [entry] should start on, minting a timeline for it when
  /// nothing loaded holds it, or holds it only with the track before it
  /// fading out there: a start is a cut. Null means the ordinary per-item
  /// path: the listener's music has a pause between tracks, the engine plays
  /// no timelines, no timeline can hold the item, or a mint was refused.
  Future<TimelineSlot?> slotFor(QueueEntry entry, ItemSummary item) async {
    final start = ++_starts;
    // The start itself asks for the seams wanted now.
    _chosen = false;
    _flushHandedOff();
    if (!_admits(item)) {
      if (!enabled()) _retire();
      return null;
    }
    final generation = _generation;
    if (!await _engineCanPlay()) return null;
    // What is playing goes first, where its seams are still the ones asked
    // for. Then a replacement minted while it played on: if this start
    // landed on that, it is simply the timeline now.
    final held = _slotIn(_loaded, entry, start: true);
    if (held != null && !_isReplaced(entry)) return held;
    final promoted = _slotIn(_pending, entry, start: true);
    if (promoted != null) {
      // Handed off rather than let go of. The caller loads the promoted
      // rendering after this returns, and a slot is per listener: a
      // release only reaches the gate when none of this listener's
      // renderings has been fetched inside the idle minute, and a
      // replacement minted a track ago is exactly that. Letting the
      // outgoing one go here would put the slot back before the new
      // stream asks for its first fragment, which on a full server is a
      // refusal the player is told not to recover from.
      _handedOff = _loaded;
      _loaded = _pending;
      _pending = null;
      _forgetRemint();
      return promoted;
    }
    var minted = await _mintFrom(queue(), entry);
    if (minted != null &&
        minted.indexOf(entry.queueId) < 0 &&
        generation == _generation &&
        start == _starts) {
      // Given another stretch of its file while this start waited for it.
      _replace(minted, _loaded);
      minted = await _mintFrom(queue(), entry);
    }
    if (minted == null) {
      // Of the old seams, where there is no other.
      return start == _starts ? _slotIn(_loaded, entry, start: true) : null;
    }
    if (generation != _generation || start != _starts) {
      // Cleared while the mint was out (a station took the engine, the
      // queue stopped), or skipped past: the start it was for is gone, so
      // is its slot.
      _replace(minted, _loaded);
      return null;
    }
    _releaseAll([_loaded, _pending], keeping: minted);
    _loaded = minted;
    _pending = null;
    _forgetRemint();
    return _slotIn(minted, entry);
  }

  /// Whether [entry], on the loaded rendering, is to go on in another: the
  /// listener chose other seams, or the one waiting passes out of it otherwise.
  bool _isReplaced(QueueEntry entry) {
    final loaded = _loaded!;
    final pending = _pending;
    return loaded.fade != crossfadeSeconds() ||
        pending != null &&
            pending.indexOf(entry.queueId) >= 0 &&
            pending.fadesOutMs(entry.queueId) !=
                loaded.fadesOutMs(entry.queueId);
  }

  /// Lets go of a re-mint that waits, which is of the queue before what now
  /// plays was rendered.
  void _forgetRemint() {
    _retry?.cancel();
    _retry = null;
    _chosen = false;
  }

  /// The member [entry] is on the loaded timeline, without minting.
  /// What a crossing needs: the stream is already playing it.
  TimelineSlot? slotAt(QueueEntry entry) {
    _flushHandedOff();
    return _slotIn(_loaded, entry);
  }

  /// The start this feeder handed a slot to is loaded and fetching.
  ///
  /// Which is when a rendering a promote handed off can go back: the
  /// stream that replaced it is holding the slot itself now, so the
  /// release cannot leave the listener with none.
  void started() => _flushHandedOff();

  /// Lets go of a rendering handed off by a promote, now that the one
  /// that replaced it is being fetched.
  void _flushHandedOff() {
    final gone = _handedOff;
    _handedOff = null;
    _replace(gone, _loaded);
  }

  /// The next member as the controller's preload record, so a crossing
  /// knows what it crossed into.
  ///
  /// Answers from the loaded timeline in the ordinary case and from a
  /// pending replacement when the queue's tail moved; when neither
  /// holds the next entry it arms nothing and asks for a replacement,
  /// which lands well before the seam unless the edit was made in the
  /// last moment of a track. An edit taken back leaves nothing of itself.
  Future<({QueueEntry entry, PlayInfo info})?> armNext() async {
    // The caller arms the next member once the start it just asked for
    // has loaded, which is where a promote's hand-off is safe to let
    // go of: the new stream is fetching and holding the slot itself.
    _flushHandedOff();
    final loaded = _loaded;
    final engine = _timelineEngine;
    if (loaded == null || engine == null) return null;
    final next = queue().nextEntry;
    if (next == null) {
      _wanted = null;
      return null;
    }
    final ahead = _slotAhead(loaded, engine.currentMember, next);
    if (ahead != null) {
      _wanted = null;
      if (_takesUp) {
        // Still of the old seams ([reshape]): what was to replace it could not
        // be had, or came too late in the track before, and is asked for again.
        _scheduleRemint();
      } else {
        _forgetRemint();
        _replace(_pending, loaded);
        _pending = null;
      }
      return (entry: next, info: _infoFor(next.pid, ahead));
    }
    // A replacement is a different stream, swapped in at the seam the
    // outgoing one reaches.
    final swapped = _slotAfter(loaded, engine.currentMember, next);
    if (swapped != null) {
      _wanted = null;
      if (!_takesUp) _forgetRemint();
      return (entry: next, info: _infoFor(next.pid, swapped));
    }
    if (_wanted == next.queueId) return null;
    _wanted = next.queueId;
    // A next item no timeline can hold - a podcast, a book - is not worth a
    // render: the run would stop before it and hand back the rendering
    // already loaded. Resolved rather than assumed, and cached by the
    // resolver, so this costs nothing after the first tick.
    final item = await resolve(next.pid);
    if (item == null || !_holds(item)) return null;
    _scheduleRemint();
    return null;
  }

  /// The member [next] is on [loaded], where that runs into it from member
  /// [playing], which is the only one a crossing can be about. Looking the
  /// next entry up anywhere on the timeline armed a member the stream would
  /// not reach for minutes: remove the track between two others and the
  /// crossing into the removed one arrives labelled as the track after it, so
  /// the deck, the media session and the listen report all name something the
  /// listener is not hearing.
  TimelineSlot? _slotAhead(_Minted loaded, int playing, QueueEntry next) =>
      playing + 1 < loaded.queueIds.length &&
          loaded.queueIds[playing + 1] == next.queueId
      ? TimelineSlot(loaded.media, playing + 1)
      : null;

  /// The member [next] is on the replacement waiting, where that goes on from
  /// member [playing] of [loaded] as this passes out of it. Where one of the two
  /// fades for longer, the end of the track playing would be heard twice, or not
  /// at all; and what fades out under [next] has to be that track.
  TimelineSlot? _slotAfter(_Minted loaded, int playing, QueueEntry next) {
    final slot = _slotIn(_pending, next);
    if (slot == null) return null;
    final fades = slot.fadesInMs;
    if (fades != loaded.media.fadesInMs(playing + 1)) return null;
    return fades == 0 ||
            _pending!.queueIds[slot.member - 1] == loaded.queueIds[playing]
        ? slot
        : null;
  }

  /// The seam the loaded stream comes to next: how far off it is, and whether
  /// the member after it fades in over the end of the one playing. Null where
  /// the stream ends with that one.
  ({Duration left, bool fades})? get seamAhead {
    final media = _loaded?.media;
    final engine = _timelineEngine;
    if (media == null || engine?.loadedTimeline?.url != media.url) return null;
    final member = engine!.currentMember;
    if (member + 1 >= media.members.length) return null;
    final seam = media.memberPosition(member, media.seamMs(member));
    return (
      left: Duration(milliseconds: seam) - engine.position,
      fades: TimelineSlot(media, member + 1).fadesInMs > 0,
    );
  }

  /// The listener chose other seams: the queue is minted with those from the
  /// entry playing on, in a rendering or on its own, and that goes on in it
  /// from where it stands ([onReshaped]). Changed back before that, what plays
  /// is right again. Answers whether a replacement was let go of, and with it
  /// what [armNext] found on it.
  bool reshape() {
    if (_off || _timelineEngine == null) return false;
    final loaded = _loaded;
    _shape++;
    _forgetRemint();
    final dropped = _pending != null;
    _replace(_pending, loaded);
    _pending = null;
    // An entry waiting for a replacement asks for it again.
    _wanted = null;
    if (enabled() && queue().nextEntry != null) {
      _chosen = loaded == null;
      if (_takesUp) _scheduleRemint();
    }
    return dropped;
  }

  /// Whether the item playing can go on in [minted] from where it stands: it
  /// begins with that item, has one after it, and the seam is further off than
  /// [lead], in it and in the rendering playing. At the seam it would be too
  /// late: with another fade, the end of the track before would be heard twice,
  /// or not at all.
  bool _takesOver(_Minted minted, Duration lead) {
    final at = standing();
    if (at == null ||
        minted.queueIds.length < 2 ||
        minted.queueIds.first != at.queueId) {
      return false;
    }
    final loaded = _loaded;
    final engine = _timelineEngine;
    // Crossed into the next one, which is yet to be told.
    if (loaded != null &&
        engine?.loadedTimeline?.url == loaded.media.url &&
        loaded.queueIds[engine!.currentMember] != at.queueId) {
      return false;
    }
    final left = Duration(milliseconds: minted.media.seamMs(0)) - at.position;
    return left > lead && (seamAhead?.left ?? left) > lead;
  }

  /// The entries of [pid] play another stretch of their file than they were
  /// rendered with: nothing held has them any more, as if the queue had been
  /// edited there. One that plays is minted anew as its session asks.
  void outdate(String pid) {
    final gone = {
      for (final entry in queue().entries)
        if (entry.pid == pid) entry.queueId,
    };
    _loaded = _loaded?.without(gone);
    _pending = _pending?.without(gone);
    for (final outdated in _mints) {
      outdated.addAll(gone);
    }
    _wanted = null;
  }

  /// How long the track before the one playing is still heard, fading out.
  Duration get fadeLeft {
    final media = _loaded?.media;
    final engine = _timelineEngine;
    if (media == null || engine?.loadedTimeline?.url != media.url) {
      return Duration.zero;
    }
    final fades = TimelineSlot(media, engine!.currentMember).fadesInMs;
    return Duration(milliseconds: fades) - engine.position;
  }

  /// Puts the stream back at the head of the member it has just run
  /// into the far side of.
  ///
  /// A timeline holds the whole queue, so an item ending is a position
  /// passing a number rather than a stream stopping - and a lap of
  /// repeat one has no next entry to arm, so the seam arrives with
  /// nothing to cross into and the listener hears the head of the track
  /// after theirs. Rewound before the queue is told anything; the
  /// restart that follows is the ordinary repeat. A member that fades in is
  /// started on a stream of its own, and is silent until that has loaded.
  void rewindMember() {
    final loaded = _loaded;
    final engine = _timelineEngine;
    if (loaded == null || engine == null) return;
    // Only when the stream playing is that timeline. A run that ended
    // at a podcast leaves the record standing while the ordinary path
    // plays, and a seam there is an item ending, not a member crossing.
    if (engine.loadedTimeline?.url != loaded.media.url) return;
    final back = engine.currentMember - 1;
    if (back < 0) return;
    unawaited(
      TimelineSlot(loaded.media, back).fadesInMs > 0
          ? engine.pause()
          : engine.seekToMember(back, Duration.zero),
    );
  }

  /// Silences the stream that ran on into a member the queue no longer has
  /// next, until what it does have has loaded over it.
  void silenceStray() {
    final engine = _timelineEngine;
    if (_plays(_loaded)) unawaited(engine!.pause());
  }

  /// Whether [held] is what the engine plays.
  bool _plays(_Minted? held) =>
      held != null && _timelineEngine?.loadedTimeline?.url == held.media.url;

  /// Swaps to a replacement timeline as the crossing into [entry]
  /// settles. Playback is running and stays running: this is the one
  /// load that must not pause first.
  ///
  /// False when there is nothing of [entry] to adopt and the caller has to
  /// start it: the swap failed, and as a replacement always has a new URL the
  /// load tore the outgoing stream down before it began, or the replacement
  /// does not go on from what was just heard.
  Future<bool> settleSwap(QueueEntry entry) async {
    final pending = _pending;
    final engine = _timelineEngine;
    if (pending == null || engine == null) return true;
    final outgoing = _loaded;
    final crossed = _plays(outgoing);
    // The stream playing ran into it by itself: the edit was taken back.
    if (crossed && outgoing!.queueIds[engine.currentMember] == entry.queueId) {
      return true;
    }
    final slot = crossed
        ? _slotAfter(outgoing!, engine.currentMember - 1, entry)
        : _slotIn(pending, entry);
    if (slot == null) {
      if (crossed) silenceStray();
      return !crossed;
    }
    _pending = null;
    _loaded = pending;
    try {
      await engine.loadTimeline(
        pending.media,
        member: slot.member,
        // Where the track before is still fading out under it, that is where
        // the listener stands. One joined to it is heard from its head.
        position: slot.fadesInMs > 0 ? engine.position : Duration.zero,
        play: true,
      );
      // After the load, not before it: until this returns the outgoing
      // stream may still be the one playing, and handing its slot back
      // early leaves it fetching against a cap it no longer counts
      // towards.
      _replace(outgoing, pending);
      return true;
    } on Object catch (error) {
      debugPrint('timeline swap failed: $error');
      // A replacement always has a new URL, so the load tore the
      // outgoing stream down before it began: neither rendering is
      // playing and both go back.
      _replace(outgoing, null);
      _release(pending);
      _loaded = null;
      return false;
    }
  }

  /// Re-mints and reloads a timeline that stopped being servable, at
  /// the position it stood at. The one mid-track reload.
  ///
  /// False when nothing was recovered, and the caller owes the listener
  /// a start on the ordinary path: the stream that was playing is gone
  /// either way, so a silent return here is silence.
  Future<bool> onLost(PlaybackSession? session, {required bool resume}) async {
    final entry = queue().currentEntry;
    if (session == null || entry == null) {
      clear();
      return false;
    }
    // A stream can outlive the reason it exists: the listener goes to
    // Standard, or a server says it renders none, while a timeline loaded
    // earlier plays on to the end of its track. Losing that one is not a
    // reason to mint another.
    if (_off || !enabled()) {
      clear();
      return false;
    }
    final outgoing = <_Minted?>[_loaded, _pending];
    _loaded = null;
    _pending = null;
    _forgetRemint();
    final generation = _generation;
    _starts++;
    // After the mint rather than before it, so the pid it answers is
    // known: a re-mint of a queue the server still holds answers the
    // same one.
    final minted = await _mintFrom(queue(), entry);
    if (generation != _generation) {
      // Cleared while the mint was out (a station took the engine, the
      // queue stopped), so none of these is anybody's to play.
      _releaseAll(<_Minted?>[...outgoing, minted]);
      return false;
    }
    for (final gone in outgoing) {
      _replace(gone, minted);
    }
    final slot = _slotIn(minted, entry);
    if (minted == null || slot == null) {
      // The mint may have landed while the queue moved out from under
      // it, which leaves a rendering listing this listener and a slot
      // taken for a stream nothing will ever fetch.
      _release(minted);
      return false;
    }
    _loaded = minted;
    try {
      await session.reloadTimeline(slot, resume: resume);
      return true;
    } on Object catch (error) {
      debugPrint('timeline reload failed: $error');
      _release(_loaded);
      _loaded = null;
      return false;
    }
  }

  /// A refusal met mid-stream. Nothing to fall back to - the ordinary
  /// path sits under the same limit - so the reason is published and
  /// the stream stays where it stopped.
  void onRefused(String code) {
    onRefusal?.call(code, midStream: true);
    _say(code);
  }

  /// A rendering refused at its first fetch, before anything played.
  /// The start falls to the ordinary path, as a refusal at the mint has
  /// it do, so the server's cap is said the way that one is.
  void onLoadRefused(StreamRefusal refusal) {
    final code = refusal.code;
    if (refusal.status == 429 && code != null) _busy(code);
  }

  /// The listener chose anew how music passes on: that the server was too
  /// busy for what they had before says nothing about it. What these two
  /// ends cannot do at all stays said.
  void chosenAnew() {
    if (!_off) _say(null);
  }

  /// The queue plays one track at a time because the server's transcode
  /// limit turned a rendering down. Said once, not per track.
  void _busy(String code) {
    if (_reason != code) onRefusal?.call(code, midStream: false);
    _say(code);
  }

  /// Lets go of the renderings of a listener who no longer has any: the
  /// start that follows plays the item on its own, and the one playing until
  /// it does goes back once that has loaded ([started]).
  void _retire() {
    _forgetRemint();
    _replace(_pending, _loaded);
    _pending = null;
    _handedOff = _loaded;
    _loaded = null;
    _wanted = null;
  }

  /// Drops everything. The engine is stopped by whoever called this.
  void clear() {
    _generation++;
    _forgetRemint();
    _releaseAll([_handedOff, _loaded, _pending]);
    _handedOff = null;
    _loaded = null;
    _pending = null;
    _wanted = null;
  }

  /// The rendering currently playing, or null when none is.
  String? get loadedPid => _loaded?.pid;

  /// Every rendering this feeder is holding, for a client that has to
  /// release them somewhere the feeder is not around to: a browser tab
  /// closing sends them on the exit path.
  ///
  /// All of them, not only the one playing. A queue edit mints a
  /// replacement the server already counts this listener as being on,
  /// and a slot is per listener: releasing the playing one alone leaves
  /// the replacement holding it, and the release then does nothing at
  /// all because the server can still see a live rendering of theirs.
  List<String> get heldPids {
    final out = <String>[];
    for (final held in [_loaded, _pending, _handedOff]) {
      final pid = held?.pid;
      if (pid != null && !out.contains(pid)) out.add(pid);
    }
    return out;
  }

  /// Lets go of one rendering in favour of another, handing the
  /// outgoing one's slot back.
  ///
  /// Not when the two are the same rendering: re-minting a queue the
  /// server still holds answers the same pid, and releasing that would
  /// take back the slot the new stream is about to fetch on. Every
  /// place that stops holding a `_Minted` goes through here, because
  /// the server keeps counting a listener as listening until it hears
  /// otherwise - one dropped silently keeps the slot alive for the
  /// minute the release exists to save.
  void _replace(_Minted? outgoing, _Minted? incoming) {
    if (outgoing == null || outgoing.pid == incoming?.pid) return;
    _release(outgoing);
  }

  /// Hands back the transcode slot a rendering was holding. Fire and
  /// forget in both directions: the server's idle sweep releases it a
  /// minute later anyway, so this must never delay a teardown and a
  /// failure is not worth reporting.
  void _release(_Minted? minted) {
    if (minted != null) _releaseAt(minted.server, minted.pid);
  }

  /// Hands back everything named here, each rendering once and none of
  /// them [keeping]. A re-mint of a queue the server still holds answers
  /// the same pid, so two of these can name one rendering - and the
  /// second DELETE for it is a request for nothing, which is what
  /// [_replace]'s guard exists to avoid one transition at a time.
  void _releaseAll(Iterable<_Minted?> held, {_Minted? keeping}) {
    final done = <String>{?keeping?.pid};
    for (final one in held) {
      final pid = one?.pid;
      if (pid == null || !done.add(pid)) continue;
      _release(one);
    }
  }

  /// [_release] by pid, for a rendering [server] minted that never became
  /// a [_Minted] here.
  void _releaseAt(WaxDeckRepository server, String? pid) {
    if (pid == null) return;
    unawaited(server.releaseQueueTimeline(pid).catchError((Object _) {}));
  }

  /// Teardown, which is [clear]: a rendering dropped without a release
  /// keeps its slot for the idle minute, and on every platform but a
  /// browser tab this is the only teardown there is - there is no exit
  /// beacon anywhere else to send one.
  void dispose() => clear();

  /// Whether the engine can take a timeline at all, asked once.
  ///
  /// Ahead of the mint, never after it: a browser whose player library
  /// never arrived, or whose media source decodes none of the formats,
  /// answers false here having cost the listener nothing. Asked after
  /// the mint instead, the same browser spent a render and a transcode
  /// slot per music track and then failed the load, which the start
  /// path reads as a bad file and skips.
  Future<bool> _engineCanPlay() async {
    final engine = _timelineEngine;
    if (engine == null) return false;
    final known = _engineReady;
    if (known != null) return known;
    var ready = false;
    try {
      ready = await engine.prepareTimelines();
    } on Object catch (error) {
      debugPrint('timeline engine could not prepare: $error');
    }
    _engineReady = ready;
    if (!ready) _giveUp('gapless-unsupported');
    return ready;
  }

  /// Stops asking, for the life of this container, and says why.
  void _giveUp(String reason) {
    _off = true;
    _say(reason);
  }

  /// Publishes what to say about gapless here: a reason when it is not
  /// working, null when it is.
  ///
  /// Cleared as well as set, and only on a change. A refusal met once -
  /// the server's session cap, reached because somebody else was
  /// streaming - otherwise stood as "this server cannot render a queue
  /// as one stream" for the life of the container, long after the very
  /// next mint had succeeded.
  void _say(String? reason) {
    if (_reason == reason) return;
    _reason = reason;
    onStatus?.call(reason);
  }

  bool _admits(ItemSummary item) {
    if (_off || !enabled()) return false;
    if (_timelineEngine == null) return false;
    if (_engineReady == false) return false;
    return _holds(item);
  }

  /// Whether a rendering can have [item] in it.
  ///
  /// Music only: spoken word carries per-item speed and trimming that a seam
  /// inside one stream cannot apply, and a book rolls its parts inside one
  /// session already.
  bool _holds(ItemSummary item) => item.mediaType == MediaType.music;

  /// The decodable formats a listener who set a quality ceiling is
  /// asking for: the lossy ones. A ceiling is what a listener chose for
  /// this connection, and a whole queue rendered losslessly is the one
  /// thing they were choosing against - the single-item path already
  /// sends the same number and the server already honours it there.
  ///
  /// Only when something lossy survives: a browser that decodes nothing
  /// else is better served the rendering it can play than none at all.
  List<String>? _withinQuality(List<String>? formats) {
    if (formats == null || maxBitrateKbps() == null) return formats;
    final lossy = <String>[
      for (final f in formats)
        if (f != 'flac' && f != 'alac') f,
    ];
    return lossy.isEmpty ? formats : lossy;
  }

  /// The member [entry] is on [held], if it is; for a [start], only one that
  /// does not fade in.
  TimelineSlot? _slotIn(_Minted? held, QueueEntry entry, {bool start = false}) {
    if (held == null) return null;
    final member = held.indexOf(entry.queueId);
    if (member < 0) return null;
    final slot = TimelineSlot(held.media, member);
    return start && slot.fadesInMs > 0 ? null : slot;
  }

  /// What a member would have answered had it been resolved on its own.
  PlayInfo _infoFor(String pid, TimelineSlot slot) => PlayInfo(
    pid: pid,
    url: slot.media.url,
    mimeType: slot.media.mimeType,
    durationMs: slot.durationMs,
    seekable: true,
    expiresAt: slot.media.expiresAt,
  );

  /// Mints over the run of consecutive music entries beginning at
  /// [entry]. The run stops at the first thing a timeline cannot hold,
  /// so a podcast in the middle of a queue simply ends the render rather
  /// than refusing it.
  Future<_Minted?> _mintFrom(QueueState queue, QueueEntry entry) async {
    final start = queue.entries.indexWhere((e) => e.queueId == entry.queueId);
    if (start < 0) return null;
    final outdated = <String>{};
    _mints.add(outdated);
    final generation = _generation;
    try {
      final run = await _musicRun(queue, start);
      if (run.isEmpty) return null;
      final decodable = _withinQuality(
        _timelineEngine?.supportedTimelineFormats,
      );
      final server = repository();
      final fade = crossfadeSeconds();
      final level = _level;
      final leveled =
          level != null &&
          queue.entries.any((e) => level.entries.contains(e.queueId));
      final tl = await server.createQueueTimeline(
        <String>[for (final e in run) e.pid],
        crossfadeSeconds: fade,
        gainDb: leveled ? level.gainDb : null,
        formats: decodable,
      );
      _level = switch (tl.gainDb) {
        // The first of the queue's: one lowered since is only so for a loud
        // track in it.
        final gainDb? => (
          entries: {for (final e in run) e.queueId},
          gainDb: leveled ? level.gainDb : gainDb,
        ),
        null => null,
      };
      // What came back, not what was asked for. A server that can
      // produce none of them falls back to its own ladder and says so
      // in the answer, and playing that is silence with nothing to
      // explain it - which is the whole reason the format is reported.
      // Sticky, because the answer is about this pair of ends and will
      // not be different for the next queue.
      final rendered = tl.format;
      if (decodable != null &&
          decodable.isNotEmpty &&
          rendered != null &&
          rendered.isNotEmpty &&
          !decodable.contains(rendered)) {
        // The server minted it: a slot is taken and a rendering is
        // stashed listing this listener, for a stream this end cannot
        // play. Handing it straight back matters more here than
        // anywhere else, because what happens next is a progressive
        // stream per track and each of those wants a slot of its own -
        // at a cap of one, the next track is refused by the rendering
        // nobody is listening to.
        _releaseAt(server, tl.pid);
        _giveUp('gapless-format');
        return null;
      }
      _say(null);
      onRendered?.call();
      return _Minted(
        _mediaFrom(tl),
        <String>[for (final e in run) e.queueId],
        tl.pid,
        server,
        fade,
      ).without(outdated);
    } on WaxDeckApiException catch (e) {
      _handleMintRefusal(e, cleared: generation != _generation);
      return null;
    } on Object catch (error) {
      // Transport, or anything else nobody planned for: this start
      // takes the ordinary path and the next one asks again.
      debugPrint('timeline mint failed: $error');
      return null;
    } finally {
      _mints.remove(outdated);
    }
  }

  /// [cleared] when a [clear] came while the mint was out: the queue it
  /// asked about is nobody's any more.
  void _handleMintRefusal(WaxDeckApiException e, {required bool cleared}) {
    switch (e.statusCode) {
      case 501:
        // This server renders no timelines at all. Said once, and then
        // never asked again: the answer is about the server, not the
        // queue.
        _giveUp(e.code);
      case 202:
        // Member lengths are still being measured. This track plays the
        // ordinary way while the mint is asked for again; re-requesting
        // is the poll the contract describes, and the replacement is
        // swapped in at the next seam. Not for a cleared queue, whose
        // re-mint would hold a transcode slot nobody listens on.
        if (!cleared) _scheduleRemint(delay: measuringDelay);
      case 429:
        // The server's transcode limit, met at the mint. Not sticky -
        // it is about how busy the server is, not about this queue -
        // but said, because a choice that does nothing has to explain
        // itself. The next mint that lands clears it. Not said for a
        // cleared queue, which nothing plays any more.
        if (!cleared) _busy(e.code);
      default:
        // A queue this server cannot render as one stream (409): the
        // ordinary path plays it and a different queue may well mint.
        debugPrint('timeline mint refused: ${e.code}');
    }
  }

  void _scheduleRemint({Duration? delay}) {
    if (_off) return;
    _retry?.cancel();
    final generation = _generation;
    var wait = delay ?? remintDelay;
    if (fadeLeft > wait) wait = fadeLeft;
    _retry = Timer(wait, () async {
      _retry = null;
      final queue = this.queue();
      final entry = queue.currentEntry;
      // Of an answer to a mint made before the listener wanted none.
      if (entry == null || !enabled()) return;
      // One at a time, and the one out may be of what this replaces. What
      // takes over at once would cut off a track still fading out, which it is
      // for as long as it is paused there.
      if (_mints.isNotEmpty || fadeLeft > Duration.zero) {
        _scheduleRemint();
        return;
      }
      final shape = _shape;
      final starts = _starts;
      // What plays to its end where it is has no place on the replacement,
      // which begins with what follows it. What fades out there is on it too:
      // they meet in the same fade, or it goes on in the new one at once.
      final onward =
          !_takesUp && (_loaded?.fadesOutMs(entry.queueId) ?? 0) == 0;
      final from = onward ? queue.nextEntry : entry;
      if (from == null) return;
      if (!await _engineCanPlay()) return;
      final minted = await _mintFrom(queue, from);
      if (minted == null) return;
      if (generation != _generation) {
        // Stopped, or torn down, while the mint was in flight.
        // Cancelling the timer cannot reach an await that had already
        // begun, and installing here would leave a rendering the server
        // already counts this listener as being on with nothing left to
        // hand it back - on the web the exit beacon has fired by now,
        // so the idle sweep is the only thing that would.
        _release(minted);
        return;
      }
      if (shape != _shape || starts != _starts) {
        // The change has asked for its own, or wants none, and what was
        // started meanwhile is of the queue as it was then.
        _replace(minted, _loaded);
        return;
      }
      final next = this.queue().nextEntry?.queueId;
      if (minted.queueIds.elementAtOrNull(onward ? 0 : 1) != next) {
        // Edited meanwhile, or what comes next is nothing a rendering of this
        // track runs into: an episode, or the queue over again. What a track in
        // a stream is to pass into is asked for by [armNext]. For one on its
        // own nothing else asks, and only after an edit is the answer another.
        _replace(minted, _loaded);
        _chosen = _chosen && next != queue.nextEntry?.queueId;
        if (_chosen || minted.holdsOutdated) _scheduleRemint();
        return;
      }
      final loaded = _loaded;
      final chosen = loaded == null ? _chosen : loaded.fade != minted.fade;
      if (chosen &&
          loaded != null &&
          loaded.goesOnLike(minted, entry.queueId)) {
        // Nothing ahead would sound otherwise, as in an album, which fades
        // nowhere: there is nothing to interrupt it for.
        _loaded = loaded.askedFor(minted.fade);
        _replace(minted, loaded);
        return;
      }
      final reshaped =
          chosen ||
          !onward &&
              loaded != null &&
              loaded.fadesOutMs(entry.queueId) !=
                  minted.fadesOutMs(entry.queueId);
      // Nearer the seam than that, one an edit left with nothing to run into
      // plays out on its own.
      if (reshaped &&
          !_takesOver(minted, chosen ? kTakeOverLead : kPlayOutLead)) {
        _replace(minted, loaded);
        return;
      }
      // Held rather than installed: the stream playing is the one the
      // listener is hearing, and the swap belongs at a seam. A
      // replacement this one displaces was never played, so its slot
      // goes straight back.
      _replace(_pending, minted);
      _pending = minted;
      _chosen = false;
      if (reshaped) onReshaped?.call();
    });
  }

  Future<List<QueueEntry>> _musicRun(QueueState queue, int start) async {
    final window = <QueueEntry>[];
    for (
      var i = start;
      i < queue.entries.length && window.length < kTimelineMembers;
      i++
    ) {
      window.add(queue.entries[i]);
    }
    // Resolved together: fifty sequential reads would put the mint
    // behind the track it is for.
    final items = await Future.wait(
      window.map((e) => resolve(e.pid).catchError((Object _) => null)),
    );
    final run = <QueueEntry>[];
    for (var i = 0; i < window.length; i++) {
      final item = items[i];
      if (item == null || !_holds(item)) break;
      run.add(window[i]);
    }
    return run;
  }

  TimelineMedia _mediaFrom(QueueTimeline tl) => TimelineMedia(
    url: tl.url,
    mimeType: tl.mimeType,
    durationMs: tl.durationMs,
    envelopeRate: tl.envelopeRate,
    expiresAt: tl.expiresAt,
    format: tl.format,
    members: <TimelineMember>[
      for (final m in tl.members)
        TimelineMember(
          pid: m.pid,
          offsetSamples: m.offsetSamples,
          durationSamples: m.durationSamples,
        ),
    ],
  );
}
