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
import '../uploads/audio_drop_area.dart';
import '../uploads/file_picker_port.dart';
import 'admin_console.dart';
import 'admin_providers.dart';

/// Backup archives with create, import, download, delete, staged
/// restore, and how many the server keeps.
///
/// The maintenance timetable moved to its own console section: only one
/// of those schedules is a backup, and a library scan buried at the
/// bottom of this page was a scan nobody found.
class BackupsScreen extends ConsumerWidget {
  const BackupsScreen({super.key});

  Future<void> _createBackup(BuildContext context, WidgetRef ref) async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final container = ProviderScope.containerOf(context, listen: false);
    await container.read(pendingActionsProvider.notifier).run(
      PendingAction.backup,
      () async {
        try {
          await container.read(repositoryProvider).createBackup();
          container.invalidate(backupsProvider);
        } on WaxDeckApiException catch (e) {
          asked.say(
            explainError(l10n, e),
            about: NotificationKind.administration,
            location: asked.location,
          );
        }
      },
    );
  }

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
    await container.read(pendingActionsProvider.notifier).run(
      PendingAction.backupImport,
      () async {
        try {
          await container
              .read(repositoryProvider)
              .importBackup(sizeBytes: file.size, openRead: () => openRead());
          container.invalidate(backupsProvider);
          asked.say(
            l10n.adminBackupImported(file.name),
            about: NotificationKind.administration,
            location: WaxRoute.backups,
          );
        } on WaxDeckApiException catch (e) {
          asked.say(
            explainError(l10n, e),
            about: NotificationKind.administration,
            location: WaxRoute.backups,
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
    } on WaxDeckApiException catch (e) {
      asked.say(
        explainError(l10n, e),
        about: NotificationKind.administration,
        location: asked.location,
      );
    }
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final backups = ref.watch(backupsProvider);
    final staged = ref.watch(stagedRestoreProvider).value;
    final anyRunning = backups.value?.any((b) => b.state == 'running') ?? false;
    final pending = ref.watch(pendingActionsProvider);
    final picker = ref.watch(filePickerProvider);
    final sizeClass = WaxSizeClass.of(context);
    final l10n = context.l10n;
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
                      Row(
                        children: [
                          WaxButton(
                            key: const Key(SemanticsIds.backupCreate),
                            label: anyRunning
                                ? l10n.adminBackupRunning
                                : l10n.adminBackupNow,
                            icon: WaxIcons.archive,
                            semanticsId: SemanticsIds.backupCreate,
                            busy:
                                anyRunning ||
                                pending.contains(PendingAction.backup),
                            onPressed: () => _createBackup(context, ref),
                          ),
                          const SizedBox(width: WaxSpace.s8),
                          if (picker != null)
                            WaxButton(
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
                        ],
                      ),
                      const SizedBox(height: WaxSpace.s8),
                      // An error first, as the house faces read it: between
                      // retries the state is loading and still carries it.
                      switch (backups) {
                        AsyncValue(hasError: true) => AsyncFailureCard.from(
                          backups,
                          title: l10n.adminBackupsLoadError,
                          onRetry: () => ref.invalidate(backupsProvider),
                        ),
                        AsyncData(:final value) when value.isEmpty => Padding(
                          padding: const EdgeInsets.all(WaxSpace.s16),
                          child: Text(l10n.adminBackupsEmpty),
                        ),
                        AsyncData(:final value) => Column(
                          children: [
                            for (final backup in value)
                              _BackupRow(backup: backup),
                          ],
                        ),
                        _ => const SkeletonShapes(
                          shape: SkeletonShape.list,
                          count: 3,
                        ),
                      },
                      SizedBox(height: WaxLayout.of(context).sectionGap),
                      SectionHeader(title: l10n.adminBackupsRetention),
                      const _RetentionFields(),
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

class _BackupRow extends ConsumerWidget {
  const _BackupRow({required this.backup});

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
      await from.showDialogOnScreen<void>(
        builder: (_) => _RestorePlanDialog(plan: plan),
      );
    } on WaxDeckApiException catch (e) {
      from.say(
        explainError(l10n, e),
        about: NotificationKind.administration,
        location: WaxRoute.backups,
      );
    }
  }

  Future<void> _delete(BuildContext context, WidgetRef ref) async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    // The container, not `ref`, past the awaits: the screen may be gone.
    final container = ProviderScope.containerOf(context, listen: false);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(l10n.adminBackupDeleteTitle),
        content: WaxProse(l10n.adminBackupDeleteBody(backup.fileName)),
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
    try {
      await container.read(repositoryProvider).deleteBackup(backup.id);
      container.invalidate(backupsProvider);
    } on WaxDeckApiException catch (e) {
      asked.say(
        explainError(l10n, e),
        about: NotificationKind.administration,
        location: asked.location,
      );
    }
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final size = backup.sizeBytes;
    final subtitle = [
      if (size != null) l10n.formatBytes(size),
      _stateLabel(l10n, backup.state),
      _triggerLabel(l10n, backup.trigger),
      l10n.formatDate(backup.createdAt),
    ].join(', ');
    return WaxOptionRow(
      key: ValueKey(SemanticsIds.backupRow(backup.id)),
      semanticsId: SemanticsIds.backupRow(backup.id),
      glyph: backup.state == 'failed' ? WaxIcons.errorCircle : WaxIcons.archive,
      title: backup.fileName,
      subtitle: backup.error ?? subtitle,
      // The error branch is the server's own sentence, not a summary.
      subtitleMaxLines: 6,
      // The design system's own menu, not Material's: a
      // `PopupMenuButton` mounts a Material `Tooltip` whatever it is
      // given, and those share one open set - once any has shown, the
      // next control a pointer touches opens with no delay at all.
      trailing: WaxMenuButton<String>(
        glyph: WaxIcons.moreVertical,
        label: l10n.adminBackupActions,
        semanticsId: SemanticsIds.backupMenu(backup.id),
        items: <WaxMenuItem<String>>[
          if (backup.state == 'done') ...<WaxMenuItem<String>>[
            WaxMenuItem<String>(
              value: 'download',
              label: l10n.adminBackupDownload,
              semanticsId: SemanticsIds.backupMenuAction('download', backup.id),
            ),
            WaxMenuItem<String>(
              value: 'restore',
              label: l10n.adminBackupStageRestoreMenu,
              semanticsId: SemanticsIds.backupMenuAction('restore', backup.id),
            ),
          ],
          WaxMenuItem<String>(
            value: 'delete',
            label: l10n.adminBackupDeleteMenu,
            semanticsId: SemanticsIds.backupMenuAction('delete', backup.id),
          ),
        ],
        onSelected: (action) {
          switch (action) {
            case 'download':
              ref
                  .read(urlOpenerProvider)
                  .open(
                    ref.read(repositoryProvider).backupArchiveUrl(backup.id),
                  );
            case 'restore':
              _stageRestore(context, ref);
            case 'delete':
              _delete(context, ref);
          }
        },
      ),
    );
  }
}

/// The three states a backup can be in, as words. The contract keeps
/// them open strings, so one this build has not heard of draws as the
/// server wrote it.
String _stateLabel(AppLocalizations l10n, String state) => switch (state) {
  'running' => l10n.adminBackupStateRunning,
  'done' => l10n.adminBackupStateDone,
  'failed' => l10n.adminBackupStateFailed,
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

/// The staged plan: keyfile verdict, sealed casualties, and warnings.
class _RestorePlanDialog extends StatelessWidget {
  const _RestorePlanDialog({required this.plan});

  final RestorePlan plan;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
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
                Text(
                  l10n.adminRestoreLostWithRestore,
                  style: WaxType.label.copyWith(color: colors.textPrimary),
                ),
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
}

/// Backup retention (count and megabytes) bound to the admin settings.
class _RetentionFields extends ConsumerStatefulWidget {
  const _RetentionFields();

  @override
  ConsumerState<_RetentionFields> createState() => _RetentionFieldsState();
}

class _RetentionFieldsState extends ConsumerState<_RetentionFields> {
  final _keepCount = TextEditingController();
  final _keepMb = TextEditingController();
  var _busy = false;

  /// What is stored, as the boxes last took it: a save sends the values
  /// that differ from it, so it never rewrites one another administrator
  /// changed, and a box still showing it follows when it moves.
  int? _storedCount;
  int? _storedMb;

  /// What each box is refusing, once a save has looked at it.
  String? _countError;
  String? _mbError;

  @override
  void initState() {
    super.initState();
    ref.listenManual(adminSettingsProvider, (_, next) {
      if (next.value case final settings?) _follow(settings);
    }, fireImmediately: true);
  }

  @override
  void dispose() {
    _keepCount.dispose();
    _keepMb.dispose();
    super.dispose();
  }

  void _follow(AdminSettings settings) {
    _storedCount = _moved(_keepCount, _storedCount, settings.backupKeepCount);
    _storedMb = _moved(_keepMb, _storedMb, _megabytes(settings));
  }

  static int _megabytes(AdminSettings settings) =>
      settings.backupKeepBytes ~/ (1024 * 1024);

  /// Takes [now] as the stored value behind [box]: a box still showing
  /// the previous one moves with it, one the admin typed in keeps that.
  static int _moved(TextEditingController box, int? stored, int now) {
    if (now != stored && (stored == null || _whole(box.text) == stored)) {
      box.text = '$now';
    }
    return now;
  }

  /// A whole number at or above zero, or null for anything else -
  /// including an empty box, which the field's clear button makes one
  /// tap away.
  static int? _whole(String text) {
    final parsed = int.tryParse(text.trim());
    return parsed == null || parsed < 0 ? null : parsed;
  }

  Future<void> _save() async {
    if (_busy) return;
    // Refused rather than quietly kept. Both values used to fall back to
    // what was already stored, so a typo or a cleared box saved the old
    // number and reported success - a retention policy silently not
    // changed is the kind of thing nobody checks twice.
    final count = _whole(_keepCount.text);
    final mb = _whole(_keepMb.text);
    setState(() {
      _countError = count == null
          ? context.l10n.adminBackupKeepNeedsNumber
          : null;
      _mbError = mb == null ? context.l10n.adminBackupKeepNeedsNumber : null;
    });
    if (count == null || mb == null) return;
    setState(() => _busy = true);
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    try {
      await ref
          .read(adminSettingsProvider.notifier)
          .edit(
            AdminSettingsChange(
              backupKeepCount: count == _storedCount ? null : count,
              backupKeepBytes: mb == _storedMb ? null : mb * 1024 * 1024,
            ),
          );
      // Both boxes show what was stored: a value not sent shows the one
      // another administrator stored.
      final stored = mounted ? ref.read(adminSettingsProvider).value : null;
      if (stored != null) {
        _storedCount = stored.backupKeepCount;
        _storedMb = _megabytes(stored);
        _keepCount.text = '$_storedCount';
        _keepMb.text = '$_storedMb';
      }
      asked.messenger.answer(l10n.adminBackupRetentionSaved);
    } on WaxDeckApiException catch (e) {
      asked.say(
        explainRefusal(l10n, e),
        about: NotificationKind.administration,
        location: asked.location,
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
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        // The house field rather than a bare Material one: this pair
        // and the retention pair on Server settings are the same
        // control, and they were drawn two different ways because this
        // one wanted a helper line and the component had no slot for
        // one.
        WaxTextField(
          key: const Key('backup-keep-count'),
          label: l10n.adminBackupKeepCountLabel,
          helperText: l10n.adminBackupKeepAll,
          errorText: _countError,
          controller: _keepCount,
          keyboardType: TextInputType.number,
        ),
        const SizedBox(height: WaxSpace.s12),
        WaxTextField(
          key: const Key('backup-keep-mb'),
          label: l10n.adminBackupKeepMbLabel,
          helperText: l10n.adminBackupKeepAll,
          errorText: _mbError,
          controller: _keepMb,
          keyboardType: TextInputType.number,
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
