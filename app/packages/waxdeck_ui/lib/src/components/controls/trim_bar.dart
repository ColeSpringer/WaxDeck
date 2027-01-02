part of 'track_controls.dart';

/// Where a track starts and ends inside its file: the whole file drawn as
/// the seek bar draws one, with a handle on each end of the part that plays
/// and the parts cut off dimmed.
///
/// Each handle is a semantic slider that speaks its time and a Tab stop
/// whose arrow keys step it by [step]. A press takes the handle nearer to
/// it. The handles cannot cross. As on the other bars, time runs left to
/// right in every language.
class WaxTrimBar extends StatefulWidget {
  const WaxTrimBar({
    required this.length,
    required this.start,
    required this.end,
    required this.startLabel,
    required this.endLabel,
    required this.onStart,
    required this.onEnd,
    this.peaks,
    this.step = const Duration(seconds: 1),
    this.startSemanticsId,
    this.endSemanticsId,
    super.key,
  });

  /// The whole file's length.
  final Duration length;

  final Duration start;
  final Duration end;

  /// The handles' accessible names.
  final String startLabel;
  final String endLabel;

  /// Told where a handle is dragged or stepped to, as it moves. Null on
  /// both turns the bar off.
  final ValueChanged<Duration>? onStart;
  final ValueChanged<Duration>? onEnd;

  /// Normalised 0 to 1 peaks of the whole file. Absent draws a plain bar.
  final List<double>? peaks;

  final Duration step;
  final String? startSemanticsId;
  final String? endSemanticsId;

  @override
  State<WaxTrimBar> createState() => _WaxTrimBarState();
}

enum _TrimEnd { start, end }

/// A handle's target, centred on its end of the kept part. The drawn track
/// sits half of it inside each edge of the bar.
const double _trimTarget = WaxSpace.s48;
const double _trimInset = _trimTarget / 2;

/// What a drag rounds to, and the least it leaves between the handles.
const int _trimGrainMs = 100;

class _WaxTrimBarState extends State<WaxTrimBar> {
  final _focus = <_TrimEnd, FocusNode>{
    for (final end in _TrimEnd.values)
      end: FocusNode(debugLabel: 'wax-trim-${end.name}'),
  };
  _TrimEnd? _focused;

  /// The handle a gesture holds, where it has it, and how far from its
  /// middle it was taken: a press on a handle leaves it where it is.
  _TrimEnd? _held;
  double _heldAt = 0;
  double _grab = 0;

  /// Latched on abandon, as on the other bars.
  bool _dead = false;

  List<double>? _heights;
  List<double>? _heightsFrom;
  int _heightsBars = 0;

  @override
  void dispose() {
    for (final node in _focus.values) {
      node.dispose();
    }
    super.dispose();
  }

  bool get _enabled =>
      widget.onStart != null &&
      widget.onEnd != null &&
      widget.length > Duration.zero;

  @override
  void didUpdateWidget(WaxTrimBar old) {
    super.didUpdateWidget(old);
    // Before the build, for the reason [WaxSlider] gives.
    if (!_enabled) _held = null;
  }

  int get _lengthMs => widget.length.inMilliseconds;
  int get _startMs => widget.start.inMilliseconds.clamp(0, _lengthMs);
  int get _endMs => widget.end.inMilliseconds.clamp(_startMs, _lengthMs);

  int _msOf(_TrimEnd end) => end == _TrimEnd.start ? _startMs : _endMs;

  /// [ms] held inside the file and on [end]'s side of the other handle.
  int _bounded(_TrimEnd end, int ms) => switch (end) {
    _TrimEnd.start => ms.clamp(0, math.max(0, _endMs - _trimGrainMs)),
    _TrimEnd.end => ms.clamp(
      math.min(_lengthMs, _startMs + _trimGrainMs),
      _lengthMs,
    ),
  };

  void _move(_TrimEnd end, int ms) {
    final to = _bounded(end, ms);
    if (to == _msOf(end)) return;
    final tell = end == _TrimEnd.start ? widget.onStart : widget.onEnd;
    tell?.call(Duration(milliseconds: to));
  }

  double _fractionOf(_TrimEnd end) {
    if (_lengthMs <= 0) return end == _TrimEnd.start ? 0 : 1;
    return (_held == end ? _heldAt : _msOf(end) / _lengthMs).clamp(0.0, 1.0);
  }

  /// The handle a press at [at] takes: the nearer one, and of two in one
  /// place the one on its side.
  _TrimEnd _nearer(double at) {
    final start = _fractionOf(_TrimEnd.start);
    final end = _fractionOf(_TrimEnd.end);
    if (at < start) return _TrimEnd.start;
    if (at > end) return _TrimEnd.end;
    final tie = end - start == 0 && start == 0;
    return at - start < end - at || (at - start == end - at && !tie)
        ? _TrimEnd.start
        : _TrimEnd.end;
  }

  void _press(double at, double width) {
    _dead = false;
    final end = _nearer(at);
    final from = _fractionOf(end);
    setState(() {
      _held = end;
      _grab = (at - from).abs() * width <= _trimInset ? at - from : 0;
      _heldAt = at - _grab;
    });
    _focus[end]!.requestFocus();
  }

  void _glide(double at) {
    final end = _held;
    if (_dead || end == null) return;
    final ms = ((at - _grab) * _lengthMs).round();
    setState(() => _heldAt = _bounded(end, ms) / _lengthMs);
  }

  void _drag(double at) {
    _dead = false;
    _glide(at);
    _tell();
  }

  /// Tells where the held handle is, to the nearest grain or at the very
  /// edge of the file. Untouched, it has not moved.
  void _tell() {
    final end = _held;
    if (end == null) return;
    final ms = (_heldAt * _lengthMs).round();
    if ((ms - _msOf(end)).abs() < _trimGrainMs / 2) return;
    _move(
      end,
      ms >= _lengthMs ? _lengthMs : (ms / _trimGrainMs).round() * _trimGrainMs,
    );
  }

  void _commit() {
    _tell();
    setState(() => _held = null);
  }

  void _abandon() {
    _dead = true;
    if (_held == null) return;
    setState(() => _held = null);
  }

  List<double>? _resolvedHeights(double width) {
    final peaks = widget.peaks;
    if (peaks == null || peaks.isEmpty) return null;
    final bars = math.max(1, (width / _barPitch).floor());
    if (!identical(_heightsFrom, peaks) || _heightsBars != bars) {
      _heightsFrom = peaks;
      _heightsBars = bars;
      _heights = downsamplePeaks(peaks, bars);
    }
    return _heights;
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return LayoutBuilder(
      builder: (context, constraints) {
        final width = math.max(0.0, constraints.maxWidth - 2 * _trimInset);
        final live = _enabled ? colors.accent : colors.textDisabled;
        return SizedBox(
          width: double.infinity,
          height: WaxSpace.s64,
          child: Stack(
            clipBehavior: Clip.none,
            children: <Widget>[
              Positioned.fill(
                child: CustomPaint(
                  painter: _TrimPainter(
                    start: _fractionOf(_TrimEnd.start),
                    end: _fractionOf(_TrimEnd.end),
                    heights: _resolvedHeights(width),
                    cut: colors.hairline,
                    kept: live,
                    notch: _enabled ? colors.onAccent : colors.canvas,
                  ),
                ),
              ),
              for (final end in _TrimEnd.values)
                Positioned(
                  left: width * _fractionOf(end),
                  top: 0,
                  bottom: 0,
                  width: _trimTarget,
                  child: _handle(context, colors, end),
                ),
              // Over the handles, which are there for the keys and a
              // reader: one surface decides which of the two a press takes.
              Positioned.fill(
                child: ExcludeSemantics(
                  child: _TrackGestures(
                    enabled: _enabled,
                    width: constraints.maxWidth,
                    inset: _trimInset,
                    onPress: (at, _) => _press(at, width),
                    onGlide: _glide,
                    onDrag: _drag,
                    onCommit: _commit,
                    onAbandon: _abandon,
                    child: const SizedBox.expand(),
                  ),
                ),
              ),
            ],
          ),
        );
      },
    );
  }

  Widget _handle(BuildContext context, WaxColors colors, _TrimEnd end) {
    final l10n = context.waxL10n;
    final start = end == _TrimEnd.start;
    final enabled = _enabled;
    final focused = enabled && _focused == end;
    String spoken(int ms) => l10n.controlsSeekValue(
      l10n.spellDuration(Duration(milliseconds: ms)),
      l10n.spellDuration(widget.length),
    );
    final at = _msOf(end);
    final step = widget.step.inMilliseconds;
    void nudge(int direction) => _move(end, at + direction * step);
    return Semantics(
      identifier: start ? widget.startSemanticsId : widget.endSemanticsId,
      slider: true,
      enabled: enabled,
      label: start ? widget.startLabel : widget.endLabel,
      value: spoken(at),
      increasedValue: spoken(_bounded(end, at + step)),
      decreasedValue: spoken(_bounded(end, at - step)),
      // Offered while off too, for the reason [WaxSeekBar] gives.
      onIncrease: () => nudge(1),
      onDecrease: () => nudge(-1),
      focusable: enabled,
      focused: enabled ? focused : null,
      onFocus: enabled ? _focus[end]!.requestFocus : null,
      child: FocusableActionDetector(
        enabled: enabled,
        focusNode: _focus[end],
        onShowFocusHighlight: (on) => setState(() {
          if (on) {
            _focused = end;
          } else if (_focused == end) {
            _focused = null;
          }
        }),
        shortcuts: const <ShortcutActivator, Intent>{
          SingleActivator(LogicalKeyboardKey.arrowLeft): _SliderStepIntent(-1),
          SingleActivator(LogicalKeyboardKey.arrowDown): _SliderStepIntent(-1),
          SingleActivator(LogicalKeyboardKey.arrowRight): _SliderStepIntent(1),
          SingleActivator(LogicalKeyboardKey.arrowUp): _SliderStepIntent(1),
        },
        actions: <Type, Action<Intent>>{
          _SliderStepIntent: CallbackAction<_SliderStepIntent>(
            onInvoke: (intent) {
              nudge(intent.direction.toInt());
              return null;
            },
          ),
        },
        // The ring goes round the grip, which is drawn outside the kept
        // part, and not round the target.
        child: Align(
          alignment: start
              ? const Alignment(-_gripShift, 0)
              : const Alignment(_gripShift, 0),
          child: WaxFocusRing(
            focused: focused,
            borderRadius: WaxRadius.chip,
            surface: colors.canvas,
            child: const SizedBox(width: _gripWidth, height: double.infinity),
          ),
        ),
      ),
    );
  }
}

const double _gripWidth = WaxSpace.s12;

/// Where a grip's box sits across its target, as an [Alignment]: from the
/// middle outwards.
const double _gripShift = _gripWidth / (_trimTarget - _gripWidth);

class _TrimPainter extends CustomPainter {
  const _TrimPainter({
    required this.start,
    required this.end,
    required this.heights,
    required this.cut,
    required this.kept,
    required this.notch,
  });

  final double start;
  final double end;
  final List<double>? heights;
  final Color cut;
  final Color kept;
  final Color notch;

  @override
  void paint(Canvas canvas, Size size) {
    final width = math.max(0.0, size.width - 2 * _trimInset);
    final mid = size.height / 2;
    final from = _trimInset + width * start;
    final to = _trimInset + width * end;
    final cutPaint = Paint()..color = cut;
    final keptPaint = Paint()..color = kept;
    final heights = this.heights;
    if (heights != null && heights.isNotEmpty) {
      final pitch = width / heights.length;
      // Clear of the frame's two rails.
      final room = size.height - 4 * WaxSpace.s4;
      for (var i = 0; i < heights.length; i++) {
        final left = _trimInset + i * pitch;
        final centre = left + pitch / 2;
        final height = math.max(2.0, heights[i] * room);
        canvas.drawRRect(
          RRect.fromRectAndRadius(
            Rect.fromLTWH(
              left,
              mid - height / 2,
              math.max(1, pitch - 1),
              height,
            ),
            const Radius.circular(1),
          ),
          centre >= from && centre <= to ? keptPaint : cutPaint,
        );
      }
    } else {
      const radius = Radius.circular(2);
      canvas.drawRRect(
        RRect.fromLTRBR(
          _trimInset,
          mid - 2,
          _trimInset + width,
          mid + 2,
          radius,
        ),
        cutPaint,
      );
      canvas.drawRect(Rect.fromLTRB(from, mid - 2, to, mid + 2), keptPaint);
    }

    // The frame round what plays: two rails between the grips, so which
    // part is kept is told by shape as well as by colour.
    canvas.drawRect(Rect.fromLTRB(from, 0, to, 2), keptPaint);
    canvas.drawRect(
      Rect.fromLTRB(from, size.height - 2, to, size.height),
      keptPaint,
    );
    const corner = Radius.circular(WaxRadius.r6);
    final notchPaint = Paint()..color = notch;
    for (final (left, outer) in <(double, bool)>[
      (from - _gripWidth, true),
      (to, false),
    ]) {
      canvas.drawRRect(
        RRect.fromRectAndCorners(
          Rect.fromLTWH(left, 0, _gripWidth, size.height),
          topLeft: outer ? corner : Radius.zero,
          bottomLeft: outer ? corner : Radius.zero,
          topRight: outer ? Radius.zero : corner,
          bottomRight: outer ? Radius.zero : corner,
        ),
        keptPaint,
      );
      canvas.drawRRect(
        RRect.fromRectAndRadius(
          Rect.fromCenter(
            center: Offset(left + _gripWidth / 2, mid),
            width: 2,
            height: WaxSpace.s20,
          ),
          const Radius.circular(1),
        ),
        notchPaint,
      );
    }
  }

  @override
  bool shouldRepaint(_TrimPainter old) =>
      old.start != start ||
      old.end != end ||
      !identical(old.heights, heights) ||
      old.cut != cut ||
      old.kept != kept ||
      old.notch != notch;
}
