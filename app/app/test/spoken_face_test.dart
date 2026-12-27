import 'dart:async';

import 'package:flutter/rendering.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/explain_error.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/player/spoken_face.dart';
import 'package:waxdeck/src/podcasts/show_screen.dart';
import 'package:waxdeck/src/settings/client_prefs.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'localized_host.dart';
import 'player_host.dart';
import 'routed_host.dart';
import 'sheet_notes.dart';
import 'wax_finders.dart';

const _showPid = 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01';
const _episodePid = 'tr-01JZX5N8QW3F4V9T2B7KDEP0001';
const _bookPid = 'bk-01JZX5N8QW3F4V9T2B7KD3M9R6';

EpisodeDetail _detail({String? notes}) => EpisodeDetail(
  pid: _episodePid,
  mediaType: MediaType.podcast,
  title: 'Pipeweed Economics',
  durationMs: 214000,
  showPid: _showPid,
  publishedAt: DateTime.utc(2026, 7, 1),
  downloaded: true,
  descriptionHtml: notes,
);

ItemSummary _book() => testItem(
  _bookPid,
  mediaType: MediaType.audiobook,
  title: 'There And Back Again',
  artist: 'B. Baggins',
  durationMs: 3600000,
);

void main() {
  group('the podcast face', () {
    testWidgets('names the show above the episode and opens it', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid))
        ..episodesByShow[_showPid] = [testEpisode(_episodePid)];
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(milliseconds: 214000)),
        item: testEpisode(_episodePid),
        host: (player) => routedHost(player),
      );

      final overline = find.bySemanticsIdentifier(SemanticsIds.playerShow);
      expect(overline, findsOneWidget);
      // The episode screen's show link, drawn the same way: one look for
      // one link, and a target a thumb can hit.
      expect(
        tester
            .widget<WaxButton>(waxControl<WaxButton>(SemanticsIds.playerShow))
            .kind,
        WaxButtonKind.inline,
      );
      expect(
        tester.getSize(overline).height,
        greaterThanOrEqualTo(WaxSpace.touchTarget),
      );
      expect(
        tester.getSemantics(overline).label,
        contains('The Prancing Pony Hour'),
      );

      await tester.tap(overline);
      await tester.pumpAndSettle();
      expect(find.byType(ShowScreen), findsOneWidget);
    });

    testWidgets('a long show name keeps to one line, and is spoken whole', (
      tester,
    ) async {
      // The least of the lines over the controls must not outgrow the
      // title under it, which stops at two.
      tester.view.physicalSize = const Size(390, 844);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      const name =
          'The Prancing Pony Hour of Tales Told Late by the Fire at Bree';
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid, title: name))
        ..episodesByShow[_showPid] = [testEpisode(_episodePid, artist: name)];
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(milliseconds: 214000)),
        item: testEpisode(_episodePid, artist: name),
        host: (player) => routedHost(player),
      );

      final overline = find.bySemanticsIdentifier(SemanticsIds.playerShow);
      final line = tester.renderObject<RenderParagraph>(
        find.descendant(of: overline, matching: find.text(name)),
      );
      expect(line.maxLines, 1);
      expect(line.didExceedMaxLines, isTrue);
      expect(tester.getSize(overline).height, WaxSpace.touchTarget);
      expect(tester.getSemantics(overline).label, contains(name));
    });

    testWidgets('names its regions in the reader\'s language', (tester) async {
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid))
        ..episodesByShow[_showPid] = [
          testEpisode(_episodePid, hasTranscript: true),
        ]
        ..episodeDetails[_episodePid] = EpisodeDetail(
          pid: _episodePid,
          mediaType: MediaType.podcast,
          title: 'Pipeweed Economics',
          durationMs: 214000,
          showPid: _showPid,
          publishedAt: DateTime.utc(2026, 7, 1),
          downloaded: true,
          hasTranscript: true,
          descriptionHtml: '<p>What the pipeweed trade was worth.</p>',
          chapters: const <ChapterMark>[
            ChapterMark(index: 0, title: 'Cold open', startMs: 0),
          ],
        );
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(minutes: 4)),
        item: testEpisode(_episodePid, hasTranscript: true),
        host: (player) => localizedHost(player, locale: const Locale('es')),
      );

      for (final label in const ['Capítulos', 'Notas', 'Transcripción']) {
        expect(find.text(label), findsOneWidget, reason: label);
      }
    });

    testWidgets('numbers an untitled chapter in the reader\'s language', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid))
        ..episodesByShow[_showPid] = [testEpisode(_episodePid)]
        ..episodeDetails[_episodePid] = EpisodeDetail(
          pid: _episodePid,
          mediaType: MediaType.podcast,
          title: 'Pipeweed Economics',
          durationMs: 214000,
          showPid: _showPid,
          publishedAt: DateTime.utc(2026, 7, 1),
          downloaded: true,
          chapters: const <ChapterMark>[ChapterMark(index: 0, startMs: 0)],
        );
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(minutes: 4)),
        item: testEpisode(_episodePid),
        host: (player) => localizedHost(player, locale: const Locale('es')),
      );

      expect(find.text('Capítulo 1'), findsWidgets);
      expect(find.text('Chapter 1'), findsNothing);
    });

    testWidgets('offers notes, chapters, and a transcript as regions', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid))
        ..episodesByShow[_showPid] = [
          testEpisode(_episodePid, hasTranscript: true),
        ]
        ..episodeDetails[_episodePid] = EpisodeDetail(
          pid: _episodePid,
          mediaType: MediaType.podcast,
          title: 'Pipeweed Economics',
          durationMs: 214000,
          showPid: _showPid,
          publishedAt: DateTime.utc(2026, 7, 1),
          downloaded: true,
          hasTranscript: true,
          descriptionHtml: '<p>What the pipeweed trade was worth.</p>',
          chapters: const <ChapterMark>[
            ChapterMark(index: 0, title: 'Cold open', startMs: 0),
            ChapterMark(index: 1, title: 'The trade', startMs: 60000),
          ],
        )
        ..transcripts[_episodePid] = const Transcript(
          format: 'vtt',
          cues: <TranscriptCue>[
            TranscriptCue(startMs: 0, text: 'Welcome back.'),
            TranscriptCue(startMs: 12000, text: 'Now, the pipeweed.'),
          ],
        );
      final engine = FakeEngine(
        mediaDuration: const Duration(milliseconds: 214000),
      );
      await pumpPlayer(
        tester,
        repo: repo,
        engine: engine,
        item: testEpisode(_episodePid, hasTranscript: true),
      );

      // Chapters first, because a chaptered episode is one a listener
      // navigates rather than reads about.
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playerChapters),
        findsOneWidget,
      );
      for (final region in const ['chapters', 'notes', 'transcript']) {
        expect(
          find.bySemanticsIdentifier(SemanticsIds.playerRegion(region)),
          findsOneWidget,
          reason: 'the $region region should be offered',
        );
      }

      // A chapter tap seeks; the region is a navigation surface, not a
      // table of contents.
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerChapter(1)),
      );
      await tester.pumpAndSettle();
      expect(engine.position, const Duration(milliseconds: 60000));

      // The transcript follows playback and its cues seek too.
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerRegion('transcript')),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.transcriptCue(1)),
      );
      await tester.pumpAndSettle();
      expect(engine.position, const Duration(milliseconds: 12000));
    });

    testWidgets('the bottom slot holds its height while the episode loads', (
      tester,
    ) async {
      final gate = Completer<void>();
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid))
        ..episodesByShow[_showPid] = [testEpisode(_episodePid)]
        ..episodeDetails[_episodePid] = _detail(notes: '<p>Pipeweed.</p>')
        ..getEpisodeGate = gate;
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(milliseconds: 214000)),
        item: testEpisode(_episodePid),
      );
      final region = find.byType(SpokenBottomRegion);
      final loading = tester.getSize(region);
      expect(loading.height, greaterThan(0));

      gate.complete();
      await tester.pumpAndSettle();
      // Width too: a slot that widens when the panel lands is a resize,
      // which the player reads as the column moving.
      expect(tester.getSize(region), loading);
    });

    testWidgets('several regions keep the slot the load held', (tester) async {
      final gate = Completer<void>();
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid))
        ..episodesByShow[_showPid] = [testEpisode(_episodePid)]
        ..episodeDetails[_episodePid] = EpisodeDetail(
          pid: _episodePid,
          mediaType: MediaType.podcast,
          title: 'Pipeweed Economics',
          durationMs: 214000,
          showPid: _showPid,
          publishedAt: DateTime.utc(2026, 7, 1),
          downloaded: true,
          descriptionHtml: '<p>Pipeweed.</p>',
          chapters: const <ChapterMark>[
            ChapterMark(index: 0, title: 'Cold open', startMs: 0),
          ],
        )
        ..getEpisodeGate = gate;
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(milliseconds: 214000)),
        item: testEpisode(_episodePid),
      );
      final region = find.byType(SpokenBottomRegion);
      final loading = tester.getSize(region).height;

      gate.complete();
      await tester.pumpAndSettle();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playerRegion('notes')),
        findsOneWidget,
      );
      expect(tester.getSize(region).height, loading);
    });

    testWidgets('an episode with nothing to show gives the slot up', (
      tester,
    ) async {
      final gate = Completer<void>();
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid))
        ..episodesByShow[_showPid] = [testEpisode(_episodePid)]
        ..episodeDetails[_episodePid] = _detail()
        ..getEpisodeGate = gate;
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(milliseconds: 214000)),
        item: testEpisode(_episodePid),
      );
      final region = find.byType(SpokenBottomRegion);
      expect(tester.getSize(region).height, greaterThan(0));

      gate.complete();
      await tester.pumpAndSettle();
      expect(tester.getSize(region).height, 0);
    });

    testWidgets('the transcript marks where a paused episode stands', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid))
        ..episodesByShow[_showPid] = [
          testEpisode(_episodePid, hasTranscript: true),
        ]
        ..episodeDetails[_episodePid] = EpisodeDetail(
          pid: _episodePid,
          mediaType: MediaType.podcast,
          title: 'Pipeweed Economics',
          durationMs: 214000,
          showPid: _showPid,
          publishedAt: DateTime.utc(2026, 7, 1),
          downloaded: true,
          hasTranscript: true,
          // Notes as well, so the region opens on those and the
          // transcript is built by the tap below rather than by the
          // player: the whole point is a transcript first drawn while
          // nothing is playing.
          descriptionHtml: '<p>What the pipeweed trade was worth.</p>',
        )
        ..transcripts[_episodePid] = const Transcript(
          format: 'vtt',
          cues: <TranscriptCue>[
            TranscriptCue(startMs: 0, text: 'Welcome back.'),
            TranscriptCue(startMs: 12000, text: 'Now, the pipeweed.'),
          ],
        );
      final engine = FakeEngine(
        mediaDuration: const Duration(milliseconds: 214000),
      );
      final harness = await pumpPlayer(
        tester,
        repo: repo,
        engine: engine,
        item: testEpisode(_episodePid, hasTranscript: true),
      );

      // Stopped where a listener left it, which is where a transcript
      // is most often opened: to read back what was just said.
      engine.advance(const Duration(seconds: 20));
      await harness.container.read(nowPlayingProvider).session!.toggle();
      await tester.pumpAndSettle();
      expect(engine.playing, isFalse);

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerRegion('transcript')),
      );
      await tester.pumpAndSettle();

      // A paused episode produces no position ticks at all, so the
      // highlight has to be placed when the cues arrive rather than on
      // the next one.
      expect(
        tester.getSemantics(
          find.bySemanticsIdentifier(SemanticsIds.transcriptCue(1)),
        ),
        isSemantics(isSelected: true),
      );
    });

    testWidgets('voice boost persists per show and reopens the stream', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid))
        ..episodesByShow[_showPid] = [testEpisode(_episodePid)];
      final engine = FakeEngine(
        mediaDuration: const Duration(milliseconds: 214000),
      );
      await pumpPlayer(
        tester,
        repo: repo,
        engine: engine,
        item: testEpisode(_episodePid),
      );
      final mintsBefore = repo.playInfoCalls.length;

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerVoiceBoost),
      );
      await tester.pumpAndSettle();

      expect(repo.putSubscriptionSettingsCalls, hasLength(1));
      expect(
        repo.putSubscriptionSettingsCalls.single.settings.voiceBoost,
        true,
      );
      // The server applies the boost when it mints the stream, so the
      // toggle is only honest if what is playing is reopened: a fresh
      // play-info is the request that carries it.
      expect(repo.playInfoCalls.length, mintsBefore + 1);
    });

    testWidgets('voice boost spins while its change is in flight', (
      tester,
    ) async {
      final gate = Completer<void>();
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid))
        ..episodesByShow[_showPid] = [testEpisode(_episodePid)]
        ..putSubscriptionSettingsGate = gate;
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(milliseconds: 214000)),
        item: testEpisode(_episodePid),
      );
      final pill = waxControl<WaxPill>(SemanticsIds.playerVoiceBoost);

      await tester.tap(pill);
      await tester.pump();
      // Working, not unavailable, and a second press is not a second
      // round trip.
      expect(tester.widget<WaxPill>(pill).busy, isTrue);
      await tester.tap(pill);
      await tester.pump();
      expect(repo.putSubscriptionSettingsCalls, hasLength(1));

      gate.complete();
      await tester.pumpAndSettle();
      expect(tester.widget<WaxPill>(pill).busy, isFalse);
    });

    testWidgets('voice boost explains itself once, and trimming says nothing', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid))
        ..episodesByShow[_showPid] = [testEpisode(_episodePid)];
      final harness = await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(milliseconds: 214000)),
        item: testEpisode(_episodePid),
      );

      await tester.tap(find.bySemanticsIdentifier(SemanticsIds.playerTrim));
      await tester.pump();
      expect(raisedMessage(tester), isNull);

      expect(harness.container.read(voiceBoostExplainedProvider), isFalse);
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerVoiceBoost),
      );
      await tester.pump();
      expect(
        shellMessageText(raisedMessage(tester)),
        contains('Playback restarts'),
      );

      // Said once and remembered as said: the flag is what stops the
      // second press from repeating it, and it is written before the
      // message so a double press cannot say it twice.
      expect(harness.container.read(voiceBoostExplainedProvider), isTrue);
      await tester.pumpAndSettle();
    });
  });

  group('the book face', () {
    testWidgets('says how far through and how much is left in the '
        'listener\'s language', (tester) async {
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(_bookPid, durationMs: 3600000);
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(hours: 1)),
        item: _book(),
        host: (player) => localizedHost(player, locale: const Locale('es')),
      );

      expect(find.text('0 por ciento, quedan 1 h'), findsOneWidget);
      expect(find.textContaining('percent'), findsNothing);
    });

    testWidgets('spans the chapter by default and the book on request', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(
          _bookPid,
          durationMs: 3600000,
          chapters: const [
            ChapterMark(index: 0, title: 'An Unexpected Party', startMs: 0),
            ChapterMark(index: 1, title: 'Roast Mutton', startMs: 1800000),
          ],
        );
      final harness = await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(hours: 1)),
        item: _book(),
      );

      expect(
        find.bySemanticsIdentifier(SemanticsIds.playerTimeline('chapter')),
        findsOneWidget,
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playerTimeline('book')),
        findsOneWidget,
      );
      // The chapter is what the title block names, whichever bar is
      // drawn.
      expect(find.text('An Unexpected Party'), findsWidgets);
      // And the book's own progress reads beside it either way.
      expect(find.text('0 percent, 1 hr left'), findsOneWidget);

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerTimeline('book')),
      );
      await tester.pumpAndSettle();
      expect(find.text('0 percent, 1 hr left'), findsOneWidget);

      // The choice outlives the face: the next open of the player draws
      // the book again.
      await leaveScreen(tester, harness.container);
      await pumpPlayerInto(tester, harness);
      expect(
        tester.getSemantics(
          find.bySemanticsIdentifier(SemanticsIds.playerTimeline('book')),
        ),
        isSemantics(isSelected: true),
      );
    });

    // A book's bar spans the book, so the envelope under it has to as
    // well: asking for a part would draw one file's shape under a
    // timeline that is not that file's.
    testWidgets('asks for one envelope across the whole book', (tester) async {
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(
          _bookPid,
          durationMs: 3600000,
          chapters: const [
            ChapterMark(index: 0, title: 'An Unexpected Party', startMs: 0),
            ChapterMark(index: 1, title: 'Roast Mutton', startMs: 1800000),
          ],
        )
        ..waveforms['$_bookPid#item'] = Waveform(
          state: 'ready',
          resolution: 8,
          peaks: List<int>.generate(8, (i) => 32 * (i + 1)),
        );
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(hours: 1)),
        item: _book(),
      );

      expect(repo.wholeItemWaveformCalls, <String>[_bookPid]);
      // Once, not once per view: the chapter bar is a slice of the same
      // answer rather than a request of its own.
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerTimeline('book')),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerTimeline('chapter')),
      );
      await tester.pumpAndSettle();
      expect(repo.waveformCalls, <String>[_bookPid]);
    });

    testWidgets('reads zero, not a wrapped clock, before chapter one', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(
          _bookPid,
          durationMs: 3600000,
          // An intro before the first chapter, which is ordinary for a
          // book whose marks came from its own metadata.
          chapters: const [
            ChapterMark(index: 0, title: 'An Unexpected Party', startMs: 5000),
            ChapterMark(index: 1, title: 'Roast Mutton', startMs: 1800000),
          ],
        );
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(hours: 1)),
        item: _book(),
      );

      // At zero the book stands before its own opening chapter, so the
      // chapter-relative position is negative. `formatTimecode` does not
      // draw a negative as one - minus five seconds reads "0:55" - so
      // the bar has to hold the position inside the span it draws.
      expect(find.text('0:55'), findsNothing);
      expect(find.text('0:00'), findsWidgets);
    });

    testWidgets('a chaptered book keeps the slot held while it loads', (
      tester,
    ) async {
      final gate = Completer<void>();
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(
          _bookPid,
          durationMs: 3600000,
          chapters: const [
            ChapterMark(index: 0, title: 'An Unexpected Party', startMs: 0),
          ],
        )
        ..getBookGate = gate;
      final harness = PlayerHarness(
        playbackContainer(
          repo: repo,
          engine: FakeEngine(mediaDuration: const Duration(hours: 1)),
        ),
      );
      harness.play([_book()]);
      await pumpPlayerInto(tester, harness);
      // The session starts only once the book is read, so the face holds
      // the room itself until then.
      final held = tester.getSize(find.byType(SpokenRegionReserve));
      expect(held.height, greaterThan(0));

      gate.complete();
      await tester.pumpAndSettle();
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playerChapter(0)),
        findsOneWidget,
      );
      expect(tester.getSize(find.byType(SpokenBottomRegion)), held);
    });

    testWidgets('a start at its end begins the book again', (tester) async {
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(_bookPid, durationMs: 3600000);
      final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
      await pumpPlayer(
        tester,
        repo: repo,
        engine: engine,
        item: _book(),
        positionMs: 3600000,
      );
      expect(engine.position, Duration.zero);
    });

    testWidgets('lists its chapters with the one playing marked', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(
          _bookPid,
          durationMs: 3600000,
          chapters: const [
            ChapterMark(index: 0, title: 'An Unexpected Party', startMs: 0),
            ChapterMark(index: 1, title: 'Roast Mutton', startMs: 1800000),
          ],
        );
      final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
      await pumpPlayer(tester, repo: repo, engine: engine, item: _book());

      final playing = find.bySemanticsIdentifier(SemanticsIds.playerChapter(0));
      expect(tester.getSemantics(playing).label, contains('playing'));

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerChapter(1)),
      );
      await tester.pumpAndSettle();
      expect(engine.position, const Duration(milliseconds: 1800000));
    });

    testWidgets('a chapter jump the server cannot answer is said, and the '
        'part playing plays on', (tester) async {
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(
          _bookPid,
          durationMs: 3600000,
          partCount: 2,
          chapters: const [
            ChapterMark(index: 0, title: 'An Unexpected Party', startMs: 0),
            ChapterMark(index: 1, title: 'Roast Mutton', startMs: 1860000),
          ],
        );
      final engine = FakeEngine(mediaDuration: const Duration(minutes: 30));
      final harness = await pumpPlayer(
        tester,
        repo: repo,
        engine: engine,
        item: _book(),
      );
      expect(engine.loadedUrl, contains('part=0'));

      // The server goes away, then the listener taps a chapter in the
      // other part. The jump once rethrew into an unawaited call site and
      // died unseen, a dead tap; then it stood the error pane over a part
      // that had never stopped playing. The part plays on, and the jump
      // that could not be had is said.
      const unreachable = WaxDeckApiException(
        code: 'transport',
        message: 'network unreachable',
      );
      repo.playInfoError = unreachable;
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerChapter(1)),
      );
      await tester.pumpAndSettle();

      expect(find.byKey(const Key('player-error')), findsNothing);
      expect(harness.container.read(nowPlayingProvider).session, isNotNull);
      expect(engine.playing, isTrue);
      expect(engine.loadedUrl, contains('part=0'));
      expect(
        shellMessageText(raisedMessage(tester)),
        startsWith("Couldn't jump there."),
      );
      await harness.endPlayback(tester);
      // The final checkpoint reads on the loaded part's timeline, not
      // shifted onto the part that refused to resolve.
      expect(repo.putPlayStateCalls.last.positionMs, lessThan(1800000));
    });

    testWidgets('a jump that could not be had is on the bell until one '
        'lands', (tester) async {
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(
          _bookPid,
          durationMs: 3600000,
          partCount: 2,
          chapters: const [
            ChapterMark(index: 0, title: 'An Unexpected Party', startMs: 0),
            ChapterMark(index: 1, title: 'Roast Mutton', startMs: 1860000),
          ],
        );
      final engine = FakeEngine(mediaDuration: const Duration(minutes: 30));
      final container = playbackContainer(
        repo: repo,
        engine: engine,
        extra: [signedInAccountProvider.overrideWith((ref) => 'us-1')],
      );
      final harness = await pumpPlayer(
        tester,
        repo: repo,
        engine: engine,
        item: _book(),
        container: container,
      );
      final chapter = find.bySemanticsIdentifier(SemanticsIds.playerChapter(1));
      repo.playInfoError = const WaxDeckApiException(
        code: 'transport',
        message: 'network unreachable',
      );
      await tester.tap(chapter);
      await tester.pumpAndSettle();
      expect(reportedOnBell(container), [startsWith("Couldn't jump there.")]);
      expect(container.read(unseenNotificationsProvider), 1);

      repo.playInfoError = null;
      await tester.tap(chapter);
      await tester.pumpAndSettle();
      expect(engine.loadedUrl, contains('part=1'));
      expect(reportedOnBell(container), isEmpty);
      await harness.endPlayback(tester);
    });

    testWidgets('carries the bookmark button, and the sheet is its own', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(_bookPid, durationMs: 3600000);
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(hours: 1)),
        item: _book(),
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarks),
        findsOneWidget,
      );

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarks),
      );
      await tester.pumpAndSettle();
      // The button and the sheet are both in the tree now, so they
      // cannot share a handle: one identifier over two nodes is a spec
      // that resolves to two elements and fails strict rather than
      // retrying.
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarks),
        findsOneWidget,
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarkSheet),
        findsOneWidget,
      );
    });

    testWidgets('the bookmark sheet waits within a short window', (
      tester,
    ) async {
      final gate = Completer<void>();
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(_bookPid, durationMs: 3600000)
        ..listBookmarksGate = gate;
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(hours: 1)),
        item: _book(),
      );
      tester.view.physicalSize = const Size(360, 300);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarks),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 400));

      expect(find.byType(SkeletonShapes), findsOneWidget);
      expect(tester.takeException(), isNull);
      gate.complete();
      await tester.pumpAndSettle();
    });

    testWidgets('the transcript waits within a short window', (tester) async {
      final gate = Completer<void>();
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid))
        ..episodesByShow[_showPid] = [
          testEpisode(_episodePid, hasTranscript: true),
        ]
        ..episodeDetails[_episodePid] = EpisodeDetail(
          pid: _episodePid,
          mediaType: MediaType.podcast,
          title: 'Pipeweed Economics',
          durationMs: 214000,
          showPid: _showPid,
          publishedAt: DateTime.utc(2026, 7, 1),
          downloaded: true,
          hasTranscript: true,
          descriptionHtml: '<p>What the pipeweed trade was worth.</p>',
          chapters: const <ChapterMark>[
            ChapterMark(index: 0, title: 'Cold open', startMs: 0),
          ],
        )
        ..transcripts[_episodePid] = const Transcript(
          format: 'vtt',
          cues: <TranscriptCue>[TranscriptCue(startMs: 0, text: 'Welcome.')],
        )
        ..getTranscriptGate = gate;
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(milliseconds: 214000)),
        item: testEpisode(_episodePid, hasTranscript: true),
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerRegion('transcript')),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 400));
      tester.view.physicalSize = const Size(844, 460);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      await tester.pump();

      expect(find.byType(SkeletonShapes), findsOneWidget);
      expect(tester.takeException(), isNull);
      // The panel is 22% of the window and goes below 100 px, so this is
      // the shortest window that still draws it.
      tester.view.resetPhysicalSize();
      gate.complete();
      await tester.pumpAndSettle();
      expect(find.byType(SkeletonShapes), findsNothing);
    });

    for (final height in const [390.0, 300.0]) {
      testWidgets('a spoken player at ${height.toInt()} px lays out whole', (
        tester,
      ) async {
        tester.view.physicalSize = Size(844, height);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        final repo = FakeRepository()
          ..addSubscription(testShow(_showPid))
          ..episodesByShow[_showPid] = [
            testEpisode(_episodePid, hasTranscript: true),
          ]
          ..episodeDetails[_episodePid] = EpisodeDetail(
            pid: _episodePid,
            mediaType: MediaType.podcast,
            title: 'Pipeweed Economics',
            durationMs: 214000,
            showPid: _showPid,
            publishedAt: DateTime.utc(2026, 7, 1),
            downloaded: true,
            hasTranscript: true,
            descriptionHtml: '<p>What the pipeweed trade was worth.</p>',
          );
        await pumpPlayer(
          tester,
          repo: repo,
          engine: FakeEngine(
            mediaDuration: const Duration(milliseconds: 214000),
          ),
          item: testEpisode(_episodePid, hasTranscript: true),
        );

        // The panel gives way below its floor; the transport and seek stay
        // inside the window and nothing overflows.
        expect(tester.takeException(), isNull);
        final window = Offset.zero & tester.view.physicalSize;
        for (final id in [SemanticsIds.playerToggle, SemanticsIds.playerSeek]) {
          final rect = tester.getRect(find.bySemanticsIdentifier(id));
          expect(window.contains(rect.center), isTrue, reason: id);
        }
      });
    }

    testWidgets('an episode carries none', (tester) async {
      final repo = FakeRepository()
        ..addSubscription(testShow(_showPid))
        ..episodesByShow[_showPid] = [testEpisode(_episodePid)];
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(milliseconds: 214000)),
        item: testEpisode(_episodePid),
      );
      // A bookmark is a place in something long enough to lose your
      // place in, and the endpoints are the book's own.
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarks),
        findsNothing,
      );
    });
  });

  group('bookmarks', () {
    testWidgets('mark where the book stands, list, jump, and delete', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(_bookPid, durationMs: 3600000);
      final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
      await pumpPlayer(tester, repo: repo, engine: engine, item: _book());
      engine.advance(const Duration(minutes: 12));
      await tester.pump();

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarks),
      );
      await tester.pumpAndSettle();
      await tester.enterText(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarkNote),
        'the riddle',
      );
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarkAdd),
      );
      await tester.pumpAndSettle();

      // Where the book stands at the press, not where it stood when the
      // sheet opened.
      expect(repo.createBookmarkCalls, hasLength(1));
      expect(repo.createBookmarkCalls.single.positionMs, 12 * 60 * 1000);
      expect(repo.createBookmarkCalls.single.note, 'the riddle');

      final row = find.bySemanticsIdentifier(SemanticsIds.playerBookmark(0));
      expect(row, findsOneWidget);
      expect(tester.getSemantics(row).label, contains('the riddle'));

      // Jumping closes the sheet and seeks.
      engine.advance(const Duration(minutes: 5));
      await tester.tap(row);
      await tester.pumpAndSettle();
      expect(engine.position, const Duration(minutes: 12));

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarks),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarkDelete(0)),
      );
      await tester.pumpAndSettle();
      expect(repo.deleteBookmarkCalls, hasLength(1));
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmark(0)),
        findsNothing,
      );
    });

    testWidgets('a new mark lands in timeline order, not at the end', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(_bookPid, durationMs: 3600000);
      final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
      await pumpPlayer(tester, repo: repo, engine: engine, item: _book());

      var stood = Duration.zero;
      Future<void> markAt(Duration at) async {
        engine.advance(at - stood);
        stood = at;
        await tester.pump();
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.playerBookmarks),
        );
        await tester.pumpAndSettle();
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.playerBookmarkAdd),
        );
        await tester.pumpAndSettle();
        // Out through the barrier, which is how a listener closes it.
        await tester.tapAt(const Offset(20, 20));
        await tester.pumpAndSettle();
      }

      // Later first, then earlier: the placement has to sort rather
      // than append, or a mark made out of order reads at the bottom of
      // a list the server would have returned it at the top of.
      await markAt(const Duration(minutes: 30));
      await markAt(const Duration(minutes: 5));

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarks),
      );
      await tester.pumpAndSettle();
      expect(
        tester
            .getSemantics(
              find.bySemanticsIdentifier(SemanticsIds.playerBookmark(0)),
            )
            .label,
        contains('5:00'),
      );
    });

    testWidgets('a mark made before the first read lands survives it', (
      tester,
    ) async {
      final repo = _SlowListRepo()
        ..books[_bookPid] = testBook(_bookPid, durationMs: 3600000);
      final engine = FakeEngine(mediaDuration: const Duration(hours: 1));
      await pumpPlayer(tester, repo: repo, engine: engine, item: _book());

      // The button is drawn while the listing is still in flight, so a
      // quick tap-and-mark reaches the controller first. Pumped by hand
      // rather than settled: the sheet is showing a spinner for the
      // read this test is deliberately holding open, and settling waits
      // for a spinner that never stops.
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarks),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 400));
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarkAdd),
      );
      await tester.pump();

      // The read was issued before the mark existed and cannot carry
      // it; letting it answer must not take the mark back off screen.
      // The mark itself waits for that read rather than racing it, so
      // nothing has been created yet at this point.
      expect(repo.createBookmarkCalls, isEmpty);
      repo.listGate.complete();
      await tester.pumpAndSettle();

      expect(repo.createBookmarkCalls, hasLength(1));
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmark(0)),
        findsOneWidget,
      );
    });

    testWidgets('a sheet dismissed mid-flight does not touch its field', (
      tester,
    ) async {
      final repo = _SlowCreateRepo()
        ..books[_bookPid] = testBook(_bookPid, durationMs: 3600000);
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(hours: 1)),
        item: _book(),
      );

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarks),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarkAdd),
      );
      await tester.pump();

      // Out through the barrier while the mark is still in flight: the
      // sheet's state disposes its controller on the way.
      await tester.tapAt(const Offset(20, 20));
      await tester.pumpAndSettle();

      repo.createGate.complete();
      await tester.pumpAndSettle();
      // Clearing a disposed controller throws where the field is simply
      // no longer there to clear.
      expect(tester.takeException(), isNull);
    });

    testWidgets('a refused mark says why rather than appearing to land', (
      tester,
    ) async {
      final repo = FakeRepository()
        ..books[_bookPid] = testBook(_bookPid, durationMs: 3600000)
        ..createBookmarkError = const WaxDeckApiException(
          code: 'invalid-request',
          message: 'this book already holds as many bookmarks as it can',
          statusCode: 400,
        );
      await pumpPlayer(
        tester,
        repo: repo,
        engine: FakeEngine(mediaDuration: const Duration(hours: 1)),
        item: _book(),
      );

      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarks),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmarkAdd),
      );
      await tester.pumpAndSettle();

      // In the sheet, which is over the bar.
      expectSaidIn(
        tester,
        find.byType(BottomSheet),
        explainRefusal(AppLocalizationsEn(), repo.createBookmarkError!),
      );
      expect(
        find.bySemanticsIdentifier(SemanticsIds.playerBookmark(0)),
        findsNothing,
      );
    });
  });
}

/// A repository whose bookmark listing is held open, so a test can act
/// while the first read is still in flight.
///
/// The answer is taken when the read is issued rather than when it
/// lands, which is what a real round trip does and what makes a
/// held-open read genuinely stale: a fake that re-read on the way out
/// would answer with whatever was created in the meantime and would
/// pass whether or not the race was handled.
class _SlowListRepo extends FakeRepository {
  final listGate = Completer<void>();

  @override
  Future<List<Bookmark>> listBookmarks(String pid) async {
    final answer = await super.listBookmarks(pid);
    await listGate.future;
    return answer;
  }
}

/// The same for the create, so a test can leave the sheet mid-flight.
class _SlowCreateRepo extends FakeRepository {
  final createGate = Completer<void>();

  @override
  Future<Bookmark> createBookmark(
    String pid,
    int positionMs, {
    String? note,
    String? id,
  }) async {
    await createGate.future;
    return super.createBookmark(pid, positionMs, note: note, id: id);
  }
}
