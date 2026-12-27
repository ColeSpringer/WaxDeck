import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import '../artwork/artwork_palette.dart';
import '../artwork/artwork_providers.dart';
import '../connect/connect_providers.dart';
import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../player/autoplay_gate.dart';
import '../player/session_registry.dart';
import '../providers.dart';
import '../settings/integrations_controller.dart';
import '../settings/prefs_controller.dart';
import '../shell/asked_from.dart';
import '../shell/routes.dart';
import '../shell/shell_messages.dart';
import 'radio_saved_controller.dart';

/// The shared internet radio station library.
/// Whether two art attributions would draw the same caption.
///
/// Field-wise because the API models are plain data holders with no
/// value equality - comparing the objects would be an identity check
/// that never matches across two polls, which would defeat the guard
/// this feeds rather than tighten it. Only the fields the caption reads
/// count: a timestamp that moved without the wording changing is not a
/// reason to rebuild the dial.
bool _sameArtSource(ArtSource? a, ArtSource? b) {
  if (identical(a, b)) return true;
  if (a == null || b == null) return false;
  return a.source == b.source &&
      a.provider == b.provider &&
      a.derived == b.derived;
}

class RadioStationsController extends AsyncNotifier<List<RadioStation>> {
  @override
  // The client, not an account's view: every account lists the same
  // stations, so an account change reads nothing again. Writes go as the
  // account that made them.
  Future<List<RadioStation>> build() =>
      ref.watch(apiClientProvider).listRadioStations();

  /// Adds a station and reloads. Errors propagate so dialogs surface the
  /// server's message (duplicate stream URLs, refused private hosts).
  Future<RadioStation> add({
    required String name,
    required String streamUrl,
    String? homepageUrl,
    String? logoUrl,
  }) async {
    final created = await ref
        .read(repositoryProvider)
        .createRadioStation(
          name: name,
          streamUrl: streamUrl,
          homepageUrl: homepageUrl,
          logoUrl: logoUrl,
        );
    ref.invalidateSelf();
    await future;
    return created;
  }

  /// Replaces a station's fields and reloads.
  Future<RadioStation> edit(
    String pid, {
    required String name,
    required String streamUrl,
    String? homepageUrl,
    String? logoUrl,
  }) async {
    final repository = ref.read(repositoryProvider);
    final updated = await repository.updateRadioStation(
      pid,
      name: name,
      streamUrl: streamUrl,
      homepageUrl: homepageUrl,
      logoUrl: logoUrl,
    );
    // The proxy URL is keyed by pid, which an edit does not change. The
    // server drops its copy; this drops ours and has the logo on screen
    // ask again, or the fix draws the old picture all session.
    await ref.read(artworkStoreProvider).evict(repository.radioLogoUrlFor(pid));
    ref.read(paletteCacheProvider).forget(repository.radioLogoUrlFor(pid));
    ref.invalidateSelf();
    await future;
    return updated;
  }

  Future<void> remove(String pid) async {
    await ref.read(repositoryProvider).deleteRadioStation(pid);
    ref.invalidateSelf();
    await future;
  }
}

final radioStationsProvider =
    AsyncNotifierProvider<RadioStationsController, List<RadioStation>>(
      RadioStationsController.new,
    );

/// The stations pinned to the dial, in dial order.
///
/// Per account, in the synced preference document, and that placement is
/// the decision worth stating. The station library is shared by the whole
/// household, so 6.10 read the absence of per-user station state as
/// "favourites are a client pref" - but the test is whether a
/// preference describes the *machine* or the *account*, and which six of
/// the household's stations are yours plainly describes you. A collapsed
/// sidebar is a fact about a screen and a pointer; a dial is not. So the
/// prefs document grew an ordered list of station pids, which
/// also means a pin made on the desktop is on the phone, and signing out
/// takes it with the account rather than leaving it on a shared machine.
///
/// The state stays synchronous, like the theme's: the dial draws what is
/// loaded and nothing while the document is still in flight.
class RadioFavorites extends Notifier<List<String>> {
  /// How many stations the dial draws. Past about a dozen a band under a
  /// needle stops being a dial and becomes a list harder to use than the
  /// grid below it. The client's cap rather than the contract's - the
  /// document allows more, so a later design is not a spec change.
  static const limit = 12;

  /// What the document may hold, from the contract's `maxItems`. Separate
  /// from [limit] on purpose: presenting the stored list through the dial's
  /// cap and writing that back deletes another client's thirteenth pin.
  static const _stored = 64;

  /// One rule about what the list may hold: no duplicates, no blanks, never
  /// past what the document allows. Everything that builds one goes through
  /// it, so another client's document obeys it too.
  static List<String> _clean(Iterable<String> pids) {
    final seen = <String>{};
    final kept = <String>[];
    for (final pid in pids) {
      if (pid.isEmpty || !seen.add(pid)) continue;
      kept.add(pid);
      if (kept.length == _stored) break;
    }
    return kept;
  }

  @override
  List<String> build() {
    // Watched, so a pin made on another device lands here: the server
    // emits a prefs event and the document is refetched. Whatever the
    // document says replaces optimistic state, which is what keeps the
    // server the authority rather than this notifier.
    final prefs = ref.watch(prefsControllerProvider).value;
    return _clean(prefs?.radioFavorites ?? const <String>[]);
  }

  bool contains(String pid) => state.contains(pid);

  /// Whether the dial has room for another pin.
  bool get full => state.length >= limit;

  /// Pins or unpins, on the end, so the dial does not shuffle under a
  /// thumb. Answers why a pin did not land as a value: a controller has
  /// no table to word one with. A refused write puts the old list back.
  Future<RadioPinRefusal?> toggle(String pid) async {
    final before = state;
    final pinned = state.contains(pid);
    if (!pinned && full) {
      // Said, not swallowed: dropping the pin and writing the unchanged
      // list back is a tap that reports success and does nothing.
      return RadioDialFull(limit);
    }
    state = pinned
        ? <String>[
            for (final favorite in state)
              if (favorite != pid) favorite,
          ]
        : _clean([...state, pid]);
    try {
      await ref.read(prefsControllerProvider.notifier).setRadioFavorites(state);
      return null;
    } on WaxDeckApiException catch (e) {
      if (ref.mounted) state = before;
      return RadioPinRejected(e);
    }
  }
}

/// Why a pin did not land.
sealed class RadioPinRefusal {
  const RadioPinRefusal();
}

/// The favourites strip is at its cap.
class RadioDialFull extends RadioPinRefusal {
  const RadioDialFull(this.limit);

  final int limit;
}

/// The server would not take the write.
class RadioPinRejected extends RadioPinRefusal {
  const RadioPinRejected(this.error);

  final Object error;
}

/// A refusal as a sentence. Beside the type it words, because the dial
/// and the player's radio face both draw it.
String radioPinRefusalMessage(AppLocalizations l10n, RadioPinRefusal refusal) =>
    switch (refusal) {
      RadioDialFull(:final limit) => l10n.radioDialFull(limit),
      RadioPinRejected(:final error) => explainError(l10n, error),
    };

/// Says a pin the dial did not take, or takes back what was said of
/// [stationPid]'s, called [name], once one landed. The same on the hub and on the player's
/// face, so a refusal of one is settled from the other.
void sayRadioPin(
  AskedFrom asked,
  AppLocalizations l10n,
  String stationPid,
  RadioPinRefusal? refusal, {
  required String name,
}) {
  final subject = 'pin:$stationPid';
  if (refusal == null) {
    asked.settled(ShellChannel.radio, subject);
    return;
  }
  asked.failed(
    radioPinRefusalMessage(l10n, refusal),
    about: NotificationKind.radio,
    location: WaxRoute.radio,
    channel: ShellChannel.radio,
    subject: subject,
    name: name,
  );
}

/// What a message about a station that would not come on, or go off, is
/// about: the controller settles both, whichever surface asked.
String stationTuneSubject(String stationPid) => 'tune:$stationPid';
String stationStopSubject(String stationPid) => 'stop:$stationPid';

/// What a message about keeping an announced song, or letting it go, is
/// about, on the heart and on the saved list.
String savedSongSubject(String nowPlaying) => 'song:$nowPlaying';

final radioFavoritesProvider = NotifierProvider<RadioFavorites, List<String>>(
  RadioFavorites.new,
);

/// The stations this account has muted for scrobbling, upper-cased so a
/// membership test does not care what case the pid it holds arrived in.
final radioScrobbleMutedProvider = Provider<Set<String>>((ref) {
  final prefs = ref.watch(prefsControllerProvider).value;
  return <String>{
    for (final pid in prefs?.radioScrobbleMutedStations ?? const <String>[])
      pid.toUpperCase(),
  };
});

/// Whether a station's scrobbling is the listener's to decide right now:
/// something is connected to scrobble to, and the whole dial is not
/// already silenced. Both menus gate on it, so it is declared once.
///
/// The connected flag, not a non-empty list: the endpoint answers a slot
/// per service whether or not it is linked, so a list of two unlinked
/// slots would read as a connection.
///
/// Watching this from the dial costs one read of the slots per account
/// per session - the controller behind it is not autoDispose - which is
/// what lets a menu draw the row on the first open rather than one open
/// late.
final radioScrobblingProvider = Provider<bool>((ref) {
  final prefs = ref.watch(prefsControllerProvider).value;
  if (prefs?.radioScrobbleOptOut ?? false) return false;
  final scrobblers = ref.watch(scrobblersProvider).value;
  return scrobblers?.any((s) => s.connected) ?? false;
});

/// The pinned stations that still exist, in dial order.
///
/// Resolved against the library rather than trusted: a station deleted on
/// another device leaves a pid behind in this device's list, and a dial
/// slot for a station nobody can tune is worse than one fewer slot. The
/// stale pid is left in storage on purpose - nothing here writes, so a
/// list read while the library is still loading does not prune itself
/// against an empty answer.
///
/// The dial's cap applies here, not to the stored list: a document holding
/// more than this client draws keeps every entry.
final radioDialProvider = Provider<List<RadioStation>>((ref) {
  final stations = ref.watch(radioStationsProvider).value;
  if (stations == null) return const <RadioStation>[];
  final byPid = <String, RadioStation>{
    for (final station in stations) station.pid: station,
  };
  return <RadioStation>[
    for (final pid in ref.watch(radioFavoritesProvider))
      if (byPid[pid] != null) byPid[pid]!,
  ].take(RadioFavorites.limit).toList(growable: false);
});

/// What the radio player is doing right now.
class RadioPlayback {
  const RadioPlayback({
    this.station,
    this.starting = false,
    this.nowPlaying,
    this.nowPlayingItemArtUrl,
    this.nowPlayingArtKey,
    this.nowPlayingArtSource,
    this.nowPlayingSaved = false,
    this.nowPlayingSavedPid,
  });

  /// The station currently loaded through the engine, if any.
  final RadioStation? station;

  /// True while play-info resolves and the stream buffers.
  final bool starting;

  /// The station's current in-stream title, when it announces one.
  final String? nowPlaying;

  /// The versioned cover of the library track the server matched
  /// [nowPlaying] to, when it recognised one. Every surface that draws
  /// the station draws it in its place - the full player, the deck bar,
  /// the mini window - through one mapping, so the picture a face expands
  /// from is the one it lands on.
  final String? nowPlayingItemArtUrl;

  /// The token naming the external cover the server holds for
  /// [nowPlaying], the rung below the library match. Null until the
  /// server's own asynchronous lookup lands, and null forever where the
  /// operator has the rung switched off - so the face falls through to
  /// the station's logo and then to its mark, which is a designed state
  /// either way. It changes with the announced title, which is what
  /// makes the image URL built from it change too.
  final String? nowPlayingArtKey;

  /// Which rung answered for [nowPlayingArtKey]: the station's own
  /// stream, or the provider a lookup asked. It is what the face
  /// captions the picture with, so a third party's cover is not
  /// presented as the station's own.
  final ArtSource? nowPlayingArtSource;

  /// Whether this listener has kept [nowPlaying], which is what the
  /// heart draws. The server answers it on every poll, so a save made on
  /// the phone fills the desktop's heart within fifteen seconds and a
  /// rollover empties it.
  final bool nowPlayingSaved;

  /// The saved song's pid, so an untap needs no list fetch. Null while
  /// [nowPlayingSaved] is only an optimistic tap that has not landed
  /// yet - which is why the two are separate fields rather than one
  /// nullable pid.
  final String? nowPlayingSavedPid;

  /// The same playback with the saved half replaced, which is all an
  /// optimistic tap changes.
  RadioPlayback withSaved({required bool saved, String? pid}) => RadioPlayback(
    station: station,
    starting: starting,
    nowPlaying: nowPlaying,
    nowPlayingItemArtUrl: nowPlayingItemArtUrl,
    nowPlayingArtKey: nowPlayingArtKey,
    nowPlayingArtSource: nowPlayingArtSource,
    nowPlayingSaved: saved,
    nowPlayingSavedPid: pid,
  );
}

/// Drives live radio through the shared audio engine. Radio has no
/// positions, checkpoints, or listen accounting, so it deliberately
/// bypasses PlaybackSession: it pauses any active session first, then
/// owns the engine until a session (or another station) takes it back.
class RadioPlaybackController extends Notifier<RadioPlayback> {
  Timer? _titlePoll;
  Timer? _firstTitleTick;

  /// Which save tap the heart's state belongs to, and whether one is
  /// still in flight. Together they keep a poll that crosses a tap - and
  /// a tap that crosses a rollover - from putting the wrong answer on
  /// the wrong song.
  int _saveGen = 0;
  bool _saving = false;

  /// How often play-info is asked what is playing, and how long a run of
  /// blank answers is ridden out before one is believed: enough to cross
  /// a server restart, not enough to outlive a title the server let go
  /// of. Derived rather than counted, so changing the cadence cannot
  /// silently change the grace.
  static const _titlePollEvery = Duration(seconds: 15);
  static const _blankGrace = Duration(minutes: 2);
  static final _blankPollsBeforeClearing =
      _blankGrace.inMilliseconds ~/ _titlePollEvery.inMilliseconds;

  /// Consecutive polls answering no title while one is on screen. The
  /// poll's alone: a wakeup is not on the cadence the grace is derived
  /// from, and a burst of them would spend two minutes of it in seconds.
  int _blankPolls = 0;

  /// Which read of play-info owns the state. A wakeup lands between poll
  /// ticks, so two are routinely in flight and answer in completion
  /// order; without this the older one overwrites the newer one's cover.
  int _titleRead = 0;

  /// The save this announcement has in flight, so an untap that crosses
  /// it has a row to remove rather than leaving one behind.
  ///
  /// Scoped to the line it belongs to: a rollover mid-flight means the
  /// row being created is a different song's, and not the next tap's to
  /// take back.
  ({String line, Future<RadioSavedSong> save})? _pendingSave;

  /// Which tune owns the engine.
  ///
  /// Bumped by everything that takes it - another station, a stop, an item
  /// session - so the awaits inside a slow [play] can tell whether they are
  /// still the current one. A tune crosses a round trip and an engine load,
  /// and without this a station whose play-info crawled would open its
  /// stream over whatever replaced it in the meantime and then publish
  /// itself as what is on.
  int _tuning = 0;

  /// The tune whose stream the engine holds: set once its load answers,
  /// so a failure announced before then is about whatever the engine held
  /// before it (an item's stream, the station left), not the station
  /// being tuned.
  int? _streaming;

  /// A wake that arrived mid-tune, replayed once the tune publishes: the
  /// tune's own read can predate the first title or cover it announced.
  bool _wokenMidTune = false;

  @override
  RadioPlayback build() {
    ref.onDispose(_stopTitlePoll);
    final failures = ref
        .read(audioEngineProvider)
        .mediaFailed
        .listen(_onMediaFailed);
    ref.onDispose(failures.cancel);
    return const RadioPlayback();
  }

  /// The tuned station's stream failed after it opened (a host that went
  /// away, a relay that answered an error). The load had already answered,
  /// so nothing reached the screen that tuned it: say so here, and let go
  /// of the dial the way a failed tune does. An item session's failures
  /// are its own; with no station tuned, this one is not radio's.
  void _onMediaFailed(MediaFailure failure) {
    final station = state.station;
    if (station == null || _streaming != _tuning) return;
    _tuning++;
    _stopTitlePoll();
    state = const RadioPlayback();
    _sayCouldNotTune(station);
  }

  void _sayCouldNotTune(RadioStation station) => ref
      .read(shellMessengerProvider)
      .problemLocalized(
        (l10n) => l10n.radioCouldNotTune(station.name),
        about: NotificationKind.radio,
        channel: ShellChannel.radio,
        subject: stationTuneSubject(station.pid),
      );

  Future<void> play(RadioStation station) async {
    // Nothing tunes while the signed-in account is leaving: its cleanup
    // already stopped the station, and one tuned since would outlive it.
    if (ref.read(playbackHeldProvider)) return;
    // Claimed and published before anything here can suspend, which is
    // the whole point of the counter: a generation taken after an await
    // is handed out in completion order rather than in tap order, so the
    // tap that came first can wake last, outrank the station the listener
    // actually asked for, and win. The same window hid the tune from
    // [stop] and [interrupt], which used to look for a station this
    // had not published yet.
    final tuning = ++_tuning;
    _streaming = null;
    _stopTitlePoll();
    _wokenMidTune = false;
    // The count belongs to the station being left. Carried over, a
    // station that had gone quiet spends the next one's grace for it,
    // and the first blank poll after a tune empties a title this very
    // method is about to publish.
    _blankPolls = 0;
    final engine = ref.read(audioEngineProvider);
    // Whether a station holds the engine right now, asked before the state
    // is replaced with the one being tuned.
    final wasTuned = state.station != null;
    state = RadioPlayback(station: station, starting: true);
    try {
      // A paused session stops writing checkpoints, so taking the engine
      // from it cannot corrupt the item's saved position. Paused rather
      // than toggled: for a session that is playing these are the same
      // call, and a pause is the verb this actually wants, since the
      // other half of a toggle starts playback. just_audio drops its
      // playing flag before it asks the platform, so a second tune reads
      // the engine as stopped and never reaches here - but that is the
      // engine's timing rather than this controller's promise, and an
      // idempotent pause does not rest on it.
      final session = ref.read(currentSessionRegistryProvider).current;
      if (session != null && engine.playing) await engine.pause();
      if (tuning != _tuning) return;
      // The mirror session goes with the engine. A station is not a
      // session and does not travel - it plays on the device that
      // tuned it - so the item session this replaces is ended rather
      // than left standing for another device to pull, or for the
      // picker here to offer as a transfer of a queue nothing plays.
      await ref
          .read(connectControllerProvider)
          .onRadioTookEngine(ref.read(repositoryProvider));
      if (tuning != _tuning) return;
      // The station being left goes quiet as the dial turns rather than
      // when the new stream opens: a stream that is down never gets that
      // far, and leaving the old one running is how the bar came to name
      // one station while another played.
      if (wasTuned) await engine.stop();
      if (tuning != _tuning) return;
      final info = await ref
          .read(repositoryProvider)
          .getRadioPlayInfo(station.pid);
      if (tuning != _tuning) return;
      await engine.load(info.url);
      if (tuning != _tuning) return;
      _streaming = tuning;
      // Engine speed is player-level state and outlives sources, and
      // radio bypasses the session layer that manages it: without this a
      // station tuned after a 1.5x podcast broadcasts at 1.5x. A live
      // stream has no rate of its own, so the dial always means 1x.
      await engine.setSpeed(1.0);
      if (tuning != _tuning) return;
      await engine.play();
      if (tuning != _tuning) return;
      state = RadioPlayback(
        station: station,
        nowPlaying: info.nowPlaying,
        nowPlayingItemArtUrl: info.nowPlayingItemArtUrl,
        nowPlayingArtKey: info.nowPlayingArtKey,
        nowPlayingArtSource: info.nowPlayingArtSource,
        nowPlayingSaved: info.nowPlayingSaved,
        nowPlayingSavedPid: info.nowPlayingSavedPid,
      );
      ref
          .read(shellMessengerProvider)
          .withdraw(ShellChannel.radio, stationTuneSubject(station.pid));
      _startTitlePoll(station.pid);
      if (_wokenMidTune) {
        _wokenMidTune = false;
        unawaited(_refreshTitle(station.pid, counted: false));
      }
    } on Object {
      // A tune that was overtaken is nobody's failure to hear about: it
      // owns neither the state nor the engine any more, and the station
      // that replaced it reports its own outcome. Raised, this one puts
      // "could not tune" on screen underneath a station tuning fine.
      if (tuning != _tuning) return;
      // Every failure, not only the server's: a stream that will not open
      // throws from the engine, and a catch that knew about API errors
      // alone left the state standing at a station making no sound.
      state = const RadioPlayback();
      rethrow;
    }
  }

  Future<void> stop() async {
    // Unconditional, and before the state check: a tune still in flight is
    // one of the things a stop stops, and reading `state.station` for that
    // answer misses the one already past its first await with a station on
    // the bar. Without the bump its remaining awaits would open the stream
    // this just silenced and put the station back.
    _tuning++;
    _stopTitlePoll();
    // Nothing tuned means nothing of the engine's to release: whatever is
    // holding it is an item session, and stopping that here would take the
    // media out from under the screen playing it.
    final station = state.station;
    if (station == null) return;
    final messenger = ref.read(shellMessengerProvider);
    state = const RadioPlayback();
    await ref.read(audioEngineProvider).stop();
    messenger.withdraw(ShellChannel.radio, stationStopSubject(station.pid));
  }

  /// What the one transport control means, wherever it is drawn.
  ///
  /// Stop while sound is coming out, and start again otherwise. The
  /// second half is the part worth spelling out: a live stream ends on
  /// its own - a host that went away, a network that dropped, a
  /// playlist that ran out - and the engine simply stops. Both surfaces
  /// read that as "not playing", drew a play glyph, and called [stop] on
  /// it, so the one control on a dead station said play and tore the
  /// station down.
  ///
  /// Told apart by why it is not playing: a refused start still has the
  /// media loaded and wants the gesture the browser was waiting for,
  /// and anything else is a stream that has to be opened again.
  Future<void> toggle() async {
    final station = state.station;
    if (station == null) return;
    if (ref.read(audioEngineProvider).playing || state.starting) {
      await stop();
      return;
    }
    if (ref.read(autoplayBlockedProvider)) {
      await resume();
      return;
    }
    try {
      await play(station);
    } on Object {
      // The station left the bar with the failed re-tune, and neither
      // surface that asked has anywhere of its own to say why.
      _sayCouldNotTune(station);
    }
  }

  /// Starts the loaded station's stream again after the platform turned
  /// a programmatic start down.
  ///
  /// The station is still tuned and its media still loaded: only the
  /// start was refused, so this is a play and not a re-tune, and the tap
  /// that reaches it is the gesture the browser was waiting for.
  Future<void> resume() async {
    if (state.station == null) return;
    await ref.read(audioEngineProvider).play();
  }

  /// Clears radio state as an item start takes the engine, and stops the
  /// engine when a station's sound was the engine's; the playback
  /// controller awaits this before it resolves the item.
  ///
  /// The generation goes up for the same reason [stop] raises it, and just
  /// as unconditionally: the item session owns the engine from here, and a
  /// tune still resolving would otherwise load its stream over the item
  /// that just started. Guarding the bump on a published station missed
  /// exactly the tune that had not published one yet, which is the window
  /// this is called in - the controller reaches here while loading an
  /// item, which is what a tune's own first await is waiting on.
  ///
  /// The stop is conditional on a published station - established or
  /// still tuning, either way the engine's sound is radio's, and an item
  /// start runs several round trips before its own load replaces the
  /// source, so a stream left running is audible under the item face for
  /// that whole window. No station published means the engine holds the
  /// outgoing item, and stopping that would break the seamless replace an
  /// item-to-item start does.
  ///
  /// A stop the platform refuses puts the station back before the
  /// rethrow: the stream is still audible, and a cleared state would
  /// leave it with no surface that names it and no control that can
  /// silence it. The restore re-fires the hand-over listener above
  /// playback, which supersedes the interrupted start - so the item
  /// never shows an error for a station that simply would not let go -
  /// and the rethrow is what stops that start from loading over the
  /// stream. Restored as established rather than mid-tune: an
  /// interrupted tune's awaits are dead (the generation moved), so a
  /// "starting" state would spin forever, while an established one is a
  /// working stop button.
  Future<void> interrupt() async {
    _tuning++;
    _stopTitlePoll();
    final held = state;
    final station = held.station;
    if (station == null) return;
    state = const RadioPlayback();
    try {
      await ref.read(audioEngineProvider).stop();
    } on Object {
      state = RadioPlayback(
        station: station,
        nowPlaying: held.nowPlaying,
        nowPlayingItemArtUrl: held.nowPlayingItemArtUrl,
        nowPlayingArtKey: held.nowPlayingArtKey,
        nowPlayingArtSource: held.nowPlayingArtSource,
        nowPlayingSaved: held.nowPlayingSaved,
        nowPlayingSavedPid: held.nowPlayingSavedPid,
      );
      // Its stream is still the engine's, so its failures are its own.
      _streaming = _tuning;
      _startTitlePoll(station.pid);
      rethrow;
    }
  }

  /// The in-stream title lives in play-info and only exists while the
  /// proxy sees the stream, so it is polled during playback. The poll
  /// reads metadata only; the open stream is never re-tuned.
  void _startTitlePoll(String pid) {
    _titlePoll = Timer.periodic(_titlePollEvery, (_) => _refreshTitle(pid));
    // The first metadata block lands moments after the stream opens;
    // one early refresh beats waiting out a full period. (The station
    // guard in _refreshTitle already makes a stale firing a no-op;
    // tracking the handle just cancels it cleanly.)
    _firstTitleTick = Timer(
      const Duration(seconds: 4),
      () => _refreshTitle(pid),
    );
  }

  void _stopTitlePoll() {
    _titlePoll?.cancel();
    _titlePoll = null;
    _firstTitleTick?.cancel();
    _firstTitleTick = null;
  }

  /// Re-reads play-info now, off the poll's schedule: artwork lands on
  /// a detached worker, and without this the cover waits out a whole
  /// period. A no-op untuned, which is what makes a broadcast cheap.
  void refreshNowPlaying() {
    final pid = state.station?.pid;
    // Nothing to re-read untuned. Over a tune still in flight the read
    // would land underneath the tune's own answer, so it is held for the
    // tune to replay once that answer is published.
    if (pid == null) return;
    if (state.starting) {
      _wokenMidTune = true;
      return;
    }
    unawaited(_refreshTitle(pid, counted: false));
  }

  /// [counted] says whether a blank answer belongs to the run of them
  /// the grace is measured in. Only the poll's do.
  Future<void> _refreshTitle(String pid, {bool counted = true}) async {
    if (state.station?.pid != pid) return;
    final read = ++_titleRead;
    // A tune publishes its own answer, and it does not bump this counter,
    // so an older read has to be dropped by the tune's generation too.
    final tuning = _tuning;
    try {
      final info = await ref.read(repositoryProvider).getRadioPlayInfo(pid);
      if (state.station?.pid != pid || tuning != _tuning) return;
      // Ridden out rather than adopted on sight: a restart loses every
      // in-memory title until the station next announces. Counted before
      // the generation guard, or a wakeup mid-poll voids the poll's turn.
      final blank =
          (info.nowPlaying ?? '').isEmpty &&
          (state.nowPlaying ?? '').isNotEmpty;
      if (!counted) {
        if (blank) return;
      } else if (blank) {
        if (++_blankPolls < _blankPollsBeforeClearing) return;
      } else {
        _blankPolls = 0;
      }
      if (read != _titleRead) return;
      // Only when it moved. This asks every fifteen seconds and a station
      // announces every few minutes, and [RadioPlayback] has no value
      // equality, so an identical assignment rebuilds the dial band, every
      // visible tile, and the deck bar for the same words.
      if (info.nowPlaying == state.nowPlaying &&
          info.nowPlayingItemArtUrl == state.nowPlayingItemArtUrl &&
          info.nowPlayingArtKey == state.nowPlayingArtKey &&
          // The art key can stand while its attribution arrives: the
          // cover is resolved on a detached worker, so the first poll
          // after a title change often carries the key with no source
          // yet and the next one fills it in. Leaving this out of the
          // comparison drops exactly that fill, and the caption under
          // the cover never appears.
          _sameArtSource(info.nowPlayingArtSource, state.nowPlayingArtSource) &&
          info.nowPlayingSaved == state.nowPlayingSaved &&
          info.nowPlayingSavedPid == state.nowPlayingSavedPid) {
        return;
      }
      // A tap still in flight outranks the poll that crossed it: the
      // server has not seen the save yet, so adopting its answer would
      // empty a heart the listener just filled and fill it again a
      // moment later. Only the heart, though - the title, the match and
      // the art key are the poll's to deliver, and holding the whole
      // answer back froze what is playing for as long as a save took,
      // which with no timeout on the client is as long as it takes.
      //
      // And only while the song has not moved: a rollover mid-save makes
      // the poll's flags the new song's, which the in-flight tap knows
      // nothing about and has no claim on.
      final holdHeart = _saving && info.nowPlaying == state.nowPlaying;
      state = RadioPlayback(
        station: state.station,
        // Carried, never assumed: a wakeup can land inside a tune, and
        // the default flips the transport control to "play" over a
        // station that is still buffering.
        starting: state.starting,
        nowPlaying: info.nowPlaying,
        nowPlayingItemArtUrl: info.nowPlayingItemArtUrl,
        nowPlayingArtKey: info.nowPlayingArtKey,
        nowPlayingArtSource: info.nowPlayingArtSource,
        nowPlayingSaved: holdHeart
            ? state.nowPlayingSaved
            : info.nowPlayingSaved,
        nowPlayingSavedPid: holdHeart
            ? state.nowPlayingSavedPid
            : info.nowPlayingSavedPid,
      );
    } on WaxDeckApiException {
      // Metadata is decoration; playback carries on without it.
    }
  }

  /// Keeps the announcement on screen, or drops the one already kept.
  ///
  /// Optimistic, because the heart is a toggle and a fifteen-second poll
  /// is not a response time. The state flips first and reverts if the
  /// call fails; the caller surfaces the message, since neither playing
  /// surface can.
  ///
  /// The line sent is the one the listener is looking at rather than
  /// whatever the station is announcing by the time the request lands: a
  /// station rolls over between polls, and a save resolved server-side
  /// against the live title would sometimes keep the next song.
  Future<void> toggleSaveNowPlaying() async {
    final station = state.station;
    final line = state.nowPlaying;
    if (station == null || line == null || line.isEmpty) return;
    final generation = ++_saveGen;
    // True from the tap until the call settles, so the title poll cannot
    // overwrite a flip the server has not been told about yet.
    _saving = true;
    // The song this tap is about. A rollover mid-call means the answer
    // belongs to a song nobody is looking at, so it is dropped rather
    // than applied to whatever replaced it.
    bool stillTheSameSong() =>
        generation == _saveGen &&
        state.station?.pid == station.pid &&
        state.nowPlaying == line;

    final held = state;
    final wasSaved = held.nowPlayingSaved;
    final heldPid = held.nowPlayingSavedPid;
    // The tapping account's, past the wait below.
    final repository = ref.read(repositoryProvider);
    state = held.withSaved(saved: !wasSaved);
    try {
      if (wasSaved) {
        // An untap crossing its own save has no pid yet, so it waits for
        // the row that save is creating. Leaving it instead would put
        // the row on the server with nothing left pointing at it: the
        // next poll finds it, fills the heart back in, and the song
        // stays kept - the opposite of what the last tap asked for.
        final pid = heldPid ?? await _pendingSavePID(line);
        if (pid != null) {
          await repository.deleteRadioSavedSong(pid);
          _noteSavedList((list) => list.noteRemoved(pid));
        }
      } else {
        final save = repository.saveRadioSong(
          stationPid: station.pid,
          nowPlaying: line,
        );
        _pendingSave = (line: line, save: save);
        try {
          final song = await save;
          _noteSavedList((list) => list.noteSaved(song));
          if (stillTheSameSong()) {
            state = state.withSaved(saved: true, pid: song.pid);
          }
        } finally {
          // Only if it is still this save's turn: a later tap has
          // already published its own.
          if (_pendingSave?.save == save) _pendingSave = null;
        }
      }
    } on Object {
      if (stillTheSameSong()) {
        state = state.withSaved(saved: wasSaved, pid: heldPid);
      }
      rethrow;
    } finally {
      if (generation == _saveGen) _saving = false;
    }
  }

  /// Tells the saved-songs list what the heart just did, where one is
  /// open: it is read once per visit, and nothing else would tell it.
  void _noteSavedList(void Function(RadioSavedController list) note) {
    if (ref.exists(radioSavedProvider)) {
      note(ref.read(radioSavedProvider.notifier));
    }
  }

  /// A song let go of from the saved list. When it is the one the heart
  /// is holding, the heart empties now rather than on the next poll.
  void noteUnsaved(String pid) {
    if (_saving || state.nowPlayingSavedPid != pid) return;
    state = state.withSaved(saved: false);
  }

  /// The pid of the save in flight for [line], once it lands.
  ///
  /// Null when there is none, when the one in flight belongs to another
  /// announcement, or when it failed - all three mean there is no row to
  /// take back. A third tap inside one round trip is still the poll's to
  /// settle: this pairs a tap with the save it crossed, not a run of
  /// them with each other.
  Future<String?> _pendingSavePID(String line) async {
    final pending = _pendingSave;
    if (pending == null || pending.line != line) return null;
    try {
      return (await pending.save).pid;
    } on Object {
      // The save the untap was waiting on failed, so nothing was stored.
      // Its own caller reports it; this one has nothing to say.
      return null;
    }
  }
}

final radioPlaybackProvider =
    NotifierProvider<RadioPlaybackController, RadioPlayback>(
      RadioPlaybackController.new,
    );

/// The cover of the library track the server matched the station's ICY
/// title to, or null when it matched none - which is most of the time,
/// and is not a failure: the caller falls back to the station's logo.
///
/// A URL rather than a fetch: the play-info answer carries the match's
/// versioned art URL, so a replaced cover is a new URL. The endpoint
/// walks the album and artist chain, so a track with no cover of its own
/// still draws its album's.
///
/// Selected down to what decides the answer, so the title moving without
/// the match moving does not rebuild this.
///
/// Two rungs, in this order. A library match costs the server no network
/// and is the common answer for somebody listening to a station playing
/// music they own; only on its miss does the second rung apply, and only
/// when the server says it has something - the endpoint 404s otherwise,
/// and asking anyway would be a request per poll on every station whose
/// titles never resolve. What is behind the second rung is a MusicBrainz
/// and Cover Art Archive lookup the operator has to have switched on.
final radioNowPlayingArtProvider = Provider<String?>((ref) {
  final match = ref.watch(
    radioPlaybackProvider.select((p) => p.nowPlayingItemArtUrl),
  );
  if (match != null) return match;
  final repository = ref.watch(repositoryProvider);
  final external = ref.watch(
    radioPlaybackProvider.select(
      (p) => p.nowPlayingArtKey == null
          ? null
          : (pid: p.station?.pid, key: p.nowPlayingArtKey!),
    ),
  );
  if (external?.pid == null) return null;
  return repository.radioNowPlayingArtUrlFor(external!.pid!, external.key);
});
