import 'dart:async';
import 'dart:convert';
import 'dart:math';

import 'package:clock/clock.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../admin/admin_providers.dart';
import '../health/health_labels.dart';
import '../home/item_shelf.dart';
import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../player/play_progress.dart';
import '../playlists/playlists_controller.dart';
import '../providers.dart';
import '../review/review_controller.dart';
import '../settings/settings_registry.dart';
import '../shell/asked_from.dart';
import '../shell/async_sliver_face.dart';
import '../shell/in_flight.dart';
import '../shell/paged_scroll.dart';
import '../shell/pending_actions.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import '../uploads/add_to_library.dart';
import 'job_rows.dart';
import 'tool_tasks_provider.dart';

/// Whether a task has reached a terminal state, a parked one included.
bool _finished(ToolTask task) => task.finished;

/// The row's key, so it moves with its task (see [indexByKey]).
Key _taskKey(ToolTask task) => ValueKey(SemanticsIds.taskRow(task.id));

/// The kinds in words. The three imports name a product rather than a
/// kind of work, so the name rides in as a placeholder and the sentence
/// around it is what gets translated; a health fix names its rule, which
/// its summary carries from the start, and a genre clean-up says when it
/// is only a preview.
String _typeLabel(
  AppLocalizations l10n,
  String type, [
  Map<String, Object?>? summary,
]) => switch (type) {
  'book-merge' => l10n.toolsTaskBookMerge,
  'book-split' => l10n.toolsTaskBookSplit,
  'cue-split' => l10n.toolsTaskCueSplit,
  'acquire' => l10n.toolsTaskAcquire,
  'playlist-sync' => l10n.toolsTaskPlaylistSync,
  'genre-normalize' =>
    summary?['dryRun'] == true
        ? l10n.toolsTaskGenreNormalizePreview
        : l10n.toolsTaskGenreNormalize,
  'catalog-repair' => l10n.toolsTaskCatalogRepair,
  'restore-files' => l10n.toolsTaskRestoreFiles,
  'health-fix' => switch (summary?['rule']) {
    final String rule => l10n.toolsTaskHealthFix(
      healthRuleName(l10n, rule) ?? rule,
    ),
    _ => l10n.toolsTaskHealthFix(type),
  },
  'import-navidrome' => l10n.toolsTaskImportFrom('Navidrome'),
  'import-subsonic' => l10n.toolsTaskImportFrom('Subsonic'),
  'import-audiobookshelf' => l10n.toolsTaskImportFrom('Audiobookshelf'),
  'import-jellyfin' => l10n.toolsTaskImportFrom('Jellyfin'),
  'import-lastfm' => l10n.toolsTaskImportFrom('Last.fm'),
  'import-listenbrainz' => l10n.toolsTaskImportFrom('ListenBrainz'),
  'import-spotify' => l10n.toolsTaskImportFrom('Spotify'),
  _ => type,
};

/// A link without its scheme and a leading `www.`, port, path and query kept:
/// what tells one download from another when its source has not named it
/// (`v=` and `list=` are the difference between two videos). The row cuts
/// it where the line ends. A string that is no link stays as it came.
String _shortUrl(String url) {
  final uri = Uri.tryParse(url.trim());
  if (uri == null || uri.host.isEmpty) return url;
  final host = uri.host.replaceFirst(RegExp(r'^www\.'), '');
  final port = uri.hasPort ? ':${uri.port}' : '';
  final path = uri.path.replaceFirst(RegExp(r'/+$'), '');
  final query = uri.hasQuery ? '?${uri.query}' : '';
  return host + port + path + query;
}

/// How many titles a download's row lists before it counts the rest.
const _entryTitlesShown = 3;

/// Long-running library tool tasks (book merge and split, CUE split,
/// downloads, imports): state, progress, errors, and a way into what
/// each produced. The merge and split actions live on the media screens
/// they act on; this list is where their outcomes are followed,
/// dismissed one by one, or swept once they are done.
class TasksScreen extends ConsumerStatefulWidget {
  const TasksScreen({super.key});

  @override
  ConsumerState<TasksScreen> createState() => _TasksScreenState();
}

/// The sweep, the one piece of work the toolbar runs.
const _sweep = 'clear-finished';

class _TasksScreenState extends ConsumerState<TasksScreen>
    with PagedScroll, InFlight<TasksScreen, String> {
  @override
  void loadMore() => ref.read(toolTasksProvider.notifier).loadMore();

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final tasks = ref.watch(toolTasksProvider);
    fillViewportWhile(
      (tasks.value?.hasMore ?? false) && !(tasks.value?.loadingMore ?? true),
      at: tasks.value?.tasks,
    );
    // Catalog jobs are an administrator's: nobody else may list them.
    final jobs = ref.watch(isAdminProvider)
        ? visibleJobs(ref.watch(adminJobsProvider).value ?? const <Job>[])
        : const <Job>[];
    // Read off the value rather than the runtime type, for the same
    // reason the face below does: a refresh carries the previous value
    // under an AsyncLoading, and a toolbar control that vanished on
    // every reload would be its own bug. Two sources feed the sweep, so
    // either one being done offers it.
    final anyFinished =
        (tasks.value?.tasks.any(_finished) ?? false) ||
        jobs.any((job) => job.ended);
    // A sweep under way keeps its control, drawn busy, until it answers:
    // the refetch it starts can empty the list first.
    final sweeping = busyBy(_sweep);
    return WaxScaffold(
      title: l10n.toolsTitle,
      largeTitle: false,
      controller: pagedScroll,
      semanticsId: SemanticsIds.tasksScreen,
      onBack: () => context.back(),
      backSemanticsId: SemanticsIds.navBack,
      actions: <Widget>[
        if (anyFinished || busy)
          // An administrator's list holds everyone's tasks, so the
          // sweep asks whose. A member has the one.
          if (ref.watch(isAdminProvider) && !sweeping)
            WaxMenuButton<bool>(
              glyph: WaxIcons.delete,
              label: l10n.toolsClearFinished,
              semanticsId: SemanticsIds.tasksClearFinished,
              items: <WaxMenuItem<bool>>[
                WaxMenuItem<bool>(
                  value: false,
                  label: l10n.toolsClearFinishedMine,
                  semanticsId: SemanticsIds.tasksClearFinishedMine,
                ),
                WaxMenuItem<bool>(
                  value: true,
                  label: l10n.toolsClearFinishedAll,
                  semanticsId: SemanticsIds.tasksClearFinishedAll,
                ),
              ],
              onSelected: (all) => unawaited(_clearFinished(all: all)),
            )
          else
            WaxIconButton(
              glyph: WaxIcons.delete,
              label: l10n.toolsClearFinished,
              semanticsId: SemanticsIds.tasksClearFinished,
              busy: sweeping,
              onPressed: () => unawaited(_clearFinished()),
            ),
      ],
      slivers: <Widget>[
        if (jobs.isNotEmpty) ...<Widget>[
          SliverToBoxAdapter(
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s16),
              child: SectionHeader(title: l10n.toolsJobsTitle),
            ),
          ),
          SliverList.builder(
            itemCount: jobs.length,
            findChildIndexCallback: indexByKey(jobs, jobKey),
            itemBuilder: (context, index) =>
                JobRow(key: jobKey(jobs[index]), job: jobs[index]),
          ),
          SliverToBoxAdapter(
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s16),
              child: SectionHeader(title: l10n.toolsTasksSection),
            ),
          ),
        ],
        AsyncSliverFace<ToolTasksState>(
          state: tasks,
          // Beneath the jobs the list has a heading, so the title names it.
          errorTitle: jobs.isEmpty
              ? l10n.toolsLoadError
              : l10n.toolsLoadErrorUnderJobs,
          onRetry: () => ref.invalidate(toolTasksProvider),
          isEmpty: (value) => value.tasks.isEmpty,
          // Under the jobs it keeps its own height; alone, it centres in
          // the screen.
          empty: (context, _) {
            final empty = EmptyState(
              title: jobs.isEmpty
                  ? l10n.toolsEmptyTitle
                  : l10n.toolsEmptyTitleUnderJobs,
              glyph: WaxIcons.check,
            );
            return jobs.isEmpty
                ? SliverFillRemaining(hasScrollBody: false, child: empty)
                : SliverToBoxAdapter(child: empty);
          },
          builder: (context, value) => SliverPadding(
            padding: const EdgeInsets.symmetric(vertical: WaxSpace.s8),
            sliver: SliverList.builder(
              itemCount: value.tasks.length + (value.loadingMore ? 1 : 0),
              findChildIndexCallback: indexByKey(value.tasks, _taskKey),
              itemBuilder: (context, index) {
                if (index >= value.tasks.length) {
                  return const SkeletonShapes(
                    shape: SkeletonShape.list,
                    count: 1,
                  );
                }
                final task = value.tasks[index];
                return _TaskRow(key: _taskKey(task), task: task);
              },
            ),
          ),
        ),
      ],
    );
  }

  /// One sweep at a time: a second press or pick while one runs is
  /// dropped, so its count cannot replace the first's.
  Future<void> _clearFinished({bool all = false}) =>
      runAs(_sweep, () => _sweepFinished(all: all));

  /// Settles what was said of each of [finished] that a sweep took, which is
  /// all of them unless [listed] is to be read for the ones it left.
  static Future<void> _settleCleared(
    AskedFrom asked,
    List<String> finished,
    ProviderContainer? listed,
  ) async {
    var left = const <String>{};
    if (listed != null) {
      try {
        final now = await listed.read(toolTasksProvider.future);
        if (now.hasMore) return;
        left = {for (final task in now.tasks) task.id};
      } on Object {
        // The screen says the list could not be read.
        return;
      }
    }
    for (final id in finished) {
      if (!left.contains(id)) settleTask(asked, id);
    }
  }

  Future<void> _sweepFinished({required bool all}) async {
    // Read before the dialog: this runs unawaited, so `ref` may be dead
    // by the time the answer comes back.
    final asked = AskedFrom.of(context);
    final notifier = ref.read(toolTasksProvider.notifier);
    final container = ref.container;
    // Catalog jobs are an administrator's, and the choice of whose tasks
    // does not reach them: either one hides the caller's own.
    final repository = ref.read(isAdminProvider)
        ? ref.read(repositoryProvider)
        : null;
    final l10n = context.l10n;
    if (all) {
      final confirmed = await whileAsking(
        () => showDialog<bool>(
          context: context,
          builder: (dialogContext) => AlertDialog(
            title: Text(l10n.toolsClearAllTitle),
            content: WaxProse(l10n.toolsClearAllBody),
            actions: <Widget>[
              WaxButton(
                label: l10n.commonCancel,
                kind: WaxButtonKind.text,
                onPressed: () => Navigator.of(dialogContext).pop(false),
              ),
              WaxButton(
                label: l10n.toolsClearAllAction,
                semanticsId: SemanticsIds.tasksClearFinishedConfirm,
                onPressed: () => Navigator.of(dialogContext).pop(true),
              ),
            ],
          ),
        ),
      );
      if (confirmed != true) return;
    }
    final whose = all ? 'all' : 'mine';
    final subject = 'clear:$whose';
    final tasks = container.read(toolTasksProvider).value?.tasks;
    final listedJobs = repository == null
        ? null
        : container.read(adminJobsProvider).value;
    try {
      final cleared = await notifier.clearFinished(all: all);
      var jobs = 0;
      String? jobsError;
      if (repository != null) {
        // The tasks are already gone, so a refused job clear is told
        // beside what did clear rather than instead of it.
        try {
          jobs = await repository.clearFinishedJobs();
        } on WaxDeckApiException catch (e) {
          jobsError = explainError(l10n, e);
        }
        container.invalidate(adminJobsProvider);
      }
      // What stayed, and where to read why: each kept row says it.
      final said = [
        if (cleared.deleted > 0 || (jobs == 0 && jobsError == null))
          l10n.toolsTasksCleared(cleared.deleted),
        if (jobs > 0) l10n.toolsJobsCleared(jobs),
        if (cleared.kept > 0) l10n.toolsTasksKept(cleared.kept),
        ?jobsError,
      ].join('\n');
      if (cleared.kept == 0) {
        final finished = [
          for (final task in tasks ?? const <ToolTask>[])
            if (task.finished) task.id,
        ];
        // An administrator's list holds everyone's, and only the read that
        // follows tells which of them went with their own.
        final mixed = repository != null && !all;
        unawaited(_settleCleared(asked, finished, mixed ? container : null));
      }
      if (jobsError == null) {
        for (final job in listedJobs ?? const <Job>[]) {
          if (job.ended) settleTask(asked, job.pid);
        }
      }
      if (cleared.kept == 0 && jobsError == null) {
        // Everyone's holds the caller's own.
        if (all) asked.settled(ShellChannel.tasks, 'clear:mine');
        asked.messenger.answer(
          said,
          channel: ShellChannel.tasks,
          subject: subject,
        );
      } else {
        asked.failed(
          said,
          about: NotificationKind.tasks,
          location: asked.location,
          channel: ShellChannel.tasks,
          subject: subject,
        );
      }
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.tasks,
        location: asked.location,
        channel: ShellChannel.tasks,
        subject: subject,
        name: all ? l10n.toolsClearFinishedAll : l10n.toolsClearFinishedMine,
      );
    }
  }
}

class _TaskRow extends ConsumerWidget {
  const _TaskRow({super.key, required this.task});

  final ToolTask task;

  /// A kind's mark, never a glyph a control draws: the row's own control
  /// is its trailing one. A check mark would read as an outcome beside a
  /// row that failed.
  WaxGlyph get _glyph => switch (task.type) {
    'book-merge' || 'book-split' => WaxIcons.audiobooks,
    'cue-split' => WaxIcons.music,
    'restore-files' => WaxIcons.archive,
    _ => WaxIcons.library,
  };

  /// A running task that is waiting out a passing failure, to try again
  /// on its own: no work is under way, whatever its percentage says.
  bool get _waiting => task.state == 'running' && task.waitReason != null;

  /// A running task that was asked to stop and has not yet: it ends
  /// canceled, or done when it finished first.
  bool get _winding => task.state == 'running' && task.cancelRequested;

  /// Whether a cancel would keep work already opened: a download or a
  /// playlist sync that has finished an item has review entries staged,
  /// and says they stay. Progress alone says nothing while activity is
  /// reported: it counts the bytes of the item in hand.
  bool get _hasStaged =>
      _opensEntries &&
      switch (task.activity) {
        final activity? => (activity.itemsDone ?? 0) > 0,
        null => (task.progressPct ?? 0) > 0,
      };

  /// The humanized state, with the running percentage when the engine
  /// reports one.
  String _statusLabel(AppLocalizations l10n) {
    final pct = task.progressPct;
    if (_winding) return l10n.toolsStateCanceling;
    if (_waiting) return l10n.toolsStateWaiting;
    return switch (task.state) {
      'queued' => l10n.toolsStateQueued,
      'running' =>
        // A bar that sweeps has no progress to put a number to.
        pct == null || _barValue == null
            ? l10n.toolsStateRunning
            : l10n.toolsStateRunningPct(pct.round()),
      'done' => l10n.toolsStateDone,
      'failed' => l10n.toolsStateFailed,
      'canceled' => l10n.toolsStateTaskCanceled,
      'parked' => l10n.toolsStateParked,
      final other => other,
    };
  }

  Color _statusColor(WaxColors colors) => switch (task.state) {
    _ when _winding || _waiting => colors.textSecondary,
    'done' => colors.success,
    'failed' || 'parked' => colors.error,
    'running' => colors.accent,
    _ => colors.textTertiary,
  };

  /// Why a waiting task waits, and what would end it where that takes
  /// somebody; a cause this app has no sentence for reads as passing,
  /// with the server's words under it.
  static String _waitSentence(
    AppLocalizations l10n,
    String type,
    String reason,
  ) => switch (reason) {
    // A file restore has no engine to open the folder: the drive is
    // not there.
    'library-unavailable' when type == 'restore-files' =>
      l10n.toolsWaitRestoreLibraryUnavailable,
    'catalog-busy' => l10n.toolsWaitCatalogBusy,
    'catalog-maintenance' => l10n.toolsWaitCatalogMaintenance,
    'read-only' => l10n.toolsWaitReadOnly,
    'storage-unwritable' => l10n.toolsWaitStorageUnwritable,
    'engine-unavailable' => l10n.toolsWaitEngineUnavailable,
    'library-unavailable' => l10n.toolsWaitLibraryUnavailable,
    'backup-unavailable' => l10n.toolsWaitBackupUnavailable,
    'put-back-blocked' => l10n.toolsWaitPutBackBlocked,
    'stopped' => l10n.toolsWaitStopped,
    'source-retry' => l10n.toolsWaitSourceRetry,
    'rate-limited' => l10n.toolsWaitRateLimited,
    'other-downloads' => l10n.toolsWaitOtherDownloads,
    _ => l10n.toolsWaitOther,
  };

  /// The bar's fill, or null for one that sweeps: it fills from the
  /// reported percentage once the task reports anything, activity or a
  /// percentage above zero; before that nothing says how far along it is.
  double? get _barValue {
    final pct = task.progressPct;
    if (task.activity == null && (pct == null || pct <= 0)) return null;
    return ((pct ?? 0) / 100).clamp(0.0, 1.0);
  }

  /// What a running task is doing, in a line, or null for a phase this
  /// app has no words for. The byte part rides only on a download, and
  /// only when the source gave the size.
  static String? _activityCaption(
    AppLocalizations l10n,
    String type,
    Object? source,
    ToolTaskActivity activity,
  ) {
    final title = switch (activity.itemTitle) {
      final String t when t.isNotEmpty => t,
      _ => null,
    };
    final total = activity.itemsTotal;
    // itemsDone counts the finished, so the item in hand is the next one.
    final place = total != null && total > 1
        ? ((activity.itemsDone ?? 0) + 1).clamp(1, total).toInt()
        : null;
    final caption = switch (activity.phase) {
      'listing' =>
        type == 'acquire' && source == 'channel'
            ? l10n.toolsActivityListingChannel
            : l10n.toolsActivityListing,
      // A download or a sync opens review entries, an import reads from
      // elsewhere, and the file tools write into the library.
      'importing' =>
        type == 'acquire' || type == 'playlist-sync'
            ? l10n.toolsActivityImporting
            : type.startsWith('import-')
            ? l10n.toolsActivityImportingPlain
            : l10n.toolsActivityImportingLibrary,
      'processing' =>
        title == null
            ? l10n.toolsActivityProcessing
            : l10n.toolsActivityProcessingTitled(title),
      'restoring' =>
        title == null
            ? l10n.toolsActivityRestoring
            : l10n.toolsActivityRestoringTitled(title),
      'downloading' => switch ((place, title)) {
        (final int n, final String t) =>
          l10n.toolsActivityDownloadingCountTitled(n, total!, t),
        (final int n, null) => l10n.toolsActivityDownloadingCount(n, total!),
        (null, final String t) => l10n.toolsActivityDownloadingTitled(t),
        (null, null) => l10n.toolsActivityDownloading,
      },
      _ => null,
    };
    final bytesTotal = activity.bytesTotal;
    if (caption == null || activity.phase != 'downloading') return caption;
    if (bytesTotal == null || bytesTotal <= 0) return caption;
    return l10n.toolsActivityBytes(
      caption,
      l10n.formatBytes(activity.bytesDone ?? 0),
      l10n.formatBytes(bytesTotal),
    );
  }

  /// The keys a task's summary carries from the moment it is queued, to
  /// be named and scoped by, and the ones a download adds for the entries
  /// it opened: none of them is a report.
  static const _queuedSummaryKeys = {
    'url',
    'source',
    'entries',
    'truncated',
    'limit',
    'target',
    'dryRun',
    'scoped',
    'rule',
  };

  /// A download's own keys, none of them a report either. Apart from the
  /// rest because a health fix's `skipped` is part of its report.
  static const _downloadSummaryKeys = {
    'videoCount',
    'playlistPid',
    'imported',
    'known',
    'skipped',
  };

  /// What a file restore did, library by library: a line of counts, then
  /// the first few files it could not put back. One that ended short of a
  /// library says it never came to it.
  List<String> _restored(AppLocalizations l10n) {
    final ended = task.state == 'failed' || task.state == 'canceled';
    final lines = <String>[];
    for (final library in _restoreLibraries) {
      final name = switch (library['into']) {
        final String into when into != library['library'] =>
          l10n.toolsRestoreFilesInto('${library['library']}', into),
        _ => '${library['library']}',
      };
      final files = summaryCount(library['files']);
      if (files == null) {
        if (ended) lines.add(l10n.toolsRestoreFilesNotReached(name));
        continue;
      }
      final restored = summaryCount(library['restored']) ?? 0;
      final kept = summaryCount(library['kept']) ?? 0;
      // While files are still missing, out of how many the archive holds.
      final short = task.state != 'done' && files > restored + kept;
      lines.add(
        l10n.sentences([
          short
              ? l10n.toolsRestoreFilesCountsOf(name, restored, files, kept)
              : l10n.toolsRestoreFilesCounts(name, restored, kept),
          if (summaryCount(library['failed']) case final failed?
              when failed > 0)
            l10n.toolsRestoreFilesFailed(failed),
          if (library['scanStarted'] == true) l10n.toolsRestoreFilesScan,
        ]),
      );
      if (library['failures'] case final List<Object?> failures) {
        for (final failure in failures) {
          if (failure is Map) {
            lines.add(
              l10n.toolsRestoreFilesFailure(
                '${failure['name']}',
                '${failure['error']}',
              ),
            );
          }
        }
      }
    }
    return lines;
  }

  /// The libraries a file restore was asked for.
  Iterable<Map<Object?, Object?>> get _restoreLibraries =>
      switch ((task.type, task.summary?['libraries'])) {
        ('restore-files', final List<Object?> libraries) =>
          libraries.whereType<Map<Object?, Object?>>(),
        _ => const [],
      };

  /// The summary as a report, or null when it holds no key past those.
  Map<String, Object?>? get _report {
    final summary = task.summary;
    // A file restore is queued naming its libraries: until it has worked
    // on one, that is all it holds.
    if (task.type == 'restore-files' &&
        !_restoreLibraries.any((library) => library['files'] != null)) {
      return null;
    }
    final download = task.type == 'acquire';
    if (summary == null ||
        summary.keys.every(
          (key) =>
              _queuedSummaryKeys.contains(key) ||
              (download && _downloadSummaryKeys.contains(key)),
        )) {
      return null;
    }
    return summary;
  }

  /// Whether what the task downloads opens review entries, its results.
  bool get _opensEntries =>
      task.type == 'acquire' || task.type == 'playlist-sync';

  /// How many of its downloads' entries were in the library as it ended, as
  /// all are where identification was declined: they wait for nobody.
  int get _imported => _opensEntries
      ? min(
          summaryCount(task.summary?['imported']) ?? 0,
          task.resultPids.length,
        )
      : 0;

  /// What a finished task produced, said as a fact; null when it
  /// produced nothing to count. The forward glyph says it opens.
  String? _resultLabel(AppLocalizations l10n) {
    if (task.state != 'done') return null;
    final results = task.resultPids;
    if (results.isEmpty) return null;
    if (_opensEntries) {
      final imported = _imported;
      final waiting = results.length - imported;
      return [
        if (imported > 0) l10n.toolsAcquireImported(imported),
        if (waiting > 0) l10n.toolsReadyForReview(waiting),
      ].join(', ');
    }
    return l10n.toolsItemsProduced(results.length);
  }

  /// One line of the summary's headline counters, when present.
  static String? summaryLine(
    AppLocalizations l10n,
    Map<String, Object?> summary,
  ) {
    final parts = <String>[
      // A catalog repair's, once its closing check is in: what its steps
      // rewrote and deleted, then how that check read.
      if (summary['after'] case final Map<Object?, Object?> after) ...<String>[
        if (summaryCount(summary['sortKeysRewritten']) case final n? when n > 0)
          l10n.toolsCountSortKeys(n),
        if (summaryCount(summary['orphansDeleted']) case final n? when n > 0)
          l10n.toolsCountEntriesRemoved(n),
        if (_sum(summary, _reclaimedCounts) case final n when n > 0)
          l10n.toolsCountReclaimed(n),
        if (summaryCount(summary['searchRowsRebuilt']) case final n? when n > 0)
          l10n.toolsCountSearchRows(n),
        if (after['consistent'] == true)
          l10n.toolsSummaryConsistent
        else
          l10n.toolsSummaryDriftLeft(_sum(after, _driftCounts)),
      ],
      // A health fix's: what it filled of what it tried, and the rest. A
      // path fix moves its items rather than filling them, and holds some.
      if (summaryCount(summary['attempted']) case final attempted?) ...<String>[
        if (summaryCount(summary['moved']) case final moved?)
          l10n.toolsCountMovedOf(moved, attempted)
        else
          l10n.toolsCountFilledOf(
            summaryCount(summary['filled']) ?? 0,
            attempted,
          ),
        if (_skippedTotal(summary['held']) case final held?)
          l10n.toolsCountHeld(held),
        if (_skippedTotal(summary['skipped']) case final skipped?)
          l10n.toolsCountSkipped(skipped),
        if (summaryCount(summary['failed']) case final failed?)
          l10n.toolsCountFailed(failed),
      ],
      if (summary['matched'] != null)
        l10n.toolsSummaryMatched('${summary['matched']}'),
      // Part of the matched count, so beside it; present only when an
      // import took any.
      if (summary['ties'] != null) l10n.toolsSummaryTied('${summary['ties']}'),
      if (summary['unmatched'] != null)
        l10n.toolsSummaryUnmatched('${summary['unmatched']}'),
      // Only when there were any: an import onto a household member the
      // administrator has restricted, of what the library holds only in
      // that member's hidden libraries.
      if (summary['notHeld'] != null)
        l10n.toolsSummaryNotHeld('${summary['notHeld']}'),
      if (summary['listens'] != null)
        l10n.toolsSummaryListens('${summary['listens']}'),
      // Only when there were any.
      if (summary['refused'] != null)
        l10n.toolsSummaryRefused('${summary['refused']}'),
      // Only when it is true: a history that fit says nothing, and a
      // count beside it would read as a number of anything.
      if (summary['historyTruncated'] == true) l10n.toolsSummaryTruncated,
    ];
    if (parts.isEmpty) return null;
    return parts.join(', ');
  }

  /// The row's title: what the task does, and to what.
  String _title(AppLocalizations l10n) {
    final label = _typeLabel(l10n, task.type, task.summary);
    final item = task.itemTitle;
    return item == null || item.isEmpty
        ? label
        : l10n.toolsTaskTitled(label, item);
  }

  /// What the row's controls and a refusal call it: [_title], and the url of
  /// an untitled download.
  String _named(AppLocalizations l10n) => switch (_untitledUrl) {
    final url? => l10n.toolsTaskTitled(_title(l10n), url),
    _ => _title(l10n),
  };

  /// The link of a download its source has not named, for the subject
  /// line; null for any other task.
  String? get _untitledUrl {
    if (task.type != 'acquire' || (task.itemTitle?.isNotEmpty ?? false)) {
      return null;
    }
    return switch (task.summary?['url']) {
      final String url when url.isNotEmpty => _shortUrl(url),
      _ => null,
    };
  }

  /// What a task was queued with that its name leaves out: the account an
  /// import writes into and whether it only rehearsed, how many items a
  /// health fix was given.
  String? _queuedDetail(AppLocalizations l10n) {
    final summary = task.summary;
    if (summary == null) return null;
    if (task.type.startsWith('import-')) {
      final dryRun = summary['dryRun'] == true;
      return switch (summary['target']) {
        final String target when target.isNotEmpty =>
          dryRun
              ? l10n.toolsImportTargetDryRun(target)
              : l10n.toolsImportTarget(target),
        _ => dryRun ? l10n.toolsImportDryRun : null,
      };
    }
    if (task.type == 'health-fix') {
      final scoped = summaryCount(summary['scoped']);
      return scoped == null || scoped < 1
          ? null
          : l10n.toolsHealthScoped(scoped);
    }
    return null;
  }

  /// The titles a download's summary lists under [key], in order.
  List<String> _titles(String key) => switch ((task.type, task.summary?[key])) {
    ('acquire', final List<Object?> titles) => [
      for (final title in titles)
        if (title is String && title.isNotEmpty) title,
    ],
    _ => const <String>[],
  };

  /// What the source would not deliver, the first of them by name; null
  /// when it delivered all.
  String? _skippedLine(AppLocalizations l10n) {
    final titles = _titles('skipped');
    if (titles.isEmpty) return null;
    final named = titles.take(_entryTitlesShown).join(', ');
    final rest = titles.length - _entryTitlesShown;
    return rest > 0
        ? l10n.toolsAcquireSkippedMore(named, rest)
        : l10n.toolsAcquireSkipped(named);
  }

  /// Where a finished task's tap goes, and its name, which the forward
  /// glyph gives a screen reader. Null when it goes nowhere: a running
  /// task is not done being followed, and a failure with no stored report
  /// explains itself inline.
  ({VoidCallback go, String name})? _openAction(
    BuildContext context,
    WidgetRef ref,
  ) {
    final l10n = context.l10n;
    if (task.state == 'failed') {
      final summary = _report;
      if (summary == null) return null;
      return (
        go: () => _showSummary(context, summary),
        name: l10n.toolsOpenReport,
      );
    }
    if (task.state != 'done') return null;
    final results = task.resultPids;
    // With no entry waiting for a review, a download has only the playlist
    // made with it to show, and a sync that downloaded its own.
    final sync = task.type == 'playlist-sync';
    if (_opensEntries &&
        results.length == _imported &&
        !(sync && results.isEmpty)) {
      final playlist = sync ? task.itemPid : madePlaylist(task);
      // Only one on the caller's own list: an administrator sees every
      // account's tasks, and a playlist can be deleted since.
      if (playlist != null) {
        final playlists = ref.watch(playlistsProvider);
        if (playlists.value?.any((p) => p.pid == playlist) ?? false) {
          return (
            go: () => context.go(WaxRoute.playlist(playlist)),
            name: l10n.uploadsAcquirePlaylistOpen,
          );
        }
        // Nowhere until the list is read, rather than somewhere else first.
        if (!playlists.hasValue && !playlists.hasError) return null;
      }
      if (results.isEmpty) return null;
    }
    // A download's results are review entries: one is opened, decided or
    // not, and several are where they went.
    if (task.type == 'acquire' || results.any((pid) => pid.startsWith('rv-'))) {
      if (results.length == 1) {
        return (
          go: () => context.go(WaxRoute.reviewEntry(results.single)),
          name: l10n.toolsOpenReviewEntry,
        );
      }
      return (
        go: () => unawaited(_openEntries(context, ref, results.toSet())),
        name: results.length == _imported
            ? l10n.toolsOpenReviewDecided
            : l10n.toolsOpenReviewQueue,
      );
    }
    final summary = _report;
    if (results.isEmpty) {
      if (summary == null) return null;
      return (
        go: () => _showSummary(context, summary),
        name: l10n.toolsOpenReport,
      );
    }
    return (
      go: results.length == 1
          ? () => unawaited(_openResult(context, ref, results.single))
          : () => unawaited(_pickResult(context, ref, results)),
      name: l10n.toolsOpenResult(results.length),
    );
  }

  /// What opening its entries runs as.
  String get _opening => 'task-open-${task.id}';

  /// Opens the review queue on what waits while one of [entries] does, and
  /// on Decided where none is left. By one read of what waits, newest first:
  /// it tells unless more came since than it holds, and then, or where it
  /// fails, the queue opens on what waits.
  Future<void> _openEntries(
    BuildContext context,
    WidgetRef ref,
    Set<String> entries,
  ) => ref.read(pendingActionsProvider.notifier).run(_opening, () async {
    final asked = AskedFrom.of(context);
    var waits = false;
    if (entries.length != _imported) {
      try {
        final page = await ref
            .read(repositoryProvider)
            .listReviewQueue(status: ReviewFilter.pending.status, limit: 200);
        waits =
            page.entries.any((entry) => entries.contains(entry.id)) ||
            page.nextCursor != null &&
                !(page.entries.lastOrNull?.createdAt.isBefore(task.createdAt) ??
                    false);
      } on WaxDeckApiException {
        waits = true;
      }
      if (!context.mounted || asked.left) return;
    }
    ref
        .read(reviewFilterProvider.notifier)
        .select(waits ? ReviewFilter.pending : ReviewFilter.decided);
    context.go(WaxRoute.review);
  });

  /// Resolves one produced item and opens it the way a home card does:
  /// per medium, playing a track into the dock.
  Future<void> _openResult(
    BuildContext context,
    WidgetRef ref,
    String pid,
  ) async {
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    try {
      final item = await ref.read(repositoryProvider).getItem(pid);
      asked.settled(ShellChannel.tasks, 'open:$pid');
      if (!context.mounted) return;
      openHomeItem(context, ref, item, PlayProgress.none);
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.tasks,
        location: asked.location,
        channel: ShellChannel.tasks,
        subject: 'open:$pid',
        name: _named(l10n),
      );
    }
  }

  /// A small sheet naming everything the task produced, one row each.
  Future<void> _pickResult(
    BuildContext context,
    WidgetRef ref,
    List<String> pids,
  ) async {
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    final List<ItemDetail> items;
    try {
      items = await Future.wait([
        for (final pid in pids) ref.read(repositoryProvider).getItem(pid),
      ]);
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.tasks,
        location: asked.location,
        channel: ShellChannel.tasks,
        subject: 'open:${task.id}',
        name: _named(l10n),
      );
      return;
    }
    asked.settled(ShellChannel.tasks, 'open:${task.id}');
    if (!context.mounted) return;
    await showWaxSheet<void>(
      context: context,
      builder: (sheetContext) {
        final colors = WaxColors.of(sheetContext);
        return SafeArea(
          child: ListView(
            shrinkWrap: true,
            padding: const EdgeInsets.symmetric(vertical: WaxSpace.s8),
            children: <Widget>[
              for (final item in items)
                WaxInkTappable(
                  label: item.title,
                  onPressed: () {
                    Navigator.of(sheetContext).pop();
                    openHomeItem(context, ref, item, PlayProgress.none);
                  },
                  child: Padding(
                    padding: const EdgeInsets.symmetric(
                      horizontal: WaxSpace.s16,
                      vertical: WaxSpace.s12,
                    ),
                    child: Text(
                      item.title,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: WaxType.body.copyWith(color: colors.textPrimary),
                    ),
                  ),
                ),
            ],
          ),
        );
      },
    );
  }

  void _showSummary(BuildContext context, Map<String, Object?> summary) {
    final l10n = context.l10n;
    showDialog<void>(
      context: context,
      builder: (dialogContext) {
        final colors = WaxColors.of(dialogContext);
        return WaxFormDialog(
          key: const Key('task-summary-dialog'),
          title: Text(_typeLabel(l10n, task.type, task.summary)),
          width: WaxFormDialog.wide,
          actions: <Widget>[
            WaxButton(
              label: l10n.commonClose,
              kind: WaxButtonKind.text,
              onPressed: () => Navigator.of(dialogContext).pop(),
            ),
          ],
          children: <Widget>[
            WaxProse(
              const JsonEncoder.withIndent('  ').convert(summary),
              style: WaxType.monoData.copyWith(color: colors.textSecondary),
            ),
          ],
        );
      },
    );
  }

  Future<void> _dismiss(BuildContext context, WidgetRef ref) async {
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    try {
      await ref.read(toolTasksProvider.notifier).dismiss(task.id);
      settleTask(asked, task.id);
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.tasks,
        location: asked.location,
        channel: ShellChannel.tasks,
        subject: 'dismiss:${task.id}',
        name: l10n.toolsDismissTask(_named(l10n)),
      );
    }
  }

  Future<void> _cancel(BuildContext context, WidgetRef ref) async {
    final asked = AskedFrom.of(context);
    final notifier = ref.read(toolTasksProvider.notifier);
    final l10n = context.l10n;
    if (_hasStaged) {
      final confirmed = await showDialog<bool>(
        context: context,
        builder: (dialogContext) => AlertDialog(
          title: Text(l10n.toolsCancelTitle),
          content: WaxProse(l10n.toolsCancelBody),
          actions: <Widget>[
            WaxButton(
              label: l10n.toolsCancelKeep,
              kind: WaxButtonKind.text,
              onPressed: () => Navigator.of(dialogContext).pop(false),
            ),
            WaxButton(
              label: l10n.toolsCancelAction,
              semanticsId: SemanticsIds.taskCancelConfirm,
              onPressed: () => Navigator.of(dialogContext).pop(true),
            ),
          ],
        ),
      );
      if (confirmed != true) return;
    }
    try {
      await notifier.cancel(task.id);
      asked.settled(ShellChannel.tasks, 'cancel:${task.id}');
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.tasks,
        location: asked.location,
        channel: ShellChannel.tasks,
        subject: 'cancel:${task.id}',
        name: l10n.toolsCancelTask(_named(l10n)),
      );
    }
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    // A bar for work under way: over a task that waits, a finished one
    // reads as done.
    final running =
        (task.state == 'running' && !_waiting) || task.state == 'queued';
    final waitReason = _waiting ? task.waitReason : null;
    final retryAt = task.retryAt;
    final typeLabel = _title(l10n);
    final named = _named(l10n);
    final open = _openAction(context, ref);
    final error = task.error;
    // A failure's code says it in this app's words; the server's own
    // sentence stays under it as detail. Without a code the sentence is
    // all there is, and a code this app does not know falls back to it.
    // `internal` is what the server says when it has nothing more
    // specific, so its sentence, when there is one, is the better headline.
    final code =
        task.state == 'failed' &&
            !(task.errorCode == 'internal' && (error?.isNotEmpty ?? false))
        ? task.errorCode
        : null;
    final stopped = code == null || task.type != 'restore-files'
        ? null
        : explainRestoreStopped(l10n, code, task.errorParams);
    final headline = code == null
        ? null
        : stopped ??
              explainError(
                l10n,
                WaxDeckApiException(
                  code: code,
                  message: error ?? '',
                  params: task.errorParams,
                ),
              );
    final coded = headline != null && headline.isNotEmpty;
    final activity = running && task.state == 'running' ? task.activity : null;
    final activityCaption = activity == null
        ? null
        : _activityCaption(l10n, task.type, task.summary?['source'], activity);
    final summary = task.summary;
    final summaryCounters = summary == null ? null : summaryLine(l10n, summary);
    final result = _resultLabel(l10n);
    final damaged = summaryCount(summary?['damagedSeconds']);
    // The pids, plainly: three queued CUE splits are three rows reading
    // "CUE split", and which failed - and what a dismiss is about to
    // remove - needs the source named. The produced list is the same
    // answer for the other end; the tap resolves titles, this line is
    // legible without one. An acquisition's results are review entries
    // rather than library items, so they are counted by the result
    // label and never listed as produced.
    final results = task.resultPids;
    final produced =
        task.type == 'acquire' || results.any((pid) => pid.startsWith('rv-'))
        ? const <String>[]
        : results;
    final queuedDetail = _queuedDetail(l10n);
    final entryTitles = _titles('entries');
    final shownTitles = min(entryTitles.length, _entryTitlesShown);
    // What the task opened, less what is drawn; nothing under no titles.
    final unseenEntries = shownTitles == 0 ? 0 : results.length - shownTitles;
    // How many of its list a download took where it was cut, zero where the
    // server did not say.
    final cutAt = task.type == 'acquire' && summary?['truncated'] == true
        ? summaryCount(summary?['limit']) ?? 0
        : null;
    final known = task.type == 'acquire'
        ? summaryCount(summary?['known']) ?? 0
        : 0;
    final skipped = _skippedLine(l10n);
    final subject = [
      ?_untitledUrl,
      if (task.itemPid != null) task.itemPid!,
      if (produced.isNotEmpty) l10n.toolsProduced(produced.join(', ')),
    ].join(' · ');
    // A region, not one merged button: a raw InkWell on purpose, since the
    // row's dismiss and show-all controls cannot live inside a merged node.
    return Semantics(
      identifier: SemanticsIds.taskRow(task.id),
      container: true,
      explicitChildNodes: true,
      child: InkWell(
        onTap: open?.go,
        child: Padding(
          padding: const EdgeInsets.symmetric(
            horizontal: WaxSpace.s16,
            vertical: WaxSpace.s12,
          ),
          child: Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              Padding(
                padding: const EdgeInsets.only(top: WaxSpace.s4),
                child: WaxIcon(_glyph, size: 20, color: colors.textSecondary),
              ),
              const SizedBox(width: WaxSpace.s12),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: <Widget>[
                    _TaskHeading(
                      title: typeLabel,
                      status: _statusLabel(l10n),
                      statusColor: _statusColor(colors),
                    ),
                    if (subject.isNotEmpty) ...<Widget>[
                      const SizedBox(height: WaxSpace.s4),
                      Text(
                        subject,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: WaxType.monoData.copyWith(
                          color: colors.textTertiary,
                        ),
                      ),
                    ],
                    if (queuedDetail != null) ...<Widget>[
                      const SizedBox(height: WaxSpace.s4),
                      Text(
                        queuedDetail,
                        style: WaxType.caption.copyWith(
                          color: colors.textSecondary,
                        ),
                      ),
                    ],
                    RelativeTimeLine(
                      at: _finished(task)
                          ? task.finishedAt ?? task.createdAt
                          : task.createdAt,
                      kind: _finished(task)
                          ? RelativeTimeKind.finished
                          : RelativeTimeKind.queued,
                    ),
                    if (running) ...<Widget>[
                      const SizedBox(height: WaxSpace.s8),
                      WaxProgressBar(value: _barValue),
                    ],
                    if (activityCaption != null) ...<Widget>[
                      const SizedBox(height: WaxSpace.s4),
                      Text(
                        activityCaption,
                        style: WaxType.caption.copyWith(
                          color: colors.textSecondary,
                        ),
                      ),
                    ],
                    // Only the phases whose source reports activity can go
                    // quiet: the others work without telling it.
                    if (activity != null &&
                        const {
                          'downloading',
                          'listing',
                        }.contains(activity.phase))
                      _Stall(at: activity.at),
                    if (waitReason != null) ...<Widget>[
                      const SizedBox(height: WaxSpace.s4),
                      Text(
                        _waitSentence(l10n, task.type, waitReason),
                        style: WaxType.caption.copyWith(
                          color: colors.textSecondary,
                        ),
                      ),
                      if (retryAt != null) _NextTry(at: retryAt),
                    ],
                    // Until a merge or split ends, its sources are in the
                    // trash and the book is missing for everyone.
                    if (task.bookInTrash &&
                        task.state == 'running') ...<Widget>[
                      const SizedBox(height: WaxSpace.s4),
                      Text(
                        l10n.toolsBookInTrash,
                        style: WaxType.caption.copyWith(
                          color: colors.textSecondary,
                        ),
                      ),
                    ],
                    // A wait's error is the server's account of what it
                    // waits out: detail under the sentence, not a failure.
                    if (coded) ...<Widget>[
                      const SizedBox(height: WaxSpace.s4),
                      _TaskAccount(
                        text: headline,
                        style: WaxType.caption.copyWith(color: colors.error),
                        onTap: open?.go,
                      ),
                      if (error != null &&
                          error.isNotEmpty &&
                          error != headline)
                        _TaskDetail(
                          taskId: task.id,
                          text: error,
                          style: WaxType.caption.copyWith(
                            color: colors.textTertiary,
                          ),
                        ),
                    ] else if (error != null) ...<Widget>[
                      const SizedBox(height: WaxSpace.s4),
                      _TaskAccount(
                        text: error,
                        style: WaxType.caption.copyWith(
                          color: waitReason != null
                              ? colors.textTertiary
                              : colors.error,
                        ),
                        onTap: open?.go,
                      ),
                    ],
                    for (final line in _restored(l10n))
                      Text(
                        line,
                        style: WaxType.caption.copyWith(
                          color: colors.textSecondary,
                        ),
                      ),
                    if (result != null) ...<Widget>[
                      const SizedBox(height: WaxSpace.s4),
                      Text(
                        result,
                        style: WaxType.caption.copyWith(
                          color: colors.textSecondary,
                        ),
                      ),
                    ],
                    if (damaged != null && damaged > 0) ...<Widget>[
                      const SizedBox(height: WaxSpace.s4),
                      Text(
                        l10n.toolsDamaged(
                          context.waxL10n.spellDuration(
                            Duration(seconds: damaged),
                          ),
                        ),
                        style: WaxType.caption.copyWith(
                          color: colors.textSecondary,
                        ),
                      ),
                    ],
                    for (final title in entryTitles.take(_entryTitlesShown))
                      Text(
                        title,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: WaxType.caption.copyWith(
                          color: colors.textTertiary,
                        ),
                      ),
                    if (unseenEntries > 0)
                      Text(
                        l10n.toolsEntriesMore(unseenEntries),
                        style: WaxType.caption.copyWith(
                          color: colors.textTertiary,
                        ),
                      ),
                    if (known > 0)
                      Text(
                        l10n.toolsAcquireKnown(known),
                        style: WaxType.caption.copyWith(
                          color: colors.textSecondary,
                        ),
                      ),
                    if (skipped != null)
                      Text(
                        skipped,
                        style: WaxType.caption.copyWith(
                          color: colors.textSecondary,
                        ),
                      ),
                    if (cutAt != null)
                      Text(
                        l10n.toolsAcquireTruncated(cutAt),
                        style: WaxType.caption.copyWith(
                          color: colors.textSecondary,
                        ),
                      ),
                    if (summaryCounters != null) ...<Widget>[
                      const SizedBox(height: WaxSpace.s4),
                      Text(
                        summaryCounters,
                        key: Key('task-summary-${task.id}'),
                        style: WaxType.caption.copyWith(
                          color: colors.textTertiary,
                        ),
                      ),
                    ],
                  ],
                ),
              ),
              if (open != null)
                Padding(
                  padding: const EdgeInsets.only(
                    top: WaxSpace.s4,
                    left: WaxSpace.s8,
                  ),
                  // Named, so the row's node says where a tap goes, as
                  // the glyph says it to a sighted reader.
                  child: ref.watch(pendingActionsProvider).contains(_opening)
                      ? const WaxSpinner()
                      : WaxIcon(
                          WaxIcons.forward,
                          size: 16,
                          color: colors.textTertiary,
                          semanticLabel: open.name,
                        ),
                ),
              if (_finished(task)) ...<Widget>[
                const SizedBox(width: WaxSpace.s8),
                WaxIconButton(
                  glyph: WaxIcons.close,
                  label: l10n.toolsDismissTask(named),
                  semanticsId: SemanticsIds.taskDismiss(task.id),
                  onPressed: () => unawaited(_dismiss(context, ref)),
                ),
              ] else if (!task.cancelRequested) ...<Widget>[
                const SizedBox(width: WaxSpace.s8),
                WaxIconButton(
                  glyph: WaxIcons.close,
                  label: l10n.toolsCancelTask(named),
                  semanticsId: SemanticsIds.taskCancel(task.id),
                  onPressed: () => unawaited(_cancel(context, ref)),
                ),
              ],
            ],
          ),
        ),
      ),
    );
  }
}

/// When a waiting task tries next, as a time of day, and from that time
/// on that it is trying now: one timer turns the row over when the time
/// comes, so a screen left open does not read a next try behind it.
class _NextTry extends StatefulWidget {
  const _NextTry({required this.at});

  final DateTime at;

  @override
  State<_NextTry> createState() => _NextTryState();
}

class _NextTryState extends State<_NextTry> {
  Timer? _timer;
  var _due = false;

  @override
  void initState() {
    super.initState();
    _arm();
  }

  @override
  void didUpdateWidget(_NextTry old) {
    super.didUpdateWidget(old);
    if (old.at != widget.at) _arm();
  }

  void _arm() {
    _timer?.cancel();
    final left = widget.at.difference(DateTime.now());
    _due = left <= Duration.zero;
    if (!_due) {
      _timer = Timer(left, () {
        if (mounted) setState(() => _due = true);
      });
    }
  }

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return Text(
      _due
          ? l10n.toolsWaitTryingNow
          : l10n.toolsWaitNextTry(l10n.formatTimeOfDay(widget.at)),
      style: WaxType.caption.copyWith(
        color: WaxColors.of(context).textTertiary,
      ),
    );
  }
}

/// How long a running task has shown no sign of work, once that passes
/// two minutes: one timer turns the line on at the threshold and then
/// keeps its count a minute at a time, so a screen left open does not
/// read a stall that has cleared or one that has grown.
class _Stall extends StatefulWidget {
  const _Stall({required this.at});

  /// The last activity the server saw.
  final DateTime at;

  /// How old the last activity may be before the row says so.
  static const threshold = Duration(minutes: 2);

  @override
  State<_Stall> createState() => _StallState();
}

class _StallState extends State<_Stall> {
  Timer? _timer;

  @override
  void initState() {
    super.initState();
    _arm();
  }

  @override
  void didUpdateWidget(_Stall old) {
    super.didUpdateWidget(old);
    if (old.at != widget.at) _arm();
  }

  void _arm() {
    _timer?.cancel();
    final age = clock.now().difference(widget.at);
    final left = age < _Stall.threshold
        ? _Stall.threshold - age
        : Duration(milliseconds: 60000 - age.inMilliseconds % 60000);
    _timer = Timer(left, () {
      if (!mounted) return;
      setState(() {});
      _arm();
    });
  }

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final age = clock.now().difference(widget.at);
    if (age < _Stall.threshold) return const SizedBox.shrink();
    return Padding(
      padding: const EdgeInsets.only(top: WaxSpace.s4),
      child: Text(
        context.l10n.toolsActivityStalled(age.inMinutes),
        style: WaxType.caption.copyWith(
          color: WaxColors.of(context).textSecondary,
        ),
      ),
    );
  }
}

/// The server's own words under a failure it also gave a code for: shut
/// until asked, since the sentence above already says it.
class _TaskDetail extends StatefulWidget {
  const _TaskDetail({
    required this.taskId,
    required this.text,
    required this.style,
  });

  final String taskId;
  final String text;
  final TextStyle style;

  @override
  State<_TaskDetail> createState() => _TaskDetailState();
}

class _TaskDetailState extends State<_TaskDetail> {
  var _open = false;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        WaxButton(
          label: _open ? l10n.toolsHideDetails : l10n.toolsShowDetails,
          kind: WaxButtonKind.inline,
          semanticsId: SemanticsIds.taskErrorDetails(widget.taskId),
          onPressed: () => setState(() => _open = !_open),
        ),
        if (_open) _TaskAccount(text: widget.text, style: widget.style),
      ],
    );
  }
}

/// A row's title and its state: side by side while the state takes no
/// more than half the line, the state under the title once large type or
/// a long word would push it past the row's edge.
class _TaskHeading extends StatelessWidget {
  const _TaskHeading({
    required this.title,
    required this.status,
    required this.statusColor,
  });

  final String title;
  final String status;
  final Color statusColor;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final heading = Text(
      title,
      maxLines: 1,
      overflow: TextOverflow.ellipsis,
      style: WaxType.titleItem.copyWith(color: colors.textPrimary),
    );
    final style = WaxType.overline.copyWith(color: statusColor);
    return LayoutBuilder(
      builder: (context, constraints) {
        final painter = TextPainter(
          text: TextSpan(text: status, style: style),
          textDirection: Directionality.of(context),
          textScaler: MediaQuery.textScalerOf(context),
          maxLines: 1,
        )..layout();
        final width = painter.width;
        painter.dispose();
        if (width + WaxSpace.s8 <= constraints.maxWidth / 2) {
          return Row(
            children: <Widget>[
              Expanded(child: heading),
              const SizedBox(width: WaxSpace.s8),
              Text(status, style: style),
            ],
          );
        }
        return Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: <Widget>[
            heading,
            Text(status, style: style),
          ],
        );
      },
    );
  }
}

/// A task's own account, folded to its first lines when it runs longer
/// (a merge of sixty files names sixty), and selectable: it says where
/// the files are, which is what whoever puts them right copies out.
class _TaskAccount extends StatefulWidget {
  const _TaskAccount({required this.text, required this.style, this.onTap});

  final String text;
  final TextStyle style;
  final VoidCallback? onTap;

  @override
  State<_TaskAccount> createState() => _TaskAccountState();
}

class _TaskAccountState extends State<_TaskAccount> {
  /// How many lines show while folded.
  static const _lines = 4;

  var _open = false;
  var _overflows = false;

  @override
  Widget build(BuildContext context) {
    final style = widget.style;
    final line = MediaQuery.textScalerOf(context).lineOf(style);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        ClampedBox(
          budget: line * _lines,
          clamped: !_open,
          onOverflow: (value) {
            if (!mounted || value == _overflows) return;
            setState(() => _overflows = value);
          },
          child: WaxProse(widget.text, style: style, onTap: widget.onTap),
        ),
        // Only where there is more: a short account gets no control that
        // opens nothing.
        if (_overflows)
          WaxButton(
            label: _open
                ? context.l10n.toolsShowLess
                : context.l10n.toolsShowAll,
            kind: WaxButtonKind.inline,
            onPressed: () => setState(() => _open = !_open),
          ),
      ],
    );
  }
}

/// Everything a fix left alone, whatever the reasons, or null when none.
int? _skippedTotal(Object? skipped) {
  if (skipped is! Map) return null;
  final total = skipped.values.fold<int>(
    0,
    (sum, n) => sum + (summaryCount(n) ?? 0),
  );
  return total == 0 ? null : total;
}

/// The named counters summed, an absent one as zero.
int _sum(Map<Object?, Object?> counts, List<String> keys) =>
    keys.fold(0, (sum, key) => sum + (summaryCount(counts[key]) ?? 0));

/// What a catalog repair deleted as unused, by its summary's counters.
const _reclaimedCounts = [
  'artSourcesReclaimed',
  'thumbnailsReclaimed',
  'tagProvenanceReclaimed',
  'strandedTagRowsReclaimed',
  'strandedAssignmentsReclaimed',
];

/// The counts of a catalog check that hold it back from consistent: all
/// but the playlist numbering, the recounts a scan owes and the unused rows.
const _driftCounts = [
  'itemsMissingFromSearch',
  'orphanSearchRows',
  'artistRollupDrift',
  'genreRollupDrift',
  'releaseGroupRollupDrift',
  'sortKeyDrift',
  'sortSpellingDrift',
  'bookDurationDrift',
  'bookIsbnKeyDrift',
  'albumYearDrift',
  'albumCreditDrift',
  'albumValueDrift',
  'originalDateDrift',
  'composerDrift',
  'releaseYearDrift',
  'coverDrift',
];
