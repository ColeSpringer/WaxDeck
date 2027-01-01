import 'dart:async';

import 'package:flutter/services.dart';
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
import 'review_entry_harness.dart';
import 'wax_finders.dart';

/// Fails the targets read with something other than a refusal, which
/// the provider holds as an error.
class _BrokenTargets extends FakeRepository {
  @override
  Future<List<UploadTarget>> listUploadTargets() async =>
      throw StateError('the targets read broke');
}

WaxButton _button(WidgetTester tester, String id) =>
    tester.widget<WaxButton>(waxControl<WaxButton>(id));

void main() {
  group('an entry that cannot be shown', () {
    test('one that is gone settles at once', () async {
      final container = appContainer();
      final entry = reviewEntryProvider('rv-gone');
      final sub = container.listen(entry, (_, _) {});
      addTearDown(sub.close);

      await expectLater(
        container.read(entry.future).timeout(const Duration(seconds: 2)),
        throwsA(isA<WaxDeckApiException>()),
      );
    });

    testWidgets('one that does not exist says so at once, with no retry', (
      tester,
    ) async {
      // A decided entry can be gone by the time a link to it is opened,
      // and it answers 404 on every ask after that.
      await mountApp(
        tester,
        const ReviewEntryScreen(entryId: 'rv-gone'),
        routed: false,
      );
      await tester.pump();
      await tester.pump();

      expect(find.text('Could not load the entry'), findsOneWidget);
      expect(find.text('That is not here any more.'), findsOneWidget);
      expect(find.text('Try again'), findsNothing);
      expect(find.byType(SkeletonShapes), findsNothing);
    });

    testWidgets('a transport failure offers Try again', (tester) async {
      final repo = reviewRepoWith(reviewDetail())
        ..reviewError = const WaxDeckApiException(
          code: 'transport',
          message: 'connection refused',
        );
      await mountApp(
        tester,
        const ReviewEntryScreen(entryId: 'rv-1'),
        container: appContainer(repo: repo),
        routed: false,
      );
      await tester.pump();
      await tester.pump();

      expect(find.text('Could not load the entry'), findsOneWidget);
      expect(find.text('Try again'), findsOneWidget);
      // Riverpod keeps asking on its own; the scope going away ends it.
      await tester.pumpWidget(const SizedBox());
    });
  });

  testWidgets("the decision bar's surface reaches the window's edges at the "
      'foot of the page, its controls and the entry above it clear of the '
      'insets', (tester) async {
    const insets = FakeViewPadding(left: 40, right: 30, bottom: 20);
    tester.view
      ..physicalSize = const Size(1000, 900)
      ..devicePixelRatio = 1
      ..padding = insets
      ..viewPadding = insets;
    addTearDown(tester.view.reset);
    await mountApp(
      tester,
      const ReviewEntryScreen(entryId: 'rv-1'),
      container: appContainer(repo: reviewRepoWith(reviewDetail())),
      routed: false,
    );
    await tester.pumpAndSettle();

    final bar = tester.getRect(find.byType(WaxFootBar));
    expect((bar.left, bar.right, bar.bottom), (0.0, 1000.0, 900.0));
    final first = tester.getRect(
      find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
    );
    expect(first.left, 40 + 12.0, reason: 'its controls, the start');
    expect(
      tester
          .getRect(
            find.descendant(
              of: find.byType(WaxFootBar),
              matching: find.byType(Wrap),
            ),
          )
          .bottom,
      900 - 20 - 12.0,
      reason: 'its controls, the foot',
    );
    final entry = tester.getRect(reviewEntryScroll());
    expect((entry.left, entry.right, entry.bottom), (40.0, 970.0, bar.top));
  });

  group('the pane', () {
    testWidgets('wraps the line saying it is still identifying rather than '
        'running past its narrowest width', (tester) async {
      tester.view.physicalSize = const Size(ReviewEntryView.minWidth, 1200);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final detail = reviewDetail();
      await mountApp(
        tester,
        Scaffold(body: ReviewEntryView(entryId: detail.id)),
        container: appContainer(
          repo: reviewRepoWith(
            ReviewEntryDetail(
              id: detail.id,
              kind: detail.kind,
              status: detail.status,
              mediaType: detail.mediaType,
              origin: detail.origin,
              title: detail.title,
              artist: detail.artist,
              trackCount: detail.trackCount,
              createdAt: detail.createdAt,
              identifying: true,
            ),
          ),
        ),
        routed: false,
      );
      // Frames rather than settling: its spinner never stops.
      for (var i = 0; i < 5; i++) {
        await tester.pump(const Duration(milliseconds: 50));
      }

      expect(find.text('Searching MusicBrainz...'), findsOneWidget);
      expect(tester.takeException(), isNull);
    });
  });

  testWidgets('renders candidates and the track diff', (tester) async {
    final repo = reviewRepoWith(reviewDetail(landed: true));
    await pumpReviewEntry(tester, repo);

    expect(
      find.bySemanticsIdentifier(SemanticsIds.candidate('mb-1')),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.candidate('mb-2')),
      findsOneWidget,
    );
    expect(find.text('94%'), findsOneWidget);
    expect(find.byType(WaxPickRow<ReviewAnswer>), findsNWidgets(3));
    expect(find.byType(WaxProgressBar), findsWidgets);
    expect(find.text('2011, Cardinal, GB'), findsOneWidget);

    final firstRow = find.bySemanticsIdentifier(SemanticsIds.diffRow(0));
    expect(
      find.descendant(
        of: firstRow,
        matching: find.text('1. opening tide (untagged)'),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: firstRow,
        matching: find.text('1. Opening Tide (The Cardinal Waves)'),
      ),
      findsOneWidget,
    );
    final extraRow = find.bySemanticsIdentifier(SemanticsIds.diffRow(1));
    expect(
      find.descendant(
        of: extraRow,
        matching: find.text('Extra file, no counterpart'),
      ),
      findsOneWidget,
    );
    // A band between the two groups, once and only where there is a
    // second group: the missing rows sat in the same bordered box with
    // nothing between them and the last file that is actually here.
    final band = find.bySemanticsIdentifier(SemanticsIds.diffMissingBand);
    expect(band, findsOneWidget);
    expect(
      find.descendant(of: band, matching: find.text('Not in these files (1)')),
      findsOneWidget,
    );
    final missingRow = find.bySemanticsIdentifier(SemanticsIds.diffMissing(0));
    expect(
      find.descendant(of: missingRow, matching: find.text('Closing Tide')),
      findsOneWidget,
    );
    expect(
      tester.getTopLeft(band).dy,
      greaterThan(tester.getTopLeft(extraRow).dy),
    );
    expect(
      tester.getTopLeft(missingRow).dy,
      greaterThan(tester.getTopLeft(band).dy),
    );
    // Cataloged tracks get the metadata menu; loose files do not.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.trackMenu('tr-1')),
      findsOneWidget,
    );
  });

  testWidgets('a one-file unit is not told eleven files are missing', (
    tester,
  ) async {
    // The rest of the release is context for a single rip, not absence:
    // the rows already say "On the release" in a neutral colour, and a
    // band over them reading "Not in these files" turns a perfect
    // match into a wall of defects.
    final full = reviewDetail();
    final repo = reviewRepoWith(
      ReviewEntryDetail(
        id: full.id,
        kind: full.kind,
        status: full.status,
        mediaType: full.mediaType,
        origin: full.origin,
        title: full.title,
        artist: full.artist,
        trackCount: 1,
        createdAt: full.createdAt,
        candidates: full.candidates,
        tracks: full.tracks.take(1).toList(),
      ),
    );
    await pumpReviewEntry(tester, repo);

    final band = find.bySemanticsIdentifier(SemanticsIds.diffMissingBand);
    expect(band, findsOneWidget);
    expect(
      find.descendant(of: band, matching: find.text('Also on the release (1)')),
      findsOneWidget,
    );
    expect(find.text('Not in these files (1)'), findsNothing);
  });

  testWidgets('nothing missing draws no band', (tester) async {
    // The second candidate proposes nothing this unit does not already
    // have, so there is no second group and nothing to separate.
    final repo = reviewRepoWith(reviewDetail());
    await pumpReviewEntry(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.candidate('mb-2')),
    );
    await tester.pumpAndSettle();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.diffMissingBand),
      findsNothing,
    );
  });

  testWidgets('approve sends the selected candidate', (tester) async {
    final repo = reviewRepoWith(reviewDetail());
    await pumpReviewEntry(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.candidate('mb-2')),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
    await tester.pumpAndSettle();

    expect(repo.decideReviewCalls, hasLength(1));
    expect(repo.decideReviewCalls.single.action, 'approve');
    expect(repo.decideReviewCalls.single.candidateMbid, 'mb-2');
  });

  group('the answer picked and the decision bar', () {
    const suggestion = ReviewOverride(artist: 'Mono Tides', title: 'Long Dive');
    const named = ReviewName(artist: 'Mono Tides', title: 'Long Dive');
    Finder approve() => find.bySemanticsIdentifier(SemanticsIds.reviewApprove);

    /// An acquisition offering the suggested name, with [pick] picked
    /// through the provider the rows pick through.
    Future<FakeRepository> pumped(
      WidgetTester tester, {
      ReviewOverride? suggested = suggestion,
      MediaType mediaType = MediaType.music,
      List<ReviewCandidate>? candidates,
      List<ReviewTrack>? tracks,
      ReviewAnswer? pick,
    }) async {
      final repo = reviewRepoWith(
        reviewDetail(
          origin: 'acquisition',
          mediaType: mediaType,
          suggested: suggested,
          suggestedName: suggested == null ? null : named,
          candidates: candidates,
          tracks: tracks,
        ),
      );
      await pumpReviewEntry(tester, repo);
      if (pick != null) await pickReviewAnswer(tester, pick);
      return repo;
    }

    Future<void> medium(WidgetTester tester, MediaType type) async {
      await tester.tap(
        find.bySemanticsIdentifier(
          SemanticsIds.reviewMediumOption(type.wireName),
        ),
      );
      await tester.pumpAndSettle();
    }

    testWidgets('Approve takes the best candidate until another is picked', (
      tester,
    ) async {
      final repo = await pumped(tester);
      await tester.tap(approve());
      await tester.pumpAndSettle();

      final call = repo.decideReviewCalls.single;
      expect(call.action, 'approve');
      expect(call.candidateMbid, 'mb-1');
      expect(call.useSuggested, isNull);
    });

    testWidgets('the suggested name then Approve files the track under it', (
      tester,
    ) async {
      final repo = await pumped(tester, pick: const ReviewSuggestedAnswer());
      await tester.tap(approve());
      await tester.pumpAndSettle();

      final call = repo.decideReviewCalls.single;
      expect(call.action, 'as-is');
      expect(call.useSuggested, isTrue);
      expect(call.candidateMbid, isNull);
      expect(call.mediaType, 'music');
    });

    for (final (pick, flag) in const [
      (ReviewSuggestedAnswer(), true),
      (ReviewDeliveredAnswer(), false),
    ]) {
      testWidgets('the switch on, then Approve, marks $pick', (tester) async {
        final repo = await pumped(tester, pick: pick);
        await tapUnofficial(tester);
        await tester.tap(approve());
        await tester.pumpAndSettle();

        final call = repo.decideReviewCalls.single;
        expect(call.action, 'unofficial');
        expect(call.useSuggested, flag);
        expect(call.candidateMbid, isNull);
      });
    }

    testWidgets('the tags delivered then Approve sends no flag', (
      tester,
    ) async {
      final repo = await pumped(tester);
      await approveDelivered(tester);
      await tester.pumpAndSettle();

      final call = repo.decideReviewCalls.single;
      expect(call.action, 'as-is');
      expect(call.useSuggested, isNull);
      expect(call.candidateMbid, isNull);
    });

    for (final (returned, canDelete, offered) in [
      (true, false, false),
      (true, true, true),
      (false, false, true),
    ]) {
      testWidgets('Discard is ${offered ? '' : 'not '}offered on files '
          '${returned ? 'an undo took out of the library' : 'never in it'} to '
          'an account that may ${canDelete ? '' : 'not '}delete', (
        tester,
      ) async {
        final repo = FakeRepository(
          sessionState: testUploaderSession(canDelete: canDelete),
        );
        repo.reviewEntryDetails['rv-1'] = reviewDetail(returned: returned);
        await pumpReviewEntry(tester, repo);

        expect(find.bySemanticsIdentifier(SemanticsIds.reviewSkip), findsOne);
        expect(
          find.bySemanticsIdentifier(SemanticsIds.reviewDiscard),
          offered ? findsOne : findsNothing,
        );
      });
    }

    for (final (id, action) in [
      (SemanticsIds.reviewSkip, 'skip'),
      (SemanticsIds.reviewDiscard, 'discard'),
    ]) {
      testWidgets('$action never carries the suggested name', (tester) async {
        final repo = await pumped(tester, pick: const ReviewSuggestedAnswer());
        await tester.tap(find.bySemanticsIdentifier(id));
        await tester.pumpAndSettle();
        if (action == 'discard') {
          await tester.tap(
            find.bySemanticsIdentifier(SemanticsIds.confirmAccept),
          );
          await tester.pumpAndSettle();
        }

        expect(repo.decideReviewCalls.single.action, action);
        expect(repo.decideReviewCalls.single.useSuggested, isNull);
      });
    }

    testWidgets('a retry reads the answer again', (tester) async {
      final repo = await pumped(tester, pick: const ReviewSuggestedAnswer());
      repo.reviewError = const WaxDeckApiException(
        code: 'catalog-busy',
        message: 'a conflicting catalog job is already running',
        statusCode: 409,
      );
      await tester.tap(approve());
      await tester.pumpAndSettle();
      await pickReviewAnswer(tester, const ReviewDeliveredAnswer());
      await tapUnofficial(tester);

      repo.reviewError = null;
      await pressRaisedAction(tester);
      expect(
        [for (final c in repo.decideReviewCalls) (c.action, c.useSuggested)],
        [('as-is', true), ('unofficial', false)],
      );
    });

    testWidgets('the bar reads Approve, Skip, Discard', (tester) async {
      await pumped(tester);

      final order = [
        for (final b in tester.widgetList<WaxButton>(
          find.descendant(
            of: find.byType(WaxFootBar),
            matching: find.byType(WaxButton),
          ),
        ))
          b.semanticsId,
      ];
      expect(order, [
        SemanticsIds.reviewApprove,
        SemanticsIds.reviewSkip,
        SemanticsIds.reviewDiscard,
      ]);
      expect(
        find.descendant(
          of: find.byType(WaxFootBar),
          matching: find.byType(WaxSwitch),
        ),
        findsNothing,
      );
    });

    testWidgets('with no candidates Approve waits for a pick', (tester) async {
      final repo = await pumped(tester, candidates: const []);
      expect(_button(tester, SemanticsIds.reviewApprove).onPressed, isNull);

      await pickReviewAnswer(tester, const ReviewDeliveredAnswer());
      expect(_button(tester, SemanticsIds.reviewApprove).onPressed, isNotNull);
      await tester.tap(approve());
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.action, 'as-is');
    });

    testWidgets('an audiobook is approved as delivered in one press', (
      tester,
    ) async {
      final repo = await pumped(tester);
      await medium(tester, MediaType.audiobook);
      await tester.tap(approve());
      await tester.pumpAndSettle();

      final call = repo.decideReviewCalls.single;
      expect(call.action, 'as-is');
      expect(call.mediaType, 'audiobook');
      expect(call.useSuggested, isNull);
    });

    testWidgets('the mark on a suggested pick outlives a switch to audiobook '
        'and back', (tester) async {
      final repo = await pumped(tester, pick: const ReviewSuggestedAnswer());
      await tapUnofficial(tester);
      await medium(tester, MediaType.audiobook);
      expect(reviewUnofficialOn(tester), isTrue);

      await medium(tester, MediaType.music);
      await tester.tap(approve());
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.action, 'unofficial');
      expect(repo.decideReviewCalls.single.useSuggested, isTrue);
    });

    testWidgets('the mark on and off as an audiobook leaves the best release '
        'picked for music', (tester) async {
      final repo = await pumped(tester);
      await medium(tester, MediaType.audiobook);
      await tapUnofficial(tester);
      await tapUnofficial(tester);
      await medium(tester, MediaType.music);
      await tester.tap(approve());
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.action, 'approve');
      expect(repo.decideReviewCalls.single.candidateMbid, 'mb-1');
    });

    testWidgets('a suggested pick waits out an audiobook and comes back with '
        'music', (tester) async {
      final repo = await pumped(tester, pick: const ReviewSuggestedAnswer());
      await medium(tester, MediaType.audiobook);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewAnswerSuggested),
        findsNothing,
      );

      await medium(tester, MediaType.music);
      await tester.tap(approve());
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.action, 'as-is');
      expect(repo.decideReviewCalls.single.useSuggested, isTrue);
    });

    testWidgets('an entry that is an audiobook approves no release', (
      tester,
    ) async {
      final repo = await pumped(
        tester,
        mediaType: MediaType.audiobook,
        pick: const ReviewCatalogAnswer('mb-1'),
      );
      // A catalogue release is music: its row is not drawn either.
      expect(
        find.bySemanticsIdentifier(SemanticsIds.candidate('mb-1')),
        findsNothing,
      );
      await tester.tap(approve());
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.action, 'as-is');
    });

    testWidgets('every file a copy approves nothing, whatever is picked', (
      tester,
    ) async {
      await pumped(
        tester,
        pick: const ReviewDeliveredAnswer(),
        tracks: const [
          ReviewTrack(
            path: 'a.flac',
            title: 'opening tide',
            durationMs: 200000,
            duplicate: DuplicateWarning(kind: 'content'),
          ),
        ],
      );
      expect(_button(tester, SemanticsIds.reviewApprove).onPressed, isNull);
      expect(find.text('Add as another copy'), findsOneWidget);
    });

    testWidgets('the medium switch sits under the header, above the answers', (
      tester,
    ) async {
      await pumped(tester);
      final switcher = find.bySemanticsIdentifier(SemanticsIds.reviewMedium);
      expect(
        find.descendant(of: find.byType(WaxFootBar), matching: switcher),
        findsNothing,
      );
      expect(
        tester.getRect(switcher).top,
        greaterThan(tester.getRect(find.text('The Cardinal Waves').first).top),
      );
      expect(
        tester.getRect(switcher).bottom,
        lessThan(
          tester
              .getRect(
                find.bySemanticsIdentifier(SemanticsIds.candidate('mb-1')),
              )
              .top,
        ),
      );
    });

    testWidgets('the medium switch is not drawn once decided', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(reviewDetail(status: 'as-is')),
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewMedium),
        findsNothing,
      );
    });
  });

  group('Revert and Reopen follow what the server allows', () {
    Finder revert() => find.bySemanticsIdentifier(SemanticsIds.reviewRevert);
    Finder reopen() => find.bySemanticsIdentifier(SemanticsIds.reviewReopen);

    testWidgets('one a later decision stands over says which goes first', (
      tester,
    ) async {
      final repo = reviewRepoWith(
        reviewDetail(status: 'applied', revertible: true),
      );
      await pumpReviewEntry(tester, repo);

      repo.reviewError = const WaxDeckApiException(
        code: 'conflict',
        message: 'the server says so',
        statusCode: 409,
        params: {'reason': 'later-decision'},
      );
      await tester.tap(revert());
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, isEmpty);
      expect(
        shellMessageText(raisedMessage(tester)),
        contains(
          'A later decision changed some of the same tracks. '
          'Revert that one first, then try again.',
        ),
      );
      expect(revert(), findsOneWidget);
    });

    for (final status in ['applied', 'unofficial', 'as-is']) {
      testWidgets(
        'an entry decided $status that can be reverted offers Revert',
        (tester) async {
          final repo = reviewRepoWith(
            reviewDetail(
              status: status,
              revertible: true,
              filedName: status == 'as-is'
                  ? const ReviewName(artist: 'Mono Tides', title: 'Long Dive')
                  : null,
            ),
          );
          await pumpReviewEntry(tester, repo);
          expect(reopen(), findsNothing);

          await tester.tap(revert());
          await tester.pumpAndSettle();
          expect(repo.revertedReviewEntryIds, ['rv-1']);
        },
      );

      testWidgets('an entry decided $status the server does not let revert '
          'offers neither', (tester) async {
        await pumpReviewEntry(
          tester,
          reviewRepoWith(reviewDetail(status: status)),
        );
        expect(revert(), findsNothing);
        expect(reopen(), findsNothing);
      });
    }

    testWidgets('a skipped entry reopens and is drawn pending', (tester) async {
      final repo = FakeRepository()
        ..reviewEntries = [testReviewEntry('rv-1', origin: 'upload')];
      await pumpReviewPaneAtWidth(tester, repo, 700);

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewSkip));
      await tester.pumpAndSettle();
      expect(find.text('Decided: Skipped'), findsOneWidget);
      expect(revert(), findsNothing);

      await tester.tap(reopen());
      await tester.pumpAndSettle();
      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(find.text('Decided: Skipped'), findsNothing);
      expect(reopen(), findsNothing);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        findsOneWidget,
      );
    });

    testWidgets("a skip's Undo reopens it, and a decision keeping the tags "
        'delivered has one too', (tester) async {
      final repo = reviewRepoWith(reviewDetail());
      repo.reviewEntries = [
        ...repo.reviewEntries,
        testReviewEntry('rv-2', title: 'Second Album'),
      ];
      tester.view.physicalSize = const Size(700, 1200);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await mountReviewBlank(tester, repo);
      final router = GoRouter.of(tester.element(find.byType(Scaffold).first));
      router.go(WaxRoute.reviewEntry('rv-1'));
      await tester.pumpAndSettle();

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewSkip));
      await tester.pumpAndSettle();
      expect(reviewLocation(tester), WaxRoute.review);
      expect(raisedMessage(tester)!.actionLabel, 'Undo');
      await pressRaisedAction(tester);
      expect(repo.revertedReviewEntryIds, ['rv-1']);
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewRow('rv-1')),
        findsOneWidget,
        reason: 'reopened, it is pending in the queue again',
      );

      router.go(WaxRoute.reviewEntry('rv-1'));
      await tester.pumpAndSettle();
      await approveDelivered(tester);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.last.action, 'as-is');
      expect(raisedMessage(tester)!.actionLabel, 'Undo');
    });
  });

  group('the search for something else', () {
    testWidgets('opened on one entry is shut on the next a page goes to', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..reviewEntries = [
          testReviewEntry('rv-1'),
          testReviewEntry('rv-2', title: 'Second Album'),
        ];
      tester.view.physicalSize = const Size(700, 1600);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await mountReviewBlank(tester, repo);
      final router = GoRouter.of(tester.element(find.byType(Scaffold).first));
      final field = find.bySemanticsIdentifier(
        SemanticsIds.reviewIdentifyField('artist'),
      );
      router.go(WaxRoute.reviewEntry('rv-1'));
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewIdentifyToggle),
      );
      await tester.pumpAndSettle();
      expect(field, findsOneWidget);

      router.go(WaxRoute.reviewEntry('rv-2'));
      await tester.pumpAndSettle();
      expect(find.text('Second Album'), findsWidgets);
      expect(field, findsNothing);
    });

    testWidgets('a decision pressed while a search is out sends nothing', (
      tester,
    ) async {
      final repo = reviewRepoWith(
        reviewDetail(identifyOverride: const ReviewOverride(artist: 'Nas')),
      );
      final gate = repo.reidentifyGate = Completer<void>();
      await pumpReviewEntry(tester, repo);
      final submit = find.bySemanticsIdentifier(
        SemanticsIds.reviewIdentifySubmit,
      );
      await Scrollable.ensureVisible(tester.element(submit), alignment: 0.5);
      await tester.pumpAndSettle();

      await tester.tap(submit);
      await tester.pump();
      expect(_button(tester, SemanticsIds.reviewIdentifySubmit).busy, isTrue);
      expect(_button(tester, SemanticsIds.reviewApprove).onPressed, isNull);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.reviewSkip),
        warnIfMissed: false,
      );
      await tester.pump();
      expect(repo.decideReviewCalls, isEmpty);

      gate.complete();
      await tester.pumpAndSettle();
      expect(repo.reidentifyCalls.single.artist, 'Nas');
      expect(_button(tester, SemanticsIds.reviewIdentifySubmit).busy, isFalse);
      expect(_button(tester, SemanticsIds.reviewApprove).onPressed, isNotNull);
    });
  });

  group('reviewPercent', () {
    test('reads 100 only for an identical match', () {
      expect(reviewPercent(100), 100);
      expect(reviewPercent(99.6), 99);
      expect(reviewPercent(99.99), 99);
    });

    test('floors everything else, past float noise', () {
      expect(reviewPercent(94.9), 94);
      expect(reviewPercent(56.99999999999999), 57);
      expect(reviewPercent((1 - 0.34) * 100), 66);
      expect(reviewPercent(0), 0);
    });
  });

  group('reviewMediaOffered', () {
    const both = [MediaType.music, MediaType.audiobook];
    const music = UploadTarget(
      pid: 'lb-music',
      name: 'Music',
      mediaTypes: [MediaType.music],
      managed: true,
    );

    test('an entry naming no library offers both', () {
      expect(reviewMediaOffered(MediaType.music, null, null), both);
      expect(reviewMediaOffered(MediaType.music, '', const [music]), both);
    });

    test('a named library not read yet offers only the entry\'s own', () {
      expect(reviewMediaOffered(MediaType.music, 'lb-music', null), [
        MediaType.music,
      ]);
      expect(reviewMediaOffered(MediaType.audiobook, 'lb-music', null), [
        MediaType.audiobook,
      ]);
    });

    test('a named library offers the entry\'s own and what it takes', () {
      expect(reviewMediaOffered(MediaType.music, 'lb-music', const [music]), [
        MediaType.music,
      ]);
      expect(
        reviewMediaOffered(MediaType.audiobook, 'lb-music', const [music]),
        both,
      );
    });

    test('a named library the targets do not hold offers both', () {
      expect(
        reviewMediaOffered(MediaType.music, 'lb-gone', const [music]),
        both,
      );
      expect(reviewMediaOffered(MediaType.music, 'lb-music', const []), both);
    });
  });

  group('medium of a staged entry', () {
    Finder option(MediaType type) => find.bySemanticsIdentifier(
      SemanticsIds.reviewMediumOption(type.wireName),
    );

    for (final origin in ['upload', 'acquisition']) {
      testWidgets('a $origin entry is decided as the medium chosen', (
        tester,
      ) async {
        final repo = reviewRepoWith(reviewDetail(origin: origin));
        await pumpReviewEntry(tester, repo);

        expect(
          find.bySemanticsIdentifier(SemanticsIds.reviewMedium),
          findsOneWidget,
        );
        await tester.tap(option(MediaType.audiobook));
        await tester.pumpAndSettle();
        await approveDelivered(tester);
        await tester.pumpAndSettle();

        expect(repo.decideReviewCalls.single.action, 'as-is');
        expect(repo.decideReviewCalls.single.mediaType, 'audiobook');
      });
    }

    testWidgets('the release search follows the medium chosen', (tester) async {
      final search = find.bySemanticsIdentifier(
        SemanticsIds.reviewIdentifyGroup,
      );
      await pumpReviewEntry(tester, reviewRepoWith(reviewDetail()));
      expect(search, findsOneWidget);

      await tester.tap(option(MediaType.audiobook));
      await tester.pumpAndSettle();
      expect(search, findsNothing);

      await tester.tap(option(MediaType.music));
      await tester.pumpAndSettle();
      expect(search, findsOneWidget);
    });

    testWidgets('an audiobook entry offers the release search once switched '
        'to music', (tester) async {
      final search = find.bySemanticsIdentifier(
        SemanticsIds.reviewIdentifyGroup,
      );
      await pumpReviewEntry(
        tester,
        reviewRepoWith(reviewDetail(mediaType: MediaType.audiobook)),
      );
      expect(search, findsNothing);

      await tester.tap(option(MediaType.music));
      await tester.pumpAndSettle();
      expect(search, findsOneWidget);
    });

    testWidgets('an untouched toggle sends the entry\'s own medium', (
      tester,
    ) async {
      final repo = reviewRepoWith(reviewDetail());
      await pumpReviewEntry(tester, repo);

      await approveDelivered(tester);
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls.single.mediaType, 'music');
    });

    testWidgets('the toggle starts at the entry\'s own medium', (tester) async {
      final repo = reviewRepoWith(reviewDetail(mediaType: MediaType.audiobook));
      await pumpReviewEntry(tester, repo);

      await approveDelivered(tester);
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls.single.mediaType, 'audiobook');
    });

    testWidgets('scan and rematch entries have no toggle and send no medium', (
      tester,
    ) async {
      for (final origin in ['scan', 'rematch']) {
        final repo = reviewRepoWith(reviewDetail(origin: origin));
        await pumpReviewEntry(tester, repo);

        expect(
          find.bySemanticsIdentifier(SemanticsIds.reviewMedium),
          findsNothing,
          reason: origin,
        );
        await approveDelivered(tester);
        await tester.pumpAndSettle();
        expect(repo.decideReviewCalls.single.mediaType, isNull, reason: origin);
      }
    });

    testWidgets('approve takes no release while audiobook is chosen', (
      tester,
    ) async {
      final repo = reviewRepoWith(reviewDetail());
      await pumpReviewEntry(tester, repo);
      final release = find.bySemanticsIdentifier(
        SemanticsIds.candidate('mb-1'),
      );

      expect(release, findsOneWidget);
      await tester.tap(option(MediaType.audiobook));
      await tester.pumpAndSettle();
      expect(release, findsNothing);
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.action, 'as-is');
      expect(repo.decideReviewCalls.single.candidateMbid, isNull);
    });

    testWidgets(
      'a refusal reads as the server worded it and keeps the choice',
      (tester) async {
        final repo = reviewRepoWith(reviewDetail());
        await pumpReviewEntry(tester, repo);
        repo.reviewError = const WaxDeckApiException(
          code: 'conflict',
          message: 'a.flac was already imported as music',
          statusCode: 409,
        );
        await tester.tap(option(MediaType.audiobook));
        await tester.pumpAndSettle();
        await approveDelivered(tester);
        await tester.pumpAndSettle();

        expect(
          shellMessageText(raisedMessage(tester)!),
          'Neon Meridian: a.flac was already imported as music',
        );
        repo.reviewError = null;
        await approveDelivered(tester);
        await tester.pumpAndSettle();
        expect(repo.decideReviewCalls.last.mediaType, 'audiobook');
      },
    );

    testWidgets('a fixed medium leaves the toggle out with no track landed', (
      tester,
    ) async {
      final repo = reviewRepoWith(reviewDetail(mediumFixed: true));
      await pumpReviewEntry(tester, repo);

      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewMedium),
        findsNothing,
      );
      await approveDelivered(tester);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.mediaType, 'music');
    });

    testWidgets('a medium not fixed keeps the toggle with no track landed', (
      tester,
    ) async {
      final repo = reviewRepoWith(reviewDetail(mediumFixed: false));
      await pumpReviewEntry(tester, repo);

      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewMedium),
        findsOneWidget,
      );
    });

    testWidgets('an entry with a track landed has no toggle', (tester) async {
      final repo = reviewRepoWith(reviewDetail(landed: true));
      await pumpReviewEntry(tester, repo);

      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewMedium),
        findsNothing,
      );
      await approveDelivered(tester);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.mediaType, 'music');
    });

    testWidgets('a medium picked before a track landed is not sent', (
      tester,
    ) async {
      final repo = reviewRepoWith(reviewDetail());
      final container = appContainer(repo: repo);
      tester.view.physicalSize = const Size(700, 1600);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await pumpApp(
        tester,
        const ReviewEntryScreen(entryId: 'rv-1'),
        container: container,
        at: WaxRoute.reviewEntry('rv-1'),
      );
      await tester.tap(option(MediaType.audiobook));
      await tester.pumpAndSettle();

      repo.reviewEntryDetails['rv-1'] = reviewDetail(landed: true);
      container.invalidate(reviewEntryProvider('rv-1'));
      await tester.pumpAndSettle();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewMedium),
        findsNothing,
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        findsOneWidget,
      );
      await approveDelivered(tester);
      await tester.pumpAndSettle();

      expect(repo.decideReviewCalls.single.mediaType, 'music');
    });

    testWidgets('a landed track leaves the toggle out whatever the library '
        'takes', (tester) async {
      final repo =
          reviewRepoWith(reviewDetail(libraryPid: 'lb-mixed', landed: true))
            ..uploadTargets.add(
              const UploadTarget(
                pid: 'lb-mixed',
                name: 'lb-mixed',
                mediaTypes: [MediaType.music, MediaType.audiobook],
                managed: true,
              ),
            );
      await pumpReviewEntry(tester, repo);

      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewMedium),
        findsNothing,
      );
    });

    UploadTarget target(String pid, List<MediaType> media) =>
        UploadTarget(pid: pid, name: pid, mediaTypes: media, managed: true);

    testWidgets('an entry whose library takes only its own medium has no '
        'toggle', (tester) async {
      final repo = reviewRepoWith(reviewDetail(libraryPid: 'lb-music'))
        ..uploadTargets.addAll([
          target('lb-music', const [MediaType.music]),
          target('lb-mixed', const [MediaType.music, MediaType.audiobook]),
        ]);
      await pumpReviewEntry(tester, repo);

      expect(
        find.bySemanticsIdentifier(SemanticsIds.reviewMedium),
        findsNothing,
      );
      await approveDelivered(tester);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls.single.mediaType, 'music');
    });

    testWidgets('an entry whose library takes both offers both', (
      tester,
    ) async {
      final repo = reviewRepoWith(reviewDetail(libraryPid: 'lb-mixed'))
        ..uploadTargets.addAll([
          target('lb-music', const [MediaType.music]),
          target('lb-mixed', const [MediaType.music, MediaType.audiobook]),
        ]);
      await pumpReviewEntry(tester, repo);

      expect(option(MediaType.music), findsOneWidget);
      expect(option(MediaType.audiobook), findsOneWidget);
    });

    testWidgets('an entry whose library the targets read cannot name offers '
        'both', (tester) async {
      final repo = reviewRepoWith(reviewDetail(libraryPid: 'lb-music'))
        ..uploadTargetsError = const WaxDeckApiException(
          code: 'forbidden',
          message: 'no',
          statusCode: 403,
        );
      await pumpReviewEntry(tester, repo);

      expect(option(MediaType.music), findsOneWidget);
      expect(option(MediaType.audiobook), findsOneWidget);
    });

    testWidgets('an entry whose targets read fails offers both', (
      tester,
    ) async {
      final repo = _BrokenTargets();
      final detail = reviewDetail(libraryPid: 'lb-music');
      repo.reviewEntries = [
        testReviewEntry(
          detail.id,
          status: detail.status,
          origin: detail.origin,
        ),
      ];
      repo.reviewEntryDetails[detail.id] = detail;
      await pumpReviewEntry(tester, repo);

      expect(option(MediaType.music), findsOneWidget);
      expect(option(MediaType.audiobook), findsOneWidget);
    });

    testWidgets('an entry naming no library offers both, as the server '
        'takes either', (tester) async {
      final repo = reviewRepoWith(reviewDetail())
        ..uploadTargets.add(target('lb-music', const [MediaType.music]));
      await pumpReviewEntry(tester, repo);

      expect(option(MediaType.music), findsOneWidget);
      expect(option(MediaType.audiobook), findsOneWidget);
    });
  });

  testWidgets('a decision in flight draws busy and takes no second press', (
    tester,
  ) async {
    final repo = HeldReviewDecisions();
    final detail = reviewDetail();
    repo.reviewEntries = [
      testReviewEntry(detail.id, status: detail.status, origin: detail.origin),
    ];
    repo.reviewEntryDetails[detail.id] = detail;
    await pumpReviewEntry(tester, repo);

    WaxButton button(String id) =>
        tester.widget<WaxButton>(waxControl<WaxButton>(id));
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
    await tester.pump();
    expect(button(SemanticsIds.reviewApprove).busy, isTrue);
    expect(button(SemanticsIds.reviewSkip).onPressed, isNull);
    expect(button(SemanticsIds.reviewDiscard).onPressed, isNull);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
      warnIfMissed: false,
    );
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewSkip),
      warnIfMissed: false,
    );
    await tester.pump();
    expect(repo.decideReviewCalls, hasLength(1));

    repo.release.complete();
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls.single.action, 'approve');
    // Answered, the page leaves the decided entry for the queue.
    expect(reviewLocation(tester), WaxRoute.review);
  });

  testWidgets('a decision refused for a reason keeps the server\'s words', (
    tester,
  ) async {
    final repo = reviewRepoWith(reviewDetail());
    await pumpReviewEntry(tester, repo);
    repo.reviewError = const WaxDeckApiException(
      code: 'conflict',
      message: 'a.flac: destination already exists in the library',
      statusCode: 409,
    );
    await approveDelivered(tester);
    await tester.pumpAndSettle();

    final message = raisedMessage(tester)!;
    expect(
      shellMessageText(message),
      'Neon Meridian: a.flac: destination already exists in the library',
    );
    expect(message.actionLabel, isNull);
  });

  testWidgets('a busy library offers the same decision again', (tester) async {
    final repo = reviewRepoWith(reviewDetail());
    await pumpReviewEntry(tester, repo);
    repo.reviewError = const WaxDeckApiException(
      code: 'catalog-busy',
      message: 'a conflicting catalog job is already running',
      statusCode: 409,
    );
    await approveDelivered(tester);
    await tester.pumpAndSettle();
    final message = raisedMessage(tester)!;
    expect(
      shellMessageText(message),
      "Neon Meridian: Another job is holding the library's files. Try again "
      'shortly.',
    );
    expect(message.actionLabel, 'Retry');

    repo.reviewError = null;
    await pressRaisedAction(tester);
    expect(repo.decideReviewCalls, hasLength(2));
    expect(repo.decideReviewCalls.last.action, 'as-is');
  });

  testWidgets('the other decisions and the upload discard work', (
    tester,
  ) async {
    final repo = reviewRepoWith(reviewDetail());
    await pumpReviewEntry(tester, repo);

    // Upload entries expose Discard next to the standard actions.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
      findsOneWidget,
    );
    await discardReviewEntry(tester);

    expect(repo.decideReviewCalls.single.action, 'discard');
  });

  group('the header names who sent the entry in', () {
    const pid = 'us-01M8D46NB7C2TGX9V59KNDFG4V';
    ReviewEntryDetail submitted({String? name}) => ReviewEntryDetail(
      id: 'rv-1',
      kind: 'import',
      status: 'pending',
      mediaType: MediaType.music,
      origin: 'acquisition',
      title: 'Neon Meridian',
      trackCount: 1,
      uploadedBy: pid,
      uploadedByName: name,
      createdAt: DateTime.utc(2026, 7, 1),
      candidates: const [],
      tracks: const [
        ReviewTrack(path: 'a.flac', title: 'a', durationMs: 200000),
      ],
    );

    testWidgets('by the submitter\'s name', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(submitted(name: 'Ada Admin')),
      );

      expect(find.text('1 track, Acquired by Ada Admin'), findsOneWidget);
      expect(find.textContaining(pid), findsNothing);
    });

    testWidgets('without a by clause when the account has no name', (
      tester,
    ) async {
      await pumpReviewEntry(tester, reviewRepoWith(submitted()));

      expect(find.text('1 track, Acquired'), findsOneWidget);
      expect(find.textContaining(pid), findsNothing);
    });
  });

  group('the header words where the entry came from', () {
    ReviewEntryDetail from(String origin, {String? name}) => ReviewEntryDetail(
      id: 'rv-1',
      kind: 'match',
      status: 'pending',
      mediaType: MediaType.music,
      origin: origin,
      title: 'Neon Meridian',
      trackCount: 1,
      uploadedByName: name,
      createdAt: DateTime.utc(2026, 7, 1),
      candidates: const [],
      tracks: const [
        ReviewTrack(path: 'a.flac', title: 'a', durationMs: 200000),
      ],
    );

    for (final (locale, scan, rematch) in const [
      ('en', '1 track, Library scan', '1 track, Rematch by Ada Admin'),
      (
        'es',
        '1 pista, Escaneo de la biblioteca',
        '1 pista, Nuevo emparejamiento de Ada Admin',
      ),
    ]) {
      testWidgets('a scan, in $locale', (tester) async {
        await pumpReviewEntry(
          tester,
          reviewRepoWith(from('scan')),
          locale: Locale(locale),
        );

        expect(find.text(scan), findsOneWidget);
      });

      testWidgets('a rematch by its submitter, in $locale', (tester) async {
        await pumpReviewEntry(
          tester,
          reviewRepoWith(from('rematch', name: 'Ada Admin')),
          locale: Locale(locale),
        );

        expect(find.text(rematch), findsOneWidget);
      });
    }

    testWidgets('a token this build has no word for, as it arrived', (
      tester,
    ) async {
      await pumpReviewEntry(tester, reviewRepoWith(from('telepathy')));

      expect(find.text('1 track, telepathy'), findsOneWidget);
    });
  });

  group('a percentage reads 100 only for an identical match', () {
    ReviewEntryDetail scored(List<ReviewCandidate> candidates) =>
        ReviewEntryDetail(
          id: 'rv-1',
          kind: 'match',
          status: 'pending',
          mediaType: MediaType.music,
          origin: 'scan',
          title: 'Neon Meridian',
          trackCount: 1,
          createdAt: DateTime.utc(2026, 7, 1),
          candidates: candidates,
          tracks: const [
            ReviewTrack(path: 'a.flac', title: 'a', durationMs: 200000),
          ],
        );

    for (final (locale, sign) in const [('en', '%'), ('es', ' %')]) {
      testWidgets('on a candidate, in $locale', (tester) async {
        await pumpReviewEntry(
          tester,
          reviewRepoWith(
            scored(const [
              ReviewCandidate(
                mbid: 'mb-1',
                title: 'Neon Meridian',
                artist: 'The Cardinal Waves',
                similarityPct: 100,
              ),
              ReviewCandidate(
                mbid: 'mb-2',
                title: 'Neon Meridian (Deluxe)',
                artist: 'The Cardinal Waves',
                similarityPct: 99.6,
              ),
              ReviewCandidate(
                mbid: 'mb-3',
                title: 'Neon Meridian (Live)',
                artist: 'The Cardinal Waves',
                // 57 as a sum of weighted parts can arrive.
                similarityPct: 56.99999999999999,
              ),
            ]),
          ),
          locale: Locale(locale),
        );

        String on(String mbid) => tester
            .widget<Text>(
              find
                  .descendant(
                    of: find.bySemanticsIdentifier(
                      SemanticsIds.candidate(mbid),
                    ),
                    matching: find.byType(Text),
                  )
                  .first,
            )
            .data!;
        expect(on('mb-1'), '100$sign');
        expect(on('mb-2'), '99$sign');
        expect(on('mb-3'), '57$sign');
      });

      testWidgets('on a component, in $locale', (tester) async {
        await pumpReviewEntry(
          tester,
          reviewRepoWith(
            scored(const [
              ReviewCandidate(
                mbid: 'mb-1',
                title: 'Neon Meridian',
                artist: 'The Cardinal Waves',
                similarityPct: 12,
                components: [
                  CandidateComponent(name: 'artist', distance: 0, weight: 3),
                  CandidateComponent(name: 'album', distance: 0.004, weight: 3),
                  // 1 - 0.34 is 0.6599999999999999 in a double.
                  CandidateComponent(name: 'tracks', distance: 0.34, weight: 2),
                ],
              ),
            ]),
          ),
          locale: Locale(locale),
        );

        // A bar draws no figure, so the picked row speaks each one.
        final spoken = tester
            .getSemantics(
              find.bySemanticsIdentifier(SemanticsIds.candidate('mb-1')),
            )
            .label;
        final (artist, album, track) = locale == 'en'
            ? ('Artist', 'Album', 'Track')
            : ('Artista', 'Álbum', 'Pista');
        for (final bar in [
          '$artist 100$sign',
          '$album 99$sign',
          '$track 66$sign',
        ]) {
          expect(spoken, contains(bar));
        }
      });
    }
  });

  testWidgets('a unit the library already holds says so and offers a copy', (
    tester,
  ) async {
    const holder = DuplicateWarning(
      itemPid: 'tr-9',
      kind: 'content',
      title: 'Opening Tide',
      artist: 'The Cardinal Waves',
    );
    final repo = reviewRepoWith(
      ReviewEntryDetail(
        id: 'rv-1',
        kind: 'import',
        status: 'pending',
        mediaType: MediaType.music,
        origin: 'acquisition',
        title: 'Neon Meridian',
        trackCount: 2,
        createdAt: DateTime.utc(2026, 7, 1),
        duplicateCount: 2,
        candidates: reviewDetail().candidates,
        tracks: const [
          ReviewTrack(
            path: 'a.flac',
            title: 'opening tide',
            durationMs: 200000,
            duplicate: holder,
          ),
          ReviewTrack(
            path: 'b.flac',
            title: 'closing tide',
            durationMs: 100000,
            duplicate: DuplicateWarning(kind: 'content'),
          ),
        ],
      ),
    );
    await pumpReviewEntry(tester, repo);

    final banner = find.bySemanticsIdentifier(SemanticsIds.reviewDuplicate);
    expect(banner, findsOneWidget);
    expect(
      find.descendant(
        of: banner,
        matching: find.text('2 files are already in your library'),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.reviewDuplicateRow(0)),
        matching: find.text('a.flac: Opening Tide by The Cardinal Waves'),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.reviewDuplicateRow(1)),
        matching: find.text('b.flac: an item in a library you cannot open'),
      ),
      findsOneWidget,
      reason: 'a holder the reader cannot see is not named',
    );
    // Every file joins what the library has: approving or marking
    // metadata has nothing to land on, and as-is is a copy.
    final approve = tester.widget<WaxButton>(
      find.ancestor(
        of: find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        matching: find.byType(WaxButton),
      ),
    );
    expect(approve.onPressed, isNull);
    expect(reviewUnofficialOn(tester), isNull);
    expect(find.text('Add as another copy'), findsOneWidget);
    // An acquisition's staged files can be thrown away too.
    await discardReviewEntry(tester);
    expect(repo.decideReviewCalls.single.action, 'discard');

    // The decision left the page; the canned entry reads pending again.
    GoRouter.of(tester.element(find.byType(Navigator).first))
        .go(WaxRoute.reviewEntry('rv-1'));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewAddCopy));
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls.last.action, 'as-is');
  });

  testWidgets('a unit with new files beside a duplicate keeps its decisions', (
    tester,
  ) async {
    final base = reviewDetail();
    final repo = reviewRepoWith(
      ReviewEntryDetail(
        id: 'rv-1',
        kind: 'import',
        status: 'pending',
        mediaType: MediaType.music,
        origin: 'upload',
        trackCount: 2,
        createdAt: DateTime.utc(2026, 7, 1),
        duplicateCount: 1,
        candidates: base.candidates,
        tracks: const [
          ReviewTrack(
            path: 'a.flac',
            title: 'opening tide',
            durationMs: 200000,
            duplicate: DuplicateWarning(kind: 'name', itemPid: 'tr-9'),
          ),
          ReviewTrack(path: 'b.flac', title: 'bonus jam', durationMs: 100000),
        ],
      ),
    );
    await pumpReviewEntry(tester, repo);

    // A name match is a guess: the banner says the file may be there.
    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.reviewDuplicate),
        matching: find.text('1 file may already be in your library'),
      ),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewAddCopy),
      findsNothing,
    );
    final approve = tester.widget<WaxButton>(
      find.ancestor(
        of: find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
        matching: find.byType(WaxButton),
      ),
    );
    expect(approve.onPressed, isNotNull);
    // Nor does Discard lead the decisions on a guess.
    final order = [
      for (final b in tester.widgetList<WaxButton>(find.byType(WaxButton)))
        b.semanticsId,
    ];
    expect(
      order.indexOf(SemanticsIds.reviewDiscard),
      greaterThan(order.indexOf(SemanticsIds.reviewApprove)),
    );
  });

  testWidgets('a decided file that joined an item says so', (tester) async {
    final repo = reviewRepoWith(
      ReviewEntryDetail(
        id: 'rv-1',
        kind: 'import',
        status: 'as-is',
        mediaType: MediaType.music,
        origin: 'upload',
        trackCount: 1,
        createdAt: DateTime.utc(2026, 7, 1),
        tracks: const [
          ReviewTrack(
            pid: 'tr-9',
            path: 'a.flac',
            title: 'opening tide',
            durationMs: 200000,
            joined: true,
          ),
        ],
      ),
    );
    await pumpReviewEntry(tester, repo);

    expect(
      find.descendant(
        of: find.bySemanticsIdentifier(SemanticsIds.diffRow(0)),
        matching: find.text('Added to an item the library already had'),
      ),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.trackMenu('tr-9')),
      findsNothing,
      reason: 'the item is not this entry\'s to edit',
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewDuplicate),
      findsNothing,
    );
  });

  testWidgets('a wide surface draws the entry beside the queue', (
    tester,
  ) async {
    final repo = reviewRepoWith(reviewDetail());
    tester.view.physicalSize = const Size(1400, 1200);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpReviewSurface(tester, repo);

    // The queue keeps its rows and its keys while the entry is open.
    expect(find.bySemanticsIdentifier(SemanticsIds.reviewPane), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewRow('rv-1')),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewPaneClose),
      findsOneWidget,
    );
  });

  testWidgets('opening an entry keeps the queue it opened from', (
    tester,
  ) async {
    final repo = reviewRepoWith(reviewDetail());
    repo.reviewEntries = [
      for (var i = 0; i < 40; i++) testReviewEntry('rv-$i'),
    ];
    repo.reviewEntryDetails['rv-30'] = reviewDetail();
    tester.view.physicalSize = const Size(1400, 1200);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await mountReviewBlank(tester, repo);
    final router = GoRouter.of(tester.element(find.byType(Scaffold).first));
    router.go(WaxRoute.review);
    await tester.pumpAndSettle();

    // By its fixed row extent: the console's section list and the
    // pane's body are ListViews too.
    final queue = find.byWidgetPredicate(
      (w) => w is ListView && w.itemExtent != null,
    );
    await tester.drag(queue, const Offset(0, -600));
    await tester.pumpAndSettle();
    final scroll = tester.widget<ListView>(queue).controller!;
    expect(scroll.offset, greaterThan(0));
    final offset = scroll.offset;

    router.go(WaxRoute.reviewEntry('rv-30'));
    await tester.pumpAndSettle();

    // The same controller at the same offset: a second surface stacked
    // over the first would build a fresh state scrolled to the top.
    expect(find.bySemanticsIdentifier(SemanticsIds.reviewPane), findsOneWidget);
    final after = tester.widget<ListView>(queue);
    expect(identical(after.controller, scroll), isTrue);
    expect(scroll.offset, offset);
  });

  testWidgets('the keys act on an entry opened by hand after j moved the '
      'pane', (tester) async {
    final repo = FakeRepository()
      ..reviewEntries = [
        testReviewEntry('rv-1'),
        testReviewEntry('rv-2', title: 'Second Album'),
        testReviewEntry('rv-3', title: 'Third Album'),
      ];
    tester.view.physicalSize = const Size(1400, 1200);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await mountReviewBlank(tester, repo);
    final router = GoRouter.of(tester.element(find.byType(Scaffold).first));
    router.go(WaxRoute.reviewEntry('rv-1'));
    await tester.pumpAndSettle();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyJ);
    await tester.pumpAndSettle();

    router.go(WaxRoute.reviewEntry('rv-3'));
    await tester.pumpAndSettle();
    await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    await tester.pumpAndSettle();

    expect(repo.decideReviewCalls.map((c) => c.entryId), ['rv-3']);
  });

  testWidgets('the queue key approves the candidate the pane shows', (
    tester,
  ) async {
    final repo = reviewRepoWith(reviewDetail());
    tester.view.physicalSize = const Size(1400, 1200);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpReviewSurface(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.candidate('mb-2')),
    );
    await tester.pumpAndSettle();
    // `a` in the queue, not the pane's own Approve: the two controls
    // are on screen together and must decide the same release.
    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    await tester.pumpAndSettle();

    expect(repo.decideReviewCalls.single.action, 'approve');
    expect(repo.decideReviewCalls.single.candidateMbid, 'mb-2');
  });

  testWidgets('the queue key and the pane decide an entry once between '
      'them', (tester) async {
    final repo = HeldReviewDecisions();
    final detail = reviewDetail();
    repo.reviewEntries = [
      testReviewEntry(detail.id, status: detail.status, origin: detail.origin),
    ];
    repo.reviewEntryDetails[detail.id] = detail;
    tester.view.physicalSize = const Size(1400, 1200);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpReviewSurface(tester, repo);

    await tester.sendKeyEvent(LogicalKeyboardKey.keyA);
    await tester.pump();
    WaxButton button(String id) =>
        tester.widget<WaxButton>(waxControl<WaxButton>(id));
    expect(button(SemanticsIds.reviewApprove).busy, isTrue);
    expect(button(SemanticsIds.reviewSkip).onPressed, isNull);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
      warnIfMissed: false,
    );
    await tester.pump();
    expect(repo.decideReviewCalls, hasLength(1));

    repo.release.complete();
    await tester.pumpAndSettle();
    expect(repo.decideReviewCalls.single.action, 'approve');
  });

  group('a decision that has landed takes no second one', () {
    Future<void> skipKey(WidgetTester tester) =>
        tester.sendKeyEvent(LogicalKeyboardKey.keyS);
    Future<void> skipButton(WidgetTester tester) => tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.reviewSkip),
      warnIfMissed: false,
    );

    /// Presses [press] for a decision held in flight, then again as its
    /// answer lands, before the view has moved off the entry.
    Future<void> twice(
      WidgetTester tester,
      FakeRepository repo,
      Future<void> Function(WidgetTester tester) press,
    ) async {
      final gate = repo.decideReviewGate = Completer<void>();
      await press(tester);
      await tester.pump();
      expect(repo.decideReviewCalls, hasLength(1));
      repo.decideReviewGate = null;
      gate.complete();
      await tester.idle();
      await press(tester);
      await tester.pumpAndSettle();
      expect(repo.decideReviewCalls, hasLength(1));
      expect(repo.decideReviewCalls.single.action, 'skip');
    }

    /// `rv-1` and `rv-2` pending, `rv-1` drawn in full.
    FakeRepository two() {
      final repo = reviewRepoWith(reviewDetail());
      repo.reviewEntries = [
        ...repo.reviewEntries,
        testReviewEntry('rv-2', title: 'Second Album'),
      ];
      return repo;
    }

    for (final (name, press) in [('s', skipKey), ('Skip', skipButton)]) {
      testWidgets('on the page of its own, by $name', (tester) async {
        final repo = two();
        await pumpReviewEntry(tester, repo);
        await twice(tester, repo, press);
        expect(reviewLocation(tester), WaxRoute.review);
      });

      testWidgets('in the pane beside the queue, by $name', (tester) async {
        final repo = two();
        tester.view.physicalSize = const Size(1400, 1200);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        // At the entry's location, which the pane moves on from.
        await pumpApp(
          tester,
          const ReviewSurface(openEntryId: 'rv-1'),
          container: appContainer(repo: repo),
          at: WaxRoute.reviewEntry('rv-1'),
        );
        await twice(tester, repo, press);
        expect(reviewLocation(tester), WaxRoute.reviewEntry('rv-2'));
      });
    }

    testWidgets("but a refused decision's Retry sends it", (tester) async {
      final repo = two();
      await pumpReviewEntry(tester, repo);
      repo.reviewError = const WaxDeckApiException(
        code: 'catalog-busy',
        message: 'a conflicting catalog job is already running',
        statusCode: 409,
      );
      await tester.sendKeyEvent(LogicalKeyboardKey.keyS);
      await tester.pumpAndSettle();
      expect(raisedMessage(tester)!.actionLabel, 'Retry');

      repo.reviewError = null;
      await pressRaisedAction(tester);
      expect(repo.decideReviewCalls, hasLength(2));
      expect(repo.decideReviewCalls.last.action, 'skip');
      expect(reviewLocation(tester), WaxRoute.review);
    });
  });

  testWidgets('a narrow surface gives the entry the whole page', (
    tester,
  ) async {
    final repo = reviewRepoWith(reviewDetail());
    // Above the "sidebar" size class and below the room two panes need:
    // the arrangement follows what this screen is given, not the window.
    tester.view.physicalSize = const Size(700, 1200);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpReviewSurface(tester, repo);

    expect(find.bySemanticsIdentifier(SemanticsIds.reviewPane), findsNothing);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewRow('rv-1')),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
      findsOneWidget,
    );
  });

  testWidgets('a decision on the page of its own returns to the queue', (
    tester,
  ) async {
    final repo = reviewRepoWith(reviewDetail());
    repo.reviewEntries = [
      ...repo.reviewEntries,
      testReviewEntry('rv-2', title: 'Second Album'),
    ];
    tester.view.physicalSize = const Size(700, 1200);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await mountReviewBlank(tester, repo);
    final router = GoRouter.of(tester.element(find.byType(Scaffold).first));
    router.go(WaxRoute.reviewEntry('rv-1'));
    await tester.pumpAndSettle();
    expect(find.byType(ReviewEntryScreen), findsOneWidget);

    await approveDelivered(tester);
    await tester.pumpAndSettle();

    expect(repo.decideReviewCalls.single.action, 'as-is');
    expect(reviewLocation(tester), WaxRoute.review);
    expect(find.byType(ReviewEntryScreen), findsNothing);
    expect(find.byType(ReviewScreen), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewRow('rv-2')),
      findsOneWidget,
    );
    expect(shellMessageText(raisedMessage(tester)), 'Decided 1 entry');
  });

  testWidgets('a decision on the page of its own that lands once the '
      'visitor went elsewhere leaves them there', (tester) async {
    final repo = reviewRepoWith(reviewDetail());
    repo.reviewEntries = [
      ...repo.reviewEntries,
      testReviewEntry('rv-2', title: 'Second Album'),
    ];
    tester.view.physicalSize = const Size(700, 1200);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await mountReviewBlank(tester, repo);
    final router = GoRouter.of(tester.element(find.byType(Scaffold).first));
    router.go(WaxRoute.reviewEntry('rv-1'));
    await tester.pumpAndSettle();
    final gate = repo.decideReviewGate = Completer<void>();

    await approveDelivered(tester);
    await tester.pump();
    router.go(WaxRoute.home);
    await tester.pumpAndSettle();
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(repo.decideReviewCalls.single.action, 'as-is');
    expect(reviewLocation(tester), WaxRoute.home);
    expect(shellMessageText(raisedMessage(tester)), 'Decided 1 entry');
  });

  testWidgets('an approve made on the page of its own is undone from the '
      'queue, which stays', (tester) async {
    final repo = reviewRepoWith(reviewDetail());
    repo.reviewEntries = [
      ...repo.reviewEntries,
      testReviewEntry('rv-2', title: 'Second Album'),
    ];
    tester.view.physicalSize = const Size(700, 1200);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await mountReviewBlank(tester, repo);
    GoRouter.of(tester.element(find.byType(Scaffold).first))
        .go(WaxRoute.reviewEntry('rv-1'));
    await tester.pumpAndSettle();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewApprove));
    await tester.pumpAndSettle();
    expect(reviewLocation(tester), WaxRoute.review);
    expect(raisedMessage(tester)!.actionLabel, 'Undo');

    await pressRaisedAction(tester);
    expect(repo.revertedReviewEntryIds, ['rv-1']);
    expect(reviewLocation(tester), WaxRoute.review);
    expect(find.byType(ReviewEntryScreen), findsNothing);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewRow('rv-1')),
      findsOneWidget,
    );
    expect(
      shellMessageText(raisedMessage(tester)),
      '"Neon Meridian" is out of your library and back in the queue.',
    );
  });

  testWidgets('an as-is filed under the suggested name says so on the '
      'decided bar, and a plain one keeps its words', (tester) async {
    await pumpReviewEntry(
      tester,
      reviewRepoWith(
        reviewDetail(
          status: 'as-is',
          filedName: const ReviewName(artist: 'Mono Tides', title: 'Long Dive'),
        ),
      ),
    );
    expect(find.text('Decided: Suggested name'), findsOneWidget);
    expect(find.text('Decided: Kept as delivered'), findsNothing);

    await pumpReviewEntry(
      tester,
      reviewRepoWith(reviewDetail(status: 'as-is')),
    );
    expect(find.text('Decided: Kept as delivered'), findsOneWidget);
  });

  testWidgets('applied entries show status and revert', (tester) async {
    final repo = reviewRepoWith(
      reviewDetail(status: 'applied', revertible: true),
    );
    await pumpReviewEntry(tester, repo);

    expect(find.text('Decided: Applied'), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.reviewApprove),
      findsNothing,
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.reviewRevert));
    await tester.pumpAndSettle();

    expect(repo.revertedReviewEntryIds, ['rv-1']);
  });

  group('a cover on its way', () {
    Future<void> pump(
      WidgetTester tester,
      CoverOwed? owed, {
      String status = 'applied',
      Locale locale = const Locale('en'),
    }) => pumpReviewEntry(
      tester,
      reviewRepoWith(reviewDetail(status: status, coverOwed: owed)),
      locale: locale,
    );
    Finder line() => find.bySemanticsIdentifier(SemanticsIds.reviewCoverOwed);

    for (final (locale, coming, waiting) in const [
      (
        Locale('en'),
        'The cover is still on its way.',
        'Cover Art Archive did not answer. Next try in 12 min.',
      ),
      (
        Locale('es'),
        'La portada aún está en camino.',
        'Cover Art Archive no ha respondido. Próximo intento en 12 min.',
      ),
    ]) {
      testWidgets('is said on the applied entry, with who did not answer and '
          'when it is asked again, in $locale', (tester) async {
        await pump(tester, const CoverOwed(), locale: locale);
        expect(
          find.descendant(of: line(), matching: find.text(coming)),
          findsOneWidget,
        );

        await tester.pumpWidget(const SizedBox());
        await pump(
          tester,
          status: 'auto-applied',
          CoverOwed(
            provider: 'coverartarchive',
            providerName: 'Cover Art Archive',
            nextTryAt: DateTime.now().add(
              const Duration(minutes: 12, seconds: 30),
            ),
          ),
          locale: locale,
        );
        expect(
          find.descendant(of: line(), matching: find.text('$coming $waiting')),
          findsOneWidget,
        );
      });
    }

    testWidgets('names no next try once its time has passed', (tester) async {
      await pump(
        tester,
        CoverOwed(
          provider: 'coverartarchive',
          providerName: 'Cover Art Archive',
          nextTryAt: DateTime.now().subtract(const Duration(minutes: 2)),
        ),
      );
      expect(
        find.descendant(
          of: line(),
          matching: find.text(
            'The cover is still on its way. Cover Art Archive did not answer.',
          ),
        ),
        findsOneWidget,
      );
    });

    testWidgets('goes when the entry is read again without it', (tester) async {
      final repo = reviewRepoWith(
        reviewDetail(status: 'applied', coverOwed: const CoverOwed()),
      );
      await pumpReviewEntry(tester, repo);
      expect(line(), findsOneWidget);
      final container = ProviderScope.containerOf(tester.element(line()));
      repo.reviewEntryDetails['rv-1'] = reviewDetail(status: 'applied');
      container.invalidate(reviewEntryProvider('rv-1'));
      await tester.pumpAndSettle();
      expect(line(), findsNothing);
    });
  });

  group('what the server could not do', () {
    /// One line per file of a long album, each too long for a phone's line.
    final lines = [
      for (var i = 1; i <= 12; i++)
        "$i - a track of the album.flac: the release's cover could not be "
            'fetched in time; it keeps the cover it had',
    ];

    for (final (locale, heading) in const [
      (Locale('en'), 'What this decision could not do'),
      (Locale('es'), 'Lo que esta decisión no pudo hacer'),
    ]) {
      testWidgets('is on the decided entry, a line each, in $locale', (
        tester,
      ) async {
        await pumpReviewEntry(
          tester,
          reviewRepoWith(reviewDetail(status: 'applied', warnings: lines)),
          locale: locale,
          size: const Size(700, 2400),
        );
        expect(find.text(heading), findsOneWidget);
        for (final line in lines) {
          expect(find.text(line), findsOneWidget);
          expect(
            find.ancestor(of: find.text(line), matching: find.byType(WaxProse)),
            findsOneWidget,
            reason: 'to be selected and copied',
          );
        }
      });
    }

    for (final width in <double>[360, 700]) {
      testWidgets('fits a pane $width wide, and scrolls to the files under '
          'it', (tester) async {
        final repo = reviewRepoWith(
          reviewDetail(status: 'applied', warnings: lines, revertible: true),
        );
        await pumpReviewPaneAtWidth(tester, repo, width);
        expect(tester.takeException(), isNull);
        final first = tester.getRect(find.text(lines.first));
        final last = tester.getRect(find.text(lines.last));
        expect(first.left, greaterThanOrEqualTo(0));
        expect(first.right, lessThanOrEqualTo(width));
        expect(last.top, greaterThan(first.bottom));
        await tester.scrollUntilVisible(
          find.widgetWithText(SectionHeader, 'Tracks'),
          200,
          scrollable: find.byType(Scrollable).first,
        );
        expect(
          find.bySemanticsIdentifier(SemanticsIds.reviewRevert),
          findsOneWidget,
        );
      });
    }

    testWidgets('draws nothing where a decision did all of it', (tester) async {
      await pumpReviewEntry(
        tester,
        reviewRepoWith(reviewDetail(status: 'applied')),
      );
      expect(find.text('What this decision could not do'), findsNothing);
    });

    for (final (locale, said) in const [
      (
        Locale('en'),
        'Could not go through without review: a.flac: destination already '
            'exists in the library',
      ),
      (
        Locale('es'),
        'No se ha podido completar sin revisión: a.flac: destination already '
            'exists in the library',
      ),
    ]) {
      testWidgets('says on the entry left waiting why nothing was applied, in '
          '$locale', (tester) async {
        await pumpReviewEntry(
          tester,
          reviewRepoWith(
            reviewDetail(
              applyFailed: 'a.flac: destination already exists in the library',
            ),
          ),
          locale: locale,
          size: const Size(360, 1600),
        );
        expect(find.text(said), findsOneWidget);
        expect(tester.takeException(), isNull);
      });
    }
  });
}
