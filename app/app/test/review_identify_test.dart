import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/review/review_controller.dart';
import 'package:waxdeck/src/review/review_entry_screen.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'disclosure_glyph.dart';
import 'fakes.dart';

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
);

/// Tall enough to build the search under the answers: a list builds only
/// what it shows.
Future<void> _mount(WidgetTester tester, FakeRepository repo) {
  tester.view.physicalSize = const Size(800, 1400);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return mountApp(
    tester,
    const ReviewEntryScreen(entryId: 'rv-1'),
    container: appContainer(repo: repo),
    routed: false,
  );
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

    final list = tester.state<ScrollableState>(
      find
          .descendant(
            of: find.byType(ListView),
            matching: find.byType(Scrollable),
          )
          .first,
    );
    for (var i = 0; i < 3; i++) {
      list.position.jumpTo(list.position.maxScrollExtent);
      await tester.pumpAndSettle();
    }
    expect(_field('artist'), findsNothing, reason: 'scrolled out of the list');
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

      expect(running, 'Identifying: candidate lookup is still running');
      expect({queued, running, retrying}, hasLength(3));
      expect(queued, contains('Waiting'));
      expect(retrying, contains('a few minutes'));
    });

    testWidgets('an unknown state reads as running', (tester) async {
      expect(
        await stateText(tester, 'soon'),
        'Identifying: candidate lookup is still running',
      );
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
}
