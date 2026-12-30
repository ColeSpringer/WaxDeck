import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../books/book_dimension.dart';
import '../discovery/discovery_actions.dart';
import '../home/pin_action.dart';
import '../home/pinned_controller.dart';
import '../l10n/l10n.dart';
import '../music/album_detail.dart';
import '../music/music_controllers.dart';
import '../podcasts/episode_fetch.dart';
import '../settings/settings_registry.dart';
import '../sharing/share_dialog.dart';
import '../shell/asked_from.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../uploads/add_to_library.dart';
import 'item_delete.dart';
import 'item_detach.dart';
import 'item_facts_sheet.dart';

/// Whether this session gets an editor door on item rows: what the
/// session already knows - the admin role, or the upload right while a
/// server is reachable - rather than a per-item fetch, which would be a
/// request per row for a menu entry. An uploader tapping an item they
/// do not own is caught by the editor's own refusal screen, which
/// exists for exactly this.
bool mayOfferItemEdit(WidgetRef ref) =>
    ref.watch(isAdminProvider) || canAddToLibrary(ref);

/// [showItemMenuSheet] for a caller holding a full summary, which is
/// most of them; the field-by-field form exists for the search hits,
/// which carry no summary, and the album screen, which substitutes its
/// own release handle for the row's.
Future<void> showItemMenuForSummary(
  BuildContext context,
  WidgetRef ref,
  ItemSummary item, {
  bool withPin = false,
  void Function(WidgetRef ref)? onPlay,
  bool inProgress = false,
  bool withOpen = false,
  int? sharePositionMs,
  String? from,
  List<Widget> Function(VoidCallback close)? extras,
}) => showItemMenuSheet(
  context,
  ref,
  pid: item.pid,
  title: item.title,
  mediaType: item.mediaType,
  artist: item.artist,
  artistPid: item.artistPid,
  album: item.album,
  albumPid: item.albumPid,
  withPin: withPin,
  onPlay: onPlay,
  inProgress: inProgress,
  withOpen: withOpen,
  showPid: item is EpisodeSummary ? item.showPid : null,
  sharePositionMs: sharePositionMs,
  from: from,
  extras: extras,
);

/// The overflow sheet behind an item row, one component for every
/// surface that lists items: album tracks, playlist members, search
/// hits, queue entries, the listing rows, and the home shelves. A row
/// opens it from its kebab, a right click, or - where the surface has
/// not claimed the gesture for multi-select - a long press.
///
/// What it holds follows the item, and it always holds something: the
/// editor door for the sessions that can use it, then a book's or an
/// episode's own screen where the caller passes [withOpen] (only where the
/// row's own tap does not open it: a shelf whose tap resumes, a queue or
/// playlist row whose tap plays), an episode beneath its show where the
/// caller knows [showPid] and the show itself beside it, an episode's
/// fetch where the caller passes
/// [episodeFetch] (a row whose own button gave way to its title), and a
/// book's play where the caller passes [onPlay], labelled Resume when
/// [inProgress]; then per medium - a
/// track's entity navigation or a book's author, pin rows where the
/// caller had a pin affordance to keep (a book's pins itself), the
/// instant mix, and the album share; a share link for an episode or a
/// book, whose only handles are themselves, offering [sharePositionMs]
/// as an episode's start; and the caller's own [extras], each closing the
/// sheet with what it is handed.
///
/// [from] is the page on screen, for a caller that stands beside the
/// shell's pages rather than on one.
///
/// The music-only gating on the navigation rows is load-bearing: an
/// audiobook carries its author as `artistPid`, and routing that into
/// the Music hub's artist bucket would be a wrong answer dressed as a
/// door. A book's goes to its author's page under Books instead.
Future<void> showItemMenuSheet(
  BuildContext context,
  WidgetRef ref, {
  required String pid,
  required String title,
  required MediaType mediaType,
  String? artist,
  String? album,
  String? artistPid,
  String? albumPid,
  bool withGoToAlbum = true,
  bool withPin = false,
  void Function(WidgetRef ref)? onPlay,
  bool inProgress = false,
  bool withOpen = false,
  String? showPid,
  EpisodeFetchVerbs? episodeFetch,
  int? sharePositionMs,
  String? from,
  List<Widget> Function(VoidCallback close)? extras,
}) async {
  // Captured before the sheet, which outlives the row that opened it: a
  // queue entry scrolls into collapsed history, a sync delta rewrites a
  // playlist. The root navigator, the router, and [asked] all outlive the
  // row, so what was tapped still happens.
  final rootContext = Navigator.of(context, rootNavigator: true).context;
  final router = GoRouter.of(context);
  final asked = AskedFrom.of(context);
  final l10n = context.l10n;
  final pinnedController = ref.read(pinnedEntitiesProvider.notifier);
  // The page that raised the sheet, when it is a branch page: read off
  // its own route, which stays exact for a pushed one. The overlays (the
  // queue, the player) and the side panel sit beside the shell's
  // branches, not in one, so they have none.
  final here =
      from ??
      (StatefulNavigationShell.maybeOf(context) == null
          ? null
          : GoRouterState.of(context).matchedLocation);
  final music = mediaType == MediaType.music;
  final episodeLocation = showPid == null
      ? WaxRoute.episode(pid)
      : WaxRoute.showEpisode(showPid, pid);
  await showWaxOptionSheet(
    context,
    builder: (sheetContext) => Consumer(
      // Its own Consumer, as the pin sheet's: the pin rows flip live
      // under a tap, and the gating reads roles through a ref that is
      // the sheet's own rather than the possibly-gone row's.
      builder: (_, sheetRef, _) {
        void close() => Navigator.of(sheetContext).pop();
        // A door to the page the sheet stands on goes nowhere, so it is
        // not drawn: Go to author on that author's page, and the like.
        bool leads(String location) => here != location;
        void open(String location) {
          close();
          router.openDoor(location, from: here, once: true);
        }

        // The sheet names the item it was raised for. The rows are
        // shared ids on every surface, so without this a menu on the
        // wrong row is indistinguishable from the right one to a test -
        // which is how a misaimed right click on a home card once
        // passed for the card beside it. `container` keeps the handle
        // its own node and `explicitChildNodes` leaves the rows theirs,
        // as the shelf's region does.
        return Semantics(
          container: true,
          explicitChildNodes: true,
          identifier: SemanticsIds.itemMenuSheet(pid),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              if (mayOfferItemEdit(sheetRef))
                WaxOptionRow(
                  title: l10n.reviewEditMetadata,
                  glyph: WaxIcons.edit,
                  semanticsId: SemanticsIds.editMetadata(pid),
                  onTap: () => open(WaxRoute.metadata(pid)),
                ),
              if (mediaType == MediaType.audiobook) ...<Widget>[
                if (withOpen && leads(WaxRoute.book(pid)))
                  WaxOptionRow(
                    title: l10n.libraryMenuOpenBook,
                    glyph: WaxIcons.audiobooks,
                    semanticsId: SemanticsIds.itemMenuOpenBook,
                    onTap: () => open(WaxRoute.book(pid)),
                  ),
                if (onPlay != null)
                  WaxOptionRow(
                    title: inProgress
                        ? l10n.libraryMenuResume
                        : l10n.libraryMenuPlay,
                    glyph: WaxIcons.play,
                    semanticsId: SemanticsIds.itemMenuPlay,
                    // Through the sheet's own ref, before the close: the row
                    // that raised the sheet may be gone by now.
                    onTap: () {
                      onPlay(sheetRef);
                      close();
                    },
                  ),
              ],
              if (mediaType == MediaType.podcast &&
                  withOpen &&
                  leads(episodeLocation))
                WaxOptionRow(
                  title: l10n.libraryMenuOpenEpisode,
                  glyph: WaxIcons.podcasts,
                  semanticsId: SemanticsIds.itemMenuOpenEpisode,
                  onTap: () => open(episodeLocation),
                ),
              if (episodeFetch != null)
                ?episodeFetchOptionRow(
                  l10n,
                  episodeFetch.fetch,
                  onFetch: () {
                    close();
                    episodeFetch.onFetch(rootContext);
                  },
                  onRemove: () {
                    close();
                    episodeFetch.onRemove(rootContext);
                  },
                ),
              // Every medium, right after the doors above: what the
              // editor writes is what this reads back, plus the play
              // record and the file's own facts, which nothing else
              // shows.
              WaxOptionRow(
                title: l10n.libraryMenuDetails,
                glyph: WaxIcons.info,
                semanticsId: SemanticsIds.itemMenuDetails,
                onTap: () {
                  close();
                  unawaited(
                    showItemFactsSheet(
                      rootContext,
                      pid: pid,
                      mediaType: mediaType,
                    ),
                  );
                },
              ),
              if (music &&
                  withGoToAlbum &&
                  albumPid != null &&
                  leads(WaxRoute.musicBucket(MusicDimension.albums, albumPid)))
                WaxOptionRow(
                  title: l10n.libraryMenuGoToAlbum,
                  subtitle: album,
                  glyph: WaxIcons.albums,
                  semanticsId: SemanticsIds.itemMenuGoAlbum,
                  onTap: () => open(
                    WaxRoute.musicBucket(MusicDimension.albums, albumPid),
                  ),
                ),
              if (music &&
                  artistPid != null &&
                  leads(
                    WaxRoute.musicBucket(MusicDimension.artists, artistPid),
                  ))
                WaxOptionRow(
                  title: l10n.libraryMenuGoToArtist,
                  subtitle: artist,
                  glyph: WaxIcons.artists,
                  semanticsId: SemanticsIds.itemMenuGoArtist,
                  // No label: what this sheet holds is the item's
                  // *credit*, which is not the artist entity's name.
                  // The screen resolves the card instead.
                  onTap: () => open(
                    WaxRoute.musicBucket(MusicDimension.artists, artistPid),
                  ),
                ),
              if (mediaType == MediaType.audiobook &&
                  artistPid != null &&
                  leads(WaxRoute.bookBucket(BookDimension.authors, artistPid)))
                // No subtitle: a book's credit names every author, and the
                // door opens the first one alone.
                WaxOptionRow(
                  title: l10n.libraryMenuGoToAuthor,
                  glyph: WaxIcons.artists,
                  semanticsId: SemanticsIds.itemMenuGoAuthor,
                  onTap: () => open(
                    WaxRoute.bookBucket(BookDimension.authors, artistPid),
                  ),
                ),
              if (mediaType == MediaType.podcast &&
                  showPid != null &&
                  leads(WaxRoute.show(showPid)))
                WaxOptionRow(
                  title: l10n.playerGoToShow,
                  glyph: WaxIcons.podcasts,
                  semanticsId: SemanticsIds.itemMenuGoShow,
                  onTap: () => open(WaxRoute.show(showPid)),
                ),
              if (withPin)
                for (final target in <PinTarget>[
                  if (music && albumPid != null)
                    (pid: albumPid, what: 'album', name: album ?? title),
                  if (music && artistPid != null)
                    (pid: artistPid, what: 'artist', name: artist ?? ''),
                  // A book pins itself, as the server's pinnable kinds do.
                  if (pid.startsWith('bk-'))
                    (pid: pid, what: 'book', name: title),
                ])
                  pinSheetRow(
                    sheetContext,
                    sheetRef,
                    target,
                    onTap: () {
                      close();
                      unawaited(
                        togglePinCaptured(
                          asked: asked,
                          l10n: l10n,
                          pinned: pinnedController,
                          pid: target.pid,
                          label: target.name,
                        ),
                      );
                    },
                  ),
              if (music)
                WaxOptionRow(
                  title: l10n.playerInstantMix,
                  glyph: WaxIcons.waveform,
                  semanticsId: SemanticsIds.itemMenuMix,
                  onTap: () {
                    close();
                    unawaited(
                      showInstantMixSheet(rootContext, (
                        pid: pid,
                        title: title,
                      )),
                    );
                  },
                ),
              // The escape hatch for a track a release id put on the
              // wrong album: it leaves for the album its own tags
              // imply. Behind the editor gate, because it is a catalog
              // write - and behind the album's own mbid, because the
              // server refuses a chain that carries none, which is
              // every album in a library that has never run matching.
              // Offering it there would be a confirmation promising to
              // rewrite tags, answered by a refusal.
              if (music &&
                  albumPid != null &&
                  mayOfferItemEdit(sheetRef) &&
                  (sheetRef.watch(albumDetailProvider(albumPid)).value?.mbid ??
                          '')
                      .isNotEmpty)
                WaxOptionRow(
                  title: l10n.libraryMenuDetach,
                  glyph: WaxIcons.detach,
                  semanticsId: SemanticsIds.itemMenuDetach,
                  onTap: () {
                    close();
                    unawaited(
                      confirmDetachItem(rootContext, pid: pid, title: title),
                    );
                  },
                ),
              if (music && albumPid != null)
                WaxOptionRow(
                  title: l10n.libraryMenuShareAlbum,
                  subtitle: album,
                  glyph: WaxIcons.share,
                  semanticsId: SemanticsIds.itemMenuShare,
                  onTap: () {
                    close();
                    unawaited(
                      showShareLinkDialog(
                        rootContext,
                        pid: albumPid,
                        title: album ?? title,
                      ),
                    );
                  },
                ),
              // A track's share rides its album, above; an episode or a
              // book shares itself, the way its own screen and the player
              // do.
              if (!music)
                WaxOptionRow(
                  title: l10n.playerShareLink,
                  glyph: WaxIcons.share,
                  semanticsId: SemanticsIds.itemMenuShareItem,
                  onTap: () {
                    close();
                    unawaited(
                      showShareLinkDialog(
                        rootContext,
                        pid: pid,
                        title: title,
                        // An episode's share can start where it stands;
                        // other media share from the top.
                        positionMs: mediaType == MediaType.podcast
                            ? sharePositionMs
                            : null,
                      ),
                    );
                  },
                ),
              ...?extras?.call(close),
              // Last, as destructive verbs go. An episode's download is
              // its own verb, which the podcast screens offer: on a row's
              // button, or in this menu where the button gave way.
              if (mediaType != MediaType.podcast && canDeleteItems(sheetRef))
                WaxOptionRow(
                  title: l10n.libraryDeleteFilesMenu,
                  glyph: WaxIcons.delete,
                  semanticsId: SemanticsIds.itemMenuDelete,
                  onTap: () {
                    close();
                    unawaited(
                      confirmDeleteItem(rootContext, pid: pid, title: title),
                    );
                  },
                ),
            ],
          ),
        );
      },
    ),
  );
}

/// The overflow sheet behind an album entity row - an index bucket, a
/// search hit - where the row names a release rather than an item in
/// one. Pin, which is the affordance these rows always had, plus the
/// two things an album pid supports from anywhere: a share link and an
/// instant mix seeded by the release.
Future<void> showAlbumMenuSheet(
  BuildContext context,
  WidgetRef ref, {
  required String pid,
  required String title,
}) async {
  // Captured for the reason the item menu writes out.
  final rootContext = Navigator.of(context, rootNavigator: true).context;
  final asked = AskedFrom.of(context);
  final l10n = context.l10n;
  final pinnedController = ref.read(pinnedEntitiesProvider.notifier);
  final PinTarget target = (pid: pid, what: 'album', name: title);
  await showWaxOptionSheet(
    context,
    builder: (sheetContext) => Consumer(
      builder: (_, sheetRef, _) {
        void close() => Navigator.of(sheetContext).pop();
        // Named for its entity, for the reason the item sheet's is.
        return Semantics(
          container: true,
          explicitChildNodes: true,
          identifier: SemanticsIds.itemMenuSheet(pid),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              pinSheetRow(
                sheetContext,
                sheetRef,
                target,
                onTap: () {
                  close();
                  unawaited(
                    togglePinCaptured(
                      asked: asked,
                      l10n: l10n,
                      pinned: pinnedController,
                      pid: pid,
                      label: title,
                    ),
                  );
                },
              ),
              WaxOptionRow(
                title: l10n.playerInstantMix,
                glyph: WaxIcons.waveform,
                semanticsId: SemanticsIds.itemMenuMix,
                onTap: () {
                  close();
                  unawaited(
                    showInstantMixSheet(rootContext, (pid: pid, title: title)),
                  );
                },
              ),
              WaxOptionRow(
                title: l10n.libraryMenuShareAlbum,
                glyph: WaxIcons.share,
                semanticsId: SemanticsIds.itemMenuShare,
                onTap: () {
                  close();
                  unawaited(
                    showShareLinkDialog(rootContext, pid: pid, title: title),
                  );
                },
              ),
            ],
          ),
        );
      },
    ),
  );
}
