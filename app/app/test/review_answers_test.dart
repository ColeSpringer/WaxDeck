import 'dart:ui' show CheckedState, Tristate;

import 'package:flutter/rendering.dart' show RenderParagraph;
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/artwork/artwork_providers.dart';
import 'package:waxdeck/src/review/review_controller.dart';
import 'package:waxdeck/src/review/review_entry_screen.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'bundled_type.dart';
import 'fakes.dart';
import 'review_entry_harness.dart';
import 'row_nodes.dart';
import 'wax_finders.dart';

/// The entry's answers drawn as rows: the candidates, the suggested name
/// and the tags delivered, which one is picked, what each says, and the
/// switch under them that marks an unofficial release.
void main() {
  const suggestion = ReviewOverride(artist: 'Mono Tides', title: 'Long Dive');
  const named = ReviewName(artist: 'Mono Tides', title: 'Long Dive');
  const oneFile = [
    ReviewTrack(
      path: 'a.webm',
      title: 'Mono Tides - Long Dive [4K]',
      artist: 'TidesVEVO',
      durationMs: 200000,
    ),
  ];
  final mb1 = SemanticsIds.candidate('mb-1');
  final mb2 = SemanticsIds.candidate('mb-2');
  const suggestedRow = SemanticsIds.reviewAnswerSuggested;
  const deliveredRow = SemanticsIds.reviewAnswerDelivered;

  /// An acquired single that offers a suggested name, which every row
  /// kind is drawn for.
  ReviewEntryDetail single({
    String status = 'pending',
    String? appliedMbid,
    ReviewName? filedName,
    ReviewOverride? identifyOverride,
    List<ReviewCandidate>? candidates,
    List<ReviewTrack> tracks = oneFile,
  }) => reviewDetail(
    origin: 'acquisition',
    status: status,
    appliedMbid: appliedMbid,
    suggested: suggestion,
    suggestedName: named,
    filedName: filedName,
    identifyOverride: identifyOverride,
    candidates: candidates,
    tracks: tracks,
  );

  Finder row(String id) => find.bySemanticsIdentifier(id);

  CheckedState checked(WidgetTester tester, String id) =>
      tester.getSemantics(row(id)).getSemanticsData().flagsCollection.isChecked;

  Tristate enabled(WidgetTester tester, String id) =>
      tester.getSemantics(row(id)).getSemanticsData().flagsCollection.isEnabled;

  String spoken(WidgetTester tester, String id) =>
      tester.getSemantics(row(id)).label;

  Future<void> tapRow(WidgetTester tester, String id) async {
    await tester.ensureVisible(row(id));
    await tester.pumpAndSettle();
    await tester.tap(row(id));
    await tester.pumpAndSettle();
  }

  /// The examples behind the unofficial switch's info mark.
  Finder unofficialExamples() => find.byWidgetPredicate(
    (w) =>
        w is WaxInfoTip &&
        w.message == 'An edit, remix or mix no label released',
  );

  VoidCallback? approve(WidgetTester tester) => tester
      .widget<WaxButton>(waxControl<WaxButton>(SemanticsIds.reviewApprove))
      .onPressed;

  Future<void> pressApprove(WidgetTester tester) async {
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
    await tester.pumpAndSettle();
  }

  /// Whether [id]'s bars are shown: the row lays them out picked or not.
  bool barsShown(WidgetTester tester, String id, String label) => tester
      .widget<Visibility>(
        find.ancestor(
          of: find.descendant(of: row(id), matching: find.text(label)),
          matching: find.byType(Visibility),
        ),
      )
      .visible;

  group('each row decides as its kind', () {
    for (final (kind, id, action, mbid, flag) in [
      ('a candidate', mb2, 'approve', 'mb-2', null),
      ('the suggested name', suggestedRow, 'as-is', null, true),
      ('as delivered', deliveredRow, 'as-is', null, null),
    ]) {
      testWidgets(kind, (tester) async {
        final repo = reviewRepoWith(single());
        await pumpReviewEntry(tester, repo);

        await tapRow(tester, id);
        expect(checked(tester, id), CheckedState.isTrue);
        await pressApprove(tester);

        final call = repo.decideReviewCalls.single;
        expect(call.action, action);
        expect(call.candidateMbid, mbid);
        expect(call.useSuggested, flag);
      });
    }
  });

  testWidgets('nothing is picked without candidates, so Approve waits', (
    tester,
  ) async {
    await pumpReviewEntry(tester, reviewRepoWith(single(candidates: const [])));

    expect(find.text('No candidates found'), findsOneWidget);
    // The rows under it are the ways out, so it says nothing more.
    expect(find.text('Keep them as they are, or skip.'), findsNothing);
    expect(checked(tester, suggestedRow), CheckedState.isFalse);
    expect(checked(tester, deliveredRow), CheckedState.isFalse);
    expect(approve(tester), isNull);

    await tapRow(tester, deliveredRow);
    expect(approve(tester), isNotNull);
  });

  group('the bars', () {
    const scored = <ReviewCandidate>[
      ReviewCandidate(
        mbid: 'mb-1',
        title: 'Long Dive',
        artist: 'Mono Tides',
        similarityPct: 96,
        components: [
          CandidateComponent(name: 'artist', distance: 0.02, weight: 3),
          CandidateComponent(name: 'album', distance: 0.1, weight: 3),
          CandidateComponent(name: 'year', distance: 0, weight: 1),
          CandidateComponent(name: 'tracks', distance: 0.19, weight: 2),
          CandidateComponent(name: 'missing', distance: 0.5, weight: 1),
          CandidateComponent(name: 'extra', distance: 0.5, weight: 1),
          // A name this client does not know.
          CandidateComponent(name: 'label-match', distance: 0.3, weight: 1),
        ],
        missingTitles: ['Closing Tide'],
      ),
      ReviewCandidate(
        mbid: 'mb-2',
        title: 'Long Dive (Remixes)',
        artist: 'Mono Tides',
        similarityPct: 71,
        components: [
          CandidateComponent(name: 'artist', distance: 0.02, weight: 3),
          CandidateComponent(name: 'album', distance: 0.4, weight: 3),
          CandidateComponent(name: 'year', distance: 0.6, weight: 1),
          CandidateComponent(name: 'tracks', distance: 0.4, weight: 2),
        ],
      ),
    ];

    for (final (locale, labels, one, several, sign) in const [
      ('en', ['Artist', 'Album', 'Year'], 'Track', 'Tracks', '%'),
      ('es', ['Artista', 'Álbum', 'Año'], 'Pista', 'Pistas', ' %'),
    ]) {
      testWidgets('on the picked row only, labelled, in $locale', (
        tester,
      ) async {
        await pumpReviewEntry(
          tester,
          reviewRepoWith(reviewDetail(candidates: scored, tracks: oneFile)),
          locale: Locale(locale),
        );
        final all = [...labels, one];

        for (final label in all) {
          expect(barsShown(tester, mb1, label), isTrue, reason: label);
          expect(barsShown(tester, mb2, label), isFalse, reason: label);
        }
        // The four that are similarities, never the counts.
        expect(
          find.descendant(of: row(mb1), matching: find.byType(WaxProgressBar)),
          findsNWidgets(4),
        );
        // Spoken with its figure on the picked row, which the bar does not
        // draw.
        expect(spoken(tester, mb1), contains('${labels.first} 98$sign'));
        expect(spoken(tester, mb1), contains('$one 81$sign'));
        expect(spoken(tester, mb2), isNot(contains(labels.first)));
        expect(
          find.descendant(of: row(mb1), matching: find.text('98$sign')),
          findsNothing,
        );

        await tapRow(tester, mb2);
        expect(barsShown(tester, mb1, labels.first), isFalse);
        expect(barsShown(tester, mb2, labels.first), isTrue);
        expect(spoken(tester, mb2), contains('${labels.first} 98$sign'));
        expect(spoken(tester, mb1), isNot(contains(labels.first)));
      });

      testWidgets('the track bar counts the files, in $locale', (tester) async {
        await pumpReviewEntry(
          tester,
          reviewRepoWith(reviewDetail(candidates: scored)),
          locale: Locale(locale),
        );
        expect(
          find.descendant(of: row(mb1), matching: find.text(several)),
          findsOneWidget,
        );
        expect(
          find.descendant(of: row(mb1), matching: find.text(one)),
          findsNothing,
        );
      });
    }

    testWidgets('no component is drawn by its own name, and an unknown one '
        'not at all', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(reviewDetail(candidates: scored, tracks: oneFile)),
      );
      for (final name in [
        'artist',
        'album',
        'year',
        'tracks',
        'missing',
        'extra',
        'label-match',
      ]) {
        // The counts are words of their own ("1 track missing").
        expect(find.text(name), findsNothing, reason: name);
        expect(
          spoken(tester, mb1).split(', '),
          isNot(contains(startsWith(name))),
          reason: name,
        );
      }
      expect(find.textContaining('label-match'), findsNothing);
      expect(spoken(tester, mb1), isNot(contains('label-match')));
    });
  });

  testWidgets('counts: missing tracks only where the score charged them, '
      'extra files wherever there are some', (tester) async {
    await pumpReviewEntry(
      tester,
      reviewRepoWith(
        reviewDetail(
          candidates: const [
            ReviewCandidate(
              mbid: 'mb-1',
              title: 'Long Dive',
              artist: 'Mono Tides',
              year: 2019,
              similarityPct: 90,
              components: [
                CandidateComponent(name: 'missing', distance: 0.4, weight: 1),
              ],
              missingTitles: ['Closing Tide', 'Undertow'],
              extraTrackIndexes: [1],
            ),
            ReviewCandidate(
              mbid: 'mb-2',
              title: 'Long Dive (Remixes)',
              artist: 'Mono Tides',
              year: 2020,
              similarityPct: 70,
              // Listed, but not charged: the rest of the release is
              // context, not a defect.
              missingTitles: ['Closing Tide', 'Undertow', 'Shoal'],
            ),
          ],
        ),
      ),
    );

    for (final count in ['2 tracks missing', '1 extra file']) {
      expect(
        find.descendant(of: row(mb1), matching: find.textContaining(count)),
        findsOneWidget,
        reason: count,
      );
      expect(spoken(tester, mb1), contains(count));
    }
    expect(
      find.descendant(of: row(mb2), matching: find.textContaining('missing')),
      findsNothing,
    );
    expect(
      find.descendant(of: row(mb2), matching: find.textContaining('extra')),
      findsNothing,
    );
  });

  testWidgets('the edition facts, led by what MusicBrainz says of a bootleg '
      'or a promotional release in the app words', (tester) async {
    await pumpReviewEntry(
      tester,
      reviewRepoWith(
        reviewDetail(
          candidates: const [
            ReviewCandidate(
              mbid: 'mb-1',
              title: 'Long Dive',
              artist: 'Mono Tides',
              year: 2019,
              label: 'Tidal Works',
              country: 'GB',
              format: 'CD',
              trackCount: 12,
              disambiguation: 'deluxe edition',
              status: 'Bootleg',
              similarityPct: 90,
            ),
            ReviewCandidate(
              mbid: 'mb-2',
              title: 'Long Dive',
              artist: 'Mono Tides',
              year: 2019,
              status: 'Promotion',
              similarityPct: 80,
            ),
            ReviewCandidate(
              mbid: 'mb-3',
              title: 'Long Dive',
              artist: 'Mono Tides',
              // Unknown.
              year: 0,
              trackCount: 1,
              status: 'Official',
              similarityPct: 70,
            ),
          ],
        ),
      ),
    );

    expect(
      find.descendant(
        of: row(mb1),
        // First, so a phone's two-line cut never takes them.
        matching: find.text(
          'Bootleg, 2019, deluxe edition, Tidal Works, GB, CD, '
          '12 tracks',
        ),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: row(mb2),
        matching: find.text('Promotional release, 2019'),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: row(SemanticsIds.candidate('mb-3')),
        matching: find.text('1 track'),
      ),
      findsOneWidget,
    );
    expect(spoken(tester, mb1), contains('Bootleg, 2019'));
    // The switch's name alone, which marks the entry and not a release.
    expect(find.textContaining('Unofficial release'), findsOneWidget);
    expect(spoken(tester, mb1), startsWith('90%, Long Dive by Mono Tides'));
  });

  group('the suggested row', () {
    testWidgets('names what the track will read, from the source title', (
      tester,
    ) async {
      await pumpReviewEntry(tester, reviewRepoWith(single()));
      expect(
        find.descendant(
          of: row(suggestedRow),
          matching: find.text('Long Dive, Mono Tides'),
        ),
        findsOneWidget,
      );
      expect(
        find.descendant(
          of: row(suggestedRow),
          matching: find.text('From the source title'),
        ),
        findsOneWidget,
      );
      expect(
        spoken(tester, suggestedRow),
        'Long Dive by Mono Tides, From the source title',
      );
    });

    testWidgets('from the search where a searched artist or title is in it', (
      tester,
    ) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          single(identifyOverride: const ReviewOverride(artist: 'Mono Tides')),
        ),
      );
      expect(
        find.descendant(
          of: row(suggestedRow),
          matching: find.text('From your search'),
        ),
        findsOneWidget,
      );
    });

    testWidgets('an album searched for is no part of the name', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          single(identifyOverride: const ReviewOverride(album: 'Long Dive')),
        ),
      );
      expect(
        find.descendant(
          of: row(suggestedRow),
          matching: find.text('From the source title'),
        ),
        findsOneWidget,
      );
    });

    testWidgets('a name with no artist reads its title alone', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          reviewDetail(
            origin: 'acquisition',
            suggested: const ReviewOverride(title: 'Long Dive'),
            suggestedName: const ReviewName(title: 'Long Dive'),
            tracks: oneFile,
          ),
        ),
      );
      expect(
        find.descendant(
          of: row(suggestedRow),
          matching: find.text('Long Dive'),
        ),
        findsOneWidget,
      );
    });
  });

  group('the As delivered row', () {
    Finder says(String text) =>
        find.descendant(of: row(deliveredRow), matching: find.text(text));

    testWidgets("beside a suggested name, reads as the track's tags do", (
      tester,
    ) async {
      await pumpReviewEntry(tester, reviewRepoWith(single()));
      expect(says('Mono Tides - Long Dive [4K], TidesVEVO'), findsOneWidget);
      expect(says('As delivered'), findsOneWidget);
      expect(
        spoken(tester, deliveredRow),
        'Mono Tides - Long Dive [4K] by TidesVEVO, As delivered',
      );
    });

    testWidgets('stands alone where the track reads the suggested name, an '
        'album naming the entry or not', (tester) async {
      // The entry's own title is the album, and says nothing of the track.
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          single(
            tracks: const [
              ReviewTrack(
                path: 'a.webm',
                title: 'Long Dive',
                artist: 'Mono Tides',
                durationMs: 200000,
              ),
            ],
          ),
        ),
      );
      expect(row(suggestedRow), findsNothing);
      expect(says('Long Dive, Mono Tides'), findsOneWidget);
    });

    testWidgets('reads as the header does otherwise', (tester) async {
      await pumpReviewEntry(tester, reviewRepoWith(reviewDetail()));
      expect(row(suggestedRow), findsNothing);
      expect(says('Neon Meridian, The Cardinal Waves'), findsOneWidget);
    });

    testWidgets('an audiobook, never searched for, is not told that nothing '
        'was found', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          reviewDetail(mediaType: MediaType.audiobook, candidates: const []),
        ),
      );
      expect(find.text('No candidates found'), findsNothing);
      expect(checked(tester, deliveredRow), CheckedState.isTrue);
    });

    testWidgets('alone for an audiobook, picked from the start', (
      tester,
    ) async {
      final repo = reviewRepoWith(reviewDetail(mediaType: MediaType.audiobook));
      await pumpReviewEntry(tester, repo);

      expect(row(mb1), findsNothing);
      expect(row(mb2), findsNothing);
      expect(checked(tester, deliveredRow), CheckedState.isTrue);
      expect(
        unofficialExamples(),
        findsNothing,
        reason: 'the examples are of music',
      );

      await pressApprove(tester);
      expect(repo.decideReviewCalls.single.action, 'as-is');
      expect(repo.decideReviewCalls.single.useSuggested, isNull);
    });
  });

  group('the unofficial switch', () {
    testWidgets('moves a picked release to the suggested name', (tester) async {
      await pumpReviewEntry(tester, reviewRepoWith(single()));
      expect(unofficialExamples(), findsOneWidget);
      expect(checked(tester, mb1), CheckedState.isTrue);

      await tapUnofficial(tester);
      expect(reviewUnofficialOn(tester), isTrue);
      expect(checked(tester, suggestedRow), CheckedState.isTrue);
    });

    testWidgets('is a node of its own, its info mark no button around the '
        'rows', (tester) async {
      await pumpReviewEntry(tester, reviewRepoWith(single()));
      for (
        var node = tester.getSemantics(row(mb1)).parent;
        node != null;
        node = node.parent
      ) {
        final data = node.getSemanticsData();
        expect(data.flagsCollection.isButton, isFalse, reason: data.label);
        expect(data.label, isNot(contains('Unofficial release')));
      }
    });

    testWidgets('moves it to As delivered where no suggested name is drawn', (
      tester,
    ) async {
      await pumpReviewEntry(tester, reviewRepoWith(reviewDetail()));
      await tapUnofficial(tester);
      expect(checked(tester, deliveredRow), CheckedState.isTrue);
    });

    testWidgets('with nothing picked, picks a name', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(single(candidates: const [])),
      );
      expect(approve(tester), isNull);
      await tapUnofficial(tester);
      expect(checked(tester, suggestedRow), CheckedState.isTrue);
      expect(approve(tester), isNotNull);
    });

    testWidgets('a release turns it off, and one own name for the other '
        'leaves it', (tester) async {
      await pumpReviewEntry(tester, reviewRepoWith(single()));
      await tapUnofficial(tester);

      await tapRow(tester, deliveredRow);
      expect(reviewUnofficialOn(tester), isTrue);
      await tapRow(tester, suggestedRow);
      expect(reviewUnofficialOn(tester), isTrue);

      await tapRow(tester, mb2);
      expect(reviewUnofficialOn(tester), isFalse);
      expect(checked(tester, mb2), CheckedState.isTrue);

      // Off, it stays off for an own name picked next.
      await tapRow(tester, deliveredRow);
      expect(reviewUnofficialOn(tester), isFalse);
    });

    testWidgets('turned off again, puts back the release it moved from', (
      tester,
    ) async {
      final repo = reviewRepoWith(single());
      await pumpReviewEntry(tester, repo);
      await tapUnofficial(tester);
      await tapUnofficial(tester);
      expect(reviewUnofficialOn(tester), isFalse);
      expect(checked(tester, mb1), CheckedState.isTrue);

      // One somebody picked likewise.
      await tapRow(tester, mb2);
      await tapUnofficial(tester);
      expect(checked(tester, suggestedRow), CheckedState.isTrue);
      await tapUnofficial(tester);
      expect(checked(tester, mb2), CheckedState.isTrue);
      await pressApprove(tester);
      expect(repo.decideReviewCalls.single.action, 'approve');
      expect(repo.decideReviewCalls.single.candidateMbid, 'mb-2');
    });

    testWidgets('turned off again, leaves nothing picked where nothing was', (
      tester,
    ) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(single(candidates: const [])),
      );
      await tapUnofficial(tester);
      await tapUnofficial(tester);
      expect(checked(tester, suggestedRow), CheckedState.isFalse);
      expect(approve(tester), isNull);
    });

    testWidgets('turned off, leaves a name picked while it was on', (
      tester,
    ) async {
      final repo = reviewRepoWith(single());
      await pumpReviewEntry(tester, repo);
      await tapUnofficial(tester);
      await tapRow(tester, deliveredRow);
      await tapUnofficial(tester);
      expect(reviewUnofficialOn(tester), isFalse);
      expect(checked(tester, deliveredRow), CheckedState.isTrue);
      await pressApprove(tester);
      expect(repo.decideReviewCalls.single.action, 'as-is');
      expect(repo.decideReviewCalls.single.useSuggested, isNull);
    });
  });

  group('a decided entry shows the row it took, and takes no pick', () {
    for (final (status, mbid, filed, picked) in [
      ('applied', 'mb-2', null, mb2),
      ('auto-applied', 'mb-1', null, mb1),
      ('as-is', null, named, suggestedRow),
      ('as-is', null, null, deliveredRow),
      ('unofficial', null, named, suggestedRow),
      ('unofficial', null, null, deliveredRow),
      ('reverted', 'mb-1', null, null),
      ('skipped', null, null, null),
    ]) {
      testWidgets('$status${filed == null ? '' : ', filed by name'}', (
        tester,
      ) async {
        await pumpReviewEntry(
          tester,
          reviewRepoWith(
            single(status: status, appliedMbid: mbid, filedName: filed),
          ),
        );
        final rows = [mb1, mb2, suggestedRow, deliveredRow];
        for (final id in rows) {
          expect(
            checked(tester, id),
            id == picked ? CheckedState.isTrue : CheckedState.isFalse,
            reason: id,
          );
          expect(enabled(tester, id), Tristate.isFalse, reason: id);
        }
        final marked = status == 'unofficial';
        expect(reviewUnofficialOn(tester), marked ? isTrue : isNull);
        if (marked) {
          await tapUnofficial(tester);
          expect(reviewUnofficialOn(tester), isTrue, reason: 'read-only');
        }

        final other = picked == mb1 ? mb2 : mb1;
        await tapRow(tester, other);
        expect(checked(tester, other), CheckedState.isFalse);
      });
    }
  });

  testWidgets('every file a copy: the rows are drawn and none is picked', (
    tester,
  ) async {
    await pumpReviewEntry(
      tester,
      reviewRepoWith(
        reviewDetail(
          tracks: const [
            ReviewTrack(
              path: 'a.flac',
              title: 'opening tide',
              durationMs: 200000,
              duplicate: DuplicateWarning(kind: 'content'),
            ),
          ],
        ),
      ),
    );
    for (final id in [mb1, mb2, deliveredRow]) {
      expect(checked(tester, id), CheckedState.isFalse, reason: id);
    }
    await tapRow(tester, mb2);
    await tapRow(tester, deliveredRow);
    expect(checked(tester, mb2), CheckedState.isFalse);
    expect(checked(tester, deliveredRow), CheckedState.isFalse);
    expect(reviewUnofficialOn(tester), isNull);
  });

  group('while the entry is identifying', () {
    /// Mounted at its own location and run on frames: its spinner never
    /// stops, so nothing settles.
    Future<void> mount(WidgetTester tester, FakeRepository repo) async {
      tester.view.physicalSize = const Size(700, 1600);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await mountApp(
        tester,
        const ReviewEntryScreen(entryId: 'rv-1'),
        container: appContainer(repo: repo),
        at: WaxRoute.reviewEntry('rv-1'),
      );
      await frames(tester);
    }

    testWidgets('a candidate cannot be picked, the tags delivered can', (
      tester,
    ) async {
      final repo = reviewRepoWith(reviewDetail(identifying: true));
      await mount(tester, repo);

      expect(enabled(tester, mb1), Tristate.isFalse);
      expect(enabled(tester, mb2), Tristate.isFalse);
      expect(enabled(tester, deliveredRow), Tristate.isTrue);
      expect(checked(tester, mb1), CheckedState.isFalse);
      await tester.tap(row(mb2));
      await frames(tester);
      expect(checked(tester, mb2), CheckedState.isFalse);

      await tester.tap(row(deliveredRow));
      await frames(tester);
      expect(checked(tester, deliveredRow), CheckedState.isTrue);
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await frames(tester);
      expect(repo.decideReviewCalls.single.action, 'as-is');
    });

    testWidgets('the first search draws no empty state', (tester) async {
      await mount(
        tester,
        reviewRepoWith(reviewDetail(identifying: true, candidates: const [])),
      );
      expect(find.text('No candidates found'), findsNothing);
      expect(row(deliveredRow), findsOneWidget);
    });
  });

  testWidgets('a pick Search again drops falls back to the best', (
    tester,
  ) async {
    final repo = reviewRepoWith(reviewDetail());
    await pumpReviewEntry(tester, repo);
    await tapRow(tester, mb2);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyToggle),
    );
    await tester.pumpAndSettle();
    await tester.enterText(
      find.descendant(
        of: find.bySemanticsIdentifier(
          SemanticsIds.reviewIdentifyField('artist'),
        ),
        matching: find.byType(EditableText),
      ),
      'The Cardinal Waves',
    );
    // What the search finds: the first release again, and another.
    repo.reviewEntryDetails['rv-1'] = reviewDetail(
      candidates: [
        reviewDetailCandidates.first,
        const ReviewCandidate(
          mbid: 'mb-3',
          title: 'Neon Meridian (Live)',
          artist: 'The Cardinal Waves',
          similarityPct: 60,
        ),
      ],
    );
    final submit = find.bySemanticsIdentifier(
      SemanticsIds.reviewIdentifySubmit,
    );
    await tester.ensureVisible(submit);
    await tester.pumpAndSettle();
    await tester.tap(submit);
    await tester.pumpAndSettle();

    expect(repo.reidentifyCalls, hasLength(1));
    expect(find.bySemanticsIdentifier(mb2), findsNothing);
    expect(checked(tester, mb1), CheckedState.isTrue);
    await pressApprove(tester);
    expect(repo.decideReviewCalls.single.candidateMbid, 'mb-1');
  });

  testWidgets('covers arriving keep the pick and the typed search, and come '
      'from the server', (tester) async {
    final repo = reviewRepoWith(reviewDetail());
    final container = await pumpReviewEntry(tester, repo);
    final store = container.read(artworkStoreProvider) as FakeArtworkStore;
    await tapRow(tester, mb2);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyToggle),
    );
    await tester.pumpAndSettle();
    final artist = find.descendant(
      of: find.bySemanticsIdentifier(
        SemanticsIds.reviewIdentifyField('artist'),
      ),
      matching: find.byType(EditableText),
    );
    await tester.enterText(artist, 'Cardinal');
    await tester.pumpAndSettle();
    expect(store.requested, isEmpty, reason: 'no cover yet, no request');

    const cover1 = '/api/v1/review/queue/rv-1/candidates/mb-1/art?v=a1';
    const cover2 = '/api/v1/review/queue/rv-1/candidates/mb-2/art?v=b2';
    const own = '/api/v1/review/queue/rv-1/art?v=c3';
    repo.reviewEntryDetails['rv-1'] = reviewDetail(
      artUrl: own,
      candidates: [
        for (final (c, url) in [
          (reviewDetailCandidates[0], cover1),
          (reviewDetailCandidates[1], cover2),
        ])
          ReviewCandidate(
            mbid: c.mbid,
            title: c.title,
            artist: c.artist,
            year: c.year,
            label: c.label,
            country: c.country,
            similarityPct: c.similarityPct,
            components: c.components,
            pairings: c.pairings,
            missingTitles: c.missingTitles,
            extraTrackIndexes: c.extraTrackIndexes,
            artUrl: url,
          ),
      ],
    );
    container.invalidate(reviewEntryProvider('rv-1'));
    await tester.pumpAndSettle();

    expect(checked(tester, mb2), CheckedState.isTrue);
    expect(tester.widget<EditableText>(artist).controller.text, 'Cardinal');
    expect(store.requested.toSet(), {cover1, cover2, own});
  });

  testWidgets('rows keep their nodes when a refetch reorders them', (
    tester,
  ) async {
    final repo = reviewRepoWith(reviewDetail());
    final container = await pumpReviewEntry(tester, repo);
    await expectRowsKeepTheirNodes(tester, [mb1, mb2], () async {
      repo.reviewEntryDetails['rv-1'] = reviewDetail(
        candidates: reviewDetailCandidates.reversed.toList(),
      );
      container.invalidate(reviewEntryProvider('rv-1'));
      await tester.pumpAndSettle();
    });
    expect(
      tester.getRect(row(mb2)).top,
      lessThan(tester.getRect(row(mb1)).top),
    );
  });

  for (final (locale, tracks, missing, barcode) in [
    ('en', '24 tracks', '2 tracks missing', 'barcode 886971234523'),
    ('es', '24 pistas', 'Faltan 2 pistas', 'código de barras 886971234523'),
  ]) {
    testWidgets('a pressing is told by its catalog number and its barcode, '
        "which push neither MusicBrainz's comment nor each other off a "
        "phone's row, in $locale", (tester) async {
      await tester.runAsync(loadBundledType);
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          reviewDetail(
            candidates: const [
              ReviewCandidate(
                mbid: 'mb-1',
                title: 'Long Dive',
                artist: 'Mono Tides',
                year: 2004,
                label: 'Columbia; Legacy',
                catalogNumber: 'CK 64935; 88697 12345 2',
                barcode: '886971234523',
                country: 'US',
                format: '2xCD',
                trackCount: 24,
                disambiguation: 'deluxe edition',
                similarityPct: 90,
                components: [
                  CandidateComponent(name: 'missing', distance: 0.5, weight: 1),
                ],
                missingTitles: ['Undertow', 'Shoal'],
              ),
            ],
          ),
        ),
        locale: Locale(locale),
        size: const Size(360, 1600),
      );

      final edition =
          '2004, deluxe edition, Columbia; Legacy, CK 64935; 88697 12345 2, '
          'US, 2xCD, $tracks';
      final counts = '$missing, $barcode';
      final drawn = find.descendant(of: row(mb1), matching: find.text(edition));
      expect(drawn, findsOneWidget);
      final line = tester.renderObject<RenderParagraph>(
        find.descendant(of: drawn, matching: find.byType(RichText)),
      );
      final comment = edition.indexOf('deluxe edition');
      for (final box in line.getBoxesForSelection(
        TextSelection(
          baseOffset: comment,
          extentOffset: comment + 'deluxe edition'.length,
        ),
      )) {
        expect(box.bottom, lessThanOrEqualTo(line.size.height));
      }
      final note = find.descendant(of: row(mb1), matching: find.text(counts));
      expect(
        tester
            .renderObject<RenderParagraph>(
              find.descendant(of: note, matching: find.byType(RichText)),
            )
            .didExceedMaxLines,
        isFalse,
      );
      expect(spoken(tester, mb1), contains('$edition, $counts'));
    });
  }

  testWidgets('at a phone width the rows fit', (tester) async {
    await pumpReviewEntry(
      tester,
      reviewRepoWith(
        single(
          candidates: const [
            ReviewCandidate(
              mbid: 'mb-1',
              title:
                  'Long Dive (Extended Remixes and Rarities from the Harbour '
                  'Sessions)',
              artist: 'Mono Tides and the Northern Shoal Orchestra',
              year: 2019,
              label: 'Tidal Works International',
              country: 'GB',
              format: '2xCD + DVD-Video',
              trackCount: 34,
              disambiguation: 'twentieth anniversary deluxe edition',
              status: 'Promotion',
              similarityPct: 96,
              components: [
                CandidateComponent(name: 'artist', distance: 0.02, weight: 3),
                CandidateComponent(name: 'album', distance: 0.1, weight: 3),
                CandidateComponent(name: 'year', distance: 0, weight: 1),
                CandidateComponent(name: 'tracks', distance: 0.19, weight: 2),
                CandidateComponent(name: 'missing', distance: 0.5, weight: 1),
              ],
              missingTitles: ['Closing Tide', 'Undertow', 'Shoal'],
              extraTrackIndexes: [0],
            ),
          ],
        ),
      ),
      locale: const Locale('es'),
      size: const Size(360, 1600),
    );
    expect(tester.takeException(), isNull);
    expect(row(mb1), findsOneWidget);
    expect(row(deliveredRow), findsOneWidget);
  });
}

/// Frames rather than settling, for a screen whose spinner never stops.
Future<void> frames(WidgetTester tester) async {
  for (var i = 0; i < 5; i++) {
    await tester.pump(const Duration(milliseconds: 50));
  }
}
