import 'package:flutter/widgets.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart' show NowPlayingLink;

import '../books/book_dimension.dart';
import '../l10n/l10n.dart';
import '../music/music_controllers.dart';
import '../shell/routes.dart';

/// Where the two lines naming what is playing lead, on every surface that
/// draws them: a track's title to its album and its artist line to the
/// artist, an episode's to itself and its show, a book's to itself and
/// its first author. A null one leads nowhere, and its line is text.
///
/// A generic row of an episode names no show, and its line is text.
({NowPlayingLink? title, NowPlayingLink? subtitle}) nowPlayingLinks(
  BuildContext context,
  ItemSummary item, {
  String? titleId,
  String? subtitleId,
}) {
  final l10n = context.l10n;
  NowPlayingLink to(String location, String hint, String? id) => NowPlayingLink(
    hint: hint,
    semanticsId: id,
    onPressed: () {
      final router = GoRouter.of(context);
      router.openDoor(location, from: router.topLocation, once: true);
    },
  );
  final by = item.artistPid;
  switch (item.mediaType) {
    case MediaType.music:
      return (
        title: switch (item.albumPid) {
          final album? => to(
            WaxRoute.musicBucket(MusicDimension.albums, album),
            l10n.libraryMenuGoToAlbum,
            titleId,
          ),
          null => null,
        },
        subtitle: by == null
            ? null
            : to(
                WaxRoute.musicBucket(MusicDimension.artists, by),
                l10n.libraryMenuGoToArtist,
                subtitleId,
              ),
      );
    case MediaType.podcast:
      final show = item is EpisodeSummary ? item.showPid : null;
      return (
        title: to(
          show == null
              ? WaxRoute.episode(item.pid)
              : WaxRoute.showEpisode(show, item.pid),
          l10n.libraryMenuOpenEpisode,
          titleId,
        ),
        subtitle: show == null
            ? null
            : to(WaxRoute.show(show), l10n.playerGoToShow, subtitleId),
      );
    case MediaType.audiobook:
      return (
        title: to(WaxRoute.book(item.pid), l10n.libraryMenuOpenBook, titleId),
        subtitle: by == null
            ? null
            : to(
                WaxRoute.bookBucket(BookDimension.authors, by),
                l10n.libraryMenuGoToAuthor,
                subtitleId,
              ),
      );
  }
}
