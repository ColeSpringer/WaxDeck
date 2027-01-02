import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/art_slot.dart';
import '../artwork/art_source_label.dart';
import '../books/book_dimension.dart';
import '../l10n/l10n.dart';
import '../library/item_kind.dart';
import '../media_view.dart';
import '../music/music_controllers.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/forbidden_page.dart';
import '../shell/in_flight.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/sheet_note.dart';
import '../shell/shell_messages.dart';
import '../sync/catalog_writes.dart';
import 'acquisition_sheet.dart';
import 'artwork_manager.dart';
import 'chapter_section.dart';
import 'edit_refused.dart';
import 'enrich_preview_sheet.dart';
import 'field_lock_button.dart';
import 'item_provenance.dart';
import 'leave_guard.dart';
import 'metadata_controller.dart';
import 'metadata_form.dart';
import 'tags_owed.dart';
import 'trim_section.dart';

/// The per-item metadata editor, deep-linkable at `/metadata/<pid>`.
/// Always pushed: a review row, a book, and the lyrics view all open it,
/// so it has three ancestries and a location may declare one.
class MetadataScreen extends ConsumerWidget {
  const MetadataScreen({super.key, required this.pid});

  final String pid;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final editor = ref.watch(metadataControllerProvider(pid));
    // On the screen, not only on the doors that open it. The workbench
    // refuses for the same reason - this location is shareable and the
    // web build puts it in the path - but it refuses before it loads,
    // because being an administrator is something the session already
    // knows. Here the answer is a property of the item and arrives with
    // the read, so the refusal waits for it: the account whose upload
    // brought the track in may curate it, and nothing on the client can
    // work that out on its own.
    //
    // On an explicit no, never on a silence. A server too old to carry
    // the field, or one whose ownership lookup failed, says nothing -
    // and refusing on that would hand an administrator a "not yours"
    // page for an item that server would save. Unanswered, the editor
    // opens exactly as it did before this field existed and the save is
    // what refuses.
    if (editor.value case final state? when state.metadata.mayCurate == false) {
      return ForbiddenPage(
        pageTitle: context.l10n.metadataTitle,
        heading: context.l10n.metadataForbiddenTitle(
          state.metadata.mediaType.wireName,
        ),
        glyph: WaxIcons.edit,
        semanticsId: SemanticsIds.metadataForbidden,
      );
    }
    return WaxScaffold(
      title: context.l10n.metadataTitle,
      largeTitle: false,
      semanticsId: SemanticsIds.metadataEditor,
      onBack: () => context.back(),
      backSemanticsId: SemanticsIds.navBack,
      // A fill rather than a body, so the pane can keep its save bar
      // under its own scroll, on the page's foot, the same way it does
      // when it is mounted beside the workbench's list.
      fill: MetadataPane(pid: pid),
    );
  }
}

/// The editor itself, without a page around it: the header, the typed
/// sections, and the sticky save bar that is the only thing that
/// writes. [MetadataScreen] mounts it as the whole page; the release
/// workbench mounts it beside its track list for whichever member is
/// selected.
///
/// Everything on it stages into one [MetadataDraft]. It replaced a form
/// where fields, credits, tags, and lyrics each carried a save of their
/// own, which meant four buttons and no one answer to "is anything
/// unsaved".
class MetadataPane extends ConsumerStatefulWidget {
  const MetadataPane({
    super.key,
    required this.pid,
    this.embedded = false,
    this.onDirtyChanged,
  });

  /// The narrowest the pane works at before its field rows start
  /// wrapping badly. Stated here, where the form lives, so a host
  /// splitting a screen derives its floor from what the pane needs
  /// rather than guessing one.
  static const double minWidth = 360;

  final String pid;

  /// Whether the pane sits beside something else rather than being the
  /// page. Embedded it keeps one column whatever its width - the room
  /// belongs to the list beside it - and takes pane gutters rather than
  /// the page's.
  final bool embedded;

  /// Reports whether the draft holds anything unsaved, so a host that
  /// replaces this pane on a selection change can ask before it
  /// discards typing. Fired on the edges only.
  final ValueChanged<Unsaved>? onDirtyChanged;

  @override
  ConsumerState<MetadataPane> createState() => _MetadataPaneState();
}

class _MetadataPaneState extends ConsumerState<MetadataPane>
    with InFlight<MetadataPane, _Work> {
  final _draft = MetadataDraft();

  var _writeBack = false;
  var _lock = true;
  var _force = false;
  final _ownLocks = LocksOverTyped();

  /// Write-back failures from the last save, rendered as a warning
  /// list beside the save bar; a partial tag write is not an error.
  List<WriteBackFailure> _writeBackFailures = const [];

  /// Why the last save was refused, said beside Save.
  SheetLine? _note;

  late final _edited = Listenable.merge([_draft.changeCount, _draft.edits]);

  @override
  void initState() {
    super.initState();
    // The rows, the sections and the save bar listen to the draft
    // themselves; the pane only passes the dirtiness on to its host.
    _edited.addListener(_reportDirty);
  }

  /// The dirtiness last reported, so [MetadataPane.onDirtyChanged]
  /// fires on the edges rather than on every keystroke.
  var _reportedDirty = Unsaved.nothing;

  /// What the last save was sent, unless it was refused.
  MetadataChanges? _sent;

  Unsaved get _unsaved {
    final state = ref.read(metadataControllerProvider(widget.pid)).value;
    if (state == null || _draft.changeCount.value == 0) return Unsaved.nothing;
    final sent = _sent;
    return sent != null && _draft.changes(state).isWithin(sent)
        ? Unsaved.sent
        : Unsaved.typed;
  }

  void _reportDirty() {
    final onDirty = widget.onDirtyChanged;
    if (onDirty == null) return;
    final dirty = _unsaved;
    if (dirty != _reportedDirty) {
      _reportedDirty = dirty;
      onDirty(dirty);
    }
  }

  @override
  void dispose() {
    _edited.removeListener(_reportDirty);
    _draft.dispose();
    super.dispose();
  }

  /// What a failure of [work] is about.
  String _subjectOf(_Work work) => '${work.name}:${widget.pid}';

  /// The line of a failure of [what], asked of the item.
  String? _nameOf(AppLocalizations l10n, String what) {
    final state = ref.read(metadataControllerProvider(widget.pid)).value;
    final title = state?.metadata.fields['title'];
    return title == null ? null : l10n.bellNameOf(title, what);
  }

  /// What [work] is called.
  static String _labelOf(AppLocalizations l10n, _Work work) => switch (work) {
    _Work.save => l10n.commonSave,
    _Work.rematch => l10n.metadataRematch,
    _Work.enrich => l10n.metadataFetch,
    _Work.lock => l10n.metadataLockTitle,
  };

  /// Runs [action] as [work], and keeps why it was refused, about [subject]
  /// or [_subjectOf] it, and as [what] or [_labelOf] it. What it says once it
  /// went well names the same subject, which settles that.
  Future<void> _run(
    _Work work,
    Future<void> Function() action, {
    String? subject,
    String? what,
  }) {
    final about = subject ?? _subjectOf(work);
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final name = _nameOf(l10n, what ?? _labelOf(l10n, work));
    return runAs(work, () async {
      try {
        await action();
      } on WaxDeckApiException catch (e) {
        // The server's own sentence, kept: it names which field refused,
        // which is the whole of what an administrator needs when three
        // were edited and one is locked. The client adds the half the
        // server cannot know - the switch on this page that overrides it.
        asked.failed(
          e.code == 'field-locked'
              ? '${e.message}. ${l10n.metadataFieldLockedHint}'
              : explainError(l10n, e),
          about: NotificationKind.library,
          location: WaxRoute.metadata(widget.pid),
          channel: ShellChannel.metadata,
          subject: about,
          name: name,
        );
      }
    });
  }

  /// Locks [field], or unlocks it. The row shows how that went.
  Future<void> _toggleLock(MetadataEditorState state, String field) {
    final asked = AskedFrom.of(context);
    final subject = 'lock-$field:${widget.pid}';
    final l10n = context.l10n;
    final locked = !state.isLocked(field);
    final typed = _draft.changes(state).lockFields.contains(field);
    return _run(
      _Work.lock,
      () async {
        await ref
            .read(metadataControllerProvider(widget.pid).notifier)
            .setLock(field, locked: locked);
        _ownLocks.pressed(field, locked: locked, typed: typed);
        asked.settled(ShellChannel.metadata, subject);
      },
      subject: subject,
      what: l10n.metadataLockField(metadataFieldLabel(l10n, field)),
    );
  }

  /// Whether write-back is offered at all: episodes never write back to
  /// files by upstream design, and a switch the server refuses wholesale
  /// is worse than no switch.
  static bool _canWriteBack(MetadataEditorState state) =>
      state.metadata.mediaType != MediaType.podcast;

  Future<void> _save(MetadataEditorState state) => _run(_Work.save, () async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final changes = _draft.changes(state);
    if (changes.isEmpty) return;
    final pid = widget.pid;
    final location = WaxRoute.metadata(pid);
    final writeBack = _canWriteBack(state) && _writeBack;
    final title = state.metadata.fields['title'];
    final name = _nameOf(l10n, _labelOf(l10n, _Work.save));
    setState(() {
      _note = null;
      _sent = changes;
    });
    _reportDirty();
    final MetadataSaveOutcome outcome;
    try {
      outcome = await ref
          .read(metadataControllerProvider(widget.pid).notifier)
          .saveAll(
            changes,
            writeBack: writeBack,
            lock: _lock,
            force:
                _force ||
                _ownLocks.passed(changes.lockFields, state.metadata.lockOf),
            hold: _lock ? const [] : _ownLocks.among(changes.lockFields),
          );
    } on WaxDeckApiException {
      _sent = null;
      if (mounted) _reportDirty();
      rethrow;
    }
    if (mounted) {
      // Re-seed to what was sent only when everything landed: after a
      // refusal the parts that did not land must stay the user's edits.
      if (outcome.refusal == null) {
        _ownLocks.saved(changes.lockFields);
        _draft.markSaved(state, changes);
        // The read after the save came before that, when what was sent still
        // counted as an edit: what the server made of it is taken up now.
        final read = ref.read(metadataControllerProvider(widget.pid));
        if (read case AsyncData(:final value) when !identical(value, state)) {
          _draft.adopt(value);
        }
      } else {
        _sent = null;
      }
      setState(() => _writeBackFailures = outcome.writeBackFailures);
      _reportDirty();
    }
    // Said where the visitor is, this pane up or not. The banner beside
    // Save lists the files too, for as long as the form is there.
    final failures = outcome.writeBackFailures;
    final whole = outcome.refusal == null;
    final titled = whole ? changes.fields['title'] ?? title : title;
    if (failures.isNotEmpty || writeBack && whole) {
      sayWriteBack(
        asked,
        l10n,
        parts: tagsOwedOfAll(pid, writtenParts(changes)),
        failures: failures,
        titleOf: (_) => titled,
        location: location,
      );
    }
    sayEditWarnings(
      asked,
      l10n,
      pid: pid,
      title: titled,
      changes: changes,
      warnings: outcome.warnings,
      whole: whole,
      location: location,
    );
    final subject = _subjectOf(_Work.save);
    if (outcome.refusal case final e?) {
      // The read after it may have failed too, which takes the form away.
      final formUp =
          mounted && ref.read(metadataControllerProvider(pid)) is AsyncData;
      sayEditRefused(
        asked,
        // A locked field keeps the server's sentence, which names the
        // field, and gains the half the server cannot know: the switch on
        // this page that overrides it.
        e.code == 'field-locked'
            ? '${e.message}. ${l10n.metadataFieldLockedHint}'
            : explainRefusal(l10n, e),
        e,
        location: location,
        subject: subject,
        name: name,
        inline: asked.left || !formUp
            ? null
            : (refusal) =>
                  setState(() => _note = (text: refusal, failed: true)),
      );
    } else {
      asked.settled(ShellChannel.metadata, subject);
    }
  });

  Future<void> _pickGenres(MetadataEditorState state) async {
    final picked = await showMetadataGenrePicker(
      context,
      names: ref.read(genreNamesProvider),
      selected: _draft.genresValue(state.metadata.fields['genre']),
    );
    if (picked != null) _draft.setGenres(picked);
  }

  Future<void> _rematch() => _run(_Work.rematch, () async {
    final l10n = context.l10n;
    final messenger = ref.read(shellMessengerProvider);
    // Hoisted: the message outlives this screen, and a closure over its
    // context throws once the editor is popped.
    final router = GoRouter.maybeOf(context);
    final entryId = await ref
        .read(metadataControllerProvider(widget.pid).notifier)
        .rematch();
    messenger.answer(
      l10n.metadataQueuedForIdentification,
      channel: ShellChannel.metadata,
      subject: _subjectOf(_Work.rematch),
      actionLabel: router == null ? null : l10n.commonOpenReview,
      actionSemanticsId: SemanticsIds.metadataOpenReview,
      onAction: router == null
          ? null
          : () => router.go(WaxRoute.reviewEntry(entryId)),
    );
  });

  /// `fields` is the track rung of the catalog's own fields walk -
  /// tempo, ISRC, composer - so the editor's Fetch offers a track
  /// exactly what a nightly pass would fill. The server refuses it for
  /// anything that is not a track, which is why it rides music alone.
  static List<String> _wantsFor(MediaType mediaType) => switch (mediaType) {
    MediaType.music => const ['cover', 'genres', 'fields'],
    MediaType.audiobook => const ['cover', 'book'],
    MediaType.podcast => const ['cover'],
  };

  /// What went wrong on [preview] and still holds after its proposal came
  /// to [result]: applying asks none of its sources again, only the
  /// catalog's own, whose answer on a want is the later word. A track's
  /// fields merge across sources, so one is still open where they are
  /// warned of, whatever was applied.
  static List<String> _unanswered(
    EnrichPreview preview,
    EnrichItemResult result,
  ) {
    // One warning can be of several wants: "cover, lyrics: ...".
    List<String> wantsOf(String entry) => entry.split(':').first.split(', ');
    final answered = <String>{
      for (final entry in result.applied) ...wantsOf(entry),
      for (final entry in result.skipped) ...wantsOf(entry),
      for (final entry in result.warnings) ...wantsOf(entry),
    }..remove('fields');
    return <String>[
      for (final warning in preview.warnings)
        if (!answered.containsAll(wantsOf(warning))) warning,
    ];
  }

  /// Preview first, then commit what was approved: the sheet shows the
  /// providers' exact answer, and applying passes it back so the server
  /// writes those values rather than fetching fresh ones. An empty
  /// preview still offers the fetch - the catalog's built-ins cannot be
  /// previewed and may fill gaps the injected providers left.
  Future<void> _enrich(MetadataEditorState state) =>
      _run(_Work.enrich, () async {
        final l10n = context.l10n;
        final asked = AskedFrom.of(context);
        final controller = ref.read(
          metadataControllerProvider(widget.pid).notifier,
        );
        final pid = widget.pid;
        final title = state.metadata.fields['title'];
        final name = _nameOf(l10n, _labelOf(l10n, _Work.enrich));
        final wants = _wantsFor(state.metadata.mediaType);
        final preview = await controller.previewEnrich(wants);
        if (!mounted) return;
        final approved = await whileAsking(
          () => showEnrichPreviewSheet(context, preview: preview),
        );
        if (!approved || !mounted) return;
        // An empty preview applies with no proposal at all: "Fetch anyway"
        // promises the blind one-shot, and an empty-but-present proposal
        // would commit nothing and swallow the skip reasons instead.
        final result = await controller.enrich(
          wants,
          proposal: preview.isEmpty ? null : preview.proposal,
        );
        final warnings = <String>[
          if (!preview.isEmpty) ..._unanswered(preview, result),
          ...result.warnings,
        ];
        final applied = <String>[
          if (result.applied.isNotEmpty)
            l10n.metadataEnrichApplied(result.applied.join(', ')),
        ];
        final skipped = <String>[
          if (result.skipped.isNotEmpty)
            l10n.metadataEnrichSkipped(result.skipped.join(', ')),
        ];
        final subject = _subjectOf(_Work.enrich);
        final location = WaxRoute.metadata(pid);
        if (warnings.isNotEmpty) {
          asked.failed(
            <String>[
              ...applied,
              l10n.metadataEnrichFailed(warnings.join(', ')),
              ...skipped,
            ].join('. '),
            about: NotificationKind.library,
            location: location,
            channel: ShellChannel.metadata,
            subject: subject,
            name: name,
          );
        } else if (applied.isEmpty && skipped.isEmpty) {
          asked.messenger.answer(
            l10n.metadataNothingToFetch,
            channel: ShellChannel.metadata,
            subject: subject,
          );
        } else {
          asked.say(
            <String>[...applied, ...skipped].join('. '),
            about: NotificationKind.library,
            location: location,
            channel: ShellChannel.metadata,
            subject: subject,
          );
        }
        if (result.writeBackFailures.isNotEmpty) {
          // A fetch leaves the cover it stored alone: only one chosen by
          // hand and written to the file settles this.
          final inFile = 'cover:$pid';
          sayTagsOwed(
            asked,
            l10n,
            subject: inFile,
            names: {inFile: ?title},
            text: l10n.artworkReplacedTagsFailed(ArtSlot.front.labelOf(l10n)),
            failures: result.writeBackFailures,
            location: location,
          );
        }
      });

  @override
  Widget build(BuildContext context) {
    final sizeClass = WaxSizeClass.of(context);
    final editor = ref.watch(metadataControllerProvider(widget.pid));
    // Kept warm for the picker: read at tap time, fetched once here.
    ref.watch(genreNamesProvider);
    ref.listen(metadataControllerProvider(widget.pid), (previous, next) {
      final value = next.value;
      if (value != null) _draft.adopt(value);
    });
    // The screen answers this with a full [ForbiddenPage] before the
    // pane ever builds; this inline refusal is for a host that mounted
    // the pane beside something else.
    if (editor.value case final state? when state.metadata.mayCurate == false) {
      return Center(
        child: EmptyState(
          glyph: WaxIcons.edit,
          title: context.l10n.metadataForbiddenTitle(
            state.metadata.mediaType.wireName,
          ),
        ),
      );
    }
    // The draft measures itself against what is stored here, once per
    // build; between builds each edit updates only what shows it.
    if (editor case AsyncData(:final value)) _draft.attach(value);
    final padding = widget.embedded
        ? const EdgeInsets.all(WaxSpace.s16)
        : sizeClass.gutter.add(const EdgeInsets.only(bottom: WaxSpace.s32));
    final pane = WaxFootedPane(
      body: switch (editor) {
        AsyncData(:final value) => SingleChildScrollView(
          padding: padding,
          child: _body(context, value, sizeClass),
        ),
        AsyncValue(hasError: true) => Padding(
          padding: padding,
          child: AsyncFailureCard.from(
            editor,
            title: context.l10n.metadataLoadError,
            onRetry: () =>
                ref.invalidate(metadataControllerProvider(widget.pid)),
          ),
        ),
        _ => const SkeletonShapes(shape: SkeletonShape.detail),
      },
      // Gated on the same pattern as the body: a bar offering Save over
      // an error state (or a skeleton) would be saving against a state
      // the pane is not showing.
      foot: switch (editor) {
        AsyncData(:final value) => ListenableBuilder(
          listenable: _draft.changeCount,
          // Read at build, so a count refreshed silently by a pane
          // rebuild is never cached away.
          builder: (context, _) => MetadataSaveBar(
            count: _draft.changeCount.value,
            busy: busy,
            saving: busyBy(_Work.save),
            onSave: () => _save(value),
            writeBackFailures: _writeBackFailures,
            onDismissFailures: () =>
                setState(() => _writeBackFailures = const []),
            note: switch (_note) {
              final note? => SheetNote(note.text, failed: note.failed),
              null => null,
            },
          ),
        ),
        _ => null,
      },
    );
    return ListenableBuilder(
      // Every edit, not only the count: typing on in a field a save on its
      // way has sent is typing to ask about again.
      listenable: _edited,
      builder: (context, child) =>
          LeaveGuard(holds: () => _unsaved == Unsaved.typed, child: child!),
      child: pane,
    );
  }

  Widget _body(
    BuildContext context,
    MetadataEditorState state,
    WaxSizeClass sizeClass,
  ) {
    final left = <Widget>[
      _fieldsSection(context, state),
      MetadataCreditsSection(state: state, draft: _draft, busy: busy),
      MetadataTagsSection(state: state, draft: _draft, busy: busy),
      if (takesTrim(state.metadata))
        MetadataTrimSection(
          key: const ValueKey('trim'),
          pid: widget.pid,
          state: state,
          draft: _draft,
          busy: busy,
        ),
      if (state.metadata.mediaType == MediaType.audiobook)
        MetadataChaptersSection(
          pid: widget.pid,
          state: state,
          draft: _draft,
          busy: busy,
          onToggleLock: () => _toggleLock(state, 'chapters'),
        ),
    ];
    final right = <Widget>[
      // An episode's picture is the feed's, and the catalog takes no art
      // write on one, so it is shown and not edited.
      ArtworkManager(
        pid: widget.pid,
        title: state.metadata.fields['title'],
        hasArtwork: state.metadata.hasArtwork,
        // The cover applies when chosen, so it rides the switch as it
        // stands rather than the save.
        writeBack: _canWriteBack(state) && _writeBack,
        form: state.metadata.mediaType == MediaType.podcast
            ? ArtworkForm.cover
            : ArtworkForm.slots,
        editable: state.metadata.mediaType != MediaType.podcast,
        domain: waxDomainOf(state.metadata.mediaType),
      ),
      const SizedBox(height: WaxSpace.s32),
      _lyricsSection(context, state),
      const SizedBox(height: WaxSpace.s32),
      _releaseSection(context, state),
      const SizedBox(height: WaxSpace.s32),
      _actionsSection(context, state),
    ];
    // Each section paints on its own layer (SectionColumn), so a scroll
    // or a caret blink repaints none of the others.
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        RepaintBoundary(
          child: _Header(pid: widget.pid, state: state),
        ),
        const SizedBox(height: WaxSpace.s24),
        // Embedded keeps one column whatever the window says: the pane
        // is the narrow half of a split, and the size class describes
        // the window around it.
        if (!widget.embedded && sizeClass.hasSidebar)
          // No IntrinsicHeight: each column takes the height it needs
          // and the page scrolls. The form is the wider half because
          // the fields are what somebody came to change.
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              Expanded(flex: 3, child: SectionColumn(children: left)),
              const SizedBox(width: WaxSpace.s32),
              Expanded(flex: 2, child: SectionColumn(children: right)),
            ],
          )
        else
          SectionColumn(
            children: <Widget>[
              ...left,
              const SizedBox(height: WaxSpace.s32),
              ...right,
            ],
          ),
      ],
    );
  }

  /// The fields, one typed row each, and the switches that shape the
  /// save. No button: the save bar is the button.
  Widget _fieldsSection(BuildContext context, MetadataEditorState state) {
    final l10n = context.l10n;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: l10n.metadataFieldsTitle),
        for (final field in state.kindFields.fields) ...<Widget>[
          MetadataFieldRow(
            field: field,
            state: state,
            draft: _draft,
            busy: busy,
            onToggleLock: () => _toggleLock(state, field.name),
            onAddGenre: () => _pickGenres(state),
          ),
          const SizedBox(height: WaxSpace.s12),
        ],
        _EntityDoors(metadata: state.metadata),
        const SizedBox(height: WaxSpace.s8),
        // Absent for episodes rather than refused: they never write
        // back by upstream design, and the server answers the whole
        // save with that refusal when asked.
        if (_canWriteBack(state))
          WaxSettingRow(
            title: l10n.metadataWriteBackTitle,
            info: l10n.metadataWriteBackHelp,
            control: WaxSwitch(
              label: l10n.metadataWriteBackTitle,
              value: _writeBack,
              semanticsId: SemanticsIds.metadataWriteback,
              onChanged: (v) => setState(() => _writeBack = v),
            ),
          ),
        WaxSettingRow(
          title: l10n.metadataLockTitle,
          info: l10n.metadataLockHelp,
          control: WaxSwitch(
            label: l10n.metadataLockTitle,
            value: _lock,
            semanticsId: SemanticsIds.metadataLock,
            onChanged: (v) => setState(() => _lock = v),
          ),
        ),
        WaxSettingRow(
          title: l10n.metadataForceTitle,
          info: l10n.metadataForceHelp,
          control: WaxSwitch(
            label: l10n.metadataForceTitle,
            value: _force,
            semanticsId: SemanticsIds.metadataForce,
            onChanged: (v) => setState(() => _force = v),
          ),
        ),
        const SizedBox(height: WaxSpace.s32),
      ],
    );
  }

  Widget _lyricsSection(BuildContext context, MetadataEditorState state) {
    final l10n = context.l10n;
    _draft.lyricsValue(state.metadata.lyrics?.lrc ?? '');
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: l10n.metadataLyricsTitle),
        WaxTextField(
          label: l10n.metadataLyricsLabel,
          hint: l10n.metadataLyricsHint,
          controller: _draft.lyrics,
          maxLines: 8,
          semanticsId: SemanticsIds.lyricsField,
        ),
        const SizedBox(height: WaxSpace.s8),
        _LyricsPreview(controller: _draft.lyrics),
      ],
    );
  }

  Widget _releaseSection(BuildContext context, MetadataEditorState state) {
    final l10n = context.l10n;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: l10n.metadataReleaseTitle),
        ListenableBuilder(
          listenable: _draft.partListenable(MetadataPart.unofficial),
          builder: (context, _) => WaxSettingRow(
            title: l10n.metadataUnofficialTitle,
            control: WaxSwitch(
              label: l10n.metadataUnofficialTitle,
              value: _draft.unofficialValue(stored: state.metadata.unofficial),
              semanticsId: SemanticsIds.unofficialSwitch,
              // Disabled while a save is in flight: a flip back to the
              // seeded value mid-save reads as untouched once the refetch
              // lands, and the second decision would be discarded.
              onChanged: busy ? null : (v) => _draft.setUnofficial(value: v),
            ),
          ),
        ),
      ],
    );
  }

  Widget _actionsSection(BuildContext context, MetadataEditorState state) {
    final l10n = context.l10n;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: l10n.metadataIdentificationTitle),
        // A kind change leaves for what the item became, so it waits for
        // the draft to be saved or dropped rather than discarding it.
        ListenableBuilder(
          listenable: _draft.changeCount,
          builder: (_, _) {
            final kindBlocked = busy || _draft.changeCount.value > 0;
            return Wrap(
              spacing: WaxSpace.s8,
              runSpacing: WaxSpace.s8,
              children: <Widget>[
                WaxButton(
                  label: l10n.metadataRematch,
                  kind: WaxButtonKind.tonal,
                  icon: WaxIcons.search,
                  detail: l10n.metadataRematchHelp,
                  semanticsId: SemanticsIds.metadataRematch,
                  busy: busyBy(_Work.rematch),
                  onPressed: busy ? null : _rematch,
                ),
                WaxButton(
                  label: l10n.metadataFetch,
                  kind: WaxButtonKind.tonal,
                  icon: WaxIcons.downloads,
                  detail: l10n.metadataFetchHelp,
                  semanticsId: SemanticsIds.metadataEnrich,
                  busy: busyBy(_Work.enrich),
                  onPressed: busy ? null : () => _enrich(state),
                ),
                // What the item is, beside how it is identified: a book read
                // as music is put right here rather than by editing fields
                // a track does not have.
                if (state.metadata.mediaType == MediaType.music)
                  WaxButton(
                    label: l10n.libraryKindToBook,
                    kind: WaxButtonKind.tonal,
                    icon: WaxIcons.audiobooks,
                    semanticsId: SemanticsIds.itemMenuKindBook,
                    onPressed: kindBlocked
                        ? null
                        : () => confirmSetKind(
                            context,
                            pids: [widget.pid],
                            titles: {
                              widget.pid: ?state.metadata.fields['title'],
                            },
                            to: 'audiobook',
                          ),
                  )
                else if (state.metadata.mediaType == MediaType.audiobook)
                  WaxButton(
                    label: l10n.libraryKindToMusic,
                    kind: WaxButtonKind.tonal,
                    icon: WaxIcons.music,
                    semanticsId: SemanticsIds.itemMenuKindMusic,
                    onPressed: kindBlocked
                        ? null
                        : () => confirmSetKind(
                            context,
                            pids: [widget.pid],
                            titles: {
                              widget.pid: ?state.metadata.fields['title'],
                            },
                            to: 'music',
                          ),
                  ),
              ],
            );
          },
        ),
      ],
    );
  }
}

/// The item as it stands: what it is called, and where its lyrics and
/// origin came from. Each field's own chip says where its value did.
class _Header extends ConsumerWidget {
  const _Header({required this.pid, required this.state});

  final String pid;
  final MetadataEditorState state;

  /// Where the item's lyrics came from, or null when the item holds none.
  ///
  /// The row is not enough on its own. A `lyrics` row also appears for a
  /// field locked with nothing behind it - the way to stop a scan
  /// filling one - and the source on that row is whatever the writer
  /// that took the lock happened to stamp, which is not where anything
  /// came from. So the line is drawn only when the item holds lyrics.
  /// Artwork is not here: each slot tile under the Artwork section
  /// carries its own source.
  static String? lyricsSource(AppLocalizations l10n, ItemMetadata metadata) {
    if (metadata.lyrics == null) return null;
    for (final row in metadata.provenance) {
      if (row.field != 'lyrics') continue;
      return lyricsSourceLabel(l10n, row);
    }
    return null;
  }

  /// "Origin: a podcast feed - https://feeds.example.com/show/ep-12",
  /// or null when the catalog recorded no origin for the item.
  ///
  /// Evidence first: origin is what the import left behind (an
  /// acquisition the server ran, or the file's own `SOURCE_URL` tag)
  /// rather than something anyone typed, which is why it sits in the
  /// header rather than the form. A curator can still correct it,
  /// through the sheet the caption points at. The URL arrives already
  /// redacted - the read answers everyone who can see the item, and
  /// the stored value can carry credentials - so what is here is what
  /// may be shown.
  static String? originLine(AppLocalizations l10n, ItemMetadata metadata) {
    final acq = metadata.acquisition;
    if (acq == null) return null;
    final source = _originSourceName(l10n, acq.sourceType);
    final url = acq.sourceUrl;
    return url == null || url.isEmpty
        ? l10n.metadataOriginLine(source)
        : l10n.metadataOriginLineWithUrl(source, url);
  }

  /// How the item arrived, as a noun phrase the origin line reads
  /// around. The set is open - a provider stamps its own token - and an
  /// unknown one is shown as it stands rather than described wrongly.
  /// `youtube` is a brand, so it is spelled here and not translated.
  static String _originSourceName(AppLocalizations l10n, String sourceType) =>
      switch (sourceType) {
        'local' => l10n.metadataOriginLocal,
        'rss' => l10n.metadataOriginRss,
        'manual' => l10n.metadataOriginManual,
        'youtube' => 'YouTube',
        _ => sourceType,
      };

  /// Opens the correction sheet and applies what it asks for.
  ///
  /// The two verbs are separate endpoints because the origin is one row
  /// with its own clear semantics, and the sheet reports which by
  /// returning a request rather than by having two callbacks.
  Future<void> _editOrigin(BuildContext context, WidgetRef ref) async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final request = await showAcquisitionSheet(
      context,
      acquisition: state.metadata.acquisition,
      pinned: state.metadata.lockedFields.contains('acquisition'),
    );
    if (request == null || !context.mounted) return;
    final repository = ref.read(repositoryProvider);
    // The answer outlives this editor when the visitor leaves meanwhile.
    final writes = ref.read(catalogWritesProvider);
    final subject = 'origin:$pid';
    final title = state.metadata.fields['title'];
    try {
      final MetadataEditResult result;
      if (request.clear) {
        result = await repository.clearItemAcquisition(
          pid,
          writeBack: request.writeBack,
          force: true,
        );
      } else {
        result = await repository.setItemAcquisition(
          pid,
          sourceType: request.sourceType,
          // Null leaves the stored address alone, which is what an
          // untouched box means: the read redacts it, so the sheet was
          // never holding the whole value to resend. Every other column
          // is replaced as sent, empty included.
          sourceUrl: request.sourceUrl,
          sourceId: request.sourceId.isEmpty ? null : request.sourceId,
          provider: request.provider.isEmpty ? null : request.provider,
          writeBack: request.writeBack,
          // Correcting a correction is the ordinary second attempt, and
          // the first one locked the row: refusing it would leave the
          // sheet unable to fix its own typo.
          force: true,
        );
      }
      final failures = result.writeBackFailures;
      // The editor is among the reads this sweeps.
      writes.landed();
      asked.messenger.answer(
        request.clear ? l10n.metadataOriginRemoved : l10n.metadataOriginSaved,
        channel: ShellChannel.metadata,
        subject: subject,
      );
      if (failures.isNotEmpty) {
        sayTagsOwed(
          asked,
          l10n,
          subject: subject,
          names: tagsOwedNames(l10n, [subject], (_) => title),
          failures: failures,
          location: WaxRoute.metadata(pid),
        );
      } else if (request.writeBack) {
        asked.settled(ShellChannel.tagsOwed, subject);
      }
    } on WaxDeckApiException catch (e) {
      // A refusal of what was just typed keeps the server's own
      // sentence; anything else gets the client's wording.
      asked.failed(
        explainRefusal(l10n, e),
        about: NotificationKind.library,
        location: WaxRoute.metadata(pid),
        channel: ShellChannel.metadata,
        subject: subject,
        name: title == null
            ? null
            : l10n.bellNameOf(title, l10n.metadataOriginEditAction),
      );
    }
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final metadata = state.metadata;
    final title = metadata.fields['title'] ?? l10n.metadataUntitled;
    // A book has an author where a track has an artist.
    final artist = metadata.fields['artist'] ?? metadata.fields['author'];
    final kindPinned = metadata.provenance.any((p) => p.isKind && p.locked);
    final origin = originLine(l10n, metadata);
    final lyrics = lyricsSource(l10n, metadata);
    final mayEditOrigin = metadata.mayCurate ?? false;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        // One stop for a screen reader: what the item is.
        MergeSemantics(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              Text(
                title,
                style: WaxType.titleEntity.copyWith(color: colors.textPrimary),
              ),
              if (artist != null && artist.isNotEmpty)
                Text(
                  artist,
                  style: WaxType.body.copyWith(color: colors.textSecondary),
                ),
              if (metadata.durationMs > 0)
                Text(
                  l10n.metadataLength(
                    formatTimecode(Duration(milliseconds: metadata.durationMs)),
                  ),
                  style: WaxType.caption.copyWith(color: colors.textTertiary),
                ),
            ],
          ),
        ),
        if (lyrics != null || kindPinned) ...<Widget>[
          const SizedBox(height: WaxSpace.s8),
          WaxProse.block(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: <Widget>[
                if (lyrics != null)
                  Text(
                    lyrics,
                    style: WaxType.caption.copyWith(color: colors.textTertiary),
                  ),
                if (kindPinned)
                  Text(
                    l10n.metadataKindPinned(
                      DomainBadge.defaultLabel(
                        context.waxL10n,
                        waxDomainOf(metadata.mediaType),
                      ),
                    ),
                    style: WaxType.caption.copyWith(color: colors.textTertiary),
                  ),
              ],
            ),
          ),
        ],
        if (origin != null || mayEditOrigin) ...<Widget>[
          const SizedBox(height: WaxSpace.s8),
          // An item with no recorded origin still offers the row to a
          // curator: stating one is the same write as correcting one,
          // and there is nowhere else to say where a file came from.
          _OriginBlock(
            line:
                origin ??
                l10n.metadataOriginLine(
                  _originSourceName(l10n, metadata.sourceType ?? 'local'),
                ),
            onEdit: mayEditOrigin ? () => _editOrigin(context, ref) : null,
          ),
        ],
      ],
    );
  }
}

/// The origin line, tappable for a curator.
///
/// A row rather than a button: the line is a fact worth reading on its
/// own, and most people looking at it are not about to change it.
class _OriginBlock extends StatelessWidget {
  const _OriginBlock({required this.line, required this.onEdit});

  final String line;
  final VoidCallback? onEdit;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final style = WaxType.caption.copyWith(color: colors.textTertiary);
    // Plain text, not selectable: one line, and a selectable area costs
    // every frame on the web. For a curator a tap edits, and the glyph
    // says so.
    final text = Row(
      mainAxisSize: MainAxisSize.min,
      children: <Widget>[
        Flexible(child: Text(line, style: style)),
        if (onEdit != null) ...<Widget>[
          const SizedBox(width: WaxSpace.s4),
          WaxIcon(
            WaxIcons.edit,
            // The caption's own size through the scaler, so the glyph
            // stays matched to the words under nonlinear scaling too.
            size: MediaQuery.textScalerOf(context).scale(style.fontSize ?? 12),
            color: colors.textTertiary,
          ),
        ],
      ],
    );
    if (onEdit == null) return text;
    final radius = BorderRadius.circular(WaxRadius.r6);
    return WaxInkTappable(
      label: l10n.metadataOriginEditAction,
      value: line,
      semanticsId: SemanticsIds.originEdit,
      onPressed: onEdit,
      borderRadius: radius,
      child: Padding(
        padding: const EdgeInsets.symmetric(vertical: WaxSpace.s4),
        child: text,
      ),
    );
  }
}

/// The entities this item belongs to. Doors beside the form rather than
/// links, because the lines they name are edit fields.
class _EntityDoors extends StatelessWidget {
  const _EntityDoors({required this.metadata});

  final ItemMetadata metadata;

  @override
  Widget build(BuildContext context) {
    final artistPid = metadata.artistPid;
    final albumPid = metadata.albumPid;
    final rgPid = metadata.releaseGroupPid;
    if (artistPid == null && albumPid == null && rgPid == null) {
      return const SizedBox.shrink();
    }
    final l10n = context.l10n;
    return Padding(
      padding: const EdgeInsets.only(bottom: WaxSpace.s8),
      child: Wrap(
        spacing: WaxSpace.s8,
        runSpacing: WaxSpace.s8,
        children: <Widget>[
          if (artistPid != null)
            WaxPill(
              label: l10n.metadataOpenArtist,
              semanticsId: SemanticsIds.metadataOpenArtist,
              // No label: this form holds the item's credit, not the
              // artist entity's name, and the page resolves its own
              // card. A book's artist is its author, whose page is in
              // Books.
              onPressed: () => context.push(
                metadata.mediaType == MediaType.audiobook
                    ? WaxRoute.bookBucket(BookDimension.authors, artistPid)
                    : WaxRoute.musicBucket(MusicDimension.artists, artistPid),
              ),
            ),
          if (albumPid != null)
            WaxPill(
              label: l10n.metadataOpenAlbum,
              semanticsId: SemanticsIds.metadataOpenAlbum,
              onPressed: () => context.push(
                WaxRoute.musicBucket(MusicDimension.albums, albumPid),
              ),
            ),
          if (rgPid != null)
            WaxPill(
              label: l10n.metadataOpenReleaseGroup,
              semanticsId: SemanticsIds.metadataOpenReleaseGroup,
              // A track's release group lists music; anything else's
              // medium is not the music index's, so it lists them all.
              onPressed: () => context.push(
                WaxRoute.musicBucket(
                  MusicDimension.releaseGroups,
                  rgPid,
                  wholeLibrary: metadata.mediaType != MediaType.music,
                ),
              ),
            ),
        ],
      ),
    );
  }
}

/// What the LRC will look like played back. The server takes the text as
/// typed, so this is the only warning that a stamp did not parse.
class _LyricsPreview extends StatelessWidget {
  const _LyricsPreview({required this.controller});

  final TextEditingController controller;

  static final _stamp = RegExp(r'^\s*\[(\d+):(\d+(?:\.\d+)?)\]\s*(.*)$');

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    return ValueListenableBuilder<TextEditingValue>(
      valueListenable: controller,
      builder: (context, value, _) {
        final lines = value.text
            .split('\n')
            .where((line) => line.trim().isNotEmpty)
            .toList();
        if (lines.isEmpty) {
          return Text(
            l10n.metadataNothingToPreview,
            style: WaxType.caption.copyWith(color: colors.textTertiary),
          );
        }
        final synced = lines.where((line) => _stamp.hasMatch(line)).length;
        return Semantics(
          identifier: SemanticsIds.lyricsPreview,
          container: true,
          child: Container(
            width: double.infinity,
            padding: const EdgeInsets.all(WaxSpace.s12),
            decoration: BoxDecoration(
              color: colors.surface1,
              borderRadius: WaxRadius.card,
              border: Border.all(color: colors.hairline),
            ),
            child: WaxProse.block(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: <Widget>[
                  Text(
                    synced == lines.length
                        ? l10n.metadataLinesAllTimed(lines.length)
                        : l10n.metadataLinesSomeTimed(lines.length, synced),
                    style: WaxType.overline.copyWith(
                      color: synced == 0 ? colors.textTertiary : colors.accent,
                    ),
                  ),
                  const SizedBox(height: WaxSpace.s8),
                  for (final line in lines.take(6)) _previewLine(colors, line),
                  if (lines.length > 6)
                    Text(
                      '...',
                      style: WaxType.caption.copyWith(
                        color: colors.textTertiary,
                      ),
                    ),
                ],
              ),
            ),
          ),
        );
      },
    );
  }

  Widget _previewLine(WaxColors colors, String line) {
    final match = _stamp.firstMatch(line);
    if (match == null) {
      return Text(
        line.trim(),
        style: WaxType.bodySmall.copyWith(color: colors.textTertiary),
        maxLines: 1,
        overflow: TextOverflow.ellipsis,
      );
    }
    final seconds = double.tryParse(match.group(2)!) ?? 0;
    final stamp =
        '${match.group(1)!.padLeft(2, '0')}:'
        '${seconds.floor().toString().padLeft(2, '0')}';
    return Row(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        Text(stamp, style: WaxType.monoTime.copyWith(color: colors.accent)),
        const SizedBox(width: WaxSpace.s8),
        Expanded(
          child: Text(
            match.group(3)!,
            style: WaxType.bodySmall.copyWith(color: colors.textPrimary),
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
          ),
        ),
      ],
    );
  }
}

/// The editor's writes, one at a time.
enum _Work { save, rematch, enrich, lock }
