import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/art_source_label.dart';
import '../artwork/artwork_providers.dart';
import '../books/book_dimension.dart';
import '../home/pin_action.dart';
import '../l10n/l10n.dart';
import '../library/item_menu.dart';
import '../library/list_order.dart';
import '../player/entity_star_rating_row.dart';
import '../player/now_playing_controller.dart';
import '../player/play_progress.dart';
import '../presenters/media_tiles.dart';
import '../providers.dart';
import '../queue/queue_drag.dart';
import '../queue/queue_state.dart';
import '../search/search_chrome.dart';
import '../settings/settings_registry.dart';
import '../shell/async_sliver_face.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import 'album_play.dart';
import 'music_controllers.dart';

/// What the queue an artist screen builds is a window over. One builder
/// for the three entry points, and [name] is the artist's own name or
/// empty - a stored label, never the screen's localized fallback.
///
/// [own] is false for a fallback listing (tracks that credit the artist,
/// or on releases they head): a rolling queue pages the artist's own
/// listing, which that cursor does not name, so the queue is what loaded.
QueueSource artistSource(
  String pid,
  String name,
  MusicItemsState? state, {
  bool own = true,
}) => QueueSource(
  kind: QueueSourceKind.artist,
  label: name,
  pid: pid,
  // An artist with more tracks than one page is a window, and the
  // listing's own cursor is where the queue draws the rest as it drains.
  rolling: own && (state?.hasMore ?? false),
  cursor: own ? state?.nextCursor ?? '' : '',
  // The scope the page's read, and so its cursor, was made in.
  mediaType: MediaType.music,
);

/// How many tracks an artist screen shows before it hands the rest to
/// the full listing. Enough to recognise the artist by, short enough
/// that the albums above it stay the point of the screen.
const int _topTracks = 5;

/// How many tracks a page listing the ones that credit the artist shows:
/// a guest on loose singles has no release shelf to hold the rest.
const int _creditedTracks = 50;

/// The largest facet page the browse endpoint serves.
const int _facetPageMax = 500;

/// One artist: their releases and a way into everything they play on.
/// Music only; an author's books are on their Books page.
///
/// Addressed by the artist's own pid, which is the same handle the
/// index and search hand over, so this screen is a link.
class ArtistScreen extends ConsumerWidget {
  const ArtistScreen({required this.pid, this.label, super.key});

  final String pid;

  /// The name the caller had, read when the page was opened: it holds
  /// the title until the artist's card answers, and where it does not.
  final String? label;

  MusicListing _listing(IndexDimension dimension) => (
    dimension: dimension,
    segment: pid,
    domain: BrowseDomain.music,
    order: null,
  );

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    // The artist's own tracks; for one with none, which a search hit for
    // a featured or album artist opens, the tracks that credit them, then
    // the tracks on the releases they head.
    var listing = _listing(MusicDimension.artists);
    var state = ref.watch(musicItemsProvider(listing));
    for (final credit in _ArtistCredit.values) {
      if (!(state.hasValue &&
          !state.hasError &&
          (state.value?.items.isEmpty ?? true))) {
        break;
      }
      listing = _listing(credit);
      state = ref.watch(musicItemsProvider(listing));
    }
    final own = listing.dimension == MusicDimension.artists;
    final credited = listing.dimension == _ArtistCredit.credited;
    final l10n = context.l10n;
    final items = state.value?.items ?? const <ItemSummary>[];
    // Never from an item. A track's artist field is its *credit* - "Dom
    // Kennedy feat. Ty Dolla $ign" - and the first row of a catalogue
    // is no more this artist's name than any other row is. The entity's
    // own card, which a rename reaches; the caller's label until it
    // answers.
    final card = ref.watch(entityCardProvider(pid)).value;
    final artist = card?.title ?? label;
    final name = artist ?? l10n.musicArtistUnknownName;
    // The listing answers an empty page for any key, so an empty one says
    // nothing about whether the artist is there; their card does, and the
    // page waits for it rather than drawing an empty artist.
    final unproven = state.hasValue && !state.hasError && items.isEmpty
        ? unprovenEntityFace(
            context,
            ref.watch(entityCardProvider(pid)),
            errorTitle: l10n.musicArtistLoadError,
            onRetry: () => ref.invalidate(entityCardProvider(pid)),
          )
        : null;

    return WaxScaffold(
      title: name,
      largeTitle: false,
      onBack: () =>
          context.back(fallback: WaxRoute.musicIndex(MusicDimension.artists)),
      backSemanticsId: SemanticsIds.navBack,
      actions: const <Widget>[SearchAction()],
      slivers: <Widget>[
        if (unproven != null)
          unproven
        else ...<Widget>[
          SliverToBoxAdapter(
            child: _Header(
              pid: pid,
              name: name,
              sourceName: artist ?? '',
              items: items,
              state: state.value,
              own: own,
            ),
          ),
          AsyncSliverFace<MusicItemsState>(
            state: state,
            skeletonFills: true,
            errorTitle: l10n.musicArtistLoadError,
            onRetry: () => ref.invalidate(musicItemsProvider(listing)),
            isEmpty: (_) => items.isEmpty,
            empty: (context, _) => SliverFillRemaining(
              hasScrollBody: false,
              child: EmptyState(
                title: l10n.musicArtistEmptyTitle,
                glyph: WaxIcons.artists,
                // An author with no music has their books under Books.
                actionLabel: isAuthorOnly(card)
                    ? l10n.musicArtistEmptyBooks
                    : null,
                onAction: isAuthorOnly(card)
                    ? () => unawaited(
                        context.push(
                          WaxRoute.bookBucket(BookDimension.authors, pid),
                        ),
                      )
                    : null,
                actionSemanticsId: SemanticsIds.entityAuthorBooks,
              ),
            ),
            builder: (context, _) => SliverToBoxAdapter(
              child: _Body(
                pid: pid,
                name: name,
                sourceName: artist ?? '',
                items: items,
                state: state.value,
                own: own,
                credited: credited,
              ),
            ),
          ),
        ],
      ],
    );
  }
}

class _Header extends ConsumerWidget {
  const _Header({
    required this.pid,
    required this.name,
    required this.sourceName,
    required this.items,
    required this.state,
    required this.own,
  });

  final String pid;
  final String name;

  /// The artist's own name, or empty. What the queue records.
  final String sourceName;

  final List<ItemSummary> items;
  final MusicItemsState? state;

  /// Whether [items] are the artist's own tracks; see [artistSource].
  final bool own;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    // The releases of tracks that only credit the artist are not theirs.
    final albums = own ? albumsOf(items) : const <ArtistAlbum>[];
    final loaded = state;
    void play({bool shuffle = false}) {
      if (items.isEmpty) return;
      ref
          .read(nowPlayingProvider.notifier)
          .play(
            items,
            shuffle: shuffle,
            source: artistSource(pid, sourceName, loaded, own: own),
          );
    }

    final l10n = context.l10n;
    // A floor while the read runs past its page.
    final more = loaded?.hasMore ?? false;
    return EntityHeader(
      title: name,
      metadata: [
        if (items.isNotEmpty)
          more
              ? l10n.musicArtistTrackCountAtLeast(items.length)
              : l10n.musicTrackCount(items.length),
        if (albums.isNotEmpty) l10n.musicArtistReleaseCount(albums.length),
      ].join(' · '),
      shape: ArtworkShape.circle,
      // An artist has no detail read to ride, so the mark comes off the
      // art-roles read, which answers for every entity type and carries
      // the resolved cover's provenance beside the slots.
      artworkCaption: artSourceLabelWithBorrow(
        l10n,
        ref.watch(itemArtRolesProvider(pid)).value?.artSource,
      ),
      artwork: ref
          .watch(artworkStoreProvider)
          .source(ref.watch(itemArtRolesProvider(pid)).value?.artUrl),
      actions: <WaxAction>[
        WaxAction(
          label: l10n.musicPlay,
          glyph: WaxIcons.play,
          emphasis: WaxActionEmphasis.primary,
          onPressed: items.isEmpty ? null : play,
          semanticsId: SemanticsIds.entityPlay,
        ),
        WaxAction(
          label: l10n.musicShuffle,
          glyph: WaxIcons.shuffle,
          onPressed: items.isEmpty ? null : () => play(shuffle: true),
          semanticsId: SemanticsIds.entityShuffle,
        ),
      ],
      trailing: <Widget>[
        EntityStarRatingRow(
          pid: pid,
          title: name,
          label: l10n.libraryKindArtist,
        ),
      ],
      overflow: WaxMenuButton<String>(
        semanticsId: SemanticsIds.entityOverflow,
        items: <WaxMenuItem<String>>[
          pinMenuItem<String>(
            context,
            ref,
            pid,
            value: 'pin',
            semanticsId: SemanticsIds.entityPin,
          ),
          // The entity editor's door, only for who its every save
          // answers: sort, identifier, and picture are shared by
          // everyone who can see the artist.
          if (ref.watch(isAdminProvider))
            WaxMenuItem<String>(
              value: 'edit',
              label: l10n.musicArtistEditMetadata,
              glyph: WaxIcons.edit,
              semanticsId: SemanticsIds.entityEditMetadata,
            ),
        ],
        onSelected: (value) => switch (value) {
          'edit' => context.push(WaxRoute.metadata(pid)),
          _ => unawaited(togglePin(context, ref, pid, label: name)),
        },
      ),
    );
  }
}

/// The "Appears on" shelf: releases this artist is credited on without
/// heading them.
///
/// Silent about its own absence in every direction. A library whose
/// tracks name one artist each has nothing here, which is the common
/// case and is not worth a heading over an empty row; and a lookup that
/// fails leaves the shelf out rather than putting an error under the
/// artist's own releases, because a credit shelf is an extra and the
/// screen is complete without it.
class _AppearsOn extends ConsumerWidget {
  const _AppearsOn({required this.pid});

  final String pid;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final albums = ref.watch(appearsOnProvider(pid)).value;
    if (albums == null || albums.isEmpty) return const SizedBox.shrink();
    return _ReleaseBuckets(
      title: context.l10n.musicArtistAppearsOn,
      albums: albums,
    );
  }
}

/// The shelves of an artist with no track of their own: the releases
/// they head as album artist, and the ones that credit them. A failed or
/// pending read draws nothing, as the Appears on shelf's does.
class _CreditedShelves extends ConsumerWidget {
  const _CreditedShelves({required this.pid});

  final String pid;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final own =
        ref.watch(headedReleasesProvider(pid)).value ?? const <FacetBucket>[];
    final ownPids = <String>{for (final album in own) ?album.entityPid};
    final guest = <FacetBucket>[
      for (final album
          in ref.watch(appearsOnProvider(pid)).value ?? const <FacetBucket>[])
        if (!ownPids.contains(album.entityPid)) album,
    ];
    final l10n = context.l10n;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        if (own.isNotEmpty)
          _ReleaseBuckets(title: l10n.musicArtistReleases, albums: own),
        if (guest.isNotEmpty)
          _ReleaseBuckets(title: l10n.musicArtistAppearsOn, albums: guest),
      ],
    );
  }
}

/// A shelf of album buckets, each opening and playing its release.
class _ReleaseBuckets extends ConsumerWidget {
  const _ReleaseBuckets({required this.title, required this.albums});

  final String title;
  final List<FacetBucket> albums;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final store = ref.watch(artworkStoreProvider);
    final l10n = context.l10n;
    final tiles = <MediaTileData>[
      for (final album in albums)
        releaseTile(
          album.label,
          trackCount: album.count,
          year: album.year,
          artUrl: album.artUrl,
          l10n: l10n,
          store: store,
          semanticsId: SemanticsIds.entityAlbum(album.entityPid!),
        ),
    ];

    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        const SizedBox(height: WaxSpace.s16),
        ShelfRow(
          title: title,
          items: tiles,
          onTapItem: (tile) {
            // Positional, for the reason the Releases shelf above is:
            // two releases can share a title and tiles carry no value
            // equality, so matching on the text would open the first of
            // them twice.
            final at = tiles.indexOf(tile);
            if (at < 0) return;
            // Pushed, not gone to: an album is declared under the albums
            // index, so `go` would rebuild that ancestry and throw this
            // artist away.
            unawaited(
              context.push(
                WaxRoute.musicBucket(
                  MusicDimension.albums,
                  albums[at].entityPid!,
                ),
                extra: albums[at].label,
              ),
            );
          },
          onPlayItem: (tile) {
            final at = tiles.indexOf(tile);
            if (at < 0) return;
            unawaited(
              playAlbumPid(ref, albums[at].entityPid!, label: albums[at].label),
            );
          },
          onMoreItem: (tile) {
            final at = tiles.indexOf(tile);
            if (at < 0) return;
            unawaited(
              showAlbumMenuSheet(
                context,
                ref,
                pid: albums[at].entityPid!,
                title: albums[at].label,
              ),
            );
          },
        ),
      ],
    );
  }
}

/// The Releases shelf: the releases of the artist's own tracks, newest
/// first.
///
/// The tracks say nothing about when a release came out, so the order is
/// the buckets', and the shelf is a ghost until they answer: drawn before,
/// it would move under the reader. Where that read fails it is drawn in the
/// order of the tracks, and keeps that order whatever a retry answers.
class _Releases extends ConsumerStatefulWidget {
  const _Releases({required this.pid, required this.albums, super.key});

  final String pid;
  final List<ArtistAlbum> albums;

  @override
  ConsumerState<_Releases> createState() => _ReleasesState();
}

class _ReleasesState extends ConsumerState<_Releases> {
  /// Drawn before the buckets answered, so in the order of the tracks.
  bool _asListed = false;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final read = ref.watch(ownReleasesProvider(widget.pid));
    if (!read.hasValue && !read.hasError) {
      return Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: <Widget>[
          const SizedBox(height: WaxSpace.s16),
          Padding(
            padding: EdgeInsets.symmetric(
              horizontal: WaxSizeClass.of(context).gutter.horizontal / 2,
            ),
            child: SectionHeader(title: l10n.musicArtistReleases),
          ),
          const SkeletonShapes(shape: SkeletonShape.shelf),
        ],
      );
    }
    if (!read.hasValue) _asListed = true;
    final buckets = read.value ?? const <FacetBucket>[];
    final albums = _asListed
        ? widget.albums
        : albumsInOrder(widget.albums, buckets);
    final store = ref.watch(artworkStoreProvider);
    // A track's own cover is not its album's, so each release draws its
    // bucket's versioned URL.
    final byPid = <String, FacetBucket>{
      for (final bucket in buckets) ?bucket.entityPid: bucket,
    };
    final tiles = <MediaTileData>[
      for (final album in albums)
        releaseTile(
          album.title,
          trackCount: album.tracks.length,
          year: byPid[album.pid]?.year,
          artUrl: byPid[album.pid]?.artUrl,
          l10n: l10n,
          store: store,
          semanticsId: album.pid == null
              ? null
              : SemanticsIds.entityAlbum(album.pid!),
        ),
    ];

    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        const SizedBox(height: WaxSpace.s16),
        ShelfRow(
          title: l10n.musicArtistReleases,
          items: tiles,
          onTapItem: (tile) {
            // By position, never by title: two releases that share one
            // are exactly what grouping by entity keeps apart, and
            // matching on the text would open the first of them twice.
            // Tiles carry no value equality, so this is identity.
            final at = tiles.indexOf(tile);
            if (at < 0) return;
            final target = albums[at].pid;
            // An album with no entity behind it (a loose folder of
            // tracks tagged with a title) has no location to open;
            // its tracks are still in the list below.
            //
            // Pushed, not gone to: an album is declared under the
            // albums index, which is not where this is, so `go` would
            // rebuild that ancestry and throw the artist away - back
            // from a release would land on the index rather than on
            // the artist whose release it is.
            if (target != null) {
              context.push(
                WaxRoute.musicBucket(MusicDimension.albums, target),
                extra: albums[at].title,
              );
            }
          },
          // A loose folder has no entity to play or to hold a menu.
          itemHasActions: (tile) {
            final at = tiles.indexOf(tile);
            return at >= 0 && albums[at].pid != null;
          },
          onPlayItem: (tile) {
            final at = tiles.indexOf(tile);
            if (at < 0) return;
            if (albums[at].pid case final pid?) {
              unawaited(playAlbumPid(ref, pid, label: albums[at].title));
            }
          },
          onMoreItem: (tile) {
            final at = tiles.indexOf(tile);
            if (at < 0) return;
            if (albums[at].pid case final pid?) {
              unawaited(
                showAlbumMenuSheet(
                  context,
                  ref,
                  pid: pid,
                  title: albums[at].title,
                ),
              );
            }
          },
        ),
      ],
    );
  }
}

class _Body extends StatelessWidget {
  const _Body({
    required this.pid,
    required this.name,
    required this.sourceName,
    required this.items,
    required this.state,
    required this.own,
    required this.credited,
  });

  final String pid;
  final String name;

  /// The artist's own name, or empty. What the queue records.
  final String sourceName;

  final List<ItemSummary> items;
  final MusicItemsState? state;

  /// Whether [items] are the artist's own tracks; see [artistSource].
  final bool own;

  /// Whether [items] are the tracks that credit the artist.
  final bool credited;

  @override
  Widget build(BuildContext context) {
    final albums = own ? albumsOf(items) : const <ArtistAlbum>[];
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        if (albums.isNotEmpty)
          _Releases(key: ValueKey(pid), pid: pid, albums: albums),
        if (own) _AppearsOn(pid: pid) else _CreditedShelves(pid: pid),
        if (items.isNotEmpty) ...<Widget>[
          const SizedBox(height: WaxSpace.s16),
          _TopTracks(
            pid: pid,
            sourceName: sourceName,
            tracks: items,
            state: state,
            own: own,
            shown: credited ? _creditedTracks : _topTracks,
          ),
        ],
        const SizedBox(height: WaxSpace.s32),
      ],
    );
  }
}

/// The artist's first tracks, holding their play counts' read: a count
/// moving, or a position checkpoint while one plays, rebuilds this and
/// not the releases around it.
class _TopTracks extends ConsumerWidget {
  const _TopTracks({
    required this.pid,
    required this.sourceName,
    required this.tracks,
    required this.state,
    required this.own,
    required this.shown,
  });

  final String pid;
  final String sourceName;
  final List<ItemSummary> tracks;
  final MusicItemsState? state;
  final bool own;

  /// How many of [tracks] are drawn.
  final int shown;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final sizeClass = WaxSizeClass.of(context);
    final store = ref.watch(artworkStoreProvider);
    final l10n = context.l10n;
    final top = tracks.take(shown).toList();
    final plays = playCountsOf(ref, top);
    // Past the page read, the rest may hold tracks too.
    // The full list is of the artist's own tracks: no location lists the
    // ones that only credit them.
    final moreTracks =
        own && (tracks.length > top.length || (state?.hasMore ?? false));
    final gutter = EdgeInsets.symmetric(
      horizontal: sizeClass.gutter.horizontal / 2,
    );
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      mainAxisSize: MainAxisSize.min,
      children: <Widget>[
        Padding(
          padding: gutter,
          child: SectionHeader(
            title: l10n.musicArtistTracksSection,
            actionLabel: moreTracks ? l10n.musicArtistShowAll : null,
            // Pushed rather than gone to, like a release: `go` rebuilds
            // the artists-index ancestry, which throws away a search
            // that pushed this artist. The location stays declared, so
            // a stranger opening it still gets the list.
            onAction: moreTracks
                // The artist's own name, never the localized fallback:
                // the listing stores what it is given as the queue's
                // source label.
                ? () => context.push(
                    WaxRoute.artistTracks(pid),
                    extra: sourceName.isEmpty ? null : sourceName,
                  )
                : null,
            semanticsId: SemanticsIds.entityAllTracks,
          ),
        ),
        for (var i = 0; i < top.length; i++)
          Padding(
            padding: gutter,
            child: QueueDraggable(
              drop: QueueDrop.item(top[i]),
              child: MediaListRow(
                data: topTrackRowTile(
                  top[i],
                  l10n: l10n,
                  store: store,
                  semanticsId: SemanticsIds.indexItem(i),
                  playCount: plays[top[i].pid] ?? 0,
                  playCountSemanticsId: SemanticsIds.trackPlays(i),
                ),
                onTap: () => _play(ref, i),
                onMore: () =>
                    unawaited(showItemMenuForSummary(context, ref, top[i])),
              ),
            ),
          ),
      ],
    );
  }

  void _play(WidgetRef ref, int index) {
    ref
        .read(nowPlayingProvider.notifier)
        .play(
          tracks,
          startIndex: index,
          source: artistSource(pid, sourceName, state, own: own),
        );
  }
}

/// One release of an artist's, as the tracks on screen describe it.
class ArtistAlbum {
  const ArtistAlbum({required this.title, required this.tracks, this.pid});

  final String title;
  final String? pid;
  final List<ItemSummary> tracks;
}

/// Groups an artist's tracks into releases.
///
/// By entity pid where the rows carry one, so two albums that share a
/// title stay two albums, and by title where they do not, which is what
/// a loose folder of tagged files looks like. Order is the order the
/// releases first appear in the listing; [albumsInOrder] gives them a
/// better one.
List<ArtistAlbum> albumsOf(List<ItemSummary> tracks) {
  final byKey = <String, List<ItemSummary>>{};
  final titles = <String, String>{};
  final pids = <String, String?>{};
  for (final track in tracks) {
    final title = track.album;
    if (title == null || title.isEmpty) continue;
    final key = track.albumPid ?? 'title:$title';
    byKey.putIfAbsent(key, () => <ItemSummary>[]).add(track);
    titles[key] = title;
    pids[key] = track.albumPid;
  }
  return <ArtistAlbum>[
    for (final entry in byKey.entries)
      ArtistAlbum(
        title: titles[entry.key]!,
        pid: pids[entry.key],
        tracks: entry.value,
      ),
  ];
}

/// [albums] in the order of [buckets]. One no bucket names comes after
/// those, and one with no entity behind it last.
List<ArtistAlbum> albumsInOrder(
  List<ArtistAlbum> albums,
  List<FacetBucket> buckets,
) {
  final byPid = <String, ArtistAlbum>{
    for (final album in albums) ?album.pid: album,
  };
  return <ArtistAlbum>[
    for (final bucket in buckets) ?byPid.remove(bucket.entityPid),
    ...byPid.values,
    for (final album in albums)
      if (album.pid == null) album,
  ];
}

/// How many credited releases the shelf will consider. A glance, not a
/// listing: past this the shelf truncates silently, which is the same
/// bargain every other shelf makes with its card cap.
const _appearsOnLimit = 100;

/// The dimension that buckets a track under every artist its credit
/// names. Not a [MusicDimension]: the hub offers no index over it, and
/// this shelf is its only reader.
const _creditArtistDimension = 'credit-artist';

/// The releases an artist is credited on but does not head, as album
/// buckets.
///
/// The artist screen above reads the `artist` dimension, which buckets a
/// track once under its primary artist, so a feature is invisible there.
/// `credit-artist` buckets it under every artist the credit names, which
/// is the same track counted a second way rather than a second listing:
/// the two overlap by construction, and the overlap is what the section
/// has to remove before it draws anything.
///
/// One read, and it answers albums directly. This used to page the
/// *items* endpoint - the only scoped read that existed - and collapse
/// track rows into albums client-side, bounded at four pages because the
/// dimension buckets an artist's own tracks too and a prolific artist's
/// first page could be entirely self-releases. The facet endpoint takes a
/// scope now, so the question is asked the way it was always meant to
/// be: album buckets, counted over this artist's credits, bounded by
/// construction.
///
/// Newest release first, so past the limit the shelf leaves out the oldest.
///
/// Two reads, because the exclusion has to be exact. The albums the
/// artist *heads* come from [ownReleasesProvider], the same facet space,
/// rather than from the rows the screen happens to have loaded: the
/// listing above pages at five hundred tracks and the credited side is
/// now a complete enumeration, so a prolific artist's own release whose
/// tracks sort past the loaded window would be missing from the exclusion
/// set and drawn here - the duplication this shelf exists to prevent,
/// appearing exactly where a big catalogue makes it hardest to notice.
///
/// Concurrent: they are the same shape against the same index and neither
/// needs the other's answer.
///
/// Auto-disposed and per-artist, like the bucket listing it sits beside.
final appearsOnProvider = FutureProvider.autoDispose
    .family<List<FacetBucket>, String>((ref, pid) async {
      final repository = ref.watch(repositoryProvider);
      final answers = await Future.wait<Object>(<Future<Object>>[
        repository.listFacets(
          MusicDimension.albums.wireName,
          sort: FacetSort.released,
          facet: _creditArtistDimension,
          facetKey: musicFacetKey(MusicDimension.artists, pid),
          limit: _appearsOnLimit,
        ),
        ref.watch(ownReleasesProvider(pid).future),
      ]);
      return appearsOnBuckets((answers[0] as FacetPage).buckets, <String>{
        for (final bucket in answers[1] as List<FacetBucket>) ?bucket.entityPid,
      });
    });

/// The releases an artist's own tracks are on, as album buckets, every
/// page of them, newest first: what Appears on leaves out, and the order,
/// year and versioned cover the Releases shelf draws.
final ownReleasesProvider = FutureProvider.autoDispose
    .family<List<FacetBucket>, String>((ref, pid) async {
      final repository = ref.watch(repositoryProvider);
      final buckets = <FacetBucket>[];
      String? cursor;
      do {
        final page = await repository.listFacets(
          MusicDimension.albums.wireName,
          sort: FacetSort.released,
          facet: MusicDimension.artists.wireName,
          facetKey: musicFacetKey(MusicDimension.artists, pid),
          cursor: cursor,
          limit: _facetPageMax,
        );
        if (!ref.mounted) return const <FacetBucket>[];
        buckets.addAll(page.buckets);
        cursor = page.nextCursor;
      } while (cursor != null);
      return buckets;
    });

/// The dimension that buckets a track under its album artist.
const _albumArtistDimension = 'album-artist';

/// The listings an artist page falls back on, in order, when the artist
/// has no track of their own: the tracks that credit them, then the
/// tracks on the releases they head. Not [MusicDimension]s: the hub
/// offers no index over either.
enum _ArtistCredit implements IndexDimension {
  credited(_creditArtistDimension),
  headed(_albumArtistDimension);

  const _ArtistCredit(this.wireName);

  @override
  final String wireName;

  @override
  String get segment => wireName;

  @override
  OrderedList? get ordered => null;

  @override
  WaxGlyph get glyph => MusicDimension.artists.glyph;

  @override
  String? get entityPrefix => MusicDimension.artists.entityPrefix;

  @override
  ArtworkShape get shape => MusicDimension.artists.shape;

  @override
  bool get isEntity => true;

  @override
  bool get hasArtwork => true;

  @override
  String titleOf(AppLocalizations l10n) => MusicDimension.artists.titleOf(l10n);
}

/// The releases an artist heads as album artist, as album buckets: what
/// the page draws for one with no track of their own, a compilation's
/// "Various Artists" among them. Every page of them, since the shelf is
/// that artist's only list of their releases. Newest first.
final headedReleasesProvider = FutureProvider.autoDispose
    .family<List<FacetBucket>, String>((ref, pid) async {
      final repository = ref.watch(repositoryProvider);
      final buckets = <FacetBucket>[];
      String? cursor;
      do {
        final page = await repository.listFacets(
          MusicDimension.albums.wireName,
          sort: FacetSort.released,
          facet: _albumArtistDimension,
          facetKey: musicFacetKey(MusicDimension.artists, pid),
          cursor: cursor,
          limit: _facetPageMax,
        );
        // Each page recomputes the facet, so a page left mid-walk stops it.
        if (!ref.mounted) return const <FacetBucket>[];
        buckets.addAll(page.buckets);
        cursor = page.nextCursor;
      } while (cursor != null);
      return appearsOnBuckets(buckets, const <String>{});
    });

/// The album buckets worth drawing: the ones that name a real release
/// this artist does not already head.
///
/// Two drops. The unknown bucket ([Non-Album]) is a real bucket the
/// enumeration returns and carries no entity behind it, so there is
/// nothing for a card to open. And a release the artist heads is already
/// drawn above under Releases, so leaving it here would make the screen
/// repeat itself - a self-titled record appearing twice reads as a
/// duplicate in the library rather than as two ways of counting.
///
/// By entity pid rather than by title: two releases can share a title,
/// and dropping both because one matched is the same mistake the
/// Releases shelf avoids by opening tiles positionally. Every real album
/// bucket carries one, so there is no title fallback to keep.
List<FacetBucket> appearsOnBuckets(
  List<FacetBucket> buckets,
  Set<String> ownPids,
) => <FacetBucket>[
  for (final bucket in buckets)
    if (bucket.entityPid case final pid?)
      if (!ownPids.contains(pid)) bucket,
];
