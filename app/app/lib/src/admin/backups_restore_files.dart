import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../shell/async_box_face.dart';
import '../shell/semantics_ids.dart';
import 'admin_providers.dart';
import 'backups_words.dart';

/// Asks which of a backup's library archives to put back, and where each
/// goes; answers the choices, or nothing when it is dismissed.
///
/// An archive goes into the library of its name here. One with none goes
/// where it is told to. The podcast downloads go into this server's own,
/// which take nothing else.
class RestoreFilesDialog extends ConsumerStatefulWidget {
  const RestoreFilesDialog({required this.backup, super.key});

  final Backup backup;

  @override
  ConsumerState<RestoreFilesDialog> createState() => _RestoreFilesDialogState();
}

/// One archive and the library here its files would go into.
typedef _Choice = ({
  BackupPart part,
  String library,
  BackupLibrary? match,
  BackupLibrary? target,
  bool takes,
  bool on,
});

/// Whether [library] can take files: read-only takes none, and neither does
/// a folder the server cannot reach, unless it stands empty, as a new disk
/// does.
bool _takes(BackupLibrary library) =>
    !library.readOnly &&
    (!library.unreachable || library.unreachableReason == 'empty');

class _RestoreFilesDialogState extends ConsumerState<RestoreFilesDialog> {
  /// What was switched, and the libraries picked for archives that have
  /// none of their name, both by the archive's library.
  final _on = <String, bool>{};
  final _into = <String, String>{};

  @override
  void initState() {
    super.initState();
    // The folders are looked at again: a drive may have come or gone since
    // the screen read them. What it read stays until the answer is there.
    if (!ref.exists(backupComponentsProvider)) return;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) ref.invalidate(backupComponentsProvider);
    });
  }

  List<_Choice> _choices(BackupComponents components) {
    final parts = [
      for (final part in widget.backup.parts)
        if (part.isAudio && part.held) part,
    ];
    // The podcast downloads go where those are kept here, whatever they are
    // called, and a library of their name on another server does not.
    BackupLibrary? named(String? name) => components.libraries
        .where((l) => l.media != podcastMedia && l.name == name)
        .firstOrNull;
    final podcasts = components.libraries
        .where((l) => l.media == podcastMedia)
        .firstOrNull;
    return [
      for (final part in parts)
        () {
          final library = part.library ?? '';
          final match = part.isPodcasts ? podcasts : named(library);
          final target = match ?? named(_into[library]);
          final takes = target != null && _takes(target);
          return (
            part: part,
            library: library,
            match: match,
            target: target,
            takes: takes,
            // One archive is what was asked for; several are picked from.
            on: takes && (_on[library] ?? parts.length == 1),
          );
        }(),
    ];
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final read = ref.watch(backupComponentsProvider);
    final components = read.value;
    final choices = components == null ? <_Choice>[] : _choices(components);
    final targets = [
      for (final choice in choices)
        if (choice.on)
          BackupFilesTarget(
            library: choice.library,
            into: choice.target!.name == choice.library
                ? null
                : choice.target!.name,
          ),
    ];
    return WaxFormDialog(
      title: Text(l10n.adminRestoreFilesTitle),
      width: 420,
      // Only an archive that has to be told where to go adds lines.
      tallest: choices.any((c) => c.match == null && !c.part.isPodcasts)
          ? 640
          : null,
      actions: [
        WaxButton(
          label: l10n.commonCancel,
          kind: WaxButtonKind.text,
          onPressed: () => Navigator.of(context).pop(),
        ),
        WaxButton(
          label: l10n.adminRestoreFilesAction,
          semanticsId: SemanticsIds.restoreFilesConfirm,
          onPressed: targets.isEmpty
              ? null
              : () => Navigator.of(context).pop(targets),
        ),
      ],
      children: [
        WaxProse(l10n.adminRestoreFilesBody),
        const SizedBox(height: WaxSpace.s8),
        switch (read) {
          AsyncValue(hasError: true) => AsyncFailureCard.from(
            read,
            title: l10n.adminRestoreFilesLoadError,
            onRetry: () => ref.invalidate(backupComponentsProvider),
          ),
          AsyncValue(:final value?) => Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [for (final choice in choices) _row(value, choice)],
          ),
          _ => const SkeletonShapes(shape: SkeletonShape.list, count: 2),
        },
      ],
    );
  }

  Widget _row(BackupComponents components, _Choice choice) {
    final l10n = context.l10n;
    final colors = WaxColors.of(context);
    final (:part, :library, :match, :target, :takes, :on) = choice;
    final title = backupPartTitle(l10n, part);
    final empty =
        takes && target!.unreachable && target.unreachableReason == 'empty';
    // The podcast downloads and the other libraries do not mix.
    final others = [
      for (final l in components.libraries)
        if (l.media != podcastMedia) l.name,
    ];
    // An archive with no library of its name is told where to go.
    final asks = match == null && !part.isPodcasts;
    final goes = <String>[
      if (target != null) ...<String>[
        l10n.adminRestoreFilesGoesTo(target.path),
        if (target.readOnly)
          l10n.adminRestoreFilesReadOnly
        else if (!takes)
          l10n.adminRestoreFilesOutOfReach,
      ],
    ];
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        WaxSettingRow(
          title: title,
          detail: l10n.sentences(<String>[
            l10n.adminBackupLibraryFiles(
              part.files ?? 0,
              l10n.formatBytes(part.sizeBytes ?? 0),
            ),
            if (target == null && part.isPodcasts)
              l10n.adminRestoreFilesNoPodcasts,
            if (!asks) ...goes,
          ]),
          control: WaxSwitch(
            label: title,
            value: on,
            semanticsId: SemanticsIds.restoreFilesLibrary(library),
            onChanged: takes
                ? (value) => setState(() => _on[library] = value)
                : null,
          ),
        ),
        if (asks)
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s4),
            child: Wrap(
              spacing: WaxSpace.s8,
              runSpacing: WaxSpace.s4,
              crossAxisAlignment: WrapCrossAlignment.center,
              children: [
                Text(l10n.adminRestoreFilesInto),
                WaxChoice<String>(
                  label: l10n.adminRestoreFilesIntoSpoken(title),
                  value: _into[library] ?? '',
                  options: others,
                  labelFor: (name) =>
                      name.isEmpty ? l10n.adminRestoreFilesChoose : name,
                  semanticsId: SemanticsIds.restoreFilesTarget(library),
                  onChanged: (name) => setState(() => _into[library] = name),
                ),
              ],
            ),
          ),
        // Under the chooser, which a choice must not move.
        if (asks && goes.isNotEmpty)
          Padding(
            padding: const EdgeInsets.fromLTRB(
              WaxSpace.s4,
              WaxSpace.s4,
              WaxSpace.s4,
              0,
            ),
            child: Text(
              l10n.sentences(goes),
              style: WaxType.bodySmall.copyWith(color: colors.textTertiary),
            ),
          ),
        if (empty)
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s4),
            child: Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                WaxIcon(WaxIcons.warning, size: 16, color: colors.error),
                const SizedBox(width: WaxSpace.s8),
                Expanded(
                  child: Text(
                    l10n.adminRestoreFilesEmptyWarning,
                    style: WaxType.bodySmall.copyWith(color: colors.error),
                  ),
                ),
              ],
            ),
          ),
        for (final lack in backupPartLacks(l10n, part))
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s4),
            child: Text(
              lack,
              style: WaxType.bodySmall.copyWith(color: colors.error),
            ),
          ),
      ],
    );
  }
}
