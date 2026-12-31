import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import '../library/list_order.dart' show ListOrder;
import '../music/music_controllers.dart';
import '../providers.dart';
import 'queue_drag.dart';
import 'queue_state.dart';

/// How many items a rolling window draws at a time.
///
/// Deliberately far below [kQueueCap]: the draw lands on a queue that is
/// nearly full, so every entry it adds evicts an older one, and drawing a
/// whole cap's worth would leave the queue with no history at all - the
/// "Previously" strip empty a moment after a track ends. A hundred is
/// several hours ahead and leaves most of the queue to what was played.
const int kQueueDrawSize = 100;

/// How many pages a draw with no cursor will read looking for the entry
/// the queue stands at.
///
/// A cursor is the ordinary way back into a source; this is the fallback
/// for a window cut short of its caller's frontier, and for one restored
/// from a build that stored no cursor. Each page is a cap's worth, so
/// this reaches twenty thousand items in - past that, sealing the window
/// is a better answer than a minute of paging.
const int _maxPlacementPages = 40;

/// One draw against the scope a rolling queue was cut from.
class QueueDraw {
  const QueueDraw({
    required this.pids,
    required this.cursor,
    required this.more,
    this.seed,
  });

  /// What to append, in the source's own order. Empty is a real answer:
  /// a page whose every item was filtered out still moves the cursor on.
  final List<String> pids;

  /// Where the source stands after this draw.
  final String cursor;

  /// Whether the source has more behind this draw.
  final bool more;

  /// The seed this draw walked, for the sources whose order is a
  /// permutation rather than a listing.
  final int? seed;
}

/// A way back to the scope a queue was cut from.
///
/// The queue is a window: it holds at most [kQueueCap] entries of
/// something that may be far larger, and this is what turns the source
/// it came from back into more pids. Sources that cannot be paged - a
/// mix, a search, one item tapped on its own - answer null, and the
/// window is sealed rather than pretending there is more.
abstract class QueueSourcePager {
  /// The next draw against [source], or null when nothing here can page
  /// it or place itself in it.
  ///
  /// A draw with no cursor pages the source from its head until it passes
  /// the source's [QueueSource.listedThrough], and continues from there.
  /// [afterPid], the entry standing at the queue's frontier, stands in for
  /// it for a source stored before it was kept, and when that item has
  /// left the listing.
  Future<QueueDraw?> draw(QueueSource source, {String? afterPid});
}

/// [QueueSourcePager] over the repository, which is where every one of
/// these listings already lives: a bucket is a facet drill, the library
/// is a browse list, a playlist is its own members endpoint.
class RepositoryQueueSourcePager implements QueueSourcePager {
  RepositoryQueueSourcePager(this._repository);

  final WaxDeckRepository _repository;

  @override
  Future<QueueDraw?> draw(QueueSource source, {String? afterPid}) async {
    final listing = _listing(source);
    if (listing == null) return null;
    final listedThrough = source.listedThrough;
    // An album is one page of its own, so a cursor names no place in it,
    // and it is drawn from by where the window last stood.
    if (_isAlbum(source)) {
      final rest = await _placeEither(listing, listedThrough, afterPid);
      if (rest == null || rest.pids.length <= kQueueDrawSize) return rest;
      return QueueDraw(
        pids: rest.pids.sublist(0, kQueueDrawSize),
        cursor: '',
        more: true,
      );
    }
    // A seeded source with no cursor places itself too: the server's
    // shuffle keys each item on its own, so a scope's permutation is the
    // unscoped one's order narrowed, and the last item taken stands where
    // the queue left it.
    if (source.cursor.isNotEmpty) {
      try {
        return await _read(listing, source.cursor, kQueueDrawSize);
      } on WaxDeckApiException catch (error) {
        // Source cursors are persisted, so a stored queue carries one
        // across a server upgrade. Without this the refiller blocks the
        // window and the rolling queue silently ends at its last entry.
        // A rejected cursor is treated as exactly no cursor, including
        // the seal when there is no frontier to place against: it is
        // permanently invalid, so rethrowing would retry it per track
        // forever while the window kept claiming there was more.
        if (error.code != 'invalid-request') rethrow;
        return _placeEither(listing, listedThrough, afterPid);
      }
    }
    return _placeEither(listing, listedThrough, afterPid);
  }

  /// Places by [listedThrough], and by [afterPid] when there is no
  /// record or the recorded item has left the listing (deleted, or
  /// converted out of its scope), so the window rolls on rather than
  /// sealing.
  Future<QueueDraw?> _placeEither(
    _Listing listing,
    String? listedThrough,
    String? afterPid,
  ) async {
    if (listedThrough != null) {
      final placed = await _place(listing, listedThrough);
      if (placed != null || afterPid == listedThrough) return placed;
    }
    return afterPid == null ? null : _place(listing, afterPid);
  }

  /// Pages [listing] from its head until it passes [afterPid], and hands
  /// back everything after it on that page.
  ///
  /// The whole remainder rather than a draw's worth, because a keyset
  /// cursor names a page boundary and there is no cursor for the middle
  /// of one. It costs a wider append, once per window that lost its
  /// cursor: a listing played under another scope than it was paged in
  /// (every whole-library listing, and its shuffle), an ordered window cut
  /// short, a refused cursor, or a restore that stored none.
  Future<QueueDraw?> _place(_Listing listing, String afterPid) async {
    var cursor = '';
    for (var page = 0; page < _maxPlacementPages; page++) {
      final read = await _read(listing, cursor, kQueueCap);
      final at = read.pids.indexOf(afterPid);
      if (at >= 0) {
        return QueueDraw(
          pids: read.pids.sublist(at + 1),
          cursor: read.cursor,
          more: read.more,
          seed: read.seed,
        );
      }
      if (!read.more) return null;
      cursor = read.cursor;
    }
    return null;
  }

  Future<QueueDraw> _read(_Listing listing, String cursor, int limit) async {
    final page = await listing(cursor.isEmpty ? null : cursor, limit);
    return QueueDraw(
      pids: page.pids,
      cursor: page.nextCursor ?? '',
      more: page.nextCursor != null,
      seed: page.seed,
    );
  }

  /// Whether [source] is one album played in its own order.
  static bool _isAlbum(QueueSource source) =>
      source.kind == QueueSourceKind.album &&
      source.pid != null &&
      source.pid != musicUnknownSegment &&
      source.seed == null;

  /// How one source lists itself, or null when it does not.
  ///
  /// The sources left out are the ones with no listing behind them: a
  /// mix and a search are answers rather than places, a single item is
  /// its own whole scope, and a show or a book queues what it queues.
  _Listing? _listing(QueueSource source) {
    switch (source.kind) {
      case QueueSourceKind.library:
        // The music library is all a library source has ever been minted
        // over, stored before sources named their scope or since.
        final libraryScope = source.mediaType ?? MediaType.music;
        // A seeded window is walking a permutation, and the seed is what
        // keeps the pages of it from overlapping. Without one the
        // library lists in the order the source names.
        final seed = source.seed;
        if (seed != null) {
          // Scoped in the request, not filtered after it, so a draw of
          // 100 is 100 tracks. It has to match what the first page was
          // drawn with or the cursor names another scope.
          return (cursor, limit) => _repository
              .browse(
                DiscoveryList.random,
                mediaType: libraryScope,
                cursor: cursor,
                limit: limit,
                seed: seed,
              )
              .then((page) => _pageOf(page, null));
        }
        if (source.order == ListOrder.added) {
          return (cursor, limit) => _repository
              .browse(
                DiscoveryList.recentlyAdded,
                mediaType: libraryScope,
                cursor: cursor,
                limit: limit,
              )
              .then((page) => _pageOf(page, null));
        }
        return (cursor, limit) => _repository
            .listItems(mediaType: libraryScope, cursor: cursor, limit: limit)
            .then((page) => _pageOf(page, null));
      case QueueSourceKind.artist:
      case QueueSourceKind.album:
      case QueueSourceKind.releaseGroup:
      case QueueSourceKind.genre:
      case QueueSourceKind.year:
        final dimension = _dimensionOf(source.kind);
        final segment = source.pid;
        if (dimension == null || segment == null) return null;
        final facet = dimension.wireName;
        final facetKey = musicFacetKey(dimension, segment);
        if (_isAlbum(source)) {
          return (_, _) async => _Page(
            pids: [
              for (final item in await bucketItems(
                _repository,
                facet: facet,
                facetKey: facetKey,
                mediaType: source.mediaType,
              ))
                item.pid,
            ],
          );
        }
        // The scope the listing's cursor was minted under, asked for as
        // it is, so a draw of 100 is 100 of the kind it plays. Only a
        // source stored unscoped, whose cursor names the whole bucket, is
        // held to music after the page is cut.
        final mediaType = source.mediaType;
        final keep = mediaType == null
            ? (ItemSummary i) => continuesKind(MediaType.music, i)
            : null;
        final seed = source.seed;
        if (seed != null) {
          // Paging the bucket's own listing shuffled each arriving page
          // among itself. Scoped to the bucket, the random
          // list is one permutation over the whole of it.
          return (cursor, limit) => _repository
              .browse(
                DiscoveryList.random,
                mediaType: mediaType,
                facet: facet,
                facetKey: facetKey,
                cursor: cursor,
                limit: limit,
                seed: seed,
              )
              .then((page) => _pageOf(page, keep));
        }
        return (cursor, limit) => _repository
            .listItems(
              mediaType: mediaType,
              facet: facet,
              facetKey: facetKey,
              cursor: cursor,
              limit: limit,
            )
            .then((page) => _pageOf(page, keep));
      case QueueSourceKind.playlist:
        final pid = source.pid;
        if (pid == null) return null;
        return (cursor, limit) async {
          final page = await _repository.listPlaylistItems(
            pid,
            cursor: cursor,
            limit: limit,
          );
          return _Page(
            pids: [for (final entry in page.entries) entry.item.pid],
            nextCursor: page.nextCursor,
          );
        };
      case QueueSourceKind.mix:
      case QueueSourceKind.shelf:
      case QueueSourceKind.search:
      case QueueSourceKind.show:
      case QueueSourceKind.book:
      case QueueSourceKind.single:
      case QueueSourceKind.unknown:
        return null;
    }
  }

  /// The music dimension a source is a bucket of, or null for the
  /// sources that are not buckets.
  ///
  /// Exhaustive rather than wildcarded, because every other link in this
  /// chain is a compile error when a kind or a dimension is added and a
  /// wildcard here would instead page the new kind against some other
  /// dimension, quietly.
  MusicDimension? _dimensionOf(QueueSourceKind kind) => switch (kind) {
    QueueSourceKind.artist => MusicDimension.artists,
    QueueSourceKind.album => MusicDimension.albums,
    QueueSourceKind.releaseGroup => MusicDimension.releaseGroups,
    QueueSourceKind.genre => MusicDimension.genres,
    QueueSourceKind.year => MusicDimension.years,
    QueueSourceKind.playlist ||
    QueueSourceKind.mix ||
    QueueSourceKind.shelf ||
    QueueSourceKind.search ||
    QueueSourceKind.library ||
    QueueSourceKind.show ||
    QueueSourceKind.book ||
    QueueSourceKind.single ||
    QueueSourceKind.unknown => null,
  };

  /// One listing page as pids, keeping the items [keep] admits.
  static _Page _pageOf(ItemPage page, bool Function(ItemSummary)? keep) =>
      _Page(
        pids: [
          for (final item in page.items)
            if (keep == null || keep(item)) item.pid,
        ],
        nextCursor: page.nextCursor,
        seed: page.seed,
      );
}

/// One page of pids from a source, whatever endpoint answered it.
class _Page {
  const _Page({required this.pids, this.nextCursor, this.seed});

  final List<String> pids;
  final String? nextCursor;
  final int? seed;
}

/// A source's listing, as one call: a cursor and a limit in, a page of
/// pids out.
typedef _Listing = Future<_Page> Function(String? cursor, int limit);

final queueSourcePagerProvider = Provider<QueueSourcePager>(
  (ref) => RepositoryQueueSourcePager(ref.watch(repositoryProvider)),
);
