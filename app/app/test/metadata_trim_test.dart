import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/l10n/explain_error.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_en.dart';
import 'package:waxdeck/src/l10n/gen/app_localizations_es.dart';
import 'package:waxdeck/src/metadata/metadata_form.dart';
import 'package:waxdeck/src/metadata/metadata_screen.dart';
import 'package:waxdeck/src/player/now_playing_controller.dart';
import 'package:waxdeck/src/providers.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/sheet_note.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player/waxdeck_player.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'fakes.dart';
import 'player_host.dart';
import 'wax_finders.dart';

/// The editor's section that gives a track a start and an end inside its
/// file: what is staged, what is sent, and the seconds of it played before
/// either.
final _l10n = AppLocalizationsEn();

/// A track whose file runs four minutes, one second.
const _fileMs = 241000;

FakeRepository _repo({
  ItemTrim? trim,
  MediaType mediaType = MediaType.music,
  String pid = 'tr-1',
}) {
  final repo = FakeRepository(
    items: [
      ItemSummary(
        pid: pid,
        mediaType: mediaType,
        title: 'Salt Harbour',
        durationMs: trim == null ? _fileMs : trim.endMs - trim.startMs,
        spanStartMs: trim?.startMs,
        spanEndMs: trim?.endMs,
      ),
    ],
  );
  repo.itemFieldsByPid[pid] = {'title': 'Salt Harbour', 'artist': 'Nightjar'};
  repo.itemFileDurations[pid] = _fileMs;
  if (trim != null) repo.itemTrims[pid] = trim;
  return repo;
}

/// The editor of the track, with the app's own [engine] and every engine a
/// preview made, newest last.
class _Editor {
  _Editor(this.repo, {FakeEngine? engine}) : engine = engine ?? FakeEngine() {
    container = appContainer(
      repo: repo,
      engine: this.engine,
      extra: [
        sideEngineProvider.overrideWithValue(() {
          final made = FakeEngine()..failNextLoad = failLoads;
          made.loadRefusal = loadRefusal;
          if (loadRefusal != null) made.loadFault = MediaFault.transport;
          previews.add(made);
          return made;
        }),
      ],
    );
  }

  final FakeRepository repo;
  final FakeEngine engine;
  final previews = <FakeEngine>[];
  late final ProviderContainer container;
  bool failLoads = false;
  StreamRefusal? loadRefusal;

  Future<void> show(
    WidgetTester tester, {
    String pid = 'tr-1',
    Size size = const Size(800, 3000),
  }) async {
    tester.view.physicalSize = size;
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await pumpApp(
      tester,
      ValueListenableBuilder<bool>(
        valueListenable: inSight,
        builder: (context, shown, screen) =>
            TickerMode(enabled: shown, child: screen!),
        child: MetadataScreen(pid: pid),
      ),
      container: container,
      routed: false,
    );
  }

  /// Whether the editor's section is the one shown, as the shell says it.
  final inSight = ValueNotifier(true);
}

Finder _id(String id) => find.bySemanticsIdentifier(id);

String _text(WidgetTester tester, String id) => tester
    .widget<EditableText>(
      find.descendant(of: _id(id), matching: find.byType(EditableText)),
    )
    .controller
    .text;

Future<void> _tap(WidgetTester tester, String id) async {
  await tester.ensureVisible(_id(id));
  await tester.pumpAndSettle();
  await tester.tap(_id(id));
  await tester.pumpAndSettle();
}

Future<void> _type(WidgetTester tester, String id, String text) async {
  await tester.enterText(_id(id), text);
  await tester.pumpAndSettle();
}

WaxButton _button(WidgetTester tester, String id) =>
    tester.widget<WaxButton>(waxControl<WaxButton>(id));

WaxTrimBar _bar(WidgetTester tester) =>
    tester.widget<WaxTrimBar>(find.byType(WaxTrimBar));

void main() {
  test('a time keeps its fraction and reads back as it was', () {
    for (final (ms, text) in [
      (0, '0:00'),
      (12000, '0:12'),
      (12340, '0:12.34'),
      (12005, '0:12.005'),
      (61500, '1:01.5'),
      (3723450, '1:02:03.45'),
    ]) {
      expect(formatTimecodeMs(ms), text);
      expect(parseTimecodeMs(text), ms);
    }
  });

  group('the section', () {
    testWidgets('is folded for a track that plays its whole file', (
      tester,
    ) async {
      await _Editor(_repo()).show(tester);
      expect(find.text(_l10n.metadataTrimTitle), findsOneWidget);
      expect(find.text(_l10n.metadataTrimIntro), findsOneWidget);
      expect(find.byType(WaxTrimBar), findsNothing);

      await _tap(tester, SemanticsIds.metadataTrimOpen);
      expect(find.byType(WaxTrimBar), findsOneWidget);
      expect(_text(tester, SemanticsIds.metadataTrimStart), '0:00');
      expect(_text(tester, SemanticsIds.metadataTrimEnd), '');
      expect(
        _button(tester, SemanticsIds.metadataSave).onPressed,
        isNull,
        reason: 'opening it is no change',
      );
    });

    testWidgets('is open for a trimmed one', (tester) async {
      final editor = _Editor(
        _repo(trim: const ItemTrim(startMs: 12340, endMs: 226340)),
      );
      await editor.show(tester);
      expect(_text(tester, SemanticsIds.metadataTrimStart), '0:12.34');
      expect(_text(tester, SemanticsIds.metadataTrimEnd), '3:46.34');
      expect(_bar(tester).start, const Duration(milliseconds: 12340));
      expect(_bar(tester).end, const Duration(milliseconds: 226340));
    });

    testWidgets('draws the whole file, and a plain bar where it has no '
        'waveform', (tester) async {
      final repo = _repo(trim: const ItemTrim(startMs: 12340, endMs: 226340))
        ..waveforms['tr-1'] = const Waveform(state: 'ready', peaks: [1, 1])
        ..waveforms['tr-1#file'] = const Waveform(
          state: 'ready',
          peaks: [25, 100, 50],
        );
      await _Editor(repo).show(tester);
      expect(_bar(tester).peaks, [0.25, 1, 0.5]);

      await tester.pumpWidget(const SizedBox());
      repo.waveformError = const WaxDeckApiException(
        code: 'not-found',
        message: 'no',
      );
      await _Editor(repo).show(tester);
      expect(_bar(tester).peaks, isNull);
    });

    for (final (what, mediaType, pid, cue) in [
      ('a track of a cue rip', MediaType.music, 'tr-1', true),
      ('an audiobook', MediaType.audiobook, 'bk-1', false),
    ]) {
      testWidgets('is not there for $what', (tester) async {
        final repo = _repo(mediaType: mediaType, pid: pid);
        if (cue) repo.virtualTrackPids.add(pid);
        await _Editor(repo).show(tester, pid: pid);
        expect(find.text(_l10n.metadataTrimTitle), findsNothing);
      });
    }

    for (final (name, size) in [
      ('a phone', const Size(360, 3600)),
      ('a desktop', const Size(1280, 2400)),
    ]) {
      testWidgets('on $name has the bar as wide as its column and the times '
          'side by side', (tester) async {
        await _Editor(
          _repo(trim: const ItemTrim(startMs: 12340, endMs: 226340)),
        ).show(tester, size: size);
        final bar = tester.getRect(find.byType(WaxTrimBar));
        Rect field(String id) => tester.getRect(waxControl<WaxTextField>(id));
        final start = field(SemanticsIds.metadataTrimStart);
        final end = field(SemanticsIds.metadataTrimEnd);
        final title = field(SemanticsIds.metadataField('title'));
        expect(bar.left, title.left);
        expect(start.top, end.top);
        expect(start.right, lessThan(end.left));
        expect(end.right, lessThanOrEqualTo(bar.right));
        expect(bar.width, name == 'a phone' ? 328 : greaterThan(500));
      });
    }
  });

  group('a trim is staged', () {
    testWidgets('by typing, and saved with the rest of the form', (
      tester,
    ) async {
      final editor = _Editor(_repo());
      await editor.show(tester);
      await _tap(tester, SemanticsIds.metadataTrimOpen);
      await _type(tester, SemanticsIds.metadataTrimStart, '12.34');
      await _type(tester, SemanticsIds.metadataTrimEnd, '3:46.34');
      await _type(tester, SemanticsIds.metadataField('title'), 'Salt');
      expect(
        _button(tester, SemanticsIds.metadataSave).label,
        _l10n.metadataSaveChanges(2),
      );
      await _tap(tester, SemanticsIds.metadataSave);

      final commit = editor.repo.commitCalls.single.commit;
      expect(commit.fields, {'title': 'Salt'});
      expect(commit.trim!.startMs, 12340);
      expect(commit.trim!.endMs, 226340);
      expect(_button(tester, SemanticsIds.metadataSave).onPressed, isNull);
      expect(find.text(_l10n.metadataLength('3:34')), findsOneWidget);
    });

    testWidgets('with no end up to the end of the file', (tester) async {
      final editor = _Editor(_repo());
      await editor.show(tester);
      await _tap(tester, SemanticsIds.metadataTrimOpen);
      await _type(tester, SemanticsIds.metadataTrimStart, '12');
      await _tap(tester, SemanticsIds.metadataSave);
      expect(editor.repo.setItemTrimCalls, [
        (pid: 'tr-1', startMs: 12000, endMs: 0),
      ]);
      expect(_text(tester, SemanticsIds.metadataTrimEnd), '');
      expect(_button(tester, SemanticsIds.metadataSave).onPressed, isNull);
    });

    testWidgets('by dragging a handle and by its keys', (tester) async {
      final editor = _Editor(_repo());
      await editor.show(tester);
      await _tap(tester, SemanticsIds.metadataTrimOpen);
      final bar = tester.getRect(find.byType(WaxTrimBar));
      final track = bar.width - 48;
      // From the handle on the file's edge to a tenth of the way in.
      await tester.dragFrom(
        Offset(bar.left + 24, bar.center.dy),
        Offset(track / 10, 0),
      );
      await tester.pumpAndSettle();
      expect(_text(tester, SemanticsIds.metadataTrimStart), '0:24.1');

      await tester.sendKeyEvent(LogicalKeyboardKey.arrowRight);
      await tester.pumpAndSettle();
      expect(_text(tester, SemanticsIds.metadataTrimStart), '0:25.1');

      await _tap(tester, SemanticsIds.metadataSave);
      expect(editor.repo.setItemTrimCalls.single.startMs, 25100);
    });

    testWidgets('a time that is being typed is kept through a refetch', (
      tester,
    ) async {
      final editor = _Editor(
        _repo(trim: const ItemTrim(startMs: 12340, endMs: 226340)),
      );
      await editor.show(tester);
      await _type(tester, SemanticsIds.metadataTrimStart, '14');
      await _tap(tester, SemanticsIds.fieldLock('title'));
      expect(_text(tester, SemanticsIds.metadataTrimStart), '14');
      expect(_text(tester, SemanticsIds.metadataTrimEnd), '3:46.34');
    });

    for (final (why, start, end, said) in [
      ('a time that is none', 'later', '', _l10n.metadataTrimUnreadInvalid),
      (
        'an end before the start',
        '2:00',
        '1:00',
        _l10n.metadataTrimEmptyInvalid,
      ),
      (
        'an end past the file',
        '0:12',
        '4:02',
        _l10n.metadataTrimOutsideInvalid('4:01'),
      ),
      (
        'a start past the file',
        '5:00',
        '',
        _l10n.metadataTrimOutsideInvalid('4:01'),
      ),
    ]) {
      testWidgets('not for $why, which is said and holds it back', (
        tester,
      ) async {
        final editor = _Editor(_repo());
        await editor.show(tester);
        await _tap(tester, SemanticsIds.metadataTrimOpen);
        await _type(tester, SemanticsIds.metadataTrimStart, start);
        await _type(tester, SemanticsIds.metadataTrimEnd, end);
        expect(find.text(said), findsOneWidget);
        expect(_button(tester, SemanticsIds.metadataSave).onPressed, isNull);
        expect(
          _button(tester, SemanticsIds.metadataTrimPreviewStart).onPressed,
          isNull,
        );

        // The rest of the form still saves, without it.
        await _type(tester, SemanticsIds.metadataField('title'), 'Salt');
        await _tap(tester, SemanticsIds.metadataSave);
        expect(editor.repo.commitCalls.single.commit.trim, isNull);
        expect(editor.repo.itemFieldsByPid['tr-1']?['title'], 'Salt');
        expect(_text(tester, SemanticsIds.metadataTrimStart), start);
      });
    }

    testWidgets('as the whole file, which takes it off', (tester) async {
      final editor = _Editor(
        _repo(trim: const ItemTrim(startMs: 12340, endMs: 226340)),
      );
      await editor.show(tester);
      await _tap(tester, SemanticsIds.metadataTrimClear);
      expect(_text(tester, SemanticsIds.metadataTrimStart), '0:00');
      expect(_text(tester, SemanticsIds.metadataTrimEnd), '');
      await _tap(tester, SemanticsIds.metadataSave);
      expect(editor.repo.setItemTrimCalls, [
        (pid: 'tr-1', startMs: 0, endMs: 0),
      ]);
      expect(_button(tester, SemanticsIds.metadataSave).onPressed, isNull);
      expect(find.byType(WaxTrimBar), findsOneWidget, reason: 'still open');
    });

    testWidgets('beside lyrics, which then read by the new start', (
      tester,
    ) async {
      final editor = _Editor(_repo());
      editor.repo.onItemTrimmed = () =>
          editor.repo.lyricsByPid['tr-1'] = const LyricsState(
            source: 'manual',
            synced: true,
            lrc: '[00:08.00] Salt in the air',
          );
      await editor.show(tester);
      await _tap(tester, SemanticsIds.metadataTrimOpen);
      await _type(tester, SemanticsIds.metadataTrimStart, '12');
      await _type(
        tester,
        SemanticsIds.lyricsField,
        '[00:20.00] Salt in the air',
      );
      await _tap(tester, SemanticsIds.metadataSave);

      final commit = editor.repo.commitCalls.single.commit;
      expect(commit.lyrics!.lrc, '[00:20.00] Salt in the air');
      expect(
        _text(tester, SemanticsIds.lyricsField),
        '[00:08.00] Salt in the air',
      );
      expect(_button(tester, SemanticsIds.metadataSave).onPressed, isNull);
    });

    testWidgets('last where the parts go one by one', (tester) async {
      final editor = _Editor(_repo());
      editor.repo.commitError = const WaxDeckApiException(
        code: 'transport',
        message: '404 page not found',
        statusCode: 404,
      );
      await editor.show(tester);
      await _tap(tester, SemanticsIds.metadataTrimOpen);
      await _type(tester, SemanticsIds.metadataTrimStart, '12');
      await _tap(tester, SemanticsIds.metadataSave);
      expect(editor.repo.setItemTrimCalls, [
        (pid: 'tr-1', startMs: 12000, endMs: 0),
      ]);
    });
  });

  group('a refusal of it', () {
    final worded = {
      ('invalid-request', 'trim-book'): (_l10n.errorTrimBook),
      ('invalid-request', 'trim-episode'): (_l10n.errorTrimEpisode),
      ('invalid-request', 'trim-cue-track'): (_l10n.errorTrimCueTrack),
      ('invalid-request', 'trim-empty'): (_l10n.errorTrimEmpty),
      ('invalid-request', 'trim-outside'): (_l10n.errorTrimOutside),
      ('conflict', 'trim-no-file'): (_l10n.errorTrimNoFile),
      ('conflict', 'trim-unmeasured'): (_l10n.errorTrimUnmeasured),
    };
    test('is worded by its reason, in both languages', () {
      final es = AppLocalizationsEs();
      for (final MapEntry(key: (code, reason), value: said) in worded.entries) {
        final error = WaxDeckApiException(
          code: code,
          message: 'the server said $reason',
          params: {'reason': reason},
        );
        expect(explainRefusal(_l10n, error), said);
        expect(explainError(_l10n, error), said);
        expect(explainRefusal(es, error), isNot(contains('the server said')));
        expect(explainRefusal(es, error), isNot(said));
      }
    });

    testWidgets('stands beside Save, and the trim stays staged', (
      tester,
    ) async {
      final editor = _Editor(_repo());
      editor.repo.setItemTrimError = const WaxDeckApiException(
        code: 'conflict',
        message: 'the track has no file to be trimmed in',
        params: {'reason': 'trim-no-file'},
      );
      await editor.show(tester);
      await _tap(tester, SemanticsIds.metadataTrimOpen);
      await _type(tester, SemanticsIds.metadataTrimStart, '12');
      await _tap(tester, SemanticsIds.metadataSave);
      expect(
        find.descendant(
          of: find.byType(SheetNote),
          matching: find.text(_l10n.errorTrimNoFile),
        ),
        findsOneWidget,
      );
      expect(_text(tester, SemanticsIds.metadataTrimStart), '12');
      expect(_button(tester, SemanticsIds.metadataSave).onPressed, isNotNull);
    });
  });

  group('the playing position', () {
    /// Plays [item] in the app and moves it [at] into what it plays.
    Future<void> playTo(
      WidgetTester tester,
      _Editor editor,
      ItemSummary item,
      Duration at,
    ) async {
      PlayerHarness(editor.container).play([item]);
      await tester.pumpAndSettle();
      await editor.engine.seek(at);
      await tester.pumpAndSettle();
    }

    testWidgets('fills either time while this track plays here', (
      tester,
    ) async {
      final editor = _Editor(_repo());
      await editor.show(tester);
      await _tap(tester, SemanticsIds.metadataTrimOpen);
      expect(
        _button(tester, SemanticsIds.metadataTrimStartHere).onPressed,
        isNull,
      );
      final item = editor.repo.libraryItems.single;
      await playTo(
        tester,
        editor,
        item,
        const Duration(seconds: 12, milliseconds: 340),
      );
      await _tap(tester, SemanticsIds.metadataTrimStartHere);
      expect(_text(tester, SemanticsIds.metadataTrimStart), '0:12.34');

      await editor.engine.seek(const Duration(seconds: 100));
      await editor.engine.pause();
      await tester.pumpAndSettle();
      await _tap(tester, SemanticsIds.metadataTrimEndHere);
      expect(_text(tester, SemanticsIds.metadataTrimEnd), '1:40');
    });

    testWidgets('is the file\'s for a track that has a trim', (tester) async {
      final editor = _Editor(
        _repo(trim: const ItemTrim(startMs: 12340, endMs: 226340)),
      );
      await editor.show(tester);
      await playTo(
        tester,
        editor,
        editor.repo.libraryItems.single,
        const Duration(seconds: 2),
      );
      await _tap(tester, SemanticsIds.metadataTrimStartHere);
      expect(_text(tester, SemanticsIds.metadataTrimStart), '0:14.34');
    });

    for (final (what, mime, encoded, jumped, warned) in [
      ('an MP3 a jump was made in', 'audio/mpeg', false, true, true),
      ('a bare AAC file a jump was made in', 'audio/aac', false, true, true),
      ('an MP3 played from its top', 'audio/mpeg', false, false, false),
      ('a FLAC a jump was made in', 'audio/flac', false, true, false),
      ('an MP3 the server cuts', 'audio/mpeg', true, true, false),
    ]) {
      testWidgets(
        'of $what is ${warned ? 'said to be a guess, until an end '
                  'is heard' : 'taken as it is'}',
        (tester) async {
          final repo = _repo()..playInfoMimeTypes['tr-1'] = mime;
          if (encoded) repo.transcodedPids.add('tr-1');
          final editor = _Editor(repo);
          await editor.show(tester);
          await _tap(tester, SemanticsIds.metadataTrimOpen);
          PlayerHarness(editor.container).play([repo.libraryItems.single]);
          await tester.pumpAndSettle();
          final session = editor.container.read(nowPlayingProvider).session!;
          if (jumped) await session.seek(const Duration(seconds: 12));
          editor.engine.advance(const Duration(seconds: 1));
          await tester.pumpAndSettle();
          final note = find.text(_l10n.metadataTrimEstimated);
          expect(note, findsNothing);

          await _tap(tester, SemanticsIds.metadataTrimStartHere);
          expect(
            _text(tester, SemanticsIds.metadataTrimStart),
            jumped ? '0:13' : '0:01',
          );
          expect(note, warned ? findsOneWidget : findsNothing);
          expect(
            _button(tester, SemanticsIds.metadataSave).onPressed,
            isNotNull,
          );

          await _tap(tester, SemanticsIds.metadataTrimPreviewStart);
          expect(note, findsNothing);
        },
      );
    }

    testWidgets('is not offered while another track plays', (tester) async {
      final editor = _Editor(
        _repo(trim: const ItemTrim(startMs: 12340, endMs: 226340)),
      );
      await editor.show(tester);
      await playTo(
        tester,
        editor,
        testItem('tr-2', title: 'Other'),
        const Duration(seconds: 2),
      );
      expect(
        _button(tester, SemanticsIds.metadataTrimStartHere).onPressed,
        isNull,
      );
      expect(
        _button(tester, SemanticsIds.metadataTrimEndHere).onPressed,
        isNull,
      );
    });
  });

  group('a preview', () {
    Future<_Editor> trimmed(WidgetTester tester) async {
      final editor = _Editor(
        _repo(trim: const ItemTrim(startMs: 12340, endMs: 226340)),
      );
      await editor.show(tester);
      return editor;
    }

    testWidgets('plays the five seconds after the start that is staged, and '
        'goes when they end', (tester) async {
      final editor = await trimmed(tester);
      editor.engine.setVolume(0.3);
      await _type(tester, SemanticsIds.metadataTrimStart, '14');
      await _tap(tester, SemanticsIds.metadataTrimPreviewStart);

      expect(editor.repo.playInfoTrims, [(startMs: 14000, endMs: 19000)]);
      final heard = editor.previews.single;
      expect(heard.playing, isTrue);
      expect(heard.volume, 0.3);
      expect(heard.loadedClipStart, const Duration(seconds: 14));
      expect(heard.loadedClipEnd, const Duration(seconds: 19));
      expect(
        _button(tester, SemanticsIds.metadataTrimPreviewStart).label,
        _l10n.metadataTrimStop,
      );

      heard.advance(const Duration(seconds: 5));
      await tester.pumpAndSettle();
      expect(heard.disposed, isTrue);
      expect(
        _button(tester, SemanticsIds.metadataTrimPreviewStart).label,
        _l10n.metadataTrimPlayStart,
      );
      expect(editor.repo.setItemTrimCalls, isEmpty);
    });

    testWidgets('plays the last five before the end, as a cut where the '
        'server makes one', (tester) async {
      final editor = await trimmed(tester);
      editor.repo.transcodedPids.add('tr-1');
      await _tap(tester, SemanticsIds.metadataTrimPreviewEnd);
      expect(editor.repo.playInfoTrims, [(startMs: 221340, endMs: 226340)]);
      final heard = editor.previews.single;
      expect(heard.playing, isTrue);
      expect(heard.loadedClipStart, isNull);
      expect(heard.loadedClipEnd, isNull);
    });

    testWidgets('stays inside a trim shorter than it', (tester) async {
      final editor = await trimmed(tester);
      await _type(tester, SemanticsIds.metadataTrimStart, '1:00');
      await _type(tester, SemanticsIds.metadataTrimEnd, '1:03');
      await _tap(tester, SemanticsIds.metadataTrimPreviewStart);
      await _tap(tester, SemanticsIds.metadataTrimPreviewEnd);
      expect(editor.repo.playInfoTrims, [
        (startMs: 60000, endMs: 63000),
        (startMs: 60000, endMs: 63000),
      ]);
    });

    testWidgets('is one at a time, and stops when asked', (tester) async {
      final editor = await trimmed(tester);
      await _tap(tester, SemanticsIds.metadataTrimPreviewStart);
      await _tap(tester, SemanticsIds.metadataTrimPreviewEnd);
      expect(editor.previews, hasLength(2));
      expect(editor.previews.first.disposed, isTrue);
      expect(editor.previews.last.playing, isTrue);

      await _tap(tester, SemanticsIds.metadataTrimPreviewEnd);
      expect(editor.previews.last.disposed, isTrue);
      expect(editor.previews, hasLength(2));
    });

    testWidgets('pauses what the app plays and leaves it so, and goes when '
        'that plays again', (tester) async {
      final editor = await trimmed(tester);
      PlayerHarness(editor.container)
          .play([testItem('tr-2', title: 'Other track')]);
      await tester.pumpAndSettle();
      expect(editor.engine.playing, isTrue);

      await _tap(tester, SemanticsIds.metadataTrimPreviewStart);
      expect(editor.engine.playing, isFalse);
      expect(editor.previews.single.playing, isTrue);
      editor.previews.single.advance(const Duration(seconds: 5));
      await tester.pumpAndSettle();
      expect(editor.engine.playing, isFalse);

      await _tap(tester, SemanticsIds.metadataTrimPreviewStart);
      await editor.engine.play();
      await tester.pumpAndSettle();
      expect(editor.previews.last.disposed, isTrue);
      expect(editor.engine.playing, isTrue);
    });

    testWidgets('goes with the page, still loading or playing', (tester) async {
      final editor = await trimmed(tester);
      await _tap(tester, SemanticsIds.metadataTrimPreviewStart);
      await tester.pumpWidget(const SizedBox());
      expect(editor.previews.single.disposed, isTrue);

      final waiting = await trimmed(tester);
      final gate = waiting.repo.playInfoGate = Completer<void>();
      await _tap(tester, SemanticsIds.metadataTrimPreviewStart);
      await tester.pumpWidget(const SizedBox());
      gate.complete();
      await tester.pumpAndSettle();
      expect(waiting.previews, isEmpty);
    });

    testWidgets('goes as another section is opened over the page, which '
        'stays', (tester) async {
      final editor = await trimmed(tester);
      await _tap(tester, SemanticsIds.metadataTrimPreviewEnd);
      expect(editor.previews.single.playing, isTrue);
      editor.inSight.value = false;
      await tester.pumpAndSettle();
      expect(editor.previews.single.disposed, isTrue);
      // Back on it, it is there to be played again.
      editor.inSight.value = true;
      await tester.pumpAndSettle();
      await _tap(tester, SemanticsIds.metadataTrimPreviewEnd);
      expect(editor.previews, hasLength(2));
      expect(editor.previews.last.playing, isTrue);
    });

    testWidgets('says why it was refused, until the next one', (tester) async {
      final editor = await trimmed(tester);
      editor.repo.playInfoFailures.add(
        const WaxDeckApiException(
          code: 'conflict',
          message: 'no file',
          params: {'reason': 'trim-no-file'},
        ),
      );
      await _tap(tester, SemanticsIds.metadataTrimPreviewStart);
      expect(find.text(_l10n.errorTrimNoFile), findsOneWidget);
      expect(
        _button(tester, SemanticsIds.metadataTrimPreviewStart).label,
        _l10n.metadataTrimPlayStart,
      );

      editor.loadRefusal = const StreamRefusal(
        status: 429,
        code: 'transcode-limited',
      );
      editor.failLoads = true;
      await _tap(tester, SemanticsIds.metadataTrimPreviewStart);
      expect(find.text(_l10n.errorTrimNoFile), findsNothing);
      expect(find.text(_l10n.errorTranscodeLimited), findsOneWidget);

      editor.loadRefusal = null;
      await _tap(tester, SemanticsIds.metadataTrimPreviewStart);
      expect(find.text(_l10n.metadataTrimPreviewFailed), findsOneWidget);
      expect(editor.previews.every((e) => e.disposed), isTrue);

      editor.failLoads = false;
      await _tap(tester, SemanticsIds.metadataTrimPreviewStart);
      expect(find.text(_l10n.metadataTrimPreviewFailed), findsNothing);
    });
  });
}
