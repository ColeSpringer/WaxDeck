import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../library/list_order.dart';
import '../music/music_controllers.dart';

/// A way the books hub browses its shelf, under a segment of its own
/// beneath `/books`. The order is the hub's tile order.
enum BookDimension implements IndexDimension {
  /// Every author a book credits, first or not.
  authors(
    segment: 'authors',
    wireName: 'author',
    glyph: WaxIcons.artists,
    like: MusicDimension.artists,
    ordered: OrderedList.authors,
  ),

  /// Every narrator a book credits.
  narrators(
    segment: 'narrators',
    wireName: 'narrator',
    glyph: WaxIcons.chat,
    like: MusicDimension.artists,
    ordered: OrderedList.narrators,
  ),
  genres(
    segment: 'genres',
    wireName: 'genre',
    glyph: WaxIcons.filter,
    like: MusicDimension.genres,
  );

  const BookDimension({
    required this.segment,
    required this.wireName,
    required this.glyph,
    required this.like,
    this.ordered,
  });

  /// The path segment under `/books`. Never `series`, which is taken, and
  /// never a book pid's `bk-` shape, so `:pid` cannot claim it.
  @override
  final String segment;

  @override
  final String wireName;

  @override
  final WaxGlyph glyph;

  /// The music index whose buckets this one's are shaped as: authors and
  /// narrators are artists.
  final MusicDimension like;

  @override
  final OrderedList? ordered;

  @override
  String? get entityPrefix => like.entityPrefix;

  @override
  ArtworkShape get shape => like.shape;

  @override
  bool get isEntity => like.isEntity;

  @override
  bool get hasArtwork => like.hasArtwork;

  /// What this way of browsing is called: the hub tile and the index it
  /// opens. Selected on `name`, as [MusicDimension.titleOf] is.
  @override
  String titleOf(AppLocalizations l10n) => l10n.booksDimensionTitle(name);
}
