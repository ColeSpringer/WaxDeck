import 'package:flutter/foundation.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../auth/auth_controller.dart';
import '../connect/queue_gateway.dart';
import '../home/stopped_queues.dart';
import '../l10n/l10n.dart';
import '../l10n/off_tree.dart';
import '../player/now_playing_controller.dart';
import '../providers.dart';
import '../queue/queue_persistence.dart';
import '../queue/queue_state.dart';
import '../sync/sync_providers.dart';
import 'auto_browse.dart';

/// Registers the OS media session: the Android notification and Auto's
/// browse tree, the browser's MediaSession, MPRIS on Linux, and the
/// Windows transport controls.
///
/// One registration for all of them. audio_service is federated, so
/// Linux and Windows are implementations of the same interface the
/// handler already speaks (`audio_service_mpris`, `audio_service_win`)
/// rather than a port of their own: a second port per desktop would be
/// three ways to describe one thing that is playing, which is three
/// chances for them to disagree.
///
/// Every control lands on the same queue the screen is looking at, so a
/// leaf tapped on the head unit plays through a full playback session
/// (resume, checkpoints, listen accounting, skip maps, and the offline
/// download fallback all work from the car exactly as they do on
/// screen, and it mirrors to Connect like any other), and a skip there
/// steps the queue rather than something only the car can see.
Future<void> initMediaSession(ProviderContainer container) async {
  if (!_hasMediaSession) {
    container.read(mediaSessionProvider).unavailable();
    return;
  }
  final db = container.read(mirrorDatabaseProvider);
  final queue = container.read(queueGatewayProvider);
  // Only where there is a mirror to serve it from, which is what makes the
  // tree work offline. The web build has neither a mirror nor a drawer to
  // appear in.
  final browse = db == null ? null : browseSource(container, db);
  try {
    final handler = await initWaxDeckAudioService(
      engine: container.read(audioEngineProvider),
      browse: browse,
      onPlay: queue.play,
      // Through playback, so a load of its own under way lands paused
      // rather than starting what the press stopped; a station pauses in
      // place, for this surface's own play to resume.
      onPause: queue.pauseInPlace,
      // The engine cannot let go of a tuned station.
      onStop: queue.stop,
      // Swiping the app out of the recents list, which is a departure
      // rather than a stop: the same two things the desktop close does,
      // and for the same reason. The foreground service outlives the
      // task, so without this the checkpoint, the listen report and the
      // queue were left exactly where a stop leaves them - standing.
      onGoingAway: () async {
        await Future.wait(<Future<void>>[
          container.read(nowPlayingProvider.notifier).goingAway(),
          container.read(queuePersistenceProvider).flush(),
        ]);
      },
      onSkipNext: queue.next,
      onSkipPrevious: queue.previous,
      // The session's timeline, not the engine's: a book's scrubber spans
      // the book, and a stream the server cut starts its clock at the cut.
      onSeek: queue.seek,
      position: () =>
          queue.session?.displayPosition ??
          container.read(audioEngineProvider).position,
      onPlayFromMediaId: (id) => playBrowseLeaf(container, browse, id),
      // The device's language rather than the app's: the channel is
      // listed in the system's own settings.
      channelName: l10nFor(container.read(systemLocalesProvider))
          .autoPlaybackChannel,
      controlLabels: mediaControlLabels(container.read(offTreeL10nProvider)),
      onSkipToQueueItem: queue.jumpTo,
      // Passed from here because this is the side of the boundary that
      // can see the design system: waxdeck_player has no waxdeck_ui to
      // read the token from. The dark palette's accent is
      // the one to send - a notification tint is read against the
      // system's own surface, not against the app's current theme.
      notificationColor: WaxColors.dark.accent,
    ).timeout(_registrationLimit);
    // The sleep timer's extension button, the now-playing metadata, and
    // the queue a head unit renders all reach the session through this.
    container.read(mediaSessionProvider).bind(handler);
    container.listen(
      offTreeL10nProvider,
      (_, copy) => handler.controlLabels = mediaControlLabels(copy),
    );
  } on Object catch (failure) {
    // A media session is an amenity, not a dependency: a Linux session
    // with no D-Bus to talk to, or a platform that refuses the
    // registration, must cost the lock screen and nothing else. Failing
    // here would be an app that will not launch because the shell it was
    // started from has no notification area.
    debugPrint('OS media session unavailable: $failure');
    container.read(mediaSessionProvider).unavailable();
  }
}

/// The browse tree over [db], reading the app's copy and its session at
/// each browse.
MirrorBrowseSource browseSource(
  ProviderContainer container,
  MirrorDatabase db,
) => MirrorBrowseSource(
  db,
  l10n: () => container.read(offTreeL10nProvider),
  history: () => _stoppedSessions(container),
);

/// The queues the account stopped, asked once the launch knows who that is:
/// a head unit can open the tree while the app is still starting.
Future<List<PlaybackSessionHistoryEntry>> _stoppedSessions(
  ProviderContainer container,
) async {
  final session = await container.read(authControllerProvider.future);
  if (!session.authenticated) return const <PlaybackSessionHistoryEntry>[];
  return container.read(repositoryProvider).listPlaybackSessionHistory();
}

/// Plays the leaf [id] of [tree]: a queue put back where it stopped, a long
/// track at its place, or an item by itself.
Future<void> playBrowseLeaf(
  ProviderContainer container,
  MirrorBrowseSource? tree,
  String id,
) async {
  final playback = container.read(nowPlayingProvider.notifier);
  if (tree?.resumedPid(id) case final pid?) {
    await playback.playPids(
      [pid],
      source: QueueSource(kind: QueueSourceKind.single, label: '', pid: pid),
      useSavedPosition: true,
    );
  } else if (tree != null && tree.isQueue(id)) {
    final session = await tree.queueOf(id);
    if (session == null) return;
    resumeStoppedQueue(playback, session);
    await playback.settled;
  } else {
    await container.read(queueGatewayProvider).playItem(id);
  }
}

/// The transport buttons' words, from the app's copy.
MediaControlLabels mediaControlLabels(AppLocalizations l10n) =>
    MediaControlLabels(
      play: l10n.autoControlPlay,
      pause: l10n.autoControlPause,
      stop: l10n.autoControlStop,
      previous: l10n.autoControlPrevious,
      next: l10n.autoControlNext,
      back: l10n.autoControlBack,
      forward: l10n.autoControlForward,
    );

/// How long registration may take before the app goes on without it.
///
/// Awaited before `runApp`, and a `try` catches a throw but not a hang -
/// which is the realistic failure on the desktops, where a session bus
/// can accept a connection and never answer.
const Duration _registrationLimit = Duration(seconds: 5);

/// Whether this platform has a media session to register.
///
/// Everything WaxDeck ships on does.
bool get _hasMediaSession =>
    kIsWeb ||
    defaultTargetPlatform == TargetPlatform.android ||
    defaultTargetPlatform == TargetPlatform.linux ||
    defaultTargetPlatform == TargetPlatform.windows;
