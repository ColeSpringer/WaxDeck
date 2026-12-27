import 'dart:async';

import 'package:waxdeck_ui/waxdeck_ui.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../l10n/l10n.dart';
import 'entity_play_state_controller.dart';
import 'star_rating_row.dart';

/// Star toggle plus the five-star rating row for a catalog entity (an
/// artist or an album), the twin of the item row on the player screen.
///
/// An entity star is independent of its members': starring an album
/// leaves its tracks alone, and the row says so through [label] rather
/// than reading as a bulk action on the tracks below it.
class EntityStarRatingRow extends ConsumerWidget {
  const EntityStarRatingRow({
    super.key,
    required this.pid,
    required this.title,
    required this.label,
  });

  /// The entity's API pid (`ar-...` or `al-...`).
  final String pid;

  /// What the entity is called, for a change that was refused.
  final String title;

  /// What the controls act on, for the accessibility labels and
  /// tooltips: "album", "artist".
  final String label;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final playState = ref.watch(entityPlayStateControllerProvider(pid)).value;
    final notifier = ref.read(entityPlayStateControllerProvider(pid).notifier);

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
      idPrefix: 'entity-',
      starLabel: (starred) =>
          starred ? l10n.playerUnstarThis(label) : l10n.playerStarThis(label),
      ratingLabel: (n) => l10n.playerStarRatingOf(n, label),
    );
  }
}
