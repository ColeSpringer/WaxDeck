import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';

/// A field of Mbit/s over a speed held in kbit/s, for the server's transfer
/// limits and an account's own.
class SpeedBox {
  final TextEditingController controller = TextEditingController();

  /// Whether a save was refused over what the field holds.
  final ValueNotifier<bool> refused = ValueNotifier<bool>(false);

  var _stored = 0;
  var _shown = '';

  /// Shows [kbps] as what is stored, 0 as an empty field.
  void show(AppLocalizations l10n, int kbps) {
    _stored = kbps;
    _shown = kbps == 0 ? '' : l10n.mbpsField(kbps);
    controller.text = _shown;
    refused.value = false;
  }

  /// What the field asks for in kbit/s, or null where its text is no
  /// number, which [refused] then says. A field nobody edited asks for what
  /// is stored.
  int? read(AppLocalizations l10n) {
    final kbps = controller.text == _shown
        ? _stored
        : l10n.readMbps(controller.text);
    refused.value = kbps == null;
    return kbps;
  }

  void dispose() {
    controller.dispose();
    refused.dispose();
  }
}

/// [SpeedBox] as a text field. [hint] is what an empty one means, and [info]
/// what the limit leaves out, behind a tip.
class SpeedField extends StatelessWidget {
  const SpeedField({
    super.key,
    required this.box,
    required this.label,
    required this.semanticsId,
    required this.hint,
    this.info,
  });

  final SpeedBox box;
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
