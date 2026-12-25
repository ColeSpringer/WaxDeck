import 'dart:math' as math;

import 'package:flutter/widgets.dart';

/// A QR code of modules the caller made: the symbol's [side] in modules and
/// which of its cells are [dark], row by row.
///
/// Dark on white in both themes, with the four white modules around it a
/// camera needs to find it. Every module is the same whole number of
/// device pixels, so no seam shows between two dark ones, and the code is
/// drawn as large as that allows within [size].
class WaxQrCode extends StatelessWidget {
  const WaxQrCode({
    required this.side,
    required this.dark,
    required this.label,
    this.size = 200,
    this.semanticsId,
    super.key,
  }) : assert(dark.length == side * side, 'a cell for every module');

  final int side;
  final List<bool> dark;

  /// What a screen reader calls the picture.
  final String label;

  /// The most it is wide and high, quiet zone included.
  final double size;

  final String? semanticsId;

  /// White modules on each side of the symbol.
  static const int quietZone = 4;

  @override
  Widget build(BuildContext context) {
    final ratio = MediaQuery.devicePixelRatioOf(context);
    return Semantics(
      identifier: semanticsId,
      container: true,
      image: true,
      label: label,
      child: CustomPaint(
        size: Size.square(_extent(size, side, ratio)),
        painter: _QrPainter(side: side, dark: dark, ratio: ratio),
      ),
    );
  }
}

/// How large a code of [side] modules is drawn in [room], at [ratio]
/// device pixels to one.
double _extent(double room, int side, double ratio) {
  final across = side + 2 * WaxQrCode.quietZone;
  return math.max(1, (room * ratio) ~/ across) * across / ratio;
}

class _QrPainter extends CustomPainter {
  const _QrPainter({
    required this.side,
    required this.dark,
    required this.ratio,
  });

  final int side;
  final List<bool> dark;
  final double ratio;

  @override
  void paint(Canvas canvas, Size size) {
    // Measured again: the room it was given can be less than it asked for.
    final extent = _extent(size.shortestSide, side, ratio);
    final module = extent / (side + 2 * WaxQrCode.quietZone);
    double centred(double room) =>
        ((room - extent) / 2 * ratio).floorToDouble() / ratio;
    final ground = Rect.fromLTWH(
      centred(size.width),
      centred(size.height),
      extent,
      extent,
    );
    // Hard edges, so two modules meet without a line between them.
    canvas.drawRect(
      ground,
      Paint()
        ..color = const Color(0xFFFFFFFF)
        ..isAntiAlias = false,
    );
    final symbol = ground.topLeft.translate(
      WaxQrCode.quietZone * module,
      WaxQrCode.quietZone * module,
    );
    final cells = Path();
    for (var row = 0; row < side; row++) {
      for (var column = 0; column < side; column++) {
        if (!dark[row * side + column]) continue;
        final from = column;
        while (column + 1 < side && dark[row * side + column + 1]) {
          column++;
        }
        cells.addRect(
          Rect.fromLTWH(
            symbol.dx + from * module,
            symbol.dy + row * module,
            (column + 1 - from) * module,
            module,
          ),
        );
      }
    }
    canvas.drawPath(
      cells,
      Paint()
        ..color = const Color(0xFF000000)
        ..isAntiAlias = false,
    );
  }

  @override
  bool shouldRepaint(_QrPainter old) =>
      side != old.side || dark != old.dark || ratio != old.ratio;
}
