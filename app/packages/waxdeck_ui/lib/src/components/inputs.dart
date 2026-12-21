import 'dart:math' as math;

import 'package:flutter/rendering.dart';
import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import '../icons/wax_icon.dart';
import '../l10n/wax_l10n.dart';
import '../theme/theme_landing.dart';
import '../tokens/colors.dart';
import '../tokens/motion.dart';
import '../tokens/radii.dart';
import '../tokens/spacing.dart';
import '../tokens/typography.dart';
import 'controls.dart';

/// Holds a value to [max] code points, which is how a server's length
/// bound counts. It enforces as the framework's own length limit does on
/// this platform: where that waits for an input method to finish composing
/// before it cuts, so does this, and on Android and Windows, whose input
/// methods compose even Latin text, it cuts at once.
class _CodePointLimit extends TextInputFormatter {
  const _CodePointLimit(this.max);

  final int max;

  @override
  TextEditingValue formatEditUpdate(
    TextEditingValue oldValue,
    TextEditingValue newValue,
  ) {
    if (newValue.text.runes.length <= max) return newValue;
    final full = oldValue.text.runes.length == max;
    switch (LengthLimitingTextInputFormatter.getDefaultMaxLengthEnforcement()) {
      case MaxLengthEnforcement.none:
        return newValue;
      case MaxLengthEnforcement.enforced:
        if (full && oldValue.selection.isCollapsed) return oldValue;
        return _cut(newValue);
      case MaxLengthEnforcement.truncateAfterCompositionEnds:
        if (full && !oldValue.composing.isValid) return oldValue;
        if (newValue.composing.isValid) return newValue;
        return _cut(newValue);
    }
  }

  /// [value] cut to [max] code points, its selection and composing range
  /// clamped to what is left.
  TextEditingValue _cut(TextEditingValue value) {
    final cut = String.fromCharCodes(value.text.runes.take(max));
    final composing = value.composing;
    return TextEditingValue(
      text: cut,
      selection: value.selection.copyWith(
        baseOffset: math.min(value.selection.start, cut.length),
        extentOffset: math.min(value.selection.end, cut.length),
      ),
      composing: !composing.isCollapsed && cut.length > composing.start
          ? TextRange(
              start: composing.start,
              end: math.min(composing.end, cut.length),
            )
          : TextRange.empty,
    );
  }
}

/// Keeps the digits an edit inserts and drops the rest of what it inserts,
/// leaving the text around the edit as it was.
///
/// [FilteringTextInputFormatter.digitsOnly] refilters the whole string, so
/// a field that opens on "120.5" turns it into "12050" at the next
/// keystroke.
class _InsertedDigitsOnly extends TextInputFormatter {
  const _InsertedDigitsOnly();

  static final _notDigit = RegExp('[^0-9]');

  @override
  TextEditingValue formatEditUpdate(
    TextEditingValue oldValue,
    TextEditingValue newValue,
  ) {
    final after = newValue.text;
    final (head, end) = _editedSpan(oldValue, newValue);
    final inserted = after.substring(head, end);
    final digits = inserted.replaceAll(_notDigit, '');
    if (digits.length == inserted.length) return newValue;

    int moved(int offset) {
      if (offset <= head) return offset;
      if (offset >= end) return offset - (inserted.length - digits.length);
      return head +
          inserted.substring(0, offset - head).replaceAll(_notDigit, '').length;
    }

    final text = after.substring(0, head) + digits + after.substring(end);
    final selection = newValue.selection;
    final composing = newValue.composing;
    final composingStart = composing.isValid ? moved(composing.start) : -1;
    final composingEnd = composing.isValid ? moved(composing.end) : -1;
    return TextEditingValue(
      text: text,
      selection: selection.isValid
          ? TextSelection(
              baseOffset: moved(selection.baseOffset),
              extentOffset: moved(selection.extentOffset),
              affinity: selection.affinity,
              isDirectional: selection.isDirectional,
            )
          : selection,
      composing: composingStart < composingEnd
          ? TextRange(
              start: math.min(composingStart, text.length),
              end: math.min(composingEnd, text.length),
            )
          : TextRange.empty,
    );
  }

  /// The span of [after]'s text the edit wrote: what replaced the old
  /// selection when the text around it is unchanged, else what lies between
  /// the text the two versions share at each end, which cuts short a paste
  /// that ends as the replaced text did ("2.5" over a selected "120.5").
  static (int, int) _editedSpan(TextEditingValue old, TextEditingValue after) {
    final before = old.text;
    final text = after.text;
    final selection = old.selection;
    if (selection.isValid && selection.end <= before.length) {
      final end = text.length - (before.length - selection.end);
      if (end >= selection.start &&
          text.startsWith(before.substring(0, selection.start)) &&
          text.endsWith(before.substring(selection.end))) {
        return (selection.start, end);
      }
    }
    final shared = math.min(before.length, text.length);
    var head = 0;
    while (head < shared && before.codeUnitAt(head) == text.codeUnitAt(head)) {
      head++;
    }
    var tail = 0;
    while (tail < shared - head &&
        before.codeUnitAt(before.length - 1 - tail) ==
            text.codeUnitAt(text.length - 1 - tail)) {
      tail++;
    }
    return (head, text.length - tail);
  }
}

/// A single-line text input.
///
/// It carries its own leading glyph and clear control rather than leaving
/// them to the caller, so every field in the app clears the same way and
/// announces the same thing. The label is the accessible name; a hint is
/// a placeholder and never stands in for one.
class WaxTextField extends StatefulWidget {
  const WaxTextField({
    required this.label,
    this.controller,
    this.focusNode,
    this.hint,
    this.glyph,
    this.onChanged,
    this.onSubmitted,
    this.autofocus = false,
    this.textInputAction,
    this.keyboardType,
    this.obscureText = false,
    this.digitsOnly = false,
    this.maxCharacters,
    this.maxLines = 1,
    this.errorText,
    this.helperText,
    this.beside,
    this.semanticsId,
    this.clearSemanticsId,
    this.showLabel = true,
    this.validator,
    this.autofillHints,
    this.autocorrect = true,
    this.enabled = true,
    super.key,
  }) : assert(maxLines >= 1, 'a field has at least one line');

  /// The accessible name, and by default the visible one. Fields whose
  /// meaning is carried by their placement (a search box in a sidebar
  /// header) turn [showLabel] off and pass what a screen reader should
  /// hear instead.
  final String label;

  /// Draws [label] above the box.
  ///
  /// On by default. It was opt-in while the flip was pending, because
  /// turning it on for the whole app at once moves the height of forty
  /// fields and the goldens under them, and that is a look to decide
  /// rather than a side effect of fixing one screen. The decision went
  /// the way the component's own contract already pointed: a field that
  /// arrives carrying a value has nothing else saying what the value is,
  /// since [hint] is all this paints otherwise and Material takes a hint
  /// away at the first keystroke.
  ///
  /// Off is for a field whose surroundings name it - a search box under
  /// a magnifier, a confirmation box directly under the sentence asking
  /// for the word. Those still pass a [label], which is what a screen
  /// reader gets.
  final bool showLabel;

  final TextEditingController? controller;
  final FocusNode? focusNode;

  /// False takes no focus or typing and draws the field disabled, for a
  /// field whose value only applies while another control is on: its
  /// label, hint, glyph and text in the disabled tint and its box without
  /// a fill, so an empty one does not pass for a live one.
  final bool enabled;

  /// Placeholder text. Disappears on the first keystroke, so it never
  /// carries meaning the label does not also carry.
  final String? hint;

  final WaxGlyph? glyph;
  final ValueChanged<String>? onChanged;
  final ValueChanged<String>? onSubmitted;
  final bool autofocus;
  final TextInputAction? textInputAction;

  /// Which keyboard a touch device raises. Null takes the platform's
  /// default, which is right for prose; a field that only ever holds a
  /// number says so, or a phone asks for one with a full alphabet in
  /// the way.
  final TextInputType? keyboardType;

  /// Hides what is typed, for passwords and tokens. Also suppresses the
  /// clear button: a secret field's contents are not something to glance
  /// at and decide about, and the button would be a control whose only
  /// effect is invisible.
  final bool obscureText;

  /// Refuses everything but digits and raises the number pad, for a
  /// field that only ever holds a count or a year. The refusal happens
  /// as typed rather than as a validation message afterwards, so an edit
  /// never adds a value the field would have to complain about. Text the
  /// field already held, such as a stored "120.5", stays as it is.
  final bool digitsOnly;

  /// Holds the text to this many characters as it is typed, counted in
  /// code points as a server's length bound counts them, so a value past
  /// it is cut where it is typed rather than refused once sent. Null
  /// leaves the length open.
  final int? maxCharacters;

  /// How tall the field grows before it scrolls. Above one it takes the
  /// card radius and drops its clear button, which a paragraph should
  /// not have.
  final int maxLines;

  /// What went wrong with this value, drawn under the field in the error
  /// colour. Beneath rather than as a toast, because an error about a
  /// field belongs where the field is.
  final String? errorText;

  /// Registers the field with the enclosing [Form]: `validate()` runs
  /// this against the text and draws what it returns through the
  /// error line, as [errorText] would. Typing reports to the form, so
  /// its `onChanged` and an `autovalidateMode` work as they do on a
  /// form field. Null leaves the field out of the form. An explicit
  /// [errorText] wins while it is set.
  ///
  /// Present or absent for the field's whole life: one that comes and
  /// goes would remount the input, dropping its focus and the keyboard,
  /// so it is refused. A validator answers null to switch checking off.
  final String? Function(String? value)? validator;

  /// What a password manager or the platform's autofill may offer for
  /// the field, such as [AutofillHints.username]. Null, the default,
  /// keeps the field out of autofill: on the web a field in it leaves a
  /// copy of its value in a hidden form once it loses focus, so only a
  /// field that says what it holds joins. Empty joins with no hint.
  final Iterable<String>? autofillHints;

  /// Off for a field that holds an address or a code, where a
  /// suggestion would rewrite what was typed.
  final bool autocorrect;

  /// The line under the field: what the value means, what an empty one
  /// does, what unit it is in. Replaced by [errorText] while there is
  /// one, because two lines under one box is a field arguing with
  /// itself and the refusal is the more urgent half.
  ///
  /// Not a substitute for [label], and not a place for a sentence: this
  /// is the "leave it blank to keep every backup" that a labelled
  /// number field cannot say on its own.
  final String? helperText;

  /// A readout beside the box, centred on it rather than on the label
  /// and the helper line around it.
  final Widget? beside;

  final String? semanticsId;

  /// The clear control's own handle. It is a separate control from the
  /// field, so it gets a separate identifier.
  final String? clearSemanticsId;

  @override
  State<WaxTextField> createState() => _WaxTextFieldState();
}

class _WaxTextFieldState extends State<WaxTextField> {
  TextEditingController? _owned;
  FocusNode? _ownedFocus;
  bool _focused = false;

  /// The form registration, set while a validator is present.
  FormFieldState<String>? _form;

  /// Whether the field was built with a validator, which it keeps.
  late final bool _validated = widget.validator != null;

  TextEditingController get _controller =>
      widget.controller ?? (_owned ??= TextEditingController());
  FocusNode get _focus =>
      widget.focusNode ?? (_ownedFocus ??= FocusNode(debugLabel: 'wax-field'));

  @override
  void initState() {
    super.initState();
    _focus.addListener(_onFocusChanged);
  }

  @override
  void didUpdateWidget(WaxTextField old) {
    super.didUpdateWidget(old);
    if (old.focusNode != widget.focusNode) {
      old.focusNode?.removeListener(_onFocusChanged);
      _ownedFocus?.removeListener(_onFocusChanged);
      _focus.addListener(_onFocusChanged);
    }
  }

  void _onFocusChanged() {
    if (!mounted) return;
    setState(() => _focused = _focus.hasFocus);
  }

  @override
  void dispose() {
    widget.focusNode?.removeListener(_onFocusChanged);
    _ownedFocus?.removeListener(_onFocusChanged);
    _ownedFocus?.dispose();
    _owned?.dispose();
    super.dispose();
  }

  void _changed(String value) {
    _form?.didChange(value);
    widget.onChanged?.call(value);
  }

  void _clear() {
    _controller.clear();
    _changed('');
    _focus.requestFocus();
  }

  @override
  Widget build(BuildContext context) {
    final validator = widget.validator;
    // Checked here rather than as the widget updates: a throw while the
    // element updates leaves the tree half swapped.
    assert(
      (validator != null) == _validated,
      'a validator must not come and go: answer null to switch validation '
      'off',
    );
    if (validator == null) {
      _form = null;
      return _body(context, widget.errorText);
    }
    return FormField<String>(
      validator: (_) => validator(_controller.text),
      builder: (state) {
        _form = state;
        // A group of its own, so the form field's validation result stays
        // on this node and off the clear button beside the input.
        return Semantics(
          container: true,
          child: _body(context, widget.errorText ?? state.errorText),
        );
      },
    );
  }

  Widget _body(BuildContext context, String? error) {
    final colors = WaxColors.of(context);
    final motion = WaxMotion.of(context);

    final multiline = widget.maxLines > 1;
    final radius = multiline ? WaxRadius.card : WaxRadius.pill;
    final enabled = widget.enabled;
    Color dimmed(Color live) => enabled ? live : colors.textDisabled;
    final field = WaxFocusRing(
      focused: _focused,
      borderRadius: radius,
      surface: colors.canvas,
      child: WaxThemeLanding(
        duration: motion.quick,
        builder: (context, duration) => AnimatedContainer(
          duration: duration,
          curve: WaxMotion.emphasized,
          constraints: const BoxConstraints(minHeight: WaxSpace.touchTarget),
          padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s12),
          decoration: BoxDecoration(
            color: enabled ? colors.surface2 : Colors.transparent,
            borderRadius: radius,
            border: Border.all(
              color: error != null
                  ? colors.error
                  : (_focused ? colors.accent : colors.hairline),
            ),
          ),
          child: Row(
            crossAxisAlignment: multiline
                ? CrossAxisAlignment.start
                : CrossAxisAlignment.center,
            children: <Widget>[
              if (widget.glyph != null) ...<Widget>[
                WaxIcon(
                  widget.glyph!,
                  size: 18,
                  color: dimmed(colors.textTertiary),
                ),
                const SizedBox(width: WaxSpace.s8),
              ],
              Expanded(
                // Annotating rather than containing, and around the field
                // alone: the identifier and the name land on the input's
                // own node, so there is one node per control - the role,
                // the name, and the e2e handle on the thing that is
                // actually the text box, with the clear button beside it
                // keeping a node of its own.
                child: Semantics(
                  identifier: widget.semanticsId,
                  label: widget.label,
                  // A refusal is one state however it was reached: a
                  // validator's message or an explicit error.
                  validationResult: error != null
                      ? SemanticsValidationResult.invalid
                      : SemanticsValidationResult.none,
                  // The lines under the box belong to the box: drawn as
                  // siblings they are separate nodes a screen reader
                  // reaches after the field, if at all, so "0 keeps all"
                  // and "That is not a URL" would be spoken by nothing
                  // the caret is in. Material puts both inside the
                  // field's own subtree, which is what the raw
                  // `InputDecoration` this component replaced was doing.
                  hint: error ?? widget.helperText,
                  child: TextField(
                    controller: _controller,
                    focusNode: _focus,
                    enabled: widget.enabled,
                    autofocus: widget.autofocus,
                    textInputAction: widget.textInputAction,
                    keyboardType: widget.digitsOnly
                        ? TextInputType.number
                        : widget.keyboardType,
                    inputFormatters: <TextInputFormatter>[
                      if (widget.digitsOnly) const _InsertedDigitsOnly(),
                      if (widget.maxCharacters case final max?)
                        _CodePointLimit(max),
                    ],
                    autofillHints: widget.autofillHints,
                    autocorrect: widget.autocorrect,
                    obscureText: widget.obscureText,
                    maxLines: widget.maxLines,
                    onChanged: _form == null ? widget.onChanged : _changed,
                    onSubmitted: widget.onSubmitted,
                    style: WaxType.body.copyWith(
                      color: dimmed(colors.textPrimary),
                    ),
                    cursorColor: colors.accent,
                    // This component draws the field's own surface, border,
                    // and focus ring, so Material's are cleared rather than
                    // left to show through: the theme sets an outline and a
                    // fill for the bare TextField, and both would render as
                    // a second box inside this one.
                    decoration: InputDecoration(
                      isDense: true,
                      filled: false,
                      border: InputBorder.none,
                      enabledBorder: InputBorder.none,
                      focusedBorder: InputBorder.none,
                      disabledBorder: InputBorder.none,
                      errorBorder: InputBorder.none,
                      focusedErrorBorder: InputBorder.none,
                      contentPadding: const EdgeInsets.symmetric(
                        vertical: WaxSpace.s12,
                      ),
                      hintText: widget.hint,
                      hintStyle: WaxType.body.copyWith(
                        color: dimmed(colors.textTertiary),
                      ),
                    ),
                  ),
                ),
              ),
              // Built off the controller so it appears with the first
              // character and leaves with the last, without the field
              // rebuilding its ancestors on every keystroke.
              if (!widget.obscureText && !multiline && widget.enabled)
                ValueListenableBuilder<TextEditingValue>(
                  valueListenable: _controller,
                  builder: (context, value, _) => value.text.isEmpty
                      ? const SizedBox.shrink()
                      // Its own node, so a group around the field never
                      // folds the button into itself and the input under it.
                      : Semantics(
                          container: true,
                          child: WaxIconButton(
                            glyph: WaxIcons.close,
                            label: context.waxL10n.inputsClear(widget.label),
                            size: 16,
                            semanticsId: widget.clearSemanticsId,
                            onPressed: _clear,
                          ),
                        ),
                ),
            ],
          ),
        ),
      ),
    );
    final helper = widget.helperText;
    final Widget box = switch (widget.beside) {
      final beside? => Row(
        children: <Widget>[
          Expanded(child: field),
          const SizedBox(width: WaxSpace.s8),
          beside,
        ],
      ),
      null => field,
    };
    if (error == null && helper == null && !widget.showLabel) return box;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      mainAxisSize: MainAxisSize.min,
      children: <Widget>[
        if (widget.showLabel)
          Padding(
            padding: const EdgeInsetsDirectional.only(
              bottom: WaxSpace.s4,
              start: WaxSpace.s12,
            ),
            // Excluded rather than drawn as a `Semantics` label: the
            // field already carries this exact string as its accessible
            // name, and a second node saying it again is heard twice.
            child: ExcludeSemantics(
              child: Text(
                widget.label,
                style: WaxType.label.copyWith(
                  color: dimmed(colors.textSecondary),
                ),
              ),
            ),
          ),
        box,
        if (error != null || helper != null)
          Padding(
            padding: const EdgeInsetsDirectional.only(
              top: WaxSpace.s4,
              start: WaxSpace.s12,
            ),
            // Excluded for the same reason the label above is: the
            // field carries this string as its hint, and a second node
            // repeating it is one more stop reading the same words. Plain
            // text, not WaxProse: a selectable area costs every frame on
            // the web, and one line of help is not worth it.
            child: _NoIntrinsicWidth(
              child: ExcludeSemantics(
                child: Text(
                  error ?? helper!,
                  style: WaxType.bodySmall.copyWith(
                    color: error != null ? colors.error : colors.textTertiary,
                  ),
                ),
              ),
            ),
          ),
      ],
    );
  }
}

/// Lays its child out as usual but asks for no width of its own, so a
/// helper or error line wraps within the field and never widens an
/// intrinsic-width host such as a dialog, as a raw field's did not.
class _NoIntrinsicWidth extends SingleChildRenderObjectWidget {
  const _NoIntrinsicWidth({required super.child});

  @override
  RenderObject createRenderObject(BuildContext context) =>
      _RenderNoIntrinsicWidth();
}

class _RenderNoIntrinsicWidth extends RenderProxyBox {
  @override
  double computeMinIntrinsicWidth(double height) => 0;

  @override
  double computeMaxIntrinsicWidth(double height) => 0;
}

/// The search input: a real field the caller drives.
///
/// It had a second shape once, a field-shaped launcher that opened the
/// search screen instead of accepting text, because the sidebar header
/// could not own a query. That is what the header is now, so the launcher
/// went with the bug it caused: clicking a field and having the typing
/// start somewhere else.
class SearchField extends StatelessWidget {
  const SearchField({
    this.controller,
    this.focusNode,
    this.hint,
    this.label,
    this.onChanged,
    this.onSubmitted,
    this.autofocus = false,
    this.semanticsId,
    this.clearSemanticsId,
    super.key,
  });

  final TextEditingController? controller;
  final FocusNode? focusNode;

  /// Placeholder text inside the empty field. Null takes the design
  /// system's own.
  final String? hint;

  /// The field's accessible name. Null takes the design system's own.
  final String? label;
  final ValueChanged<String>? onChanged;
  final ValueChanged<String>? onSubmitted;

  final bool autofocus;
  final String? semanticsId;
  final String? clearSemanticsId;

  @override
  Widget build(BuildContext context) {
    return WaxTextField(
      label: label ?? context.waxL10n.inputsSearchLabel,
      hint: hint ?? context.waxL10n.inputsSearchHint,
      // The one field in the app that keeps its label to itself: a
      // magnifier and a placeholder already say what this is, and every
      // search box in the app is this widget - a header, a sidebar, a
      // filter row - none of which has a spare line above it.
      showLabel: false,
      glyph: WaxIcons.search,
      controller: controller,
      focusNode: focusNode,
      autofocus: autofocus,
      textInputAction: TextInputAction.search,
      onChanged: onChanged,
      onSubmitted: onSubmitted,
      semanticsId: semanticsId,
      clearSemanticsId: clearSemanticsId,
    );
  }
}

/// One option in a [WaxSegmented].
@immutable
class WaxSegment {
  const WaxSegment({required this.name, required this.label, this.semanticsId});

  /// The value the control reports when this segment is chosen. Stable
  /// across label changes and translations.
  final String name;

  final String label;
  final String? semanticsId;
}

/// A joined, equal-width control for switching between two or three
/// readings of the same thing.
///
/// Not a filter row and not a set of chips: the segments partition one
/// state, so they share a frame, divide the width evenly, and always
/// have exactly one of them chosen. [FilterChipRow] is what a choice
/// becomes when it outgrows this - a scrolling row of independent pills
/// that can also be none of the above.
class WaxSegmented extends StatelessWidget {
  const WaxSegmented({
    required this.segments,
    required this.selected,
    required this.onSelect,
    this.label,
    this.semanticsId,
    super.key,
  });

  final List<WaxSegment> segments;

  /// The chosen segment's [WaxSegment.name].
  final String selected;

  /// Null disables the control: drawn and announced disabled, and no
  /// segment takes a press.
  final ValueChanged<String>? onSelect;

  /// What the control as a whole is for, spoken before the segment
  /// names. A segmented control reads as a row of nouns otherwise, and
  /// "Chapter" on its own says nothing about what it switches.
  final String? label;

  final String? semanticsId;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    return Semantics(
      identifier: semanticsId,
      container: true,
      label: label,
      // The frame names the group; the segments inside it are the
      // controls. Without this the labels fold into one node and
      // neither segment can be reached on its own.
      explicitChildNodes: true,
      child: DecoratedBox(
        decoration: BoxDecoration(
          color: colors.surface2,
          borderRadius: WaxRadius.pill,
          border: Border.all(color: colors.hairline),
        ),
        // Equal widths are the component's promise, so they are made
        // here rather than hoped for: the intrinsic pass sizes the row
        // so every flexed segment gets the widest label's width. A
        // min-width floor alone let any label past the floor render
        // wider than its siblings, which is the lopsided pair the add
        // dialogs shipped with.
        child: IntrinsicWidth(
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: <Widget>[
              for (final segment in segments)
                Expanded(
                  child: _Segment(
                    segment: segment,
                    selected: segment.name == selected,
                    onTap: onSelect == null
                        ? null
                        : () => onSelect!(segment.name),
                  ),
                ),
            ],
          ),
        ),
      ),
    );
  }
}

class _Segment extends StatelessWidget {
  const _Segment({
    required this.segment,
    required this.selected,
    required this.onTap,
  });

  final WaxSegment segment;
  final bool selected;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final motion = WaxMotion.of(context);
    final enabled = onTap != null;
    return WaxTappable(
      label: segment.label,
      selected: selected,
      onPressed: onTap,
      semanticsId: segment.semanticsId,
      borderRadius: WaxRadius.pill,
      child: GestureDetector(
        behavior: HitTestBehavior.opaque,
        onTap: onTap,
        child: WaxThemeLanding(
          duration: motion.quick,
          builder: (context, duration) => AnimatedContainer(
            duration: duration,
            curve: WaxMotion.emphasized,
            constraints: const BoxConstraints(
              minHeight: WaxSpace.pointerTarget,
              minWidth: WaxSpace.s64,
            ),
            padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s16),
            alignment: Alignment.center,
            decoration: BoxDecoration(
              color: selected ? colors.accentContainer : Colors.transparent,
              borderRadius: WaxRadius.pill,
            ),
            child: Text(
              segment.label,
              style: WaxType.label.copyWith(
                color: !enabled
                    ? colors.textDisabled
                    : selected
                    ? colors.onAccentContainer
                    : colors.textSecondary,
              ),
            ),
          ),
        ),
      ),
    );
  }
}

/// One chip in a [FilterChipRow].
@immutable
class WaxFilterChip {
  const WaxFilterChip({
    required this.name,
    required this.label,
    this.glyph,
    this.semanticsId,
  });

  /// The value the row reports when this chip is chosen. Stable across
  /// label changes and translations.
  final String name;

  final String label;
  final WaxGlyph? glyph;
  final String? semanticsId;
}

/// A single-select row of filter chips: the segmented control for
/// choices that outgrow a segmented control.
///
/// It scrolls horizontally rather than wrapping, because a filter row
/// that reflows to two lines pushes the content it filters off the fold
/// on exactly the narrow screens that can least afford it.
class FilterChipRow extends StatelessWidget {
  const FilterChipRow({
    required this.chips,
    required this.selected,
    required this.onSelect,
    this.padding,
    this.semanticsId,
    super.key,
  });

  final List<WaxFilterChip> chips;

  /// The chosen chip's [WaxFilterChip.name].
  final String selected;

  final ValueChanged<String> onSelect;
  final EdgeInsets? padding;
  final String? semanticsId;

  @override
  Widget build(BuildContext context) {
    return Semantics(
      identifier: semanticsId,
      container: true,
      // Every chip is tappable, so without a boundary they merge into one
      // row-sized node that answers to whichever tap merged last: a press
      // on the row selects a chip nobody aimed at, and no chip is
      // individually reachable. No label here, unlike the state panes:
      // the chips carry all the text this row has.
      explicitChildNodes: true,
      child: SingleChildScrollView(
        scrollDirection: Axis.horizontal,
        padding: padding,
        child: Row(
          children: <Widget>[
            for (final chip in chips) ...<Widget>[
              _Chip(
                chip: chip,
                selected: chip.name == selected,
                onTap: () => onSelect(chip.name),
              ),
              const SizedBox(width: WaxSpace.s8),
            ],
          ],
        ),
      ),
    );
  }
}

class _Chip extends StatefulWidget {
  const _Chip({
    required this.chip,
    required this.selected,
    required this.onTap,
  });

  final WaxFilterChip chip;
  final bool selected;
  final VoidCallback onTap;

  @override
  State<_Chip> createState() => _ChipState();
}

class _ChipState extends State<_Chip> {
  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final motion = WaxMotion.of(context);
    final foreground = widget.selected
        ? colors.onAccentContainer
        : colors.textSecondary;

    return WaxTappable(
      label: widget.chip.label,
      onPressed: widget.onTap,
      semanticsId: widget.chip.semanticsId,
      selected: widget.selected,
      borderRadius: WaxRadius.pill,
      child: GestureDetector(
        behavior: HitTestBehavior.opaque,
        onTap: widget.onTap,
        child: WaxThemeLanding(
          duration: motion.quick,
          builder: (context, duration) => AnimatedContainer(
            duration: duration,
            curve: WaxMotion.emphasized,
            constraints: const BoxConstraints(
              minHeight: WaxSpace.pointerTarget,
            ),
            padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s16),
            decoration: BoxDecoration(
              color: widget.selected
                  ? colors.accentContainer
                  : Colors.transparent,
              borderRadius: WaxRadius.pill,
              border: Border.all(
                color: widget.selected ? colors.accent : colors.hairline,
              ),
            ),
            child: Row(
              mainAxisSize: MainAxisSize.min,
              children: <Widget>[
                if (widget.chip.glyph != null) ...<Widget>[
                  WaxIcon(
                    widget.chip.glyph!,
                    size: 14,
                    color: foreground,
                    active: widget.selected,
                  ),
                  const SizedBox(width: WaxSpace.s4),
                ],
                Text(
                  widget.chip.label,
                  style: WaxType.label.copyWith(color: foreground),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}
