import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/art_source_label.dart';
import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/sheet_note.dart';
import '../shell/shell_messages.dart';
import '../sync/catalog_writes.dart';
import 'edit_refused.dart';
import 'field_source_chip.dart';
import 'genre_change_field.dart';
import 'genre_edit.dart';
import 'leave_guard.dart';
import 'metadata_controller.dart';
import 'metadata_form.dart';
import 'rename_section.dart';
import 'tags_owed.dart';

/// What the bulk form opens on: the music field vocabulary and the
/// checked tracks' current metadata, read together so every row can say
/// whether the selection agrees on it.
typedef BulkSeed = ({KindFields kindFields, List<ItemMetadata> items});

/// Keyed by the joined pid list: a different selection is a different
/// set of common values, so it is a different seed.
final _bulkSeedProvider = FutureProvider.autoDispose.family<BulkSeed, String>((
  ref,
  key,
) async {
  final pids = key.isEmpty ? const <String>[] : key.split(' ');
  final repository = ref.watch(repositoryProvider);
  final fieldsFuture = repository.getMetadataFields();
  // The eager read must not be left unheard while the items are
  // awaited: a server failing both would surface the vocabulary read's
  // rejection as an uncaught async error before the await below ever
  // attaches - the same guard the editor controller carries.
  fieldsFuture.ignore();
  final items = await Future.wait(pids.map(repository.getItemMetadata));
  final fields = await fieldsFuture;
  final kind =
      fields.kinds.where((k) => k.kind == MediaType.music).firstOrNull ??
      const KindFields(kind: MediaType.music, fields: []);
  return (kindFields: kind, items: items);
}, retry: retryUnlessRefused);

/// What a bulk edit does when somebody locked a target field on a
/// track. A lock that came with a match's value gives way whatever this
/// says. The server's three answers, offered as one choice because
/// `skipLocked` and `force` are mutually exclusive on the wire.
enum BulkLockedPolicy { fail, skip, force }

const _genreField = 'genre';

/// A boolean field's three bulk states.
enum _BulkToggle { leave, on, off }

/// The bulk half of the release workbench: one form over the checked
/// tracks, writing through `bulkEditMetadata` in one batch. A field the
/// selection agrees on opens on that value; one it disagrees on opens
/// empty under a "Mixed" chip, and typing there sets it on every track.
/// Only the fields that were actually edited are sent. Genres are added and
/// taken off by name instead, so each track keeps its others.
class WorkbenchBulkPane extends ConsumerStatefulWidget {
  const WorkbenchBulkPane({
    super.key,
    required this.pids,
    required this.albumPid,
    required this.follow,
    this.onDirtyChanged,
  });

  /// The checked tracks, in list order.
  final List<String> pids;

  /// The release the workbench is open on, so a save that regrouped
  /// part of it can say where the edited tracks went.
  final String albumPid;

  /// Where the message's door to the album the edited tracks landed on
  /// takes the workbench, read as the edit is sent: the door may be taken
  /// once this pane, or the workbench, has gone. None where the workbench
  /// had gone already, and then the message has no door. The host owns the
  /// move because a pane in a sheet has a sheet to close.
  final EditFollow? Function() follow;

  /// Reports whether the form holds anything unsaved; the host asks
  /// before a selection change re-keys this pane and drops it.
  final ValueChanged<Unsaved>? onDirtyChanged;

  @override
  ConsumerState<WorkbenchBulkPane> createState() => _WorkbenchBulkPaneState();
}

class _WorkbenchBulkPaneState extends ConsumerState<WorkbenchBulkPane> {
  final _controllers = <String, TextEditingController>{};
  final _seeded = <String, String>{};

  /// Fields whose text has actually been typed in, tracked apart from
  /// the value compare: on a mixed field the seed is empty, so "typed
  /// and cleared back to empty" and "never touched" hold the same
  /// string - and only the first means "wipe this on every track".
  final _touched = <String>{};
  final _lastText = <String, String>{};

  /// A staged tri-state per toggle field; [_BulkToggle.leave] - the
  /// default - keeps each track as it is, which is the third state a
  /// switch cannot say.
  final _toggles = <String, _BulkToggle>{};

  /// The value staged per choice field; a field without one is left as is.
  final _choices = <String, String>{};

  /// The staged change of the tracks' genres.
  var _genres = const GenreChange();

  /// The genres of each track as the last save left them, held until the
  /// refetch it asks for lands: until then the seed is still the items
  /// [over] which it was sent, and drawing those resurrected the values a
  /// save had just retired.
  ({List<ItemMetadata> over, List<List<String>> genres})? _genresSaved;

  var _writeBack = false;
  var _policy = BulkLockedPolicy.fail;
  var _busy = false;
  List<WriteBackFailure> _writeBackFailures = const [];

  /// What the last save came to, said here while this pane is in a sheet,
  /// and why one was refused wherever it is.
  SheetLine? _note;

  /// The dirtiness last reported, so the callback fires on the edges.
  var _reportedDirty = Unsaved.nothing;

  /// The fields the last save was sent, unless it was refused.
  var _sent = const <String, String>{};

  String get _seedKey => widget.pids.join(' ');

  @override
  void dispose() {
    for (final controller in _controllers.values) {
      controller.dispose();
    }
    super.dispose();
  }

  /// The value the selection agrees on, or null where it is mixed.
  static String? _common(List<ItemMetadata> items, String field) {
    final values = {for (final m in items) m.fields[field] ?? ''};
    return values.length == 1 ? values.first : null;
  }

  static bool _isMixed(BulkSeed seed, String field) =>
      _common(seed.items, field) == null;

  Unsaved get _unsaved {
    final seed = ref.read(_bulkSeedProvider(_seedKey)).value;
    return Unsaved.of(
      seed == null ? const {} : {..._staged(seed), ..._genreEdit(seed).unsaved},
      _sent,
    );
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

  TextEditingController _controllerFor(String field, String seed) =>
      _controllers.putIfAbsent(field, () {
        _seeded[field] = seed;
        _lastText[field] = seed;
        final controller = TextEditingController(text: seed);
        controller.addListener(() {
          // Touched means the text changed, not that the caret moved:
          // a controller notifies for selection changes too, and a
          // click into a mixed field must not read as a wipe.
          if (controller.text != _lastText[field]) {
            _lastText[field] = controller.text;
            _touched.add(field);
          }
          setState(() {});
          _reportDirty();
        });
        return controller;
      });

  List<List<String>> _genresOf(BulkSeed seed) {
    final saved = _genresSaved;
    return saved != null && identical(saved.over, seed.items)
        ? saved.genres
        : [
            for (final item in seed.items)
              splitMetadataGenres(item.fields[_genreField] ?? ''),
          ];
  }

  GenreEdit _genreEdit(BulkSeed seed) => GenreEdit.ofTracks(
    _genresOf(seed),
    names: ref.read(genreNamesProvider),
    staged: _genres,
  );

  /// Every field edited but the genres, serialized for the wire. A field
  /// is staged when its value differs from its seed - or when it was
  /// touched over a mixed seed, where the empty seed makes "cleared" and
  /// "untouched" the same string and only touching distinguishes a
  /// deliberate wipe.
  Map<String, String> _staged(BulkSeed seed) {
    final staged = <String, String>{};
    for (final field in seed.kindFields.fields) {
      switch (metadataFieldType(field.name, seed.kindFields.kind)) {
        case MetadataFieldType.text || MetadataFieldType.count:
          final controller = _controllers[field.name];
          if (controller == null) break;
          final changed = controller.text != _seeded[field.name];
          final wiped =
              _touched.contains(field.name) && _isMixed(seed, field.name);
          if (changed || wiped) staged[field.name] = controller.text;
        case MetadataFieldType.toggle:
          switch (_toggles[field.name] ?? _BulkToggle.leave) {
            case _BulkToggle.leave:
              break;
            case _BulkToggle.on:
              staged[field.name] = 'true';
            case _BulkToggle.off:
              staged[field.name] = 'false';
          }
        case MetadataFieldType.choice:
          if (_choices[field.name] case final value?) {
            staged[field.name] = value;
          }
        // [_genres] has those.
        case MetadataFieldType.genres:
          break;
      }
    }
    return staged;
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    // A host can hold checks for tracks a regroup already moved away;
    // an empty effective selection is a state to say, not a fetch of
    // nothing to attempt.
    if (widget.pids.isEmpty) {
      return Center(
        child: EmptyState(
          glyph: WaxIcons.check,
          title: l10n.metadataWorkbenchSelectEmptyTitle,
          message: l10n.metadataWorkbenchSelectEmptyMessage,
        ),
      );
    }
    final seedAsync = ref.watch(_bulkSeedProvider(_seedKey));
    // Waited for: without it "Rap" and "Hip Hop" are two genres here, and one
    // to the server, which would change more tracks than this says.
    final tree = ref.watch(canonicalGenresProvider);
    ref.watch(genreNamesProvider);
    final seed = tree.hasValue ? seedAsync.value : null;
    final failed = <AsyncValue<Object?>>[
      seedAsync,
      tree,
    ].where((read) => read.hasError && !read.hasValue).firstOrNull;
    final staged = seed == null ? null : _staged(seed);
    final genres = seed == null ? null : _genreEdit(seed);
    final form = Semantics(
      container: true,
      explicitChildNodes: true,
      identifier: SemanticsIds.workbenchBulkPane,
      child: WaxFootedPane(
        body: switch ((seed, failed)) {
          (final seed?, _) => _form(seed, staged!, genres!),
          (_, final failed?) => Padding(
            padding: const EdgeInsets.all(WaxSpace.s16),
            child: AsyncFailureCard.from(
              failed,
              title: l10n.metadataLoadError,
              onRetry: () {
                if (tree.hasError) ref.invalidate(canonicalGenresProvider);
                if (seedAsync.hasError) {
                  ref.invalidate(_bulkSeedProvider(_seedKey));
                }
              },
            ),
          ),
          _ => const SkeletonShapes(shape: SkeletonShape.list),
        },
        foot: staged == null || genres == null
            ? null
            : MetadataSaveBar(
                count: staged.length + (genres.isEmpty ? 0 : 1),
                busy: _busy || widget.pids.length > metadataBulkEditCap,
                // The save is the pane's one write.
                saving: _busy,
                onSave: () => _save(staged, genres),
                saveSemanticsId: SemanticsIds.workbenchBulkSave,
                writeBackFailures: _writeBackFailures,
                onDismissFailures: () =>
                    setState(() => _writeBackFailures = const []),
                note: switch (_note) {
                  final note? => SheetNote(note.text, failed: note.failed),
                  null => null,
                },
              ),
      ),
    );
    return LeaveGuard(holds: () => _unsaved == Unsaved.typed, child: form);
  }

  Widget _form(BulkSeed seed, Map<String, String> staged, GenreEdit genres) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    return SingleChildScrollView(
      padding: const EdgeInsets.all(WaxSpace.s16),
      child: SectionColumn(
        children: <Widget>[
          Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              SectionHeader(title: l10n.metadataBulkTitle(widget.pids.length)),
              for (final field in seed.kindFields.fields) ...<Widget>[
                _fieldRow(seed, field.name, staged, genres),
                const SizedBox(height: WaxSpace.s12),
              ],
            ],
          ),
          const SizedBox(height: WaxSpace.s8),
          Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              WaxSettingRow(
                title: l10n.metadataWriteBackTitle,
                info: l10n.metadataWriteBackHelp,
                control: WaxSwitch(
                  label: l10n.metadataWriteBackTitle,
                  value: _writeBack,
                  semanticsId: SemanticsIds.metadataWriteback,
                  onChanged: _busy
                      ? null
                      : (v) => setState(() => _writeBack = v),
                ),
              ),
              WaxSettingRow(
                title: l10n.metadataBulkLockedPolicy,
                control: WaxChoice<BulkLockedPolicy>(
                  label: l10n.metadataBulkLockedPolicy,
                  value: _policy,
                  semanticsId: SemanticsIds.workbenchBulkLockedPolicy,
                  options: BulkLockedPolicy.values,
                  labelFor: (policy) => switch (policy) {
                    BulkLockedPolicy.fail => l10n.metadataBulkLockedFail,
                    BulkLockedPolicy.skip => l10n.metadataBulkLockedSkip,
                    BulkLockedPolicy.force => l10n.metadataBulkLockedForce,
                  },
                  onChanged: _busy ? null : (v) => setState(() => _policy = v),
                ),
              ),
              const SizedBox(height: WaxSpace.s8),
              // What the endpoint always does, said where the save is
              // decided: it locks what it writes, and one batch stops at a
              // thousand items.
              WaxProse(
                l10n.metadataBulkLockNote,
                style: WaxType.caption.copyWith(color: colors.textTertiary),
              ),
            ],
          ),
          const SizedBox(height: WaxSpace.s16),
        ],
      ),
    );
  }

  Widget _fieldRow(
    BulkSeed seed,
    String field,
    Map<String, String> staged,
    GenreEdit genres,
  ) {
    final l10n = context.l10n;
    final common = _common(seed.items, field);
    final mixed = common == null;
    final type = metadataFieldType(field, seed.kindFields.kind);
    final isGenres = type == MetadataFieldType.genres;
    // The counts on the genres' own chips say where those differ.
    final chip = mixed
        ? isGenres
              ? null
              : l10n.metadataBulkMixedChip
        : sharedFieldSourceName(l10n, seed.items, field);
    final marks = Padding(
      padding: const EdgeInsets.only(bottom: WaxSpace.s8),
      child: chip == null
          ? null
          : FieldSourceChip(
              chip,
              field: metadataFieldLabel(l10n, field),
              dirty: isGenres ? !genres.isEmpty : staged.containsKey(field),
            ),
    );
    final control = switch (type) {
      MetadataFieldType.text => WaxTextField(
        label: metadataFieldLabel(l10n, field),
        controller: _controllerFor(field, common ?? ''),
        semanticsId: SemanticsIds.workbenchBulkField(field),
      ),
      MetadataFieldType.count => WaxTextField(
        label: metadataFieldLabel(l10n, field),
        controller: _controllerFor(field, common ?? ''),
        digitsOnly: true,
        semanticsId: SemanticsIds.workbenchBulkField(field),
      ),
      // Three states, not two: a switch cannot say "leave each track
      // as it is", and a bulk form that cannot say it would flatten
      // the selection on every save.
      MetadataFieldType.toggle => MetadataFieldNamed(
        label: metadataFieldLabel(l10n, field),
        child: WaxChoice<_BulkToggle>(
          label: metadataFieldLabel(l10n, field),
          value: _toggles[field] ?? _BulkToggle.leave,
          semanticsId: SemanticsIds.workbenchBulkField(field),
          options: _BulkToggle.values,
          labelFor: (value) => switch (value) {
            _BulkToggle.leave => l10n.metadataBulkLeaveAsIs,
            _BulkToggle.on => l10n.metadataBulkOn,
            _BulkToggle.off => l10n.metadataBulkOff,
          },
          onChanged: _busy
              ? null
              : (v) {
                  setState(() => _toggles[field] = v);
                  _reportDirty();
                },
        ),
      ),
      MetadataFieldType.genres => _genreChips(genres),
      MetadataFieldType.choice => MetadataFieldNamed(
        label: metadataFieldLabel(l10n, field),
        child: WaxChoice<String?>(
          label: metadataFieldLabel(l10n, field),
          value: _choices[field],
          semanticsId: SemanticsIds.workbenchBulkField(field),
          options: [null, ...metadataChoiceOptions(field)],
          labelFor: (value) => value == null
              ? l10n.metadataBulkLeaveAsIs
              : metadataChoiceLabel(l10n, value),
          onChanged: _busy
              ? null
              : (v) {
                  setState(() {
                    if (v == null) {
                      _choices.remove(field);
                    } else {
                      _choices[field] = v;
                    }
                  });
                  _reportDirty();
                },
        ),
      ),
    };
    return Row(
      crossAxisAlignment: CrossAxisAlignment.end,
      children: <Widget>[
        Expanded(child: control),
        const SizedBox(width: WaxSpace.s8),
        marks,
      ],
    );
  }

  Widget _genreChips(GenreEdit genres) => MetadataFieldNamed(
    label: metadataFieldLabel(context.l10n, _genreField),
    child: GenreChangeField(
      edit: genres,
      semanticsId: SemanticsIds.workbenchBulkField(_genreField),
      onChanged: _busy
          ? null
          : (staged) {
              setState(() => _genres = staged);
              _reportDirty();
            },
    ),
  );

  Future<void> _save(Map<String, String> staged, GenreEdit genres) async {
    if (_busy || staged.isEmpty && genres.isEmpty) return;
    setState(() {
      _busy = true;
      _note = null;
      _sent = {...staged, ...genres.unsaved};
    });
    _reportDirty();
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final follow = widget.follow();
    // The answer outlives this pane when the visitor leaves meanwhile: said
    // and refreshed through what is read here.
    final container = ProviderScope.containerOf(context, listen: false);
    final writes = ref.read(catalogWritesProvider);
    final albumPid = widget.albumPid;
    final seedKey = _seedKey;
    final pids = widget.pids;
    final writeBack = _writeBack;
    final subject = 'bulk:$albumPid';
    final seed = ref.read(_bulkSeedProvider(seedKey)).value;
    final items = seed?.items ?? const <ItemMetadata>[];
    final album = _common(items, 'album') ?? '';
    final regenred = {
      if (seed != null)
        for (final (at, held) in _genresOf(seed).indexed)
          if (genres.alters(held)) items[at].pid,
    };
    try {
      final result = await ref
          .read(repositoryProvider)
          .bulkEditMetadata(
            itemPids: pids,
            fields: staged.isEmpty ? null : staged,
            genres: genres.isEmpty ? null : genres.change,
            writeBack: writeBack,
            skipLocked: _policy == BulkLockedPolicy.skip,
            force: _policy == BulkLockedPolicy.force,
          );
      if (mounted) {
        _markSaved(staged);
        _markGenresSaved(genres, skipped: result.skipped);
        _reportDirty();
        setState(() => _writeBackFailures = result.writeBackFailures);
      }
      asked.settled(ShellChannel.metadata, subject);
      // Both parts of the answer: what took the edit and what was skipped
      // for locks.
      final parts = <String>[
        l10n.metadataBulkEdited(result.edited.length),
        if (result.skipped.isNotEmpty)
          l10n.metadataBulkSkipped(result.skipped.length),
      ];
      final moved = switch (result.resultingAlbumPid) {
        final pid? when pid != albumPid => pid,
        _ => null,
      };
      final door = switch ((moved, follow)) {
        (final pid?, final follow?) => () => unawaited(
          follow.open(WaxRoute.metadata(pid)),
        ),
        _ => null,
      };
      final said = <String>[
        parts.join(', '),
        if (moved != null) l10n.metadataBulkRegrouped,
      ].join('\n');
      final offer = door != null ? l10n.metadataBulkOpenNewAlbum : null;
      if (asked.overPage && asked.stillThere) {
        setState(() => _note = (text: said, failed: false));
        // Read here, so no news to the bell. A door is an answer all the
        // same, which waits on the bar for the sheet to close.
        if (door != null) {
          asked.messenger.answer(said, actionLabel: offer, onAction: door);
        }
      } else {
        asked.say(
          said,
          about: NotificationKind.library,
          location: _editorOf(moved ?? albumPid),
          actionLabel: offer,
          onAction: door,
        );
      }
      final failures = result.writeBackFailures;
      if (failures.isNotEmpty || writeBack) {
        final edited = failures.isNotEmpty && result.edited.isEmpty
            ? pids
            : result.edited;
        sayTracksWriteBack(
          asked,
          l10n,
          tracks: edited,
          // The genre of those alone it changed: the file of another may owe
          // it still, from an edit before.
          fields: (pid) => [
            ...staged.keys,
            if (regenred.contains(pid)) _genreField,
          ],
          failures: failures,
          titles: {for (final item in items) item.pid: item.fields['title']},
          location: _editorOf(moved ?? albumPid),
        );
      }
      // The edited rows changed under every read that holds them, and
      // under this form's own seed.
      writes.landed();
      container.invalidate(_bulkSeedProvider(seedKey));
    } on WaxDeckApiException catch (e) {
      _sent = const {};
      if (mounted) _reportDirty();
      // A locked refusal gains the half the server cannot know: the
      // choice on this form that gets past it.
      sayEditRefused(
        asked,
        e.code == 'field-locked'
            ? '${e.message}. ${l10n.metadataBulkLockedHint}'
            : explainRefusal(l10n, e),
        e,
        location: _editorOf(albumPid),
        inline: asked.left
            ? null
            : (refusal) =>
                  setState(() => _note = (text: refusal, failed: true)),
        subject: subject,
        name: album.isEmpty ? null : l10n.bellNameOf(album, l10n.commonSave),
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  /// The editor a message leads back to, where the rows are one album's.
  static String? _editorOf(String? albumPid) =>
      albumPid == null ? null : WaxRoute.metadata(albumPid);

  /// Re-seeds what was sent, the same discipline every editor here
  /// keeps: the refetched store now echoes these values, and a field
  /// still reading dirty after its save would offer the write for ever.
  void _markSaved(Map<String, String> staged) {
    for (final entry in staged.entries) {
      switch (metadataFieldType(entry.key, MediaType.music)) {
        case MetadataFieldType.text || MetadataFieldType.count:
          _seeded[entry.key] = entry.value;
          // Written, so touching stops meaning "wipe": the value now
          // agrees with what every selected track stores.
          _touched.remove(entry.key);
        case MetadataFieldType.toggle:
          // Sent, so "leave as is" now leaves the sent value.
          _toggles.remove(entry.key);
        case MetadataFieldType.choice:
          _choices.remove(entry.key);
        case MetadataFieldType.genres:
          break;
      }
    }
  }

  /// [saved] is on every track but those [skipped] for a lock.
  void _markGenresSaved(GenreEdit saved, {required List<String> skipped}) {
    final seed = ref.read(_bulkSeedProvider(_seedKey)).value;
    if (seed == null || saved.isEmpty) return;
    _genresSaved = (
      over: seed.items,
      genres: [
        for (final (at, genres) in _genresOf(seed).indexed)
          skipped.contains(seed.items[at].pid) ? genres : saved.savedOn(genres),
      ],
    );
    _genres = const GenreChange();
  }
}
