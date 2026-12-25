import 'package:flutter/foundation.dart';
import 'package:flutter/widgets.dart';
import 'package:go_router/go_router.dart';

import '../shell/navigation_history.dart';
import '../shell/routes.dart';

/// Opens the Join page from the sign-in form.
///
/// In a browser it has an address of its own, which a reload opens again
/// and somebody can copy, and which carries where they were headed.
/// Natively it lies over the form: nothing outside a session is recorded
/// for system back, so a page gone to instead would leave the app.
void openJoin(BuildContext context) {
  if (_inBrowser(context)) {
    context.go(WaxRoute.outside(WaxRoute.join, from: _headedFor(context)));
  } else {
    context.pushOnce(WaxRoute.join);
  }
}

/// Leaves the Join page for the sign-in form, and completes once that has
/// landed: natively the form it lies over, in a browser one in its place,
/// so that the browser's back does not return here.
Future<void> leaveJoin(BuildContext context) {
  if (!_inBrowser(context)) return context.leave(fallback: WaxRoute.login);
  context.swap(WaxRoute.outside(WaxRoute.login, from: _headedFor(context)));
  return SynchronousFuture<void>(null);
}

bool _inBrowser(BuildContext context) =>
    WaxHistory.of(GoRouter.of(context))?.inBrowser ?? false;

String? _headedFor(BuildContext context) =>
    GoRouterState.of(context).uri.queryParameters[WaxRoute.fromParam];
