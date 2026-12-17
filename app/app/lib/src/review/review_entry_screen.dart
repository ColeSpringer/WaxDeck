import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../shell/async_box_face.dart';
import '../shell/async_face.dart';
import '../shell/navigation_history.dart';
import '../shell/pending_actions.dart';
import '../shell/router.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import '../uploads/uploads_controller.dart' show uploadTargetsProvider;
import '../uploads/uploads_screen.dart';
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
/// one gone elsewhere meanwhile keeps their screen.
Future<void> leaveDecided(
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
    return;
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
  /// from the screen all the same, so the revert says it worked.
  final bool leaving;

  /// The narrowest this reads at, which is what a caller drawing it
  /// beside something else has to leave it.
  ///
  /// The diff table's own minimum plus everything between it and the
  /// pane's edge: this body's padding on both sides and the table's
  /// border. Measured here rather than guessed by the caller, because
  /// the caller sizes the outer box and the table measures the inner
  /// one - and 34 pixels of difference is the whole gap between a table
  /// that fits and a table that brings back the horizontal scrollbar.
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

/// Whether a decided entry's outcome can be reverted.
bool reviewRevertible(String status) =>
    status == 'applied' || status == 'auto-applied';

/// Confirms a decision on [entryId] for a surface that moves off the
/// entry once it lands, which takes the decided bar and its Revert with
/// it: so the confirmation offers the undo, where the outcome has one.
/// [clearsBar] is false where the surface leaves with the entry.
///
/// Through [container] rather than a ref: the undo outlives the view
/// that offered it.
void showReviewDecided(
  ProviderContainer container,
  AppLocalizations l10n,
  String entryId,
  ReviewDecideResult decided, {
  bool clearsBar = true,
}) {
  final undo = reviewRevertible(decided.entry.status);
  final messenger = container.read(shellMessengerProvider)
    ..show(
      l10n.reviewDecidedCount(1),
      actionLabel: undo ? l10n.reviewUndo : null,
      onAction: undo
          ? () => unawaited(_undoDecision(container, l10n, entryId))
          : null,
      // One at a time: working down the queue raises one per entry, and
      // the newest undo is the one somebody reaches for, now rather than
      // behind a warning or an undone notice.
      channel: ShellChannel.review,
      interrupts: true,
      clearsBar: clearsBar,
      subject: entryId,
    );
  // The server's own words, each naming its file or field, in a message
  // of their own: the next confirmation replaces this one, not them.
  if (decided.warnings.isNotEmpty) messenger.show(decided.warnings.join('\n'));
}

/// The decided bar's Revert, for an entry the screen is leaving or has
/// left: it takes the entry's lock as that does, and holds the entry
/// while the revert runs, since an unwatched one is gone before its
/// refresh. It opens nothing: a reverted entry is decided for good.
///
/// The confirmation's undo however it is pressed, so the confirmation goes
/// as it goes when its own Undo is pressed.
Future<void> _undoDecision(
  ProviderContainer container,
  AppLocalizations l10n,
  String entryId,
) {
  container.read(shellMessengerProvider).withdraw(ShellChannel.review, entryId);
  return _revertDecided(container, l10n, entryId);
}

Future<void> _revertDecided(
  ProviderContainer container,
  AppLocalizations l10n,
  String entryId,
) => container.read(pendingActionsProvider.notifier).runAll(
  [
    PendingAction.reviewEntry(entryId),
    PendingAction.reviewAction(entryId, _revertWork),
  ],
  () async {
    final entry = container.listen(
      reviewEntryProvider(entryId).notifier,
      (_, _) {},
    );
    final messenger = container.read(shellMessengerProvider);
    try {
      await entry.read().revert();
    } on WaxDeckApiException catch (e) {
      messenger.show(explainError(l10n, e));
      return;
    } finally {
      entry.close();
    }
    // Said, since nothing on screen moves: the entry left it already. On no
    // channel, so a decision made while the revert was out keeps its
    // confirmation and this waits behind it.
    messenger.show(l10n.reviewUndone);
  },
);

class _ReviewEntryViewState extends ConsumerState<ReviewEntryView> {
  ReviewCandidate? _selectedCandidate(ReviewEntryDetail detail) {
    if (detail.candidates.isEmpty) return null;
    final chosen = ref.watch(selectedCandidateProvider(widget.entryId));
    return detail.candidates.where((c) => c.mbid == chosen).firstOrNull ??
        detail.candidates.first;
  }

  /// One decision at a time for the entry, shared with the queue's keys
  /// and its bulk decisions: a press while one runs is dropped rather than
  /// refused by the server.
  Future<void> _decide(String action, {String? candidateMbid}) =>
      _claim(action, () async {
        final l10n = context.l10n;
        final messenger = ref.read(shellMessengerProvider);
        final container = ProviderScope.containerOf(context, listen: false);
        final history = ref.read(waxHistoryProvider);
        final ReviewDecideResult decided;
        final detail = ref.read(reviewEntryProvider(widget.entryId)).value;
        try {
          decided = await ref
              .read(reviewEntryProvider(widget.entryId).notifier)
              .decide(
                action,
                candidateMbid: candidateMbid,
                mediaType: detail == null
                    ? null
                    : reviewDecisionMedium(
                        ref,
                        widget.entryId,
                        detail.origin,
                        detail.mediaType,
                        action,
                      ),
                useSuggested: reviewDecisionUseSuggested(
                  ref,
                  widget.entryId,
                  action,
                ),
              );
        } on WaxDeckApiException catch (e) {
          // A `conflict` names the file the library cannot take, which the
          // table's "something changed first" would hide.
          showRefusal(
            messenger,
            l10n,
            explainRefusal(l10n, e),
            refused: {widget.entryId: e.code},
            mounted: () => mounted,
            retry: (_) => _decide(action, candidateMbid: candidateMbid),
          );
          return;
        }
        final onDecided = widget.onDecided;
        if (onDecided == null) {
          // The server's own words: a warning names the file or the field
          // it is about, which no table sentence can.
          if (decided.warnings.isNotEmpty) {
            messenger.show(decided.warnings.join('\n'));
          }
          return;
        }
        showReviewDecided(
          container,
          l10n,
          widget.entryId,
          decided,
          clearsBar: !widget.leavesOnDecided,
        );
        if (mounted) {
          onDecided();
        } else {
          forgetDecided(history, [widget.entryId]);
        }
      });

  /// On an entry the screen is leaving, the confirmation's undo.
  Future<void> _revert() => widget.leaving
      ? _undoDecision(
          ProviderScope.containerOf(context, listen: false),
          context.l10n,
          widget.entryId,
        )
      : _claim(_revertWork, () async {
          final l10n = context.l10n;
          final messenger = ref.read(shellMessengerProvider);
          try {
            await ref
                .read(reviewEntryProvider(widget.entryId).notifier)
                .revert();
          } on WaxDeckApiException catch (e) {
            messenger.show(explainError(l10n, e));
          }
        });

  /// Runs [work] as the entry's [action], holding the entry's lock.
  Future<void> _claim(String action, Future<void> Function() work) =>
      ref.read(pendingActionsProvider.notifier).runAll([
        PendingAction.reviewEntry(widget.entryId),
        PendingAction.reviewAction(widget.entryId, action),
      ], work);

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
    final face = resolveAsyncFace(entry);
    // The skeleton between one entry and the next: a message clear of the
    // last one's buttons is kept there for these.
    return ShellMessageClearance.pending(
      pending: face is AsyncFaceWaiting,
      child: WaxFootedPane(
        // The shared face rather than a switch on the state's type: a read
        // Riverpod is retrying is a loading state carrying its error, which
        // a type switch drew as a skeleton for as long as the retries ran.
        body: AsyncBoxFace<ReviewEntryDetail>(
          state: entry,
          skeleton: SkeletonShape.detail,
          errorTitle: context.l10n.reviewEntryLoadError,
          onRetry: () => ref.invalidate(reviewEntryProvider(widget.entryId)),
          builder: _body,
        ),
        foot: switch (face) {
          // Working down the queue, each confirmation would otherwise lie
          // over the next entry's buttons.
          AsyncFaceLoaded(:final value) => ShellMessageClearance(
            child: _ActionBar(
              detail: value,
              candidate: _selectedCandidate(value),
              medium: _chosenMedium(value),
              media: _mediaOffered(value),
              onMedium: ref
                  .read(selectedMediumProvider(widget.entryId).notifier)
                  .select,
              busy: pending.contains(PendingAction.reviewEntry(widget.entryId)),
              busyBy: (action) => pending.contains(
                PendingAction.reviewAction(widget.entryId, action),
              ),
              useSuggested: ref.watch(useSuggestedProvider(widget.entryId)),
              onUseSuggested: ref
                  .read(useSuggestedProvider(widget.entryId).notifier)
                  .set,
              onDecide: _decide,
              onRevert: _revert,
            ),
          ),
          _ => null,
        },
      ),
    );
  }

  Widget _body(BuildContext context, ReviewEntryDetail detail) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final candidate = _selectedCandidate(detail);
    return ListView(
      padding: const EdgeInsets.all(ReviewEntryView._bodyPadding),
      children: <Widget>[
        _Header(detail: detail, onClose: widget.onClose),
        // Where the decision is made: what the library already holds
        // changes which decision is right.
        if (detail.status == 'pending' &&
            detail.tracks.any((t) => t.duplicate != null)) ...<Widget>[
          const SizedBox(height: WaxSpace.s16),
          _DuplicateWarning(detail: detail),
        ],
        if (detail.identifying) ...<Widget>[
          const SizedBox(height: WaxSpace.s16),
          Row(
            children: <Widget>[
              const WaxSpinner(),
              const SizedBox(width: WaxSpace.s8),
              Expanded(
                child: Text(
                  l10n.reviewIdentifyingLong,
                  style: WaxType.bodySmall.copyWith(
                    color: colors.textSecondary,
                  ),
                ),
              ),
            ],
          ),
        ],
        // Ungated on poor results: a right-looking guess can still be
        // the wrong release. Music only, because the identify worker
        // returns immediately for anything else, so the medium the switch
        // shows decides it.
        if (detail.status == 'pending' &&
            _chosenMedium(detail) == MediaType.music) ...<Widget>[
          const SizedBox(height: WaxSpace.s16),
          _IdentifySearch(
            key: ValueKey<String>(widget.entryId),
            entryId: widget.entryId,
            stored: detail.identifyOverride,
            suggested: detail.suggested,
            busy: detail.identifying,
            // A track title names one track, so the server ignores it
            // on a unit of several. Not drawn where it would do
            // nothing.
            oneTrack: detail.trackCount == 1,
          ),
        ],
        if (detail.status == 'pending' && detail.acceptBestWithheld != null)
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
        // dead end and an answer.
        if (detail.candidates.isEmpty)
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
          else
            EmptyState(
              glyph: WaxIcons.search,
              title: l10n.reviewNoCandidatesTitle,
              message: l10n.reviewNoCandidatesEmptyMessage,
            )
        else
          for (final c in detail.candidates)
            _CandidateTile(
              candidate: c,
              selected: c.mbid == candidate?.mbid,
              onTap: () => ref
                  .read(selectedCandidateProvider(widget.entryId).notifier)
                  .select(c.mbid),
            ),
        const SizedBox(height: WaxSpace.s20),
        SectionHeader(title: l10n.reviewTracksTitle),
        _DiffTable(detail: detail, candidate: candidate),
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

/// What the track reads filed under the suggested name, as the server
/// says: the artist and title where both are there, otherwise whichever
/// one is, and null where neither is.
String? _suggestedLine(AppLocalizations l10n, ReviewName? name) {
  final artist = name?.artist ?? '';
  final title = name?.title ?? '';
  if (artist.isEmpty && title.isEmpty) return null;
  if (artist.isEmpty) return title;
  if (title.isEmpty) return artist;
  return l10n.reviewUseSuggestedValue(artist, title);
}

/// The decision bar. Pinned under the scroll rather than in it: it is
/// what somebody came here to press, and a bar that scrolls away is a
/// bar that has to be hunted for on every entry.
class _ActionBar extends StatelessWidget {
  const _ActionBar({
    required this.detail,
    required this.candidate,
    required this.medium,
    required this.media,
    required this.onMedium,
    required this.busy,
    required this.busyBy,
    required this.useSuggested,
    required this.onUseSuggested,
    required this.onDecide,
    required this.onRevert,
  });

  final ReviewEntryDetail detail;
  final ReviewCandidate? candidate;

  /// The medium the entry will be imported as, and the switch's setter.
  final MediaType medium;
  final ValueChanged<MediaType> onMedium;

  /// What the switch offers; with one, the switch is left out.
  final List<MediaType> media;

  /// Whether a decision is in flight, and which action's: that one draws
  /// busy and no other takes a press.
  final bool busy;
  final bool Function(String action) busyBy;

  /// Whether Keep as is and Mark unofficial file the tracks under the
  /// entry's suggested artist and title, and its setter.
  final bool useSuggested;
  final ValueChanged<bool> onUseSuggested;
  final void Function(String action, {String? candidateMbid}) onDecide;
  final VoidCallback onRevert;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final decided = detail.status != 'pending';
    final revertible = reviewRevertible(detail.status);
    // Discard leads only where a file is certainly the library's own:
    // the same audio or recording id, not a name or a sound alike.
    final held = detail.tracks.any(
      (t) => const {'content', 'id'}.contains(t.duplicate?.kind),
    );
    // Every file holds audio the library has, so each joins an item as
    // its copy: metadata has nothing to land on, and as-is is the copy.
    final allCopies =
        detail.tracks.isNotEmpty &&
        detail.tracks.every((t) => t.duplicate?.kind == 'content');
    final staged = reviewMediumChangeable(detail.origin);
    final suggested = detail.suggested;
    // A MusicBrainz release is music: the server refuses approving a unit
    // as an audiobook, so the entry does not offer it.
    final audiobook = medium == MediaType.audiobook;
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
                      l10n.reviewDecidedStatus(
                        reviewStatusLabel(l10n, detail.status),
                      ),
                      style: WaxType.label.copyWith(
                        color: colors.textSecondary,
                      ),
                    ),
                  ),
                  if (revertible)
                    WaxButton(
                      label: l10n.reviewActionRevert,
                      kind: WaxButtonKind.tonal,
                      semanticsId: SemanticsIds.reviewRevert,
                      busy: busyBy(_revertWork),
                      onPressed: busy ? null : onRevert,
                    ),
                ],
              )
            : Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: <Widget>[
                  if (suggested != null && !audiobook) ...<Widget>[
                    WaxSettingRow(
                      title: l10n.reviewUseSuggested,
                      control: WaxSwitch(
                        label: l10n.reviewUseSuggested,
                        value: useSuggested,
                        semanticsId: SemanticsIds.reviewUseSuggested,
                        onChanged: busy ? null : onUseSuggested,
                      ),
                    ),
                    if (_suggestedLine(l10n, detail.suggestedName)
                        case final line?)
                      Padding(
                        padding: const EdgeInsets.fromLTRB(
                          WaxSpace.s4,
                          0,
                          WaxSpace.s4,
                          WaxSpace.s8,
                        ),
                        child: Text(
                          line,
                          style: WaxType.bodySmall.copyWith(
                            color: colors.textSecondary,
                          ),
                        ),
                      ),
                  ],
                  Wrap(
                    spacing: WaxSpace.s8,
                    runSpacing: WaxSpace.s8,
                    crossAxisAlignment: WrapCrossAlignment.center,
                    children: <Widget>[
                      if (staged && media.length > 1)
                        WaxSegmented(
                          label: l10n.reviewMedium,
                          semanticsId: SemanticsIds.reviewMedium,
                          selected: medium.wireName,
                          onSelect: busy
                              ? null
                              : (name) => onMedium(
                                  MediaType.values.firstWhere(
                                    (t) => t.wireName == name,
                                  ),
                                ),
                          segments: <WaxSegment>[
                            for (final type in media)
                              WaxSegment(
                                name: type.wireName,
                                label: switch (type) {
                                  MediaType.audiobook =>
                                    l10n.reviewMediumAudiobook,
                                  _ => l10n.reviewMediumMusic,
                                },
                                semanticsId: SemanticsIds.reviewMediumOption(
                                  type.wireName,
                                ),
                              ),
                          ],
                        ),
                      // Throwing the staged files away comes first when the
                      // library already holds them.
                      if (staged && held) discard,
                      if (!audiobook)
                        WaxButton(
                          label: l10n.reviewActionApprove,
                          semanticsId: SemanticsIds.reviewApprove,
                          busy: busyBy('approve'),
                          onPressed: busy || candidate == null || allCopies
                              ? null
                              : () => onDecide(
                                  'approve',
                                  candidateMbid: candidate!.mbid,
                                ),
                        ),
                      if (allCopies)
                        WaxButton(
                          label: l10n.reviewActionAddCopy,
                          kind: WaxButtonKind.tonal,
                          semanticsId: SemanticsIds.reviewAddCopy,
                          busy: busyBy('as-is'),
                          onPressed: busy ? null : () => onDecide('as-is'),
                        )
                      else
                        WaxButton(
                          label: l10n.reviewActionAsIs,
                          kind: WaxButtonKind.tonal,
                          semanticsId: SemanticsIds.reviewAsIs,
                          busy: busyBy('as-is'),
                          onPressed: busy ? null : () => onDecide('as-is'),
                        ),
                      WaxButton(
                        label: l10n.reviewActionUnofficial,
                        kind: WaxButtonKind.tonal,
                        semanticsId: SemanticsIds.reviewUnofficial,
                        busy: busyBy('unofficial'),
                        onPressed: busy || allCopies
                            ? null
                            : () => onDecide('unofficial'),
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
                ],
              ),
      ),
    );
  }
}

/// Type what to search for when the files' tags are not what the
/// release is called. Open from the start when something is stored,
/// which is the only way to see and undo it.
class _IdentifySearch extends ConsumerStatefulWidget {
  const _IdentifySearch({
    super.key,
    required this.entryId,
    required this.stored,
    required this.suggested,
    required this.busy,
    required this.oneTrack,
  });

  final String entryId;

  /// What the last re-identify searched for; the fields open on it.
  final ReviewOverride? stored;

  /// What the matching parse read out of the source title. Fills the
  /// fields [stored] leaves empty, and says so above them: a guess
  /// offered as a starting point, not something anybody asserted.
  final ReviewOverride? suggested;

  /// Identification is running, so a second Search again would queue
  /// behind the first for no benefit.
  final bool busy;

  /// The unit is a single file, so a track title is worth asking for.
  final bool oneTrack;

  @override
  ConsumerState<_IdentifySearch> createState() => _IdentifySearchState();
}

class _IdentifySearchState extends ConsumerState<_IdentifySearch> {
  late final _artist = TextEditingController(text: _seedOf(widget, _artistOf));
  late final _album = TextEditingController(text: _seedOf(widget, _albumOf));
  late final _title = TextEditingController(text: _seedOf(widget, _titleOf));
  late bool _open = widget.stored != null || widget.suggested != null;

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
    _artist.dispose();
    _album.dispose();
    _title.dispose();
    super.dispose();
  }

  Future<void> _search() async {
    // The same gate the button carries: Enter is the keyboard's version
    // of pressing it, not a way around it.
    if (widget.busy) return;
    final l10n = context.l10n;
    final messenger = ref.read(shellMessengerProvider);
    try {
      await ref
          .read(reviewEntryProvider(widget.entryId).notifier)
          .reidentify(
            artist: _artist.text,
            album: _album.text,
            title: widget.oneTrack ? _title.text : '',
          );
    } on WaxDeckApiException catch (e) {
      // Names it typed, so the server's own refusal is what says which
      // of them it could not act on.
      messenger.show(explainRefusal(l10n, e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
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
            onPressed: () => setState(() => _open = !_open),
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
            WaxButton(
              label: l10n.reviewSearchAgain,
              kind: WaxButtonKind.tonal,
              semanticsId: SemanticsIds.reviewIdentifySubmit,
              // Empty fields are a Search again too: that is how a
              // stored override is cleared and the plain derivation run.
              onPressed: widget.busy ? null : _search,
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

class _CandidateTile extends StatelessWidget {
  const _CandidateTile({
    required this.candidate,
    required this.selected,
    required this.onTap,
  });

  final ReviewCandidate candidate;
  final bool selected;
  final VoidCallback onTap;

  String get _subtitle {
    final parts = [
      if (candidate.year != null) '${candidate.year}',
      if (candidate.label != null) candidate.label!,
      if (candidate.country != null) candidate.country!,
    ];
    return parts.join(', ');
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return Padding(
      padding: const EdgeInsets.only(bottom: WaxSpace.s8),
      child: WaxInkTappable(
        label: context.l10n.reviewCandidateSpoken(
          candidate.title,
          candidate.artist,
        ),
        semanticsId: SemanticsIds.candidate(candidate.mbid),
        selected: selected,
        borderRadius: WaxRadius.card,
        onPressed: onTap,
        color: selected ? colors.accentContainer : colors.surface1,
        child: Container(
          padding: const EdgeInsets.all(WaxSpace.s12),
          decoration: BoxDecoration(
            borderRadius: WaxRadius.card,
            border: Border.all(
              color: selected ? colors.accent : colors.hairline,
            ),
          ),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              Row(
                children: <Widget>[
                  Text(
                    context.waxL10n.percentOf(
                      reviewPercent(candidate.similarityPct),
                    ),
                    style: WaxType.monoData.copyWith(
                      color: selected
                          ? colors.onAccentContainer
                          : colors.accent,
                    ),
                  ),
                  const SizedBox(width: WaxSpace.s12),
                  Expanded(
                    child: Text(
                      context.l10n.reviewCandidateTitleLine(
                        candidate.title,
                        candidate.artist,
                      ),
                      style: WaxType.titleItem.copyWith(
                        color: selected
                            ? colors.onAccentContainer
                            : colors.textPrimary,
                      ),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                    ),
                  ),
                  if (selected)
                    WaxIcon(
                      WaxIcons.check,
                      size: 16,
                      color: colors.onAccentContainer,
                    ),
                ],
              ),
              if (_subtitle.isNotEmpty)
                Text(
                  _subtitle,
                  style: WaxType.caption.copyWith(
                    color: selected
                        ? colors.onAccentContainer
                        : colors.textTertiary,
                  ),
                ),
              if (candidate.components.isNotEmpty) ...<Widget>[
                const SizedBox(height: WaxSpace.s8),
                Wrap(
                  spacing: WaxSpace.s16,
                  runSpacing: WaxSpace.s4,
                  children: <Widget>[
                    for (final component in candidate.components)
                      _ComponentBar(component: component, selected: selected),
                  ],
                ),
              ],
            ],
          ),
        ),
      ),
    );
  }
}

/// One similarity component as a small labeled bar with its percentage
/// (100% means identical, so the bar shows 1 - distance).
class _ComponentBar extends StatelessWidget {
  const _ComponentBar({required this.component, required this.selected});

  final CandidateComponent component;
  final bool selected;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final closeness = (1 - component.distance).clamp(0.0, 1.0);
    final tint = selected ? colors.onAccentContainer : colors.textSecondary;
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: <Widget>[
        Text(component.name, style: WaxType.caption.copyWith(color: tint)),
        const SizedBox(width: WaxSpace.s4),
        SizedBox(width: 48, child: WaxProgressBar(value: closeness)),
        const SizedBox(width: WaxSpace.s4),
        Text(
          context.waxL10n.percentOf(reviewPercent(closeness * 100)),
          style: WaxType.monoData.copyWith(color: tint),
        ),
      ],
    );
  }
}

/// The side-by-side diff: one row per local file, then the candidate
/// tracks missing locally. Columns at every width rather than a
/// [WaxTable]: which line faces which is the whole content.
class _DiffTable extends StatelessWidget {
  const _DiffTable({required this.detail, required this.candidate});

  final ReviewEntryDetail detail;
  final ReviewCandidate? candidate;

  /// What the two columns and the row menu need before the header
  /// stops reading. Below it the scroller below takes over.
  static const minWidth = 420.0;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final pairings = <int, CandidatePairing>{
      for (final p in candidate?.pairings ?? const <CandidatePairing>[])
        p.trackIndex: p,
    };
    final extra = (candidate?.extraTrackIndexes ?? const <int>[]).toSet();
    return Container(
      decoration: BoxDecoration(
        borderRadius: WaxRadius.card,
        border: Border.all(
          color: colors.hairline,
          width: ReviewEntryView._tableBorder,
        ),
      ),
      clipBehavior: Clip.antiAlias,
      // Measured outside the scroll view, where the width is still
      // bounded: sizing to the window would lay the diff out at 1600
      // inside a 700-pixel pane and push Proposed off the edge.
      child: LayoutBuilder(
        builder: (context, constraints) => SingleChildScrollView(
          scrollDirection: Axis.horizontal,
          child: ConstrainedBox(
            constraints: BoxConstraints(
              minWidth: minWidth,
              maxWidth: constraints.maxWidth < minWidth
                  ? minWidth
                  : constraints.maxWidth,
            ),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: <Widget>[
                _headerRow(l10n, colors),
                for (var i = 0; i < detail.tracks.length; i++)
                  _TrackDiffRow(
                    index: i,
                    track: detail.tracks[i],
                    pairing: pairings[i],
                    extra: extra.contains(i),
                    striped: i.isOdd,
                    pending: detail.status == 'pending',
                  ),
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
                if ((candidate?.missingTitles.length ?? 0) > 0)
                  _bandRow(
                    detail.tracks.length == 1
                        ? l10n.reviewDiffOnReleaseBand(
                            candidate!.missingTitles.length,
                          )
                        : l10n.reviewDiffMissingBand(
                            candidate!.missingTitles.length,
                          ),
                    colors,
                  ),
                for (var i = 0; i < (candidate?.missingTitles.length ?? 0); i++)
                  _MissingRow(
                    index: i,
                    title: candidate!.missingTitles[i],
                    // A one-file unit is not charged for these and the
                    // rest of the release is context, not absence - so
                    // the rows must not read as a wall of defects.
                    contextOnly: detail.tracks.length == 1,
                    // Restarted under the band, as the table's own rows
                    // restart under its header.
                    striped: i.isOdd,
                  ),
              ],
            ),
          ),
        ),
      ),
    );
  }

  /// A full-width strip that names the group under it, on the header's
  /// own surface so the two read as the same kind of thing.
  Widget _bandRow(String label, WaxColors colors) => Semantics(
    identifier: SemanticsIds.diffMissingBand,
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

  Widget _headerRow(AppLocalizations l10n, WaxColors colors) {
    final style = WaxType.overline.copyWith(color: colors.textSecondary);
    return Container(
      color: colors.surface2,
      padding: const EdgeInsets.symmetric(
        horizontal: WaxSpace.s12,
        vertical: WaxSpace.s8,
      ),
      child: Row(
        children: <Widget>[
          Expanded(child: Text(l10n.reviewDiffCurrent, style: style)),
          const SizedBox(width: WaxSpace.s8),
          Expanded(child: Text(l10n.reviewDiffProposed, style: style)),
          const SizedBox(width: WaxSpace.s40),
        ],
      ),
    );
  }
}

class _TrackDiffRow extends StatelessWidget {
  const _TrackDiffRow({
    required this.index,
    required this.track,
    required this.pairing,
    required this.extra,
    required this.striped,
    required this.pending,
  });

  final int index;
  final ReviewTrack track;
  final CandidatePairing? pairing;
  final bool extra;
  final bool striped;
  final bool pending;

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
    final paired = pairing;
    // A joined file's item was the library's before this entry, so its
    // editor is not this entry's to offer.
    final pid = track.joined ? null : track.pid;
    final duplicate = track.duplicate;
    final note = track.joined
        ? l10n.reviewJoinedChip
        : pending && duplicate != null
        ? duplicateKindLabel(l10n, duplicate.kind)
        : null;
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
        child: Row(
          children: <Widget>[
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: <Widget>[
                  Text(
                    _numbered(l10n, track.trackNo, track.title, track.artist),
                    style: WaxType.bodySmall.copyWith(
                      color: colors.textPrimary,
                    ),
                  ),
                  if (note != null)
                    Text(
                      note,
                      style: WaxType.caption.copyWith(
                        color: track.joined
                            ? colors.textTertiary
                            : colors.error,
                      ),
                    ),
                ],
              ),
            ),
            const SizedBox(width: WaxSpace.s8),
            Expanded(
              child: extra
                  ? Text(
                      l10n.reviewDiffExtra,
                      style: WaxType.bodySmall.copyWith(color: colors.error),
                    )
                  : paired == null
                  ? Text(
                      l10n.reviewDiffUnmatched,
                      style: WaxType.bodySmall.copyWith(
                        color: colors.textTertiary,
                      ),
                    )
                  : Text(
                      _numbered(
                        l10n,
                        paired.position,
                        paired.title,
                        paired.artist,
                      ),
                      style: WaxType.bodySmall.copyWith(
                        color: colors.textSecondary,
                      ),
                    ),
            ),
            // The same token the header reserves for this column: the
            // two are one column, and the pane is narrow enough at the
            // two-pane threshold that a few pixels of drift between
            // them shows as a misaligned edge.
            SizedBox(
              width: WaxSpace.s40,
              child: pid == null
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
                      // An editor opened on one row, pushed so closing
                      // it returns to the entry being reviewed. The
                      // location still resolves for anyone who types it.
                      onSelected: (_) => context.push(WaxRoute.metadata(pid)),
                    ),
            ),
          ],
        ),
      ),
    );
  }
}

class _MissingRow extends StatelessWidget {
  const _MissingRow({
    required this.index,
    required this.title,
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
        child: Row(
          children: <Widget>[
            Expanded(
              child: Text(
                contextOnly
                    ? context.l10n.reviewDiffOnRelease
                    : context.l10n.reviewDiffMissing,
                style: WaxType.bodySmall.copyWith(
                  color: contextOnly ? colors.textSecondary : colors.error,
                ),
              ),
            ),
            const SizedBox(width: WaxSpace.s8),
            Expanded(
              child: Text(
                title,
                style: WaxType.bodySmall.copyWith(color: colors.textSecondary),
              ),
            ),
            const SizedBox(width: WaxSpace.s40),
          ],
        ),
      ),
    );
  }
}
