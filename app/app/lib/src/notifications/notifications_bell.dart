import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../metadata/tags_owed.dart';
import '../shell/semantics_ids.dart';
import 'notifications_controller.dart';
import 'open_notification.dart';

/// What a row of the menu does: opens the notification it carries, or,
/// carrying none, reads them all.
typedef _Pick = ({WaxNotification? row});

/// The bell: what has not been dealt with, from the account's inbox and
/// this device's own rows, marked seen once its menu has been read.
/// The last row reads everything; deleting lives on the screen, which asks.
class NotificationsBell extends ConsumerWidget {
  const NotificationsBell({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final rows = ref.watch(notificationRowsProvider);
    final unseen = ref.watch(unseenNotificationsProvider);
    final l10n = context.l10n;
    final container = ProviderScope.containerOf(context, listen: false);
    return WaxMenuButton<_Pick>(
      glyph: WaxIcons.bell,
      label: unseen == 0 ? l10n.bellTitle : l10n.bellUnread(unseen),
      semanticsId: SemanticsIds.notificationsBell,
      dot: unseen > 0,
      // Says so rather than disabling: a dead bell invites a reload.
      emptyLabel: l10n.bellNothingNew,
      emptySemanticsId: SemanticsIds.notificationsEmpty,
      // This build's rows, as news may land while the menu opens; through
      // the container, as the menu can be read after a rebuild has retired
      // this element and its `ref`.
      // A problem cut short here is read once it is opened.
      onShown: () {
        container
            .read(localNotificationsProvider.notifier)
            .markSeen(rows.where((row) => !row.cutOnBell(l10n)));
        unawaited(settleWrittenTags(container));
      },
      items: <WaxMenuItem<_Pick>>[
        for (final row in rows)
          WaxMenuItem<_Pick>(
            // Not the index: the menu holds the list it opened with, and
            // news landing behind it shifts every index down one. Nor
            // where it leads, which two rows can share.
            value: (row: row),
            label: l10n.bellRow(row.surfaceOf(l10n), row.bellLineOf(l10n)),
            // A report can name several files. The screen has it all. A
            // problem that reads as shown is shown whole.
            labelMaxLines:
                row.isReport && !(row.problem && !row.cutOnBell(l10n))
                ? 3
                : null,
            glyph: row.glyph,
            // A resolved row has nowhere left to go.
            enabled: !row.resolved,
            semanticsId: row.semanticsId,
          ),
        if (rows.isNotEmpty)
          WaxMenuItem<_Pick>(
            value: (row: null),
            label: l10n.bellMarkAllRead,
            glyph: WaxIcons.check,
            // Its own handle, not the screen's: the same identifier on
            // a menu row and an app-bar button would let a locator
            // waiting for this menu be answered by the screen behind
            // it.
            semanticsId: SemanticsIds.notificationsPeekRead,
          ),
      ],
      onSelected: (pick) {
        if (pick.row case final row?) {
          openNotification(context, row, fromBell: true);
          return;
        }
        unawaited(ref.read(notificationsProvider.notifier).markAllRead());
      },
    );
  }
}
