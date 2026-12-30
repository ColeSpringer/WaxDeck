import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/l10n/explain_error.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/player/play_progress.dart';
import 'package:waxdeck/src/podcasts/mark_older_played_dialog.dart';
import 'package:waxdeck/src/podcasts/show_screen.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'left_page.dart';
import 'app_host.dart';
import 'fakes.dart';
import 'player_host.dart';
import 'sheet_notes.dart';
import 'scroll_lane.dart';

const showPid = 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01';

/// A show with a backlog: old enough for every preset to take them.
FakeRepository _repo({int episodes = 8}) {
  final repo = FakeRepository()..addSubscription(testShow(showPid));
  repo.episodesByShow[showPid] = <EpisodeSummary>[
    for (var i = 0; i < episodes; i++)
      testEpisode(
        'tr-ep$i',
        showPid: showPid,
        title: 'Episode $i',
        // Newest first, as the listing answers.
        publishedAt: DateTime.utc(2026, 1, episodes - i),
      ),
  ];
  return repo;
}

Future<ProviderContainer> _open(
  WidgetTester tester,
  FakeRepository repo,
) async {
  tester.view.physicalSize = const Size(900, 1800);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final container = await pumpApp(
    tester,
    const ShowScreen(pid: showPid),
    container: appContainer(repo: repo),
  );

  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.showOverflow));
  await tester.pumpAndSettle();
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.markOlderPlayed));
  await tester.pumpAndSettle();
  expect(find.byType(MarkOlderPlayedDialog), findsOneWidget);
  return container;
}

void main() {
  testWidgets('an episode that could not be marked is settled by the run that '
      'marks it', (tester) async {
    final container = await _open(tester, _repo(episodes: 2));
    keepProblems(container, ShellChannel.episodes, [
      'played:tr-ep0',
      'played:tr-ep1',
    ]);
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.markOlderConfirm));
    await tester.pumpAndSettle();
    expect(bellRows(container), isEmpty);
  });

  testWidgets('an episode of the backlog that is playing keeps its mark', (
    tester,
  ) async {
    final repo = _repo(episodes: 2);
    final container = await _open(tester, repo);
    final playing = repo.episodesByShow[showPid]!.first;
    container.read(nowPlayingProvider.notifier).play([
      playing,
    ], source: playedAlone(playing));
    await tester.pumpAndSettle();
    final engine = container.read(audioEngineProvider) as FakeEngine
      ..advance(const Duration(seconds: 40));
    await tester.pump();

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.markOlderConfirm));
    await tester.pumpAndSettle();
    await engine.pause();
    await tester.pumpAndSettle();

    expect(repo.playPositions[playing.pid], 214000);
  });

  // A YouTube show's videos past its first lookups are dated by the age
  // their list states, which is enough to go by. One without any is left.
  testWidgets('a video dated by its age is marked, one without a date is not', (
    tester,
  ) async {
    DateTime ago(int days) => DateTime.now().subtract(Duration(days: days));
    final repo = FakeRepository()..addSubscription(testShow(showPid));
    repo.episodesByShow[showPid] = <EpisodeSummary>[
      testEpisode('tr-new', showPid: showPid, publishedAt: ago(2)),
      for (final (pid, days, precision) in const [
        ('tr-weeks', 16, DatePrecision.week),
        ('tr-months', 70, DatePrecision.month),
        ('tr-years', 800, DatePrecision.year),
      ])
        testEpisode(
          pid,
          showPid: showPid,
          publishedAt: ago(days),
          precision: precision,
        ),
      testEpisode('tr-undated', showPid: showPid, dated: false),
    ];
    await _open(tester, repo);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.markOlderConfirm));
    await tester.pumpAndSettle();

    expect(repo.putPlayStateCalls.map((c) => c.pid), ['tr-years', 'tr-months']);
    expect(
      shellMessageText(raisedMessage(tester)),
      '2 episodes marked as played\n1 has no date and was left',
    );
  });

  testWidgets('every episode takes the undated ones too', (tester) async {
    final repo = FakeRepository()..addSubscription(testShow(showPid));
    repo.episodesByShow[showPid] = <EpisodeSummary>[
      testEpisode('tr-new', showPid: showPid, publishedAt: DateTime.now()),
      testEpisode('tr-under', showPid: showPid, dated: false),
    ];
    await _open(tester, repo);

    await tester.tap(
      find.bySemanticsIdentifier(SemanticsIds.markOlderPreset('all')),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.markOlderConfirm));
    await tester.pumpAndSettle();

    expect(repo.putPlayStateCalls.map((c) => c.pid), ['tr-under', 'tr-new']);
    expect(
      shellMessageText(raisedMessage(tester)),
      '2 episodes marked as played',
    );
  });

  testWidgets('marking a backlog played walks it oldest first', (tester) async {
    final repo = _repo(episodes: 4);
    await _open(tester, repo);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.markOlderConfirm));
    await tester.pumpAndSettle();

    // Every episode, at its own duration: played is derived from the
    // position reached, so there is no flag to set.
    expect(repo.putPlayStateCalls, hasLength(4));
    for (final call in repo.putPlayStateCalls) {
      expect(call.positionMs, 214000);
    }
    expect(find.byType(MarkOlderPlayedDialog), findsNothing);
    expect(
      shellMessageText(raisedMessage(tester)),
      '4 episodes marked as played',
    );
  });

  // The dialog stays up over the bar, so what stopped it is said in it.
  for (final read in <bool>[false, true]) {
    testWidgets('a run stopped by a ${read ? 'read' : 'write'} that fails says '
        'why in the dialog', (tester) async {
      const failure = WaxDeckApiException(code: 'internal', message: 'boom');
      final repo = _repo(episodes: 4);
      await _open(tester, repo);
      if (read) {
        repo.listError = failure;
      } else {
        repo.putPlayStateError = failure;
      }
      final confirm = find.bySemanticsIdentifier(SemanticsIds.markOlderConfirm);

      await tester.tap(confirm);
      await tester.pumpAndSettle();

      final en = AppLocalizationsEn();
      final why = explainError(en, failure);
      final said = read
          ? en.podcastBacklogReadError(why)
          : en.podcastMarkOlderStopped(0, why);
      expectSaidIn(tester, find.byType(MarkOlderPlayedDialog), said);
      // A run cut short still owes the rest once the dialog has closed.
      expect(shellMessageText(raisedMessage(tester)), read ? isNull : said);

      // Cleared as the next try starts.
      repo
        ..listError = null
        ..putPlayStateError = null
        ..putPlayStateGate = Completer<void>();
      await tester.tap(confirm);
      await tester.pump();
      expect(find.text(said), findsNothing);
      repo.putPlayStateGate!.complete();
      await tester.pumpAndSettle();
    });
  }

  testWidgets('stopping mid-run closes the dialog and nothing else', (
    tester,
  ) async {
    // The race this pins: Stop dismisses the dialog, and the checkpoint
    // already in flight lands during the dismissal animation, while the
    // State is still mounted. A run that then popped on its own way out
    // would pop the show screen out from under the visitor.
    final repo = _repo();
    final gate = Completer<void>();
    repo.putPlayStateGate = gate;
    await _open(tester, repo);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.markOlderConfirm));
    await tester.pump();

    await tester.tap(find.text('Stop'));
    await tester.pump();
    // The write lands inside the dismissal window.
    gate.complete();
    await tester.pumpAndSettle();

    expect(find.byType(MarkOlderPlayedDialog), findsNothing);
    expect(
      find.byType(ShowScreen),
      findsOneWidget,
      reason: 'stopping must close the dialog, not the screen under it',
    );
  });

  testWidgets('dismissed by its scrim as the run ends closes the dialog and '
      'nothing else', (tester) async {
    // The same window with neither Stop nor dispose having run: the run's
    // last checkpoint lands while the scrim's dismissal is under way.
    final repo = _repo(episodes: 1);
    final gate = Completer<void>();
    repo.putPlayStateGate = gate;
    tester.view.physicalSize = const Size(900, 1800);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(
      tester,
      const ShowScreen(pid: showPid),
      container: appContainer(repo: repo),
      pushed: true,
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.showOverflow));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.markOlderPlayed));
    await tester.pumpAndSettle();
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.markOlderConfirm));
    await tester.pump();

    await tester.tapAt(const Offset(4, 4));
    await tester.pump();
    gate.complete();
    await tester.pumpAndSettle();

    expect(tester.takeException(), isNull);
    expect(find.byType(MarkOlderPlayedDialog), findsNothing);
    expect(find.byType(ShowScreen), findsOneWidget);
  });

  testWidgets('what a stopped run already wrote still reaches the screen', (
    tester,
  ) async {
    // The listing and the positions beside it are stale the moment a
    // checkpoint lands, whether or not anybody is still looking at the
    // dialog that wrote it.
    final repo = _repo();
    final gate = Completer<void>();
    repo.putPlayStateGate = gate;
    final container = await _open(tester, repo);

    // Something is watching the progress read, as the show's list is.
    final key = playPidsKey(<String>['tr-ep7']);
    await container.read(playProgressProvider(key).future);
    final before = container.read(playProgressProvider(key));

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.markOlderConfirm));
    await tester.pump();
    await tester.tap(find.text('Stop'));
    await tester.pump();
    gate.complete();
    await tester.pumpAndSettle();

    expect(repo.putPlayStateCalls, isNotEmpty);
    expect(
      identical(container.read(playProgressProvider(key)), before),
      isFalse,
      reason: 'a cancelled run still invalidates what it wrote past',
    );
  });

  testWidgets('mark older played keeps clear of its scrollbar', (tester) async {
    final repo = _repo();
    await _open(tester, repo);
    tester.view.physicalSize = const Size(1280, 600);
    repo.putPlayStateError = const WaxDeckApiException(
      code: 'internal',
      message: 'boom',
    );
    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.markOlderConfirm));
    await tester.pumpAndSettle();
    expectScrollLanesClear(tester, 'the choices and why it stopped');
  }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

  testWidgets('the progress of a run comes at the foot and moves nothing', (
    tester,
  ) async {
    final repo = _repo();
    final gate = Completer<void>();
    repo.putPlayStateGate = gate;
    await _open(tester, repo);
    final choice = find.bySemanticsIdentifier(
      SemanticsIds.markOlderPreset('month'),
    );
    final before = tester.getTopLeft(choice);

    await tester.tap(find.bySemanticsIdentifier(SemanticsIds.markOlderConfirm));
    await tester.pump();
    await tester.pump();
    expect(find.byType(WaxProgressBar), findsOneWidget);
    expect(tester.getTopLeft(choice), before);
    gate.complete();
    await tester.pumpAndSettle();
  });
}
