import 'dart:async';
import 'dart:math' as math;

import 'package:clock/clock.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter/scheduler.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../auth/auth_controller.dart';
import '../l10n/l10n.dart';
import '../l10n/off_tree.dart';
import '../notifications/notifications_controller.dart';
import 'router.dart';
import 'routes.dart';

/// The runs of messages the shell coalesces, one per feature that raises
/// them in bursts. Named here so a run cannot be mistyped into queueing,
/// and apart from the semantics identifiers an offer coalesces by.
enum ShellChannel {
  artwork,
  backups,
  bookPosition,
  bookSettings,
  bookTools,
  bookmarks,
  catalogScan,
  defects,
  devices,
  downloads,
  enrichment,
  episodes,
  folds,
  gapless,
  genres,
  health,
  instantMix,
  integrations,
  itemDelete,
  itemDetach,
  itemKind,
  libraries,
  listing,
  markOlder,
  metadata,
  migration,
  mixes,
  notifications,
  notifyTargets,
  opml,
  organize,
  people,
  pins,
  playback,
  playlistSync,
  playlists,
  podcasts,
  queue,
  queueRestore,
  radio,
  rating,
  remote,
  review,
  reviewBulk,
  reviewUndo(bySubject: true),
  reviewUndoBulk,
  reviewWarnings,
  schedules,
  scrobbling,
  seriesMerge,
  serverSettings,
  settings,
  shareCards,
  shares,
  signIn,
  similarTracks,
  skippedUnplayable,
  spokenEffects,
  startRetry,
  tagsOwed,
  tasks,
  trash,
  uploads;

  const ShellChannel({this.bySubject = false});

  /// Whether what is said of each of its subjects is a run of its own, so
  /// that news of one never takes another's place before it was read.
  final bool bySubject;
}

/// One transient message, raised through a [ShellMessenger], which alone
/// makes one, and drawn by [ShellMessageHost] around every page.
/// `lifecycle_banners.dart` is the same shape for standing state.
class ShellMessage {
  ShellMessage._(
    this._account,
    this.build, {
    required this.onAction,
    required this.actionSemanticsId,
    required this.channel,
    required this.subject,
    this.actionLabel,
    this.actionLabelOf,
    this.persist = false,
    this.underWay = false,
    this.clearsBar = true,
    this.interrupts = false,
    this.problem = false,
    this.details = const <String>[],
    this.onDetails,
    this.onClosed,
    Set<String> alsoSubjects = const <String>{},
  }) : _unsettled = <Object>{?subject, ...alsoSubjects};

  /// The words, as a function of the locale drawing them. A message
  /// whose text was fixed where it was raised is one of these too, over
  /// a locale it ignores.
  final String Function(AppLocalizations l10n) build;

  /// The action's label, worded where the message was raised.
  final String? actionLabel;

  /// The action's label chosen where it is drawn, for a caller with no
  /// locale to word it in.
  final String Function(AppLocalizations l10n)? actionLabelOf;
  final VoidCallback? onAction;
  final String? actionSemanticsId;

  /// The run this message belongs to: the shell replaces an earlier one
  /// of the run, on the bar or waiting, rather than queueing a second.
  /// Null, the ordinary case, supersedes nothing unless it is an offer.
  final ShellChannel? channel;

  /// What the shell coalesces by: the channel, else the action's
  /// identifier, since the same offer raised twice is the same message.
  /// Apart from what comes of it, for work [underWay].
  Object? get run => underWay
      ? (channel, null)
      : (channel?.bySubject ?? false)
      ? (channel, subject)
      : _runOf(channel, actionSemanticsId);

  static Object? _runOf(ShellChannel? channel, String? actionSemanticsId) =>
      channel ?? actionSemanticsId;

  /// Whether an offer's bar waits for its action rather than timing out,
  /// until the next message takes its place. For an undo worth the wait.
  final bool persist;

  /// Whether it says that work is under way: it stays until it is taken
  /// back, but for any other message, which it neither hurries off the bar
  /// nor comes before. One bar says it for every such work of its [channel].
  final bool underWay;

  /// Whether the message is drawn clear of the [ShellMessageClearance]s in
  /// sight as it is raised. False for one raised for what shows next, as
  /// the bar it would clear leaves with the screen it is raised from. A bar
  /// that comes after it, the next screen's, it clears either way, and a
  /// page's floating button it rests above.
  final bool clearsBar;

  /// Whether the message takes the bar at once from the one on it, which
  /// comes back after it unless it is of the same run: for a confirmation
  /// whose undo is no use once it has waited out another message. One of
  /// its run waiting is dropped.
  final bool interrupts;

  /// What the message is about, with its [channel]: so it can be taken
  /// back once that is settled some other way (see [ShellMessenger.withdraw]),
  /// and a report's row keeps apart from another's of its run.
  final Object? subject;

  /// What it is about that nothing has settled yet: [subject], and for a
  /// failure of several things said once the rest of them. It is taken back
  /// with the last.
  final Set<Object> _unsettled;

  /// Whether it is a failure, which is up longer and draws a close button.
  final bool problem;

  /// The lines a [problem]'s row has and its bar offers Details for.
  final List<String> details;

  /// Opens a [problem]'s row, for one with no action of its own whose bar
  /// does not say it all.
  final VoidCallback? onDetails;

  /// Told as a [problem]'s bar is closed by hand.
  final VoidCallback? onClosed;

  /// The account whose session raised it, as its [ShellMessenger] was
  /// taken; null for a page outside a session.
  final String? _account;

  /// The words to draw, in the locale the shell has.
  String resolve(AppLocalizations l10n) => build(l10n);

  /// The action's label in that locale, when there is an action.
  String? actionLabelIn(AppLocalizations l10n) =>
      actionLabelOf?.call(l10n) ?? actionLabel;
}

/// The messages raised to the shell: the last one, until a host has heard
/// it. Raised through a [ShellMessenger].
class ShellMessages extends Notifier<ShellMessage?> {
  @override
  ShellMessage? build() => null;

  void _raise(ShellMessage message) => state = message;

  /// Drops the delivered message, so its action closure is not held for
  /// the session on a notifier nothing disposes.
  void _clear() => state = null;
}

final shellMessagesProvider = NotifierProvider<ShellMessages, ShellMessage?>(
  ShellMessages.new,
);

/// The shell's transient-message channel, for the session it is taken in.
///
/// Every message is one of three things, and the call says which:
///
///  * a [problem], a failure or a warning, which leaves a row on the
///    notifications bell until it is read;
///  * an [answer], good news of a tap just made on the screen in front of
///    the listener (saved, added to the queue), gone once read;
///  * a [report], good news they did not just ask for (a result that came
///    after its screen was left or covered), which leaves a row on the bell
///    for as long as the app is open.
///
/// Good news that takes long enough for the visitor to have walked away is
/// whichever it turns out to be as it lands: `AskedFrom.say`. The one
/// refusal that is none of these is of what was just typed, shown beside
/// its field: `AskedFrom.refused`.
///
/// A message belongs to the session it is raised in, which is the account
/// signed in as its messenger is taken, or none on a page outside a
/// session. A raiser takes it before an await to speak once its work
/// answers; if that session has ended by then, its answer is drawn
/// nowhere, neither on a sign-in screen nor in another account's session,
/// and its report is no row either.
class ShellMessenger {
  ShellMessenger._(
    this._container,
    this._messages,
    this._withdrawn,
    this._account,
  );

  /// The messenger, for a caller holding a context rather than a ref.
  static ShellMessenger of(BuildContext context) => ProviderScope.containerOf(
    context,
    listen: false,
  ).read(shellMessengerProvider);

  final ProviderContainer _container;
  final ShellMessages _messages;
  final _Withdrawn _withdrawn;

  /// The account signed in as this was taken.
  final String? _account;

  /// Answers a tap just made on the screen in front of the listener. One
  /// about a [subject] says how that stands now, so what was reported about
  /// it on the same [channel] comes off the bell.
  void answer(
    String text, {
    String? actionLabel,
    VoidCallback? onAction,
    String? actionSemanticsId,
    ShellChannel? channel,
    bool persist = false,
    bool clearsBar = true,
    bool interrupts = false,
    Object? subject,
  }) => _answer(
    ShellMessage._(
      _account,
      (_) => text,
      actionLabel: actionLabel,
      onAction: onAction,
      actionSemanticsId: actionSemanticsId,
      channel: channel,
      persist: persist,
      clearsBar: clearsBar,
      interrupts: interrupts,
      subject: subject,
    ),
  );

  /// Says that what was just asked for is under way, where nothing on screen
  /// shows it: on the bar at once where that is free or its own press is
  /// taking the bar off, and else whenever nothing else wants it, until each
  /// of [subjects] on [channel] is taken back ([withdraw]). What came of it is
  /// said after. Kept nowhere else.
  void working(
    String text, {
    required ShellChannel channel,
    required Set<String> subjects,
  }) => _messages._raise(
    ShellMessage._(
      _account,
      (_) => text,
      onAction: null,
      actionSemanticsId: null,
      channel: channel,
      subject: subjects.first,
      alsoSubjects: subjects,
      underWay: true,
    ),
  );

  /// An [answer] whose sentence is picked where it is drawn, for a caller
  /// with no `BuildContext` to read one from.
  void answerLocalized(
    String Function(AppLocalizations l10n) build, {
    String Function(AppLocalizations l10n)? actionLabelOf,
    VoidCallback? onAction,
    String? actionSemanticsId,
    ShellChannel? channel,
    Object? subject,
  }) => _answer(
    ShellMessage._(
      _account,
      build,
      actionLabelOf: actionLabelOf,
      onAction: onAction,
      actionSemanticsId: actionSemanticsId,
      channel: channel,
      subject: subject,
    ),
  );

  void _answer(ShellMessage message) {
    if (message case ShellMessage(:final channel?, :final subject?)) {
      _bell?.withdrawReports(channel, <Object>{subject});
    }
    _messages._raise(message);
  }

  /// Reports good news the listener did not just ask for: drawn as an
  /// [answer] is, and kept on the bell as a row [about] a surface.
  ///
  /// The row leads to that surface, or to [location] where the news is
  /// better met there. [open] is for a result only this session holds (a
  /// mix's list, an import's outcome): the bar offers it as Open and the
  /// row opens it too. An [actionLabel] and [onAction] of its own (a
  /// retry) belong to the bar alone, in place of that Open. [details] are
  /// the row's alone: lines under the sentence on the Notifications screen,
  /// for news longer than a bar, which the bell opens the screen for.
  void report(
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
  }) => _report(
    (_) => text,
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

  /// A [report] worded where it is drawn, on the bar and on the bell.
  void reportLocalized(
    String Function(AppLocalizations l10n) build, {
    required NotificationKind about,
    String? location,
    VoidCallback? open,
    String Function(AppLocalizations l10n)? actionLabelOf,
    VoidCallback? onAction,
    String? actionSemanticsId,
    ShellChannel? channel,
    Object? subject,
  }) => _report(
    build,
    about: about,
    location: location,
    open: open,
    actionLabelOf: actionLabelOf,
    onAction: onAction,
    actionSemanticsId: actionSemanticsId,
    channel: channel,
    subject: subject,
  );

  void _report(
    String Function(AppLocalizations l10n) build, {
    required NotificationKind about,
    List<String> details = const <String>[],
    required String? location,
    required VoidCallback? open,
    String? actionLabel,
    String Function(AppLocalizations l10n)? actionLabelOf,
    required VoidCallback? onAction,
    required String? actionSemanticsId,
    required ShellChannel? channel,
    required Object? subject,
    Set<String>? failed,
    String? worded,
    String? name,
    Map<String, String> names = const <String, String>{},
    bool nameOnBar = false,
    bool actionReads = false,
    bool persist = false,
    bool interrupts = false,
  }) {
    final own = onAction != null;
    final act = onAction ?? open;
    final bell = _bell;
    final row = failed == null
        ? bell?.recordReport(
            build,
            about: about,
            details: details,
            location: location,
            open: open,
            run: ShellMessage._runOf(channel, actionSemanticsId),
            subject: subject,
          )
        : bell?.recordProblem(
            worded ?? build(_container.read(offTreeL10nProvider)),
            about: about,
            channel: channel!,
            subjects: failed,
            names: <String, String>{'$subject': ?name, ...names},
            details: details,
            location: location,
            open: open,
          );
    final problem = failed != null && row != null;
    void read() {
      if (row != null) bell?.markRead(row);
    }

    _messages._raise(
      ShellMessage._(
        _account,
        nameOnBar && name != null
            ? (l10n) => l10n.shellBarNamed(name, build(l10n))
            : build,
        actionLabel: own || open == null ? actionLabel : null,
        actionLabelOf: own || open == null
            ? actionLabelOf
            : (l10n) => l10n.commonOpen,
        onAction: act == null
            ? null
            : () {
                // Before it runs, which may raise the run's next. A problem's
                // own action is no reading of it unless it says so: a retry
                // says how it went, and may be of a part alone.
                if (!problem || !own || actionReads) read();
                act();
              },
        actionSemanticsId: actionSemanticsId,
        channel: channel,
        persist: persist,
        interrupts: interrupts,
        subject: subject,
        alsoSubjects: failed ?? const <String>{},
        problem: problem,
        details: problem
            ? <String>[...names.values, ...details]
            : const <String>[],
        onDetails: !problem || act != null
            ? null
            : () {
                read();
                _container.read(routerProvider).go(WaxRoute.notifications);
              },
        onClosed: problem ? read : null,
      ),
    );
  }

  /// Reports a failure or a warning: drawn as an [answer] is, and kept on
  /// the bell with its whole text until it is read there or its bar is
  /// closed by hand, wherever the listener is and whatever they asked for.
  /// Taking its [onAction] leaves it unread, unless [actionReads]: for one
  /// that leads to where it is dealt with, as pressing the row does. Outside a
  /// session, which has no bell, it is an answer.
  ///
  /// [subject] is what of the [channel]'s failed, as a retry would name it:
  /// a success naming the two (an [answer], a [report] or a [withdraw])
  /// takes the row away, and another failure of it takes the row's place.
  /// A failure of several things said once names the rest in
  /// [alsoSubjects], and its row goes once each is settled. The same words
  /// of another thing are counted on one row. [details], the row's alone,
  /// [location], [open] and the action are a [report]'s, and with no action
  /// the bar offers its Details where it does not say it all.
  ///
  /// A [text] that does not say what it is about brings [subject]'s [name],
  /// as a person knows it, or for several things a line for each in [names],
  /// by subject: what it is, and why where that differs. The row draws the
  /// lines of what is still open, and drops each as that is settled. The bar
  /// leaves them to it, unless [nameOnBar] puts the [name] before the text,
  /// for a page that does not make plain what it is about.
  void problem(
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
  }) => _report(
    (_) => text,
    about: about,
    failed: <String>{subject, ...alsoSubjects},
    name: name,
    names: names,
    nameOnBar: nameOnBar,
    worded: text,
    details: details,
    location: location,
    open: open,
    actionLabel: actionLabel,
    onAction: onAction,
    actionSemanticsId: actionSemanticsId,
    actionReads: actionReads,
    channel: channel,
    persist: persist,
    interrupts: interrupts,
    subject: subject,
  );

  /// A [problem] whose bar is worded where it is drawn, for a caller with no
  /// `BuildContext`. Its row keeps the words it was raised in.
  void problemLocalized(
    String Function(AppLocalizations l10n) build, {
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
    String Function(AppLocalizations l10n)? actionLabelOf,
    VoidCallback? onAction,
    String? actionSemanticsId,
  }) => _report(
    build,
    about: about,
    failed: <String>{subject, ...alsoSubjects},
    name: name,
    names: names,
    nameOnBar: nameOnBar,
    details: details,
    location: location,
    open: open,
    actionLabelOf: actionLabelOf,
    onAction: onAction,
    actionSemanticsId: actionSemanticsId,
    channel: channel,
    subject: subject,
  );

  /// The bell's rows of this device, while the session this was taken in
  /// lasts; null outside one and once it has ended.
  LocalNotifications? get _bell =>
      _account != null && _container.read(signedInAccountProvider) == _account
      ? _container.read(localNotificationsProvider.notifier)
      : null;

  /// Takes back the message on [channel] about [subject], as its own
  /// action takes it: off the bar, or out of the queue, and its row off the
  /// bell with it. For an offer answered somewhere else than on its bar,
  /// and for a success that says nothing of its own. One about several
  /// things goes with the last. Like a message, it belongs to the session
  /// this was taken in, and reaches no other.
  void withdraw(ShellChannel channel, Object subject) =>
      withdrawAll(channel, <Object>{subject});

  /// [withdraw] of each of [subjects] at once.
  void withdrawAll(ShellChannel channel, Set<Object> subjects) {
    if (subjects.isEmpty) return;
    _bell?.withdrawReports(channel, subjects);
    _withdrawn.send((channel: channel, subjects: subjects, account: _account));
  }

  /// [withdraw] for every failure about [thing] the bell holds, whatever of
  /// it failed: a subject that is it, or has it among its parts, on any
  /// channel or on those of [on]. For a thing taken away, after which none of
  /// them can be done again, and for work that did all of them at once.
  void withdrawAllOf(String thing, {List<ShellChannel>? on}) {
    final channels = on ?? ShellChannel.values;
    final taken = _bell?.withdrawAllOf(thing, channels);
    taken?.forEach(
      (channel, subjects) => _withdrawn.send((
        channel: channel,
        subjects: subjects,
        account: _account,
      )),
    );
  }
}

/// A [ShellMessenger] for the account signed in now: one taken earlier
/// keeps the account it was taken for.
final shellMessengerProvider = Provider<ShellMessenger>(
  (ref) => ShellMessenger._(
    ref.container,
    ref.watch(shellMessagesProvider.notifier),
    ref.watch(_withdrawnProvider.notifier),
    ref.watch(signedInAccountProvider),
  ),
);

/// What is taken back, by its channel and subjects, by the session of
/// [account] (see [ShellMessage._account]).
typedef _Withdrawal = ({
  ShellChannel channel,
  Set<Object> subjects,
  String? account,
});

/// The last message taken back, until a host has heard it.
class _Withdrawn extends Notifier<_Withdrawal?> {
  @override
  _Withdrawal? build() => null;

  void send(_Withdrawal? withdrawal) => state = withdrawal;
}

final _withdrawnProvider = NotifierProvider<_Withdrawn, _Withdrawal?>(
  _Withdrawn.new,
);

/// Draws the messages raised through [ShellMessenger] as bars, one at a
/// time, each by the host of the session it belongs to: a
/// run replaces its own entry, on the bar or waiting, and never another
/// page's unread bar. Each is drawn clear of any [ShellMessageClearance]
/// in sight, unless it says it clears no bar, and follows the bars it
/// clears while it is up.
///
/// The bar is a [WaxMessageBar] each page under the host draws over
/// itself, as each page's Scaffold drew Material's snack bar: every
/// [WaxScaffold] through [WaxPageMessages], a page on a bare Scaffold
/// through a [ShellMessageArea] of its own. So whatever opens over a page
/// covers its bar, and the bar comes in the page's focus and reading
/// order. The host keeps the queue, the timing and the lift. The bar
/// moves where it is rather than being drawn again, so it keeps its time
/// and is not announced twice.
///
/// One host is mounted around every page and one around a session's, which
/// draws the messages of the account signed in as it came and no other.
/// The outer leaves the messages to the inner while one is mounted, and
/// drops what it held as one comes, so the messages of the pages outside a
/// session and of the session itself never cross to the other's pages.
/// Meanwhile a page under the outer host and not under the inner, a dialog's
/// opened on the navigator around the session, draws the inner's bar.
class ShellMessageHost extends ConsumerStatefulWidget {
  const ShellMessageHost({required this.child, super.key}) : _public = false;

  /// The host around every page, for the pages outside a session: it draws
  /// what is raised with nobody signed in, whichever page, dialog or sheet
  /// raised it, and, while an account is signed in with no session's host
  /// mounted (a page with no session around it), that account's.
  const ShellMessageHost.public({required this.child, super.key})
    : _public = true;

  final Widget child;

  final bool _public;

  @override
  ConsumerState<ShellMessageHost> createState() => _ShellMessageHostState();
}

/// A message on the bar, worded, and what its action does there.
class _Bar {
  _Bar(
    this.message, {
    required this.text,
    required this.time,
    this.label,
    this.onAction,
    this.actionWhenCut = false,
  });

  final ShellMessage message;
  final String text;

  /// How long it is up on its own once it is in, or null while it waits
  /// for its action. Told again as [actionWhenCut] draws one.
  Duration? time;
  final String? label;
  final VoidCallback? onAction;

  /// Whether its action is drawn only where its text is cut short.
  final bool actionWhenCut;

  /// Whether it is up for longer than others have to wait for: a message
  /// waiting behind it takes its place once it has been up that long.
  bool get outstays {
    final time = this.time;
    return time == null || time > _ShellMessageHostState._leastTimeOf(message);
  }

  /// Whether its action has run or been taken off: the bar is still up
  /// while it leaves, and takes no press then.
  var answered = false;
}

/// What of the window decides where a message rests.
typedef _Insets = ({
  EdgeInsets padding,
  EdgeInsets viewPadding,
  double keyboard,
});

_Insets _insetsOf(BuildContext context) => (
  padding: MediaQuery.paddingOf(context),
  viewPadding: MediaQuery.viewPaddingOf(context),
  keyboard: MediaQuery.viewInsetsOf(context).bottom,
);

/// How far above a page's foot a message rests: the keyboard, or the
/// bottom of the view's padding while the keyboard is shorter than it.
double _keptAbove(_Insets insets) =>
    math.max(insets.keyboard, insets.viewPadding.bottom);

/// [bar] where a floating snack bar rests in a Scaffold under [insets]:
/// along its foot, inside the padding at its sides, clear of [margin] and
/// of the panel [covered] of the page's end lies under, in [direction],
/// [lift] higher.
Widget _resting(
  Widget bar,
  _Insets insets,
  double lift, {
  required ShellMessageMargin? margin,
  required double covered,
  required TextDirection direction,
}) {
  final padding = insets.padding;
  final rtl = direction == TextDirection.rtl;
  return Positioned.directional(
    textDirection: direction,
    start: math.max(rtl ? padding.right : padding.left, margin?.start ?? 0),
    end: math.max(
      rtl ? padding.left : padding.right,
      math.max(margin?.end ?? 0, covered),
    ),
    bottom: _keptAbove(insets) + lift,
    child: bar,
  );
}

/// Around a page that keeps part of itself out of its messages' way: an
/// index lays its letter rail along its end over itself, and the review
/// queue keeps a decision's confirmation over the entry beside the list
/// rather than across both. The page's messages rest clear of that part
/// rather than over or under it, where the rail would be drawn over them
/// and take a screen reader's touch.
class ShellMessageMargin extends InheritedWidget {
  const ShellMessageMargin({
    this.start = 0,
    this.end = 0,
    required super.child,
    super.key,
  });

  /// The least room a message is drawn in.
  static const double least = 256;

  /// How far in from the page's start and end edges, in the ambient text
  /// direction, its messages keep.
  final double start;
  final double end;

  @override
  bool updateShouldNotify(ShellMessageMargin oldWidget) =>
      start != oldWidget.start || end != oldWidget.end;
}

/// [page] as a page the shell's messages are drawn on.
Widget _presentPage(Widget page) => ShellMessageArea(child: page);

/// [button], a page's floating button, as one every message rests above.
Widget _clearButton(Widget button) => ShellMessageClearance._floating(button);

/// A bar as pages draw it: what it draws, which their copies fly between
/// pages as, the bar itself, and how far they lift it.
typedef _Drawn = ({_Bar? message, Widget? bar, double lift});

/// The bar the pages draw, and, while a session's host is mounted under
/// this one, the session's, for a dialog opened over the session.
class _Shown extends InheritedWidget {
  const _Shown({required this.own, this.session, required super.child});

  final _Drawn own;
  final _Drawn? session;

  @override
  bool updateShouldNotify(_Shown oldWidget) =>
      own != oldWidget.own || session != oldWidget.session;
}

class _ShellMessageHostState extends ConsumerState<ShellMessageHost>
    with SingleTickerProviderStateMixin {
  /// Messages waiting for the bar, oldest first.
  final _waiting = <ShellMessage>[];

  /// The message on the bar, while one is.
  ShellMessage? _showing;

  /// Whether the next message takes that bar's place before its time is out
  /// (see [_Bar.outstays]).
  bool get _showingOutstays => _bar?.outstays ?? false;

  /// Running until that bar has been up for as long as others wait for it.
  _Countdown? _held;
  bool _yieldPending = false;

  /// The message of work under way that has the next turn, once.
  ShellMessage? _pressed;

  /// Whether that, or the bar saying work was under way, was just taken back:
  /// what came of the work, the next message raised, has its turn.
  bool _ended = false;

  /// Whether a message waits its turn: not one that says work is under way,
  /// which is for a bar nothing else wants.
  bool get _wanted => _waiting.any((message) => !message.underWay);

  /// Running from when a bar that times out is up until its time is out,
  /// which takes it off.
  _Countdown? _airing;

  /// Whether every page in sight that draws the bar is covered by what
  /// opened over it, a sheet, a menu or a dialog: its time stands still
  /// meanwhile, as nobody can read it or take its action.
  var _covered = false;

  /// The copies of the bar the pointer is over or focus is inside.
  final _attended = <_AttendedState>{};

  /// Whether somebody points at the bar on screen or works in it, which
  /// holds its time.
  bool get _attending =>
      _bar != null && _attended.any((copy) => copy.widget.bar == _bar);

  /// Whether the bar's time stands still.
  bool get _still => _covered || _attending;

  /// Running while [_covered]; how long each message has waited covered,
  /// and how far into the cover one raised under it arrived.
  Stopwatch? _cover;
  final _coveredFor = Expando<Duration>();
  final _coveredOnArrival = Expando<Duration>();

  /// Whether the bar on screen is on its way off, answered or yielding.
  bool _leaving = false;

  /// Whether the bar on screen was taken off it here, the next one still
  /// to be drawn.
  bool _cut = false;

  /// The bar drawn, from its entrance to the end of its exit.
  _Bar? _bar;

  /// [_bar] as the pages draw it.
  Widget? _drawn;

  /// Its entrance and exit.
  late final AnimationController _motion;

  /// Completes as the bar drawn goes.
  Completer<void>? _gone;

  /// The pages messages are drawn on and the bars they are drawn clear of,
  /// each while it is in the tree.
  final _declared = <_DeclaredState>{};

  /// The bar's flights between pages while each is in the air, oldest
  /// first, and the pages a flight has just set out for whose shuttle is
  /// still to be built.
  final _airborne = <_ShuttleState>[];
  final _announced = <_ShellMessageAreaState>{};

  /// How far the bar on screen is lifted, clear of what it clears.
  double _lift = 0;

  /// For a message that declines the bars of the screen it is raised from
  /// ([ShellMessage.clearsBar] false), those bars, in sight as it came.
  final _raisedOver = Expando<Set<_ShellMessageClearanceState>>();

  /// A lift measured once and waiting for the next frame to agree, so a
  /// bar on its way out and its successor on the way in move nothing.
  double? _settling;

  /// Whether a measure waits on the frame being drawn.
  var _watching = false;

  /// How long a bar is up at least, and a problem's.
  static const _barTime = Duration(seconds: 4);
  static const _problemTime = Duration(seconds: 8);

  /// The longest a bar is up for its length alone, and the length the least
  /// time is enough to read. A second more reads [_charactersASecond].
  static const _longestTime = Duration(seconds: 20);
  static const _shortText = 60;
  static const _charactersASecond = 15;

  /// How long [message] is up before another takes its place.
  static Duration _leastTimeOf(ShellMessage message) =>
      message.problem ? _problemTime : _barTime;

  /// How much of a problem a bar draws. Its row has the rest.
  static const _problemLines = 6;

  /// An offer's time where a screen reader cannot be told apart, and before
  /// another takes its place where one is on: Material's longest for a bar
  /// with an action, so a reader can reach it.
  static const _offerTime = Duration(seconds: 10);

  /// Material's own, for a floating bar's entrance and exit.
  static const _motionTime = Duration(milliseconds: 250);

  /// The host this one is mounted under, if any.
  _ShellMessageHostState? _outer;

  /// The hosts mounted under this one, which draw the messages meanwhile.
  final _inner = <_ShellMessageHostState>{};

  /// For a session's host, the account whose session it is.
  String? _account;

  /// The host drawing the messages now: the innermost one mounted under
  /// this one, else this.
  _ShellMessageHostState get _drawer =>
      _inner.isEmpty ? this : _inner.first._drawer;

  /// The pages and bars that count for the messages this host draws: its
  /// own, and the dialogs' opened over its session on the navigators
  /// around it.
  Iterable<_DeclaredState> get _counted sync* {
    yield* _declared;
    for (var outer = _outer; outer != null; outer = outer._outer) {
      if (outer._drawer != this) break;
      yield* outer._declared.where(
        (page) => page is _ShellMessageAreaState && page._overSession,
      );
    }
  }

  @override
  void initState() {
    super.initState();
    _motion = AnimationController(duration: _motionTime, vsync: this)
      ..addStatusListener(_moved);
    if (!widget._public) _account = ref.read(signedInAccountProvider);
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final outer = context.findAncestorStateOfType<_ShellMessageHostState>();
    if (outer != _outer) {
      _outer?._innerLeft(this);
      _outer = outer?.._innerCame(this);
    }
  }

  @override
  void deactivate() {
    _outer?._innerLeft(this);
    super.deactivate();
  }

  @override
  void activate() {
    super.activate();
    _outer?._innerCame(this);
  }

  @override
  void dispose() {
    _held?.cancel();
    _airing?.cancel();
    _motion.dispose();
    super.dispose();
  }

  /// A host mounted under this one, a session's: what this one held was
  /// raised on the pages the session leaves behind, and goes with them,
  /// once the frame that brought the session in is drawn.
  void _innerCame(_ShellMessageHostState inner) {
    if (!_inner.add(inner)) return;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted || _inner.isEmpty) return;
      _waiting.clear();
      _remove();
      setState(() {});
    });
  }

  /// A host under this one went, in a build: this one draws its own again
  /// once the frame is.
  void _innerLeft(_ShellMessageHostState inner) {
    if (!_inner.remove(inner)) return;
    WidgetsBinding.instance
      ..addPostFrameCallback((_) {
        if (mounted) setState(() {});
      })
      ..scheduleFrame();
  }

  /// What the bar draws changed: the hosts around this one that leave their
  /// messages to it draw it on their pages too.
  void _shownChanged() {
    for (var outer = _outer; outer != null; outer = outer._outer) {
      if (outer.mounted && outer._drawer == this) outer.setState(() {});
    }
  }

  /// Whether what the session of [account] raised or took back is this
  /// host's: a session's host hears its own account's; the public host
  /// what came with nobody signed in, and the account's signed in now
  /// while no session's host is mounted.
  bool _owns(String? account) => widget._public
      ? account == null || account == ref.read(signedInAccountProvider)
      : account == _account;

  @override
  Widget build(BuildContext context) {
    ref.listen(shellMessagesProvider, (_, next) {
      // A session's host under this one draws it.
      if (next == null || _inner.isNotEmpty) return;
      // Delivered, so the action closure is not held for the session.
      ref.read(shellMessagesProvider.notifier)._clear();
      // Another session's word, its answer come after that session ended.
      if (!_owns(next._account)) return;
      _heard(next);
    });
    ref.listen(_withdrawnProvider, (_, taken) {
      if (taken == null || _inner.isNotEmpty) return;
      ref.read(_withdrawnProvider.notifier).send(null);
      if (!_owns(taken.account)) return;
      bool about(ShellMessage message) {
        final open = message._unsettled;
        if (message.channel != taken.channel ||
            !open.any(taken.subjects.contains)) {
          return false;
        }
        open.removeAll(taken.subjects);
        return open.isEmpty;
      }

      _waiting.removeWhere((message) {
        if (!about(message)) return false;
        if (message == _pressed) _ended = true;
        return true;
      });
      final bar = _bar;
      if (bar == null || !about(bar.message)) return;
      bar.answered = true;
      // Off the way an answered one goes.
      if (bar.message == _showing && !_cut && !_leaving) {
        _leaving = true;
        if (bar.message.underWay) _ended = true;
        _hide();
      }
    });
    final drawer = _drawer;
    return WaxPageMessages(
      present: _presentPage,
      clear: _clearButton,
      child: _Shown(
        own: (message: _bar, bar: _drawn, lift: _lift),
        session: drawer == this
            ? null
            : (message: drawer._bar, bar: drawer._drawn, lift: drawer._lift),
        child: widget.child,
      ),
    );
  }

  /// Takes [next] into the queue, or onto the bar.
  void _heard(ShellMessage next) {
    if (next.underWay) {
      final said = [
        ..._waiting,
        if (!_cut && !_leaving) ?_showing,
      ].where((m) => m.underWay && m.channel == next.channel).firstOrNull;
      if (said != null) {
        said._unsettled.addAll(next._unsettled);
        return;
      }
      // The answer to the press that took the last bar off, before what
      // waited behind that one. A bar still up keeps its time.
      if (_showing == null || _cut || _leaving) {
        _pressed = next;
        _waiting.insert(0, next);
        if (_showing == null) _showNext();
        return;
      }
    }
    if (_cover case final cover?) _coveredOnArrival[next] = cover.elapsed;
    if (!next.clearsBar) {
      _raisedOver[next] = {
        for (final bar in _counted.whereType<_ShellMessageClearanceState>())
          if (bar._declares) bar,
      };
    }
    final run = next.run;
    if (run != null) {
      final at = _waiting.indexWhere((m) => m.run == run);
      // An interruption takes the bar now rather than the waiting one's
      // place in the queue.
      if (at >= 0 && next.interrupts) {
        _waiting.removeAt(at);
      } else if (at >= 0) {
        _waiting[at] = next;
        return;
      }
      if (!_cut && _showing?.run == run) {
        _waiting.insert(0, next);
        _cutShowing();
        return;
      }
    }
    if (next.interrupts) {
      _waiting.insert(0, next);
      final showing = _showing;
      if (showing == null) {
        _showNext();
        return;
      }
      // Back after it for its whole time rather than what it had left:
      // it is drawn afresh, and a remainder can be too short to read.
      if (!_cut && !_leaving && (showing.underWay || !_hadItsTime)) {
        _waiting.insert(1, showing);
      }
      _cutShowing();
      return;
    }
    if (_ended && _showing != null) {
      _ended = false;
      _waiting.insert(0, next);
      return;
    }
    _waiting.add(next);
    if (_showing == null) {
      _showNext();
    } else if (_showingOutstays && !_cut) {
      _yieldPending = true;
      _yieldIfDue();
    }
  }

  /// Gives the bar on screen to the message waiting behind it, once the
  /// bar has been up for its least time and nobody points at it or works
  /// in it. A queue emptied meanwhile (taken back, or gone stale under a
  /// cover) leaves the bar its own time.
  void _yieldIfDue() {
    if (!_yieldPending || !_wanted) return;
    if (!_showingOutstays || _cut || _leaving) return;
    if ((_held?.isActive ?? false) || _attending) return;
    if (_showing case final showing? when showing.underWay) {
      _waiting.add(showing);
    }
    _leaving = true;
    _hide();
  }

  /// Whether [message] is lifted clear of [bar]: not of a page's floating
  /// button, which places every message above itself as it is laid out
  /// (see [_AboveFloating]), nor of a bar the message declined as it came.
  bool _lifts(ShellMessage message, _ShellMessageClearanceState bar) =>
      !bar.widget._floating && !(_raisedOver[message]?.contains(bar) ?? false);

  /// Whether something [message] clears is declared.
  bool _clears(ShellMessage message) => _counted
      .whereType<_ShellMessageClearanceState>()
      .any((bar) => _lifts(message, bar));

  /// How far to lift [message] to clear what is declared now: above the
  /// highest in sight; where it is while a bar is still to be drawn, a
  /// screen between one and the next; else not at all.
  double _clearance(ShellMessage message) {
    var most = 0.0;
    var measured = false;
    var coming = false;
    for (final bar in _counted.whereType<_ShellMessageClearanceState>()) {
      if (!bar._declares || !_lifts(message, bar)) continue;
      final rise = bar._rise();
      if (rise == null) {
        coming = true;
      } else {
        measured = true;
        most = math.max(most, rise);
      }
    }
    if (measured) return most;
    return coming ? _lift : 0;
  }

  void _place(double lift) {
    _settling = null;
    if (lift == _lift) return;
    setState(() => _lift = lift);
    _shownChanged();
  }

  /// A page or a bar was declared, withdrawn, or came into or out of
  /// sight.
  void _declarationsChanged() {
    final drawer = _drawer;
    if (drawer != this) return drawer._declarationsChanged();
    if (_showing != null) _watch();
  }

  /// The one flight that draws the bar while any is in the air: of those
  /// whose page is still there, the outermost navigator's, drawn above the
  /// pages of those inside it, and the oldest of equals. Two navigators can
  /// fly at once (a door from over the player pops it and moves inside the
  /// shell), and a move can cut another short or take its page away.
  _ShuttleState? get _carrier {
    _ShuttleState? carrier;
    for (final shuttle in _airborne) {
      if (!shuttle._canCarry || !shuttle._inSight) continue;
      if (carrier == null || shuttle._depth < carrier._depth) {
        carrier = shuttle;
      }
    }
    return carrier;
  }

  /// Whether the pages' copies stand aside for a flight: one carries the
  /// bar, or one is about to. A page a flight landed on waits for the
  /// rest, so no page shows its copy beside the bar in flight.
  bool get _flying => _announced.isNotEmpty || _carrier != null;

  /// A flight is setting out for [page]: told before the frame that first
  /// draws it, so every copy stands aside in that frame.
  void _flightTo(_ShellMessageAreaState page) {
    if (_airborne.any((shuttle) => shuttle._bound == page)) return;
    if (!_announced.add(page)) return;
    _flightsChanged();
    // One already in the air was turned towards it instead.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (_announced.remove(page)) _flightsChanged();
    });
  }

  void _took(_ShuttleState shuttle) {
    _airborne.add(shuttle);
    _announced.remove(shuttle._bound);
  }

  void _landed(_ShuttleState shuttle) {
    if (_airborne.remove(shuttle)) _flightsChanged();
  }

  /// Has every flight and copy look again at which draws the bar: at once,
  /// or after a build that changed it, which may not mark another widget.
  void _flightsChanged() {
    if (!mounted) return;
    final binding = WidgetsBinding.instance;
    if (binding.schedulerPhase == SchedulerPhase.persistentCallbacks) {
      binding
        ..addPostFrameCallback((_) => _flightsChanged())
        ..scheduleFrame();
      return;
    }
    for (final shuttle in _airborne) {
      shuttle._refresh();
    }
    for (final area in _counted.whereType<_ShellMessageAreaState>()) {
      area._copy?._refresh();
    }
  }

  /// Measures again once the frame being drawn is laid out, and after each
  /// frame while there is a bar to follow: one can move or change height
  /// without saying so.
  void _watch() {
    if (_watching) return;
    _watching = true;
    WidgetsBinding.instance.addPostFrameCallback((_) => _follow());
  }

  void _follow() {
    _watching = false;
    _checkCover();
    final showing = _showing;
    if (!mounted || showing == null || _cut) {
      _settling = null;
      return;
    }
    final want = _clearance(showing);
    if (want == _lift) {
      _settling = null;
    } else if (want == _settling) {
      _place(want);
    } else {
      _settling = want;
      // The frame that confirms it, which nothing else may ask for.
      WidgetsBinding.instance.scheduleFrame();
    }
    if (_clears(showing) || _lift > 0 || _settling != null) _watch();
  }

  /// Pauses the bar's time while every page in sight that draws it is
  /// covered, and resumes it, with what it had left, once one is not.
  void _checkCover() {
    if (!mounted) return;
    final drawing = _counted.whereType<_ShellMessageAreaState>().where(
      (area) => area._draws && area._inSight,
    );
    final covered =
        _showing != null &&
        drawing.isNotEmpty &&
        !drawing.any((area) => area._inFront);
    if (covered == _covered) return;
    _covered = covered;
    _runClocks();
    if (covered) {
      _cover = messageStopwatch()..start();
    } else {
      _uncovered();
    }
  }

  /// Runs the bar's time, with what it had left, or stands it still.
  void _runClocks() {
    final still = _still;
    for (final countdown in [_held, _airing]) {
      still ? countdown?.pause() : countdown?.resume();
    }
  }

  /// A copy of the bar is pointed at or worked in, or no longer is.
  void _attend(_AttendedState copy, {required bool attended}) {
    final was = _attending;
    attended ? _attended.add(copy) : _attended.remove(copy);
    if (!mounted || _attending == was) return;
    _runClocks();
    // Let go, it may give way to a message waiting behind it. Once this
    // has returned, as a copy also lets go while it leaves the tree.
    if (!_attending) {
      scheduleMicrotask(() {
        if (mounted) _yieldIfDue();
      });
    }
  }

  /// A message with no action that waited covered for longer than its own
  /// time goes unread rather than late; one with an action waits on.
  void _uncovered() {
    final span = _cover?.elapsed ?? Duration.zero;
    _cover = null;
    bool stale(ShellMessage message) {
      final covered =
          (_coveredFor[message] ?? Duration.zero) +
          span -
          (_coveredOnArrival[message] ?? Duration.zero);
      _coveredFor[message] = covered;
      _coveredOnArrival[message] = null;
      final acts =
          message.onAction != null &&
          message.actionLabelIn(context.l10n) != null;
      return !acts && !message.underWay && covered > _readingTimeOf(message);
    }

    _waiting.removeWhere(stale);
    final showing = _showing;
    if (showing != null && !_cut && !_leaving && stale(showing)) {
      _cutShowing();
    }
  }

  /// Whether the bar on screen has had its time, or is on its way off.
  bool get _hadItsTime =>
      _leaving ||
      (_showingOutstays
          ? !(_held?.isActive ?? false)
          : !(_airing?.isActive ?? true));

  /// Takes the bar on screen off at once; its going draws the next.
  void _cutShowing() {
    _cut = true;
    _remove();
  }

  void _showNext() {
    _held?.cancel();
    _airing?.cancel();
    _airing = null;
    _showing = null;
    _leaving = false;
    _cut = false;
    _ended = false;
    if (_waiting.isEmpty) {
      _place(0);
      return;
    }
    final at = _waiting.first == _pressed
        ? 0
        : math.max(0, _waiting.indexWhere((message) => !message.underWay));
    _pressed = null;
    final next = _waiting.removeAt(at);
    final own = next.actionLabelIn(context.l10n);
    final action = own == null ? next.onDetails : next.onAction;
    final label = own ?? context.l10n.shellBarDetails;
    // The text a bar cuts short is known once it is laid out.
    final whenCut = own == null && action != null && next.details.isEmpty;
    // Above the screen's bottom bar as measured now, and after it while it
    // is up (see _follow).
    _place(_clearance(next));
    late final _Bar bar;
    bar = _Bar(
      next,
      text: next.resolve(context.l10n),
      time: _timeOf(next, acts: action != null && !whenCut),
      label: label,
      actionWhenCut: whenCut,
      onAction: action == null
          ? null
          : () {
              if (bar.answered) return;
              bar.answered = true;
              _leaving = true;
              action();
              _hide();
            },
    );
    final gone = _present(bar);
    _showing = next;
    // Whatever already waits takes its place once it has had its time.
    _yieldPending = _wanted;
    final least = _leastTimeOf(next);
    final reached = action != null && WaxScreenReader.of(context);
    _held = _Countdown(reached && least < _offerTime ? _offerTime : least, () {
      if (mounted) _yieldIfDue();
    }, paused: _still);
    _checkCover();
    // Again once the frame that draws it is laid out.
    _watch();
    unawaited(
      gone.then((_) {
        if (mounted) _showNext();
      }),
    );
  }

  /// How long [message], with an action or not as [acts] says, is up on
  /// its own: null while it waits for its action. The one place a
  /// message's time is decided.
  Duration? _timeOf(ShellMessage message, {required bool acts}) {
    if (message.underWay) return null;
    final reading = _readingTimeOf(message);
    if (!acts) return reading;
    // An offer made to wait waits, and one read aloud needs the time to
    // reach its button.
    if (message.persist || WaxScreenReader.of(context)) return null;
    // Where a reader cannot be told apart, every offer has a reader's
    // time to reach its button, and still leaves.
    return WaxScreenReader.heldForAutomation && reading < _offerTime
        ? _offerTime
        : reading;
  }

  /// The time it takes to read [message], within the least and the longest.
  Duration _readingTimeOf(ShellMessage message) {
    final over = message.resolve(context.l10n).length - _shortText;
    final seconds = (_barTime.inSeconds + over ~/ _charactersASecond).clamp(
      _leastTimeOf(message).inSeconds,
      _longestTime.inSeconds,
    );
    return Duration(seconds: seconds);
  }

  /// Draws [bar], on its way in, and answers once it has gone.
  Future<void> _present(_Bar bar) {
    final gone = _gone = Completer<void>();
    setState(() {
      _bar = bar;
      // One bar for every page that draws it, each its own element.
      final problem = bar.message.problem;
      final closed = bar.message.onClosed;
      _drawn = _Attended(
        host: this,
        bar: bar,
        child: WaxMessageBar(
          message: bar.text,
          maxLines: problem ? _problemLines : null,
          actionLabel: bar.onAction == null ? null : bar.label,
          onAction: bar.onAction,
          actionSemanticsId: bar.message.actionSemanticsId,
          onCut: bar.actionWhenCut
              ? () => bar.time = _timeOf(bar.message, acts: true)
              : null,
          onClose: problem || bar.time == null
              ? () {
                  closed?.call();
                  _hide();
                }
              : null,
          onDismiss: () {
            closed?.call();
            _remove();
          },
          animation: _motion,
        ),
      );
    });
    _shownChanged();
    unawaited(_motion.forward(from: 0));
    return gone.future;
  }

  void _moved(AnimationStatus status) {
    switch (status) {
      case AnimationStatus.completed:
        // Its time starts once it is up, and a bar that waits for its
        // action has none.
        final bar = _bar;
        final time = bar?.time;
        if (bar != null && time != null) {
          _airing ??= _Countdown(time, () {
            if (_bar == bar) _hide();
          }, paused: _still);
        }
      case AnimationStatus.dismissed:
        _drop();
      case AnimationStatus.forward || AnimationStatus.reverse:
        break;
    }
  }

  /// Takes the bar on screen off the way it came, or at once under a
  /// screen reader.
  void _hide() {
    if (_bar == null || _motion.status.isDismissed) return;
    if (_motion.status == AnimationStatus.reverse) return;
    if (WaxScreenReader.of(context)) {
      _motion.value = 0;
    } else {
      unawaited(_motion.reverse());
    }
  }

  /// Takes the bar on screen off at once: swiped away, dismissed by a
  /// screen reader, or cut for the next.
  void _remove() {
    if (_bar == null) return;
    if (_motion.status.isDismissed) {
      _drop();
    } else {
      _motion.value = 0;
    }
  }

  void _drop() {
    if (_bar == null) return;
    final gone = _gone;
    _gone = null;
    setState(() {
      _bar = null;
      _drawn = null;
    });
    _shownChanged();
    gone?.complete();
  }
}

/// A copy of a bar, whose time stands still while it is attended to: it
/// tells its host while the pointer is over the bar or focus is inside
/// it, so the bar stays for somebody reading it or reaching for its
/// action.
class _Attended extends StatefulWidget {
  const _Attended({required this.host, required this.bar, required this.child});

  final _ShellMessageHostState host;
  final _Bar bar;
  final Widget child;

  @override
  State<_Attended> createState() => _AttendedState();
}

class _AttendedState extends State<_Attended> {
  var _pointed = false;
  var _focused = false;

  void _tell({bool? pointed, bool? focused}) {
    _pointed = pointed ?? _pointed;
    _focused = focused ?? _focused;
    widget.host._attend(this, attended: _pointed || _focused);
  }

  // Its region says nothing as it leaves the tree.
  @override
  void dispose() {
    widget.host._attend(this, attended: false);
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => MouseRegion(
    // Over the bar itself, not the inset around it, which a press goes
    // through.
    hitTestBehavior: HitTestBehavior.deferToChild,
    onEnter: (_) => _tell(pointed: true),
    onExit: (_) => _tell(pointed: false),
    child: Focus(
      canRequestFocus: false,
      skipTraversal: true,
      includeSemantics: false,
      onFocusChange: (focused) => _tell(focused: focused),
      child: widget.child,
    ),
  );
}

/// A stopwatch for a message's time: the monotonic one, so a change of
/// the system's clock neither stretches nor ends it, or one on the
/// zone's clock where a test runs fake time.
@visibleForTesting
Stopwatch messageStopwatch() =>
    identical(clock, const Clock()) ? Stopwatch() : clock.stopwatch();

/// The animation a hero flight's [shuttle] flies under: that of Flutter's
/// hero overlay, the builder whose child is the shuttle itself, else
/// [route]'s.
@visibleForTesting
Animation<double> flightAnimation(
  BuildContext context,
  Widget shuttle,
  Animation<double> route,
) => switch (context.findAncestorWidgetOfExactType<AnimatedBuilder>()) {
  AnimatedBuilder(:final Animation<double> animation, :final child)
      when identical(child, shuttle) =>
    animation,
  _ => route,
};

/// A message's time on the bar, which stands still while it is paused.
///
/// Read from a clock, not counted in timer ticks: a browser runs a
/// background tab's timers about once a second, which would stretch a
/// count of short ticks tenfold.
class _Countdown {
  _Countdown(this._left, this._done, {bool paused = false}) {
    if (!paused) resume();
  }

  Duration _left;
  final VoidCallback _done;

  /// Running while its time does.
  Stopwatch? _running;
  Timer? _timer;
  var _over = false;

  /// Whether its time is still to run out, paused or not.
  bool get isActive => !_over;

  void pause() {
    final running = _running;
    if (running == null) return;
    _left -= running.elapsed;
    _running = null;
    _timer?.cancel();
    _timer = null;
  }

  void resume() {
    if (_over || _running != null) return;
    _running = messageStopwatch()..start();
    _timer = Timer(_left, _check);
  }

  void _check() {
    final left = _left - _running!.elapsed;
    if (left > Duration.zero) {
      _timer = Timer(left, _check);
      return;
    }
    cancel();
    _done();
  }

  void cancel() {
    _over = true;
    _running = null;
    _timer?.cancel();
    _timer = null;
  }
}

/// What tells the host above it how messages are drawn, known to it while
/// in the tree.
abstract class _DeclaredState<T extends StatefulWidget> extends State<T> {
  _ShellMessageHostState? _host;

  /// Off on a hidden tab and under a page that covers this one.
  var _inSight = true;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _inSight = TickerMode.valuesOf(context).enabled;
    final host = context.findAncestorStateOfType<_ShellMessageHostState>();
    if (host != _host) {
      _host?._declared.remove(this);
      _host = host?.._declared.add(this);
    }
    _host?._declarationsChanged();
  }

  // Withdrawn while out of the tree, so no message is measured against
  // what is on its way out of it.
  @override
  void deactivate() {
    _host
      ?.._declared.remove(this)
      .._declarationsChanged();
    super.deactivate();
  }

  @override
  void activate() {
    super.activate();
    _host
      ?.._declared.add(this)
      .._declarationsChanged();
  }
}

/// A page the shell's messages are drawn on. While one is up its bar is
/// drawn over [child] as a floating snack bar was drawn in the page's
/// Scaffold: along its foot, above the keyboard or else inside the view's
/// padding, inside the padding at its sides, in the page's theme, and
/// under whatever opens over the page. Every [WaxScaffold] under the host
/// is one; a page on a bare Scaffold declares its own. Of nested areas
/// only the outermost draws.
class ShellMessageArea extends StatefulWidget {
  const ShellMessageArea({required this.child, super.key});

  final Widget child;

  @override
  State<ShellMessageArea> createState() => _ShellMessageAreaState();
}

class _ShellMessageAreaState extends _DeclaredState<ShellMessageArea> {
  /// Whether this area draws the bar: no area around it does.
  var _draws = true;

  late _Insets _insets;

  /// The route this page is on, and the routes of the pages its navigator
  /// is nested in.
  ModalRoute<Object?>? _route;
  _Nest? _nest;

  /// Whether a flight has come to this page's copy since the page last
  /// went out of sight.
  var _flownTo = false;

  /// Bumped to draw this page's copy afresh.
  var _drawing = 0;

  /// This page's copy as its hero shows it, while it does.
  _CopyState? _copy;

  /// Whether this page drew a copy when last built.
  var _drawsCopy = false;

  /// The flights on their way to this page's copy.
  final _inbound = <_ShuttleState>{};

  /// This page's floating buttons, and where its copy is placed above
  /// them.
  final _floating = <_ShellMessageClearanceState>{};
  final _placers = <_AboveFloatingBox>{};

  /// Whether this page is a dialog's opened over a session, on the navigator
  /// around it, its host having left the messages to the session's: an
  /// imperative route, which goes with the page under it, rather than a
  /// page of the route table, such as a sign-in screen coming as the
  /// session goes.
  bool get _overSession {
    final host = _host;
    return host != null &&
        host._drawer != host &&
        _route != null &&
        _route!.settings is! Page<Object?>;
  }

  /// The host that draws this page's messages.
  _ShellMessageHostState? get _drawnBy => _overSession ? _host!._drawer : _host;

  /// Whether this page is the one in front: in sight, and its route and
  /// the routes around it current.
  bool get _inFront =>
      _inSight && (_route?.isCurrent ?? true) && (_nest?.current ?? true);

  /// Whether this page is in front and no route it is on or in is moving,
  /// so no flight can be on its way to it.
  bool get _atRest =>
      _inFront &&
      <ModalRoute<Object?>>[?_route, ...?_nest?.routes].every(
        (route) =>
            !(route.animation?.isAnimating ?? false) &&
            !(route.secondaryAnimation?.isAnimating ?? false),
      );

  /// Whether this page's copy is one a flight off it left hidden, with no
  /// flight coming back to it.
  bool get _stale =>
      _drawsCopy &&
      _inbound.isEmpty &&
      !_flownTo &&
      (_copy?._heroHides ?? false);

  /// Whether this page was in front when its dependencies last changed.
  var _wasInFront = false;

  @override
  void didChangeDependencies() {
    final wasInSight = _inSight;
    _insets = _insetsOf(context);
    _draws = context.findAncestorStateOfType<_ShellMessageAreaState>() == null;
    _route = ModalRoute.of(context);
    _nest = context.dependOnInheritedWidgetOfExactType<_Nest>();
    super.didChangeDependencies();
    if (wasInSight && !_inSight) _flownTo = false;
    final cameToFront = _inFront && !_wasInFront;
    _wasInFront = _inFront;
    // Shown again, or uncovered: a tab shown under a dialog comes to the
    // front only as the dialog closes.
    if (cameToFront || !wasInSight && _inSight) {
      // Nothing moving: drawn in the frame that shows it. Otherwise once
      // that frame's flights have started.
      if (_atRest && _stale) {
        _drawing++;
      } else {
        WidgetsBinding.instance.addPostFrameCallback((_) => _showCopy());
      }
    }
  }

  /// A flight off this page leaves its copy hidden until a flight comes
  /// back to it, which a page uncovered while another tab showed, or
  /// shown again under a cover, never brings: drawn afresh, if this page
  /// is the one in front.
  void _showCopy() {
    if (mounted && _inFront && _stale) setState(() => _drawing++);
  }

  /// Where a flight to this page's copy goes, as Material's own: noted,
  /// so the copy is left to it, and told to the host, which has every
  /// page's copy stand aside from the frame the flight is first drawn.
  RectTween _flight(Rect? begin, Rect? end) {
    _flownTo = true;
    _drawnBy?._flightTo(this);
    return MaterialRectArcTween(begin: begin, end: end);
  }

  /// A floating button on this page was laid out, came or went.
  void _floatingMoved() {
    for (final placer in _placers) {
      placer.markNeedsPaint();
    }
  }

  /// This page's box, once laid out.
  RenderBox? get _box {
    final box = context.findRenderObject();
    return box is RenderBox && box.attached && box.hasSize ? box : null;
  }

  @override
  Widget build(BuildContext context) {
    final shown = context.dependOnInheritedWidgetOfExactType<_Shown>();
    final drawn = _overSession ? shown?.session : shown?.own;
    final message = drawn?.message;
    final bar = _draws ? drawn?.bar : null;
    _drawsCopy = bar != null && message != null;
    return Stack(
      fit: StackFit.passthrough,
      children: <Widget>[
        widget.child,
        if (bar != null && message != null)
          _resting(
            _AboveFloating(
              page: this,
              direction: Directionality.of(context),
              // A hero, as Material's snack bar was: between two pages it
              // flies as one copy above both rather than fading out with
              // one and in with the other.
              child: KeyedSubtree(
                key: ValueKey(_drawing),
                child: Hero(
                  key: ObjectKey(message),
                  tag: message,
                  transitionOnUserGestures: true,
                  createRectTween: _flight,
                  flightShuttleBuilder: _inFlight,
                  child: _Copy(child: bar),
                ),
              ),
            ),
            _insets,
            drawn!.lift,
            margin: context
                .dependOnInheritedWidgetOfExactType<ShellMessageMargin>(),
            covered: WaxPanelCover.of(context),
            direction: Directionality.of(context),
          ),
      ],
    );
  }
}

/// The bar in flight between two pages, in the colours of the page it is
/// flying to.
Widget _inFlight(
  BuildContext flight,
  Animation<double> animation,
  HeroFlightDirection direction,
  BuildContext from,
  BuildContext to,
) => _Shuttle(
  page: to.findAncestorStateOfType<_ShellMessageAreaState>(),
  from: from.findAncestorStateOfType<_ShellMessageAreaState>(),
  animation: animation,
  direction: direction,
  child: InheritedTheme.captureAll(
    to,
    ((to.widget as Hero).child as _Copy).child,
  ),
);

/// The bar in flight from [from]'s copy to [page]'s, which draws it while
/// its host has it carry the bar (see [_ShellMessageHostState._carrier]).
class _Shuttle extends StatefulWidget {
  const _Shuttle({
    required this.page,
    required this.from,
    required this.animation,
    required this.direction,
    required this.child,
  });

  final _ShellMessageAreaState? page;
  final _ShellMessageAreaState? from;

  /// The flight's route animation, as it was started.
  final Animation<double> animation;
  final HeroFlightDirection direction;
  final Widget child;

  @override
  State<_Shuttle> createState() => _ShuttleState();
}

class _ShuttleState extends State<_Shuttle> {
  _ShellMessageHostState? _host;

  /// The flight's own animation, which a turn of the flight towards another
  /// page carries on, and its navigator.
  Animation<double>? _flying;
  NavigatorState? _navigator;

  /// How many navigators deep the flight is: a flight of a navigator
  /// around another is drawn above its pages.
  var _depth = 0;

  /// Whether the flight has not yet landed.
  var _inAir = true;

  /// The page it is flying to as last looked, which knows it is coming, and
  /// whether that page was still there.
  _ShellMessageAreaState? _bound;
  var _canCarry = true;
  var _awaitingFinger = false;

  /// The page the flight lands on: the one it set out from once it turned
  /// back, as a push a pop reversed.
  _ShellMessageAreaState? get _target {
    final status = widget.animation.status;
    final back = switch (widget.direction) {
      HeroFlightDirection.push => status == AnimationStatus.reverse,
      HeroFlightDirection.pop => status == AnimationStatus.forward,
    };
    return back ? widget.from : widget.page;
  }

  /// Whether the flight is where it can be seen: a hidden tab's flights
  /// stand still, out of sight.
  bool get _inSight {
    var shown = true;
    context.visitAncestorElements((element) {
      if (element.widget case TickerMode(enabled: false)) shown = false;
      return shown;
    });
    return shown;
  }

  @override
  void initState() {
    super.initState();
    _host = widget.page?._drawnBy ?? widget.from?._drawnBy;
    _navigator = Navigator.maybeOf(context);
    for (NavigatorState? at = _navigator; at != null; _depth++) {
      at = at.context.findAncestorStateOfType<NavigatorState>();
    }
    final flying = _flying = flightAnimation(context, widget, widget.animation);
    flying
      ..addListener(_moved)
      ..addStatusListener(_statusChanged);
    _aim();
    _host?._took(this);
  }

  @override
  void didUpdateWidget(_Shuttle oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (_aim()) _host?._announced.remove(_bound);
  }

  /// Tells the page it is flying to that it is coming, and any it no longer
  /// is that it is not; whether that changed.
  bool _aim() {
    final target = _inAir ? _target : null;
    _canCarry = target?.mounted ?? true;
    if (target == _bound) return false;
    _bound?._inbound.remove(this);
    _bound = target
      ?.._inbound.add(this)
      .._flownTo = true;
    return true;
  }

  /// The flight turned back, or the page it flies to is gone, a back
  /// gesture or a pop having taken it away: it can no longer carry the bar.
  void _moved() {
    final could = _canCarry;
    _aim();
    if (could != _canCarry) _host?._flightsChanged();
  }

  void _statusChanged(AnimationStatus status) {
    if (status.isAnimating) return _moved();
    // As the flight itself: a gesture's ends once the finger lifts.
    final navigator = _navigator;
    if (navigator != null && navigator.userGestureInProgress) {
      if (!_awaitingFinger) {
        _awaitingFinger = true;
        navigator.userGestureInProgressNotifier.addListener(_fingerLifted);
      }
      return;
    }
    _land();
  }

  void _fingerLifted() {
    final navigator = _navigator!;
    if (navigator.userGestureInProgress) return;
    _awaitingFinger = false;
    navigator.userGestureInProgressNotifier.removeListener(_fingerLifted);
    if (!(_flying?.isAnimating ?? false)) _land();
  }

  void _land() {
    if (!_inAir) return;
    _inAir = false;
    _aim();
    _host?._landed(this);
  }

  void _refresh() {
    if (mounted) setState(() {});
  }

  // Gone without landing, as when its navigator goes: in a build, so the
  // rest are told after it.
  @override
  void deactivate() {
    if (_inAir) {
      _inAir = false;
      _aim();
      _host?._landed(this);
    }
    super.deactivate();
  }

  @override
  void dispose() {
    _flying
      ?..removeListener(_moved)
      ..removeStatusListener(_statusChanged);
    if (_awaitingFinger) {
      _navigator?.userGestureInProgressNotifier.removeListener(_fingerLifted);
    }
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    // Built again as its tab is hidden or shown.
    TickerMode.valuesOf(context);
    final host = _host;
    return host == null || identical(host._carrier, this)
        ? widget.child
        : const SizedBox.shrink();
  }
}

/// A page's copy of the bar, which tells its page whether its hero shows
/// it, and stands aside while a flight carries the bar.
class _Copy extends StatefulWidget {
  const _Copy({required this.child});

  final Widget child;

  @override
  State<_Copy> createState() => _CopyState();
}

class _CopyState extends State<_Copy> {
  _ShellMessageAreaState? _area;

  /// Whether this copy's hero hides it: in flight, or left behind by one.
  bool get _heroHides =>
      context.findAncestorWidgetOfExactType<Offstage>()?.offstage ?? false;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final area = context.findAncestorStateOfType<_ShellMessageAreaState>();
    if (area != _area) {
      if (_area?._copy == this) _area!._copy = null;
      _area = area?.._copy = this;
    }
  }

  void _refresh() {
    if (mounted) setState(() {});
  }

  @override
  void dispose() {
    if (_area?._copy == this) _area!._copy = null;
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    // Built again as its hero starts or ends a flight, so a flight that
    // ends with no word to the host still leaves the copy right.
    TickerMode.valuesOf(context);
    final aside = _area?._drawnBy?._flying ?? false;
    // Laid out as ever, so a flight to or from it measures the bar.
    return IgnorePointer(
      ignoring: aside,
      child: Opacity(opacity: aside ? 0 : 1, child: widget.child),
    );
  }
}

/// Places a page's copy of the bar above the page's floating buttons as
/// they are laid out, so it moves on the frame one comes or goes, as a
/// floating snack bar did in Material's Scaffold, rather than through the
/// button's entrance.
///
/// Where a panel over the page leaves less than [ShellMessageMargin.least]
/// for it, the copy is laid out that wide all the same and runs on under
/// the panel: with its end hidden it can be read, and in what is left it
/// could not.
class _AboveFloating extends SingleChildRenderObjectWidget {
  const _AboveFloating({
    required this.page,
    required this.direction,
    required super.child,
  });

  final _ShellMessageAreaState page;
  final TextDirection direction;

  @override
  _AboveFloatingBox createRenderObject(BuildContext context) =>
      _AboveFloatingBox(page, direction);

  @override
  void updateRenderObject(BuildContext context, _AboveFloatingBox box) => box
    ..page = page
    ..direction = direction;
}

class _AboveFloatingBox extends RenderProxyBox {
  _AboveFloatingBox(this._page, this._direction);

  TextDirection _direction;
  set direction(TextDirection direction) {
    if (direction == _direction) return;
    _direction = direction;
    markNeedsPaint();
  }

  _ShellMessageAreaState _page;
  set page(_ShellMessageAreaState page) {
    if (identical(page, _page)) return;
    if (attached) {
      _page._placers.remove(this);
      page._placers.add(this);
    }
    _page = page;
    markNeedsPaint();
  }

  @override
  void performLayout() {
    child!.layout(
      constraints.copyWith(
        minWidth: math.max(constraints.minWidth, ShellMessageMargin.least),
        maxWidth: math.max(constraints.maxWidth, ShellMessageMargin.least),
      ),
      parentUsesSize: true,
    );
    size = constraints.constrain(child!.size);
  }

  /// Where the copy is drawn from where it is laid out: up by [_rise], and
  /// from the end back where it is wider than this box and read from there.
  Offset get _shift => Offset(switch (_direction) {
    TextDirection.ltr => 0,
    TextDirection.rtl => size.width - child!.size.width,
  }, -_rise);

  /// How far above where it is laid out the copy is drawn.
  double _rise = 0;

  @override
  void attach(PipelineOwner owner) {
    super.attach(owner);
    _page._placers.add(this);
  }

  @override
  void detach() {
    _page._placers.remove(this);
    super.detach();
  }

  /// How far the bottom of this box reaches below the highest of its
  /// page's floating buttons, as they are laid out.
  double _measure() {
    if (_page._floating.isEmpty) return 0;
    final frame = _page._box;
    final bottom = frame == null ? null : _laidOutTop(this, frame);
    if (frame == null || bottom == null) return 0;
    var rise = 0.0;
    for (final floating in _page._floating) {
      final box = floating.context.findRenderObject();
      final top = box is RenderBox ? _laidOutTop(box, frame) : null;
      if (top != null) rise = math.max(rise, bottom + size.height - top);
    }
    return rise;
  }

  @override
  void paint(PaintingContext context, Offset offset) {
    final rise = _measure();
    if (rise != _rise) {
      _rise = rise;
      markNeedsSemanticsUpdate();
    }
    super.paint(context, offset + _shift);
  }

  // Where the copy is drawn, which is above this box once it rises.
  @override
  bool hitTest(BoxHitTestResult result, {required Offset position}) {
    if (!(Offset(0, -_rise) & size).contains(position)) return false;
    if (!hitTestChildren(result, position: position)) return false;
    result.add(BoxHitTestEntry(this, position));
    return true;
  }

  @override
  bool hitTestChildren(BoxHitTestResult result, {required Offset position}) =>
      result.addWithPaintOffset(
        offset: _shift,
        position: position,
        hitTest: (result, position) =>
            super.hitTestChildren(result, position: position),
      );

  @override
  void applyPaintTransform(RenderObject child, Matrix4 transform) =>
      transform.multiply(Matrix4.translationValues(_shift.dx, _shift.dy, 0));
}

/// [box]'s top in [frame] as laid out, apart from any transform painted
/// over it (a floating button's entrance scales it); null while it is not
/// laid out under [frame].
double? _laidOutTop(RenderBox box, RenderBox frame) {
  if (!box.attached || !box.hasSize) return null;
  var top = 0.0;
  RenderObject? node = box;
  while (node != null && !identical(node, frame)) {
    switch (node.parentData) {
      case BoxParentData(:final offset):
        top += offset.dy;
      // A proxy lays its child out where it is itself.
      case _ when node.parent is RenderProxyBox:
        break;
      default:
        return box.localToGlobal(Offset.zero, ancestor: frame).dy;
    }
    node = node.parent;
  }
  return node == null ? null : top;
}

/// Around a navigator nested in a page: a page in it is in front only
/// while the page around its navigator is, and moves when that page does.
class ShellMessageNest extends StatelessWidget {
  const ShellMessageNest({required this.child, super.key});

  final Widget child;

  /// Whether [context]'s screen is what the user sees: its tickers run and
  /// no route covers it, on its own navigator or on any it is nested in.
  static bool showing(BuildContext context) =>
      TickerMode.valuesOf(context).enabled &&
      (ModalRoute.isCurrentOf(context) ?? true) &&
      (context.dependOnInheritedWidgetOfExactType<_Nest>()?.current ?? true);

  @override
  Widget build(BuildContext context) {
    final route = ModalRoute.of(context);
    final outer = context.dependOnInheritedWidgetOfExactType<_Nest>();
    return _Nest(
      routes: <ModalRoute<Object?>>[?route, ...?outer?.routes],
      current: (route?.isCurrent ?? true) && (outer?.current ?? true),
      child: child,
    );
  }
}

/// The routes of the pages a navigator is nested in, innermost first.
class _Nest extends InheritedWidget {
  const _Nest({
    required this.routes,
    required this.current,
    required super.child,
  });

  final List<ModalRoute<Object?>> routes;

  /// Whether every one of them is current.
  final bool current;

  @override
  bool updateShouldNotify(_Nest oldWidget) =>
      current != oldWidget.current || !listEquals(routes, oldWidget.routes);
}

/// Keeps the shell's messages off a bar along the bottom of a screen: one
/// up while the bar is in the tree and in sight is drawn above it, as a
/// snack bar is drawn above a bottom navigation bar, and goes back down
/// once the bar has gone or is out of sight.
///
/// Measured after each frame, so a bar that wraps on a narrow screen is
/// cleared at the height it has then.
class ShellMessageClearance extends StatefulWidget {
  const ShellMessageClearance({required this.child, super.key})
    : pending = false,
      _standsIn = false,
      _floating = false;

  /// A page's floating button, which every message rests above, as a
  /// floating snack bar rested above Material's, one declining the lift
  /// of a bar included.
  const ShellMessageClearance._floating(this.child)
    : pending = false,
      _standsIn = false,
      _floating = true;

  /// Stands in for a bar still to be drawn while [pending]: a message
  /// already clear of a bar stays where it is, rather than dropping for
  /// the moment a screen spends between one bar and the next. Its [child]
  /// is not measured.
  const ShellMessageClearance.pending({
    required this.pending,
    required this.child,
    super.key,
  }) : _standsIn = true,
       _floating = false;

  final Widget child;

  /// Whether a bar is on its way to where this stands.
  final bool pending;

  /// False for the bar itself.
  final bool _standsIn;

  /// Whether this is a page's floating button rather than a bar.
  final bool _floating;

  @override
  State<ShellMessageClearance> createState() => _ShellMessageClearanceState();
}

class _ShellMessageClearanceState
    extends _DeclaredState<ShellMessageClearance> {
  /// The page this bar is on, the area that draws messages over it.
  _ShellMessageAreaState? _page;

  /// Whether this asks anything of a message now.
  bool get _declares => _inSight && (!widget._standsIn || widget.pending);

  @override
  void didChangeDependencies() {
    final page = context.findRootAncestorStateOfType<_ShellMessageAreaState>();
    if (widget._floating && page != _page) {
      _page?._floating.remove(this);
      page?._floating.add(this);
    }
    _page = page;
    super.didChangeDependencies();
  }

  @override
  void deactivate() {
    if (widget._floating) _page?._floating.remove(this);
    super.deactivate();
  }

  @override
  void activate() {
    super.activate();
    if (widget._floating) _page?._floating.add(this);
  }

  @override
  void didUpdateWidget(ShellMessageClearance oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.pending != widget.pending ||
        oldWidget._standsIn != widget._standsIn ||
        oldWidget._floating != widget._floating) {
      _host?._declarationsChanged();
    }
  }

  /// How far above where a message rests on its page this bar's top is
  /// now; null while there is no bar to measure, one still to come or not
  /// yet laid out, or no page to measure it on.
  double? _rise() {
    if (widget._standsIn) return null;
    final page = _page;
    final frame = page?._box;
    final bar = context.findRenderObject();
    if (page == null ||
        frame == null ||
        bar is! RenderBox ||
        !bar.attached ||
        !bar.hasSize) {
      return null;
    }
    final top = bar.localToGlobal(Offset.zero, ancestor: frame).dy;
    final rests = frame.size.height - _keptAbove(page._insets);
    // Never past the middle of the page: a bar that high is not along the
    // bottom, and a message lifted further could leave the screen.
    return (rests - top).clamp(0.0, frame.size.height / 2);
  }

  @override
  Widget build(BuildContext context) => widget._floating
      ? _LaidOut(onChange: () => _page?._floatingMoved(), child: widget.child)
      : widget.child;
}

/// Says when its child is laid out, comes or goes.
class _LaidOut extends SingleChildRenderObjectWidget {
  const _LaidOut({required this.onChange, required super.child});

  final VoidCallback onChange;

  @override
  _LaidOutBox createRenderObject(BuildContext context) => _LaidOutBox(onChange);

  @override
  void updateRenderObject(BuildContext context, _LaidOutBox box) =>
      box.onChange = onChange;
}

class _LaidOutBox extends RenderProxyBox {
  _LaidOutBox(this.onChange);

  VoidCallback onChange;

  @override
  void attach(PipelineOwner owner) {
    super.attach(owner);
    onChange();
  }

  @override
  void detach() {
    onChange();
    super.detach();
  }

  @override
  void performLayout() {
    super.performLayout();
    onChange();
  }
}
