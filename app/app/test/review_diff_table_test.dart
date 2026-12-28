import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/review/review_controller.dart';
import 'package:waxdeck/src/review/review_entry_screen.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'fakes.dart';
import 'review_entry_harness.dart';
import 'row_nodes.dart';
import 'wax_finders.dart';

Finder _row(int index) =>
    find.bySemanticsIdentifier(SemanticsIds.diffRow(index));

/// The text reading [text] in the table's row for file [index].
Finder _inRow(int index, String text) =>
    find.descendant(of: _row(index), matching: find.text(text));

/// The colour the part of [text] reading [part] is drawn in.
Color? _colorOf(WidgetTester tester, Finder text, String part) {
  Color? found;
  tester.widget<Text>(text).textSpan?.visitChildren((span) {
    if (span is TextSpan && span.text == part) {
      found = span.style?.color;
      return false;
    }
    return true;
  });
  return found;
}

WaxColors _colors(WidgetTester tester) =>
    WaxColors.of(tester.element(find.byType(ReviewEntryView)));

/// Whether keyboard focus is on [control] or inside it.
bool _focusIn(WidgetTester tester, Finder control) {
  final focused = FocusManager.instance.primaryFocus?.context;
  if (focused == null || control.evaluate().isEmpty) return false;
  final target = tester.element(control);
  if (focused == target) return true;
  var inside = false;
  focused.visitAncestorElements((element) {
    inside = element == target;
    return !inside;
  });
  return inside;
}

const _suggestion = ReviewOverride(artist: 'Mono Tides', title: 'Long Dive');

/// A downloaded video's one file, tagged as the platform names it.
const _video = ReviewTrack(
  path: 'long-dive.opus',
  title: 'Mono Tides - Long Dive [4K]',
  artist: 'TidesVEVO',
  trackNo: 1,
  durationMs: 200000,
);

/// A music download of [_video] offering a suggested name, with no
/// candidates: what the server says the track reads filed under the
/// suggestion is [suggestedName].
ReviewEntryDetail _acquired({
  ReviewName suggestedName = const ReviewName(
    artist: 'Mono Tides',
    title: 'Long Dive',
  ),
  List<ReviewCandidate>? candidates = const [],
}) => reviewDetail(
  origin: 'acquisition',
  suggested: _suggestion,
  suggestedName: suggestedName,
  candidates: candidates,
  tracks: const [_video],
);

/// Every file the same audio as an item the library holds: no answer can
/// be picked.
ReviewEntryDetail _allCopies() => reviewDetail(
  tracks: const [
    ReviewTrack(
      path: '/music/a.flac',
      title: 'opening tide',
      trackNo: 1,
      durationMs: 200000,
      duplicate: DuplicateWarning(kind: 'content', itemPid: 'tr-7'),
    ),
  ],
);

ReviewTrack _onDisc(int disc, int number, String title) => ReviewTrack(
  path: '/music/$disc-$number.flac',
  title: title,
  trackNo: number,
  discNo: disc,
  durationMs: 200000,
);

CandidatePairing _pairs(int file, int disc, int position, String title) =>
    CandidatePairing(
      trackIndex: file,
      disc: disc,
      position: position,
      title: title,
      distance: 0.05,
    );

ReviewCandidate _release(List<CandidatePairing> pairings, {int? discs}) =>
    ReviewCandidate(
      mbid: 'mb-set',
      title: 'Tidal Works',
      artist: 'Mono Tides',
      mediaCount: discs,
      similarityPct: 92,
      pairings: pairings,
    );

void _expectBelow(WidgetTester tester, Finder lower, Finder upper) => expect(
  tester.getTopLeft(lower).dy,
  greaterThanOrEqualTo(tester.getBottomLeft(upper).dy),
);

/// The two forms that take the keys: the entry on a page of its own, and
/// the pane beside the queue, whose keys the queue binds.
final _forms =
    <String, Future<ProviderContainer> Function(WidgetTester, FakeRepository)>{
      'on its own page': pumpReviewEntry,
      'in the pane': (tester, repo) async {
        tester.view.physicalSize = const Size(1400, 1200);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        return pumpReviewSurface(tester, repo);
      },
    };

ReviewAnswer? _picked(ProviderContainer container) =>
    container.read(reviewAnswerProvider('rv-1')).answer;

final _tag = find.bySemanticsIdentifier(SemanticsIds.reviewUnofficialTag);

void main() {
  group('the table previews the answer picked', () {
    testWidgets("a candidate's pairings, its extra file and the tracks no "
        'file matched', (tester) async {
      await pumpReviewEntry(tester, reviewRepoWith(reviewDetail()));

      expect(_inRow(0, '1. Opening Tide (The Cardinal Waves)'), findsOneWidget);
      expect(_inRow(1, 'Extra file, no counterpart'), findsOneWidget);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.diffMissing(0)),
        findsOneWidget,
      );

      await pickReviewAnswer(tester, const ReviewCatalogAnswer('mb-2'));
      expect(_inRow(0, 'Unmatched'), findsOneWidget);
      expect(_inRow(1, 'Unmatched'), findsOneWidget);
    });

    testWidgets('the suggested name: the artist and title the server says '
        'the track reads, its number unchanged', (tester) async {
      await pumpReviewEntry(tester, reviewRepoWith(_acquired()));
      await pickReviewAnswer(tester, const ReviewSuggestedAnswer());

      expect(_inRow(0, '1. Long Dive (Mono Tides)'), findsOneWidget);
    });

    testWidgets('never a name the client made: an artist the track already '
        'credits stays as the server reads it', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          _acquired(
            suggestedName: const ReviewName(
              artist: 'TidesVEVO',
              title: 'Long Dive',
            ),
          ),
        ),
      );
      await pickReviewAnswer(tester, const ReviewSuggestedAnswer());

      expect(_inRow(0, '1. Long Dive (TidesVEVO)'), findsOneWidget);
      expect(find.textContaining('(Mono Tides)'), findsNothing);
    });

    testWidgets('the unofficial switch tags the column and changes no value', (
      tester,
    ) async {
      await pumpReviewEntry(tester, reviewRepoWith(_acquired()));
      await pickReviewAnswer(tester, const ReviewSuggestedAnswer());
      expect(_tag, findsNothing);

      await tapUnofficial(tester);
      expect(
        find.descendant(of: _tag, matching: find.text('Unofficial')),
        findsOneWidget,
      );
      expect(_inRow(0, '1. Long Dive (Mono Tides)'), findsOneWidget);

      await pickReviewAnswer(tester, const ReviewDeliveredAnswer());
      expect(_tag, findsOneWidget);
      expect(
        _inRow(0, '1. Mono Tides - Long Dive [4K] (TidesVEVO)'),
        findsNWidgets(2),
      );
    });

    testWidgets('the tag is of the medium chosen', (tester) async {
      await pumpReviewEntry(tester, reviewRepoWith(_acquired()));
      await tapUnofficial(tester);
      WaxDomain domain() => tester
          .widget<DomainBadge>(
            find.descendant(of: _tag, matching: find.byType(DomainBadge)),
          )
          .domain;
      expect(domain(), WaxDomain.music);
      await tester.tap(
        find.bySemanticsIdentifier(
          SemanticsIds.reviewMediumOption(MediaType.audiobook.wireName),
        ),
      );
      await tester.pumpAndSettle();
      expect(domain(), WaxDomain.audiobooks);
    });

    testWidgets('the tags delivered, all kept', (tester) async {
      await pumpReviewEntry(tester, reviewRepoWith(reviewDetail()));
      await pickReviewAnswer(tester, const ReviewDeliveredAnswer());

      // Each file's own values on both sides, none of them a change.
      final colors = _colors(tester);
      for (final (row, text, title) in const [
        (0, '1. opening tide (untagged)', 'opening tide (untagged)'),
        (1, 'bonus jam', 'bonus jam'),
      ]) {
        expect(_inRow(row, text), findsNWidgets(2));
        expect(
          _colorOf(tester, _inRow(row, text).last, title),
          colors.textTertiary,
        );
      }
      expect(find.text('Extra file, no counterpart'), findsNothing);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.diffMissingBand),
        findsNothing,
      );
    });

    testWidgets('an audiobook keeps its tags, a suggestion or not', (
      tester,
    ) async {
      await pumpReviewEntry(tester, reviewRepoWith(_acquired()));
      await tester.tap(
        find.bySemanticsIdentifier(
          SemanticsIds.reviewMediumOption('audiobook'),
        ),
      );
      await tester.pumpAndSettle();

      expect(
        _inRow(0, '1. Mono Tides - Long Dive [4K] (TidesVEVO)'),
        findsNWidgets(2),
      );
      expect(find.textContaining('Long Dive (Mono Tides)'), findsNothing);
    });

    testWidgets('with nothing picked the Proposed column is empty', (
      tester,
    ) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(reviewDetail(candidates: const [])),
      );

      expect(find.text('Proposed'), findsOneWidget);
      expect(find.text('Unmatched'), findsNothing);
      expect(_inRow(0, '1. opening tide (untagged)'), findsOneWidget);
      expect(
        find.descendant(of: _row(0), matching: find.byType(Text)),
        findsOneWidget,
      );
    });

    testWidgets('a decided entry previews the name it was filed under', (
      tester,
    ) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          reviewDetail(
            status: 'as-is',
            origin: 'acquisition',
            suggested: _suggestion,
            suggestedName: const ReviewName(
              artist: 'Mono Tides',
              title: 'Long Dive',
            ),
            filedName: const ReviewName(
              artist: 'Mono Tides',
              title: 'Long Dive (Radio Edit)',
            ),
            candidates: const [],
            tracks: const [_video],
          ),
        ),
      );

      expect(
        _inRow(0, '1. Long Dive (Radio Edit) (Mono Tides)'),
        findsOneWidget,
      );
      expect(_tag, findsNothing);
    });

    testWidgets('one decided unofficial under its delivered tags keeps them, '
        'tagged', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          reviewDetail(
            status: 'unofficial',
            origin: 'acquisition',
            suggested: _suggestion,
            suggestedName: const ReviewName(
              artist: 'Mono Tides',
              title: 'Long Dive',
            ),
            candidates: const [],
            tracks: const [_video],
          ),
        ),
      );
      expect(
        _inRow(0, '1. Mono Tides - Long Dive [4K] (TidesVEVO)'),
        findsNWidgets(2),
      );
      expect(_tag, findsOneWidget);
    });
  });

  group('the artist a picked release writes on each track', () {
    ReviewCandidate tides({bool compilation = false}) => ReviewCandidate(
      mbid: 'mb-tides',
      title: 'Long Dive',
      artist: 'Mono Tides',
      compilation: compilation,
      similarityPct: 96,
      // No artist of its own: it credits the release's.
      pairings: const [
        CandidatePairing(
          trackIndex: 0,
          position: 1,
          title: 'Long Dive',
          distance: 0.05,
        ),
      ],
    );

    testWidgets("the release's, where the pairing names none, as a change "
        "over the channel's name", (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          reviewDetail(tracks: const [_video], candidates: [tides()]),
        ),
      );
      await pickReviewAnswer(tester, const ReviewCatalogAnswer('mb-tides'));

      final proposed = _inRow(0, '1. Long Dive (Mono Tides)');
      expect(proposed, findsOneWidget);
      expect(
        _colorOf(tester, proposed, 'Mono Tides'),
        _colors(tester).textPrimary,
      );
    });

    testWidgets('dimmed where the file already reads it', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          reviewDetail(
            tracks: const [
              ReviewTrack(
                path: 'long-dive.flac',
                title: 'Long Dive',
                artist: 'Mono Tides',
                trackNo: 1,
                durationMs: 200000,
              ),
            ],
            candidates: [tides()],
          ),
        ),
      );
      await pickReviewAnswer(tester, const ReviewCatalogAnswer('mb-tides'));

      final both = _inRow(0, '1. Long Dive (Mono Tides)');
      expect(both, findsNWidgets(2));
      expect(
        _colorOf(tester, both.last, 'Mono Tides'),
        _colors(tester).textTertiary,
      );
    });

    testWidgets("a compilation's pairing with none keeps the file's own", (
      tester,
    ) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          reviewDetail(
            tracks: const [_video],
            candidates: [tides(compilation: true)],
          ),
        ),
      );
      await pickReviewAnswer(tester, const ReviewCatalogAnswer('mb-tides'));

      final proposed = _inRow(0, '1. Long Dive (TidesVEVO)');
      expect(proposed, findsOneWidget);
      expect(
        _colorOf(tester, proposed, 'TidesVEVO'),
        _colors(tester).textTertiary,
      );
      expect(find.textContaining('(Mono Tides)'), findsNothing);
    });
  });

  group('a file the library already holds previews unchanged', () {
    const opening = ReviewTrack(
      path: '/music/a.flac',
      title: 'opening tide',
      trackNo: 1,
      durationMs: 200000,
    );
    const copy = DuplicateWarning(kind: 'content', itemPid: 'tr-7');
    final paired = _release([
      _pairs(0, 1, 1, 'Opening Tide'),
      _pairs(1, 1, 2, 'Undertow'),
    ]);

    for (final (state, status, held) in const [
      (
        'pending, the same audio as an item',
        'pending',
        ReviewTrack(
          path: '/music/b.flac',
          title: 'undertow (live)',
          trackNo: 7,
          durationMs: 200000,
          duplicate: copy,
        ),
      ),
      (
        'decided, held where it would have gone',
        'applied',
        ReviewTrack(
          path: '/music/b.flac',
          title: 'undertow (live)',
          trackNo: 7,
          durationMs: 200000,
          duplicate: copy,
        ),
      ),
      (
        'decided, joined to an item',
        'applied',
        ReviewTrack(
          pid: 'tr-7',
          path: '/music/b.flac',
          title: 'undertow (live)',
          trackNo: 7,
          durationMs: 200000,
          joined: true,
        ),
      ),
    ]) {
      testWidgets('$state, whatever the release pairs it with', (tester) async {
        await pumpReviewEntry(
          tester,
          reviewRepoWith(
            reviewDetail(
              status: status,
              appliedMbid: status == 'pending' ? null : 'mb-set',
              tracks: [opening, held],
              candidates: [paired],
            ),
          ),
        );
        if (status == 'pending') {
          await pickReviewAnswer(tester, const ReviewCatalogAnswer('mb-set'));
        }

        final both = _inRow(1, '7. undertow (live)');
        expect(both, findsNWidgets(2));
        final colors = _colors(tester);
        for (final part in ['7', 'undertow (live)']) {
          expect(_colorOf(tester, both.last, part), colors.textTertiary);
        }
        expect(
          find.descendant(
            of: _row(1),
            matching: find.textContaining('Undertow'),
          ),
          findsNothing,
        );
        // The other file takes the release's values.
        expect(_inRow(0, '1. Opening Tide (Mono Tides)'), findsOneWidget);
      });
    }
  });

  group('rows follow their files', () {
    testWidgets('when another pick puts them under other discs', (
      tester,
    ) async {
      ReviewTrack untagged(String path, String title) =>
          ReviewTrack(path: path, title: title, durationMs: 200000);
      ReviewCandidate onDiscs(String mbid, int first, int second) =>
          ReviewCandidate(
            mbid: mbid,
            title: 'Tidal Works',
            artist: 'Mono Tides',
            mediaCount: 2,
            similarityPct: 90,
            pairings: [
              _pairs(0, first, 1, 'Ebb'),
              _pairs(1, second, 1, 'Flow'),
            ],
          );
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          reviewDetail(
            tracks: [
              untagged('/music/x.flac', 'x'),
              untagged('/music/y.flac', 'y'),
            ],
            candidates: [onDiscs('mb-a', 2, 1), onDiscs('mb-b', 1, 2)],
          ),
        ),
      );
      await pickReviewAnswer(tester, const ReviewCatalogAnswer('mb-a'));
      // mb-a draws the second file first.
      _expectBelow(tester, _row(0), _row(1));

      await expectRowsKeepTheirNodes(tester, [
        SemanticsIds.diffRow(0),
        SemanticsIds.diffRow(1),
      ], () => pickReviewAnswer(tester, const ReviewCatalogAnswer('mb-b')));
      _expectBelow(tester, _row(1), _row(0));
    });
  });

  group('changed values stand out, unchanged ones are dimmed', () {
    testWidgets('each of number, title and artist apart', (tester) async {
      await pumpReviewEntry(tester, reviewRepoWith(reviewDetail()));
      final colors = _colors(tester);
      final proposed = _inRow(0, '1. Opening Tide (The Cardinal Waves)');

      expect(_colorOf(tester, proposed, '1'), colors.textTertiary);
      expect(_colorOf(tester, proposed, 'Opening Tide'), colors.textPrimary);
      expect(
        _colorOf(tester, proposed, 'The Cardinal Waves'),
        colors.textPrimary,
      );
    });

    for (final (locale, of) in [('en', 'of'), ('es', 'de')]) {
      testWidgets('a number reads beside how many its disc holds, and alone '
          'carries the emphasis, in $locale', (tester) async {
        await pumpReviewEntry(
          tester,
          reviewRepoWith(
            reviewDetail(
              tracks: const [
                ReviewTrack(
                  path: '/music/a.flac',
                  title: 'Opening Tide',
                  artist: 'Mono Tides',
                  trackNo: 4,
                  durationMs: 200000,
                ),
                ReviewTrack(
                  path: '/music/b.flac',
                  title: 'Undertow',
                  artist: 'Mono Tides',
                  trackNo: 2,
                  durationMs: 200000,
                ),
              ],
              candidates: const [
                ReviewCandidate(
                  mbid: 'mb-1',
                  title: 'Neon Meridian',
                  artist: 'Mono Tides',
                  similarityPct: 94,
                  pairings: [
                    CandidatePairing(
                      trackIndex: 0,
                      position: 3,
                      trackTotal: 12,
                      title: 'Opening Tide',
                      distance: 0.05,
                    ),
                    CandidatePairing(
                      trackIndex: 1,
                      position: 2,
                      title: 'Undertow',
                      distance: 0.05,
                    ),
                  ],
                ),
              ],
            ),
          ),
          locale: Locale(locale),
          size: const Size(360, 1600),
        );
        final colors = _colors(tester);
        final proposed = _inRow(0, '3 $of 12. Opening Tide (Mono Tides)');
        expect(proposed, findsOneWidget);
        expect(_inRow(0, '4. Opening Tide (Mono Tides)'), findsOneWidget);
        expect(_colorOf(tester, proposed, '3'), colors.textPrimary);
        expect(_colorOf(tester, proposed, ' $of 12. '), colors.textTertiary);
        expect(
          _inRow(1, '2. Undertow (Mono Tides)'),
          findsNWidgets(2),
          reason: 'its pairing names no total',
        );
        expect(tester.takeException(), isNull);
      });
    }

    testWidgets('a renumbered file with its title kept', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          reviewDetail(
            tracks: const [
              ReviewTrack(
                path: '/music/a.flac',
                title: 'Opening Tide',
                artist: 'Mono Tides',
                trackNo: 2,
                durationMs: 200000,
              ),
            ],
            candidates: [
              _release([_pairs(0, 1, 1, 'Opening Tide')]),
            ],
          ),
        ),
      );
      final colors = _colors(tester);
      final proposed = _inRow(0, '1. Opening Tide (Mono Tides)').last;

      expect(_colorOf(tester, proposed, '1'), colors.textPrimary);
      expect(_colorOf(tester, proposed, 'Opening Tide'), colors.textTertiary);
      expect(_colorOf(tester, proposed, 'Mono Tides'), colors.textTertiary);
    });

    testWidgets('the suggested name against the tags it replaces', (
      tester,
    ) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          _acquired(
            suggestedName: const ReviewName(
              artist: 'TidesVEVO',
              title: 'Long Dive',
            ),
          ),
        ),
      );
      await pickReviewAnswer(tester, const ReviewSuggestedAnswer());
      final colors = _colors(tester);
      final proposed = _inRow(0, '1. Long Dive (TidesVEVO)');

      expect(_colorOf(tester, proposed, 'Long Dive'), colors.textPrimary);
      expect(_colorOf(tester, proposed, 'TidesVEVO'), colors.textTertiary);
      expect(_colorOf(tester, proposed, '1'), colors.textTertiary);
    });
  });

  group('discs', () {
    final twoDiscs = <ReviewTrack>[
      _onDisc(1, 1, 'Ebb'),
      _onDisc(1, 2, 'Flow'),
      _onDisc(2, 1, 'Slack'),
      _onDisc(2, 2, 'Surge'),
    ];

    testWidgets('a unit whose files carry two discs groups its rows under a '
        'band per disc, numbered within it', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(reviewDetail(tracks: twoDiscs, candidates: const [])),
      );

      final one = find.text('Disc 1');
      final two = find.text('Disc 2');
      expect(one, findsOneWidget);
      expect(two, findsOneWidget);
      _expectBelow(tester, _row(0), one);
      _expectBelow(tester, _row(1), _row(0));
      _expectBelow(tester, two, _row(1));
      _expectBelow(tester, _row(2), two);
      expect(_inRow(2, '1. Slack'), findsOneWidget);
    });

    testWidgets('a pairing onto the other disc says which, as a change', (
      tester,
    ) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          reviewDetail(
            tracks: twoDiscs,
            candidates: [
              _release([
                _pairs(0, 1, 1, 'Ebb'),
                _pairs(1, 1, 2, 'Flow'),
                _pairs(2, 1, 3, 'Slack'),
                _pairs(3, 2, 2, 'Surge'),
              ], discs: 2),
            ],
          ),
        ),
      );

      // The file stays with its own disc, where it is read.
      _expectBelow(tester, _row(2), find.text('Disc 2').first);
      expect(_inRow(2, '3. Slack (Mono Tides)'), findsOneWidget);
      final moved = _inRow(2, 'Disc 1');
      expect(moved, findsOneWidget);
      expect(
        tester.widget<Text>(moved).style?.color,
        _colors(tester).textPrimary,
      );
      expect(_inRow(3, 'Disc 2'), findsNothing);
    });

    testWidgets('a release that spans discs groups the files by the disc it '
        'puts them on, numbered within it', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(
          reviewDetail(
            tracks: const [
              ReviewTrack(
                path: '/music/01.flac',
                title: 'Ebb',
                trackNo: 1,
                durationMs: 200000,
              ),
              ReviewTrack(
                path: '/music/02.flac',
                title: 'Flow',
                trackNo: 2,
                durationMs: 200000,
              ),
              ReviewTrack(
                path: '/music/03.flac',
                title: 'Slack',
                trackNo: 3,
                durationMs: 200000,
              ),
            ],
            candidates: [
              _release([
                _pairs(0, 1, 1, 'Ebb'),
                _pairs(1, 1, 2, 'Flow'),
                _pairs(2, 2, 1, 'Slack'),
              ], discs: 2),
            ],
          ),
        ),
      );

      final one = find.text('Disc 1');
      final two = find.text('Disc 2');
      expect(one, findsOneWidget);
      expect(two, findsOneWidget);
      _expectBelow(tester, _row(1), one);
      _expectBelow(tester, two, _row(1));
      _expectBelow(tester, _row(2), two);
      final proposed = _inRow(2, '1. Slack (Mono Tides)');
      expect(proposed, findsOneWidget);
      expect(_colorOf(tester, proposed, '1'), _colors(tester).textPrimary);
    });

    testWidgets('a one-disc unit and release draw no band', (tester) async {
      await pumpReviewEntry(tester, reviewRepoWith(reviewDetail()));
      expect(find.textContaining('Disc '), findsNothing);
    });
  });

  group('the table at its narrowest', () {
    const current = '1. opening tide (untagged)';
    const proposed = '1. Opening Tide (The Cardinal Waves)';

    Finder horizontalScrollerOver(Finder row) => find.ancestor(
      of: row,
      matching: find.byWidgetPredicate(
        (w) =>
            w is Scrollable &&
            axisDirectionToAxis(w.axisDirection) == Axis.horizontal,
      ),
    );

    testWidgets('at the two-pane floor the columns stand side by side', (
      tester,
    ) async {
      await pumpReviewPaneAtWidth(
        tester,
        reviewRepoWith(reviewDetail()),
        ReviewEntryView.minWidth,
      );
      final now = tester.getRect(_inRow(0, current));
      final then = tester.getRect(_inRow(0, proposed));
      expect(then.left, greaterThan(now.right));
      expect(then.top, lessThan(now.bottom));
    });

    testWidgets('one pixel under it each row stacks the proposed value '
        'under the current one', (tester) async {
      await pumpReviewPaneAtWidth(
        tester,
        reviewRepoWith(reviewDetail()),
        ReviewEntryView.minWidth - 1,
      );
      _expectBelow(tester, _inRow(0, proposed), _inRow(0, current));
      _expectBelow(tester, find.text('Proposed'), find.text('Current'));
      expect(horizontalScrollerOver(_row(0)), findsNothing);
    });

    testWidgets('at 360 nothing scrolls sideways or overflows, and Proposed '
        'reads whole', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(reviewDetail(landed: true)),
        size: const Size(360, 2000),
      );

      expect(tester.takeException(), isNull);
      expect(horizontalScrollerOver(_row(0)), findsNothing);
      final row = tester.getRect(_row(0));
      final then = tester.getRect(_inRow(0, proposed));
      expect(row.right, lessThanOrEqualTo(360));
      expect(then.left, greaterThanOrEqualTo(row.left));
      expect(then.right, lessThanOrEqualTo(row.right));
      _expectBelow(tester, _inRow(0, proposed), _inRow(0, current));
      // The row's menu keeps its place at the end.
      expect(
        tester
            .getRect(find.bySemanticsIdentifier(SemanticsIds.trackMenu('tr-1')))
            .right,
        lessThanOrEqualTo(row.right),
      );
    });
  });

  group('the keys on a page of its own', () {
    testWidgets('a approves the answer picked', (tester) async {
      final repo = reviewRepoWith(reviewDetail());
      await pumpReviewEntry(tester, repo);
      await pickReviewAnswer(tester, const ReviewCatalogAnswer('mb-2'));

      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls.single.action, 'approve');
      expect(repo.decideReviewCalls.single.candidateMbid, 'mb-2');
    });

    testWidgets('a sends the suggested answer as Approve does', (tester) async {
      final repo = reviewRepoWith(_acquired());
      await pumpReviewEntry(tester, repo);
      await pickReviewAnswer(tester, const ReviewSuggestedAnswer());

      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls.single.action, 'as-is');
      expect(repo.decideReviewCalls.single.useSuggested, isTrue);
    });

    testWidgets('a does nothing while Approve is disabled', (tester) async {
      final repo = reviewRepoWith(reviewDetail(candidates: const []));
      await pumpReviewEntry(tester, repo);
      expect(
        tester
            .widget<WaxButton>(
              waxControl<WaxButton>(SemanticsIds.reviewApprove),
            )
            .onPressed,
        isNull,
      );

      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls, isEmpty);
    });

    testWidgets('s skips', (tester) async {
      final repo = reviewRepoWith(reviewDetail());
      await pumpReviewEntry(tester, repo);

      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls.single.action, 'skip');
      expect(repo.decideReviewCalls.single.useSuggested, isNull);
    });

    for (final (pick, flag) in const [
      (null, null),
      (ReviewCatalogAnswer('mb-2'), null),
      (ReviewSuggestedAnswer(), true),
      (ReviewDeliveredAnswer(), false),
    ]) {
      testWidgets('u marks an unofficial release with $pick picked', (
        tester,
      ) async {
        final repo = reviewRepoWith(
          _acquired(candidates: pick == null ? const [] : null),
        );
        await pumpReviewEntry(tester, repo);
        if (pick != null) await pickReviewAnswer(tester, pick);

        await tester.sendKeyEvent(LogicalKeyboardKey.keyU);
        await tester.pumpAndSettle();

        expect(repo.decideReviewCalls.single.action, 'unofficial');
        expect(repo.decideReviewCalls.single.useSuggested, flag);
        expect(repo.decideReviewCalls.single.candidateMbid, isNull);
      });
    }

    testWidgets('a with the switch on marks what is picked', (tester) async {
      final repo = reviewRepoWith(_acquired());
      await pumpReviewEntry(tester, repo);
      await tapUnofficial(tester);

      await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls.single.action, 'unofficial');
      expect(repo.decideReviewCalls.single.useSuggested, isTrue);
    });

    testWidgets('u does nothing where every file is a copy', (tester) async {
      final repo = reviewRepoWith(_allCopies());
      await pumpReviewEntry(tester, repo);

      await tester.sendKeyEvent(LogicalKeyboardKey.keyU);
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls, isEmpty);
    });

    testWidgets('a decided entry takes no decision key', (tester) async {
      final repo = reviewRepoWith(
        reviewDetail(status: 'applied', appliedMbid: 'mb-1', revertible: true),
      );
      await pumpReviewEntry(tester, repo);

      for (final key in [
        LogicalKeyboardKey.keyA,
        LogicalKeyboardKey.keyS,
        LogicalKeyboardKey.keyU,
      ]) {
        await tester.sendKeyEvent(key);
        await tester.pumpAndSettle();
      }

      expect(repo.decideReviewCalls, isEmpty);
    });
  });

  for (final MapEntry(key: form, value: pump) in _forms.entries) {
    group('1 to 9 $form', () {
      testWidgets('pick the row of their number', (tester) async {
        final container = await pump(tester, reviewRepoWith(reviewDetail()));

        await tester.sendKeyEvent(LogicalKeyboardKey.digit2);
        await tester.pumpAndSettle();
        expect(_picked(container), const ReviewCatalogAnswer('mb-2'));
        expect(_inRow(0, 'Unmatched'), findsOneWidget);

        // mb-1, mb-2, then As delivered: no suggested row on an upload.
        await tester.sendKeyEvent(LogicalKeyboardKey.digit3);
        await tester.pumpAndSettle();
        expect(_picked(container), const ReviewDeliveredAnswer());
      });

      testWidgets("the number pad's digits pick as the top row's do", (
        tester,
      ) async {
        final container = await pump(tester, reviewRepoWith(reviewDetail()));

        await tester.sendKeyEvent(LogicalKeyboardKey.numpad2, character: '2');
        await tester.pumpAndSettle();
        expect(_picked(container), const ReviewCatalogAnswer('mb-2'));
      });

      testWidgets('a shifted digit picks nothing', (tester) async {
        final container = await pump(tester, reviewRepoWith(reviewDetail()));

        await tester.sendKeyDownEvent(LogicalKeyboardKey.shiftLeft);
        await tester.sendKeyEvent(LogicalKeyboardKey.digit2, character: '@');
        await tester.sendKeyUpEvent(LogicalKeyboardKey.shiftLeft);
        await tester.pumpAndSettle();
        expect(_picked(container), isNull);
      });

      testWidgets('ignore a row that is not there', (tester) async {
        final container = await pump(tester, reviewRepoWith(reviewDetail()));

        await tester.sendKeyEvent(LogicalKeyboardKey.digit2);
        await tester.pumpAndSettle();
        await tester.sendKeyEvent(LogicalKeyboardKey.digit4);
        await tester.pumpAndSettle();
        await tester.sendKeyEvent(LogicalKeyboardKey.digit9);
        await tester.pumpAndSettle();

        expect(_picked(container), const ReviewCatalogAnswer('mb-2'));
      });

      testWidgets('ignore a row that cannot be picked', (tester) async {
        final container = await pump(tester, reviewRepoWith(_allCopies()));

        for (final key in [
          LogicalKeyboardKey.digit1,
          LogicalKeyboardKey.digit3,
        ]) {
          await tester.sendKeyEvent(key);
          await tester.pumpAndSettle();
        }

        expect(_picked(container), isNull);
      });

      testWidgets('stay text in a search field', (tester) async {
        final container = await pump(tester, reviewRepoWith(reviewDetail()));
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyToggle),
        );
        await tester.pumpAndSettle();
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyField('album')),
        );
        await tester.pumpAndSettle();

        // Not handled, so the platform delivers the character to the
        // field as it does any other typed into it.
        expect(await tester.sendKeyEvent(LogicalKeyboardKey.digit2), isFalse);
        await tester.pumpAndSettle();
        expect(_picked(container), isNull);
      });
    });
  }

  testWidgets('tabbing on from the search reaches the decision bar before '
      'any track menu', (tester) async {
    await pumpReviewEntry(tester, reviewRepoWith(reviewDetail(landed: true)));
    final toggle = waxControl<WaxButton>(SemanticsIds.reviewIdentifyToggle);
    Focus.of(
      tester.element(
        find.descendant(of: toggle, matching: find.byType(WaxFocusRing)).first,
      ),
    ).requestFocus();
    await tester.pump();

    final approve = waxControl<WaxButton>(SemanticsIds.reviewApprove);
    final menu = waxControl<WaxMenuButton<String>>(
      SemanticsIds.trackMenu('tr-1'),
    );
    final reached = <String>[];
    for (var i = 0; i < 12 && !reached.contains('menu'); i++) {
      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.pump();
      if (_focusIn(tester, approve)) reached.add('approve');
      if (_focusIn(tester, menu)) reached.add('menu');
    }

    expect(reached, ['approve', 'menu']);
  });
}
