import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/pending_actions.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import '../tools/tool_tasks_provider.dart';
import '../uploads/audio_drop_area.dart';
import '../uploads/file_picker_port.dart';
import 'admin_console.dart';
import 'admin_providers.dart';
import 'backups_plan_card.dart';
import 'backups_reread.dart';
import 'backups_restore_files.dart';
import 'backups_words.dart';

/// What a backup takes and the backups made: start, import, download,
/// delete, staged restore, files put back, and how many the server keeps.
///
/// The maintenance timetable moved to its own console section: only one
/// of those schedules is a backup, and a library scan buried at the
/// bottom of this page was a scan nobody found.
class BackupsScreen extends StatelessWidget {
  const BackupsScreen({super.key});

  @override
  Widget build(BuildContext context) =>
      const RereadBackups(child: _BackupsPage());
}

class _BackupsPage extends ConsumerWidget {
  const _BackupsPage();

  Future<void> _pickAndImport(BuildContext context, WidgetRef ref) async {
    final picker = ref.read(filePickerProvider);
    if (picker == null) return;
    final file = await picker.pickFile(
      extensions: const {'zip'},
      label: context.l10n.adminBackupArchiveLabel,
      anyLabel: context.l10n.uploadsFileTypeAny,
    );
    if (file == null || !context.mounted) return;
    await _importArchive(context, ref, file);
  }

  /// Streams an archive up whole - never buffered in memory: archives
  /// carry both databases and a large catalog easily exceeds a hundred
  /// megabytes. Every picked reference carries a lazy reader (disk on
  /// native, the browser file handle on web).
  static Future<void> _importArchive(
    BuildContext context,
    WidgetRef ref,
    PickedAudioFile file,
  ) async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final openRead = file.openRead;
    if (openRead == null) return;
    final container = ProviderScope.containerOf(context, listen: false);
    final components = container.read(backupComponentsProvider).value;
    final subject = 'import:${file.name}';
    if (components != null && file.size > components.maxUploadBytes) {
      asked.failed(
        l10n.adminBackupImportTooBigRefused(
          file.name,
          l10n.formatBytes(components.maxUploadBytes),
          components.folder,
        ),
        about: NotificationKind.administration,
        location: WaxRoute.backups,
        channel: ShellChannel.backups,
        subject: subject,
      );
      return;
    }
    await container.read(pendingActionsProvider.notifier).run(
      PendingAction.backupImport,
      () async {
        try {
          final imported = await container
              .read(repositoryProvider)
              .importBackup(sizeBytes: file.size, openRead: () => openRead());
          container.invalidate(backupsProvider);
          final held = imported.parts.where((p) => p.held);
          // A library's archive has no databases to stage a restore of.
          final files =
              held.any((p) => p.isAudio) && !held.any((p) => p.isDatabases);
          asked.say(
            files
                ? l10n.adminBackupImportedFiles(file.name)
                : l10n.adminBackupImported(file.name),
            about: NotificationKind.administration,
            location: WaxRoute.backups,
            channel: ShellChannel.backups,
            subject: subject,
          );
        } on WaxDeckApiException catch (e) {
          asked.failed(
            explainError(l10n, e),
            about: NotificationKind.administration,
            location: WaxRoute.backups,
            channel: ShellChannel.backups,
            subject: subject,
            name: file.name,
          );
        }
      },
    );
  }

  Future<void> _cancelRestore(BuildContext context, WidgetRef ref) async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    // The container, not `ref`, past the await: the screen may be gone.
    final container = ProviderScope.containerOf(context, listen: false);
    try {
      await container.read(repositoryProvider).cancelStagedRestore();
      container.invalidate(stagedRestoreProvider);
      asked.settled(ShellChannel.backups, 'cancel-restore');
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.administration,
        location: asked.location,
        channel: ShellChannel.backups,
        subject: 'cancel-restore',
        name: l10n.adminRestoreStagedTitle,
      );
    }
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final backups = ref.watch(backupsProvider);
    final staged = ref.watch(stagedRestoreProvider).value;
    final pending = ref.watch(pendingActionsProvider);
    final picker = ref.watch(filePickerProvider);
    final sizeClass = WaxSizeClass.of(context);
    final l10n = context.l10n;
    final made = backups.value ?? const <Backup>[];
    // The one being made, or else the last, stands under the button that
    // makes one: how it ended is seen where it was begun.
    final running = made.where((b) => b.state == 'running').toList();
    final latest = running.isEmpty ? made.take(1).toList() : running;
    Widget row(Backup backup) => _BackupRow(
      key: ValueKey(SemanticsIds.backupRow(backup.id)),
      backup: backup,
    );
    return WaxScaffold(
      title: l10n.adminBackupsTitle,
      largeTitle: false,
      semanticsId: SemanticsIds.adminBackups,
      onBack: adminBack(context),
      backSemanticsId: SemanticsIds.navBack,
      // A sliver rather than a body: the drop target has to cover the
      // page to be a target at all, and the scaffold's body is an
      // adapter with no height of its own.
      slivers: <Widget>[
        SliverFillRemaining(
          child: AudioDropArea(
            formats: () async => const UploadFormatSets.only({'zip'}),
            hint: l10n.adminBackupDropHint,
            onDropped: (files) async {
              for (final file in files) {
                if (!context.mounted) return;
                await _importArchive(context, ref, file);
              }
            },
            // The cap goes INSIDE the list, not around it. This page's
            // only scrollable is the ListView - the sliver above takes
            // exactly the viewport remainder, so the outer view has
            // nothing to scroll - and a 720-wide list left-aligned in a
            // wide window would leave a wheel over the right half of an
            // admin screen doing nothing at all. Full-width list, full
            // hit area, capped content; the gutter rides the list's own
            // padding, as it does on Users next door.
            child: ListView(
              padding: sizeClass.gutter.add(
                const EdgeInsets.symmetric(vertical: WaxSpace.s16),
              ),
              children: [
                ReadingColumn(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: [
                      if (staged != null)
                        Padding(
                          padding: const EdgeInsets.only(bottom: WaxSpace.s8),
                          child: _RestoreBanner(
                            plan: staged,
                            onCancel: () => _cancelRestore(context, ref),
                          ),
                        ),
                      BackupPlanCard(
                        importButton: picker == null
                            ? null
                            : WaxButton(
                                key: const Key(SemanticsIds.backupImport),
                                label: l10n.adminBackupImportArchive,
                                icon: WaxIcons.upload,
                                kind: WaxButtonKind.tonal,
                                semanticsId: SemanticsIds.backupImport,
                                busy: pending.contains(
                                  PendingAction.backupImport,
                                ),
                                onPressed: () => _pickAndImport(context, ref),
                              ),
                      ),
                      // An error first, as the house faces read it: between
                      // retries the state is loading and still carries it.
                      switch (backups) {
                        AsyncValue(hasError: true) => AsyncFailureCard.from(
                          backups,
                          title: l10n.adminBackupsLoadError,
                          onRetry: () => ref.invalidate(backupsProvider),
                        ),
                        AsyncValue(value: _?) when made.isEmpty => Padding(
                          padding: const EdgeInsets.all(WaxSpace.s16),
                          child: Text(l10n.adminBackupsEmpty),
                        ),
                        AsyncValue(value: _?) => Column(
                          children: [
                            for (final backup in made)
                              if (latest.contains(backup)) row(backup),
                          ],
                        ),
                        _ => const SkeletonShapes(
                          shape: SkeletonShape.list,
                          count: 1,
                        ),
                      },
                      SizedBox(height: WaxLayout.of(context).sectionGap),
                      SectionHeader(title: l10n.adminBackupsRetention),
                      const _RetentionFields(),
                      if (made.length > latest.length) ...[
                        SizedBox(height: WaxLayout.of(context).sectionGap),
                        SectionHeader(title: l10n.adminBackupsEarlierTitle),
                        for (final backup in made)
                          if (!latest.contains(backup)) row(backup),
                      ],
                    ],
                  ),
                ),
              ],
            ),
          ),
        ),
      ],
    );
  }
}

class _RestoreBanner extends StatelessWidget {
  const _RestoreBanner({required this.plan, required this.onCancel});

  final RestorePlan plan;
  final VoidCallback onCancel;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return WaxBanner(
      message: l10n.adminRestoreStagedBanner(plan.backupId),
      tone: WaxBannerTone.notice,
      glyph: WaxIcons.recent,
      actionLabel: l10n.commonCancel,
      onAction: onCancel,
      semanticsId: SemanticsIds.restoreBanner,
      actionSemanticsId: SemanticsIds.restoreCancel,
    );
  }
}

/// What a row's menu can ask for.
enum _Do { download, restoreDatabases, restoreFiles, deleteArchive, delete }

class _BackupRow extends ConsumerWidget {
  const _BackupRow({required this.backup, super.key});

  final Backup backup;

  Future<void> _stageRestore(BuildContext context, WidgetRef ref) async {
    final l10n = context.l10n;
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(l10n.adminBackupRestoreTitle),
        content: WaxProse(l10n.adminBackupRestoreBody(backup.fileName)),
        actions: [
          WaxButton(
            label: l10n.commonCancel,
            kind: WaxButtonKind.text,
            onPressed: () => Navigator.of(dialogContext).pop(false),
          ),
          WaxButton(
            key: const Key('backup-restore-confirm'),
            label: l10n.adminBackupStageRestore,
            onPressed: () => Navigator.of(dialogContext).pop(true),
          ),
        ],
      ),
    );
    if (confirmed != true || !context.mounted) return;
    // Read before the await: the screen may be left while it stages, and
    // the plan is what the admin asked to see, so it is shown wherever
    // they are.
    final from = AskedFrom.of(context);
    final container = ProviderScope.containerOf(context, listen: false);
    try {
      final plan = await container
          .read(repositoryProvider)
          .stageRestore(backup.id);
      container.invalidate(stagedRestoreProvider);
      from.settled(ShellChannel.backups, 'restore:${backup.id}');
      await from.showDialogOnScreen<void>(
        builder: (_) => _RestorePlanDialog(plan: plan),
      );
    } on WaxDeckApiException catch (e) {
      from.failed(
        explainError(l10n, e),
        about: NotificationKind.administration,
        location: WaxRoute.backups,
        channel: ShellChannel.backups,
        subject: 'restore:${backup.id}',
        name: l10n.bellNameOf(backup.fileName, l10n.adminBackupStageRestore),
      );
    }
  }

  Future<void> _restoreFiles(BuildContext context, WidgetRef ref) async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final container = ProviderScope.containerOf(context, listen: false);
    final targets = await showDialog<List<BackupFilesTarget>>(
      context: context,
      builder: (_) => RestoreFilesDialog(backup: backup),
    );
    if (targets == null) return;
    final subject = 'restore-files:${backup.id}';
    try {
      await container
          .read(repositoryProvider)
          .restoreBackupFiles(backup.id, libraries: targets);
      container.invalidate(toolTasksProvider);
      asked.messenger.answer(
        l10n.adminRestoreFilesStarted,
        actionLabel: l10n.commonOpen,
        onAction: () => asked.goTo(WaxRoute.tasks),
        actionSemanticsId: SemanticsIds.openTasks,
        channel: ShellChannel.tasks,
        subject: subject,
      );
    } on WaxDeckApiException catch (e) {
      final running =
          e.code == 'conflict' && e.params?['reason'] == 'task-running';
      asked.failed(
        switch (e.code) {
          _ when running => l10n.adminRestoreFilesRunningError,
          // The server says which of the choices made it refused.
          'invalid-request' => explainRefusal(l10n, e),
          _ => explainError(l10n, e),
        },
        about: NotificationKind.administration,
        location: WaxRoute.backups,
        channel: ShellChannel.tasks,
        subject: subject,
        name: l10n.bellNameOf(backup.fileName, l10n.adminRestoreFilesAction),
      );
    }
  }

  /// Whether another listed backup points at the archive [fileName] too.
  bool _sharedArchive(List<Backup> all, String? fileName) => all.any(
    (other) =>
        other.id != backup.id &&
        other.parts.any((p) => p.held && p.fileName == fileName),
  );

  Future<void> _delete(BuildContext context, WidgetRef ref) async {
    final l10n = context.l10n;
    final all = ref.read(backupsProvider).value ?? const <Backup>[];
    final kept = <String>[];
    final gone = <String>[];
    final lost = <String>[];
    for (final part in backup.parts) {
      if (!part.isAudio || !part.held) continue;
      final name = backupPartTitle(l10n, part);
      if (_sharedArchive(all, part.fileName)) {
        kept.add(name);
      } else {
        gone.add(
          l10n.adminBackupPartSize(name, l10n.formatBytes(part.sizeBytes ?? 0)),
        );
        if (part.holdsLost) {
          lost.add(l10n.adminBackupDeleteHoldsLostBody(name));
        }
        if (part.damaged) lost.add(l10n.adminBackupDeleteDamagedBody(name));
      }
    }
    await _confirmDelete(
      context,
      of: backup.fileName,
      title: l10n.adminBackupDeleteTitle,
      body: [
        l10n.adminBackupDeleteBody(backup.fileName),
        if (gone.isNotEmpty) l10n.adminBackupDeleteGoesBody(gone.join(', ')),
        ...lost,
        if (kept.isNotEmpty) l10n.adminBackupDeleteKeptBody(kept.join(', ')),
      ],
    );
  }

  Future<void> _deleteArchive(
    BuildContext context,
    WidgetRef ref,
    BackupPart part,
  ) async {
    final l10n = context.l10n;
    final library = part.library ?? '';
    final title = backupPartTitle(l10n, part);
    final all = ref.read(backupsProvider).value ?? const <Backup>[];
    final losing = all
        .where((b) => b.parts.any((p) => p.held && p.fileName == part.fileName))
        .length;
    await _confirmDelete(
      context,
      of: '${backup.fileName}, $title',
      title: l10n.adminBackupDeleteArchiveTitle(title),
      body: [
        l10n.adminBackupDeleteArchiveBody(
          losing,
          l10n.formatBytes(part.sizeBytes ?? 0),
        ),
        if (part.holdsLost) l10n.adminBackupDeleteHoldsLostBody(title),
        if (part.damaged) l10n.adminBackupDeleteDamagedBody(title),
      ],
      library: library,
    );
  }

  /// Asks, then deletes the backup, or [library]'s archive alone: [of] is
  /// what either is known by.
  Future<void> _confirmDelete(
    BuildContext context, {
    required String of,
    required String title,
    required List<String> body,
    String? library,
  }) async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    // The container, not `ref`, past the awaits: the screen may be gone.
    final container = ProviderScope.containerOf(context, listen: false);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(title),
        content: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              for (final (index, line) in body.indexed) ...[
                if (index > 0) const SizedBox(height: WaxSpace.s8),
                WaxProse(line),
              ],
            ],
          ),
        ),
        actions: [
          WaxButton(
            label: l10n.commonCancel,
            kind: WaxButtonKind.text,
            onPressed: () => Navigator.of(dialogContext).pop(false),
          ),
          WaxButton(
            key: const Key('backup-delete-confirm'),
            label: l10n.adminBackupDeleteAction,
            kind: WaxButtonKind.destructive,
            onPressed: () => Navigator.of(dialogContext).pop(true),
          ),
        ],
      ),
    );
    if (confirmed != true) return;
    final subject = ['delete', backup.id, ?library].join(':');
    try {
      await container
          .read(repositoryProvider)
          .deleteBackup(backup.id, library: library);
      container.invalidate(backupsProvider);
      asked.settled(ShellChannel.backups, subject);
      if (library == null) {
        // Its archives went with it, and what could not be restored.
        asked.settledAllOf(backup.id);
      }
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.administration,
        location: asked.location,
        channel: ShellChannel.backups,
        subject: subject,
        name: l10n.bellNameOf(of, l10n.adminBackupDeleteAction),
      );
    }
  }

  Future<void> _cancel(BuildContext context, WidgetRef ref) async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final container = ProviderScope.containerOf(context, listen: false);
    await container.read(pendingActionsProvider.notifier).run(
      PendingAction.backupCancel(backup.id),
      () async {
        try {
          await container.read(repositoryProvider).cancelBackup(backup.id);
          container.invalidate(backupsProvider);
          asked.settled(ShellChannel.backups, 'cancel:${backup.id}');
        } on WaxDeckApiException catch (e) {
          asked.failed(
            explainError(l10n, e),
            about: NotificationKind.administration,
            location: asked.location,
            channel: ShellChannel.backups,
            subject: 'cancel:${backup.id}',
            name: l10n.adminBackupCancelSpoken(backup.fileName),
          );
        }
      },
    );
  }

  /// The menu, by what there is an archive of.
  List<WaxMenuItem<(_Do, BackupPart?)>> _menu(AppLocalizations l10n) {
    final held = backup.parts.where((p) => p.held);
    final databases = held.where((p) => p.isDatabases).firstOrNull;
    final libraries = held.where((p) => p.isAudio).toList();
    final plain = libraries.isEmpty;
    final running = backup.state == 'running';
    WaxMenuItem<(_Do, BackupPart?)> item(
      _Do action,
      String id,
      String label, [
      BackupPart? part,
    ]) => WaxMenuItem<(_Do, BackupPart?)>(
      value: (action, part),
      label: label,
      semanticsId: SemanticsIds.backupMenuAction(id, backup.id),
    );
    String named(BackupPart part) => backupPartTitle(l10n, part);
    return [
      if (databases != null)
        item(
          _Do.download,
          'download',
          plain ? l10n.adminBackupDownload : l10n.adminBackupDownloadDatabases,
        ),
      for (final part in libraries)
        item(
          _Do.download,
          'download-${part.library}',
          l10n.adminBackupDownloadLibrary(named(part)),
          part,
        ),
      if (databases != null)
        item(
          _Do.restoreDatabases,
          'restore',
          plain
              ? l10n.adminBackupStageRestoreMenu
              : l10n.adminBackupRestoreDatabasesMenu,
        ),
      if (libraries.isNotEmpty)
        item(
          _Do.restoreFiles,
          'restore-files',
          l10n.adminBackupRestoreFilesMenu,
        ),
      // The server deletes nothing of a backup that is still being made.
      if (!running) ...[
        for (final part in libraries)
          item(
            _Do.deleteArchive,
            'delete-${part.library}',
            l10n.adminBackupDeleteArchiveMenu(named(part)),
            part,
          ),
        item(_Do.delete, 'delete', l10n.adminBackupDeleteMenu),
      ],
    ];
  }

  /// Whether this row says what to do about the older archives of [part]'s
  /// library: of the backups that hold the same archive, the newest does,
  /// and it alone. [all] is listed newest first.
  bool _tells(List<Backup> all, BackupPart part) {
    final newest = all
        .where((b) => b.parts.any((p) => p.held && p.fileName == part.fileName))
        .firstOrNull;
    return newest == null || newest.id == backup.id;
  }

  /// One part of the backup in words: what it holds and how big, or why
  /// it holds nothing. [tells] as [_tells] answers.
  String _partClause(
    AppLocalizations l10n,
    BackupPart part, {
    required bool tells,
  }) {
    final name = part.isDatabases
        ? l10n.adminBackupDatabasesTitle
        : backupPartTitle(l10n, part);
    if (part.held) {
      final sized = switch (part.sizeBytes) {
        final size? => l10n.adminBackupPartSize(name, l10n.formatBytes(size)),
        null => name,
      };
      final written = part.writtenAt;
      final dated = part.state == 'unchanged' && written != null
          ? l10n.adminBackupPartUnchanged(sized, l10n.formatDate(written))
          : sized;
      // Why an old archive is still there: deleting it loses these, or it
      // is no use to anybody.
      final said = part.damaged
          ? l10n.adminBackupPartDamaged(dated)
          : part.holdsLost
          ? l10n.adminBackupPartHoldsLost(dated)
          : dated;
      if (!tells) {
        return part.reason == 'shrunk' || part.unreadFiles > 0
            ? l10n.adminBackupPartShort(said)
            : said;
      }
      final older = part.olderAt;
      if (older == null) return said;
      final date = l10n.formatDate(older);
      if (part.reason == 'shrunk') {
        final lost = part.lostFiles;
        if (lost == null) return said;
        if (!part.olderKept) {
          return l10n.adminBackupPartLacks(said, lost, date);
        }
        final several = severalOlderArchives(part);
        return several == null
            ? l10n.adminBackupPartLacksKept(said, lost, date)
            : l10n.adminBackupPartLacksSeveral(
                said,
                lost,
                several.archives,
                l10n.formatBytes(several.bytes),
                date,
              );
      }
      return said;
    }
    final need = part.needBytes;
    final free = part.freeBytes;
    final why = switch (part.reason) {
      'unreachable' => l10n.adminBackupWhyUnreachable,
      'empty' => l10n.adminBackupWhyEmpty,
      'no-library' => l10n.adminBackupWhyNoLibrary,
      'no-files' => l10n.adminBackupWhyNoFiles,
      'too-big' => l10n.adminBackupWhyTooBig,
      'no-room' when need != null && free != null => l10n.adminBackupWhyNoRoom(
        l10n.formatBytes(need),
        l10n.formatBytes(free),
      ),
      // A quota refuses without saying how much.
      'no-room' => l10n.adminBackupWhyNoRoomUnsaid,
      _ => switch (part.state) {
        'canceled' when backup.state == 'canceled' =>
          l10n.adminBackupWhyCanceled,
        // The server marks what a run never came to as canceled, however
        // the run ended.
        'canceled' => l10n.adminBackupWhyNotReached,
        'removed' => l10n.adminBackupWhyRemoved,
        'missing' => l10n.adminBackupWhyMissing,
        'pending' => l10n.adminBackupWhyNotReached,
        _ =>
          part.error ??
              (part.state == 'failed' ? l10n.adminBackupWhyFailed : part.state),
      },
    };
    return l10n.adminBackupPartNot(name, why);
  }

  /// How many files a part lacks, naming the first few: a list of every
  /// name would push what follows off the row.
  String _unreadLine(AppLocalizations l10n, BackupPart part) {
    const shown = 3;
    final named = part.unread.take(shown);
    final names = named.join(', ');
    final more = part.unreadFiles - named.length;
    final line = l10n.adminBackupUnread(
      part.unreadFiles,
      backupPartTitle(l10n, part),
      more > 0 && named.isNotEmpty
          ? l10n.adminBackupUnreadMore(names, more)
          : names,
    );
    final kept = backupKeptForUnread(l10n, part);
    return kept == null ? line : l10n.sentences([line, kept]);
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final running = backup.state == 'running';
    final all = ref.watch(backupsProvider).value ?? const <Backup>[];
    // A part not reached yet is no lack while the backup still runs.
    final parts = [
      for (final part in backup.parts)
        if (!(running && part.state == 'pending')) part,
    ];
    final facts = [
      if (backup.state != 'done') _stateLabel(l10n, backup.state),
      _triggerLabel(l10n, backup.trigger),
      // With the time: on a phone the file name is cut before it tells two
      // backups of one day apart.
      l10n.formatStamp(backup.createdAt),
    ].join(', ');
    final subtitle = [
      facts,
      if (parts.isNotEmpty)
        l10n.sentences(
          parts.map((p) => _partClause(l10n, p, tells: _tells(all, p))),
        ),
      ?backup.error,
      for (final part in parts)
        if (part.held && part.unreadFiles > 0 && _tells(all, part))
          _unreadLine(l10n, part),
      for (final part in parts)
        if (part.held && part.olderDamaged > 0 && _tells(all, part))
          l10n.adminBackupOlderDamaged(
            part.olderDamaged,
            backupPartTitle(l10n, part),
          ),
    ].join('\n');
    final items = _menu(l10n);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        WaxOptionRow(
          semanticsId: SemanticsIds.backupRow(backup.id),
          glyph: backup.state == 'failed'
              ? WaxIcons.errorCircle
              : backup.short
              ? WaxIcons.warning
              : WaxIcons.archive,
          title: backup.fileName,
          subtitle: subtitle,
          // All of it: what to do stands at the end of a line, and every
          // part of the text is bounded.
          subtitleMaxLines: null,
          // The design system's own menu, not Material's: a
          // `PopupMenuButton` mounts a Material `Tooltip` whatever it is
          // given, and those share one open set - once any has shown, the
          // next control a pointer touches opens with no delay at all.
          trailing: items.isEmpty
              ? null
              : WaxMenuButton<(_Do, BackupPart?)>(
                  glyph: WaxIcons.moreVertical,
                  label: l10n.adminBackupActions,
                  semanticsId: SemanticsIds.backupMenu(backup.id),
                  items: items,
                  onSelected: (chosen) {
                    final (action, part) = chosen;
                    switch (action) {
                      case _Do.download:
                        ref
                            .read(urlOpenerProvider)
                            .open(
                              ref
                                  .read(repositoryProvider)
                                  .backupArchiveUrl(
                                    backup.id,
                                    library: part?.library,
                                  ),
                            );
                      case _Do.restoreDatabases:
                        _stageRestore(context, ref);
                      case _Do.restoreFiles:
                        _restoreFiles(context, ref);
                      case _Do.deleteArchive:
                        _deleteArchive(context, ref, part!);
                      case _Do.delete:
                        _delete(context, ref);
                    }
                  },
                ),
        ),
        if (running) _progress(context, ref),
      ],
    );
  }

  /// How far a running backup is, and the way to stop it.
  Widget _progress(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final colors = WaxColors.of(context);
    final progress = backup.progress;
    final library = progress?.library;
    final name = library == null
        ? null
        : backupLibraryTitle(
            l10n,
            ref.watch(backupComponentsProvider).value,
            library,
          );
    final filesTotal = progress?.filesTotal ?? 0;
    final bytesTotal = progress?.bytesTotal ?? 0;
    final line = switch (progress?.phase) {
      'databases' => l10n.adminBackupProgressDatabases,
      'counting' when name != null => l10n.adminBackupProgressCounting(name),
      'audio' when name != null => l10n.adminBackupProgressCopying(name),
      _ => null,
    };
    // The counts are of every library being copied, not of the one in hand.
    final totals =
        progress?.phase == 'audio' && filesTotal > 0 && bytesTotal > 0
        ? l10n.adminBackupProgressTotals(
            progress?.filesDone ?? 0,
            filesTotal,
            l10n.formatBytes(progress?.bytesDone ?? 0),
            l10n.formatBytes(bytesTotal),
          )
        : null;
    final canceling = backup.cancelRequested;
    return Padding(
      // Under the row's words, so it reads as that row's.
      padding: const EdgeInsets.fromLTRB(
        WaxOptionRow.textInset,
        0,
        WaxSpace.s16,
        WaxSpace.s8,
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          WaxProgressBar(
            value: bytesTotal > 0
                ? (progress?.bytesDone ?? 0) / bytesTotal
                : filesTotal > 0
                ? (progress?.filesDone ?? 0) / filesTotal
                : null,
          ),
          for (final said in [?line, ?totals]) ...[
            const SizedBox(height: WaxSpace.s4),
            Text(
              said,
              style: WaxType.caption.copyWith(color: colors.textSecondary),
            ),
          ],
          const SizedBox(height: WaxSpace.s4),
          WaxButton(
            label: canceling ? l10n.adminBackupCanceling : l10n.commonCancel,
            spokenLabel: canceling
                ? null
                : l10n.adminBackupCancelSpoken(backup.fileName),
            kind: WaxButtonKind.tonal,
            semanticsId: SemanticsIds.backupCancel(backup.id),
            busy: ref
                .watch(pendingActionsProvider)
                .contains(PendingAction.backupCancel(backup.id)),
            onPressed: canceling ? null : () => _cancel(context, ref),
          ),
        ],
      ),
    );
  }
}

/// The states a backup can be in, as words. The contract keeps
/// them open strings, so one this build has not heard of draws as the
/// server wrote it.
String _stateLabel(AppLocalizations l10n, String state) => switch (state) {
  'running' => l10n.adminBackupStateRunning,
  'done' => l10n.adminBackupStateDone,
  'failed' => l10n.adminBackupStateFailed,
  'canceled' => l10n.adminBackupStateCanceled,
  _ => state,
};

/// What produced a backup, as words. Open strings, same as the state.
String _triggerLabel(AppLocalizations l10n, String trigger) =>
    switch (trigger) {
      'manual' => l10n.adminBackupTriggerManual,
      'scheduled' => l10n.adminBackupTriggerScheduled,
      'imported' => l10n.adminBackupTriggerImported,
      _ => trigger,
    };

/// The staged plan: keyfile verdict, sealed casualties, warnings, and what
/// the backup holds and does not.
class _RestorePlanDialog extends ConsumerWidget {
  const _RestorePlanDialog({required this.plan});

  final RestorePlan plan;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final components = ref.watch(backupComponentsProvider).value;
    final held = plan.parts.where((p) => p.held).toList();
    final heading = WaxType.label.copyWith(color: colors.textPrimary);
    final keyfileVerdict = !plan.keyfilePresent
        ? l10n.adminRestoreNoKeyfile
        : plan.keyfileMatches
        ? l10n.adminRestoreKeyfileMatches
        : l10n.adminRestoreKeyfileMismatch;
    return AlertDialog(
      key: const Key('restore-plan-dialog'),
      title: Text(l10n.adminRestoreStagedTitle),
      content: SingleChildScrollView(
        child: WaxProse.block(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              WaxBanner(
                message: l10n.adminRestoreAppliesAtRestart,
                tone: WaxBannerTone.notice,
              ),
              const SizedBox(height: WaxSpace.s12),
              Text(keyfileVerdict),
              if (plan.sealedCasualties.isNotEmpty) ...[
                const SizedBox(height: WaxSpace.s12),
                Text(l10n.adminRestoreLostWithRestore, style: heading),
                for (final casualty in plan.sealedCasualties)
                  Text(l10n.adminRestoreCasualty(casualty.kind, casualty.name)),
              ],
              if (plan.warnings.isNotEmpty) ...[
                const SizedBox(height: WaxSpace.s12),
                for (final warning in plan.warnings)
                  Text(
                    warning,
                    style: WaxType.bodySmall.copyWith(color: colors.error),
                  ),
              ],
              if (held.isNotEmpty) ...[
                const SizedBox(height: WaxSpace.s12),
                Text(l10n.adminRestoreHolds, style: heading),
                for (final part in held) ...[
                  Text(_holds(l10n, part, backupPartTitle(l10n, part))),
                  for (final lack in backupPartLacks(l10n, part))
                    Text(
                      lack,
                      style: WaxType.bodySmall.copyWith(color: colors.error),
                    ),
                ],
                if (held.any((p) => p.isAudio))
                  Text(l10n.adminRestoreFilesAfter),
              ],
              if (plan.leftOut.isNotEmpty) ...[
                const SizedBox(height: WaxSpace.s12),
                Text(l10n.adminRestoreLeftOut, style: heading),
                // This server's own libraries, by name.
                Text(
                  plan.leftOut
                      .map((n) => backupLibraryTitle(l10n, components, n))
                      .join(', '),
                ),
                Text(l10n.adminRestoreLeftOutNote),
              ],
              // With a key that matches there is nothing to do about one.
              if (!(plan.keyfilePresent && plan.keyfileMatches)) ...[
                const SizedBox(height: WaxSpace.s12),
                Text(l10n.adminBackupKeyfileNote),
              ],
            ],
          ),
        ),
      ),
      actions: [
        WaxButton(
          key: const Key('restore-plan-done'),
          label: l10n.commonDone,
          onPressed: () => Navigator.of(context).pop(),
        ),
      ],
    );
  }

  /// One archive of the backup, as the dialog lists it.
  static String _holds(AppLocalizations l10n, BackupPart part, String name) {
    final size = l10n.formatBytes(part.sizeBytes ?? 0);
    if (part.isDatabases) {
      return l10n.adminBackupPartSize(l10n.adminBackupDatabasesTitle, size);
    }
    final written = part.writtenAt;
    return written == null
        ? l10n.adminBackupPartSize(name, size)
        : l10n.adminRestoreHoldsLibrary(
            name,
            part.files ?? 0,
            size,
            l10n.formatDate(written),
          );
  }
}

/// How many backups the server keeps and how much room they take, for the
/// databases' archives and for the libraries', bound to the admin settings.
class _RetentionFields extends ConsumerStatefulWidget {
  const _RetentionFields();

  @override
  ConsumerState<_RetentionFields> createState() => _RetentionFieldsState();
}

const _mib = 1024 * 1024;
const _gib = 1024 * _mib;

/// One retention number: the box and what it was last seen to hold.
class _Kept {
  _Kept(this.read);

  /// The stored setting, in the box's unit.
  final int Function(AdminSettings settings) read;

  final controller = TextEditingController();

  /// What is stored, as the box last took it: a save sends the values
  /// that differ from it, so it never rewrites one another administrator
  /// changed, and a box still showing it follows when it moves.
  int? stored;

  /// What the box is refusing, once a save has looked at it.
  String? error;

  /// What the box holds, read by the last save.
  int? typed;

  /// What a save sends: nothing for a box that shows what is stored.
  int? get changed => typed == stored ? null : typed;

  /// Takes what [settings] hold as stored: a box still showing the
  /// previous value moves with it, one the admin typed in keeps that.
  void follow(AdminSettings settings) {
    final now = read(settings);
    if (now != stored && (stored == null || whole(controller.text) == stored)) {
      controller.text = '$now';
    }
    stored = now;
  }

  /// Shows what [settings] hold, whatever was typed.
  void show(AdminSettings settings) {
    stored = read(settings);
    controller.text = '$stored';
  }

  /// A whole number at or above zero, or null for anything else -
  /// including an empty box, which the field's clear button makes one
  /// tap away.
  static int? whole(String text) {
    final parsed = int.tryParse(text.trim());
    return parsed == null || parsed < 0 ? null : parsed;
  }
}

class _RetentionFieldsState extends ConsumerState<_RetentionFields> {
  final _count = _Kept((s) => s.backupKeepCount);
  final _mb = _Kept((s) => s.backupKeepBytes ~/ _mib);
  final _copies = _Kept((s) => s.backupAudioKeepCount);
  // Rounded up, so a limit set to less than a gigabyte does not read as
  // none.
  final _gb = _Kept((s) => (s.backupAudioKeepBytes + _gib - 1) ~/ _gib);
  late final _all = [_count, _mb, _copies, _gb];
  var _busy = false;

  @override
  void initState() {
    super.initState();
    ref.listenManual(adminSettingsProvider, (_, next) {
      if (next.value case final settings?) {
        for (final kept in _all) {
          kept.follow(settings);
        }
      }
    }, fireImmediately: true);
  }

  @override
  void dispose() {
    for (final kept in _all) {
      kept.controller.dispose();
    }
    super.dispose();
  }

  Future<void> _save() async {
    if (_busy) return;
    // Refused rather than quietly kept. A value used to fall back to what
    // was already stored, so a typo or a cleared box saved the old number
    // and reported success - a retention policy silently not changed is
    // the kind of thing nobody checks twice.
    setState(() {
      for (final kept in _all) {
        kept.typed = _Kept.whole(kept.controller.text);
        kept.error = kept.typed == null
            ? context.l10n.adminBackupKeepNeedsNumber
            : null;
      }
    });
    if (_all.any((kept) => kept.typed == null)) return;
    setState(() => _busy = true);
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    try {
      final mb = _mb.changed;
      final gb = _gb.changed;
      await ref
          .read(adminSettingsProvider.notifier)
          .edit(
            AdminSettingsChange(
              backupKeepCount: _count.changed,
              backupKeepBytes: mb == null ? null : mb * _mib,
              backupAudioKeepCount: _copies.changed,
              backupAudioKeepBytes: gb == null ? null : gb * _gib,
            ),
          );
      // The boxes show what was stored: a value not sent shows the one
      // another administrator stored.
      final stored = mounted ? ref.read(adminSettingsProvider).value : null;
      if (stored != null) {
        for (final kept in _all) {
          kept.show(stored);
        }
      }
      asked.messenger.answer(
        l10n.adminBackupRetentionSaved,
        channel: ShellChannel.backups,
        subject: 'retention',
      );
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainRefusal(l10n, e),
        about: NotificationKind.administration,
        location: asked.location,
        channel: ShellChannel.backups,
        subject: 'retention',
        name: l10n.bellNameOf(
          l10n.adminBackupsTitle,
          l10n.adminBackupsRetention,
        ),
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final loaded = ref.watch(adminSettingsProvider);
    final settings = loaded.value;
    final l10n = context.l10n;
    if (settings == null) {
      // Read off any state that carries it: between retries a failed
      // read is loading with the error still on it.
      if (loaded case AsyncValue(hasError: true)) {
        return AsyncFailureCard.from(
          loaded,
          onRetry: () => ref.invalidate(adminSettingsProvider),
          retrySemanticsId: SemanticsIds.backupRetentionRetry,
        );
      }
      return const SkeletonShapes(shape: SkeletonShape.list, count: 2);
    }
    // The house field rather than a bare Material one: these and the
    // retention fields on Server settings are the same control, and they
    // were drawn two different ways because this one wanted a helper line
    // and the component had no slot for one.
    Widget field(
      _Kept kept,
      String label, {
      Key? key,
      String? semanticsId,
      String? helper,
    }) => WaxTextField(
      key: key,
      label: label,
      helperText: helper ?? l10n.adminBackupKeepAll,
      errorText: kept.error,
      controller: kept.controller,
      keyboardType: TextInputType.number,
      semanticsId: semanticsId,
    );
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        field(
          _count,
          l10n.adminBackupKeepCountLabel,
          key: const Key('backup-keep-count'),
        ),
        const SizedBox(height: WaxSpace.s12),
        field(
          _mb,
          l10n.adminBackupKeepMbLabel,
          key: const Key('backup-keep-mb'),
        ),
        SizedBox(height: WaxLayout.of(context).sectionGap),
        field(
          _copies,
          l10n.adminBackupAudioKeepCountLabel,
          semanticsId: SemanticsIds.backupAudioKeepCount,
          helper: l10n.sentences([
            l10n.adminBackupAudioKeepHelp,
            l10n.adminBackupKeepAll,
          ]),
        ),
        const SizedBox(height: WaxSpace.s12),
        field(
          _gb,
          l10n.adminBackupAudioKeepGbLabel,
          semanticsId: SemanticsIds.backupAudioKeepGb,
        ),
        const SizedBox(height: WaxSpace.s12),
        WaxButton(
          key: const Key('backup-retention-save'),
          label: l10n.adminBackupSaveRetention,
          kind: WaxButtonKind.tonal,
          busy: _busy,
          onPressed: _save,
        ),
      ],
    );
  }
}
