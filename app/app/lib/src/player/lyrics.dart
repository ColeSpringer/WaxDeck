import 'dart:async';

import 'package:flutter/foundation.dart' show ValueListenable;
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../providers.dart';
import '../settings/settings_registry.dart';
import '../shell/async_box_face.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/side_panel.dart';
import 'now_playing_controller.dart';
import 'now_playing_view.dart';
import 'playback_session.dart';

/// One item's words, in the shape the design system draws them.
///
/// The mapping happens here rather than in the widget: [LyricsView]
/// resets a reader's scroll when it is handed different lines, which is
/// how a new track puts the highlight back at the top, and it tells by
/// comparing them. Mapped once per read, a parent rebuild hands it the
/// same list and that comparison is free; a read made again (a catalog
/// sweep) hands it an equal one, which leaves the reader where they are.
@immutable
class TrackLyrics {
  const TrackLyrics({required this.lines, this.text});

  /// Timed lines, ordered.
  final List<LyricLine> lines;

  /// The untimed block, when there are no [lines].
  final String? text;

  /// Whether these can follow the playhead.
  bool get isSynced => lines.isNotEmpty;
}

/// One item's words, or null when it has none.
///
/// Null is the ordinary answer, not a failure: most tracks in most
/// libraries have no lyrics stored, and the repository reports that as an
/// absence rather than as a 404 for every caller to translate. A stored
/// record with nothing in it answers null too - the contract promises at
/// least one of the two is non-empty, and a client that trusted that
/// would draw an empty column under a header instead of saying there is
/// nothing to show.
///
/// Auto-disposing per pid, like the waveform beside it: a listener holds
/// one track's words at a time, and a verse a kilobyte long per track
/// played this session is memory nobody asked to spend.
final lyricsProvider = FutureProvider.autoDispose.family<TrackLyrics?, String>((
  ref,
  pid,
) async {
  final lyrics = await ref.watch(repositoryProvider).getItemLyrics(pid);
  if (lyrics == null) return null;
  final lines = <LyricLine>[
    for (final line in lyrics.synced)
      LyricLine(
        at: Duration(milliseconds: line.timeMs),
        text: line.text,
      ),
  ];
  final text = lyrics.unsynced;
  if (lines.isEmpty && (text == null || text.trim().isEmpty)) return null;
  return TrackLyrics(lines: lines, text: text);
});

/// The words for what is playing, in whatever shape they arrived in.
///
/// A surface rather than a screen: the panel beside the content and the
/// sheet over a phone draw the same thing, because they are the same
/// answer at two widths.
class LyricsSurface extends ConsumerWidget {
  const LyricsSurface({
    required this.session,
    required this.item,
    required this.position,
    super.key,
  });

  final PlaybackSession session;
  final ItemSummary item;
  final ValueListenable<Duration> position;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final words = ref.watch(lyricsProvider(item.pid));
    // A switch rather than `when`: `when` answers loading for a read that
    // is retrying, which drew the skeleton over the failure for the whole
    // of Riverpod's backoff.
    return switch (words) {
      AsyncValue(hasError: true) => AsyncFailureCard.from(
        words,
        title: context.l10n.playerLyricsError,
        onRetry: () => ref.invalidate(lyricsProvider(item.pid)),
        semanticsId: SemanticsIds.lyricsSurface,
      ),
      AsyncValue(hasValue: true, value: null) => _Absent(pid: item.pid),
      AsyncValue(value: final lyrics?) => LyricsView(
        position: position,
        lines: lyrics.lines,
        text: lyrics.text,
        // Only timed lines can be aimed at. An untimed block is a page
        // of text, and a tap on a paragraph that jumped playback
        // somewhere would be a guess wearing a control's clothes.
        onSeek: lyrics.isSynced ? (at) => unawaited(session.seek(at)) : null,
        semanticsId: SemanticsIds.lyricsSurface,
        lineSemanticsId: SemanticsIds.lyricsLine,
        followSemanticsId: SemanticsIds.lyricsFollow,
      ),
      _ => const SkeletonShapes(shape: SkeletonShape.list, count: 4),
    };
  }
}

/// No words for this track.
///
/// A quiet state with a door for the person who can do something about
/// it, and nothing at all for everybody else: the metadata editor is
/// where lyrics are set, and offering it to an account the server would
/// refuse is an invitation to a locked room.
class _Absent extends ConsumerWidget {
  const _Absent({required this.pid});

  final String pid;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final admin = ref.watch(isAdminProvider);
    final l10n = context.l10n;
    return EmptyState(
      glyph: WaxIcons.lyrics,
      title: l10n.playerNoLyrics,
      actionLabel: admin ? l10n.playerAddLyrics : null,
      actionSemanticsId: admin ? SemanticsIds.lyricsAdd : null,
      onAction: admin ? () => _openEditor(context, ref, pid) : null,
      semanticsId: SemanticsIds.lyricsSurface,
    );
  }
}

/// Leaves for the editor, taking the sheet or the lyrics panel with it
/// where there is one.
///
/// A sheet left standing over a pushed screen is what back lands on, and
/// what it lands on is the words for a track the listener has left. Every
/// other sheet in the app pops before it pushes.
void _openEditor(BuildContext context, WidgetRef ref, String pid) {
  final router = GoRouter.of(context);
  // Only when this surface *is* the sheet. The same empty state is drawn
  // in the shell's panel, where the enclosing route is the page
  // underneath and popping it would take a screen the listener is still
  // on. A sheet is a `PopupRoute`; a page is not.
  if (ModalRoute.of(context) is PopupRoute) Navigator.of(context).pop();
  // The panel would otherwise stay open beside the editor, a third of
  // the screen for words the listener has just left. A queue panel is
  // not this surface's to close.
  ref.read(sidePanelProvider.notifier).closeIf(WaxPanel.lyrics);
  // Pushed, so back returns to what was underneath. The player is an
  // overlay beside the shell, and `pushInShell` leaves it first: a push
  // over it would stack a second shell beside the mounted one.
  unawaited(router.pushInShell<void>(WaxRoute.metadata(pid)));
}

/// The lyrics in the shell's right panel.
class LyricsPanel extends ConsumerWidget {
  const LyricsPanel({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    return WaxSidePanel(
      title: WaxPanel.lyrics.titleOf(context.l10n),
      semanticsId: SemanticsIds.panel,
      closeSemanticsId: SemanticsIds.panelClose,
      onClose: ref.read(sidePanelProvider.notifier).close,
      child: NowPlayingView(
        idle: (context) => EmptyState(
          glyph: WaxIcons.lyrics,
          title: context.l10n.playerNothingPlaying,
          semanticsId: SemanticsIds.lyricsSurface,
        ),
        builder: (context, session, item, position) =>
            LyricsSurface(session: session, item: item, position: position),
      ),
    );
  }
}

/// Whether there are words to follow: a track playing or on its way. The
/// deck bar's toggle and the lyrics command both ask this.
bool lyricsAvailable(NowPlaying now) =>
    now.kind == MediaType.music && (now.session != null || now.loading);

/// Opens the lyrics wherever this caller keeps them.
///
/// The panel beside the content where there is room for one and
/// something to put it beside, an overlay otherwise. [overShell]
/// is the second half of that condition and the player is why it exists:
/// `/now-playing` is a route pushed over the shell, so it covers the
/// panel slot, and a control that lit up while the panel opened behind
/// the surface holding it would do nothing anybody could see.
///
/// The sheet finds what is playing for itself rather than being handed
/// it. A queue that advances while the sheet is open keeps the same
/// player State, so a captured session is the previous track's: the
/// words on screen would be one item's and the highlight the next one's,
/// and a tap would seek a session that had already let go.
void openLyrics(BuildContext context, WidgetRef ref, {bool overShell = false}) {
  if (!overShell && WaxSizeClass.of(context).hasSidebar) {
    ref.read(sidePanelProvider.notifier).toggle(WaxPanel.lyrics);
    return;
  }
  unawaited(
    showWaxSheet<void>(
      context: context,
      isScrollControlled: true,
      // Nearly the whole window: a verse read four lines at a time is
      // a lyric sheet posted through a letterbox.
      constraints: BoxConstraints(
        maxHeight: MediaQuery.sizeOf(context).height * 0.85,
      ),
      builder: (_) => const _LyricsSheet(),
    ),
  );
}

class _LyricsSheet extends StatelessWidget {
  const _LyricsSheet();

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return SafeArea(
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: <Widget>[
          Padding(
            padding: const EdgeInsets.fromLTRB(
              WaxSpace.s16,
              WaxSpace.s12,
              WaxSpace.s8,
              WaxSpace.s8,
            ),
            child: Row(
              children: <Widget>[
                Expanded(
                  child: Text(
                    WaxPanel.lyrics.titleOf(context.l10n),
                    style: WaxType.headline.copyWith(color: colors.textPrimary),
                  ),
                ),
                WaxIconButton(
                  glyph: WaxIcons.close,
                  label: context.l10n.playerCloseLyrics,
                  size: 18,
                  onPressed: () => Navigator.of(context).pop(),
                  semanticsId: SemanticsIds.panelClose,
                ),
              ],
            ),
          ),
          Expanded(
            child: NowPlayingView(
              idle: (context) => EmptyState(
                glyph: WaxIcons.lyrics,
                title: context.l10n.playerNothingPlaying,
                semanticsId: SemanticsIds.lyricsSurface,
              ),
              builder: (context, session, item, position) => LyricsSurface(
                session: session,
                item: item,
                position: position,
              ),
            ),
          ),
        ],
      ),
    );
  }
}
