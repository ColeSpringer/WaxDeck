import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck/src/review/review_controller.dart';
import 'package:waxdeck/src/review/review_entry_screen.dart';
import 'package:waxdeck/src/review/review_screen.dart';
import 'package:waxdeck/src/shell/routes.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';

/// The review entry the entry-screen tests draw, `rv-1`: an upload of two
/// files, the first paired by the best of two candidates and the second
/// extra to it. [landed] gives the first file an item; the rest set what
/// their names say, and [candidates] and [tracks] replace the defaults.
ReviewEntryDetail reviewDetail({
  String status = 'pending',
  String origin = 'upload',
  MediaType mediaType = MediaType.music,
  String? libraryPid,
  bool landed = false,
  bool? mediumFixed,
  bool identifying = false,
  String? identifyState,
  String? identifyFailure,
  bool revertible = false,
  String? appliedMbid,
  String? artUrl,
  ReviewOverride? suggested,
  ReviewName? suggestedName,
  ReviewName? filedName,
  ReviewOverride? identifyOverride,
  List<ReviewCandidate>? candidates,
  List<ReviewTrack>? tracks,
  List<String> warnings = const [],
  CoverOwed? coverOwed,
  String? applyFailed,
  CandidateSummary? best,
  ReviewSearch? lastSearch,
  bool returned = false,
}) => ReviewEntryDetail(
  id: 'rv-1',
  kind: _stages(origin) ? 'import' : 'match',
  status: status,
  mediaType: mediaType,
  origin: origin,
  libraryPid: libraryPid,
  mediumFixed: mediumFixed ?? landed,
  identifying: identifying,
  identifyState: identifyState,
  identifyFailure: identifyFailure,
  revertible: revertible,
  appliedMbid: appliedMbid,
  artUrl: artUrl,
  title: 'Neon Meridian',
  artist: 'The Cardinal Waves',
  trackCount: tracks?.length ?? 2,
  suggested: suggested,
  suggestedName: suggestedName,
  filedName: filedName,
  identifyOverride: identifyOverride,
  createdAt: DateTime.utc(2026, 7, 1),
  warnings: warnings,
  coverOwed: coverOwed,
  applyFailed: applyFailed,
  best: best,
  lastSearch: lastSearch,
  returned: returned,
  candidates: candidates ?? reviewDetailCandidates,
  tracks:
      tracks ??
      [
        ReviewTrack(
          pid: landed ? 'tr-1' : null,
          path: '/music/a.flac',
          title: 'opening tide (untagged)',
          trackNo: 1,
          durationMs: 200000,
        ),
        const ReviewTrack(
          path: '/music/b.flac',
          title: 'bonus jam',
          durationMs: 100000,
        ),
      ],
);

/// Whether an entry from [origin] brought its files in, as the server tells
/// an import from an entry over files the library held.
bool _stages(String origin) => origin == 'upload' || origin == 'acquisition';

/// [reviewDetail]'s candidates: `mb-1`, the best, pairs the first file,
/// leaves the second extra and misses one track; `mb-2` pairs nothing.
const reviewDetailCandidates = <ReviewCandidate>[
  ReviewCandidate(
    mbid: 'mb-1',
    title: 'Neon Meridian',
    artist: 'The Cardinal Waves',
    year: 2011,
    label: 'Cardinal',
    country: 'GB',
    similarityPct: 94,
    components: [
      CandidateComponent(name: 'artist', distance: 0.02, weight: 3),
      CandidateComponent(name: 'tracks', distance: 0.1, weight: 2),
    ],
    pairings: [
      CandidatePairing(
        trackIndex: 0,
        position: 1,
        title: 'Opening Tide',
        artist: 'The Cardinal Waves',
        distance: 0.05,
      ),
    ],
    missingTitles: ['Closing Tide'],
    extraTrackIndexes: [1],
  ),
  ReviewCandidate(
    mbid: 'mb-2',
    title: 'Neon Meridian (Deluxe)',
    artist: 'The Cardinal Waves',
    year: 2012,
    similarityPct: 71,
  ),
];

/// [candidate] as `best` names it.
CandidateSummary reviewBest(ReviewCandidate candidate) => CandidateSummary(
  mbid: candidate.mbid,
  title: candidate.title,
  artist: candidate.artist,
  year: candidate.year,
  similarityPct: candidate.similarityPct,
  inLibrary: candidate.inLibrary,
);

/// A fake server holding [detail] as its one entry, listed with the
/// detail's kind, status, origin, filed name and whether it can be reverted.
FakeRepository reviewRepoWith(ReviewEntryDetail detail) {
  final repo = FakeRepository();
  repo.reviewEntries = [
    testReviewEntry(
      detail.id,
      kind: detail.kind,
      status: detail.status,
      origin: detail.origin,
      revertible: detail.revertible,
      filedName: detail.filedName,
    ),
  ];
  repo.reviewEntryDetails[detail.id] = detail;
  return repo;
}

/// The scroll the open entry is read in.
Finder reviewEntryScroll() => find
    .descendant(
      of: find.byType(ReviewEntryView),
      matching: find.byType(Scrollable),
    )
    .first;

/// Decides at once, then holds the answer until [release] completes; the
/// entry reads decided from then on.
class HeldReviewDecisions extends FakeRepository {
  final release = Completer<void>();

  @override
  Future<ReviewDecideResult> decideReviewEntry(
    String entryId, {
    required String action,
    String? candidateMbid,
    String? mediaType,
    bool? useSuggested,
  }) async {
    final decided = await super.decideReviewEntry(
      entryId,
      action: action,
      candidateMbid: candidateMbid,
      mediaType: mediaType,
      useSuggested: useSuggested,
    );
    await release.future;
    reviewEntryDetails.remove(entryId);
    return decided;
  }
}

/// The entry `rv-1` as a page of its own, settled. Tall enough for the
/// diff to be laid out below the candidate list without the decision bar
/// overrunning it. At the entry's own location, since a decision leaves
/// the page for the queue. Returns the container it runs over, for a test
/// that picks through a provider.
Future<ProviderContainer> pumpReviewEntry(
  WidgetTester tester,
  FakeRepository repo, {
  Locale locale = const Locale('en'),
  Size size = const Size(700, 1600),
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return pumpApp(
    tester,
    const ReviewEntryScreen(entryId: 'rv-1'),
    container: appContainer(repo: repo),
    at: WaxRoute.reviewEntry('rv-1'),
    locale: locale,
  );
}

/// The location the router shows.
String reviewLocation(WidgetTester tester) =>
    GoRouter.of(tester.element(find.byType(Navigator).first))
        .routerDelegate
        .currentConfiguration
        .uri
        .path;

/// The review surface open on `rv-1`, settled, at the view's size.
Future<ProviderContainer> pumpReviewSurface(
  WidgetTester tester,
  FakeRepository repo,
) => pumpApp(
  tester,
  const ReviewSurface(openEntryId: 'rv-1'),
  container: appContainer(repo: repo),
);

/// A blank page, for a test that navigates to the review locations itself.
Future<void> mountReviewBlank(WidgetTester tester, FakeRepository repo) =>
    mountApp(tester, const Scaffold(), container: appContainer(repo: repo));

/// The pane on `rv-1` at one exact width, which is what the review
/// screen's two-pane threshold hands it.
Future<ProviderContainer> pumpReviewPaneAtWidth(
  WidgetTester tester,
  FakeRepository repo,
  double width,
) async {
  tester.view.physicalSize = Size(width + 200, 2000);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  return pumpApp(
    tester,
    // Over a Scaffold, which is what the review screen mounts it in:
    // the rows carry ink and ink needs a Material above it.
    Scaffold(
      body: Align(
        alignment: Alignment.topLeft,
        child: SizedBox(
          width: width,
          child: const ReviewEntryView(entryId: 'rv-1'),
        ),
      ),
    ),
    container: appContainer(repo: repo),
    routed: false,
  );
}

/// Picks [answer] on `rv-1` through the provider the answer rows pick
/// through, then settles: for a test about what a pick does rather than
/// how a row takes it.
Future<void> pickReviewAnswer(WidgetTester tester, ReviewAnswer answer) async {
  ProviderScope.containerOf(tester.element(find.byType(ReviewEntryView)))
      .read(reviewAnswerProvider('rv-1').notifier)
      .pick(answer);
  await tester.pumpAndSettle();
}

/// Decides `rv-1` with the tags its files were delivered with: that row
/// picked, then Approve pressed, which the caller pumps.
Future<void> approveDelivered(WidgetTester tester) async {
  await pickReviewAnswer(tester, const ReviewDeliveredAnswer());
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
}

/// Discards the entry shown and confirms it, then settles.
Future<void> discardReviewEntry(WidgetTester tester) async {
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewDiscard));
  await tester.pumpAndSettle();
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmAccept));
  await tester.pumpAndSettle();
}

/// Whether `rv-1`'s unofficial switch is on; null where none is drawn.
bool? reviewUnofficialOn(WidgetTester tester) {
  final found = find.byWidgetPredicate(
    (w) =>
        w is WaxSwitch && w.semanticsId == SemanticsIds.reviewUnofficialSwitch,
  );
  return found.evaluate().isEmpty
      ? null
      : tester.widget<WaxSwitch>(found).value;
}

/// Flips the unofficial switch as a tap does, then settles.
Future<void> tapUnofficial(WidgetTester tester) async {
  final target = find.bySemanticsIdentifier(
    SemanticsIds.reviewUnofficialSwitch,
  );
  await tester.ensureVisible(target);
  await tester.pumpAndSettle();
  await tester.tap(target);
  await tester.pumpAndSettle();
}
