import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/navigation_history.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/sheet_note.dart';
import '../shell/shell_messages.dart';
import '../uploads/add_to_library.dart';

/// The ways off a saved-radio row into getting the song: hand it to
/// Add-from-URL, or hand its name to a pending review entry's own
/// identify search. Both surfaces existed before this menu; the menu is
/// the caller they were missing.
Future<void> showRadioSavedMenu(
  BuildContext context,
  WidgetRef ref,
  RadioSavedSong song,
) async {
  final colors = WaxColors.of(context);
  final l10n = context.l10n;
  final choice = await showWaxSheet<String>(
    context: context,
    backgroundColor: colors.surface2,
    builder: (sheetContext) => SafeArea(
      child: Padding(
        padding: const EdgeInsets.fromLTRB(
          WaxSpace.s16,
          0,
          WaxSpace.s16,
          WaxSpace.s24,
        ),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: <Widget>[
            SectionHeader(
              title: song.title ?? song.nowPlaying,
              overline: l10n.radioSavedHeardOn(song.stationName),
            ),
            WaxOptionRow(
              title: l10n.radioSavedAcquire,
              glyph: WaxIcons.downloads,
              semanticsId: SemanticsIds.radioSavedAcquire,
              onTap: () => Navigator.of(sheetContext).pop('acquire'),
            ),
            WaxOptionRow(
              title: l10n.radioSavedIdentify,
              // Not the magnifying glass the row's own button draws:
              // that one searches the library for a title, and this one
              // works out what the recording is.
              glyph: WaxIcons.fingerprint,
              semanticsId: SemanticsIds.radioSavedIdentify,
              onTap: () => Navigator.of(sheetContext).pop('identify'),
            ),
          ],
        ),
      ),
    ),
  );
  if (choice == null || !context.mounted) return;
  switch (choice) {
    case 'acquire':
      await acquireFromUrl(context, ref, initial: MediaType.music);
    case 'identify':
      await showWaxSheet<void>(
        context: context,
        backgroundColor: colors.surface2,
        isScrollControlled: true,
        builder: (_) => RadioSavedIdentifySheet(song: song),
      );
  }
}

/// Picks a pending one-track music entry from the review queue and
/// re-identifies it with the radio announcement's own read, which is
/// often cleaner than what a downloaded file's title parsed into. The
/// queue listing is already per-caller (administrators see everything,
/// everybody else their own uploads), so the sheet needs no gate.
class RadioSavedIdentifySheet extends ConsumerStatefulWidget {
  const RadioSavedIdentifySheet({required this.song, super.key});

  final RadioSavedSong song;

  @override
  ConsumerState<RadioSavedIdentifySheet> createState() =>
      _RadioSavedIdentifySheetState();
}

class _RadioSavedIdentifySheetState
    extends ConsumerState<RadioSavedIdentifySheet> {
  /// Null while the probe is out, then the pending one-track music
  /// entries: the shape a radio song can honestly name. An album-sized
  /// unit identified as one song would be a wrong answer offered
  /// confidently.
  List<ReviewEntry>? _entries;
  Object? _error;
  var _busy = false;

  /// A search the server refused, said in the sheet.
  String? _refusal;

  @override
  void initState() {
    super.initState();
    unawaited(_probe());
  }

  Future<void> _probe() async {
    try {
      final page = await ref
          .read(repositoryProvider)
          .listReviewQueue(status: 'pending', limit: 50);
      if (!mounted) return;
      setState(
        () => _entries = <ReviewEntry>[
          for (final entry in page.entries)
            if (entry.mediaType == MediaType.music && entry.trackCount == 1)
              entry,
        ],
      );
    } on WaxDeckApiException catch (e) {
      if (!mounted) return;
      setState(() => _error = e);
    }
  }

  Future<void> _identify(ReviewEntry entry) async {
    if (_busy) return;
    setState(() {
      _busy = true;
      _refusal = null;
    });
    // The sheet's own route, which closes itself only while it is there:
    // mounted is not that, on its way out.
    final route = ModalRoute.of(context);
    final router = GoRouter.of(context);
    // The list the sheet stands on, which the entry is gone to from only
    // while it is still on top.
    final from = pageOnTop(router);
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    final song = widget.song;
    // Apart from what the entry's own decisions name it by.
    final subject = 'identify:${entry.id}';
    try {
      // Both halves or neither, the list's own rule: half a parsed pair
      // would search for the word "null". The announced line is the
      // honest fallback - it is what the listener saved.
      if (song.artist == null || song.title == null) {
        await ref
            .read(repositoryProvider)
            .reidentifyReviewEntry(entry.id, title: song.nowPlaying);
      } else {
        await ref
            .read(repositoryProvider)
            .reidentifyReviewEntry(
              entry.id,
              artist: song.artist,
              title: song.title,
            );
      }
      asked.settled(ShellChannel.review, subject);
      // Onto the entry itself, where the candidates the search finds
      // land and the decision is made; the sheet closes on the way.
      if (await stillOnTop(router, (page) => page == from)) {
        router.go(WaxRoute.reviewEntry(entry.id));
      } else {
        closeFinished(route);
      }
    } on WaxDeckApiException catch (e) {
      asked.refused(
        explainError(l10n, e),
        about: NotificationKind.reviewQueue,
        location: WaxRoute.reviewEntry(entry.id),
        inline: (refusal) => setState(() => _refusal = refusal),
        channel: ShellChannel.review,
        subject: subject,
        name: l10n.radioSavedIdentifyTitle(song.title ?? song.nowPlaying),
      );
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final entries = _entries;
    final song = widget.song;
    return SafeArea(
      child: Padding(
        padding: const EdgeInsets.fromLTRB(
          WaxSpace.s16,
          0,
          WaxSpace.s16,
          WaxSpace.s24,
        ),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: <Widget>[
            SectionHeader(
              title: l10n.radioSavedIdentifyTitle(
                song.title ?? song.nowPlaying,
              ),
            ),
            if (_refusal case final refusal?) ...<Widget>[
              SheetNote(refusal),
              const SizedBox(height: WaxSpace.s8),
            ],
            if (_error != null)
              Padding(
                padding: const EdgeInsets.symmetric(vertical: WaxSpace.s8),
                child: Text(
                  l10n.radioSavedReviewError,
                  style: WaxType.bodySmall.copyWith(color: colors.error),
                ),
              )
            else if (entries == null)
              const Flexible(
                child: SkeletonShapes(shape: SkeletonShape.list, count: 3),
              )
            else if (entries.isEmpty)
              Padding(
                padding: const EdgeInsets.symmetric(vertical: WaxSpace.s8),
                child: Text(
                  l10n.radioSavedNoPending,
                  style: WaxType.bodySmall.copyWith(
                    color: colors.textSecondary,
                  ),
                ),
              )
            else
              Flexible(
                child: ListView.builder(
                  shrinkWrap: true,
                  itemCount: entries.length,
                  itemBuilder: (context, index) {
                    final entry = entries[index];
                    return WaxOptionRow(
                      title: entry.title ?? l10n.radioSavedUntitled,
                      subtitle: entry.artist,
                      glyph: WaxIcons.music,
                      semanticsId: SemanticsIds.radioSavedIdentifyEntry(
                        entry.id,
                      ),
                      onTap: _busy ? null : () => unawaited(_identify(entry)),
                    );
                  },
                ),
              ),
          ],
        ),
      ),
    );
  }
}
