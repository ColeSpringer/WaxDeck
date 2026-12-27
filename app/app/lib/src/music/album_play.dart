import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../player/now_playing_controller.dart';
import '../providers.dart';
import '../queue/queue_drag.dart';
import '../queue/queue_state.dart';
import '../shell/routes.dart';
import '../shell/shell_messages.dart';
import 'music_controllers.dart';

/// Plays an album's [tracks] into the dock, as the album. The album
/// screen's buttons and a release card's play affordance both end here.
void playAlbum(
  WidgetRef ref, {
  required String pid,
  required String title,
  required List<ItemSummary> tracks,
  bool shuffle = false,
}) => _playAlbum(
  ref.read(nowPlayingProvider.notifier),
  pid: pid,
  title: title,
  tracks: tracks,
  shuffle: shuffle,
);

/// Plays album [pid] from its cover alone: the tracks are read the way a
/// queue drop reads an album. [label] is the name the card showed, which the
/// queue carries.
Future<void> playAlbumPid(
  WidgetRef ref,
  String pid, {
  required String label,
  bool shuffle = false,
}) async {
  // Read before the await: the card may be gone when the tracks land,
  // and the play is honoured anyway.
  final repository = ref.read(repositoryProvider);
  final playback = ref.read(nowPlayingProvider.notifier);
  final messenger = ref.read(shellMessengerProvider);
  void failed(String Function(AppLocalizations l10n) why, {String? name}) =>
      messenger.problemLocalized(
        why,
        about: NotificationKind.library,
        location: WaxRoute.musicBucket(MusicDimension.albums, pid),
        channel: ShellChannel.playback,
        subject: pid,
        name: name,
      );
  try {
    final tracks = await bucketItems(
      repository,
      facet: MusicDimension.albums.wireName,
      facetKey: musicFacetKey(MusicDimension.albums, pid),
    );
    final plays = _playAlbum(
      playback,
      pid: pid,
      title: label,
      tracks: tracks,
      shuffle: shuffle,
    );
    if (!plays) failed((l10n) => l10n.playerNothingToPlay(label));
  } on WaxDeckApiException catch (error) {
    failed((l10n) => explainError(l10n, error), name: label);
  }
}

/// Whether [tracks] play, which none do not.
bool _playAlbum(
  NowPlayingController playback, {
  required String pid,
  required String title,
  required List<ItemSummary> tracks,
  required bool shuffle,
}) => playback.play(
  tracks,
  shuffle: shuffle,
  source: QueueSource(kind: QueueSourceKind.album, label: title, pid: pid),
);
