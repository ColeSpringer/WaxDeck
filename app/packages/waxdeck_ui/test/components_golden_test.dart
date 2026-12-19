import 'dart:ui' as ui;

import 'package:alchemist/alchemist.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/gestures.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'support/material_host.dart';

/// Renders one scenario under a theme variant, which is what makes a
/// golden a statement about the design system rather than about Material.
Widget _themed(WaxThemeVariant variant, Widget child, {WaxDensity? density}) {
  final theme = buildWaxTheme(
    variant: variant,
    density: density ?? WaxDensity.comfortable,
  );
  return materialHost(
    theme,
    ColoredBox(
      color: variant.colors.canvas,
      child: Padding(padding: const EdgeInsets.all(12), child: child),
    ),
  );
}

/// Rests a mouse pointer on every widget matching [finder], so a
/// hover-only affordance can be baselined at all. Alchemist ships press,
/// long-press, and scroll and no hover; one pointer per match, because a
/// single pointer can only be in one place and a group mounts every
/// variant at once.
Interaction _hoverAll(Finder finder) => (WidgetTester tester) async {
  final pointers = <TestPointer>[];
  var id = 1;
  for (final element in finder.evaluate().toList()) {
    // A device of its own per scenario, not just a pointer id. The
    // tracker keys hover on the device, so pointers sharing the default
    // device 0 are one mouse being moved from card to card - every
    // scenario but the last would be baselined in its resting state,
    // which is a golden capturing the opposite of what it is named for.
    final pointer = TestPointer(id, PointerDeviceKind.mouse, id);
    id++;
    pointers.add(pointer);
    await tester.sendEventToBinding(
      pointer.hover(tester.getCenter(find.byWidget(element.widget))),
    );
  }
  await tester.pumpAndSettle();
  // Every scenario, not just the first: a golden of a hover affordance
  // that captured its resting state would never catch a regression, and
  // the failure mode is silent.
  for (final element
      in find
          .descendant(of: finder, matching: find.byType(AnimatedOpacity))
          .evaluate()) {
    expect((element.widget as AnimatedOpacity).opacity, 1);
  }
  return () async {
    for (final pointer in pointers) {
      await tester.sendEventToBinding(pointer.hover(Offset.zero));
    }
  };
};

/// A mouse on each card's cover, one device apiece as in [_hoverAll], and
/// a fixed run of frames rather than a settle: a playing card's bars
/// never come to rest, and the count pins the pose they are captured in.
Interaction _hoverCovers() => (WidgetTester tester) async {
  final pointers = <TestPointer>[];
  var id = 1;
  for (final element in find.byType(ArtworkImage).evaluate().toList()) {
    final pointer = TestPointer(id, PointerDeviceKind.mouse, id);
    id++;
    pointers.add(pointer);
    await tester.sendEventToBinding(
      pointer.hover(tester.getCenter(find.byWidget(element.widget))),
    );
  }
  for (var frame = 0; frame < 4; frame++) {
    await tester.pump(const Duration(milliseconds: 120));
  }
  // Every card shows its disc, or the golden captured a resting card.
  for (final disc in tester.widgetList<HoverPlayDisc>(
    find.byType(HoverPlayDisc),
  )) {
    expect(disc.visible, isTrue);
  }
  return () async {
    for (final pointer in pointers) {
      await tester.sendEventToBinding(pointer.hover(Offset.zero));
    }
  };
};

/// A desktop machine whose mouse rests away from everything: the
/// dimmed at-rest chevron state no hover interaction can capture.
Future<AsyncCallback?> _desktopMouseAtRest(WidgetTester tester) async {
  debugDefaultTargetPlatformOverride = TargetPlatform.linux;
  final pointer = TestPointer(99, PointerDeviceKind.mouse, 99);
  await tester.sendEventToBinding(pointer.hover(Offset.zero));
  await tester.pumpAndSettle();
  return () async {
    debugDefaultTargetPlatformOverride = null;
    await tester.sendEventToBinding(pointer.removePointer());
  };
}

/// Animated components (the row bars, the skeletons) never
/// settle by design, so goldens pump a fixed number of frames instead of
/// waiting for stillness that will not come. The frame count is what
/// makes the captured phase deterministic.
final PumpAction _pumpAnimated = pumpNTimes(
  3,
  const Duration(milliseconds: 120),
);

/// A field that arrives already carrying a value, which is what the
/// label is for.
///
/// One per variant, because a group mounts all three scenarios in one
/// tree: a single controller would be attached to three live fields at
/// once, which is an anti-pattern that holds only for as long as
/// nothing types into any of them.
final _filled = <WaxThemeVariant, TextEditingController>{
  for (final variant in WaxThemeVariant.values)
    variant: TextEditingController(text: '3'),
};

const _tile = MediaTileData(
  title: 'Salt Harbour',
  subtitle: 'Nightjar',
  trailingText: '4:05',
);

const _destinations = <WaxDestination>[
  WaxDestination(name: 'home', label: 'Home', glyph: WaxIcons.home),
  WaxDestination(name: 'music', label: 'Music', glyph: WaxIcons.music),
  WaxDestination(name: 'podcasts', label: 'Podcasts', glyph: WaxIcons.podcasts),
  WaxDestination(name: 'radio', label: 'Radio', glyph: WaxIcons.radio),
];

const _secondaryEntries = <WaxNavEntry>[
  WaxNavLink(
    WaxDestination(
      name: 'settings',
      label: 'Settings',
      glyph: WaxIcons.settings,
    ),
  ),
  WaxNavGroup(
    name: 'curation',
    label: 'Curation',
    glyph: WaxIcons.admin,
    children: <WaxDestination>[
      WaxDestination(
        name: 'review',
        label: 'Review queue',
        glyph: WaxIcons.admin,
      ),
    ],
  ),
];

/// A cover in the colour the shelf chevron has the hardest time over:
/// near-black, where a dark disc and a hairline ring both vanished.
/// Drawn at test setup rather than checked in.
late final Uint8List _nearBlackCover;

/// A mid-tone cover for the ranked rows, where the picture has to read
/// against both canvases.
late final Uint8List _midCover;

Future<Uint8List> _solidPng(Color color) async {
  final recorder = ui.PictureRecorder();
  Canvas(recorder).drawColor(color, BlendMode.src);
  final image = await recorder.endRecording().toImage(4, 4);
  final bytes = await image.toByteData(format: ui.ImageByteFormat.png);
  image.dispose();
  return bytes!.buffer.asUint8List();
}

/// One shelf for the chevron goldens, with the dark-art case beside the
/// placeholder one.
Widget _chevronShelf({required bool darkArt}) => SizedBox(
  width: 420,
  child: ShelfRow(
    title: 'Recently added',
    cardWidth: 120,
    padding: const EdgeInsets.symmetric(horizontal: 16),
    items: <MediaTileData>[
      for (var i = 0; i < 6; i++)
        MediaTileData(
          title: 'Salt Harbour $i',
          subtitle: 'Nightjar',
          artwork: darkArt ? fixedArtwork(MemoryImage(_nearBlackCover)) : null,
        ),
    ],
  ),
);

void main() {
  setUpAll(() async {
    _nearBlackCover = await _solidPng(const Color(0xFF0A0908));
    _midCover = await _solidPng(const Color(0xFF7A8F6B));
  });

  group('components', () {
    goldenTest(
      'buttons render in every theme',
      fileName: 'buttons',
      builder: () => GoldenTestGroup(
        columns: 3,
        children: <Widget>[
          for (final variant in WaxThemeVariant.values)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                Column(
                  mainAxisSize: MainAxisSize.min,
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: <Widget>[
                    WaxButton(
                      label: 'Play',
                      icon: WaxIcons.play,
                      onPressed: () {},
                    ),
                    const SizedBox(height: 8),
                    WaxButton(
                      label: 'Add to queue',
                      kind: WaxButtonKind.tonal,
                      onPressed: () {},
                    ),
                    const SizedBox(height: 8),
                    WaxButton(
                      label: 'Delete',
                      kind: WaxButtonKind.destructive,
                      onPressed: () {},
                    ),
                    const SizedBox(height: 8),
                    WaxButton(
                      label: 'See all',
                      kind: WaxButtonKind.text,
                      onPressed: () {},
                    ),
                    const SizedBox(height: 8),
                    // Last, and against the same left edge as the
                    // paragraph under it: the inline kind exists so a
                    // link reads as part of the prose rather than as a
                    // pill nudged a fifth of an inch to the side.
                    WaxButton(
                      label: 'Show more',
                      kind: WaxButtonKind.inline,
                      onPressed: () {},
                    ),
                    const Text('Body text this has to line up with.'),
                    const SizedBox(height: 8),
                    const WaxButton(label: 'Disabled', onPressed: null),
                    const SizedBox(height: 8),
                    // The done share takes the filled form, label and all,
                    // so each half of the label keeps a pair that reads.
                    const Row(
                      mainAxisSize: MainAxisSize.min,
                      children: <Widget>[
                        WaxButton(
                          label: 'Fetching',
                          progress: 0.42,
                          onPressed: null,
                        ),
                        SizedBox(width: 8),
                        WaxButton(
                          label: 'Downloading',
                          kind: WaxButtonKind.tonal,
                          icon: WaxIcons.downloads,
                          progress: 0.42,
                          onPressed: null,
                        ),
                      ],
                    ),
                    const SizedBox(height: 8),
                    const WaxButton(
                      label: 'Queued for download',
                      icon: WaxIcons.downloads,
                      status: true,
                      onPressed: null,
                    ),
                    const SizedBox(height: 8),
                    SizedBox(
                      width: 200,
                      child: WaxButton(
                        label: 'Download every episode of this show',
                        kind: WaxButtonKind.tonal,
                        icon: WaxIcons.downloads,
                        onPressed: () {},
                      ),
                    ),
                  ],
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      'a row that resumes says where it is and what it can do',
      fileName: 'list_rows_progress',
      pumpBeforeTest: _pumpAnimated,
      builder: () => GoldenTestGroup(
        columns: 2,
        // A row with a leading slot may not be asked its intrinsic size,
        // which an intrinsic column width asks: the cell is the scenario's
        // width.
        columnWidthBuilder: (_) => const FixedColumnWidth(484),
        children: <Widget>[
          for (final variant in <WaxThemeVariant>[
            WaxThemeVariant.dark,
            WaxThemeVariant.light,
          ])
            for (final scale in <double>[1, 1.5])
              GoldenTestScenario(
                name: '${variant.name} ${scale}x',
                child: MediaQuery(
                  data: MediaQueryData(textScaler: TextScaler.linear(scale)),
                  child: _themed(
                    variant,
                    SizedBox(
                      width: 460,
                      child: Column(
                        mainAxisSize: MainAxisSize.min,
                        children: <Widget>[
                          // Never heard: the dot, and the date where an
                          // index would be a lie.
                          MediaListRow(
                            data: const MediaTileData(
                              title: 'The Mailbag, part four',
                              subtitle: 'S2 E11',
                              domain: WaxDomain.podcasts,
                              trailingText: '48m',
                              unplayed: true,
                            ),
                            leadingText: 'Jul 12',
                            actions: <Widget>[
                              WaxIconButton(
                                glyph: WaxIcons.downloads,
                                label: 'Fetch',
                                size: 18,
                                onPressed: () {},
                              ),
                            ],
                            onTap: () {},
                          ),
                          // Half heard, and held locally.
                          MediaListRow(
                            data: const MediaTileData(
                              title: 'Pipeweed economics',
                              subtitle: 'S2 E10',
                              domain: WaxDomain.podcasts,
                              trailingText: '22m left',
                              progress: 0.62,
                              downloaded: true,
                            ),
                            leadingText: 'Jul 05',
                            onTap: () {},
                          ),
                          // In a batch.
                          MediaListRow(
                            data: const MediaTileData(
                              title: 'Barliman answers his post',
                              subtitle: 'S2 E09',
                              domain: WaxDomain.podcasts,
                              trailingText: '61m',
                            ),
                            leadingText: 'Jun 28',
                            selected: true,
                            onSelect: (_) {},
                            onTap: () {},
                          ),
                        ],
                      ),
                    ),
                  ),
                ),
              ),
        ],
      ),
    );

    goldenTest(
      'list rows carry state without relying on colour',
      fileName: 'list_rows',
      pumpBeforeTest: _pumpAnimated,
      builder: () => GoldenTestGroup(
        columns: 2,
        // A counted row may not be asked its intrinsic size, which an
        // intrinsic column width asks: the cell is the scenario's width.
        columnWidthBuilder: (_) => const FixedColumnWidth(444),
        children: <Widget>[
          for (final variant in <WaxThemeVariant>[
            WaxThemeVariant.dark,
            WaxThemeVariant.light,
          ])
            for (final density in WaxDensity.values)
              GoldenTestScenario(
                name: '${variant.name} ${density.name}',
                child: _themed(
                  variant,
                  density: density,
                  SizedBox(
                    width: 420,
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
                      children: <Widget>[
                        MediaListRow(
                          data: _tile,
                          leadingIndex: 2,
                          playing: true,
                          onTap: () {},
                        ),
                        MediaListRow(
                          data: const MediaTileData(
                            title: 'Gullwing',
                            subtitle: 'Nightjar',
                            trailingText: '5:41',
                            starred: true,
                          ),
                          leadingIndex: 3,
                          onTap: () {},
                          onMore: () {},
                        ),
                        const MediaListRow(
                          data: MediaTileData(
                            title: 'Signal to Noise',
                            subtitle: 'Not downloaded',
                            domain: WaxDomain.podcasts,
                            unavailableOffline: true,
                            trailingText: '32:00',
                          ),
                        ),
                        // A play count before the duration: the glyph
                        // and the brighter mono face are what keep it from
                        // reading as a second running time.
                        MediaListRow(
                          data: const MediaTileData(
                            title: 'Harbour Lights',
                            subtitle: 'Nightjar',
                            trailingText: '4:18',
                            playCount: 12,
                            playCountLabel: 'played 12 times',
                          ),
                          leadingIndex: 5,
                          onTap: () {},
                          onMore: () {},
                        ),
                      ],
                    ),
                  ),
                ),
              ),
        ],
      ),
    );

    goldenTest(
      'a ranked row draws its rank, then its picture',
      fileName: 'list_rows_ranked',
      // Decoded first, so the pictures are drawn rather than mid-load.
      pumpBeforeTest: (tester) async {
        await precacheImages(tester);
        await _pumpAnimated(tester);
      },
      builder: () => GoldenTestGroup(
        columns: 2,
        columnWidthBuilder: (_) => const FixedColumnWidth(444),
        children: <Widget>[
          for (final variant in <WaxThemeVariant>[
            WaxThemeVariant.dark,
            WaxThemeVariant.light,
          ])
            for (final density in WaxDensity.values)
              GoldenTestScenario(
                name: '${variant.name} ${density.name}',
                child: _themed(
                  variant,
                  density: density,
                  SizedBox(
                    width: 420,
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
                      children: <Widget>[
                        // An artist: the circle.
                        MediaListRow(
                          data: MediaTileData(
                            title: 'Nightjar',
                            subtitle: '412 plays',
                            artwork: fixedArtwork(MemoryImage(_midCover)),
                            shape: ArtworkShape.circle,
                          ),
                          rank: 1,
                          onTap: () {},
                        ),
                        // An album: the square.
                        MediaListRow(
                          data: MediaTileData(
                            title: 'Salt Harbour',
                            subtitle: 'Nightjar',
                            artwork: fixedArtwork(MemoryImage(_midCover)),
                            trailingText: '188',
                          ),
                          rank: 2,
                          onTap: () {},
                          onMore: () {},
                        ),
                        // No picture: the monogram, and a two-digit rank.
                        MediaListRow(
                          data: const MediaTileData(
                            title: 'Harbour Lights',
                            subtitle: 'Nightjar',
                            trailingText: '4:18',
                          ),
                          rank: 20,
                          onTap: () {},
                        ),
                      ],
                    ),
                  ),
                ),
              ),
        ],
      ),
    );

    goldenTest(
      'a play count gives way to the title on a narrow row',
      fileName: 'list_rows_play_count',
      builder: () => GoldenTestGroup(
        columns: 2,
        // For list_rows' reason: the widest row and the frame around it.
        columnWidthBuilder: (_) => const FixedColumnWidth(424),
        children: <Widget>[
          for (final variant in <WaxThemeVariant>[
            WaxThemeVariant.dark,
            WaxThemeVariant.light,
          ])
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                Column(
                  mainAxisSize: MainAxisSize.min,
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: <Widget>[
                    // Wide: the glyph and a compact count, after the
                    // star and the downloaded mark.
                    for (final (width, plays) in <(double, int)>[
                      (400, 1234),
                      // What a phone shows: the glyph and the number.
                      (320, 12),
                      // Still drawn whole at the floor.
                      (280, 12),
                      // Below it the count goes, glyph and number
                      // together; the title, the duration and the
                      // overflow stay.
                      (270, 12),
                    ])
                      SizedBox(
                        width: width,
                        child: MediaListRow(
                          data: MediaTileData(
                            title: 'Harbour Lights at the end of the pier',
                            subtitle: 'Nightjar',
                            trailingText: '4:18',
                            starred: width == 400,
                            downloaded: width == 400,
                            playCount: plays,
                            playCountLabel: 'played $plays times',
                          ),
                          leadingIndex: 5,
                          onTap: () {},
                          onMore: () {},
                        ),
                      ),
                  ],
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      'cards keep long titles and mixed shapes on one baseline',
      fileName: 'cards',
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in <WaxThemeVariant>[
            WaxThemeVariant.dark,
            WaxThemeVariant.light,
          ])
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                SizedBox(
                  width: 420,
                  child: Row(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: <Widget>[
                      const MediaCard(
                        data: MediaTileData(
                          title: 'Salt Harbour',
                          subtitle: 'Nightjar',
                          progress: 0.62,
                          trailingText: '14 min left',
                          badge: 'Smart',
                        ),
                        width: 120,
                      ),
                      const SizedBox(width: 12),
                      const MediaCard(
                        data: MediaTileData(
                          title:
                              'Symphony No. 9 in D minor, Op. 125 "Choral": '
                              'IV. Presto',
                          subtitle: 'Wiener Philharmoniker',
                          domain: WaxDomain.audiobooks,
                          shape: ArtworkShape.portrait,
                        ),
                        width: 120,
                      ),
                      const SizedBox(width: 12),
                      MediaCard(
                        data: const MediaTileData(
                          title: 'Coastal FM',
                          subtitle: 'Ambient',
                          domain: WaxDomain.radio,
                          shape: ArtworkShape.circle,
                        ),
                        width: 120,
                        // A pinned station, which is what the corner
                        // action exists for: the star is state as well
                        // as a verb, so it is drawn without a pointer
                        // over the card.
                        action: MediaCardAction(
                          glyph: WaxIcons.star,
                          label: 'Unpin Coastal FM',
                          active: true,
                          onPressed: () {},
                        ),
                        onMore: () {},
                      ),
                    ],
                  ),
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      'a hovered shelf offers to page toward what is out of view',
      fileName: 'shelf_chevrons',
      // The covers decode before the capture, or it races them.
      pumpBeforeTest: precacheImages,
      whilePerforming: _hoverAll(find.byType(ShelfRow)),
      builder: () => GoldenTestGroup(
        columns: 1,
        children: <Widget>[
          for (final variant in <WaxThemeVariant>[
            WaxThemeVariant.dark,
            WaxThemeVariant.light,
          ])
            for (final darkArt in <bool>[false, true])
              GoldenTestScenario(
                name: darkArt ? '${variant.name}, dark art' : variant.name,
                child: _themed(variant, _chevronShelf(darkArt: darkArt)),
              ),
        ],
      ),
    );

    goldenTest(
      'a desktop shelf shows its overflow before any hover',
      fileName: 'shelf_chevrons_rest',
      // The covers decode before the capture, or it races them.
      pumpBeforeTest: precacheImages,
      whilePerforming: _desktopMouseAtRest,
      builder: () => GoldenTestGroup(
        columns: 1,
        children: <Widget>[
          for (final variant in <WaxThemeVariant>[
            WaxThemeVariant.dark,
            WaxThemeVariant.light,
          ])
            for (final darkArt in <bool>[false, true])
              GoldenTestScenario(
                name: darkArt ? '${variant.name}, dark art' : variant.name,
                child: _themed(variant, _chevronShelf(darkArt: darkArt)),
              ),
        ],
      ),
    );

    goldenTest(
      'playable artwork offers to play under a pointer',
      fileName: 'card_hover_play',
      pumpBeforeTest: _pumpAnimated,
      whilePerforming: _hoverCovers(),
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final kind in <String>['plain', 'badged', 'station'])
            for (final variant in <WaxThemeVariant>[
              WaxThemeVariant.dark,
              WaxThemeVariant.light,
            ])
              GoldenTestScenario(
                name: kind == 'plain' ? variant.name : '${variant.name}, $kind',
                child: _themed(
                  variant,
                  SizedBox(
                    width: 140,
                    // Badged: the scrim falls under every badge, which
                    // stays legible over it. Station: both chips, the
                    // overflow opposite the star and the middle clear
                    // for the disc, at the radio grid's own width.
                    child: MediaCard(
                      data: MediaTileData(
                        title: kind == 'station'
                            ? 'Coastal FM'
                            : 'Salt Harbour',
                        subtitle: kind == 'station' ? 'Ambient' : 'Nightjar',
                        badge: kind == 'badged' ? 'New' : null,
                        unplayed: kind == 'badged',
                        downloaded: kind == 'badged',
                        shape: kind == 'station'
                            ? ArtworkShape.circle
                            : ArtworkShape.square,
                        domain: kind == 'station'
                            ? WaxDomain.radio
                            : WaxDomain.music,
                      ),
                      playing: kind == 'badged',
                      width: kind == 'station' ? 136 : 120,
                      onPlay: () {},
                      onMore: kind == 'station' ? () {} : null,
                      action: kind == 'station'
                          ? MediaCardAction(
                              glyph: WaxIcons.star,
                              label: 'Unpin Coastal FM',
                              active: true,
                              onPressed: () {},
                            )
                          : null,
                    ),
                  ),
                ),
              ),
        ],
      ),
    );

    goldenTest(
      'states say what happened and what to do next',
      fileName: 'states',
      builder: () => GoldenTestGroup(
        columns: 3,
        children: <Widget>[
          for (final variant in <WaxThemeVariant>[
            WaxThemeVariant.dark,
            WaxThemeVariant.light,
          ]) ...<Widget>[
            GoldenTestScenario(
              name: 'empty ${variant.name}',
              child: _themed(
                variant,
                SizedBox(
                  width: 380,
                  child: EmptyState(
                    glyph: WaxIcons.podcasts,
                    title: 'No podcasts yet',
                    message: 'Follow a show to see new episodes here.',
                    actionLabel: 'Find podcasts',
                    onAction: () {},
                  ),
                ),
              ),
            ),
            GoldenTestScenario(
              name: 'empty, no message ${variant.name}',
              child: _themed(
                variant,
                SizedBox(
                  width: 380,
                  child: EmptyState(
                    glyph: WaxIcons.podcasts,
                    title: 'No podcasts yet',
                    actionLabel: 'Find podcasts',
                    onAction: () {},
                  ),
                ),
              ),
            ),
            GoldenTestScenario(
              name: 'error ${variant.name}',
              child: _themed(
                variant,
                SizedBox(
                  width: 380,
                  child: ErrorState(
                    message:
                        "Can't reach the server. Check the address and try "
                        'again.',
                    detail: 'ERR_CONNECTION_REFUSED · 10.0.0.4:4420',
                    onRetry: () {},
                  ),
                ),
              ),
            ),
          ],
        ],
      ),
    );

    goldenTest(
      'the deck bar holds every medium at two text scales',
      fileName: 'deck_bar',
      builder: () => GoldenTestGroup(
        columns: 1,
        children: <Widget>[
          for (final scale in <double>[1.0, 1.5])
            for (final now in <NowPlayingData>[
              const NowPlayingData(
                title: 'Salt Harbour',
                subtitle: 'Nightjar',
                position: Duration(minutes: 2, seconds: 41),
                duration: Duration(minutes: 4, seconds: 5),
                playing: true,
                starred: true,
              ),
              const NowPlayingData(
                title: 'What the harbour remembers',
                subtitle: 'Field Recordings',
                domain: WaxDomain.podcasts,
                position: Duration(minutes: 18, seconds: 6),
                duration: Duration(minutes: 58, seconds: 12),
                playing: true,
                speed: 1.2,
              ),
              const NowPlayingData(
                title: 'Coastal FM',
                // Longer than the strip, which is the ordinary case for
                // a station: the line is what a listener reads to find
                // out what is on, and it is parked at its own start
                // here, so the golden shows the leading characters
                // crisp and the fade only where the rest of the name
                // continues.
                subtitle: 'Ora Lune - Bell Tower on the Harbour Road',
                domain: WaxDomain.radio,
                shape: ArtworkShape.circle,
                position: Duration.zero,
                duration: Duration.zero,
                playing: true,
                live: true,
              ),
            ])
              GoldenTestScenario.withTextScaleFactor(
                name: '${now.domain.name} at $scale',
                textScaler: TextScaler.linear(scale),
                child: _themed(
                  WaxThemeVariant.dark,
                  SizedBox(
                    width: 420,
                    child: DeckBar(
                      now: now,
                      sizeClass: WaxSizeClass.compact,
                      actions: DeckBarActions(
                        onPlayPause: () {},
                        onNext: () {},
                        onExpand: () {},
                      ),
                    ),
                  ),
                ),
              ),
        ],
      ),
    );

    goldenTest(
      'the deck bar rings its play button while it waits on sound',
      fileName: 'deck_bar_buffering',
      // The ring turns until it is told otherwise, so the frame count is
      // what pins the pose it is baselined in.
      pumpBeforeTest: _pumpAnimated,
      builder: () => GoldenTestGroup(
        columns: 1,
        children: <Widget>[
          for (final variant in <WaxThemeVariant>[
            WaxThemeVariant.dark,
            WaxThemeVariant.light,
          ])
            for (final (form, sizeClass, width)
                in <(String, WaxSizeClass, double)>[
                  ('compact', WaxSizeClass.compact, 420),
                  ('wide', WaxSizeClass.wide, 1100),
                ])
              GoldenTestScenario(
                name: '${variant.name} $form',
                child: _themed(
                  variant,
                  SizedBox(
                    width: width,
                    child: DeckBar(
                      now: const NowPlayingData(
                        title: 'Salt Harbour',
                        subtitle: 'Nightjar',
                        position: Duration(minutes: 2, seconds: 41),
                        duration: Duration(minutes: 4, seconds: 5),
                        playing: true,
                        buffering: true,
                        starred: true,
                      ),
                      sizeClass: sizeClass,
                      actions: DeckBarActions(
                        onPlayPause: () {},
                        onNext: () {},
                        onPrevious: () {},
                        onShuffle: () {},
                        onRepeat: () {},
                        onSeek: (_) {},
                        onStar: (_) {},
                        onQueue: () {},
                        onLyrics: () {},
                        onCast: () {},
                        onMore: () {},
                        onExpand: () {},
                      ),
                    ),
                  ),
                ),
              ),
        ],
      ),
    );

    goldenTest(
      'indicators hold a static pose when nothing is playing',
      fileName: 'indicators',
      pumpBeforeTest: _pumpAnimated,
      builder: () => GoldenTestGroup(
        columns: 3,
        children: <Widget>[
          for (final variant in WaxThemeVariant.values)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                Row(
                  mainAxisSize: MainAxisSize.min,
                  children: <Widget>[
                    // Paused, which is the only pose a golden can hold:
                    // playing, the bars are wherever the ticker left
                    // them.
                    const PlayingIndicator(playing: false, size: 16),
                    const SizedBox(width: 12),
                    const ProgressRing(progress: 0.62, size: 40),
                    const SizedBox(width: 12),
                    const CodecChip('FLAC 24/96', emphasis: true),
                    const SizedBox(width: 8),
                    const DomainBadge(WaxDomain.podcasts),
                  ],
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      'a media split names every share it draws',
      fileName: 'media_split',
      builder: () => GoldenTestGroup(
        columns: 3,
        children: <Widget>[
          for (final variant in WaxThemeVariant.values)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                const SizedBox(
                  width: 260,
                  child: MediaSplitBar(
                    summary: 'Listening by media type.',
                    segments: <MediaSplitSegment>[
                      MediaSplitSegment(
                        label: 'Music',
                        value: 24000000,
                        valueLabel: '6h 40m',
                        domain: WaxDomain.music,
                      ),
                      MediaSplitSegment(
                        label: 'Podcasts',
                        value: 12000000,
                        valueLabel: '3h 20m',
                        domain: WaxDomain.podcasts,
                      ),
                      MediaSplitSegment(
                        label: 'Audiobooks',
                        value: 6000000,
                        valueLabel: '1h 40m',
                        domain: WaxDomain.audiobooks,
                      ),
                      // Under a percent of the total: the painter's
                      // floor is what keeps it a share rather than a
                      // smudge between two rounded ends.
                      MediaSplitSegment(
                        label: 'Radio',
                        value: 480000,
                        valueLabel: '8m',
                        domain: WaxDomain.radio,
                      ),
                    ],
                  ),
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      'a caption under a cover reads at two weights and wraps at two lines',
      fileName: 'artwork_caption',
      builder: () => GoldenTestGroup(
        columns: 3,
        children: <Widget>[
          for (final variant in WaxThemeVariant.values)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                SizedBox(
                  width: 160,
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: <Widget>[
                      // The slot's own state, which describes a picture
                      // that is there, above where it came from.
                      const ArtworkCaption('jpeg, 1400 x 1400', emphasis: true),
                      const ArtworkCaption('From the Cover Art Archive'),
                      const SizedBox(height: 12),
                      // The header's two lines, and the one line every
                      // other surface takes - the same sentence, so the
                      // difference in the capture is the wrap and the
                      // ellipsis rather than the words.
                      const ArtworkCaption(
                        'From the Cover Art Archive, borrowed from a track',
                        maxLines: 2,
                      ),
                      const SizedBox(height: 12),
                      const ArtworkCaption(
                        'From the Cover Art Archive, borrowed from a track',
                      ),
                    ],
                  ),
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      'the shell wears one piece of chrome per size class',
      fileName: 'shell_chrome',
      // The sidebar wordmark chips the emblem asset; without the
      // precache the capture races the decode and the chip is blank.
      pumpBeforeTest: precacheImages,
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final sizeClass in WaxSizeClass.values)
            GoldenTestScenario(
              name: sizeClass.name,
              child: _themed(
                WaxThemeVariant.dark,
                SizedBox(
                  width: switch (sizeClass) {
                    WaxSizeClass.compact => 400,
                    WaxSizeClass.medium => 640,
                    WaxSizeClass.expanded => 760,
                    WaxSizeClass.wide => 900,
                  },
                  height: 420,
                  child: WaxShellFrame(
                    sizeClass: sizeClass,
                    destinations: _destinations,
                    secondary: _secondaryEntries,
                    selected: 'podcasts',
                    onSelect: (_) {},
                    sidebarHeader: const WaxWordmark(size: 20),
                    onToggleCollapsed: () {},
                    account: const WaxAccount(
                      name: 'sam',
                      actions: <WaxAccountAction>[
                        WaxAccountAction(
                          name: 'signOut',
                          label: 'Sign out',
                          glyph: WaxIcons.close,
                        ),
                      ],
                    ),
                    onAccountAction: (_) {},
                    content: const Center(child: Text('content pane')),
                  ),
                ),
              ),
            ),
          // Tabs at the scale where their labels give way to the glyphs
          // alone, which is reflow rather than truncation.
          for (final scale in <double>[1.0, 1.5, 2.0])
            GoldenTestScenario.withTextScaleFactor(
              name: 'tabs at $scale',
              textScaler: TextScaler.linear(scale),
              child: _themed(
                WaxThemeVariant.dark,
                SizedBox(
                  width: 400,
                  child: WaxNavBar(
                    destinations: _destinations,
                    selected: 'music',
                    onSelect: (_) {},
                  ),
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      "the shell takes each of the window's insets once, where it stands",
      fileName: 'shell_insets',
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          GoldenTestScenario(
            name: 'tabs',
            child: _themed(
              WaxThemeVariant.dark,
              const _UnderInsets(
                size: Size(400, 640),
                insets: EdgeInsets.fromLTRB(28, 24, 0, 20),
              ),
            ),
          ),
          GoldenTestScenario(
            name: 'sidebar and a docked panel',
            child: _themed(
              WaxThemeVariant.dark,
              const _UnderInsets(
                size: Size(1000, 640),
                insets: EdgeInsets.fromLTRB(44, 24, 24, 20),
                panel: true,
              ),
            ),
          ),
          GoldenTestScenario(
            name: 'rail, nothing playing, a page with a foot bar',
            child: _themed(
              WaxThemeVariant.dark,
              const _UnderInsets(
                size: Size(700, 640),
                insets: EdgeInsets.fromLTRB(44, 24, 24, 20),
                footed: true,
              ),
            ),
          ),
          GoldenTestScenario(
            name: 'rail, nothing playing, rows cut at the gesture bar',
            child: _themed(
              WaxThemeVariant.dark,
              const _UnderInsets(
                size: Size(700, 640),
                insets: EdgeInsets.fromLTRB(44, 24, 24, 20),
                idle: true,
              ),
            ),
          ),
        ],
      ),
    );

    goldenTest(
      'the shell says what the app is doing to itself',
      fileName: 'shell_surfaces',
      builder: () => GoldenTestGroup(
        columns: 1,
        children: <Widget>[
          for (final variant in WaxThemeVariant.values)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                SizedBox(
                  width: 560,
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    mainAxisSize: MainAxisSize.min,
                    children: <Widget>[
                      const WaxBanner(
                        message:
                            'Reconnecting to the server. Anything '
                            'already playing keeps playing.',
                        glyph: WaxIcons.offline,
                      ),
                      WaxBanner(
                        tone: WaxBannerTone.notice,
                        message:
                            'WaxDeck was updated. Reload to get the '
                            'new version.',
                        actionLabel: 'Reload',
                        onAction: () {},
                      ),
                      WaxBanner(
                        tone: WaxBannerTone.caution,
                        message: 'The library is read-only.',
                        onDismiss: () {},
                      ),
                      const SizedBox(height: 12),
                      DeckBarOffer(
                        title: 'Salt Harbour',
                        subtitle: 'Nightjar',
                        onResume: () {},
                        onDismiss: () {},
                      ),
                      const SizedBox(height: 12),
                      SizedBox(
                        height: 180,
                        child: WaxSidePanel(
                          title: 'Queue',
                          onClose: () {},
                          child: ListView(
                            children: const <Widget>[
                              MediaListRow(data: _tile, playing: true),
                              MediaListRow(data: _tile),
                            ],
                          ),
                        ),
                      ),
                    ],
                  ),
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      'search, filters, and the rail read at both text scales',
      fileName: 'index_chrome',
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in <WaxThemeVariant>[
            WaxThemeVariant.dark,
            WaxThemeVariant.light,
          ])
            for (final scale in <double>[1, 1.5])
              GoldenTestScenario(
                name: '${variant.name} ${scale}x',
                child: MediaQuery(
                  data: MediaQueryData(textScaler: TextScaler.linear(scale)),
                  child: _themed(
                    variant,
                    SizedBox(
                      width: 420,
                      child: Row(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: <Widget>[
                          Expanded(
                            child: Column(
                              mainAxisSize: MainAxisSize.min,
                              crossAxisAlignment: CrossAxisAlignment.start,
                              children: <Widget>[
                                SearchField(
                                  hint: 'Search your library',
                                  onChanged: (_) {},
                                ),
                                const SizedBox(height: WaxSpace.s12),
                                FilterChipRow(
                                  chips: const <WaxFilterChip>[
                                    WaxFilterChip(name: 'all', label: 'All'),
                                    WaxFilterChip(
                                      name: 'music',
                                      label: 'Music',
                                      glyph: WaxIcons.music,
                                    ),
                                    WaxFilterChip(
                                      name: 'books',
                                      label: 'Audiobooks',
                                      glyph: WaxIcons.audiobooks,
                                    ),
                                  ],
                                  selected: 'music',
                                  onSelect: (_) {},
                                ),
                              ],
                            ),
                          ),
                          const SizedBox(width: WaxSpace.s12),
                          // 400 px letters every slice at 1x and decimates
                          // to dots at 1.5x: the reflow is the thing worth
                          // locking.
                          SizedBox(
                            height: 400,
                            child: FastScrollRail(
                              letters: fastScrollLetters,
                              selected: 'M',
                              available: const <String>{'A', 'M', 'N', 'S'},
                              onLetter: (_) {},
                            ),
                          ),
                        ],
                      ),
                    ),
                  ),
                ),
              ),
        ],
      ),
    );

    goldenTest(
      'a field says what it holds, and what an empty one would mean',
      fileName: 'text_fields',
      builder: () => GoldenTestGroup(
        columns: 3,
        children: <Widget>[
          for (final variant in WaxThemeVariant.values)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                SizedBox(
                  width: 320,
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: <Widget>[
                      // Pre-filled, which is the case the label exists
                      // for: a hint is gone the moment there is a value.
                      WaxTextField(
                        label: 'Transcodes at once',
                        controller: _filled[variant],
                      ),
                      const SizedBox(height: WaxSpace.s12),
                      const WaxTextField(
                        label: 'Keep backups',
                        helperText: 'Leave blank to keep every one',
                      ),
                      const SizedBox(height: WaxSpace.s12),
                      const WaxTextField(
                        label: 'Server URL',
                        hint: 'https://waxdeck.example',
                        errorText: 'That is not a URL',
                      ),
                      const SizedBox(height: WaxSpace.s12),
                      // Empty and disabled, which has to read as unavailable
                      // with no typed text to dim.
                      const WaxTextField(
                        label: 'Only these words',
                        hint: 'Words in the title',
                        enabled: false,
                      ),
                      const SizedBox(height: WaxSpace.s12),
                      // The one shape that keeps its label to itself,
                      // beside the three that do not.
                      SearchField(
                        hint: 'Search your library',
                        onChanged: (_) {},
                      ),
                    ],
                  ),
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      'the wordmark sets its name and chips its mark',
      fileName: 'wordmark',
      // See shell_chrome: the emblem chip must decode before capture.
      pumpBeforeTest: precacheImages,
      builder: () => GoldenTestGroup(
        columns: 3,
        children: <Widget>[
          for (final variant in WaxThemeVariant.values)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                const WaxBrandBlock(tagline: 'Music, podcasts, and audiobooks'),
              ),
            ),
        ],
      ),
    );
  });
}

/// The shell in a window of [size] whose status bar, gesture bar and
/// cutouts take [insets], with a banner, the deck bar and a page (or,
/// [footed], nothing playing and a page with a foot bar of its own; or,
/// [idle], nothing playing and the page alone), and
/// those insets washed over it: what stands in a wash is a surface, never
/// a control or a line of text.
class _UnderInsets extends StatelessWidget {
  const _UnderInsets({
    required this.size,
    required this.insets,
    this.panel = false,
    this.footed = false,
    this.idle = false,
  });

  final Size size;
  final EdgeInsets insets;
  final bool panel;
  final bool footed;

  /// Nothing playing, so the page's rows run to the gesture bar's line.
  final bool idle;

  @override
  Widget build(BuildContext context) => MediaQuery(
    data: MediaQuery.of(context)
        .copyWith(size: size, padding: insets, viewPadding: insets),
    child: SizedBox.fromSize(
      size: size,
      child: Stack(
        children: <Widget>[
          WaxShellFrame(
            destinations: _destinations,
            secondary: _secondaryEntries,
            selected: 'music',
            onSelect: (_) {},
            onToggleCollapsed: () {},
            banners: const <Widget>[
              WaxBanner(
                message: 'Reconnecting to the server.',
                glyph: WaxIcons.offline,
              ),
            ],
            bottom: footed || idle
                ? null
                : DeckBarOffer(
                    title: 'Salt Harbour',
                    subtitle: 'Nightjar',
                    onResume: () {},
                    onDismiss: () {},
                  ),
            panel: panel
                ? WaxSidePanel(
                    title: 'Queue',
                    onClose: () {},
                    child: ListView(
                      children: const <Widget>[
                        MediaListRow(data: _tile, playing: true),
                        MediaListRow(data: _tile),
                      ],
                    ),
                  )
                : null,
            content: WaxScaffold(
              title: 'Albums',
              largeTitle: false,
              onBack: () {},
              actions: <Widget>[
                WaxIconButton(
                  glyph: WaxIcons.search,
                  label: 'Search',
                  onPressed: () {},
                ),
              ],
              fill: footed
                  ? WaxFootedPane(
                      body: ListView(
                        children: <Widget>[
                          for (var row = 0; row < 12; row++)
                            const MediaListRow(data: _tile),
                        ],
                      ),
                      foot: WaxFootBar(
                        child: Padding(
                          padding: const EdgeInsets.all(12),
                          child: Align(
                            alignment: AlignmentDirectional.centerEnd,
                            child: WaxButton(
                              label: 'Save',
                              icon: WaxIcons.check,
                              onPressed: () {},
                            ),
                          ),
                        ),
                      ),
                    )
                  : null,
              slivers: footed
                  ? null
                  : <Widget>[
                      SliverList.list(
                        children: <Widget>[
                          for (var row = 0; row < 12; row++)
                            const MediaListRow(data: _tile),
                        ],
                      ),
                    ],
            ),
          ),
          IgnorePointer(
            child: CustomPaint(size: size, painter: _InsetWash(insets)),
          ),
        ],
      ),
    ),
  );
}

class _InsetWash extends CustomPainter {
  const _InsetWash(this.insets);

  final EdgeInsets insets;

  @override
  void paint(Canvas canvas, Size size) {
    final wash = Paint()..color = const Color(0x66FF3D9A);
    canvas
      ..drawRect(Rect.fromLTWH(0, 0, size.width, insets.top), wash)
      ..drawRect(
        Rect.fromLTWH(
          0,
          size.height - insets.bottom,
          size.width,
          insets.bottom,
        ),
        wash,
      )
      ..drawRect(Rect.fromLTWH(0, 0, insets.left, size.height), wash)
      ..drawRect(
        Rect.fromLTWH(size.width - insets.right, 0, insets.right, size.height),
        wash,
      );
  }

  @override
  bool shouldRepaint(_InsetWash oldDelegate) => oldDelegate.insets != insets;
}
