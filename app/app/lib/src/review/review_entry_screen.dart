import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../library/item_delete.dart' show notesSaid;
import '../media_view.dart';
import '../notifications/notifications_controller.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/async_face.dart';
import '../shell/navigation_history.dart';
import '../shell/pending_actions.dart';
import '../shell/router.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/sheet_note.dart';
import '../shell/shell_messages.dart';
import '../shell/shortcuts.dart';
import '../uploads/uploads_controller.dart' show uploadTargetsProvider;
import '../uploads/uploads_screen.dart';
import 'review_answers.dart';
import 'review_controller.dart';

/// One review entry as a page of its own, below the width that can hold
/// the queue beside it.
class ReviewEntryScreen extends StatelessWidget {
  const ReviewEntryScreen({super.key, required this.entryId});

  final String entryId;

  @override
  Widget build(BuildContext context) {
    return WaxScaffold(
      title: context.l10n.reviewEntryTitle,
      largeTitle: false,
      semanticsId: SemanticsIds.adminReviewEntry,
      onBack: () => context.back(fallback: WaxRoute.review),
      backSemanticsId: SemanticsIds.navBack,
      // A fill, not a body: the view pins its decision bar under a
      // scroll of its own, which needs a bounded height, on the page's
      // foot.
      fill: ReviewEntryView(
        entryId: entryId,
        // Back to the list rather than on to the next entry: on a page of
        // its own, another submission opened unasked is the surprise, and
        // the list is the overview.
        onDecided: () =>
            unawaited(leaveDecided(context, entryId, WaxRoute.review)),
        leavesOnDecided: true,
        ownKeys: true,
      ),
    );
  }
}

/// Moves the review surface off [decided], just decided, to [location].
/// On to another entry ([inPlace]) it is a swap: the same visit, on web
/// the same browser entry. Back to the list it is a step back where the
/// list is the visit behind, so no entry of the decided one is left ahead
/// and none of the list twice, and a swap otherwise (an entry opened from
/// a notification or a link). Decided, an entry is not somewhere back
/// returns to, so every visit to it is forgotten, and to each of
/// [alsoDecided]. Only while the visitor is still on the decided entry:
/// one gone elsewhere meanwhile keeps their screen. Answers whether it
/// moved, which the next frame draws.
Future<bool> leaveDecided(
  BuildContext context,
  String decided,
  String location, {
  bool inPlace = false,
  Iterable<String> alsoDecided = const <String>[],
}) async {
  final router = GoRouter.of(context);
  final history = WaxHistory.of(router);
  final on = WaxRoute.reviewEntry(decided);
  if (!await stillOnTop(router, (page) => page.location == on) ||
      !context.mounted) {
    forgetDecided(history, {decided, ...alsoDecided});
    return false;
  }
  // Not while back would close something open or land a step first.
  if (!inPlace &&
      history != null &&
      !history.stepping &&
      !history.pagelessOnTop &&
      history.isBehind(location)) {
    context.back();
  } else {
    context.swap(location);
  }
  // After the move: forgotten first, the visit on screen would be gone,
  // and the swap would rewrite the one before it.
  forgetDecided(history, {decided, ...alsoDecided});
  return true;
}

/// Drops every visit to each of [decided] from [history]: for a decision
/// on an entry nothing is on screen for any more, a row the pane does not
/// show or a page left before the answer came, as for one moved off.
void forgetDecided(WaxHistory? history, Iterable<String> decided) {
  for (final id in decided) {
    history?.forget(WaxRoute.reviewEntry(id));
  }
}

/// One review entry: ranked candidates, the file-by-file diff, and the
/// decision bar. A view rather than a screen because it is both the
/// pane beside the queue and the page that replaces it.
class ReviewEntryView extends ConsumerStatefulWidget {
  const ReviewEntryView({
    super.key,
    required this.entryId,
    this.onClose,
    this.onDecided,
    this.leavesOnDecided = false,
    this.leaving = false,
    this.ownKeys = false,
  });

  final String entryId;

  /// Drawn as a close control when the view is a pane. The page has the
  /// scaffold's own back control and passes null.
  final VoidCallback? onClose;

  /// Called once a decision made here on the pending entry has landed,
  /// for the caller to move off the decided entry; a revert or a search
  /// again keeps it. The confirmation then offers the undo the decided
  /// bar would have.
  final VoidCallback? onDecided;

  /// Whether the caller takes this view, decision bar and all, off screen
  /// once a decision lands: the page going back to the queue. Its
  /// confirmation is then placed for what shows next, not clear of a bar
  /// that has gone.
  final bool leavesOnDecided;

  /// Whether the caller is moving off the entry, a decision on it having
  /// landed. Its Revert is then the confirmation's undo: the entry goes
  /// from the screen all the same, so the revert says it worked. It takes
  /// no other decision meanwhile.
  final bool leaving;

  /// Whether the view binds the queue's decision keys and `1` to `9`
  /// itself, as the page of its own does. Beside the queue, the queue's
  /// keys act on it.
  final bool ownKeys;

  /// The narrowest this reads at, which is what a caller drawing it
  /// beside something else has to leave it.
  ///
  /// The diff table's own minimum plus everything between it and the
  /// pane's edge: this body's padding on both sides and the table's
  /// border. Measured here rather than guessed by the caller, because
  /// the caller sizes the outer box and the table measures the inner
  /// one - and 34 pixels of difference is the whole gap between a table
  /// whose columns stand side by side and one that stacks every row.
  static const minWidth =
      _DiffTable.minWidth + _bodyPadding * 2 + _tableBorder * 2;

  static const _bodyPadding = WaxSpace.s16;
  static const _tableBorder = 1.0;

  @override
  ConsumerState<ReviewEntryView> createState() => _ReviewEntryViewState();
}

/// What a revert runs as in the entry's decision in flight, from the
/// decided bar or the confirmation's undo alike.
const _revertWork = 'revert';

/// What the pane's Approve runs as, whichever decision its answer maps
/// to: the queue's `a` on the entry the pane shows runs as it too, so
/// the button draws busy for either.
const _approveWork = 'approve';

/// What a Search again runs as, under the entry's lock: a decision
/// pressed while it is out is dropped, as one pressed during another is.
const _searchWork = 'search';

/// The keys `1` to `9`, each picking the row of its number on the entry
/// [entryId] names when it is pressed, where that row can be picked: the
/// page of its own binds them, and the queue for the entry its pane shows.
Map<ShortcutActivator, VoidCallback> reviewRowKeys(
  WidgetRef ref,
  String? Function() entryId,
) => <ShortcutActivator, VoidCallback>{
  // By the character typed, so the number pad's digits pick as the top
  // row's do and a shifted digit's symbol picks nothing.
  for (var n = 1; n <= 9; n++)
    CharacterActivator('$n'): () {
      if (entryId() case final id?) reviewPickNth(ref, id, n);
    },
};

/// Confirms a decision on [entryId] for a surface that does not keep the
/// entry on screen once it lands, the pane or page moving off it or its
/// row leaving the list, which takes the decided bar and its Revert with
/// it: so the confirmation offers the undo wherever the server says the
/// entry can be reverted or reopened. [clearsBar] is false where the
/// surface leaves with the entry. [asked] is where it was made. What the
/// server noted of the files is said with it, and what it warned of is a
/// problem of its own: see [_warnDecided].
///
/// Through [container] rather than a ref: the undo outlives the view
/// that offered it.
void showReviewDecided(
  ProviderContainer container,
  AppLocalizations l10n,
  String entryId,
  ReviewDecideResult decided, {
  bool clearsBar = true,
  required AskedFrom asked,
}) {
  final undo = decided.entry.revertible;
  settleReviewEntry(asked, entryId);
  container.read(_reviewConfirmedProvider.notifier).raised();
  container
      .read(shellMessengerProvider)
      .answer(
        reviewDecidedText(l10n, 1, decided.notes),
        actionLabel: undo ? l10n.reviewUndo : null,
        onAction: undo
            ? () => unawaited(
                _undoDecision(
                  container,
                  l10n,
                  entryId,
                  asked,
                  title: decided.entry.title,
                ),
              )
            : null,
        // One at a time: working down the queue raises one per entry, and
        // the newest undo is the one somebody reaches for, now rather than
        // behind a warning or an undone notice.
        channel: ShellChannel.review,
        interrupts: true,
        clearsBar: clearsBar,
        subject: entryId,
      );
  _warnDecided(asked, l10n, entryId, decided);
}

/// That [count] entries were decided, and under it what became of files
/// that landed as intended but not as an item of their own.
String reviewDecidedText(
  AppLocalizations l10n,
  int count,
  List<String> notes,
) => <String>[
  l10n.reviewDecidedCount(count),
  ...notesSaid(l10n, notes),
].join('\n');

/// Keeps what a decision on [entryId] could not do, in the server's words,
/// each naming its file or field. Apart from the confirmation, whose next
/// one replaces it and whose Undo would take these back unread.
void _warnDecided(
  AskedFrom asked,
  AppLocalizations l10n,
  String entryId,
  ReviewDecideResult decided,
) {
  final warnings = decided.warnings;
  if (warnings.isEmpty) return;
  final several = warnings.length > 1;
  final title = decided.entry.title ?? l10n.reviewUntitled;
  asked.failed(
    several
        ? l10n.reviewDecidedShort(warnings.length, title)
        : entrySaid(l10n, decided.entry.title, warnings.single),
    about: NotificationKind.reviewQueue,
    location: WaxRoute.reviewEntry(entryId),
    channel: ShellChannel.reviewWarnings,
    subject: entryId,
    details: several ? warnings : const <String>[],
  );
}

/// What a search run again on [entryId] is about, apart from a decision on
/// it, which its failure is not.
String _searchOf(String entryId) => 'search:$entryId';

/// [said] of the entry titled [title], which it begins with: a file of a
/// single is often named as its entry is, and says so already.
String entrySaid(AppLocalizations l10n, String? title, String said) =>
    title != null && said.startsWith(title)
    ? said
    : l10n.reviewEntrySaid(title ?? l10n.reviewUntitled, said);

/// Takes back what was said of [entryId] before it was decided or undone:
/// a refusal, by itself or among others, a search that failed, and what an
/// earlier decision could not do.
void settleReviewEntry(AskedFrom asked, String entryId) => asked
  ..settled(ShellChannel.review, entryId)
  ..settled(ShellChannel.review, _searchOf(entryId))
  ..settled(ShellChannel.reviewBulk, entryId)
  ..settled(ShellChannel.reviewWarnings, entryId);

/// How many confirmations [showReviewDecided] has raised, so an undo can
/// tell whether a newer one came while its revert was out.
final _reviewConfirmedProvider = NotifierProvider<_ReviewConfirmed, int>(
  _ReviewConfirmed.new,
);

class _ReviewConfirmed extends Notifier<int> {
  @override
  int build() => 0;

  void raised() => state++;
}

/// The decided bar's Revert, for an entry the screen is leaving or has
/// left: it takes the entry's lock as that does, and holds the entry
/// while the revert runs, since an unwatched one is gone before its
/// refresh. It opens nothing: a reverted entry is decided for good, and
/// a skipped one it reopens is back in the queue, pending.
///
/// The confirmation's undo however it is pressed, so the confirmation goes
/// as it goes when its own Undo is pressed.
Future<void> _undoDecision(
  ProviderContainer container,
  AppLocalizations l10n,
  String entryId,
  AskedFrom asked, {
  required String? title,
}) {
  container.read(shellMessengerProvider).withdraw(ShellChannel.review, entryId);
  return _revertDecided(
    container,
    l10n,
    entryId,
    container.read(_reviewConfirmedProvider),
    asked.again(),
    title: title,
  );
}

/// Reverts [entryId], [confirmed] counting the confirmations raised as
/// its undo was pressed.
Future<void> _revertDecided(
  ProviderContainer container,
  AppLocalizations l10n,
  String entryId,
  int confirmed,
  AskedFrom asked, {
  required String? title,
}) => container.read(pendingActionsProvider.notifier).runAll(
  [
    PendingAction.reviewEntry(entryId),
    PendingAction.reviewAction(entryId, _revertWork),
  ],
  () async {
    final entry = container.listen(
      reviewEntryProvider(entryId).notifier,
      (_, _) {},
    );
    try {
      await entry.read().revert();
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.reviewQueue,
        location: WaxRoute.reviewEntry(entryId),
        channel: ShellChannel.review,
        subject: entryId,
        name: l10n.bellNameOf(title ?? l10n.reviewUntitled, l10n.reviewUndo),
        // The entry has left the screen.
        nameOnBar: true,
        interrupts: true,
      );
      return;
    } finally {
      entry.close();
    }
    settleReviewEntry(asked, entryId);
    // Said, since nothing on screen moves: the entry left it already. Not
    // over a decision confirmed while the revert was out, where it would
    // read as undoing that one. On the confirmations' channel, so the
    // next one replaces it for good rather than bringing it back.
    if (container.read(_reviewConfirmedProvider) != confirmed) return;
    asked.messenger.answer(
      l10n.reviewUndone,
      channel: ShellChannel.review,
      subject: entryId,
    );
  },
);

class _ReviewEntryViewState extends ConsumerState<ReviewEntryView> {
  /// Whether the folded search is open, null until someone toggles it.
  /// Held here because the failure line offers its own Search again only
  /// while the fold is shut: one clear way to retry on screen.
  final _searchOpen = ValueNotifier<bool?>(null);

  /// Whether the fold opened with a stored override when it first showed.
  /// Only that decides it, and only until a toggle: an override cleared or
  /// arriving later never moves it.
  bool? _openAtMount;

  @override
  void dispose() {
    _searchOpen.dispose();
    super.dispose();
  }

  /// Where a decision made here is asked from. As the pane, which alone
  /// has [ReviewEntryView.onClose], that is the queue, as it is for the
  /// queue's own decisions: the pane goes from entry to entry beside it.
  /// A page of its own is left by going anywhere, the list included.
  AskedFrom _asked() => AskedFrom.of(
    context,
    within: widget.onClose == null ? null : WaxRoute.review,
  );

  /// Whether a decision made here has landed while the detail drawn still
  /// reads the entry pending: the entry's lock is free once it lands, and
  /// a second press as the view moves off would send it again, for the
  /// server to refuse. Cleared once the detail reads it decided.
  var _landed = false;

  /// Whether the entry is held from another decision: one landed, here or
  /// by the queue's keys, and the detail drawn still reads it pending.
  bool _held(ReviewEntryDetail detail) =>
      (_landed || widget.leaving) && detail.status == 'pending';

  /// What the entry shows picked, for the medium it is drawn as.
  ReviewPick _picked(ReviewEntryDetail detail) => resolveReviewPick(
    detail,
    ref.watch(reviewAnswerProvider(widget.entryId)),
    _chosenMedium(detail),
  );

  /// Picks [answer] where the entry offers it; a row that cannot be
  /// picked takes no tap.
  void _pick(ReviewEntryDetail detail, ReviewAnswer answer) {
    if (!reviewAnswerPickable(detail, answer, _chosenMedium(detail))) return;
    ref.read(reviewAnswerProvider(widget.entryId).notifier).pick(answer);
  }

  /// Approve: applies what is picked.
  Future<void> _approve() => _decideShown('approve', _approveWork);

  /// Decides [action] by what the entry shows, read again at the press and
  /// at a retry, so neither sends an answer the entry no longer offers.
  Future<void> _decideShown(String action, String work) =>
      _claim(work, () async {
        final args = reviewKeyDecision(ref, widget.entryId, action);
        if (args == null) return;
        await _send(args, retry: () => _decideShown(action, work));
      });

  /// One of the bar's other decisions, which take nothing picked.
  Future<void> _decide(String action) => _claim(
    action,
    () => _send((
      action: action,
      candidateMbid: null,
      useSuggested: null,
    ), retry: () => _decide(action)),
  );

  /// Sends [args] under the entry's lock, which the caller holds: one
  /// decision at a time for the entry, shared with the queue's keys and
  /// its bulk decisions, so a press while one runs is dropped rather than
  /// refused by the server.
  Future<void> _send(
    ReviewDecisionArgs args, {
    required Future<void> Function() retry,
  }) async {
    if (_landed || widget.leaving) return;
    final l10n = context.l10n;
    final asked = _asked();
    final container = ProviderScope.containerOf(context, listen: false);
    final history = ref.read(waxHistoryProvider);
    final ReviewDecideResult decided;
    final detail = ref.read(reviewEntryProvider(widget.entryId)).value;
    try {
      decided = await ref
          .read(reviewEntryProvider(widget.entryId).notifier)
          .decide(
            args.action,
            candidateMbid: args.candidateMbid,
            mediaType: detail == null
                ? null
                : reviewDecisionMedium(
                    ref,
                    widget.entryId,
                    detail.origin,
                    detail.mediaType,
                    args.action,
                  ),
            useSuggested: args.useSuggested,
          );
    } on WaxDeckApiException catch (e) {
      // A `conflict` names the file the library cannot take, which the
      // table's "something changed first" would hide. It takes the bar at
      // once, a standing warning back after it.
      showRefusal(
        asked,
        l10n,
        entrySaid(l10n, detail?.title, explainRefusal(l10n, e)),
        about: NotificationKind.reviewQueue,
        location: WaxRoute.reviewEntry(widget.entryId),
        refused: {widget.entryId: e.code},
        mounted: () => mounted,
        retry: (_) => retry(),
        channel: ShellChannel.review,
        subject: widget.entryId,
        problem: true,
        interrupts: true,
      );
      return;
    }
    if (mounted) setState(() => _landed = true);
    final onDecided = widget.onDecided;
    if (onDecided == null) {
      settleReviewEntry(asked, widget.entryId);
      _warnDecided(asked, l10n, widget.entryId, decided);
      return;
    }
    showReviewDecided(
      container,
      l10n,
      widget.entryId,
      decided,
      clearsBar: !widget.leavesOnDecided,
      asked: asked,
    );
    if (mounted) {
      onDecided();
    } else {
      forgetDecided(history, [widget.entryId]);
    }
  }

  /// The decided bar's Revert, or Reopen on a skipped entry, which comes
  /// back pending and is drawn so, to be decided again here. On an entry
  /// the screen is leaving, the confirmation's undo.
  Future<void> _revert() => widget.leaving
      ? _undoDecision(
          ProviderScope.containerOf(context, listen: false),
          context.l10n,
          widget.entryId,
          _asked(),
          title: ref.read(reviewEntryProvider(widget.entryId)).value?.title,
        )
      : _claim(_revertWork, () async {
          final l10n = context.l10n;
          final asked = _asked();
          final detail = ref.read(reviewEntryProvider(widget.entryId)).value;
          try {
            await ref
                .read(reviewEntryProvider(widget.entryId).notifier)
                .revert();
          } on WaxDeckApiException catch (e) {
            asked.failed(
              explainError(l10n, e),
              about: NotificationKind.reviewQueue,
              location: WaxRoute.reviewEntry(widget.entryId),
              channel: ShellChannel.review,
              subject: widget.entryId,
              name: l10n.bellNameOf(
                detail?.title ?? l10n.reviewUntitled,
                detail?.status == 'skipped'
                    ? l10n.reviewActionReopen
                    : l10n.reviewActionRevert,
              ),
              interrupts: true,
            );
            return;
          }
          // Drawn rather than said.
          settleReviewEntry(asked, widget.entryId);
        });

  /// The keys of a page of its own, each the control it stands for, so
  /// the lock, a refusal's retry and the confirmation are the buttons':
  /// `a`, `s` and `u` decide what [reviewKeyDecision] says they do, as
  /// the queue's do on the entry its pane shows, and `1` to `9` pick a
  /// row.
  Map<ShortcutActivator, VoidCallback> get _keys =>
      <ShortcutActivator, VoidCallback>{
        const SingleActivator(LogicalKeyboardKey.keyA): () {
          if (_decides('approve')) unawaited(_approve());
        },
        const SingleActivator(LogicalKeyboardKey.keyS): () {
          if (_decides('skip')) unawaited(_decide('skip'));
        },
        const SingleActivator(LogicalKeyboardKey.keyU): () {
          if (_decides('unofficial')) {
            unawaited(_decideShown('unofficial', 'unofficial'));
          }
        },
        ...reviewRowKeys(ref, () => widget.entryId),
      };

  bool _decides(String action) =>
      reviewKeyDecision(ref, widget.entryId, action) != null;

  /// Runs [work] as the entry's [action], holding the entry's lock.
  Future<void> _claim(String action, Future<void> Function() work) =>
      ref.read(pendingActionsProvider.notifier).runAll([
        PendingAction.reviewEntry(widget.entryId),
        PendingAction.reviewAction(widget.entryId, action),
      ], work);

  /// Runs the search the entry last ran again: its stored override, or
  /// empty fields, which re-run the plain derivation.
  Future<void> _searchAgain(ReviewEntryDetail detail) =>
      _claim(_searchWork, () async {
        final l10n = context.l10n;
        final asked = _asked();
        final stored = detail.identifyOverride;
        try {
          await ref
              .read(reviewEntryProvider(widget.entryId).notifier)
              .reidentify(
                artist: stored?.artist ?? '',
                album: stored?.album ?? '',
                title: detail.trackCount == 1 ? (stored?.title ?? '') : '',
              );
          asked.settled(ShellChannel.review, _searchOf(widget.entryId));
        } on WaxDeckApiException catch (e) {
          asked.failed(
            explainError(l10n, e),
            about: NotificationKind.reviewQueue,
            location: WaxRoute.reviewEntry(widget.entryId),
            channel: ShellChannel.review,
            subject: _searchOf(widget.entryId),
            name: l10n.bellNameOf(
              detail.title ?? l10n.reviewUntitled,
              l10n.reviewSearchAgain,
            ),
            interrupts: true,
          );
        }
      });

  /// The targets are read only for an entry that names a library: no
  /// other entry's media depend on them. A failed read knows no library,
  /// so the server's answer decides.
  List<MediaType> _mediaOffered(ReviewEntryDetail detail) =>
      reviewDetailMedia(detail, () => ref.watch(uploadTargetsProvider));

  /// The reviewer's pick while the switch still offers it, else the entry's own.
  MediaType _chosenMedium(ReviewEntryDetail detail) {
    final chosen = ref.watch(selectedMediumProvider(widget.entryId));
    return chosen != null && _mediaOffered(detail).contains(chosen)
        ? chosen
        : detail.mediaType;
  }

  @override
  Widget build(BuildContext context) {
    final pending = ref.watch(pendingActionsProvider);
    final entry = ref.watch(reviewEntryProvider(widget.entryId));
    // Read decided, the detail speaks for the entry: a revert that reopens
    // it is decided again here.
    if (entry.value case final detail? when detail.status != 'pending') {
      _landed = false;
    }
    // Held for as long as the view is, whatever its face: a refetch that
    // fails and recovers keeps the answer picked.
    ref.watch(reviewAnswerProvider(widget.entryId));
    final face = resolveAsyncFace(entry);
    // The skeleton between one entry and the next: a message clear of the
    // last one's buttons is kept there for these.
    final view = ShellMessageClearance.pending(
      pending: face is AsyncFaceWaiting,
      child: WaxFootedPane(
        // The shared face rather than a switch on the state's type: a read
        // Riverpod is retrying is a loading state carrying its error, which
        // a type switch drew as a skeleton for as long as the retries ran.
        body: FocusTraversalOrder(
          order: const NumericFocusOrder(_focusBody),
          child: AsyncBoxFace<ReviewEntryDetail>(
            state: entry,
            skeleton: SkeletonShape.detail,
            errorTitle: context.l10n.reviewEntryLoadError,
            onRetry: () => ref.invalidate(reviewEntryProvider(widget.entryId)),
            builder: _body,
          ),
        ),
        foot: switch (face) {
          // Working down the queue, each confirmation would otherwise lie
          // over the next entry's buttons.
          AsyncFaceLoaded(:final value) => FocusTraversalOrder(
            order: const NumericFocusOrder(_focusBar),
            child: ShellMessageClearance(
              child: _ActionBar(
                detail: value,
                answer: _picked(value).answer,
                busy:
                    _held(value) ||
                    pending.contains(PendingAction.reviewEntry(widget.entryId)),
                busyBy: (action) => pending.contains(
                  PendingAction.reviewAction(widget.entryId, action),
                ),
                onApprove: _approve,
                onDecide: _decide,
                onRevert: _revert,
              ),
            ),
          ),
          _ => null,
        },
      ),
    );
    // Tab reaches the decision bar after the answers and the search and
    // before the track table, whose one menu per file would otherwise
    // stand between a long unit's answers and its decision.
    final ordered = FocusTraversalGroup(
      policy: OrderedTraversalPolicy(),
      child: view,
    );
    return widget.ownKeys
        ? AppShortcuts(bindings: _keys, child: ordered)
        : ordered;
  }

  /// The view's parts in tab order: everything above the track table, the
  /// decision bar, then the table.
  static const double _focusBody = 1;
  static const double _focusBar = 2;
  static const double _focusTable = 3;

  /// The entry's identification ended with no answer. Its Search again
  /// gives way to the folded search's own once that is open, and a decided
  /// entry only names the failure.
  Widget _failure(
    ReviewEntryDetail detail, {
    required bool searchable,
    required bool openAtMount,
    required bool busy,
    required bool searching,
    required bool compact,
  }) {
    final l10n = context.l10n;
    return ValueListenableBuilder<bool?>(
      valueListenable: _searchOpen,
      builder: (context, open, _) {
        final foldOpen = searchable && (open ?? openAtMount);
        final offersRetry = searchable && !foldOpen;
        final onAction = busy ? null : () => _searchAgain(detail);
        if (!compact) {
          return EmptyState(
            glyph: WaxIcons.warning,
            title: l10n.reviewIdentifyFailedTitle,
            semanticsId: SemanticsIds.reviewIdentifyFailed,
            actionLabel: offersRetry ? l10n.reviewSearchAgain : null,
            actionSemanticsId: SemanticsIds.reviewIdentifyRetry,
            actionBusy: searching,
            onAction: onAction,
          );
        }
        final colors = WaxColors.of(context);
        return Semantics(
          identifier: SemanticsIds.reviewIdentifyFailed,
          container: true,
          explicitChildNodes: true,
          child: Padding(
            padding: const EdgeInsets.only(bottom: WaxSpace.s8),
            child: Row(
              children: <Widget>[
                WaxIcon(WaxIcons.warning, size: 16, color: colors.textTertiary),
                const SizedBox(width: WaxSpace.s8),
                Expanded(
                  child: Text(
                    l10n.reviewIdentifyFailedTitle,
                    style: WaxType.body.copyWith(color: colors.textPrimary),
                  ),
                ),
                if (offersRetry)
                  WaxButton(
                    label: l10n.reviewSearchAgain,
                    kind: WaxButtonKind.text,
                    semanticsId: SemanticsIds.reviewIdentifyRetry,
                    busy: searching,
                    onPressed: onAction,
                  ),
              ],
            ),
          ),
        );
      },
    );
  }

  Widget _body(BuildContext context, ReviewEntryDetail detail) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final busy = ref
        .watch(pendingActionsProvider)
        .contains(PendingAction.reviewEntry(widget.entryId));
    final medium = _chosenMedium(detail);
    final picked = _picked(detail);
    // Ungated on poor results: a right-looking guess can still be the
    // wrong release. Music only, because the identify worker returns
    // immediately for anything else, so the medium the switch shows
    // decides it.
    final searchable = detail.status == 'pending' && medium == MediaType.music;
    final failed = detail.identifyFailure?.isNotEmpty ?? false;
    if (searchable) _openAtMount ??= detail.identifyOverride != null;
    final openAtMount = _openAtMount ?? false;
    final searching = ref
        .watch(pendingActionsProvider)
        .contains(PendingAction.reviewAction(widget.entryId, _searchWork));
    return ListView(
      padding: const EdgeInsets.all(ReviewEntryView._bodyPadding),
      children: <Widget>[
        _Header(detail: detail, onClose: widget.onClose),
        // Above everything it changes: the answers offered and the search
        // follow the medium.
        if (detail.status == 'pending' && reviewMediumChangeable(detail.origin))
          if (_mediaOffered(detail) case final media
              when media.length > 1) ...<Widget>[
            const SizedBox(height: WaxSpace.s12),
            Align(
              alignment: AlignmentDirectional.centerStart,
              child: WaxSegmented(
                label: l10n.reviewMedium,
                semanticsId: SemanticsIds.reviewMedium,
                selected: medium.wireName,
                onSelect: busy
                    ? null
                    : (name) => ref
                          .read(selectedMediumProvider(widget.entryId).notifier)
                          .select(
                            MediaType.values.firstWhere(
                              (t) => t.wireName == name,
                            ),
                          ),
                segments: <WaxSegment>[
                  for (final type in media)
                    WaxSegment(
                      name: type.wireName,
                      label: switch (type) {
                        MediaType.audiobook => l10n.reviewMediumAudiobook,
                        _ => l10n.reviewMediumMusic,
                      },
                      semanticsId: SemanticsIds.reviewMediumOption(
                        type.wireName,
                      ),
                    ),
                ],
              ),
            ),
          ],
        if (detail.status != 'pending' && detail.warnings.isNotEmpty)
          Padding(
            padding: const EdgeInsets.only(top: WaxSpace.s16),
            child: _DecisionWarnings(warnings: detail.warnings),
          ),
        if (detail.status == 'pending')
          if (detail.applyFailed case final reason? when reason.isNotEmpty)
            Padding(
              padding: const EdgeInsets.only(top: WaxSpace.s16),
              child: WaxBanner(
                tone: WaxBannerTone.caution,
                message: l10n.reviewApplyFailed(reason),
              ),
            ),
        // Where the decision is made: what the library already holds
        // changes which decision is right.
        if (detail.status == 'pending' &&
            detail.tracks.any((t) => t.duplicate != null)) ...<Widget>[
          const SizedBox(height: WaxSpace.s16),
          _DuplicateWarning(detail: detail),
        ],
        if (detail.identifying) ...<Widget>[
          const SizedBox(height: WaxSpace.s16),
          _IdentifyingLine(state: detail.identifyState),
        ],
        // A lookup that got no answer found nothing and ruled nothing out, so
        // the no-match line stays out, as the empty list's own wording does.
        if (detail.status == 'pending' &&
            detail.acceptBestWithheld != null &&
            !failed)
          switch (_acceptBestWithheldText(l10n, detail.acceptBestWithheld!)) {
            final text? => Padding(
              padding: const EdgeInsets.only(top: WaxSpace.s16),
              child: Semantics(
                identifier: SemanticsIds.reviewAcceptBestWithheld,
                container: true,
                child: Text(
                  text,
                  style: WaxType.bodySmall.copyWith(
                    color: colors.textSecondary,
                  ),
                ),
              ),
            ),
            null => const SizedBox.shrink(),
          },
        const SizedBox(height: WaxSpace.s20),
        SectionHeader(title: l10n.reviewCandidatesTitle),
        // Two different empty lists: one searched and found nothing, one
        // never searched at all. Saying so is the difference between a
        // dead end and an answer. Neither while a search runs, which the
        // identifying line says.
        if (detail.candidates.isEmpty && !detail.identifying)
          if (detail.identifyDeclined)
            Semantics(
              identifier: SemanticsIds.reviewIdentifySkipped,
              container: true,
              // The usual one is already filed; a pending one is an
              // import that refused, and needs telling what to do.
              child: EmptyState(
                glyph: WaxIcons.search,
                title: l10n.reviewSkippedTitle,
                message: detail.status == 'pending'
                    ? l10n.reviewSkippedPendingEmptyMessage
                    : l10n.reviewSkippedDecidedEmptyMessage,
              ),
            )
          else if (failed)
            _failure(
              detail,
              searchable: searchable,
              openAtMount: openAtMount,
              busy: busy,
              searching: searching,
              compact: false,
            )
          else if (medium == MediaType.music)
            // No sentence: the rows under it are the ways out.
            EmptyState(
              glyph: WaxIcons.search,
              title: l10n.reviewNoCandidatesTitle,
            )
          else
            // A book is never searched for.
            const SizedBox.shrink()
        // A search that got no answer leaves the earlier candidates in
        // place, so the failure is said above them instead of letting them
        // read as what the search found.
        else if (failed && !detail.identifying && detail.status == 'pending')
          _failure(
            detail,
            searchable: searchable,
            openAtMount: openAtMount,
            busy: busy,
            searching: searching,
            compact: true,
          ),
        ReviewAnswers(
          detail: detail,
          medium: medium,
          pick: picked,
          onPick: (answer) => _pick(detail, answer),
          onUnofficial: (on) =>
              reviewMarkUnofficial(ref, widget.entryId, unofficial: on),
        ),
        // Under the answers, folded: a way out when none of them is right.
        if (searchable) ...<Widget>[
          const SizedBox(height: WaxSpace.s12),
          _IdentifySearch(
            key: ValueKey<String>(widget.entryId),
            entryId: widget.entryId,
            title: detail.title,
            stored: detail.identifyOverride,
            suggested: detail.suggested,
            open: _searchOpen,
            openAtMount: openAtMount,
            identifying: detail.identifying,
            // A track title names one track, so the server ignores it
            // on a unit of several. Not drawn where it would do
            // nothing.
            oneTrack: detail.trackCount == 1,
            askedFrom: _asked,
          ),
        ],
        const SizedBox(height: WaxSpace.s20),
        SectionHeader(title: l10n.reviewTracksTitle),
        FocusTraversalOrder(
          order: const NumericFocusOrder(_focusTable),
          child: _DiffTable(detail: detail, medium: medium, pick: picked),
        ),
      ],
    );
  }
}

/// What the decision that stands could not do, a line each, for as long as
/// it stands: the message that said it is gone by now, and an entry that
/// applied itself had none.
class _DecisionWarnings extends StatelessWidget {
  const _DecisionWarnings({required this.warnings});

  final List<String> warnings;

  @override
  Widget build(BuildContext context) {
    final style = WaxType.bodySmall.copyWith(
      color: WaxColors.of(context).textSecondary,
    );
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        WaxBanner(
          tone: WaxBannerTone.caution,
          message: context.l10n.reviewDecisionWarnings,
        ),
        const SizedBox(height: WaxSpace.s8),
        WaxProse.block(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            spacing: WaxSpace.s4,
            children: <Widget>[
              for (final warning in warnings) Text(warning, style: style),
            ],
          ),
        ),
      ],
    );
  }
}

/// The files of a unit that arrived matching what the library holds,
/// each with what it matched, named only where the reader may see it.
class _DuplicateWarning extends StatelessWidget {
  const _DuplicateWarning({required this.detail});

  final ReviewEntryDetail detail;

  /// How many files the warning names before counting the rest.
  static const _named = 3;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final flagged = <int>[
      for (var i = 0; i < detail.tracks.length; i++)
        if (detail.tracks[i].duplicate != null) i,
    ];
    final sameAudio = flagged.any(
      (i) => detail.tracks[i].duplicate!.kind == 'content',
    );
    // Only the same audio or the same recording id is a certainty; a
    // name or a sound alike may be another take.
    final certain = flagged.every(
      (i) => const {'content', 'id'}.contains(detail.tracks[i].duplicate!.kind),
    );
    final style = WaxType.bodySmall.copyWith(color: colors.textSecondary);
    return Semantics(
      identifier: SemanticsIds.reviewDuplicate,
      container: true,
      explicitChildNodes: true,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: <Widget>[
          WaxBanner(
            tone: WaxBannerTone.caution,
            message: certain
                ? l10n.reviewDuplicateTitle(flagged.length)
                : l10n.reviewDuplicateMaybeTitle(flagged.length),
          ),
          const SizedBox(height: WaxSpace.s8),
          for (final i in flagged.take(_named))
            Semantics(
              identifier: SemanticsIds.reviewDuplicateRow(i),
              container: true,
              child: Text(
                l10n.reviewDuplicateRow(
                  detail.tracks[i].path,
                  duplicateWhat(l10n, detail.tracks[i].duplicate!),
                ),
                style: style,
              ),
            ),
          if (flagged.length > _named)
            Text(
              l10n.libraryDeleteMoreFiles(flagged.length - _named),
              style: style,
            ),
          if (sameAudio) ...<Widget>[
            const SizedBox(height: WaxSpace.s4),
            Text(
              l10n.reviewDuplicateHelp,
              style: WaxType.caption.copyWith(color: colors.textTertiary),
            ),
          ],
        ],
      ),
    );
  }
}

/// Why an entry that asked to take its best match is waiting; null for a
/// reason this client does not know, which draws nothing.
String? _acceptBestWithheldText(AppLocalizations l10n, String reason) =>
    switch (reason) {
      'below-floor' => l10n.reviewAcceptBestWithheldBelowFloor,
      'ambiguous' => l10n.reviewAcceptBestWithheldAmbiguous,
      'no-candidates' => l10n.reviewAcceptBestWithheldNoCandidates,
      _ => null,
    };

/// The decision bar. Pinned under the scroll rather than in it: it is
/// what somebody came here to press, and a bar that scrolls away is a
/// bar that has to be hunted for on every entry.
class _ActionBar extends StatelessWidget {
  const _ActionBar({
    required this.detail,
    required this.answer,
    required this.busy,
    required this.busyBy,
    required this.onApprove,
    required this.onDecide,
    required this.onRevert,
  });

  final ReviewEntryDetail detail;

  /// The answer the entry shows picked, which Approve applies; null
  /// leaves Approve disabled.
  final ReviewAnswer? answer;

  /// Whether a decision is in flight, and which action's: that one draws
  /// busy and no other takes a press.
  final bool busy;
  final bool Function(String action) busyBy;
  final VoidCallback onApprove;
  final void Function(String action) onDecide;
  final VoidCallback onRevert;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final decided = detail.status != 'pending';
    // The server's word on whether the caller may take the decision back:
    // a skipped entry is reopened, any other reverted.
    final reopens = detail.revertible && detail.status == 'skipped';
    final reverts = detail.revertible && detail.status != 'skipped';
    // Discard leads only where a file is certainly the library's own:
    // the same audio or recording id, not a name or a sound alike.
    final held = detail.tracks.any(
      (t) => const {'content', 'id'}.contains(t.duplicate?.kind),
    );
    final staged = reviewMediumChangeable(detail.origin);
    final discard = WaxButton(
      label: l10n.reviewActionDiscard,
      kind: WaxButtonKind.destructive,
      semanticsId: SemanticsIds.reviewDiscard,
      busy: busyBy('discard'),
      onPressed: busy ? null : () => onDecide('discard'),
    );
    return WaxFootBar(
      child: Padding(
        padding: const EdgeInsets.all(WaxSpace.s12),
        child: decided
            ? Row(
                children: <Widget>[
                  Expanded(
                    child: Text(
                      // Worded, as the filter chips one screen back and
                      // the queue's rows are.
                      l10n.reviewDecidedStatus(reviewStatusLabel(l10n, detail)),
                      style: WaxType.label.copyWith(
                        color: colors.textSecondary,
                      ),
                    ),
                  ),
                  if (reverts)
                    WaxButton(
                      label: l10n.reviewActionRevert,
                      kind: WaxButtonKind.tonal,
                      semanticsId: SemanticsIds.reviewRevert,
                      busy: busyBy(_revertWork),
                      onPressed: busy ? null : onRevert,
                    ),
                  if (reopens)
                    WaxButton(
                      label: l10n.reviewActionReopen,
                      kind: WaxButtonKind.tonal,
                      semanticsId: SemanticsIds.reviewReopen,
                      busy: busyBy(_revertWork),
                      onPressed: busy ? null : onRevert,
                    ),
                ],
              )
            : Wrap(
                spacing: WaxSpace.s8,
                runSpacing: WaxSpace.s8,
                crossAxisAlignment: WrapCrossAlignment.center,
                children: <Widget>[
                  // Throwing the staged files away comes first when the
                  // library already holds them.
                  if (staged && held) discard,
                  WaxButton(
                    label: l10n.reviewActionApprove,
                    semanticsId: SemanticsIds.reviewApprove,
                    busy: busyBy(_approveWork),
                    onPressed: busy || answer == null ? null : onApprove,
                  ),
                  // Every file holds audio the library has, so no row can
                  // be picked and each joins an item as its copy.
                  if (reviewAllCopies(detail))
                    WaxButton(
                      label: l10n.reviewActionAddCopy,
                      kind: WaxButtonKind.tonal,
                      semanticsId: SemanticsIds.reviewAddCopy,
                      busy: busyBy('as-is'),
                      onPressed: busy ? null : () => onDecide('as-is'),
                    ),
                  WaxButton(
                    label: l10n.reviewActionSkip,
                    kind: WaxButtonKind.text,
                    semanticsId: SemanticsIds.reviewSkip,
                    busy: busyBy('skip'),
                    onPressed: busy ? null : () => onDecide('skip'),
                  ),
                  if (staged && !held) discard,
                ],
              ),
      ),
    );
  }
}

/// What an identifying entry says about where its job stands. Only a
/// running lookup spins: a queued one and one waiting to retry hold a
/// still glyph. A state this build does not know reads as running.
class _IdentifyingLine extends StatelessWidget {
  const _IdentifyingLine({required this.state});

  final String? state;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final (glyph, text) = switch (state) {
      'queued' => (WaxIcons.hourglass, l10n.reviewIdentifyingQueuedLong),
      'retrying' => (WaxIcons.refresh, l10n.reviewIdentifyingRetryingLong),
      _ => (null, l10n.reviewIdentifyingLong),
    };
    return Semantics(
      identifier: SemanticsIds.reviewIdentifyState,
      container: true,
      child: Row(
        children: <Widget>[
          if (glyph == null)
            const WaxSpinner()
          else
            WaxIcon(glyph, size: 16, color: colors.textSecondary),
          const SizedBox(width: WaxSpace.s8),
          Expanded(
            child: Text(
              text,
              style: WaxType.bodySmall.copyWith(color: colors.textSecondary),
            ),
          ),
        ],
      ),
    );
  }
}

/// Type what to search for when the files' tags are not what the
/// release is called. Folded under the answers, and open from the start
/// only when something is stored, which is the only way to see and undo
/// it.
class _IdentifySearch extends ConsumerStatefulWidget {
  const _IdentifySearch({
    super.key,
    required this.entryId,
    required this.title,
    required this.stored,
    required this.suggested,
    required this.open,
    required this.openAtMount,
    required this.identifying,
    required this.oneTrack,
    required this.askedFrom,
  });

  final String entryId;

  /// The entry's, if it has one.
  final String? title;

  /// Where a search from here is asked from: the view's own answer.
  final AskedFrom Function() askedFrom;

  /// What the last re-identify searched for; the fields open on it.
  final ReviewOverride? stored;

  /// What the matching parse read out of the source title. Fills the
  /// fields [stored] leaves empty, and says so above them: a guess
  /// offered as a starting point, not something anybody asserted.
  final ReviewOverride? suggested;

  /// Whether the fold is open, null until someone toggles it. Shared with
  /// the failure line above, which drops its own Search again while this
  /// one shows.
  final ValueNotifier<bool?> open;

  /// What the fold shows until [open] is set: whether an override was
  /// stored when it first showed, the only way to see and undo it.
  final bool openAtMount;

  /// Identification is running, so a second Search again would queue
  /// behind the first for no benefit.
  final bool identifying;

  /// The unit is a single file, so a track title is worth asking for.
  final bool oneTrack;

  @override
  ConsumerState<_IdentifySearch> createState() => _IdentifySearchState();
}

class _IdentifySearchState extends ConsumerState<_IdentifySearch>
    with AutomaticKeepAliveClientMixin {
  late final _artist = TextEditingController(text: _seedOf(widget, _artistOf))
    ..addListener(updateKeepAlive);
  late final _album = TextEditingController(text: _seedOf(widget, _albumOf))
    ..addListener(updateKeepAlive);
  late final _title = TextEditingController(text: _seedOf(widget, _titleOf))
    ..addListener(updateKeepAlive);
  bool get _open => widget.open.value ?? widget.openAtMount;

  /// Why the last search was refused, until the next is sent.
  String? _refusal;

  @override
  void initState() {
    super.initState();
    widget.open.addListener(_onOpenChanged);
  }

  void _onOpenChanged() {
    if (!mounted) return;
    setState(() {});
    updateKeepAlive();
  }

  /// Kept while scrolled away when open or edited: the list drops a row
  /// out of view, which would fold the search and reseed its fields.
  @override
  bool get wantKeepAlive =>
      _open ||
      _artist.text != _seedOf(widget, _artistOf) ||
      _album.text != _seedOf(widget, _albumOf) ||
      _title.text != _seedOf(widget, _titleOf);

  static String? _artistOf(ReviewOverride? o) => o?.artist;
  static String? _albumOf(ReviewOverride? o) => o?.album;
  static String? _titleOf(ReviewOverride? o) => o?.title;

  /// What one field opens on: the stored override wherever it has a
  /// value, the suggestion where it does not.
  static String _seedOf(
    _IdentifySearch w,
    String? Function(ReviewOverride?) of,
  ) {
    final stored = of(w.stored);
    if (stored != null && stored.isNotEmpty) return stored;
    return of(w.suggested) ?? '';
  }

  @override
  void didUpdateWidget(covariant _IdentifySearch oldWidget) {
    super.didUpdateWidget(oldWidget);
    _adopt(_artist, oldWidget, _artistOf);
    _adopt(_album, oldWidget, _albumOf);
    _adopt(_title, oldWidget, _titleOf);
  }

  /// Takes a value the server changed, into a field nobody has
  /// touched - read strictly as "still reads what it was last handed",
  /// because a refetch must never delete what somebody is typing.
  void _adopt(
    TextEditingController c,
    _IdentifySearch old,
    String? Function(ReviewOverride?) of,
  ) {
    final was = _seedOf(old, of);
    final now = _seedOf(widget, of);
    if (was == now || c.text != was) return;
    c.text = now;
  }

  @override
  void dispose() {
    widget.open.removeListener(_onOpenChanged);
    _artist.dispose();
    _album.dispose();
    _title.dispose();
    super.dispose();
  }

  /// Runs under the entry's lock, as a decision does: one pressed while
  /// the search is out is dropped, and so is a second search.
  Future<void> _search() {
    // The same gate the button carries: Enter is the keyboard's version
    // of pressing it, not a way around it.
    if (widget.identifying) return Future<void>.value();
    final l10n = context.l10n;
    final asked = widget.askedFrom();
    final title = widget.title;
    setState(() => _refusal = null);
    return ref.read(pendingActionsProvider.notifier).runAll(
      [
        PendingAction.reviewEntry(widget.entryId),
        PendingAction.reviewAction(widget.entryId, _searchWork),
      ],
      () async {
        try {
          await ref
              .read(reviewEntryProvider(widget.entryId).notifier)
              .reidentify(
                artist: _artist.text,
                album: _album.text,
                title: widget.oneTrack ? _title.text : '',
              );
          asked.settled(ShellChannel.review, _searchOf(widget.entryId));
        } on WaxDeckApiException catch (e) {
          // Names it typed, so the server's own refusal is what says which
          // of them it could not act on, under them while they are there.
          // Anything else is no word on them, and is kept.
          asked.refused(
            explainRefusal(l10n, e),
            about: NotificationKind.reviewQueue,
            location: WaxRoute.reviewEntry(widget.entryId),
            channel: ShellChannel.review,
            subject: _searchOf(widget.entryId),
            name: l10n.bellNameOf(
              title ?? l10n.reviewUntitled,
              l10n.reviewSearchAgain,
            ),
            inline: refusesInput(e) && mounted && _open && !asked.left
                ? (refusal) => setState(() => _refusal = refusal)
                : null,
          );
        }
      },
    );
  }

  @override
  Widget build(BuildContext context) {
    super.build(context);
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final pending = ref.watch(pendingActionsProvider);
    return Semantics(
      identifier: SemanticsIds.reviewIdentifyGroup,
      container: true,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          WaxButton(
            label: l10n.reviewSearchToggle,
            kind: WaxButtonKind.text,
            icon: _open ? WaxIcons.collapse : WaxIcons.forward,
            semanticsId: SemanticsIds.reviewIdentifyToggle,
            onPressed: () => widget.open.value = !_open,
          ),
          if (_open) ...<Widget>[
            const SizedBox(height: WaxSpace.s8),
            if (widget.stored == null && widget.suggested != null) ...<Widget>[
              Text(
                l10n.reviewSearchSuggested,
                style: WaxType.caption.copyWith(color: colors.textTertiary),
              ),
              const SizedBox(height: WaxSpace.s12),
            ],
            WaxTextField(
              label: l10n.reviewFieldArtist,
              controller: _artist,
              semanticsId: SemanticsIds.reviewIdentifyField('artist'),
              onSubmitted: (_) => _search(),
            ),
            const SizedBox(height: WaxSpace.s8),
            WaxTextField(
              label: l10n.reviewFieldAlbum,
              controller: _album,
              semanticsId: SemanticsIds.reviewIdentifyField('album'),
              onSubmitted: (_) => _search(),
            ),
            if (widget.oneTrack) ...<Widget>[
              const SizedBox(height: WaxSpace.s8),
              WaxTextField(
                label: l10n.reviewFieldTitle,
                controller: _title,
                semanticsId: SemanticsIds.reviewIdentifyField('title'),
                onSubmitted: (_) => _search(),
              ),
            ],
            const SizedBox(height: WaxSpace.s12),
            if (_refusal case final refusal?) ...<Widget>[
              SheetNote(refusal),
              const SizedBox(height: WaxSpace.s8),
            ],
            WaxButton(
              label: l10n.reviewSearchAgain,
              kind: WaxButtonKind.tonal,
              semanticsId: SemanticsIds.reviewIdentifySubmit,
              busy: pending.contains(
                PendingAction.reviewAction(widget.entryId, _searchWork),
              ),
              // Empty fields are a Search again too: that is how a
              // stored override is cleared and the plain derivation run.
              onPressed:
                  widget.identifying ||
                      pending.contains(
                        PendingAction.reviewEntry(widget.entryId),
                      )
                  ? null
                  : _search,
            ),
          ],
        ],
      ),
    );
  }
}

class _Header extends StatelessWidget {
  const _Header({required this.detail, this.onClose});

  final ReviewEntryDetail detail;
  final VoidCallback? onClose;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final submitter = detail.uploadedByName;
    return Row(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        Expanded(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              Text(
                detail.title ?? l10n.reviewUntitled,
                style: WaxType.titleEntity.copyWith(color: colors.textPrimary),
              ),
              if (detail.artist != null)
                Text(
                  detail.artist!,
                  style: WaxType.body.copyWith(color: colors.textSecondary),
                ),
              const SizedBox(height: WaxSpace.s4),
              Text(
                submitter == null || submitter.isEmpty
                    ? l10n.reviewHeaderFacts(
                        detail.trackCount,
                        reviewOriginLabel(l10n, detail.origin),
                      )
                    : l10n.reviewHeaderFactsBy(
                        detail.trackCount,
                        reviewOriginLabel(l10n, detail.origin),
                        submitter,
                      ),
                style: WaxType.caption.copyWith(color: colors.textTertiary),
              ),
              // The way back to where the files came from. The origin
              // line named the upload and stopped there, and the uploads
              // screen has linked forward to its entry all along - so
              // this was the one direction a curator had to navigate by
              // hand, from the surface they are actually standing on.
              // The sessions list rather than one session: the entry
              // carries no upload id, and the list is where a batch's
              // several sessions are together anyway.
              if (detail.origin == 'upload')
                Padding(
                  padding: const EdgeInsets.only(top: WaxSpace.s4),
                  child: WaxButton(
                    label: l10n.reviewOpenUploads,
                    kind: WaxButtonKind.text,
                    semanticsId: SemanticsIds.reviewOpenUploads,
                    onPressed: () => context.go(WaxRoute.uploads),
                  ),
                ),
            ],
          ),
        ),
        if (onClose != null)
          WaxIconButton(
            glyph: WaxIcons.close,
            label: l10n.reviewPaneClose,
            semanticsId: SemanticsIds.reviewPaneClose,
            onPressed: onClose,
          ),
      ],
    );
  }
}

/// The diff: one row per local file, what it reads now beside what the
/// answer picked would make it read, then the release tracks missing
/// locally. Columns rather than a [WaxTable]: which line faces which is
/// the whole content. Below [minWidth] each row stacks the two instead,
/// so nothing is read by scrolling sideways.
class _DiffTable extends StatelessWidget {
  const _DiffTable({
    required this.detail,
    required this.medium,
    required this.pick,
  });

  final ReviewEntryDetail detail;

  /// What the entry is imported as.
  final MediaType medium;

  /// What the entry shows picked, which the Proposed column previews. No
  /// answer leaves the column empty.
  final ReviewPick pick;

  /// What the two columns and the row menu need side by side before the
  /// header stops reading. Below it each row stacks its two values.
  static const minWidth = 420.0;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final proposal = _TableProposal.of(detail, pick.answer);
    final missing = proposal.missingTitles;
    return Container(
      decoration: BoxDecoration(
        borderRadius: WaxRadius.card,
        border: Border.all(
          color: colors.hairline,
          width: ReviewEntryView._tableBorder,
        ),
      ),
      clipBehavior: Clip.antiAlias,
      // Measured inside the border, the width the rows are laid out at.
      child: LayoutBuilder(
        builder: (context, constraints) {
          final stacked = constraints.maxWidth < minWidth;
          return Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: <Widget>[
              _headerRow(l10n, colors, stacked),
              ..._fileRows(l10n, colors, proposal, stacked),
              // A band, not a caption. The two groups sat in one
              // bordered box with nothing between them, so the rows
              // for tracks nobody has ran straight on from the rows
              // for the files that are here and read as more of them.
              //
              // Worded by the same distinction the rows are: a
              // one-file unit is not charged for the rest of the
              // release, and a band announcing eleven files missing
              // over eleven neutral "on the release" rows would read
              // as a perfect match rejected.
              if (missing.isNotEmpty)
                _bandRow(
                  detail.tracks.length == 1
                      ? l10n.reviewDiffOnReleaseBand(missing.length)
                      : l10n.reviewDiffMissingBand(missing.length),
                  colors,
                  semanticsId: SemanticsIds.diffMissingBand,
                ),
              for (var i = 0; i < missing.length; i++)
                _MissingRow(
                  index: i,
                  title: missing[i],
                  // A one-file unit is not charged for these and the
                  // rest of the release is context, not absence - so
                  // the rows must not read as a wall of defects.
                  contextOnly: detail.tracks.length == 1,
                  // Restarted under the band, as the table's own rows
                  // restart under its header.
                  striped: i.isOdd,
                  stacked: stacked,
                ),
            ],
          );
        },
      ),
    );
  }

  /// One row per file. Where the files carry more than one disc number,
  /// or the release picked spans discs, the rows group under a band per
  /// disc, numbered within it: by each file's own disc where the files
  /// carry several, else by the disc the release puts it on. A file with
  /// no disc leads, under no band, and a value whose disc differs from
  /// its row's band names its own.
  Iterable<Widget> _fileRows(
    AppLocalizations l10n,
    WaxColors colors,
    _TableProposal proposal,
    bool stacked,
  ) sync* {
    final tracks = detail.tracks;
    final byOwnDisc = {for (final t in tracks) ?_known(t.discNo)}.length > 1;
    final banded = byOwnDisc || proposal.spansDiscs;
    int? bandOf(int i) => !banded
        ? null
        : byOwnDisc
        ? _known(tracks[i].discNo)
        : proposal.discOf(i) ?? _known(tracks[i].discNo);
    // Stable: within a disc the files keep the order the server sent.
    final order = [for (var i = 0; i < tracks.length; i++) i]
      ..sort((a, b) {
        final byDisc = (bandOf(a) ?? 0).compareTo(bandOf(b) ?? 0);
        return byDisc != 0 ? byDisc : a.compareTo(b);
      });
    int? band;
    var stripe = 0;
    for (final i in order) {
      final disc = bandOf(i);
      if (disc != null && disc != band) {
        yield _bandRow(l10n.reviewDiffDisc(disc), colors);
        // Restarted under each band, as under the header.
        stripe = 0;
      }
      band = disc;
      final own = _known(tracks[i].discNo);
      final proposed = proposal.discOf(i);
      yield _TrackDiffRow(
        // By file, so a band reorder moves each row's node with it.
        key: ValueKey<String>(SemanticsIds.diffRow(i)),
        index: i,
        track: tracks[i],
        proposed: proposal.files[i],
        currentDisc: banded && own != disc ? own : null,
        proposedDisc: banded && proposed != disc ? proposed : null,
        striped: stripe.isOdd,
        pending: detail.status == 'pending',
        stacked: stacked,
      );
      stripe++;
    }
  }

  /// A full-width strip that names the group under it, on the header's
  /// own surface so the two read as the same kind of thing.
  Widget _bandRow(String label, WaxColors colors, {String? semanticsId}) =>
      Semantics(
        identifier: semanticsId,
        container: true,
        child: Container(
          color: colors.surface2,
          padding: const EdgeInsets.symmetric(
            horizontal: WaxSpace.s12,
            vertical: WaxSpace.s8,
          ),
          child: Text(
            label,
            style: WaxType.overline.copyWith(color: colors.textSecondary),
          ),
        ),
      );

  Widget _headerRow(AppLocalizations l10n, WaxColors colors, bool stacked) {
    final style = WaxType.overline.copyWith(color: colors.textSecondary);
    final proposed = Text(l10n.reviewDiffProposed, style: style);
    return Container(
      color: colors.surface2,
      padding: const EdgeInsets.symmetric(
        horizontal: WaxSpace.s12,
        vertical: WaxSpace.s8,
      ),
      // Stacked as the rows are, so it says which line is which.
      child: _DiffCells(
        current: Text(l10n.reviewDiffCurrent, style: style),
        proposed: pick.unofficial
            ? Wrap(
                spacing: WaxSpace.s8,
                runSpacing: WaxSpace.s4,
                crossAxisAlignment: WrapCrossAlignment.center,
                children: <Widget>[
                  proposed,
                  Semantics(
                    identifier: SemanticsIds.reviewUnofficialTag,
                    container: true,
                    child: DomainBadge(
                      waxDomainOf(medium),
                      label: l10n.reviewDiffUnofficialTag,
                      compact: true,
                    ),
                  ),
                ],
              )
            : proposed,
        stacked: stacked,
      ),
    );
  }
}

/// A track or disc number as the API sends it, where 0 is untagged.
int? _known(int? number) => number != null && number > 0 ? number : null;

/// What the table proposes under the answer an entry shows picked: one
/// proposal per file, the release tracks no file matched, and whether
/// the release spans discs.
class _TableProposal {
  const _TableProposal({
    required this.files,
    this.missingTitles = const <String>[],
    this.spansDiscs = false,
  });

  /// [answer] on [detail]. Never a change the server will not make: the
  /// suggested name is the server's own reading of what the track becomes,
  /// never one worked out here.
  factory _TableProposal.of(ReviewEntryDetail detail, ReviewAnswer? answer) {
    final tracks = detail.tracks;
    final none = _TableProposal(
      files: List<_Proposed>.filled(tracks.length, const _NoProposal()),
    );
    switch (answer) {
      case null:
        return none;
      case ReviewCatalogAnswer(:final mbid):
        final release = detail.candidates
            .where((c) => c.mbid == mbid)
            .firstOrNull;
        if (release == null) return none;
        final pairings = <int, CandidatePairing>{
          for (final p in release.pairings) p.trackIndex: p,
        };
        final extra = release.extraTrackIndexes.toSet();
        final discs = {for (final p in release.pairings) ?_known(p.disc)};
        return _TableProposal(
          files: <_Proposed>[
            for (final (i, track) in tracks.indexed)
              if (extra.contains(i))
                const _ExtraFile()
              else if (pairings[i] case final p?)
                _heldBefore(track)
                    ? _Values.kept(track)
                    : _Values(
                        number: p.position,
                        total: p.trackTotal,
                        disc: p.disc,
                        title: p.title,
                        artist: _writtenArtist(release, p, track),
                      )
              else
                const _Unpaired(),
          ],
          missingTitles: release.missingTitles,
          spansDiscs: (release.mediaCount ?? 0) > 1 || discs.length > 1,
        );
      case ReviewDeliveredAnswer():
        return _TableProposal(
          files: <_Proposed>[for (final track in tracks) _Values.kept(track)],
        );
      case ReviewSuggestedAnswer():
        // The name is the entry's one track's: decided, the one it was
        // filed under. Any other file keeps what it reads.
        final name = detail.filedName ?? detail.suggestedName;
        return _TableProposal(
          files: <_Proposed>[
            for (final (i, track) in tracks.indexed)
              i != 0 || _heldBefore(track)
                  ? _Values.kept(track)
                  : _Values(
                      number: track.trackNo,
                      disc: track.discNo,
                      title: name?.title ?? track.title,
                      artist: name?.artist ?? track.artist,
                    ),
          ],
        );
    }
  }

  /// Whether [track] joins an item the library held before the entry,
  /// which no decision edits: a file joined to one, or one with the same
  /// audio as one that has no item of its own (staged, or held where it
  /// would have gone).
  static bool _heldBefore(ReviewTrack track) =>
      track.joined || (track.duplicate?.kind == 'content' && track.pid == null);

  /// The artist approving [release] writes on [track] through pairing
  /// [p]: the pairing's own, else on a compilation none (the file keeps
  /// its tag), else the release's.
  static String? _writtenArtist(
    ReviewCandidate release,
    CandidatePairing p,
    ReviewTrack track,
  ) => switch (p.artist) {
    final artist? when artist.isNotEmpty => artist,
    _ when release.compilation ?? false => track.artist,
    _ => release.artist,
  };

  /// Per file, by its index in the entry's tracks.
  final List<_Proposed> files;
  final List<String> missingTitles;
  final bool spansDiscs;

  /// The disc the answer puts file [index] on, null where it names none.
  int? discOf(int index) => switch (files[index]) {
    _Values(:final disc) => _known(disc),
    _ => null,
  };
}

/// What the table proposes for one file.
sealed class _Proposed {
  const _Proposed();
}

/// Nothing: no answer is picked, or the one picked has nothing to show.
final class _NoProposal extends _Proposed {
  const _NoProposal();
}

/// A file the release picked has no track for.
final class _ExtraFile extends _Proposed {
  const _ExtraFile();
}

/// A file the release picked paired with none of its tracks.
final class _Unpaired extends _Proposed {
  const _Unpaired();
}

/// What a file reads once the answer is applied.
final class _Values extends _Proposed {
  const _Values({
    required this.title,
    this.number,
    this.total,
    this.disc,
    this.artist,
  });

  /// What [track] reads now, unchanged.
  _Values.kept(ReviewTrack track)
    : this(
        number: track.trackNo,
        disc: track.discNo,
        title: track.title,
        artist: track.artist,
      );

  final String title;
  final int? number;

  /// How many tracks its disc holds, where the release picked says.
  final int? total;
  final int? disc;

  /// Null where the file is drawn with no artist of its own.
  final String? artist;
}

/// One line of the table: what a file reads now beside what it would
/// read, or above it when [stacked], and the column the row menu stands
/// in.
class _DiffCells extends StatelessWidget {
  const _DiffCells({
    required this.current,
    required this.proposed,
    required this.stacked,
    this.trailing,
  });

  final Widget current;

  /// Null leaves the Proposed side empty.
  final Widget? proposed;
  final bool stacked;
  final Widget? trailing;

  @override
  Widget build(BuildContext context) => Row(
    children: <Widget>[
      if (stacked)
        Expanded(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              current,
              // Set in from the current value, so the two read as a pair
              // and not as two files.
              if (proposed case final proposed?)
                Padding(
                  padding: const EdgeInsetsDirectional.only(
                    start: WaxSpace.s16,
                    top: WaxSpace.s4,
                  ),
                  child: proposed,
                ),
            ],
          ),
        )
      else ...<Widget>[
        Expanded(child: current),
        const SizedBox(width: WaxSpace.s8),
        Expanded(child: proposed ?? const SizedBox.shrink()),
      ],
      // The same token the header reserves for this column: the two are
      // one column, and the pane is narrow enough at the two-pane
      // threshold that a few pixels of drift between them shows as a
      // misaligned edge.
      SizedBox(width: WaxSpace.s40, child: trailing),
    ],
  );
}

class _TrackDiffRow extends StatelessWidget {
  const _TrackDiffRow({
    super.key,
    required this.index,
    required this.track,
    required this.proposed,
    required this.currentDisc,
    required this.proposedDisc,
    required this.striped,
    required this.pending,
    required this.stacked,
  });

  final int index;
  final ReviewTrack track;
  final _Proposed proposed;

  /// The disc each side names under its value, where it differs from the
  /// band the row sits under. Null names none.
  final int? currentDisc;
  final int? proposedDisc;
  final bool striped;
  final bool pending;
  final bool stacked;

  static String _numbered(
    AppLocalizations l10n,
    int? number,
    String title,
    String? artist,
  ) {
    final numbered = number == null
        ? title
        : l10n.reviewTrackNumbered('$number', title);
    return artist == null
        ? numbered
        : l10n.reviewTrackWithArtist(numbered, artist);
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    // A joined file's item was the library's before this entry, so its
    // editor is not this entry's to offer.
    final pid = track.joined ? null : track.pid;
    final duplicate = track.duplicate;
    final note = track.joined
        ? l10n.reviewJoinedChip
        : pending && duplicate != null
        ? duplicateKindLabel(l10n, duplicate.kind)
        : null;
    final current = Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        Text(
          _numbered(l10n, _known(track.trackNo), track.title, track.artist),
          style: WaxType.bodySmall.copyWith(color: colors.textPrimary),
        ),
        if (currentDisc case final disc?)
          Text(
            l10n.reviewDiffDisc(disc),
            style: WaxType.caption.copyWith(color: colors.textSecondary),
          ),
        if (note != null)
          Text(
            note,
            style: WaxType.caption.copyWith(
              color: track.joined ? colors.textTertiary : colors.error,
            ),
          ),
      ],
    );
    return Semantics(
      identifier: SemanticsIds.diffRow(index),
      container: true,
      child: Container(
        color: striped ? colors.surface1 : Colors.transparent,
        padding: const EdgeInsets.symmetric(
          horizontal: WaxSpace.s12,
          vertical: WaxSpace.s4,
        ),
        constraints: const BoxConstraints(minHeight: 36),
        child: _DiffCells(
          current: current,
          proposed: switch (proposed) {
            _NoProposal() => null,
            _ExtraFile() => Text(
              l10n.reviewDiffExtra,
              style: WaxType.bodySmall.copyWith(color: colors.error),
            ),
            _Unpaired() => Text(
              l10n.reviewDiffUnmatched,
              style: WaxType.bodySmall.copyWith(color: colors.textTertiary),
            ),
            final _Values values => _proposedValues(l10n, colors, values),
          },
          stacked: stacked,
          trailing: pid == null
              ? null
              : WaxMenuButton<String>(
                  glyph: WaxIcons.moreVertical,
                  label: l10n.reviewTrackMenu,
                  size: 16,
                  semanticsId: SemanticsIds.trackMenu(pid),
                  items: <WaxMenuItem<String>>[
                    WaxMenuItem<String>(
                      value: 'edit',
                      label: l10n.reviewEditMetadata,
                      glyph: WaxIcons.edit,
                      semanticsId: SemanticsIds.editMetadata(pid),
                    ),
                  ],
                  // An editor opened on one row, pushed so closing it
                  // returns to the entry being reviewed. The location
                  // still resolves for anyone who types it.
                  onSelected: (_) => context.push(WaxRoute.metadata(pid)),
                ),
        ),
      ),
    );
  }

  /// [values] as the file would read them, each value against the one it
  /// replaces: a change in the primary text colour, a value kept dimmed,
  /// so the eye goes to what the decision writes. Number, title and
  /// artist apart, inside the comparison's own wording, which the total
  /// beside the number is part of: the file's own has nothing to compare.
  Widget _proposedValues(
    AppLocalizations l10n,
    WaxColors colors,
    _Values values,
  ) {
    final changed = WaxType.bodySmall.copyWith(color: colors.textPrimary);
    final kept = WaxType.bodySmall.copyWith(color: colors.textTertiary);
    TextStyle styleOf(bool changes) => changes ? changed : kept;
    final number = _known(values.number);
    final total = _known(values.total);
    final artist = values.artist;
    // The wording laid out around stand-ins, then each stand-in replaced
    // by its value in its own style: a translation may put them anywhere.
    final numbered = number == null
        ? _titleMark
        : l10n.reviewTrackNumbered(
            total == null
                ? _numberMark
                : l10n.reviewTrackOfTotal(_numberMark, '$total'),
            _titleMark,
          );
    final shape = artist == null
        ? numbered
        : l10n.reviewTrackWithArtist(numbered, _artistMark);
    final spans = <InlineSpan>[];
    final words = StringBuffer();
    void endWords() {
      if (words.isEmpty) return;
      spans.add(TextSpan(text: words.toString(), style: kept));
      words.clear();
    }

    for (final char in shape.characters) {
      final (String, TextStyle)? value = switch (char) {
        _numberMark => ('$number', styleOf(number != _known(track.trackNo))),
        _titleMark => (values.title, styleOf(values.title != track.title)),
        _artistMark => (artist!, styleOf(artist != track.artist)),
        _ => null,
      };
      if (value == null) {
        words.write(char);
        continue;
      }
      endWords();
      spans.add(TextSpan(text: value.$1, style: value.$2));
    }
    endWords();
    final disc = proposedDisc;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        Text.rich(TextSpan(children: spans), style: kept),
        if (disc != null)
          Text(
            l10n.reviewDiffDisc(disc),
            style: WaxType.caption.copyWith(
              color: disc != _known(track.discNo)
                  ? colors.textPrimary
                  : colors.textTertiary,
            ),
          ),
      ],
    );
  }
}

/// Stand-ins for the values inside the comparison's wording, from the
/// private use area, which no translation types.
const _numberMark = '\u{E000}';
const _titleMark = '\u{E001}';
const _artistMark = '\u{E002}';

class _MissingRow extends StatelessWidget {
  const _MissingRow({
    required this.index,
    required this.title,
    required this.stacked,
    this.contextOnly = false,
    this.striped = false,
  });

  final int index;
  final String title;

  /// The zebra stripe, so these rows read as a table like the ones
  /// above rather than as an unbanded run of captions.
  final bool striped;

  /// True for a one-file unit, where the rest of the release is shown
  /// for orientation and costs the score nothing: a neutral caption
  /// instead of an error-coloured "missing".
  final bool contextOnly;
  final bool stacked;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return Semantics(
      identifier: SemanticsIds.diffMissing(index),
      container: true,
      child: Container(
        color: striped ? colors.surface1 : Colors.transparent,
        padding: const EdgeInsets.symmetric(
          horizontal: WaxSpace.s12,
          vertical: WaxSpace.s4,
        ),
        constraints: const BoxConstraints(minHeight: 36),
        child: _DiffCells(
          current: Text(
            contextOnly
                ? context.l10n.reviewDiffOnRelease
                : context.l10n.reviewDiffMissing,
            style: WaxType.bodySmall.copyWith(
              color: contextOnly ? colors.textSecondary : colors.error,
            ),
          ),
          proposed: Text(
            title,
            style: WaxType.bodySmall.copyWith(color: colors.textSecondary),
          ),
          stacked: stacked,
        ),
      ),
    );
  }
}
