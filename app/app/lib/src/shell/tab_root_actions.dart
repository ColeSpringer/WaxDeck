import 'package:flutter/widgets.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart' show WaxSizeClass;

import '../notifications/notifications_bell.dart';
import '../search/search_chrome.dart';
import 'account_chrome.dart';

/// What every tab root ends its top app bar with, after its own controls:
/// search, the bell, and on a phone the account menu. One list, so each
/// stands in the same place whichever tab is showing.
const List<Widget> tabRootActions = <Widget>[
  SearchAction(),
  _BellWithRoom(),
  AccountAction(),
];

/// [tabRootActions] for Home, which has the bell on a phone too.
const List<Widget> homeTabActions = <Widget>[
  SearchAction(),
  NotificationsBell(),
  AccountAction(),
];

/// The bell from rail width up. On a phone Podcasts and Books have two
/// controls of their own and a fifth would run into their titles, so the
/// tabs but Home go without it alike: the account control beside it wears a
/// dot there for what the bell would.
class _BellWithRoom extends StatelessWidget {
  const _BellWithRoom();

  @override
  Widget build(BuildContext context) => WaxSizeClass.of(context).isCompact
      ? const SizedBox.shrink()
      : const NotificationsBell();
}
