import 'dart:async';
import 'dart:ui' as ui;

import 'package:flutter/rendering.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../artwork/artwork_providers.dart';
import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../shell/asked_from.dart';
import '../shell/in_flight.dart';
import '../shell/semantics_ids.dart';
import '../shell/sheet_note.dart';
import '../shell/shell_messages.dart';
import 'share_card_export.dart';

/// The platform's way of keeping a finished card.
final shareCardExporterProvider = Provider<ShareCardExporter>(
  (ref) => createShareCardExporter(),
);

/// The two shapes a recap card is cut to, both 1080 wide.
enum ShareCardFormat {
  story(Size(1080, 1920)),
  square(Size(1080, 1080));

  const ShareCardFormat(this.size);

  final Size size;

  /// What the shape is called on its button.
  String labelOf(AppLocalizations l10n) => switch (this) {
    ShareCardFormat.story => l10n.statsCardFormatStory,
    ShareCardFormat.square => l10n.statsCardFormatSquare,
  };

  /// How many top artists the card has room for.
  int get artistCount => this == ShareCardFormat.story ? 5 : 3;
}

/// What one card says: the personal and server recaps draw the same
/// card from different shapes.
class ShareCardData {
  const ShareCardData({
    required this.year,
    required this.headline,
    required this.headlineLabel,
    required this.facts,
    required this.artists,
  });

  /// Everything a personal recap puts on a card.
  factory ShareCardData.personal(AppLocalizations l10n, YearInReview recap) =>
      ShareCardData(
        year: recap.year,
        headline: l10n.formatListenTime(recap.totalMs),
        headlineLabel: l10n.statsListened,
        facts: <(String, String)>[
          ('${recap.sessions}', l10n.statsListensCaption(recap.sessions)),
          ('${recap.distinctItems}', l10n.statsCardFactDifferentThings),
          ('${recap.longestStreakDays}', l10n.statsCardFactDayStreak),
        ],
        artists: <ShareCardArtist>[
          for (final entry in recap.topArtists)
            (name: entry.name, artUrl: entry.artUrl),
        ],
      );

  factory ShareCardData.server(
    AppLocalizations l10n,
    ServerYearInReview recap,
  ) => ShareCardData(
    year: recap.year,
    headline: l10n.formatListenTime(recap.totalMs),
    headlineLabel: l10n.statsYearListenedTogether,
    facts: <(String, String)>[
      (
        '${recap.participants}',
        l10n.statsCardFactListeners(recap.participants),
      ),
      ('${recap.sessions}', l10n.statsListensCaption(recap.sessions)),
    ],
    artists: <ShareCardArtist>[
      for (final entry in recap.topArtists)
        (name: entry.name, artUrl: entry.artUrl),
    ],
  );

  final int year;

  /// The one number the card is about.
  final String headline;
  final String headlineLabel;

  /// The smaller numbers under it, value first.
  final List<(String, String)> facts;

  final List<ShareCardArtist> artists;
}

/// One name on the MOST PLAYED list, and where its cover lives.
///
/// The URL rides the card's data because it is already on the wire and
/// was being dropped; whether it turns into a picture is decided later,
/// by whoever has an artwork store and a frame to spare.
typedef ShareCardArtist = ({String name, String? artUrl});

/// Opens the card picker: both shapes drawn as they will export, each
/// with the verb that keeps it.
Future<void> showShareCardSheet(BuildContext context, ShareCardData data) {
  final colors = WaxColors.of(context);
  return showWaxSheet<void>(
    context: context,
    backgroundColor: colors.surface2,
    isScrollControlled: true,
    builder: (_) => _ShareCardSheet(data: data),
  );
}

class _ShareCardSheet extends ConsumerStatefulWidget {
  const _ShareCardSheet({required this.data});

  final ShareCardData data;

  @override
  ConsumerState<_ShareCardSheet> createState() => _ShareCardSheetState();
}

/// Keyed by the shape being exported, whose own button draws busy while
/// the other waits for it.
class _ShareCardSheetState extends ConsumerState<_ShareCardSheet>
    with InFlight<_ShareCardSheet, ShareCardFormat> {
  /// One boundary per shape, inside the preview that paints it.
  final Map<ShareCardFormat, GlobalKey> _boundaries = {
    for (final format in ShareCardFormat.values) format: GlobalKey(),
  };

  /// The covers, by the artist's place in the list, once they are
  /// fetched AND decoded.
  var _covers = const <int, ImageProvider>{};

  /// The fetch, so an export that beats it can wait rather than
  /// exporting a card whose pictures were a frame away.
  Future<void>? _fetchingCovers;

  /// What the last export came to, said in the sheet.
  SheetLine? _note;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    // On open, not on export: the preview is the export, so a card with
    // covers has to be showing them before anybody presses anything.
    // Kicked off here rather than in initState because the decodes read
    // the inherited MediaQuery through `context`.
    _fetchingCovers ??= _fetchCovers();
  }

  /// Fetches and decodes the covers the cards will draw.
  ///
  /// The decode is the half that matters. `_renderPng` captures one
  /// frame, so an `ImageProvider` handed to the tree undecoded paints
  /// nothing in that frame and the card exports with holes in it; the
  /// future is not finished until `precacheImage` has each one in the
  /// image cache, and only then does the tree hear about them.
  Future<void> _fetchCovers() async {
    // The wordmark chips the emblem asset now, and it sits in the same
    // captured frame as the covers, so it gets the same guarantee. A
    // bundled asset either decodes or the build is broken; the await is
    // the point.
    await precacheImage(WaxWordmark.markImage, context, onError: (_, _) {});
    if (!mounted) return;
    final store = ref.read(artworkStoreProvider);
    // The widest card decides: the story shape lists five.
    final wanted = <ShareCardArtist>[
      ...widget.data.artists.take(
        ShareCardFormat.values
            .map((f) => f.artistCount)
            .reduce((a, b) => a > b ? a : b),
      ),
    ];
    final found = <int, ImageProvider>{};
    for (final (index, artist) in wanted.indexed) {
      final url = artist.artUrl;
      if (url == null || url.isEmpty) continue;
      try {
        final bytes = await store.bytesFor(url, _coverPx);
        if (bytes == null || !mounted) continue;
        final provider = MemoryImage(bytes);
        // The error callback rather than the surrounding catch, because
        // precacheImage does not throw: it completes its future either
        // way and hands a decode failure to FlutterError.onError. Bytes
        // that will not decode - a proxy's HTML error page, a truncated
        // response - would otherwise be recorded as found and drawn as
        // a blank square, which is the hole in the card this whole path
        // exists to prevent.
        var decoded = true;
        await precacheImage(
          provider,
          context,
          onError: (_, _) => decoded = false,
        );
        if (!decoded) continue;
        found[index] = provider;
      } on Object {
        // A cover that will not fetch or will not decode is a monogram,
        // which is a designed state rather than a failure: the card is
        // one frame with no network in it, and it always renders.
      }
    }
    if (!mounted || found.isEmpty) return;
    setState(() => _covers = found);
  }

  /// The rung a cover is fetched at. The card draws it at 4.5% of 1080
  /// - 49 pixels - so this is the smallest rung that cannot look soft.
  static const _coverPx = 128;

  /// What a refused export says: the platform's own account where it
  /// gave one - it names the directory or permission, which no sentence
  /// here can - and the table's otherwise.
  static String _failureMessage(
    AppLocalizations l10n,
    ShareCardFailure kind,
    String? detail,
  ) =>
      detail ??
      switch (kind) {
        ShareCardFailure.writeFailed => l10n.statsCardExportFailed,
        ShareCardFailure.shareRefused => l10n.statsCardShareRefused,
        ShareCardFailure.shareUnsupported => l10n.statsCardShareUnsupported,
        ShareCardFailure.saveUnsupported => l10n.statsCardSaveUnsupported,
        ShareCardFailure.noDestination => l10n.statsCardNoDestination,
      };

  Future<void> _export(ShareCardFormat format) {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    final exporter = ref.read(shareCardExporterProvider);
    void show(String text, {required bool failed}) =>
        setState(() => _note = (text: text, failed: failed));
    void kept(String text) {
      asked.settled(ShellChannel.shareCards, format.name);
      asked.stillThere
          ? show(text, failed: false)
          : asked.messenger.answer(
              text,
              channel: ShellChannel.shareCards,
              subject: format.name,
            );
    }

    void notKept(String text) => asked.refused(
      text,
      about: NotificationKind.library,
      location: asked.location,
      inline: (text) => show(text, failed: true),
      channel: ShellChannel.shareCards,
      subject: format.name,
      name: l10n.bellNameOf(l10n.statsCardTitle, format.labelOf(l10n)),
    );
    setState(() => _note = null);
    return runAs(format, () async {
      try {
        // Bounded, because offline honesty beats a spinner that never
        // ends: a card with monograms is the designed state, and waiting
        // forever for a cover is not.
        await _fetchingCovers?.timeout(
          const Duration(seconds: 2),
          onTimeout: () {},
        );
        if (!mounted) return;
        final png = await _renderPng(format);
        if (png == null) {
          // Dismissed before it was drawn: nothing to keep, or to say.
          if (mounted) notKept(l10n.statsCardDrawFailed);
          return;
        }
        final outcome = await exporter.export(
          png: png,
          fileName: 'waxdeck-${widget.data.year}-${format.name}.png',
          subject: l10n.statsCardSubject(widget.data.year),
        );
        switch (outcome) {
          case ShareCardShared():
            kept(l10n.statsCardShared);
          case ShareCardSaved(:final where):
            kept(l10n.statsCardSaved(where));
          case ShareCardFailed(:final kind, :final detail):
            notKept(_failureMessage(l10n, kind, detail));
        }
      } on Object {
        // A raster that would not encode, a platform directory that does
        // not exist: this is a button, and it has to say so rather than
        // going quiet and un-busying.
        notKept(l10n.statsCardExportFailed);
      }
    });
  }

  /// Encodes the card the preview is already painting. The boundary
  /// sits inside the `FittedBox`, so its layer is the full 1080-wide
  /// card and the shrinking is a transform above it.
  Future<List<int>?> _renderPng(ShareCardFormat format) async {
    await WidgetsBinding.instance.endOfFrame;
    if (!mounted) return null;
    final object = _boundaries[format]?.currentContext?.findRenderObject();
    if (object is! RenderRepaintBoundary) return null;
    // Ratio 1: the card is laid out at its own pixel dimensions, so
    // 1080 wide is 1080 wide on every device.
    final image = await object.toImage();
    try {
      final bytes = await image.toByteData(format: ui.ImageByteFormat.png);
      return bytes?.buffer.asUint8List();
    } finally {
      image.dispose();
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final exporter = ref.watch(shareCardExporterProvider);
    return SafeArea(
      child: SingleChildScrollView(
        child: Padding(
          padding: const EdgeInsets.fromLTRB(
            WaxSpace.s16,
            0,
            WaxSpace.s16,
            WaxSpace.s24,
          ),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              SectionHeader(
                title: l10n.statsCardTitle,
                info: l10n.statsCardPrivacyHelp,
              ),
              if (!exporter.canExport)
                WaxBanner(
                  message: l10n.statsCardNoExport,
                  tone: WaxBannerTone.caution,
                ),
              if (_note case final note?) ...<Widget>[
                SheetNote(note.text, failed: note.failed),
                const SizedBox(height: WaxSpace.s8),
              ],
              // A scrolled Row, not a ListView: the export captures a
              // painted boundary, and a lazy list paints no child that
              // is scrolled out. Unheighted, so text scale can grow it.
              SingleChildScrollView(
                scrollDirection: Axis.horizontal,
                child: Row(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: <Widget>[
                    for (final format in ShareCardFormat.values)
                      Padding(
                        padding: const EdgeInsets.only(right: WaxSpace.s16),
                        child: _Preview(
                          format: format,
                          data: widget.data,
                          covers: _covers,
                          boundaryKey: _boundaries[format]!,
                          busy: busyBy(format),
                          onExport: exporter.canExport && !busy
                              ? () => _export(format)
                              : null,
                        ),
                      ),
                  ],
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// One card as it will export, scaled to fit the sheet.
class _Preview extends StatelessWidget {
  const _Preview({
    required this.format,
    required this.data,
    required this.covers,
    required this.boundaryKey,
    required this.busy,
    required this.onExport,
  });

  static const _height = 180.0;

  final ShareCardFormat format;
  final ShareCardData data;
  final Map<int, ImageProvider> covers;

  /// What the export captures: it wraps the card at its own layout
  /// size, inside the box that shrinks it.
  final GlobalKey boundaryKey;

  final bool busy;
  final VoidCallback? onExport;

  /// Wide enough for the verb under the narrowest card: a story is 101
  /// pixels wide here, with nowhere to put a label.
  static const _minWidth = 150.0;

  @override
  Widget build(BuildContext context) {
    final cardWidth = _height * format.size.width / format.size.height;
    final width = cardWidth < _minWidth ? _minWidth : cardWidth;
    return SizedBox(
      width: width,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        mainAxisSize: MainAxisSize.min,
        children: <Widget>[
          Center(
            child: Semantics(
              identifier: SemanticsIds.shareCardPreview(format.name),
              label: context.l10n.statsCardPreviewSpoken(format.name),
              excludeSemantics: true,
              child: ClipRRect(
                borderRadius: WaxRadius.card,
                child: SizedBox(
                  width: cardWidth,
                  height: _height,
                  // Drawn at its own size and scaled down, so the
                  // preview is the export rather than a lookalike.
                  child: FittedBox(
                    fit: BoxFit.contain,
                    child: RepaintBoundary(
                      key: boundaryKey,
                      child: YearShareCard(
                        format: format,
                        data: data,
                        covers: covers,
                      ),
                    ),
                  ),
                ),
              ),
            ),
          ),
          const SizedBox(height: WaxSpace.s8),
          WaxButton(
            label: busy
                ? context.l10n.statsCardDrawing
                : format.labelOf(context.l10n),
            kind: WaxButtonKind.tonal,
            expand: true,
            semanticsId: SemanticsIds.shareCardExport(format.name),
            busy: busy,
            onPressed: onExport,
          ),
        ],
      ),
    );
  }
}

/// One artist's square on the card: their cover, or their initial.
///
/// A raw [Image] rather than `ArtworkImage`, deliberately. The design
/// system's artwork fades in when its bytes arrive, and this card is
/// captured in a single frame - a fade caught halfway is a cover
/// exported at forty per cent opacity. Everything here is either fully
/// painted on the first frame or is the monogram.
class _Cover extends StatelessWidget {
  const _Cover({required this.edge, required this.name, this.image});

  final double edge;
  final String name;
  final ImageProvider? image;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final provider = image;
    return ClipRRect(
      borderRadius: WaxRadius.thumb,
      child: SizedBox(
        width: edge,
        height: edge,
        child: provider == null
            ? ColoredBox(
                color: colors.surface2,
                child: Center(
                  child: Text(
                    // Digits count: 65daysofstatic gets a 6, not a blank.
                    monogramInitials(name, max: 1) ?? '',
                    style: WaxType.titleEntity.copyWith(
                      fontSize: edge * 0.5,
                      height: 1,
                      color: colors.textTertiary,
                    ),
                  ),
                ),
              )
            : Image(
                image: provider,
                fit: BoxFit.cover,
                // Nothing to fade from and nothing to fade to: the
                // bytes are decoded before this widget exists.
                gaplessPlayback: true,
              ),
      ),
    );
  }
}

/// The card itself, at its export size. Tokens, text, and whatever
/// covers were handed to it already decoded: nothing is fetched here, so
/// it renders the same offline and takes one frame.
class YearShareCard extends StatelessWidget {
  const YearShareCard({
    super.key,
    required this.format,
    required this.data,
    this.covers = const <int, ImageProvider>{},
  });

  final ShareCardFormat format;
  final ShareCardData data;

  /// Covers by the artist's place in [ShareCardData.artists], decoded
  /// before this widget was built: two entries can share a name. A
  /// place with none draws a monogram, which is a designed state: a card
  /// exported on a plane is a card with monograms on it, not a card
  /// with holes.
  final Map<int, ImageProvider> covers;

  /// Everything on the card is sized against the 1080 the card is wide,
  /// so one set of proportions serves both shapes.
  static const _unit = 1080.0;

  double _s(double fraction) => _unit * fraction;

  /// The gap between the card's blocks.
  ///
  /// Tighter on the square, which is the shape with a real ceiling: it
  /// is as tall as it is wide and still owes a wordmark, a headline,
  /// three facts that wrap onto two runs when the numbers are long, and
  /// three names. The story has 840 pixels more to spend on two extra
  /// names, so it keeps the roomier rhythm.
  double get _blockGap => _s(format == ShareCardFormat.story ? 0.05 : 0.03);

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final story = format == ShareCardFormat.story;
    // Every size here is a fraction of 1080 in a box that cannot grow,
    // so the viewer's text scale would overflow the card it is baked
    // into. An exported image is not something they are reading.
    return MediaQuery.withNoTextScaling(
      child: SizedBox(
        width: format.size.width,
        height: format.size.height,
        child: DecoratedBox(
          decoration: BoxDecoration(
            gradient: LinearGradient(
              begin: Alignment.topLeft,
              end: Alignment.bottomRight,
              colors: <Color>[
                colors.accentContainer,
                colors.canvas,
                colors.surface1,
              ],
              stops: const <double>[0, 0.55, 1],
            ),
          ),
          child: Padding(
            padding: EdgeInsets.all(_s(story ? 0.08 : 0.07)),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: <Widget>[
                WaxWordmark(size: _s(0.05), color: colors.textPrimary),
                const Spacer(),
                Text(
                  '${data.year}',
                  style: WaxType.display.copyWith(
                    fontSize: _s(story ? 0.16 : 0.13),
                    height: 1,
                    color: colors.accent,
                  ),
                ),
                SizedBox(height: _s(0.02)),
                Text(
                  data.headline,
                  style: WaxType.display.copyWith(
                    fontSize: _s(story ? 0.11 : 0.09),
                    height: 1.05,
                    color: colors.textPrimary,
                  ),
                ),
                Text(
                  data.headlineLabel,
                  style: WaxType.titleEntity.copyWith(
                    fontSize: _s(0.035),
                    color: colors.textSecondary,
                  ),
                ),
                SizedBox(height: _blockGap),
                // Wrapped: four-digit numbers are wider than two-digit
                // ones and the canvas is fixed either way.
                Wrap(
                  spacing: _s(0.06),
                  runSpacing: _s(0.02),
                  children: <Widget>[
                    for (final (value, label) in data.facts)
                      ConstrainedBox(
                        constraints: BoxConstraints(maxWidth: _s(0.4)),
                        child: Column(
                          mainAxisSize: MainAxisSize.min,
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: <Widget>[
                            Text(
                              value,
                              style: WaxType.titleEntity.copyWith(
                                fontSize: _s(0.05),
                                color: colors.textPrimary,
                              ),
                            ),
                            Text(
                              label,
                              style: WaxType.caption.copyWith(
                                fontSize: _s(0.022),
                                color: colors.textTertiary,
                              ),
                            ),
                          ],
                        ),
                      ),
                  ],
                ),
                if (data.artists.isNotEmpty) ...<Widget>[
                  SizedBox(height: _blockGap),
                  Text(
                    context.l10n.statsCardMostPlayed,
                    style: WaxType.overline.copyWith(
                      fontSize: _s(0.022),
                      color: colors.textTertiary,
                    ),
                  ),
                  SizedBox(height: _s(0.015)),
                  for (final (index, artist)
                      in data.artists.take(format.artistCount).indexed)
                    Padding(
                      padding: EdgeInsets.only(bottom: _s(0.012)),
                      child: Row(
                        children: <Widget>[
                          SizedBox(
                            width: _s(0.06),
                            child: Text(
                              '${index + 1}',
                              style: WaxType.monoData.copyWith(
                                fontSize: _s(0.032),
                                color: colors.accent,
                              ),
                            ),
                          ),
                          _Cover(
                            edge: _s(0.045),
                            name: artist.name,
                            image: covers[index],
                          ),
                          SizedBox(width: _s(0.02)),
                          Expanded(
                            child: Text(
                              artist.name,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: WaxType.titleItem.copyWith(
                                fontSize: _s(0.036),
                                color: colors.textPrimary,
                              ),
                            ),
                          ),
                        ],
                      ),
                    ),
                ],
                const Spacer(),
              ],
            ),
          ),
        ),
      ),
    );
  }
}
