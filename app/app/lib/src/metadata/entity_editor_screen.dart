import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/art_source_label.dart';
import '../artwork/artwork_providers.dart';
import '../l10n/l10n.dart';
import '../music/album_detail.dart';
import '../music/music_controllers.dart';
import '../providers.dart';
import '../settings/settings_registry.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/async_sliver_face.dart';
import '../shell/forbidden_page.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/sheet_note.dart';
import '../shell/shell_messages.dart';
import '../sync/catalog_writes.dart';
import 'artwork_manager.dart';
import 'edit_refused.dart';
import 'field_lock_button.dart';
import 'field_source_chip.dart';
import 'item_provenance.dart';
import 'leave_guard.dart';
import 'metadata_form.dart';
import 'rename_section.dart';
import 'strips_owed.dart';
import 'tags_owed.dart';

/// The two catalog entities editable at their own location beside the
/// release: an artist and a release group. One screen, because their
/// forms differ only in the field list and in what fans out to files on
/// request: an artist's sort and id, a release group's id alone.
enum EditableEntity {
  artist('artist', MusicDimension.artists),
  releaseGroup('release-group', MusicDimension.releaseGroups);

  const EditableEntity(this.wire, this.dimension);

  /// The entity type the edit endpoints take.
  final String wire;

  /// The browse dimension its items are read through: whether it still
  /// has any, and a release group's name, which nothing else reads.
  final MusicDimension dimension;

  List<String> get fields => switch (this) {
    artist => const ['sort', 'mbid'],
    releaseGroup => const ['sort', 'mbid', 'type'],
  };

  /// The keying fields the rename verb takes for this rung. They live
  /// on the member tracks rather than on the entity, which is why they
  /// are not in [fields]: moving them moves the entity's identity, and
  /// only the rename endpoint can do that without splitting it.
  List<String> get renameFields => switch (this) {
    artist => const ['name'],
    releaseGroup => const ['album', 'album_artist'],
  };
}

/// The release-group types the server accepts, plus the empty choice
/// that clears the override. Mirrored from the catalog's own list the
/// way the episode types are: the closed set is the contract.
const kReleaseGroupTypes = [
  '',
  'album',
  'ep',
  'single',
  'compilation',
  'audiobook',
];

/// What one entity holds and the rows of the fields somebody, a match or the
/// enrichment pass gave. A value with no row is the files'.
final entityCurationProvider = FutureProvider.autoDispose
    .family<EntityCuration, ({String type, String pid})>(
      (ref, key) =>
          ref.watch(repositoryProvider).getEntityCuration(key.type, key.pid),
      retry: retryUnlessRefused,
    );

extension on EntityCuration {
  EntityCuratedField? rowFor(String field) =>
      curated.where((row) => row.field == field).firstOrNull;

  /// What [field] holds. `sort` is answered by its row alone.
  String stored(String field) => values[field] ?? rowFor(field)?.value ?? '';
}

/// Whether any member lists under the entity, which tells one that is gone
/// from one whose card is only still being read. The listing pages at the
/// queue cap, so this asks for exactly one.
final _hasMemberProvider = FutureProvider.autoDispose
    .family<bool, ({EditableEntity entity, String pid})>((ref, key) async {
      final page = await ref
          .watch(repositoryProvider)
          .listItems(
            facet: key.entity.dimension.wireName,
            facetKey: musicFacetKey(key.entity.dimension, key.pid),
            limit: 1,
          );
      return page.items.isNotEmpty;
    }, retry: retryUnlessRefused);

/// The keying values a release group's rename inputs start from, read off
/// one member the way the album pane's rewrite section reads them: they are
/// item fields, and they agree across members by construction, being the
/// key the group is made on. An artist's is its card's own name instead,
/// never a member's `artist`, which is a credit and may name several people.
final _renameSeedProvider = FutureProvider.autoDispose
    .family<Map<String, String>, String>((ref, pid) async {
      const entity = EditableEntity.releaseGroup;
      final repo = ref.watch(repositoryProvider);
      final page = await repo.listItems(
        facet: entity.dimension.wireName,
        facetKey: musicFacetKey(entity.dimension, pid),
        limit: 1,
      );
      final first = page.items.firstOrNull;
      if (first == null) return const {};
      final metadata = await repo.getItemMetadata(first.pid);
      return {
        for (final field in entity.renameFields)
          field: metadata.fields[field] ?? '',
      };
    }, retry: retryUnlessRefused);

/// The artist and release-group editors, deep-linkable at
/// `/metadata/<ar-...>` and `/metadata/<rg-...>`. Administrators only,
/// like every entity edit: the values are shared by everyone who can
/// see the entity.
class EntityEditorScreen extends ConsumerStatefulWidget {
  const EntityEditorScreen({
    super.key,
    required this.entity,
    required this.pid,
  });

  final EditableEntity entity;
  final String pid;

  @override
  ConsumerState<EntityEditorScreen> createState() => _EntityEditorScreenState();
}

class _EntityEditorScreenState extends ConsumerState<EntityEditorScreen> {
  final _controllers = <String, TextEditingController>{};

  /// What each controller was last seeded with from the server; a
  /// controller still holding exactly this has not been typed in since,
  /// which is what makes it safe to adopt a fresh value into.
  final _seeded = <String, String>{};

  /// The type choice, staged apart from the text fields: a closed
  /// control has no controller. Null until touched; the empty string is
  /// the explicit "not set" choice, which clears the override.
  String? _typeStaged;

  /// What the choice was last seeded with from the server; null until
  /// the first curation read lands. The control draws staged over
  /// seeded - never the possibly-stale curation - so a save does
  /// not snap the picker back to the old value while the refetch is in
  /// flight.
  String? _typeSeeded;

  var _writeBack = false;
  var _lock = true;
  var _force = false;
  final _ownLocks = LocksOverTyped();
  var _busy = false;

  /// What the rename section holds unsaved.
  var _renameUnsaved = Unsaved.nothing;

  /// The fields the last save was sent, unless it was refused.
  var _sent = const <String, String>{};

  /// Why the last save was refused, said beside Save.
  SheetLine? _note;

  ({String type, String pid}) get _curationKey =>
      (type: widget.entity.wire, pid: widget.pid);

  @override
  void dispose() {
    for (final controller in _controllers.values) {
      controller.dispose();
    }
    super.dispose();
  }

  TextEditingController _controllerFor(String field, String initial) =>
      _controllers.putIfAbsent(field, () {
        _seeded[field] = initial;
        final controller = TextEditingController(text: initial);
        controller.addListener(() => setState(() {}));
        return controller;
      });

  /// Takes server-side changes into the fields nobody is editing, on
  /// the album pane's rule: a typed edit outranks a refetch.
  void _adoptStored(EntityCuration curation) {
    for (final field in widget.entity.fields) {
      if (field == 'type') {
        final stored = curation.stored(field);
        if (_typeStaged == null || _typeStaged == _typeSeeded) {
          _typeStaged = null;
        }
        _typeSeeded = stored;
        continue;
      }
      final controller = _controllers[field];
      if (controller == null) continue;
      final stored = curation.stored(field);
      if (controller.text == stored) {
        _seeded[field] = stored;
        continue;
      }
      if (controller.text != _seeded[field]) continue;
      _seeded[field] = stored;
      controller.text = stored;
    }
  }

  /// Only the fields that differ from what is stored: the endpoint
  /// takes a sparse map and locks what it is sent.
  Map<String, String> _changed(EntityCuration curation) {
    final changed = <String, String>{};
    for (final field in widget.entity.fields) {
      if (field == 'type') {
        final staged = _typeStaged;
        if (staged != null && staged != curation.stored(field)) {
          changed[field] = staged;
        }
        continue;
      }
      final controller = _controllers[field];
      if (controller == null) continue;
      if (controller.text != curation.stored(field)) {
        changed[field] = controller.text;
      }
    }
    return changed;
  }

  Unsaved get _unsaved {
    final curation = ref.read(entityCurationProvider(_curationKey)).value;
    return Unsaved.of(
      curation == null ? const {} : _changed(curation),
      _sent,
    ).and(_renameUnsaved);
  }

  Future<void> _save(Map<String, String> changed) async {
    if (_busy) return;
    setState(() {
      _busy = true;
      _note = null;
      _sent = changed;
    });
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    final follow = EditFollow.of(context, pid: widget.pid);
    final writes = ref.read(catalogWritesProvider);
    final title = ref.read(entityCardProvider(widget.pid)).value?.title;
    final owed = StripsOwed.of(
      context,
      entityType: widget.entity.wire,
      pid: widget.pid,
      title: title,
      writeBack: _writeBack,
      lock: _lock,
      edits: changed,
    );
    final curation = ref.read(entityCurationProvider(_curationKey)).value;
    final ownLocks = _ownLocks.passed(
      changed.keys,
      (field) => curation?.rowFor(field)?.lock,
    );
    final locks = _locks;
    final held = _lock ? const <String>[] : _ownLocks.among(changed.keys);
    final labels = {for (final field in held) field: _labelOf(l10n, field)};
    final writeBack = _writeBack;
    final pid = widget.pid;
    final subject = 'save:$pid';
    try {
      final result = await ref
          .read(repositoryProvider)
          .editEntity(
            widget.entity.wire,
            widget.pid,
            edits: changed,
            writeBack: _writeBack,
            lock: _lock,
            force: _force || ownLocks,
          );
      // The save may land while this screen is being left: its own state
      // is touched only while it is up, and the rest goes through what
      // was read before the await, so it is said where the visitor is.
      if (mounted) {
        // What was sent stops counting as typed-in, so the refetch below
        // may adopt the stored (possibly normalized) echo.
        for (final field in changed.keys) {
          if (field == 'type') {
            _typeSeeded = changed[field]!;
            _typeStaged = null;
          } else {
            _seeded[field] = changed[field]!;
          }
        }
      }
      _ownLocks.saved(changed.keys);
      // The editor's stored fields are among the reads this sweeps.
      writes.landed();
      asked.settled(ShellChannel.metadata, subject);
      if (result.mergedInto != null) {
        settleMerged(asked, pid);
      } else {
        for (final field in held) {
          await locks.set(field, labels[field]!, locked: true);
        }
      }
      // Keeps what the files of [now] still owe, and says whether they do.
      // What is owed on a cleared ID points at the files already.
      bool owes(String now) {
        if (owed.say(result)) return true;
        final failures = result.writeBackFailures;
        if (failures.isEmpty && !writeBack) return false;
        return sayWriteBack(
          asked,
          l10n,
          parts: tagsOwedOfAll(now, changed.keys),
          failures: failures,
          titleOf: (_) => title,
          location: WaxRoute.metadata(now),
        );
      }

      // An mbid clear is the one edit that can re-key the entity onto a
      // heuristic twin, which deletes this pid. Follow the survivor
      // rather than leaving the screen on a row that is gone, whether or
      // not the screen is still up.
      if (result.mergedInto case final survivor?) {
        unawaited(
          follow
              .merged(
                survivor,
                said: (l10n) => l10n.musicAlbumEditorSaved,
                folded: result.folded,
              )
              .then((_) => owes(survivor)),
        );
      } else {
        unawaited(follow.folded(result.folded));
        if (!owes(pid)) {
          asked.messenger.answer(l10n.musicAlbumEditorSaved);
        }
      }
    } on WaxDeckApiException catch (e) {
      _sent = const {};
      sayEditRefused(
        asked,
        e.code == 'field-locked'
            ? '${e.message}. ${l10n.metadataFieldLockedHint}'
            : explainRefusal(l10n, e),
        e,
        location: WaxRoute.metadata(pid),
        subject: subject,
        name: title == null ? null : l10n.bellNameOf(title, l10n.commonSave),
        // An ID cleared together with other fields.
        clashes: true,
        inline: asked.left
            ? null
            : (refusal) =>
                  setState(() => _note = (text: refusal, failed: true)),
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  /// The artist's name off their card. A card read again and failing keeps
  /// the name it had, or the form goes from under whoever types in it.
  static AsyncValue<Map<String, String>> _nameOf(
    AsyncValue<EntityCard?> card,
  ) => card.hasValue
      ? AsyncData({'name': card.value?.title ?? ''})
      : card.whenData((_) => const {});

  /// The rename section: the values that key the entity, which the
  /// edit endpoint above cannot take because they live on the members.
  Widget _renameSection() {
    final l10n = context.l10n;
    final artist = widget.entity == EditableEntity.artist;
    final seed = artist
        ? _nameOf(ref.watch(entityCardProvider(widget.pid)))
        : ref.watch(_renameSeedProvider(widget.pid));
    return EntityRenameSection(
      title: ref.watch(entityCardProvider(widget.pid)).value?.title,
      entityType: widget.entity.wire,
      pid: widget.pid,
      fields: widget.entity.renameFields,
      seed: seed,
      onRetrySeed: () => ref.invalidate(
        artist
            ? entityCardProvider(widget.pid)
            : _renameSeedProvider(widget.pid),
      ),
      copy: RenameSectionCopy(
        title: l10n.musicEntityRenameTitle,
        help: artist
            ? l10n.musicEntityRenameArtistHelp
            : l10n.musicEntityRenameGroupHelp,
        applyLabel: l10n.musicEntityRenameApply,
        confirmTitle: l10n.musicEntityRenameConfirmTitle,
        confirmBody: l10n.musicEntityRenameConfirmBody,
        merged: (l10n) => l10n.musicEntityRenameMerged,
        // The members leave out the credits, which is all a narrator has.
        renamed: artist
            ? (_) => l10n.musicEntityRenameArtistDone
            : l10n.musicEntityRenameDone,
      ),
      ids: RenameSectionIds(
        field: SemanticsIds.entityRenameField,
        writeBack: SemanticsIds.entityRenameWriteBack,
        apply: SemanticsIds.entityRenameApply,
        confirm: SemanticsIds.entityRenameConfirm,
      ),
      busy: _busy,
      onBusyChanged: (busy) => setState(() => _busy = busy),
      onDirtyChanged: (dirty) => setState(() => _renameUnsaved = dirty),
      follow: () => EditFollow.of(context, pid: widget.pid),
    );
  }

  String _labelOf(AppLocalizations l10n, String field) => switch (field) {
    'sort' => l10n.musicFieldSort,
    'mbid' =>
      widget.entity == EditableEntity.artist
          ? l10n.musicFieldArtistMbid
          : l10n.musicFieldReleaseGroupMbid,
    'type' => l10n.musicFieldReleaseGroupType,
    _ => field,
  };

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    // On the screen, not only on the doors that open it: the location
    // is shareable, and every save behind it is administrators-only.
    final access = ref.watch(adminAccessProvider);
    if (access == AdminAccess.resolving) {
      return SessionPendingPage(
        pageTitle: l10n.metadataTitle,
        fallback: WaxRoute.music,
      );
    }
    if (access == AdminAccess.refused) {
      return ForbiddenPage(
        pageTitle: l10n.metadataTitle,
        heading: widget.entity == EditableEntity.artist
            ? l10n.metadataArtistForbiddenTitle
            : l10n.metadataGroupForbiddenTitle,
        glyph: WaxIcons.edit,
        fallback: WaxRoute.music,
        semanticsId: SemanticsIds.metadataForbidden,
      );
    }
    final curation = ref.watch(entityCurationProvider(_curationKey));
    ref.listen(entityCurationProvider(_curationKey), (previous, next) {
      if (next.value case final read?) setState(() => _adoptStored(read));
    });
    // The entity's own card names it, as on its page. A card still being
    // read, or one that could not be, names the screen after the editor.
    final named = ref.watch(entityCardProvider(widget.pid));
    final listed = ref.watch(
      _hasMemberProvider((entity: widget.entity, pid: widget.pid)),
    );
    // With no member listed under it, whether the entity is there is its
    // card's to say, as on its page: one that answered nothing is gone
    // (deleted or merged away elsewhere), and one still being read is
    // waited for. A card read that failed says neither, and the form stays.
    final card = listed.hasValue && !listed.hasError && !listed.value!
        ? named
        : null;
    final unproven = card == null || card.hasError
        ? null
        : unprovenEntityFace(
            context,
            card,
            errorTitle: l10n.metadataLoadError,
            onRetry: () => ref.invalidate(entityCardProvider(widget.pid)),
          );
    final page = WaxScaffold(
      title: named.value?.title ?? l10n.metadataTitle,
      largeTitle: false,
      semanticsId: SemanticsIds.entityEditor,
      onBack: () => context.back(fallback: WaxRoute.music),
      backSemanticsId: SemanticsIds.navBack,
      // The pages' own face for it, which is a sliver, in place of the form.
      slivers: unproven == null ? null : <Widget>[unproven],
      body: unproven != null
          ? null
          : switch (curation) {
              // Value first, like the album pane: the form holds typing
              // nobody else has a copy of, and the failure of a refetch
              // still reaches the person through the save.
              AsyncValue(value: final read?) => SingleChildScrollView(
                padding: const EdgeInsets.all(WaxSpace.s16),
                child: _body(read),
              ),
              AsyncValue(hasError: true) => Padding(
                padding: const EdgeInsets.all(WaxSpace.s16),
                child: AsyncFailureCard.from(
                  curation,
                  title: l10n.metadataLoadError,
                  onRetry: () =>
                      ref.invalidate(entityCurationProvider(_curationKey)),
                ),
              ),
              _ => const SkeletonShapes(shape: SkeletonShape.list),
            },
    );
    // With the form gone there is nothing to lose.
    return LeaveGuard(
      holds: () => unproven == null && _unsaved == Unsaved.typed,
      child: page,
    );
  }

  /// The chip beside [field], or null where nobody can say.
  String? _sourceOf(
    AppLocalizations l10n,
    EntityCuration curation,
    String field,
  ) {
    final row = curation.rowFor(field);
    // A type nobody stated is the catalog's own, as is the sort name a lock
    // took: the row of one names the files whether they say it or not.
    if (field != 'mbid' && (row == null || row.source == 'tag')) return null;
    return fieldSourceName(
      l10n,
      source: row?.source,
      providerName: row?.providerName ?? row?.provider,
      hasValue: curation.stored(field).isNotEmpty,
    );
  }

  /// What stands beside [field]: where its value came from, and its lock.
  Widget _marks(EntityCuration curation, String field, {required bool dirty}) {
    final l10n = context.l10n;
    final label = _labelOf(l10n, field);
    final source = _sourceOf(l10n, curation, field);
    final lock = curation.rowFor(field)?.lock;
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: <Widget>[
        if (source != null) FieldSourceChip(source, field: label, dirty: dirty),
        FieldLockButton(
          field: field,
          label: label,
          lock: lock,
          detail:
              field == 'mbid' && widget.entity == EditableEntity.releaseGroup
              ? l10n.musicFieldIdLockDetail
              : null,
          onPressed: () => _toggleLock(field, label, locked: lock == null),
        ),
      ],
    );
  }

  EntityLocks get _locks => EntityLocks.of(
    context,
    ref,
    entityType: widget.entity.wire,
    pid: widget.pid,
    title: ref.read(entityCardProvider(widget.pid)).value?.title,
  );

  Future<void> _toggleLock(
    String field,
    String label, {
    required bool locked,
  }) async {
    if (_busy) return;
    final curation = ref.read(entityCurationProvider(_curationKey)).value;
    final typed = curation != null && _changed(curation).containsKey(field);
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

  Widget _body(EntityCuration curation) {
    final l10n = context.l10n;
    // Seeded at first sight of the curation, the way the text
    // controllers seed at creation, so the choice never has to read
    // the possibly-stale read to draw itself.
    _typeSeeded ??= curation.stored('type');
    final changed = _changed(curation);
    final artist = widget.entity == EditableEntity.artist;
    return ReadingColumn(
      child: SectionColumn(
        children: <Widget>[
          // The picture, for the one entity that has its own: a release
          // group draws its releases' art and manages nothing here.
          if (artist) ...<Widget>[
            ArtworkManager(
              pid: widget.pid,
              title: ref.watch(entityCardProvider(widget.pid)).value?.title,
              hasArtwork:
                  ref
                      .watch(itemArtRolesProvider(widget.pid))
                      .value
                      ?.artSource !=
                  null,
              entityType: widget.entity.wire,
              form: ArtworkForm.picture,
            ),
            const SizedBox(height: WaxSpace.s24),
          ],
          Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              SectionHeader(title: l10n.musicEntityEditorDetailsTitle),
              for (final field in widget.entity.fields) ...<Widget>[
                if (field == 'type')
                  Row(
                    crossAxisAlignment: CrossAxisAlignment.end,
                    children: <Widget>[
                      Expanded(
                        child: MetadataFieldNamed(
                          label: _labelOf(l10n, field),
                          child: WaxChoice<String>(
                            label: _labelOf(l10n, field),
                            // Staged over seeded, never the curation: after
                            // a save the seed already holds what was sent, so
                            // the picker keeps it while the refetch is in
                            // flight instead of snapping to the stale value.
                            value: _typeStaged ?? _typeSeeded ?? '',
                            semanticsId: SemanticsIds.metadataField(field),
                            options: kReleaseGroupTypes,
                            labelFor: (value) =>
                                releaseGroupTypeLabel(l10n, value),
                            onChanged: _busy
                                ? null
                                : (v) => setState(() => _typeStaged = v),
                          ),
                        ),
                      ),
                      const SizedBox(width: WaxSpace.s8),
                      _marks(
                        curation,
                        field,
                        dirty: changed.containsKey(field),
                      ),
                    ],
                  )
                else
                  WaxTextField(
                    label: _labelOf(l10n, field),
                    controller: _controllerFor(field, curation.stored(field)),
                    semanticsId: SemanticsIds.metadataField(field),
                    beside: _marks(
                      curation,
                      field,
                      dirty: changed.containsKey(field),
                    ),
                  ),
                const SizedBox(height: WaxSpace.s12),
              ],
              const SizedBox(height: WaxSpace.s12),
              // The item editor's own switches, down to the semantics
              // identifiers.
              WaxSettingRow(
                title: l10n.metadataWriteBackTitle,
                info: artist
                    ? l10n.musicFieldArtistWriteBackHelp
                    : l10n.musicFieldReleaseGroupWriteBackHelp,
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
          const SizedBox(height: WaxSpace.s24),
          _renameSection(),
          const SizedBox(height: WaxSpace.s32),
        ],
      ),
    );
  }
}
