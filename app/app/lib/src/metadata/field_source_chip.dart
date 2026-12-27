import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';

/// The chip beside a field naming where its value came from. A longer
/// source takes a second line, so a phone keeps room to type.
class FieldSourceChip extends StatelessWidget {
  const FieldSourceChip(
    this.source, {
    required this.field,
    required this.dirty,
    super.key,
  });

  static const _maxWidth = 128.0;

  final String source;

  /// What the field is called. Only heard: it is drawn on the field.
  final String field;

  /// Whether the field holds an edit nobody has saved. Drawn as a colour,
  /// so a screen reader is told in words.
  final bool dirty;

  @override
  Widget build(BuildContext context) => Semantics(
    container: true,
    excludeSemantics: true,
    label: [
      field,
      source,
      if (dirty) context.l10n.metadataPendingChip,
    ].join(', '),
    child: ConstrainedBox(
      constraints: const BoxConstraints(maxWidth: _maxWidth),
      child: CodecChip(source, emphasis: dirty),
    ),
  );
}
