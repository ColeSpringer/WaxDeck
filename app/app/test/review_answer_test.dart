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
  const unofficial = ReviewUnofficialAnswer();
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
      expect(unofficial, const ReviewUnofficialAnswer());
      expect(suggested, isNot(unofficial));
    });
  });

  group('reviewAnswersOf', () {
    test('music: the candidates in rank order, then an unofficial release', () {
      expect(reviewAnswersOf(reviewDetail(), MediaType.music), [
        mb1,
        mb2,
        unofficial,
      ]);
    });

    test('music with a suggestion: the suggested name before the last', () {
      expect(
        reviewAnswersOf(reviewDetail(suggested: suggestion), MediaType.music),
        [mb1, mb2, suggested, unofficial],
      );
    });

    test('no candidates: the suggested name and an unofficial release', () {
      expect(
        reviewAnswersOf(
          reviewDetail(suggested: suggestion, candidates: const []),
          MediaType.music,
        ),
        [suggested, unofficial],
      );
    });

    test('an audiobook: an unofficial release alone', () {
      expect(
        reviewAnswersOf(
          reviewDetail(suggested: suggestion),
          MediaType.audiobook,
        ),
        [unofficial],
      );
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
      final detail = reviewDetail(suggested: suggestion);
      for (final answer in [mb1, mb2, suggested, unofficial]) {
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
      final detail = reviewDetail(suggested: suggestion);
      expect(reviewAnswerPickable(detail, mb1, MediaType.audiobook), isFalse);
      expect(
        reviewAnswerPickable(detail, suggested, MediaType.audiobook),
        isFalse,
      );
      expect(
        reviewAnswerPickable(detail, unofficial, MediaType.audiobook),
        isTrue,
      );
    });

    test('no release while identifying, the other rows still', () {
      final detail = reviewDetail(suggested: suggestion, identifying: true);
      expect(reviewAnswerPickable(detail, mb1, MediaType.music), isFalse);
      expect(reviewAnswerPickable(detail, suggested, MediaType.music), isTrue);
      expect(reviewAnswerPickable(detail, unofficial, MediaType.music), isTrue);
    });

    test('nothing where every file is a copy, or once decided', () {
      for (final detail in [
        reviewDetail(tracks: copies),
        reviewDetail(status: 'skipped'),
      ]) {
        for (final answer in [mb1, unofficial]) {
          expect(
            reviewAnswerPickable(detail, answer, MediaType.music),
            isFalse,
            reason: '${detail.status} $answer',
          );
        }
      }
    });
  });

  group('resolveReviewAnswer on a pending entry', () {
    test('defaults to the best candidate', () {
      expect(resolveReviewAnswer(reviewDetail(), null, MediaType.music), mb1);
    });

    test('takes what was picked', () {
      final detail = reviewDetail(suggested: suggestion);
      for (final answer in [mb2, suggested, unofficial]) {
        expect(resolveReviewAnswer(detail, answer, MediaType.music), answer);
      }
    });

    test('picks nothing with no candidates, until a row is picked', () {
      final detail = reviewDetail(candidates: const []);
      expect(resolveReviewAnswer(detail, null, MediaType.music), isNull);
      expect(
        resolveReviewAnswer(detail, unofficial, MediaType.music),
        unofficial,
      );
    });

    test('picks nothing for an audiobook, until an unofficial release is', () {
      final detail = reviewDetail(suggested: suggestion);
      expect(resolveReviewAnswer(detail, null, MediaType.audiobook), isNull);
      expect(resolveReviewAnswer(detail, mb2, MediaType.audiobook), isNull);
      expect(
        resolveReviewAnswer(detail, suggested, MediaType.audiobook),
        isNull,
      );
      expect(
        resolveReviewAnswer(detail, unofficial, MediaType.audiobook),
        unofficial,
      );
    });

    test('picks no release while identifying, and keeps the other rows', () {
      final detail = reviewDetail(suggested: suggestion, identifying: true);
      expect(resolveReviewAnswer(detail, null, MediaType.music), isNull);
      expect(resolveReviewAnswer(detail, mb2, MediaType.music), isNull);
      expect(
        resolveReviewAnswer(detail, suggested, MediaType.music),
        suggested,
      );
      expect(
        resolveReviewAnswer(detail, unofficial, MediaType.music),
        unofficial,
      );
    });

    test('picks nothing where every file is a copy', () {
      final detail = reviewDetail(tracks: copies);
      expect(resolveReviewAnswer(detail, null, MediaType.music), isNull);
      expect(resolveReviewAnswer(detail, unofficial, MediaType.music), isNull);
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
      expect(
        resolveReviewAnswer(searched, mb2, MediaType.music),
        const ReviewCatalogAnswer('mb-3'),
      );
      expect(
        resolveReviewAnswer(searched, mb1, MediaType.music),
        mb1,
        reason: 'a pick still listed stays picked',
      );
    });
  });

  group('resolveReviewAnswer on a decided entry', () {
    test('names the release an approval applied, whatever was picked', () {
      for (final status in ['applied', 'auto-applied']) {
        expect(
          resolveReviewAnswer(
            reviewDetail(status: status, appliedMbid: 'mb-2'),
            unofficial,
            MediaType.music,
          ),
          mb2,
          reason: status,
        );
      }
    });

    test('names no release an approval does not name', () {
      expect(
        resolveReviewAnswer(
          reviewDetail(status: 'applied'),
          null,
          MediaType.music,
        ),
        isNull,
      );
    });

    test('names the suggested name a kept entry was filed under', () {
      expect(
        resolveReviewAnswer(
          reviewDetail(
            status: 'as-is',
            suggested: suggestion,
            filedName: named,
          ),
          null,
          MediaType.music,
        ),
        suggested,
      );
      expect(
        resolveReviewAnswer(
          reviewDetail(status: 'as-is', suggested: suggestion),
          null,
          MediaType.music,
        ),
        isNull,
        reason: 'kept with its own tags, no row was taken',
      );
    });

    test('names an unofficial release', () {
      expect(
        resolveReviewAnswer(
          reviewDetail(status: 'unofficial', filedName: named),
          null,
          MediaType.music,
        ),
        unofficial,
      );
    });

    test('names nothing skipped, discarded or reverted', () {
      for (final status in ['skipped', 'discarded', 'reverted']) {
        expect(
          resolveReviewAnswer(
            reviewDetail(status: status, appliedMbid: 'mb-1', filedName: named),
            mb1,
            MediaType.music,
          ),
          isNull,
          reason: status,
        );
      }
    });
  });

  group('reviewDecisionFor', () {
    test('a release approves it by its id', () {
      expect(reviewDecisionFor(mb2), (
        action: 'approve',
        candidateMbid: 'mb-2',
        useSuggested: null,
      ));
    });

    test('the suggested name keeps the entry, filed under it', () {
      expect(reviewDecisionFor(suggested), (
        action: 'as-is',
        candidateMbid: null,
        useSuggested: true,
      ));
    });

    test('an unofficial release sends no flag', () {
      expect(reviewDecisionFor(unofficial), (
        action: 'unofficial',
        candidateMbid: null,
        useSuggested: null,
      ));
    });
  });
}
