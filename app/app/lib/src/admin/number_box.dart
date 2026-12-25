import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';

/// A text field over a stored whole number that it shows in a larger unit,
/// 0 as an empty field: a transfer limit held in kbit/s and shown in
/// Mbit/s, an upload limit held in bytes and shown in MB.
class NumberBox {
  /// Kbit/s, shown in Mbit/s.
  NumberBox.speed() : this._(1);

  /// Bytes, shown in MB.
  NumberBox.megabytes() : this._(1024 * 1024 / 1000);

  NumberBox._(this._unit);

  /// How many of what is stored one thousandth of what is shown is.
  final double _unit;

  final TextEditingController controller = TextEditingController();

  /// Whether a save was refused over what the field holds.
  final ValueNotifier<bool> refused = ValueNotifier<bool>(false);

  var _stored = 0;
  var _shown = '';

  /// Shows [value] as what is stored, 0 as an empty field.
  void show(AppLocalizations l10n, int value) {
    _stored = value;
    _shown = value == 0 ? '' : l10n.mbpsField((value / _unit).round());
    controller.text = _shown;
    refused.value = false;
  }

  /// What the field asks for in the stored unit, or null where its text is
  /// no number. A field nobody edited asks for what is stored, shown whole
  /// or not.
  int? value(AppLocalizations l10n) => controller.text == _shown
      ? _stored
      : switch (l10n.readMbps(controller.text)) {
          final read? => (read * _unit).round(),
          null => null,
        };

  /// [value] for a save, which [refused] says went nowhere where it is
  /// null.
  int? read(AppLocalizations l10n) {
    final asked = value(l10n);
    refused.value = asked == null;
    return asked;
  }

  void dispose() {
    controller.dispose();
    refused.dispose();
  }
}

/// [NumberBox] as a text field. [hint] is what an empty one means, and [info]
/// what the limit leaves out, behind a tip.
class NumberField extends StatelessWidget {
  const NumberField({
    super.key,
    required this.box,
    required this.label,
    required this.semanticsId,
    required this.hint,
    this.info,
  });

  final NumberBox box;
  final String label;
  final String semanticsId;
  final String hint;
  final String? info;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return ValueListenableBuilder<bool>(
      valueListenable: box.refused,
      builder: (context, refused, _) => WaxTextField(
        label: label,
        hint: hint,
        beside: switch (info) {
          final info? => WaxInfoTip(message: info),
          null => null,
        },
        errorText: refused
            ? l10n.adminNumberInvalid(l10n.mbpsField(2500))
            : null,
        keyboardType: const TextInputType.numberWithOptions(decimal: true),
        controller: box.controller,
        semanticsId: semanticsId,
        onChanged: (_) => box.refused.value = false,
      ),
    );
  }
}
