import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../music/music_controllers.dart';

/// A way the books hub browses its shelf, under a segment of its own
/// beneath `/books`. The order is the hub's tile order.
enum BookDimension implements IndexDimension {
  /// Every author a book credits, first or not.
  authors(
    segment: 'authors',
    wireName: 'author',
    glyph: WaxIcons.artists,
    sortsLike: MusicDimension.artists,
  ),

  /// Every narrator a book credits.
  narrators(
    segment: 'narrators',
    wireName: 'narrator',
    glyph: WaxIcons.chat,
    sortsLike: MusicDimension.artists,
  ),
  genres(
    segment: 'genres',
    wireName: 'genre',
    glyph: WaxIcons.filter,
    sortsLike: MusicDimension.genres,
  );

  const BookDimension({
    required this.segment,
    required this.wireName,
    required this.glyph,
    required this.sortsLike,
  });

  /// The path segment under `/books`. Never `series`, which is taken, and
  /// never a book pid's `bk-` shape, so `:pid` cannot claim it.
  @override
  final String segment;

  @override
  final String wireName;

  @override
  final WaxGlyph glyph;

  /// The music index whose order this one opens in, and whose buckets'
  /// shape its own share: authors and narrators are artists.
  @override
  final MusicDimension sortsLike;

  @override
  String? get entityPrefix => sortsLike.entityPrefix;

  @override
  ArtworkShape get shape => sortsLike.shape;

  @override
  bool get isEntity => sortsLike.isEntity;

  @override
  bool get hasArtwork => sortsLike.hasArtwork;

  /// What this way of browsing is called: the hub tile and the index it
  /// opens. Selected on `name`, as [MusicDimension.titleOf] is.
  @override
  String titleOf(AppLocalizations l10n) => l10n.booksDimensionTitle(name);
}
