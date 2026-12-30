import 'dart:math' as math;
import 'dart:ui' show Tristate;

import 'package:flutter/gestures.dart';
import 'package:flutter/rendering.dart'
    show RenderBox, RendererBinding, RenderParagraph;
import 'package:flutter/semantics.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'support/android_text_scale.dart';

const _music = NowPlayingData(
  title: 'Salt Harbour',
  subtitle: 'Nightjar',
  provenance: 'Playing from Salt Harbour',
  position: Duration(minutes: 2, seconds: 41),
  duration: Duration(minutes: 4, seconds: 5),
  playing: true,
);

const _podcast = NowPlayingData(
  title: 'What the harbour remembers',
  domain: WaxDomain.podcasts,
  position: Duration(minutes: 18, seconds: 6),
  duration: Duration(minutes: 58, seconds: 12),
  playing: true,
);

const _spoken = NowPlayingData(
  title: 'What the harbour remembers',
  domain: WaxDomain.podcasts,
  position: Duration(minutes: 18, seconds: 6),
  duration: Duration(minutes: 58, seconds: 12),
  playing: true,
  speed: 1.2,
  volume: 0.6,
);

const _station = NowPlayingData(
  title: 'Coastal FM',
  subtitle: 'Ora Lune - Bell Tower',
  domain: WaxDomain.radio,
  position: Duration.zero,
  duration: Duration.zero,
  live: true,
  playing: true,
  volume: 0.6,
);

/// Each medium's bar wired the way the app wires it.
final _musicActions = DeckBarActions(
  onPlayPause: () {},
  onNext: () {},
  onPrevious: () {},
  onShuffle: () {},
  onRepeat: () {},
  onQueue: () {},
  onLyrics: () {},
  onCast: () {},
  onVolume: (_) {},
  onMute: () {},
  onMore: () {},
  onSeek: (_) {},
  onStar: (_) {},
);

final _spokenActions = DeckBarActions(
  onPlayPause: () {},
  onSkipBack: () {},
  onSkipForward: () {},
  onShuffle: () {},
  onRepeat: () {},
  onQueue: () {},
  onCast: () {},
  onVolume: (_) {},
  onMute: () {},
  onMore: () {},
  onSeek: (_) {},
  onStar: (_) {},
);

final _liveActions = DeckBarActions(
  onPlayPause: () {},
  onVolume: (_) {},
  onMute: () {},
  onSaveSong: (_) {},
  onExpand: () {},
);

/// The wide bar's transport row, found from its play control.
Rect _transportOf(WidgetTester tester) => tester.getRect(
  find
      .ancestor(
        of: find.bySemanticsLabel(RegExp(r'^(Pause|Stop)$')),
        matching: find.byType(Row),
      )
      .first,
);

Future<void> _pumpAt(
  WidgetTester tester,
  Widget child, {
  required Size size,
  TextScaler? textScaler,
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await tester.pumpWidget(
    MaterialApp(
      theme: buildWaxTheme(),
      builder: textScaler == null
          ? null
          : (context, child) => MediaQuery(
              data: MediaQuery.of(context).copyWith(textScaler: textScaler),
              child: child!,
            ),
      home: Scaffold(
        body: Align(alignment: Alignment.bottomCenter, child: child),
      ),
    ),
  );
}

void main() {
  group('deck bar', () {
    // The three-zone bar has four icon buttons and a speed chip on its
    // right. A flexed third cannot hold them below about 940 px, so every
    // width in between used to overflow, and no golden pinned a width
    // other than compact.
    for (final width in <double>[420, 600, 720, 840, 1000, 1280]) {
      testWidgets('lays out at ${width.toInt()} px without overflowing', (
        tester,
      ) async {
        await _pumpAt(
          tester,
          DeckBar(
            // Everything the right cluster can hold at once, the volume
            // slider included: it is 80 px of track plus a mute glyph, so
            // it is the largest thing ever added to that cluster and the
            // widths between compact and wide are where it lands hardest.
            now: _music.copyWithSpeed(1.2).copyWithVolume(0.6),
            actions: DeckBarActions(
              onPlayPause: () {},
              onNext: () {},
              onPrevious: () {},
              onShuffle: () {},
              onRepeat: () {},
              onQueue: () {},
              onLyrics: () {},
              onCast: () {},
              onVolume: (_) {},
              onMute: () {},
              onMore: () {},
              onSeek: (_) {},
              onStar: (_) {},
            ),
          ),
          size: Size(width, 600),
        );
        expect(tester.takeException(), isNull);
        // The seek track is what gives: at the sidebar breakpoint, with
        // the fullest right cluster, it still has room to aim at.
        if (width >= 840) {
          expect(
            tester.getSize(find.byType(WaxSeekBar)).width,
            greaterThanOrEqualTo(180),
          );
          // Laid-out zones report no overflow when they collide.
          final placed =
              tester
                  .widgetList(
                    find.descendant(
                      of: find.byType(DeckBar),
                      matching: find.byType(LayoutId),
                    ),
                  )
                  .map((w) => tester.getRect(find.byWidget(w)))
                  .toList()
                ..sort((a, b) => a.left.compareTo(b.left));
          for (var i = 1; i < placed.length; i++) {
            expect(
              placed[i].left,
              greaterThanOrEqualTo(placed[i - 1].right - 0.01),
              reason: 'zone $i',
            );
          }
        }
      });
    }

    testWidgets('a pending control keeps its slot, disabled', (tester) async {
      Future<Rect> seekWith(DeckBarActions actions) async {
        await _pumpAt(
          tester,
          DeckBar(now: _music, actions: actions),
          size: const Size(1280, 600),
        );
        return tester.getRect(find.byType(WaxSeekBar));
      }

      final wired = await seekWith(
        DeckBarActions(onCast: () {}, onMore: () {}, onStar: (_) {}),
      );
      final pending = await seekWith(const DeckBarActions(pending: true));
      expect(pending, wired);
      for (final glyph in <WaxGlyph>[WaxIcons.cast, WaxIcons.more]) {
        final button = tester.widget<WaxIconButton>(
          find.byWidgetPredicate((w) => w is WaxIconButton && w.glyph == glyph),
        );
        expect(button.onPressed, isNull, reason: button.label);
        expect(button.label, isNotEmpty);
      }
      expect(
        tester.widget<StarButton>(find.byType(StarButton)).onChanged,
        isNull,
      );

      // Neither wired nor pending is still absent: a control that will
      // never work reads as broken. The centre stays put either way.
      final bare = await seekWith(const DeckBarActions());
      expect(bare, wired);
      for (final glyph in <WaxGlyph>[WaxIcons.cast, WaxIcons.more]) {
        expect(
          find.byWidgetPredicate((w) => w is WaxIconButton && w.glyph == glyph),
          findsNothing,
        );
      }
    });

    testWidgets('the timecodes keep one width under an hour', (tester) async {
      Future<Rect> seekFor(Duration length) async {
        await _pumpAt(
          tester,
          DeckBar(
            now: NowPlayingData(
              title: 'Salt Harbour',
              position: Duration.zero,
              duration: length,
              playing: true,
            ),
          ),
          size: const Size(1280, 600),
        );
        return tester.getRect(find.byType(WaxSeekBar));
      }

      final short = await seekFor(const Duration(minutes: 4, seconds: 5));
      expect(await seekFor(const Duration(minutes: 12, seconds: 30)), short);
      expect(await seekFor(Duration.zero), short);
      // An hour is the one step: the label gains a place.
      expect(
        (await seekFor(const Duration(hours: 1, minutes: 2))).width,
        lessThan(short.width),
      );
    });

    testWidgets('an unknown length keeps the box it had', (tester) async {
      // A skip's next entry has no length until it loads, and a box that
      // fell back to minutes for that moment moved the track twice.
      Future<Rect> seekFor(Duration length) async {
        await _pumpAt(
          tester,
          DeckBar(
            now: NowPlayingData(
              title: 'Salt Harbour',
              position: Duration.zero,
              duration: length,
              playing: true,
            ),
          ),
          size: const Size(1280, 600),
        );
        return tester.getRect(find.byType(WaxSeekBar));
      }

      final hour = await seekFor(const Duration(hours: 1, minutes: 12));
      expect(await seekFor(Duration.zero), hour);
      expect(await seekFor(const Duration(hours: 1, minutes: 30)), hour);
    });

    testWidgets('a tick redraws the playhead alone', (tester) async {
      final ticker = ValueNotifier<Duration>(Duration.zero);
      addTearDown(ticker.dispose);
      await _pumpAt(
        tester,
        DeckBar(
          now: _music,
          positionTicker: ticker,
          actions: DeckBarActions(onSeek: (_) {}),
        ),
        size: const Size(1280, 600),
      );
      final length = find.text(formatTimecode(_music.duration));
      final before = tester.widget(length);

      ticker.value = const Duration(seconds: 42);
      await tester.pump();

      expect(find.text('0:42'), findsOneWidget);
      expect(tester.widget(length), same(before));
    });

    // Radio's right cluster is one slider, so a transport centred in its
    // own zone sat hundreds of pixels right of the bar's middle.
    for (final (name, now, actions)
        in <(String, NowPlayingData, DeckBarActions)>[
          ('music', _music.copyWithVolume(0.6), _musicActions),
          ('spoken word', _spoken, _spokenActions),
          ('live', _station, _liveActions),
        ]) {
      for (final width in <double>[1000, 1400, 2000, 2560]) {
        testWidgets('the $name transport sits on the centre line at '
            '${width.toInt()} px', (tester) async {
          await _pumpAt(
            tester,
            DeckBar(now: now, actions: actions),
            size: Size(width, 600),
          );
          expect(tester.takeException(), isNull);
          final bar = tester.getRect(find.byType(DeckBar));
          final transport = _transportOf(tester);
          expect(transport.center.dx, moreOrLessEquals(width / 2, epsilon: 1));
          if (now.live) {
            expect(
              transport.center.dy,
              moreOrLessEquals(bar.center.dy, epsilon: 1),
            );
          }
        });
      }
    }

    // Measured from the bar: the zones and controls it lays out, in order
    // along it, and the centre among them.
    Future<({List<Rect> placed, int centre})> zonesAt(
      WidgetTester tester,
      double width,
      NowPlayingData now,
      DeckBarActions actions,
    ) async {
      await _pumpAt(
        tester,
        DeckBar(now: now, actions: actions),
        size: Size(width, 600),
      );
      final centre = tester.getRect(
        find
            .ancestor(
              of: find.byType(WaxSeekBar),
              matching: find.byType(LayoutId),
            )
            .first,
      );
      final placed =
          tester
              .widgetList(
                find.descendant(
                  of: find.byType(DeckBar),
                  matching: find.byType(LayoutId),
                ),
              )
              .map((w) => tester.getRect(find.byWidget(w)))
              .toList()
            ..sort((a, b) => a.left.compareTo(b.left));
      return (placed: placed, centre: placed.indexOf(centre));
    }

    for (final (name, now, actions)
        in <(String, NowPlayingData, DeckBarActions)>[
          ('music', _music.copyWithVolume(0.6), _musicActions),
          ('spoken word', _spoken, _spokenActions),
        ]) {
      testWidgets('the $name bar never tightens as the window widens', (
        tester,
      ) async {
        List<double>? last;
        for (var width = 840.0; width <= 1400; width += 4) {
          final (:placed, :centre) = await zonesAt(tester, width, now, actions);
          // The seek track, the level, then every gap from the centre on.
          final measures = <double>[
            tester.getSize(find.byType(WaxSeekBar)).width,
            tester.getSize(find.byType(WaxSlider)).width,
            for (var i = centre + 1; i < placed.length; i++)
              placed[i].left - placed[i - 1].right,
          ];
          if (last != null) {
            for (var i = 0; i < measures.length; i++) {
              expect(
                measures[i],
                greaterThanOrEqualTo(last[i] - 0.01),
                reason: 'measure $i at ${width.toInt()} px',
              );
            }
          }
          last = measures;
        }
      });

      testWidgets('the $name bar keeps its flanks off the centre', (
        tester,
      ) async {
        for (var width = 840.0; width <= 1400; width += 20) {
          final (:placed, :centre) = await zonesAt(tester, width, now, actions);
          expect(
            placed[centre].left - placed[centre - 1].right,
            greaterThanOrEqualTo(WaxSpace.s8),
            reason: 'title side at ${width.toInt()} px',
          );
          expect(
            placed[centre + 1].left - placed[centre].right,
            greaterThanOrEqualTo(WaxSpace.s8),
            reason: 'cluster side at ${width.toInt()} px',
          );
        }
      });
    }

    testWidgets('a live bar gives its title the room its transport leaves', (
      tester,
    ) async {
      // Its centre holds five buttons and no seek, so a centre as wide as
      // a track's took room the station's name needed.
      Future<double> titleZone(
        NowPlayingData now,
        DeckBarActions actions,
      ) async {
        await _pumpAt(
          tester,
          DeckBar(now: now, actions: actions),
          size: const Size(2030, 600),
        );
        return tester
            .getSize(
              find
                  .ancestor(
                    of: find.text(now.title),
                    matching: find.byType(LayoutId),
                  )
                  .first,
            )
            .width;
      }

      final music = await titleZone(_music.copyWithVolume(0.6), _musicActions);
      final live = await titleZone(_station, _liveActions);
      expect(live, greaterThan(music + 100));
      expect(
        _transportOf(tester).center.dx,
        moreOrLessEquals(1015, epsilon: 1),
      );
    });

    testWidgets('a control keeps its focus when a neighbour comes or goes', (
      tester,
    ) async {
      Future<void> pumpBar({required bool lyrics}) => _pumpAt(
        tester,
        DeckBar(
          now: _music.copyWithVolume(0.6),
          actions: DeckBarActions(
            onPlayPause: () {},
            onQueue: () {},
            onLyrics: lyrics ? () {} : null,
            onCast: () {},
            onVolume: (_) {},
            onMute: () {},
            onMore: () {},
          ),
        ),
        size: const Size(1400, 600),
      );
      final more = find.byWidgetPredicate(
        (w) => w is WaxIconButton && w.glyph == WaxIcons.more,
      );
      bool onMore() {
        final context = FocusManager.instance.primaryFocus?.context;
        return context != null &&
            find
                .ancestor(
                  of: find.byElementPredicate((e) => e == context),
                  matching: more,
                )
                .evaluate()
                .isNotEmpty;
      }

      await pumpBar(lyrics: true);
      for (var i = 0; i < 30 && !onMore(); i++) {
        await tester.sendKeyEvent(LogicalKeyboardKey.tab);
        await tester.pump();
      }
      expect(onMore(), isTrue, reason: 'reached from the keyboard');

      await pumpBar(lyrics: false);
      expect(onMore(), isTrue);
    });

    testWidgets('the wide bar mirrors right to left', (tester) async {
      await _pumpAt(
        tester,
        Directionality(
          textDirection: TextDirection.rtl,
          child: DeckBar(
            now: _music.copyWithVolume(0.6),
            actions: _musicActions,
          ),
        ),
        size: const Size(1400, 600),
      );
      final more = tester.getRect(
        find.byWidgetPredicate(
          (w) => w is WaxIconButton && w.glyph == WaxIcons.more,
        ),
      );
      expect(tester.getRect(find.text('Salt Harbour')).left, greaterThan(700));
      expect(more.left, moreOrLessEquals(WaxSpace.s16));
      expect(_transportOf(tester).center.dx, moreOrLessEquals(700, epsilon: 1));
    });

    // Narrower, the level and then the gaps give way before the transport
    // leaves the line.
    for (final width in <double>[1000, 1400, 2560]) {
      testWidgets('the right cluster keeps its controls apart at '
          '${width.toInt()} px', (tester) async {
        await _pumpAt(
          tester,
          DeckBar(now: _music.copyWithVolume(0.6), actions: _musicActions),
          size: Size(width, 600),
        );
        Rect button(WaxGlyph glyph) => tester.getRect(
          find.byWidgetPredicate((w) => w is WaxIconButton && w.glyph == glyph),
        );
        final cluster = <Rect>[
          button(WaxIcons.queue),
          button(WaxIcons.lyrics),
          button(WaxIcons.cast),
          tester.getRect(find.byType(WaxSlider)),
          button(WaxIcons.more),
        ];
        for (var i = 1; i < cluster.length; i++) {
          expect(
            cluster[i].left - cluster[i - 1].right,
            greaterThanOrEqualTo(8),
            reason: 'control $i',
          );
        }
      });
    }

    testWidgets('a station line too long for the strip scrolls, and keeps '
        'coming back to it', (tester) async {
      // The reported bug is a radio line that "does not scroll". The
      // layout is not the reason - both bars bound the subtitle slot,
      // so the marquee arms - and this is the case that says so: what
      // it did was run its cycles and park with its end under a fade
      // for the rest of the song, which is a station's subtitle for
      // minutes at a time.
      await _pumpAt(
        tester,
        const DeckBar(
          now: NowPlayingData(
            title: 'Coastal FM',
            subtitle: 'Ora Lune - The Bell Tower on the Old Harbour Road',
            domain: WaxDomain.radio,
            position: Duration.zero,
            duration: Duration.zero,
            live: true,
            playing: true,
          ),
          sizeClass: WaxSizeClass.compact,
        ),
        size: const Size(420, 600),
      );
      await tester.pump();

      final line = find.ancestor(
        of: find.text('Ora Lune - The Bell Tower on the Old Harbour Road'),
        matching: find.byType(WaxMarqueeText),
      );
      expect(
        find.descendant(of: line, matching: find.byType(Transform)),
        findsOneWidget,
        reason: 'the slot is bounded, so the line has somewhere to travel',
      );

      // Past every cycle and into the rest, where the old shape stopped
      // for good.
      await tester.pump(const Duration(minutes: 2));
      await tester.pump(const Duration(seconds: 4));
      final transform = tester.widget<Transform>(
        find.descendant(of: line, matching: find.byType(Transform)),
      );
      expect(transform.transform.getTranslation().x, lessThan(0));

      await _pumpAt(
        tester,
        const SizedBox.shrink(),
        size: const Size(420, 600),
      );
    });

    testWidgets('shuffle and repeat run their own actions', (tester) async {
      var played = 0;
      var shuffled = 0;
      var repeated = 0;
      await _pumpAt(
        tester,
        DeckBar(
          now: _music,
          sizeClass: WaxSizeClass.wide,
          actions: DeckBarActions(
            onPlayPause: () => played++,
            onShuffle: () => shuffled++,
            onRepeat: () => repeated++,
          ),
        ),
        size: const Size(1280, 600),
      );

      // Both name the state they are in, so pressing one is pressing a
      // control that says what it will change.
      await tester.tap(find.bySemanticsLabel('Shuffle off'));
      await tester.tap(find.bySemanticsLabel('Repeat off'));
      await tester.pump();

      expect(shuffled, 1);
      expect(repeated, 1);
      expect(played, 0, reason: 'neither control may touch playback');
    });

    testWidgets('controls answer a screen reader tap', (tester) async {
      // The e2e suite clicks the semantics node and assistive tech sends
      // it a tap action, so a node that announces "button" and handles
      // nothing is a dead control on both.
      var played = 0;
      final semantics = tester.ensureSemantics();
      await _pumpAt(
        tester,
        DeckBar(
          now: _music,
          sizeClass: WaxSizeClass.compact,
          actions: DeckBarActions(onPlayPause: () => played++),
        ),
        size: const Size(420, 600),
      );

      final node = tester.getSemantics(find.bySemanticsLabel('Pause'));
      expect(
        node.getSemanticsData().hasAction(SemanticsAction.tap),
        isTrue,
        reason: 'the node announcing the button must handle the tap',
      );
      tester.binding.performSemanticsAction(
        SemanticsActionEvent(
          type: SemanticsAction.tap,
          nodeId: node.id,
          viewId: tester.view.viewId,
        ),
      );
      await tester.pump();
      expect(played, 1);
      semantics.dispose();
    });

    // The play intent holds and no sound is coming yet.
    group('buffering', () {
      // The phone's strip and the three-zone bar draw their play control
      // differently, so each case runs against both.
      const forms = <WaxSizeClass>[WaxSizeClass.compact, WaxSizeClass.wide];

      const loading = NowPlayingData(
        title: 'Salt Harbour',
        subtitle: 'Nightjar',
        position: Duration(minutes: 2, seconds: 41),
        duration: Duration(minutes: 4, seconds: 5),
        playing: true,
        buffering: true,
      );
      const loadingLive = NowPlayingData(
        title: 'Coastal FM',
        subtitle: 'Ora Lune - Bell Tower',
        domain: WaxDomain.radio,
        position: Duration.zero,
        duration: Duration.zero,
        live: true,
        playing: true,
        buffering: true,
      );
      // Paused with a load still in flight: nothing is being waited for.
      const loadingPaused = NowPlayingData(
        title: 'Salt Harbour',
        subtitle: 'Nightjar',
        position: Duration(minutes: 2, seconds: 41),
        duration: Duration(minutes: 4, seconds: 5),
        playing: false,
        buffering: true,
      );

      Future<void> pumpBar(
        WidgetTester tester,
        NowPlayingData now,
        WaxSizeClass form, {
        VoidCallback? onPlayPause,
        bool autoplayBlocked = false,
        DeckBarIds ids = const DeckBarIds(),
      }) => _pumpAt(
        tester,
        DeckBar(
          now: now,
          sizeClass: form,
          ids: ids,
          autoplayBlocked: autoplayBlocked,
          actions: DeckBarActions(onPlayPause: onPlayPause ?? () {}),
        ),
        size: Size(form == WaxSizeClass.compact ? 420 : 1280, 600),
      );

      for (final form in forms) {
        testWidgets('the ${form.name} bar rings its play button only while '
            'it waits on sound', (tester) async {
          final semantics = tester.ensureSemantics();
          await pumpBar(tester, _music, form);
          expect(find.byType(WaxSpinner), findsNothing);
          expect(find.bySemanticsLabel('Buffering'), findsNothing);

          await pumpBar(tester, loading, form);
          expect(find.byType(WaxSpinner), findsOneWidget);
          final ring = tester.getSemantics(find.bySemanticsLabel('Buffering'));
          expect(
            ring.getSemanticsData().hasAction(SemanticsAction.tap),
            isFalse,
            reason: 'a label, not a second control',
          );

          // The ring waits on the intent to play. A paused bar has nothing
          // to wait for, and neither has one the browser would not resume.
          await pumpBar(tester, loadingPaused, form);
          expect(find.byType(WaxSpinner), findsNothing);
          await pumpBar(tester, loading, form, autoplayBlocked: true);
          expect(find.byType(WaxSpinner), findsNothing);

          await pumpBar(tester, loading, form);
          expect(find.byType(WaxSpinner), findsOneWidget);
          await pumpBar(tester, _music, form);
          expect(find.byType(WaxSpinner), findsNothing);
          semantics.dispose();
        });

        for (final (name, now) in <(String, NowPlayingData)>[
          ('Pause', loading),
          ('Stop', loadingLive),
        ]) {
          testWidgets('the ${form.name} bar keeps "$name" and its action '
              'under the ring', (tester) async {
            var pressed = 0;
            final semantics = tester.ensureSemantics();
            await pumpBar(tester, now, form, onPlayPause: () => pressed++);
            expect(find.byType(WaxSpinner), findsOneWidget);

            // The ring sits where the press lands and has to let it by.
            await tester.tap(find.bySemanticsLabel(name));
            await tester.pump();
            expect(pressed, 1);

            final node = tester.getSemantics(find.bySemanticsLabel(name));
            expect(
              node.getSemanticsData().hasAction(SemanticsAction.tap),
              isTrue,
            );
            tester.binding.performSemanticsAction(
              SemanticsActionEvent(
                type: SemanticsAction.tap,
                nodeId: node.id,
                viewId: tester.view.viewId,
              ),
            );
            await tester.pump();
            expect(pressed, 2);
            semantics.dispose();
          });
        }

        testWidgets('the ring stays under the ${form.name} play button for '
            'touch and for clicks', (tester) async {
          // Touch exploration, and the web's semantics layer through its
          // z-index, give a press to whichever node is last in hit-test
          // order. A label is a leaf that would take it from the button.
          final semantics = tester.ensureSemantics();
          await pumpBar(tester, loading, form);
          final order = tester
              .getSemantics(find.bySemanticsLabel('Now playing bar'))
              .debugListChildrenInOrder(DebugSemanticsDumpOrder.inverseHitTest)
              .map((node) => node.label)
              .toList();
          expect(order, contains('Buffering'));
          expect(order, contains('Pause'));
          expect(order.indexOf('Buffering'), lessThan(order.indexOf('Pause')));
          semantics.dispose();
        });

        testWidgets('the ring moves nothing in the ${form.name} bar', (
          tester,
        ) async {
          final semantics = tester.ensureSemantics();
          Future<List<Rect>> measure(NowPlayingData now) async {
            await pumpBar(tester, now, form);
            return <Rect>[
              tester.getRect(find.byType(DeckBar)),
              _transportOf(tester),
              tester.getRect(find.bySemanticsLabel('Pause')),
            ];
          }

          final idle = await measure(_music);
          expect(await measure(loading), idle);

          // And it is centred on the button it rings.
          final ring = tester.getCenter(find.byType(WaxSpinner));
          final button = tester.getCenter(find.bySemanticsLabel('Pause'));
          expect(ring.dx, moreOrLessEquals(button.dx));
          expect(ring.dy, moreOrLessEquals(button.dy));
          semantics.dispose();
        });

        testWidgets('the ${form.name} play button is not rebuilt when the '
            'ring comes and goes', (tester) async {
          // A remount would drop the keyboard focus the press gave it.
          final semantics = tester.ensureSemantics();
          const ids = DeckBarIds(play: 'play');
          Element button() =>
              tester.element(find.bySemanticsIdentifier('play'));

          await pumpBar(tester, _music, form, ids: ids);
          final before = button();
          await pumpBar(tester, loading, form, ids: ids);
          expect(find.byType(WaxSpinner), findsOneWidget);
          expect(button(), same(before));
          await pumpBar(tester, _music, form, ids: ids);
          expect(button(), same(before));
          semantics.dispose();
        });
      }

      testWidgets('the ring holds still under reduced motion', (tester) async {
        // One theme object throughout: a new one per pump would animate
        // the app's theme, which is also a running animation.
        final theme = buildWaxTheme();
        Future<void> pump({required bool reduced}) => tester.pumpWidget(
          MaterialApp(
            theme: theme,
            home: Scaffold(
              body: Align(
                alignment: Alignment.bottomCenter,
                child: Builder(
                  builder: (context) => MediaQuery(
                    data: MediaQuery.of(context)
                        .copyWith(disableAnimations: reduced),
                    child: const DeckBar(
                      now: loading,
                      sizeClass: WaxSizeClass.compact,
                    ),
                  ),
                ),
              ),
            ),
          ),
        );

        await pump(reduced: false);
        expect(tester.hasRunningAnimations, isTrue, reason: 'it turns');
        // Turned on while the ring is up, as a setting changed mid-load.
        await pump(reduced: true);
        expect(find.byType(WaxSpinner), findsOneWidget);
        expect(tester.hasRunningAnimations, isFalse);
      });

      testWidgets('the bar speaks Buffering where it would say Playing', (
        tester,
      ) async {
        final semantics = tester.ensureSemantics();
        String spoken() => tester
            .getSemantics(find.bySemanticsLabel('Now playing bar'))
            .getSemanticsData()
            .value;

        await pumpBar(tester, _music, WaxSizeClass.compact);
        expect(spoken(), startsWith('Playing, Salt Harbour'));
        await pumpBar(tester, loading, WaxSizeClass.compact);
        expect(spoken(), startsWith('Buffering, Salt Harbour'));
        semantics.dispose();
      });

      testWidgets('the ring is named in the host language', (tester) async {
        final semantics = tester.ensureSemantics();
        tester.view.physicalSize = const Size(420, 600);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        await tester.pumpWidget(
          MaterialApp(
            theme: buildWaxTheme(),
            locale: const Locale('es'),
            localizationsDelegates: waxLocalizationsDelegates,
            supportedLocales: WaxLocalizations.supportedLocales,
            home: const Scaffold(
              body: Align(
                alignment: Alignment.bottomCenter,
                child: DeckBar(now: loading, sizeClass: WaxSizeClass.compact),
              ),
            ),
          ),
        );
        expect(find.bySemanticsLabel('Cargando'), findsOneWidget);
        semantics.dispose();
      });
    });
  });

  group('player scaffold', () {
    group('the lines that lead somewhere', () {
      Widget face({
        NowPlayingLink? title,
        NowPlayingLink? artist,
        Size size = const Size(420, 880),
        Widget? overline,
        VoidCallback? onCollapse,
      }) => SizedBox.fromSize(
        size: size,
        child: PlayerScaffold(
          now: overline == null ? _music : _podcast,
          titleOverline: overline,
          titleLink: title,
          subtitleLink: artist,
          onCollapse: onCollapse,
          titleTrailing: const SizedBox(width: 272, height: 44),
          transport: TransportCluster(playing: true, onPlayPause: () {}),
          seek: SeekCluster(now: _music, onSeek: (_) {}),
        ),
      );

      NowPlayingLink link(String id, VoidCallback onPressed) => NowPlayingLink(
        hint: 'Go to $id',
        semanticsId: id,
        onPressed: onPressed,
      );

      testWidgets('the title is a button that keys reach and press', (
        tester,
      ) async {
        final semantics = tester.ensureSemantics();
        var opened = 0;
        var collapsed = 0;
        await _pumpAt(
          tester,
          face(
            title: link('album', () => opened++),
            onCollapse: () => collapsed++,
          ),
          size: const Size(420, 880),
        );
        final node = find.bySemanticsIdentifier('album');
        expect(
          tester.getSemantics(node),
          isSemantics(
            label: 'Salt Harbour',
            hint: 'Go to album',
            isButton: true,
            isFocusable: true,
            hasTapAction: true,
          ),
        );
        expect(tester.getSize(node).height, greaterThanOrEqualTo(44));

        // The whole of the target presses, the room over the words too.
        await tester.tapAt(tester.getRect(node).topCenter + const Offset(0, 2));
        await tester.tap(find.text('Salt Harbour'));
        expect(opened, 2);

        // The collapse control is the first stop, the title the next.
        await tester.sendKeyEvent(LogicalKeyboardKey.tab);
        await tester.sendKeyEvent(LogicalKeyboardKey.tab);
        await tester.pump();
        expect(tester.getSemantics(node), isSemantics(isFocused: true));
        await tester.sendKeyEvent(LogicalKeyboardKey.enter);
        expect(opened, 3);
        expect(collapsed, 0);

        // A pull on it still brings the player down.
        await tester.drag(find.text('Salt Harbour'), const Offset(0, 400));
        await tester.pumpAndSettle();
        expect(collapsed, 1);
        expect(opened, 3);
        semantics.dispose();
      });

      testWidgets('a pointer over one underlines it', (tester) async {
        await _pumpAt(
          tester,
          face(title: link('album', () {})),
          size: const Size(420, 880),
        );
        TextDecoration? line() =>
            tester.widget<Text>(find.text('Salt Harbour')).style?.decoration;
        expect(line(), TextDecoration.none);
        final mouse = await tester.createGesture(kind: PointerDeviceKind.mouse);
        await mouse.addPointer(location: Offset.zero);
        addTearDown(mouse.removePointer);
        await mouse.moveTo(tester.getCenter(find.text('Salt Harbour')));
        await tester.pump();
        expect(line(), TextDecoration.underline);
        expect(
          RendererBinding.instance.mouseTracker.debugDeviceActiveCursor(1),
          SystemMouseCursors.click,
        );
        await mouse.moveTo(Offset.zero);
        await tester.pump();
        expect(line(), TextDecoration.none);
      });

      // Phone portrait, a desktop window, and side by side.
      for (final size in const <Size>[
        Size(420, 880),
        Size(1280, 900),
        Size(900, 440),
      ]) {
        testWidgets('neither moves the face at ${size.width.toInt()} px', (
          tester,
        ) async {
          List<Rect> placed() => <Rect>[
            for (final part in <Finder>[
              find.byType(ArtworkImage),
              find.text('Salt Harbour'),
              find.text('Nightjar'),
              find.byType(SeekCluster),
              find.byType(TransportCluster),
            ])
              tester.getRect(part),
          ];
          await _pumpAt(tester, face(size: size), size: size);
          expect(find.bySemanticsIdentifier('album'), findsNothing);
          final plain = placed();
          await _pumpAt(
            tester,
            face(
              title: link('album', () {}),
              artist: link('artist', () {}),
              size: size,
            ),
            size: size,
          );
          expect(placed(), plain);
          final title = tester.getRect(find.bySemanticsIdentifier('album'));
          final artist = tester.getRect(find.bySemanticsIdentifier('artist'));
          expect(title.height, greaterThanOrEqualTo(44));
          expect(artist.top, greaterThanOrEqualTo(title.bottom));
        });
      }

      // Windows with no room for the artwork, or for all of the controls: a
      // small phone on its side, a small desktop window with a book's
      // chapters along its foot.
      for (final (width, height, row) in <(double, double, double)>[
        (800, 360, 92),
        (844, 390, 92),
        (640, 360, 92),
        (800, 600, 300),
        (420, 600, 300),
      ]) {
        testWidgets('a linked title takes no height from a player short of it, '
            '${width.toInt()}x${height.toInt()}', (tester) async {
          final size = Size(width, height);
          Widget player({NowPlayingLink? title}) => SizedBox.fromSize(
            size: size,
            child: PlayerScaffold(
              now: _music,
              titleLink: title,
              titleTrailing: const SizedBox(width: 272, height: 44),
              transport: TransportCluster(playing: true, onPlayPause: () {}),
              seek: SeekCluster(now: _music, onSeek: (_) {}),
              actionRow: SizedBox(
                key: const Key('row'),
                width: 200,
                height: row,
              ),
            ),
          );
          ({Rect title, Rect row, double extent}) placed() => (
            title: tester.getRect(find.text('Salt Harbour')),
            row: tester.getRect(find.byKey(const Key('row'))),
            extent: tester
                .stateList<ScrollableState>(find.byType(Scrollable))
                .map((s) => s.position.maxScrollExtent)
                .reduce((a, b) => a > b ? a : b),
          );
          await _pumpAt(tester, player(), size: size);
          final plain = placed();
          await _pumpAt(
            tester,
            player(title: link('album', () {})),
            size: size,
          );
          expect(placed(), plain);
        });
      }

      testWidgets('an episode\'s title is a full target under its show', (
        tester,
      ) async {
        const size = Size(420, 880);
        await _pumpAt(
          tester,
          face(
            title: link('episode', () {}),
            overline: WaxButton(
              label: 'The Harbour Hour',
              kind: WaxButtonKind.inline,
              semanticsId: 'show',
              onPressed: () {},
            ),
          ),
          size: size,
        );
        final title = tester.getRect(find.bySemanticsIdentifier('episode'));
        final show = tester.getRect(find.bySemanticsIdentifier('show'));
        expect(title.height, greaterThanOrEqualTo(44));
        expect(show.height, greaterThanOrEqualTo(44));
        expect(title.top, greaterThanOrEqualTo(show.bottom));
      });
    });

    testWidgets('a wrapped overline link lines up with the centred title', (
      tester,
    ) async {
      const show =
          'My Favorite Murder with Karen Kilgariff and Georgia Hardstark';
      await _pumpAt(
        tester,
        SizedBox(
          width: 360,
          height: 760,
          child: PlayerScaffold(
            now: _podcast,
            titleOverline: WaxButton(
              label: show,
              kind: WaxButtonKind.inline,
              onPressed: () {},
            ),
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: null,
          ),
        ),
        size: const Size(360, 760),
      );
      final link = tester.renderObject<RenderParagraph>(find.text(show));
      expect(link.size.height, greaterThan(link.preferredLineHeight * 1.5));
      expect(link.textAlign, TextAlign.center);
    });

    // A live face has nothing to seek, and the slot drawn empty was a
    // gap in the middle of the face. Null takes it out with its own gap,
    // leaving the title block's gap to the transport.
    for (final (name, size, gap) in <(String, Size, double)>[
      ('portrait', const Size(420, 800), WaxSpace.s20),
      ('landscape', const Size(800, 400), WaxSpace.s16),
    ]) {
      testWidgets('no seek draws no slot and no gap for one, $name', (
        tester,
      ) async {
        await _pumpAt(
          tester,
          SizedBox(
            width: size.width,
            height: size.height,
            child: PlayerScaffold(
              now: _music,
              transport: TransportCluster(playing: true, onPlayPause: () {}),
              seek: null,
            ),
          ),
          size: size,
        );
        expect(tester.takeException(), isNull);
        expect(find.byType(WaxSeekBar), findsNothing);
        final subtitle = tester.getRect(find.text('Nightjar'));
        final transport = tester.getRect(find.byType(TransportCluster));
        expect(transport.top - subtitle.bottom, moreOrLessEquals(gap));
      });
    }

    group('the controls under the cover', () {
      // Each face as the app fills it: a caption line held, a rating
      // row, a level, verbs, and the spoken faces' bottom region.
      NowPlayingData nowFor(WaxDomain domain) => switch (domain) {
        WaxDomain.radio => _station,
        WaxDomain.podcasts => _podcast,
        _ => _music,
      };

      Widget face(WaxDomain domain) {
        final spoken = domain == WaxDomain.podcasts;
        final now = nowFor(domain);
        return PlayerScaffold(
          now: now,
          onCollapse: () {},
          artworkCaptionReserved: true,
          subtitleOverride: now.live ? const LiveLine('Ora Lune') : null,
          titleTrailing: now.live
              ? null
              : const SizedBox(width: 272, height: 44),
          seek: now.live ? null : SeekCluster(now: now, onSeek: (_) {}),
          transport: TransportCluster(
            playing: true,
            live: now.live,
            onPlayPause: () {},
            onSkipBack: spoken ? () {} : null,
            onSkipForward: spoken ? () {} : null,
          ),
          volume: WaxSlider(value: 0.6, onChanged: (_) {}, label: 'Volume'),
          actionRow: WaxIconButton(
            glyph: WaxIcons.more,
            label: 'More',
            onPressed: () {},
          ),
          bottomRegion: now.live
              ? null
              : SizedBox(width: double.infinity, height: spoken ? 200 : 88),
        );
      }

      // Above the cover, and between its caption and the title block.
      Future<(double, double)> spacing(
        WidgetTester tester,
        WaxDomain domain,
      ) async {
        await _pumpAt(
          tester,
          SizedBox(width: 600, height: 1080, child: face(domain)),
          size: const Size(600, 1080),
        );
        expect(tester.takeException(), isNull);
        final header = tester.getRect(find.byType(NavigationToolbar));
        final art = tester.getRect(find.byType(ArtworkImage).first);
        final caption = tester.getRect(find.byType(ArtworkCaption));
        final title = tester.getRect(
          find.byWidgetPredicate(
            (w) =>
                w is Text && w.data == nowFor(domain).title && w.maxLines == 2,
          ),
        );
        return (art.top - header.bottom, title.top - caption.bottom);
      }

      for (final domain in <WaxDomain>[WaxDomain.radio, WaxDomain.podcasts]) {
        testWidgets('follow the ${domain.name} cover rather than the window', (
          tester,
        ) async {
          final (_, gap) = await spacing(tester, domain);
          expect(gap, lessThanOrEqualTo(WaxSpace.s48));
        });
      }

      testWidgets('leave a shrinking cover room for its caption', (
        tester,
      ) async {
        // A cover floored at its smallest still draws its caption under
        // it, into the gutter the extent left.
        for (var height = 560.0; height <= 820; height += 4) {
          await _pumpAt(
            tester,
            SizedBox(width: 420, height: height, child: face(WaxDomain.music)),
            size: Size(420, height),
          );
          expect(tester.takeException(), isNull, reason: '420x$height');
        }
      });

      testWidgets('stay where they were on the music face', (tester) async {
        // Its slack is small, so the cover still centres between the
        // header and the controls, and the controls end where they did.
        final (above, gap) = await spacing(tester, WaxDomain.music);
        expect(gap, moreOrLessEquals(above, epsilon: 1));
        Rect around(Type type) => tester.getRect(
          find
              .ancestor(
                of: find.byType(TransportCluster),
                matching: find.byType(type),
              )
              .first,
        );
        expect(
          around(SingleChildScrollView).bottom,
          moreOrLessEquals(around(CustomMultiChildLayout).bottom, epsilon: 1),
        );
      });
    });

    testWidgets('fits a short, wide window', (tester) async {
      // 900x600 is not compact, so it takes the portrait arrangement:
      // artwork sized off width alone did not fit the height left over
      // after the title block, seek cluster, and transport.
      await _pumpAt(
        tester,
        SizedBox(
          width: 900,
          height: 600,
          child: PlayerScaffold(
            now: _music,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(900, 600),
      );
      expect(tester.takeException(), isNull);
    });

    testWidgets('a caption too long for its line gives way to its fallback', (
      tester,
    ) async {
      const whole = 'Back cover: Art set by hand';
      const part = 'Art set by hand';
      double widthOf(String text) {
        final painter = TextPainter(
          text: TextSpan(text: text, style: WaxType.caption),
          textDirection: TextDirection.ltr,
        )..layout();
        final width = painter.width;
        painter.dispose();
        return width;
      }

      for (final (width, shown) in <(double, String)>[
        (widthOf(whole) + 8, whole),
        ((widthOf(whole) + widthOf(part)) / 2, part),
      ]) {
        await tester.pumpWidget(
          MaterialApp(
            theme: buildWaxTheme(),
            home: Center(
              child: SizedBox(
                width: width,
                child: const ArtworkCaption(whole, fallback: part),
              ),
            ),
          ),
        );
        final text = tester.widget<Text>(
          find.descendant(
            of: find.byType(ArtworkCaption),
            matching: find.byType(Text),
          ),
        );
        expect(text.data, shown, reason: 'at $width px');
      }
    });

    testWidgets('a caption is given the width beside a cover a short window '
        'shrinks', (tester) async {
      const whole = 'Back cover: Art from Cover Art Archive';
      await _pumpAt(
        tester,
        PlayerScaffold(
          now: _music,
          artworkCaption: whole,
          artworkCaptionFallback: 'Art from Cover Art Archive',
          transport: TransportCluster(playing: true, onPlayPause: () {}),
          seek: SeekCluster(now: _music, onSeek: (_) {}),
          volume: const SizedBox(height: 48),
          actionRow: const SizedBox(height: 48),
        ),
        size: const Size(1280, 600),
      );

      expect(tester.takeException(), isNull);
      expect(find.text(whole), findsOneWidget);
      final cover = tester.getRect(find.byType(ArtworkImage));
      final caption = tester.getRect(find.text(whole));
      expect(caption.width, greaterThan(cover.width));
      expect(caption.center.dx, moreOrLessEquals(cover.center.dx, epsilon: 1));
    });

    testWidgets('a source caption sits under the hero and still fits', (
      tester,
    ) async {
      // The caption is drawn inside the slot the hero was measured
      // into, so the artwork has to give up its height rather than the
      // column overflowing by a line. A short window is where that
      // shows: there is no slack to absorb it.
      await _pumpAt(
        tester,
        SizedBox(
          width: 420,
          height: 620,
          child: PlayerScaffold(
            now: _music,
            artworkCaption: 'From the Cover Art Archive',
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(420, 620),
      );
      expect(tester.takeException(), isNull);

      final caption = tester.getRect(find.text('From the Cover Art Archive'));
      final art = tester.getRect(find.byType(ArtworkImage).first);
      expect(
        caption.top,
        greaterThanOrEqualTo(art.bottom),
        reason: 'the caption belongs under the picture it describes',
      );
      expect(
        caption.width,
        lessThanOrEqualTo(art.width + 1),
        reason: 'bounded by the artwork, so a long provider name wraps',
      );
    });

    for (final step in androidTextSteps) {
      testWidgets('a source caption still fits at Android x$step', (
        tester,
      ) async {
        // Android grows a caption more than it grows a 24 px size, so the
        // room the cover gives up is the caption's growth, not that size's.
        await _pumpAt(
          tester,
          SizedBox(
            width: 420,
            height: 620,
            child: PlayerScaffold(
              now: _music,
              artworkCaption: 'From the Cover Art Archive',
              transport: TransportCluster(playing: true, onPlayPause: () {}),
              seek: SeekCluster(now: _music, onSeek: (_) {}),
            ),
          ),
          size: const Size(420, 620),
          textScaler: AndroidTextScaler(step),
        );
        expect(tester.takeException(), isNull);

        // The cover and its caption inside the extent the hero was given.
        final slot = tester
            .renderObject<RenderBox>(
              find
                  .descendant(
                    of: find.byType(CustomMultiChildLayout),
                    matching: find.byType(LayoutBuilder),
                  )
                  .first,
            )
            .constraints;
        final extent = math.min(slot.maxWidth, slot.maxHeight - WaxSpace.s32);
        final art = tester.getRect(find.byType(ArtworkImage).first);
        final caption = tester.getRect(find.text('From the Cover Art Archive'));
        expect(art.width, lessThan(extent), reason: 'the extent binds');
        expect(caption.bottom - art.top, lessThanOrEqualTo(extent + 0.01));
      });
    }

    testWidgets('a reserved caption line holds the cover still', (
      tester,
    ) async {
      // The mark arrives from a read drawn after the first frame and is
      // absent for a library nothing has enriched, and on radio it turns
      // over with the songs. Without the slot held the cover is drawn at
      // one extent and then another - mid-Hero flight from the deck bar,
      // on a window narrow enough for the extent to bind.
      Future<Rect> heroBox({String? caption, required bool reserved}) async {
        await _pumpAt(
          tester,
          SizedBox(
            width: 420,
            height: 620,
            child: PlayerScaffold(
              now: _music,
              artworkCaption: caption,
              artworkCaptionReserved: reserved,
              transport: TransportCluster(playing: true, onPlayPause: () {}),
              seek: SeekCluster(now: _music, onSeek: (_) {}),
            ),
          ),
          size: const Size(420, 620),
        );
        return tester.getRect(find.byType(ArtworkImage).first);
      }

      // The whole rect, not its width: reserving the extent without
      // standing in the box for it leaves the cover the same size and
      // moves it up the screen, which is the same jump.
      final waiting = await heroBox(reserved: true);
      final arrived = await heroBox(
        caption: 'From the Cover Art Archive',
        reserved: true,
      );
      expect(waiting, arrived);

      // And a face that reserves nothing still gets the whole extent.
      final never = await heroBox(reserved: false);
      expect(never.width, greaterThan(arrived.width));
    });

    testWidgets('the provenance centres against the header, not the gap', (
      tester,
    ) async {
      await _pumpAt(
        tester,
        SizedBox(
          width: 900,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () {},
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
            // Three controls against one: the asymmetry is the whole
            // point, and it is what a centre taken from the leftover
            // space gets wrong.
            trailingHeaderActions: <Widget>[
              WaxIconButton(
                glyph: WaxIcons.cast,
                label: 'Play on another device',
                onPressed: () {},
              ),
              WaxIconButton(
                glyph: WaxIcons.downloads,
                label: 'Download',
                onPressed: () {},
              ),
              WaxIconButton(
                glyph: WaxIcons.more,
                label: 'More',
                onPressed: () {},
              ),
            ],
          ),
        ),
        size: const Size(900, 880),
      );

      final provenance = tester.getRect(find.text('Playing from Salt Harbour'));
      final surface = tester.getRect(find.byType(PlayerScaffold));
      expect(provenance.center.dx, moreOrLessEquals(surface.center.dx));
    });

    testWidgets('the header grows with the type rather than spilling', (
      tester,
    ) async {
      // The toolbar lays its middle out inside the height the bar
      // states and nothing clips it, so a bar pinned to one touch target
      // paints a large accessibility size over the artwork below.
      Future<Rect> headerAt(double scale) async {
        await _pumpAt(
          tester,
          MediaQuery(
            data: MediaQueryData(textScaler: TextScaler.linear(scale)),
            child: SizedBox(
              width: 900,
              height: 880,
              child: PlayerScaffold(
                now: _music,
                onCollapse: () {},
                transport: TransportCluster(playing: true, onPlayPause: () {}),
                seek: SeekCluster(now: _music, onSeek: (_) {}),
              ),
            ),
          ),
          size: const Size(900, 880),
        );
        return tester.getRect(find.text('Playing from Salt Harbour'));
      }

      // The bar the provenance sits in, found through the button beside
      // it: the toolbar gives both slots the bar's own height.
      Rect bar() => tester.getRect(
        find
            .ancestor(
              of: find.byType(NavigationToolbar),
              matching: find.byType(SizedBox),
            )
            .first,
      );

      final plain = await headerAt(1);
      final plainBar = bar();
      expect(plainBar.height, WaxSpace.touchTarget);
      expect(plain.height, lessThanOrEqualTo(plainBar.height));

      final large = await headerAt(3);
      final largeBar = bar();
      expect(largeBar.height, greaterThan(plainBar.height));
      expect(
        large.height,
        lessThanOrEqualTo(largeBar.height),
        reason: 'the provenance stays inside the bar it is laid out in',
      );
    });

    testWidgets('a click beside the provenance collapses the player', (
      tester,
    ) async {
      // The middle is only as wide as its own text now, so the run
      // between it and the trailing island is bare surface - which is
      // what dismisses.
      var collapsed = 0;
      await _pumpAt(
        tester,
        SizedBox(
          width: 900,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () => collapsed++,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
            trailingHeaderActions: <Widget>[
              WaxIconButton(
                glyph: WaxIcons.more,
                label: 'More',
                onPressed: () {},
              ),
            ],
          ),
        ),
        size: const Size(900, 880),
      );

      final provenance = tester.getRect(find.text('Playing from Salt Harbour'));
      await tester.tapAt(
        Offset(provenance.right + WaxSpace.s24, provenance.center.dy),
      );
      await tester.pump();
      expect(collapsed, 1);
    });

    testWidgets('the title block centres every line on its own width', (
      tester,
    ) async {
      // Centred as a pair with `titleTrailing`, the title sat left of
      // centre while the subtitle did not. Every alignment screenshot.
      await _pumpAt(
        tester,
        SizedBox(
          width: 420,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            // The shape the item faces carry: six 44 px buttons and a
            // gap, which is most of the content box.
            titleTrailing: const SizedBox(
              key: Key('rating'),
              width: 272,
              height: 44,
            ),
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(420, 880),
      );

      final title = tester.getRect(find.text('Salt Harbour'));
      final subtitle = tester.getRect(find.text('Nightjar'));
      final rating = tester.getRect(find.byKey(const Key('rating')));

      expect(
        rating.top,
        greaterThanOrEqualTo(subtitle.bottom),
        reason: 'its own line, under the subtitle rather than beside the title',
      );
      expect(title.center.dx, moreOrLessEquals(subtitle.center.dx, epsilon: 1));
      expect(title.center.dx, moreOrLessEquals(rating.center.dx, epsilon: 1));
    });

    testWidgets('the end of a queue greys next rather than dropping it', (
      tester,
    ) async {
      // Two questions, one slot before this: onNext asks whether the
      // surface offers a next at all - a spoken-word face does not - and
      // answering "nowhere to go" with null would take the button out of
      // the row and re-centre the transport under the listener's thumb.
      final semantics = tester.ensureSemantics();
      await _pumpAt(
        tester,
        SizedBox(
          width: 420,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            transport: TransportCluster(
              playing: true,
              onPlayPause: () {},
              onPrevious: () {},
              onNext: () {},
              canNext: false,
            ),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(420, 880),
      );

      final node = tester.getSemantics(find.bySemanticsLabel('Next'));
      expect(
        node.getSemanticsData().hasAction(SemanticsAction.tap),
        isFalse,
        reason: 'drawn, and reported dead rather than left to its tint',
      );
      semantics.dispose();
    });

    group('the hero', () {
      Future<double> heroAt(
        WidgetTester tester,
        Size size, {
        NowPlayingData now = _music,
      }) async {
        await _pumpAt(
          tester,
          SizedBox(
            width: size.width,
            height: size.height,
            child: PlayerScaffold(
              now: now,
              transport: TransportCluster(playing: true, onPlayPause: () {}),
              seek: SeekCluster(now: now, onSeek: (_) {}),
            ),
          ),
          size: size,
        );
        return tester.widget<ArtworkImage>(find.byType(ArtworkImage)).size;
      }

      testWidgets('grows with the window rather than sitting at a flat cap', (
        tester,
      ) async {
        final phone = await heroAt(tester, const Size(420, 880));
        final desktop = await heroAt(tester, const Size(1280, 1000));

        expect(
          desktop,
          greaterThan(phone),
          reason: 'a window with room to fill drew a phone-sized square',
        );
      });

      testWidgets('keeps podcasts smaller without shrinking them', (
        tester,
      ) async {
        // One cap, so the ratio is taken once. Against a per-arrangement
        // cap it was a reduction of a reduction, and landscape - which
        // has the least room to start with - lost a third of its cover.
        for (final window in <Size>[
          const Size(1280, 1000), // portrait, desktop
          const Size(568, 320), // landscape, phone
          const Size(1280, 400), // landscape, short desktop window
        ]) {
          final music = await heroAt(tester, window);
          final show = await heroAt(tester, window, now: _podcast);

          expect(
            show,
            lessThanOrEqualTo(music),
            reason: 'a show cover is the same square every episode: $window',
          );
          expect(
            show,
            greaterThanOrEqualTo(200),
            reason: 'and never smaller than it was drawn before: $window',
          );
        }
      });
    });

    testWidgets('renders the provenance line from the data', (tester) async {
      await _pumpAt(
        tester,
        SizedBox(
          width: 420,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(420, 880),
      );
      expect(find.text('Playing from Salt Harbour'), findsOneWidget);
    });

    // The face with the most under its artwork: the volume slot and the
    // action row are what the music rebuild added, and they are what a
    // hero sized off a fraction of the window overflows on.
    for (final size in <Size>[
      Size(360, 640),
      Size(412, 732),
      Size(320, 480),
      Size(900, 600),
      Size(1280, 800),
    ]) {
      testWidgets(
        'a full face fits ${size.width.toInt()}x${size.height.toInt()}',
        (tester) async {
          await _pumpAt(
            tester,
            SizedBox(
              width: size.width,
              height: size.height,
              child: PlayerScaffold(
                now: _music,
                transport: TransportCluster(
                  playing: true,
                  onPlayPause: () {},
                  onPrevious: () {},
                  onNext: () {},
                  onShuffle: () {},
                  onRepeat: () {},
                ),
                seek: SeekCluster(now: _music, onSeek: (_) {}),
                volume: WaxSlider(
                  value: 0.6,
                  onChanged: (_) {},
                  label: 'Volume',
                ),
                actionRow: Row(
                  mainAxisAlignment: MainAxisAlignment.center,
                  children: <Widget>[
                    WaxIconButton(
                      glyph: WaxIcons.queue,
                      label: 'Queue',
                      onPressed: () {},
                    ),
                    WaxIconButton(
                      glyph: WaxIcons.more,
                      label: 'More',
                      onPressed: () {},
                    ),
                  ],
                ),
              ),
            ),
            size: size,
          );
          expect(tester.takeException(), isNull);
        },
      );
    }

    // Compact landscape takes the other arrangement entirely, and every
    // size in the sweep above takes the portrait one - which is how a
    // volume row and an action row were added to a column with no room
    // for them and nothing said so. 568x320 is a phone on its side.
    for (final size in <Size>[
      Size(568, 320),
      Size(480, 320),
      Size(740, 360),
      Size(844, 390),
    ]) {
      testWidgets('a full face fits landscape ${size.width.toInt()}x'
          '${size.height.toInt()}', (tester) async {
        await _pumpAt(
          tester,
          SizedBox(
            width: size.width,
            height: size.height,
            child: PlayerScaffold(
              now: _music,
              transport: TransportCluster(
                playing: true,
                onPlayPause: () {},
                onPrevious: () {},
                onNext: () {},
                onShuffle: () {},
                onRepeat: () {},
              ),
              seek: SeekCluster(now: _music, onSeek: (_) {}),
              volume: WaxSlider(value: 0.6, onChanged: (_) {}, label: 'Volume'),
              actionRow: Row(
                mainAxisAlignment: MainAxisAlignment.center,
                children: <Widget>[
                  WaxIconButton(
                    glyph: WaxIcons.queue,
                    label: 'Queue',
                    onPressed: () {},
                  ),
                  WaxIconButton(
                    glyph: WaxIcons.more,
                    label: 'More',
                    onPressed: () {},
                  ),
                ],
              ),
            ),
          ),
          size: size,
        );
        expect(tester.takeException(), isNull);
        // The transport is the widest thing that does not wrap, so it
        // is what says whether the column got the room it needs.
        expect(find.byType(TransportCluster), findsOneWidget);
      });
    }

    testWidgets('the surface offers a screen reader no scroll to fall out of', (
      tester,
    ) async {
      // A vertical drag left in the semantics tree publishes scrollUp
      // and scrollDown on the surface, and a screen-reader scroll
      // synthesises a drag long enough to cross the dismiss threshold:
      // swiping to read the player would close it.
      final handle = tester.ensureSemantics();
      var collapsed = 0;
      await _pumpAt(
        tester,
        SizedBox(
          width: 420,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () => collapsed++,
            ids: const PlayerIds(surface: 'player-surface'),
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(420, 880),
      );

      final data = tester
          .getSemantics(find.bySemanticsIdentifier('player-surface'))
          .getSemanticsData();
      expect(data.actions & SemanticsAction.scrollDown.index, 0);
      expect(data.actions & SemanticsAction.scrollUp.index, 0);
      expect(collapsed, 0);
      handle.dispose();
    });

    testWidgets('the surface is a handle on the player, not a sink for it', (
      tester,
    ) async {
      // A container that leaves its children implicit swallows their
      // text: the title, the artist, and both timecodes fold into the
      // surface's own label, addressable nowhere else, and a screen
      // reader gets one string that counts up once a second.
      final handle = tester.ensureSemantics();
      await _pumpAt(
        tester,
        SizedBox(
          width: 420,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            ids: const PlayerIds(surface: 'player-surface'),
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(420, 880),
      );

      expect(
        tester
            .getSemantics(find.bySemanticsIdentifier('player-surface'))
            .getSemanticsData()
            .label,
        isEmpty,
      );
      for (final label in <String>[
        'Salt Harbour',
        'Nightjar',
        '2:41',
        '4:05',
      ]) {
        expect(find.bySemanticsLabel(label), findsOneWidget, reason: label);
      }
      handle.dispose();
    });

    testWidgets('a short drag springs back rather than collapsing', (
      tester,
    ) async {
      var collapsed = 0;
      await _pumpAt(
        tester,
        SizedBox(
          width: 420,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () => collapsed++,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(420, 880),
      );

      // From the title block, which is not a control: a drag started on
      // the seek bar belongs to the seek bar.
      await tester.drag(find.text('Nightjar'), const Offset(0, 60));
      await tester.pumpAndSettle();
      expect(collapsed, 0);
      // And it comes back: a surface left 60 px down is the gesture
      // half-applied.
      expect(
        tester.getTopLeft(find.text('Nightjar')).dy,
        closeTo(tester.getTopLeft(find.text('Salt Harbour')).dy + 30, 30),
      );
    });

    testWidgets('a long drag collapses the player', (tester) async {
      var collapsed = 0;
      await _pumpAt(
        tester,
        SizedBox(
          width: 420,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () => collapsed++,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(420, 880),
      );

      await tester.drag(find.text('Nightjar'), const Offset(0, 400));
      await tester.pumpAndSettle();
      expect(collapsed, 1);
    });

    group('a hero that turns', () {
      var turned = 0;
      var collapsed = 0;

      Future<void> pumpTurning(
        WidgetTester tester,
        Size size, {
        bool turns = true,
      }) async {
        turned = 0;
        collapsed = 0;
        await _pumpAt(
          tester,
          SizedBox(
            width: size.width,
            height: size.height,
            child: PlayerScaffold(
              now: _music,
              onCollapse: () => collapsed++,
              onArtworkTap: turns ? () => turned++ : null,
              artworkLabel: turns ? 'Artwork 1 of 3' : null,
              ids: const PlayerIds(artwork: 'player-artwork'),
              transport: TransportCluster(playing: true, onPlayPause: () {}),
              seek: SeekCluster(now: _music, onSeek: (_) {}),
            ),
          ),
          size: size,
        );
      }

      testWidgets('a tap turns it rather than leaving', (tester) async {
        await pumpTurning(tester, const Size(420, 880));
        await tester.tap(find.byType(ArtworkImage));
        await tester.pump();
        expect((turned, collapsed), (1, 0));
      });

      for (final (name, size) in <(String, Size)>[
        ('portrait', const Size(420, 880)),
        ('landscape', const Size(740, 360)),
      ]) {
        testWidgets('a pull from the art still takes it down ($name)', (
          tester,
        ) async {
          await pumpTurning(tester, size);
          await tester.drag(find.byType(ArtworkImage), const Offset(0, 400));
          await tester.pumpAndSettle();
          expect((turned, collapsed), (0, 1));
        });
      }

      testWidgets('a reader and a keyboard reach it', (tester) async {
        final handle = tester.ensureSemantics();
        await pumpTurning(tester, const Size(420, 880));
        final data = tester
            .getSemantics(find.bySemanticsIdentifier('player-artwork'))
            .getSemanticsData();
        expect(data.label, 'Artwork 1 of 3');
        expect(data.hasAction(SemanticsAction.tap), isTrue);
        expect(data.flagsCollection.isButton, isTrue);
        expect(data.flagsCollection.isFocused, isNot(Tristate.none));
        handle.dispose();
      });

      testWidgets('Enter and Space turn it from the keyboard', (tester) async {
        await pumpTurning(tester, const Size(420, 880));
        Focus.of(tester.element(find.byType(ArtworkImage))).requestFocus();
        await tester.pump();
        await tester.sendKeyEvent(LogicalKeyboardKey.enter);
        await tester.sendKeyEvent(LogicalKeyboardKey.space);
        await tester.pump();
        expect((turned, collapsed), (2, 0));
      });

      testWidgets('the art stays one element as it starts turning', (
        tester,
      ) async {
        Widget face({required bool turns}) => SizedBox(
          width: 420,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onArtworkTap: turns ? () {} : null,
            artworkLabel: turns ? 'Artwork 1 of 2' : null,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        );
        await _pumpAt(tester, face(turns: false), size: const Size(420, 880));
        final hero = tester.state(find.byType(Hero));
        await _pumpAt(tester, face(turns: true), size: const Size(420, 880));
        expect(tester.state(find.byType(Hero)), same(hero));
        await _pumpAt(tester, face(turns: false), size: const Size(420, 880));
        expect(tester.state(find.byType(Hero)), same(hero));
      });

      testWidgets('the art moves with a turn to landscape and back', (
        tester,
      ) async {
        await pumpTurning(tester, const Size(420, 880));
        final hero = tester.state(find.byType(Hero));
        for (final size in <Size>[const Size(740, 360), const Size(420, 880)]) {
          await pumpTurning(tester, size);
          await tester.pumpAndSettle();
          expect(tester.takeException(), isNull);
          expect(tester.state(find.byType(Hero)), same(hero));
        }
      });

      testWidgets('one picture is no control at all', (tester) async {
        final handle = tester.ensureSemantics();
        await pumpTurning(tester, const Size(420, 880), turns: false);
        expect(find.bySemanticsIdentifier('player-artwork'), findsNothing);
        await tester.tap(find.byType(ArtworkImage));
        await tester.pump();
        expect((turned, collapsed), (0, 0));
        handle.dispose();
      });
    });

    testWidgets('a mouse drag over the caption selects rather than dismisses', (
      tester,
    ) async {
      // The pull-down is a finger's; a mouse's drag is a selection of
      // the caption, which the surface took for a dismissal.
      var collapsed = 0;
      await _pumpAt(
        tester,
        SizedBox(
          width: 420,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () => collapsed++,
            artworkCaption: 'From the Cover Art Archive',
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(420, 880),
      );

      final caption = tester.getRect(find.text('From the Cover Art Archive'));
      final gesture = await tester.startGesture(
        caption.centerLeft + const Offset(2, 0),
        kind: PointerDeviceKind.mouse,
      );
      await tester.pump();
      // In the small steps a real mouse reports: the surface's drag wins
      // a race it would lose to one long move.
      for (var step = 1; step <= 60; step++) {
        await gesture.moveBy(const Offset(0, 1.5));
        await tester.pump();
      }
      await gesture.moveTo(caption.centerRight + const Offset(-2, 300));
      await tester.pump();
      await gesture.up();
      await tester.pumpAndSettle();
      expect(collapsed, 0);
    });

    testWidgets(
      'a two-finger pull averages its fingers where the platform does',
      variant: TargetPlatformVariant.only(TargetPlatform.iOS),
      (tester) async {
        // iOS follows both fingers; the recognizer once followed only the
        // latest, so a pull whose first finger moved went nowhere.
        var collapsed = 0;
        await _pumpAt(
          tester,
          SizedBox(
            width: 420,
            height: 880,
            child: PlayerScaffold(
              now: _music,
              onCollapse: () => collapsed++,
              transport: TransportCluster(playing: true, onPlayPause: () {}),
              seek: SeekCluster(now: _music, onSeek: (_) {}),
            ),
          ),
          size: const Size(420, 880),
        );
        final at = tester.getCenter(find.text('Nightjar'));
        final first = await tester.startGesture(at, pointer: 1);
        final second = await tester.startGesture(
          at + const Offset(60, 0),
          pointer: 2,
        );
        for (var step = 0; step < 40; step++) {
          await first.moveBy(const Offset(0, 12));
          await tester.pump(const Duration(milliseconds: 16));
        }
        await first.up();
        await second.up();
        await tester.pumpAndSettle();
        expect(collapsed, 1);
      },
    );

    testWidgets('a caption that comes and goes mounts no selection area', (
      tester,
    ) async {
      Widget face(String? caption) => SizedBox(
        width: 420,
        height: 880,
        child: PlayerScaffold(
          now: _music,
          artworkCaption: caption,
          artworkCaptionReserved: true,
          transport: TransportCluster(playing: true, onPlayPause: () {}),
        ),
      );
      await _pumpAt(tester, face(null), size: const Size(420, 880));
      expect(find.byType(SelectableRegion), findsNothing);

      await _pumpAt(
        tester,
        face('From the Cover Art Archive'),
        size: const Size(420, 880),
      );
      expect(find.text('From the Cover Art Archive'), findsOneWidget);
      // One line, so plain text: a selectable area costs every web frame.
      expect(find.byType(SelectableRegion), findsNothing);
    });

    testWidgets('the space around the artwork drags too', (tester) async {
      // Most of a player is backdrop, and a dismissal that only worked
      // where a widget happened to be drawn would read as broken.
      var collapsed = 0;
      await _pumpAt(
        tester,
        SizedBox(
          width: 420,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () => collapsed++,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(420, 880),
      );

      // Hard against the left gutter, beside the hero rather than on it.
      await tester.dragFrom(const Offset(8, 300), const Offset(0, 400));
      await tester.pumpAndSettle();
      expect(collapsed, 1);
    });

    testWidgets('a flick collapses it without the distance', (tester) async {
      var collapsed = 0;
      await _pumpAt(
        tester,
        SizedBox(
          width: 420,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () => collapsed++,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(420, 880),
      );

      await tester.fling(find.text('Nightjar'), const Offset(0, 80), 1600);
      await tester.pumpAndSettle();
      expect(collapsed, 1);
    });

    testWidgets('a player with nowhere to collapse to takes no drag', (
      tester,
    ) async {
      await _pumpAt(
        tester,
        SizedBox(
          width: 420,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(420, 880),
      );
      final before = tester.getTopLeft(find.text('Nightjar'));
      await tester.drag(find.text('Nightjar'), const Offset(0, 200));
      await tester.pump();
      expect(tester.getTopLeft(find.text('Nightjar')), before);
    });

    // A pointer has no pull-down. On a wide window the content is a
    // 520 px column in the middle and the rest is backdrop, which is
    // where a mouse expects a modal surface to close from.
    testWidgets('a click off the content collapses the player', (tester) async {
      var collapsed = 0;
      await _pumpAt(
        tester,
        SizedBox(
          width: 900,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () => collapsed++,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(900, 880),
      );

      // Well outside the centred content box: (900 - 520) / 2 = 190 px
      // of gutter either side.
      await tester.tapAt(const Offset(40, 440));
      await tester.pump();
      expect(collapsed, 1);
    });

    testWidgets('a click on a greyed control keeps the player up', (
      tester,
    ) async {
      var collapsed = 0;
      await _pumpAt(
        tester,
        SizedBox(
          width: 900,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () => collapsed++,
            transport: TransportCluster(
              playing: true,
              onPlayPause: () {},
              onNext: () {},
              canNext: false,
            ),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(900, 880),
      );

      await tester.tap(find.bySemanticsLabel('Next'));
      await tester.pump();
      expect(collapsed, 0);
    });

    group('an island that moves under a press', () {
      // The bottom region grows on demand, the way an episode's notes
      // landing lifts the whole column.
      final tall = ValueNotifier<bool>(false);
      setUp(() => tall.value = false);

      Future<int Function()> pumpGrowing(WidgetTester tester) async {
        var collapsed = 0;
        await _pumpAt(
          tester,
          SizedBox(
            width: 900,
            height: 880,
            child: PlayerScaffold(
              now: _music,
              onCollapse: () => collapsed++,
              transport: TransportCluster(playing: true, onPlayPause: () {}),
              seek: SeekCluster(now: _music, onSeek: (_) {}),
              bottomRegion: ValueListenableBuilder<bool>(
                valueListenable: tall,
                builder: (_, value, _) =>
                    SizedBox(width: 300, height: value ? 160 : 40),
              ),
            ),
          ),
          size: const Size(900, 880),
        );
        return () => collapsed;
      }

      testWidgets('a press that began before it grew is not a dismissal', (
        tester,
      ) async {
        final collapsed = await pumpGrowing(tester);
        final gesture = await tester.startGesture(const Offset(40, 440));
        tall.value = true;
        await tester.pump();
        // Past the settle window, so only the press's own start decides.
        await tester.pump(const Duration(milliseconds: 400));
        await gesture.up();
        await tester.pump();
        expect(collapsed(), 0);
      });

      testWidgets('a second finger does not reset the first one\'s press', (
        tester,
      ) async {
        final collapsed = await pumpGrowing(tester);
        final first = await tester.startGesture(
          const Offset(40, 440),
          pointer: 1,
        );
        tall.value = true;
        await tester.pump();
        await tester.pump(const Duration(milliseconds: 400));
        final second = await tester.startGesture(
          const Offset(40, 300),
          pointer: 2,
        );
        await second.up();
        await first.up();
        await tester.pump();
        expect(collapsed(), 0);
      });

      testWidgets('a click landing as it grows is not a dismissal', (
        tester,
      ) async {
        final collapsed = await pumpGrowing(tester);
        tall.value = true;
        await tester.pump();
        await tester.tapAt(const Offset(40, 440));
        await tester.pump();
        expect(collapsed(), 0);
      });

      testWidgets('once it has settled, a click off the content dismisses', (
        tester,
      ) async {
        final collapsed = await pumpGrowing(tester);
        tall.value = true;
        await tester.pump();
        await tester.pump(const Duration(milliseconds: 400));
        await tester.tapAt(const Offset(40, 440));
        await tester.pump();
        expect(collapsed(), 1);
      });
    });

    testWidgets('a click on the content is not a dismissal', (tester) async {
      var collapsed = 0;
      await _pumpAt(
        tester,
        SizedBox(
          width: 900,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () => collapsed++,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(900, 880),
      );

      // The artwork, the title, and the slack between the clusters: all
      // content, none of it a way out. The last is the one that matters
      // -- a thumb that misses a control by a few pixels has not asked
      // to leave.
      await tester.tap(find.byType(ArtworkImage).first);
      await tester.tap(find.text('Nightjar'));
      await tester.tapAt(
        tester.getBottomLeft(find.text('Nightjar')) + const Offset(20, 4),
      );
      await tester.pump();
      expect(collapsed, 0);
    });

    testWidgets('a near-miss on a header control is not a dismissal', (
      tester,
    ) async {
      // A Row does not hit-test the slack around its children, so
      // without islanding the controls a thumb a few pixels off the
      // overflow menu falls through to the surface and shuts the player.
      var collapsed = 0;
      await _pumpAt(
        tester,
        SizedBox(
          width: 900,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () => collapsed++,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
            trailingHeaderActions: <Widget>[
              WaxIconButton(
                glyph: WaxIcons.more,
                label: 'More',
                onPressed: () {},
              ),
            ],
          ),
        ),
        size: const Size(900, 880),
      );

      // Just off each control, inside the gutter its island keeps. Not
      // on the controls themselves: the chevron collapsing when pressed
      // is the chevron working.
      final more = find.bySemanticsLabel('More');
      await tester.tapAt(tester.getTopLeft(more) - const Offset(2, 0));
      final collapse = find.bySemanticsLabel('Collapse player');
      await tester.tapAt(tester.getTopRight(collapse) + const Offset(2, 20));
      await tester.pump();
      expect(collapsed, 0);

      // The stretch between them is still the way out, which is what a
      // phone depends on: there the content box is the full width and
      // this is the only region left to tap.
      await tester.tapAt(const Offset(450, 20));
      await tester.pump();
      expect(collapsed, 1);
    });

    testWidgets('the header stretch is a way out too', (tester) async {
      var collapsed = 0;
      await _pumpAt(
        tester,
        SizedBox(
          width: 900,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () => collapsed++,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(900, 880),
      );

      // The empty run between the collapse button and the trailing
      // actions, which is backdrop wearing a Row.
      await tester.tapAt(const Offset(450, 20));
      await tester.pump();
      expect(collapsed, 1);
    });

    testWidgets('a player with nowhere to collapse to takes no click', (
      tester,
    ) async {
      // One policy for both gestures: a null onCollapse turns off the
      // pull-down and the click together, so a scaffold with no way out
      // cannot be half-dismissed.
      await _pumpAt(
        tester,
        SizedBox(
          width: 900,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(900, 880),
      );
      await tester.tapAt(const Offset(40, 440));
      await tester.pump();
      expect(tester.takeException(), isNull);
    });

    testWidgets('the dismissing surface publishes no tap of its own', (
      tester,
    ) async {
      // On web a tappable node is drawn as a rect with pointer-events
      // over its whole area: published, this one would be an unnamed
      // control the size of the window sitting over every control that
      // does have a name. The way out for a screen reader is the
      // collapse button, exactly as it was for the drag.
      final handle = tester.ensureSemantics();
      await _pumpAt(
        tester,
        SizedBox(
          width: 900,
          height: 880,
          child: PlayerScaffold(
            now: _music,
            onCollapse: () {},
            ids: const PlayerIds(surface: 'player-surface'),
            transport: TransportCluster(playing: true, onPlayPause: () {}),
            seek: SeekCluster(now: _music, onSeek: (_) {}),
          ),
        ),
        size: const Size(900, 880),
      );

      final data = tester
          .getSemantics(find.bySemanticsIdentifier('player-surface'))
          .getSemanticsData();
      expect(data.actions & SemanticsAction.tap.index, 0);
      handle.dispose();
    });
  });

  group('deck bar title block', () {
    testWidgets('the star rides with the text, not with the zone edge', (
      tester,
    ) async {
      // The subtitle row defaults to MainAxisSize.max, which stretches
      // the title block to the whole zone and strands whatever follows
      // it in the middle of the bar.
      await _pumpAt(
        tester,
        DeckBar(
          now: _music,
          sizeClass: WaxSizeClass.wide,
          actions: DeckBarActions(onPlayPause: () {}, onStar: (_) {}),
        ),
        size: const Size(1280, 200),
      );

      final title = tester.getRect(find.text('Salt Harbour'));
      final star = tester.getRect(find.bySemanticsLabel(RegExp('star|Star')));
      expect(star.left - title.right, lessThan(40));
    });
  });

  group('seek bar', () {
    testWidgets('a track with no length offers no seek', (tester) async {
      // Every position is a fraction of the duration, so at zero a scrub or
      // a keyboard step seeks to the start. Callers reach that without
      // meaning to, so the guard is in the widget.
      Duration? sought;
      await _pumpAt(
        tester,
        SizedBox(
          width: 400,
          child: WaxSeekBar(
            position: Duration.zero,
            duration: Duration.zero,
            onSeek: (value) => sought = value,
            semanticsId: 'seek',
          ),
        ),
        size: const Size(400, 200),
      );

      // Still a slider, one that says it cannot be used: the web build
      // swaps a node's element when it gains or loses its steps, and the
      // swap drops the element's identifier and a reader's place on it.
      final node = tester.getSemantics(find.bySemanticsIdentifier('seek'));
      final data = node.getSemanticsData();
      expect(data.hasAction(SemanticsAction.increase), isTrue);
      expect(data.flagsCollection.isEnabled, Tristate.isFalse);
      node.owner!.performAction(node.id, SemanticsAction.increase);
      await tester.pump();
      expect(sought, isNull, reason: 'a step at no length seeks nothing');
      await tester.tapAt(
        tester.getTopLeft(find.byType(WaxSeekBar)) + const Offset(200, 12),
      );
      await tester.pumpAndSettle();
      expect(sought, isNull);
    });

    testWidgets('a cancelled press releases the playhead', (tester) async {
      // A press that loses the gesture arena (press, then scroll the
      // page) never ends, and the scrub position it set used to stay put
      // for the life of the widget: the playhead froze there. Two
      // identical bars are drawn, one is pressed and cancelled, and the
      // painters have to agree afterwards.
      Duration? sought;
      const props = <String, Duration>{
        'position': Duration(seconds: 30),
        'duration': Duration(seconds: 100),
      };
      await _pumpAt(
        tester,
        Column(
          children: <Widget>[
            SizedBox(
              width: 400,
              child: WaxSeekBar(
                key: const Key('pressed'),
                position: props['position']!,
                duration: props['duration']!,
                onSeek: (value) => sought = value,
              ),
            ),
            SizedBox(
              width: 400,
              child: WaxSeekBar(
                key: const Key('untouched'),
                position: props['position']!,
                duration: props['duration']!,
                onSeek: (_) {},
              ),
            ),
          ],
        ),
        size: const Size(400, 400),
      );

      final pressed = find.byKey(const Key('pressed'));
      final gesture = await tester.startGesture(
        tester.getTopLeft(pressed) + const Offset(360, 12),
      );
      // Past the tap recogniser's deadline, so the press has actually
      // registered and moved the playhead before it is cancelled.
      await tester.pump(const Duration(milliseconds: 200));
      await gesture.cancel();
      await tester.pumpAndSettle();

      expect(sought, isNull, reason: 'a cancelled press must not seek');
      CustomPainter painterOf(Finder bar) => tester
          .widget<CustomPaint>(
            find.descendant(of: bar, matching: find.byType(CustomPaint)).first,
          )
          .painter!;
      expect(
        painterOf(pressed)
            .shouldRepaint(painterOf(find.byKey(const Key('untouched')))),
        isFalse,
        reason: 'the playhead is back where the data says it is',
      );
    });

    // Divisions along a bar that spans something with divisions in it:
    // a book's chapters under a whole-book envelope.
    testWidgets('marks are decoration, not a second slider', (tester) async {
      await _pumpAt(
        tester,
        SizedBox(
          width: 400,
          child: WaxSeekBar(
            position: const Duration(minutes: 10),
            duration: const Duration(hours: 1),
            marks: const <Duration>[
              Duration(minutes: 15),
              Duration(minutes: 40),
            ],
            onSeek: (_) {},
            semanticsId: 'seek',
          ),
        ),
        size: const Size(400, 200),
      );

      // The slider still announces one position and one span. Forty
      // ticks announced would be the shape of a picture a screen reader
      // cannot see, and the chapter list is where a chapter is chosen.
      final node = tester.getSemantics(find.bySemanticsIdentifier('seek'));
      expect(node.getSemanticsData().value, contains('of'));
      expect(node.childrenCount, 0);
    });

    test('a mark outside the span is dropped, not clamped', () {
      const hour = Duration(hours: 1);
      expect(
        markFractions(const <Duration>[Duration(minutes: 30)], hour),
        <double>[0.5],
      );
      // Past the end, and exactly on either edge: none of the three is
      // a division inside the span, and clamping them would draw ticks
      // on the rail claiming a chapter starts where the bar stops.
      expect(
        markFractions(const <Duration>[
          Duration(minutes: 15),
          Duration(hours: 2),
          Duration.zero,
          hour,
        ], hour),
        <double>[0.25],
      );
      // Nothing to draw reads the same as no marks at all.
      expect(markFractions(const <Duration>[hour], hour), isNull);
      expect(markFractions(null, hour), isNull);
      expect(markFractions(const <Duration>[], hour), isNull);
      // No span is no timeline to place anything on.
      expect(
        markFractions(const <Duration>[Duration(minutes: 5)], Duration.zero),
        isNull,
      );
    });
  });
}

extension on NowPlayingData {
  NowPlayingData copyWithSpeed(double speed) => NowPlayingData(
    title: title,
    subtitle: subtitle,
    provenance: provenance,
    position: position,
    duration: duration,
    playing: playing,
    speed: speed,
  );

  NowPlayingData copyWithVolume(double volume) => NowPlayingData(
    title: title,
    subtitle: subtitle,
    provenance: provenance,
    position: position,
    duration: duration,
    playing: playing,
    speed: speed,
    volume: volume,
  );
}
