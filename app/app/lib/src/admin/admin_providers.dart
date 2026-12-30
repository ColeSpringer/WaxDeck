import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import '../auth/auth_controller.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../sync/catalog_writes.dart';

/// Server-wide switches (requests to join, read-only, backup retention). Shared by
/// the server settings section and the backups screen's retention
/// fields, so both see one stored value.
class AdminSettingsController extends AsyncNotifier<AdminSettings> {
  /// The write in flight, so a second change queues behind it and the
  /// answers land in order.
  Future<void>? _pending;

  @override
  Future<AdminSettings> build() =>
      ref.watch(repositoryProvider).getAdminSettings();

  /// The plan writes that have not answered.
  final _planWrites = <Future<void>>{};

  /// Stores the settings [change] names and nothing else, so another
  /// administrator's edits to the rest stand; rethrows the structured
  /// error so callers can surface it next to the control that changed.
  /// The answer is the whole stored document.
  Future<void> edit(AdminSettingsChange change) =>
      _inTurn((repository) => repository.putAdminSettings(change));

  /// Stores the backup plan [change] makes of the one the server holds
  /// when its turn comes. The plan is stored whole, so it is read first:
  /// this cache is one screen's, and another device may have stored a
  /// plan since.
  Future<void> editBackupPlan(BackupPlan Function(BackupPlan) change) {
    final write = _inTurn((repository) async {
      final held = await repository.getAdminSettings();
      return repository.putAdminSettings(
        AdminSettingsChange(backupPlan: change(held.backupPlan)),
      );
    });
    _planWrites.add(write);
    write.whenComplete(() => _planWrites.remove(write)).ignore();
    return write;
  }

  /// Completes once the plan writes queued by now have answered, with an
  /// error where one of them was refused.
  Future<void> get backupPlanStored => Future.wait([..._planWrites]);

  /// Reads the settings again for a screen that opens on ones read before,
  /// keeping those until the answer is there. In turn with the writes, so
  /// a late answer never puts an older document back.
  Future<void> reread() async {
    final built = ref;
    final read = _inTurn((repository) => repository.getAdminSettings());
    try {
      await read;
    } on Object catch (error, stack) {
      // A write queued behind answers for the document itself.
      if (!built.mounted || !identical(_pending, read)) return;
      // A refusal is final and is shown. Anything else is left to the
      // provider's own retries, as a first read's failure is.
      if (retryUnlessRefused(0, error) == null) {
        state = AsyncError(error, stack);
      } else {
        built.invalidateSelf();
      }
    }
  }

  /// Runs [ask] once every request ahead of it has answered, and takes
  /// its answer as the stored document.
  Future<void> _inTurn(
    Future<AdminSettings> Function(WaxDeckRepository repository) ask,
  ) {
    final ahead = _pending;
    // This build's own ref: the provider is built again for another account
    // or server, and a late answer is not theirs.
    final built = ref;
    // The asking account's, whenever its turn comes.
    final repository = built.read(repositoryProvider);
    final run = () async {
      if (ahead != null) {
        try {
          await ahead;
        } on Object {
          // A failure ahead in the queue is that caller's to report.
        }
      }
      final stored = await ask(repository);
      if (built.mounted) state = AsyncData(stored);
    }();
    _pending = run;
    return run;
  }
}

final adminSettingsProvider =
    AsyncNotifierProvider<AdminSettingsController, AdminSettings>(
      AdminSettingsController.new,
      retry: retryUnlessRefused,
    );

/// Transcoding concurrency and bitrate ceilings.
class TranscodingLimitsController extends AsyncNotifier<TranscodingLimits> {
  @override
  Future<TranscodingLimits> build() =>
      ref.watch(repositoryProvider).getTranscodingLimits();

  Future<void> save(TranscodingLimits limits) async {
    final stored = await ref
        .read(repositoryProvider)
        .putTranscodingLimits(limits);
    state = AsyncData(stored);
  }
}

final transcodingLimitsProvider =
    AsyncNotifierProvider<TranscodingLimitsController, TranscodingLimits>(
      TranscodingLimitsController.new,
      retry: retryUnlessRefused,
    );

/// Transfer speed limits: what the server sends and what it fetches.
class TransferLimitsController extends AsyncNotifier<TransferLimits> {
  @override
  Future<TransferLimits> build() =>
      ref.watch(repositoryProvider).getTransferLimits();

  Future<void> save(TransferLimits limits) async {
    final stored = await ref.read(repositoryProvider).putTransferLimits(limits);
    state = AsyncData(stored);
  }
}

final transferLimitsProvider =
    AsyncNotifierProvider<TransferLimitsController, TransferLimits>(
      TransferLimitsController.new,
      retry: retryUnlessRefused,
    );

/// What the transcoder is doing right now, read once when the settings
/// screen opens and again when somebody asks.
///
/// Deliberately not polled: this is a form being edited, not a monitor,
/// and a number that moved while nobody was looking is a distraction
/// under three fields somebody is typing in. The refresh affordance is
/// the whole of the freshness story.
final transcodingActivityProvider = FutureProvider<TranscodingActivity>(
  (ref) => ref.watch(repositoryProvider).getTranscodingActivity(),
);

/// How often the dashboard asks again what the sidecar last said: a read
/// of the server's memory, while the server pings it every five minutes
/// on its own phase, so the tile trails the sidecar by about a minute.
const sidecarStatusPoll = Duration(minutes: 1);

/// What the attestation sidecar said when the server last asked it, read
/// again on [sidecarStatusPoll] while the dashboard shows it and afresh
/// on each visit. No retry: a failed read loses the tile rather than
/// holding it on a skeleton through the backoff.
final sidecarStatusProvider = FutureProvider.autoDispose<SidecarStatus>((ref) {
  final again = Timer(sidecarStatusPoll, ref.invalidateSelf);
  ref.onDispose(again.cancel);
  return ref.watch(repositoryProvider).getSidecarStatus();
}, retry: (_, _) => null);

/// The three maintenance schedules, refetched after every save so last
/// and next run times stay honest.
class SchedulesController extends AsyncNotifier<List<Schedule>> {
  @override
  Future<List<Schedule>> build() =>
      ref.watch(repositoryProvider).listSchedules();

  /// Saves one schedule; rethrows validation errors (a bad cron) for
  /// the row to show.
  Future<void> save(
    String kind, {
    required String cron,
    required bool enabled,
  }) async {
    final stored = await ref
        .read(repositoryProvider)
        .putSchedule(kind, cron: cron, enabled: enabled);
    final current = state.value;
    if (current == null) return;
    state = AsyncData([
      for (final schedule in current)
        if (schedule.kind == stored.kind) stored else schedule,
    ]);
  }
}

final schedulesProvider =
    AsyncNotifierProvider<SchedulesController, List<Schedule>>(
      SchedulesController.new,
      retry: retryUnlessRefused,
    );

/// How often the archive list is read while one is being made.
const backupsRunningPoll = Duration(seconds: 5);

/// The backup archive list, newest first: read again every few seconds
/// while an archive is being made, and when the inbox files the news that
/// one finished or failed.
class BackupsController extends AsyncNotifier<List<Backup>> {
  @override
  Future<List<Backup>> build() async {
    // This build's own ref: [ref] answers for whichever build is newest.
    final built = ref;
    // News is a backup row this read had not seen, or one it had that has
    // since moved: a second backup folds into the same row under the same
    // id and moves its `updatedAt`. Compared with the server's own stamp,
    // not this device's clock.
    bool isBackupRow(WaxNotification row) =>
        row.event == 'backup-completed' || row.event == 'backup-failed';
    final known = {
      for (final row in ref.read(notificationsProvider).value?.rows ?? [])
        if (isBackupRow(row)) row.id: row.at,
    };
    ref.listen(notificationsProvider, (_, next) {
      final news = next.value?.rows.any(
        (row) =>
            isBackupRow(row) &&
            (!known.containsKey(row.id) || known[row.id] != row.at),
      );
      if ((news ?? false) && built.mounted) built.invalidateSelf();
    });
    final backups = await ref.watch(repositoryProvider).listBackups();
    if (backups.any((b) => b.state == 'running') && built.mounted) {
      final poll = Timer(backupsRunningPoll, () {
        if (built.mounted) built.invalidateSelf();
      });
      built.onDispose(poll.cancel);
    }
    return backups;
  }
}

final backupsProvider = AsyncNotifierProvider<BackupsController, List<Backup>>(
  BackupsController.new,
  retry: retryUnlessRefused,
);

/// How often the libraries are read again while one is being counted.
const backupComponentsPoll = Duration(seconds: 3);

/// What a backup can take and the room it has, read when the screen opens,
/// again while the server is still counting a library's files, and when
/// what counts as unchanged or what is needed moves: a backup ends or
/// loses an archive, or another compression is stored.
class BackupComponentsController extends AsyncNotifier<BackupComponents> {
  /// How many reads have answered, to tell one from the next.
  int answered = 0;

  @override
  Future<BackupComponents> build() async {
    // This build's own ref: [ref] answers for whichever build is newest.
    final built = ref;
    ref.listen(backupsProvider, (previous, next) {
      final before = previous?.value;
      final now = next.value;
      if (before == null || now == null) return;
      if (_archives(before) != _archives(now) && built.mounted) {
        built.invalidateSelf();
      }
    });
    ref.listen(
      adminSettingsProvider.select(
        (read) => switch (read.value?.backupPlan) {
          final plan? => (plan.databaseCompression, plan.audioCompression),
          null => null,
        },
      ),
      (before, now) {
        if (before != null && now != null && before != now && built.mounted) {
          built.invalidateSelf();
        }
      },
    );
    final components = await ref
        .watch(repositoryProvider)
        .getBackupComponents();
    if (built.mounted) answered++;
    if (components.libraries.any((l) => l.measuring) && built.mounted) {
      final poll = Timer(backupComponentsPoll, () {
        if (built.mounted) built.invalidateSelf();
      });
      built.onDispose(poll.cancel);
    }
    return components;
  }

  /// What the ended backups hold, to tell when that has moved.
  static String _archives(List<Backup> backups) => [
    for (final backup in backups)
      if (backup.state != 'running')
        '${backup.id}:${backup.parts.map((p) => p.state).join(',')}',
  ].join(';');
}

final backupComponentsProvider =
    AsyncNotifierProvider.autoDispose<
      BackupComponentsController,
      BackupComponents
    >(BackupComponentsController.new, retry: retryUnlessRefused);

/// Recent catalog jobs, newest first, after any still running that newer
/// ones pushed out of the window. The dashboard counts what is running;
/// the tasks screen is where one is watched; the sync binder refetches
/// it on every job marker. An administrator's: anyone else is refused,
/// and a refusal is not retried.
final adminJobsProvider = AsyncNotifierProvider<AdminJobsController, List<Job>>(
  AdminJobsController.new,
  retry: retryUnlessRefused,
);

class AdminJobsController extends AsyncNotifier<List<Job>> {
  /// Counts the list's reads, so a reply knows whether one came after it.
  int _reads = 0;

  /// The jobs whose cancel the server answered, until a read shows them
  /// ended or gone.
  final _canceled = <String>{};

  /// The jobs dismissed here, until a read no longer holds them: this list
  /// is read again on every step of a running job, and a read the server
  /// answered before the hide must not bring a row back.
  final _dismissed = <String>{};

  /// The account that dismissed them.
  String? _account;

  @override
  Future<List<Job>> build() async {
    // A dismiss hides a job from one account: another's list holds it.
    final account = ref.watch(signedInAccountProvider);
    if (account != _account) _dismissed.clear();
    _account = account;
    _reads++;
    final jobs = await ref.watch(repositoryProvider).listJobs();
    _canceled.retainWhere((pid) => jobs.any((job) => job.pid == pid));
    _dismissed.retainWhere((pid) => jobs.any((job) => job.pid == pid));
    return _keepCancels(_withoutDismissed(jobs));
  }

  /// Takes one ended job out of this account's list, in place as a tool
  /// task's dismiss does. A job gone since counts as dismissed. Other
  /// refusals propagate; the row's control answers for them.
  Future<void> dismiss(String pid) async {
    try {
      await ref.read(repositoryProvider).clearJob(pid);
    } on WaxDeckApiException catch (e) {
      if (e.statusCode != 404) rethrow;
    }
    if (!ref.mounted) return;
    _dismissed.add(pid);
    final current = state.value;
    if (current != null) state = AsyncData(_withoutDismissed(current));
  }

  List<Job> _withoutDismissed(List<Job> jobs) => [
    for (final job in jobs)
      if (!_dismissed.contains(job.pid)) job,
  ];

  /// Asks a job to stop, and puts the server's answer in its row until
  /// the list's next read: running with the cancel asked for, or as it
  /// ended. A job gone since leaves the list. A read begun while the
  /// cancel was out is newer than its answer, which then only keeps the
  /// cancel asked for on its row; so does every read until one shows the
  /// job ended, as one the server answered before it took the cancel
  /// does not.
  Future<void> cancel(String pid) async {
    final reads = _reads;
    Job? answered;
    try {
      answered = await ref.read(repositoryProvider).cancelJob(pid);
    } on WaxDeckApiException catch (e) {
      if (e.statusCode != 404) rethrow;
    }
    if (!ref.mounted) return;
    if (answered == null) {
      _canceled.remove(pid);
    } else {
      _canceled.add(pid);
    }
    final current = state.value;
    if (current == null) return;
    if (_reads == reads) {
      state = AsyncData([
        for (final job in current)
          if (job.pid != pid) job else ?answered,
      ]);
      return;
    }
    final kept = _keepCancels(current);
    if (!identical(kept, current)) state = AsyncData(kept);
  }

  /// [jobs] with the cancel asked for on each unended row whose cancel the
  /// server answered; a row that shows its job ended lets it go. [jobs]
  /// itself when nothing changes.
  List<Job> _keepCancels(List<Job> jobs) {
    _canceled.removeAll([
      for (final job in jobs)
        if (job.ended) job.pid,
    ]);
    bool owed(Job job) => !job.cancelRequested && _canceled.contains(job.pid);
    if (!jobs.any(owed)) return jobs;
    return [
      for (final job in jobs) owed(job) ? job.withCancelRequested() : job,
    ];
  }
}

/// Whether a library scan is running, as far as the job list knows. A
/// scan covers every root, so every scan trigger reads this one.
final scanRunningProvider = Provider<bool>(
  (ref) =>
      ref
          .watch(adminJobsProvider)
          .value
          ?.any((job) => job.kind == 'scan' && job.state == 'running') ??
      false,
);

/// The catalog's libraries without counts: the permission editor and the
/// review screen's matching menu read it too, and only the libraries table
/// draws the number (see [libraryCountsProvider]).
final librariesProvider = FutureProvider<List<LibraryInfo>>(
  (ref) => ref.watch(repositoryProvider).listLibraries(),
);

/// The same libraries, with what each holds: one indexed count per
/// library, asked for by the table that shows it.
final libraryCountsProvider = FutureProvider<List<LibraryInfo>>(
  (ref) => ref.watch(repositoryProvider).listLibraries(counts: true),
  retry: retryUnlessRefused,
);

/// One library's matching behavior, keyed by pid.
class LibraryMatchingController extends AsyncNotifier<LibraryMatching> {
  LibraryMatchingController(this.libraryPid);

  final String libraryPid;

  /// The write in flight, so a second tap queues behind it instead of
  /// both reading the same base and one replace erasing the other.
  Future<void>? _pending;

  @override
  Future<LibraryMatching> build() =>
      ref.watch(repositoryProvider).getLibraryMatching(libraryPid);

  Future<void> setMode(String mode) => _update((m) => m.copyWith(mode: mode));

  Future<void> setSinglesAutoApply(bool on) =>
      _update((m) => m.copyWith(singlesAutoApply: on));

  /// The PUT replaces the whole object, so every write re-reads the
  /// stored document first: this cache is one admin's, and replacing
  /// from it would silently undo what another admin stored since.
  Future<void> _update(LibraryMatching Function(LibraryMatching) change) {
    final ahead = _pending;
    // The asking account's, whenever its turn comes.
    final repo = ref.read(repositoryProvider);
    final run = () async {
      if (ahead != null) {
        try {
          await ahead;
        } on Object {
          // A failure ahead in the queue is that caller's to report;
          // this write still starts from what the server holds.
        }
      }
      final current = await repo.getLibraryMatching(libraryPid);
      final stored = await repo.setLibraryMatching(libraryPid, change(current));
      state = AsyncData(stored);
    }();
    _pending = run;
    return run;
  }
}

final libraryMatchingProvider =
    AsyncNotifierProvider.family<
      LibraryMatchingController,
      LibraryMatching,
      String
    >(LibraryMatchingController.new);

/// Whether [library] has a matching mode to set. Not the podcast library:
/// its episodes come from their feeds, which the matching engine never
/// scores, and the server refuses a matching change on it.
bool libraryTakesMatching(LibraryInfo library) => library.media != 'podcast';

/// The canonical genre vocabulary, with the edits the editor applies.
class GenreTreeController extends AsyncNotifier<GenreTree> {
  @override
  Future<GenreTree> build() => ref.watch(repositoryProvider).getGenreTree();

  /// Stores a replacement vocabulary. An empty list clears the override
  /// and returns the instance to the shipped default, which is the
  /// contract's own "revert" and why this takes no separate verb.
  Future<void> save(List<GenreNode> genres) async {
    final writes = ref.read(catalogWritesProvider);
    final stored = await ref.read(repositoryProvider).putGenreTree(genres);
    // The vocabulary is what the genre index groups by.
    writes.landed();
    state = AsyncData(stored);
  }
}

final genreTreeProvider = AsyncNotifierProvider<GenreTreeController, GenreTree>(
  GenreTreeController.new,
  retry: retryUnlessRefused,
);

/// The staged restore, or null when none is staged.
final stagedRestoreProvider = FutureProvider<RestorePlan?>(
  (ref) => ref.watch(repositoryProvider).getStagedRestore(),
);

/// Whether the trash listing includes already-restored entries.
class TrashIncludeRestoredController extends Notifier<bool> {
  @override
  bool build() => false;

  void toggle(bool include) => state = include;
}

final trashIncludeRestoredProvider =
    NotifierProvider<TrashIncludeRestoredController, bool>(
      TrashIncludeRestoredController.new,
    );

/// The server-side trash, with restore and empty acting on it.
class TrashController extends AsyncNotifier<TrashList> {
  @override
  Future<TrashList> build() {
    final includeRestored = ref.watch(trashIncludeRestoredProvider);
    return ref
        .watch(repositoryProvider)
        .listTrash(includeRestored: includeRestored);
  }

  Future<void> restore(String trashId) async {
    final writes = ref.read(catalogWritesProvider);
    await ref.read(repositoryProvider).restoreTrashEntry(trashId);
    // What came back is in the listings again, this one's included.
    writes.landed();
  }

  Future<TrashEmptyResult> empty() async {
    final writes = ref.read(catalogWritesProvider);
    final result = await ref.read(repositoryProvider).emptyTrash();
    // What was purged is gone from this list and from an item's files.
    writes.landed();
    return result;
  }

  Future<int> purge(String trashId) async {
    final writes = ref.read(catalogWritesProvider);
    final reclaimed = await ref
        .read(repositoryProvider)
        .purgeTrashEntry(trashId);
    writes.landed();
    return reclaimed;
  }
}

final trashProvider = AsyncNotifierProvider<TrashController, TrashList>(
  TrashController.new,
  retry: retryUnlessRefused,
);

/// The generated-thumbnail cache, with the prune acting on it.
///
/// Read on the dashboard tile and on the trash screen's card, which is
/// why it is a notifier rather than two reads: a prune invalidates the
/// one provider and both surfaces re-read.
class ThumbnailCacheController extends AsyncNotifier<ThumbnailCacheReport> {
  @override
  Future<ThumbnailCacheReport> build() =>
      ref.watch(repositoryProvider).getThumbnailCache();

  /// Drops every generated copy. A budget of zero is the request, not
  /// an absent bound: the server refuses a policy with neither axis
  /// set rather than reading it as "everything".
  Future<ThumbnailPruneResult> clear() async {
    final result = await ref
        .read(repositoryProvider)
        .pruneThumbnailCache(maxBytes: 0);
    if (ref.mounted) ref.invalidateSelf();
    return result;
  }
}

/// No retry, which is what makes a failure visible.
///
/// Riverpod 3 re-runs a build that threw - ten attempts over about
/// thirteen seconds - and reports `AsyncLoading` carrying the previous
/// error in between, so the error arm is never selected and both
/// surfaces draw their skeleton for the whole backoff. A census is a
/// read of something already computed: a server that predates the
/// endpoint answers 404 and will keep answering 404, and one that is
/// busy is worth telling the operator about rather than hiding from
/// them.
final thumbnailCacheProvider =
    AsyncNotifierProvider<ThumbnailCacheController, ThumbnailCacheReport>(
      ThumbnailCacheController.new,
      retry: (_, _) => null,
    );

/// How often a running pass is asked after: no event says it ended.
const enrichmentRunningPoll = Duration(seconds: 5);

/// How often the sources that do not answer are asked after again: a read of
/// the server's memory, where the status counts the library.
const unansweredSourcesPoll = Duration(minutes: 1);

/// The outside sources the server leaves alone for now, read again on
/// [unansweredSourcesPoll] while they are shown. A failed read names none.
final unansweredSourcesProvider =
    FutureProvider.autoDispose<List<SourceUnanswered>>((ref) async {
      final again = Timer(unansweredSourcesPoll, ref.invalidateSelf);
      ref.onDispose(again.cancel);
      try {
        return await ref.watch(repositoryProvider).getEnrichmentUnanswered();
      } on WaxDeckApiException {
        return const <SourceUnanswered>[];
      }
    }, retry: (_, _) => null);

/// Enrichment's roster, coverage, phases and last pass, with the source
/// order and a run acting on it.
class EnrichmentStatusController extends AsyncNotifier<EnrichmentStatus> {
  @override
  Future<EnrichmentStatus> build() async {
    final repository = ref.watch(repositoryProvider);
    // This build's own ref: [ref] answers for whichever build is newest.
    final built = ref;
    final status = await repository.getEnrichmentStatus();
    if (status.running && built.mounted) {
      final poll = Timer.periodic(
        enrichmentRunningPoll,
        (_) => unawaited(_follow(built, repository, status.runningJob)),
      );
      built.onDispose(poll.cancel);
    }
    return status;
  }

  /// Reads the status again once the pass has ended, asking after its
  /// job alone when the status named one; a failed job read waits a beat.
  Future<void> _follow(
    Ref built,
    WaxDeckRepository repository,
    String? job,
  ) async {
    if (job != null) {
      try {
        if (!(await repository.getJob(job)).ended) return;
      } on WaxDeckApiException catch (e) {
        if (!e.isRefusal) return;
      }
    }
    if (built.mounted) built.invalidateSelf();
  }

  /// Saves the order and switches over this server's own sources, then
  /// reads the status again: a read already out answers the old order.
  Future<EnrichmentStatus> saveSources(List<EnrichmentSource> sources) async {
    final repository = ref.read(repositoryProvider);
    try {
      final stored = await repository.putEnrichmentSources(sources);
      if (ref.mounted) state = AsyncData(stored);
      return stored;
    } finally {
      if (ref.mounted) ref.invalidateSelf();
    }
  }

  /// Starts a pass; the status and the jobs are read again either way.
  Future<String> run({
    bool force = false,
    List<String> forcePhases = const [],
    List<String> phases = const [],
  }) async {
    final repository = ref.read(repositoryProvider);
    try {
      return await repository.runEnrichment(
        force: force,
        forcePhases: forcePhases,
        phases: phases,
      );
    } finally {
      if (ref.mounted) {
        ref.invalidateSelf();
        ref.invalidate(adminJobsProvider);
      }
    }
  }
}

final enrichmentStatusProvider =
    AsyncNotifierProvider.autoDispose<
      EnrichmentStatusController,
      EnrichmentStatus
    >(EnrichmentStatusController.new, retry: retryUnlessRefused);

/// The enrichment response cache, with the prune acting on it.
class EnrichmentCacheController extends AsyncNotifier<EnrichmentCacheReport> {
  @override
  Future<EnrichmentCacheReport> build() =>
      ref.watch(repositoryProvider).getEnrichmentCache();

  Future<EnrichmentCachePruneResult> prune({
    int? olderThanSeconds,
    int? maxBytes,
  }) async {
    final result = await ref
        .read(repositoryProvider)
        .pruneEnrichmentCache(
          olderThanSeconds: olderThanSeconds,
          maxBytes: maxBytes,
        );
    if (ref.mounted) ref.invalidateSelf();
    return result;
  }
}

final enrichmentCacheProvider =
    AsyncNotifierProvider.autoDispose<
      EnrichmentCacheController,
      EnrichmentCacheReport
    >(EnrichmentCacheController.new, retry: (_, _) => null);

/// An account export uploaded for an import, under the name it was
/// picked by.
typedef StagedExport = ({MigrationExport export, String name});

/// The upload a file-reading import will run from, and whether one is
/// still being sent.
typedef ExportUpload = ({StagedExport? held, bool uploading});

/// Held for the session: it waits for whoever comes back to Migrate,
/// until a run reads it or another replaces it.
class StagedExportController extends Notifier<ExportUpload> {
  @override
  ExportUpload build() {
    ref.watch(signedInAccountProvider);
    return (held: null, uploading: false);
  }

  void began() => state = (held: state.held, uploading: true);

  void ended() => state = (held: state.held, uploading: false);

  /// Holds [staged], answering the one it replaces.
  StagedExport? hold(StagedExport staged) {
    final replaced = state.held;
    state = (held: staged, uploading: state.uploading);
    return replaced;
  }

  /// Lets go of [exportId], which a run has read.
  void consumed(String exportId) {
    if (state.held?.export.pid == exportId) {
      state = (held: null, uploading: state.uploading);
    }
  }
}

final stagedExportProvider =
    NotifierProvider<StagedExportController, ExportUpload>(
      StagedExportController.new,
    );
