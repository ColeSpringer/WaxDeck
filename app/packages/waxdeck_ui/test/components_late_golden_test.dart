/// Goldens for the components that landed after the design system's own
/// phase: the player's transport and seek clusters, settings rows, the
/// console table, the entity header and its action bar, the palette and
/// its shortcut sheet, the station dial, the mini player, the controls
/// the later phases added (the volume slider, segmented, pills), and the
/// pick group's rows.
///
/// Both passes run here, like every other golden suite. This file was
/// CI-only for a while because the readable baselines are rendered on
/// Linux and it was written on a macOS host, which could not produce
/// one; `make goldens-linux` renders them in a container now, so the
/// host somebody develops on no longer decides which gates they can run.
library;

import 'dart:typed_data';
import 'dart:ui' as ui;

import 'package:alchemist/alchemist.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'support/material_host.dart';

Widget _themed(WaxThemeVariant variant, Widget child) {
  return materialHost(
    buildWaxTheme(variant: variant),
    ColoredBox(
      color: variant.colors.canvas,
      child: Padding(padding: const EdgeInsets.all(12), child: child),
    ),
  );
}

/// The playing bars and the dial's settle never come to rest, so
/// goldens pump a fixed number of frames instead of waiting for a
/// stillness that will not come.
final PumpAction _pumpAnimated = pumpNTimes(
  3,
  const Duration(milliseconds: 120),
);

const _lightAndDark = <WaxThemeVariant>[
  WaxThemeVariant.dark,
  WaxThemeVariant.light,
];

const _music = NowPlayingData(
  title: 'Salt Harbour',
  subtitle: 'Nightjar',
  position: Duration(minutes: 2, seconds: 41),
  duration: Duration(minutes: 4, seconds: 5),
  playing: true,
);

const _book = NowPlayingData(
  title: 'Chapter 9: The long way round',
  subtitle: 'A Bright Shore',
  domain: WaxDomain.audiobooks,
  shape: ArtworkShape.portrait,
  position: Duration(hours: 4, minutes: 12),
  duration: Duration(hours: 11, minutes: 3),
  playing: false,
  speed: 1.4,
);

const _notes =
    'A weekly hour of field recordings from harbours, markets and '
    'train yards, stitched into one long walk. This week the tide '
    'comes in over the mud flats at dawn, a ferry horn answers from '
    'across the estuary, and the fish market opens its shutters.';

class _Job {
  const _Job(this.name, this.state, this.items);

  final String name;
  final String state;
  final int items;
}

const _jobs = <_Job>[
  _Job('Scan library', 'running', 12480),
  _Job('Analyze audio', 'queued', 312),
  _Job('Rebuild covers', 'failed', 4),
];

/// The radio face as the app composes it: the live pill leading the
/// song line, no seek slot, and the song's two verbs in the action row
/// with the sleep timer.
Widget _radioFace(BuildContext context) => PlayerScaffold(
  now: const NowPlayingData(
    title: 'Coastal FM',
    subtitle: 'Ora Lune - Bell Tower',
    domain: WaxDomain.radio,
    shape: ArtworkShape.circle,
    position: Duration.zero,
    duration: Duration.zero,
    live: true,
    playing: true,
  ),
  onCollapse: () {},
  artworkCaptionReserved: true,
  trailingHeaderActions: <Widget>[
    WaxIconButton(
      glyph: WaxIcons.star,
      label: 'Pin this station',
      onPressed: () {},
    ),
    WaxIconButton(glyph: WaxIcons.more, label: 'Station', onPressed: () {}),
  ],
  subtitleOverride: const LiveLine('Ora Lune - Bell Tower'),
  transport: TransportCluster(playing: true, live: true, onPlayPause: () {}),
  actionRow: Wrap(
    alignment: WrapAlignment.center,
    spacing: WaxSpace.s8,
    children: <Widget>[
      WaxIconButton(
        glyph: WaxIcons.heart,
        label: 'Save this song',
        onPressed: () {},
      ),
      WaxIconButton(
        glyph: WaxIcons.search,
        label: 'Find in library',
        onPressed: () {},
      ),
      WaxIconButton(
        glyph: WaxIcons.sleepTimer,
        label: 'Sleep timer',
        onPressed: () {},
      ),
    ],
  ),
);

/// A cover for the pick rows, as a decoded picture of one colour.
late final Uint8List _cover;

Future<Uint8List> _solidPng(Color color) async {
  final recorder = ui.PictureRecorder();
  Canvas(recorder).drawColor(color, BlendMode.src);
  final image = await recorder.endRecording().toImage(4, 4);
  final bytes = await image.toByteData(format: ui.ImageByteFormat.png);
  image.dispose();
  return bytes!.buffer.asUint8List();
}

/// A candidate's similarity bars: a label and a bar each, no figure.
Widget _bars() => Wrap(
  spacing: WaxSpace.s16,
  runSpacing: WaxSpace.s4,
  children: <Widget>[
    for (final (label, value) in const <(String, double)>[
      ('Artist', 0.96),
      ('Album', 0.9),
      ('Year', 1),
      ('Track', 0.62),
    ])
      Row(
        mainAxisSize: MainAxisSize.min,
        children: <Widget>[
          Text(label),
          const SizedBox(width: WaxSpace.s4),
          SizedBox(width: 48, child: WaxProgressBar(value: value)),
        ],
      ),
  ],
);

/// One answer of the review entry's list. No picture is the slot the
/// artwork manager set: the domain glyph, no monogram.
Widget _pickRow(
  String value, {
  required String name,
  String? figure,
  String? badge,
  String? detail,
  String? note,
  bool bars = false,
  bool picture = true,
  bool enabled = true,
}) => WaxPickRow<String>(
  value: value,
  leading: ArtworkImage(
    size: 48,
    artwork: picture ? fixedArtwork(MemoryImage(_cover)) : null,
    monogram: '',
  ),
  figure: figure,
  name: name,
  badge: badge,
  detail: detail,
  note: note,
  footer: bars ? _bars() : null,
  enabled: enabled,
  semanticLabel: name,
);

/// The catalogue's two candidates.
List<Widget> _candidates({
  bool pictures = true,
  bool enabled = true,
  String figure = '96%',
  String name = 'Long Dive, Mono Tides',
}) => <Widget>[
  _pickRow(
    'first',
    figure: figure,
    name: name,
    detail: '2019, Tidal Works, GB, CD, 1 track',
    note: '2 tracks missing',
    bars: true,
    picture: pictures,
    enabled: enabled,
  ),
  const SizedBox(height: WaxSpace.s8),
  _pickRow(
    'second',
    figure: '71%',
    name: 'Long Dive (Remixes), Mono Tides',
    badge: 'Album in your library, edition unknown',
    detail: '2020, Tidal Works, US, Digital Media, 6 tracks',
    bars: true,
    picture: pictures,
    enabled: enabled,
  ),
];

/// The suggested name and the files' own, after a wider gap.
List<Widget> _ownAnswers({bool pictures = true}) => <Widget>[
  const SizedBox(height: WaxSpace.s16),
  _pickRow(
    'suggested',
    name: 'Long Dive, Mono Tides',
    detail: 'From the source title',
    picture: pictures,
  ),
  const SizedBox(height: WaxSpace.s8),
  _pickRow(
    'delivered',
    name: 'Mono Tides - Long Dive, Tidal Works',
    detail: 'As delivered',
    picture: pictures,
  ),
];

void main() {
  setUpAll(() async {
    _cover = await _solidPng(const Color(0xFF7A8F6B));
  });

  group('later components', () {
    goldenTest(
      'the transport holds every medium it drives',
      fileName: 'player_transport',
      pumpBeforeTest: _pumpAnimated,
      builder: () => GoldenTestGroup(
        columns: 1,
        children: <Widget>[
          for (final scale in <double>[1.0, 1.5])
            GoldenTestScenario.withTextScaleFactor(
              name: 'music at $scale',
              textScaler: TextScaler.linear(scale),
              child: _themed(
                WaxThemeVariant.dark,
                SizedBox(
                  width: 460,
                  height: scale > 1 ? 200 : 170,
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    children: <Widget>[
                      SeekCluster(now: _music, onSeek: (_) {}),
                      const SizedBox(height: WaxSpace.s16),
                      TransportCluster(
                        playing: true,
                        onPlayPause: () {},
                        onPrevious: () {},
                        onNext: () {},
                        onShuffle: () {},
                        onRepeat: () {},
                        shuffled: true,
                      ),
                    ],
                  ),
                ),
              ),
            ),
          // Spoken word: skip arrows in place of track steps, the
          // remaining-time line under the bar, and a paused face.
          GoldenTestScenario(
            name: 'spoken word',
            child: _themed(
              WaxThemeVariant.dark,
              SizedBox(
                width: 460,
                height: 190,
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  children: <Widget>[
                    SeekCluster(
                      now: _book,
                      onSeek: (_) {},
                      remainingLabel: '38 percent, 6 hr 51 min left',
                    ),
                    const SizedBox(height: WaxSpace.s16),
                    TransportCluster(
                      playing: false,
                      onPlayPause: () {},
                      onSkipBack: () {},
                      onSkipForward: () {},
                    ),
                  ],
                ),
              ),
            ),
          ),
          // Live: no scrubbing, no steps, and the transport says so
          // by drawing neither.
          GoldenTestScenario(
            name: 'live',
            child: _themed(
              WaxThemeVariant.dark,
              SizedBox(
                width: 460,
                height: 96,
                child: TransportCluster(
                  playing: true,
                  live: true,
                  onPlayPause: () {},
                ),
              ),
            ),
          ),
        ],
      ),
    );

    goldenTest(
      'a settings section reads as rows of one decision each',
      fileName: 'settings_rows',
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in _lightAndDark)
            for (final scale in <double>[1, 1.5])
              GoldenTestScenario(
                name: '${variant.name} ${scale}x',
                child: MediaQuery(
                  data: MediaQueryData(textScaler: TextScaler.linear(scale)),
                  child: _themed(
                    variant,
                    SizedBox(
                      width: 520,
                      child: Column(
                        mainAxisSize: MainAxisSize.min,
                        children: <Widget>[
                          // A sentence the head and a row hold without
                          // printing it, right after each title.
                          const SectionHeader(
                            overline: 'Playback',
                            title: 'Listening',
                            info: 'Applies on this device only',
                          ),
                          WaxSettingRow(
                            title: 'Gapless playback',
                            info:
                                'Joins the tracks an album was mastered '
                                'to run together',
                            control: WaxSwitch(
                              value: true,
                              label: 'Gapless playback',
                              onChanged: (_) {},
                            ),
                          ),
                          WaxSettingRow(
                            title: 'Even out loudness',
                            help: 'Between tracks from different albums',
                            info:
                                'Uses the gain tags your files carry; a '
                                'file without them plays as it is',
                            control: WaxSwitch(
                              value: false,
                              label: 'Even out loudness',
                              onChanged: (_) {},
                            ),
                          ),
                          WaxSettingRow(
                            title: 'Prepare the next track',
                            help:
                                'Only on wifi, so mobile data is '
                                'spent on what you asked for',
                            glyph: WaxIcons.downloads,
                            control: WaxSwitch(
                              value: true,
                              label: 'Prepare the next track on wifi only',
                              onChanged: (_) {},
                            ),
                          ),
                          WaxSettingRow(
                            title: 'Skip back by',
                            help:
                                'How far the back arrow moves in '
                                'podcasts and audiobooks',
                            control: WaxChoice<int>(
                              value: 15,
                              options: const <int>[10, 15, 30],
                              labelFor: (value) => '$value seconds',
                              label: 'Skip back by',
                              onChanged: (_) {},
                            ),
                          ),
                          // A label that says it all: no help line.
                          WaxSettingRow(
                            title: 'Show lyrics',
                            control: WaxSwitch(
                              value: true,
                              label: 'Show lyrics',
                              onChanged: (_) {},
                            ),
                          ),
                          // A control with nothing loaded behind it
                          // yet: disabled, and reported as such.
                          const WaxSettingRow(
                            title: 'Crossfade',
                            help:
                                'Overlap the end of one track with '
                                'the start of the next',
                            control: WaxSwitch(
                              value: false,
                              label: 'Crossfade',
                              onChanged: null,
                            ),
                          ),
                          // The other kind of choice: every option
                          // and its consequence on screen, because
                          // this one is asked in a dialog somebody
                          // cannot take back.
                          WaxRadioGroup<String>(
                            value: 'trash',
                            onChanged: (_) {},
                            options: const <WaxRadioOption<String>>[
                              WaxRadioOption<String>(
                                value: 'trash',
                                label: 'Move to trash',
                                help: 'Restorable from the trash screen',
                              ),
                              WaxRadioOption<String>(
                                value: 'permanent',
                                label: 'Delete permanently',
                                help: 'Gone for good',
                              ),
                            ],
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
      'the console table keeps its columns and its row controls',
      fileName: 'console_table',
      builder: () => GoldenTestGroup(
        columns: 1,
        children: <Widget>[
          // Columns on a desktop and a card per row below sidebar width,
          // so the size class is declared here and both shapes are locked.
          // The table measures its box, which answers no intrinsic height,
          // so the tabular scenario states its own.
          for (final (name, width, height) in const <(String, double, double?)>[
            ('tabular', 1000, 360),
            ('cards', 560, null),
          ])
            for (final variant in _lightAndDark)
              GoldenTestScenario(
                name: '$name ${variant.name}',
                child: MediaQuery(
                  data: MediaQueryData(size: Size(width, 900)),
                  child: _themed(
                    variant,
                    SizedBox(
                      width: width,
                      height: height,
                      child: Column(
                        mainAxisSize: MainAxisSize.min,
                        children: <Widget>[
                          Align(
                            alignment: AlignmentDirectional.centerStart,
                            child: WaxStatGrid(
                              tiles: <StatTile>[
                                const StatTile(
                                  label: 'Items',
                                  value: '104,812',
                                  glyph: WaxIcons.albums,
                                ),
                                StatTile(
                                  label: 'Health',
                                  value: '82',
                                  caption: '311 items want attention',
                                  tone: variant.colors.error,
                                  onTap: () {},
                                ),
                                const StatTile(
                                  label: 'Pending',
                                  value: '12',
                                  caption:
                                      'Elementos pendientes de revision por el '
                                      'equipo de catalogo',
                                ),
                              ],
                            ),
                          ),
                          const SizedBox(height: WaxSpace.s16),
                          WaxTable<_Job>(
                            rows: _jobs,
                            rowId: (job) => job.name,
                            onRowTap: (_) {},
                            caption: 'Background work on this server',
                            columns: <WaxColumn<_Job>>[
                              WaxColumn<_Job>(
                                label: 'Job',
                                text: (job) => job.name,
                                cell: (context, job) => Text(job.name),
                                priority: WaxColumnPriority.primary,
                              ),
                              WaxColumn<_Job>(
                                label: 'State',
                                text: (job) => job.state,
                                cell: (context, job) => CodecChip(job.state),
                              ),
                              WaxColumn<_Job>(
                                label: 'Items',
                                numeric: true,
                                text: (job) => '${job.items}',
                                cell: (context, job) => Text('${job.items}'),
                              ),
                              // A control in the row: the one shape
                              // an over-eager row semantics wrapper
                              // eats.
                              WaxColumn<_Job>(
                                label: '',
                                cell: (context, job) => WaxIconButton(
                                  glyph: WaxIcons.close,
                                  label: 'Cancel ${job.name}',
                                  size: 18,
                                  onPressed: () {},
                                ),
                              ),
                            ],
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
      'a row of stat figures keeps each value over its own caption',
      fileName: 'stat_figures',
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in _lightAndDark)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                // As the stats screen lays them out.
                const SizedBox(
                  width: 420,
                  child: Wrap(
                    spacing: WaxSpace.s32,
                    runSpacing: WaxSpace.s12,
                    children: <Widget>[
                      StatFigure(value: '2h 6m', caption: 'listened'),
                      StatFigure(value: '10', caption: 'sessions'),
                      StatFigure(value: '1h 4m', caption: 'time saved'),
                    ],
                  ),
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      'an entity wears its own header',
      fileName: 'entity_header',
      builder: () => GoldenTestGroup(
        columns: 1,
        children: <Widget>[
          for (final variant in _lightAndDark)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                SizedBox(
                  width: 640,
                  child: EntityHeader(
                    title: 'The Harbour Tapes',
                    subtitle: 'Nightjar',
                    metadata: '1975 · 9 tracks · 41 min',
                    description:
                        'Recorded over four winter nights in a '
                        'converted boathouse, and mixed the following '
                        'spring.',
                    actions: <WaxAction>[
                      WaxAction(
                        label: 'Play',
                        semanticsId: 'play',
                        glyph: WaxIcons.play,
                        emphasis: WaxActionEmphasis.primary,
                        onPressed: () {},
                      ),
                      WaxAction(
                        label: 'Shuffle',
                        semanticsId: 'shuffle',
                        glyph: WaxIcons.shuffle,
                        onPressed: () {},
                      ),
                      WaxAction(
                        label: 'Downloaded',
                        semanticsId: 'download',
                        glyph: WaxIcons.downloads,
                        state: const WaxActionState.done(),
                      ),
                    ],
                    trailing: <Widget>[
                      StarButton(starred: true, onChanged: (_) {}),
                    ],
                    overflow: WaxIconButton(
                      glyph: WaxIcons.more,
                      label: 'More',
                      onPressed: () {},
                    ),
                  ),
                ),
              ),
            ),
          // A book: portrait art on a matte, which is the shape rule
          // the header has to honour rather than crop.
          GoldenTestScenario(
            name: 'portrait',
            child: _themed(
              WaxThemeVariant.dark,
              SizedBox(
                width: 640,
                child: EntityHeader(
                  title: 'A Bright Shore',
                  subtitle: 'Read by Ines Marchetti',
                  metadata: '11 hr 3 min · 24 chapters',
                  // Where the cover came from, under the cover. The
                  // caption is bounded by the artwork's width, so a long
                  // provider name wraps under the picture rather than
                  // widening the column beside it.
                  artworkCaption: 'From the Cover Art Archive',
                  shape: ArtworkShape.portrait,
                  domain: WaxDomain.audiobooks,
                  links: <EntityHeaderLink>[
                    EntityHeaderLink(
                      label: 'By Mirren Vaux',
                      semanticsId: 'author',
                      onPressed: () {},
                    ),
                    EntityHeaderLink(
                      label: 'Book 2 of The Tide Almanac',
                      semanticsId: 'series',
                      onPressed: () {},
                    ),
                  ],
                  actions: <WaxAction>[
                    WaxAction(
                      label: 'Resume',
                      semanticsId: 'resume',
                      glyph: WaxIcons.play,
                      emphasis: WaxActionEmphasis.primary,
                      onPressed: () {},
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
      'the palette and the reference sheet share one voice',
      fileName: 'palette_and_shortcuts',
      builder: () => GoldenTestGroup(
        columns: 1,
        children: <Widget>[
          GoldenTestScenario(
            name: 'palette',
            child: _themed(
              WaxThemeVariant.dark,
              SizedBox(
                width: 560,
                height: 340,
                child: WaxCommandPalette(
                  onQueryChanged: (_) {},
                  onRun: (_) {},
                  onClose: () {},
                  groups: const <WaxPaletteGroup>[
                    WaxPaletteGroup(
                      title: 'Commands',
                      entries: <WaxPaletteEntry>[
                        WaxPaletteEntry(
                          id: 'play',
                          label: 'Play or pause',
                          glyph: WaxIcons.play,
                          shortcut: 'Space',
                        ),
                        WaxPaletteEntry(
                          id: 'queue',
                          label: 'Show the queue',
                          detail: 'Opens beside the page on a desktop',
                          glyph: WaxIcons.queue,
                          shortcut: 'Ctrl Q',
                        ),
                      ],
                    ),
                    WaxPaletteGroup(
                      title: 'Library',
                      entries: <WaxPaletteEntry>[
                        WaxPaletteEntry(
                          id: 'al-1',
                          label: 'The Harbour Tapes',
                          detail: 'Album · Nightjar',
                          glyph: WaxIcons.albums,
                        ),
                      ],
                    ),
                  ],
                ),
              ),
            ),
          ),
          GoldenTestScenario(
            name: 'shortcut sheet',
            child: _themed(
              WaxThemeVariant.dark,
              SizedBox(
                width: 520,
                height: 400,
                child: WaxShortcutSheet(
                  onClose: () {},
                  groups: const <WaxShortcutGroup>[
                    WaxShortcutGroup(
                      title: 'Playback',
                      rows: <WaxShortcutRow>[
                        WaxShortcutRow(label: 'Play or pause', keys: 'Space'),
                        WaxShortcutRow(label: 'Next track', keys: 'Ctrl →'),
                        WaxShortcutRow(label: 'Volume up', keys: 'Ctrl ↑'),
                      ],
                    ),
                    WaxShortcutGroup(
                      title: 'Getting around',
                      rows: <WaxShortcutRow>[
                        WaxShortcutRow(
                          label: 'Command palette',
                          keys: 'Ctrl K',
                        ),
                        WaxShortcutRow(label: 'Search', keys: '/'),
                      ],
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
      'the dial and the mini window are their own surfaces',
      fileName: 'dial_and_mini_player',
      pumpBeforeTest: _pumpAnimated,
      builder: () => GoldenTestGroup(
        columns: 1,
        children: <Widget>[
          for (final variant in _lightAndDark)
            GoldenTestScenario(
              name: 'dial ${variant.name}',
              child: _themed(
                variant,
                SizedBox(
                  width: 460,
                  height: 260,
                  child: StationDial(
                    onTune: (_) {},
                    onStop: () {},
                    initialIndex: 1,
                    stations: const <DialStation>[
                      DialStation(name: 'Coastal FM'),
                      DialStation(
                        name: 'Ora Lune',
                        nowPlaying: 'Bell Tower',
                        playing: true,
                      ),
                      DialStation(name: 'Night Bus Radio'),
                      DialStation(name: 'Harbour Jazz'),
                    ],
                  ),
                ),
              ),
            ),
          // The mini window is a fixed 320 by 96 by contract, so the
          // golden is the whole window rather than a slice of one.
          GoldenTestScenario(
            name: 'mini player',
            child: _themed(
              WaxThemeVariant.dark,
              SizedBox(
                width: 320,
                height: 96,
                child: MiniPlayer(
                  now: _music,
                  onRestore: () {},
                  actions: DeckBarActions(
                    onPlayPause: () {},
                    onNext: () {},
                    onPrevious: () {},
                  ),
                ),
              ),
            ),
          ),
        ],
      ),
    );

    // Here rather than beside the other card goldens because captions
    // came later, which is what this file collects. What it locks is a
    // measurement: hiding them must not change the cell a card had.
    goldenTest(
      'a card hiding its captions keeps the cell it had',
      fileName: 'card_captions',
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final captions in WaxCaptionMode.values)
            GoldenTestScenario(
              name: captions.name,
              child: _themed(
                WaxThemeVariant.dark,
                SizedBox(
                  width: 280,
                  child: Row(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: <Widget>[
                      MediaCard(
                        width: 120,
                        captions: captions,
                        data: const MediaTileData(
                          title: 'Salt Harbour',
                          subtitle: 'Nightjar',
                          trailingText: '4:05',
                        ),
                      ),
                      const SizedBox(width: WaxSpace.s12),
                      MediaCard(
                        width: 120,
                        captions: captions,
                        data: const MediaTileData(
                          title: 'A Bright Shore',
                          subtitle: 'Read by Ines Okonjo',
                          domain: WaxDomain.audiobooks,
                          shape: ArtworkShape.portrait,
                          progress: 0.4,
                          trailingText: '3 hr left',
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
      'a clamped paragraph cuts at its budget and unfolds whole',
      fileName: 'clamped_box',
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final clamped in <bool>[true, false])
            GoldenTestScenario(
              name: clamped ? 'clamped' : 'unfolded',
              child: _themed(
                WaxThemeVariant.dark,
                SizedBox(
                  width: 280,
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: <Widget>[
                      ClampedBox(
                        budget: 64,
                        clamped: clamped,
                        onOverflow: (_) {},
                        child: Text(
                          _notes,
                          style: WaxType.body.copyWith(
                            color: WaxThemeVariant.dark.colors.textSecondary,
                          ),
                        ),
                      ),
                      WaxButton(
                        label: clamped ? 'Show more' : 'Show less',
                        kind: WaxButtonKind.inline,
                        onPressed: () {},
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
      'the controls the later phases added',
      fileName: 'late_controls',
      builder: () => GoldenTestGroup(
        columns: 3,
        children: <Widget>[
          for (final variant in WaxThemeVariant.values)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                SizedBox(
                  width: 300,
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: <Widget>[
                      // The volume row: slider plus its mute glyph,
                      // which is one control over one piece of state.
                      WaxSlider(
                        value: 0.62,
                        label: 'Volume',
                        glyph: WaxIcons.volume,
                        mutedGlyph: WaxIcons.volumeMuted,
                        onMute: () {},
                        onChanged: (_) {},
                      ),
                      const SizedBox(height: WaxSpace.s12),
                      WaxSlider(
                        value: 0,
                        muted: true,
                        label: 'Volume',
                        glyph: WaxIcons.volume,
                        mutedGlyph: WaxIcons.volumeMuted,
                        onMute: () {},
                        onChanged: (_) {},
                      ),
                      const SizedBox(height: WaxSpace.s12),
                      WaxSegmented(
                        label: 'Order',
                        selected: 'added',
                        onSelect: (_) {},
                        segments: const <WaxSegment>[
                          WaxSegment(name: 'az', label: 'A-Z'),
                          WaxSegment(name: 'added', label: 'Added'),
                        ],
                      ),
                      const SizedBox(height: WaxSpace.s12),
                      // The same choice while it cannot be made.
                      const WaxSegmented(
                        label: 'Order',
                        selected: 'added',
                        onSelect: null,
                        segments: <WaxSegment>[
                          WaxSegment(name: 'az', label: 'A-Z'),
                          WaxSegment(name: 'added', label: 'Added'),
                        ],
                      ),
                      const SizedBox(height: WaxSpace.s12),
                      Row(
                        children: <Widget>[
                          WaxPill(
                            label: 'Speed 1.4 times',
                            text: '1.4x',
                            mono: true,
                            selected: true,
                            onPressed: () {},
                          ),
                          const SizedBox(width: WaxSpace.s8),
                          WaxPill(
                            label: 'Sleep timer',
                            text: 'Sleep',
                            onPressed: () {},
                          ),
                          const SizedBox(width: WaxSpace.s8),
                          StarButton(starred: false, onChanged: (_) {}),
                        ],
                      ),
                      const SizedBox(height: WaxSpace.s12),
                      Align(
                        alignment: Alignment.centerLeft,
                        child: WaxFab(
                          label: 'Play everything',
                          glyph: WaxIcons.play,
                          onPressed: () {},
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
      'the desktop deck bar keeps its transport on the centre line',
      fileName: 'deck_bar_desktop',
      builder: () => GoldenTestGroup(
        columns: 1,
        children: <Widget>[
          for (final (name, now, actions)
              in <(String, NowPlayingData, DeckBarActions)>[
                (
                  'music',
                  const NowPlayingData(
                    title: 'Salt Harbour',
                    subtitle: 'Nightjar',
                    position: Duration(minutes: 2, seconds: 41),
                    duration: Duration(minutes: 4, seconds: 5),
                    playing: true,
                    starred: true,
                    volume: 0.6,
                  ),
                  DeckBarActions(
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
                    onVolume: (_) {},
                    onMute: () {},
                    onMore: () {},
                    onExpand: () {},
                  ),
                ),
                (
                  'live',
                  const NowPlayingData(
                    title: 'Coastal FM',
                    subtitle: 'Ora Lune - Bell Tower',
                    domain: WaxDomain.radio,
                    shape: ArtworkShape.circle,
                    position: Duration.zero,
                    duration: Duration.zero,
                    playing: true,
                    live: true,
                    volume: 0.6,
                  ),
                  DeckBarActions(
                    onPlayPause: () {},
                    onVolume: (_) {},
                    onMute: () {},
                    onSaveSong: (_) {},
                    onExpand: () {},
                  ),
                ),
              ])
            GoldenTestScenario(
              name: name,
              child: _themed(
                WaxThemeVariant.dark,
                SizedBox(
                  width: 1600,
                  child: DeckBar(
                    now: now,
                    sizeClass: WaxSizeClass.wide,
                    actions: actions,
                  ),
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      'a busy control keeps its place and its colours',
      fileName: 'controls_busy',
      pumpBeforeTest: _pumpAnimated,
      builder: () => GoldenTestGroup(
        columns: 1,
        children: <Widget>[
          for (final variant in _lightAndDark)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                Column(
                  mainAxisSize: MainAxisSize.min,
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: <Widget>[
                    for (final busy in <bool>[false, true])
                      Padding(
                        padding: const EdgeInsets.only(bottom: WaxSpace.s8),
                        child: Row(
                          mainAxisSize: MainAxisSize.min,
                          children: <Widget>[
                            WaxButton(
                              label: 'Scan now',
                              icon: WaxIcons.refresh,
                              busy: busy,
                              onPressed: () {},
                            ),
                            const SizedBox(width: WaxSpace.s8),
                            WaxButton(
                              label: 'Empty trash',
                              kind: WaxButtonKind.tonal,
                              busy: busy,
                              onPressed: () {},
                            ),
                            const SizedBox(width: WaxSpace.s8),
                            WaxButton(
                              label: 'Back up now',
                              kind: WaxButtonKind.text,
                              busy: busy,
                              onPressed: () {},
                            ),
                            const SizedBox(width: WaxSpace.s8),
                            WaxIconButton(
                              glyph: WaxIcons.refresh,
                              label: 'Sweep',
                              busy: busy,
                              onPressed: () {},
                            ),
                            const SizedBox(width: WaxSpace.s8),
                            WaxPill(
                              label: 'Voice boost',
                              busy: busy,
                              onPressed: () {},
                            ),
                          ],
                        ),
                      ),
                    // A state to read is drawn lit, in the accent while
                    // active; only the last, with nothing to do, takes
                    // the disabled tint.
                    const Row(
                      mainAxisSize: MainAxisSize.min,
                      children: <Widget>[
                        WaxIconButton(
                          glyph: WaxIcons.success,
                          label: 'Downloaded',
                          active: true,
                          status: true,
                          onPressed: null,
                        ),
                        SizedBox(width: WaxSpace.s8),
                        WaxIconButton(
                          glyph: WaxIcons.downloads,
                          label: 'Waiting for wifi',
                          status: true,
                          onPressed: null,
                        ),
                        SizedBox(width: WaxSpace.s8),
                        WaxIconButton(
                          glyph: WaxIcons.downloads,
                          label: 'Download',
                          onPressed: null,
                        ),
                      ],
                    ),
                  ],
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      'every action in a row is one pill, whatever its state',
      fileName: 'action_bar',
      pumpBeforeTest: _pumpAnimated,
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in _lightAndDark)
            for (final scale in <double>[1.0, 2.0])
              GoldenTestScenario.withTextScaleFactor(
                name: '${variant.name} at $scale',
                textScaler: TextScaler.linear(scale),
                child: _themed(
                  variant,
                  // Narrow at 2.0, so one label wraps and grows its own
                  // pill while the rest keep one height.
                  SizedBox(
                    width: scale > 1 ? 280 : 520,
                    child: WaxActionBar(
                      actions: <WaxAction>[
                        WaxAction(
                          label: 'Play',
                          semanticsId: 'play',
                          glyph: WaxIcons.play,
                          emphasis: WaxActionEmphasis.primary,
                          onPressed: () {},
                        ),
                        WaxAction(
                          label: 'Download',
                          semanticsId: 'ready',
                          glyph: WaxIcons.downloads,
                          onPressed: () {},
                        ),
                        WaxAction(
                          label: 'Download',
                          semanticsId: 'busy',
                          glyph: WaxIcons.downloads,
                          state: const WaxActionState.busy(),
                          onPressed: () {},
                        ),
                        const WaxAction(
                          label: 'Downloading',
                          semanticsId: 'progress',
                          glyph: WaxIcons.downloads,
                          state: WaxActionState.progress(0.42),
                        ),
                        const WaxAction(
                          label: 'Downloaded',
                          semanticsId: 'done',
                          glyph: WaxIcons.downloads,
                          state: WaxActionState.done(),
                        ),
                        const WaxAction(
                          label: 'Queued for download',
                          semanticsId: 'status',
                          glyph: WaxIcons.downloads,
                          state: WaxActionState.status(),
                        ),
                        WaxAction(
                          label: 'Retry download',
                          semanticsId: 'failed',
                          glyph: WaxIcons.downloads,
                          state: const WaxActionState.failed(),
                          detail: 'Not enough space on this device',
                          onPressed: () {},
                        ),
                      ],
                      trailing: <Widget>[
                        StarButton(starred: true, onChanged: (_) {}),
                      ],
                      overflow: WaxMenuButton<int>(
                        items: const <WaxMenuItem<int>>[
                          WaxMenuItem<int>(value: 1, label: 'Share'),
                        ],
                        onSelected: (_) {},
                      ),
                    ),
                  ),
                ),
              ),
        ],
      ),
    );

    goldenTest(
      'a custom row is one control, its ink on its own ground',
      fileName: 'ink_tappable',
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in _lightAndDark)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                SizedBox(
                  width: 320,
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    children: <Widget>[
                      for (final (title, detail, ground)
                          in <(String, String, Color?)>[
                            ('Kitchen', 'Speaker on this network', null),
                            (
                              'Backups',
                              'Last run 2 hours ago',
                              variant.colors.surface1,
                            ),
                          ])
                        WaxInkTappable(
                          label: '$title, $detail',
                          onPressed: () {},
                          color: ground ?? Colors.transparent,
                          borderRadius: ground == null ? null : WaxRadius.card,
                          child: Padding(
                            padding: const EdgeInsets.all(WaxSpace.s12),
                            child: Row(
                              children: <Widget>[
                                WaxIcon(
                                  WaxIcons.cast,
                                  size: 20,
                                  color: variant.colors.textSecondary,
                                ),
                                const SizedBox(width: WaxSpace.s12),
                                Expanded(
                                  child: Column(
                                    crossAxisAlignment:
                                        CrossAxisAlignment.start,
                                    children: <Widget>[
                                      Text(
                                        title,
                                        style: WaxType.body.copyWith(
                                          color: variant.colors.textPrimary,
                                        ),
                                      ),
                                      Text(
                                        detail,
                                        style: WaxType.caption.copyWith(
                                          color: variant.colors.textTertiary,
                                        ),
                                      ),
                                    ],
                                  ),
                                ),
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
      'a hairline rules off rows across, and panes down',
      fileName: 'hairline',
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in _lightAndDark)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                SizedBox(
                  width: 320,
                  // As tall as the rows, which the rule down runs beside.
                  child: IntrinsicHeight(
                    child: Row(
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: <Widget>[
                        Expanded(
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: <Widget>[
                              for (final (i, row) in const <String>[
                                'Kitchen',
                                'Study',
                                'Garden',
                              ].indexed) ...<Widget>[
                                // The line alone between rows, then a rule
                                // that keeps a band of air around it.
                                if (i == 1) const WaxHairline(),
                                if (i == 2)
                                  const WaxHairline(extent: WaxSpace.s16),
                                Padding(
                                  padding: const EdgeInsets.symmetric(
                                    vertical: WaxSpace.s8,
                                  ),
                                  child: Text(
                                    row,
                                    style: WaxType.body.copyWith(
                                      color: variant.colors.textPrimary,
                                    ),
                                  ),
                                ),
                              ],
                            ],
                          ),
                        ),
                        const WaxHairline.vertical(extent: WaxSpace.s24),
                        Expanded(
                          child: Text(
                            'Preview',
                            style: WaxType.body.copyWith(
                              color: variant.colors.textSecondary,
                            ),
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
      'a disclosure holds its section shut until it is opened',
      fileName: 'disclosure',
      // Opened before the harness sizes the scene, so it makes room.
      pumpBeforeTest: (tester) async {
        for (var i = 0; i < _lightAndDark.length; i++) {
          await tester.tap(find.text('Edition').at(i));
        }
        await tester.pumpAndSettle();
      },
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in _lightAndDark)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                const SizedBox(
                  width: 320,
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    children: <Widget>[
                      WaxDisclosure(
                        title: 'Edition',
                        children: <Widget>[
                          MonoDetailRow(
                            label: 'Publisher',
                            value: 'Harbour Press',
                          ),
                          MonoDetailRow(label: 'Narrator', value: 'Ora Lune'),
                        ],
                      ),
                      WaxDisclosure(
                        title: 'Transcript',
                        children: <Widget>[Text('Never drawn while shut')],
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
      'a progress bar is a 4 px track filled by its fraction',
      fileName: 'progress_bar',
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in _lightAndDark)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                SizedBox(
                  width: 280,
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    children: <Widget>[
                      for (final value in const <double>[
                        0,
                        0.42,
                        1,
                      ]) ...<Widget>[
                        WaxProgressBar(value: value),
                        const SizedBox(height: WaxSpace.s16),
                      ],
                      // A quota at its cap, in the verdict's own colour.
                      WaxProgressBar(value: 1, tone: variant.colors.error),
                    ],
                  ),
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      'a message bar floats in its inset, its action at the end, or under a '
      'long message where it is wide',
      fileName: 'message_bar',
      builder: () => GoldenTestGroup(
        columns: 2,
        // The bar measures its action against its width, which an intrinsic
        // column width asks: the cell is the scenario's width.
        columnWidthBuilder: (_) => const FixedColumnWidth(392),
        children: <Widget>[
          for (final (name, bar) in <(String, WaxMessageBar)>[
            ('alone', const WaxMessageBar(message: 'Scan started')),
            (
              'with an action',
              WaxMessageBar(
                message: 'Restored Kind of Blue',
                actionLabel: 'Undo',
                onAction: () {},
              ),
            ),
            (
              'waiting for its action',
              WaxMessageBar(
                message: 'Marked finished',
                actionLabel: 'Undo',
                onAction: () {},
                onClose: () {},
              ),
            ),
            (
              'long',
              WaxMessageBar(
                message:
                    'a.flac, b.flac and c.flac: the tags could not be '
                    'written, so the files keep their old titles',
                actionLabel: 'Open review',
                onAction: () {},
              ),
            ),
            (
              'cut short',
              WaxMessageBar(
                message: List.filled(
                  12,
                  'a.flac: the cover could not be fetched',
                ).join(', '),
                maxLines: 6,
                actionLabel: 'Details',
                onAction: () {},
                onClose: () {},
              ),
            ),
          ])
            for (final variant in _lightAndDark)
              GoldenTestScenario(
                name: '${variant.name} $name',
                child: _themed(variant, SizedBox(width: 360, child: bar)),
              ),
        ],
      ),
    );

    goldenTest(
      'an info tip opens its text in a popover under the glyph',
      fileName: 'info_tip',
      // After the harness has sized the scene, which would close it.
      whilePerforming: (tester) async {
        for (var i = 0; i < _lightAndDark.length; i++) {
          await tester.tap(find.byType(WaxInfoTip).at(i));
        }
        await tester.pumpAndSettle();
        return null;
      },
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in _lightAndDark)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                SizedBox(
                  width: 320,
                  height: 140,
                  child: Overlay(
                    initialEntries: <OverlayEntry>[
                      OverlayEntry(
                        builder: (_) => const Align(
                          alignment: Alignment.topLeft,
                          child: WaxInfoTip(
                            message:
                                'Counts only the plays you listened '
                                'through to the end',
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
      'the radio face is live, with nothing to seek',
      fileName: 'player_radio',
      pumpBeforeTest: _pumpAnimated,
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in _lightAndDark)
            for (final size in const <Size>[Size(400, 720), Size(720, 400)])
              GoldenTestScenario(
                name:
                    '${variant.name} '
                    '${size.width > size.height ? 'landscape' : 'portrait'}',
                child: MediaQuery(
                  data: MediaQueryData(size: size),
                  child: _themed(
                    variant,
                    SizedBox.fromSize(
                      size: size,
                      child: Builder(builder: _radioFace),
                    ),
                  ),
                ),
              ),
        ],
      ),
    );

    goldenTest(
      'a Load more footer: ready, pressed over its ghost, and a scroll\'s '
      'ghost alone',
      fileName: 'load_more_footer',
      // The pressed state is the footer's own, so it is reached by a
      // press rather than handed in.
      pumpBeforeTest: (tester) async {
        final presses = find.descendant(
          of: find.byType(_PressedFooter),
          matching: find.byType(WaxButton),
        );
        for (var i = 0; i < presses.evaluate().length; i++) {
          await tester.tap(presses.at(i));
        }
        // Past the press's ink, which is not the state on show.
        for (var i = 0; i < 30; i++) {
          await tester.pump(const Duration(milliseconds: 100));
        }
        await _pumpAnimated(tester);
      },
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in _lightAndDark)
            for (final (name, footer) in <(String, Widget)>[
              (
                'ready',
                LoadMoreFooter(
                  label: 'Load more episodes',
                  loading: false,
                  onLoadMore: () {},
                ),
              ),
              ('pressed', const _PressedFooter()),
              (
                'scrolled',
                LoadMoreFooter(
                  label: 'Load more episodes',
                  loading: true,
                  onLoadMore: () {},
                ),
              ),
            ])
              GoldenTestScenario(
                name: '${variant.name} $name',
                child: _themed(variant, SizedBox(width: 320, child: footer)),
              ),
        ],
      ),
    );

    goldenTest(
      'a QR code is dark on white in both themes',
      fileName: 'qr_code',
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final variant in _lightAndDark)
            GoldenTestScenario(
              name: variant.name,
              child: _themed(
                variant,
                WaxQrCode(
                  side: 25,
                  dark: <bool>[for (var i = 0; i < 625; i++) i * i % 7 < 3],
                  label: 'QR code of the link',
                  size: 160,
                ),
              ),
            ),
        ],
      ),
    );

    goldenTest(
      'a pick group: picture-led rows, one picked with its footer, the '
      'rest where they were',
      fileName: 'pick_rows',
      // Decoded first, so the covers are drawn rather than mid-load.
      pumpBeforeTest: (tester) async {
        await precacheImages(tester);
        await _pumpAnimated(tester);
      },
      builder: () => GoldenTestGroup(
        columns: 2,
        children: <Widget>[
          for (final (name, width, group)
              in <(String, double, Widget Function())>[
                (
                  'unpicked',
                  460,
                  () => WaxPickGroup<String>(
                    value: null,
                    onChanged: (_) {},
                    children: _candidates(),
                  ),
                ),
                (
                  'picked with footer',
                  460,
                  () => WaxPickGroup<String>(
                    value: 'first',
                    onChanged: (_) {},
                    children: _candidates(),
                  ),
                ),
                (
                  'no picture',
                  460,
                  () => WaxPickGroup<String>(
                    value: 'suggested',
                    onChanged: (_) {},
                    children: <Widget>[
                      ..._candidates(pictures: false),
                      ..._ownAnswers(pictures: false),
                    ],
                  ),
                ),
                (
                  'read-only',
                  460,
                  () => WaxPickGroup<String>(
                    value: 'second',
                    onChanged: null,
                    children: <Widget>[..._candidates(), ..._ownAnswers()],
                  ),
                ),
                (
                  'two-line name',
                  460,
                  () => WaxPickGroup<String>(
                    value: 'first',
                    onChanged: (_) {},
                    // An identical match beside a near one: the names
                    // still start in one column.
                    children: _candidates(
                      figure: '100%',
                      name:
                          'Long Dive (Extended Remixes and Rarities from '
                          'the Harbour Sessions), Mono Tides',
                    ),
                  ),
                ),
                (
                  're-identifying',
                  460,
                  // The catalogue rows belong to the search being
                  // replaced: drawn, dimmed and out of reach, while the
                  // files' own name stays picked.
                  () => WaxPickGroup<String>(
                    value: 'delivered',
                    onChanged: (_) {},
                    children: <Widget>[
                      ..._candidates(enabled: false),
                      ..._ownAnswers(),
                    ],
                  ),
                ),
                (
                  'phone width',
                  360,
                  // The second row's edition facts take their second line
                  // rather than losing the track count.
                  () => WaxPickGroup<String>(
                    value: 'first',
                    onChanged: (_) {},
                    children: <Widget>[..._candidates(), ..._ownAnswers()],
                  ),
                ),
              ])
            for (final variant in _lightAndDark)
              GoldenTestScenario(
                name: '${variant.name} $name',
                child: _themed(variant, SizedBox(width: width, child: group())),
              ),
        ],
      ),
    );
  });
}

/// A footer whose press starts a page that never lands.
class _PressedFooter extends StatefulWidget {
  const _PressedFooter();

  @override
  State<_PressedFooter> createState() => _PressedFooterState();
}

class _PressedFooterState extends State<_PressedFooter> {
  var _loading = false;

  @override
  Widget build(BuildContext context) => LoadMoreFooter(
    label: 'Load more episodes',
    loading: _loading,
    onLoadMore: () => setState(() => _loading = true),
  );
}
