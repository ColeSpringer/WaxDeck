import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/foundation.dart' show clampDouble;
import 'package:flutter/physics.dart';
import 'package:flutter/rendering.dart';
import 'package:material_ui/material_ui.dart';

import '../icons/wax_icon.dart';
import '../l10n/wax_l10n.dart';
import '../tokens/breakpoints.dart';
import '../tokens/colors.dart';
import '../tokens/motion.dart';
import '../tokens/spacing.dart';
import '../tokens/typography.dart';
import 'artwork.dart';
import 'backdrop.dart';
import 'controls.dart';
import 'now_playing_line.dart';
import 'semantics_slots.dart';
import 'swipe_devices.dart';
import 'view_data.dart';

/// The transport row.
///
/// Music gets previous/next; spoken word swaps them for interval seeks;
/// radio drops them entirely, because there is nowhere to skip to on a
/// live stream. Controls appear only when they mean something.
class TransportCluster extends StatelessWidget {
  const TransportCluster({
    required this.playing,
    required this.onPlayPause,
    this.onPrevious,
    this.onNext,
    this.onSkipBack,
    this.onSkipForward,
    this.onShuffle,
    this.onRepeat,
    this.shuffled = false,
    this.repeat = false,
    this.canNext = true,
    this.live = false,
    this.skipBackSeconds = 15,
    this.skipForwardSeconds = 30,
    this.size,
    this.ids = const PlayerIds(),
    super.key,
  });

  final bool playing;
  final VoidCallback? onPlayPause;
  final VoidCallback? onPrevious;
  final VoidCallback? onNext;
  final VoidCallback? onSkipBack;
  final VoidCallback? onSkipForward;
  final VoidCallback? onShuffle;
  final VoidCallback? onRepeat;
  final bool shuffled;
  final bool repeat;

  /// Whether the next control leads anywhere. Separate from [onNext],
  /// which asks whether this surface offers one at all: a spoken-word
  /// face has no next button, and a music face at the end of its queue
  /// has one that is greyed rather than gone.
  final bool canNext;

  final bool live;

  final int skipBackSeconds;
  final int skipForwardSeconds;

  /// Diameter of the play button: by default 64, or 56 beside the artwork,
  /// where height is short. Car mode uses a much larger one.
  final double? size;

  /// The e2e handles, supplied by the caller (see [PlayerIds]).
  final PlayerIds ids;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.waxL10n;
    final spoken = onSkipBack != null || onSkipForward != null;
    final size =
        this.size ?? (PlayerScaffold.sideBySide(context) ? 56.0 : 64.0);

    return Row(
      mainAxisAlignment: MainAxisAlignment.center,
      children: <Widget>[
        if (onShuffle != null)
          WaxIconButton(
            glyph: WaxIcons.shuffle,
            label: shuffled ? l10n.playerShuffleOff : l10n.playerShuffle,
            active: shuffled,
            onPressed: onShuffle,
            semanticsId: ids.shuffle,
          ),
        if (spoken)
          WaxIconButton(
            glyph: WaxIcons.rewind,
            label: l10n.playerSkipBackSeconds(skipBackSeconds),
            size: 28,
            onPressed: onSkipBack,
            semanticsId: ids.skipBack,
          )
        else if (onPrevious != null)
          WaxIconButton(
            glyph: WaxIcons.previous,
            label: l10n.commonPrevious,
            size: 28,
            onPressed: onPrevious,
            semanticsId: ids.previous,
          ),
        Padding(
          padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s16),
          child: Semantics(
            identifier: ids.play,
            button: true,
            label: playing
                ? (live ? l10n.commonStop : l10n.commonPause)
                : l10n.commonPlay,
            excludeSemantics: true,
            onTap: onPlayPause,
            child: Material(
              color: colors.accent,
              shape: const CircleBorder(),
              animationDuration: Duration.zero,
              child: InkWell(
                customBorder: const CircleBorder(),
                onTap: onPlayPause,
                child: SizedBox(
                  width: size,
                  height: size,
                  child: Center(
                    child: WaxIcon(
                      playing
                          ? (live ? WaxIcons.stop : WaxIcons.pause)
                          : WaxIcons.play,
                      size: size * 0.44,
                      active: true,
                      color: colors.onAccent,
                    ),
                  ),
                ),
              ),
            ),
          ),
        ),
        if (spoken)
          WaxIconButton(
            glyph: WaxIcons.fastForward,
            label: l10n.playerSkipForwardSeconds(skipForwardSeconds),
            size: 28,
            onPressed: onSkipForward,
            semanticsId: ids.skipForward,
          )
        else if (onNext != null)
          WaxIconButton(
            glyph: WaxIcons.next,
            label: l10n.commonNext,
            size: 28,
            onPressed: canNext ? onNext : null,
            semanticsId: ids.next,
          ),
        if (onRepeat != null)
          WaxIconButton(
            glyph: repeat ? WaxIcons.repeatOne : WaxIcons.repeatAll,
            label: repeat ? l10n.playerRepeatOne : l10n.playerRepeat,
            active: repeat,
            onPressed: onRepeat,
            semanticsId: ids.repeat,
          ),
      ],
    );
  }
}

/// The seek bar with its flanking timecodes. A live face passes no
/// seek at all: see [PlayerScaffold.seek].
class SeekCluster extends StatelessWidget {
  const SeekCluster({
    required this.now,
    this.onSeek,
    this.peaks,
    this.marks,
    this.remainingLabel,
    this.remainingBetween = false,
    this.spans,
    this.semanticsId,
    super.key,
  });

  final NowPlayingData now;
  final ValueChanged<Duration>? onSeek;

  /// Normalised peaks; when absent the bar renders as a styled slider
  /// rather than inventing a waveform.
  final List<double>? peaks;

  /// Divisions to tick along the bar: a book's chapters under a
  /// whole-book envelope.
  final List<Duration>? marks;

  /// Books add "42 percent, 6 hr 12 min left" under the bar.
  final String? remainingLabel;

  /// Draws [remainingLabel] between the timecodes rather than on a line of
  /// its own, for a face short of height.
  final bool remainingBetween;

  /// What picks the span the bar draws, between the timecodes too.
  final Widget? spans;

  /// The e2e handle for the seek bar, supplied by the caller.
  final String? semanticsId;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final remaining = switch (remainingLabel) {
      final label? => Text(
        label,
        maxLines: remainingBetween ? 1 : null,
        overflow: remainingBetween ? TextOverflow.ellipsis : null,
        style: WaxType.caption.copyWith(color: colors.textTertiary),
      ),
      null => null,
    };
    return Column(
      children: <Widget>[
        WaxSeekBar(
          position: now.position,
          duration: now.duration,
          buffered: now.buffered,
          peaks: peaks,
          marks: marks,
          onSeek: onSeek,
          semanticsId: semanticsId,
        ),
        Row(
          mainAxisAlignment: MainAxisAlignment.spaceBetween,
          children: <Widget>[
            Text(
              formatTimecode(now.position),
              style: WaxType.monoTime.copyWith(color: colors.textSecondary),
            ),
            ?spans,
            if (remainingBetween && remaining != null)
              Flexible(
                child: Padding(
                  padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s8),
                  child: remaining,
                ),
              ),
            Text(
              formatTimecode(now.duration),
              style: WaxType.monoTime.copyWith(color: colors.textSecondary),
            ),
          ],
        ),
        if (!remainingBetween && remaining != null)
          Padding(
            padding: const EdgeInsets.only(top: WaxSpace.s4),
            child: remaining,
          ),
      ],
    );
  }
}

/// The full player: one scaffold, four faces.
///
/// Music, podcasts, audiobooks, and radio all render through here. The
/// medium configures the slots (which clusters exist, what the bottom
/// region holds); the scaffold owns the backdrop, the hero artwork, the
/// drag-to-dismiss affordance, and the landscape arrangement, so the
/// faces cannot drift apart.
class PlayerScaffold extends StatefulWidget {
  const PlayerScaffold({
    required this.now,
    required this.transport,
    this.seek,
    this.onCollapse,
    this.actionRow,
    this.artworkCaption,
    this.artworkCaptionFallback,
    this.artworkCaptionReserved = false,
    this.onArtworkTap,
    this.artworkLabel,
    this.heroOverlay,
    this.titleOverline,
    this.titleLink,
    this.subtitleLink,
    this.subtitleOverride,
    this.titleTrailing,
    this.volume,
    this.bottomRegion,
    this.trailingHeaderActions,
    this.ids = const PlayerIds(),
    super.key,
  }) : assert(onArtworkTap == null || artworkLabel != null);

  final NowPlayingData now;
  final Widget transport;

  /// The seek cluster, or null on a face with nothing to seek: a live
  /// stream. Null takes the slot out with its gap, rather than leaving
  /// an empty band between the title and the transport.
  final Widget? seek;

  final VoidCallback? onCollapse;

  /// Lyrics, queue, mix, overflow: the per-medium verbs.
  final Widget? actionRow;

  /// A line under the artwork saying where the picture came from. Under
  /// the cover rather than in the title block because it describes the
  /// image and not what is playing: on radio the picture routinely
  /// belongs to a third party while the title belongs to the station.
  final String? artworkCaption;

  /// What the caption line draws instead where [artworkCaption] does not
  /// fit it: the part that has to survive a narrow face.
  final String? artworkCaptionFallback;

  /// That this face keeps the caption line whether or not it has one.
  ///
  /// The hero is sized against the room a caption needs, so a face whose
  /// mark comes and goes draws the cover at one extent and then another
  /// - mid-Hero flight from the deck bar, on a window narrow enough for
  /// the extent to bind. Both faces that draw a mark are like that: the
  /// player's arrives from a read after the first frame and is absent
  /// for a library nothing has enriched, and radio's turns over with
  /// every song. Set, the slot is held and left blank when there is
  /// nothing to put in it, so the cover has one size for the session.
  final bool artworkCaptionReserved;

  /// Turns the hero to the face's next picture. Null leaves the artwork a
  /// picture, with no gesture and no control of its own.
  final VoidCallback? onArtworkTap;

  /// The hero's spoken name while [onArtworkTap] is set.
  final String? artworkLabel;

  /// Drawn over the artwork at its own extent: radio's platter ring.
  /// Decoration rather than a control, so it is expected to ignore
  /// pointers and the hero keeps its own gestures.
  final Widget? heroOverlay;

  /// What the title belongs to, above it: the show an episode is from.
  /// Its own slot because it is a link rather than a caption, and
  /// because the line under the title is already spoken for (an
  /// artist, a chapter).
  final Widget? titleOverline;

  /// Where the title leads; null draws it as text, in the same place.
  final NowPlayingLink? titleLink;

  /// Where [NowPlayingData.subtitle] leads. A [subtitleOverride] is not
  /// that line, so it takes no link from here.
  final NowPlayingLink? subtitleLink;

  /// The line under the title, when it is live rather than fixed: a
  /// book's chapter changes while the title does not, and the face that
  /// draws it must be able to tick without rebuilding the hero. Takes
  /// the place of [NowPlayingData.subtitle].
  final Widget? subtitleOverride;

  /// Star and rating: they grade what is playing rather than driving it,
  /// so they sit with the title block rather than in the row of verbs -
  /// on a line of their own under the subtitle, or beside the title where
  /// the artwork is beside the controls.
  final Widget? titleTrailing;

  /// This surface's own output level, where the platform gives it one.
  /// Its own slot rather than a verb in the action row: it is live state
  /// with a track, not a button, and the row is a row of buttons.
  final Widget? volume;

  /// Up-next peek, chapters, notes, transcript. Not drawn beside the
  /// artwork in a window too short for it and the controls both.
  final Widget? bottomRegion;

  /// The controls at the right of the header bar.
  ///
  /// One touch target tall each: the bar states its own height so the
  /// provenance between the islands can be centred against the whole of
  /// it. That height is a floor rather than a cap - the toolbar's slots
  /// are not clipped, so anything taller than a [WaxIconButton] here
  /// paints outside the bar and over the artwork.
  final List<Widget>? trailingHeaderActions;

  /// The e2e handles for the scaffold's own controls.
  final PlayerIds ids;

  /// Under this height a stacked face does not fit its own clusters, so
  /// the arrangement goes side by side whatever the width class says.
  static const double _shortWindow = 480;

  /// Whether the face is drawn with its artwork beside its controls: a
  /// window wider than it is tall with not much tall. Compact-landscape is
  /// the obvious case, and the reason - a stack of clusters under a hero
  /// does not fit - is about height rather than about width class: a
  /// 740x360 desktop window is not compact and has the same problem, and
  /// stacking there overflows by the last few pixels of the action row.
  static bool sideBySide(BuildContext context) {
    final size = MediaQuery.sizeOf(context);
    return size.width > size.height &&
        (WaxSizeClass.of(context).isCompact || size.height < _shortWindow);
  }

  @override
  State<PlayerScaffold> createState() => _PlayerScaffoldState();
}

class _PlayerScaffoldState extends State<PlayerScaffold>
    with SingleTickerProviderStateMixin {
  /// How far down the finger has taken the surface, in pixels. Never
  /// negative: the player is already as far up as it goes.
  double _drag = 0;

  /// The release, as a spring rather than a duration: a drag that is let
  /// go is still moving, and the settle has to carry that speed or it
  /// reads as the surface being caught.
  ///
  /// Built here rather than lazily: a player nobody dragged would
  /// otherwise build its first controller inside `dispose`, where the
  /// ticker has no live element to find.
  late final AnimationController _settle;

  /// Downward speed, in pixels a second, that dismisses whatever the
  /// distance was. A flick is a decision; waiting for it to cross a
  /// threshold is not.
  static const double _flingVelocity = 700;

  /// How far down the surface has to be, as a fraction of its own
  /// height, for a slow release to dismiss it.
  static const double _dismissFraction = 0.28;

  /// How long after an island changes size a press beside it is still
  /// taken as aimed at where the island was.
  static const Duration _settleWindow = Duration(milliseconds: 350);

  // Hit testing happens at pointer down, so a press that begins on an
  // island stays with it; these guard the gap beside one.
  int _islandChanges = 0;
  int _islandChangesAtDown = 0;
  Timer? _settling;
  bool _downWhileSettling = false;
  final Set<int> _pointers = <int>{};

  /// Moves the art rather than rebuilding it as the hero starts or stops
  /// turning, so a cover mid-fade does not start over.
  final GlobalKey _art = GlobalKey(debugLabel: 'player-hero-art');

  @override
  void initState() {
    super.initState();
    _settle = AnimationController.unbounded(vsync: this)
      ..addListener(() => setState(() => _drag = math.max(0, _settle.value)));
  }

  @override
  void dispose() {
    _settling?.cancel();
    _settle.dispose();
    super.dispose();
  }

  bool _islandChanged(SizeChangedLayoutNotification _) {
    _islandChanges++;
    _settling?.cancel();
    _settling = Timer(_settleWindow, () => _settling = null);
    return false;
  }

  // At the physical press: a tap recognizer reports its own down up to a
  // press timeout later. The first finger's only, which is the one a tap
  // comes from, so a second cannot overwrite it.
  void _pointerDown(PointerDownEvent event) {
    if (_pointers.isEmpty) {
      _islandChangesAtDown = _islandChanges;
      _downWhileSettling = _settling != null;
    }
    _pointers.add(event.pointer);
  }

  void _pointerGone(PointerEvent event) => _pointers.remove(event.pointer);

  void _tap() {
    // A finger already down when an island moved protects a person; a
    // click landing inside the window catches one aimed by a stale rect.
    if (_islandChanges != _islandChangesAtDown || _downWhileSettling) return;
    widget.onCollapse?.call();
  }

  void _dragStart(DragStartDetails details) => _settle.stop();

  void _dragUpdate(DragUpdateDetails details) {
    setState(() => _drag = math.max(0, _drag + details.delta.dy));
  }

  void _dragEnd(DragEndDetails details) {
    final collapse = widget.onCollapse;
    final height = context.size?.height ?? 0;
    final velocity = details.velocity.pixelsPerSecond.dy;
    if (collapse != null &&
        (velocity > _flingVelocity ||
            (height > 0 && _drag > height * _dismissFraction))) {
      // The route's own exit takes it from here; springing back first
      // would be the surface arguing with the gesture.
      collapse();
      return;
    }
    if (!WaxMotion.of(context).animationsEnabled) {
      setState(() => _drag = 0);
      return;
    }
    _settle.animateWith(
      SpringSimulation(
        const SpringDescription(mass: 1, stiffness: 500, damping: 34),
        _drag,
        0,
        // Downward flicks are handled above, so what arrives here is a
        // release that is going nowhere or heading back up; the spring
        // takes that speed with it.
        velocity,
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final size = MediaQuery.sizeOf(context);
    final landscape = PlayerScaffold.sideBySide(context);
    // The transport comes before what is under it: a phone on its side
    // small enough that the bottom region would push controls off the
    // screen draws none.
    final inside = MediaQuery.paddingOf(context).deflateSize(size);
    final regionFits =
        !landscape ||
        inside.height >=
            _landscapeNeeds(context, _landscapeRegionMin, inside.width);
    final now = widget.now;

    Widget surface = SafeArea(
      child: Column(
        children: <Widget>[
          _header(context, colors),
          Expanded(
            child: landscape
                ? _landscape(context, colors)
                : _portrait(context, colors),
          ),
          // Kept where it is not drawn: a face reads through it.
          if (widget.bottomRegion != null)
            Offstage(
              offstage: !regionFits,
              child: ExcludeFocus(
                excluding: !regionFits,
                child: _ContentIsland(child: widget.bottomRegion!),
              ),
            ),
        ],
      ),
    );

    if (_drag > 0) {
      // The content moves and the backdrop stays. The player is pushed
      // over whatever was underneath and nothing paints there during the
      // gesture, so sliding the whole surface would drag a hole into
      // view; the backdrop is atmosphere and holds still while the
      // content leaves through it.
      surface = Transform.translate(
        offset: Offset(0, _drag),
        child: Opacity(
          opacity: (1 - _drag / (size.height * 1.6)).clamp(0.35, 1.0),
          child: surface,
        ),
      );
    }

    return WaxBackdrop(
      domain: now.domain,
      // Its own Material context, transparent so the backdrop shows
      // through: this is a whole surface rather than a widget inside
      // one, and the controls on it - every ink response in the design
      // system - need an ancestor to splash onto. A caller that wrapped
      // this in a Scaffold would get its canvas over the backdrop.
      child: Material(
        type: MaterialType.transparency,
        animationDuration: Duration.zero,
        child: Semantics(
          identifier: widget.ids.surface,
          container: true,
          // A handle on the surface, not a description of it. Without
          // this the title, the artist, and both timecodes fold into
          // this node's label: the player is one string that counts up
          // once a second, and its text is addressable nowhere else.
          // Same guard, same reason, as the deck bar.
          explicitChildNodes: true,
          // Direct manipulation, so it tracks the finger even under
          // reduced motion: what that setting turns off is decoration,
          // not the ability to put something back where it came from.
          // The release is where it takes effect.
          child: MouseRegion(
            // The one hover affordance: over the space that dismisses,
            // the pointer says so. The content islands below put it back
            // to an arrow, because over them nothing happens.
            cursor: widget.onCollapse == null
                ? MouseCursor.defer
                : SystemMouseCursors.click,
            child: Listener(
              onPointerDown: widget.onCollapse == null ? null : _pointerDown,
              onPointerUp: widget.onCollapse == null ? null : _pointerGone,
              onPointerCancel: widget.onCollapse == null ? null : _pointerGone,
              // Opaque, so the space around the artwork dismisses too;
              // children hit-test first and keep their taps. Pointer only:
              // readers use the collapse control.
              child: GestureDetector(
                behavior: HitTestBehavior.opaque,
                excludeFromSemantics: true,
                // A mouse's way out, on the surface the drag owns.
                onTap: widget.onCollapse == null ? null : _tap,
                child: GestureDetector(
                  behavior: HitTestBehavior.opaque,
                  excludeFromSemantics: true,
                  // A finger's and a trackpad's pull, not a mouse's: that
                  // is a selection of the text under the face.
                  supportedDevices: swipeDevices,
                  onVerticalDragStart: widget.onCollapse == null
                      ? null
                      : _dragStart,
                  onVerticalDragUpdate: widget.onCollapse == null
                      ? null
                      : _dragUpdate,
                  onVerticalDragEnd: widget.onCollapse == null
                      ? null
                      : _dragEnd,
                  child: NotificationListener<SizeChangedLayoutNotification>(
                    onNotification: _islandChanged,
                    child: surface,
                  ),
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }

  /// The gutter each header control keeps around itself.
  ///
  /// Taken out of the header's own padding rather than added to it, so
  /// the controls sit exactly where they always did and the pixels
  /// beside them change hands instead: they belong to the control's
  /// island now, not to the dismissing surface. Without a buffer a thumb
  /// a few pixels off the overflow menu lands on the centre stretch and
  /// shuts the player, and islanding the buttons alone cannot fix that -
  /// an island wraps its child exactly, so it adds no room to miss into.
  static const EdgeInsets _headerControlGutter = EdgeInsets.symmetric(
    horizontal: WaxSpace.s8,
  );

  /// The header's height, stated rather than measured.
  ///
  /// A toolbar that centres its middle against the whole bar has to lay
  /// that middle out itself, so it takes the height it is given instead
  /// of the height of its tallest child - which is what the row this
  /// replaced did. One touch target is that height: every control that
  /// goes in this bar is a [WaxIconButton], which is exactly that
  /// square, and [trailingHeaderActions] says so.
  ///
  /// Except that the provenance between them is type, and a bar of a
  /// fixed height would lay a large accessibility size out into 44
  /// logical pixels and paint the overflow over the artwork - the
  /// toolbar constrains its middle and nothing clips it. So the floor is
  /// the touch target and the bar grows with the reader's setting past
  /// it, by the same allowance one caption line takes under the cover.
  double _headerHeight(BuildContext context) => math.max(
    WaxSpace.touchTarget,
    MediaQuery.textScalerOf(context).scale(_captionAllowance),
  );

  Widget _header(BuildContext context, WaxColors colors) => SizedBox(
    height: _headerHeight(context),
    // NavigationToolbar rather than a Row: an Expanded middle centres
    // itself in what the two islands leave over, which is the middle of
    // the bar only if they are the same width - and they never are, one
    // collapse button against three controls. This lays the provenance
    // out at its own width, centres it against the whole header, and
    // shifts it only when it would collide with a side.
    //
    // The controls are islands, the space between and around them is
    // not. That space stays dismissing on purpose: on a phone the
    // content box is the full width, and it is the only region a tap can
    // land in. Nothing covers it now that the middle is intrinsic, so
    // the taps reach the surface's own opaque detector, which is what
    // dismisses them.
    child: NavigationToolbar(
      middleSpacing: WaxSpace.s8,
      // Centred in the slot rather than handed straight over: the
      // toolbar gives its leading a tight height, and an island
      // stretched down a bar that grew for the type would be room to
      // miss the button into that no longer dismisses. `widthFactor`
      // because the slot's width is the whole bar and its measured width
      // is what the middle is centred against.
      leading: Center(
        widthFactor: 1,
        child: _ContentIsland(
          child: Padding(
            padding: _headerControlGutter,
            child: WaxIconButton(
              glyph: WaxIcons.collapse,
              label: context.waxL10n.playerCollapse,
              onPressed: widget.onCollapse,
              semanticsId: widget.ids.collapse,
            ),
          ),
        ),
      ),
      middle: widget.now.provenance == null
          ? null
          : Text(
              widget.now.provenance!,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: WaxType.caption.copyWith(color: colors.textSecondary),
            ),
      trailing: widget.trailingHeaderActions == null
          ? null
          : _ContentIsland(
              child: Padding(
                padding: _headerControlGutter,
                child: Row(
                  mainAxisSize: MainAxisSize.min,
                  children: widget.trailingHeaderActions!,
                ),
              ),
            ),
    ),
  );

  Widget _portrait(BuildContext context, WaxColors colors) {
    return Center(
      child: _ContentIsland(
        child: ConstrainedBox(
          // Desktop centres the same face rather than stretching it: a
          // player is a fixed-width object on a wide window, and queue
          // and lyrics prefer the side panel to an overlay there. On a
          // wide window the gutters either side of this box are what a
          // pointer clicks to leave; on a phone the box is the width and
          // the header's stretch is the whole of that region.
          constraints: const BoxConstraints(maxWidth: _contentMaxWidth),
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s24),
            child: CustomMultiChildLayout(
              delegate: _HeroAndControlsLayout(headroom: _titleHeadroom),
              children: <Widget>[
                // The hero takes what the clusters below do not want,
                // rather than a fraction of the window: what sits under
                // the artwork varies by face.
                LayoutId(
                  id: _Portrait.hero,
                  child: LayoutBuilder(
                    builder: (context, constraints) {
                      // The gutter comes out of the extent, and a caption
                      // under a cover at its floor draws into it.
                      final extent = math.min(
                        constraints.maxWidth,
                        constraints.maxHeight - WaxSpace.s32,
                      );
                      // Nothing left to draw art in: a very short window
                      // gives its height to the controls.
                      if (extent < 96) return const SizedBox.shrink();
                      return _hero(extent, captionWidth: constraints.maxWidth);
                    },
                  ),
                ),
                // Bounded to the whole slot and scrollable inside it: the
                // clusters take their natural height while there is room
                // and the hero yields first; past it they scroll.
                LayoutId(
                  id: _Portrait.controls,
                  child: SingleChildScrollView(
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
                      children: <Widget>[
                        _titleBlock(colors, trailing: widget.titleTrailing),
                        const SizedBox(height: WaxSpace.s20),
                        if (widget.seek != null) ...<Widget>[
                          widget.seek!,
                          const SizedBox(height: WaxSpace.s16),
                        ],
                        widget.transport,
                        if (widget.volume != null) ...<Widget>[
                          const SizedBox(height: WaxSpace.s8),
                          widget.volume!,
                        ],
                        if (widget.actionRow != null) ...<Widget>[
                          const SizedBox(height: WaxSpace.s16),
                          widget.actionRow!,
                        ],
                        const SizedBox(height: WaxSpace.s16),
                      ],
                    ),
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }

  /// The widest the face gets: a player is a fixed-width object, and
  /// this is the box everything in it lays out inside.
  static const double _contentMaxWidth = 520;

  /// The largest the artwork goes: as wide as the content box, less the
  /// gutters it sits in.
  ///
  /// One cap, not one per arrangement: each already bounds itself, and
  /// three unrelated numbers had a desktop drawing a phone's square.
  static const double _heroCap = _contentMaxWidth - WaxSpace.s24 * 2;

  /// A show's cover is the same square on every episode, so it says
  /// less the larger it gets. A ratio rather than a flat number, so it
  /// moves with the other faces instead of sitting still.
  static const double _podcastHeroRatio = 0.48;

  /// The vertical room one caption line and its gap take at the
  /// platform's own text size, so a hero that carries one shrinks by
  /// that much rather than overflowing the slot it was measured into.
  /// Scaled by the reader's text setting at the point of use: at twice
  /// the size the line is twice as tall, and reserving the unscaled
  /// figure would overflow exactly the layout that needs the room most.
  static const double _captionAllowance = 24;

  /// The artwork, at whatever extent the layout has for it, with its
  /// caption under it where there is one, as wide as the artwork or, where
  /// the layout has more room than a short window's cover takes,
  /// [captionWidth].
  Widget _hero(double extent, {double captionWidth = 0}) {
    final caption = widget.artworkCaption;
    // Reserved for a caption this face may yet draw as well as for one
    // it is drawing: the alternative is a cover at full extent that
    // shrinks by the allowance the moment a mark arrives.
    final reserved = caption != null || widget.artworkCaptionReserved;
    // Grown as the caption grows: a nonlinear scaler grows small type
    // more than the allowance taken as one size.
    final allowance = MediaQuery.textScalerOf(context)
        .extentOf(WaxType.caption, _captionAllowance);
    final room = reserved ? math.max(96.0, extent - allowance) : extent;
    final size = math.min(
      room,
      widget.now.domain == WaxDomain.podcasts
          ? _heroCap * _podcastHeroRatio
          : _heroCap,
    );
    final art = Hero(
      tag: 'deck-artwork',
      child: ArtworkImage(
        size: size,
        artwork: widget.now.artwork,
        monogram: widget.now.title,
        // The face is the one surface where the artwork *is* the
        // identification: a station with no logo and no matched track
        // gets its name, set, rather than two letters on a swatch.
        placeholder: widget.now.domain == WaxDomain.radio
            ? ArtworkPlaceholder.wordmark
            : ArtworkPlaceholder.initials,
        shape: widget.now.shape,
        domain: widget.now.domain,
      ),
    );
    // Sized to the artwork rather than to the slot: the overlay is a
    // ring around the cover, and a stack that filled the extent would
    // draw it around the gutter on a podcast, whose art is smaller than
    // the room it is given.
    final framed = KeyedSubtree(
      key: _art,
      child: widget.heroOverlay == null
          ? art
          : SizedBox.square(
              dimension: size,
              child: Stack(
                fit: StackFit.expand,
                children: <Widget>[art, widget.heroOverlay!],
              ),
            ),
    );
    final onTap = widget.onArtworkTap;
    final hero = onTap == null
        ? framed
        : WaxTappable(
            label: widget.artworkLabel!,
            onPressed: onTap,
            semanticsId: widget.ids.artwork,
            borderRadius: BorderRadius.circular(
              ArtworkImage.cornerRadius(widget.now.shape, size),
            ),
            // A tap and no drag, so a pull that starts on the art still
            // reaches the surface's dismissal.
            child: GestureDetector(
              behavior: HitTestBehavior.opaque,
              excludeFromSemantics: true,
              onTap: onTap,
              child: framed,
            ),
          );
    if (!reserved) return hero;
    return SizedBox(
      width: math.max(size, captionWidth),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: <Widget>[
          hero,
          const SizedBox(height: WaxSpace.s8),
          // The line `_captionAllowance` reserved, blank without a caption
          // (a zero-width space is one line of its type), and one widget
          // either way, so a flip is a new string, not a new widget.
          ExcludeSemantics(
            excluding: caption == null,
            child: ArtworkCaption(
              caption ?? '\u200b',
              align: TextAlign.center,
              fallback: caption == null ? null : widget.artworkCaptionFallback,
            ),
          ),
        ],
      ),
    );
  }

  /// The narrowest the landscape control column is allowed to get.
  ///
  /// The transport is the widest thing in it and does not wrap: five
  /// controls around a 64 px play button measure 272, so a column given
  /// less than that overflows however small the artwork beside it is.
  /// The hero yields first, and disappears rather than squeezing the
  /// controls off the edge. A level is wider still, at 308.
  double get _landscapeControlsMin => widget.volume == null ? 288 : 312;

  /// The same with the stars beside the title: their 272, a gap, and the
  /// least of a title worth reading. A book's action row takes 438 of it on
  /// one line in Spanish, its smaller artwork leaving the difference.
  static const double _landscapeTitledMin = 424;

  /// The least artwork that column is widened at the cost of.
  static const double _landscapeArtMin = 120;

  /// The slot height under which a title has one line rather than two: a
  /// second would be the last row of controls off the screen.
  static const double _landscapeOneLine = 300;

  /// The height inside the insets a landscape face needs to draw a bottom
  /// region too: the header, the controls with a little between them, and
  /// the up-next peek.
  static const double _landscapeRegionMin = 348;

  /// What a level, or the stars under the title, take of the height: one
  /// row of controls and the gap over it.
  static const double _landscapeLine = WaxSpace.touchTarget + WaxSpace.s8;

  /// [height] at the reader's type size, and with the lines a face [width]
  /// wide may have over the ones it is measured with.
  double _landscapeNeeds(BuildContext context, double height, double width) =>
      MediaQuery.textScalerOf(context).extentOf(WaxType.caption, height) +
      (widget.volume == null ? 0 : _landscapeLine) +
      (widget.titleTrailing == null || _starsBeside(width)
          ? 0
          : _landscapeLine);

  /// What [width] leaves the artwork beside a column of [controls].
  double _artworkWidth(double width, double controls) =>
      width - WaxSpace.s24 * 2 - WaxSpace.s24 - controls;

  /// Whether a face [width] wide has its stars beside the title rather than
  /// under it, where the height they take is the play button's. The artwork
  /// gives up width for that, but not to less than is worth drawing.
  bool _starsBeside(double width) =>
      widget.titleTrailing != null &&
      _artworkWidth(width, _landscapeTitledMin) >= _landscapeArtMin;

  /// Landscape is a side-by-side arrangement of the same slots, owned
  /// here so the four faces inherit it rather than each inventing a
  /// letterboxed portrait layout.
  Widget _landscape(BuildContext context, WaxColors colors) {
    return LayoutBuilder(
      builder: (context, constraints) =>
          _landscapeRow(context, colors, constraints),
    );
  }

  Widget _landscapeRow(
    BuildContext context,
    WaxColors colors,
    BoxConstraints constraints,
  ) {
    // Both axes of the slot this is drawn in, not of the window. The
    // window was what this measured, and the slot is the window less the
    // header, the system insets, and the bottom region - which was
    // nothing until the spoken-word faces gained one, and is a third of
    // the difference now. A hero sized from the window overflowed a
    // short landscape window by whatever the region took.
    final height = constraints.maxHeight;
    final width = constraints.maxWidth;
    // Sized by both axes. The height it can fill is the obvious bound
    // and it was the only one here, which is how a 568x320 window ended
    // up drawing 256 px of artwork beside a column with 240 px for
    // controls that need 272.
    final beside = _starsBeside(width);
    final extent = math.min(
      height - WaxSpace.s64,
      _artworkWidth(
        width,
        beside ? _landscapeTitledMin : _landscapeControlsMin,
      ),
    );
    final title = _titleBlock(
      colors,
      alignStart: true,
      trailing: beside ? null : widget.titleTrailing,
      oneLine: height < _landscapeNeeds(context, _landscapeOneLine, width),
    );
    return Padding(
      // Inside the padding rather than around it, so the gutters this
      // leaves are still surface: landscape puts the content edge to
      // edge, and these two strips plus the header are the whole of what
      // a pointer has to click on.
      padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s24),
      child: _ContentIsland(
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.center,
          children: <Widget>[
            if (extent >= 96) ...<Widget>[
              _hero(extent),
              const SizedBox(width: WaxSpace.s24),
            ],
            Expanded(
              // The controls need what they need, and a large text scale
              // can leave them more than the height there is. Scrolling is
              // what gives; a drag started in here belongs to the scroll
              // rather than to the dismissal, which is why the artwork
              // side stays the drag handle.
              child: SingleChildScrollView(
                child: _ControlStack(
                  room: height,
                  headroom: widget.titleOverline == null
                      ? _titleHeadroom
                      : _overlineHeadroom(context),
                  children: <Widget>[
                    if (beside)
                      Row(
                        crossAxisAlignment: CrossAxisAlignment.end,
                        children: <Widget>[
                          // One stop on a reader's way, or the line under
                          // the title, level with the stars, is read first.
                          Expanded(
                            child: Semantics(
                              container: true,
                              explicitChildNodes: true,
                              child: title,
                            ),
                          ),
                          const SizedBox(width: WaxSpace.s16),
                          widget.titleTrailing!,
                        ],
                      )
                    else
                      title,
                    if (widget.seek case final seek?)
                      _Gap(WaxSpace.s16, child: seek),
                    _Gap(
                      widget.seek == null ? WaxSpace.s16 : WaxSpace.s12,
                      child: widget.transport,
                    ),
                    // On one line where the column is wide enough: a phone's
                    // browser draws a level too, in the least height.
                    if (widget.volume != null || widget.actionRow != null)
                      _Gap(
                        WaxSpace.s12,
                        child: Wrap(
                          alignment: WrapAlignment.center,
                          crossAxisAlignment: WrapCrossAlignment.center,
                          spacing: WaxSpace.s16,
                          runSpacing: WaxSpace.s8,
                          children: <Widget>[?widget.volume, ?widget.actionRow],
                        ),
                      ),
                  ],
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }

  /// The space a linked title's target takes over the title block, which
  /// with the gaps around the words brings one line of it to a full touch
  /// target. The layouts take it out of the space already there: the
  /// least gap under the hero is [WaxSpace.s16]. Where there is none the
  /// target is shorter, and the player no taller.
  double get _titleHeadroom => widget.titleLink == null
      ? 0
      : widget.titleOverline == null
      ? WaxSpace.s16
      // The gaps under the show and over the rating row are the rest.
      : 5;

  /// The same over a show's link, whose target is a full one around a line
  /// of [WaxType.label].
  double _overlineHeadroom(BuildContext context) => math.max(
    0,
    (WaxSpace.touchTarget -
            MediaQuery.textScalerOf(context).lineOf(WaxType.label)) /
        2,
  );

  /// Each line on its own, centred on its own width. Sharing a row with
  /// the rating centred the pair, not the title, and it was never
  /// tunable: the rating row is 272 of the box's 472.
  ///
  /// A linked line's target takes in the gaps around it, so the words
  /// stand where they do as text.
  ///
  /// [trailing] is what is under it, where that is not beside it.
  Widget _titleBlock(
    WaxColors colors, {
    bool alignStart = false,
    required Widget? trailing,
    bool oneLine = false,
  }) {
    final align = alignStart ? TextAlign.start : TextAlign.center;
    final titled = widget.titleLink != null;
    final overline = widget.titleOverline;
    final override = widget.subtitleOverride;
    final subtitle = override == null ? widget.now.subtitle : null;
    final second = override != null || subtitle != null;
    // Under the title: a pixel of the gap where a line follows it, all of
    // the rating row's where none does.
    final double below = !titled
        ? 0
        : second
        ? 1
        : trailing != null
        ? WaxSpace.s8
        : 0;
    final linked = subtitle != null && widget.subtitleLink != null;
    final double beside = linked && trailing != null ? WaxSpace.s8 : 0;
    return Column(
      crossAxisAlignment: alignStart
          ? CrossAxisAlignment.start
          : CrossAxisAlignment.center,
      children: <Widget>[
        if (overline != null)
          Padding(
            padding: EdgeInsets.only(bottom: titled ? 0 : WaxSpace.s4),
            // An inline link here takes the block's alignment, so a long
            // show name wraps in line with the title under it.
            child: DefaultTextStyle.merge(textAlign: align, child: overline),
          ),
        NowPlayingLine(
          widget.now.title,
          link: widget.titleLink,
          textAlign: align,
          maxLines: 2,
          travels: oneLine,
          style: WaxType.titleEntity.copyWith(color: colors.textPrimary),
          room: EdgeInsets.only(
            top:
                _titleHeadroom + (titled && overline != null ? WaxSpace.s4 : 0),
            bottom: below,
          ),
        ),
        if (override != null)
          Padding(
            padding: EdgeInsets.only(top: WaxSpace.s4 - below),
            child: override,
          )
        else if (subtitle != null)
          NowPlayingLine(
            subtitle,
            link: widget.subtitleLink,
            textAlign: align,
            maxLines: 1,
            style: WaxType.body.copyWith(color: colors.textSecondary),
            room: EdgeInsets.only(top: WaxSpace.s4 - below, bottom: beside),
          ),
        // A control row's gap; its buttons shrink-wrap, so the column's
        // alignment places them. Radio's song verbs sit in the action row.
        if (trailing != null)
          Padding(
            padding: EdgeInsets.only(
              top: WaxSpace.s8 - (second ? beside : below),
            ),
            child: trailing,
          ),
      ],
    );
  }
}

/// The space over a child of a [_ControlStack]: as much of [most] as there is
/// room for. None is needed, since a bar and a button hold space of their own.
class _Gap extends ParentDataWidget<_StackSlot> {
  const _Gap(this.most, {required super.child});

  final double most;

  @override
  void applyParentData(RenderObject renderObject) {
    final slot = renderObject.parentData! as _StackSlot;
    if (slot.most == most) return;
    slot.most = most;
    renderObject.parent?.markNeedsLayout();
  }

  @override
  Type get debugTypicalAncestorWidgetClass => _ControlStack;
}

class _StackSlot extends ContainerBoxParentData<RenderBox> {
  double most = 0;
}

/// The controls beside the artwork, one under another and as wide as the
/// column. What [room] has over their own heights goes to the gaps between
/// them, so the gaps close before anything is out of sight.
///
/// The top [headroom] of the first is empty and lies in what is over the
/// stack rather than adding to it, with as much again below, so that the
/// rest stays centred. In a short room it is cut.
class _ControlStack extends MultiChildRenderObjectWidget {
  const _ControlStack({
    required this.room,
    required this.headroom,
    required super.children,
  });

  final double room;
  final double headroom;

  @override
  _RenderControlStack createRenderObject(BuildContext context) =>
      _RenderControlStack(room, headroom);

  @override
  void updateRenderObject(BuildContext context, _RenderControlStack box) => box
    ..room = room
    ..headroom = headroom;
}

class _RenderControlStack extends RenderBox
    with
        ContainerRenderObjectMixin<RenderBox, _StackSlot>,
        RenderBoxContainerDefaultsMixin<RenderBox, _StackSlot> {
  _RenderControlStack(this._room, this._headroom);

  double _room;
  set room(double value) {
    if (value == _room) return;
    _room = value;
    markNeedsLayout();
  }

  double _headroom;
  set headroom(double value) {
    if (value == _headroom) return;
    _headroom = value;
    markNeedsLayout();
  }

  @override
  void setupParentData(RenderBox child) {
    if (child.parentData is! _StackSlot) child.parentData = _StackSlot();
  }

  @override
  void performLayout() {
    final width = constraints.maxWidth;
    final parts = getChildrenAsList();
    var own = -_headroom;
    var gaps = 0.0;
    for (final part in parts) {
      part.layout(BoxConstraints.tightFor(width: width), parentUsesSize: true);
      own += part.size.height;
      gaps += (part.parentData! as _StackSlot).most;
    }
    final open = gaps == 0 ? 0.0 : clampDouble((_room - own) / gaps, 0, 1);
    final content = own + gaps * open;
    final spare = clampDouble(_room - content, 0, 2 * _headroom);
    size = constraints.constrain(Size(width, content + spare));

    var y = spare / 2 - _headroom;
    for (final part in parts) {
      final slot = part.parentData! as _StackSlot;
      y += slot.most * open;
      slot.offset = Offset(0, y);
      y += part.size.height;
    }
  }

  @override
  bool hitTestChildren(BoxHitTestResult result, {required Offset position}) =>
      defaultHitTestChildren(result, position: position);

  @override
  void paint(PaintingContext context, Offset offset) =>
      defaultPaint(context, offset);
}

enum _Portrait { hero, controls }

/// The portrait face: the controls at their own height, the hero centred
/// in what they leave, and the controls pulled up to at most [_gap] under
/// it, so a face with little under its art leaves no dead band between.
class _HeroAndControlsLayout extends MultiChildLayoutDelegate {
  _HeroAndControlsLayout({required this.headroom});

  /// How much of the top of the controls is empty, and lies in the gap
  /// over them rather than adding to it.
  final double headroom;

  static const double _gap = WaxSpace.s48;

  @override
  void performLayout(Size size) {
    // The headroom beside the size, or controls taller than that would have
    // it taken out of what they show.
    final controls = layoutChild(
      _Portrait.controls,
      BoxConstraints.loose(Size(size.width, size.height + headroom)),
    );
    final body = controls.height - headroom;
    final hero = layoutChild(
      _Portrait.hero,
      BoxConstraints.loose(Size(size.width, math.max(0, size.height - body))),
    );
    final slack = math.max(0.0, size.height - body - hero.height);
    positionChild(
      _Portrait.hero,
      Offset((size.width - hero.width) / 2, slack / 2),
    );
    positionChild(
      _Portrait.controls,
      Offset(
        (size.width - controls.width) / 2,
        (hero.height == 0
                ? slack
                : slack / 2 + hero.height + math.min(slack / 2, _gap)) -
            headroom,
      ),
    );
  }

  @override
  bool shouldRelayout(_HeroAndControlsLayout oldDelegate) =>
      oldDelegate.headroom != headroom;
}

/// A region of the player a tap must not dismiss.
///
/// A no-op tap rather than an [AbsorbPointer]: absorbing would take the
/// surface's vertical drag with it, and a pull started on the artwork or
/// the title is how the player has come down since before there was a
/// tap to compete with. Claiming only the tap leaves the drag arena
/// exactly as it was - this detector enters no drag recognizer, so the
/// surface's still wins one - while a tap that lands here is spent here.
///
/// It publishes nothing: the island is a hit-test fact, and a semantics
/// node for it would be a control with no name wrapped around the
/// controls that do have names.
class _ContentIsland extends StatelessWidget {
  const _ContentIsland({required this.child});

  final Widget child;

  @override
  Widget build(BuildContext context) => MouseRegion(
    // Undoes the surface's click cursor. The buttons inside set their
    // own and sit deeper still, so this only ever paints the gaps
    // between them.
    cursor: SystemMouseCursors.basic,
    child: GestureDetector(
      // The whole box, not only where something is drawn: the slack
      // between the transport and the action row is content the same way
      // the buttons are, and a thumb that lands a few pixels off a
      // control has not asked to leave.
      behavior: HitTestBehavior.opaque,
      onTap: () {},
      excludeFromSemantics: true,
      child: SizeChangedLayoutNotifier(child: child),
    ),
  );
}
