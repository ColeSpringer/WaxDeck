import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../auth/auth_controller.dart';
import '../notifications/notifications_controller.dart';
import 'navigation_history.dart' as nav;
import 'navigation_history.dart' show PageId, pageOnTop;
import 'shell_messages.dart';

/// The surface a piece of work was asked from, read there before the
/// work's await, so its outcome is said for where the visitor is once it
/// lands: a refusal on the surface while they are still at it, else in the
/// shell; good news as an answer while they have in front of them what they
/// asked from and as a report once they [left] it or its page is out of
/// sight. Through a messenger taken in the session that asked.
///
/// Read before the await because after it the surface may have gone, and
/// with it the context and the `ref` it would have read them through.
class AskedFrom {
  AskedFrom._(
    this._context,
    this._container,
    this._root,
    this._account,
    this._router, {
    required this.route,
    required this.messenger,
    this._within,
  }) : _page = _router == null ? null : pageOnTop(_router),
       _routeWasUp = route?.isActive ?? false;

  /// Asked on the surface [context] is in. [within] is for a screen that
  /// moves between locations of its own as it is worked in (the review
  /// queue, whose pane goes from entry to entry): the visitor is on it for
  /// as long as they are at or under that location.
  factory AskedFrom.of(BuildContext context, {String? within}) {
    final container = ProviderScope.containerOf(context, listen: false);
    return AskedFrom._(
      context,
      container,
      Navigator.maybeOf(context, rootNavigator: true),
      container.read(signedInAccountProvider),
      GoRouter.maybeOf(context),
      route: ModalRoute.of(context),
      messenger: container.read(shellMessengerProvider),
      within: within,
    );
  }

  final BuildContext _context;
  final ProviderContainer _container;
  final NavigatorState? _root;
  final String? _account;
  final GoRouter? _router;

  /// The page on top as the work was asked for: the surface itself, or the
  /// one its dialog or sheet lies over.
  final PageId? _page;

  /// The location whose pages are all the surface (see [AskedFrom.of]).
  final String? _within;

  /// The surface's own route, for closing it once the work is done (see
  /// [closeFinished]); null for a surface in no navigator.
  final Route<Object?>? route;

  /// Whether [route] was up as the work was asked for. The sheet a menu
  /// closes as its row is chosen was not, and nobody left it since.
  final bool _routeWasUp;

  /// The shell's messenger, for the session that asked.
  final ShellMessenger messenger;

  /// What [left] answered as the work itself moved the visitor on.
  bool? _settled;

  /// Where the work was asked from, for a report that leads back to it.
  String? get location => _page?.location;

  /// Whether the surface is still there to say something on: mounted, and
  /// its route still in its navigator, which a dismissal ends while the
  /// surface is still on its way out. Something opened over it leaves it
  /// there. A surface in no route has no navigator to be dismissed from,
  /// so it is there while it is mounted.
  bool get stillThere => _context.mounted && (route?.isActive ?? true);

  /// Whether the surface is a dialog or a sheet, which lies over the page
  /// the shell draws its bar on and hides it while it is up.
  bool get overPage => switch (route) {
    Route(settings: Page()) || null => false,
    _ => true,
  };

  /// Whether the visitor left what they asked from: another page is on top
  /// now, or the dialog or sheet they asked in was dismissed. Something
  /// opened over it has not left it, nor has a row whose own success took
  /// it off the page.
  ///
  /// By the page on top rather than by what is mounted, as a tab switch
  /// leaves the page mounted behind the other tab's.
  bool get left => _settled ?? _hasLeft;

  bool get _hasLeft {
    final router = _router;
    if (router != null && !_onTop(pageOnTop(router))) return true;
    return switch (route) {
      // Told by the page on top.
      Route(settings: Page()) when router != null => false,
      final route? => _routeWasUp && !route.isActive,
      null => router == null && !_context.mounted,
    };
  }

  /// Whether the page the visitor is on by now is the one at [location].
  bool isAt(String location) => switch (_router) {
    final router? => pageOnTop(router)?.location == location,
    null => false,
  };

  bool _onTop(PageId? top) => switch (_within) {
    final within? when top != null => LocalNotifications.under(
      top.location,
      within,
    ),
    _ => top == _page,
  };

  /// Fixes [left] as it stands, or as given, for work that moves the
  /// visitor on itself and speaks after: a merge that takes them to its
  /// survivor, a dialog closed on its own success.
  void settle({bool? left}) => _settled = left ?? _settled ?? _hasLeft;

  /// Closes the surface, a dialog or sheet whose work is done, with
  /// [result], as the free `closeFinished` does: nothing where it has gone
  /// already. What is said after is still said to who was in front of it.
  void closeFinished<T>([T? result]) {
    settle();
    nav.closeFinished(route, result);
  }

  /// The same work asked for again now, on a bar's own action: from
  /// whichever page is on top as that is tapped, which is still the whole
  /// surface where the work was asked on one of several locations (see
  /// [AskedFrom.of]) and the page is one of them.
  AskedFrom again() {
    final router = _router;
    final onSurface = router != null && _onTop(pageOnTop(router));
    return AskedFrom._(
      _context,
      _container,
      _root,
      _account,
      router,
      route: null,
      messenger: messenger,
      within: onSurface ? _within : null,
    );
  }

  /// Says what came of the work once it went well: an answer where its bar is in
  /// sight of a visitor who still has what they asked from in front of
  /// them, and otherwise a report, with [ShellMessenger.report]'s [about],
  /// [location] and [open]. So it is a report once they [left], and while
  /// something lies over the page, the sheet that asked included, or the
  /// app is out of sight: the bar can be gone before they are back at it.
  /// [open] needs an [onAction] beside it, which is what the bar offers
  /// either way. A page outside a session has no bell, so there it is
  /// always an answer.
  ///
  /// Not for a plain success with nothing left to see or do (saved,
  /// nothing new, already so): that is [messenger]'s answer wherever the
  /// visitor is, as its row would tell nobody anything an hour on. What can
  /// be opened and what a long run came to are said here, and what was
  /// refused, failed in part or is still owed through [failed].
  void say(
    String text, {
    required NotificationKind about,
    List<String> details = const <String>[],
    String? location,
    VoidCallback? open,
    String? actionLabel,
    VoidCallback? onAction,
    String? actionSemanticsId,
    ShellChannel? channel,
    bool persist = false,
    bool interrupts = false,
    Object? subject,
  }) {
    assert(open == null || onAction != null, 'an answer offers no Open');
    if (_account == null || !left && _pageInSight) {
      messenger.answer(
        text,
        actionLabel: actionLabel,
        onAction: onAction,
        actionSemanticsId: actionSemanticsId,
        channel: channel,
        persist: persist,
        interrupts: interrupts,
        subject: subject,
      );
    } else {
      messenger.report(
        text,
        about: about,
        details: details,
        location: location,
        open: open,
        actionLabel: actionLabel,
        onAction: onAction,
        actionSemanticsId: actionSemanticsId,
        channel: channel,
        persist: persist,
        interrupts: interrupts,
        subject: subject,
      );
    }
  }

  /// Says that the work failed, in part or whole, or what it warned of:
  /// [ShellMessenger.problem], whose parameters these are, wherever the
  /// visitor is. A row on the bell until it is read there, its bar is
  /// closed by hand, or the same [channel] and [subject] are [settled].
  void failed(
    String text, {
    required NotificationKind about,
    required ShellChannel channel,
    required String subject,
    List<String> alsoSubjects = const <String>[],
    String? name,
    Map<String, String> names = const <String, String>{},
    bool nameOnBar = false,
    List<String> details = const <String>[],
    String? location,
    VoidCallback? open,
    String? actionLabel,
    VoidCallback? onAction,
    String? actionSemanticsId,
    bool actionReads = false,
    bool persist = false,
    bool interrupts = false,
  }) => messenger.problem(
    text,
    about: about,
    channel: channel,
    subject: subject,
    alsoSubjects: alsoSubjects,
    name: name,
    names: names,
    nameOnBar: nameOnBar,
    details: details,
    location: location,
    open: open,
    actionLabel: actionLabel,
    onAction: onAction,
    actionSemanticsId: actionSemanticsId,
    actionReads: actionReads,
    persist: persist,
    interrupts: interrupts,
  );

  /// Takes back what [failed] said of [subject] on [channel], for a success
  /// that says nothing of its own. One that does names the two in its
  /// message instead.
  void settled(ShellChannel channel, String subject) =>
      messenger.withdraw(channel, subject);

  /// Takes back every failure about [thing], for one taken away or for work
  /// that did all of them: [ShellMessenger.withdrawAllOf].
  void settledAllOf(String thing, {List<ShellChannel>? on}) =>
      messenger.withdrawAllOf(thing, on: on);

  /// [settled] for each of [subjects] at once.
  void settledAll(ShellChannel channel, Iterable<String> subjects) =>
      messenger.withdrawAll(channel, subjects.toSet());

  bool get _pageInSight =>
      _container.read(localNotificationsProvider.notifier).pageInSight;

  /// Goes to [location] from wherever the visitor is by then, for a bar's
  /// action that leads back to what the bar is about.
  void goTo(String location) => _router?.go(location);

  /// Says [refusal] through [inline], on the surface, while the visitor has
  /// it in front of them: a page or a sheet of it they have not [left], or a
  /// dialog over the whole app, which nothing beside it can leave. Else, or with no [inline], in the shell as
  /// [failed] does. [about] is null for a page outside a session alone,
  /// which has no bell.
  void refused(
    String refusal, {
    required NotificationKind? about,
    required ShellChannel channel,
    required String subject,
    String? name,
    List<String> details = const <String>[],
    String? location,
    void Function(String refusal)? inline,
  }) {
    final overApp = overPage && route?.navigator == _root;
    if (inline != null && stillThere && (overApp || !left)) {
      inline(refusal);
    } else if (about == null) {
      messenger.answer(refusal, channel: channel, subject: subject);
    } else {
      failed(
        refusal,
        about: about,
        channel: channel,
        subject: subject,
        name: name,
        details: details,
        location: location,
      );
    }
  }

  /// Shows [builder]'s dialog over whatever is on screen, through the
  /// app's root navigator, there or not: for an answer no bar can carry,
  /// such as a secret shown once. Nothing once the session that asked has
  /// ended, as a message would not be either.
  Future<T?> showDialogOnScreen<T>({required WidgetBuilder builder}) async =>
      switch (screen) {
        final screen? => showDialog<T>(context: screen, builder: builder),
        null => null,
      };

  /// The context to open a dialog over whatever is on screen in, as
  /// [showDialogOnScreen] does; null once the session that asked has ended.
  BuildContext? get screen {
    final root = _root;
    if (root == null || !root.mounted) return null;
    return _container.read(signedInAccountProvider) == _account
        ? root.context
        : null;
  }
}
