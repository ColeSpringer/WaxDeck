import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/art_source_label.dart';
import '../l10n/l10n.dart';
import '../music/album_detail.dart';
import '../music/entity_facts.dart';
import '../music/music_controllers.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../settings/settings_registry.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/navigation_history.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/sheet_note.dart';
import '../shell/shell_messages.dart';
import '../sync/catalog_writes.dart';
import 'album_genres_section.dart';
import 'artwork_manager.dart';
import 'edit_refused.dart';
import 'entity_editor_screen.dart';
import 'field_lock_button.dart';
import 'field_source_chip.dart';
import 'item_provenance.dart';
import 'leave_guard.dart';
import 'rename_section.dart';
import 'strips_owed.dart';
import 'tags_owed.dart';

/// The fields whose values key a release. Editing any of them moves the
/// members to a new release identity, and where they land depends on
/// coverage: this section edits every member at once, which renames the
/// album in place and keeps its pid, while a partial batch would fork
/// the edited members onto a fresh one - the server's own behavior,
/// pinned by `TestBulkEditAlbumFieldsRenamesInPlaceOnFullCoverage` and
/// `...RegroupsOnPartialCoverage`. The rewrite section still warns
/// before it writes, because a rename onto a name another release owns
/// merges the two, and the workbench still follows the pid the response
/// reports. A year keys nothing - the album's follows its tracks - and a
/// rename refuses one, so it is edited on the tracks instead.
const albumRewriteFields = ['album', 'album_artist'];

/// The release-keying fields as the first member's tags carry them,
/// which is what the rewrite section seeds its inputs with. They agree
/// across members by construction - they are the key the release groups
/// on - so one read answers for the album without walking it.
final _rewriteSeedProvider = FutureProvider.autoDispose
    .family<Map<String, String>, String>((ref, albumPid) async {
      final members = await ref.watch(
        musicItemsProvider((
          dimension: MusicDimension.albums,
          segment: albumPid,
          domain: BrowseDomain.wholeLibrary,
          order: null,
        )).future,
      );
      final first = albumOrder(members.items).firstOrNull;
      if (first == null) return const {};
      final metadata = await ref
          .watch(repositoryProvider)
          .getItemMetadata(first.pid);
      return {
        for (final field in albumRewriteFields)
          field: metadata.fields[field] ?? '',
      };
    }, retry: retryUnlessRefused);

/// The album half of the release workbench: what the album editor
/// screen used to be, as a pane. The release before the form - the
/// cover, the title, and what is on it - then the entity's own fields,
/// and last the genres and the rewrite section for the values that live on
/// the tracks.
///
/// Somebody who is no administrator has the release, its edition fields and
/// its genres alone: the rest is not theirs to change.
///
/// The entity fields, the genres and the track rewrite keep separate Save
/// buttons deliberately: they write through different endpoints with
/// independent failure, and one button over them would report success
/// for calls of which one failed.
class AlbumPane extends ConsumerStatefulWidget {
  const AlbumPane({
    super.key,
    required this.pid,
    required this.follow,
    this.onDirtyChanged,
  });

  final String pid;

  /// Where the host takes the workbench once a write merges the release
  /// away, read as the write is sent; none once the workbench has gone,
  /// and then the merge is only said. The host owns the move because a
  /// pane in a sheet has a sheet to close first.
  final EditFollow? Function() follow;

  /// Reports whether any form on this pane holds anything unsaved,
  /// so a host that replaces the pane can ask before it discards
  /// typing. Fired on the edges only.
  final ValueChanged<Unsaved>? onDirtyChanged;

  @override
  ConsumerState<AlbumPane> createState() => _AlbumPaneState();
}

class _AlbumPaneState extends ConsumerState<AlbumPane> {
  final _controllers = <String, TextEditingController>{};

  /// What each controller was last seeded with from the server. A
  /// controller still holding exactly this has not been typed in since,
  /// which is what makes it safe to adopt a fresh value into - the same
  /// rule the item editor applies for the same reason.
  final _seeded = <String, String>{};

  var _writeBack = false;
  var _lock = true;
  var _force = false;
  final _ownLocks = LocksOverTyped();
  var _busy = false;

  /// What the last save came to, said here while this pane is in a sheet.
  SheetLine? _note;

  /// The same of the last fill, by its own button, and whether one runs.
  SheetLine? _fillNote;
  var _filling = false;

  /// Whether the rename section below holds anything unsaved. It owns
  /// its own inputs; this is the half of the pane's dirtiness it
  /// reports up.
  var _rewriteUnsaved = Unsaved.nothing;

  /// The same of the genres section.
  var _genresUnsaved = Unsaved.nothing;

  /// The fields the last save was sent, unless it was refused.
  var _sent = const <String, String>{};

  /// Every editable entity field, as the two things the form's
  /// bookkeeping needs: the name the endpoint takes it under, and what
  /// the album currently holds there.
  Iterable<({String wire, String Function(AlbumDetail) stored})>
  get _fields sync* {
    for (final field in AlbumNameField.values) {
      yield (wire: field.wire, stored: (a) => albumNameValue(a, field));
    }
    for (final field in AlbumIdentityField.values) {
      yield (wire: field.wire, stored: (a) => albumIdentityValue(a, field));
    }
  }

  @override
  void dispose() {
    for (final controller in _controllers.values) {
      controller.dispose();
    }
    super.dispose();
  }

  /// The dirtiness last reported, so [AlbumPane.onDirtyChanged] fires
  /// on the edges rather than on every keystroke.
  var _reportedDirty = Unsaved.nothing;

  Unsaved get _unsaved {
    final album = ref.read(albumDetailProvider(widget.pid)).value;
    final changed = album == null ? const <String, String>{} : _changed(album);
    return Unsaved.of(changed, _sent).and(_rewriteUnsaved).and(_genresUnsaved);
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

  TextEditingController _controllerFor(String field, String initial) =>
      _controllers.putIfAbsent(field, () {
        _seeded[field] = initial;
        final controller = TextEditingController(text: initial);
        controller.addListener(() {
          setState(() {});
          _reportDirty();
        });
        return controller;
      });

  /// Takes server-side changes into the fields nobody is editing.
  ///
  /// Run from a `ref.listen` rather than from the build, which is how the
  /// item editor does it and is load-bearing rather than stylistic:
  /// writing a controller notifies, and the notify calls `setState`.
  /// Flutter permits that only while the element being dirtied is the one
  /// currently building, which a `listen` callback is not building at all.
  void _adoptStored(AlbumDetail album) {
    for (final field in _fields) {
      final controller = _controllers[field.wire];
      if (controller == null) continue;
      final stored = field.stored(album);
      if (controller.text == stored) {
        _seeded[field.wire] = stored;
        continue;
      }
      // Typed in since it was seeded: that edit outranks a refetch.
      if (controller.text != _seeded[field.wire]) continue;
      _seeded[field.wire] = stored;
      controller.text = stored;
    }
  }

  /// Only the fields that differ from what is stored. The endpoint takes
  /// a sparse map and locks what it is sent, so sending every field would
  /// lock seven of them on a one-word change.
  Map<String, String> _changed(AlbumDetail album) {
    final changed = <String, String>{};
    for (final field in _fields) {
      final controller = _controllers[field.wire];
      if (controller == null) continue;
      final stored = field.stored(album);
      if (controller.text != stored) changed[field.wire] = controller.text;
    }
    return changed;
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final async = ref.watch(albumDetailProvider(widget.pid));
    ref.listen(albumDetailProvider(widget.pid), (previous, next) {
      if (next.value case final album?) {
        _adoptStored(album);
        // A field that holds what is stored by now is unsaved no more.
        _reportDirty();
      }
    });
    final form = switch (async) {
      // Value first here, which is the opposite of the order the hubs
      // use behind AsyncSliverFace, and deliberately: this form holds
      // typing nobody else has a copy of, and replacing it with an
      // error card over a refetch that failed would throw that away.
      // The failure still reaches the person through the save.
      AsyncValue(value: final album?) => SingleChildScrollView(
        padding: const EdgeInsets.all(WaxSpace.s16),
        child: _body(album),
      ),
      AsyncValue(hasError: true) => Padding(
        padding: const EdgeInsets.all(WaxSpace.s16),
        child: AsyncFailureCard.from(
          async,
          title: l10n.musicAlbumLoadError,
          onRetry: () => ref.invalidate(albumDetailProvider(widget.pid)),
        ),
      ),
      _ => const SkeletonShapes(shape: SkeletonShape.list),
    };
    return LeaveGuard(holds: () => _unsaved == Unsaved.typed, child: form);
  }

  Widget _body(AlbumDetail album) {
    final l10n = context.l10n;
    final curationRead = ref.watch(albumCurationProvider(widget.pid)).value;
    final curation = curationRead?.fields ?? const {};
    // None until it is read: an open padlock is only a guess till then, and a
    // press would take a match's lock for a person's.
    VoidCallback? toggleLock(String wire, String label) => curationRead == null
        ? null
        : () => _toggleLock(wire, label, curation[wire]);
    final changed = _changed(album);
    final admin = ref.watch(isAdminProvider);
    return Semantics(
      container: true,
      explicitChildNodes: true,
      identifier: SemanticsIds.albumEditor,
      child: ReadingColumn(
        child: SectionColumn(
          children: <Widget>[
            Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: <Widget>[
                _AlbumSummary(pid: widget.pid, album: album),
                // The release group's own editor, one hop up: sort, MBID,
                // and type live on the group rather than this edition, and
                // it is administrators-only.
                if (album.releaseGroupPid case final rgPid?
                    when admin) ...<Widget>[
                  const SizedBox(height: WaxSpace.s8),
                  WaxPill(
                    label: context.l10n.musicAlbumEditReleaseGroup,
                    semanticsId: SemanticsIds.albumEditReleaseGroup,
                    onPressed: () async {
                      // On the compact workbench this pane is a bottom
                      // sheet; it closes before the push, or Back from the
                      // editor lands on the still-open sheet. The router is
                      // taken first because the pop unmounts this context.
                      final router = GoRouter.of(context);
                      if (ModalRoute.of(context)
                          case final PopupRoute<Object?> sheet) {
                        if (_unsaved == Unsaved.typed &&
                            !await confirmDiscardEdits(context)) {
                          return;
                        }
                        closeFinished(sheet);
                      }
                      unawaited(router.push<void>(WaxRoute.metadata(rgPid)));
                    },
                  ),
                ],
              ],
            ),
            const SizedBox(height: WaxSpace.s24),
            if (admin) ...<Widget>[
              // The cover, through the same grid the item editor uses -
              // set, clear, the provenance mark, and the pin that
              // explains a release refusing every cover it is offered.
              // Write-back rides the switch below, so embedding a cover
              // into the member files is the same decision as embedding
              // a barcode.
              ArtworkManager(
                pid: widget.pid,
                title: album.title,
                // Read off the identity the pane already has: a release
                // resolves a cover whenever anything answered for it, its
                // own or a member track's.
                hasArtwork: album.artSource != null,
                entityType: 'album',
                writeBack: _writeBack,
                releaseCover: _hasReleaseId(album),
                // The server asks by the stored ID.
                releaseCoverWaits: changed.containsKey('mbid')
                    ? l10n.musicAlbumFillUnsavedIdHelp
                    : null,
              ),
              const SizedBox(height: WaxSpace.s24),
              _FieldSection(
                title: l10n.musicAlbumEditorNamesTitle,
                semanticsId: SemanticsIds.albumEditorNames,
                children: <Widget>[
                  for (final field in AlbumNameField.values)
                    _FieldRow(
                      label: field.labelOf(l10n),
                      wire: field.wire,
                      controller: _controllerFor(
                        field.wire,
                        albumNameValue(album, field),
                      ),
                      stored: albumNameValue(album, field),
                      curated: curation[field.wire],
                      dirty: changed.containsKey(field.wire),
                      lockDetail: field == AlbumNameField.mbid
                          ? l10n.musicFieldIdLockDetail
                          : null,
                      onToggleLock: toggleLock(field.wire, field.labelOf(l10n)),
                    ),
                ],
              ),
              const SizedBox(height: WaxSpace.s24),
            ],
            _FieldSection(
              title: l10n.musicAlbumEditorSectionTitle,
              children: <Widget>[
                for (final field in AlbumIdentityField.values)
                  _FieldRow(
                    label: field.labelOf(l10n),
                    hint: field.hintOf(l10n),
                    wire: field.wire,
                    controller: _controllerFor(
                      field.wire,
                      albumIdentityValue(album, field),
                    ),
                    stored: albumIdentityValue(album, field),
                    curated: curation[field.wire],
                    dirty: changed.containsKey(field.wire),
                    onToggleLock: toggleLock(field.wire, field.labelOf(l10n)),
                  ),
                if (album.mayFill)
                  _fillButton(idTyped: changed.containsKey('mbid')),
                _DerivedTotalTracks(pid: widget.pid, album: album),
              ],
            ),
            const SizedBox(height: WaxSpace.s24),
            Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: <Widget>[
                SectionHeader(title: l10n.musicAlbumEditorWriteTitle),
                // The item editor's own switches, down to the semantics
                // identifiers, so they read its keys. Only the write-back
                // help differs.
                WaxSettingRow(
                  title: l10n.metadataWriteBackTitle,
                  info: l10n.musicAlbumEditorWriteBackHelp,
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
                const SizedBox(height: WaxSpace.s16),
                if (_note case final note?) ...<Widget>[
                  SheetNote(note.text, failed: note.failed),
                  const SizedBox(height: WaxSpace.s8),
                ],
                WaxButton(
                  label: changed.isEmpty
                      ? l10n.commonSave
                      : l10n.musicAlbumEditorSaveChanges(changed.length),
                  icon: WaxIcons.check,
                  semanticsId: SemanticsIds.metadataSave,
                  onPressed: changed.isEmpty || _busy
                      ? null
                      : () => _save(changed),
                ),
              ],
            ),
            const SizedBox(height: WaxSpace.s32),
            // With no track to see there is none to put a genre on.
            if (album.trackCount > 0) ...<Widget>[
              AlbumGenresSection(
                album: album,
                busy: _busy,
                onBusyChanged: (busy) => setState(() => _busy = busy),
                onDirtyChanged: (dirty) {
                  setState(() => _genresUnsaved = dirty);
                  _reportDirty();
                },
              ),
              const SizedBox(height: WaxSpace.s32),
            ],
            if (admin) ...<Widget>[
              _rewriteSection(),
              const SizedBox(height: WaxSpace.s32),
            ],
          ],
        ),
      ),
    );
  }

  /// Whether MusicBrainz knows [album] by its release or its group. The
  /// group's ID is its own record's.
  bool _hasReleaseId(AlbumDetail album) {
    if (album.mbid?.isNotEmpty ?? false) return true;
    final group = album.releaseGroupPid;
    if (group == null) return false;
    final key = (type: EditableEntity.releaseGroup.wire, pid: group);
    final values = ref.watch(entityCurationProvider(key)).value?.values;
    return values?['mbid']?.isNotEmpty ?? false;
  }

  /// With [idTyped], a release ID not saved yet, it waits for the save: the
  /// server looks up the stored one.
  Widget _fillButton({required bool idTyped}) {
    final l10n = context.l10n;
    final why = l10n.musicAlbumFillUnsavedIdHelp;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        if (_fillNote case final note?) ...<Widget>[
          SheetNote(note.text, failed: note.failed),
          const SizedBox(height: WaxSpace.s8),
        ],
        WaxButton(
          label: l10n.musicAlbumFill,
          kind: WaxButtonKind.tonal,
          icon: WaxIcons.downloads,
          detail: idTyped ? why : l10n.musicAlbumFillHelp,
          semanticsId: SemanticsIds.albumFill,
          busy: _filling,
          onPressed: _busy || idTyped ? null : _fill,
        ),
        if (idTyped) ...<Widget>[
          const SizedBox(height: WaxSpace.s4),
          // The button's own node says it.
          ExcludeSemantics(
            child: Text(
              why,
              style: WaxType.caption.copyWith(
                color: WaxColors.of(context).textSecondary,
              ),
            ),
          ),
        ],
      ],
    );
  }

  /// What a fill of [pid] that failed is kept under.
  static String _fillSubject(String pid) => 'fill:$pid';

  /// Fills the album in from the release its id names: what is empty, and
  /// what an earlier lookup of MusicBrainz put there. The fields take it as the reads this sweeps come back ([_adoptStored]).
  Future<void> _fill() async {
    if (_busy) return;
    setState(() {
      _busy = _filling = true;
      _note = _fillNote = null;
    });
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    void note(String text, {bool failed = true}) =>
        setState(() => _fillNote = (text: text, failed: failed));
    final writes = ref.read(catalogWritesProvider);
    final admin = ref.read(isAdminProvider);
    final title = ref.read(albumDetailProvider(widget.pid)).value?.title;
    final writeBack = _writeBack;
    final pid = widget.pid;
    final location = WaxRoute.metadata(pid);
    final subject = _fillSubject(pid);
    final name = title == null
        ? null
        : l10n.bellNameOf(title, l10n.musicAlbumFill);
    try {
      final result = await ref
          .read(repositoryProvider)
          .fillAlbumFromRelease(pid, writeBack: writeBack);
      final inSheet = asked.overPage && asked.stillThere;
      if (result.unknownRelease || result.unanswered) {
        final why = result.unanswered
            ? l10n.musicAlbumFillUnanswered
            : admin
            ? l10n.musicAlbumFillUnknownAdmin
            : l10n.musicAlbumFillUnknown;
        if (inSheet) note(why);
        asked.failed(
          why,
          about: NotificationKind.library,
          location: location,
          channel: ShellChannel.metadata,
          subject: subject,
          name: name,
        );
        return;
      }
      writes.landed();
      final missed = result.creditsUnanswered
          ? l10n.musicAlbumFillCreditsUnanswered
          : null;
      if (missed == null) {
        asked.settled(ShellChannel.metadata, subject);
      } else {
        asked.failed(
          missed,
          about: NotificationKind.library,
          location: location,
          channel: ShellChannel.metadata,
          subject: subject,
          name: name,
        );
      }
      final failures = result.writeBackFailures;
      if (writeBack || failures.isNotEmpty) {
        if (failures.isNotEmpty && inSheet) note(l10n.metadataWriteBackWarning);
        final owed = sayWriteBack(
          asked,
          l10n,
          parts: tagsOwedOfAll(pid, result.filled),
          failures: failures,
          titleOf: (_) => title,
          location: location,
        );
        if (owed) return;
      }
      final done = result.filled.isEmpty
          ? l10n.musicAlbumFillNothing
          : l10n.musicAlbumFillDone(
              [for (final field in result.filled) partLabel(l10n, field)]
                  .join(', '),
            );
      if (missed != null) {
        // The bar and the bell have what is missing, the sheet both.
        if (inSheet) note(result.filled.isEmpty ? missed : '$done\n$missed');
      } else if (inSheet) {
        note(done, failed: false);
      } else {
        asked.messenger.answer(done);
      }
    } on WaxDeckApiException catch (e) {
      sayEditRefused(
        asked,
        explainRefusal(l10n, e),
        e,
        location: location,
        inline: asked.left ? null : note,
        subject: subject,
        name: name,
      );
    } finally {
      if (mounted) setState(() => _busy = _filling = false);
    }
  }

  /// Locks [field], called [label], or unlocks it where [row] has it locked.
  EntityLocks get _locks => EntityLocks.of(
    context,
    ref,
    entityType: 'album',
    pid: widget.pid,
    title: ref.read(albumDetailProvider(widget.pid)).value?.title,
    inline: (refusal) => setState(() => _note = (text: refusal, failed: true)),
  );

  Future<void> _toggleLock(
    String field,
    String label,
    EntityCuratedField? row,
  ) async {
    if (_busy) return;
    final locked = !(row?.locked ?? false);
    final album = ref.read(albumDetailProvider(widget.pid)).value;
    final typed = album != null && _changed(album).containsKey(field);
    setState(() {
      _busy = true;
      _note = null;
    });
    try {
      final done = await _locks.set(field, label, locked: locked);
      if (done) _ownLocks.pressed(field, locked: locked, typed: typed);
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _save(Map<String, String> changed) async {
    if (_busy) return;
    setState(() {
      _busy = true;
      _note = _fillNote = null;
      _sent = changed;
    });
    _reportDirty();
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    void note(String text, {bool failed = true}) =>
        setState(() => _note = (text: text, failed: failed));
    final follow = widget.follow();
    // The answer outlives this pane when the visitor leaves meanwhile; the
    // page Back lands on may draw the same release.
    final writes = ref.read(catalogWritesProvider);
    final title = ref.read(albumDetailProvider(widget.pid)).value?.title;
    final owed = StripsOwed.of(
      context,
      entityType: 'album',
      pid: widget.pid,
      title: title,
      writeBack: _writeBack,
      lock: _lock,
      edits: changed,
    );
    final curation = ref.read(albumCurationProvider(widget.pid)).value?.fields;
    final ownLocks = _ownLocks.passed(
      changed.keys,
      (field) => curation?[field]?.lock,
    );
    final locks = _locks;
    final held = _lock ? const <String>[] : _ownLocks.among(changed.keys);
    final writeBack = _writeBack;
    final pid = widget.pid;
    final subject = 'save:$pid';
    try {
      final result = await ref
          .read(repositoryProvider)
          .editEntity(
            'album',
            widget.pid,
            edits: changed,
            writeBack: _writeBack,
            lock: _lock,
            force: _force || ownLocks,
          );
      // The save may land while this pane is being left - a merge below
      // replaces the route, and the sheet or the workbench can be closed
      // under it. Reading through a disposed ref throws past the catch,
      // which only knows the server's refusals.
      if (mounted) {
        // What was sent stops counting as typed-in, which is what lets
        // the refetch below adopt it. Load-bearing where the server
        // normalizes: type `0-36000-29145-2` and the stored value comes
        // back `036000291452`, so text, stored, and the pre-save seed
        // are three different strings - and the adopt rule reads that
        // as an edit in flight and refuses to touch it. The field would
        // then read dirty for ever, with Save re-sending the same
        // un-normalized string on every press.
        for (final field in changed.keys) {
          _seeded[field] = changed[field]!;
        }
        _reportDirty();
      }
      _ownLocks.saved(changed.keys);
      // The release's own reads are among those this sweeps, and so are
      // the survivor's where the edit merged it away.
      writes.landed();
      asked.settledAll(ShellChannel.metadata, [
        subject,
        // What the last fill came to was about the ID before.
        if (changed.containsKey('mbid')) _fillSubject(pid),
      ]);
      var unheld = false;
      if (result.mergedInto != null) {
        settleMerged(asked, pid);
      } else {
        for (final field in held) {
          final on = await locks.set(
            field,
            partLabel(l10n, field),
            locked: true,
          );
          if (!on) unheld = true;
        }
      }
      // Keeps what the files of [now] still owe, and says whether they do:
      // in the sheet too, which hides the bar of the page under it.
      bool owes(String now) {
        // What is left to do on a save that landed, so no failure.
        final inSheet = asked.overPage
            ? (String words) => note(words, failed: false)
            : null;
        if (owed.say(result, inline: inSheet)) return true;
        final failures = result.writeBackFailures;
        if (failures.isEmpty && !writeBack) return false;
        if (failures.isNotEmpty && asked.overPage && asked.stillThere) {
          note(l10n.metadataWriteBackWarning);
        }
        return sayWriteBack(
          asked,
          l10n,
          parts: tagsOwedOfAll(now, albumPartsInFiles(changed.keys)),
          failures: failures,
          titleOf: (_) => title,
          location: WaxRoute.metadata(now),
        );
      }

      // An mbid clear is the one entity edit that can re-key the album
      // onto a heuristic twin, which deletes this pid. The workbench
      // follows, exactly as for a merging rename, and whether or not
      // this pane is still up.
      if (result.mergedInto case final survivor?) {
        if (follow != null) {
          unawaited(
            follow
                .merged(
                  survivor,
                  said: (l10n) => l10n.musicAlbumRewriteMerged,
                  folded: result.folded,
                )
                .then((_) => owes(survivor)),
          );
        } else {
          asked.say(
            l10n.musicAlbumRewriteMerged,
            about: NotificationKind.library,
            location: WaxRoute.metadata(survivor),
          );
          owes(survivor);
        }
        return;
      }
      unawaited(follow?.folded(result.folded));
      // In a sheet, what is said last is all there is to read.
      if (owes(pid) || unheld && asked.overPage) return;
      if (asked.overPage && asked.stillThere) {
        note(l10n.musicAlbumEditorSaved, failed: false);
      } else {
        asked.messenger.answer(l10n.musicAlbumEditorSaved);
      }
    } on WaxDeckApiException catch (e) {
      _sent = const {};
      if (mounted) _reportDirty();
      // A locked field keeps the server's sentence, which names the
      // field, and gains the half the server cannot know: the switch on
      // this page that overrides it.
      sayEditRefused(
        asked,
        e.code == 'field-locked'
            ? '${e.message}. ${l10n.metadataFieldLockedHint}'
            : explainRefusal(l10n, e),
        e,
        location: WaxRoute.metadata(pid),
        inline: asked.left ? null : note,
        subject: subject,
        name: title == null ? null : l10n.bellNameOf(title, l10n.commonSave),
        // An ID cleared together with other fields.
        clashes: true,
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  /// The keying fields, which live on the member tracks: the rename verb
  /// moves them on every member in one transaction, so the release keeps
  /// its row unless the name is another release's, which merges the two
  /// and moves the page (the confirm says so before it writes).
  Widget _rewriteSection() {
    final l10n = context.l10n;
    // The count the button shows is the release's own, not the loaded
    // page's: the rename covers every member whether or not the list
    // scrolled that far.
    final members =
        ref.watch(albumDetailProvider(widget.pid)).value?.itemCount ?? 0;
    final owed =
        ref.watch(albumCurationProvider(widget.pid)).value?.namesOwed ?? 0;
    return EntityRenameSection(
      title: ref.watch(albumDetailProvider(widget.pid)).value?.title,
      entityType: 'album',
      pid: widget.pid,
      fields: albumRewriteFields,
      seed: ref.watch(_rewriteSeedProvider(widget.pid)),
      owedLabel: owed > 0 ? l10n.musicAlbumRewriteApply(owed) : null,
      onRetrySeed: () => ref.invalidate(_rewriteSeedProvider(widget.pid)),
      copy: RenameSectionCopy(
        title: l10n.musicAlbumRewriteTitle,
        help: l10n.musicAlbumRewriteHelp,
        applyLabel: l10n.musicAlbumRewriteApply(members),
        confirmTitle: l10n.musicAlbumRewriteConfirmTitle,
        confirmBody: l10n.musicAlbumRewriteConfirmBody,
        merged: (l10n) => l10n.musicAlbumRewriteMerged,
        renamed: l10n.musicAlbumRewriteRenamed,
      ),
      ids: RenameSectionIds(
        section: SemanticsIds.albumRewrite,
        field: SemanticsIds.albumRewriteField,
        writeBack: SemanticsIds.albumRewriteWriteBack,
        apply: SemanticsIds.albumRewriteApply,
        confirm: SemanticsIds.albumRewriteConfirm,
      ),
      busy: _busy,
      onBusyChanged: (busy) => setState(() => _busy = busy),
      canApply: members > 0,
      onDirtyChanged: (dirty) {
        setState(() => _rewriteUnsaved = dirty);
        _reportDirty();
      },
      follow: widget.follow,
    );
  }
}

/// What is being edited: the title, what the catalog knows about the
/// release, and the tracks a write-back would reach.
///
/// The tracks are the point rather than decoration. "Also rewrite the
/// matching tags in every track on this release" is a sentence about
/// files nobody can see from here, and the count is what makes it a
/// decision instead of a leap.
class _AlbumSummary extends ConsumerWidget {
  const _AlbumSummary({required this.pid, required this.album});

  static const _maxTracks = 6;

  final String pid;
  final AlbumDetail album;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final wax = context.waxL10n;
    final tracks = albumOrder(
      ref
              .watch(
                musicItemsProvider((
                  dimension: MusicDimension.albums,
                  segment: pid,
                  domain: BrowseDomain.wholeLibrary,
                  order: null,
                )),
              )
              .value
              ?.items ??
          const <ItemSummary>[],
    );
    final duration = album.totalDurationMs;
    return Semantics(
      container: true,
      explicitChildNodes: true,
      identifier: SemanticsIds.albumEditorTracks,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          MergeSemantics(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: <Widget>[
                Text(
                  album.title,
                  style: WaxType.titleEntity.copyWith(
                    color: colors.textPrimary,
                  ),
                ),
                const SizedBox(height: WaxSpace.s4),
                Text(
                  // Joined here rather than in one ICU string, the way the
                  // album header's own caption is: a release with no year and
                  // no stored running time should read as a track count, not
                  // as two empty separators.
                  <String>[
                    if (album.year != null) '${album.year}',
                    l10n.musicTrackCount(album.itemCount ?? tracks.length),
                    if (duration != null && duration > 0)
                      formatRunningTime(wax, Duration(milliseconds: duration)),
                  ].join(' · '),
                  style: WaxType.caption.copyWith(color: colors.textSecondary),
                ),
                // The mark under the cover the release actually resolves. The
                // grid below reports each slot's own; this is the one the
                // album shows, borrow note included.
                if (artSourceLabelWithBorrow(l10n, album.artSource)
                    case final source?) ...<Widget>[
                  const SizedBox(height: WaxSpace.s4),
                  Text(
                    source,
                    style: WaxType.caption.copyWith(color: colors.textTertiary),
                  ),
                ],
              ],
            ),
          ),
          if (tracks.isNotEmpty) ...<Widget>[
            const SizedBox(height: WaxSpace.s16),
            SectionHeader(title: l10n.musicAlbumEditorTracksTitle),
            for (final track in tracks.take(_maxTracks))
              Text(
                track.title,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: WaxType.caption.copyWith(color: colors.textSecondary),
              ),
            if (tracks.length > _maxTracks)
              Text(
                l10n.musicAlbumEditorTracksMore(tracks.length - _maxTracks),
                style: WaxType.caption.copyWith(color: colors.textTertiary),
              ),
          ],
        ],
      ),
    );
  }
}

/// The one number the album bug asked to edit that is not a field:
/// total tracks is the release's membership counted, nothing stores
/// it, so the row says the number and why there is no input. Editing
/// the tracks is what changes it.
class _DerivedTotalTracks extends ConsumerWidget {
  const _DerivedTotalTracks({required this.pid, required this.album});

  final String pid;
  final AlbumDetail album;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    // The same fallback the summary above uses: the detail's own count
    // where the server sent one, the loaded member list otherwise.
    final count =
        album.itemCount ??
        ref
            .watch(
              musicItemsProvider((
                dimension: MusicDimension.albums,
                segment: pid,
                domain: BrowseDomain.wholeLibrary,
                order: null,
              )),
            )
            .value
            ?.items
            .length ??
        0;
    return Semantics(
      container: true,
      explicitChildNodes: true,
      identifier: SemanticsIds.albumEditorTotalTracks,
      child: MergeSemantics(
        child: WaxSettingRow(
          title: l10n.musicAlbumEditorTotalTracks,
          control: Row(
            mainAxisSize: MainAxisSize.min,
            children: <Widget>[
              Text(
                '$count',
                style: WaxType.monoData.copyWith(
                  color: WaxColors.of(context).textPrimary,
                ),
              ),
              const SizedBox(width: WaxSpace.s8),
              CodecChip(l10n.metadataDerivedChip),
            ],
          ),
        ),
      ),
    );
  }
}

/// A titled run of fields. One wrapper, so the two groups sit at the
/// same rhythm as the artwork grid and the switches around them.
class _FieldSection extends StatelessWidget {
  const _FieldSection({
    required this.title,
    required this.children,
    this.semanticsId,
  });

  final String title;
  final List<Widget> children;
  final String? semanticsId;

  @override
  Widget build(BuildContext context) {
    final section = Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: title),
        for (final child in children) ...<Widget>[
          child,
          const SizedBox(height: WaxSpace.s12),
        ],
      ],
    );
    if (semanticsId == null) return section;
    return Semantics(
      container: true,
      explicitChildNodes: true,
      identifier: semanticsId,
      child: section,
    );
  }
}

class _FieldRow extends StatelessWidget {
  const _FieldRow({
    required this.label,
    required this.wire,
    required this.controller,
    required this.stored,
    required this.curated,
    required this.dirty,
    required this.onToggleLock,
    this.lockDetail,
    this.hint,
  });

  final String label;

  /// A format or example the empty field shows.
  final String? hint;

  /// The endpoint's own name for the field, which is also the handle
  /// its input carries and the key its curation row is filed under.
  final String wire;

  final TextEditingController controller;

  /// The value the pane opened on, which is what the chip attributes.
  final String stored;

  /// The field's curation row, where it has one.
  final EntityCuratedField? curated;

  final bool dirty;

  /// Null until the field's lock is read.
  final VoidCallback? onToggleLock;

  /// See [FieldLockButton.detail].
  final String? lockDetail;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final setBy = curatedSource(curated, stored);
    final source = fieldSourceName(
      l10n,
      source: setBy?.source,
      providerName: setBy?.providerName ?? setBy?.provider,
      hasValue: stored.isNotEmpty,
    );
    return WaxTextField(
      label: label,
      hint: hint,
      controller: controller,
      semanticsId: SemanticsIds.metadataField(wire),
      beside: Row(
        mainAxisSize: MainAxisSize.min,
        children: <Widget>[
          if (source != null)
            FieldSourceChip(source, field: label, dirty: dirty),
          FieldLockButton(
            field: wire,
            label: label,
            lock: curated?.lock,
            detail: lockDetail,
            onPressed: onToggleLock,
          ),
        ],
      ),
    );
  }
}
