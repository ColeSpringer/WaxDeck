import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../shell/sheet_note.dart';

/// The frame of a sheet about somebody: a form that scrolls, over what was
/// refused and the button that sends it, which stay in sight.
class PeopleSheet extends StatelessWidget {
  const PeopleSheet({
    required this.title,
    required this.children,
    required this.action,
    this.refusal,
    this.wayOut,
    this.fills = false,
    super.key,
  });

  final String title;
  final List<Widget> children;

  /// The button the sheet is for.
  final Widget action;

  /// Why the last try was refused, null for nothing to say.
  final String? refusal;

  /// A way on from [refusal].
  final Widget? wayOut;

  /// Whether the sheet takes the window's height whatever the form holds,
  /// so that a form that changes as it is filled in keeps its top still.
  final bool fills;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    const sides = EdgeInsets.symmetric(horizontal: WaxSpace.s16);
    return Padding(
      // Over the keyboard, the button too.
      padding: EdgeInsets.only(bottom: MediaQuery.viewInsetsOf(context).bottom),
      child: SafeArea(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: <Widget>[
            Flexible(
              fit: fills ? FlexFit.tight : FlexFit.loose,
              child: SingleChildScrollView(
                padding: sides.copyWith(top: WaxSpace.s8, bottom: WaxSpace.s12),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: <Widget>[
                    Text(
                      title,
                      style: WaxType.titleScreen.copyWith(
                        color: colors.textPrimary,
                      ),
                    ),
                    const SizedBox(height: WaxSpace.s16),
                    ...children,
                  ],
                ),
              ),
            ),
            const WaxHairline(),
            Padding(
              padding: const EdgeInsets.all(WaxSpace.s16),
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: <Widget>[
                  if (refusal case final refusal?) ...<Widget>[
                    SheetNote(refusal),
                    ?wayOut,
                    const SizedBox(height: WaxSpace.s12),
                  ],
                  action,
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// One row of the People screen: a card its own controls keep their nodes
/// in.
class PeopleCard extends StatelessWidget {
  const PeopleCard({
    required this.semanticsId,
    required this.children,
    this.trailing,
    super.key,
  });

  final String semanticsId;
  final List<Widget> children;

  /// A menu beside the words.
  final Widget? trailing;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final words = Padding(
      padding: const EdgeInsets.symmetric(vertical: WaxSpace.s12),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: children,
      ),
    );
    return Padding(
      padding: const EdgeInsets.only(bottom: WaxSpace.s8),
      child: Semantics(
        identifier: semanticsId,
        container: true,
        explicitChildNodes: true,
        child: Container(
          padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s12),
          decoration: BoxDecoration(
            color: colors.surface1,
            borderRadius: WaxRadius.card,
            border: Border.all(color: colors.hairline),
          ),
          child: Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              Expanded(child: words),
              if (trailing case final trailing?)
                Padding(
                  padding: const EdgeInsets.only(top: WaxSpace.s4),
                  child: trailing,
                ),
            ],
          ),
        ),
      ),
    );
  }
}
