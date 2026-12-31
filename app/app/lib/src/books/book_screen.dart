import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/art_source_label.dart';
import '../artwork/artwork_providers.dart';
import '../auth/auth_controller.dart';
import '../connect/remote_session.dart';
import '../downloads/download_state.dart';
import '../home/pin_action.dart';
import '../l10n/l10n.dart';
import '../library/item_delete.dart';
import '../library/item_kind.dart';
import '../library/item_play.dart';
import '../metadata/metadata_controller.dart';
import '../notifications/notifications_controller.dart';
import '../player/download_action.dart';
import '../player/item_star_rating_row.dart';
import '../player/now_playing_controller.dart';
import '../player/play_progress.dart';
import '../player/play_state_controller.dart';
import '../player/playback_session.dart';
import '../player/session_registry.dart';
import '../presenters/media_tiles.dart';
import '../podcasts/episode_screen.dart' show formatCueTimestamp;
import '../podcasts/show_notes.dart';
import '../podcasts/speed_slider.dart';
import '../providers.dart';
import '../queue/queue_recheck.dart';
import '../queue/queue_state.dart';
import '../search/search_chrome.dart';
import '../settings/client_prefs.dart';
import '../sharing/share_dialog.dart';
import '../shell/asked_from.dart';
import '../shell/async_sliver_face.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/server_health.dart';
import '../shell/sheet_note.dart';
import '../shell/shell_messages.dart';
import '../tools/tool_tasks_provider.dart';
import 'book_dimension.dart';
import 'book_summary.dart';
import 'books_controller.dart';
import 'series_merge.dart';

/// What the book's overflow can do.
enum _BookAction {
  pin,
  markFinished,
  startOver,
  share,
  editMetadata,
  merge,
  split,
  mergeSeries,
  treatAsMusic,
  delete,
}

/// One audiobook: its cover, who made it, where the listener is in it,
/// and its chapters.
class BookScreen extends ConsumerStatefulWidget {
  const BookScreen({required this.pid, super.key});

  final String pid;

  @override
  ConsumerState<BookScreen> createState() => _BookScreenState();
}

class _BookScreenState extends ConsumerState<BookScreen> {
  /// The merges and splits queued from this screen that have not ended,
  /// each with whether the task list has shown it yet.
  final _queued = <String, bool>{};
  ProviderSubscription<AsyncValue<ToolTasksState>>? _tasks;

  /// Reads the book again once a task queued from here ends, its parts
  /// and chapters being what the task changed, for as long as the screen
  /// is up (the subscription closes with it). A task that leaves the list
  /// unfinished (cleared, pruned, pushed past the first page) counts as
  /// ended: nothing else will say it did.
  void _watchTask(String taskId) {
    if (!mounted) return;
    _queued[taskId] = false;
    _tasks ??= ref.listenManual(toolTasksProvider, (_, next) {
      final listing = next.value;
      if (listing == null) return;
      final reread = <String>{};
      for (final id in _queued.keys.toList()) {
        final task = listing.tasks.where((t) => t.id == id).firstOrNull;
        // Parked is finished too: the task will not move again.
        if (task != null && !task.finished) {
          _queued[id] = true;
          continue;
        }
        // Not listed yet: the list was read before the task was queued.
        if (task == null && !_queued[id]!) continue;
        _queued.remove(id);
        reread
          ..add(widget.pid)
          ..addAll(task?.resultPids ?? const <String>[]);
      }
      for (final pid in reread) {
        ref.invalidate(bookDetailProvider(pid));
      }
      if (_queued.isEmpty) {
        _tasks?.close();
        _tasks = null;
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    final detail = ref.watch(bookDetailProvider(widget.pid));
    final book = detail.value;
    final l10n = context.l10n;

    return WaxScaffold(
      title: book?.title ?? l10n.bookFallbackTitle,
      largeTitle: false,
      // Back to where the visitor was, the hub when nothing is recorded.
      onBack: () => context.back(fallback: WaxRoute.books),
      backSemanticsId: SemanticsIds.navBack,
      actions: const <Widget>[SearchAction()],
      slivers: <Widget>[
        // The shared face rather than a switch on the state's type: a
        // read Riverpod is retrying is a loading state carrying its
        // error, which a type switch drew as a skeleton for as long as
        // the retries ran.
        AsyncSliverFace<BookDetail>(
          state: detail,
          skeletonFills: true,
          errorTitle: l10n.bookLoadError,
          onRetry: () => ref.invalidate(bookDetailProvider(widget.pid)),
          builder: (context, value) => SliverList.list(
            children: <Widget>[
              _Header(book: value, onToolQueued: _watchTask),
              _Description(book: value),
              _Chapters(book: value),
              _Edition(book: value),
              const SizedBox(height: WaxSpace.s32),
            ],
          ),
        ),
      ],
    );
  }
}

/// Starts [book] at [positionMs] on the book timeline. Playback lands
/// in the dock; the full player is the listener's own step.
///
/// A book queues as itself: its parts roll inside the session, so there
/// is nothing else in the queue for chapters to be.
void playBook(WidgetRef ref, BookDetail book, {required int positionMs}) {
  ref
      .read(nowPlayingProvider.notifier)
      .play(
        [bookItemSummary(book)],
        source: QueueSource(
          kind: QueueSourceKind.book,
          label: book.title,
          pid: book.pid,
        ),
        positionMs: positionMs,
      );
  // The server's row for the book as it is now, which the composed row
  // is not, for what a later lookup is compared with.
  unawaited(ref.read(queueRecheckProvider).redraw());
}

/// Cover, contributors, where the listener stands, and the verbs.
class _Header extends ConsumerWidget {
  const _Header({required this.book, required this.onToolQueued});

  final BookDetail book;
  final void Function(String taskId) onToolQueued;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final progress = _progressOf(ref, book.pid);
    final resume = ref.watch(bookResumeProvider(book.pid)).value;
    // The live session first, while this book is what is playing. Then
    // the resume endpoint, which is the cross-device answer and names
    // the chapter; then the batch play state the hub already holds.
    final live = liveBookPositionMs(ref, book.pid);
    final positionMs = live ?? resume?.positionMs ?? progress.positionMs;
    final started = positionMs > 0 && !progress.finished;
    // A finished book's checkpoint sits at its own end, and the button
    // says "Play". An explicit position overrides the session's own
    // finished guard, so this is where it is made.
    final playFromMs = progress.finished ? 0 : positionMs;
    final l10n = context.l10n;

    return EntityHeader(
      // The e2e driver reads the facts line through the header's own
      // words, so the line stays in the header's reading order.
      semanticsId: SemanticsIds.bookHeader,
      title: book.title,
      subtitle: book.subtitle,
      metadata: _facts(
        l10n,
        context.waxL10n,
        book,
        positionMs: positionMs,
        finished: progress.finished,
      ),
      shape: ArtworkShape.portrait,
      domain: WaxDomain.audiobooks,
      artwork: ref.watch(artworkStoreProvider).source(book.artUrl),
      artworkCaption: artSourceLabelWithBorrow(l10n, book.artSource),
      description: _people(l10n, book),
      links: <EntityHeaderLink>[
        ..._creditLinks(context),
        ?_seriesLink(context),
      ],
      actions: <WaxAction>[
        WaxAction(
          // The verb says where it will put you, and the chapter name is
          // the part that makes it a promise rather than a guess.
          label: started
              ? _resumeLabel(
                  l10n,
                  // The chapter the label promises follows the position
                  // the facts line shows: live, the stored name may be
                  // a chapter behind the session.
                  live == null
                      ? resume?.chapter?.title
                      : _chapterTitleAt(book, positionMs),
                )
              : l10n.bookPlay,
          glyph: WaxIcons.play,
          emphasis: WaxActionEmphasis.primary,
          semanticsId: SemanticsIds.bookResume,
          onPressed: () {
            if (resumeInPlace(ref, book.pid, finished: progress.finished)) {
              return;
            }
            playBook(ref, book, positionMs: playFromMs);
          },
        ),
        ?downloadWaxAction(
          l10n,
          ref.watch(downloadStateProvider(book.pid)),
          label: l10n.bookDownloadOffline,
          semanticsId: SemanticsIds.bookDownload,
          onStart: () => unawaited(
            ref
                .read(downloadStateProvider(book.pid).notifier)
                .start(artUrl: book.artUrl),
          ),
        ),
      ],
      trailing: <Widget>[
        _SettingsButton(book: book),
        ItemStarRatingRow(pid: book.pid, title: book.title),
      ],
      overflow: _BookOverflow(book: book, onToolQueued: onToolQueued),
    );
  }

  /// A link per author and per narrator, each to the books crediting
  /// them, each named alone so it says whom it opens. The narrators share
  /// one line, so a full cast does not push the page down a line a voice.
  /// Pushed, as the series line's pages are: their declared parents are
  /// their indexes, and back should return to this book.
  List<EntityHeaderLink> _creditLinks(BuildContext context) {
    final l10n = context.l10n;
    EntityHeaderLink link(
      BookDimension dimension,
      BookCredit credit,
      String label,
      String semanticsId, {
      bool continuesLine = false,
    }) => EntityHeaderLink(
      label: label,
      semanticsId: semanticsId,
      continuesLine: continuesLine,
      onPressed: () =>
          unawaited(context.push(WaxRoute.bookBucket(dimension, credit.pid))),
    );
    return <EntityHeaderLink>[
      for (final (i, credit) in book.authorCredits.indexed)
        link(
          BookDimension.authors,
          credit,
          i == 0
              ? l10n.bookByAuthors(credit.name)
              : l10n.bookWithAuthors(credit.name),
          SemanticsIds.bookAuthorLink(credit.pid),
        ),
      for (final (i, credit) in book.narratorCredits.indexed)
        link(
          BookDimension.narrators,
          credit,
          i == 0 ? l10n.bookReadBy(credit.name) : credit.name,
          SemanticsIds.bookNarratorLink(credit.pid),
          continuesLine: i > 0,
        ),
    ];
  }

  /// The series line, which navigates to the books that share it.
  EntityHeaderLink? _seriesLink(BuildContext context) {
    final series = book.series;
    if (series == null) return null;
    final sequence = book.seriesSequence;
    final seriesPid = book.seriesPid;
    final authorPid = book.authorPid;
    return EntityHeaderLink(
      label: sequence == null
          ? series
          : context.l10n.bookSeriesSequence(sequence, series),
      semanticsId: SemanticsIds.bookSeriesLink,
      // A series carried as a name with no entity behind it has no
      // screen; the author's page is where the rest of it is, and the hub,
      // this book's own parent, where there is no author either.
      onPressed: () => switch ((seriesPid, authorPid)) {
        (final String pid, _) => unawaited(
          context.push(WaxRoute.bookSeries(pid)),
        ),
        (null, final String pid) => unawaited(
          context.push(WaxRoute.bookBucket(BookDimension.authors, pid)),
        ),
        (null, null) => context.go(WaxRoute.books),
      },
    );
  }

  /// "12 hr 40 min · 38 percent · 7 hr 50 min left", or the plain length
  /// where nothing has been heard.
  static String _facts(
    AppLocalizations l10n,
    WaxLocalizations wax,
    BookDetail book, {
    required int positionMs,
    required bool finished,
  }) {
    final total = Duration(milliseconds: book.durationMs);
    final parts = <String>[wax.spellDuration(total)];
    if (finished) {
      parts.add(l10n.booksFinished);
    } else if (positionMs > 0 && book.durationMs > 0) {
      final percent = (positionMs / book.durationMs * 100).round().clamp(
        0,
        100,
      );
      parts.add(l10n.bookPercent(percent));
      final left = book.durationMs - positionMs;
      if (left > 0) {
        parts.add(
          l10n.booksTimeLeft(wax.spellDuration(Duration(milliseconds: left))),
        );
      }
    }
    if (book.parts.length > 1) {
      parts.add(l10n.bookPartsCount(book.parts.length));
    }
    return parts.join(' · ');
  }

  /// Authors and narrators the credit links do not name, as the
  /// header's own lines.
  static String? _people(AppLocalizations l10n, BookDetail book) {
    final lines = <String>[
      if (book.authors.isNotEmpty && book.authorCredits.isEmpty)
        l10n.bookByAuthors(book.authors.join(', ')),
      if (book.narrators.isNotEmpty && book.narratorCredits.isEmpty)
        l10n.bookReadBy(book.narrators.join(', ')),
    ];
    return lines.isEmpty ? null : lines.join('\n');
  }

  /// "Resume Chapter 12" where the resume point named its chapter, and
  /// plain "Resume" where it did not - a book with no chapter marks, or a
  /// screen whose resume read has not landed and is drawing the batch
  /// play state's position instead.
  static String _resumeLabel(AppLocalizations l10n, String? chapter) {
    return chapter == null ? l10n.bookResume : l10n.bookResumeChapter(chapter);
  }

  static String? _chapterTitleAt(BookDetail book, int positionMs) {
    final at = chapterIndexAt(book.chapters, positionMs);
    return at < 0 ? null : book.chapters[at].title;
  }
}

/// The per-book playback settings sheet's trigger.
class _SettingsButton extends ConsumerWidget {
  const _SettingsButton({required this.book});

  final BookDetail book;

  @override
  Widget build(BuildContext context, WidgetRef ref) => WaxIconButton(
    glyph: WaxIcons.speed,
    label: context.l10n.bookPlaybackSettings,
    semanticsId: SemanticsIds.bookSettingsOpen,
    onPressed: () => showWaxSheet<void>(
      context: context,
      isScrollControlled: true,
      builder: (_) => BookSettingsSheet(
        pid: book.pid,
        title: book.title,
        initial: book.settings ?? const BookSettings(),
      ),
    ),
  );
}

/// The blurb, sanitized server-side and rendered as blocks.
class _Description extends ConsumerWidget {
  const _Description({required this.book});

  final BookDetail book;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final html = book.descriptionHtml;
    if (html == null || html.isEmpty) return const SizedBox.shrink();
    final sizeClass = WaxSizeClass.of(context);
    return Padding(
      padding: EdgeInsets.fromLTRB(
        sizeClass.gutter.horizontal / 2,
        WaxSpace.s16,
        sizeClass.gutter.horizontal / 2,
        0,
      ),
      child: ReadingColumn(
        child: ShowNotesView(
          html: html,
          onOpenLink: ref.read(urlOpenerProvider).open,
        ),
      ),
    );
  }
}

/// The chapters, with the one holding the listener's place marked.
class _Chapters extends ConsumerWidget {
  const _Chapters({required this.book});

  final BookDetail book;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    if (book.chapters.isEmpty) return const SizedBox.shrink();
    final sizeClass = WaxSizeClass.of(context);
    final l10n = context.l10n;
    // Session-first, like the header: a tapped chapter selects itself.
    final resume = ref.watch(bookResumeProvider(book.pid)).value;
    final positionMs =
        liveBookPositionMs(ref, book.pid) ??
        resume?.positionMs ??
        _progressOf(ref, book.pid).positionMs;
    final current = chapterIndexAt(book.chapters, positionMs);
    return Padding(
      padding: EdgeInsets.symmetric(
        horizontal: sizeClass.gutter.horizontal / 2,
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: <Widget>[
          SizedBox(height: WaxLayout.of(context).sectionGap),
          SectionHeader(
            title: l10n.bookChaptersTitle,
            overline: l10n.bookChaptersOverline(book.chapters.length),
          ),
          for (var i = 0; i < book.chapters.length; i++)
            MediaListRow(
              data: chapterRowTile(
                book,
                i,
                l10n: l10n,
                semanticsId: SemanticsIds.chapter(book.chapters[i].index),
              ),
              // The timecode where a track number would be: it is what
              // orders the list, and a chapter has no number of its own
              // that a listener would recognise.
              leadingText: formatCueTimestamp(book.chapters[i].startMs),
              // Selected, not playing. `playing` means the engine is on
              // this item and draws the animated bars over the leading
              // slot - which would take the timecode away from the one
              // row whose position a listener most wants to see, and
              // claim playback for a chapter that may be nothing but a
              // saved place.
              selected: i == current,
              onTap: () =>
                  playBook(ref, book, positionMs: book.chapters[i].startMs),
            ),
        ],
      ),
    );
  }
}

/// The technical rows, behind an expander: the power-user channel the
/// first layer never pays for.
class _Edition extends StatelessWidget {
  const _Edition({required this.book});

  final BookDetail book;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final rows = <({String label, String value})>[
      if (book.publisher != null)
        (label: l10n.bookFieldPublisher, value: book.publisher!),
      if (book.edition != null)
        (label: l10n.bookFieldEdition, value: book.edition!),
      if (book.isbn != null) (label: l10n.bookFieldIsbn, value: book.isbn!),
      if (book.asin != null) (label: l10n.bookFieldAsin, value: book.asin!),
      if (book.abridged != null)
        (
          label: l10n.bookFieldAbridged,
          value: book.abridged! ? l10n.bookYes : l10n.bookNo,
        ),
      if (book.parts.length > 1)
        (label: l10n.bookFieldFiles, value: '${book.parts.length}'),
    ];
    if (rows.isEmpty) return const SizedBox.shrink();
    final sizeClass = WaxSizeClass.of(context);
    return Padding(
      padding: EdgeInsets.fromLTRB(
        sizeClass.gutter.horizontal / 2,
        WaxSpace.s16,
        sizeClass.gutter.horizontal / 2,
        0,
      ),
      child: WaxDisclosure(
        semanticsId: SemanticsIds.bookEdition,
        title: l10n.bookEditionTitle,
        children: <Widget>[
          for (final row in rows)
            MonoDetailRow(label: row.label, value: row.value),
        ],
      ),
    );
  }
}

/// Mark finished, start over, share, edit, and the admin file tools.
class _BookOverflow extends ConsumerWidget {
  const _BookOverflow({required this.book, required this.onToolQueued});

  final BookDetail book;

  /// Hears of each merge or split queued from here, by its task id.
  final void Function(String taskId) onToolQueued;

  bool get _canMerge => book.parts.length > 1;

  /// A split cuts at the marks inside the book, so one chapter is
  /// nothing to cut.
  bool get _canSplit => book.parts.length <= 1 && book.chapters.length >= 2;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final isAdmin =
        ref
            .watch(authControllerProvider)
            .value
            ?.user
            ?.roles
            .contains('admin') ??
        false;
    final l10n = context.l10n;
    // A merge and a split are the engine's work: not offered while the
    // server says its file tools are unavailable, whether it runs without
    // an engine or cannot reach the one it has.
    final fileTools = ref.watch(serverStreamingProvider)?.fileTools ?? true;
    return WaxMenuButton<_BookAction>(
      glyph: WaxIcons.more,
      label: l10n.bookMore,
      semanticsId: SemanticsIds.bookOverflow,
      items: <WaxMenuItem<_BookAction>>[
        pinMenuItem<_BookAction>(
          context,
          ref,
          book.pid,
          value: _BookAction.pin,
          semanticsId: SemanticsIds.bookPin,
        ),
        WaxMenuItem<_BookAction>(
          value: _BookAction.markFinished,
          label: l10n.bookMarkFinished,
          glyph: WaxIcons.check,
          semanticsId: SemanticsIds.bookMarkFinished,
        ),
        WaxMenuItem<_BookAction>(
          value: _BookAction.startOver,
          label: l10n.bookStartOver,
          glyph: WaxIcons.refresh,
          semanticsId: SemanticsIds.bookStartOver,
        ),
        WaxMenuItem<_BookAction>(
          value: _BookAction.share,
          label: l10n.bookShareLink,
          glyph: WaxIcons.share,
        ),
        // Whoever may edit the book, as the server gates it: the
        // uploader of a book that was music all along takes it back.
        if (ref.watch(mayCurateItemProvider(book.pid)).value ?? false)
          WaxMenuItem<_BookAction>(
            value: _BookAction.treatAsMusic,
            label: l10n.libraryKindToMusic,
            glyph: WaxIcons.music,
            semanticsId: SemanticsIds.itemMenuKindMusic,
          ),
        if (isAdmin) ...<WaxMenuItem<_BookAction>>[
          WaxMenuItem<_BookAction>(
            value: _BookAction.editMetadata,
            label: l10n.bookEditMetadata,
            glyph: WaxIcons.edit,
          ),
          if (fileTools && _canMerge)
            WaxMenuItem<_BookAction>(
              value: _BookAction.merge,
              label: l10n.bookMerge,
              glyph: WaxIcons.sort,
              semanticsId: SemanticsIds.bookMerge,
            ),
          if (fileTools && _canSplit)
            WaxMenuItem<_BookAction>(
              value: _BookAction.split,
              label: l10n.bookSplit,
              glyph: WaxIcons.sort,
              semanticsId: SemanticsIds.bookSplit,
            ),
          // A series is a name the books' tags carry rather than a
          // curated entity, so a split spelling never reaches the
          // duplicates dashboard. It is found by eye, here.
          if (book.seriesPid != null)
            WaxMenuItem<_BookAction>(
              value: _BookAction.mergeSeries,
              label: l10n.bookSeriesMerge,
              glyph: WaxIcons.detach,
              semanticsId: SemanticsIds.seriesMerge,
            ),
        ],
        if (canDeleteItems(ref))
          WaxMenuItem<_BookAction>(
            value: _BookAction.delete,
            label: l10n.libraryDeleteFilesMenu,
            glyph: WaxIcons.delete,
            semanticsId: SemanticsIds.itemMenuDelete,
          ),
      ],
      onSelected: (action) => _run(context, ref, action),
    );
  }

  void _run(BuildContext context, WidgetRef ref, _BookAction action) {
    final l10n = context.l10n;
    switch (action) {
      case _BookAction.pin:
        unawaited(togglePin(context, ref, book.pid, label: book.title));
      case _BookAction.markFinished:
        unawaited(
          _writePosition(
            context,
            ref,
            book.durationMs,
            l10n.bookMarkedFinished,
            subject: _finishSubject,
            finishes: true,
          ),
        );
      case _BookAction.startOver:
        unawaited(_startOver(context, ref));
      case _BookAction.share:
        unawaited(
          showShareLinkDialog(context, pid: book.pid, title: book.title),
        );
      case _BookAction.editMetadata:
        context.push(WaxRoute.metadata(book.pid));
      case _BookAction.merge:
        unawaited(_confirmTool(context, ref, merge: true));
      case _BookAction.split:
        unawaited(_confirmTool(context, ref, merge: false));
      case _BookAction.mergeSeries:
        unawaited(showSeriesMergeSheet(context, book: book));
      case _BookAction.treatAsMusic:
        unawaited(
          confirmSetKind(
            context,
            pids: [book.pid],
            titles: {book.pid: book.title},
            to: 'music',
          ),
        );
      case _BookAction.delete:
        unawaited(
          confirmDeleteItem(
            context,
            pid: book.pid,
            title: book.title,
            onDeleted: () {
              if (context.mounted) context.leave(fallback: WaxRoute.books);
            },
          ),
        );
    }
  }

  /// Asks before a merge or a split, with the choice to keep the
  /// originals, then queues it.
  Future<void> _confirmTool(
    BuildContext context,
    WidgetRef ref, {
    required bool merge,
  }) async {
    final repository = ref.read(repositoryProvider);
    final keep = await showDialog<bool>(
      context: context,
      builder: (_) => _BookToolDialog(
        merge: merge,
        count: merge ? book.parts.length : book.chapters.length,
      ),
    );
    if (keep == null || !context.mounted) return;
    final tool = merge ? 'merge' : 'split';
    await _runTool(
      context,
      ref,
      () => merge
          ? repository.mergeBook(book.pid, keepOriginals: keep)
          : repository.splitBook(book.pid, keepOriginals: keep),
      subject: '$tool:${book.pid}',
      what: merge ? context.l10n.bookMerge : context.l10n.bookSplit,
    );
  }

  /// Moves the session playing this book, here or on a speaker, whose next
  /// place would take a written 0 back; a book not playing gets the write.
  /// The Undo moves it back to where it stood.
  Future<void> _startOver(BuildContext context, WidgetRef ref) async {
    final l10n = context.l10n;
    final container = ProviderScope.containerOf(context, listen: false);
    final stood = _standing(container);
    if (stood == null) {
      return _writePosition(
        context,
        ref,
        0,
        l10n.bookBackToBeginning,
        subject: _startOverSubject,
      );
    }
    final asked = AskedFrom.of(context);
    if (!await _moveTo(
      container,
      asked,
      l10n,
      Duration.zero,
      subject: _startOverSubject,
    )) {
      return;
    }
    asked.messenger.answer(
      l10n.bookBackToBeginning,
      actionLabel: l10n.bookUndo,
      onAction: () => unawaited(_undoStartOver(container, asked, l10n, stood)),
      channel: ShellChannel.bookPosition,
      persist: true,
      subject: _startOverSubject,
    );
  }

  Future<void> _undoStartOver(
    ProviderContainer container,
    AskedFrom asked,
    AppLocalizations l10n,
    Duration stood,
  ) async {
    final from = asked.again();
    if (_standing(container) != null) {
      await _moveTo(container, from, l10n, stood, subject: _undoSubject);
      return;
    }
    try {
      await container
          .read(repositoryProvider)
          .putPlayState(book.pid, stood.inMilliseconds);
      from.settled(ShellChannel.bookPosition, _undoSubject);
      _refresh(container);
    } on WaxDeckApiException catch (e) {
      _refused(from, l10n, e, _undoSubject);
    }
  }

  String get _startOverSubject => 'start-over:${book.pid}';
  String get _finishSubject => 'finish:${book.pid}';
  String get _undoSubject => 'undo:${book.pid}';

  void _refused(
    AskedFrom from,
    AppLocalizations l10n,
    WaxDeckApiException e,
    String subject,
  ) => from.failed(
    explainError(l10n, e),
    about: NotificationKind.library,
    location: WaxRoute.book(book.pid),
    channel: ShellChannel.bookPosition,
    subject: subject,
    name: l10n.bellNameOf(
      book.title,
      subject == _startOverSubject
          ? l10n.bookStartOver
          : subject == _finishSubject
          ? l10n.bookMarkFinished
          : l10n.bookUndo,
    ),
  );

  /// The session here playing this book, or holding it paused.
  PlaybackSession? _playing(ProviderContainer container) {
    final session = container.read(currentSessionRegistryProvider).current;
    return session?.item.pid == book.pid ? session : null;
  }

  /// Where the session on this book stands, here or on the device this app
  /// controls; null where there is none. Somebody else's on a shared speaker
  /// writes their place, not this listener's.
  Duration? _standing(ProviderContainer container) {
    if (_playing(container) case final here?) return here.displayPosition;
    final remote = container.read(remoteSessionProvider);
    return remote != null &&
            remote.session.mine &&
            remote.currentEntry?.pid == book.pid
        ? container.read(remoteSessionProvider.notifier).position.value
        : null;
  }

  /// Answers whether the session [_standing] found got to [position], which
  /// is written as it lands. One here says for itself why it could not.
  Future<bool> _moveTo(
    ProviderContainer container,
    AskedFrom from,
    AppLocalizations l10n,
    Duration position, {
    required String subject,
  }) async {
    if (_playing(container) case final here?) {
      if (!await here.seek(position)) return false;
      await here.placeWritten;
    } else {
      try {
        await container.read(remoteSessionProvider.notifier).seek(position);
      } on WaxDeckApiException catch (e) {
        _refused(from, l10n, e, subject);
        return false;
      }
    }
    from.settled(ShellChannel.bookPosition, subject);
    _refresh(container);
    return true;
  }

  /// Both position verbs are one write, with the previous position in
  /// hand so the toast can undo it. One that [finishes] the book holds the
  /// places of the session playing it, which would take the mark back.
  ///
  /// Read before the write rather than from a held state: the resume
  /// point is the cross-device one, and the undo has to put back where
  /// the listener actually was, not where this screen last drew.
  Future<void> _writePosition(
    BuildContext context,
    WidgetRef ref,
    int positionMs,
    String message, {
    required String subject,
    bool finishes = false,
  }) async {
    final l10n = context.l10n;
    // The container rather than `ref`, and captured here rather than read
    // inside the toast: the undo outlives the row that offered it. A
    // `WidgetRef` is dead the moment its element is disposed, so a book
    // screen left behind while the toast is still up would take the undo
    // with it - the same lesson the mark-older dialog is built on.
    final container = ProviderScope.containerOf(context, listen: false);
    final asked = AskedFrom.of(context);
    final repository = container.read(repositoryProvider);
    try {
      final before = await repository.getPlayState(book.pid);
      Future<void> write() => repository.putPlayState(book.pid, positionMs);
      await (finishes
          ? container
                .read(currentSessionRegistryProvider)
                .marking(book.pid, write)
          : write());
      _refresh(container);
      asked.messenger.answer(
        message,
        actionLabel: l10n.bookUndo,
        onAction: () =>
            unawaited(_undo(container, repository, asked, l10n, before)),
        channel: ShellChannel.bookPosition,
        persist: true,
        subject: subject,
      );
    } on WaxDeckApiException catch (e) {
      _refused(asked, l10n, e, subject);
    }
  }

  /// Puts back everything the verb moved, not only the position.
  ///
  /// Writing the old position back is not enough on its own: marking
  /// finished writes a position at the book's end, which sets `played`
  /// and `finished`, and the completion rules are monotonic - they mark
  /// and never un-mark - so a mis-tap used to leave the book in the
  /// Finished shelf forever with the hub's unfinished filter hiding it.
  ///
  /// One request, position and flags together. As two writes there was
  /// a window between them where the book stood at its end with the
  /// mark still on, and an end-of-book checkpoint from another device
  /// landing in it was refused its finished mark - `played` still stood
  /// when the crossing was evaluated - while the flag clear then landed
  /// last: the book left at 100 percent, unfinished, nothing counted.
  /// The server serializes the write against that checkpoint, so the
  /// outcome is now whichever of the two arrived second, whole.
  ///
  /// The old two-request path survives as the fallback, for a server
  /// too old for `positionMs` (which keeps the stored position, and the
  /// returned state says so) and for a write that was refused and may
  /// have moved nothing. It is the old path whole - position, then
  /// flags again - and not just its position half, because a checkpoint
  /// re-derives completion from the position it writes: restoring a
  /// past-threshold position with nothing after it would re-mark
  /// exactly what the undo just cleared. The atomic write suppresses
  /// that derive; `putPlayState` cannot.
  ///
  /// Running it when the position had already landed costs two writes
  /// and changes nothing, which is why the check is allowed to be
  /// approximate: the state is re-read outside the server's own lock,
  /// so a checkpoint from the still-playing engine can make the
  /// position differ for reasons that are not an old server.
  Future<void> _undo(
    ProviderContainer container,
    WaxDeckRepository repository,
    AskedFrom asked,
    AppLocalizations l10n,
    PlayState before,
  ) async {
    // Asked for by the Undo, from whichever page that was tapped on.
    final from = asked.again();
    // Zero rather than null when the book was not played before: null
    // keeps the stored count, which would leave the play the mark added
    // counted. The catalog refuses a played row with a zero count, so a
    // book that was already played keeps its own.
    final count = before.played ? before.playCount : 0;
    var moved = false;
    PlayState? after;
    try {
      after = await repository.setPlayed(
        book.pid,
        played: before.played,
        finished: before.finished,
        playCount: count,
        positionMs: before.positionMs,
      );
      moved = true;
    } on WaxDeckApiException {
      // The pair below says what it could not put back either.
    }
    // The book playing writes its places again once the mark is off.
    void putBack() {
      from.settled(ShellChannel.bookPosition, _undoSubject);
      container.read(currentSessionRegistryProvider).takeBackMark(book.pid);
      _refresh(container);
    }

    if (after != null && after.positionMs == before.positionMs) {
      putBack();
      return;
    }
    WaxDeckApiException? refused;
    try {
      await repository.putPlayState(book.pid, before.positionMs);
      moved = true;
    } on WaxDeckApiException catch (e) {
      // The flags may well have gone back, which is the half that the
      // completion rules cannot undo on their own.
      refused = e;
    }
    try {
      await repository.setPlayed(
        book.pid,
        played: before.played,
        finished: before.finished,
        playCount: count,
      );
      moved = true;
    } on WaxDeckApiException catch (e) {
      // Same: the position above may well have landed.
      refused = e;
    }
    if (moved) putBack();
    if (refused case final refused?) {
      _refused(from, l10n, refused, _undoSubject);
    }
  }

  /// Everything that reads this book's position, after one is written.
  void _refresh(ProviderContainer container) {
    container.invalidate(bookResumeProvider(book.pid));
    container.invalidate(playStateControllerProvider(book.pid));
    container.invalidate(booksContinueProvider);
    // The hub's finished filter reads the batch, which is keyed by
    // whichever rows were on screen; dropping the family is cheaper than
    // working out which key held this pid.
    container.invalidate(playProgressProvider);
  }

  Future<void> _runTool(
    BuildContext context,
    WidgetRef ref,
    Future<ToolTask> Function() start, {
    required String subject,
    required String what,
  }) async {
    final router = GoRouter.of(context);
    final l10n = context.l10n;
    // The container, captured first: this runs unawaited from a menu, so
    // `ref` may be dead by the time the request lands.
    final container = ProviderScope.containerOf(context, listen: false);
    final asked = AskedFrom.of(context);
    try {
      final task = await start();
      container.invalidate(toolTasksProvider);
      onToolQueued(task.id);
      asked.messenger.answer(
        l10n.bookToolQueued,
        actionLabel: l10n.bookToolTasks,
        onAction: () => router.go(WaxRoute.tasks),
        actionSemanticsId: SemanticsIds.openTasks,
        channel: ShellChannel.bookTools,
        persist: true,
        subject: subject,
      );
    } on WaxDeckApiException catch (e) {
      // A refusal of what the book is carries its reason, which the table
      // words: the plain `conflict` sentence would invite a retry that can
      // never succeed. One refused for a task still at work, or parked
      // until it is cleared, leads to it.
      final running =
          e.code == 'conflict' &&
          const {'task-running', 'task-parked'}.contains(e.params?['reason']);
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.library,
        location: WaxRoute.book(book.pid),
        actionLabel: running ? l10n.bookToolTasks : null,
        onAction: running ? () => router.go(WaxRoute.tasks) : null,
        actionReads: running,
        actionSemanticsId: running ? SemanticsIds.openTasks : null,
        channel: ShellChannel.bookTools,
        subject: subject,
        name: l10n.bellNameOf(book.title, what),
      );
    }
  }
}

/// Asks before a merge or a split, with a switch that keeps the original
/// files; answers that choice, or null when cancelled.
class _BookToolDialog extends StatefulWidget {
  const _BookToolDialog({required this.merge, required this.count});

  final bool merge;

  /// The parts a merge joins, or the chapters a split cuts at.
  final int count;

  @override
  State<_BookToolDialog> createState() => _BookToolDialogState();
}

class _BookToolDialogState extends State<_BookToolDialog> {
  var _keep = false;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final merge = widget.merge;
    final keepLabel = merge ? l10n.bookMergeKeep : l10n.bookSplitKeep;
    final confirmId = merge
        ? SemanticsIds.bookMergeConfirm
        : SemanticsIds.bookSplitConfirm;
    // Scrolls rather than overflows on a short window.
    return AlertDialog(
      scrollable: true,
      title: Text(
        merge
            ? l10n.bookMergeTitle(widget.count)
            : l10n.bookSplitTitle(widget.count),
      ),
      content: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          WaxProse(merge ? l10n.bookMergeBody : l10n.bookSplitBody),
          const SizedBox(height: WaxSpace.s12),
          WaxSettingRow(
            title: keepLabel,
            control: WaxSwitch(
              label: keepLabel,
              value: _keep,
              semanticsId: merge
                  ? SemanticsIds.bookMergeKeep
                  : SemanticsIds.bookSplitKeep,
              onChanged: (v) => setState(() => _keep = v),
            ),
          ),
        ],
      ),
      actions: <Widget>[
        WaxButton(
          label: l10n.commonCancel,
          kind: WaxButtonKind.text,
          onPressed: () => Navigator.of(context).pop(),
        ),
        WaxButton(
          label: merge ? l10n.bookMergeAction : l10n.bookSplitAction,
          semanticsId: confirmId,
          onPressed: () => Navigator.of(context).pop(_keep),
        ),
      ],
    );
  }
}

/// This book's play state, from the batch read the hub already holds.
PlayProgress _progressOf(WidgetRef ref, String pid) {
  final key = playPidsKey(<String>[pid]);
  return PlayProgressView(
    ref.watch(playProgressProvider(key)).value ?? const {},
  )[pid];
}

/// The live session position while [pid] is the thing playing, null
/// otherwise.
///
/// Session-first because play lands in the dock: this screen is the
/// feedback a chapter tap gets, and the stored resume lags behind the
/// tap until a checkpoint writes it back. Read at build time, not
/// ticked - the header and the chapter list rebuild when playback
/// state changes, and the by-the-second clock stays the deck bar's.
int? liveBookPositionMs(WidgetRef ref, String pid) {
  final now = ref.watch(nowPlayingProvider);
  if (now.entry?.pid != pid) return null;
  return now.session?.displayPosition.inMilliseconds;
}

/// Which chapter holds [positionMs], or -1 before anything is heard.
int chapterIndexAt(List<ChapterMark> chapters, int positionMs) {
  if (positionMs <= 0) return -1;
  for (var i = chapters.length - 1; i >= 0; i--) {
    if (positionMs >= chapters[i].startMs) return i;
  }
  return -1;
}

/// Where the caller left off, with the chapter that position falls in.
final bookResumeProvider = FutureProvider.autoDispose
    .family<BookResume, String>(
      (ref, pid) => ref.watch(repositoryProvider).getBookResume(pid),
    );

/// Per-book playback settings editor. Save reads the stored settings and
/// PUTs them back with only what was changed here laid over them: the
/// endpoint replaces the object, and what the sheet read when it opened may
/// be older than a rate the player stored meanwhile, or another device's
/// change.
class BookSettingsSheet extends ConsumerStatefulWidget {
  const BookSettingsSheet({
    required this.pid,
    required this.title,
    required this.initial,
    super.key,
  });

  final String pid;
  final String title;
  final BookSettings initial;

  @override
  ConsumerState<BookSettingsSheet> createState() => _BookSettingsSheetState();
}

class _BookSettingsSheetState extends ConsumerState<BookSettingsSheet> {
  late double _speed;
  late bool _voiceBoost;
  late bool _trimSilence;

  /// What the fields stand on while nobody has changed them: what the
  /// screen had, then what is stored once it is read.
  late BookSettings _base = widget.initial;
  var _busy = false;

  /// A refused save, said in the sheet.
  String? _refusal;

  // A field with nothing stored is drawn as playback has it: at this
  // device's default.
  late final double _defaultSpeed = ref.read(bookSpeedProvider);
  late final bool _defaultBoost = ref.read(voiceBoostDefaultProvider);
  late final bool _defaultTrim = ref.read(trimSilenceDefaultProvider);

  @override
  void initState() {
    super.initState();
    _speed = _base.speed ?? _defaultSpeed;
    _voiceBoost = _base.voiceBoost ?? _defaultBoost;
    _trimSilence = _base.trimSilence ?? _defaultTrim;
    unawaited(_readStored(ref.read(repositoryProvider)));
  }

  /// [value] for a copy to take, or null while it is still [atOpen].
  static T Function()? _changed<T>(T value, T atOpen) =>
      value == atOpen ? null : () => value;

  /// The stored settings, read as the sheet opens: the screen's copy may be
  /// older than a rate the player stored since. A field still as it opened
  /// takes them; one already changed here keeps its change. Unread, the
  /// sheet stays on what the screen had.
  Future<void> _readStored(WaxDeckRepository repository) async {
    final BookSettings stored;
    try {
      stored =
          (await repository.getBook(widget.pid)).settings ??
          const BookSettings();
    } on WaxDeckApiException {
      return;
    }
    if (!mounted) return;
    final base = _base;
    final speed = _speed == (base.speed ?? _defaultSpeed);
    final boost = _voiceBoost == (base.voiceBoost ?? _defaultBoost);
    final trim = _trimSilence == (base.trimSilence ?? _defaultTrim);
    setState(() {
      _base = stored.copyWith(
        speed: speed ? null : () => base.speed,
        voiceBoost: boost ? null : () => base.voiceBoost,
        trimSilence: trim ? null : () => base.trimSilence,
      );
      if (speed) _speed = stored.speed ?? _defaultSpeed;
      if (boost) _voiceBoost = stored.voiceBoost ?? _defaultBoost;
      if (trim) _trimSilence = stored.trimSilence ?? _defaultTrim;
    });
  }

  Future<void> _save() async {
    if (_busy) return;
    setState(() {
      _busy = true;
      _refusal = null;
    });
    // Swiped away mid-save the sheet takes its `ref` with it; the
    // container outlives it.
    final container = ProviderScope.containerOf(context, listen: false);
    final asked = AskedFrom.of(context);
    final l10n = context.l10n;
    final pid = widget.pid;
    final opened = _base;
    final speed = _changed(_speed, opened.speed ?? _defaultSpeed);
    final boost = _changed(_voiceBoost, opened.voiceBoost ?? _defaultBoost);
    final trim = _changed(_trimSilence, opened.trimSilence ?? _defaultTrim);
    final repository = container.read(repositoryProvider);
    try {
      // A read that fails writes nothing, and is said as a failed save is.
      final stored =
          (await repository.getBook(pid)).settings ?? const BookSettings();
      await repository.putBookSettings(
        pid,
        stored.copyWith(speed: speed, voiceBoost: boost, trimSilence: trim),
      );
      asked.settled(ShellChannel.bookSettings, pid);
      // The player's own switch for it.
      if (boost != null) asked.settled(ShellChannel.spokenEffects, pid);
      container.invalidate(bookDetailProvider(pid));
      // Only while this sheet is still there: a save outlives a sheet
      // somebody swiped away, and popping then takes the book screen
      // underneath with it.
      asked.closeFinished();
    } on WaxDeckApiException catch (e) {
      asked.refused(
        explainError(l10n, e),
        about: NotificationKind.library,
        location: WaxRoute.book(pid),
        inline: (refusal) => setState(() => _refusal = refusal),
        channel: ShellChannel.bookSettings,
        subject: pid,
        name: widget.title,
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    return SingleChildScrollView(
      padding: EdgeInsets.only(
        left: WaxSpace.s16,
        right: WaxSpace.s16,
        top: WaxSpace.s16,
        bottom: WaxSpace.s16 + MediaQuery.of(context).viewInsets.bottom,
      ),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          Text(
            l10n.bookPlaybackSettings,
            style: WaxType.headline.copyWith(color: colors.textPrimary),
          ),
          const SizedBox(height: WaxSpace.s8),
          Text(
            // The same formatter every other rate readout goes through,
            // so the decimal separator is the locale's.
            l10n.bookSettingsSpeed(l10n.formatSpeed(_speed)),
            style: WaxType.monoData.copyWith(color: colors.textSecondary),
          ),
          SpeedSlider(
            speed: _speed,
            label: l10n.bookSettingsSpeedLabel,
            semanticsId: SemanticsIds.bookSettingsSpeed,
            onChanged: (v) => setState(() => _speed = v),
          ),
          WaxSettingRow(
            key: const Key('book-settings-boost'),
            title: l10n.bookVoiceBoost,
            control: WaxSwitch(
              value: _voiceBoost,
              label: l10n.bookVoiceBoost,
              onChanged: (v) => setState(() => _voiceBoost = v),
            ),
          ),
          WaxSettingRow(
            key: const Key('book-settings-trim'),
            title: l10n.bookTrimSilence,
            control: WaxSwitch(
              value: _trimSilence,
              label: l10n.bookTrimSilence,
              onChanged: (v) => setState(() => _trimSilence = v),
            ),
          ),
          const SizedBox(height: WaxSpace.s16),
          if (_refusal case final refusal?) ...<Widget>[
            SheetNote(refusal),
            const SizedBox(height: WaxSpace.s8),
          ],
          Align(
            alignment: Alignment.centerRight,
            child: WaxButton(
              label: l10n.commonSave,
              semanticsId: SemanticsIds.bookSettingsSave,
              busy: _busy,
              onPressed: _save,
            ),
          ),
        ],
      ),
    );
  }
}
