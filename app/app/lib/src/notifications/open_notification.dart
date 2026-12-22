import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart' show BuildContext;

import '../shell/routes.dart';
import 'notifications_controller.dart';

/// Opens [row], from the bell's menu and from the Notifications screen
/// alike: what a report holds where it holds something, else where the row
/// leads. [fromBell], a report with details opens the screen, which draws
/// them where the menu does not.
///
/// The player lies over the page the listener is on, so it is pushed. Every
/// other place is one of its own, and is gone to.
void openNotification(
  BuildContext context,
  WaxNotification row, {
  bool fromBell = false,
}) {
  if (row.localId case final id?) {
    ProviderScope.containerOf(
      context,
      listen: false,
    ).read(localNotificationsProvider.notifier).markRead(id);
  }
  if (fromBell && row.details.isNotEmpty) {
    context.go(WaxRoute.notifications);
  } else if (row.open case final open?) {
    open();
  } else if (row.location == WaxRoute.nowPlaying) {
    context.pushOnce(WaxRoute.nowPlaying);
  } else {
    context.go(row.location);
  }
}
