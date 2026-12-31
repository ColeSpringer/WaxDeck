import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../music/music_controllers.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/sheet_note.dart';
import '../shell/shell_messages.dart';
import '../sync/catalog_writes.dart';
import 'edit_refused.dart';
import 'genre_change_field.dart';
import 'genre_edit.dart';
import 'leave_guard.dart';
import 'metadata_controller.dart';
import 'tags_owed.dart';

/// The genres of an album's tracks, added to and taken off by name with a
/// save of their own: they go to the tracks, through another endpoint than
/// the album's fields.
class AlbumGenresSection extends ConsumerStatefulWidget {
  const AlbumGenresSection({
    super.key,
    required this.album,
    required this.busy,
    required this.onBusyChanged,
    required this.onDirtyChanged,
  });

  final AlbumDetail album;

  /// The host's busy flag, shared with its other forms.
  final bool busy;
  final ValueChanged<bool> onBusyChanged;

  final ValueChanged<Unsaved> onDirtyChanged;

  @override
  ConsumerState<AlbumGenresSection> createState() => _AlbumGenresSectionState();
}

class _AlbumGenresSectionState extends ConsumerState<AlbumGenresSection> {
  var _staged = const GenreChange();
  var _writeBack = false;
  var _reportedDirty = Unsaved.nothing;

  /// The change the last save was sent, unless it was refused.
  var _sent = const <String, String>{};

  /// What the last save left on the tracks, drawn until the album is read
  /// again: [over] is the read it was made on, still there until then.
  ({AlbumDetail over, List<GenreCount> held})? _saved;

  /// What the last save came to, said here while this is in a sheet, and why
  /// one was refused wherever it is.
  SheetLine? _note;

  GenreEdit get _edit {
    final album = widget.album;
    final saved = _saved;
    return GenreEdit(
      names: ref.read(genreNamesProvider),
      held: saved != null && identical(saved.over, album)
          ? saved.held
          : [
              for (final genre in album.genres)
                (name: genre.name, tracks: genre.trackCount),
            ],
      total: album.trackCount,
      staged: _staged,
    );
  }

  /// A read can make what is staged moot, or due again.
  @override
  void didUpdateWidget(AlbumGenresSection old) {
    super.didUpdateWidget(old);
    if (identical(old.album, widget.album)) return;
    // The host rebuilds for it, and is building now.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) _reportDirty();
    });
  }

  void _reportDirty() {
    final dirty = Unsaved.of(_edit.unsaved, _sent);
    if (dirty != _reportedDirty) {
      _reportedDirty = dirty;
      widget.onDirtyChanged(dirty);
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    ref.watch(genreNamesProvider);
    final edit = _edit;
    return Semantics(
      container: true,
      explicitChildNodes: true,
      identifier: SemanticsIds.albumGenres,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          SectionHeader(title: l10n.musicAlbumGenresTitle),
          WaxProse(
            l10n.musicAlbumGenresHelp,
            style: WaxType.bodySmall.copyWith(
              color: WaxColors.of(context).textSecondary,
            ),
          ),
          const SizedBox(height: WaxSpace.s12),
          GenreChangeField(
            edit: edit,
            onChanged: widget.busy
                ? null
                : (staged) {
                    setState(() => _staged = staged);
                    _reportDirty();
                  },
          ),
          const SizedBox(height: WaxSpace.s12),
          WaxSettingRow(
            title: l10n.metadataWriteBackTitle,
            info: l10n.musicAlbumGenresWriteBackHelp,
            control: WaxSwitch(
              label: l10n.metadataWriteBackTitle,
              value: _writeBack,
              semanticsId: SemanticsIds.albumGenresWriteBack,
              onChanged: (v) => setState(() => _writeBack = v),
            ),
          ),
          const SizedBox(height: WaxSpace.s8),
          if (_note case final note?) ...<Widget>[
            SheetNote(note.text, failed: note.failed),
            const SizedBox(height: WaxSpace.s8),
          ],
          WaxButton(
            label: l10n.musicAlbumGenresApply,
            icon: WaxIcons.check,
            kind: WaxButtonKind.tonal,
            semanticsId: SemanticsIds.albumGenresApply,
            onPressed: edit.isEmpty || widget.busy ? null : () => _apply(edit),
          ),
        ],
      ),
    );
  }

  Future<void> _apply(GenreEdit edit) async {
    if (widget.busy) return;
    widget.onBusyChanged(true);
    setState(() {
      _note = null;
      _sent = edit.unsaved;
    });
    _reportDirty();
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    final writes = ref.read(catalogWritesProvider);
    final AlbumDetail(:pid, :title) = widget.album;
    final writeBack = _writeBack;
    final location = WaxRoute.metadata(pid);
    final subject = 'genres:$pid';
    final tracks = ref
        .read(
          musicItemsProvider((
            dimension: MusicDimension.albums,
            segment: pid,
            domain: BrowseDomain.wholeLibrary,
            order: null,
          )),
        )
        .value
        ?.items;
    void note(String text, {bool failed = true}) =>
        setState(() => _note = (text: text, failed: failed));
    try {
      final GenreChange(:add, :remove) = edit.change;
      // Force, as the rename: this locks the genre of the tracks it changes,
      // and the next one would be refused on that.
      final result = await ref
          .read(repositoryProvider)
          .editAlbumGenres(
            pid,
            add: add,
            remove: remove,
            writeBack: writeBack,
            force: true,
          );
      if (mounted) {
        setState(() {
          _saved = (over: widget.album, held: edit.saved);
          _staged = const GenreChange();
        });
        _reportDirty();
      }
      writes.landed();
      asked.settled(ShellChannel.metadata, subject);
      final failures = result.writeBackFailures;
      final edited = result.edited;
      final said = edited.isEmpty
          ? l10n.musicAlbumGenresUnchanged
          : l10n.musicAlbumGenresSaved(edited.length);
      if (asked.overPage && asked.stillThere) {
        note(
          <String>[
            said,
            if (failures.isNotEmpty) l10n.metadataWriteBackWarning,
          ].join('\n'),
          failed: failures.isNotEmpty,
        );
      } else if (edited.isEmpty) {
        asked.messenger.answer(said);
      } else {
        asked.say(said, about: NotificationKind.library, location: location);
      }
      if (writeBack || failures.isNotEmpty) {
        sayTracksWriteBack(
          asked,
          l10n,
          tracks: edited,
          fields: (_) => const ['genre'],
          failures: failures,
          titles: {
            for (final track in tracks ?? const []) track.pid: track.title,
          },
          location: location,
        );
      }
    } on WaxDeckApiException catch (e) {
      _sent = const {};
      if (mounted) _reportDirty();
      sayEditRefused(
        asked,
        explainRefusal(l10n, e),
        e,
        location: location,
        inline: asked.left ? null : note,
        subject: subject,
        name: l10n.bellNameOf(title, l10n.musicAlbumGenresTitle),
      );
    } finally {
      if (mounted) widget.onBusyChanged(false);
    }
  }
}
