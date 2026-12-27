import 'dart:async';

import 'package:flutter/semantics.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/books/book_bucket_screen.dart';
import 'package:waxdeck/src/books/book_dimension.dart';
import 'package:waxdeck/src/books/book_screen.dart';
import 'package:waxdeck/src/books/books_controller.dart';
import 'package:waxdeck/src/books/books_screen.dart';
import 'package:waxdeck/src/books/series_screen.dart';
import 'package:waxdeck/src/connect/connect_providers.dart';
import 'package:waxdeck/src/connect/remote_session.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/player/playback_session.dart';
import 'package:waxdeck/src/queue/queue_controller.dart';
import 'package:waxdeck/src/queue/queue_state.dart';
import 'package:waxdeck/src/settings/client_prefs.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/tools/tasks_screen.dart';
import 'package:waxdeck/src/tools/tool_tasks_provider.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'entity_header_bar.dart';
import 'fakes.dart';
import 'left_page.dart';
import 'router_stack.dart';
import 'row_finders.dart';
import 'sheet_notes.dart';
import 'wax_finders.dart';

const bookPid = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK01';

Future<ProviderContainer> _mount(
  WidgetTester tester,
  FakeRepository repo, {
  FakeEngine? engine,
}) async {
  final container = appContainer(repo: repo, engine: engine);
  await mountApp(tester, const BookScreen(pid: bookPid), container: container);
  return container;
}

Future<ProviderContainer> _pump(
  WidgetTester tester,
  FakeRepository repo, {
  FakeEngine? engine,
}) => pumpApp(
  tester,
  const BookScreen(pid: bookPid),
  container: appContainer(repo: repo, engine: engine),
);

FakeRepository _repo() => FakeRepository()
  ..books[bookPid] = testBook(
    bookPid,
    durationMs: 3600000,
    chapters: const [
      ChapterMark(index: 0, title: 'An Unexpected Party', startMs: 0),
      ChapterMark(index: 1, title: 'Roast Mutton', startMs: 600000),
    ],
  );

/// Refuses the one write carrying flags and position together.
class _AtomicRefused extends FakeRepository {
  @override
  Future<PlayState> setPlayed(
    String pid, {
    required bool played,
    required bool finished,
    int? playCount,
    int? positionMs,
    DateTime? recordedAt,
  }) async {
    if (positionMs != null) {
      throw const WaxDeckApiException(
        statusCode: 503,
        code: 'unavailable',
        message: 'the catalog is busy',
      );
    }
    return super.setPlayed(
      pid,
      played: played,
      finished: finished,
      playCount: playCount,
      recordedAt: recordedAt,
    );
  }
}

/// A single-file book with a chapter mark inside it: one a split can cut.
BookDetail _splittableBook() => testBook(
  bookPid,
  chapters: const [
    ChapterMark(index: 0, title: 'One', startMs: 0),
    ChapterMark(index: 1, title: 'Two', startMs: 600000),
  ],
);

/// Taps the row or control carrying [id], scrolling to it first: the
/// book screen is one long list and its chapters sit below the fold.
Future<void> _tap(WidgetTester tester, String id) async {
  final finder = _byId(id).first;
  await tester.ensureVisible(finder);
  await tester.pumpAndSettle();
  await tester.tap(finder);
  await tester.pumpAndSettle();
}

/// Taps the chapter row at [index], scrolling to it first.
Future<void> _tapChapter(WidgetTester tester, int index) async {
  final row = rowWithIdentifier(SemanticsIds.chapter(index)).first;
  await tester.ensureVisible(row);
  await tester.pumpAndSettle();
  await tester.tap(row);
  await tester.pumpAndSettle();
}

/// A server the book read never reaches.
class _UnreachableBooks extends FakeRepository {
  @override
  Future<BookDetail> getBook(String pid) async =>
      throw const WaxDeckApiException(
        code: 'transport',
        message: 'connection refused',
      );
}

/// A server whose book read fails while [bookReadError] is set.
class _BookReadFails extends FakeRepository {
  WaxDeckApiException? bookReadError;

  @override
  Future<BookDetail> getBook(String pid) async {
    if (bookReadError case final error?) throw error;
    return super.getBook(pid);
  }
}

/// A speaker with the book at 20:00, driven over the command bus. A seek it
/// takes is written at once, as the server writes a listener's.
class _Speaker {
  _Speaker(this.repo);

  final FakeRepository repo;

  /// The code every command is refused with, when set.
  String? refusal;

  final List<String> verbs = <String>[];
  final List<int> seeks = <int>[];

  Future<ProviderContainer> pump(
    WidgetTester tester, {
    bool playing = false,
    bool mine = true,
  }) async {
    late final ProviderContainer container;
    container = appContainer(
      repo: repo,
      extra: [
        connectSenderProvider.overrideWithValue(
          ConnectSender()
            ..impl = (frame) {
              if (frame['type'] != 'cmd') return true;
              verbs.add(frame['verb']! as String);
              if (refusal == null) {
                final at = frame['positionMs']! as int;
                seeks.add(at);
                repo.playPositions[bookPid] = at;
              }
              scheduleMicrotask(
                () => container.read(connectBusProvider).handleFrame({
                  'type': refusal == null ? 'ack' : 'error',
                  'id': frame['id'],
                  if (refusal != null) ...{'code': refusal, 'message': 'no'},
                }),
              );
              return true;
            },
        ),
      ],
    );
    await pumpApp(tester, const BookScreen(pid: bookPid), container: container);
    container
        .read(remoteSessionProvider.notifier)
        .adopt(
          PlaybackSessionInfo(
            id: 'ps-kitchen',
            endpointId: 'pe-kitchen',
            endpointName: 'Kitchen speaker',
            mine: mine,
            authority: 'remote',
            playing: playing,
            index: 0,
            positionMs: 1200000,
            positionAt: DateTime.now().toUtc(),
            rate: 1,
            queueVersion: 1,
            entries: const [
              PlaybackSessionEntry(
                pid: bookPid,
                title: 'There And Back Again',
                durationMs: 3600000,
              ),
            ],
          ),
        );
    await tester.pump();
    return container;
  }
}

/// The rate the slider carrying [id] reads out.
String? _shownSpeed(WidgetTester tester, String id) =>
    tester.getSemantics(find.bySemanticsIdentifier(id)).value;

/// The switch in the settings row keyed [key].
Finder _settingsSwitch(String key) =>
    find.descendant(of: find.byKey(Key(key)), matching: find.byType(WaxSwitch));

/// One step up on the slider carrying [id], as a screen reader takes it.
void _stepUp(WidgetTester tester, String id) =>
    _step(tester, id, SemanticsAction.increase);

/// One step down, as [_stepUp] takes one up.
void _stepDown(WidgetTester tester, String id) =>
    _step(tester, id, SemanticsAction.decrease);

void _step(WidgetTester tester, String id, SemanticsAction action) =>
    tester.binding.performSemanticsAction(
      SemanticsActionEvent(
        type: action,
        nodeId: tester.getSemantics(find.bySemanticsIdentifier(id)).id,
        viewId: tester.view.viewId,
      ),
    );

/// The player's own writer storing [speed] for the book, as a tap on its
/// speed sheet does.
Future<void> _playerStores(
  WidgetTester tester,
  FakeRepository repo,
  double speed,
) async {
  final session = PlaybackSession(
    repository: repo,
    engine: FakeEngine(),
    item: const ItemSummary(
      pid: bookPid,
      mediaType: MediaType.audiobook,
      title: 'There And Back Again',
      durationMs: 3600000,
    ),
    clientId: 'test',
  );
  await session.start(autoplay: false);
  await session.setSpeed(speed);
  for (var i = 0; i < 10; i++) {
    await tester.pump();
  }
  await session.dispose();
}

/// An administrator's repository that counts the task list's reads.
class _TaskListings extends FakeRepository {
  _TaskListings(BookDetail book) : super(sessionState: _adminSession) {
    books[bookPid] = book;
  }

  var listings = 0;

  @override
  Future<ToolTaskPage> listToolTasks({String? cursor, int? limit}) {
    listings++;
    return super.listToolTasks(cursor: cursor, limit: limit);
  }
}

Finder _byId(String id) => find.byWidgetPredicate(
  (widget) => widget is Semantics && widget.properties.identifier == id,
);

void main() {
  testWidgets('a voice boost the player could not store is settled by the '
      'settings sheet that stores it', (tester) async {
    final container = await openPushed(
      tester,
      const BookScreen(pid: bookPid),
      _repo(),
    );
    keepProblems(container, ShellChannel.spokenEffects, [bookPid]);
    await _tap(tester, SemanticsIds.bookSettingsOpen);
    await tester.tap(
      find.descendant(
        of: find.byKey(const Key('book-settings-boost')),
        matching: find.byType(WaxSwitch),
      ),
    );
    await tester.pump();
    await _tap(tester, SemanticsIds.bookSettingsSave);
    expect(bellRows(container), isEmpty);
  });

  test('a pid that is no longer a book settles at once', () async {
    final container = appContainer();
    final sub = container.listen(bookDetailProvider('bk-gone'), (_, _) {});
    addTearDown(sub.close);
    await expectLater(
      container
          .read(bookDetailProvider('bk-gone').future)
          .timeout(const Duration(seconds: 2)),
      throwsA(isA<WaxDeckApiException>()),
    );
  });

  group('a book that cannot be shown', () {
    testWidgets('one that does not exist says so at once, with no retry', (
      tester,
    ) async {
      // A pid that stopped being a book answers 404 every time. The
      // backoff ladder held this screen on a skeleton for half a minute
      // and then offered to ask again.
      await _mount(tester, FakeRepository());
      await tester.pump();
      await tester.pump();

      expect(find.text('Could not load this book'), findsOneWidget);
      expect(find.text('That is not here any more.'), findsOneWidget);
      expect(find.text('Try again'), findsNothing);
      expect(find.byType(SkeletonShapes), findsNothing);
    });

    testWidgets('a slow read shows the skeleton, not an error', (tester) async {
      final repo = _repo()..getBookGate = Completer<void>();
      await _mount(tester, repo);
      await tester.pump();

      expect(find.byType(SkeletonShapes), findsOneWidget);
      expect(find.byType(ErrorState), findsNothing);
      repo.getBookGate!.complete();
      await tester.pumpAndSettle();
      expect(find.text('An Unexpected Party'), findsOneWidget);
    });

    testWidgets('a transport failure offers Try again', (tester) async {
      // Unlike a refusal, a dropped connection is worth asking again.
      await _mount(tester, _UnreachableBooks());
      await tester.pump();
      await tester.pump();

      expect(find.text('Could not load this book'), findsOneWidget);
      expect(find.text('Try again'), findsOneWidget);
      expect(find.byType(SkeletonShapes), findsNothing);
      // Riverpod keeps asking on its own; the scope going away ends it.
      await tester.pumpWidget(const SizedBox());
    });
  });

  testWidgets('renders the header, the people, and the chapters', (
    tester,
  ) async {
    await _pump(tester, _repo());

    expect(find.text('There And Back Again'), findsWidgets);
    expect(
      find.textContaining('By B. Baggins'),
      findsOneWidget,
      reason: 'the header names the author',
    );
    expect(find.textContaining('Read by Frodo'), findsOneWidget);
    expect(find.text('An Unexpected Party'), findsOneWidget);
    expect(find.text('Roast Mutton'), findsOneWidget);
    expect(_byId(SemanticsIds.chapter(0)), findsOneWidget);
    expect(_byId(SemanticsIds.chapter(1)), findsOneWidget);
  });

  testWidgets('the header row is one action bar, and the series is a link', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..books[bookPid] = testBook(
        bookPid,
        series: 'Harbour Chronicles',
        seriesPid: 'sr-01JZX5N8QW3F4V9T2B7KDSERIE1',
        seriesSequence: '2',
      );
    await _pump(tester, repo);

    expectHeaderOnActionBar();
    for (final id in <String>[
      SemanticsIds.bookResume,
      SemanticsIds.bookSettingsOpen,
      SemanticsIds.bookOverflow,
    ]) {
      expect(inActionBar(id), findsOneWidget, reason: id);
    }
    expect(
      inActionBar(SemanticsIds.bookSeriesLink),
      findsNothing,
      reason: 'a navigation link is not an action',
    );
    expect(_byId(SemanticsIds.bookSeriesLink), findsOneWidget);
    expect(
      find.descendant(
        of: find.byType(EntityHeader),
        matching: find.text('Book 2 of Harbour Chronicles'),
      ),
      findsOneWidget,
    );
  });

  group('the header links', () {
    /// Back from the screen [from] shows, as the app bar's back does.
    Future<void> back(WidgetTester tester, {required Finder from}) async {
      GoRouter.of(tester.element(from)).pop();
      await tester.pumpAndSettle();
    }

    Future<void> pumpBook(WidgetTester tester, BookDetail book) async {
      await _pump(tester, FakeRepository()..books[bookPid] = book);
    }

    testWidgets('the author line goes to the author\'s page', (tester) async {
      await pumpBook(
        tester,
        testBook(
          bookPid,
          authorPid: 'ar-1',
          authorCredits: const [BookCredit(pid: 'ar-1', name: 'B. Baggins')],
          series: 'Harbour Chronicles',
          seriesPid: 'sr-01JZX5N8QW3F4V9T2B7KDSERIE1',
        ),
      );

      final author = _byId(SemanticsIds.bookAuthorLink('ar-1'));
      expect(
        find.descendant(of: author, matching: find.text('By B. Baggins')),
        findsOneWidget,
      );
      // The author first, then the series, one per line.
      expect(
        tester.getTopLeft(author).dy,
        lessThan(tester.getTopLeft(_byId(SemanticsIds.bookSeriesLink)).dy),
      );
      // Named once: the description keeps the unlinked narrators alone.
      expect(find.textContaining('By B. Baggins'), findsOneWidget);
      expect(find.textContaining('Read by Frodo'), findsOneWidget);

      await _tap(tester, SemanticsIds.bookAuthorLink('ar-1'));
      expect(
        tester.widget<BookBucketScreen>(find.byType(BookBucketScreen)).segment,
        'ar-1',
      );
      // Pushed: back is the book, not the Authors index.
      await back(tester, from: find.byType(BookBucketScreen));
      expect(find.byType(BookScreen), findsOneWidget);
      expect(find.byType(BookBucketScreen), findsNothing);
    });

    testWidgets('a co-authored book links every author and narrator', (
      tester,
    ) async {
      await pumpBook(
        tester,
        testBook(
          bookPid,
          authors: const ['Zed Second', 'Alma First'],
          narrators: const ['Frodo'],
          authorPid: 'ar-1',
          authorCredits: const [
            BookCredit(pid: 'ar-1', name: 'Zed Second'),
            BookCredit(pid: 'ar-2', name: 'Alma First'),
          ],
          narratorCredits: const [BookCredit(pid: 'ar-9', name: 'Frodo')],
        ),
      );

      // Each link names whom it opens, and nothing is named twice.
      for (final (id, label) in <(String, String)>[
        (SemanticsIds.bookAuthorLink('ar-1'), 'By Zed Second'),
        (SemanticsIds.bookAuthorLink('ar-2'), 'With Alma First'),
        (SemanticsIds.bookNarratorLink('ar-9'), 'Read by Frodo'),
      ]) {
        expect(
          find.descendant(of: _byId(id), matching: find.text(label)),
          findsOneWidget,
        );
        expect(find.textContaining(label), findsOneWidget);
      }

      await _tap(tester, SemanticsIds.bookAuthorLink('ar-2'));
      final coAuthor = tester.widget<BookBucketScreen>(
        find.byType(BookBucketScreen),
      );
      expect(
        (coAuthor.dimension, coAuthor.segment),
        (BookDimension.authors, 'ar-2'),
      );
      await back(tester, from: find.byType(BookBucketScreen));

      await _tap(tester, SemanticsIds.bookNarratorLink('ar-9'));
      final narrator = tester.widget<BookBucketScreen>(
        find.byType(BookBucketScreen),
      );
      expect(
        (narrator.dimension, narrator.segment),
        (BookDimension.narrators, 'ar-9'),
      );
    });

    testWidgets('a full cast reads on one line of links', (tester) async {
      await pumpBook(
        tester,
        testBook(
          bookPid,
          narrators: const ['Ann Voice', 'Ben Voice', 'Cy Voice'],
          narratorCredits: const [
            BookCredit(pid: 'ar-7', name: 'Ann Voice'),
            BookCredit(pid: 'ar-8', name: 'Ben Voice'),
            BookCredit(pid: 'ar-9', name: 'Cy Voice'),
          ],
        ),
      );

      final first = tester.getTopLeft(
        _byId(SemanticsIds.bookNarratorLink('ar-7')),
      );
      for (final (pid, name) in <(String, String)>[
        ('ar-8', 'Ben Voice'),
        ('ar-9', 'Cy Voice'),
      ]) {
        final id = SemanticsIds.bookNarratorLink(pid);
        expect(
          find.descendant(of: _byId(id), matching: find.text(name)),
          findsOneWidget,
        );
        final at = tester.getTopLeft(_byId(id));
        expect(at.dy, first.dy, reason: '$name sits on the first line');
        expect(at.dx, greaterThan(first.dx));
      }
      expect(find.text('Read by Ann Voice'), findsOneWidget);

      await _tap(tester, SemanticsIds.bookNarratorLink('ar-9'));
      final narrator = tester.widget<BookBucketScreen>(
        find.byType(BookBucketScreen),
      );
      expect(
        (narrator.dimension, narrator.segment),
        (BookDimension.narrators, 'ar-9'),
      );
    });

    testWidgets('a sole author has no With line', (tester) async {
      await pumpBook(
        tester,
        testBook(
          bookPid,
          authorPid: 'ar-1',
          authorCredits: const [BookCredit(pid: 'ar-1', name: 'B. Baggins')],
        ),
      );
      expect(find.textContaining('With '), findsNothing);
    });

    testWidgets('without credits the names stay in the description', (
      tester,
    ) async {
      await pumpBook(
        tester,
        testBook(bookPid, authors: const ['B. Baggins', 'A. Other']),
      );
      expect(find.textContaining('By B. Baggins, A. Other'), findsOneWidget);
      expect(find.textContaining('Read by Frodo'), findsOneWidget);
      expect(find.textContaining('With '), findsNothing);
    });

    testWidgets('a series with no pid goes to the first author\'s page', (
      tester,
    ) async {
      await pumpBook(
        tester,
        testBook(bookPid, authorPid: 'ar-1', series: 'Harbour Chronicles'),
      );
      await _tap(tester, SemanticsIds.bookSeriesLink);
      expect(
        tester.widget<BookBucketScreen>(find.byType(BookBucketScreen)).segment,
        'ar-1',
      );
      await back(tester, from: find.byType(BookBucketScreen));
      expect(find.byType(BookScreen), findsOneWidget);
    });

    testWidgets('the series line opens the series, and back is the book', (
      tester,
    ) async {
      await pumpBook(
        tester,
        testBook(
          bookPid,
          series: 'Harbour Chronicles',
          seriesPid: 'sr-01JZX5N8QW3F4V9T2B7KDSERIE1',
        ),
      );
      await _tap(tester, SemanticsIds.bookSeriesLink);
      expect(find.byType(BookSeriesScreen), findsOneWidget);
      await back(tester, from: find.byType(BookSeriesScreen));
      expect(find.byType(BookScreen), findsOneWidget);
      expect(find.byType(BookSeriesScreen), findsNothing);
    });

    testWidgets('a series with no pid and no author goes to the hub', (
      tester,
    ) async {
      await pumpBook(tester, testBook(bookPid, series: 'Harbour Chronicles'));
      await _tap(tester, SemanticsIds.bookSeriesLink);
      expect(find.byType(BooksScreen), findsOneWidget);
    });
  });

  testWidgets('the download is a pill in the bar, and pressing it starts it', (
    tester,
  ) async {
    const cover = '/api/v1/items/$bookPid/art';
    final downloads = FakeDownloads();
    addTearDown(downloads.dispose);
    final artwork = FakeArtworkStore();
    await pumpApp(
      tester,
      const BookScreen(pid: bookPid),
      container: appContainer(
        repo: FakeRepository()
          ..books[bookPid] = testBook(bookPid, artUrl: cover),
        downloads: downloads,
        artwork: artwork,
      ),
    );

    expectHeaderOnActionBar();
    final pill = find.descendant(
      of: find.byType(WaxActionBar),
      matching: waxControl<WaxButton>(SemanticsIds.bookDownload),
    );
    expect(pill, findsOneWidget);
    expect(
      find.descendant(
        of: find.byType(EntityHeader),
        matching: waxControl<WaxIconButton>(SemanticsIds.bookDownload),
      ),
      findsNothing,
      reason: 'the icon circle is gone from the header',
    );

    await tester.tap(pill);
    await tester.pump();
    expect(downloads.downloaded, <String>[bookPid]);

    downloads.byPid[bookPid] = testLocal('/downloads/book.m4b');
    downloads.emit(
      const DownloadProgress(pid: bookPid, fraction: 1, complete: true),
    );
    await tester.pumpAndSettle();
    expect(artwork.pinnedUrls, <String, String?>{
      bookPid: cover,
    }, reason: 'the start verb carries the book cover to the artwork store');
  });

  testWidgets('the header says how long the book is', (tester) async {
    await _pump(tester, _repo());
    expect(find.textContaining('1 hour'), findsOneWidget);
  });

  testWidgets('Resume names the chapter it will land in', (tester) async {
    final repo = _repo()
      ..bookResumes[bookPid] = const BookResume(
        positionMs: 720000,
        chapter: ChapterMark(index: 1, title: 'Roast Mutton', startMs: 600000),
      );
    final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
    await _pump(tester, repo, engine: engine);

    expect(find.text('Resume Roast Mutton'), findsOneWidget);
    // And the caption says how far in, so the verb is not the only clue.
    expect(find.textContaining('20 percent'), findsOneWidget);

    await _tap(tester, SemanticsIds.bookResume);
    expect(engine.position, const Duration(minutes: 12));
    expect(engine.playing, isTrue);
  });

  testWidgets('an unstarted book offers Play, not Resume', (tester) async {
    await _pump(tester, _repo());
    expect(find.text('Play'), findsOneWidget);
    expect(find.textContaining('Resume'), findsNothing);
  });

  testWidgets('a finished book plays from the top, not from its end', (
    tester,
  ) async {
    final repo = _repo()
      ..playPositions[bookPid] = 3600000
      ..finishedPids.add(bookPid)
      ..bookResumes[bookPid] = const BookResume(positionMs: 3600000);
    final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
    await _pump(tester, repo, engine: engine);

    expect(find.text('Play'), findsOneWidget);
    await _tap(tester, SemanticsIds.bookResume);
    expect(engine.position, Duration.zero);
  });

  testWidgets('Resume on a paused current book plays it on, no new start', (
    tester,
  ) async {
    final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
    await _pump(tester, _repo(), engine: engine);
    final container = ProviderScope.containerOf(
      tester.element(find.byType(BookScreen)),
    );
    await _tap(tester, SemanticsIds.bookResume);
    final playback = container.read(nowPlayingProvider.notifier);
    await playback.transportPause();
    await tester.pumpAndSettle();
    expect(engine.playing, isFalse);
    final starts = playback.startGeneration;

    await _tap(tester, SemanticsIds.bookResume);
    expect(playback.startGeneration, starts, reason: 'no new start');
    expect(engine.playing, isTrue);
  });

  testWidgets('tapping a chapter starts playback at its start', (tester) async {
    final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
    await _pump(tester, _repo(), engine: engine);

    await _tapChapter(tester, 1);

    expect(engine.position, const Duration(minutes: 10));
    expect(engine.playing, isTrue);
  });

  testWidgets('a tapped chapter selects itself while the session plays', (
    tester,
  ) async {
    // The screen is the tap's own feedback now that play lands in the
    // dock: the selected row follows the live session position, where
    // the stored resume lags until a checkpoint writes it back.
    bool selectedOf(String id) =>
        (tester.widget(_byId(id).first) as Semantics).properties.selected ??
        false;
    final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
    await _pump(tester, _repo(), engine: engine);

    expect(selectedOf(SemanticsIds.chapter(1)), isFalse);

    await _tapChapter(tester, 1);

    expect(selectedOf(SemanticsIds.chapter(1)), isTrue);
    expect(selectedOf(SemanticsIds.chapter(0)), isFalse);
  });

  testWidgets('the settings sheet PUTs the per-book settings', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);

    final semantics = tester.ensureSemantics();
    await _tap(tester, SemanticsIds.bookSettingsOpen);
    await tester.tap(
      find.descendant(
        of: find.byKey(const Key('book-settings-trim')),
        matching: find.byType(WaxSwitch),
      ),
    );
    await tester.pump();
    // The reader hears a speed, and one step moves it by 0.05 (not by 0.05
    // of the slider's 0..1 span).
    expect(find.byType(WaxSlider), findsOneWidget);
    expect(
      tester
          .getSemantics(
            find.bySemanticsIdentifier(SemanticsIds.bookSettingsSpeed),
          )
          .value,
      AppLocalizationsEn().formatSpeed(1.0),
    );
    tester.binding.performSemanticsAction(
      SemanticsActionEvent(
        type: SemanticsAction.increase,
        nodeId: tester
            .getSemantics(
              find.bySemanticsIdentifier(SemanticsIds.bookSettingsSpeed),
            )
            .id,
        viewId: tester.view.viewId,
      ),
    );
    await tester.pump();
    await _tap(tester, SemanticsIds.bookSettingsSave);

    expect(repo.putBookSettingsCalls, hasLength(1));
    final saved = repo.putBookSettingsCalls.single;
    expect(saved.pid, bookPid);
    expect(saved.settings.trimSilence, isTrue);
    expect(saved.settings.speed, closeTo(1.05, 0.001));
    semantics.dispose();
  });

  testWidgets('a rate the player stored while the settings sheet stood '
      'open survives the sheet saving a trim', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);
    await _tap(tester, SemanticsIds.bookSettingsOpen);

    await _playerStores(tester, repo, 1.5);
    expect(repo.storedBookSettings[bookPid]?.speed, 1.5);
    await tester.tap(_settingsSwitch('book-settings-trim'));
    await tester.pump();
    await _tap(tester, SemanticsIds.bookSettingsSave);

    final saved = repo.putBookSettingsCalls.last.settings;
    expect(saved.speed, 1.5);
    expect(saved.trimSilence, isTrue);
  });

  for (final field in ['speed', 'boost', 'trim']) {
    testWidgets('a change another device made while the settings sheet '
        'stood open survives the sheet saving its $field', (tester) async {
      final repo = _repo();
      await _pump(tester, repo);
      final semantics = tester.ensureSemantics();
      await _tap(tester, SemanticsIds.bookSettingsOpen);

      // Every field but the one the sheet changes.
      repo.storedBookSettings[bookPid] = BookSettings(
        speed: field == 'speed' ? null : 1.5,
        voiceBoost: field == 'boost' ? null : true,
        trimSilence: field == 'trim' ? null : true,
      );
      switch (field) {
        case 'speed':
          _stepUp(tester, SemanticsIds.bookSettingsSpeed);
        case 'boost':
          await tester.tap(_settingsSwitch('book-settings-boost'));
        case 'trim':
          await tester.tap(_settingsSwitch('book-settings-trim'));
      }
      await tester.pump();
      await _tap(tester, SemanticsIds.bookSettingsSave);

      final saved = repo.putBookSettingsCalls.single.settings;
      expect(saved.speed, field == 'speed' ? closeTo(1.05, 0.001) : 1.5);
      expect(saved.voiceBoost, isTrue);
      expect(saved.trimSilence, isTrue);
      semantics.dispose();
    });
  }

  testWidgets('a settings save that cannot read the stored settings writes '
      'nothing, keeps the sheet up and says why', (tester) async {
    const unreachable = WaxDeckApiException(
      code: 'transport',
      message: 'connection refused',
    );
    final repo = _BookReadFails()..books[bookPid] = testBook(bookPid);
    final container = await _pump(tester, repo);
    await _tap(tester, SemanticsIds.bookSettingsOpen);

    repo.bookReadError = unreachable;
    await tester.tap(_settingsSwitch('book-settings-trim'));
    await tester.pump();
    await _tap(tester, SemanticsIds.bookSettingsSave);

    expect(repo.putBookSettingsCalls, isEmpty);
    expect(find.byType(BookSettingsSheet), findsOneWidget);
    expectSaidIn(
      tester,
      find.byType(BookSettingsSheet),
      explainError(AppLocalizationsEn(), unreachable),
    );
    expect(container.read(shellMessagesProvider), isNull);
  });

  testWidgets('the settings sheet shows the stored settings once they are '
      'read, what the screen had drawn until then', (tester) async {
    final repo = _repo();
    await _pump(tester, repo);
    final semantics = tester.ensureSemantics();
    await _playerStores(tester, repo, 1.5);
    final read = repo.getBookGate = Completer<void>();
    await _tap(tester, SemanticsIds.bookSettingsOpen);
    expect(
      _shownSpeed(tester, SemanticsIds.bookSettingsSpeed),
      AppLocalizationsEn().formatSpeed(1.0),
      reason: 'nothing waits on the read',
    );

    read.complete();
    await tester.pumpAndSettle();
    expect(
      _shownSpeed(tester, SemanticsIds.bookSettingsSpeed),
      AppLocalizationsEn().formatSpeed(1.5),
    );
    semantics.dispose();
  });

  for (final moved in [false, true]) {
    testWidgets('with nothing stored the settings sheet draws the device '
        'defaults playback uses, and stores '
        '${moved ? 'what was moved' : 'nothing for them left alone'}', (
      tester,
    ) async {
      final repo = _repo();
      final container = await _pump(tester, repo);
      container.read(bookSpeedProvider.notifier).set(1.5);
      container.read(trimSilenceDefaultProvider.notifier).set(true);
      container.read(voiceBoostDefaultProvider.notifier).set(true);
      final semantics = tester.ensureSemantics();
      await _tap(tester, SemanticsIds.bookSettingsOpen);
      expect(
        _shownSpeed(tester, SemanticsIds.bookSettingsSpeed),
        AppLocalizationsEn().formatSpeed(1.5),
      );
      expect(
        tester.widget<WaxSwitch>(_settingsSwitch('book-settings-trim')).value,
        isTrue,
      );
      expect(
        tester.widget<WaxSwitch>(_settingsSwitch('book-settings-boost')).value,
        isTrue,
      );

      if (moved) {
        for (var i = 0; i < 10; i++) {
          _stepDown(tester, SemanticsIds.bookSettingsSpeed);
          await tester.pump();
        }
        expect(
          _shownSpeed(tester, SemanticsIds.bookSettingsSpeed),
          AppLocalizationsEn().formatSpeed(1.0),
        );
        await tester.tap(_settingsSwitch('book-settings-trim'));
        await tester.pump();
      }
      await _tap(tester, SemanticsIds.bookSettingsSave);

      final saved = repo.putBookSettingsCalls.single.settings;
      if (moved) {
        expect(saved.speed, closeTo(1.0, 0.001));
        expect(saved.trimSilence, isFalse);
      } else {
        expect(saved.speed, isNull);
        expect(saved.trimSilence, isNull);
      }
      expect(saved.voiceBoost, isNull);
      semantics.dispose();
    });
  }

  testWidgets('a settings field changed before the stored settings are read '
      'keeps what was chosen there; the others take what is stored', (
    tester,
  ) async {
    final repo = _repo();
    await _pump(tester, repo);
    final semantics = tester.ensureSemantics();
    await _playerStores(tester, repo, 1.5);
    await repo.putBookSettings(
      bookPid,
      const BookSettings(speed: 1.5, trimSilence: true),
    );
    final read = repo.getBookGate = Completer<void>();
    await _tap(tester, SemanticsIds.bookSettingsOpen);
    _stepUp(tester, SemanticsIds.bookSettingsSpeed);
    await tester.pump();

    read.complete();
    await tester.pumpAndSettle();
    expect(
      _shownSpeed(tester, SemanticsIds.bookSettingsSpeed),
      AppLocalizationsEn().formatSpeed(1.05),
    );
    expect(
      tester.widget<WaxSwitch>(_settingsSwitch('book-settings-trim')).value,
      isTrue,
    );
    semantics.dispose();
  });

  testWidgets('the settings sheet dismissed as it saves leaves the book up', (
    tester,
  ) async {
    // Answered while the sheet is on its way out, still mounted.
    final gate = Completer<void>();
    final repo = _repo()..putBookSettingsGate = gate;
    await pumpApp(
      tester,
      const BookScreen(pid: bookPid),
      container: appContainer(repo: repo),
      pushed: true,
    );
    await _tap(tester, SemanticsIds.bookSettingsOpen);
    final save = _byId(SemanticsIds.bookSettingsSave).first;
    await tester.ensureVisible(save);
    await tester.pumpAndSettle();
    await tester.tap(save);
    await tester.pump();

    await tester.tapAt(const Offset(4, 4));
    await tester.pump();
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(find.byType(BookScreen), findsOneWidget);
    expect(repo.putBookSettingsCalls, hasLength(1));
  });

  testWidgets('the settings sheet swiped away mid-save still updates the '
      'book', (tester) async {
    final gate = Completer<void>();
    final repo = _repo()..putBookSettingsGate = gate;
    await pumpApp(
      tester,
      const BookScreen(pid: bookPid),
      container: appContainer(repo: repo),
      pushed: true,
    );
    Finder boost() => find.descendant(
      of: find.byKey(const Key('book-settings-boost')),
      matching: find.byType(WaxSwitch),
    );
    await _tap(tester, SemanticsIds.bookSettingsOpen);
    expect(tester.widget<WaxSwitch>(boost()).value, isFalse);
    await tester.tap(boost());
    await tester.pump();
    final save = _byId(SemanticsIds.bookSettingsSave).first;
    await tester.ensureVisible(save);
    await tester.pumpAndSettle();
    await tester.tap(save);
    await tester.pump();

    await tester.tapAt(const Offset(4, 4));
    await tester.pumpAndSettle();
    expect(find.byType(BookSettingsSheet), findsNothing);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.putBookSettingsCalls.single.settings.voiceBoost, isTrue);
    await _tap(tester, SemanticsIds.bookSettingsOpen);
    expect(
      tester.widget<WaxSwitch>(boost()).value,
      isTrue,
      reason: 'the book read again, with what was saved',
    );
  });

  testWidgets(
    'a multi-file book counts its parts, and a single-file one does not',
    (tester) async {
      await _pump(
        tester,
        FakeRepository()..books[bookPid] = testBook(bookPid, partCount: 3),
      );
      expect(find.textContaining('3 parts'), findsOneWidget);
      // Read where it is drawn: inside the header's own words, after the
      // title, which is also where the e2e driver reads it.
      final header = tester
          .getSemantics(find.bySemanticsIdentifier(SemanticsIds.bookHeader))
          .label;
      expect(header, contains('3 parts'));
      expect(
        header.indexOf('3 parts'),
        greaterThan(header.indexOf(testBook(bookPid).title)),
      );

      await _pump(tester, _repo());
      expect(find.textContaining(' parts'), findsNothing);
    },
  );

  testWidgets('the edition rows are behind an expander', (tester) async {
    await _pump(
      tester,
      FakeRepository()
        ..books[bookPid] = testBook(
          bookPid,
          publisher: 'Bree Press',
          isbn: '9780000000001',
        ),
    );

    expect(find.text('Bree Press'), findsNothing);
    expect(find.byType(WaxDisclosure), findsOneWidget);
    await _tap(tester, SemanticsIds.bookEdition);
    expect(find.text('Bree Press'), findsOneWidget);
    expect(find.text('9780000000001'), findsOneWidget);
  });

  group('the overflow', () {
    Future<void> openOverflow(WidgetTester tester) =>
        _tap(tester, SemanticsIds.bookOverflow);

    testWidgets('marks the book finished at its own end, with an undo', (
      tester,
    ) async {
      final repo = _repo()..playPositions[bookPid] = 600000;
      await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMarkFinished);

      expect(repo.putPlayStateCalls.last.positionMs, 3600000);
      expect(shellMessageText(raisedMessage(tester)), 'Marked finished');
      expect(raisedMessage(tester)!.actionLabel, 'Undo');
      expect(raisedMessage(tester)!.persist, isTrue);

      // The undo puts back where the listener actually was, which is the
      // position read before the write rather than zero - and it rides
      // the same request as the flags, so a completion checkpoint from
      // another device cannot land between the two.
      await pressRaisedAction(tester);
      expect(repo.setPlayedCalls.last.positionMs, 600000);
      expect(repo.playPositions[bookPid], 600000);
      // No second write: the mark's own position write is still the last
      // one this test made.
      expect(repo.putPlayStateCalls.last.positionMs, 3600000);

      // And the flags with it. Writing the position back alone left the
      // book finished forever - the completion rules only ever mark -
      // so the mis-tap put it in the Finished shelf with the hub's
      // unfinished filter hiding it. The play count the mark added goes
      // too, rather than being left standing.
      expect(repo.setPlayedCalls.last.played, isFalse);
      expect(repo.setPlayedCalls.last.finished, isFalse);
      expect(repo.setPlayedCalls.last.playCount, 0);
      expect(repo.finishedPids, isNot(contains(bookPid)));
    });

    testWidgets('a server that ignores the position gets the old write', (
      tester,
    ) async {
      // One too old for `positionMs` answers with the position it kept,
      // which is how the client tells the field was dropped rather than
      // applied. The fallback is then the old path whole - position,
      // then the flags again - because a checkpoint re-derives
      // completion from the position it writes, so a restored
      // past-threshold position with nothing after it would re-mark
      // what the undo just cleared.
      final repo = _repo()
        ..playPositions[bookPid] = 600000
        ..setPlayedIgnoresPosition = true;
      await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMarkFinished);
      final marked = repo.setPlayedCalls.length;
      await pressRaisedAction(tester);

      final undo = repo.setPlayedCalls.skip(marked).toList();
      expect(undo, hasLength(2), reason: 'the atomic try, then the old pair');
      expect(undo.first.positionMs, 600000);
      // The flag write is the one nothing runs after.
      expect(undo.last.positionMs, isNull);
      expect(undo.last.played, isFalse);
      expect(undo.last.finished, isFalse);
      expect(repo.putPlayStateCalls.last.positionMs, 600000);
      expect(repo.playPositions[bookPid], 600000);
      expect(repo.finishedPids, isNot(contains(bookPid)));
    });

    testWidgets('a refused flag write still puts the position back', (
      tester,
    ) async {
      // Two writes in one try meant any failure of the first skipped the
      // second and landed in an empty catch: the toast dismissed and
      // nothing moved at all, where before this verb existed the
      // position at least went back.
      final repo = _repo()..playPositions[bookPid] = 600000;
      await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMarkFinished);
      repo.playStateError = const WaxDeckApiException(
        statusCode: 503,
        code: 'unavailable',
        message: 'the catalog is busy',
      );
      await pressRaisedAction(tester);

      expect(tester.takeException(), isNull);
      expect(repo.putPlayStateCalls.last.positionMs, 600000);
      expect(
        shellMessageText(raisedMessage(tester)),
        explainError(AppLocalizationsEn(), repo.playStateError!),
      );
    });

    testWidgets('a refused position write of the old pair is said too', (
      tester,
    ) async {
      final repo = _repo()
        ..playPositions[bookPid] = 600000
        ..setPlayedIgnoresPosition = true;
      await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMarkFinished);
      const refusal = WaxDeckApiException(
        statusCode: 503,
        code: 'unavailable',
        message: 'the catalog is busy',
      );
      repo.putPlayStateError = refusal;
      await pressRaisedAction(tester);

      expect(
        shellMessageText(raisedMessage(tester)),
        explainError(AppLocalizationsEn(), refusal),
      );
    });

    testWidgets('an undo the old pair carried out says nothing', (
      tester,
    ) async {
      final repo = _AtomicRefused()..books[bookPid] = _repo().books[bookPid]!;
      repo.playPositions[bookPid] = 600000;
      await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMarkFinished);
      await pressRaisedAction(tester);

      expect(repo.playPositions[bookPid], 600000);
      expect(repo.finishedPids, isNot(contains(bookPid)));
      expect(raisedMessage(tester)!.actionLabel, 'Undo');
    });

    testWidgets('an undo refused once its book was left is on the bell', (
      tester,
    ) async {
      final repo = _repo()..playPositions[bookPid] = 600000;
      final container = await openPushed(
        tester,
        const BookScreen(pid: bookPid),
        repo,
      );
      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMarkFinished);
      final gate = Completer<void>();
      const refusal = WaxDeckApiException(
        statusCode: 503,
        code: 'unavailable',
        message: 'the catalog is busy',
      );
      repo
        ..mutationGate = gate.future
        ..playStateError = refusal
        ..putPlayStateError = refusal;

      raisedMessage(tester)!.onAction!();
      await tester.pump();
      await leavePage(tester, BookScreen);
      await answer(tester, gate);

      final row = bellRows(container).single;
      expect(row.text, explainError(AppLocalizationsEn(), refusal));
      expect(row.location, WaxRoute.book(bookPid));
    });

    testWidgets('an undo tapped after the book was left is said on the bar '
        'and the bell', (tester) async {
      final repo = _repo()..playPositions[bookPid] = 600000;
      final container = await openPushed(
        tester,
        const BookScreen(pid: bookPid),
        repo,
      );
      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMarkFinished);
      await leavePage(tester, BookScreen);
      const refusal = WaxDeckApiException(
        statusCode: 503,
        code: 'unavailable',
        message: 'the catalog is busy',
      );
      repo
        ..playStateError = refusal
        ..putPlayStateError = refusal;

      raisedMessage(tester)!.onAction!();
      await frames(tester);

      expect(
        shellMessageText(raisedMessage(tester)),
        explainError(AppLocalizationsEn(), refusal),
      );
      expect(bellWords(container), [
        explainError(AppLocalizationsEn(), refusal),
      ]);
    });

    testWidgets('undoing a book that was already played keeps its count', (
      tester,
    ) async {
      // The catalog refuses a played row with a zero count, so an undo
      // over a book somebody had finished before must not send one.
      final repo = _repo()
        ..playPositions[bookPid] = 600000
        ..finishedPids.add(bookPid);
      await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMarkFinished);
      await pressRaisedAction(tester);

      expect(repo.setPlayedCalls.last.played, isTrue);
      expect(repo.setPlayedCalls.last.finished, isTrue);
      expect(repo.setPlayedCalls.last.playCount, isNot(0));
    });

    testWidgets('the undo outlives the screen that offered it', (tester) async {
      // The toast is the shell's: it stays up while the
      // visitor walks away, so the undo has to run through the provider
      // container rather than through this row's `WidgetRef`, which is
      // dead the moment its element is disposed. The comment said so
      // before the code did.
      final repo = _repo()..playPositions[bookPid] = 600000;
      final container = await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMarkFinished);
      expect(repo.putPlayStateCalls.last.positionMs, 3600000);

      // Replace the screen; the shell's toast stays up.
      await pumpApp(
        tester,
        const BookScreen(pid: 'bk-somewhere-else'),
        container: container,
      );

      // Whatever is on screen, the write still lands.
      await pressRaisedAction(tester);
      expect(tester.takeException(), isNull);
      expect(repo.setPlayedCalls.last.positionMs, 600000);
      expect(repo.playPositions[bookPid], 600000);
    });

    testWidgets('a playing book marked finished writes no more places until '
        'the mark is undone', (tester) async {
      final repo = _repo()..playPositions[bookPid] = 600000;
      final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
      final container = await _pump(tester, repo, engine: engine);
      container.read(nowPlayingProvider.notifier).play([
        testItem(bookPid, mediaType: MediaType.audiobook, durationMs: 3600000),
      ], source: const QueueSource(kind: QueueSourceKind.book, label: 'B'));
      await tester.pumpAndSettle();
      Future<void> listen() async {
        for (var i = 0; i < 6; i++) {
          engine.advance(const Duration(seconds: 1));
          await tester.pump(const Duration(seconds: 1));
        }
      }

      await listen();
      expect(repo.playPositions[bookPid], greaterThan(600000));

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMarkFinished);
      await listen();
      expect(repo.playPositions[bookPid], 3600000);

      await pressRaisedAction(tester);
      expect(repo.finishedPids, isNot(contains(bookPid)));
      await listen();
      expect(repo.playPositions[bookPid], greaterThan(610000));
      expect(repo.playPositions[bookPid], lessThan(700000));

      container.read(queueControllerProvider.notifier).clear();
      await tester.pumpAndSettle();
    });

    testWidgets('starts the book over from zero', (tester) async {
      final repo = _repo()..playPositions[bookPid] = 600000;
      await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookStartOver);

      expect(repo.putPlayStateCalls.last.positionMs, 0);
      expect(shellMessageText(raisedMessage(tester)), 'Back to the beginning');
    });

    for (final playing in [true, false]) {
      testWidgets('moves the book ${playing ? 'playing' : 'paused'} to its '
          'start, and back on Undo', (tester) async {
        final repo = _repo()..playPositions[bookPid] = 600000;
        final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
        final container = await _pump(tester, repo, engine: engine);
        await _tap(tester, SemanticsIds.bookResume);
        engine.advance(const Duration(seconds: 1));
        if (!playing) await engine.pause();
        await tester.pumpAndSettle();

        await openOverflow(tester);
        await _tap(tester, SemanticsIds.bookStartOver);
        expect(engine.position, Duration.zero);
        expect(engine.playing, playing);
        expect(repo.playPositions[bookPid], 0);
        expect(
          shellMessageText(raisedMessage(tester)),
          'Back to the beginning',
        );

        await pressRaisedAction(tester);
        expect(engine.position, const Duration(seconds: 601));
        expect(engine.playing, playing);
        expect(repo.playPositions[bookPid], 601000);

        container.read(queueControllerProvider.notifier).clear();
        await tester.pumpAndSettle();
      });
    }

    testWidgets('undone once the book was let go puts its place back', (
      tester,
    ) async {
      final repo = _repo()..playPositions[bookPid] = 600000;
      final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
      final container = await _pump(tester, repo, engine: engine);
      await _tap(tester, SemanticsIds.bookResume);
      engine.advance(const Duration(seconds: 1));

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookStartOver);
      container.read(queueControllerProvider.notifier).clear();
      await tester.pumpAndSettle();
      expect(repo.playPositions[bookPid], 0);

      await pressRaisedAction(tester);
      expect(repo.playPositions[bookPid], 601000);
    });

    group('of a book playing on a speaker', () {
      for (final playing in [true, false]) {
        testWidgets('seeks it there while ${playing ? 'playing' : 'paused'}, '
            'and back on Undo', (tester) async {
          final repo = _repo()..playPositions[bookPid] = 600000;
          final speaker = _Speaker(repo);
          final container = await speaker.pump(tester, playing: playing);

          await openOverflow(tester);
          await _tap(tester, SemanticsIds.bookStartOver);
          expect(speaker.seeks.single, 0);
          expect(repo.putPlayStateCalls, isEmpty);
          expect(
            shellMessageText(raisedMessage(tester)),
            'Back to the beginning',
          );
          expect(
            container.read(bookResumeProvider(bookPid)).value?.positionMs,
            0,
            reason: 'the page reads the place the seek wrote',
          );

          await pressRaisedAction(tester);
          expect(speaker.seeks, hasLength(2));
          // Playing, it had moved on from its last report by the press.
          expect(
            speaker.seeks.last,
            playing ? inInclusiveRange(1200000, 1260000) : 1200000,
          );
          expect(repo.putPlayStateCalls, isEmpty);
          expect(speaker.verbs, everyElement('seek'));

          container.read(remoteSessionProvider.notifier).release();
          await tester.pumpAndSettle();
        });
      }

      testWidgets('says why the speaker refused', (tester) async {
        final repo = _repo()..playPositions[bookPid] = 600000;
        final speaker = _Speaker(repo)..refusal = 'endpoint-failed';
        final container = await speaker.pump(tester);

        await openOverflow(tester);
        await _tap(tester, SemanticsIds.bookStartOver);

        expect(repo.putPlayStateCalls, isEmpty);
        expect(
          shellMessageText(raisedMessage(tester)),
          explainError(
            AppLocalizationsEn(),
            const WaxDeckApiException(code: 'endpoint-failed', message: 'no'),
          ),
        );
        container.read(remoteSessionProvider.notifier).release();
        await tester.pumpAndSettle();
      });

      testWidgets('undone once that session is gone puts its place back', (
        tester,
      ) async {
        final repo = _repo()..playPositions[bookPid] = 600000;
        final speaker = _Speaker(repo);
        final container = await speaker.pump(tester);

        await openOverflow(tester);
        await _tap(tester, SemanticsIds.bookStartOver);
        container.read(remoteSessionProvider.notifier).release();
        await tester.pumpAndSettle();
        await pressRaisedAction(tester);

        expect(speaker.seeks, <int>[0]);
        expect(repo.playPositions[bookPid], 1200000);
      });

      testWidgets('leaves alone one that somebody else is listening to', (
        tester,
      ) async {
        final repo = _repo()..playPositions[bookPid] = 600000;
        final speaker = _Speaker(repo);
        final container = await speaker.pump(tester, mine: false);

        await openOverflow(tester);
        await _tap(tester, SemanticsIds.bookStartOver);

        expect(speaker.seeks, isEmpty);
        expect(repo.putPlayStateCalls.single.positionMs, 0);
        container.read(remoteSessionProvider.notifier).release();
        await tester.pumpAndSettle();
      });
    });

    testWidgets('an admin merges a multi-file book, asked first', (
      tester,
    ) async {
      final repo = _adminRepo(testBook(bookPid, partCount: 3));
      await _pump(tester, repo);

      await openOverflow(tester);
      expect(_byId(SemanticsIds.bookSplit), findsNothing);
      await _tap(tester, SemanticsIds.bookMerge);

      // Nothing is queued until the dialog is answered.
      expect(find.text('Merge 3 files into one?'), findsOneWidget);
      expect(repo.mergeBookCalls, isEmpty);
      await _tap(tester, SemanticsIds.bookMergeKeep);
      await _tap(tester, SemanticsIds.bookMergeConfirm);

      expect(repo.mergeBookCalls.single.pid, bookPid);
      expect(repo.mergeBookCalls.single.keepOriginals, isTrue);
      expect(raisedMessage(tester)!.actionLabel, 'Tasks');
      expect(raisedMessage(tester)!.persist, isTrue);

      // Pumped by frame: the queued merge's bar moves for as long as
      // Tasks draws it, so the tree never settles.
      raisedMessage(tester)!.onAction!();
      for (var i = 0; i < 10; i++) {
        await tester.pump(const Duration(milliseconds: 100));
      }
      expect(find.byType(TasksScreen), findsOneWidget);
      expect(pushesOn(routerOf(tester)), 0);
    });

    testWidgets('a merge left alone trashes the parts', (tester) async {
      final repo = _adminRepo(testBook(bookPid, partCount: 2));
      await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMerge);
      await _tap(tester, SemanticsIds.bookMergeConfirm);

      expect(repo.mergeBookCalls.single.keepOriginals, isFalse);
    });

    for (final (name, refusal, sentence) in [
      (
        'a copy elsewhere',
        const WaxDeckApiException(
          code: 'conflict',
          message:
              'the book has a copy, Ada/Book/part 1.m4b in the Spare library',
          statusCode: 409,
          params: {
            'reason': 'copy-elsewhere',
            'copy': 'Ada/Book/part 1.m4b',
            'library': 'Spare',
          },
        ),
        'This book has a copy at Ada/Book/part 1.m4b in the Spare library, '
            'which would be left as the book. Delete the copy, or keep the '
            'originals.',
      ),
      (
        'a merge still at work',
        const WaxDeckApiException(
          code: 'conflict',
          message: 'a merge or split of this book has not finished yet',
          statusCode: 409,
          params: {'reason': 'task-running', 'task': 'tk-1'},
        ),
        'A merge or split of this is still at work. Try again once it has '
            'finished.',
      ),
      (
        'a merge or split that stopped and waits in Tasks',
        const WaxDeckApiException(
          code: 'conflict',
          message:
              'a merge or split of this book stopped and needs attention: '
              'clear it in Tasks, then try again',
          statusCode: 409,
          params: {'reason': 'task-parked', 'task': 'tk-1'},
        ),
        'An earlier merge or split of this stopped and needs attention. '
            'Clear it in Tasks, then try again.',
      ),
      (
        'a folder the server cannot write',
        const WaxDeckApiException(
          code: 'storage-unwritable',
          message: 'the library folder refused the write: permission denied',
          statusCode: 409,
        ),
        "The server cannot write to that library's folder, so nothing was "
            "changed. Check the folder's ownership and permissions.",
      ),
    ]) {
      testWidgets('a merge refused for $name says why in the app\'s words', (
        tester,
      ) async {
        final repo = _adminRepo(testBook(bookPid, partCount: 2));
        await _pump(tester, repo);

        await openOverflow(tester);
        await _tap(tester, SemanticsIds.bookMerge);
        repo.toolError = refusal;
        await _tap(tester, SemanticsIds.bookMergeConfirm);
        repo.toolError = null;

        expect(shellMessageText(raisedMessage(tester)), sentence);
        expect(repo.mergeBookCalls, isEmpty);
      });
    }

    testWidgets('a merge refused while another is at work leads to the '
        'Tasks screen; other refusals offer nothing', (tester) async {
      final repo = _adminRepo(testBook(bookPid, partCount: 2));
      await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMerge);
      repo.toolError = const WaxDeckApiException(
        code: 'conflict',
        message: 'the book has a copy, Ada/Book/part 1.m4b',
        statusCode: 409,
        params: {'reason': 'copy-elsewhere', 'copy': 'Ada/Book/part 1.m4b'},
      );
      await _tap(tester, SemanticsIds.bookMergeConfirm);
      expect(raisedMessage(tester)!.actionLabel, isNull);
      expect(raisedMessage(tester)!.onAction, isNull);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMerge);
      repo.toolError = const WaxDeckApiException(
        code: 'conflict',
        message: 'a merge or split of this book has not finished yet',
        statusCode: 409,
        params: {'reason': 'task-running', 'task': 'tk-1'},
      );
      await _tap(tester, SemanticsIds.bookMergeConfirm);
      repo.toolError = null;

      final message = raisedMessage(tester)!;
      expect(message.actionLabel, 'Tasks');
      expect(message.actionSemanticsId, SemanticsIds.openTasks);
      await pressRaisedAction(tester);
      expect(find.byType(TasksScreen), findsOneWidget);
      expect(
        pushesOn(routerOf(tester)),
        0,
        reason: 'Tasks is gone to, not pushed over the book',
      );
    });

    testWidgets('a merge refused for a parked task leads to Tasks too', (
      tester,
    ) async {
      final repo = _adminRepo(testBook(bookPid, partCount: 2));
      await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMerge);
      repo.toolError = const WaxDeckApiException(
        code: 'conflict',
        message: 'a merge or split of this book stopped and needs attention',
        statusCode: 409,
        params: {'reason': 'task-parked', 'task': 'tk-1'},
      );
      await _tap(tester, SemanticsIds.bookMergeConfirm);
      repo.toolError = null;

      final message = raisedMessage(tester)!;
      expect(message.actionLabel, 'Tasks');
      expect(message.actionSemanticsId, SemanticsIds.openTasks);
    });

    testWidgets('an admin splits a single-file book with chapters', (
      tester,
    ) async {
      final repo = _adminRepo(
        testBook(
          bookPid,
          chapters: const [
            ChapterMark(index: 0, title: 'One', startMs: 0),
            ChapterMark(index: 1, title: 'Two', startMs: 600000),
          ],
        ),
      );
      await _pump(tester, repo);

      await openOverflow(tester);
      expect(_byId(SemanticsIds.bookMerge), findsNothing);
      await _tap(tester, SemanticsIds.bookSplit);

      expect(find.text('Split at 2 chapters?'), findsOneWidget);
      expect(repo.splitBookCalls, isEmpty);
      await _tap(tester, SemanticsIds.bookSplitKeep);
      await _tap(tester, SemanticsIds.bookSplitConfirm);

      expect(repo.splitBookCalls.single.pid, bookPid);
      expect(repo.splitBookCalls.single.keepOriginals, isTrue);
    });

    testWidgets('split is hidden for a one-chapter book', (tester) async {
      final repo = _adminRepo(
        testBook(
          bookPid,
          chapters: const [ChapterMark(index: 0, title: 'One', startMs: 0)],
        ),
      );
      await _pump(tester, repo);

      await openOverflow(tester);
      // A split needs a mark inside the book to cut at.
      expect(find.text('Split at chapters'), findsNothing);
      expect(_byId(SemanticsIds.bookSplit), findsNothing);
    });

    // Parked is an end too: the task will not move again, so what it left
    // of the book is read as it stands.
    for (final ending in ['done', 'parked']) {
      testWidgets('the book is read again when its merge ends $ending', (
        tester,
      ) async {
        final repo = _adminRepo(testBook(bookPid, partCount: 3));
        await _pump(tester, repo);
        expect(find.textContaining('3 parts'), findsOneWidget);

        await openOverflow(tester);
        await _tap(tester, SemanticsIds.bookMerge);
        await _tap(tester, SemanticsIds.bookMergeConfirm);

        // The task ends on the server, the book is one file now, and the
        // task list hears of it.
        final queued = repo.toolTasksById.values.single;
        repo.books[bookPid] = testBook(bookPid, partCount: 1);
        repo.toolTasksById[queued.id] = ToolTask(
          id: queued.id,
          type: queued.type,
          state: ending,
          itemPid: bookPid,
          resultPids: ending == 'done' ? const [bookPid] : const [],
          createdAt: queued.createdAt,
        );
        ProviderScope.containerOf(tester.element(find.byType(BookScreen)))
            .invalidate(toolTasksProvider);
        await tester.pumpAndSettle();

        expect(find.textContaining(' parts'), findsNothing);
      });
    }

    // Cleared by another administrator, pruned, or pushed past the first
    // page: nothing more will say the task ended, so its leaving is the
    // end the book is read again for.
    testWidgets('the book is read again when its merge leaves the task list '
        'unfinished', (tester) async {
      final repo = _adminRepo(testBook(bookPid, partCount: 3));
      await _pump(tester, repo);
      expect(find.textContaining('3 parts'), findsOneWidget);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMerge);
      await _tap(tester, SemanticsIds.bookMergeConfirm);

      final queued = repo.toolTasksById.values.single;
      repo.books[bookPid] = testBook(bookPid, partCount: 1);
      repo.toolTasksById.remove(queued.id);
      ProviderScope.containerOf(tester.element(find.byType(BookScreen)))
          .invalidate(toolTasksProvider);
      await tester.pumpAndSettle();

      expect(find.textContaining(' parts'), findsNothing);
    });

    testWidgets('the task list is not kept live once the book screen is '
        'gone', (tester) async {
      final repo = _TaskListings(testBook(bookPid, partCount: 3));
      final showing = ValueNotifier(true);
      addTearDown(showing.dispose);
      await pumpApp(
        tester,
        ValueListenableBuilder<bool>(
          valueListenable: showing,
          builder: (context, show, _) =>
              show ? const BookScreen(pid: bookPid) : const SizedBox.shrink(),
        ),
        container: appContainer(repo: repo),
      );
      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMerge);
      await _tap(tester, SemanticsIds.bookMergeConfirm);
      final container = ProviderScope.containerOf(
        tester.element(find.byType(BookScreen)),
      );
      // Live while the screen waits on the merge.
      final whileUp = repo.listings;
      container.invalidate(toolTasksProvider);
      await tester.pumpAndSettle();
      expect(repo.listings, whileUp + 1);

      // The merge is still at work as the reader leaves the book.
      showing.value = false;
      await tester.pumpAndSettle();
      final before = repo.listings;
      container.invalidate(toolTasksProvider);
      await tester.pumpAndSettle();

      expect(repo.listings, before);
    });

    testWidgets('a holder of the delete right deletes the book', (
      tester,
    ) async {
      final repo = _adminRepo(testBook(bookPid, partCount: 2))
        ..libraryItems.add(testItem(bookPid));
      await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.itemMenuDelete);
      expect(repo.deleteItemsCalls.single.pids, [bookPid]);
      expect(repo.deleteItemsCalls.single.dryRun, isTrue);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.itemDeleteConfirm),
      );
      await tester.pumpAndSettle();

      expect(repo.deleteItemsCalls.last.dryRun, isFalse);
      expect(
        find.byType(BookScreen),
        findsNothing,
        reason: 'the book is gone; the screen leaves for the hub',
      );
    });

    testWidgets('a book a file of which stayed keeps its screen', (
      tester,
    ) async {
      final repo = _adminRepo(testBook(bookPid, partCount: 2))
        ..libraryItems.add(testItem(bookPid))
        ..deleteItemsFailed = 1;
      await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.itemMenuDelete);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.itemDeleteConfirm),
      );
      await tester.pumpAndSettle();

      expect(repo.deleteItemsCalls.last.dryRun, isFalse);
      expect(
        find.byType(BookScreen),
        findsOneWidget,
        reason: 'a part stayed, so the book did',
      );
    });

    testWidgets('an admin folds a split series into another spelling', (
      tester,
    ) async {
      const loser = 'sr-01JZX5N8QW3F4V9T2B7KDLOSER1';
      const survivor = 'sr-01JZX5N8QW3F4V9T2B7KDSURVIV';
      final repo =
          _adminRepo(
              testBook(bookPid, series: 'Harbour Chronicles', seriesPid: loser),
            )
            ..bookSeries.addAll(const <BookSeries>[
              BookSeries(pid: loser, name: 'Harbour Chronicles', bookCount: 1),
              BookSeries(
                pid: survivor,
                name: 'Harbor Chronicles',
                bookCount: 4,
              ),
            ]);
      final container = await openPushed(
        tester,
        const BookScreen(pid: bookPid),
        repo,
      );
      // Refused the other way round before.
      keepProblems(container, ShellChannel.seriesMerge, [survivor]);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.seriesMerge);

      // The book's own series is the loser, so it is not offered as a
      // target: merging a thing into itself is not a choice.
      expect(_byId(SemanticsIds.seriesMergeTarget(loser)), findsNothing);
      await _tap(tester, SemanticsIds.seriesMergeTarget(survivor));

      final call = repo.mergeDuplicatesCalls.single;
      expect(call.entityType, 'series');
      expect(call.survivorPid, survivor);
      expect(call.loserPids, [loser]);
      expect(bellRows(container).where((row) => row.problem), isEmpty);
    });

    testWidgets('someone who may edit the book turns it back into music', (
      tester,
    ) async {
      final repo = _repo();
      await _pump(tester, repo);

      await openOverflow(tester);
      await tester.tap(find.text('Treat as music').last);
      await tester.pumpAndSettle();
      expect(find.text('Make this music?'), findsOneWidget);
      await tester.tap(_byId(SemanticsIds.kindConfirm));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 500));
      await tester.pumpAndSettle();

      expect(repo.setKindCalls.single.pids, [bookPid]);
      expect(repo.setKindCalls.single.mediaType, 'music');
      expect(
        find.byType(BookScreen),
        findsNothing,
        reason: 'the book is gone; the screen leaves for its tracks',
      );
    });

    testWidgets('a listener who may not edit it is not offered music', (
      tester,
    ) async {
      await _pump(
        tester,
        _repo()
          ..sessionState = testListenerSession()
          ..mayCurateItems = false,
      );
      await openOverflow(tester);
      expect(find.text('Treat as music'), findsNothing);
    });

    for (final (name, streaming) in [
      (
        'runs without one',
        const ServerStreaming(configured: false, connected: false),
      ),
      (
        'cannot reach it',
        const ServerStreaming(configured: true, connected: false),
      ),
    ]) {
      testWidgets('merge is hidden while the server $name', (tester) async {
        final repo = _adminRepo(testBook(bookPid, partCount: 3))
          ..serverStreaming = streaming;
        await _pump(tester, repo);

        await openOverflow(tester);
        expect(_byId(SemanticsIds.bookMerge), findsNothing);
        expect(find.text('Edit metadata'), findsOneWidget);
      });

      testWidgets('split is hidden while the server $name', (tester) async {
        final repo = _adminRepo(_splittableBook())..serverStreaming = streaming;
        await _pump(tester, repo);

        await openOverflow(tester);
        expect(_byId(SemanticsIds.bookSplit), findsNothing);
        expect(find.text('Edit metadata'), findsOneWidget);
      });
    }

    const runsFileTools = ServerStreaming(
      configured: true,
      connected: true,
      fileTools: true,
    );

    testWidgets('merge is offered while the engine runs the file tools', (
      tester,
    ) async {
      final repo = _adminRepo(testBook(bookPid, partCount: 3))
        ..serverStreaming = runsFileTools;
      await _pump(tester, repo);

      await openOverflow(tester);
      expect(_byId(SemanticsIds.bookMerge), findsOneWidget);
    });

    testWidgets('split is offered while the engine runs the file tools', (
      tester,
    ) async {
      final repo = _adminRepo(_splittableBook())
        ..serverStreaming = runsFileTools;
      await _pump(tester, repo);

      await openOverflow(tester);
      expect(_byId(SemanticsIds.bookSplit), findsOneWidget);
    });

    testWidgets('a merge refused while the engine is away says so', (
      tester,
    ) async {
      final repo = _adminRepo(testBook(bookPid, partCount: 2));
      await _pump(tester, repo);

      await openOverflow(tester);
      await _tap(tester, SemanticsIds.bookMerge);
      repo.toolError = const WaxDeckApiException(
        code: 'feature-unavailable',
        message:
            'book merging needs the streaming engine, which is not '
            'reachable right now',
        statusCode: 503,
        params: {'feature': 'streaming-engine'},
      );
      await _tap(tester, SemanticsIds.bookMergeConfirm);
      repo.toolError = null;

      expect(
        shellMessageText(raisedMessage(tester)),
        'The streaming engine is not reachable right now. Originals still '
        'play. Transcoding, voice boost, merging or splitting files, and '
        'gapless or crossfade in browsers and on cast speakers wait for it.',
      );
    });

    testWidgets('the file tools are hidden from a listener', (tester) async {
      await _pump(
        tester,
        _repo()
          ..sessionState = testListenerSession()
          ..books[bookPid] = testBook(bookPid, partCount: 3),
      );

      await openOverflow(tester);
      expect(find.text('Merge into one chaptered file'), findsNothing);
      expect(find.text('Edit metadata'), findsNothing);
      expect(_byId(SemanticsIds.itemMenuDelete), findsNothing);
      // The position verbs are everyone's.
      expect(find.text('Mark finished'), findsOneWidget);
    });
  });

  // The sheet lies over the page the shell draws its bar on.
  group('what the settings sheet says for itself', () {
    final en = AppLocalizationsEn();
    const refusal = WaxDeckApiException(
      code: 'internal',
      message: 'boom',
      statusCode: 500,
    );
    Finder sheet() => find.byType(BookSettingsSheet);
    final save = _byId(SemanticsIds.bookSettingsSave);

    Future<ProviderContainer> open(
      WidgetTester tester,
      FakeRepository repo,
    ) async {
      tester.view.physicalSize = const Size(400, 800);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final container = await _pump(tester, repo);
      await _tap(tester, SemanticsIds.bookSettingsOpen);
      return container;
    }

    testWidgets('a refused save, until the next try', (tester) async {
      final repo = _repo()
        ..sessionState = testListenerSession()
        ..putBookSettingsError = refusal;
      final container = await open(tester, repo);
      final raised = <ShellMessage>[];
      final heard = container.listen(shellMessagesProvider, (_, next) {
        if (next != null) raised.add(next);
      });
      addTearDown(heard.close);

      await tester.tap(save);
      await tester.pumpAndSettle();
      final said = explainError(en, refusal);
      expectSaidIn(tester, sheet(), said);
      expect(raised, isEmpty);

      repo
        ..putBookSettingsError = null
        ..putBookSettingsGate = Completer<void>();
      await tester.tap(save);
      await tester.pump();
      expect(find.text(said), findsNothing);
      repo.putBookSettingsGate!.complete();
      await tester.pumpAndSettle();
      expect(sheet(), findsNothing);
    });

    testWidgets('a refusal that lands once it was dismissed is on the bell', (
      tester,
    ) async {
      final repo = _repo()
        ..sessionState = testListenerSession()
        ..putBookSettingsError = refusal
        ..putBookSettingsGate = Completer<void>();
      final container = await open(tester, repo);
      await tester.tap(save);
      await tester.pump();

      Navigator.of(tester.element(sheet())).pop();
      await tester.pumpAndSettle();
      repo.putBookSettingsGate!.complete();
      await tester.pumpAndSettle();

      expect(reportedOnBell(container), [
        '${explainError(en, refusal)}\nThere And Back Again',
      ]);
    });
  });
}

const _adminSession = SessionState(
  authenticated: true,
  user: WaxDeckUser(
    id: 'us-01JZX5N8QW3F4V9T2B7KDEXAMPLE',
    username: 'admin',
    roles: ['admin'],
  ),
);

FakeRepository _adminRepo(BookDetail book) =>
    FakeRepository(sessionState: _adminSession)..books[bookPid] = book;
