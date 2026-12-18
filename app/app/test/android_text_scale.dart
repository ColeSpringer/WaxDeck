import 'package:flutter/widgets.dart';

/// The steps of Android's font size slider past the default.
const androidTextSteps = <double>[1.3, 1.5, 1.8, 2.0];

/// Android 14's font scaling: each slider step maps a size in sp to dp
/// along a table, interpolated between its rows, so small type grows more
/// than large. The tables are AOSP's `FontScaleConverterFactory`.
class AndroidTextScaler extends TextScaler {
  const AndroidTextScaler(this.step);

  final double step;

  static const _sp = <double>[8, 10, 12, 14, 18, 20, 24, 30, 100];
  static final _dp = <double, List<double>>{
    1.3: <double>[10.4, 13, 15.6, 18.8, 21.6, 23.6, 26.4, 30, 100],
    1.5: <double>[12, 15, 18, 22, 24, 26, 28, 30, 100],
    1.8: <double>[14.4, 18, 21.6, 24.4, 27.6, 30.8, 32.8, 34.8, 100],
    2.0: <double>[16, 20, 24, 26, 30, 34, 36, 38, 100],
  };

  @override
  double scale(double fontSize) {
    final dp = _dp[step]!;
    if (fontSize <= _sp.first) return fontSize * dp.first / _sp.first;
    for (var i = 1; i < _sp.length; i++) {
      if (fontSize <= _sp[i]) {
        final at = (fontSize - _sp[i - 1]) / (_sp[i] - _sp[i - 1]);
        return dp[i - 1] + at * (dp[i] - dp[i - 1]);
      }
    }
    return fontSize * dp.last / _sp.last;
  }

  @override
  double get textScaleFactor => step;

  @override
  bool operator ==(Object other) =>
      other is AndroidTextScaler && other.step == step;

  @override
  int get hashCode => step.hashCode;

  @override
  String toString() => 'Android x$step';
}
