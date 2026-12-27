import 'package:waxdeck_ui/waxdeck_ui.dart';

/// The chip beside a field naming where its value came from. A longer
/// source takes a second line, so a phone keeps room to type.
class FieldSourceChip extends StatelessWidget {
  const FieldSourceChip(this.source, {required this.dirty, super.key});

  static const _maxWidth = 128.0;

  final String source;

  /// Whether the field holds an edit nobody has saved.
  final bool dirty;

  @override
  Widget build(BuildContext context) => ConstrainedBox(
    constraints: const BoxConstraints(maxWidth: _maxWidth),
    child: CodecChip(source, emphasis: dirty),
  );
}
