/// The WaxDeck-owned audio engine contract.
library;

import 'stream_probe/verdict.dart';
import 'timeline/timeline_media.dart';

/// Coarse lifecycle of the loaded media.
enum EngineProcessingState {
  /// Nothing loaded, or playback was stopped.
  idle,

  /// Media is being fetched or buffered.
  loading,

  /// Media is ready; play and seek work.
  ready,

  /// Playback ran off the end of everything the engine holds: the loaded
  /// item finished with nothing preloaded behind it (queue-ended).
  ///
  /// An item finishing into an item [AudioEnginePort.preloadNext]
  /// prepared is the other case (item-ended) and never reaches here: the
  /// engine stays [ready] and fires [AudioEnginePort.itemBoundary].
  completed,
}

/// Which half of a failed [AudioEnginePort.load] is at fault.
///
/// The split is the only one a caller can act differently on: one of
/// these says the queue behind this item is fine and the next press
/// will fail the same way, and the other says the opposite.
enum MediaFault {
  /// The media itself: a container nothing here decodes, a truncated
  /// rip, a codec the platform does not carry. Trying again gets the
  /// same answer, so the useful response is to move past it.
  source,

  /// Fetching the media: the server, the network, the token. Nothing is
  /// wrong with the file, so the useful response is to offer a retry -
  /// and never to walk the queue, which would spend a listener's
  /// library one track at a time on a dropped connection.
  transport,
}

/// Media that did not play, as far as a caller acts on it: which half is
/// at fault, what the plugin said, and the server's own words when they
/// could be read.
///
/// What a load that threw ([MediaLoadException]) and media that failed
/// after it loaded ([MediaFailure]) have in common, so a caller surfaces
/// either one, and weighs another attempt at either, the same way.
abstract interface class MediaTrouble {
  MediaFault get fault;

  /// What the plugin threw, kept for the log. Never matched on above
  /// this line - that is what [fault] is for.
  Object get cause;

  /// The server's own refusal, when one could be read: an expired token,
  /// the transcode cap, the streaming engine away. Always a
  /// [MediaFault.transport]: the server answered, so the file is not
  /// what failed, and its words are what a caller acts on.
  StreamRefusal? get refusal;
}

/// A [AudioEnginePort.load] that did not produce playable media.
///
/// The type an engine throws out of `load`, and the only one: an engine
/// that cannot classify a failure says [MediaFault.transport], because
/// the cost of reading a bad file as a bad connection is one retry and
/// the cost of the reverse is a queue skipped past on a flaky network.
class MediaLoadException implements Exception, MediaTrouble {
  const MediaLoadException(this.fault, this.cause, {this.refusal});

  @override
  final MediaFault fault;

  @override
  final Object cause;

  @override
  final StreamRefusal? refusal;

  @override
  String toString() =>
      'MediaLoadException(${fault.name}): $cause'
      '${refusal == null ? '' : ' $refusal'}';
}

/// Media that had loaded failed afterwards (see
/// [AudioEnginePort.mediaFailed]).
class MediaFailure implements MediaTrouble {
  const MediaFailure(
    this.fault,
    this.cause, {
    required this.wasPlaying,
    this.refusal,
  });

  @override
  final MediaFault fault;

  @override
  final Object cause;

  /// Whether it was playing when it failed, or the intent a pause or a
  /// play made while the failure was being worked out left: the one thing
  /// a recovery cannot read back, since the engine has stopped by the
  /// time anyone is told.
  final bool wasPlaying;

  @override
  final StreamRefusal? refusal;

  @override
  String toString() =>
      'MediaFailure(${fault.name}, wasPlaying: $wasPlaying): $cause'
      '${refusal == null ? '' : ' $refusal'}';
}

/// The kinds of [Seam], which [AudioEnginePort.supportsSeam] answers for.
enum SeamKind { gapless, pause, crossfade }

/// What is heard between the loaded item and the one prepared behind it.
sealed class Seam {
  const Seam();

  /// The next item begins as the last one ends.
  const factory Seam.gapless() = GaplessSeam;

  /// [length] of silence after the last item ends.
  const factory Seam.pause(Duration length) = PauseSeam;

  /// The last item's final [length] is heard under the next one's first,
  /// one fading out as the other fades in, at equal power throughout. An
  /// engine shortens one that short items cannot carry
  /// ([crossfadeBetween]).
  const factory Seam.crossfade(Duration length) = CrossfadeSeam;

  SeamKind get kind;
}

final class GaplessSeam extends Seam {
  const GaplessSeam();

  @override
  SeamKind get kind => SeamKind.gapless;

  @override
  bool operator ==(Object other) => other is GaplessSeam;

  @override
  int get hashCode => (GaplessSeam).hashCode;

  @override
  String toString() => 'Seam.gapless';
}

final class PauseSeam extends Seam {
  const PauseSeam(this.length);

  final Duration length;

  @override
  SeamKind get kind => SeamKind.pause;

  @override
  bool operator ==(Object other) =>
      other is PauseSeam && other.length == length;

  @override
  int get hashCode => Object.hash(PauseSeam, length);

  @override
  String toString() => 'Seam.pause($length)';
}

final class CrossfadeSeam extends Seam {
  const CrossfadeSeam(this.length);

  final Duration length;

  @override
  SeamKind get kind => SeamKind.crossfade;

  @override
  bool operator ==(Object other) =>
      other is CrossfadeSeam && other.length == length;

  @override
  int get hashCode => Object.hash(CrossfadeSeam, length);

  @override
  String toString() => 'Seam.crossfade($length)';
}

/// How long a crossfade of [asked] runs between items lasting [from] and
/// [into]: never more than a third of either, so an interlude between two
/// long tracks is still heard at its own level. A length nobody knows
/// shortens nothing.
Duration crossfadeBetween(Duration asked, {Duration? from, Duration? into}) {
  var length = asked;
  for (final item in [from, into]) {
    if (item != null && item ~/ 3 < length) length = item ~/ 3;
  }
  return length < Duration.zero ? Duration.zero : length;
}

/// Small, honest facade over whatever audio plugin actually plays sound.
///
/// App code depends on this interface only. Community plugins (just_audio
/// and the media_kit bridge today) live behind it, so replacing or upgrading
/// them never touches feature code.
abstract interface class AudioEnginePort {
  /// Loads [url] and prepares it for playback, optionally starting at
  /// [initialPosition]. [mimeType] is a hint; engines may ignore it.
  ///
  /// [clipStart] and [clipEnd] restrict playback to a window of the
  /// source: an item carved out of a larger file plays as if the
  /// window were the whole media, with positions, duration, and
  /// completion all window-relative ([initialPosition] included). A
  /// null [clipEnd] with a set [clipStart] runs to the source's end.
  ///
  /// Throws [MediaLoadException] and nothing else: classifying the
  /// plugin's own exception is the engine's job, because the plugin is
  /// the thing an engine exists to know about.
  Future<void> load(
    String url, {
    String? mimeType,
    Duration? initialPosition,
    Duration? clipStart,
    Duration? clipEnd,
  });

  /// Prepares [url] to follow the loaded item, passing into it as [seam]
  /// says, with no reload between them.
  ///
  /// [clipStart] and [clipEnd] carve the item exactly as [load] does. It
  /// starts at [initialPosition] into its window, the head unless given,
  /// and plays at [speed] from the crossing on, the speed then playing
  /// unless given. Calling this again replaces whatever was preloaded.
  ///
  /// Crossing into the preloaded item fires [itemBoundary], and from that
  /// moment it is the loaded item: [position], [duration], [speed], and
  /// [completed] are its own, and nothing is preloaded until the next
  /// call. A gapless seam crosses as the item before it ends, a pause as
  /// the silence after that is over, and a crossfade as the overlap
  /// begins: what is left of the item before it then plays out underneath
  /// and is nobody's to steer.
  ///
  /// Through the silence of a pause the engine reads as it did before it:
  /// [playing], [EngineProcessingState.ready], the position at the end of
  /// the item that ended. A [pause] holds what is left of the silence for
  /// the next [play], a [seek] takes the ended item up again with the next
  /// one still behind it, and a [load] or a [stop] ends it.
  ///
  /// Completes once the item is ready to follow, or was let go of.
  /// Preloading is best effort. An engine that cannot do it leaves this
  /// a no-op and runs off the end normally, so a caller that advances on
  /// [completed] keeps working, with a load between the two - and says so
  /// through [supportsSeam], so a caller can skip the work of preparing an
  /// item nothing will take. So does an item that is not ready by the time
  /// the one before it ends. One a player keeps in a list of its own can turn
  /// out not to open only as it is crossed into: it then fails there, as the
  /// loaded item ([mediaFailed]). Preloading before the first [load] does
  /// nothing: there is no item to follow.
  Future<void> preloadNext(
    String url, {
    String? mimeType,
    Duration? clipStart,
    Duration? clipEnd,
    Seam seam = const Seam.gapless(),
    Duration? initialPosition,
    double? speed,
  });

  /// Whether [preloadNext] passes from what is loaded now into the next
  /// item by a seam of [kind].
  ///
  /// False is not a failure and needs no handling: the engine runs off
  /// the end and answers [completed], which is the path an advance
  /// takes anyway. It is here so a caller does not pay to resolve,
  /// authorize, and mint a stream for an item that will be dropped -
  /// per track, for as long as a queue plays.
  bool supportsSeam(SeamKind kind);

  /// Drops the preloaded item, so the loaded one ends the queue.
  ///
  /// Does nothing when nothing is preloaded, and takes back no crossing
  /// already made: a crossfade under way plays out. In the silence of a
  /// pause it leaves nothing to wait for, so the item that ended has ended
  /// the queue and [completed] says so. [load] and [stop]
  /// clear the preload too: a fresh load starts a fresh window, and a stop
  /// releases the whole one.
  ///
  /// Throws when the platform does not let the item go in time. It then
  /// stays preloaded, and a crossing into it still fires [itemBoundary],
  /// so a caller keeps its own record of it too.
  Future<void> clearPreload();

  /// Starts or resumes playback.
  ///
  /// Resolves once the engine has taken the request and playback is
  /// running, never when the item ends: a caller waits on this before
  /// showing a transport, and an engine that answered at the end of the
  /// track would leave a live stream's caller waiting for good.
  ///
  /// A platform that turns the request down answers on
  /// [playbackRefused] rather than here: the refusal arrives after the
  /// request has been dispatched, and waiting for one would mean
  /// waiting on every start that is going to succeed.
  ///
  /// A play after the item ended starts it again from the top, which on
  /// some platforms is a fresh load of the same media. A replay that
  /// cannot load throws [MediaLoadException], as [load] does.
  ///
  /// A play while a failure of the loaded media is still being worked out
  /// (before [mediaFailed] says it) starts nothing: the media has failed,
  /// and the play is the intent the failure carries
  /// ([MediaFailure.wasPlaying]) to whoever recovers it.
  Future<void> play();

  /// Pauses playback, keeping the position.
  Future<void> pause();

  /// Moves the playback position.
  ///
  /// A seek back from the end of the item leaves it standing there,
  /// stopped, and a [play] goes on from there. One to the end of a paused
  /// item starts nothing: what follows it waits for a [play] as well. One
  /// made while the item before the loaded one is still fading out silences
  /// that one.
  Future<void> seek(Duration position);

  /// Stops playback and releases the media, keeping the engine usable.
  /// Anything [preloadNext] prepared goes with it, so playing again
  /// resumes the loaded item and ends there - unless the platform would
  /// not let it go in time ([clearPreload]), when it stays preloaded.
  Future<void> stop();

  /// Releases the engine permanently. No calls are valid afterwards.
  Future<void> dispose();

  /// Current playback position.
  Duration get position;

  /// Position updates during playback and after seeks.
  Stream<Duration> get positionStream;

  /// Duration of the loaded media, when known.
  Duration? get duration;

  /// Duration updates as media loads.
  Stream<Duration?> get durationStream;

  /// Whether playback is currently running (play intent, not buffering).
  bool get playing;

  /// Play and pause transitions.
  Stream<bool> get playingStream;

  /// Current media lifecycle state.
  EngineProcessingState get processingState;

  /// Media lifecycle transitions.
  Stream<EngineProcessingState> get processingStateStream;

  /// Fires once each time playback reaches the end of the loaded media
  /// with nothing preloaded behind it: the engine has run out
  /// (queue-ended). An item ending into a preloaded one fires
  /// [itemBoundary] instead, never this.
  Stream<void> get completed;

  /// Fires when media that had loaded fails afterwards: a dropped
  /// connection, a media token that lapsed before the next range request,
  /// a file that stops decoding part way. A failed [load] throws instead
  /// and never fires this, and neither does a loaded timeline, whose
  /// failures arrive as `TimelineAudioEngine.timelineLost` and
  /// `TimelineAudioEngine.timelineRefused`, which carry what its recovery
  /// needs.
  ///
  /// The engine has stopped by the time this fires, so [playing] reads
  /// false and [MediaFailure.wasPlaying] carries the intent, the way
  /// `TimelineAudioEngine.timelineLost` does. An engine may take a moment
  /// to say what failed (asking the server why): meanwhile it reads
  /// [EngineProcessingState.loading], never idle, and a [stop], a [load]
  /// or [dispose] in that moment lets the media go with nothing said
  /// about it.
  Stream<MediaFailure> get mediaFailed;

  /// How far the loaded media is buffered, on the same timeline as
  /// [position]. Never past [duration]. A stream that cannot be
  /// range-seeked can only move inside this without a reload.
  Duration get bufferedPosition;

  /// Whether a seek inside what has arrived of a stream that answers no
  /// range requests lands where it was asked. A browser's media element
  /// does; ExoPlayer restarts such a stream from its head. Where this is
  /// false a caller moves on such a stream only by asking for a new one.
  bool get seeksWithinUnrangedStream;

  /// Whether [load] plays an HLS presentation (a URL whose path ends in
  /// `.m3u8`) and seeks it anywhere, so a caller can ask the server for
  /// one in place of a stream it could only move inside by asking again.
  bool get playsHls;

  /// Fires when the platform refused to start playback, carrying
  /// whatever reason it gave.
  ///
  /// Browsers refuse a programmatic resume that no gesture led to (a
  /// Connect handoff, a restored queue put back into play, a sleep timer
  /// cancelled from a notification). The media stays loaded and where it
  /// belongs; only the start was turned down, and [playing] reads false
  /// by the time this fires, so a surface can offer the tap that would
  /// be allowed rather than reporting a failure.
  Stream<Object> get playbackRefused;

  /// Fires once each time playback crosses out of the loaded item and
  /// into the one [preloadNext] prepared (item-ended).
  ///
  /// Playback does not stop across the boundary, the silence of a pause
  /// included: the engine stays [EngineProcessingState.ready] and playing,
  /// and by the time this fires [duration] and [position] read against the
  /// new item. Callers roll their own accounting over here; the engine
  /// needs nothing.
  Stream<void> get itemBoundary;

  /// Sets the playback speed multiplier (1.0 is normal speed). The
  /// setting survives pause/play and loading new media.
  Future<void> setSpeed(double speed);

  /// Current playback speed multiplier.
  double get speed;

  /// Speed changes from [setSpeed].
  Stream<double> get speedStream;

  /// Sets the output volume, 0.0 (silent) to 1.0 (full). The setting
  /// survives pause/play and loading new media. Remote control and
  /// the sleep timer's fade both ride this.
  Future<void> setVolume(double volume);

  /// Current output volume.
  double get volume;

  /// Volume changes, wherever they came from.
  ///
  /// A surface drawing the level cannot own it, which is the whole reason
  /// this exists: a routed `set-volume` from another device and the sleep
  /// timer's fade both write here without asking any widget, so a slider
  /// holding its own copy of the number would show a loudness the output
  /// no longer has.
  ///
  /// Replays the current level to a new listener. A surface built after the
  /// level moved would otherwise draw full until somebody changed it.
  Stream<double> get volumeStream;
}

/// An engine that can also play a whole queue as one continuous stream.
///
/// The ordinary port loads one item at a time and crosses into a
/// preloaded next; a timeline engine is handed the queue already
/// rendered, so the crossing happens inside media that never stops.
/// Everything on [AudioEnginePort] keeps its meaning while a timeline
/// is loaded, read against the member playing: [position] and
/// [duration] are that member's own, [itemBoundary] fires as playback
/// crosses a seam, and [completed] fires only when the last member
/// ends.
///
/// The two are not exclusive. An engine implementing this still loads
/// single items through [load] - a podcast, a book, a station - and
/// says so by answering false to [supportsSeam] while a timeline is what
/// it holds, since the seams are the server's to arrange and there is
/// nothing for a caller to prepare.
abstract interface class TimelineAudioEngine implements AudioEnginePort {
  /// Loads [media] and positions at [position] into [member].
  ///
  /// The same URL already loaded is not reloaded: it pauses and seeks,
  /// which is what a skip inside a loaded timeline is. [play] is for
  /// the one case that must not pause first - swapping to a freshly
  /// minted timeline at the seam that is happening now.
  ///
  /// Throws [MediaLoadException] and nothing else, like [load].
  Future<void> loadTimeline(
    TimelineMedia media, {
    int member = 0,
    Duration? position,
    bool play = false,
  });

  /// Moves to [position] into [member] of the loaded timeline.
  ///
  /// A seek, not a crossing: [duration] and [position] republish for
  /// the member landed on and [itemBoundary] does not fire, because
  /// nothing played its way over. The caller moved the queue and
  /// already knows.
  Future<void> seekToMember(int member, Duration position);

  /// Formats this engine can actually decode, most preferred first, as
  /// the mint names them. What comes back is asked for by name because
  /// a rendering the engine cannot decode is silence with nothing to
  /// explain it: better to say so before the queue is rendered.
  List<String> get supportedTimelineFormats;

  /// Whether this engine can play a timeline at all, having done
  /// whatever one-time preparation the answer needs - fetching a
  /// player library, probing the media source.
  ///
  /// Asked before a queue is rendered, because a render costs the
  /// server real work and a transcode slot: an engine that answers
  /// false here has cost the listener nothing but the ordinary path.
  /// [supportedTimelineFormats] answers about codecs and can be read
  /// at any time; this answers about the machinery around them.
  Future<bool> prepareTimelines();

  /// The timeline currently loaded, or null when [load] holds the
  /// engine instead.
  TimelineMedia? get loadedTimeline;

  /// Which member of [loadedTimeline] is playing.
  int get currentMember;

  /// Fires when the loaded timeline stops being servable: its token
  /// expired, the server aged it out, or the files moved underneath it.
  /// Nothing is playing by then; the caller mints another and reloads.
  ///
  /// Carries whether it was playing when it was lost, which is the one
  /// thing the reload cannot read back off the engine: silencing the
  /// stream is part of losing it, so by the time anybody hears about
  /// it [playing] is false whatever the listener had asked for.
  Stream<bool> get timelineLost;

  /// Fires with a refusal code met mid-stream (`transcode-limited` when
  /// the server's session cap is reached on a fetch). Distinct from
  /// [timelineLost] because re-minting does not help: the answer is to
  /// tell the listener what the server said.
  Stream<String> get timelineRefused;
}
