import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/pending_actions.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'admin_providers.dart';
import 'backups_words.dart';

/// What a backup takes, and the buttons that start one.
///
/// The card is the saved plan: the scheduled backups and "Back up now"
/// follow it, and each change is stored as it is made.
class BackupPlanCard extends ConsumerStatefulWidget {
  const BackupPlanCard({this.importButton, super.key});

  /// Stands with the card's buttons; null where there is no file picker.
  final Widget? importButton;

  @override
  ConsumerState<BackupPlanCard> createState() => _BackupPlanCardState();
}

/// The compression levels in the order they cost time.
const _compressions = ['none', 'fast', 'balanced', 'small'];

class _BackupPlanCardState extends ConsumerState<BackupPlanCard> {
  /// The changes whose write has not answered, oldest first, so the card
  /// shows what was asked for.
  final _changes = <BackupPlan Function(BackupPlan)>[];

  /// The names of the plan that a read of the libraries did not list, each
  /// with the number of that read.
  final _unlisted = <String, int>{};

  @override
  void initState() {
    super.initState();
    // Another device may have stored a plan since this console last read it.
    if (ref.exists(adminSettingsProvider)) {
      ref.read(adminSettingsProvider.notifier).reread();
    }
  }

  /// [setting] is the part of the plan [change] is to, [name] what its row
  /// is titled.
  Future<void> _change(
    String setting,
    String name,
    BackupPlan Function(BackupPlan) change,
  ) async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final settings = ref.read(adminSettingsProvider.notifier);
    setState(() => _changes.add(change));
    try {
      await settings.editBackupPlan(change);
      asked.settled(ShellChannel.backups, 'plan:$setting');
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.administration,
        location: asked.location,
        channel: ShellChannel.backups,
        subject: 'plan:$setting',
        name: name,
      );
    } finally {
      if (mounted) setState(() => _changes.remove(change));
    }
  }

  /// [plan] with one thing changed: the libraries the server lists in its
  /// order, then any it names that the server no longer has, which only
  /// their own switch takes out.
  static BackupPlan _with(
    BackupComponents components,
    BackupPlan plan, {
    String? library,
    bool on = false,
    String? databaseCompression,
    String? audioCompression,
  }) => BackupPlan(
    libraries: [
      for (final l in components.libraries)
        if (l.name == library ? on : plan.libraries.contains(l.name)) l.name,
      for (final name in plan.libraries)
        if (name != library && !_lists(components, name)) name,
    ],
    databaseCompression: databaseCompression ?? plan.databaseCompression,
    audioCompression: audioCompression ?? plan.audioCompression,
  );

  static bool _lists(BackupComponents components, String name) =>
      components.libraries.any((l) => l.name == name);

  /// The names of [plan] the server has no library for. One the card's read
  /// does not list may be newer than that read, as a library added on
  /// another device is, so the libraries are read again first, and only one
  /// still missing then is said to be gone.
  List<String> _gone(BackupComponents components, BackupPlan plan) {
    final read = ref.read(backupComponentsProvider.notifier).answered;
    final gone = <String>[];
    var ask = false;
    for (final name in plan.libraries) {
      if (_lists(components, name)) continue;
      final asked = _unlisted.putIfAbsent(name, () {
        ask = true;
        return read;
      });
      if (read > asked) gone.add(name);
    }
    if (ask) {
      // Once the frame is built: nothing may move a provider while it is.
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted) ref.invalidate(backupComponentsProvider);
      });
    }
    return gone;
  }

  /// Starts a backup under the saved plan, or under [plan] for this once.
  Future<void> _createBackup([BackupPlan? plan]) async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final container = ProviderScope.containerOf(context, listen: false);
    final settings = container.read(adminSettingsProvider.notifier);
    await container.read(pendingActionsProvider.notifier).run(
      PendingAction.backup,
      () async {
        // The server takes the plan it has stored, so what the card shows
        // has to be there first.
        try {
          await settings.backupPlanStored;
        } on Object {
          // The change that was refused has said so.
          return;
        }
        try {
          await container.read(repositoryProvider).createBackup(plan: plan);
          container.invalidate(backupsProvider);
          asked.settled(ShellChannel.backups, 'create');
        } on WaxDeckApiException catch (e) {
          // One is running that this list may not have: read it, so it
          // shows with its Cancel.
          if (e.code == 'conflict') container.invalidate(backupsProvider);
          asked.failed(
            explainError(l10n, e),
            about: NotificationKind.administration,
            location: asked.location,
            channel: ShellChannel.backups,
            subject: 'create',
            name: l10n.adminBackupNow,
          );
        }
      },
    );
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final read = ref.watch(backupComponentsProvider);
    final settings = ref.watch(adminSettingsProvider);
    // No switch is drawn from a plan that could not be read again.
    final stored = settings.hasError ? null : settings.value?.backupPlan;
    final plan = stored == null
        ? null
        : _changes.fold(stored, (plan, change) => change(plan));
    final components = read.value;
    final chosen = [
      for (final library in components?.libraries ?? const <BackupLibrary>[])
        if (plan?.libraries.contains(library.name) ?? false) library,
    ];
    final running =
        ref.watch(backupsProvider).value?.any((b) => b.state == 'running') ??
        false;
    final starting = ref
        .watch(pendingActionsProvider)
        .contains(PendingAction.backup);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        SectionHeader(title: l10n.adminBackupPlanTitle),
        switch (read) {
          AsyncValue(hasError: true) => AsyncFailureCard.from(
            read,
            title: l10n.adminBackupComponentsLoadError,
            onRetry: () => ref.invalidate(backupComponentsProvider),
          ),
          AsyncValue(:final value?) => _rows(
            context,
            value,
            settings,
            plan,
            chosen,
          ),
          _ => const SkeletonShapes(shape: SkeletonShape.list, count: 2),
        },
        const SizedBox(height: WaxSpace.s12),
        Wrap(
          spacing: WaxSpace.s8,
          runSpacing: WaxSpace.s8,
          children: <Widget>[
            WaxButton(
              key: const Key(SemanticsIds.backupCreate),
              label: running ? l10n.adminBackupRunning : l10n.adminBackupNow,
              icon: WaxIcons.archive,
              semanticsId: SemanticsIds.backupCreate,
              busy: running || starting,
              onPressed: _createBackup,
            ),
            if (plan != null && plan.libraries.isNotEmpty)
              WaxButton(
                label: l10n.adminBackupDatabasesOnly,
                kind: WaxButtonKind.tonal,
                semanticsId: SemanticsIds.backupDatabasesOnly,
                onPressed: running || starting
                    ? null
                    : () => _createBackup(
                        BackupPlan(
                          databaseCompression: plan.databaseCompression,
                          audioCompression: plan.audioCompression,
                        ),
                      ),
              ),
            ?widget.importButton,
          ],
        ),
      ],
    );
  }

  Widget _rows(
    BuildContext context,
    BackupComponents components,
    AsyncValue<AdminSettings> settings,
    BackupPlan? plan,
    List<BackupLibrary> chosen,
  ) {
    final l10n = context.l10n;
    final colors = WaxColors.of(context);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        if (!components.folderWritable) ...<Widget>[
          WaxBanner(
            message: l10n.adminBackupFolderError(components.folder),
            tone: WaxBannerTone.caution,
          ),
          const SizedBox(height: WaxSpace.s8),
        ],
        WaxSettingRow(
          title: l10n.adminBackupDatabasesTitle,
          info: l10n.adminBackupDatabasesHelp,
          control: Text(
            l10n.formatBytes(components.databasesBytes),
            style: WaxType.body.copyWith(color: colors.textSecondary),
          ),
        ),
        if (plan != null) ...<Widget>[
          for (final library in components.libraries)
            _libraryRow(context, components, library, plan),
          for (final name in _gone(components, plan))
            _goneRow(context, components, name),
        ] else if (settings.hasError)
          AsyncFailureCard.from(
            settings,
            title: l10n.adminBackupPlanLoadError,
            onRetry: () => ref.invalidate(adminSettingsProvider),
            retrySemanticsId: SemanticsIds.backupPlanRetry,
          )
        else
          const SkeletonShapes(shape: SkeletonShape.list, count: 2),
        if (plan != null) ...<Widget>[
          _compressionRow(
            context,
            title: l10n.adminBackupDatabaseCompression,
            value: plan.databaseCompression,
            semanticsId: SemanticsIds.backupDatabaseCompression,
            onChanged: (value) => _change(
              'database',
              l10n.adminBackupDatabaseCompression,
              (p) => _with(components, p, databaseCompression: value),
            ),
          ),
          if (chosen.isNotEmpty)
            _compressionRow(
              context,
              title: l10n.adminBackupAudioCompression,
              info: l10n.adminBackupAudioCompressionHelp,
              value: plan.audioCompression,
              semanticsId: SemanticsIds.backupAudioCompression,
              onChanged: (value) => _change(
                'audio',
                l10n.adminBackupAudioCompression,
                (p) => _with(components, p, audioCompression: value),
              ),
            ),
        ],
        Padding(
          padding: const EdgeInsets.symmetric(
            horizontal: WaxSpace.s4,
            vertical: WaxSpace.s8,
          ),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: <Widget>[
              Text(
                l10n.adminBackupKeyfileNote,
                style: WaxType.bodySmall.copyWith(color: colors.textSecondary),
              ),
              if (plan != null) ...<Widget>[
                // Apart from the key's note: two things, not a paragraph.
                const SizedBox(height: WaxSpace.s12),
                _RoomLine(components: components, chosen: chosen),
              ],
            ],
          ),
        ),
      ],
    );
  }

  Widget _libraryRow(
    BuildContext context,
    BackupComponents components,
    BackupLibrary library,
    BackupPlan plan,
  ) {
    final l10n = context.l10n;
    final title = backupLibraryTitle(l10n, components, library.name);
    final archived = library.archivedAt;
    return WaxSettingRow(
      title: title,
      detail: l10n.sentences(<String>[
        library.path,
        if (library.files case final files?)
          l10n.adminBackupLibraryFiles(
            files,
            l10n.formatBytes(library.sizeBytes ?? 0),
          )
        else if (library.measuring || !library.unreachable)
          l10n.adminBackupLibraryCounting,
        if (library.unchanged && archived != null)
          l10n.adminBackupLibraryUnchanged(l10n.formatDate(archived)),
        if (library.unreachable)
          archived == null
              ? l10n.adminBackupLibraryOutOfReach
              : l10n.adminBackupLibraryUnreachable,
      ]),
      control: WaxSwitch(
        label: title,
        value: plan.libraries.contains(library.name),
        semanticsId: SemanticsIds.backupLibrary(library.name),
        onChanged: (on) => _change(
          'library:${library.name}',
          title,
          (p) => _with(components, p, library: library.name, on: on),
        ),
      ),
    );
  }

  /// The row of a library the plan names and the server no longer has, by
  /// another name in its configuration.
  Widget _goneRow(
    BuildContext context,
    BackupComponents components,
    String name,
  ) => WaxSettingRow(
    title: name,
    detail: context.l10n.adminBackupLibraryGone,
    control: WaxSwitch(
      label: name,
      value: true,
      semanticsId: SemanticsIds.backupLibrary(name),
      onChanged: (on) => _change(
        'library:$name',
        name,
        (p) => _with(components, p, library: name, on: on),
      ),
    ),
  );

  Widget _compressionRow(
    BuildContext context, {
    required String title,
    required String value,
    required String semanticsId,
    required ValueChanged<String> onChanged,
    String? info,
  }) {
    final l10n = context.l10n;
    return WaxSettingRow(
      title: title,
      info: info,
      control: WaxChoice<String>(
        label: title,
        value: value,
        // A level a newer server stored is kept, and shown as it came.
        options: [..._compressions, if (!_compressions.contains(value)) value],
        labelFor: (level) => switch (level) {
          'none' => l10n.adminBackupCompressionNone,
          'fast' => l10n.adminBackupCompressionFast,
          'balanced' => l10n.adminBackupCompressionBalanced,
          'small' => l10n.adminBackupCompressionSmall,
          _ => level,
        },
        semanticsId: semanticsId,
        onChanged: onChanged,
      ),
    );
  }
}

/// Where backups are kept and whether the next one fits there. The server
/// is the judge, with figures that may be newer than these.
class _RoomLine extends StatelessWidget {
  const _RoomLine({required this.components, required this.chosen});

  final BackupComponents components;
  final List<BackupLibrary> chosen;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final colors = WaxColors.of(context);
    // A library out of reach is passed over, so it needs no room.
    final taken = chosen.where((l) => !l.unreachable);
    final needBytes = taken.fold(
      components.databasesNeedBytes,
      (sum, l) => sum + (l.needBytes ?? 0),
    );
    final need = l10n.formatBytes(needBytes);
    final bound = taken.any((l) => l.measuring || l.needBytes == null)
        ? 'atLeast'
        : 'about';
    final free = components.freeBytes;
    final short = free != null && needBytes > free;
    final folder = components.folder;
    final text = switch (free) {
      null => l10n.adminBackupRoomUnknown(bound, folder, need),
      _ when short => l10n.adminBackupRoomShort(
        bound,
        folder,
        need,
        l10n.formatBytes(free),
      ),
      _ => l10n.adminBackupRoom(bound, folder, need, l10n.formatBytes(free)),
    };
    final line = Text(
      text,
      style: WaxType.bodySmall.copyWith(
        color: short ? colors.error : colors.textSecondary,
      ),
    );
    return Semantics(
      identifier: SemanticsIds.backupRoom,
      container: true,
      child: short
          ? Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: <Widget>[
                WaxIcon(WaxIcons.warning, size: 16, color: colors.error),
                const SizedBox(width: WaxSpace.s8),
                Expanded(child: line),
              ],
            )
          : line,
    );
  }
}
