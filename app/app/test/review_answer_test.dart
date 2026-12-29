import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/review/review_controller.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import 'review_entry_harness.dart';

/// The answer model: which rows an entry offers, which one it shows
/// picked, and what deciding by each sends.
void main() {
  const suggestion = ReviewOverride(artist: 'Mono Tides', title: 'Long Dive');
  const named = ReviewName(artist: 'Mono Tides', title: 'Long Dive');
  const mb1 = ReviewCatalogAnswer('mb-1');
  const mb2 = ReviewCatalogAnswer('mb-2');
  const suggested = ReviewSuggestedAnswer();
  const delivered = ReviewDeliveredAnswer();
  const ReviewPick nothing = (answer: null, unofficial: false);

  /// A download offering [named], its track reading [track].
  ReviewEntryDetail download({
    String status = 'pending',
    bool identifying = false,
    ReviewName? filedName,
    ReviewName track = const ReviewName(
      artist: 'TidesVEVO',
      title: 'Mono Tides - Long Dive',
    ),
  }) => reviewDetail(
    status: status,
    origin: 'acquisition',
    identifying: identifying,
    suggested: suggestion,
    suggestedName: named,
    filedName: filedName,
    tracks: [
      ReviewTrack(
        path: 'a.webm',
        title: track.title ?? '',
        artist: track.artist,
        durationMs: 200000,
      ),
    ],
  );

  ReviewPick shown(
    ReviewEntryDetail detail,
    ReviewAnswer? answer, {
    bool unofficial = false,
    MediaType medium = MediaType.music,
  }) => resolveReviewPick(detail, (
    answer: answer,
    unofficial: unofficial,
  ), medium);

  const copies = [
    ReviewTrack(
      path: 'a.flac',
      title: 'opening tide',
      durationMs: 200000,
      duplicate: DuplicateWarning(kind: 'content'),
    ),
  ];

  group('answers compare by value', () {
    test('a release by its id, the other two by kind', () {
      expect(const ReviewCatalogAnswer('mb-1'), mb1);
      expect(mb1.hashCode, const ReviewCatalogAnswer('mb-1').hashCode);
      expect(mb1, isNot(mb2));
      expect(suggested, const ReviewSuggestedAnswer());
      expect(delivered, const ReviewDeliveredAnswer());
      expect(suggested, isNot(delivered));
    });
  });

  group('reviewAnswersOf', () {
    test('music: the candidates in rank order, then as delivered', () {
      expect(reviewAnswersOf(reviewDetail(), MediaType.music), [
        mb1,
        mb2,
        delivered,
      ]);
    });

    test('a download: the suggested name before the last', () {
      expect(reviewAnswersOf(download(), MediaType.music), [
        mb1,
        mb2,
        suggested,
        delivered,
      ]);
    });

    test('no suggested name the track reads already', () {
      for (final track in const [
        ReviewName(artist: 'Mono Tides', title: 'Long Dive'),
        ReviewName(artist: ' Mono Tides', title: 'Long Dive '),
      ]) {
        expect(reviewAnswersOf(download(track: track), MediaType.music), [
          mb1,
          mb2,
          delivered,
        ], reason: '$track');
      }
      expect(
        reviewAnswersOf(
          reviewDetail(
            suggestedName: const ReviewName(title: 'Long Dive', artist: ''),
            tracks: const [
              ReviewTrack(path: 'a.webm', title: 'Long Dive', durationMs: 1),
            ],
          ),
          MediaType.music,
        ),
        [mb1, mb2, delivered],
        reason: 'no artist and an empty one are alike',
      );
    });

    test('a name differing in its artist alone is offered', () {
      expect(
        reviewAnswersOf(
          download(
            track: const ReviewName(artist: 'TidesVEVO', title: 'Long Dive'),
          ),
          MediaType.music,
        ),
        contains(suggested),
      );
    });

    test('an audiobook: as delivered alone', () {
      expect(reviewAnswersOf(download(), MediaType.audiobook), [delivered]);
    });
  });

  group('reviewAllCopies', () {
    test('every file the same audio as an item the library holds', () {
      expect(reviewAllCopies(reviewDetail(tracks: copies)), isTrue);
    });

    test('not with one new file beside them, nor with no files', () {
      expect(
        reviewAllCopies(
          reviewDetail(
            tracks: [
              ...copies,
              const ReviewTrack(path: 'b.flac', title: 'b', durationMs: 1),
            ],
          ),
        ),
        isFalse,
      );
      expect(reviewAllCopies(reviewDetail(tracks: const [])), isFalse);
    });

    test('not for a name or a sound alike', () {
      expect(
        reviewAllCopies(
          reviewDetail(
            tracks: const [
              ReviewTrack(
                path: 'a.flac',
                title: 'a',
                durationMs: 1,
                duplicate: DuplicateWarning(kind: 'name'),
              ),
            ],
          ),
        ),
        isFalse,
      );
    });
  });

  group('reviewAnswerPickable', () {
    test('a row the entry offers', () {
      final detail = download();
      for (final answer in [mb1, mb2, suggested, delivered]) {
        expect(
          reviewAnswerPickable(detail, answer, MediaType.music),
          isTrue,
          reason: '$answer',
        );
      }
      expect(
        reviewAnswerPickable(
          detail,
          const ReviewCatalogAnswer('mb-gone'),
          MediaType.music,
        ),
        isFalse,
      );
    });

    test('no release, nor the suggested name, for an audiobook', () {
      final detail = download();
      expect(reviewAnswerPickable(detail, mb1, MediaType.audiobook), isFalse);
      expect(
        reviewAnswerPickable(detail, suggested, MediaType.audiobook),
        isFalse,
      );
      expect(
        reviewAnswerPickable(detail, delivered, MediaType.audiobook),
        isTrue,
      );
    });

    test('no release while identifying, the other rows still', () {
      final detail = download(identifying: true);
      expect(reviewAnswerPickable(detail, mb1, MediaType.music), isFalse);
      expect(reviewAnswerPickable(detail, suggested, MediaType.music), isTrue);
      expect(reviewAnswerPickable(detail, delivered, MediaType.music), isTrue);
    });

    test('nothing where every file is a copy, or once decided', () {
      for (final detail in [
        reviewDetail(tracks: copies),
        reviewDetail(status: 'skipped'),
      ]) {
        for (final answer in [mb1, delivered]) {
          expect(
            reviewAnswerPickable(detail, answer, MediaType.music),
            isFalse,
            reason: '${detail.status} $answer',
          );
        }
      }
    });
  });

  group('resolveReviewPick on a pending entry', () {
    test('defaults to the best candidate', () {
      expect(shown(reviewDetail(), null), (answer: mb1, unofficial: false));
    });

    group('defaults to the entry\'s best', () {
      ReviewPick on(CandidateSummary? best, {bool identifying = false}) =>
          shown(reviewDetail(best: best, identifying: identifying), null);

      test('wherever it is among them', () {
        expect(on(reviewBest(reviewDetailCandidates[1])).answer, mb2);
        expect(on(reviewBest(reviewDetailCandidates[0])).answer, mb1);
      });

      test('the first where it is not', () {
        const gone = CandidateSummary(
          mbid: 'mb-9',
          title: 'Neon Meridian',
          artist: 'The Cardinal Waves',
          similarityPct: 90,
        );
        expect(on(gone).answer, mb1);
      });

      test('not while identifying', () {
        final best = reviewBest(reviewDetailCandidates[1]);
        expect(on(best, identifying: true).answer, isNull);
      });
    });

    test('a pick stays whatever the best becomes', () {
      final detail = reviewDetail(best: reviewBest(reviewDetailCandidates[1]));
      expect(shown(detail, mb1).answer, mb1);
      expect(shown(detail, delivered).answer, delivered);
    });

    test('takes what was picked', () {
      final detail = download();
      for (final answer in [mb2, suggested, delivered]) {
        expect(shown(detail, answer).answer, answer);
      }
    });

    test('music with no candidates waits for a pick', () {
      final detail = reviewDetail(candidates: const []);
      expect(shown(detail, null).answer, isNull);
      expect(shown(detail, delivered).answer, delivered);
    });

    test('an audiobook has its one answer picked from the start', () {
      for (final picked in [null, mb2, suggested, delivered]) {
        expect(shown(download(), picked, medium: MediaType.audiobook), (
          answer: delivered,
          unofficial: false,
        ), reason: '$picked');
      }
    });

    test('picks no release while identifying, and keeps the other rows', () {
      final detail = download(identifying: true);
      expect(shown(detail, null).answer, isNull);
      expect(shown(detail, mb2).answer, isNull);
      expect(shown(detail, suggested).answer, suggested);
      expect(shown(detail, delivered).answer, delivered);
    });

    test('picks and marks nothing where every file is a copy', () {
      final detail = reviewDetail(tracks: copies);
      for (final medium in [MediaType.music, MediaType.audiobook]) {
        expect(shown(detail, null, medium: medium), nothing);
        expect(
          shown(detail, delivered, unofficial: true, medium: medium),
          nothing,
        );
      }
    });

    test('a release the search again dropped falls back to the new best', () {
      final searched = reviewDetail(
        candidates: const [
          ReviewCandidate(
            mbid: 'mb-3',
            title: 'Neon Meridian (Live)',
            artist: 'The Cardinal Waves',
            similarityPct: 80,
          ),
          ReviewCandidate(
            mbid: 'mb-1',
            title: 'Neon Meridian',
            artist: 'The Cardinal Waves',
            similarityPct: 70,
          ),
        ],
      );
      expect(shown(searched, mb2).answer, const ReviewCatalogAnswer('mb-3'));
      expect(
        shown(searched, mb1).answer,
        mb1,
        reason: 'a pick still listed stays picked',
      );
    });

    test('marked, a suggested name no longer offered gives way to the tags '
        'delivered, never to a release', () {
      // Searched again for just what the track reads.
      expect(shown(download(track: named), suggested, unofficial: true), (
        answer: delivered,
        unofficial: true,
      ));
    });
  });

  group('resolveReviewPick on a decided entry', () {
    test('names the release an approval applied, whatever was picked', () {
      for (final status in ['applied', 'auto-applied']) {
        expect(
          shown(
            reviewDetail(status: status, appliedMbid: 'mb-2'),
            delivered,
            unofficial: true,
          ),
          (answer: mb2, unofficial: false),
          reason: status,
        );
      }
    });

    test('names no release an approval does not name', () {
      expect(shown(reviewDetail(status: 'applied'), null), nothing);
    });

    for (final (status, marked) in [('as-is', false), ('unofficial', true)]) {
      test('$status names the row it took', () {
        expect(shown(download(status: status, filedName: named), null), (
          answer: suggested,
          unofficial: marked,
        ));
        expect(shown(download(status: status), null), (
          answer: delivered,
          unofficial: marked,
        ), reason: 'filed under no name');
        expect(
          shown(download(status: status, filedName: named, track: named), null),
          (answer: delivered, unofficial: marked),
          reason: 'filed under the name the track read, which has no row',
        );
      });
    }

    test('names nothing skipped, discarded or reverted', () {
      for (final status in ['skipped', 'discarded', 'reverted']) {
        expect(
          shown(
            reviewDetail(status: status, appliedMbid: 'mb-1', filedName: named),
            mb1,
          ),
          nothing,
          reason: status,
        );
      }
    });
  });

  test('the unofficial switch is drawn while there is something to mark, and '
      'where the decision marked it', () {
    expect(reviewUnofficialShown(reviewDetail()), isTrue);
    expect(reviewUnofficialShown(reviewDetail(tracks: copies)), isFalse);
    expect(reviewUnofficialShown(reviewDetail(status: 'unofficial')), isTrue);
    for (final status in ['applied', 'as-is', 'skipped', 'reverted']) {
      expect(
        reviewUnofficialShown(reviewDetail(status: status)),
        isFalse,
        reason: status,
      );
    }
  });

  group('reviewDecisionFor', () {
    for (final (answer, unofficial, action, mbid, flag) in [
      (mb2, false, 'approve', 'mb-2', null),
      (suggested, false, 'as-is', null, true),
      (suggested, true, 'unofficial', null, true),
      (delivered, false, 'as-is', null, null),
      (delivered, true, 'unofficial', null, false),
    ]) {
      test('$answer${unofficial ? ', marked' : ''}', () {
        expect(reviewDecisionFor(answer, unofficial: unofficial), (
          action: action,
          candidateMbid: mbid,
          useSuggested: flag,
        ));
      });
    }
  });
}
