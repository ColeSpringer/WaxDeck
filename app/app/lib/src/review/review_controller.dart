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

/// [entry]'s lifecycle state, worded; open the same way. Every server
/// outcome is here, not only the ones this client can ask for. An `as-is`
/// that filed the tracks under the suggested name says so: its status
/// alone reads as the tags kept unchanged.
String reviewStatusLabel(AppLocalizations l10n, ReviewEntry entry) =>
    switch (entry.status) {
      'pending' => l10n.reviewStatusPending,
      'applied' => l10n.reviewStatusApplied,
      'auto-applied' => l10n.reviewStatusAutoApplied,
      'as-is' when entry.filedName != null => l10n.reviewStatusSuggested,
      'as-is' => l10n.reviewStatusAsIs,
      'unofficial' => l10n.reviewStatusUnofficial,
      'skipped' => l10n.reviewStatusSkipped,
      'discarded' => l10n.reviewStatusDiscarded,
      'reverted' => l10n.reviewStatusReverted,
      final status => status,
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
    this.listing = 0,
  });

  final List<ReviewEntry> entries;
  final String? nextCursor;
  final bool loadingMore;

  /// Which listing [entries] are of: it moves each time the queue is read
  /// anew from its head (another filter, another account), never for a
  /// refresh in place, so an entry missing from rows of the same listing
  /// has left it.
  final int listing;

  /// True when the last page fetch failed. It flips back to false when the
  /// next fetch starts, so a listener sees each fresh failure as an edge.
  final bool loadError;

  bool get hasMore => nextCursor != null;
}

/// Pages the review queue with keyset cursors, filtered by lifecycle
/// state. A decision takes its rows off at once, then refetches the queue
/// and the stats so rows and chip counts stay in agreement.
///
/// A refetch is in place: the rows loaded are kept, so a pane open on an
/// entry far down the queue still has its neighbours once it is decided.
class ReviewQueueController extends AsyncNotifier<ReviewQueueState>
    with RefreshedInPlace<ReviewEntry, ReviewQueueState> {
  static const pageSize = 50;

  /// Whether the last page fetch failed.
  var _loadError = false;

  /// See [ReviewQueueState.listing].
  var _listing = 0;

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
    listing: _listing,
  );

  /// Nothing is shaped between this and the head read's rows: the mixin
  /// holds no rows while it reads.
  @override
  void startingOver() {
    _loadError = false;
    _listing++;
  }

  @override
  Future<PagedRows<ReviewEntry>> readRows({
    required int want,
    String? from,
    int? maxPages,
    bool Function()? stop,
  }) async {
    final repository = ref.read(repositoryProvider);
    final status = ref.read(reviewFilterProvider).status;
    final began = _decisions;
    final read = await walkRows(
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
    return _withoutDecidedSince(read, began);
  }

  /// How many times rows were dropped as decided, and when each entry
  /// was, counted so: a read begun before an entry's decision lands after
  /// it still holding the entry as it was.
  var _decisions = 0;
  final _decidedAt = <String, int>{};

  /// [read], begun when [_decisions] stood at [began], less the entries
  /// decided since. A decision before it began is in what it read, so
  /// those are forgotten: reads go one at a time, and none older is left.
  PagedRows<ReviewEntry> _withoutDecidedSince(
    PagedRows<ReviewEntry> read,
    int began,
  ) {
    _decidedAt.removeWhere((_, at) => at <= began);
    if (_decidedAt.isEmpty) return read;
    final rows = <ReviewEntry>[
      for (final row in read.rows)
        if (!_decidedAt.containsKey(row.id)) row,
    ];
    if (rows.length == read.rows.length) return read;
    return (rows: rows, nextCursor: read.nextCursor);
  }

  /// Takes [entryIds], just decided, off the rows at once, ahead of the
  /// read that brings the server's word on them, which a read already
  /// out when they were decided does not undo.
  void dropDecided(Iterable<String> entryIds) {
    final gone = entryIds.toSet();
    if (gone.isEmpty || !ref.mounted) return;
    _decisions++;
    for (final id in gone) {
      _decidedAt[id] = _decisions;
    }
    rewriteInPlace(
      (rows) => <ReviewEntry>[
        for (final row in rows)
          if (!gone.contains(row.id)) row,
      ],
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
    // Entries decided on their own page: taken at once while this queue
    // is watched, and otherwise here, before its rows are shown again.
    final decided = ref.read(reviewDecidedProvider.notifier);
    ref.listen(reviewDecidedProvider, (_, _) => dropDecided(decided.take()));
    dropDecided(decided.take());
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

  /// Reads the next page for rows a decision emptied with pages left (a
  /// bulk call that took every row loaded): what the queue holds is read
  /// on rather than shown as empty. Not once the read that reconciles the
  /// rows, which it waits for, has brought rows of its own.
  Future<void> loadPastEmptied() async {
    await loadMoreInPlace(
      started: () => _loadError = false,
      failed: () => _loadError = true,
      wanted: (held) => held.rows.isEmpty,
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

  /// Drops each of [decided] from the rows and reads the queue again, to
  /// reconcile, and each of them: a pane still showing one draws it
  /// decided.
  void _refresh(List<String> decided) {
    if (!ref.mounted) return;
    dropDecided(decided);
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

/// Entries decided on their own page, for the queue to drop. Filed here
/// rather than told through the queue's notifier: reading that flushes a
/// queue marked to read again, which on a phone nobody watches while the
/// page shows, and the read it starts is wasted. A paused queue hears
/// nothing filed, and empties the ledger as it next builds.
class ReviewDecidedLedger extends Notifier<int> {
  final _filed = <String>{};

  @override
  int build() => 0;

  void file(Iterable<String> entryIds) {
    _filed.addAll(entryIds);
    state++;
  }

  /// What is filed, which leaves the ledger.
  Set<String> take() {
    final filed = {..._filed};
    _filed.clear();
    return filed;
  }
}

final reviewDecidedProvider = NotifierProvider<ReviewDecidedLedger, int>(
  ReviewDecidedLedger.new,
);

/// Takes back what a bulk decision did. Not the queue's notifier, which an
/// Undo pressed elsewhere would have read a queue nobody watches.
class ReviewReverts {
  ReviewReverts(this._ref);

  final Ref _ref;

  /// Reverts or reopens each of [entryIds], reporting per-entry outcomes.
  /// The queue, the counts and each entry are read again.
  Future<List<ReviewBulkOutcome>> takeBack(List<String> entryIds) async {
    final writes = _ref.read(catalogWritesProvider);
    final outcomes = await _ref
        .read(repositoryProvider)
        .revertReviewBulk(entryIds);
    writes.landed();
    if (!_ref.mounted) return outcomes;
    for (final id in entryIds) {
      _ref.invalidate(reviewEntryProvider(id));
    }
    _readQueueAgain(_ref);
    return outcomes;
  }
}

final reviewRevertsProvider = Provider<ReviewReverts>(ReviewReverts.new);

/// Has the queue and the counts read again, for an entry decided or taken
/// back away from the queue. Through the ledger, not the queue's notifier:
/// reading that would build a queue nobody has open.
void _readQueueAgain(Ref ref) {
  ref.read(owedDepthsProvider).owe(reviewQueueProvider, CatalogRefresh.loaded);
  ref.invalidate(reviewQueueProvider);
  ref.invalidate(reviewStatsProvider);
  // See ReviewQueueController._refresh: home's banner rides these.
  ref.invalidate(pendingReviewCountProvider);
}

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
/// home mount that cannot read it. Read again for the user stream's
/// review markers (a fan-out of the binder's own) and the decision
/// paths' [_refresh]es, so an upload finishing or a decision landing
/// anywhere moves it. Keyed on the account as well: the repository moves
/// only with the server, so a same-server sign-in would otherwise show
/// the last account's count.
final pendingReviewCountProvider = FutureProvider<int>((ref) async {
  ref.watch(signedInAccountProvider);
  return (await ref.watch(repositoryProvider).getReviewStats()).pending;
}, retry: (_, _) => null);

/// One answer to what an entry is called: a row of the entry's list,
/// which Approve applies. Compared by value, so a row and the pick it
/// stands for are equal.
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

/// The entry's files with the tags they were delivered with.
final class ReviewDeliveredAnswer extends ReviewAnswer {
  const ReviewDeliveredAnswer();

  @override
  bool operator ==(Object other) => other is ReviewDeliveredAnswer;

  @override
  int get hashCode => (ReviewDeliveredAnswer).hashCode;

  @override
  String toString() => 'ReviewDeliveredAnswer()';
}

/// The row an entry has picked, null for none, and whether its switch
/// marks it an unofficial release. A catalogue release is never marked.
typedef ReviewPick = ({ReviewAnswer? answer, bool unofficial});

const ReviewPick _nothingPicked = (answer: null, unofficial: false);

/// What somebody picked on an entry. Read through [shown], which drops a
/// row the entry no longer offers. Shared because two
/// controls decide by it: the pane's Approve, and the queue's `a` on the
/// entry the pane shows. It belongs to the open entry: closing the pane
/// or moving to another drops it, so it never outlives the detail it was
/// made on.
class ReviewAnswerPick extends Notifier<ReviewPick> {
  ReviewAnswerPick(this.entryId);

  final String entryId;

  /// Whether somebody has used the entry since it was opened: scrolled by
  /// hand, tapped, typed, focused a field or pressed a key.
  bool get touched => _touched;
  var _touched = false;

  /// The candidates' ids in the order they were on screen as it was touched,
  /// null until then and for a search's answer to come.
  List<String>? _order;

  /// Keeps what the entry shows from here on: the order of its rows, and
  /// with it the pick, which is the first of them where nobody made one.
  void touch() {
    if (_touched) return;
    _touched = true;
    final entry = reviewEntryProvider(entryId);
    if (ref.exists(entry)) {
      if (ref.read(entry).value case final detail?) drawn(detail);
    }
  }

  /// What somebody picked that is no pick any more: a release the entry
  /// stopped offering, which coming back does not make one again, or
  /// anything a search they pressed since has answered over.
  ReviewAnswer? _gone;

  ReviewPick get _standing => _gone != null && state.answer == _gone
      ? (answer: null, unofficial: state.unofficial)
      : state;

  /// What [detail] shows picked, imported as [medium].
  ReviewPick shown(ReviewEntryDetail detail, MediaType medium) {
    final candidates = drawn(detail);
    return resolveReviewPick(detail, _standing, medium, candidates: candidates);
  }

  /// Takes the next candidates drawn as the answer to a search pressed here:
  /// its own best is first, and picked but for an unofficial entry, whose
  /// mark names no release.
  void answered() {
    _order = null;
    if (!state.unofficial) _gone = state.answer;
  }

  /// [detail]'s candidates in the order they are drawn. Untouched, its best
  /// is first, which is picked for somebody, then the rest as
  /// [reviewBestFirst] has them. Touched, each stays where it was and what arrives goes last,
  /// until the release picked is gone.
  List<ReviewCandidate> drawn(ReviewEntryDetail detail) {
    final best = reviewBestFirst(detail);
    if (!_touched) return best;
    final byId = {for (final c in best) c.mbid: c};
    final order = _order;
    final picked = switch (_standing.answer) {
      ReviewCatalogAnswer(:final mbid) => mbid,
      _ => order?.firstOrNull,
    };
    if (_standing.answer is ReviewCatalogAnswer && !byId.containsKey(picked)) {
      _gone = state.answer;
    }
    if (order == null || !byId.containsKey(picked)) {
      _order = byId.keys.toList();
      return best;
    }
    final kept = [
      for (final id in order)
        if (byId.containsKey(id)) id,
    ];
    _order = [
      ...kept,
      for (final id in byId.keys)
        if (!kept.contains(id)) id,
    ];
    return [for (final id in _order!) byId[id]!];
  }

  /// What was picked, null for nothing, as the unofficial mark went on, for
  /// taking it off to put back. Gone once a row is picked.
  ({ReviewAnswer? answer})? _before;

  @override
  ReviewPick build() => _nothingPicked;

  /// Picks [answer]. A release takes the unofficial mark off, and a name
  /// of the entry's own leaves it as it stands.
  void pick(ReviewAnswer answer) {
    touch();
    _gone = null;
    _before = null;
    state = (
      answer: answer,
      unofficial: state.unofficial && answer is! ReviewCatalogAnswer,
    );
  }

  /// Marks the entry unofficial under [own].
  void mark(ReviewAnswer own) {
    touch();
    _before = (answer: state.answer);
    state = (answer: own, unofficial: true);
  }

  /// Takes the mark off, which puts back what was picked before it unless a
  /// row was picked since.
  void unmark() {
    final before = _before;
    _before = null;
    state = (
      answer: before == null ? state.answer : before.answer,
      unofficial: false,
    );
  }
}

final reviewAnswerProvider = NotifierProvider.autoDispose
    .family<ReviewAnswerPick, ReviewPick, String>(ReviewAnswerPick.new);

/// [detail]'s candidates: its best first, then an album the library has that is
/// not it, which the server may offer last, then the rest as it has them.
List<ReviewCandidate> reviewBestFirst(ReviewEntryDetail detail) {
  final best = detail.best?.mbid;
  int place(ReviewCandidate c) => switch (c) {
    _ when c.mbid == best => 0,
    _ when c.inLibrary?.match == 'release' => 1,
    _ => 2,
  };
  return [
    for (var at = 0; at < 3; at++)
      for (final c in detail.candidates)
        if (place(c) == at) c,
  ];
}

/// The answers an entry's list offers, in order: each candidate, as
/// [candidates] orders them where they are drawn, the suggested name where
/// the entry offers one the track does not read already, then the tags
/// delivered. Imported as anything but music, only the last: a catalogue
/// release is music, and so is what the suggestion files.
List<ReviewAnswer> reviewAnswersOf(
  ReviewEntryDetail detail,
  MediaType medium, {
  List<ReviewCandidate>? candidates,
}) => <ReviewAnswer>[
  if (medium == MediaType.music) ...<ReviewAnswer>[
    for (final candidate in candidates ?? detail.candidates)
      ReviewCatalogAnswer(candidate.mbid),
    if (_offersSuggested(detail)) const ReviewSuggestedAnswer(),
  ],
  const ReviewDeliveredAnswer(),
];

bool _offersSuggested(ReviewEntryDetail detail) {
  final name = detail.suggestedName;
  if (name == null) return false;
  final track = detail.tracks.firstOrNull;
  return track == null ||
      _bare(name.title) != _bare(track.title) ||
      _bare(name.artist) != _bare(track.artist);
}

String _bare(String? value) => value?.trim() ?? '';

/// What the library already has of a candidate, worded; null for nothing,
/// and for a match this build does not know.
String? reviewInLibrarySaid(AppLocalizations l10n, CandidateInLibrary? held) =>
    switch (held?.match) {
      'release' => l10n.reviewInLibraryRelease,
      'edition' => l10n.reviewInLibraryEdition,
      'album' => l10n.reviewInLibraryAlbum,
      _ => null,
    };

/// How many of the entry's files are songs that album has already, worded
/// beside [reviewInLibrarySaid]; null for none.
String? reviewHeldTracksSaid(AppLocalizations l10n, CandidateInLibrary? held) =>
    held != null &&
        held.heldTracks > 0 &&
        reviewInLibrarySaid(l10n, held) != null
    ? l10n.reviewInLibraryHeld(held.heldTracks)
    : null;

/// The row the unofficial mark goes on where none of the entry's own is
/// picked: the suggested name where it is offered, else as delivered.
ReviewAnswer _ownAnswer(ReviewEntryDetail detail, MediaType medium) =>
    reviewAnswersOf(detail, medium).contains(const ReviewSuggestedAnswer())
    ? const ReviewSuggestedAnswer()
    : const ReviewDeliveredAnswer();

/// Whether every file is the same audio as an item the library holds:
/// each then joins that item as its copy, so no answer has anything to
/// land on, and an `as-is` decision adds the copy.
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

/// What [detail] shows picked. Pending, [picked] while its row can still
/// be picked. Else, marked unofficial, a name of the entry's own; else the
/// first of [candidates], as [ReviewAnswerPick.drawn] orders them, where one
/// can be picked, the tags delivered where they are the only answer, or
/// none, so music with no candidates waits for a pick. Decided, what the
/// decision took, which a revert takes back.
ReviewPick resolveReviewPick(
  ReviewEntryDetail detail,
  ReviewPick picked,
  MediaType medium, {
  List<ReviewCandidate>? candidates,
}) {
  if (detail.status != 'pending') return _decidedPick(detail, medium);
  if (reviewAllCopies(detail)) return _nothingPicked;
  if (picked.answer case final answer?
      when reviewAnswerPickable(detail, answer, medium)) {
    return picked;
  }
  if (picked.unofficial) {
    return (answer: _ownAnswer(detail, medium), unofficial: true);
  }
  if (medium != MediaType.music) {
    return (answer: const ReviewDeliveredAnswer(), unofficial: false);
  }
  if (detail.candidates.isEmpty || detail.identifying) return _nothingPicked;
  final first = (candidates ?? reviewBestFirst(detail)).first;
  return (answer: ReviewCatalogAnswer(first.mbid), unofficial: false);
}

ReviewPick _decidedPick(ReviewEntryDetail detail, MediaType medium) =>
    switch (detail.status) {
      'applied' || 'auto-applied' => (
        answer: switch (detail.appliedMbid) {
          final mbid? => ReviewCatalogAnswer(mbid),
          null => null,
        },
        unofficial: false,
      ),
      'as-is' || 'unofficial' => (
        answer: detail.filedName == null
            ? const ReviewDeliveredAnswer()
            : _ownAnswer(detail, medium),
        unofficial: detail.status == 'unofficial',
      ),
      _ => _nothingPicked,
    };

/// Whether [detail] draws the unofficial switch: pending, unless every
/// file is a copy and nothing is there to mark, and decided, where the
/// decision marked it.
bool reviewUnofficialShown(ReviewEntryDetail detail) =>
    detail.status == 'pending'
    ? !reviewAllCopies(detail)
    : detail.status == 'unofficial';

/// Turns the unofficial switch of [entryId]'s view on or off. On, a pick
/// that is no name of the entry's own moves to one, since a release's own
/// status says what it is. Off again, it goes back.
void reviewMarkUnofficial(
  WidgetRef ref,
  String entryId, {
  required bool unofficial,
}) {
  final detail = ref.read(reviewEntryProvider(entryId)).value;
  if (detail == null ||
      detail.status != 'pending' ||
      !reviewUnofficialShown(detail)) {
    return;
  }
  final notifier = ref.read(reviewAnswerProvider(entryId).notifier);
  if (!unofficial) return notifier.unmark();
  final medium = reviewEntryMedium(
    ref,
    entryId,
    detail.origin,
    detail.mediaType,
  );
  final shown = notifier.shown(detail, medium).answer;
  notifier.mark(
    shown == null || shown is ReviewCatalogAnswer
        ? _ownAnswer(detail, medium)
        : shown,
  );
}

/// The track of [detail] a rematch of it is asked for: the first still in
/// the library that is an item of the entry's own, not one it had. One takes
/// its whole album. Null where none is left, and for what is no music, which
/// is never matched.
String? reviewRematchTrack(ReviewEntryDetail detail) =>
    detail.mediaType != MediaType.music
    ? null
    : detail.tracks
          .where((t) => t.pid != null && !t.joined && !t.gone)
          .firstOrNull
          ?.pid;

/// How many files a discard of [detail] deletes: those that neither entered
/// the library nor joined an item of it, which a decision that failed part
/// way can have had some of.
int reviewDiscardedFiles(ReviewEntryDetail detail) => detail.tracks.isEmpty
    ? detail.trackCount
    : detail.tracks.where((t) => t.pid == null && !t.joined).length;

/// What a decision taking an answer sends.
typedef ReviewDecisionArgs = ({
  String action,
  String? candidateMbid,
  bool? useSuggested,
});

/// The decide request [answer] makes, marked [unofficial] or not. Every
/// path that decides by an answer maps it here: the pane's Approve, its
/// retry, and the keys on the entry a view shows. An unofficial release
/// says which of the entry's own names it takes, since the server files it
/// under the suggested one where nothing is said.
ReviewDecisionArgs reviewDecisionFor(
  ReviewAnswer answer, {
  bool unofficial = false,
}) => switch (answer) {
  ReviewCatalogAnswer(:final mbid) => (
    action: 'approve',
    candidateMbid: mbid,
    useSuggested: null,
  ),
  ReviewSuggestedAnswer() => (
    action: unofficial ? 'unofficial' : 'as-is',
    candidateMbid: null,
    useSuggested: true,
  ),
  ReviewDeliveredAnswer() => (
    action: unofficial ? 'unofficial' : 'as-is',
    candidateMbid: null,
    useSuggested: unofficial ? false : null,
  ),
};

/// What [action] decides on the entry [entryId] its view shows, read as it
/// is pressed: the bar's Approve, and the keys. For `approve` it is what
/// is picked, nothing while Approve is disabled. For `skip` it is a skip.
/// For `unofficial` it is Approve with the switch on: under the entry's
/// own name picked, and with a release or nothing picked under the one
/// the server files such an entry under. Null where it decides nothing,
/// which is also while the detail is not loaded or reads the entry
/// decided (it can before the queue row does). The page form's keys and
/// the queue's on the entry its pane shows both read this, so the two act
/// alike.
ReviewDecisionArgs? reviewKeyDecision(
  WidgetRef ref,
  String entryId,
  String action,
) {
  final detail = ref.read(reviewEntryProvider(entryId)).value;
  if (detail == null || detail.status != 'pending') return null;
  final (:answer, :unofficial) = ref
      .read(reviewAnswerProvider(entryId).notifier)
      .shown(
        detail,
        reviewEntryMedium(ref, entryId, detail.origin, detail.mediaType),
      );
  return switch (action) {
    'approve' when answer != null => reviewDecisionFor(
      answer,
      unofficial: unofficial,
    ),
    'skip' => (action: 'skip', candidateMbid: null, useSuggested: null),
    'unofficial' when reviewUnofficialShown(detail) => switch (answer) {
      null || ReviewCatalogAnswer() => (
        action: 'unofficial',
        candidateMbid: null,
        useSuggested: null,
      ),
      final own => reviewDecisionFor(own, unofficial: true),
    },
    _ => null,
  };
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
  final pick = ref.read(reviewAnswerProvider(entryId).notifier);
  final answers = reviewAnswersOf(
    detail,
    medium,
    candidates: pick.drawn(detail),
  );
  if (n < 1 || n > answers.length) return;
  final answer = answers[n - 1];
  if (!reviewAnswerPickable(detail, answer, medium)) return;
  pick.pick(answer);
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

  /// Decides this entry and returns the server's answer. Its row leaves
  /// the queue at once, and the detail, the queue, and the stats all
  /// refetch.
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
    _refresh(decided: true);
    return result;
  }

  /// Takes a decision back and returns the server's answer: what it changed
  /// is restored, and the entry waits in the queue again, or reads reverted
  /// where its files stay in the library.
  Future<ReviewDecideResult> revert() async {
    final writes = ref.read(catalogWritesProvider);
    final result = await ref
        .read(repositoryProvider)
        .revertReviewEntry(entryId);
    writes.landed();
    _refresh();
    return result;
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

  /// [decided] takes the entry's row off a queue that is there, through
  /// [reviewDecidedProvider]: the queue's notifier is never read here,
  /// since reading it builds a queue that is not there and starts the
  /// read of one marked to read again, which nobody may be watching.
  void _refresh({bool decided = false}) {
    if (!ref.mounted) return;
    if (decided && ref.exists(reviewQueueProvider)) {
      ref.read(reviewDecidedProvider.notifier).file([entryId]);
    }
    _readQueueAgain(ref);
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
