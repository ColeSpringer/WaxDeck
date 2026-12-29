import 'dart:async';

import 'package:clock/clock.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/review/review_controller.dart';
import 'package:waxdeck/src/review/review_entry_screen.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'disclosure_glyph.dart';
import 'fakes.dart';
import 'review_entry_harness.dart';

/// The editable identify query: three fields and a Search again, offered
/// on any pending entry rather than gated on poor results.

ReviewEntryDetail _entry({
  String status = 'pending',
  ReviewOverride? stored,
  ReviewOverride? suggested,
  int trackCount = 1,
  List<ReviewCandidate> candidates = const [],
  bool identifying = false,
  String? identifyState,
  String? identifyFailure,
  String? acceptBestWithheld,
  MediaType mediaType = MediaType.music,
  ReviewSearch? lastSearch,
  List<ReviewTrack> tracks = const [],
}) => ReviewEntryDetail(
  id: 'rv-1',
  kind: 'import',
  status: status,
  mediaType: mediaType,
  origin: 'acquisition',
  title: "How Ya Livin' feat. Nas",
  artist: 'Blue Room Records - Topic',
  trackCount: trackCount,
  createdAt: DateTime.utc(2026, 8, 1),
  candidates: candidates,
  identifyOverride: stored,
  suggested: suggested,
  identifying: identifying,
  identifyState: identifyState,
  identifyFailure: identifyFailure,
  acceptBestWithheld: acceptBestWithheld,
  lastSearch: lastSearch,
  tracks: tracks,
);

/// Tall enough to build the search under the answers: a list builds only
/// what it shows.
Future<ProviderContainer> _mount(
  WidgetTester tester,
  FakeRepository repo, {
  Size size = const Size(800, 1400),
  Locale locale = const Locale('en'),
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final container = appContainer(repo: repo);
  await mountApp(
    tester,
    const ReviewEntryScreen(entryId: 'rv-1'),
    container: container,
    routed: false,
    locale: locale,
  );
  return container;
}

FakeRepository _repo(ReviewEntryDetail detail) {
  final repo = FakeRepository();
  repo.reviewEntries = [detail];
  repo.reviewEntryDetails['rv-1'] = detail;
  return repo;
}

Finder _field(String name) =>
    find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyField(name));

/// Presses Search again, scrolled to the middle of the view first: the
/// decision bar under the pane is two rows tall at this width, so the
/// button can sit below the scroll's visible end, and the top is under
/// the pinned app bar.
Future<void> _submit(WidgetTester tester) async {
  final submit = find.bySemanticsIdentifier(SemanticsIds.reviewIdentifySubmit);
  await Scrollable.ensureVisible(tester.element(submit), alignment: 0.5);
  await tester.pumpAndSettle();
  await tester.tap(submit);
}

void main() {
  testWidgets('the group is offered on a pending entry, collapsed', (
    tester,
  ) async {
    await _mount(tester, _repo(_entry()));
    await tester.pumpAndSettle();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyGroup),
      findsOne,
    );
    expect(_field('artist'), findsNothing, reason: 'collapsed until asked for');

    await tester.tap(find.text('Search for something else'));
    await tester.pumpAndSettle();
    expect(_field('artist'), findsOne);
    expect(_field('album'), findsOne);
    expect(_field('title'), findsOne);
  });

  testWidgets('the toggle points right closed and down open', (tester) async {
    await _mount(tester, _repo(_entry()));
    await tester.pumpAndSettle();
    final toggle = find.bySemanticsIdentifier(
      SemanticsIds.reviewIdentifyToggle,
    );

    expectDisclosure(tester, toggle, open: false);
    await tester.tap(toggle);
    await tester.pumpAndSettle();
    expectDisclosure(tester, toggle, open: true);
  });

  testWidgets('a stored override opens the group and prefills it', (
    tester,
  ) async {
    await _mount(
      tester,
      _repo(
        _entry(
          stored: const ReviewOverride(
            artist: 'Nas',
            album: 'Stillmatic',
            title: "How Ya Livin'",
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();

    // Open from the start: it is the only way to see, and undo, what
    // the last search was for.
    expect(_field('artist'), findsOne);
    expect(find.text('Nas'), findsOne);
    expect(find.text('Stillmatic'), findsOne);
  });

  testWidgets('Search again sends what was typed', (tester) async {
    final repo = _repo(_entry());
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await tester.tap(find.text('Search for something else'));
    await tester.pumpAndSettle();
    await tester.enterText(_field('artist'), 'Nas');
    await tester.enterText(_field('title'), "How Ya Livin'");
    await tester.pumpAndSettle();
    await _submit(tester);
    await tester.pumpAndSettle();

    expect(repo.reidentifyCalls, hasLength(1));
    final call = repo.reidentifyCalls.single;
    expect(call.entryId, 'rv-1');
    expect(call.artist, 'Nas');
    expect(call.album, '');
    expect(call.title, "How Ya Livin'");
  });

  testWidgets('clearing the fields and searching again is how it undoes', (
    tester,
  ) async {
    final repo = _repo(
      _entry(
        stored: const ReviewOverride(artist: 'Nas', title: 'Wrong'),
      ),
    );
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    await tester.enterText(_field('artist'), '');
    await tester.enterText(_field('title'), '');
    await tester.pumpAndSettle();
    await _submit(tester);
    await tester.pumpAndSettle();

    final call = repo.reidentifyCalls.single;
    expect(call.artist, '');
    expect(call.title, '');
  });

  testWidgets('the group sits under the candidates, above the tracks', (
    tester,
  ) async {
    await _mount(
      tester,
      _repo(
        _entry(
          candidates: const [
            ReviewCandidate(
              mbid: 'mb-1',
              title: 'Stillmatic',
              artist: 'Nas',
              similarityPct: 90,
            ),
          ],
        ),
      ),
    );
    await tester.pumpAndSettle();

    final group = tester.getRect(
      find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyGroup),
    );
    expect(
      group.top,
      greaterThan(
        tester
            .getRect(find.bySemanticsIdentifier(SemanticsIds.candidate('mb-1')))
            .bottom,
      ),
    );
    expect(group.bottom, lessThan(tester.getRect(find.text('Tracks')).top));
  });

  testWidgets('a decided entry is not offered the search', (tester) async {
    await _mount(tester, _repo(_entry(status: 'as-is')));
    await tester.pumpAndSettle();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyGroup),
      findsNothing,
    );
  });

  testWidgets('Search again is held back while identification runs', (
    tester,
  ) async {
    final detail = ReviewEntryDetail(
      id: 'rv-1',
      kind: 'import',
      status: 'pending',
      mediaType: MediaType.music,
      origin: 'acquisition',
      title: 'Working',
      trackCount: 1,
      identifying: true,
      createdAt: DateTime.utc(2026, 8, 1),
      identifyOverride: const ReviewOverride(artist: 'Nas'),
    );
    await _mount(tester, _repo(detail));
    // Pumped rather than settled: an identifying entry draws a spinner,
    // and pumpAndSettle waits for an animation that never ends.
    await tester.pump();
    await tester.pump();

    final submit = find.ancestor(
      of: find.bySemanticsIdentifier(SemanticsIds.reviewIdentifySubmit),
      matching: find.byType(WaxButton),
    );
    expect(tester.widget<WaxButton>(submit).onPressed, isNull);
  });

  testWidgets('a suggestion leaves the group folded, then prefills it, '
      'labeled as one', (tester) async {
    final repo = _repo(
      _entry(
        suggested: const ReviewOverride(artist: 'Nas', title: "How Ya Livin'"),
      ),
    );
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    // The suggested name is an answer of its own above it: the search is
    // the way out when no answer is right.
    expect(_field('artist'), findsNothing);
    await tester.tap(find.text('Search for something else'));
    await tester.pumpAndSettle();
    expect(_field('artist'), findsOne);
    expect(find.text('Nas'), findsOne);
    expect(find.textContaining('Suggested from source title'), findsOne);

    // Accepting it as-is sends the guess, so nobody retypes what the
    // parse already read.
    await _submit(tester);
    await tester.pumpAndSettle();
    final call = repo.reidentifyCalls.single;
    expect(call.artist, 'Nas');
    expect(call.title, "How Ya Livin'");
  });

  testWidgets('a stored override wins over the suggestion, field by field', (
    tester,
  ) async {
    await _mount(
      tester,
      _repo(
        _entry(
          stored: const ReviewOverride(artist: 'Nas Escobar'),
          suggested: const ReviewOverride(
            artist: 'Nas',
            title: "How Ya Livin'",
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.text('Nas Escobar'), findsOne);
    expect(find.text('Nas'), findsNothing);
    // The title the override left empty still takes the guess.
    expect(find.text("How Ya Livin'"), findsOne);
    // And the copy stops calling it a suggestion once anything is
    // stored, because half of what is shown no longer is one.
    expect(find.textContaining('Suggested from source title'), findsNothing);
  });

  testWidgets('a multi-file unit is not offered a track title', (tester) async {
    await _mount(tester, _repo(_entry(trackCount: 4)));
    await tester.pumpAndSettle();

    await tester.tap(find.text('Search for something else'));
    await tester.pumpAndSettle();

    // The server ignores it there, so offering it would be a control
    // with nothing behind it.
    expect(_field('artist'), findsOne);
    expect(_field('album'), findsOne);
    expect(_field('title'), findsNothing);
  });

  testWidgets('a field nobody touched takes the value the server changed', (
    tester,
  ) async {
    final repo = _repo(_entry(stored: const ReviewOverride(artist: 'Nas')));
    await _mount(tester, repo);
    await tester.pumpAndSettle();
    expect(find.text('Nas'), findsOne);

    // The entry refetches with a different stored value - another
    // device searched, or the server normalised what was sent.
    repo.reidentifyStoresInstead = const ReviewOverride(artist: 'Nas Escobar');
    await _submit(tester);
    await tester.pumpAndSettle();

    expect(find.text('Nas Escobar'), findsOne);
    expect(find.text('Nas'), findsNothing);
  });

  testWidgets('a refetch never deletes what somebody is typing', (
    tester,
  ) async {
    final repo = _repo(_entry(stored: const ReviewOverride(artist: 'Nas')));
    await _mount(tester, repo);
    await tester.pumpAndSettle();

    // Half a sentence in, a refetch lands with a different value.
    await tester.enterText(_field('artist'), 'Nas Es');
    await tester.pumpAndSettle();
    repo.reidentifyStoresInstead = const ReviewOverride(
      artist: 'Somebody Else',
    );
    await _submit(tester);
    await tester.pumpAndSettle();

    // What was being typed is what the server was sent, and it is still
    // in the field: the fresh value loses to an edit in progress.
    expect(repo.reidentifyCalls.single.artist, 'Nas Es');
    expect(find.text('Nas Es'), findsOne);
    expect(find.text('Somebody Else'), findsNothing);
  });
  testWidgets('an open search keeps what was typed while it scrolls away', (
    tester,
  ) async {
    final detail = ReviewEntryDetail(
      id: 'rv-1',
      kind: 'import',
      status: 'pending',
      mediaType: MediaType.music,
      origin: 'acquisition',
      title: 'Stillmatic',
      artist: 'Blue Room Records - Topic',
      trackCount: 40,
      createdAt: DateTime.utc(2026, 8, 1),
      tracks: [
        for (var i = 1; i <= 40; i++)
          ReviewTrack(
            pid: 'tr-$i',
            path: '$i.flac',
            title: 'Track $i',
            durationMs: 180000,
          ),
      ],
    );
    tester.view.physicalSize = const Size(400, 800);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await mountApp(
      tester,
      const ReviewEntryScreen(entryId: 'rv-1'),
      container: appContainer(repo: _repo(detail)),
      routed: false,
    );
    await tester.pumpAndSettle();

    final toggle = find.bySemanticsIdentifier(
      SemanticsIds.reviewIdentifyToggle,
    );
    await Scrollable.ensureVisible(tester.element(toggle), alignment: 0.5);
    await tester.pumpAndSettle();
    await tester.tap(toggle);
    await tester.pumpAndSettle();
    await tester.enterText(_field('artist'), 'Nas');
    await tester.pumpAndSettle();
    // Focus leaves the field, as picking an answer row does.
    FocusManager.instance.primaryFocus?.unfocus();
    await tester.pumpAndSettle();

    final list = tester.state<ScrollableState>(reviewEntryScroll());
    for (var i = 0; i < 3; i++) {
      list.position.jumpTo(list.position.maxScrollExtent);
      await tester.pumpAndSettle();
    }
    expect(
      _field('artist').hitTestable(),
      findsNothing,
      reason: 'scrolled out of view',
    );
    list.position.jumpTo(0);
    await tester.pumpAndSettle();
    await Scrollable.ensureVisible(tester.element(toggle), alignment: 0.5);
    await tester.pumpAndSettle();

    expect(_field('artist'), findsOne, reason: 'still open');
    expect(find.text('Nas'), findsOne);
  });

  group('an identification that got no answer', () {
    Finder retry() =>
        find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyRetry);

    testWidgets('says it could not identify, not that nothing was found', (
      tester,
    ) async {
      await _mount(
        tester,
        _repo(
          _entry(
            identifyFailure: 'exhausted',
            acceptBestWithheld: 'no-candidates',
          ),
        ),
      );
      await tester.pumpAndSettle();

      final failed = find.bySemanticsIdentifier(
        SemanticsIds.reviewIdentifyFailed,
      );
      expect(failed, findsOne);
      expect(
        find.descendant(of: failed, matching: find.text('Could not identify')),
        findsOne,
      );
      expect(retry(), findsOne);
      expect(find.text('No candidates found'), findsNothing);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewAcceptBestWithheld),
        findsNothing,
      );
      expect(find.text('No match was found to accept'), findsNothing);
    });

    testWidgets('a decided entry keeps the title and offers no search', (
      tester,
    ) async {
      await _mount(
        tester,
        _repo(_entry(status: 'skipped', identifyFailure: 'exhausted')),
      );
      await tester.pumpAndSettle();

      final failed = find.bySemanticsIdentifier(
        SemanticsIds.reviewIdentifyFailed,
      );
      expect(
        find.descendant(of: failed, matching: find.text('Could not identify')),
        findsOne,
      );
      expect(retry(), findsNothing);
    });

    testWidgets('an entry that found nothing keeps saying so', (tester) async {
      await _mount(tester, _repo(_entry(acceptBestWithheld: 'no-candidates')));
      await tester.pumpAndSettle();

      expect(find.text('No candidates found'), findsOne);
      expect(find.text('No match was found to accept'), findsOne);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyFailed),
        findsNothing,
      );
      expect(retry(), findsNothing);
    });

    testWidgets('Search again re-runs what the entry last searched', (
      tester,
    ) async {
      final repo = _repo(
        _entry(
          identifyFailure: 'exhausted',
          stored: const ReviewOverride(
            artist: 'Nas',
            album: 'Stillmatic',
            title: "How Ya Livin'",
          ),
        ),
      );
      await _mount(tester, repo);
      await tester.pumpAndSettle();

      // The stored search is open, so its own button is the way to run it.
      await _submit(tester);
      await tester.pumpAndSettle();

      expect(repo.reidentifyCalls, hasLength(1));
      final call = repo.reidentifyCalls.single;
      expect(call.entryId, 'rv-1');
      expect(call.artist, 'Nas');
      expect(call.album, 'Stillmatic');
      expect(call.title, "How Ya Livin'");
    });

    testWidgets('one Search again shows while the stored search is open', (
      tester,
    ) async {
      await _mount(
        tester,
        _repo(
          _entry(
            identifyFailure: 'exhausted',
            stored: const ReviewOverride(artist: 'Nas', album: 'Stillmatic'),
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(retry(), findsNothing);
      expect(find.text('Search again'), findsOne);
      expect(find.text('Could not identify'), findsOne);
    });

    testWidgets(
      'the failure line offers no Search again off the music medium',
      (tester) async {
        await _mount(
          tester,
          _repo(
            _entry(
              identifyFailure: 'exhausted',
              mediaType: MediaType.audiobook,
            ),
          ),
        );
        await tester.pumpAndSettle();

        expect(find.text('Could not identify'), findsOne);
        expect(retry(), findsNothing);
        expect(find.text('Search again'), findsNothing);
      },
    );

    testWidgets('the failure line hands over to the search as it opens', (
      tester,
    ) async {
      await _mount(tester, _repo(_entry(identifyFailure: 'exhausted')));
      await tester.pumpAndSettle();
      final toggle = find.bySemanticsIdentifier(
        SemanticsIds.reviewIdentifyToggle,
      );

      expect(retry(), findsOne);
      expect(find.text('Search again'), findsOne);

      await tester.tap(toggle);
      await tester.pumpAndSettle();
      expect(retry(), findsNothing);
      expect(find.text('Search again'), findsOne);

      await tester.tap(toggle);
      await tester.pumpAndSettle();
      expect(retry(), findsOne);
      expect(find.text('Search again'), findsOne);
    });

    testWidgets('clearing the stored search leaves its fold open', (
      tester,
    ) async {
      await _mount(
        tester,
        _repo(
          _entry(
            identifyFailure: 'exhausted',
            stored: const ReviewOverride(artist: 'Nas', album: 'Stillmatic'),
          ),
        ),
      );
      await tester.pumpAndSettle();

      await tester.enterText(_field('artist'), '');
      await tester.enterText(_field('album'), '');
      await _submit(tester);
      await tester.pumpAndSettle();

      expect(_field('artist'), findsOne, reason: 'only a toggle moves it');
      expect(retry(), findsNothing);
      expect(find.text('Search again'), findsOne);
    });

    testWidgets('a stored search that arrives later leaves a shut fold shut', (
      tester,
    ) async {
      tester.view.physicalSize = const Size(800, 1400);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final repo = _repo(_entry(identifyFailure: 'exhausted'));
      final container = appContainer(repo: repo);
      await mountApp(
        tester,
        const ReviewEntryScreen(entryId: 'rv-1'),
        container: container,
        routed: false,
      );
      await tester.pumpAndSettle();
      expect(_field('artist'), findsNothing);
      expect(retry(), findsOne);

      repo.reviewEntryDetails['rv-1'] = _entry(
        identifyFailure: 'exhausted',
        stored: const ReviewOverride(artist: 'Nas', album: 'Stillmatic'),
      );
      container.invalidate(reviewEntryProvider('rv-1'));
      await tester.pumpAndSettle();

      expect(_field('artist'), findsNothing, reason: 'still shut');
      expect(retry(), findsOne);
      expect(find.text('Search again'), findsOne);
    });

    group('with the earlier candidates kept', () {
      const kept = [
        ReviewCandidate(
          mbid: 'mb-1',
          title: 'Stillmatic',
          artist: 'Nas',
          similarityPct: 90,
        ),
      ];

      testWidgets('a failure line sits above them and they stay', (
        tester,
      ) async {
        final repo = _repo(
          _entry(identifyFailure: 'exhausted', candidates: kept),
        );
        await _mount(tester, repo);
        await tester.pumpAndSettle();

        final failed = find.bySemanticsIdentifier(
          SemanticsIds.reviewIdentifyFailed,
        );
        expect(failed, findsOne);
        expect(
          find.descendant(
            of: failed,
            matching: find.text('Could not identify'),
          ),
          findsOne,
        );
        expect(retry(), findsOne);
        expect(find.text('No candidates found'), findsNothing);
        expect(find.textContaining('Stillmatic'), findsWidgets);
        expect(
          tester.getTopLeft(failed).dy,
          lessThan(
            tester.getTopLeft(find.textContaining('Stillmatic').first).dy,
          ),
        );

        await tester.tap(retry());
        await tester.pumpAndSettle();
        expect(repo.reidentifyCalls, hasLength(1));
      });

      testWidgets('a decided entry shows no failure over its candidates', (
        tester,
      ) async {
        await _mount(
          tester,
          _repo(
            _entry(
              status: 'skipped',
              identifyFailure: 'exhausted',
              candidates: kept,
            ),
          ),
        );
        await tester.pumpAndSettle();

        expect(
          find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyFailed),
          findsNothing,
        );
        expect(retry(), findsNothing);
      });

      testWidgets('a search that is running shows no failure', (tester) async {
        await _mount(
          tester,
          _repo(
            _entry(
              identifying: true,
              identifyFailure: 'exhausted',
              candidates: kept,
            ),
          ),
        );
        for (var i = 0; i < 3; i++) {
          await tester.pump(const Duration(milliseconds: 50));
        }

        expect(
          find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyFailed),
          findsNothing,
        );
      });
    });

    testWidgets('Search again with nothing stored sends empty fields', (
      tester,
    ) async {
      final repo = _repo(_entry(identifyFailure: 'exhausted'));
      await _mount(tester, repo);
      await tester.pumpAndSettle();

      await tester.tap(retry());
      await tester.pumpAndSettle();

      final call = repo.reidentifyCalls.single;
      expect(call.artist, '');
      expect(call.album, '');
      expect(call.title, '');
    });
  });

  group('the identifying line', () {
    Future<String> stateText(WidgetTester tester, String? identifyState) async {
      await _mount(
        tester,
        _repo(_entry(identifying: true, identifyState: identifyState)),
      );
      // Frames rather than settling: a running line's spinner never stops.
      for (var i = 0; i < 3; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }
      final line = find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyState);
      expect(line, findsOne);
      return tester
          .widgetList<Text>(
            find.descendant(of: line, matching: find.byType(Text)),
          )
          .map((t) => t.data)
          .join();
    }

    testWidgets('tells queued, running and retrying apart', (tester) async {
      final queued = await stateText(tester, 'queued');
      final running = await stateText(tester, 'running');
      final retrying = await stateText(tester, 'retrying');

      expect(running, 'Searching MusicBrainz...');
      expect({queued, running, retrying}, hasLength(3));
      expect(queued, contains('Waiting'));
      expect(retrying, contains('a few minutes'));
    });

    testWidgets('an unknown state reads as running', (tester) async {
      expect(await stateText(tester, 'soon'), 'Searching MusicBrainz...');
    });

    testWidgets('only a running line draws the spinner', (tester) async {
      for (final (state, spins) in [
        ('queued', false),
        ('running', true),
        ('retrying', false),
      ]) {
        await stateText(tester, state);
        expect(
          find.descendant(
            of: find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyState),
            matching: find.byType(WaxSpinner),
          ),
          spins ? findsOne : findsNothing,
          reason: state,
        );
      }
    });
  });

  group('a search again answers', () {
    const stored = ReviewOverride(artist: 'Nas', title: "How Ya Livin'");
    const first = ReviewCandidate(
      mbid: 'mb-1',
      title: 'Stillmatic',
      artist: 'Nas',
      similarityPct: 90,
    );
    const second = ReviewCandidate(
      mbid: 'mb-2',
      title: 'Illmatic',
      artist: 'Nas',
      similarityPct: 60,
    );

    /// Frames rather than settling, while a search draws its spinner.
    Future<void> frames(WidgetTester tester) async {
      for (var i = 0; i < 6; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }
    }

    /// The entry read again, as the server's event has it.
    Future<void> hear(WidgetTester tester, ProviderContainer container) async {
      container.invalidate(reviewEntryProvider('rv-1'));
      await frames(tester);
    }

    bool busy(WidgetTester tester) => tester
        .widget<WaxButton>(
          find.ancestor(
            of: find.bySemanticsIdentifier(SemanticsIds.reviewIdentifySubmit),
            matching: find.byType(WaxButton),
          ),
        )
        .busy;

    Finder line() =>
        find.bySemanticsIdentifier(SemanticsIds.reviewSearchResult);

    String? said(WidgetTester tester) => line().evaluate().isEmpty
        ? null
        : tester
              .widget<Text>(
                find.descendant(of: line(), matching: find.byType(Text)),
              )
              .data;

    Finder top() =>
        find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyState);

    testWidgets('busy from the press until it ends, saying where it stands', (
      tester,
    ) async {
      final gate = Completer<void>();
      final repo = _repo(_entry(stored: stored))
        ..reviewSearchesRun = true
        ..reidentifyGate = gate;
      final container = await _mount(tester, repo);
      await tester.pumpAndSettle();
      expect(busy(tester), isFalse);
      expect(said(tester), isNull, reason: 'nothing was searched yet');

      await _submit(tester);
      await frames(tester);
      expect(busy(tester), isTrue, reason: 'the call is out');
      gate.complete();
      // Every frame of it: none may draw the button free between the
      // call's answer and the entry's.
      for (var i = 0; i < 6; i++) {
        await tester.pump();
        expect(busy(tester), isTrue, reason: 'frame $i after the call');
      }
      expect(said(tester), 'Waiting to identify');
      expect(top(), findsNothing, reason: 'one search, said once');

      repo.moveReviewSearch('rv-1', 'running');
      await hear(tester, container);
      expect(busy(tester), isTrue);
      expect(said(tester), 'Searching MusicBrainz...');

      repo.moveReviewSearch('rv-1', 'retrying');
      await hear(tester, container);
      expect(busy(tester), isTrue);
      expect(
        said(tester),
        'MusicBrainz did not answer. Trying again in a few minutes.',
      );

      repo.endReviewSearch(
        'rv-1',
        candidates: const [first, second],
        endedAt: clock.now(),
      );
      await hear(tester, container);
      expect(busy(tester), isFalse);
      expect(
        said(tester),
        '2 candidates on MusicBrainz for "How Ya Livin\'" by Nas',
      );
      expect(find.text('just now'), findsOneWidget);
      expect(find.text('Nas'), findsWidgets, reason: 'the fields keep theirs');
      expect(
        find.descendant(
          of: _field('title'),
          matching: find.text(stored.title!),
        ),
        findsOneWidget,
      );
    });

    testWidgets("somebody else's draws the button busy too, and both lines "
        'say one thing', (tester) async {
      final repo = _repo(
        _entry(stored: stored, identifying: true, identifyState: 'running'),
      );
      await _mount(tester, repo);
      await frames(tester);
      expect(busy(tester), isTrue);
      expect(said(tester), 'Searching MusicBrainz...');
      expect(
        find.descendant(of: top(), matching: find.text(said(tester)!)),
        findsOneWidget,
      );
    });

    testWidgets('a refused search leaves the last answer', (tester) async {
      final repo = _repo(_entry(stored: stored));
      await _mount(tester, repo);
      await tester.pumpAndSettle();
      await _submit(tester);
      await tester.pumpAndSettle();
      const answer =
          'Nothing on MusicBrainz for "How Ya Livin\'" by Nas. '
          'Try fewer words, or keep it as delivered.';
      expect(said(tester), answer);

      repo.reviewError = const WaxDeckApiException(
        code: 'invalid-request',
        message: 'the title is too long',
        statusCode: 400,
      );
      await _submit(tester);
      await tester.pumpAndSettle();
      expect(busy(tester), isFalse);
      expect(said(tester), answer);
    });

    group('one line per outcome', () {
      ReviewSearch search(
        String outcome, {
        int count = 0,
        bool unchanged = false,
        String? artist = 'Nas',
        String? album,
        String? title = "How Ya Livin'",
        String? providerName = 'MusicBrainz',
      }) => ReviewSearch(
        outcome: outcome,
        count: count,
        unchanged: unchanged,
        endedAt: DateTime.utc(2026, 8, 1),
        artist: artist,
        album: album,
        title: title,
        providerName: providerName,
      );

      for (final (name, entry, en, es) in [
        (
          'found',
          _entry(stored: stored, lastSearch: search('found', count: 3)),
          '3 candidates on MusicBrainz for "How Ya Livin\'" by Nas',
          "3 candidatos en MusicBrainz para «How Ya Livin'» de Nas",
        ),
        (
          'found one, by its album',
          _entry(
            trackCount: 9,
            stored: stored,
            lastSearch: search(
              'found',
              count: 1,
              title: null,
              album: 'Stillmatic',
            ),
          ),
          '1 candidate on MusicBrainz for "Stillmatic" by Nas',
          '1 candidato en MusicBrainz para «Stillmatic» de Nas',
        ),
        (
          'found, all three named',
          _entry(
            stored: stored,
            lastSearch: search('found', count: 2, album: 'Stillmatic'),
          ),
          '2 candidates on MusicBrainz for "How Ya Livin\'" by Nas on '
              '"Stillmatic"',
          "2 candidatos en MusicBrainz para «How Ya Livin'» de Nas en "
              '«Stillmatic»',
        ),
        (
          'the same, a title and an album',
          _entry(
            stored: stored,
            lastSearch: search(
              'found',
              count: 1,
              unchanged: true,
              artist: null,
              album: 'Stillmatic',
            ),
          ),
          'Same candidate as before for "How Ya Livin\'" on "Stillmatic"',
          "El mismo candidato que antes para «How Ya Livin'» en «Stillmatic»",
        ),
        (
          'none, all three named',
          _entry(
            stored: stored,
            lastSearch: search('none', album: 'Stillmatic'),
          ),
          'Nothing on MusicBrainz for "How Ya Livin\'" by Nas on '
              '"Stillmatic". Try fewer words, or keep it as delivered.',
          "Nada en MusicBrainz para «How Ya Livin'» de Nas en «Stillmatic». "
              'Prueba con menos palabras o déjalo como llegó.',
        ),
        (
          'found by sound alone',
          _entry(
            stored: stored,
            lastSearch: search('found', count: 2, title: null, artist: null),
          ),
          '2 candidates on MusicBrainz',
          '2 candidatos en MusicBrainz',
        ),
        (
          'the same',
          _entry(
            stored: stored,
            lastSearch: search('found', count: 5, unchanged: true),
          ),
          'Same 5 candidates as before for "How Ya Livin\'" by Nas',
          "Los mismos 5 candidatos que antes para «How Ya Livin'» de Nas",
        ),
        (
          'none',
          _entry(stored: stored, lastSearch: search('none', artist: null)),
          'Nothing on MusicBrainz for "How Ya Livin\'". '
              'Try fewer words, or keep it as delivered.',
          "Nada en MusicBrainz para «How Ya Livin'». "
              'Prueba con menos palabras o déjalo como llegó.',
        ),
        (
          'another service, by the name the server gives it',
          _entry(
            stored: stored,
            lastSearch: search('found', count: 2, providerName: 'Discogs'),
          ),
          '2 candidates on Discogs for "How Ya Livin\'" by Nas',
          "2 candidatos en Discogs para «How Ya Livin'» de Nas",
        ),
        (
          'off',
          _entry(stored: stored, lastSearch: search('off')),
          'Not searched: matching is off for this library.',
          'Sin buscar: la identificación está desactivada en esta '
              'biblioteca.',
        ),
        (
          'failed',
          _entry(stored: stored, identifyFailure: 'exhausted'),
          'MusicBrainz did not answer after several tries. '
              'Search again later.',
          'MusicBrainz no ha respondido tras varios intentos. '
              'Busca de nuevo más tarde.',
        ),
        (
          'an outcome this build does not know',
          _entry(stored: stored, lastSearch: search('elsewhere')),
          null,
          null,
        ),
      ]) {
        for (final (locale, words) in [('en', en), ('es', es)]) {
          testWidgets('$name, in $locale', (tester) async {
            await _mount(tester, _repo(entry), locale: Locale(locale));
            await tester.pumpAndSettle();
            expect(said(tester), words);
          });
        }
      }

      testWidgets('off for an audiobook read as music blames no library', (
        tester,
      ) async {
        final container = await _mount(
          tester,
          _repo(
            _entry(
              stored: stored,
              mediaType: MediaType.audiobook,
              lastSearch: search('off'),
            ),
          ),
        );
        await tester.pumpAndSettle();
        container
            .read(selectedMediumProvider('rv-1').notifier)
            .select(MediaType.music);
        await tester.pumpAndSettle();
        expect(said(tester), 'Not searched: only music is looked up.');
      });
    });

    testWidgets('it is read out as it changes, its time is not', (
      tester,
    ) async {
      final repo = _repo(_entry(stored: stored));
      await _mount(tester, repo);
      await tester.pumpAndSettle();
      repo.reviewSearchEndedAt = clock.now();
      await _submit(tester);
      await tester.pumpAndSettle();

      final node = tester.getSemantics(line());
      expect(node.getSemanticsData().flagsCollection.isLiveRegion, isTrue);
      expect(node.label, isNot(contains('just now')));
      expect(find.text('just now'), findsOneWidget);
    });

    testWidgets('the same answer twice moves its time', (tester) async {
      final repo = _repo(_entry(stored: stored, candidates: const [first]));
      await _mount(tester, repo);
      await tester.pumpAndSettle();
      repo.reviewSearchEndedAt = clock.now();
      await _submit(tester);
      await tester.pumpAndSettle();
      const same = 'Same candidate as before for "How Ya Livin\'" by Nas';
      expect(said(tester), same);
      expect(find.text('just now'), findsOneWidget);

      await tester.pump(const Duration(minutes: 5));
      expect(find.text('5 min ago'), findsOneWidget);
      repo.reviewSearchEndedAt = clock.now();
      await _submit(tester);
      await tester.pumpAndSettle();
      expect(said(tester), same);
      expect(find.text('just now'), findsOneWidget);
    });

    group('candidates coming and going leave the page where it is', () {
      const phone = Size(360, 740);
      final tracks = [
        for (var i = 0; i < 12; i++)
          ReviewTrack(path: '$i.flac', title: 'Track $i', durationMs: 1000),
      ];
      List<ReviewCandidate> some(int count) => [
        for (var i = 0; i < count; i++)
          ReviewCandidate(
            mbid: 'mb-$i',
            title: 'Stillmatic $i',
            artist: 'Nas',
            similarityPct: 90 - i.toDouble(),
          ),
      ];
      ReviewEntryDetail entry(
        List<ReviewCandidate> candidates, {
        bool identifying = false,
        CandidateSummary? best,
      }) => reviewDetail(
        origin: 'scan',
        identifyOverride: stored,
        identifying: identifying,
        identifyState: identifying ? 'running' : null,
        candidates: candidates,
        best: best,
        tracks: tracks,
      );
      ScrollPosition scroll(WidgetTester tester) =>
          tester.state<ScrollableState>(reviewEntryScroll()).position;

      final six = some(6);
      final moves = <(String, ReviewEntryDetail, ReviewEntryDetail)>[
        ('none to five', entry(const []), entry(some(5))),
        (
          'an identification nobody pressed for, none to five',
          entry(const [], identifying: true),
          entry(some(5)),
        ),
        ('five to one', entry(some(5)), entry(some(1))),
        (
          'a sixth the library has',
          entry(some(5), best: reviewBest(six.first)),
          entry(six, best: reviewBest(six.last)),
        ),
      ];

      /// The release shown picked, which Approve sends.
      String? picked(WidgetTester tester) => switch (tester
          .widget<WaxPickGroup<ReviewAnswer>>(
            find.byType(WaxPickGroup<ReviewAnswer>),
          )
          .value) {
        ReviewCatalogAnswer(:final mbid) => mbid,
        _ => null,
      };

      /// Scrolls by hand and back, which is what tells a page somebody is
      /// reading from one nobody touched.
      Future<void> nudge(WidgetTester tester) async {
        final view = tester.getRect(reviewEntryScroll());
        for (final by in [6.0, -6.0]) {
          await tester.dragFrom(
            Offset(view.right - 4, view.center.dy),
            Offset(0, by),
            touchSlopY: 0,
          );
        }
        await frames(tester);
      }

      Future<void> read(
        WidgetTester tester,
        FakeRepository repo,
        ProviderContainer container,
        ReviewEntryDetail now,
      ) async {
        repo.reviewEntryDetails['rv-1'] = now;
        await hear(tester, container);
      }

      for (final (name, before, after) in moves) {
        testWidgets('the tracks being read: $name', (tester) async {
          final repo = _repo(before);
          final container = await _mount(tester, repo, size: phone);
          await frames(tester);
          for (var i = 0; i < 3; i++) {
            scroll(tester).jumpTo(scroll(tester).maxScrollExtent);
            await frames(tester);
          }
          await nudge(tester);
          // The first drawn whole. Its own words move up in its row, by
          // half a line, as what is proposed for it comes under them.
          final view = tester.getRect(reviewEntryScroll());
          final first = [
            for (var i = 0; i < tracks.length; i++)
              find.text('Track $i', skipOffstage: false),
          ].firstWhere((track) => tester.getRect(track).top > view.top + 8);
          final at = tester.getRect(first);
          await read(tester, repo, container, after);
          expect(
            tester.getRect(first).top,
            moreOrLessEquals(at.top, epsilon: 6),
          );
        });

        testWidgets('the field typed in, over a keyboard: $name', (
          tester,
        ) async {
          final repo = _repo(before);
          final container = await _mount(tester, repo, size: phone);
          addTearDown(tester.view.reset);
          tester.view.viewInsets = const FakeViewPadding(bottom: 300);
          await frames(tester);
          final field = find.descendant(
            of: find.byWidgetPredicate(
              (w) =>
                  w is WaxTextField &&
                  w.semanticsId == SemanticsIds.reviewIdentifyField('album'),
              skipOffstage: false,
            ),
            matching: find.byType(EditableText, skipOffstage: false),
          );
          while (field.evaluate().isEmpty) {
            scroll(tester).jumpTo(scroll(tester).pixels + 200);
            await tester.pump();
          }
          await tester.showKeyboard(field);
          await frames(tester);
          await tester.enterText(field, 'Still');
          await frames(tester);
          final at = tester.getRect(field);
          final view = tester.getRect(reviewEntryScroll());
          expect(at.bottom, lessThan(view.bottom));

          await read(tester, repo, container, after);
          expect(
            tester.getRect(field).top,
            moreOrLessEquals(at.top, epsilon: 1),
          );
          expect(find.text('Still'), findsOneWidget);
        });
      }

      // One file, whose title is asked for too, and enough known of it for
      // the page to run on past the view.
      ReviewEntryDetail single(
        List<ReviewCandidate> candidates, {
        bool identifying = false,
        CandidateSummary? best,
      }) => reviewDetail(
        origin: 'scan',
        identifyOverride: stored,
        identifying: identifying,
        identifyState: identifying ? 'running' : null,
        candidates: candidates,
        best: best,
        tracks: tracks.take(1).toList(),
      );
      final arrivals = <(String, ReviewEntryDetail, ReviewEntryDetail)>[
        ('none', single(const [], identifying: true), single(some(5))),
        (
          'five',
          single(some(5), best: reviewBest(six.first)),
          single(six, best: reviewBest(six.last)),
        ),
      ];

      Finder editable(String name) => find.descendant(
        of: find.byWidgetPredicate(
          (w) =>
              w is WaxTextField &&
              w.semanticsId == SemanticsIds.reviewIdentifyField(name),
        ),
        matching: find.byType(EditableText),
      );

      /// Puts the focus in [name]'s field over a keyboard [inset] high,
      /// where that leaves the page, and types in it.
      Future<Finder> type(
        WidgetTester tester,
        String name, {
        double inset = 300,
      }) async {
        final field = editable(name);
        await tester.showKeyboard(field);
        tester.view.viewInsets = FakeViewPadding(bottom: inset);
        await frames(tester);
        await tester.enterText(field, 'Still');
        await frames(tester);
        final view = tester.getRect(reviewEntryScroll());
        expect(tester.getRect(field).bottom, lessThan(view.bottom));
        return field;
      }

      /// Scrolls by hand until the header is [below] the view's top.
      Future<void> scrollToHeader(
        WidgetTester tester, {
        double below = 30,
      }) async {
        final view = tester.getRect(reviewEntryScroll());
        for (var i = 0; i < 4; i++) {
          final by =
              view.top + below - tester.getRect(find.text('Candidates')).top;
          if (by.abs() < 8) break;
          await tester.dragFrom(
            Offset(view.right - 4, view.center.dy),
            Offset(0, by),
          );
          await frames(tester);
        }
        expect(scroll(tester).pixels, greaterThan(0));
        expect(find.text('Candidates').hitTestable(), findsOneWidget);
      }

      /// Taps Search again, moving the page alone to have it in view: what
      /// [_submit] scrolls by moves the bar over the page as well.
      Future<void> pressSearch(WidgetTester tester) async {
        final submit = find.bySemanticsIdentifier(
          SemanticsIds.reviewIdentifySubmit,
        );
        final view = tester.getRect(reviewEntryScroll());
        final under = tester.getRect(submit).bottom + 8 - view.bottom;
        if (under > 0) scroll(tester).jumpTo(scroll(tester).pixels + under);
        await tester.pump();
        await tester.tap(submit);
      }

      const sizes = [Size(360, 740), Size(412, 915)];
      String of(Size size) => '${size.width.toInt()}x${size.height.toInt()}';

      for (final size in sizes) {
        for (final name in ['artist', 'album', 'title']) {
          for (final (from, before, after) in arrivals) {
            testWidgets('the $name being typed, more than $from coming, at '
                '${of(size)}', (tester) async {
              final repo = _repo(before);
              final container = await _mount(tester, repo, size: size);
              await frames(tester);
              final field = await type(tester, name);
              final at = tester.getRect(field);
              if (from == 'none' && size == sizes.last && name != 'title') {
                expect(find.text('Candidates').hitTestable(), findsOneWidget);
              }
              await read(tester, repo, container, after);
              expect(
                tester.getRect(field).top,
                moreOrLessEquals(at.top, epsilon: 1),
              );
            });
          }
        }

        for (final (keys, inset) in [('up', 300.0), ('down', 0.0)]) {
          testWidgets('the header, for somebody who typed, searched again and '
              'scrolled up to look, the keyboard $keys, at ${of(size)}', (
            tester,
          ) async {
            final repo = _repo(entry(const []))..reviewSearchesRun = true;
            final container = await _mount(tester, repo, size: size);
            await frames(tester);
            await type(tester, 'album', inset: inset);
            await pressSearch(tester);
            await hear(tester, container);
            expect(busy(tester), isTrue);
            await scrollToHeader(tester);
            final header = find.text('Candidates');
            final at = tester.getRect(header);
            expect(
              FocusManager.instance.primaryFocus?.context
                  ?.findAncestorWidgetOfExactType<EditableText>(),
              isNotNull,
            );

            repo.endReviewSearch(
              'rv-1',
              candidates: some(5),
              endedAt: clock.now(),
            );
            await hear(tester, container);
            expect(
              tester.getRect(header).top,
              moreOrLessEquals(at.top, epsilon: 1),
            );
            expect(
              find
                  .bySemanticsIdentifier(SemanticsIds.candidate('mb-0'))
                  .hitTestable(),
              findsOneWidget,
            );
          });
        }

        for (final (how, again)
            in <(String, Future<void> Function(WidgetTester))>[
              (
                'a key',
                (tester) => tester.enterText(editable('album'), 'Stillm'),
              ),
              ('a tap', (tester) => tester.tap(editable('album'))),
            ]) {
          testWidgets('the field again, scrolled off and gone back to by '
              '$how, at ${of(size)}', (tester) async {
            final repo = _repo(entry(const [], identifying: true));
            final container = await _mount(tester, repo, size: size);
            await frames(tester);
            final field = await type(tester, 'album');
            final was = scroll(tester).pixels;
            await scrollToHeader(tester);
            await tester.dragFrom(
              tester.getRect(reviewEntryScroll()).centerRight -
                  const Offset(4, 0),
              Offset(0, scroll(tester).pixels - was - 1),
            );
            await frames(tester);
            await again(tester);
            await frames(tester);
            if (size == sizes.last) {
              expect(find.text('Candidates').hitTestable(), findsOneWidget);
            }
            final at = tester.getRect(field);
            await read(tester, repo, container, entry(some(5)));
            expect(
              tester.getRect(field).top,
              moreOrLessEquals(at.top, epsilon: 1),
            );
          });
        }

        for (final (keys, inset) in [('up', 300.0), ('down', 0.0)]) {
          for (final count in [1, 2, 3, 5]) {
            testWidgets('the answer shown, $count found from a field, as the '
                "library's own comes after it, the keyboard $keys, at "
                '${of(size)}', (tester) async {
              final repo = _repo(entry(const []))..reviewSearchesRun = true;
              final container = await _mount(tester, repo, size: size);
              await frames(tester);
              await type(tester, 'album', inset: inset);
              await pressSearch(tester);
              await hear(tester, container);
              repo.endReviewSearch(
                'rv-1',
                candidates: some(count),
                endedAt: clock.now(),
              );
              await hear(tester, container);
              await frames(tester);
              final header = find.text('Candidates');
              final first = find.bySemanticsIdentifier(
                SemanticsIds.candidate('mb-0'),
              );
              expect(header.hitTestable(), findsOneWidget);
              expect(first.hitTestable(), findsOneWidget);
              final at = tester.getRect(header);
              final row = tester.getRect(first);

              final now = [...some(count), six.last];
              await read(
                tester,
                repo,
                container,
                entry(now, best: reviewBest(now.last)),
              );
              expect(
                tester.getRect(header).top,
                moreOrLessEquals(at.top, epsilon: 1),
              );
              expect(
                tester.getRect(first).top,
                moreOrLessEquals(row.top, epsilon: 1),
              );
              expect(picked(tester), 'mb-0');
            });
          }
        }

        testWidgets('a row tapped, the focus still in the field, at '
            '${of(size)}', (tester) async {
          final two = some(2);
          final repo = _repo(entry(two, best: reviewBest(two.first)));
          final container = await _mount(tester, repo, size: size);
          await frames(tester);
          await type(tester, 'artist', inset: 0);
          final row = find.bySemanticsIdentifier(
            SemanticsIds.candidate('mb-1'),
          );
          await tester.tap(row);
          await frames(tester);
          expect(
            FocusManager.instance.primaryFocus?.context
                ?.findAncestorWidgetOfExactType<EditableText>(),
            isNotNull,
          );
          final at = tester.getRect(row);
          await read(
            tester,
            repo,
            container,
            entry([...two, six.last], best: reviewBest(six.last)),
          );
          expect(tester.getRect(row).top, moreOrLessEquals(at.top, epsilon: 1));
        });

        testWidgets('the rows scrolled to with the focus left in the field, '
            'at ${of(size)}', (tester) async {
          final repo = _repo(entry(some(5), best: reviewBest(six.first)));
          final container = await _mount(tester, repo, size: size);
          await frames(tester);
          await type(tester, 'album', inset: 0);
          Finder row(int i) =>
              find.bySemanticsIdentifier(SemanticsIds.candidate('mb-$i'));
          final view = tester.getRect(reviewEntryScroll());
          scroll(tester).jumpTo(
            scroll(tester).pixels + tester.getRect(row(2)).top - view.top - 10,
          );
          await frames(tester);
          await nudge(tester);
          final at = tester.getRect(row(2));
          await read(
            tester,
            repo,
            container,
            entry(six, best: reviewBest(six.last)),
          );
          expect(
            tester.getRect(row(2)).top,
            moreOrLessEquals(at.top, epsilon: 1),
          );
          expect(picked(tester), 'mb-0', reason: 'what was picked on screen');
        });
      }

      // Scrolled by hand, the header in view, above it or below.
      const flagged = DuplicateWarning(kind: 'content');
      ReviewEntryDetail warned(
        List<ReviewCandidate> candidates, {
        CandidateSummary? best,
      }) => reviewDetail(
        origin: 'scan',
        candidates: candidates,
        best: best,
        tracks: [
          for (final (i, t) in tracks.indexed)
            ReviewTrack(
              path: t.path,
              title: t.title,
              durationMs: t.durationMs,
              duplicate: i < 6 ? flagged : null,
            ),
        ],
      );
      final offered = <(String, List<ReviewCandidate>, List<ReviewCandidate>)>[
        ('none', const [], some(5)),
        ('five', some(5), six),
        ('five', some(5), some(1)),
      ];
      for (final (from, before, after) in offered) {
        CandidateSummary? top(List<ReviewCandidate> c) =>
            c.isEmpty ? null : reviewBest(c.length == 6 ? c.last : c.first);
        Finder candidate(int i) =>
            find.bySemanticsIdentifier(SemanticsIds.candidate('mb-$i'));
        Finder own() =>
            find.bySemanticsIdentifier(SemanticsIds.reviewAnswerDelivered);

        for (final (where, size, warns, stays, target)
            in <
              (
                String,
                Size,
                bool,
                Finder Function(),
                double Function(WidgetTester, Rect),
              )
            >[
              (
                'the header, in view',
                phone,
                false,
                () => find.text('Candidates'),
                (tester, view) =>
                    tester.getRect(find.text('Candidates')).top - view.top - 30,
              ),
              (
                'the first row whole, the header above',
                phone,
                false,
                after.length == 6 ? () => candidate(2) : own,
                (tester, view) =>
                    tester
                        .getRect(
                          before.isEmpty
                              ? own()
                              // Far enough down for four going to be made up for.
                              : candidate(after.length == 1 ? 3 : 2),
                        )
                        .top -
                    view.top -
                    20,
              ),
              (
                'the warning over the header, below',
                const Size(360, 320),
                true,
                () => find.bySemanticsIdentifier(
                  SemanticsIds.reviewDuplicateRow(0),
                ),
                (tester, view) => 60,
              ),
            ]) {
          testWidgets(
            '$where, scrolled by hand, from $from to ${after.length}',
            (tester) async {
              ReviewEntryDetail shape(List<ReviewCandidate> c) =>
                  warns ? warned(c, best: top(c)) : entry(c, best: top(c));
              final repo = _repo(shape(before));
              final container = await _mount(tester, repo, size: size);
              await frames(tester);
              final view = tester.getRect(reviewEntryScroll());
              final to = scroll(tester).pixels + target(tester, view);
              scroll(tester).jumpTo(to);
              await frames(tester);
              await nudge(tester);
              final header = tester.getRect(
                find.text('Candidates', skipOffstage: false),
              );
              expect(
                header.top,
                where.endsWith('in view')
                    ? inInclusiveRange(view.top, view.bottom)
                    : where.endsWith('above')
                    ? lessThan(view.top)
                    : greaterThan(view.bottom),
              );
              expect(scroll(tester).pixels, greaterThan(0));
              final at = tester.getRect(stays());
              await read(tester, repo, container, shape(after));
              expect(
                tester.getRect(stays()).top,
                moreOrLessEquals(at.top, epsilon: 1),
              );
            },
          );
        }
      }

      testWidgets('the field typed in, the header in view, a sixth coming to '
          'the five', (tester) async {
        final repo = _repo(arrivals.last.$2);
        final container = await _mount(
          tester,
          repo,
          size: const Size(800, 1100),
        );
        await frames(tester);
        final field = await type(tester, 'album', inset: 0);
        expect(find.text('Candidates').hitTestable(), findsOneWidget);
        expect(scroll(tester).pixels, 0, reason: 'held at the very top too');
        final at = tester.getRect(field);
        await read(tester, repo, container, arrivals.last.$3);
        expect(tester.getRect(field).top, moreOrLessEquals(at.top, epsilon: 1));
      });

      testWidgets('and no further than its top, the header in view and four '
          'of the five going', (tester) async {
        final repo = _repo(moves[2].$2);
        final container = await _mount(
          tester,
          repo,
          size: const Size(800, 1100),
        );
        await frames(tester);
        scroll(tester).jumpTo(60);
        await frames(tester);
        final field = await type(tester, 'album', inset: 0);
        expect(find.text('Candidates').hitTestable(), findsOneWidget);
        await read(tester, repo, container, moves[2].$3);
        expect(scroll(tester).pixels, 0);
        expect(field.hitTestable(), findsOneWidget);
      });

      testWidgets('the header, scrolled to and then searched from', (
        tester,
      ) async {
        final repo = _repo(entry(const []))..reviewSearchesRun = true;
        final container = await _mount(
          tester,
          repo,
          size: const Size(412, 915),
        );
        await frames(tester);
        await type(tester, 'album', inset: 0);
        await scrollToHeader(tester);
        final at = tester.getRect(find.text('Candidates'));
        // The button is in view with it, and the press is no typing.
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.reviewIdentifySubmit),
        );
        await hear(tester, container);
        repo.endReviewSearch('rv-1', candidates: some(5), endedAt: clock.now());
        await hear(tester, container);
        expect(
          tester.getRect(find.text('Candidates')).top,
          moreOrLessEquals(at.top, epsilon: 1),
        );
      });

      testWidgets("a search's own best goes first in its answer, and an offer "
          'after it last', (tester) async {
        final repo = _repo(entry(some(5), best: reviewBest(six.first)))
          ..reviewSearchesRun = true;
        final container = await _mount(
          tester,
          repo,
          size: const Size(800, 1400),
        );
        await frames(tester);
        List<String> drawn() => [
          for (final w in tester.widgetList<WaxPickRow<ReviewAnswer>>(
            find.byType(WaxPickRow<ReviewAnswer>),
          ))
            if (w.value case ReviewCatalogAnswer(:final mbid)) mbid,
        ];
        await read(
          tester,
          repo,
          container,
          entry(six, best: reviewBest(six.first)),
        );
        // Another best among the same ones is no answer: nothing moves.
        await pressSearch(tester);
        await hear(tester, container);
        repo.endReviewSearch('rv-1', endedAt: clock.now());
        repo.reviewEntryDetails['rv-1'] = reviewDetail(
          origin: 'scan',
          identifyOverride: stored,
          candidates: six,
          best: reviewBest(six.last),
          tracks: tracks,
          lastSearch: repo.reviewEntryDetails['rv-1']!.lastSearch,
        );
        await hear(tester, container);
        expect(said(tester), startsWith('Same 6 candidates'));
        expect(drawn().first, 'mb-0');
        expect(picked(tester), 'mb-0');

        await pressSearch(tester);
        await hear(tester, container);
        // The one shown before is among them still.
        final found = [six[3], six[0], six[1]];
        repo.endReviewSearch('rv-1', candidates: found, endedAt: clock.now());
        await hear(tester, container);
        expect(drawn(), ['mb-3', 'mb-0', 'mb-1']);
        await read(
          tester,
          repo,
          container,
          entry([...found, six.last], best: reviewBest(six.last)),
        );
        expect(drawn(), ['mb-3', 'mb-0', 'mb-1', 'mb-5']);
        expect(picked(tester), 'mb-3');
      });

      testWidgets("a search's answer is picked from anew, whatever was picked "
          'before it', (tester) async {
        final repo = _repo(entry(some(5), best: reviewBest(six.first)))
          ..reviewSearchesRun = true;
        final container = await _mount(
          tester,
          repo,
          size: const Size(800, 1400),
        );
        await frames(tester);
        final pick = container.read(reviewAnswerProvider('rv-1').notifier)
          ..pick(const ReviewCatalogAnswer('mb-1'));
        await frames(tester);
        expect(picked(tester), 'mb-1');
        await pressSearch(tester);
        await hear(tester, container);
        repo.endReviewSearch(
          'rv-1',
          candidates: [six[3], six[0], six[1]],
          endedAt: clock.now(),
        );
        await hear(tester, container);
        expect(picked(tester), 'mb-3');

        // The unofficial mark names no release, so it stands.
        pick.mark(const ReviewDeliveredAnswer());
        await frames(tester);
        await pressSearch(tester);
        await hear(tester, container);
        repo.endReviewSearch('rv-1', candidates: some(2), endedAt: clock.now());
        await hear(tester, container);
        expect(container.read(reviewAnswerProvider('rv-1')), (
          answer: const ReviewDeliveredAnswer(),
          unofficial: true,
        ));
      });

      testWidgets('all of them gone at the end of the page ends it at once', (
        tester,
      ) async {
        final repo = _repo(entry(some(5)));
        final container = await _mount(tester, repo, size: phone);
        await frames(tester);
        scroll(tester).jumpTo(scroll(tester).maxScrollExtent);
        await frames(tester);
        repo.reviewEntryDetails['rv-1'] = entry(const []);
        container.invalidate(reviewEntryProvider('rv-1'));
        for (var i = 0; i < 6; i++) {
          await tester.pump(const Duration(milliseconds: 16));
          final at = scroll(tester);
          expect(at.pixels, lessThanOrEqualTo(at.maxScrollExtent + 0.5));
        }
      });

      testWidgets('nor does the top of it scroll away', (tester) async {
        final repo = _repo(entry(const []));
        final container = await _mount(tester, repo, size: phone);
        await frames(tester);
        await read(tester, repo, container, entry(some(5)));
        expect(scroll(tester).pixels, 0);
      });
    });

    group('where matching is off', () {
      ReviewEntryDetail off({ReviewOverride? override, MediaType? medium}) =>
          _entry(
            stored: override,
            mediaType: medium ?? MediaType.music,
            lastSearch: ReviewSearch(
              outcome: 'off',
              count: 0,
              unchanged: false,
              endedAt: DateTime.utc(2026, 8, 1),
            ),
          );

      for (final (locale, title, message, line) in [
        (
          'en',
          'Identification was skipped',
          'Matching is off for this library.',
          'Not searched: matching is off for this library.',
        ),
        (
          'es',
          'Se ha omitido la identificación',
          'La identificación está desactivada en esta biblioteca.',
          'Sin buscar: la identificación está desactivada en esta biblioteca.',
        ),
      ]) {
        testWidgets('nothing was searched, said once, in $locale', (
          tester,
        ) async {
          await _mount(tester, _repo(off()), locale: Locale(locale));
          await tester.pumpAndSettle();
          expect(find.text(title), findsOneWidget);
          expect(find.text(message), findsOneWidget);
          expect(find.text(line), findsNothing);

          await tester.tap(
            find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyToggle),
          );
          await tester.pumpAndSettle();
          expect(find.text(line), findsOneWidget);
          expect(find.text(title), findsNothing);
          expect(find.text(message), findsNothing);
          for (final none in [
            'No candidates found',
            'No se ha encontrado ningún candidato',
          ]) {
            expect(find.text(none), findsNothing);
          }
        });
      }

      testWidgets('or the entry is an audiobook read as music', (tester) async {
        final container = await _mount(
          tester,
          _repo(off(medium: MediaType.audiobook)),
        );
        await tester.pumpAndSettle();
        container
            .read(selectedMediumProvider('rv-1').notifier)
            .select(MediaType.music);
        await tester.pumpAndSettle();
        expect(find.text('Only music is looked up.'), findsOneWidget);
        expect(find.text('No candidates found'), findsNothing);
      });
    });

    group('brings the candidates into view', () {
      const phone = Size(360, 700);
      final many = [
        for (var i = 0; i < 5; i++)
          ReviewCandidate(
            mbid: 'mb-$i',
            title: 'Stillmatic $i',
            artist: 'Nas',
            similarityPct: 90 - i.toDouble(),
          ),
      ];
      final tracks = [
        for (var i = 0; i < 12; i++)
          ReviewTrack(path: '$i.flac', title: 'Track $i', durationMs: 1000),
      ];

      const fresh = ReviewCandidate(
        mbid: 'mb-9',
        title: 'Illmatic',
        artist: 'Nas',
        similarityPct: 95,
      );

      Finder header() => find.text('Candidates');
      ScrollPosition list(WidgetTester tester) =>
          tester.state<ScrollableState>(reviewEntryScroll()).position;

      /// Whether the header is on screen, clear of the list's edges.
      bool shown(WidgetTester tester) {
        if (header().hitTestable().evaluate().isEmpty) return false;
        final view = tester.getRect(reviewEntryScroll());
        final at = tester.getRect(header());
        return at.top >= view.top - 0.5 && at.bottom <= view.bottom;
      }

      /// The search pressed on a phone and running, the candidates' header
      /// scrolled away above it.
      Future<(FakeRepository, ProviderContainer)> pressed(
        WidgetTester tester, {
        bool press = true,
      }) async {
        final repo = _repo(
          _entry(
            stored: stored,
            trackCount: 12,
            candidates: many,
            tracks: tracks,
          ),
        )..reviewSearchesRun = true;
        final container = await _mount(tester, repo, size: phone);
        await tester.pumpAndSettle();
        final scroll = list(tester);
        while (find
            .bySemanticsIdentifier(SemanticsIds.reviewIdentifySubmit)
            .evaluate()
            .isEmpty) {
          scroll.jumpTo(scroll.pixels + 200);
          await tester.pump();
        }
        if (press) {
          await _submit(tester);
        } else {
          await Scrollable.ensureVisible(
            tester.element(
              find.bySemanticsIdentifier(SemanticsIds.reviewIdentifySubmit),
            ),
            alignment: 0.5,
          );
          await repo.reidentifyReviewEntry('rv-1', artist: 'Nas');
        }
        await hear(tester, container);
        expect(busy(tester), isTrue);
        expect(shown(tester), isFalse);
        return (repo, container);
      }

      Future<void> end(
        WidgetTester tester,
        FakeRepository repo,
        ProviderContainer container, {
        List<ReviewCandidate>? candidates,
      }) async {
        repo.endReviewSearch(
          'rv-1',
          candidates: candidates,
          endedAt: clock.now(),
        );
        container.invalidate(reviewEntryProvider('rv-1'));
        await tester.pumpAndSettle();
      }

      testWidgets('once, after a press here', (tester) async {
        final (repo, container) = await pressed(tester);
        await end(
          tester,
          repo,
          container,
          candidates: [fresh, ...many.take(3)],
        );
        expect(shown(tester), isTrue);

        // A refresh later leaves the page where it was scrolled to.
        final scroll = list(tester)..jumpTo(400);
        await tester.pumpAndSettle();
        container.invalidate(reviewEntryProvider('rv-1'));
        await tester.pumpAndSettle();
        expect(scroll.pixels, 400);
      });

      testWidgets('at once where motion is reduced', (tester) async {
        tester.platformDispatcher.accessibilityFeaturesTestValue =
            const FakeAccessibilityFeatures(disableAnimations: true);
        addTearDown(
          tester.platformDispatcher.clearAccessibilityFeaturesTestValue,
        );
        final (repo, container) = await pressed(tester);
        repo.endReviewSearch(
          'rv-1',
          candidates: const [fresh],
          endedAt: clock.now(),
        );
        container.invalidate(reviewEntryProvider('rv-1'));
        // The read, the frame that draws it, and the one after the move.
        for (var i = 0; i < 4 && !shown(tester); i++) {
          await tester.pump();
        }
        expect(shown(tester), isTrue);
      });

      testWidgets('not for the same ones', (tester) async {
        final (repo, container) = await pressed(tester);
        final at = list(tester).pixels;
        await end(tester, repo, container);
        expect(said(tester), startsWith('Same 5 candidates as before'));
        expect(list(tester).pixels, at);
      });

      testWidgets('or else what it came to, under a button at the very '
          'end', (tester) async {
        final (repo, container) = await pressed(tester, press: false);
        await end(tester, repo, container);
        repo.reviewSearchesRun = true;
        final submit = find.bySemanticsIdentifier(
          SemanticsIds.reviewIdentifySubmit,
        );
        final view = tester.getRect(reviewEntryScroll());
        final scroll = list(tester);
        scroll.jumpTo(
          scroll.pixels + tester.getRect(submit).bottom - view.bottom,
        );
        await tester.pumpAndSettle();
        expect(tester.getRect(submit).bottom, moreOrLessEquals(view.bottom));

        await tester.tap(submit);
        await frames(tester);
        expect(tester.getRect(line()).bottom, lessThan(view.bottom + 1));
        await end(tester, repo, container, candidates: const []);
        expect(said(tester), startsWith('Nothing on MusicBrainz'));
        expect(tester.getRect(line()).bottom, lessThan(view.bottom + 1));
      });

      testWidgets("not for somebody else's search", (tester) async {
        final (repo, container) = await pressed(tester, press: false);
        await end(tester, repo, container, candidates: const [fresh]);
        expect(shown(tester), isFalse);
      });

      testWidgets('not once the person scrolled on', (tester) async {
        final (repo, container) = await pressed(tester);
        await tester.drag(reviewEntryScroll(), const Offset(0, -60));
        await frames(tester);
        await end(
          tester,
          repo,
          container,
          candidates: [fresh, ...many.take(4)],
        );
        expect(shown(tester), isFalse);
      });

      testWidgets('not while they type, and what they typed stays', (
        tester,
      ) async {
        final (repo, container) = await pressed(tester);
        await tester.enterText(_field('artist'), 'Nasir');
        await frames(tester);
        await end(
          tester,
          repo,
          container,
          candidates: [fresh, ...many.take(4)],
        );
        expect(shown(tester), isFalse);
        expect(find.text('Nasir'), findsOneWidget);
      });
    });
  });
}
