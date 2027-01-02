/// The trim bar: a file with both ends cut, one still whole, one with no
/// waveform, and one that is off while a save runs.
library;

import 'package:alchemist/alchemist.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'support/material_host.dart';

/// A spoken lead-in, the song, and applause that fades.
final _peaks = List<double>.generate(240, (i) {
  final grain = 0.55 + 0.45 * ((i * 7919) % 23) / 23;
  if (i < 30) return 0.22 * grain;
  if (i > 205) return 0.5 * grain * (240 - i) / 35;
  return grain;
});

void main() {
  goldenTest(
    'the trim bar says which part of the file plays',
    fileName: 'trim_bar',
    builder: () => GoldenTestGroup(
      columns: 2,
      children: <Widget>[
        for (final variant in WaxThemeVariant.values)
          for (final (name, start, end, peaks, on) in [
            ('both ends cut', 30, 205, _peaks, true),
            ('whole', 0, 240, _peaks, true),
            ('no waveform', 30, 205, null, true),
            ('off', 30, 205, _peaks, false),
          ])
            GoldenTestScenario(
              name: '$name ${variant.name}',
              child: materialHost(
                buildWaxTheme(variant: variant),
                ColoredBox(
                  color: variant.colors.canvas,
                  child: Padding(
                    padding: const EdgeInsets.all(WaxSpace.s12),
                    child: SizedBox(
                      width: 400,
                      height: WaxSpace.s64,
                      child: WaxTrimBar(
                        length: const Duration(seconds: 240),
                        start: Duration(seconds: start),
                        end: Duration(seconds: end),
                        startLabel: 'Start',
                        endLabel: 'End',
                        peaks: peaks,
                        onStart: on ? (_) {} : null,
                        onEnd: on ? (_) {} : null,
                      ),
                    ),
                  ),
                ),
              ),
            ),
      ],
    ),
  );
}
