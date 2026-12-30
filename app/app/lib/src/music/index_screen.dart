import 'dart:math' as math;

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/artwork_precache.dart';
import '../artwork/artwork_providers.dart';
import '../books/book_dimension.dart';
import '../home/pin_action.dart';
import '../l10n/l10n.dart';
import '../library/item_menu.dart';
import '../presenters/media_tiles.dart';
import '../providers.dart';
import '../queue/queue_drag.dart';
import '../search/search_chrome.dart';
import '../shell/async_sliver_face.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'music_controllers.dart';

/// The rail row a bucket files under: the server's letter when it sent
/// one the rail can draw, since it owns the fold that ordered the list
/// and an accented label files under its base letter there. Checked
/// against the rail's vocabulary and not just for null - an unknown
/// letter indexes to -1, which reads as before every row in one
/// comparison and after every row in the other. The client derivation
/// is the fallback for that and for a server older than the field.
String _railLetter(FacetBucket b) {
  final letter = b.letter;
  return letter != null && fastScrollLetters.contains(letter)
      ? letter
      : fastScrollLetter(b.label);
}

/// What an index calls its things, which is the domain's business: the
/// books' artists are authors, and a bucket of them holds books.
class _IndexCopy {
  _IndexCopy(BuildContext context, this.dimension)
    : l10n = context.l10n,
      book = dimension is BookDimension ? dimension : null;

  final AppLocalizations l10n;
  final IndexDimension dimension;

  /// Null outside the books domain.
  final BookDimension? book;

  String get title => switch (book) {
    final book? => book.titleOf(l10n),
    null => dimension.titleOf(l10n),
  };

  String count(int count, {required bool atLeast}) => switch (book) {
    final book? when atLeast => l10n.booksIndexCountAtLeast(book.name, count),
    final book? => l10n.booksIndexCount(book.name, count),
    null when atLeast => l10n.musicIndexCountAtLeast(dimension.name, count),
    null => l10n.musicIndexCount(dimension.name, count),
  };

  String get startOf => switch (book) {
    final book? => l10n.booksIndexStartOf(book.name),
    null => l10n.musicIndexStartOf(dimension.name),
  };

  String get emptyTitle => switch (book) {
    final book? => l10n.booksIndexEmptyTitle(book.name),
    null => l10n.musicIndexEmptyTitle(dimension.name),
  };

  String get loadError => switch (book) {
    final book? => l10n.booksIndexLoadError(book.name),
    null => l10n.musicIndexLoadError(dimension.name),
  };

  String bucketCaption(int count) =>
      book == null ? l10n.musicTrackCount(count) : l10n.bookCount(count);

  /// The bucket a dimension is absent from, named in the reader's
  /// language rather than in the server's sentinel.
  String get unknownName => switch (book) {
    BookDimension.authors => l10n.bookAuthorUnknown,
    BookDimension.narrators => l10n.bookNarratorUnknown,
    BookDimension.genres => l10n.bookGenreUnknown,
    null => l10n.musicBucketUnknownTitle(dimension.name),
  };
}

/// A complete, fast enumeration of one dimension.
///
/// Artists and albums lead with an alphabet, because that is how anyone
/// looks for one; genres and years lead with the biggest buckets, because
/// an alphabet of years is just the years again and a genre with two
/// tracks in it is not where a visitor starts. Either way the toggle is
/// there.
class MusicIndexScreen extends ConsumerStatefulWidget {
  const MusicIndexScreen({
    required this.dimension,
    this.domain = BrowseDomain.music,
    super.key,
  });

  final IndexDimension dimension;

  /// Whose things the index lists: the scope it is counted over, where
  /// back and a bucket lead, and what its copy calls them.
  final BrowseDomain domain;

  @override
  ConsumerState<MusicIndexScreen> createState() => _MusicIndexScreenState();
}

class _MusicIndexScreenState extends ConsumerState<MusicIndexScreen> {
  final ScrollController _scroll = ScrollController();

  /// The letter the rail is showing as current: whichever one was last
  /// jumped to. Reading it back off the scroll offset would need every
  /// row's height, and the rows are not fixed-extent.
  String? _letter;

  /// A jump in flight, so a drag across the rail cannot start a second
  /// paging loop on top of the first.
  bool _jumping = false;

  /// This screen's own precacher, released with the screen.
  final ArtworkPrecacher _precacher = ArtworkPrecacher();

  @override
  void dispose() {
    _precacher.dispose();
    _scroll.dispose();
    super.dispose();
  }

  MusicIndexKey get _key => (
    dimension: widget.dimension,
    sort: ref.read(
      musicIndexSortProvider((
        dimension: widget.dimension,
        domain: widget.domain,
      )),
    ),
    domain: widget.domain,
  );

  void _onScroll(ScrollNotification notification) {
    final metrics = notification.metrics;
    // The listener wraps the whole screen, and the toolbar's sort chips
    // are a horizontal scroller inside it. A drag on those sits at pixel
    // zero of a very short extent, which satisfies any "near the end"
    // test and would fetch a 500-bucket page nobody asked for.
    if (metrics.axis != Axis.vertical) return;
    if (metrics.pixels >= metrics.maxScrollExtent - 600) {
      ref.read(musicIndexProvider(_key).notifier).loadMore();
    }
    if (notification is! ScrollEndNotification) return;
    // The same URL _BucketRow draws.
    final buckets = ref.read(musicIndexProvider(_key)).value?.buckets;
    if (buckets == null || !widget.dimension.hasArtwork) return;
    warmArtworkAhead(
      context: context,
      precacher: _precacher,
      store: ref.read(artworkStoreProvider),
      metrics: metrics,
      count: buckets.length,
      urlAt: (index) => buckets[index].artUrl,
    );
  }

  /// Scrolls to the first bucket under [letter], re-anchoring the window
  /// on the server's seek when the letter is not loaded.
  ///
  /// A loaded letter is a free scroll, which is the common case. An
  /// unloaded one used to page forward until it turned up: up to twenty
  /// round trips on a large dimension, one request now.
  Future<void> _jumpTo(String letter) async {
    if (_jumping) return;
    // The letter is not marked current until the list actually moves to
    // it: a rail showing a letter it never arrived at is a rail lying
    // about where the list is.
    var arrived = false;
    setState(() => _jumping = true);
    try {
      final key = _key;
      final notifier = ref.read(musicIndexProvider(key).notifier);
      final target = fastScrollLetters.indexOf(letter);
      // Read before the first await: the pitch is a function of the
      // density theme and the text scale, and holding the number rather
      // than the context is what keeps this off a context that may not
      // outlive the fetch. Asked of the row itself rather than guessed
      // from the row height, which is only the floor - at 1.5x text a
      // title and a caption clear it, and a guess that is short by four
      // pixels a row is short by a screenful after eighty of them.
      final rowExtent = MediaListRow.heightFor(context);

      int indexIn(List<FacetBucket> buckets) => buckets.indexWhere(
        (b) =>
            !b.unknown && fastScrollLetters.indexOf(_railLetter(b)) >= target,
      );

      // Whether the window opens at or before the letter asked for.
      bool startsAtLetter(MusicIndexState state) =>
          state.buckets.isNotEmpty &&
          fastScrollLetters.indexOf(_railLetter(state.buckets.first)) <= target;

      var state = ref.read(musicIndexProvider(key)).value;
      if (state == null) return;
      int index;
      if (letter == fastScrollLetters.first) {
        // `#` members sort both before A and after Z, so no prefix
        // names them; the head is where the first of them is.
        if (state.hasFloor) notifier.reset();
        index = 0;
      } else {
        index = indexIn(state.buckets);
        // at-or-after means every loaded bucket matches a letter below
        // a floored window, so landing on the first is only a hit when
        // nothing sorts before it.
        if (index == 0 && state.hasFloor && !startsAtLetter(state)) {
          index = -1;
        }
        if (index < 0) {
          if (!await notifier.anchorAt(letter) || !mounted) return;
          state = ref.read(musicIndexProvider(key)).value;
          if (state == null || state.buckets.isEmpty) return;
          // At-or-after, so the window's head is where the rail
          // pointed.
          index = 0;
        }
      }
      if (!_scroll.hasClients) return;
      // The floor's header is a row of its own above the buckets.
      final rows = index + (state.hasFloor ? 1 : 0);
      // Still an estimate rather than an exact offset: a label long
      // enough to wrap makes its own row taller than the pitch, and the
      // list is lazily built, so a row that has never been on screen has
      // no measured extent to ask for. It lands on the letter or a little
      // above it, which is the direction that leaves the target in view.
      _scroll.jumpTo(
        (rows * rowExtent).clamp(0.0, _scroll.position.maxScrollExtent),
      );
      arrived = true;
    } finally {
      if (mounted) {
        setState(() {
          _jumping = false;
          if (arrived) _letter = letter;
        });
      }
    }
  }

  void _open(FacetBucket bucket) {
    // A bucket is a place: its listing is rebuildable from the URL alone,
    // so it goes rather than pushes and the address bar follows. The
    // label rides along as a hint - the bucket is the one thing on this
    // screen that holds the entity's own name, and a screen that has to
    // work it out from the items it loads gets a track credit instead.
    //
    // Except for the bucket that is the absence of a value, whose label
    // is the server's own sentinel ("[No Genre]"). Passed on, it would
    // title the page in a string no locale has and file it into the
    // queue's stored source label, which is what the destination's
    // localized fallback is there to prevent.
    final segment = musicBucketSegment(widget.dimension, bucket);
    context.go(switch (widget.dimension) {
      final BookDimension book => WaxRoute.bookBucket(book, segment),
      final dimension => WaxRoute.musicBucket(
        dimension as MusicDimension,
        segment,
      ),
    }, extra: segment == musicUnknownSegment ? null : bucket.label);
  }

  _IndexCopy get _copy => _IndexCopy(context, widget.dimension);

  @override
  Widget build(BuildContext context) {
    final dimension = widget.dimension;
    final copy = _copy;
    final sortKey = (dimension: dimension, domain: widget.domain);
    final sort = ref.watch(musicIndexSortProvider(sortKey));
    final key = (dimension: dimension, sort: sort, domain: widget.domain);
    final state = ref.watch(musicIndexProvider(key));

    // The rail only means anything over an alphabet. In biggest-first
    // order the letters are scattered down the list, and a rail that
    // jumped to the first S-shaped bucket in count order would be lying
    // about what it does.
    final buckets = state.value?.buckets ?? const <FacetBucket>[];
    final alphabetical = sort == FacetSort.label && buckets.isNotEmpty;
    // The scaffold holds the rows inside the window's insets; the rail,
    // laid over it, stands inside them as well. A panel over the page's end
    // counts as one: the rail and the scrollbar are at that edge, and under
    // it neither could be reached.
    final media = MediaQuery.of(context);
    final insets = media.padding;
    final rtl = Directionality.of(context) == TextDirection.rtl;
    final endInset = math.max(
      rtl ? insets.left : insets.right,
      WaxPanelCover.of(context),
    );
    // Clear of the app bar, so the rail's first letter is not under the
    // title. Asked of the scaffold rather than added up here: the height is
    // the bar's own plus the window's top inset, and this arithmetic has
    // already been wrong once in exactly that second term.
    final railTop =
        WaxScaffold.barHeight(context, largeTitle: false) + WaxSpace.s8;
    final railBottom = WaxSpace.s8 + insets.bottom;
    // The list's scrollbar has the very edge.
    final lane = WaxScrollLane.of(context);

    return NotificationListener<ScrollNotification>(
      onNotification: (notification) {
        _onScroll(notification);
        return false;
      },
      child: LayoutBuilder(
        builder: (context, constraints) {
          final fits = FastScrollRail.fits(
            constraints.maxHeight - railTop - railBottom,
          );
          final railed = alphabetical && fits;
          final railWidth = railed ? WaxSpace.s24 + lane : 0.0;
          return Stack(
            children: <Widget>[
              ShellMessageMargin(
                end: railWidth + endInset,
                child: MediaQuery(
                  data: media.copyWith(
                    padding: rtl
                        ? insets.copyWith(left: endInset)
                        : insets.copyWith(right: endInset),
                  ),
                  child: WaxScaffold(
                    title: copy.title,
                    onBack: () => context.back(
                      fallback: copy.book == null
                          ? WaxRoute.music
                          : WaxRoute.books,
                    ),
                    backSemanticsId: SemanticsIds.navBack,
                    largeTitle: false,
                    controller: _scroll,
                    actions: const <Widget>[SearchAction()],
                    slivers: <Widget>[
                      SliverToBoxAdapter(
                        child: _Toolbar(
                          dimension: dimension,
                          domain: widget.domain,
                          sort: sort,
                          count: state.value?.buckets.length,
                          hasMore: state.value?.hasMore ?? false,
                          railWidth: fits ? WaxSpace.s24 + lane : 0,
                          onSort: (value) => ref
                              .read(musicIndexSortProvider(sortKey).notifier)
                              .select(value),
                        ),
                      ),
                      SliverPadding(
                        // Room for the rail, which floats over the list's
                        // trailing edge rather than taking a column of its own:
                        // a column would narrow every row on a phone to buy a
                        // strip that is only useful while a finger is on it.
                        padding: EdgeInsetsDirectional.only(end: railWidth),
                        sliver: AsyncSliverFace<MusicIndexState>(
                          state: state,
                          // The whole body of this screen, so the wait is the
                          // page rather than six rows above empty space.
                          skeletonFills: true,
                          errorTitle: copy.loadError,
                          onRetry: () =>
                              ref.invalidate(musicIndexProvider(key)),
                          builder: (context, value) => _list(value),
                        ),
                      ),
                    ],
                  ),
                ),
              ),
              if (railed)
                PositionedDirectional(
                  top: railTop,
                  bottom: railBottom,
                  end: endInset + lane,
                  child: FastScrollRail(
                    letters: fastScrollLetters,
                    selected: _letter,
                    available: <String>{
                      for (final bucket in buckets)
                        if (!bucket.unknown) _railLetter(bucket),
                    },
                    semanticsId: SemanticsIds.indexRail,
                    letterSemanticsId: SemanticsIds.indexRailLetter,
                    onLetter: _jumpTo,
                  ),
                ),
            ],
          );
        },
      ),
    );
  }

  Widget _list(MusicIndexState state) {
    final dimension = widget.dimension;
    final copy = _copy;
    if (state.buckets.isEmpty && !state.hasFloor) {
      return SliverFillRemaining(
        hasScrollBody: false,
        child: EmptyState(title: copy.emptyTitle, glyph: dimension.glyph),
      );
    }
    // A re-anchored window's earlier buckets are unreachable by
    // scrolling, so the floor needs a way back. An empty window from a
    // seek past the end needs it most. It is a sliver of its own, so a
    // bucket row's position is always its index, which is what its
    // identifier says: in one list, the floor arriving would push every
    // row down a slot, each node keeping the identifier of the one above.
    return SliverMainAxisGroup(
      slivers: <Widget>[
        if (state.hasFloor)
          SliverToBoxAdapter(
            child: _StartOfIndex(
              dimension: dimension,
              domain: widget.domain,
              onTap: () {
                ref.read(musicIndexProvider(_key).notifier).reset();
                setState(() => _letter = null);
              },
            ),
          ),
        SliverList.builder(
          itemCount: state.buckets.length + (state.loadingMore ? 1 : 0),
          itemBuilder: (context, at) {
            if (at >= state.buckets.length) {
              return const SkeletonShapes(shape: SkeletonShape.list, count: 1);
            }
            return _BucketRow(
              dimension: dimension,
              domain: widget.domain,
              bucket: state.buckets[at],
              index: at,
              onTap: () => _open(state.buckets[at]),
            );
          },
        ),
      ],
    );
  }
}

/// The way back past a re-anchored window's floor.
class _StartOfIndex extends StatelessWidget {
  const _StartOfIndex({
    required this.dimension,
    required this.domain,
    required this.onTap,
  });

  final IndexDimension dimension;
  final BrowseDomain domain;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final label = _IndexCopy(context, dimension).startOf;
    return WaxInkTappable(
      label: label,
      semanticsId: SemanticsIds.indexRailStart,
      onPressed: onTap,
      child: Padding(
        padding: WaxSizeClass.of(context).gutter
            .copyWith(top: WaxSpace.s12, bottom: WaxSpace.s12),
        child: Row(
          children: <Widget>[
            WaxIcon(WaxIcons.expand, size: 16, color: colors.textTertiary),
            const SizedBox(width: WaxSpace.s8),
            Text(
              label,
              style: WaxType.caption.copyWith(color: colors.textTertiary),
            ),
          ],
        ),
      ),
    );
  }
}

class _Toolbar extends StatelessWidget {
  const _Toolbar({
    required this.dimension,
    required this.domain,
    required this.sort,
    required this.count,
    required this.hasMore,
    required this.railWidth,
    required this.onSort,
  });

  final IndexDimension dimension;
  final BrowseDomain domain;
  final FacetSort sort;
  final int? count;
  final bool hasMore;

  /// The room the letter rail takes at the end, over the gutter there. In
  /// every order, or the chips would move under the pointer that changes it.
  final double railWidth;
  final ValueChanged<FacetSort> onSort;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final loaded = count;
    final gutter = WaxSizeClass.of(context).gutter.horizontal / 2;
    return Padding(
      padding: EdgeInsetsDirectional.only(
        start: gutter,
        end: math.max(gutter, railWidth),
        top: WaxSpace.s4,
        bottom: WaxSpace.s8,
      ),
      child: Row(
        children: <Widget>[
          if (loaded != null)
            Semantics(
              identifier: SemanticsIds.indexCount,
              child: Text(
                // "of the ones loaded" is what a keyset list can honestly
                // say: the page after this one may hold more.
                _IndexCopy(context, dimension).count(loaded, atLeast: hasMore),
                style: WaxType.caption.copyWith(color: colors.textTertiary),
              ),
            ),
          const Spacer(),
          // Flexible, not free-standing: the chip row is a horizontal
          // scroller and takes its full intrinsic width given the chance,
          // which on a phone is wider than what the caption leaves it.
          // Loose, so it keeps its natural width wherever there is room.
          Flexible(
            child: FilterChipRow(
              chips: <WaxFilterChip>[
                // The settings picker's vocabulary: two spellings meant
                // the order somebody set arrived called something else.
                WaxFilterChip(
                  name: FacetSort.label.wireName,
                  label: browseSortLabel(context.l10n, FacetSort.label),
                  glyph: WaxIcons.sort,
                  semanticsId: SemanticsIds.indexSort,
                ),
                WaxFilterChip(
                  name: FacetSort.count.wireName,
                  label: browseSortLabel(context.l10n, FacetSort.count),
                  glyph: WaxIcons.stats,
                  semanticsId: SemanticsIds.indexSortCount,
                ),
              ],
              selected: sort.wireName,
              onSelect: (name) => onSort(
                name == FacetSort.label.wireName
                    ? FacetSort.label
                    : FacetSort.count,
              ),
            ),
          ),
        ],
      ),
    );
  }
}

class _BucketRow extends ConsumerWidget {
  const _BucketRow({
    required this.dimension,
    required this.domain,
    required this.bucket,
    required this.index,
    required this.onTap,
  });

  final IndexDimension dimension;
  final BrowseDomain domain;
  final FacetBucket bucket;
  final int index;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final entityPid = bucket.entityPid;
    final artwork = dimension.hasArtwork && entityPid != null
        ? ref.watch(artworkStoreProvider).source(bucket.artUrl)
        : null;

    // A book queues as itself rather than as a bucket query, so a books
    // row is not dragged; nor does it carry the music rows' menu.
    final books = domain == BrowseDomain.books;
    final copy = _IndexCopy(context, dimension);
    final tile = bucketTile(
      bucket,
      unknownTitle: copy.unknownName,
      caption: copy.bucketCaption(bucket.count),
      artwork: artwork,
      shape: dimension.shape,
      semanticsId: SemanticsIds.indexBucket(index),
    );
    final row = MediaListRow(
      data: tile,
      onTap: onTap,
      // Acting without opening first. Only where the bucket stands
      // for an entity: a genre or a year is a filter, not a thing,
      // and the unknown bucket has nothing behind it. An album's
      // menu adds what its pid supports from anywhere - a mix and a
      // share link - beside the pin; an artist's pid supports only
      // the pin, so its menu is the pin sheet.
      onMore: switch (entityPid) {
        null => null,
        _ when books => null,
        final entityPid when dimension.wireName == 'album' =>
          () => showAlbumMenuSheet(
            context,
            ref,
            pid: entityPid,
            title: bucket.label,
          ),
        final entityPid => () => showPinSheet(
          context,
          ref,
          targets: <PinTarget>[
            (pid: entityPid, what: 'artist', name: bucket.label),
          ],
        ),
      },
      moreSemanticsId: SemanticsIds.indexBucketMore(index),
    );
    if (books) return row;
    return QueueDraggable(
      // A bucket is a name and a count with no items in hand, so what
      // it hands over is the query rather than the rows: the tracks
      // arrive when the drop lands, under the scope the count was
      // taken over.
      drop: QueueDrop.bucket(
        label: tile.title,
        repository: ref.watch(repositoryProvider),
        facet: dimension.wireName,
        facetKey: bucket.key,
        mediaType: domain.drillMediaType,
      ),
      child: row,
    );
  }
}
