import 'dart:async';
import 'dart:typed_data';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/artwork/artwork_store.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/books/book_bucket_screen.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/stats/share_card_export.dart';
import 'package:waxdeck/src/stats/share_cards.dart';
import 'package:waxdeck/src/stats/year_in_review_screen.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'sheet_notes.dart';
import 'wax_finders.dart';

/// Keeps whatever it is handed, so a test can read the card back.
class _FakeExporter implements ShareCardExporter {
  _FakeExporter({
    this.canExport = true,
    this.outcome = const ShareCardSaved('Downloads'),
  });

  @override
  final bool canExport;

  /// What the next export comes to, once [gate] opens.
  ShareCardOutcome outcome;
  Completer<void>? gate;

  final List<({List<int> png, String fileName})> exports = [];

  @override
  Future<ShareCardOutcome> export({
    required List<int> png,
    required String fileName,
    required String subject,
  }) async {
    exports.add((png: png, fileName: fileName));
    await gate?.future;
    return outcome;
  }
}

/// The width and height a PNG declares in its IHDR, which is the only
/// part of it this test cares about: the card's whole promise is that it
/// comes out at the size the format names, whatever device drew it.
(int, int) _pngSize(List<int> png) {
  int at(int offset) =>
      (png[offset] << 24) |
      (png[offset + 1] << 16) |
      (png[offset + 2] << 8) |
      png[offset + 3];
  return (at(16), at(20));
}

ProviderContainer _container(
  FakeRepository repo, {
  ShareCardExporter? exporter,
  ArtworkStore? artwork,
}) => appContainer(
  repo: repo,
  artwork: artwork,
  extra: [
    if (exporter != null) shareCardExporterProvider.overrideWithValue(exporter),
  ],
);

/// The recap screen over [container], settled.
Future<void> _pump(WidgetTester tester, ProviderContainer container) async {
  await pumpApp(
    tester,
    const YearInReviewScreen(),
    container: container,
    routed: false,
  );
}

/// A one-pixel opaque PNG, so a cover is really fetched, really decoded,
/// and really painted into the captured frame. The card's whole
/// artwork story is "decoded before the frame", and a fake that skips
/// the decode would prove none of it.
final _onePixelPng = Uint8List.fromList(<int>[
  0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, //
  0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
  0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
  0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
  0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41,
  0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
  0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
  0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
  0x44, 0xae, 0x42, 0x60, 0x82,
]);

YearInReview _recap(int year) => YearInReview(
  year: year,
  timezone: 'UTC',
  totalMs: 2 * 3600000,
  sessions: 10,
  distinctItems: 5,
  newInLibrary: 3,
  timeSavedMs: 60000,
  longestStreakDays: 4,
  byMonth: [
    for (var month = 1; month <= 12; month++)
      MonthListening(month: month, ms: month * 60000, sessions: month),
  ],
  topArtists: const [TopEntry(name: 'The Bree Trio', plays: 12, ms: 7200000)],
  topTracks: const [
    TopEntry(name: 'Prancing Pony Blues', plays: 9, ms: 3600000),
  ],
);

/// Five top artists: three with covers, one without, one past the
/// widest card's room.
YearInReview _recapWithCovers(int year) => YearInReview(
  year: year,
  timezone: 'UTC',
  totalMs: 2 * 3600000,
  sessions: 10,
  distinctItems: 5,
  newInLibrary: 3,
  timeSavedMs: 60000,
  longestStreakDays: 4,
  byMonth: [
    for (var month = 1; month <= 12; month++)
      MonthListening(month: month, ms: month * 60000, sessions: month),
  ],
  topArtists: const <TopEntry>[
    TopEntry(name: 'The Bree Trio', artUrl: '/art/ar-1', plays: 12, ms: 720000),
    TopEntry(name: 'Bombadil', artUrl: '/art/ar-2', plays: 9, ms: 540000),
    TopEntry(name: 'Gaffer', plays: 7, ms: 420000),
    TopEntry(name: 'Rosie', plays: 5, ms: 300000),
    TopEntry(name: 'Fatty', plays: 3, ms: 180000),
    TopEntry(name: 'Lobelia', artUrl: '/art/ar-4', plays: 1, ms: 60000),
  ],
  topTracks: const [
    TopEntry(name: 'Prancing Pony Blues', plays: 9, ms: 3600000),
  ],
);

/// A recap with podcast and audiobook listening ranked beside the music.
YearInReview _recapWithBooks(int year) => YearInReview(
  year: year,
  timezone: 'UTC',
  totalMs: 2 * 3600000,
  sessions: 10,
  distinctItems: 5,
  newInLibrary: 3,
  timeSavedMs: 60000,
  longestStreakDays: 4,
  byMonth: [
    for (var month = 1; month <= 12; month++)
      MonthListening(month: month, ms: month * 60000, sessions: month),
  ],
  topArtists: const [TopEntry(name: 'The Bree Trio', plays: 12, ms: 7200000)],
  topShows: const [
    TopEntry(name: 'Pipeweed Economics', pid: 'pc-1', plays: 3, ms: 1800000),
  ],
  topBooks: const [
    TopEntry(name: 'The Long Dark', pid: 'bk-1', plays: 4, ms: 5400000),
  ],
  topAuthors: const [
    TopEntry(name: 'Night Writer', pid: 'ar-2', plays: 4, ms: 5400000),
  ],
);

void main() {
  testWidgets('the recap ranks books and authors after the shows', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(800, 2400));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    final repo = FakeRepository()
      ..yearInReview = _recapWithBooks(DateTime.now().year);
    await _pump(tester, _container(repo));

    double top(String text) => tester.getTopLeft(find.text(text)).dy;
    expect(find.text('Top books'), findsOneWidget);
    expect(find.text('Top authors'), findsOneWidget);
    expect(top('Top shows'), lessThan(top('Top books')));
    expect(top('Top books'), lessThan(top('Top authors')));
    expect(find.text('The Long Dark'), findsOneWidget);
    expect(find.text('Night Writer'), findsOneWidget);

    // Each list's rows carry ids named for the list, so these four lists'
    // first rows answer four ids, not one id four times.
    for (final kind in const ['artists', 'shows', 'books', 'authors']) {
      expect(
        find.bySemanticsIdentifier(SemanticsIds.yirTopEntry(kind, 0)),
        findsOneWidget,
        reason: kind,
      );
    }
    expect(find.bySemanticsIdentifier(SemanticsIds.topEntry(0)), findsNothing);
  });

  testWidgets('a recap with no audiobook listening has no book lists', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(800, 2400));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    final repo = FakeRepository()..yearInReview = _recap(DateTime.now().year);
    await _pump(tester, _container(repo));

    expect(find.text('Top artists'), findsOneWidget);
    expect(find.text('Top books'), findsNothing);
    expect(find.text('Top authors'), findsNothing);
  });

  testWidgets('a recap row opens what it names', (tester) async {
    await tester.binding.setSurfaceSize(const Size(800, 2400));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    final repo = FakeRepository()
      ..yearInReview = _recapWithBooks(DateTime.now().year);
    await pumpApp(
      tester,
      const YearInReviewScreen(),
      container: _container(repo),
    );

    await tester.tap(find.text('Night Writer'));
    await tester.pumpAndSettle();

    // An author is a person credited on books: their books, drilled by
    // the author dimension, not the music artist page.
    expect(find.byType(BookBucketScreen), findsOneWidget);
    expect(repo.facetDrills, contains(('author', '2')));
  });

  testWidgets('renders the personal recap with totals and top lists', (
    tester,
  ) async {
    final repo = FakeRepository()..yearInReview = _recap(DateTime.now().year);
    await _pump(tester, _container(repo));

    expect(
      find.descendant(
        of: find.byKey(const Key('yir-total')),
        matching: find.text('2h 0m'),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: find.byKey(const Key('yir-streak')),
        matching: find.text('4 days'),
      ),
      findsOneWidget,
    );
    expect(find.byKey(const Key('yir-month-chart')), findsOneWidget);
    expect(find.text('The Bree Trio'), findsOneWidget);
    expect(find.text('Prancing Pony Blues'), findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  testWidgets('a recap that failed draws its retry busy while it retries', (
    tester,
  ) async {
    final repo = _RecapDown();
    await mountApp(
      tester,
      const YearInReviewScreen(),
      container: _container(repo),
      routed: false,
    );
    await tester.pump();
    // Past the first retry's delay: the read is loading again.
    await tester.pump(const Duration(seconds: 1));
    await tester.pump();

    // The house failure card, titled for the recap.
    expect(find.text('Could not load the recap'), findsOneWidget);
    final retry = find.widgetWithText(WaxButton, 'Try again');
    expect(retry, findsOneWidget);
    expect(tester.widget<WaxButton>(retry).busy, isTrue);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('the recap ghost fits a short window', (tester) async {
    tester.view.physicalSize = const Size(360, 300);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final repo = FakeRepository()..yearInReview = _recap(DateTime.now().year);
    await mountApp(
      tester,
      const YearInReviewScreen(),
      container: _container(repo),
      routed: false,
    );
    expect(find.byType(SkeletonShapes), findsOneWidget);
    expect(tester.takeException(), isNull);
    // Within the window's width, under the bar rather than behind it.
    final ghost = tester.getRect(find.byType(SkeletonShapes));
    expect(ghost.left, greaterThanOrEqualTo(0));
    expect(ghost.right, lessThanOrEqualTo(360));
    expect(
      ghost.top,
      greaterThanOrEqualTo(tester.getRect(find.byType(AppBar)).bottom),
    );
    await tester.pumpAndSettle();
  });

  testWidgets('the recap waits behind a ghost of its list', (tester) async {
    final repo = FakeRepository()..yearInReview = _recap(DateTime.now().year);
    await mountApp(
      tester,
      const YearInReviewScreen(),
      container: _container(repo),
      routed: false,
    );
    expect(find.byType(SkeletonShapes), findsOneWidget);

    await tester.pumpAndSettle();
    expect(find.byType(SkeletonShapes), findsNothing);
    expect(find.byKey(const Key('yir-month-chart')), findsOneWidget);
  });

  testWidgets('a year with more than one medium draws its split', (
    tester,
  ) async {
    final year = DateTime.now().year;
    final repo = FakeRepository()
      ..yearInReview = _recap(year).withMedia(const <MediaTypeListening>[
        MediaTypeListening(
          mediaType: StatsMediaType.music,
          ms: 5400000,
          sessions: 8,
        ),
        MediaTypeListening(
          mediaType: StatsMediaType.podcast,
          ms: 1800000,
          sessions: 2,
        ),
      ]);
    await _pump(tester, _container(repo));

    final split = find.byKey(const Key('yir-media-split'));
    expect(split, findsOneWidget);
    // Under the figures and over the months, as on the stats screen.
    expect(
      tester.getTopLeft(split).dy,
      lessThan(tester.getTopLeft(find.byKey(const Key('yir-month-chart'))).dy),
    );
    expect(
      tester.getTopLeft(split).dy,
      greaterThan(tester.getTopLeft(find.byKey(const Key('yir-total'))).dy),
    );
  });

  testWidgets('a year in one medium draws no split', (tester) async {
    final year = DateTime.now().year;
    final repo = FakeRepository()
      ..yearInReview = _recap(year).withMedia(const <MediaTypeListening>[
        MediaTypeListening(
          mediaType: StatsMediaType.music,
          ms: 7200000,
          sessions: 10,
        ),
        // A listen recorded with no time on it is no share.
        MediaTypeListening(
          mediaType: StatsMediaType.podcast,
          ms: 0,
          sessions: 1,
        ),
      ]);
    await _pump(tester, _container(repo));

    expect(find.byKey(const Key('yir-media-split')), findsNothing);
  });

  testWidgets('the chevrons step the year and refetch', (tester) async {
    final thisYear = DateTime.now().year;
    final repo = FakeRepository()..yearInReview = _recap(thisYear);
    await _pump(tester, _container(repo));

    expect(repo.yearInReviewCalls.last, thisYear);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.yirPrevYear));
    await tester.pumpAndSettle();

    expect(find.text('${thisYear - 1}'), findsOneWidget);
    expect(repo.yearInReviewCalls.last, thisYear - 1);
  });

  testWidgets('the server toggle shows the server-wide recap', (tester) async {
    final thisYear = DateTime.now().year;
    final repo = FakeRepository()
      ..yearInReview = _recap(thisYear)
      ..serverYearInReview = ServerYearInReview(
        year: thisYear,
        participants: 4,
        totalMs: 3600000,
        sessions: 100,
        topArtists: const [
          TopEntry(name: 'Weathertop Quartet', plays: 40, ms: 3600000),
        ],
      );
    await _pump(tester, _container(repo));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.yirServer));
    await tester.pumpAndSettle();

    expect(repo.serverYearInReviewCalls.last, thisYear);
    expect(
      find.descendant(
        of: find.byKey(const Key('yir-participants')),
        matching: find.text('4'),
      ),
      findsOneWidget,
    );
    expect(find.text('listeners counted in'), findsOneWidget);
    expect(find.text('Weathertop Quartet'), findsOneWidget);
  });

  testWidgets('an all-zero year says nothing played', (tester) async {
    // No canned recap: the fake answers an all-zero year.
    final repo = FakeRepository();
    await _pump(tester, _container(repo));

    expect(find.byKey(const Key('yir-nothing-played')), findsOneWidget);
    expect(find.text('Nothing played this year'), findsOneWidget);
    // Nothing to put on a card either.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.shareCardOpen),
      findsNothing,
    );
  });

  testWidgets('the recap exports a card at its declared pixel size', (
    tester,
  ) async {
    // Tall enough for the sheet to hold both previews without the
    // horizontal list clipping the one under test.
    tester.view.physicalSize = const Size(900, 1800);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);

    final repo = FakeRepository()..yearInReview = _recap(DateTime.now().year);
    final exporter = _FakeExporter();
    final container = _container(repo, exporter: exporter);
    await _pump(tester, container);

    final door = find.bySemanticsIdentifier(SemanticsIds.shareCardOpen);
    await tester.ensureVisible(door);
    await tester.pumpAndSettle();
    await tester.tap(door);
    await tester.pumpAndSettle();

    // The privacy note rides an info glyph; the shapes carry no blurb.
    expect(infoTipContaining('never sent anywhere'), findsOneWidget);
    expect(find.textContaining('never sent anywhere'), findsNothing);
    expect(find.text('For a full-screen story'), findsNothing);
    expect(find.text('For a post or a message'), findsNothing);

    // Both shapes are offered, drawn as they will export.
    for (final format in ShareCardFormat.values) {
      expect(
        find.bySemanticsIdentifier(SemanticsIds.shareCardPreview(format.name)),
        findsOneWidget,
      );
    }

    // Through runAsync: `toImage` is real raster work and the fake
    // clock never lets it complete. Polled, like the share-intake test.
    await tester.runAsync(() async {
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.shareCardExport('square')),
      );
      for (var waited = 0; waited < 5000; waited += 10) {
        await tester.pump();
        if (exporter.exports.isNotEmpty) break;
        await Future<void>.delayed(const Duration(milliseconds: 10));
      }
    });

    expect(exporter.exports, hasLength(1));
    expect(
      exporter.exports.single.fileName,
      'waxdeck-${DateTime.now().year}-square.png',
    );
    // At the format's own pixel size, not the preview's: the boundary
    // wraps the card's own 1080-wide layout and the shrinking is a
    // transform above it.
    expect(_pngSize(exporter.exports.single.png), (1080, 1080));
    await tester.pumpAndSettle();
    // In the sheet: a bar on the page under it would go unread.
    expectSaidIn(tester, find.byType(BottomSheet), 'Saved to Downloads');
    expect(container.read(shellMessagesProvider), isNull);
  });

  group('what the card sheet says for itself', () {
    final exportSquare = SemanticsIds.shareCardExport('square');

    Future<ProviderContainer> open(
      WidgetTester tester,
      _FakeExporter exporter,
    ) async {
      tester.view.physicalSize = const Size(400, 800);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final repo = FakeRepository(sessionState: testListenerSession())
        ..yearInReview = _recap(DateTime.now().year);
      final container = _container(repo, exporter: exporter);
      // A bell row is a signed-in visitor's.
      await container.read(authControllerProvider.future);
      await _pump(tester, container);
      final door = find.bySemanticsIdentifier(SemanticsIds.shareCardOpen);
      await tester.ensureVisible(door);
      await tester.pumpAndSettle();
      await tester.tap(door);
      await tester.pumpAndSettle();
      return container;
    }

    /// Taps the square export and waits out the raster work.
    Future<void> export(WidgetTester tester, _FakeExporter exporter) async {
      final before = exporter.exports.length;
      final button = find.bySemanticsIdentifier(exportSquare);
      await tester.ensureVisible(button);
      await tester.pumpAndSettle();
      await tester.runAsync(() async {
        await tester.tap(button);
        for (var waited = 0; waited < 5000; waited += 10) {
          await tester.pump();
          if (exporter.exports.length > before) break;
          await Future<void>.delayed(const Duration(milliseconds: 10));
        }
      });
    }

    testWidgets('why a card was not kept, until the next try', (tester) async {
      final exporter = _FakeExporter(
        outcome: const ShareCardFailed(ShareCardFailure.noDestination),
      );
      final container = await open(tester, exporter);
      final said = AppLocalizationsEn().statsCardNoDestination;

      await export(tester, exporter);
      await tester.pumpAndSettle();
      expectSaidIn(tester, find.byType(BottomSheet), said);
      expect(container.read(shellMessagesProvider), isNull);

      exporter
        ..outcome = const ShareCardShared()
        ..gate = Completer<void>();
      await export(tester, exporter);
      expect(find.text(said), findsNothing);
      exporter.gate!.complete();
      await tester.pumpAndSettle();
      expectSaidIn(
        tester,
        find.byType(BottomSheet),
        AppLocalizationsEn().statsCardShared,
      );
    });

    testWidgets('a failure that lands once it was dismissed is on the bell', (
      tester,
    ) async {
      final exporter = _FakeExporter(
        outcome: const ShareCardFailed(ShareCardFailure.writeFailed),
      )..gate = Completer<void>();
      final container = await open(tester, exporter);
      await export(tester, exporter);

      Navigator.of(tester.element(find.byType(BottomSheet))).pop();
      await tester.pump(const Duration(seconds: 1));
      exporter.gate!.complete();
      await tester.pumpAndSettle();

      expect(reportedOnBell(container), [
        '${AppLocalizationsEn().statsCardExportFailed}\nShare cards: Square',
      ]);
    });
  });

  // The card used to be names alone, with `TopEntry.artUrl` arriving on
  // the wire and being dropped on the floor.
  testWidgets('covers are fetched on open and exported in the frame', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..yearInReview = _recapWithCovers(DateTime.now().year);
    final artwork = FakeArtworkStore()
      ..bytes['/art/ar-1'] = _onePixelPng
      ..bytes['/art/ar-2'] = _onePixelPng;
    final exporter = _FakeExporter();
    final container = _container(repo, exporter: exporter, artwork: artwork);

    await tester.runAsync(() async {
      await _pump(tester, container);

      final door = find.bySemanticsIdentifier(SemanticsIds.shareCardOpen);
      await tester.ensureVisible(door);
      await tester.pumpAndSettle();
      await tester.tap(door);
      await tester.pumpAndSettle();

      // Asked for on open, at one rung, once each - the preview is the
      // export, so waiting for the button would show a card the export
      // did not match.
      for (var waited = 0; waited < 5000; waited += 10) {
        await tester.pump();
        if (artwork.byteRequests.length >= 2) break;
        await Future<void>.delayed(const Duration(milliseconds: 10));
      }
      expect(
        artwork.byteRequests.map((r) => r.url),
        containsAll(<String>['/art/ar-1', '/art/ar-2']),
      );
      // The artist with no cover is never asked about, and the fourth
      // is past what even the story shape draws.
      expect(
        artwork.byteRequests.map((r) => r.url),
        isNot(contains('/art/ar-4')),
      );

      // Both shapes export at their own size with the covers painted -
      // the story's fixed 1920 has to absorb five cover rows, which is
      // the shape that could overflow.
      for (final format in ShareCardFormat.values) {
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.shareCardExport(format.name)),
        );
        for (var waited = 0; waited < 5000; waited += 10) {
          await tester.pump();
          if (exporter.exports.any((e) => e.fileName.contains(format.name))) {
            break;
          }
          await Future<void>.delayed(const Duration(milliseconds: 10));
        }
      }
    });

    expect(exporter.exports, hasLength(2));
    for (final format in ShareCardFormat.values) {
      final png = exporter.exports
          .firstWhere((e) => e.fileName.contains(format.name))
          .png;
      expect(_pngSize(png), (
        format.size.width.toInt(),
        format.size.height.toInt(),
      ));
    }
    expect(tester.takeException(), isNull);
  });

  // An artist entity and a name group can show one name: each row keeps
  // its own picture.
  testWidgets('two entries of one name draw their own covers', (tester) async {
    final first = Uint8List.fromList(_onePixelPng);
    final second = Uint8List.fromList(_onePixelPng);
    final repo = FakeRepository()
      ..yearInReview = YearInReview(
        year: DateTime.now().year,
        timezone: 'UTC',
        totalMs: 2 * 3600000,
        sessions: 10,
        distinctItems: 5,
        newInLibrary: 3,
        timeSavedMs: 60000,
        longestStreakDays: 4,
        topArtists: const <TopEntry>[
          TopEntry(
            pid: 'ar-1',
            name: 'The Bree Trio',
            artUrl: '/art/ar-1',
            plays: 12,
            ms: 720000,
          ),
          TopEntry(
            name: 'The Bree Trio',
            artUrl: '/art/tr-9',
            plays: 9,
            ms: 540000,
          ),
        ],
      );
    final artwork = FakeArtworkStore()
      ..bytes['/art/ar-1'] = first
      ..bytes['/art/tr-9'] = second;
    final container = _container(
      repo,
      exporter: _FakeExporter(),
      artwork: artwork,
    );

    List<String> drawn() => [
      for (final image in tester.widgetList<Image>(find.byType(Image)))
        if (image.image case final MemoryImage cover)
          identical(cover.bytes, first)
              ? 'first'
              : identical(cover.bytes, second)
              ? 'second'
              : 'other',
    ];

    await tester.runAsync(() async {
      await _pump(tester, container);
      final door = find.bySemanticsIdentifier(SemanticsIds.shareCardOpen);
      await tester.ensureVisible(door);
      await tester.pumpAndSettle();
      await tester.tap(door);
      await tester.pumpAndSettle();
      for (var waited = 0; waited < 5000; waited += 10) {
        await tester.pump();
        if (drawn().isNotEmpty) break;
        await Future<void>.delayed(const Duration(milliseconds: 10));
      }
    });

    // Both shapes, each its two rows in order.
    expect(drawn(), <String>['first', 'second', 'first', 'second']);
  });

  // Offline, or a cover the server has no bytes for: the card still
  // renders and still exports, with a monogram where the picture would
  // be. One frame, no network in it.
  testWidgets('a card whose covers do not arrive still exports', (
    tester,
  ) async {
    final repo = FakeRepository()
      ..yearInReview = _recapWithCovers(DateTime.now().year);
    final exporter = _FakeExporter();
    final container = _container(
      repo,
      exporter: exporter,
      artwork: FakeArtworkStore(),
    );

    await tester.runAsync(() async {
      await _pump(tester, container);
      final door = find.bySemanticsIdentifier(SemanticsIds.shareCardOpen);
      await tester.ensureVisible(door);
      await tester.pumpAndSettle();
      await tester.tap(door);
      await tester.pumpAndSettle();

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.shareCardExport('square')),
      );
      for (var waited = 0; waited < 5000; waited += 10) {
        await tester.pump();
        if (exporter.exports.isNotEmpty) break;
        await Future<void>.delayed(const Duration(milliseconds: 10));
      }
    });

    expect(exporter.exports, hasLength(1));
    expect(_pngSize(exporter.exports.single.png), (1080, 1080));
    expect(tester.takeException(), isNull);
  });

  testWidgets('a build that cannot keep an image says so', (tester) async {
    tester.view.physicalSize = const Size(900, 1800);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);

    final repo = FakeRepository()..yearInReview = _recap(DateTime.now().year);
    await _pump(
      tester,
      _container(repo, exporter: _FakeExporter(canExport: false)),
    );

    final door = find.bySemanticsIdentifier(SemanticsIds.shareCardOpen);
    await tester.ensureVisible(door);
    await tester.pumpAndSettle();
    await tester.tap(door);
    await tester.pumpAndSettle();

    expect(find.textContaining('preview only'), findsOneWidget);
  });
}

extension on YearInReview {
  YearInReview withMedia(List<MediaTypeListening> byMediaType) => YearInReview(
    year: year,
    timezone: timezone,
    totalMs: totalMs,
    sessions: sessions,
    distinctItems: distinctItems,
    newInLibrary: newInLibrary,
    timeSavedMs: timeSavedMs,
    longestStreakDays: longestStreakDays,
    byMonth: byMonth,
    byMediaType: byMediaType,
    topArtists: topArtists,
    topTracks: topTracks,
    topGenres: topGenres,
    topShows: topShows,
    topBooks: topBooks,
    topAuthors: topAuthors,
  );
}

/// Fails the first recap read at once and holds every retry, as a server
/// that has gone away does.
class _RecapDown extends FakeRepository {
  var _reads = 0;

  @override
  Future<YearInReview> getYearInReview({int? year}) async {
    if (_reads++ > 0) await Completer<void>().future;
    throw const WaxDeckApiException(
      code: 'internal',
      message: 'down',
      statusCode: 500,
    );
  }
}
