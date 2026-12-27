import 'dart:async';

import 'package:waxdeck_ui/waxdeck_ui.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../l10n/l10n.dart';
import 'play_state_controller.dart';
import 'star_rating_row.dart';

/// One item's star toggle and rating row, backed by its play state.
///
/// The twin of [EntityStarRatingRow] for items rather than entities: the
/// player wears it under the title, and a book's header wears it beside
/// Resume. Both edit the same state through the same optimistic
/// controller.
class ItemStarRatingRow extends ConsumerWidget {
  const ItemStarRatingRow({
    required this.pid,
    required this.title,
    this.idPrefix = '',
    super.key,
  });

  final String pid;

  /// What the item is called, for a change that was refused.
  final String title;

  /// Prefix on the keys and identifiers, so two rows on one screen stay
  /// separately addressable. Empty is the player's, which the e2e suite
  /// already drives by the bare handles.
  final String idPrefix;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final playState = ref.watch(playStateControllerProvider(pid)).value;
    final notifier = ref.read(playStateControllerProvider(pid).notifier);

    return StarRatingRow(
      starred: playState?.starred ?? false,
      rating: playState?.rating,
      enabled: playState != null,
      onStar: (starred) => unawaited(
        sayRefusedRating(
          context,
          () => notifier.setStarred(starred),
          subject: starOf(pid),
          name: l10n.bellNameOf(title, l10n.playerStar),
        ),
      ),
      onRate: (rating) => unawaited(
        sayRefusedRating(
          context,
          () => notifier.rate(rating),
          subject: ratingOf(pid),
          name: l10n.bellNameOf(title, l10n.playerRating),
        ),
      ),
      idPrefix: idPrefix,
      starLabel: (starred) => starred ? l10n.playerUnstar : l10n.playerStar,
      ratingLabel: l10n.playerStarRating,
    );
  }
}
