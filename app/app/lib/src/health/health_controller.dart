import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import '../admin/admin_providers.dart';
import '../auth/auth_controller.dart';
import '../providers.dart';
import '../sync/catalog_writes.dart';
import '../tools/tool_tasks_provider.dart';

/// The rule whose fix moves files: the whole library's is an organize
/// pass, and a fix of named items moves them as organize jobs.
const healthPathRule = 'path-mismatch';

/// The library health scoreboard. The `health` marker refetches it when a
/// sweep or a fix lands.
class HealthController extends AsyncNotifier<HealthSummary> {
  @override
  Future<HealthSummary> build() {
    // Keyed on the account: scored over what it may see.
    ref.watch(signedInAccountProvider);
    return ref.watch(repositoryProvider).getLibraryHealth();
  }
}

final healthProvider = AsyncNotifierProvider<HealthController, HealthSummary>(
  HealthController.new,
  retry: retryUnlessRefused,
);

/// The rules this session has asked to fix whose request is still out.
/// Once the server has one, the summary's `fixing` carries the state.
class HealthFixes extends Notifier<Set<String>> {
  @override
  Set<String> build() => const {};

  /// Starts the fix for one rule, over [itemPids] or every failing item,
  /// answering where it runs.
  Future<HealthFixStart> start(String rule, {List<String>? itemPids}) async {
    state = {...state, rule};
    try {
      final started = await ref
          .read(repositoryProvider)
          .fixHealthIssues(rule: rule, itemPids: itemPids);
      if (ref.mounted) {
        ref.invalidate(
          started.jobPid != null ? adminJobsProvider : toolTasksProvider,
        );
      }
      return started;
    } finally {
      // Held until the summary saying so arrives, so the control does not
      // read idle in between. A refusal reads it too: the rule may be
      // another session's fix, which the summary then shows.
      if (ref.mounted) await refreshedSummary(ref);
      if (ref.mounted) state = {...state}..remove(rule);
    }
  }
}

/// Reads the summary again and waits for its answer, a value or a
/// failure. A failed read is retried with backoff, reporting loading
/// with the error meanwhile, so waiting on `.future` would sit through
/// the whole of it.
Future<void> refreshedSummary(Ref ref) {
  final answered = Completer<void>();
  final sub = ref.container.listen<AsyncValue<HealthSummary>>(healthProvider, (
    _,
    next,
  ) {
    if (!answered.isCompleted && (next.hasError || !next.isLoading)) {
      answered.complete();
    }
  });
  ref.invalidate(healthProvider);
  return answered.future.whenComplete(sub.close);
}

final healthFixesProvider = NotifierProvider<HealthFixes, Set<String>>(
  HealthFixes.new,
);

/// The issues whose "Move into place" is under way, from its dry run until
/// the fix starts or the administrator declines it.
class MovingIssues extends Notifier<Set<String>> {
  @override
  Set<String> build() => const {};

  /// Marks [pid] as moving; false when it already was.
  bool start(String pid) {
    if (state.contains(pid)) return false;
    state = {...state, pid};
    return true;
  }

  void end(String pid) => state = {...state}..remove(pid);
}

final movingIssuesProvider = NotifierProvider<MovingIssues, Set<String>>(
  MovingIssues.new,
);

/// Whether one rule's fix is on its way or under way: a request this
/// session has out, or the summary saying a fix runs, whoever started it.
final healthFixingProvider = Provider.family<bool, String>((ref, rule) {
  if (ref.watch(healthFixesProvider).contains(rule)) return true;
  final rules = ref.watch(healthProvider).value?.rules ?? const [];
  return rules.any((r) => r.rule == rule && r.fixing);
});

/// A sweep request on its way to the server. Once there, the summary's
/// own `sweeping` carries the state until the sweep lands.
class HealthSweepRequest extends Notifier<bool> {
  @override
  bool build() => false;

  Future<void> send() async {
    state = true;
    try {
      await ref.read(repositoryProvider).sweepLibraryHealth();
      // Held until the summary saying so arrives, so the control does not
      // read idle in between. A failed read leaves the request standing.
      if (ref.mounted) await refreshedSummary(ref);
    } finally {
      if (ref.mounted) state = false;
    }
  }
}

final healthSweepRequestProvider = NotifierProvider<HealthSweepRequest, bool>(
  HealthSweepRequest.new,
);

/// Accumulated pages of one rule's failing items.
class HealthIssuesState {
  const HealthIssuesState({
    required this.items,
    this.nextCursor,
    this.loadingMore = false,
    this.loadError = false,
  });

  final List<HealthIssue> items;
  final String? nextCursor;
  final bool loadingMore;

  /// True when the last page fetch failed; reset when the next fetch starts,
  /// so a listener reads each fresh failure as an edge.
  final bool loadError;

  bool get hasMore => nextCursor != null;

  HealthIssuesState copyWith({bool? loadingMore, bool? loadError}) =>
      HealthIssuesState(
        items: items,
        nextCursor: nextCursor,
        loadingMore: loadingMore ?? this.loadingMore,
        loadError: loadError ?? this.loadError,
      );
}

/// Pages the failing items of one rule with keyset cursors.
class HealthIssuesController extends AsyncNotifier<HealthIssuesState> {
  HealthIssuesController(this.rule);

  static const pageSize = 60;

  final String rule;

  var _generation = 0;

  @override
  Future<HealthIssuesState> build() async {
    _generation++;
    // Keyed on the account: the worklist lists the items its grants
    // offer, and the repository moves only with the server.
    ref.watch(signedInAccountProvider);
    final page = await ref
        .watch(repositoryProvider)
        .listHealthIssues(rule: rule, limit: pageSize);
    return HealthIssuesState(items: page.items, nextCursor: page.nextCursor);
  }

  Future<void> loadMore() async {
    final current = state.value;
    if (current == null || !current.hasMore || current.loadingMore) return;
    final generation = _generation;
    state = AsyncData(current.copyWith(loadingMore: true, loadError: false));
    try {
      final page = await ref
          .read(repositoryProvider)
          .listHealthIssues(
            rule: rule,
            cursor: current.nextCursor,
            limit: pageSize,
          );
      if (generation != _generation) return;
      state = AsyncData(
        HealthIssuesState(
          items: [...current.items, ...page.items],
          nextCursor: page.nextCursor,
        ),
      );
    } on WaxDeckApiException {
      // An expected transport or server error. Keep what we have;
      // scrolling near the end again retries.
      if (generation != _generation) return;
      state = AsyncData(current.copyWith(loadingMore: false, loadError: true));
    } catch (_) {
      // Anything else is a defect, not a hiccup: a decode failure,
      // a bad cast. Release the paging guard first - loadingMore is
      // what keeps two fetches from racing, so leaving it set would
      // wedge paging permanently and silently - then let the error
      // reach the app's error handler instead of vanishing here.
      if (generation == _generation) {
        state = AsyncData(
          current.copyWith(loadingMore: false, loadError: true),
        );
      }
      rethrow;
    }
  }
}

final healthIssuesProvider =
    AsyncNotifierProvider.family<
      HealthIssuesController,
      HealthIssuesState,
      String
    >(HealthIssuesController.new, retry: retryUnlessRefused);

/// Detected duplicate clusters, with the merge action.
class DuplicatesController extends AsyncNotifier<List<DuplicateGroup>> {
  @override
  Future<List<DuplicateGroup>> build() =>
      ref.watch(repositoryProvider).listDuplicates();

  /// Lists again whatever the answer: a refusal can mean the group is
  /// stale, which only a fresh read shows. A merge folds the losers'
  /// names into the survivor, so the folded names are read again too.
  Future<MergeOutcome> merge(DuplicateGroup group) async {
    final writes = ref.read(catalogWritesProvider);
    try {
      final outcome = await ref
          .read(repositoryProvider)
          .mergeDuplicates(
            entityType: group.entityType,
            survivorPid: group.survivor.pid,
            loserPids: [for (final loser in group.losers) loser.pid],
          );
      // The losers are gone from every listing and index that held them.
      writes.landed();
      if (ref.mounted) ref.invalidate(foldsProvider);
      return outcome;
    } finally {
      if (ref.mounted) ref.invalidateSelf();
    }
  }
}

final duplicatesProvider =
    AsyncNotifierProvider<DuplicatesController, List<DuplicateGroup>>(
      DuplicatesController.new,
      retry: retryUnlessRefused,
    );

/// The folded names read so far, and where the next page starts.
class FoldsState {
  const FoldsState({
    required this.folds,
    this.nextCursor,
    this.loadingMore = false,
  });

  final List<EntityFold> folds;
  final String? nextCursor;
  final bool loadingMore;

  bool get hasMore => nextCursor != null;
}

/// The names merges and locked renames folded into an entry, a page at a
/// time.
class FoldsController extends AsyncNotifier<FoldsState> {
  static const pageSize = 100;

  var _generation = 0;

  @override
  Future<FoldsState> build() async {
    _generation++;
    final page = await ref
        .watch(repositoryProvider)
        .listEntityFolds(limit: pageSize);
    return FoldsState(folds: page.folds, nextCursor: page.nextCursor);
  }

  /// Reads the next page. A failure keeps what was read, and the caller
  /// says why.
  Future<void> loadMore() async {
    final current = state.value;
    if (current == null || !current.hasMore || current.loadingMore) return;
    final generation = _generation;
    state = AsyncData(
      FoldsState(
        folds: current.folds,
        nextCursor: current.nextCursor,
        loadingMore: true,
      ),
    );
    try {
      final page = await ref
          .read(repositoryProvider)
          .listEntityFolds(cursor: current.nextCursor, limit: pageSize);
      if (!ref.mounted || generation != _generation) return;
      // Onto the rows as they stand now: one may have been dropped since.
      final rows = state.value?.folds ?? current.folds;
      state = AsyncData(
        FoldsState(
          folds: [...rows, ...page.folds],
          nextCursor: page.nextCursor,
        ),
      );
    } catch (_) {
      if (ref.mounted && generation == _generation) {
        final rows = state.value?.folds ?? current.folds;
        state = AsyncData(
          FoldsState(folds: rows, nextCursor: current.nextCursor),
        );
      }
      rethrow;
    }
  }

  /// Drops a name the server no longer folds, keeping every other row
  /// read so far and where the next page starts. Rows run out while more
  /// remain only after a page's worth of unfolds; the next page then
  /// comes in their place.
  Future<void> drop(EntityFold fold) async {
    final current = state.value;
    if (current == null) return;
    final rows = [
      for (final f in current.folds)
        if (f.entityType != fold.entityType || f.key != fold.key) f,
    ];
    state = AsyncData(
      FoldsState(
        folds: rows,
        nextCursor: current.nextCursor,
        loadingMore: current.loadingMore,
      ),
    );
    if (rows.isEmpty && current.hasMore) await loadMore();
  }
}

/// Read afresh on each visit: merges elsewhere (a book's series) and
/// locked renames in the editor fold names too.
final foldsProvider =
    AsyncNotifierProvider.autoDispose<FoldsController, FoldsState>(
      FoldsController.new,
      retry: retryUnlessRefused,
    );

/// Recordings held in more than one quality, with the resolve action
/// (keep the best member, trash the rest).
class UpgradesController extends AsyncNotifier<List<UpgradeGroup>> {
  @override
  Future<List<UpgradeGroup>> build() =>
      ref.watch(repositoryProvider).listUpgrades();

  /// Returns the trashed count. A group whose members are one item's
  /// files names them by file; one across items, by item.
  ///
  /// Lists again whatever the answer: a move the trash could not make
  /// is refused after the others went, and those are gone.
  Future<int> resolve(UpgradeGroup group) async {
    final keep =
        group.members.where((m) => m.best).firstOrNull ?? group.members.first;
    final repo = ref.read(repositoryProvider);
    final writes = ref.read(catalogWritesProvider);
    final oneItem = group.members.every((m) => m.itemPid == keep.itemPid);
    try {
      return oneItem
          ? await repo.resolveUpgrade(
              keepItemPid: keep.itemPid,
              keepFilePid: keep.filePid,
              removeFilePids: [
                for (final member in group.members)
                  if (member.filePid != keep.filePid) member.filePid,
              ],
            )
          : await repo.resolveUpgrade(
              keepItemPid: keep.itemPid,
              removeItemPids: [
                for (final member in group.members)
                  if (member.itemPid != keep.itemPid) member.itemPid,
              ],
            );
    } finally {
      // Whatever the answer, as the list is read again (it is a read the
      // landing sweeps): the members that went before a refusal are out
      // of every listing.
      writes.landed();
    }
  }
}

final upgradesProvider =
    AsyncNotifierProvider<UpgradesController, List<UpgradeGroup>>(
      UpgradesController.new,
      retry: retryUnlessRefused,
    );
