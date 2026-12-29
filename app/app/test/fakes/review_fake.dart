import 'dart:async';

import 'package:waxdeck_api/waxdeck_api.dart';

import 'state.dart';

/// In-memory [ReviewApi] for `FakeRepository`.
mixin FakeReview on FakeRepositoryState implements ReviewApi {
  /// Full details by entry id; absent ids derive from the entry.
  final Map<String, ReviewEntryDetail> reviewEntryDetails = {};

  /// Thrown by the review endpoints when set.
  WaxDeckApiException? reviewError;

  final List<
    ({
      String entryId,
      String action,
      String? candidateMbid,
      String? mediaType,
      bool? useSuggested,
    })
  >
  decideReviewCalls = [];
  final List<String> revertedReviewEntryIds = [];

  /// Matching behavior by library pid; unset libraries answer the
  /// defaults (`auto`, singles off).
  final Map<String, LibraryMatching> matchingModes = {};

  ReviewEntry _reviewEntryById(String entryId) {
    return reviewEntries.firstWhere(
      (e) => e.id == entryId,
      orElse: () => throw const WaxDeckApiException(
        code: 'not-found',
        message: 'no such review entry',
        statusCode: 404,
      ),
    );
  }

  /// [revertible] as the server answers an administrator.
  ReviewEntry _withStatus(
    ReviewEntry e,
    String status, {
    bool revertible = false,
  }) => ReviewEntry(
    id: e.id,
    kind: e.kind,
    status: status,
    mediaType: e.mediaType,
    origin: e.origin,
    title: e.title,
    artist: e.artist,
    trackCount: e.trackCount,
    libraryPid: e.libraryPid,
    uploadedBy: e.uploadedBy,
    identifying: false,
    best: e.best,
    appliedMbid: e.appliedMbid,
    createdAt: e.createdAt,
    decidedAt: status == 'pending' ? null : DateTime.utc(2026, 7, 2),
    decidedBy: status == 'pending' ? null : 'admin',
    revertible: revertible,
  );

  static String _statusForAction(String action) => switch (action) {
    'approve' => 'applied',
    'skip' => 'skipped',
    'discard' => 'discarded',
    _ => action,
  };

  /// Whether the server lets an administrator take [status] back: every
  /// decision that changed the tracks, a skip, which reopens, and any `as-is`
  /// of an entry over files the library held already.
  static bool _revertible(String status, String kind, {bool? useSuggested}) =>
      switch (status) {
        'applied' || 'auto-applied' || 'unofficial' || 'skipped' => true,
        'as-is' => kind == 'match' || (useSuggested ?? false),
        _ => false,
      };

  /// Holds [listReviewQueue] until completed.
  Completer<void>? reviewQueueGate;

  @override
  Future<ReviewEntryPage> listReviewQueue({
    String? status,
    String? cursor,
    int? limit,
  }) async {
    await reviewQueueGate?.future;
    final error = reviewError;
    if (error != null) throw error;
    // `decided` is the server's pseudo-status: everything not pending.
    final filtered = switch (status) {
      null => reviewEntries,
      'decided' => reviewEntries.where((e) => e.status != 'pending').toList(),
      _ => reviewEntries.where((e) => e.status == status).toList(),
    };
    final start = cursor == null ? 0 : int.parse(cursor);
    final pageSize = limit ?? 50;
    final end = (start + pageSize).clamp(0, filtered.length);
    return ReviewEntryPage(
      entries: filtered.sublist(start.clamp(0, filtered.length), end),
      nextCursor: end < filtered.length ? '$end' : null,
    );
  }

  @override
  Future<ReviewEntryDetail> getReviewEntry(String entryId) async {
    final error = reviewError;
    if (error != null) throw error;
    final canned = reviewEntryDetails[entryId];
    if (canned != null) return canned;
    final e = _reviewEntryById(entryId);
    return ReviewEntryDetail(
      id: e.id,
      kind: e.kind,
      status: e.status,
      mediaType: e.mediaType,
      origin: e.origin,
      title: e.title,
      artist: e.artist,
      trackCount: e.trackCount,
      libraryPid: e.libraryPid,
      uploadedBy: e.uploadedBy,
      identifying: e.identifying,
      best: e.best,
      appliedMbid: e.appliedMbid,
      createdAt: e.createdAt,
      decidedAt: e.decidedAt,
      decidedBy: e.decidedBy,
      revertible: e.revertible,
    );
  }

  ReviewEntry _decide(String entryId, String action, {bool? useSuggested}) {
    final status = _statusForAction(action);
    final entry = _reviewEntryById(entryId);
    final updated = _withStatus(
      entry,
      status,
      revertible: _revertible(status, entry.kind, useSuggested: useSuggested),
    );
    reviewEntries = [
      for (final e in reviewEntries)
        if (e.id == entryId) updated else e,
    ];
    return updated;
  }

  @override
  Future<ReviewDecideResult> decideReviewEntry(
    String entryId, {
    required String action,
    String? candidateMbid,
    String? mediaType,
    bool? useSuggested,
  }) async {
    decideReviewCalls.add((
      entryId: entryId,
      action: action,
      candidateMbid: candidateMbid,
      mediaType: mediaType,
      useSuggested: useSuggested,
    ));
    await decideReviewGate?.future;
    final error = reviewError;
    if (error != null) throw error;
    return ReviewDecideResult(
      entry: _decide(entryId, action, useSuggested: useSuggested),
    );
  }

  /// What a revert of these entries could not put back.
  final revertWarnings = <String, List<String>>{};

  /// The detail an entry reads as once it is taken back, for a test whose
  /// tracks matter then.
  final revertedReviewDetails = <String, ReviewEntryDetail>{};

  /// Holds [revertReviewEntry] and [revertReviewBulk] until completed.
  Completer<void>? revertReviewGate;

  @override
  Future<ReviewDecideResult> revertReviewEntry(String entryId) async {
    await revertReviewGate?.future;
    final error = reviewError;
    if (error != null) throw error;
    return ReviewDecideResult(
      entry: _revert(entryId),
      warnings: revertWarnings[entryId] ?? const [],
    );
  }

  /// A skipped entry, and one over files the library held already, is pending
  /// again. An import's files stay in the library, and it reads `reverted`.
  ReviewEntry _revert(String entryId) {
    revertedReviewEntryIds.add(entryId);
    if (revertedReviewDetails[entryId] case final detail?) {
      reviewEntryDetails[entryId] = detail;
    }
    final entry = _reviewEntryById(entryId);
    final updated = _withStatus(
      entry,
      entry.status == 'skipped' || entry.kind == 'match'
          ? 'pending'
          : 'reverted',
    );
    reviewEntries = [
      for (final e in reviewEntries)
        if (e.id == entryId) updated else e,
    ];
    return updated;
  }

  /// The entries each bulk revert named, in call order.
  final List<List<String>> revertReviewBulkCalls = [];

  /// One-shot outcomes [revertReviewBulk] answers for these entries in place
  /// of taking them back.
  final revertBulkOutcomes = <String, ReviewBulkOutcome>{};

  @override
  Future<List<ReviewBulkOutcome>> revertReviewBulk(
    List<String> entryIds,
  ) async {
    revertReviewBulkCalls.add(entryIds);
    await revertReviewGate?.future;
    final error = reviewError;
    if (error != null) throw error;
    return [
      for (final id in entryIds)
        if (revertBulkOutcomes.remove(id) case final scripted?)
          scripted
        else if (reviewEntries.any((e) => e.id == id))
          ReviewBulkOutcome(
            entryId: id,
            ok: true,
            status: _revert(id).status,
            warnings: revertWarnings[id] ?? const [],
          )
        else
          _noSuchEntry(id),
    ];
  }

  static ReviewBulkOutcome _noSuchEntry(String id) => ReviewBulkOutcome(
    entryId: id,
    ok: false,
    code: 'not-found',
    error: 'no such review entry',
  );

  /// What each re-identify asked to search for, in call order.
  final List<({String entryId, String? artist, String? album, String? title})>
  reidentifyCalls = [];

  /// Stored by a re-identify instead of what it was sent, for the cases
  /// where the point is the server answering with something else.
  ReviewOverride? reidentifyStoresInstead;

  /// Holds a [reidentifyReviewEntry] until completed.
  Completer<void>? reidentifyGate;

  /// Holds [decideReviewEntry] until completed, with the call recorded.
  Completer<void>? decideReviewGate;

  @override
  Future<ReviewEntry> reidentifyReviewEntry(
    String entryId, {
    String? artist,
    String? album,
    String? title,
  }) async {
    await reidentifyGate?.future;
    final error = reviewError;
    if (error != null) throw error;
    reidentifyCalls.add((
      entryId: entryId,
      artist: artist,
      album: album,
      title: title,
    ));
    // Stored, as the server does: recording the call alone let the
    // whole mapping be stubbed out with every test still green.
    String? kept(String? v) =>
        (v == null || v.trim().isEmpty) ? null : v.trim();
    final sent =
        (kept(artist) == null && kept(album) == null && kept(title) == null)
        ? null
        : ReviewOverride(
            artist: kept(artist),
            album: kept(album),
            title: kept(title),
          );
    final detail = reviewEntryDetails[entryId];
    if (detail != null) {
      _reviewSearch(
        detail,
        override: reidentifyStoresInstead ?? sent,
        state: 'queued',
      );
      if (!reviewSearchesRun) endReviewSearch(entryId);
    }
    return _reviewEntryById(entryId);
  }

  /// Whether a search asked for stays queued until [endReviewSearch], its
  /// entry `identifying`. False ends it before the call answers, as one
  /// the service answers at once can.
  bool reviewSearchesRun = false;

  /// When a search that names no time of its own ended.
  DateTime reviewSearchEndedAt = DateTime.utc(2026, 7, 3);

  /// Moves the search of [entryId] to [state], `running` or `retrying`.
  void moveReviewSearch(String entryId, String state) {
    final detail = reviewEntryDetails[entryId]!;
    _reviewSearch(detail, override: detail.identifyOverride, state: state);
  }

  /// Ends the search of [entryId] on [candidates], the ones it had if null,
  /// or with no answer when [failed]. [outcome] is what those say, unless
  /// given. The client hears of it by a `review` event, which is the
  /// test's to send.
  void endReviewSearch(
    String entryId, {
    List<ReviewCandidate>? candidates,
    String? outcome,
    DateTime? endedAt,
    bool failed = false,
  }) {
    final detail = reviewEntryDetails[entryId]!;
    final found = candidates ?? detail.candidates;
    final before = {for (final c in detail.candidates) c.mbid};
    final asked = detail.identifyOverride;
    final off = outcome == 'off';
    _reviewSearch(
      detail,
      override: asked,
      candidates: found,
      failed: failed,
      ended: failed
          ? null
          : ReviewSearch(
              provider: off ? null : 'musicbrainz',
              providerName: off ? null : 'MusicBrainz',
              artist: asked?.artist ?? detail.artist,
              album:
                  asked?.album ?? (detail.trackCount > 1 ? detail.title : null),
              title: detail.trackCount == 1
                  ? asked?.title ?? detail.title
                  : null,
              outcome: outcome ?? (found.isEmpty ? 'none' : 'found'),
              count: found.length,
              unchanged:
                  before.isNotEmpty &&
                  before.length == found.length &&
                  before.containsAll(found.map((c) => c.mbid)),
              endedAt: endedAt ?? reviewSearchEndedAt,
            ),
    );
  }

  /// Rewrites [detail]'s search: identifying in [state], or [ended] or
  /// [failed] with none.
  void _reviewSearch(
    ReviewEntryDetail detail, {
    required ReviewOverride? override,
    String? state,
    List<ReviewCandidate>? candidates,
    ReviewSearch? ended,
    bool failed = false,
  }) {
    final found = candidates ?? detail.candidates;
    final top = found.firstOrNull;
    reviewEntryDetails[detail.id] = ReviewEntryDetail(
      id: detail.id,
      kind: detail.kind,
      status: detail.status,
      mediaType: detail.mediaType,
      origin: detail.origin,
      title: detail.title,
      artist: detail.artist,
      trackCount: detail.trackCount,
      libraryPid: detail.libraryPid,
      uploadedBy: detail.uploadedBy,
      identifying: state != null,
      identifyState: state,
      identifyFailure: failed ? 'exhausted' : null,
      best: candidates == null || top == null
          ? detail.best
          : CandidateSummary(
              mbid: top.mbid,
              title: top.title,
              artist: top.artist,
              year: top.year,
              similarityPct: top.similarityPct,
              inLibrary: top.inLibrary,
            ),
      appliedMbid: detail.appliedMbid,
      createdAt: detail.createdAt,
      decidedAt: detail.decidedAt,
      decidedBy: detail.decidedBy,
      duplicateCount: detail.duplicateCount,
      revertible: detail.revertible,
      artUrl: detail.artUrl,
      candidates: found,
      tracks: detail.tracks,
      uploadedByName: detail.uploadedByName,
      identifyDeclined: detail.identifyDeclined,
      acceptBestWithheld: detail.acceptBestWithheld,
      mediumFixed: detail.mediumFixed,
      suggested: detail.suggested,
      suggestedName: detail.suggestedName,
      filedName: detail.filedName,
      identifyOverride: override,
      lastSearch: ended,
    );
  }

  @override
  Future<List<ReviewBulkOutcome>> decideReviewBulk(
    List<String> entryIds, {
    required String action,
  }) async {
    decideBulkCalls.add((entryIds: entryIds, action: action));
    final error = reviewError;
    if (error != null) throw error;
    return [
      for (final id in entryIds)
        if (bulkOutcomes.remove(id) case final scripted?)
          scripted
        else if (reviewEntries.any((e) => e.id == id))
          _decidedOutcome(_decide(id, action))
        else
          _noSuchEntry(id),
    ];
  }

  static ReviewBulkOutcome _decidedOutcome(ReviewEntry entry) =>
      ReviewBulkOutcome(
        entryId: entry.id,
        ok: true,
        status: entry.status,
        revertible: entry.revertible,
      );

  @override
  Future<ReviewStats> getReviewStats() async {
    int count(String status) =>
        reviewEntries.where((e) => e.status == status).length;
    return ReviewStats(
      pending: count('pending'),
      decided: reviewEntries.where((e) => e.status != 'pending').length,
      identifying: reviewEntries.where((e) => e.identifying).length,
      applied: count('applied'),
      autoApplied: count('auto-applied'),
      asIs: count('as-is'),
      unofficial: count('unofficial'),
      skipped: count('skipped'),
      reverted: count('reverted'),
      revertedAutoApplied: 0,
    );
  }

  @override
  Future<LibraryMatching> getLibraryMatching(String libraryPid) async =>
      matchingModes[libraryPid] ?? const LibraryMatching(mode: 'auto');

  /// Holds [setLibraryMatching] until completed.
  Completer<void>? setLibraryMatchingGate;

  /// Thrown by [setLibraryMatching] when set.
  WaxDeckApiException? setLibraryMatchingError;

  @override
  Future<LibraryMatching> setLibraryMatching(
    String libraryPid,
    LibraryMatching matching,
  ) async {
    await setLibraryMatchingGate?.future;
    if (setLibraryMatchingError case final error?) throw error;
    return matchingModes[libraryPid] = matching;
  }

  /// Every bulk decision sent, in order.
  final decideBulkCalls = <({List<String> entryIds, String action})>[];

  /// One-shot outcomes [decideReviewBulk] answers for these entries in
  /// place of deciding them.
  final bulkOutcomes = <String, ReviewBulkOutcome>{};
}
