import 'dart:math' as math;

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_riverpod/misc.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import '../auth/auth_controller.dart';
import '../l10n/l10n.dart';
import '../providers.dart';
import '../sync/catalog_writes.dart';
import '../sync/refresh_in_place.dart';
import '../uploads/add_to_library.dart' show uploadableMediaTypes;
import '../uploads/uploads_controller.dart' show uploadTargetsProvider;

/// Lifecycle filter above the review list. Each value is a server-side
/// status, `decided` included, so pages come back full rather than
/// being thinned client-side.
enum ReviewFilter {
  pending('pending'),
  autoApplied('auto-applied'),
  decided('decided');

  const ReviewFilter(this.status);

  /// Server-side status filter. 'decided' is a server pseudo-status meaning
  /// "every entry that is not pending", so the queue never pages through a
  /// head of pending entries only to render nothing.
  final String? status;

  String labelOf(AppLocalizations l10n) => switch (this) {
    ReviewFilter.pending => l10n.reviewFilterPending,
    ReviewFilter.autoApplied => l10n.reviewFilterAutoApplied,
    ReviewFilter.decided => l10n.reviewFilterDecided,
  };
}

/// Where a unit came from, worded. The vocabulary is the server's and
/// open (`api/spec/review.yaml` calls it a string, not an enum), so a
/// token this build has no word for is drawn as it arrived.
String reviewOriginLabel(AppLocalizations l10n, String origin) =>
    switch (origin) {
      'upload' => l10n.reviewOriginUpload,
      'acquisition' => l10n.reviewOriginAcquisition,
      'scan' => l10n.reviewOriginScan,
      'rematch' => l10n.reviewOriginRematch,
      _ => origin,
    };

/// A similarity in whole percent: 100 only for an identical match, which
/// the server sends as exactly 100, and the floor of anything else, so a
/// near miss never reads as a match. The tolerance keeps a score summed
/// from weighted parts (57 arriving as 56.99999999999999) on its own
/// number.
int reviewPercent(double percent) {
  if (percent >= 100) return 100;
  if (percent <= 0) return 0;
  return math.min(99, (percent + 1e-9).floor());
}

/// An entry's lifecycle state, worded; open the same way. Every server
/// outcome is here, not only the ones this client can ask for.
String reviewStatusLabel(AppLocalizations l10n, String status) =>
    switch (status) {
      'pending' => l10n.reviewStatusPending,
      'applied' => l10n.reviewStatusApplied,
      'auto-applied' => l10n.reviewStatusAutoApplied,
      'as-is' => l10n.reviewStatusAsIs,
      'unofficial' => l10n.reviewStatusUnofficial,
      'skipped' => l10n.reviewStatusSkipped,
      'discarded' => l10n.reviewStatusDiscarded,
      'reverted' => l10n.reviewStatusReverted,
      _ => status,
    };

class ReviewFilterController extends Notifier<ReviewFilter> {
  @override
  ReviewFilter build() => ReviewFilter.pending;

  void select(ReviewFilter filter) => state = filter;
}

final reviewFilterProvider =
    NotifierProvider<ReviewFilterController, ReviewFilter>(
      ReviewFilterController.new,
    );

/// Accumulated pages of the review queue.
class ReviewQueueState {
  const ReviewQueueState({
    required this.entries,
    this.nextCursor,
    this.loadingMore = false,
    this.loadError = false,
  });

  final List<ReviewEntry> entries;
  final String? nextCursor;
  final bool loadingMore;

  /// True when the last page fetch failed. It flips back to false when the
  /// next fetch starts, so a listener sees each fresh failure as an edge.
  final bool loadError;

  bool get hasMore => nextCursor != null;
}

/// Pages the review queue with keyset cursors, filtered by lifecycle
/// state. Decisions refetch the queue and the stats so rows and chip
/// counts stay in agreement.
///
/// A refetch is in place: the rows loaded are kept, so a pane open on an
/// entry far down the queue still has its neighbours once it is decided.
class ReviewQueueController extends AsyncNotifier<ReviewQueueState>
    with RefreshedInPlace<ReviewEntry, ReviewQueueState> {
  static const pageSize = 50;

  /// Whether the last page fetch failed.
  var _loadError = false;

  @override
  ProviderBase<Object?> get self => reviewQueueProvider;

  @override
  int get pageRows => pageSize;

  @override
  int? get walkLimit => 1;

  @override
  Object rowKey(ReviewEntry row) => row.id;

  @override
  ReviewQueueState shape(
    PagedRows<ReviewEntry> held, {
    required bool loadingMore,
  }) => ReviewQueueState(
    entries: held.rows,
    nextCursor: held.nextCursor,
    loadingMore: loadingMore,
    loadError: _loadError,
  );

  @override
  void startingOver() => _loadError = false;

  @override
  Future<PagedRows<ReviewEntry>> readRows({
    required int want,
    String? from,
    int? maxPages,
    bool Function()? stop,
  }) {
    final repository = ref.read(repositoryProvider);
    final status = ref.read(reviewFilterProvider).status;
    return walkRows(
      (cursor) async {
        final page = await repository.listReviewQueue(
          status: status,
          cursor: cursor,
          limit: pageSize,
        );
        return (rows: page.entries, nextCursor: page.nextCursor);
      },
      want: want,
      from: from,
      maxPages: maxPages,
      stop: stop,
    );
  }

  @override
  Future<ReviewQueueState> build() {
    // Keyed on the account: the repository moves only with the server,
    // and the next account starts from its own first page. So does
    // another filter.
    final account = ref.watch(signedInAccountProvider);
    final filter = ref.watch(reviewFilterProvider);
    final repository = ref.watch(repositoryProvider);
    return buildInPlace(source: (account, filter, repository));
  }

  /// Fetches the next page and appends it. No-op while a fetch is
  /// running or once the last page was reached. A fetch that fails keeps
  /// the rows and flags the failure, which the screen surfaces as a
  /// transient notice; scrolling near the end again retries.
  Future<void> loadMore() async {
    await loadMoreInPlace(
      started: () => _loadError = false,
      failed: () => _loadError = true,
    );
  }

  /// Decides one entry and returns the server's answer: the entry as
  /// decided, and its warnings.
  Future<ReviewDecideResult> decide(
    String entryId,
    String action, {
    String? candidateMbid,
    MediaType? mediaType,
    bool? useSuggested,
  }) async {
    final writes = ref.read(catalogWritesProvider);
    final result = await ref
        .read(repositoryProvider)
        .decideReviewEntry(
          entryId,
          action: action,
          candidateMbid: candidateMbid,
          mediaType: mediaType?.wireName,
          useSuggested: useSuggested,
        );
    // A decision applied rewrites the items it was about.
    writes.landed();
    _refresh([entryId]);
    return result;
  }

  /// Applies one action to many entries, reporting per-entry outcomes.
  Future<List<ReviewBulkOutcome>> decideBulk(
    List<String> entryIds,
    String action,
  ) async {
    final writes = ref.read(catalogWritesProvider);
    final outcomes = await ref
        .read(repositoryProvider)
        .decideReviewBulk(entryIds, action: action);
    writes.landed();
    _refresh([
      for (final outcome in outcomes)
        if (outcome.ok) outcome.entryId,
    ]);
    return outcomes;
  }

  /// Reads the queue again, and each of [decided]: a pane showing one
  /// draws it decided now rather than once it is moved off.
  void _refresh(List<String> decided) {
    if (!ref.mounted) return;
    for (final id in decided) {
      ref.invalidate(reviewEntryProvider(id));
    }
    ref.invalidate(reviewStatsProvider);
    // Home's count must move with the decision, not wait for the user
    // stream: deciding the last entry and going home would otherwise
    // leave the banner standing over an empty queue.
    ref.invalidate(pendingReviewCountProvider);
    // A decision made here can be on any row loaded.
    owe(CatalogRefresh.loaded);
    ref.invalidateSelf();
  }
}

final reviewQueueProvider =
    AsyncNotifierProvider<ReviewQueueController, ReviewQueueState>(
      ReviewQueueController.new,
    );

/// Queue counters for the filter chips. Keyed on the account, as the
/// queue is.
final reviewStatsProvider = FutureProvider<ReviewStats>((ref) {
  ref.watch(signedInAccountProvider);
  return ref.watch(repositoryProvider).getReviewStats();
}, retry: retryUnlessRefused);

/// How many pending entries the caller can see.
///
/// Feeds home's review notice, which says "your additions are waiting
/// here", not the census: the stats count the caller's own scope, every
/// entry for an administrator and their own uploads' entries for
/// everybody else. Its own read rather than [reviewStatsProvider],
/// which retries: this is a decoration that renders as nothing on
/// failure, and the retry ladder would hammer the endpoint from every
/// home mount that cannot read it. Rides the user stream (the binder
/// invalidates it) and the decision paths' [_refresh]es, so an upload
/// finishing or a decision landing anywhere moves it. Keyed on the
/// account as well: the repository moves only with the server, so a
/// same-server sign-in would otherwise show the last account's count.
final pendingReviewCountProvider = FutureProvider<int>((ref) async {
  ref.watch(signedInAccountProvider);
  return (await ref.watch(repositoryProvider).getReviewStats()).pending;
}, retry: (_, _) => null);

/// One answer to what an entry is: a row of the entry's list, which
/// Approve applies. Compared by value, so a row and the pick it stands
/// for are equal.
sealed class ReviewAnswer {
  const ReviewAnswer();
}

/// A catalogue release, by its MusicBrainz id.
final class ReviewCatalogAnswer extends ReviewAnswer {
  const ReviewCatalogAnswer(this.mbid);

  final String mbid;

  @override
  bool operator ==(Object other) =>
      other is ReviewCatalogAnswer && other.mbid == mbid;

  @override
  int get hashCode => Object.hash(ReviewCatalogAnswer, mbid);

  @override
  String toString() => 'ReviewCatalogAnswer($mbid)';
}

/// The entry's track filed under its suggested name.
final class ReviewSuggestedAnswer extends ReviewAnswer {
  const ReviewSuggestedAnswer();

  @override
  bool operator ==(Object other) => other is ReviewSuggestedAnswer;

  @override
  int get hashCode => (ReviewSuggestedAnswer).hashCode;

  @override
  String toString() => 'ReviewSuggestedAnswer()';
}

/// An unofficial release: no catalogue lists it.
final class ReviewUnofficialAnswer extends ReviewAnswer {
  const ReviewUnofficialAnswer();

  @override
  bool operator ==(Object other) => other is ReviewUnofficialAnswer;

  @override
  int get hashCode => (ReviewUnofficialAnswer).hashCode;

  @override
  String toString() => 'ReviewUnofficialAnswer()';
}

/// The answer somebody picked on an entry, null before any. Read
/// through [resolveReviewAnswer], which drops a pick the entry no longer
/// offers. Shared because two controls decide by it: the pane's Approve,
/// and the queue's `a` on the entry the pane shows. It belongs to the
/// open entry: closing the pane or moving to another drops it, so it
/// never outlives the detail it was made on.
class ReviewAnswerPick extends Notifier<ReviewAnswer?> {
  ReviewAnswerPick(this.entryId);

  final String entryId;

  @override
  ReviewAnswer? build() => null;

  void pick(ReviewAnswer answer) => state = answer;
}

final reviewAnswerProvider = NotifierProvider.autoDispose
    .family<ReviewAnswerPick, ReviewAnswer?, String>(ReviewAnswerPick.new);

/// The answers an entry's list offers, in order: each candidate in rank
/// order, the suggested name where the entry offers one, then an
/// unofficial release. Imported as anything but music, only the last: a
/// catalogue release is music, and so is what the suggestion files.
List<ReviewAnswer> reviewAnswersOf(
  ReviewEntryDetail detail,
  MediaType medium,
) => <ReviewAnswer>[
  if (medium == MediaType.music) ...<ReviewAnswer>[
    for (final candidate in detail.candidates)
      ReviewCatalogAnswer(candidate.mbid),
    if (detail.suggested != null) const ReviewSuggestedAnswer(),
  ],
  const ReviewUnofficialAnswer(),
];

/// Whether every file is the same audio as an item the library holds:
/// each then joins that item as its copy, so no answer has anything to
/// land on and keeping it as is adds the copy.
bool reviewAllCopies(ReviewEntryDetail detail) =>
    detail.tracks.isNotEmpty &&
    detail.tracks.every((t) => t.duplicate?.kind == 'content');

/// Whether [answer] can be picked on [detail] imported as [medium]: a
/// pending entry offers it, not every file is a copy, and a catalogue
/// release is not one of a search being replaced (while identifying, the
/// candidates drawn belong to the last search).
bool reviewAnswerPickable(
  ReviewEntryDetail detail,
  ReviewAnswer answer,
  MediaType medium,
) =>
    detail.status == 'pending' &&
    !reviewAllCopies(detail) &&
    !(answer is ReviewCatalogAnswer && detail.identifying) &&
    reviewAnswersOf(detail, medium).contains(answer);

/// The answer [detail] shows picked. Pending, [picked] while it can still
/// be picked, else the best candidate where one can be, else none, so an
/// entry with no candidates waits for a pick. Decided, the answer the
/// decision took, which a revert takes back.
ReviewAnswer? resolveReviewAnswer(
  ReviewEntryDetail detail,
  ReviewAnswer? picked,
  MediaType medium,
) {
  if (detail.status != 'pending') return _decidedAnswer(detail);
  if (picked != null && reviewAnswerPickable(detail, picked, medium)) {
    return picked;
  }
  if (medium != MediaType.music ||
      detail.candidates.isEmpty ||
      detail.identifying ||
      reviewAllCopies(detail)) {
    return null;
  }
  return ReviewCatalogAnswer(detail.candidates.first.mbid);
}

ReviewAnswer? _decidedAnswer(ReviewEntryDetail detail) =>
    switch (detail.status) {
      'applied' || 'auto-applied' => switch (detail.appliedMbid) {
        final mbid? => ReviewCatalogAnswer(mbid),
        null => null,
      },
      'as-is' when detail.filedName != null => const ReviewSuggestedAnswer(),
      'unofficial' => const ReviewUnofficialAnswer(),
      _ => null,
    };

/// What a decision taking an answer sends.
typedef ReviewDecisionArgs = ({
  String action,
  String? candidateMbid,
  bool? useSuggested,
});

/// The decide request [answer] makes. Every path that decides by an
/// answer maps it here: the pane's Approve, its retry, and the queue's
/// `a` on the entry the pane shows. An unofficial release sends no
/// flag: the server files it under the suggested name wherever the
/// entry offers one.
ReviewDecisionArgs reviewDecisionFor(ReviewAnswer answer) => switch (answer) {
  ReviewCatalogAnswer(:final mbid) => (
    action: 'approve',
    candidateMbid: mbid,
    useSuggested: null,
  ),
  ReviewSuggestedAnswer() => (
    action: 'as-is',
    candidateMbid: null,
    useSuggested: true,
  ),
  ReviewUnofficialAnswer() => (
    action: 'unofficial',
    candidateMbid: null,
    useSuggested: null,
  ),
};

/// The answer the pane on [entryId] shows picked, read at the moment of
/// a decision; null while its detail is not loaded or reads the entry
/// decided, which is also when its Approve is not drawn. The detail can
/// read decided before the queue row does.
ReviewAnswer? reviewPaneAnswer(WidgetRef ref, String entryId) {
  final detail = ref.read(reviewEntryProvider(entryId)).value;
  if (detail == null || detail.status != 'pending') return null;
  return resolveReviewAnswer(
    detail,
    ref.read(reviewAnswerProvider(entryId)),
    reviewEntryMedium(ref, entryId, detail.origin, detail.mediaType),
  );
}

/// Picks the row numbered [n], from 1, of the list [entryId]'s view draws,
/// which is what the keys `1` to `9` do. A row the entry does not offer
/// for picking, or one past the end, takes no key.
void reviewPickNth(WidgetRef ref, String entryId, int n) {
  final detail = ref.read(reviewEntryProvider(entryId)).value;
  if (detail == null) return;
  final medium = reviewEntryMedium(
    ref,
    entryId,
    detail.origin,
    detail.mediaType,
  );
  final answers = reviewAnswersOf(detail, medium);
  if (n < 1 || n > answers.length) return;
  final answer = answers[n - 1];
  if (!reviewAnswerPickable(detail, answer, medium)) return;
  ref.read(reviewAnswerProvider(entryId).notifier).pick(answer);
}

/// The medium a staged entry is to be imported as, when the reviewer
/// changed it from the entry's own. Shared state because the pane's
/// buttons and the queue's keys both decide the entry.
class SelectedMedium extends Notifier<MediaType?> {
  SelectedMedium(this.entryId);

  final String entryId;

  @override
  MediaType? build() => null;

  void select(MediaType type) => state = type;
}

final selectedMediumProvider =
    NotifierProvider.family<SelectedMedium, MediaType?, String>(
      SelectedMedium.new,
    );

/// Whether an entry stages new files, which is what lets its medium
/// change before they are imported. A scanned or rematched entry's items
/// are already in the library, so their kind is not the review's to set.
bool reviewMediumChangeable(String origin) =>
    origin == 'upload' || origin == 'acquisition';

/// The media a staged entry's switch offers: its [own], plus what its
/// named library takes among [targets]. An entry naming no library, or
/// one [targets] does not hold, can be imported as either, as the server
/// takes it; null [targets] (not read yet) offers only its own.
List<MediaType> reviewMediaOffered(
  MediaType own,
  String? libraryPid,
  List<UploadTarget>? targets,
) {
  if (libraryPid == null || libraryPid.isEmpty) return uploadableMediaTypes;
  if (targets == null) return <MediaType>[own];
  final library = targets.where((t) => t.pid == libraryPid).firstOrNull;
  if (library == null) return uploadableMediaTypes;
  return <MediaType>[
    for (final type in uploadableMediaTypes)
      if (type == own || library.mediaTypes.contains(type)) type,
  ];
}

/// The media a loaded entry's switch offers: only its own once the server
/// reports the medium fixed (any file landed or was already in the
/// library), since it refuses another medium then; else
/// by its library. [targets] is asked for only when the library matters.
List<MediaType> reviewDetailMedia(
  ReviewEntryDetail detail,
  AsyncValue<List<UploadTarget>> Function() targets,
) {
  if (detail.mediumFixed) {
    return <MediaType>[detail.mediaType];
  }
  final library = detail.libraryPid;
  if (library == null || library.isEmpty) {
    return reviewMediaOffered(detail.mediaType, library, null);
  }
  final read = targets();
  return reviewMediaOffered(
    detail.mediaType,
    library,
    read.hasError ? const <UploadTarget>[] : read.value,
  );
}

/// The medium a decision on [entry] goes out with: what the reviewer
/// chose, else the entry's own. Null for an entry whose medium is not
/// changeable, and for skip and discard, which import nothing: those send
/// none.
MediaType? reviewDecisionMedium(
  WidgetRef ref,
  String entryId,
  String origin,
  MediaType own,
  String action,
) => reviewMediumChangeable(origin) && action != 'skip' && action != 'discard'
    ? reviewEntryMedium(ref, entryId, origin, own)
    : null;

/// The medium an entry reads as: the reviewer's choice for a staged one
/// while its switch still offers it, else its own. A choice made before a
/// file landed, or before its library's media changed, is dropped here, so
/// every path that decides an entry agrees; one the loaded detail cannot
/// vouch for is dropped too.
MediaType reviewEntryMedium(
  WidgetRef ref,
  String entryId,
  String origin,
  MediaType own,
) {
  if (!reviewMediumChangeable(origin)) return own;
  final chosen = ref.read(selectedMediumProvider(entryId));
  if (chosen == null || chosen == own) return own;
  final detail = ref.read(reviewEntryProvider(entryId)).value;
  if (detail == null) return own;
  final offered = reviewDetailMedia(
    detail,
    () => ref.read(uploadTargetsProvider),
  );
  return offered.contains(chosen) ? chosen : own;
}

/// One entry's full detail (tracks and candidates), with the decisions
/// that act on it.
class ReviewEntryController extends AsyncNotifier<ReviewEntryDetail> {
  ReviewEntryController(this.entryId);

  final String entryId;

  @override
  Future<ReviewEntryDetail> build() =>
      ref.watch(repositoryProvider).getReviewEntry(entryId);

  /// Decides this entry and returns the server's answer; the detail,
  /// the queue, and the stats all refetch.
  Future<ReviewDecideResult> decide(
    String action, {
    String? candidateMbid,
    MediaType? mediaType,
    bool? useSuggested,
  }) async {
    final writes = ref.read(catalogWritesProvider);
    final result = await ref
        .read(repositoryProvider)
        .decideReviewEntry(
          entryId,
          action: action,
          candidateMbid: candidateMbid,
          mediaType: mediaType?.wireName,
          useSuggested: useSuggested,
        );
    writes.landed();
    _refresh();
    return result;
  }

  /// Undoes a decision: the metadata it changed is restored and the
  /// entry is marked reverted, which is final. A skipped entry is
  /// reopened instead, pending again.
  Future<void> revert() async {
    final writes = ref.read(catalogWritesProvider);
    await ref.read(repositoryProvider).revertReviewEntry(entryId);
    writes.landed();
    _refresh();
  }

  /// Searches again, for the given values in place of the ones the
  /// entry's files claim. Passing nothing clears a stored override and
  /// re-runs the plain derivation.
  Future<void> reidentify({
    String? artist,
    String? album,
    String? title,
  }) async {
    await ref
        .read(repositoryProvider)
        .reidentifyReviewEntry(
          entryId,
          artist: artist,
          album: album,
          title: title,
        );
    _refresh();
  }

  void _refresh() {
    if (!ref.mounted) return;
    // Through the ledger, not the queue's notifier: reading that would
    // build a queue nobody has open.
    ref
        .read(owedDepthsProvider)
        .owe(reviewQueueProvider, CatalogRefresh.loaded);
    ref.invalidate(reviewQueueProvider);
    ref.invalidate(reviewStatsProvider);
    // See ReviewQueueController._refresh: home's banner rides these.
    ref.invalidate(pendingReviewCountProvider);
    ref.invalidateSelf();
  }
}

/// A refusal is final: an entry decided and filed away answers 404, and
/// retrying that would hold the pane on its skeleton for the backoff.
final reviewEntryProvider = AsyncNotifierProvider.autoDispose
    .family<ReviewEntryController, ReviewEntryDetail, String>(
      ReviewEntryController.new,
      retry: retryUnlessRefused,
    );

// The catalog libraries and their matching modes moved to
// `admin/admin_providers.dart` when the console gained a libraries
// screen: the review screen's matching menu is one reader of that state
// and the libraries table is the other, and two declarations of it would
// be two caches disagreeing about what a library is set to.
