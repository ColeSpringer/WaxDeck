import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/artwork_precache.dart';
import '../artwork/artwork_providers.dart';
import '../artwork/artwork_store.dart';
import '../l10n/l10n.dart';
import '../library/item_menu.dart';
import '../library/list_order.dart';
import '../notifications/notifications_controller.dart';
import '../player/now_playing_controller.dart';
import '../player/play_progress.dart';
import '../presenters/media_tiles.dart';
import '../providers.dart';
import '../queue/queue_drag.dart';
import '../queue/queue_state.dart';
import '../search/search_chrome.dart';
import '../shell/asked_from.dart';
import '../shell/async_sliver_face.dart';
import '../shell/paged_scroll.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'music_controllers.dart';

/// A row's key, so the row moves with its item (see [indexByKey]).
Key _itemKey(ItemSummary item) => ValueKey(SemanticsIds.item(item.pid));

/// A list of tracks: everything in the library, or everything in one
/// bucket of one dimension.
///
/// One screen for both, because a bucket is the same list with a filter
/// on it - the toolbar, the row, the queue it plays, and the empty state
/// are all the same, and only the title and the fetch differ.
class MusicListingScreen extends ConsumerStatefulWidget {
  const MusicListingScreen({
    this.dimension,
    this.segment = '',
    this.label,
    this.domain = BrowseDomain.music,
    this.order,
    super.key,
  });

  /// Null for the whole tracks index.
  final MusicDimension? dimension;

  /// The bucket handle from the location. Empty for the tracks index.
  final String segment;

  /// The bucket's display label, when the caller had one. A visitor
  /// arriving cold has no `extra` - a reload or a shared link drops it -
  /// so the screen names itself from what it loads instead, and the
  /// listing itself never depends on this. An artist's card, once read,
  /// names the bucket over it.
  final String? label;

  /// What the listing is over: music, or the whole library where the
  /// location says so, which the tracks index does by [ListOrder.added]
  /// alone ([WaxRoute.recentlyAdded]). The router reads it off the
  /// location, and the queue source this listing mints carries it on.
  final BrowseDomain domain;

  /// The order the tracks index's location names, ahead of the one the
  /// account keeps. Null where it names none, and for a bucket.
  final ListOrder? order;

  @override
  ConsumerState<MusicListingScreen> createState() => _MusicListingScreenState();
}

class _MusicListingScreenState extends ConsumerState<MusicListingScreen>
    with PagedScroll {
  /// The listing on screen, given the order the account [stored].
  MusicListing _listingBy(ListOrder stored) => (
    dimension: widget.dimension,
    segment: widget.segment,
    domain: widget.domain,
    order: widget.dimension == null ? widget.order ?? stored : null,
  );

  MusicListing get _listing =>
      _listingBy(ref.read(listOrderProvider(OrderedList.tracks)));

  /// Whether this listing has an order without the account being asked: a
  /// bucket has one, and the location may name one.
  bool get _ownOrder => widget.dimension != null || widget.order != null;

  /// What the library took in last, books among the tracks: a list with
  /// the one order, called by it.
  bool get _recent =>
      widget.dimension == null && widget.domain == BrowseDomain.wholeLibrary;

  /// This screen's own precacher, released with the screen.
  final ArtworkPrecacher _precacher = ArtworkPrecacher();

  @override
  void dispose() {
    _precacher.dispose();
    super.dispose();
  }

  @override
  double get pageAhead => 600;

  @override
  void loadMore() {
    if (!_ownOrder && !ref.read(listOrdersKnownProvider)) return;
    ref.read(musicItemsProvider(_listing).notifier).loadMore();
  }

  /// What to call this list: the name in hand ([_given]), else one
  /// worked out here.
  ///
  /// A year bucket names itself: its key is the year. An album or release
  /// group bucket is a pid, so its first row is what carries the name
  /// ([_derived]). An artist's is never read off a row, whose artist field
  /// is a credit, and a genre's key is a catalog id: either falls back to
  /// what its dimension is called.
  String _title(List<ItemSummary> items) {
    final given = _given;
    if (given != null) return given;
    final l10n = context.l10n;
    final dimension = widget.dimension;
    if (dimension == null) {
      return _recent ? l10n.homeRecentTitle : l10n.musicTracksTitle;
    }
    if (widget.segment == musicUnknownSegment) {
      return l10n.musicBucketUnknownTitle(dimension.name);
    }
    if (dimension == MusicDimension.years) return widget.segment;
    return _derived(items) ?? l10n.musicDimensionSingularTitle(dimension.name);
  }

  /// The bucket's own name, and nothing else: a source label is stored
  /// with the queue, so the title's localized fallbacks must not reach
  /// it. Empty where the bucket has no name to give.
  String _sourceName(List<ItemSummary> items) {
    final given = _given;
    if (given != null) return given;
    if (widget.dimension == MusicDimension.years) return widget.segment;
    // The bucket that is the absence of a value has no name of its own
    // and no entity behind it to ask: the title's localized fallback is
    // the only answer, and a stored source label takes none of it.
    if (widget.segment == musicUnknownSegment) return '';
    return _derived(items) ?? '';
  }

  /// The bucket's name in hand: the artist's card, which a rename
  /// reaches, else the caller's label, read when the page was opened.
  String? get _given {
    final label = widget.label;
    return _entityName ?? (label == null || label.isEmpty ? null : label);
  }

  /// The bucket's name worked out from what is in it.
  ///
  /// Never from an item for an artist: a track's artist field is its
  /// *credit* ("Dom Kennedy feat. Ty Dolla $ign"), so the first row of a
  /// catalogue names the artist no better than any other row does. The
  /// entity's own card answers instead ([_given]), which is what the
  /// artist screen one level up does with the same handle.
  String? _derived(List<ItemSummary> items) {
    final first = items.firstOrNull;
    return switch (widget.dimension) {
      // A release group is named for the record, and every edition of it
      // carries that name, so the first row has it.
      MusicDimension.albums || MusicDimension.releaseGroups => first?.album,
      _ => null,
    };
  }

  /// The artist's own name, resolved in [build] and held here.
  ///
  /// Held rather than watched where it is read: [_sourceName] runs from
  /// a row tap and from a shuffle that has already awaited something,
  /// and a watch from either would register a rebuild subscription
  /// outside the reconciliation window that granted it.
  String? _entityName;

  /// What the queue this screen builds is a window over.
  ///
  /// Either listing pages at the queue's own cap, so one that fits is
  /// queued whole and one that does not is queued as far as it goes,
  /// with the listing's cursor riding along so the queue can draw the
  /// rest as it drains. A bucket names itself; the tracks index is the
  /// whole library and has no name of its own to give.
  ///
  /// [cursor] is where the listing stands at the end of what is queued,
  /// and null means it ran out. [seed] keeps a refill walking the
  /// permutation the page came from; null for a plain play.
  QueueSource _source(
    List<ItemSummary> items, {
    required String? cursor,
    int? seed,
  }) {
    final dimension = widget.dimension;
    if (dimension == null) {
      return QueueSource(
        kind: QueueSourceKind.library,
        // The kind is the whole name; the queue screen words it.
        label: '',
        rolling: cursor != null,
        cursor: cursor ?? '',
        seed: seed,
        order: seed == null ? _listing.order! : ListOrder.label,
        // A shuffle draws music, whatever is listed.
        mediaType: seed == null
            ? widget.domain.drillMediaType
            : MediaType.music,
      );
    }
    return QueueSource(
      kind: switch (dimension) {
        MusicDimension.artists => QueueSourceKind.artist,
        MusicDimension.albums => QueueSourceKind.album,
        MusicDimension.releaseGroups => QueueSourceKind.releaseGroup,
        MusicDimension.genres => QueueSourceKind.genre,
        MusicDimension.years => QueueSourceKind.year,
      },
      label: _sourceName(items),
      pid: widget.segment,
      rolling: cursor != null,
      cursor: cursor ?? '',
      seed: seed,
      // The scope this listing paged under, which its cursor names.
      mediaType: widget.domain.drillMediaType,
    );
  }

  void _play(MusicItemsState state, int index) {
    final items = state.items;
    // A whole-library listing (one opened with `?in=library`) holds books
    // too; a music one holds none. Books resume
    // on their own screen - chapters, speed, position - so a row that is
    // one opens it rather than dropping a twelve-hour file into the queue.
    if (items[index].mediaType == MediaType.audiobook) {
      context.push(WaxRoute.book(items[index].pid));
      return;
    }
    // A listing is a list somebody asked for, so playing a row plays the
    // list from there, of the row's kind. What is loaded is a window over
    // the rest and the cursor rides with it, which is how the tracks
    // index plays on without queueing forty thousand tracks.
    ref
        .read(nowPlayingProvider.notifier)
        .play(
          items,
          startIndex: index,
          source: _source(items, cursor: state.nextCursor),
        );
  }

  /// Shuffles what this screen lists.
  ///
  /// Draws its own page rather than shuffling what the screen happens to
  /// have scrolled into memory. Two reasons, and the second is the one
  /// that bites: a sample of a loaded list longer than the cap silently
  /// drops whatever it did not sample, because the queue cannot hold it
  /// and the cursor beside it points past all of it - so a visitor who
  /// scrolled a 5,000-track genre before pressing this would lose
  /// everything they scrolled past. A page is exactly one window's
  /// worth, and the cursor that comes with it is the frontier of that
  /// window, which is what the refill continues from.
  ///
  /// A bucket pages its own listing; the tracks index is every track in
  /// the library, which has a random order of its own to ask for, so it
  /// seeds from a random page and walks that permutation as it goes.
  Future<void> _shuffle() async {
    final dimension = widget.dimension;
    final l10n = context.l10n;
    final repository = ref.read(repositoryProvider);
    // Read before the await: what the shuffle answers is said with the
    // listing left too.
    final messenger = ref.read(shellMessengerProvider);
    final subject = 'shuffle:${dimension?.wireName}:${widget.segment}';
    final location = AskedFrom.of(context).location;
    final title = _title(
      ref.read(musicItemsProvider(_listing)).value?.items ??
          const <ItemSummary>[],
    );
    void failed(String message) => messenger.problem(
      message,
      about: NotificationKind.library,
      location: location,
      channel: ShellChannel.listing,
      subject: subject,
      name: title,
    );
    final ItemPage page;
    try {
      // A bucket shuffles through the random list scoped to itself, so
      // the window is one permutation over the whole bucket rather than
      // a shuffle of each arriving page among itself.
      page = dimension == null
          ? await repository.browse(
              DiscoveryList.random,
              mediaType: MediaType.music,
              limit: kQueueCap,
            )
          : await repository.browse(
              DiscoveryList.random,
              mediaType: widget.domain.drillMediaType,
              facet: dimension.wireName,
              facetKey: musicFacetKey(dimension, widget.segment),
              limit: kQueueCap,
            );
    } on WaxDeckApiException catch (error) {
      // A shuffle that fetched nothing has to say so: the button is
      // fire-and-forget, so an unreported failure is a control that does
      // nothing at all.
      failed(explainError(l10n, error));
      return;
    }
    // The play itself is the listing's: it needs this screen's `ref`.
    if (!mounted) return;
    final queued = ref
        .read(nowPlayingProvider.notifier)
        .play(
          page.items,
          shuffle: true,
          source: _source(page.items, cursor: page.nextCursor, seed: page.seed),
        );
    if (queued) {
      messenger.withdraw(ShellChannel.listing, subject);
    } else {
      failed(l10n.musicShuffleNothingPlayable);
    }
  }

  @override
  Widget build(BuildContext context) {
    final listing = _listingBy(
      ref.watch(listOrderProvider(OrderedList.tracks)),
    );
    final state = _ownOrder || ref.watch(listOrdersKnownProvider)
        ? ref.watch(musicItemsProvider(listing))
        : const AsyncLoading<MusicItemsState>();
    final store = ref.watch(artworkStoreProvider);
    final dimension = widget.dimension;
    final items = state.value?.items ?? const <ItemSummary>[];
    fillViewportWhile(
      (state.value?.hasMore ?? false) && !(state.value?.loadingMore ?? true),
      at: state.value?.items,
    );
    // Watched here and nowhere else. Only for an artist bucket that is
    // one: the absent-value bucket travels as a sentinel, and resolving
    // that as a pid is a request for something that cannot exist.
    final card =
        dimension == MusicDimension.artists &&
            widget.segment != musicUnknownSegment
        ? ref.watch(entityCardProvider(widget.segment))
        : null;
    _entityName = card?.value?.title;
    // The listing answers an empty page for any key, so an empty artist
    // bucket says nothing about whether the artist is there; their card
    // does, as on the artist's own page.
    final unproven =
        card != null && state.hasValue && !state.hasError && items.isEmpty
        ? unprovenEntityFace(
            context,
            card,
            errorTitle: context.l10n.musicArtistLoadError,
            onRetry: () => ref.invalidate(entityCardProvider(widget.segment)),
          )
        : null;

    return NotificationListener<ScrollEndNotification>(
      // Warms the artwork a settled scroll is about to reach. Vertical
      // only: a horizontal scroller inside the page would warm by its
      // own offset.
      onNotification: (notification) {
        final metrics = notification.metrics;
        if (metrics.axis == Axis.vertical) {
          warmArtworkAhead(
            context: context,
            precacher: _precacher,
            store: store,
            metrics: metrics,
            count: items.length,
            urlAt: (index) => items[index].artUrl,
          );
        }
        return false;
      },
      child: WaxScaffold(
        title: _title(items),
        largeTitle: false,
        controller: pagedScroll,
        // Back to where the visitor was. Opened cold, it pops to the page
        // the location is declared beneath (an artist's own screen for
        // their full track list); the fallback is for when nothing is.
        onBack: () => context.back(
          fallback: dimension == null
              ? WaxRoute.music
              : WaxRoute.musicIndex(dimension),
        ),
        backSemanticsId: SemanticsIds.navBack,
        actions: <Widget>[
          if (items.isNotEmpty)
            WaxIconButton(
              glyph: WaxIcons.shuffle,
              label: dimension == null
                  ? context.l10n.musicShuffleAllLabel
                  : context.l10n.musicShuffleLabel(_title(items)),
              onPressed: () => unawaited(_shuffle()),
              semanticsId: SemanticsIds.listingShuffle,
            ),
          const SearchAction(),
        ],
        slivers: <Widget>[
          if (dimension == null && !_recent)
            SliverToBoxAdapter(
              child: _TracksHeader(state: state.value, named: widget.order),
            ),
          if (unproven != null)
            unproven
          else
            AsyncSliverFace<MusicItemsState>(
              state: state,
              skeletonFills: true,
              errorTitle: context.l10n.musicListingLoadError,
              onRetry: () => ref.invalidate(musicItemsProvider(listing)),
              // The list draws its own empty row, which names the bucket
              // it is empty for, so there is no empty face here.
              builder: (context, value) => _list(value, store),
            ),
        ],
      ),
    );
  }

  Widget _list(MusicItemsState state, ArtworkStore store) {
    final dimension = widget.dimension;
    final l10n = context.l10n;
    if (state.items.isEmpty) {
      return SliverFillRemaining(
        hasScrollBody: false,
        child: EmptyState(
          title: dimension == null
              ? l10n.musicEmptyTitle
              : l10n.musicListingBucketEmptyTitle(dimension.name),
          glyph: WaxIcons.music,
        ),
      );
    }
    // In windows that stay put as the listing pages, each read only once
    // a row of it is built.
    final windows = PlayWindows.ofItems(state.items);
    return SliverList.builder(
      itemCount: state.items.length + (state.loadingMore ? 1 : 0),
      findChildIndexCallback: indexByKey(state.items, _itemKey),
      itemBuilder: (context, index) {
        if (index >= state.items.length) {
          return const SkeletonShapes(shape: SkeletonShape.list, count: 1);
        }
        final item = state.items[index];
        return QueueDraggable(
          key: _itemKey(item),
          drop: QueueDrop.item(item),
          child: PlayCountBuilder(
            windows: windows,
            index: index,
            pid: item.pid,
            builder: (context, plays) => MediaListRow(
              data: itemRowTile(
                item,
                l10n: l10n,
                store: store,
                // Addressed by pid rather than by position, unlike the
                // album and artist screens: this is the complete
                // enumeration a caller reaches for one known item in,
                // which is what the deleted library grid was for. Those
                // two are running orders, where the position is the
                // point.
                semanticsId: SemanticsIds.item(item.pid),
                playCount: plays,
              ),
              onTap: () => _play(state, index),
              // The item menu, keeping the pin rows this overflow used
              // to be: a track cannot be pinned itself - a kept set of
              // tracks is a playlist - so pinning here still means the
              // album or the artist it belongs to.
              onMore: () =>
                  showItemMenuForSummary(context, ref, item, withPin: true),
              moreSemanticsId: SemanticsIds.listingRowMore(item.pid),
            ),
          ),
        );
      },
    );
  }
}

/// The row above the tracks index: how many are loaded, and their order.
class _TracksHeader extends StatelessWidget {
  const _TracksHeader({required this.state, required this.named});

  final MusicItemsState? state;

  /// The order the location names (see [MusicListingScreen.order]).
  final ListOrder? named;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final gutter = WaxSizeClass.of(context).gutter.horizontal / 2;
    return ListHeaderRow(
      padding: EdgeInsetsDirectional.only(
        start: gutter,
        end: gutter,
        bottom: WaxSpace.s4,
      ),
      leading: switch (state) {
        null => null,
        MusicItemsState(:final items, :final hasMore) => Semantics(
          identifier: SemanticsIds.indexCount,
          child: Text(
            hasMore
                ? l10n.musicArtistTrackCountAtLeast(items.length)
                : l10n.musicTrackCount(items.length),
            style: WaxType.caption.copyWith(
              color: WaxColors.of(context).textTertiary,
            ),
          ),
        ),
      },
      sort: ListOrderChoice(
        OrderedList.tracks,
        named: named,
        // The bare location shows what is kept, which is this choice. The
        // same page in another order, so back leaves it.
        onChosen: named == null
            ? null
            : () => context.goOver(WaxRoute.musicTracks),
      ),
    );
  }
}
