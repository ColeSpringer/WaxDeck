import 'dart:async';
import 'dart:math' as math;

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/art_source_label.dart';
import '../artwork/artwork_providers.dart';
import '../l10n/l10n.dart';
import '../media_view.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../radio/add_station.dart';
import '../radio/radio_controller.dart';
import '../shell/asked_from.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'autoplay_gate.dart';
import 'output_volume.dart';
import 'player_screen.dart';

/// The player's radio face: one station, live, and nothing that implies
/// otherwise.
///
/// Radio never enters the queue, so there is no seek bar, no next, no
/// repeat, and no speed. What it has instead is the station itself - the
/// logo on a platter, what the stream says is playing, and a way into
/// the library for the track it just named.
///
/// Laid out the way the deck bar composes the same things: the live
/// pill leads the song line, and the song's two verbs join the sleep
/// timer in the action row under the stop control rather than hanging
/// on a row of their own between the title and the transport.
class RadioFace extends ConsumerWidget {
  const RadioFace({required this.playback, super.key});

  final RadioPlayback playback;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final station = playback.station!;
    final blocked = ref.watch(autoplayBlockedProvider);
    final controller = ref.read(radioPlaybackProvider.notifier);
    final engine = ref.watch(audioEngineProvider);

    return StreamBuilder<bool>(
      stream: engine.playingStream,
      initialData: engine.playing,
      builder: (context, snapshot) {
        // A station still buffering is a station that is on, and the one
        // control here turns it off: reading the engine alone would
        // offer "Play" during the wait and stop the stream when it was
        // pressed. The parentheses are load-bearing - `??` binds looser
        // than `||`, so the tuning flag would be consulted only in the
        // case the stream has not emitted yet, which is never.
        final playing =
            ((snapshot.data ?? engine.playing) || playback.starting) &&
            !blocked;
        // The song's cover when the server matched one, the logo
        // otherwise, and the shape that suits whichever answered. The
        // deck bar and the mini window draw the same thing through the
        // same mapping: a cover worth showing full screen is worth
        // showing on the bar the face collapses into.
        final art = waxRadioArtwork(
          ref.watch(artworkStoreProvider),
          ref.watch(repositoryProvider),
          station,
          ref.watch(radioNowPlayingArtProvider),
        );
        final onTheRecord = art.onTheRecord;
        return PlayerScaffold(
          ids: radioPlayerIds,
          now: NowPlayingData(
            title: station.name,
            artwork: art.artwork,
            domain: WaxDomain.radio,
            shape: art.shape,
            position: Duration.zero,
            duration: Duration.zero,
            live: true,
            playing: playing,
          ),
          // The picture on a radio face routinely belongs to somebody
          // else: a cover the station named in its stream, or one a
          // provider answered for a parsed title. It says so, and only
          // while it is that cover - the station logo underneath is the
          // station's own and carries no mark.
          artworkCaption: !onTheRecord
              ? null
              : artSourceLabelWithBorrow(
                  context.l10n,
                  playback.nowPlayingArtSource,
                ),
          // The mark above turns over with the songs, so the line under
          // the platter is kept whether or not this one carries it: a
          // slot that came and went would resize the platter at every
          // title change the station makes.
          artworkCaptionReserved: true,
          onCollapse: () => leavePlayer(context),
          trailingHeaderActions: <Widget>[
            // A new button for a new station: its name reads the same on
            // every station, and an identifier changing on its own is
            // never resent.
            _FavoriteButton(
              key: ValueKey(SemanticsIds.radioFavorite(station.pid)),
              station: station,
            ),
            _StationMenu(station: station),
          ],
          // Follows the shape: the ring traces a circle's edge and reads
          // as a hoop thrown over a square. The LIVE pill still says the
          // stream is running.
          heroOverlay: onTheRecord ? null : PlatterRing(playing: playing),
          subtitleOverride: LiveLine(playback.nowPlaying),
          transport: TransportCluster(
            ids: radioPlayerIds,
            playing: playing,
            // Stop, not pause: a paused live stream resumes at the live
            // edge anyway, and the transport should not pretend
            // otherwise. Which of stop and start it is belongs to the
            // controller, which is the one thing that can see why a
            // station is silent.
            live: true,
            onPlayPause: () => unawaited(controller.toggle()),
          ),
          volume: const RadioVolumeRow(),
          // A station nobody has named has no song to keep or look up;
          // their slots stay, blank, so the timer does not move.
          actionRow: Wrap(
            alignment: WrapAlignment.center,
            crossAxisAlignment: WrapCrossAlignment.center,
            spacing: WaxSpace.s8,
            runSpacing: WaxSpace.s8,
            children: <Widget>[
              if (playback.nowPlaying case final song?) ...<Widget>[
                _SaveSong(saved: playback.nowPlayingSaved),
                _FindInLibrary(track: song),
              ] else
                for (final glyph in <WaxGlyph>[WaxIcons.heart, WaxIcons.search])
                  _BlankSlot(glyph),
              const SleepTimerButton(session: null),
            ],
          ),
        );
      },
    );
  }
}

/// A song verb's place while the station names no song: the button's
/// size, drawn and read as nothing.
class _BlankSlot extends StatelessWidget {
  const _BlankSlot(this.glyph);

  final WaxGlyph glyph;

  @override
  Widget build(BuildContext context) => Visibility(
    visible: false,
    maintainSize: true,
    maintainAnimation: true,
    maintainState: true,
    child: WaxIconButton(glyph: glyph, label: '', onPressed: null),
  );
}

/// The handles the radio face's own controls carry. Its transport is
/// one button and it has no seek, so most of the player's set is absent
/// here rather than pointing at controls that are not drawn.
const radioPlayerIds = PlayerIds(
  surface: SemanticsIds.playerSurface,
  collapse: SemanticsIds.playerBack,
  play: SemanticsIds.playerToggle,
);

/// The thin amber arc that turns while a station plays.
///
/// The one piece of ambient motion in the app, and the only honest one
/// available: a live stream has no position, so nothing here can be
/// derived from playback except whether it is happening. Still under
/// reduced motion, where a rotating ring is exactly what that setting
/// is about.
class PlatterRing extends StatefulWidget {
  const PlatterRing({required this.playing, super.key});

  final bool playing;

  @override
  State<PlatterRing> createState() => _PlatterRingState();
}

class _PlatterRingState extends State<PlatterRing>
    with SingleTickerProviderStateMixin {
  late final AnimationController _spin = AnimationController(
    vsync: this,
    duration: const Duration(seconds: 4),
  );

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _sync();
  }

  @override
  void didUpdateWidget(covariant PlatterRing old) {
    super.didUpdateWidget(old);
    if (old.playing != widget.playing) _sync();
  }

  void _sync() {
    final animate = widget.playing && WaxMotion.of(context).animationsEnabled;
    if (animate && !_spin.isAnimating) {
      _spin.repeat();
    } else if (!animate && _spin.isAnimating) {
      _spin.stop();
    }
  }

  @override
  void dispose() {
    _spin.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return IgnorePointer(
      child: AnimatedBuilder(
        animation: _spin,
        builder: (context, _) => CustomPaint(
          painter: _RingPainter(
            turns: _spin.value,
            color: colors.accent,
            track: colors.hairline,
          ),
        ),
      ),
    );
  }
}

class _RingPainter extends CustomPainter {
  const _RingPainter({
    required this.turns,
    required this.color,
    required this.track,
  });

  final double turns;
  final Color color;
  final Color track;

  @override
  void paint(Canvas canvas, Size size) {
    final extent = math.min(size.width, size.height);
    if (extent <= 0) return;
    final rect = Rect.fromCenter(
      center: Offset(size.width / 2, size.height / 2),
      width: extent - 4,
      height: extent - 4,
    );
    final stroke = Paint()
      ..style = PaintingStyle.stroke
      ..strokeWidth = 2
      ..strokeCap = StrokeCap.round;
    canvas.drawCircle(rect.center, rect.width / 2, stroke..color = track);
    // A quarter turn of arc, so the ring reads as moving rather than as
    // a second border.
    canvas.drawArc(
      rect,
      turns * 2 * math.pi,
      math.pi / 2,
      false,
      stroke..color = color,
    );
  }

  @override
  bool shouldRepaint(_RingPainter old) =>
      old.turns != turns || old.color != color || old.track != track;
}

/// The shortcut into the library for the track a station just named.
class _FindInLibrary extends StatelessWidget {
  const _FindInLibrary({required this.track});

  final String track;

  @override
  Widget build(BuildContext context) {
    return WaxIconButton(
      glyph: WaxIcons.search,
      label: context.l10n.playerFindInLibrary(track),
      semanticsId: SemanticsIds.playerFindInLibrary,
      // `go`, not `push`. A search is a location a stranger can open, so
      // the routing rule already says which verb it takes - and pushing
      // it from here was not merely untidy but broken: the player is an
      // overlay on the root navigator and `/search` lives inside the
      // shell, so pushing built a second shell whose navigator key was
      // already reserved. The assertion that fired took the navigation
      // and the face's own rebuild with it, which is why the button
      // looked dead and the station's title went blank beside it.
      onPressed: () => context.go(WaxRoute.searchFor(track)),
    );
  }
}

/// The heart that keeps the song a station just named.
///
/// It says *song*, never favourite, and that wording is load-bearing:
/// the star in the header means "pin this station to the dial", and two
/// affordances on one face that both read as favouriting would blur into
/// each other.
class _SaveSong extends ConsumerWidget {
  const _SaveSong({required this.saved});

  final bool saved;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    return WaxIconButton(
      glyph: WaxIcons.heart,
      label: saved
          ? context.l10n.playerForgetSong
          : context.l10n.playerSaveSong,
      active: saved,
      semanticsId: SemanticsIds.playerSaveSong,
      onPressed: () => unawaited(saveNowPlayingSong(context, ref)),
    );
  }
}

/// Taps the heart and reports a refusal. The controller flips the state
/// optimistically and reverts on failure, so the only thing left to do
/// here is say what went wrong - a full list being the refusal worth
/// reading, since nothing else on these surfaces explains it.
Future<void> saveNowPlayingSong(
  BuildContext context,
  WidgetRef ref, {
  String? location,
}) async {
  final asked = AskedFrom.of(context);
  final l10n = context.l10n;
  final radio = ref.read(radioPlaybackProvider.notifier);
  final song = ref.read(radioPlaybackProvider).nowPlaying;
  final subject = savedSongSubject(song ?? '');
  try {
    await radio.toggleSaveNowPlaying();
    asked.settled(ShellChannel.radio, subject);
  } on WaxDeckApiException catch (e) {
    asked.failed(
      explainRefusal(l10n, e),
      about: NotificationKind.radio,
      location: location ?? asked.location,
      channel: ShellChannel.radio,
      subject: subject,
      name: song,
    );
  }
}

class _FavoriteButton extends ConsumerWidget {
  const _FavoriteButton({super.key, required this.station});

  final RadioStation station;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final pinned = ref.watch(radioFavoritesProvider).contains(station.pid);
    return WaxIconButton(
      glyph: WaxIcons.star,
      label: pinned
          ? context.l10n.playerUnpinStation
          : context.l10n.playerPinStation,
      active: pinned,
      semanticsId: SemanticsIds.radioFavorite(station.pid),
      onPressed: () => unawaited(_pin(context, ref)),
    );
  }

  /// A full dial is a refusal worth reading; the star has nowhere to
  /// put one, so it goes where the hub's does.
  Future<void> _pin(BuildContext context, WidgetRef ref) async {
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    final refusal = await ref
        .read(radioFavoritesProvider.notifier)
        .toggle(station.pid);
    sayRadioPin(asked, l10n, station.pid, refusal, name: station.name);
  }
}

class _StationMenu extends ConsumerWidget {
  const _StationMenu({required this.station});

  final RadioStation station;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    // Offered only where it means something: nothing connected, or the
    // whole dial silenced in settings, and a per-station switch would
    // name a setting with no effect. Same rule as the hub's menu.
    final scrobbling = ref.watch(radioScrobblingProvider);
    final muted = ref
        .watch(radioScrobbleMutedProvider)
        .contains(station.pid.toUpperCase());
    return WaxMenuButton<String>(
      semanticsId: SemanticsIds.radioMenu(station.pid),
      label: l10n.playerStationMenu(station.name),
      items: <WaxMenuItem<String>>[
        WaxMenuItem<String>(
          value: 'hub',
          label: l10n.playerAllStations,
          glyph: WaxIcons.radio,
        ),
        if (station.homepageUrl != null)
          WaxMenuItem<String>(
            value: 'homepage',
            label: l10n.playerStationWebsite,
            semanticsId: SemanticsIds.playerStationInfo,
          ),
        if (scrobbling)
          WaxMenuItem<String>(
            value: 'scrobble',
            label: muted
                ? l10n.radioScrobbleStationResume
                : l10n.radioScrobbleStationMute,
            semanticsId: SemanticsIds.radioScrobbleToggle(station.pid),
          ),
        WaxMenuItem<String>(
          value: 'edit',
          label: l10n.playerEditStation,
          glyph: WaxIcons.edit,
          semanticsId: SemanticsIds.radioEdit(station.pid),
        ),
      ],
      onSelected: (choice) => unawaited(switch (choice) {
        'hub' => Future<void>.sync(() {
          final router = GoRouter.of(context);
          // Once the player has gone: on web its pop lands later, and
          // would undo a move made before it.
          return leaveWith(router).then((_) => router.go(WaxRoute.radio));
        }),
        'homepage' => openStationHomepage(context, station),
        'scrobble' => toggleStationScrobble(context, ref, station),
        _ => showAddStationDialog(context, editing: station),
      }),
    );
  }
}

/// This device's output level while a station plays.
///
/// The same two conditions the item face reads: the platform gives
/// local output a level to set, which is desktop and web. A station is
/// the engine's output like anything else.
class RadioVolumeRow extends ConsumerWidget {
  const RadioVolumeRow({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    if (!ref.watch(localVolumeAvailableProvider)) {
      return const SizedBox.shrink();
    }
    final level = ref.watch(outputVolumeProvider).clamp(0.0, 1.0);
    final volume = ref.read(outputVolumeProvider.notifier);
    return WaxSlider(
      value: level,
      label: context.l10n.playerVolume,
      glyph: WaxIcons.volume,
      mutedGlyph: WaxIcons.volumeMuted,
      trackWidth: 220,
      // Centred under a centred transport: without the counterweight
      // the row's midpoint sits half a glyph box right of the track's,
      // which is the level looking shifted on the full-screen face.
      balanced: true,
      semanticsId: SemanticsIds.radioVolume,
      muteSemanticsId: SemanticsIds.radioMute,
      onChanged: (value) => unawaited(volume.set(value)),
      onMute: () => unawaited(volume.toggleMute()),
    );
  }
}
