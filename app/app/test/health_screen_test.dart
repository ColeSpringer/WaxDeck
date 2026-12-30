import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/health/health_controller.dart';
import 'package:waxdeck/src/health/health_screen.dart';
import 'package:waxdeck/src/organize/organize_screen.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'router_stack.dart';
import 'row_nodes.dart';
import 'wax_finders.dart';
import 'scroll_lane.dart';

const _admin = WaxDeckUser(
  id: 'us-01JZX5N8QW3F4V9T2B7KDEXAMPLE',
  username: 'admin',
  roles: ['admin'],
);

/// Wide enough for the console tables to be tables.
Future<void> _pump(
  WidgetTester tester,
  ProviderContainer container, {
  Widget screen = const HealthScreen(),
}) async {
  tester.view.physicalSize = const Size(1280, 2000);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await pumpApp(tester, screen, container: container);
}

/// [_pump] for the issues one rule lists.
Future<void> _pumpIssues(WidgetTester tester, ProviderContainer container) =>
    _pump(
      tester,
      container,
      screen: const HealthIssuesScreen(rule: 'path-mismatch'),
    );

/// The stock summary, with missing art's fix under way or not.
HealthSummary _summary({bool fixing = false, int failing = 5}) => HealthSummary(
  score: 87.4,
  totalItems: 120,
  evaluatedItems: 120,
  rules: [
    HealthRuleCount(
      rule: 'missing-art',
      label: 'Missing artwork',
      failing: failing,
      fixable: true,
      fixing: fixing,
    ),
    const HealthRuleCount(
      rule: 'no-mbid',
      label: 'Unidentified',
      failing: 2,
      fixable: false,
    ),
  ],
);

/// Busy rings held still, so the frames settle.
void _reducedMotion(WidgetTester tester) {
  tester.platformDispatcher.accessibilityFeaturesTestValue =
      const FakeAccessibilityFeatures(disableAnimations: true);
  addTearDown(tester.platformDispatcher.clearAccessibilityFeaturesTestValue);
}

FakeRepository _repo() {
  final repo = FakeRepository(
    sessionState: const SessionState(authenticated: true, user: _admin),
  );
  repo.healthSummary = _summary();
  repo.healthIssues = [
    for (var i = 0; i < 5; i++)
      HealthIssue(
        pid: 'tr-$i',
        title: 'Track $i',
        mediaType: MediaType.music,
        rules: const ['missing-art'],
      ),
  ];
  return repo;
}

/// The Fix control of one rule.
WaxIconButton _fixButton(WidgetTester tester, String rule) =>
    tester.widget<WaxIconButton>(
      waxControl<WaxIconButton>(SemanticsIds.healthFix(rule)),
    );

/// Types the word a typed confirmation asks for, then accepts.
Future<void> _confirm(WidgetTester tester, String word) async {
  await tester.enterText(
    find.bySemanticsIdentifier(SemanticsIds.confirmField),
    word,
  );
  await tester.pumpAndSettle();
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmAccept));
  await tester.pumpAndSettle();
}

/// Accepts a plain confirmation, which asks for no word.
Future<void> _accept(WidgetTester tester) async {
  expect(
    find.bySemanticsIdentifier(SemanticsIds.confirmField),
    findsNothing,
    reason: 'a plain confirmation has no field',
  );
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmAccept));
  await tester.pumpAndSettle();
}

void main() {
  testWidgets('renders the score and rule counts', (tester) async {
    await _pump(tester, appContainer(repo: _repo()));

    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthScore),
      findsOneWidget,
    );
    expect(find.text('87'), findsOneWidget);
    // The client's own word for the rule, not the label the server sent
    // beside it: the token is the boundary, and the server's label is
    // the fallback for a rule this app does not know.
    expect(find.text('Missing cover art'), findsOneWidget);
    expect(find.text('5'), findsOneWidget);
    // Only fixable rules with failures get a Fix button.
    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthFix('missing-art')),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthFix('no-mbid')),
      findsNothing,
    );
  });

  testWidgets('an empty section says so once, in its title', (tester) async {
    await _pump(tester, appContainer(repo: _repo()));

    expect(find.text('No duplicates detected'), findsOneWidget);
    expect(find.text('No duplicate qualities detected'), findsOneWidget);
    expect(
      tester
          .widget<EmptyState>(emptyStateTitled('No duplicates detected'))
          .message,
      isNull,
    );
    expect(
      tester
          .widget<EmptyState>(
            emptyStateTitled('No duplicate qualities detected'),
          )
          .message,
      isNull,
    );
  });

  testWidgets('a rule nothing fails says so once, in its title', (
    tester,
  ) async {
    final repo = _repo()..healthIssues = const [];
    await _pumpIssues(tester, appContainer(repo: repo));

    expect(find.text('Nothing failing this rule'), findsOneWidget);
    expect(
      tester
          .widget<EmptyState>(emptyStateTitled('Nothing failing this rule'))
          .message,
      isNull,
    );
  });

  testWidgets('warming up replaces the score with progress', (tester) async {
    final repo = _repo();
    repo.healthSummary = const HealthSummary(
      score: 0,
      totalItems: 120,
      evaluatedItems: 48,
      warmingUp: true,
    );
    await _pump(tester, appContainer(repo: repo));

    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthWarmingUp),
      findsOneWidget,
    );
    expect(find.text('Still warming up'), findsOneWidget);
    expect(find.text('Evaluated 48 of 120 items'), findsOneWidget);
    expect(find.bySemanticsIdentifier(SemanticsIds.healthScore), findsNothing);
  });

  testWidgets('a fix is busy from the press until the summary says it '
      'ended', (tester) async {
    _reducedMotion(tester);
    final repo = _repo()
      ..fixHealthGate = Completer<void>()
      ..fixHealthStart = const HealthFixStart(queued: 5, taskId: 'tk-fix');
    final container = appContainer(repo: repo);
    await _pump(tester, container);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.healthFix('missing-art')),
    );
    await tester.pumpAndSettle();
    expect(_fixButton(tester, 'missing-art').busy, isTrue);

    // The server has it, and the summary says the rule is fixing.
    repo.healthSummary = _summary(fixing: true);
    repo.fixHealthGate!.complete();
    await tester.pumpAndSettle();

    expect(repo.fixHealthCalls.single.rule, 'missing-art');
    final message = container.read(shellMessagesProvider);
    expect(shellMessageText(message), 'Fixing Missing cover art');
    expect(message?.actionSemanticsId, SemanticsIds.openTasks);
    expect(
      _fixButton(tester, 'missing-art').busy,
      isTrue,
      reason: 'the fix is still running',
    );

    // Its re-check lands, and the rule can be fixed again.
    repo.healthSummary = _summary(failing: 2);
    container.invalidate(healthProvider);
    await tester.pumpAndSettle();
    expect(_fixButton(tester, 'missing-art').busy, isFalse);

    message!.onAction!();
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.tasksScreen),
      findsOneWidget,
    );
    expect(pushesOn(routerOf(tester)), 0);
  });

  testWidgets('a pass-backed fix stays busy through its re-check', (
    tester,
  ) async {
    _reducedMotion(tester);
    final repo = _repo()
      ..fixHealthStart = const HealthFixStart(queued: 5, jobPid: 'jb-fix')
      // The pass itself has ended; its re-check has not landed.
      ..jobs = [const Job(pid: 'jb-fix', kind: 'enrich', state: 'done')];
    final container = appContainer(repo: repo);
    await _pump(tester, container);

    repo.healthSummary = _summary(fixing: true);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.healthFix('missing-art')),
    );
    await tester.pumpAndSettle();
    expect(
      _fixButton(tester, 'missing-art').busy,
      isTrue,
      reason: 'the counts move at the re-check, not at the end of the pass',
    );

    repo.healthSummary = _summary(failing: 1);
    container.invalidate(healthProvider);
    await tester.pumpAndSettle();
    expect(_fixButton(tester, 'missing-art').busy, isFalse);
  });

  testWidgets('a fix refused while a pass runs says so', (tester) async {
    final repo = _repo();
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    repo.fixHealthError = const WaxDeckApiException(
      code: 'conflict',
      message: 'an enrichment pass is already running',
      statusCode: 409,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.healthFix('missing-art')),
    );
    await tester.pumpAndSettle();

    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'An enrichment pass is already running. Fix this when it ends.',
    );
    expect(_fixButton(tester, 'missing-art').busy, isFalse);
  });

  testWidgets('a fix a read-only library refuses says so', (tester) async {
    final repo = _repo();
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    repo.fixHealthError = const WaxDeckApiException(
      code: 'read-only',
      message: 'the library is read-only on this server',
      statusCode: 409,
    );

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.healthFix('missing-art')),
    );
    await tester.pumpAndSettle();

    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'The server or this library is read-only right now, so nothing can be changed.',
    );
    expect(_fixButton(tester, 'missing-art').busy, isFalse);
  });

  testWidgets('a fix refused because the rule is being fixed says that', (
    tester,
  ) async {
    _reducedMotion(tester);
    final repo = _repo();
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    // Another session started it; this screen has not heard yet.
    repo
      ..fixHealthError = const WaxDeckApiException(
        code: 'conflict',
        message: 'a fix for this rule is already running',
        statusCode: 409,
      )
      ..healthSummary = _summary(fixing: true);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.healthFix('missing-art')),
    );
    await tester.pumpAndSettle();

    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'A fix for Missing cover art is already running',
    );
    expect(_fixButton(tester, 'missing-art').busy, isTrue);
  });

  test(
    'a started fix does not wait out a summary read being retried',
    () async {
      // A transport failure is retried with backoff, about thirteen seconds
      // of it, and the summary's future does not settle meanwhile.
      final repo = _repo();
      final container = appContainer(repo: repo);
      container.listen(healthProvider, (_, _) {});
      await container.read(healthProvider.future);
      repo.healthError = const WaxDeckApiException(
        code: 'transport',
        message: 'the network went away',
      );
      await container
          .read(healthFixesProvider.notifier)
          .start('missing-art')
          .timeout(const Duration(seconds: 3));
      expect(container.read(healthFixingProvider('missing-art')), isFalse);
    },
  );

  test(
    'a sweep request does not wait out a summary read being retried',
    () async {
      final repo = _repo();
      final container = appContainer(repo: repo);
      container.listen(healthProvider, (_, _) {});
      await container.read(healthProvider.future);
      repo.healthError = const WaxDeckApiException(
        code: 'transport',
        message: 'the network went away',
      );
      await container
          .read(healthSweepRequestProvider.notifier)
          .send()
          .timeout(const Duration(seconds: 3));
      expect(container.read(healthSweepRequestProvider), isFalse);
    },
  );

  testWidgets('a failed sweep says the numbers are from an earlier one', (
    tester,
  ) async {
    final repo = _repo();
    repo.healthSummary = HealthSummary(
      score: 87.4,
      totalItems: 120,
      evaluatedItems: 120,
      sweepFailed: true,
      rules: _summary().rules,
    );
    await _pump(tester, appContainer(repo: repo));
    expect(
      find.text(
        'The last sweep failed, so these numbers are from an earlier one',
      ),
      findsOneWidget,
    );
  });

  testWidgets('a blocked rule says what it lacks and offers no fix', (
    tester,
  ) async {
    final repo = _repo()
      ..healthSummary = const HealthSummary(
        score: 90,
        totalItems: 4,
        evaluatedItems: 4,
        rules: [
          HealthRuleCount(
            rule: 'missing-lyrics',
            failing: 4,
            fixable: false,
            fixBlocked: 'needs-contact',
          ),
        ],
      );
    await _pump(tester, appContainer(repo: repo));

    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthFix('missing-lyrics')),
      findsNothing,
    );
    const reason = 'Needs an enrichment contact set on the server.';
    final blocked = find.bySemanticsIdentifier(
      SemanticsIds.healthFixBlocked('missing-lyrics'),
    );
    expect(blocked, findsOneWidget);
    expect(tester.getSemantics(blocked).label, reason);
    expect(find.text(reason), findsOneWidget);
    expect(
      find.descendant(of: blocked, matching: find.byType(WaxTooltip)),
      findsOneWidget,
    );
  });

  testWidgets('a fix that writes files is blocked on a read-only server', (
    tester,
  ) async {
    final repo = _repo()
      ..healthSummary = const HealthSummary(
        score: 90,
        totalItems: 4,
        evaluatedItems: 4,
        rules: [
          HealthRuleCount(
            rule: 'path-mismatch',
            failing: 4,
            fixable: false,
            fixBlocked: 'read-only',
          ),
        ],
      );
    await _pump(tester, appContainer(repo: repo));

    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthFix('path-mismatch')),
      findsNothing,
    );
    expect(
      find.text('Writes files, and the server is read-only.'),
      findsOneWidget,
    );
  });

  testWidgets('a listener sees the standing and no fixes', (tester) async {
    final repo = _repo()
      ..sessionState = const SessionState(
        authenticated: true,
        user: WaxDeckUser(id: 'us-2', username: 'sam'),
      )
      ..healthSummary = const HealthSummary(
        score: 90,
        totalItems: 4,
        evaluatedItems: 4,
        rules: [
          HealthRuleCount(rule: 'missing-art', failing: 4, fixable: true),
          HealthRuleCount(
            rule: 'missing-lyrics',
            failing: 4,
            fixable: false,
            fixBlocked: 'needs-contact',
          ),
        ],
      );
    await _pump(tester, appContainer(repo: repo));

    expect(find.text('Missing cover art'), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthFix('missing-art')),
      findsNothing,
    );
    expect(
      find.bySemanticsIdentifier(
        SemanticsIds.healthFixBlocked('missing-lyrics'),
      ),
      findsNothing,
    );
  });

  testWidgets('a sweep stays busy from the press to the summary saying so', (
    tester,
  ) async {
    tester.platformDispatcher.accessibilityFeaturesTestValue =
        const FakeAccessibilityFeatures(disableAnimations: true);
    addTearDown(tester.platformDispatcher.clearAccessibilityFeaturesTestValue);
    final repo = _repo();
    await _pump(tester, appContainer(repo: repo));
    WaxIconButton sweep() => tester.widget<WaxIconButton>(
      waxControl<WaxIconButton>(SemanticsIds.healthSweep),
    );

    // The request lands, and the summary that says so is still on its way.
    repo
      ..healthGate = Completer<void>()
      ..healthSummary = const HealthSummary(
        score: 87.4,
        totalItems: 120,
        evaluatedItems: 120,
        sweeping: true,
      );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.healthSweep));
    await tester.pump();
    await tester.pump();
    expect(sweep().busy, isTrue);

    repo.healthGate!.complete();
    await tester.pumpAndSettle();
    expect(sweep().busy, isTrue, reason: 'the summary says one is sweeping');
  });

  testWidgets('sweep is busy while the summary says one is sweeping', (
    tester,
  ) async {
    tester.platformDispatcher.accessibilityFeaturesTestValue =
        const FakeAccessibilityFeatures(disableAnimations: true);
    addTearDown(tester.platformDispatcher.clearAccessibilityFeaturesTestValue);
    final repo = _repo()
      ..healthSummary = const HealthSummary(
        score: 90,
        totalItems: 4,
        evaluatedItems: 4,
        sweeping: true,
      );
    await _pump(tester, appContainer(repo: repo));

    final sweep = tester.widget<WaxIconButton>(
      waxControl<WaxIconButton>(SemanticsIds.healthSweep),
    );
    expect(sweep.busy, isTrue);
  });

  testWidgets('a rule opens its paginated issue list', (tester) async {
    await _pump(tester, appContainer(repo: _repo()));

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.health('missing-art')),
    );
    await tester.pumpAndSettle();

    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthIssue('tr-0')),
      findsOneWidget,
    );
    expect(find.text('Track 0'), findsOneWidget);
  });

  testWidgets('a duration mismatch names both lengths', (tester) async {
    final repo = _repo()
      ..healthSummary = const HealthSummary(
        score: 99,
        totalItems: 120,
        evaluatedItems: 120,
        rules: [
          HealthRuleCount(
            rule: 'duration-mismatch',
            label: 'Header duration disagrees with the audio',
            failing: 1,
            fixable: false,
          ),
        ],
      )
      ..healthIssues = const [
        HealthIssue(
          pid: 'tr-9',
          title: 'Half Song',
          mediaType: MediaType.music,
          rules: ['duration-mismatch'],
          detail: HealthIssueDetail(headerMs: 221000, decodedMs: 192000),
        ),
      ];
    await _pump(tester, appContainer(repo: repo));

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.health('duration-mismatch')),
    );
    await tester.pumpAndSettle();

    expect(find.text('Header 3:41, audio 3:12'), findsOneWidget);
  });

  testWidgets('a mismatch names the file its lengths are of', (tester) async {
    final repo = _repo()
      ..healthSummary = const HealthSummary(
        score: 99,
        totalItems: 120,
        evaluatedItems: 120,
        rules: [
          HealthRuleCount(
            rule: 'duration-mismatch',
            label: 'Header duration disagrees with the audio',
            failing: 2,
            fixable: false,
          ),
        ],
      )
      ..healthIssues = const [
        HealthIssue(
          pid: 'ab-1',
          title: 'Long Book',
          mediaType: MediaType.audiobook,
          rules: ['duration-mismatch'],
          detail: HealthIssueDetail(
            headerMs: 3000,
            decodedMs: 6000,
            partIndex: 2,
          ),
        ),
        HealthIssue(
          pid: 'tr-7',
          title: 'Carved Track',
          mediaType: MediaType.music,
          rules: ['duration-mismatch'],
          detail: HealthIssueDetail(
            headerMs: 3240000,
            decodedMs: 3600000,
            wholeFile: true,
          ),
        ),
      ];
    await _pump(tester, appContainer(repo: repo));

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.health('duration-mismatch')),
    );
    await tester.pumpAndSettle();

    expect(find.text('Part 3: header 0:03, audio 0:06'), findsOneWidget);
    expect(
      find.text('Whole file: header 54:00, audio 1:00:00'),
      findsOneWidget,
    );
  });

  testWidgets('a duplicate group says why it was paired and what each side '
      'holds', (tester) async {
    final repo = _repo();
    repo.duplicateGroups = const [
      DuplicateGroup(
        entityType: 'album',
        reason: DuplicateReason.sameAlbumName,
        survivor: DuplicateEntity(pid: 'al-1', name: 'Blue', trackCount: 10),
        losers: [DuplicateEntity(pid: 'al-2', name: 'Blue', trackCount: 1)],
      ),
    ];
    await _pump(tester, appContainer(repo: repo));
    final row = find.bySemanticsIdentifier(SemanticsIds.duplicateGroup('al-1'));
    await tester.ensureVisible(row);
    await tester.pumpAndSettle();
    for (final text in [
      'Blue (10 tracks)',
      'Blue (1 track)',
      'Same title and album artist',
    ]) {
      expect(
        find.descendant(of: row, matching: find.text(text)),
        findsOneWidget,
        reason: text,
      );
    }
  });

  testWidgets('merging duplicates confirms and calls the repository', (
    tester,
  ) async {
    final repo = _repo();
    repo.duplicateGroups = const [
      DuplicateGroup(
        entityType: 'artist',
        reason: DuplicateReason.sameCollationKey,
        survivor: DuplicateEntity(
          pid: 'ar-1',
          name: 'The Cardinal Waves',
          trackCount: 12,
        ),
        losers: [
          DuplicateEntity(pid: 'ar-2', name: 'Cardinal Waves', trackCount: 1),
        ],
      ),
    ];
    await _pump(tester, appContainer(repo: repo));

    final merge = find.bySemanticsIdentifier(
      SemanticsIds.duplicateMerge('ar-1'),
    );
    await tester.ensureVisible(merge);
    await tester.pumpAndSettle();
    await tester.tap(merge);
    await tester.pumpAndSettle();
    await _confirm(tester, 'merge');

    expect(repo.mergeDuplicatesCalls, hasLength(1));
    expect(repo.mergeDuplicatesCalls.single.survivorPid, 'ar-1');
    expect(repo.mergeDuplicatesCalls.single.loserPids, ['ar-2']);
  });

  testWidgets('a file heading two groups names each by its files', (
    tester,
  ) async {
    final repo = _repo();
    UpgradeMember member(String item, String file, String codec, bool best) =>
        UpgradeMember(
          itemPid: item,
          filePid: file,
          title: 'Neon Meridian',
          codec: codec,
          lossless: codec == 'flac',
          best: best,
        );
    repo.upgradeGroups = [
      // The item's own lesser encoding, and another item its recording
      // ties: the same FLAC is best in both.
      UpgradeGroup(
        members: [
          member('tr-1', 'f-flac', 'flac', true),
          member('tr-1', 'f-mp3', 'mp3', false),
        ],
      ),
      UpgradeGroup(
        members: [
          member('tr-1', 'f-flac', 'flac', true),
          member('tr-2', 'f-ogg', 'vorbis', false),
        ],
      ),
    ];
    await _pump(tester, appContainer(repo: repo));

    for (final key in ['f-flac+f-mp3', 'f-flac+f-ogg']) {
      expect(
        find.bySemanticsIdentifier(SemanticsIds.upgradeGroup(key)),
        findsOneWidget,
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.upgradeResolve(key)),
        findsOneWidget,
      );
    }
  });

  testWidgets('resolving an upgrade keeps the best and trashes the rest', (
    tester,
  ) async {
    final repo = _repo();
    repo.upgradeGroups = const [
      UpgradeGroup(
        members: [
          UpgradeMember(
            itemPid: 'tr-flac',
            filePid: 'f-flac',
            title: 'Neon Meridian',
            codec: 'flac',
            lossless: true,
            best: true,
          ),
          UpgradeMember(
            itemPid: 'tr-mp3',
            filePid: 'f-mp3',
            title: 'Neon Meridian',
            codec: 'mp3',
            bitrate: 192,
            lossless: false,
            best: false,
          ),
        ],
      ),
    ];
    await _pump(tester, appContainer(repo: repo));

    expect(find.text('mp3 (192 kbps)'), findsOneWidget);
    final resolve = find.bySemanticsIdentifier(
      SemanticsIds.upgradeResolve('f-flac+f-mp3'),
    );
    await tester.ensureVisible(resolve);
    await tester.pumpAndSettle();
    await tester.tap(resolve);
    await tester.pumpAndSettle();
    await _accept(tester);

    expect(repo.resolveUpgradeCalls, hasLength(1));
    expect(repo.resolveUpgradeCalls.single.keepItemPid, 'tr-flac');
    expect(repo.resolveUpgradeCalls.single.removeItemPids, ['tr-mp3']);
    expect(repo.resolveUpgradeCalls.single.removeFilePids, isEmpty);
  });

  testWidgets('cancelling the resolve dialog sends nothing', (tester) async {
    final repo = _repo();
    repo.upgradeGroups = const [
      UpgradeGroup(
        members: [
          UpgradeMember(
            itemPid: 'tr-flac',
            filePid: 'f-flac',
            title: 'Neon Meridian',
            codec: 'flac',
            lossless: true,
            best: true,
          ),
          UpgradeMember(
            itemPid: 'tr-mp3',
            filePid: 'f-mp3',
            title: 'Neon Meridian',
            codec: 'mp3',
            bitrate: 192,
            lossless: false,
            best: false,
          ),
        ],
      ),
    ];
    await _pump(tester, appContainer(repo: repo));

    final resolve = find.bySemanticsIdentifier(
      SemanticsIds.upgradeResolve('f-flac+f-mp3'),
    );
    await tester.ensureVisible(resolve);
    await tester.pumpAndSettle();
    await tester.tap(resolve);
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmCancel));
    await tester.pumpAndSettle();

    expect(find.byType(AlertDialog), findsNothing);
    expect(repo.resolveUpgradeCalls, isEmpty);
  });

  testWidgets('a resolve refused after some files went lists again', (
    tester,
  ) async {
    UpgradeMember member(String item, String codec, {bool best = false}) =>
        UpgradeMember(
          itemPid: item,
          filePid: 'f-$codec',
          title: 'Neon Meridian',
          codec: codec,
          lossless: codec == 'flac',
          best: best,
        );
    final repo = _repo()
      ..upgradeGroups = [
        UpgradeGroup(
          members: [
            member('tr-flac', 'flac', best: true),
            member('tr-mp3', 'mp3'),
            member('tr-ogg', 'vorbis'),
          ],
        ),
      ]
      // The mp3 went to the trash; the ogg's move did not.
      ..resolveUpgradeRefusal = const WaxDeckApiException(
        code: 'conflict',
        message: '1 of 2 could not be moved to the trash: permission denied',
        statusCode: 409,
      );
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    final resolve = find.bySemanticsIdentifier(
      SemanticsIds.upgradeResolve('f-flac+f-mp3+f-vorbis'),
    );
    await tester.ensureVisible(resolve);
    await tester.pumpAndSettle();
    final reads = repo.listUpgradesCalls;
    await tester.tap(resolve);
    await tester.pumpAndSettle();
    await _accept(tester);

    // The server's own count and reason, not "something changed first".
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      '1 of 2 could not be moved to the trash: permission denied',
    );
    expect(repo.listUpgradesCalls, greaterThan(reads));
    expect(resolve, findsNothing, reason: 'the trashed member is gone');
  });

  testWidgets('a merge refused as stale lists again', (tester) async {
    final repo = _repo()
      ..duplicateGroups = const [
        DuplicateGroup(
          entityType: 'artist',
          reason: DuplicateReason.sameCollationKey,
          survivor: DuplicateEntity(
            pid: 'ar-1',
            name: 'The Cardinal Waves',
            trackCount: 12,
          ),
          losers: [
            DuplicateEntity(pid: 'ar-2', name: 'Cardinal Waves', trackCount: 1),
          ],
        ),
      ];
    final container = appContainer(repo: repo);
    await _pump(tester, container);
    final merge = find.bySemanticsIdentifier(
      SemanticsIds.duplicateMerge('ar-1'),
    );
    await tester.ensureVisible(merge);
    await tester.pumpAndSettle();
    await tester.tap(merge);
    await tester.pumpAndSettle();
    // Merged from another session meanwhile: the group is gone, and the
    // loser with it.
    repo
      ..duplicateGroups = const []
      ..healthError = const WaxDeckApiException(
        code: 'not-found',
        message: 'no artist ar-2',
        statusCode: 404,
      );
    await _confirm(tester, 'merge');

    expect(merge, findsNothing, reason: 'the list was read again');
  });

  testWidgets("resolving one item's lesser encoding names the files", (
    tester,
  ) async {
    final repo = _repo();
    repo.upgradeGroups = const [
      UpgradeGroup(
        members: [
          UpgradeMember(
            itemPid: 'tr-1',
            filePid: 'f-flac',
            title: 'Neon Meridian',
            codec: 'flac',
            sampleRate: 96000,
            bitDepth: 24,
            lossless: true,
            best: true,
          ),
          UpgradeMember(
            itemPid: 'tr-1',
            filePid: 'f-ogg',
            title: 'Neon Meridian',
            codec: 'vorbis',
            bitrate: 192,
            lossless: false,
            best: false,
          ),
        ],
      ),
    ];
    await _pump(tester, appContainer(repo: repo));

    // A lossless keeper says how fine it is.
    expect(find.text('flac (lossless, 96 kHz)'), findsOneWidget);
    expect(find.text('vorbis (192 kbps)'), findsOneWidget);
    final resolve = find.bySemanticsIdentifier(
      SemanticsIds.upgradeResolve('f-flac+f-ogg'),
    );
    await tester.ensureVisible(resolve);
    await tester.pumpAndSettle();
    await tester.tap(resolve);
    await tester.pumpAndSettle();
    await _accept(tester);

    final call = repo.resolveUpgradeCalls.single;
    expect(call.keepItemPid, 'tr-1');
    expect(call.keepFilePid, 'f-flac');
    expect(call.removeFilePids, ['f-ogg']);
    expect(call.removeItemPids, isEmpty);
  });

  testWidgets('two encodings that read alike are told apart by file', (
    tester,
  ) async {
    final repo = _repo();
    repo.upgradeGroups = const [
      UpgradeGroup(
        members: [
          UpgradeMember(
            itemPid: 'tr-1',
            filePid: 'f-a',
            path: '/music/A/one.ogg',
            title: 'Neon Meridian',
            codec: 'vorbis',
            bitrate: 320,
            lossless: false,
            best: true,
          ),
          UpgradeMember(
            itemPid: 'tr-1',
            filePid: 'f-b',
            path: '/music/B/one (1).ogg',
            title: 'Neon Meridian',
            codec: 'vorbis',
            bitrate: 320,
            lossless: false,
            best: false,
          ),
        ],
      ),
    ];
    await _pump(tester, appContainer(repo: repo));

    expect(find.text('vorbis (320 kbps) in one (1).ogg'), findsOneWidget);
  });

  testWidgets('the copies to trash read as one list, the kept one beside it', (
    tester,
  ) async {
    final repo = _repo();
    repo.upgradeGroups = const [
      UpgradeGroup(
        members: [
          UpgradeMember(
            itemPid: 'tr-1',
            filePid: 'f-flac',
            title: 'Neon Meridian',
            codec: 'flac',
            sampleRate: 44100,
            lossless: true,
            best: true,
          ),
          UpgradeMember(
            itemPid: 'tr-1',
            filePid: 'f-mp3',
            title: 'Neon Meridian',
            codec: 'mp3',
            bitrate: 320,
            lossless: false,
            best: false,
          ),
          UpgradeMember(
            itemPid: 'tr-1',
            filePid: 'f-aac',
            title: 'Neon Meridian',
            codec: 'aac',
            bitrate: 256,
            lossless: false,
            best: false,
          ),
          UpgradeMember(
            itemPid: 'tr-1',
            filePid: 'f-wav',
            title: 'Neon Meridian',
            codec: 'wav',
            lossless: false,
            best: false,
          ),
        ],
      ),
    ];
    await _pump(tester, appContainer(repo: repo));

    expect(find.text('flac (lossless, 44.1 kHz)'), findsOneWidget);
    expect(find.text('mp3 (320 kbps), aac (256 kbps), wav'), findsOneWidget);
  });

  testWidgets('a refused upgrades listing says so at once and retries', (
    tester,
  ) async {
    final repo = _repo()
      ..upgradesError = WaxDeckApiException(
        statusCode: 409,
        code: 'conflict',
        message: 'the catalog is busy',
      );
    await _pump(tester, appContainer(repo: repo));

    final retry = find.bySemanticsIdentifier(SemanticsIds.upgradesRetry);
    expect(retry, findsOneWidget);
    final asked = repo.listUpgradesCalls;
    repo.upgradesError = null;
    await tester.ensureVisible(retry);
    await tester.pumpAndSettle();
    await tester.tap(retry);
    await tester.pumpAndSettle();
    expect(repo.listUpgradesCalls, asked + 1);
    expect(retry, findsNothing);
  });

  testWidgets('the path rule previews its moves instead of fixing', (
    tester,
  ) async {
    final repo = _repo()..healthSummary = _pathSummary();
    await _pump(tester, appContainer(repo: repo));
    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthFix('path-mismatch')),
      findsNothing,
      reason: 'the whole library moves from Organize, after a preview',
    );

    await tester.tap(
      find.bySemanticsIdentifier(
        SemanticsIds.healthFixPreview('path-mismatch'),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byType(OrganizeScreen), findsOneWidget);
    expect(repo.previewOrganizeCalls, hasLength(1));
    expect(repo.previewOrganizeCalls.single.itemPids, isNull);
    expect(repo.fixHealthCalls, isEmpty);
  });

  testWidgets('no row offers a move where the install cannot fix the rule', (
    tester,
  ) async {
    _reducedMotion(tester);
    final repo = _repo()
      ..healthSummary = const HealthSummary(
        score: 90,
        totalItems: 10,
        evaluatedItems: 10,
        rules: [
          HealthRuleCount(
            rule: 'path-mismatch',
            label: 'File path does not match the organize profile',
            failing: 3,
            fixable: false,
            fixBlocked: 'no-managed-library',
          ),
        ],
      )
      ..healthIssues = const [
        HealthIssue(
          pid: 'tr-5',
          title: 'Stray',
          mediaType: MediaType.music,
          rules: ['path-mismatch'],
        ),
      ];
    await _pumpIssues(tester, appContainer(repo: repo));
    expect(find.text('Stray'), findsOneWidget);
    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthIssueFix('tr-5')),
      findsNothing,
    );
  });

  testWidgets('the next page of issues is one ghost row in line with them', (
    tester,
  ) async {
    _reducedMotion(tester);
    final repo = _repo()
      ..healthSummary = _pathSummary()
      ..healthIssues = [
        for (var i = 0; i <= HealthIssuesController.pageSize; i++)
          HealthIssue(
            pid: 'tr-$i',
            title: 'Stray $i',
            mediaType: MediaType.music,
            rules: const ['path-mismatch'],
          ),
      ];
    final container = appContainer(repo: repo);
    await _pumpIssues(tester, container);

    final row = tester
        .getTopLeft(
          find.bySemanticsIdentifier(SemanticsIds.healthIssue('tr-0')),
        )
        .dx;
    repo.listHealthIssuesMoreGate = Completer<void>();
    final loading = container
        .read(healthIssuesProvider('path-mismatch').notifier)
        .loadMore();
    await tester.pump();
    await tester.scrollUntilVisible(
      find.byType(SkeletonShapes),
      400,
      scrollable: find.byType(Scrollable).first,
    );

    expect(find.byType(SkeletonShapes), findsOneWidget);
    expect(find.byType(WaxSpinner), findsNothing);
    // The ghost stands where a row stands, edge to edge with it.
    expect(tester.getTopLeft(find.byType(SkeletonShapes)).dx, row);
    repo.listHealthIssuesMoreGate!.complete();
    await loading;
    await tester.pumpAndSettle();
  });

  testWidgets('an issue row moves one item behind a confirmation', (
    tester,
  ) async {
    _reducedMotion(tester);
    final repo = _repo()
      ..healthSummary = _pathSummary()
      ..healthIssues = const [
        HealthIssue(
          pid: 'tr-5',
          title: 'Stray',
          mediaType: MediaType.music,
          rules: ['path-mismatch'],
        ),
      ]
      ..organizePlanResult = const OrganizePlan(
        profile: 'waxbin-native',
        totalActions: 1,
        actions: [
          OrganizeAction(
            itemPid: 'tr-5',
            from: 'stray.flac',
            to: 'Nomad/Wander/01 Stray.flac',
          ),
        ],
      );
    final container = appContainer(repo: repo);
    await _pumpIssues(tester, container);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.healthIssueFix('tr-5')),
    );
    await tester.pumpAndSettle();
    expect(repo.previewOrganizeCalls.single.itemPids, ['tr-5']);
    expect(
      find.text('Move this file where the profile puts it?'),
      findsOneWidget,
    );
    expect(find.text('stray.flac'), findsOneWidget);
    expect(find.text('Nomad/Wander/01 Stray.flac'), findsOneWidget);
    expect(repo.fixHealthCalls, isEmpty, reason: 'nothing moves unconfirmed');

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.healthIssueFixConfirm),
    );
    await tester.pumpAndSettle();
    expect(repo.fixHealthCalls, hasLength(1));
    expect(repo.fixHealthCalls.single.rule, 'path-mismatch');
    expect(repo.fixHealthCalls.single.itemPids, ['tr-5']);
  });

  testWidgets(
    'a move under way takes no second tap, and a cancel moves nothing',
    (tester) async {
      _reducedMotion(tester);
      final repo = _repo()
        ..healthSummary = _pathSummary()
        ..healthIssues = const [
          HealthIssue(
            pid: 'tr-5',
            title: 'Stray',
            mediaType: MediaType.music,
            rules: ['path-mismatch'],
          ),
        ]
        ..previewOrganizeGate = Completer<void>()
        ..organizePlanResult = const OrganizePlan(
          profile: 'waxbin-native',
          totalActions: 1,
          actions: [
            OrganizeAction(
              itemPid: 'tr-5',
              from: 'stray.flac',
              to: 'Nomad/Wander/01 Stray.flac',
            ),
          ],
        );
      await _pumpIssues(tester, appContainer(repo: repo));
      final move = find.bySemanticsIdentifier(
        SemanticsIds.healthIssueFix('tr-5'),
      );
      await tester.tap(move);
      await tester.pump();
      await tester.tap(move);
      await tester.pump();
      expect(repo.previewOrganizeCalls, hasLength(1));

      repo.previewOrganizeGate!.complete();
      await tester.pumpAndSettle();
      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.confirmCancel));
      await tester.pumpAndSettle();
      expect(repo.fixHealthCalls, isEmpty);
      expect(
        find.text('Move this file where the profile puts it?'),
        findsNothing,
      );
    },
  );

  testWidgets('a dry run with nothing to move answered once the screen was '
      'left still says why', (tester) async {
    _reducedMotion(tester);
    final gate = Completer<void>();
    final repo = _repo()
      ..healthSummary = _pathSummary()
      ..healthIssues = const [
        HealthIssue(
          pid: 'tr-5',
          title: 'Stray',
          mediaType: MediaType.music,
          rules: ['path-mismatch'],
        ),
      ]
      ..previewOrganizeGate = gate
      ..organizePlanResult = const OrganizePlan(
        profile: 'waxbin-native',
        totalActions: 0,
      );
    final container = appContainer(repo: repo);
    await _pumpIssues(tester, container);
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.healthIssueFix('tr-5')),
    );
    await tester.pump();
    await leaveScreen(tester, container);
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(
      shellMessageText(container.read(shellMessagesProvider)),
      'This file is already where the profile puts it.',
    );
  });

  testWidgets('an issue whose dry run has nothing to move says why', (
    tester,
  ) async {
    _reducedMotion(tester);
    final repo = _repo()
      ..healthSummary = _pathSummary()
      ..healthIssues = const [
        HealthIssue(
          pid: 'tr-5',
          title: 'Stray',
          mediaType: MediaType.music,
          rules: ['path-mismatch'],
        ),
      ]
      ..organizePlanResult = const OrganizePlan(
        profile: 'waxbin-native',
        totalActions: 0,
      );
    await _pumpIssues(tester, appContainer(repo: repo));
    final move = find.bySemanticsIdentifier(
      SemanticsIds.healthIssueFix('tr-5'),
    );
    await tester.tap(move);
    await tester.pumpAndSettle();
    expect(
      shellMessageText(raisedMessage(tester)),
      'This file is already where the profile puts it.',
    );
    // Left out of the plan because its library went read-only since the
    // sweep, the file is not in place at all.
    repo.organizePlanResult = const OrganizePlan(
      profile: 'waxbin-native',
      totalActions: 0,
      readOnlyLibraries: 1,
    );
    await tester.tap(move);
    await tester.pumpAndSettle();
    expect(
      shellMessageText(raisedMessage(tester)),
      'This file cannot move: The library is read-only',
    );
    expect(repo.fixHealthCalls, isEmpty);
  });

  testWidgets('an issue whose file cannot move says why and moves nothing', (
    tester,
  ) async {
    _reducedMotion(tester);
    final repo = _repo()
      ..healthSummary = _pathSummary()
      ..healthIssues = const [
        HealthIssue(
          pid: 'tr-6',
          title: 'Twin',
          mediaType: MediaType.music,
          rules: ['path-mismatch'],
        ),
      ]
      ..organizePlanResult = const OrganizePlan(
        profile: 'waxbin-native',
        totalActions: 0,
        held: 1,
        holds: [
          OrganizeHold(
            itemPid: 'tr-6',
            from: 'twin.flac',
            to: 'Pair/Doubles/01 Twin.flac',
            code: 'occupied',
            reason: 'Pair/Doubles/01 Twin.flac is taken',
          ),
        ],
      );
    await _pumpIssues(tester, appContainer(repo: repo));
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.healthIssueFix('tr-6')),
    );
    await tester.pumpAndSettle();
    expect(
      shellMessageText(raisedMessage(tester)),
      'This file cannot move: The destination is already taken',
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthIssueFixConfirm),
      findsNothing,
    );
    expect(repo.fixHealthCalls, isEmpty);
  });

  testWidgets('an issue row keeps its node when the rows above it go', (
    tester,
  ) async {
    HealthIssue issue(String name) => HealthIssue(
      pid: 'tr-$name',
      title: name,
      mediaType: MediaType.music,
      rules: const ['path-mismatch'],
    );
    final repo = _repo()
      ..healthSummary = _pathSummary()
      ..healthIssues = [issue('A'), issue('B'), issue('C')];
    final container = appContainer(repo: repo);
    await _pumpIssues(tester, container);
    await expectRowsKeepTheirNodes(
      tester,
      [
        for (final pid in ['tr-B', 'tr-C']) ...[
          SemanticsIds.healthIssue(pid),
          SemanticsIds.healthIssueFix(pid),
        ],
      ],
      () async {
        // The first row's file moved into place, so a refetch leaves it out.
        repo.healthIssues = [issue('B'), issue('C')];
        container.invalidate(healthIssuesProvider('path-mismatch'));
        await tester.pumpAndSettle();
      },
    );
  });

  testWidgets('a listener sees no move on an issue row', (tester) async {
    final repo =
        FakeRepository(
            sessionState: const SessionState(
              authenticated: true,
              user: WaxDeckUser(id: 'us-2', username: 'sam', roles: ['user']),
            ),
          )
          ..healthSummary = _pathSummary()
          ..healthIssues = const [
            HealthIssue(
              pid: 'tr-5',
              title: 'Stray',
              mediaType: MediaType.music,
              rules: ['path-mismatch'],
            ),
          ];
    await _pumpIssues(tester, appContainer(repo: repo));
    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthIssue('tr-5')),
      findsOneWidget,
    );
    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthIssueFix('tr-5')),
      findsNothing,
    );
  });

  testWidgets('the fix confirmation keeps clear of its scrollbar', (
    tester,
  ) async {
    _reducedMotion(tester);
    final repo = _repo()
      ..healthSummary = _pathSummary()
      ..healthIssues = const [
        HealthIssue(
          pid: 'bk-5',
          title: 'Stray',
          mediaType: MediaType.audiobook,
          rules: ['path-mismatch'],
        ),
      ]
      // A book moves as all its parts.
      ..organizePlanResult = OrganizePlan(
        profile: 'waxbin-native',
        totalActions: 20,
        actions: [
          for (var i = 0; i < 20; i++)
            OrganizeAction(
              itemPid: 'bk-5',
              from:
                  '/srv/incoming/a_long_way_round_the_mountain_unabridged_'
                  'read_by_the_author_as_ripped_from_the_discs/disc_one/'
                  'part_${i}_of_the_recording.mp3',
              to:
                  '/srv/audiobooks/Some Author With A Long Name/'
                  'A Long Way Round The Mountain/part $i.mp3',
            ),
        ],
      );
    await _pumpIssues(tester, appContainer(repo: repo));
    tester.view.physicalSize = const Size(1280, 600);
    await tester.pumpAndSettle();
    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.healthIssueFix('bk-5')),
    );
    await tester.pumpAndSettle();
    expect(
      find.bySemanticsIdentifier(SemanticsIds.healthIssueFixConfirm),
      findsOneWidget,
    );
    expectScrollLanesClear(tester, 'the moves');
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));
}

/// A summary whose path rule fails and is fixable.
HealthSummary _pathSummary() => const HealthSummary(
  score: 90,
  totalItems: 10,
  evaluatedItems: 10,
  rules: [
    HealthRuleCount(
      rule: 'path-mismatch',
      label: 'File path does not match the organize profile',
      failing: 3,
      fixable: true,
    ),
  ],
);
