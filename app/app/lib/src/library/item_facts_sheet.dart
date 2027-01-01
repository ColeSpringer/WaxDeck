import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../metadata/metadata_form.dart' show metadataChoiceLabel;
import '../music/entity_facts.dart';
import '../player/play_state_controller.dart';
import '../shell/async_box_face.dart';
import '../shell/semantics_ids.dart';
import 'item_delete.dart';

/// The most files one files delete may name, the request's own limit.
const _maxFilesPerDelete = 100;

/// Everything the catalog knows about one item, as a sheet.
///
/// The read surface for the facts no screen had room for: how often the
/// caller has played it and when, the tempo the editor could write but
/// nothing could show, and the file's own technical half. Both reads are
/// ones something else may already hold - the item detail an album
/// screen asks for its chip line, the play state a star row edits - so
/// this is often warm, and it draws its own loading and error states
/// because on any row but that one it is not.
///
/// The technical rows always draw here, unlike the album's codec chip:
/// the switch that hides those governs a caption on a screen about a
/// release, and a sheet somebody opened called Details is the place the
/// answer belongs whatever the caption does.
Future<void> showItemFactsSheet(
  BuildContext context, {
  required String pid,
  required MediaType mediaType,
}) => showWaxOptionSheet(
  context,
  scrolls: false,
  // Its own ref, as the item menu's sheet takes: the sheet outlives
  // the row that opened it, and a detail that arrives late redraws
  // through this rather than through a ref that may be gone.
  builder: (_) => ItemFactsSheet(pid: pid, mediaType: mediaType),
);

/// One label and its value, as the sheet draws them.
typedef _Fact = ({String key, String label, String value});

/// The sheet's body, public so a widget test can mount it without a
/// modal route.
class ItemFactsSheet extends ConsumerWidget {
  const ItemFactsSheet({required this.pid, required this.mediaType, super.key});

  final String pid;
  final MediaType mediaType;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final detail = ref.watch(itemDetailProvider(pid));
    // Absent rather than zero when the state has not settled or the
    // server could not be reached: a sheet opened offline says nothing
    // about plays, where "never" would be a wrong answer rather than a
    // missing one.
    final play = ref.watch(playStateControllerProvider(pid)).value;
    // Named for the item it was raised for, as the item menu's sheet
    // is: the rows are shared ids on every surface, so a sheet opened
    // from the wrong row is otherwise indistinguishable from the right
    // one to a test.
    return Semantics(
      container: true,
      explicitChildNodes: true,
      identifier: SemanticsIds.itemFactsSheet(pid),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s16),
            child: SectionHeader(title: l10n.libraryFactsTitle),
          ),
          // Only as tall as the rows need, and scrolling past that: a
          // fully tagged track has fourteen rows, which on a short
          // phone is taller than a sheet may be.
          Flexible(
            child: SingleChildScrollView(
              padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s16),
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: <Widget>[
                  // The listening record is the catalog's rather than
                  // the file's, so it draws beside a detail that is
                  // still arriving and beside one that never will.
                  _Rows(rows: _playFacts(l10n, play)),
                  switch (detail) {
                    AsyncData(:final value) => Column(
                      mainAxisSize: MainAxisSize.min,
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: <Widget>[
                        _Rows(rows: _fileFacts(l10n, value)),
                        // A plain item's one file is the rows above; an
                        // item holding copies says which files it has,
                        // and so does a book, whose parts are files.
                        if (value.copies > 0 ||
                            mediaType == MediaType.audiobook)
                          _ItemFiles(pid: pid, title: value.title),
                      ],
                    ),
                    AsyncValue(hasError: true) => Padding(
                      padding: const EdgeInsets.all(WaxSpace.s16),
                      child: AsyncFailureCard.from(
                        detail,
                        onRetry: () => ref.invalidate(itemDetailProvider(pid)),
                        semanticsId: SemanticsIds.itemFactsError,
                      ),
                    ),
                    _ => const Padding(
                      padding: EdgeInsets.all(WaxSpace.s16),
                      child: SkeletonShapes(shape: SkeletonShape.list),
                    ),
                  },
                ],
              ),
            ),
          ),
        ],
      ),
    );
  }

  /// What the caller has done with this item. Empty when the play state
  /// has not settled or could not be read.
  List<_Fact> _playFacts(AppLocalizations l10n, PlayState? play) => <_Fact>[
    if (play != null) ...<_Fact>[
      (
        key: 'plays',
        label: l10n.libraryFactsPlayCount,
        value: '${play.playCount}',
      ),
      (
        key: 'last-played',
        label: l10n.libraryFactsLastPlayed,
        value: _lastPlayed(l10n, play),
      ),
    ],
  ];

  /// What the file and its tags are, in the order a reader looks for
  /// them: what it sounds like, then when it is from, then what it is
  /// made of, then the identifiers nothing else shows.
  List<_Fact> _fileFacts(AppLocalizations l10n, ItemDetail detail) => <_Fact>[
    if (mediaType == MediaType.music && (detail.bpm ?? 0) > 0)
      (
        key: 'bpm',
        label: l10n.libraryFactsBpm,
        value: l10n.formatTempo(detail.bpm!),
      ),
    if (detail.durationMs > 0)
      (
        key: 'duration',
        label: l10n.libraryFactsDuration,
        value: formatTimecode(Duration(milliseconds: detail.durationMs)),
      ),
    if (detail.year != null)
      (key: 'year', label: l10n.libraryFactsYear, value: '${detail.year}'),
    if (detail.genres.isNotEmpty)
      (
        key: 'genres',
        label: l10n.libraryFactsGenres,
        value: detail.genres.join(', '),
      ),
    if (mediaType == MediaType.music && detail.advisory != null)
      (
        key: 'advisory',
        label: l10n.libraryFactsAdvisory,
        value: metadataChoiceLabel(l10n, detail.advisory!),
      ),
    if (mediaType == MediaType.music && detail.trackNumber != null)
      (
        key: 'track',
        label: l10n.libraryFactsTrack,
        value: _position(l10n, detail.trackNumber!, detail.trackTotal),
      ),
    if (mediaType == MediaType.music && detail.discNumber != null)
      (
        key: 'disc',
        label: l10n.libraryFactsDisc,
        value: _position(l10n, detail.discNumber!, detail.discTotal),
      ),
    if (mediaType == MediaType.audiobook && (detail.partTotal ?? 0) > 0)
      (
        key: 'parts',
        label: l10n.libraryFactsParts,
        value: '${detail.partTotal}',
      ),
    if ((detail.codec ?? '').isNotEmpty)
      (
        key: 'codec',
        label: l10n.libraryFactsCodec,
        value: detail.codec!.toUpperCase(),
      ),
    if ((detail.container ?? '').isNotEmpty)
      (
        key: 'container',
        label: l10n.libraryFactsContainer,
        value: detail.container!.toUpperCase(),
      ),
    if ((detail.sampleRate ?? 0) > 0)
      (
        key: 'sample-rate',
        label: l10n.libraryFactsSampleRate,
        value: l10n.formatSampleRate(detail.sampleRate!),
      ),
    if ((detail.bitrate ?? 0) > 0)
      (
        key: 'bitrate',
        label: l10n.libraryFactsBitrate,
        value: l10n.formatBitrate(detail.bitrate!),
      ),
    if (detail.addedAt != null)
      (
        key: 'added',
        label: l10n.libraryFactsAdded,
        value: l10n.formatDate(detail.addedAt!.toLocal()),
      ),
    if ((detail.mbid ?? '').isNotEmpty)
      (key: 'mbid', label: l10n.libraryFactsMbid, value: detail.mbid!),
    if ((detail.isrc ?? '').isNotEmpty)
      (key: 'isrc', label: l10n.libraryFactsIsrc, value: detail.isrc!),
  ];

  /// A number and, where the file states one, how many there are: "3 of
  /// 12", or "3" alone.
  String _position(AppLocalizations l10n, int number, int? total) =>
      total == null || total <= 0
      ? '$number'
      : l10n.libraryFactsNumberOf(number, total);

  /// When the last play was counted.
  ///
  /// Three readings, not two. A hand mark - the button that clears a
  /// backlog somebody heard elsewhere - raises the count without
  /// claiming a time, so a played item can carry no stamp: that is
  /// unknown, and "never" beside a count of one is a contradiction the
  /// reader would have to resolve.
  ///
  /// Relative, but the compact scale rather than the spaced one, which
  /// stops at days: a track last played two years ago is an ordinary
  /// row here, and "730 d ago" is arithmetic homework.
  String _lastPlayed(AppLocalizations l10n, PlayState play) {
    final at = play.lastPlayedAt;
    if (at != null) return l10n.relativeCompact(at);
    return play.playCount > 0
        ? l10n.libraryFactsLastPlayedUnknown
        : l10n.libraryFactsNeverPlayed;
  }
}

class _Rows extends StatelessWidget {
  const _Rows({required this.rows});

  final List<_Fact> rows;

  @override
  Widget build(BuildContext context) => Column(
    mainAxisSize: MainAxisSize.min,
    crossAxisAlignment: CrossAxisAlignment.stretch,
    children: <Widget>[
      for (final row in rows)
        MonoDetailRow(
          key: ValueKey(row.key),
          label: row.label,
          value: row.value,
          semanticsId: SemanticsIds.itemFactsRow(row.key),
        ),
    ],
  );
}

/// The files behind an item holding copies or parts: how many, then each
/// with what it is, and for a caller holding the right, a copy's delete,
/// a delete on each file of a book in parts and, where two or more files
/// are other encodings, one action deleting them together. A refusal
/// draws nothing: the list takes the download right, which the session
/// does not report, and the rows above already describe the item's own
/// file.
class _ItemFiles extends ConsumerWidget {
  const _ItemFiles({required this.pid, required this.title});

  final String pid;
  final String title;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final l10n = context.l10n;
    final canDelete = canDeleteItems(ref);
    final files = ref.watch(itemFilesProvider(pid));
    // A book in parts can hold a part twice, which only its files tell
    // apart, so each of its own files can be deleted. A single file is
    // the item's, which the item's delete removes.
    final ownFiles = [
      for (final file in files.value ?? const <ItemFile>[])
        if (!file.isCopy) file,
    ];
    final partsDeletable = ownFiles.length >= 2;
    // The files of another encoding, which one tap removes together.
    final encodings = [
      for (final file in files.value ?? const <ItemFile>[])
        if (file.role == 'alternate' && file.reason == 'other-encoding')
          file.filePid,
    ];
    return switch (files) {
      AsyncData(:final value) when value.isNotEmpty => Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: <Widget>[
          MonoDetailRow(
            label: l10n.libraryFactsFiles,
            value: l10n.libraryFilesCount(value.length),
            semanticsId: SemanticsIds.itemFactsRow('files'),
          ),
          if (canDelete && encodings.length >= 2)
            Align(
              alignment: AlignmentDirectional.centerStart,
              child: WaxButton(
                label: l10n.libraryFileDeleteOtherEncodings,
                kind: WaxButtonKind.destructive,
                icon: WaxIcons.delete,
                semanticsId: SemanticsIds.itemFilesDeleteOtherEncodings,
                onPressed: () => confirmDeleteItem(
                  context,
                  pid: pid,
                  title: title,
                  filePids: encodings.take(_maxFilesPerDelete).toList(),
                ),
              ),
            ),
          for (final file in value)
            _FileRow(
              key: ValueKey(file.filePid),
              pid: pid,
              title: title,
              file: file,
              canDelete: canDelete && (file.isCopy || partsDeletable),
            ),
        ],
      ),
      AsyncValue(:final error?)
          when error is! WaxDeckApiException || !error.isRefusal =>
        Padding(
          padding: const EdgeInsets.all(WaxSpace.s16),
          child: AsyncFailureCard.from(
            files,
            onRetry: () => ref.invalidate(itemFilesProvider(pid)),
          ),
        ),
      _ => const SizedBox.shrink(),
    };
  }
}

/// One file of an item: its name, what it is to the item, where it
/// stands in a book, how it is encoded, its size, and for a file the
/// caller may delete, the delete.
class _FileRow extends StatelessWidget {
  const _FileRow({
    super.key,
    required this.pid,
    required this.title,
    required this.file,
    required this.canDelete,
  });

  final String pid;
  final String title;
  final ItemFile file;
  final bool canDelete;

  String _role(AppLocalizations l10n) => switch (file.role) {
    'primary' => l10n.libraryFileRolePrimary,
    'part' => l10n.libraryFileRolePart,
    'alternate' when file.reason == 'other-encoding' =>
      l10n.libraryFileRoleOtherEncoding,
    'alternate' => l10n.libraryFileRoleCopy,
    final other => other,
  };

  /// The place in its book, when the file has one.
  String? _place(AppLocalizations l10n) {
    final part = file.part;
    if (part == null) return null;
    final disc = file.disc;
    return disc == null
        ? l10n.libraryFilePlace(part)
        : l10n.libraryFilePlaceOnDisc(disc, part);
  }

  /// How the file is encoded: the codec, then the bit depth and sample
  /// rate of a lossless file or the bit rate of a lossy one. Null when
  /// nothing is known.
  String? _encoding(AppLocalizations l10n) {
    final depth = file.bitDepth ?? 0;
    final rate = file.sampleRate ?? 0;
    final kbps = file.bitrate ?? 0;
    final parts = <String>[
      if ((file.codec ?? '').isNotEmpty) file.codec!.toUpperCase(),
      if (depth > 0) ...<String>[
        l10n.formatBitDepth(depth),
        if (rate > 0) l10n.formatSampleRate(rate),
      ] else if (kbps > 0)
        l10n.formatBitrate(kbps),
    ];
    return parts.isEmpty ? null : parts.join(', ');
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final colors = WaxColors.of(context);
    final size = file.sizeBytes;
    final place = _place(l10n);
    final encoding = _encoding(l10n);
    return Semantics(
      identifier: SemanticsIds.itemFileRow(file.filePid),
      container: true,
      explicitChildNodes: true,
      child: Padding(
        padding: const EdgeInsets.symmetric(vertical: WaxSpace.s4),
        child: Row(
          children: <Widget>[
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: <Widget>[
                  Text(
                    file.name,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: WaxType.monoData.copyWith(color: colors.textPrimary),
                  ),
                  Text(
                    _role(l10n),
                    style: WaxType.caption.copyWith(color: colors.textTertiary),
                  ),
                  if (place != null)
                    Text(
                      place,
                      style: WaxType.caption.copyWith(
                        color: colors.textTertiary,
                      ),
                    ),
                  if (encoding != null)
                    Text(
                      encoding,
                      style: WaxType.caption.copyWith(
                        color: colors.textTertiary,
                      ),
                    ),
                  if (size != null && size > 0)
                    Text(
                      l10n.formatBytes(size),
                      style: WaxType.caption.copyWith(
                        color: colors.textTertiary,
                      ),
                    ),
                ],
              ),
            ),
            if (canDelete)
              WaxIconButton(
                glyph: WaxIcons.delete,
                label: file.isCopy
                    ? l10n.libraryFileDeleteCopy
                    : l10n.libraryFileDeleteFile,
                semanticsId: SemanticsIds.itemFileDelete(file.filePid),
                onPressed: () => confirmDeleteItem(
                  context,
                  pid: pid,
                  title: title,
                  filePids: [file.filePid],
                ),
              ),
          ],
        ),
      ),
    );
  }
}
