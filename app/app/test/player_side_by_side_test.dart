import 'dart:math';

import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/player/output_volume.dart';
import 'package:waxdeck/src/player/spoken_face.dart';
import 'package:waxdeck/src/player/star_rating_row.dart';
import 'package:waxdeck/src/radio/radio_controller.dart';
import 'package:waxdeck/src/settings/client_prefs.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player_testing/waxdeck_player_testing.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'bundled_type.dart';
import 'fakes.dart';
import 'localized_host.dart';
import 'player_host.dart';

const _book = 'bk-01JZX5N8QW3F4V9T2B7KDBOOK01';
const _episode = 'ep-01JZX5N8QW3F4V9T2B7KDEP0001';
const _show = 'pc-01JZX5N8QW3F4V9T2B7KDSHOW01';
const _station = 'rs-01JZX5N8QW3F4V9T2B7KDRAD001';

enum _Face { music, episode, book, radio }

const _upright = FakeViewPadding(top: 24, bottom: 24);
const _notched = FakeViewPadding(left: 24, top: 24, bottom: 24);

/// Phones held on their side, with what their system bars take.
const _phones = <(String, Size, FakeViewPadding)>[
  ('640x360', Size(640, 360), _upright),
  ('800x360', Size(800, 360), _notched),
  ('667x375', Size(667, 375), FakeViewPadding.zero),
  ('844x390', Size(844, 390), FakeViewPadding(left: 47, right: 47, bottom: 21)),
  ('915x412', Size(915, 412), _notched),
  // As Android 16 has a Pixel, whose status bar is as tall as its cutout,
  // at two display sizes.
  (
    '808x360 under a tall bar',
    Size(808, 360),
    FakeViewPadding(left: 47, top: 52, bottom: 24),
  ),
  (
    '923x411 under a tall bar',
    Size(923, 411),
    FakeViewPadding(left: 54, top: 52, bottom: 24),
  ),
];

/// Draws [face] playing, in the app's own type: its widths and heights are
/// the subject. Answers the call that ends a station, whose polling a test
/// may not leave running.
Future<Future<void> Function()> _pump(
  WidgetTester tester,
  _Face face,
  Size size, {
  FakeViewPadding insets = FakeViewPadding.zero,
  Locale locale = const Locale('en'),
  double type = 1,
  TextScaler? scaler,
  bool volume = false,
  bool carMode = false,
}) async {
  await tester.runAsync(loadBundledType);
  tester.view
    ..devicePixelRatio = 1
    ..physicalSize = size
    ..padding = insets
    ..viewPadding = insets;
  tester.platformDispatcher.textScaleFactorTestValue = type;
  addTearDown(tester.view.reset);
  addTearDown(tester.platformDispatcher.clearAllTestValues);
  final repo = FakeRepository()
    ..books[_book] = testBook(
      _book,
      durationMs: 3600000,
      chapters: const [
        ChapterMark(index: 0, title: 'One', startMs: 0),
        ChapterMark(index: 1, title: 'Two', startMs: 60000),
      ],
    )
    ..addSubscription(testShow(_show))
    ..episodesByShow[_show] = [testEpisode(_episode)];
  final harness = PlayerHarness(
    playbackContainer(
      repo: repo,
      engine: FakeEngine(mediaDuration: const Duration(minutes: 4)),
      extra: [localVolumeAvailableProvider.overrideWithValue(volume)],
    ),
  );
  if (carMode) {
    harness.container.read(carModeButtonProvider.notifier).set(true);
  }
  Future<void> Function() stop = () async {};
  if (face == _Face.radio) {
    final station = RadioStation(
      pid: _station,
      name: 'Coastal FM',
      streamUrl: 'https://stream.example/coastal',
      homepageUrl: 'https://coastal.example',
      createdAt: DateTime.utc(2026, 7, 1),
    );
    repo.radioStationsByPid[_station] = station;
    final radio = harness.container.read(radioPlaybackProvider.notifier);
    await radio.play(station);
    stop = radio.stop;
  } else {
    harness.play(switch (face) {
      // With a song after it, so that what is next is drawn too.
      _Face.music => [testItem('tr-1'), testItem('tr-2', title: 'Second Song')],
      _Face.episode => [testEpisode(_episode)],
      _ => const [
        ItemSummary(
          pid: _book,
          mediaType: MediaType.audiobook,
          title: 'There And Back Again',
          durationMs: 3600000,
        ),
      ],
    }, positionMs: 0);
  }
  await pumpPlayerInto(
    tester,
    harness,
    host: (player) => localizedHost(
      Builder(
        builder: (context) => MediaQuery(
          // The platter turns for as long as a station plays.
          data: MediaQuery.of(context)
              .copyWith(disableAnimations: true, textScaler: scaler),
          child: player,
        ),
      ),
      locale: locale,
    ),
  );
  expect(tester.takeException(), isNull);
  return stop;
}

extension on FakeViewPadding {
  Size deflate(Size size) =>
      Size(size.width - left - right, size.height - top - bottom);
}

/// Android's scaling since version 14: small type grows by the whole setting,
/// larger type by less, and what is 100 and over not at all.
class _AndroidScaler extends TextScaler {
  const _AndroidScaler(this.setting);

  final double setting;

  @override
  double scale(double fontSize) => fontSize >= 100
      ? fontSize
      : fontSize *
            (1 + (setting - 1) * ((100 - fontSize) / 86).clamp(0.0, 1.0));

  @override
  double get textScaleFactor => setting;
}

/// Expects [controls] whole between the header and whatever is drawn at the
/// foot of the window, and able to take a press.
void _expectWhole(WidgetTester tester, Iterable<Finder> controls) {
  final next = find.bySemanticsIdentifier(SemanticsIds.playerUpNext);
  final foot = next.evaluate().isEmpty
      ? tester.view.physicalSize.height - tester.view.padding.bottom
      : tester.getRect(next).top;
  for (final control in controls) {
    final box = tester.getRect(control.first);
    expect(box.bottom, lessThanOrEqualTo(foot), reason: '$control');
    expect(
      box.top,
      greaterThanOrEqualTo(tester.view.padding.top),
      reason: '$control',
    );
    expect(control.hitTestable(), findsWidgets, reason: '$control');
  }
}

Iterable<Finder> _controls(_Face face) => <Finder>[
  if (face != _Face.radio) ...<Finder>[
    find.byType(StarRatingRow),
    find.byType(SeekCluster),
  ],
  find.byType(TransportCluster),
  for (final id in <String>[
    if (face == _Face.music) ...<String>[
      SemanticsIds.playerLyrics,
      SemanticsIds.playerQueue,
      SemanticsIds.playerDiscover,
    ] else if (face != _Face.radio)
      SemanticsIds.playerSpeed,
    SemanticsIds.sleepTimerOpen,
  ])
    find.bySemanticsIdentifier(id),
];

double _scrolls(WidgetTester tester) => tester
    .stateList<ScrollableState>(
      find.descendant(
        of: find.byType(PlayerScaffold),
        matching: find.byType(Scrollable),
      ),
    )
    .where((s) => s.position.axis == Axis.vertical)
    .fold(0, (most, s) => most + s.position.maxScrollExtent);

/// Expects a song's transport whole, and every control where what is next is
/// drawn: it takes only room that is over.
void _expectUpNextIsFree(WidgetTester tester, {String? reason}) {
  _expectWhole(tester, [find.byType(TransportCluster)]);
  final next = find.bySemanticsIdentifier(SemanticsIds.playerUpNext);
  if (next.evaluate().isEmpty) return;
  _expectWhole(tester, _controls(_Face.music));
  expect(_scrolls(tester), 0, reason: reason);
}

void main() {
  for (final (name, size, insets) in _phones) {
    for (final face in _Face.values) {
      for (final locale in appSupportedLocales) {
        testWidgets('$name shows all of the ${face.name} player ($locale)', (
          tester,
        ) async {
          final stop = await _pump(
            tester,
            face,
            size,
            insets: insets,
            locale: locale,
          );
          _expectWhole(tester, _controls(face));
          expect(_scrolls(tester), 0, reason: 'nothing to scroll to');
          // Up next goes only where it would push something off.
          expect(
            find.bySemanticsIdentifier(SemanticsIds.playerUpNext),
            face == _Face.music && insets.deflate(size).height >= 348
                ? findsOneWidget
                : findsNothing,
          );
          await stop();
        });
      }
    }
  }

  // The rest may scroll at the largest type an Android settings slider
  // reaches without its accessibility page. What plays and stops may not.
  for (final (name, size, insets) in _phones) {
    for (final face in _Face.values) {
      testWidgets('$name keeps the ${face.name} transport in large type', (
        tester,
      ) async {
        final stop = await _pump(tester, face, size, insets: insets, type: 1.3);
        _expectWhole(tester, [find.byType(TransportCluster)]);
        await stop();
      });
    }
  }

  // What is next is worth its strip only over a face that is all there.
  for (final volume in [false, true]) {
    testWidgets('up next never pushes a control off, '
        '${volume ? 'with' : 'without'} a level', (tester) async {
      // The narrowest is half of a phone, beside another app.
      for (final width in <double>[457, 640, 750, 915]) {
        for (var height = 340.0; height < min(480, width); height += 10) {
          await _pump(tester, _Face.music, Size(width, height), volume: volume);
          _expectUpNextIsFree(tester, reason: '$width by $height');
        }
        // Half a phone has no height for it and a level both.
        if (width > 457) {
          expect(
            find.bySemanticsIdentifier(SemanticsIds.playerUpNext),
            findsOneWidget,
          );
        }
      }
    });
  }

  testWidgets('Tab never lands on an up next that is not drawn', (
    tester,
  ) async {
    await _pump(tester, _Face.music, const Size(800, 330));
    final peek = find.byWidgetPredicate(
      (w) => w is WaxInkTappable && w.semanticsId == SemanticsIds.playerUpNext,
      skipOffstage: false,
    );
    expect(peek, findsOneWidget);
    for (var i = 0; i < 24; i++) {
      await tester.sendKeyEvent(LogicalKeyboardKey.tab);
      await tester.pump();
      var on = false;
      FocusManager.instance.primaryFocus!.context!.visitAncestorElements((e) {
        on = on || e == peek.evaluate().single;
        return !on;
      });
      expect(on, isFalse, reason: 'press ${i + 1}');
    }
  });

  for (final face in _Face.values) {
    testWidgets(
      'the web app on an iPhone shows all of the ${face.name} player',
      (tester) async {
        final (_, size, insets) = _phones[3];
        final stop = await _pump(
          tester,
          face,
          size,
          insets: insets,
          volume: true,
        );
        _expectWhole(
          tester,
          _controls(face).followedBy([find.byType(WaxSlider)]),
        );
        expect(_scrolls(tester), 0, reason: 'nothing to scroll to');
        await stop();
      },
    );
  }

  // The bar of a phone's browser takes 80 with the system's, and the web
  // player draws a level.
  for (final face in _Face.values) {
    testWidgets('a phone browser keeps the ${face.name} transport', (
      tester,
    ) async {
      final stop = await _pump(
        tester,
        face,
        const Size(800, 280),
        volume: true,
      );
      _expectWhole(tester, [
        find.byType(TransportCluster),
        if (face == _Face.music || face == _Face.radio) find.byType(WaxSlider),
      ]);
      await stop();
    });
  }

  // One step up a phone's type size, which many people have.
  for (final (name, size, insets) in _phones) {
    for (final face in _Face.values) {
      testWidgets(
        '$name shows all of the ${face.name} player one type step up',
        (tester) async {
          final stop = await _pump(
            tester,
            face,
            size,
            insets: insets,
            scaler: const _AndroidScaler(1.15),
          );
          _expectWhole(tester, _controls(face));
          expect(_scrolls(tester), 0, reason: 'nothing to scroll to');
          await stop();
        },
      );
    }
  }

  for (final setting in <double>[1.3, 1.5]) {
    for (final (name, size, insets) in _phones) {
      testWidgets('$name: up next leaves the controls whole at Android type '
          '$setting', (tester) async {
        await _pump(
          tester,
          _Face.music,
          size,
          insets: insets,
          scaler: _AndroidScaler(setting),
        );
        _expectUpNextIsFree(tester);
      });
    }
  }

  for (final (name, size, insets) in _phones) {
    for (final locale in appSupportedLocales) {
      testWidgets('$name keeps the car button and a trimmed book in sight '
          '($locale)', (tester) async {
        await _pump(
          tester,
          _Face.book,
          size,
          insets: insets,
          locale: locale,
          carMode: true,
        );
        final controls = _controls(
          _Face.book,
        ).followedBy([find.bySemanticsIdentifier(SemanticsIds.playerCarMode)]);
        _expectWhole(tester, controls);
        expect(_scrolls(tester), 0);
        // The chip says what it saved as it goes: nothing moves for that.
        final speed = find.byType(SpeedChip);
        final before = tester.getRect(speed);
        tester
                .widget<TrimChip>(find.byType(TrimChip))
                .session
                .hoursSavedMs
                .value =
            754000;
        await tester.pump();
        expect(tester.getRect(speed), before);
        _expectWhole(tester, controls);
        expect(_scrolls(tester), 0);
        expect(
          tester
              .getSemantics(find.bySemanticsIdentifier(SemanticsIds.playerTrim))
              .label,
          contains('12'),
        );
      });
    }
  }

  for (final (face, title, second) in <(_Face, String, String)>[
    (_Face.music, 'Prancing Pony Blues', 'The Bree Trio'),
    (_Face.book, 'There And Back Again', 'One'),
  ]) {
    testWidgets(
      'a reader hears the ${face.name} title, then the line under it, '
      'then the stars',
      (tester) async {
        final (_, size, insets) = _phones[3];
        await _pump(tester, face, size, insets: insets);
        final heard = tester.semantics
            .simulatedAccessibilityTraversal()
            .map((n) => n.label)
            .toList();
        final at = [title, second].map(heard.indexOf).toList();
        expect(at.first, greaterThanOrEqualTo(0), reason: '$heard');
        expect(at.last, at.first + 1, reason: '$heard');
      },
    );
  }

  for (final face in _Face.values) {
    testWidgets('a small desktop window fits the ${face.name} player', (
      tester,
    ) async {
      final stop = await _pump(
        tester,
        face,
        const Size(590, 560),
        volume: true,
      );
      _expectWhole(tester, [
        find.byType(TransportCluster),
        find.byType(WaxSlider),
      ]);
      await stop();
    });
  }
}
