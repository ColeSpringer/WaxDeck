import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/in_flight.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'organize_screen.dart';

/// How long typing rests before the samples are asked for again.
const _sampleDebounce = Duration(milliseconds: 300);

/// Edits an organize profile, or makes one when [profile] is null: its
/// templates, compilation folder, tag writing, and where they lay out the
/// sample items.
Future<void> showOrganizeProfileEditor(
  BuildContext context, {
  OrganizeProfile? profile,
}) => showWaxSheet<void>(
  context: context,
  isScrollControlled: true,
  builder: (_) => _ProfileEditorSheet(profile: profile),
);

class _ProfileEditorSheet extends ConsumerStatefulWidget {
  const _ProfileEditorSheet({required this.profile});

  final OrganizeProfile? profile;

  @override
  ConsumerState<_ProfileEditorSheet> createState() =>
      _ProfileEditorSheetState();
}

/// The sheet's two writes, each drawn on its own button.
enum _ProfileWork { save, delete }

class _ProfileEditorSheetState extends ConsumerState<_ProfileEditorSheet>
    with InFlight<_ProfileEditorSheet, _ProfileWork> {
  late final _name = TextEditingController(text: widget.profile?.name ?? '');
  // What the profile sets itself; an empty field inherits, its hint says what.
  late final _music = TextEditingController(
    text: widget.profile?.saved?.music ?? '',
  );
  late final _audiobook = TextEditingController(
    text: widget.profile?.saved?.audiobook ?? '',
  );
  late final _podcast = TextEditingController(
    text: widget.profile?.saved?.podcast ?? '',
  );
  late final _compilation = TextEditingController(
    text: widget.profile?.compilationFolder ?? '',
  );

  /// The profile's own, null for the catalog's default, until typed in:
  /// an untouched field sends what it had, an emptied one files
  /// compilations under their own album artist.
  late String? _compilationFolder = widget.profile?.compilationFolder;
  late var _tagWrite = widget.profile?.tagWrite ?? false;
  late OrganizeSample? _sample = widget.profile?.sample;
  String? _sampleError;

  /// A refused save or delete: the shell's toast would sit under the sheet.
  String? _refusal;
  Timer? _debounce;

  /// Numbers the sample requests, so only the newest answer lands.
  var _sampleRequest = 0;

  bool get _editing => widget.profile != null;

  @override
  void dispose() {
    _debounce?.cancel();
    _name.dispose();
    _music.dispose();
    _audiobook.dispose();
    _podcast.dispose();
    _compilation.dispose();
    super.dispose();
  }

  void _templatesChanged() {
    _debounce?.cancel();
    _debounce = Timer(_sampleDebounce, () => unawaited(_renderSamples()));
  }

  Future<void> _renderSamples() async {
    final l10n = context.l10n;
    final request = ++_sampleRequest;
    try {
      final sample = await ref
          .read(repositoryProvider)
          .previewOrganizeProfile(
            name: _name.text.trim(),
            musicTemplate: _music.text,
            audiobookTemplate: _audiobook.text,
            podcastTemplate: _podcast.text,
            compilationFolder: _compilationFolder,
          );
      if (mounted && request == _sampleRequest) {
        setState(() {
          _sample = sample;
          _sampleError = null;
        });
      }
    } on WaxDeckApiException catch (error) {
      // The template is what somebody just typed: the server's sentence
      // names what is wrong with it.
      if (mounted && request == _sampleRequest) {
        setState(() => _sampleError = explainRefusal(l10n, error));
      }
    }
  }

  /// Shows a refusal in the sheet, or, the sheet dismissed, as a toast:
  /// on its way out it is still mounted, with nobody to read it.
  void _refused(AskedFrom from, String subject, String name, String message) =>
      from.refused(
        message,
        inline: (message) => setState(() => _refusal = message),
        about: NotificationKind.administration,
        location: WaxRoute.organize,
        channel: ShellChannel.organize,
        subject: subject,
        name: name,
      );

  Future<void> _save() async {
    final name = _name.text.trim();
    if (name.isEmpty) return;
    final l10n = context.l10n;
    // The sheet can be dismissed before the answer; the container outlives it.
    final container = ProviderScope.containerOf(context, listen: false);
    final from = AskedFrom.of(context);
    await runAs(_ProfileWork.save, () async {
      setState(() => _refusal = null);
      try {
        await container
            .read(repositoryProvider)
            .putOrganizeProfile(
              name,
              musicTemplate: _music.text,
              audiobookTemplate: _audiobook.text,
              podcastTemplate: _podcast.text,
              tagWrite: _tagWrite,
              compilationFolder: _compilationFolder,
            );
        container.invalidate(organizeProfilesProvider);
        from.messenger.answer(
          l10n.organizeProfileSaved(name),
          channel: ShellChannel.organize,
          subject: 'save:$name',
        );
        from.closeFinished();
      } on WaxDeckApiException catch (error) {
        _refused(from, 'save:$name', name, explainRefusal(l10n, error));
      }
    });
  }

  Future<void> _delete(String name) async {
    final l10n = context.l10n;
    final container = ProviderScope.containerOf(context, listen: false);
    final from = AskedFrom.of(context);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(l10n.organizeProfileDeleteTitle(name)),
        content: WaxProse(l10n.organizeProfileDeleteBody),
        actions: <Widget>[
          WaxButton(
            label: l10n.commonCancel,
            kind: WaxButtonKind.text,
            onPressed: () => Navigator.of(dialogContext).pop(false),
          ),
          WaxButton(
            label: l10n.organizeProfileDelete,
            kind: WaxButtonKind.destructive,
            semanticsId: SemanticsIds.organizeProfileDeleteConfirm,
            onPressed: () => Navigator.of(dialogContext).pop(true),
          ),
        ],
      ),
    );
    if (confirmed != true || !mounted) return;
    await runAs(_ProfileWork.delete, () async {
      setState(() => _refusal = null);
      try {
        await container.read(repositoryProvider).deleteOrganizeProfile(name);
        container.invalidate(organizeProfilesProvider);
        from
          ..settled(ShellChannel.organize, 'save:$name')
          ..settled(ShellChannel.organize, 'preview:$name')
          ..settled(ShellChannel.organize, 'apply:$name');
        from.messenger.answer(
          l10n.organizeProfileDeleted(name),
          channel: ShellChannel.organize,
          subject: 'delete:$name',
        );
        from.closeFinished();
      } on WaxDeckApiException catch (error) {
        // What the contract says each refusal of a delete means.
        _refused(from, 'delete:$name', name, switch (error.code) {
          'conflict' => l10n.organizeProfileDeleteInUse,
          'invalid-request' => l10n.organizeProfileDeleteBuiltIn,
          _ => explainError(l10n, error),
        });
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final profile = widget.profile;
    final sample = _sample;
    final typed = _name.text.trim();
    final taken =
        !_editing &&
        (ref.watch(organizeProfilesProvider).value?.profiles ?? const []).any(
          (p) => p.name == typed,
        );
    Widget template(
      String label,
      TextEditingController controller,
      String semanticsId,
      String inherited,
    ) => Padding(
      padding: const EdgeInsets.only(bottom: WaxSpace.s12),
      child: WaxTextField(
        label: label,
        hint: inherited.isEmpty ? l10n.organizeProfileTemplateHint : inherited,
        controller: controller,
        semanticsId: semanticsId,
        onChanged: (_) => _templatesChanged(),
      ),
    );
    // A field the profile leaves empty inherits what the listing shows.
    String inherited(String? saved, String? effective) =>
        (saved ?? '').isEmpty ? effective ?? '' : '';
    String line(String path) =>
        path.isEmpty ? l10n.organizeProfileSampleNone : path;
    return SafeArea(
      child: Semantics(
        container: true,
        explicitChildNodes: true,
        identifier: SemanticsIds.organizeProfileSheet,
        child: SingleChildScrollView(
          padding: EdgeInsets.only(
            left: WaxSpace.s16,
            right: WaxSpace.s16,
            top: WaxSpace.s16,
            bottom: WaxSpace.s16 + MediaQuery.viewInsetsOf(context).bottom,
          ),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: <Widget>[
              Text(
                profile == null
                    ? l10n.organizeProfileNew
                    : l10n.organizeProfileEditTitle(profile.name),
                style: WaxType.headline.copyWith(color: colors.textPrimary),
              ),
              const SizedBox(height: WaxSpace.s12),
              if (!_editing)
                Padding(
                  padding: const EdgeInsets.only(bottom: WaxSpace.s12),
                  child: WaxTextField(
                    label: l10n.organizeProfileNameLabel,
                    controller: _name,
                    autofocus: true,
                    semanticsId: SemanticsIds.organizeProfileName,
                    errorText: taken
                        ? l10n.organizeProfileNameTaken(typed)
                        : null,
                    // The name picks what empty templates inherit.
                    onChanged: (_) {
                      setState(() {});
                      _templatesChanged();
                    },
                  ),
                ),
              template(
                l10n.organizeProfileMusicLabel,
                _music,
                SemanticsIds.organizeProfileMusic,
                inherited(profile?.saved?.music, profile?.musicTemplate),
              ),
              template(
                l10n.organizeProfileAudiobookLabel,
                _audiobook,
                SemanticsIds.organizeProfileAudiobook,
                inherited(
                  profile?.saved?.audiobook,
                  profile?.audiobookTemplate,
                ),
              ),
              template(
                l10n.organizeProfilePodcastLabel,
                _podcast,
                SemanticsIds.organizeProfilePodcast,
                inherited(profile?.saved?.podcast, profile?.podcastTemplate),
              ),
              Padding(
                padding: const EdgeInsets.only(bottom: WaxSpace.s12),
                child: WaxTextField(
                  label: l10n.organizeProfileCompilationLabel,
                  hint: _compilationFolder == null
                      ? l10n.organizeProfileCompilationUnset
                      : l10n.organizeProfileCompilationOwn,
                  controller: _compilation,
                  semanticsId: SemanticsIds.organizeProfileCompilation,
                  onChanged: (text) {
                    setState(() => _compilationFolder = text);
                    _templatesChanged();
                  },
                ),
              ),
              WaxSettingRow(
                title: l10n.organizeProfileTagWrite,
                info: l10n.organizeProfileTagWriteHelp,
                control: WaxSwitch(
                  label: l10n.organizeProfileTagWrite,
                  value: _tagWrite,
                  semanticsId: SemanticsIds.organizeProfileTagWrite,
                  onChanged: (on) => setState(() => _tagWrite = on),
                ),
              ),
              const SizedBox(height: WaxSpace.s12),
              Semantics(
                container: true,
                identifier: SemanticsIds.organizeProfileSample,
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: <Widget>[
                    Text(
                      l10n.organizeProfileSampleTitle,
                      style: WaxType.overline.copyWith(
                        color: colors.textSecondary,
                      ),
                    ),
                    const SizedBox(height: WaxSpace.s4),
                    // The samples' room from the start: they arrive while
                    // somebody types in the fields above.
                    ConstrainedBox(
                      constraints: BoxConstraints(
                        minHeight:
                            4 *
                            WaxType.monoData.height! *
                            MediaQuery.textScalerOf(context)
                                .scale(WaxType.monoData.fontSize!),
                      ),
                      child: Column(
                        mainAxisSize: MainAxisSize.min,
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: <Widget>[
                          if (_sampleError case final error?)
                            Text(
                              error,
                              style: WaxType.bodySmall.copyWith(
                                color: colors.error,
                              ),
                            )
                          else if (sample != null)
                            for (final text in <String>[
                              l10n.organizeProfileSampleMusic(
                                line(sample.music),
                              ),
                              l10n.organizeProfileSampleBook(
                                line(sample.audiobook),
                              ),
                              l10n.organizeProfileSamplePodcast(
                                line(sample.podcast),
                              ),
                              l10n.organizeProfileSampleCompilation(
                                line(sample.compilation),
                              ),
                            ])
                              Text(
                                text,
                                style: WaxType.monoData.copyWith(
                                  color: colors.textSecondary,
                                ),
                              ),
                        ],
                      ),
                    ),
                  ],
                ),
              ),
              const SizedBox(height: WaxSpace.s16),
              if (_refusal case final refusal?)
                Padding(
                  padding: const EdgeInsets.only(bottom: WaxSpace.s12),
                  child: Text(
                    refusal,
                    style: WaxType.bodySmall.copyWith(color: colors.error),
                  ),
                ),
              Row(
                children: <Widget>[
                  if (profile != null && !profile.builtIn)
                    WaxButton(
                      label: l10n.organizeProfileDelete,
                      kind: WaxButtonKind.text,
                      semanticsId: SemanticsIds.organizeProfileDelete(
                        profile.name,
                      ),
                      busy: busyBy(_ProfileWork.delete),
                      onPressed: busy ? null : () => _delete(profile.name),
                    ),
                  const Spacer(),
                  WaxButton(
                    label: l10n.organizeProfileSave,
                    semanticsId: SemanticsIds.organizeProfileSave,
                    busy: busyBy(_ProfileWork.save),
                    onPressed: busy || typed.isEmpty || taken
                        ? null
                        : () => unawaited(_save()),
                  ),
                ],
              ),
            ],
          ),
        ),
      ),
    );
  }
}
