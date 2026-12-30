import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../shell/semantics_ids.dart';
import 'genre_edit.dart';
import 'metadata_form.dart';

/// The genres of several tracks as removable chips, those only some hold
/// with their count, the picker behind Add, and under them what a save would
/// do, a line for each change with its Undo.
class GenreChangeField extends StatelessWidget {
  const GenreChangeField({
    super.key,
    required this.edit,
    required this.onChanged,
    this.semanticsId,
  });

  final GenreEdit edit;

  /// Takes the staged change; null while a save is in flight.
  final ValueChanged<GenreChange>? onChanged;

  final String? semanticsId;

  String _words(AppLocalizations l10n, String name, int? onSome) =>
      onSome == null || onSome == edit.total
      ? name
      : l10n.metadataGenreOnSome(name, onSome, edit.total);

  Future<void> _pick(
    BuildContext context,
    ValueChanged<GenreChange> onChanged,
  ) async {
    final l10n = context.l10n;
    final ticked = await showMetadataGenrePicker(
      context,
      names: edit.names,
      selected: edit.onAll,
      held: {
        for (final (:name, :tracks) in edit.held)
          name: _words(l10n, name, tracks),
      },
    );
    if (ticked != null && context.mounted) onChanged(edit.picked(ticked));
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final onChanged = this.onChanged;
    return Semantics(
      container: true,
      explicitChildNodes: true,
      identifier: semanticsId,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: <Widget>[
          Wrap(
            spacing: WaxSpace.s8,
            runSpacing: WaxSpace.s8,
            children: <Widget>[
              for (final (:name, :onSome) in edit.chips)
                RemovableChip(
                  text: _words(l10n, name, onSome),
                  label: l10n.metadataRemoveGenre(_words(l10n, name, onSome)),
                  semanticsId: SemanticsIds.metadataGenreRemove(name),
                  onRemove: onChanged == null
                      ? null
                      : () => onChanged(edit.removing(name)),
                ),
              WaxPill(
                label: l10n.metadataAddGenre,
                semanticsId: SemanticsIds.metadataGenreAdd,
                onPressed: onChanged == null
                    ? null
                    : () => _pick(context, onChanged),
              ),
            ],
          ),
          for (final (:name, :adds, :tracks) in edit.lines)
            _line(
              context,
              adds
                  ? l10n.metadataGenreAdds(name, tracks)
                  : l10n.metadataGenreRemoves(name, tracks),
              SemanticsIds.metadataGenreUndo(name),
              onChanged == null ? null : () => onChanged(edit.undoing(name)),
            ),
        ],
      ),
    );
  }

  Widget _line(
    BuildContext context,
    String text,
    String undoId,
    VoidCallback? onUndo,
  ) => Row(
    children: <Widget>[
      Flexible(
        child: Text(
          text,
          style: WaxType.bodySmall.copyWith(
            color: WaxColors.of(context).textSecondary,
          ),
        ),
      ),
      const SizedBox(width: WaxSpace.s12),
      WaxButton(
        label: context.l10n.reviewUndo,
        spokenLabel: '${context.l10n.reviewUndo}: $text',
        kind: WaxButtonKind.inline,
        semanticsId: undoId,
        onPressed: onUndo,
      ),
    ],
  );
}
