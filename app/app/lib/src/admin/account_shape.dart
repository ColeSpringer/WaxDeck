import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../shell/async_box_face.dart';
import '../shell/semantics_ids.dart';
import 'admin_providers.dart';
import 'number_box.dart';

/// The three things an account usually is.
enum AccountPreset {
  /// The server's defaults.
  member,

  /// What a household means by an account for a child: nothing explicit,
  /// nothing downloaded, deleted or uploaded.
  child,

  /// Every right and every library.
  administrator;

  String labelOf(AppLocalizations l10n) => switch (this) {
    member => l10n.adminAccountMember,
    child => l10n.adminAccountChild,
    administrator => l10n.adminAccountAdministrator,
  };

  String? helpOf(AppLocalizations l10n) => switch (this) {
    member => null,
    child => l10n.adminAccountChildHelp,
    administrator => l10n.adminAccountAdministratorHelp,
  };
}

/// What files that carry an advisory say it with. Music has no canonical
/// explicit flag, so a child's account hides by tag.
const _advisory = TagRule(key: 'ITUNESADVISORY', value: '1');

/// What an account may do, as a form fills it in: for somebody approved,
/// an invite, a new account or one that is there.
class AccountShape {
  AccountShape();

  /// What [user] may do now.
  AccountShape.of(UserAccount user)
    : this._read(
        user.roles,
        user.libraryAccess,
        user.permissions,
        uploads: user.uploadEnabled,
        quotaBytes: user.uploadQuotaBytes,
      );

  /// What an account [invite] makes may do.
  AccountShape.ofInvite(Invite invite)
    : this._read(
        invite.roles,
        invite.libraryAccess,
        invite.permissions,
        uploads: invite.uploadEnabled,
        quotaBytes: invite.uploadQuotaBytes,
      );

  AccountShape._read(
    List<String> roles,
    LibraryAccess? access,
    Permissions? permissions, {
    required this.uploads,
    required int? quotaBytes,
  }) : admin = roles.contains('admin'),
       everyLibrary = access == null || access.mode == 'all',
       quotaBytes = quotaBytes ?? 0 {
    libraries.addAll(access?.libraryPids ?? const []);
    _take(permissions ?? const Permissions());
  }

  bool admin = false;

  /// Whether it sees every library, later ones included, rather than
  /// [libraries].
  bool everyLibrary = true;
  final Set<String> libraries = <String>{};

  bool uploads = false;

  /// What may wait in its upload staging, 0 for no limit.
  int quotaBytes = 0;

  bool download = true;
  bool delete = false;
  bool explicitContent = true;
  bool sharedOutputs = true;
  bool managePodcasts = true;

  /// The account's own limits, 0 for the server's.
  int maxTranscodeKbps = 0;
  int maxServeKbps = 0;
  List<TagRule> tagAllow = <TagRule>[];
  List<TagRule> tagDeny = <TagRule>[];

  void _take(Permissions permissions) {
    download = permissions.download;
    delete = permissions.delete;
    explicitContent = permissions.explicitContent;
    sharedOutputs = permissions.sharedOutputs;
    managePodcasts = permissions.managePodcasts;
    maxTranscodeKbps = permissions.maxTranscodeKbps ?? 0;
    maxServeKbps = permissions.maxServeKbps ?? 0;
    tagAllow = List.of(permissions.tagAllow);
    tagDeny = List.of(permissions.tagDeny);
  }

  bool get _hidesAdvisory => tagDeny.any(
    (rule) => rule.key == _advisory.key && rule.value == _advisory.value,
  );

  /// Whether every right is the server's default.
  bool get _plain =>
      download &&
      !delete &&
      explicitContent &&
      sharedOutputs &&
      managePodcasts &&
      maxTranscodeKbps == 0 &&
      maxServeKbps == 0 &&
      tagAllow.isEmpty &&
      tagDeny.isEmpty;

  /// The preset whose every setting stands, null for none. Which libraries
  /// it sees is no part of one: nobody else can guess that, so a member
  /// with two libraries is still a member. Nor is adding music a member's,
  /// asked beside them.
  AccountPreset? get preset {
    if (admin) return AccountPreset.administrator;
    if (_plain) return AccountPreset.member;
    final restricted =
        !uploads &&
        !download &&
        !delete &&
        !explicitContent &&
        !sharedOutputs &&
        !managePodcasts &&
        _hidesAdvisory;
    return restricted ? AccountPreset.child : null;
  }

  /// Sets what [preset] is and leaves the rest: the libraries always, a
  /// member's adding music, and a child's limits and other rules.
  void apply(AccountPreset preset) {
    admin = preset == AccountPreset.administrator;
    switch (preset) {
      case AccountPreset.administrator:
        break;
      case AccountPreset.member:
        _take(const Permissions());
      case AccountPreset.child:
        uploads = false;
        download = false;
        delete = false;
        explicitContent = false;
        sharedOutputs = false;
        managePodcasts = false;
        if (!_hidesAdvisory) tagDeny.add(_advisory);
    }
  }

  // The whole of it, for an account that is there.

  List<String> get roles => [if (admin) 'admin' else 'user'];

  LibraryAccess get libraryAccess => everyLibrary
      ? const LibraryAccess(mode: 'all')
      : LibraryAccess(mode: 'granted', libraryPids: libraries.toList());

  Permissions get permissions => Permissions(
    download: download,
    delete: delete,
    explicitContent: explicitContent,
    sharedOutputs: sharedOutputs,
    managePodcasts: managePodcasts,
    maxTranscodeKbps: maxTranscodeKbps == 0 ? null : maxTranscodeKbps,
    maxServeKbps: maxServeKbps == 0 ? null : maxServeKbps,
    tagAllow: tagAllow,
    tagDeny: tagDeny,
  );

  // The same for one still to be made: null for what the server gives it
  // anyway, and for what an administrator has whatever is asked.

  List<String>? get rolesAsked => admin ? roles : null;

  LibraryAccess? get accessAsked =>
      admin || everyLibrary ? null : libraryAccess;

  Permissions? get permissionsAsked => admin || _plain ? null : permissions;

  bool? get uploadsAsked => !admin && uploads ? true : null;

  int? get quotaAsked =>
      !admin && uploads && quotaBytes > 0 ? quotaBytes : null;
}

/// The form of an [AccountShape], which it writes into as it is used. Ask
/// its [AccountShapeFieldsState.check] before sending.
class AccountShapeFields extends ConsumerStatefulWidget {
  const AccountShapeFields({
    required this.shape,
    this.editing = false,
    super.key,
  });

  final AccountShape shape;

  /// Whether the account is there already: everything starts open, and one
  /// that has no library is left as it is.
  final bool editing;

  @override
  ConsumerState<AccountShapeFields> createState() => AccountShapeFieldsState();
}

class AccountShapeFieldsState extends ConsumerState<AccountShapeFields> {
  final NumberBox _quota = NumberBox.megabytes();
  final NumberBox _maxServe = NumberBox.speed();
  final TextEditingController _maxKbps = TextEditingController();
  final GlobalKey _librariesField = GlobalKey();
  final GlobalKey _quotaField = GlobalKey();
  final GlobalKey _maxServeField = GlobalKey();
  var _shown = false;

  /// While the fields are being filled in, which is nobody typing.
  var _showing = false;

  late bool _moreOpen = widget.editing;

  /// Whether nothing was chosen of the libraries as the form was sent.
  var _noLibrary = false;

  /// Counts the times [check] had to open what More holds.
  var _opened = 0;

  AccountShape get _shape => widget.shape;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    // Here for the language the numbers are written in, and once: what was
    // typed since stands.
    if (_shown) return;
    _shown = true;
    _showNumbers();
    _quota.controller.addListener(_numbersTyped);
    _maxServe.controller.addListener(_numbersTyped);
    _maxKbps.addListener(_numbersTyped);
  }

  @override
  void dispose() {
    _quota.dispose();
    _maxServe.dispose();
    _maxKbps.dispose();
    super.dispose();
  }

  void _showNumbers() {
    _showing = true;
    _quota.show(context.l10n, _shape.quotaBytes);
    _maxServe.show(context.l10n, _shape.maxServeKbps);
    final kbps = _shape.maxTranscodeKbps;
    _maxKbps.text = kbps == 0 ? '' : '$kbps';
    _showing = false;
  }

  void _numbersTyped() {
    if (_showing) return;
    final l10n = context.l10n;
    // One that is no number leaves what was read last, for [check] to say.
    setState(
      () => _shape
        ..quotaBytes = _quota.value(l10n) ?? _shape.quotaBytes
        ..maxServeKbps = _maxServe.value(l10n) ?? _shape.maxServeKbps
        ..maxTranscodeKbps = int.tryParse(_maxKbps.text.trim()) ?? 0,
    );
  }

  void _apply(AccountPreset preset) {
    setState(() => _shape.apply(preset));
    if (preset != AccountPreset.administrator) _showNumbers();
  }

  /// Whether the shape can be sent. A field on show that holds no number
  /// says so and is brought into view, and so do the libraries of somebody
  /// new who was given none: they would sign in to nothing.
  bool check() {
    if (_shape.admin) return true;
    final l10n = context.l10n;
    final serve = _maxServe.read(l10n) != null;
    final quota = !_shape.uploads || _quota.read(l10n) != null;
    final libraries =
        widget.editing || _shape.everyLibrary || _shape.libraries.isNotEmpty;
    if (!libraries) setState(() => _noLibrary = true);
    if (serve && quota && libraries) return true;
    if (!serve && !_moreOpen) {
      setState(() {
        _moreOpen = true;
        _opened++;
      });
    }
    // After the frame that says it.
    final bad = !libraries
        ? _librariesField
        : quota
        ? _maxServeField
        : _quotaField;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (bad.currentContext case final field?) {
        unawaited(Scrollable.ensureVisible(field, alignment: 0.5));
      }
    });
    return false;
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: <Widget>[
        SectionHeader(title: l10n.adminAccountTitle),
        WaxRadioGroup<AccountPreset?>(
          value: _shape.preset,
          onChanged: (preset) => _apply(preset!),
          options: <WaxRadioOption<AccountPreset?>>[
            for (final preset in AccountPreset.values)
              WaxRadioOption<AccountPreset?>(
                value: preset,
                label: preset.labelOf(l10n),
                help: preset.helpOf(l10n),
                semanticsId: SemanticsIds.accountPreset(preset.name),
              ),
          ],
        ),
        if (!_shape.admin) ...<Widget>[
          const SizedBox(height: WaxSpace.s8),
          _switch(
            l10n.adminAccountEveryLibrary,
            _shape.everyLibrary,
            SemanticsIds.userAccessAll,
            (value) => _shape.everyLibrary = value,
          ),
          if (!_shape.everyLibrary) ..._libraries(l10n),
          if (_noLibrary && !_shape.everyLibrary && _shape.libraries.isEmpty)
            Padding(
              key: _librariesField,
              padding: const EdgeInsets.fromLTRB(
                WaxSpace.s4,
                0,
                WaxSpace.s4,
                WaxSpace.s12,
              ),
              child: Text(
                l10n.adminAccountLibrariesInvalid,
                style: WaxType.bodySmall.copyWith(
                  color: WaxColors.of(context).error,
                ),
              ),
            ),
          _switch(
            l10n.adminAccountUploads,
            _shape.uploads,
            SemanticsIds.userUploadEnabled,
            (value) => _shape.uploads = value,
          ),
          if (_shape.uploads)
            Padding(
              padding: const EdgeInsets.only(bottom: WaxSpace.s12),
              child: ConstrainedBox(
                key: _quotaField,
                constraints: _fieldWidth,
                child: NumberField(
                  box: _quota,
                  label: l10n.adminUserQuotaLabel,
                  hint: l10n.adminUserQuotaHint,
                  semanticsId: SemanticsIds.userQuota,
                ),
              ),
            ),
          WaxDisclosure(
            key: ValueKey<int>(_opened),
            title: l10n.adminAccountMore,
            semanticsId: SemanticsIds.accountMore,
            initiallyExpanded: _moreOpen,
            onExpansionChanged: (open) => _moreOpen = open,
            children: _more(l10n),
          ),
        ],
      ],
    );
  }

  static const BoxConstraints _fieldWidth = BoxConstraints(maxWidth: 420);

  Widget _switch(
    String title,
    bool value,
    String semanticsId,
    ValueChanged<bool> onChanged, {
    String? label,
    String? info,
  }) => WaxSettingRow(
    title: title,
    info: info,
    control: WaxSwitch(
      label: label ?? title,
      value: value,
      semanticsId: semanticsId,
      onChanged: (value) => setState(() => onChanged(value)),
    ),
  );

  List<Widget> _libraries(AppLocalizations l10n) {
    final libraries = ref.watch(librariesProvider);
    return switch (libraries) {
      AsyncValue(hasError: true) => <Widget>[
        AsyncFailureCard.from(
          libraries,
          title: l10n.adminLibrariesLoadError,
          onRetry: () => ref.invalidate(librariesProvider),
        ),
      ],
      AsyncValue(:final value?) => <Widget>[
        for (final library in value)
          _switch(
            library.name,
            _shape.libraries.contains(library.pid),
            SemanticsIds.userLibrary(library.pid),
            (on) => on
                ? _shape.libraries.add(library.pid)
                : _shape.libraries.remove(library.pid),
            label: l10n.adminUserLibraryAccessLabel(library.name),
          ),
      ],
      _ => const <Widget>[SkeletonShapes(shape: SkeletonShape.list, count: 1)],
    };
  }

  List<Widget> _more(AppLocalizations l10n) => <Widget>[
    _switch(
      l10n.adminUserPermDownloadTitle,
      _shape.download,
      SemanticsIds.permDownload,
      (value) => _shape.download = value,
    ),
    _switch(
      l10n.adminUserPermDeleteTitle,
      _shape.delete,
      SemanticsIds.permDelete,
      (value) => _shape.delete = value,
    ),
    _switch(
      l10n.adminUserPermExplicitTitle,
      _shape.explicitContent,
      SemanticsIds.permExplicit,
      (value) => _shape.explicitContent = value,
      // A scope the title hides: the flag is the feeds'; music carries
      // none, so the deny rules below are its control.
      info: l10n.adminUserPermExplicitHelp,
    ),
    _switch(
      l10n.adminUserPermSharedOutputsTitle,
      _shape.sharedOutputs,
      SemanticsIds.permSharedOutputs,
      (value) => _shape.sharedOutputs = value,
    ),
    _switch(
      l10n.adminUserPermManagePodcastsTitle,
      _shape.managePodcasts,
      SemanticsIds.permManagePodcasts,
      (value) => _shape.managePodcasts = value,
    ),
    ConstrainedBox(
      constraints: _fieldWidth,
      child: WaxTextField(
        label: l10n.adminUserMaxKbpsLabel,
        hint: l10n.adminUserMaxKbpsHint,
        digitsOnly: true,
        controller: _maxKbps,
        semanticsId: SemanticsIds.permMaxKbps,
      ),
    ),
    const SizedBox(height: WaxSpace.s12),
    ConstrainedBox(
      key: _maxServeField,
      constraints: _fieldWidth,
      child: NumberField(
        box: _maxServe,
        label: l10n.adminUserMaxServeLabel,
        hint: l10n.adminUserMaxServeHint,
        info: l10n.adminUserMaxServeHelp,
        semanticsId: SemanticsIds.permMaxServe,
      ),
    ),
    const SizedBox(height: WaxSpace.s24),
    _TagRuleEditor(
      label: l10n.adminUserTagAllowLabel,
      help: l10n.adminUserTagAllowHelp,
      keyPrefix: 'tag-allow',
      rules: _shape.tagAllow,
      onChanged: () => setState(() {}),
    ),
    const SizedBox(height: WaxSpace.s16),
    _TagRuleEditor(
      label: l10n.adminUserTagDenyLabel,
      keyPrefix: 'tag-deny',
      rules: _shape.tagDeny,
      onChanged: () => setState(() {}),
    ),
  ];
}

/// One tag rule list, as chips with an add row.
///
/// The kids-mode mechanism: a rule names a tag key, optionally with a
/// value, and content carrying it is admitted or hidden. There is no
/// first-class explicit flag anywhere in music metadata, so what files
/// actually carry (ITUNESADVISORY and friends) rides the custom-tag
/// surface and these rules are what act on it.
class _TagRuleEditor extends StatefulWidget {
  const _TagRuleEditor({
    required this.label,
    this.help,
    required this.keyPrefix,
    required this.rules,
    required this.onChanged,
  });

  final String label;
  final String? help;
  final String keyPrefix;

  /// Mutated in place; [onChanged] tells the owner to rebuild.
  final List<TagRule> rules;
  final VoidCallback onChanged;

  @override
  State<_TagRuleEditor> createState() => _TagRuleEditorState();
}

class _TagRuleEditorState extends State<_TagRuleEditor> {
  final TextEditingController _key = TextEditingController();
  final TextEditingController _value = TextEditingController();

  @override
  void dispose() {
    _key.dispose();
    _value.dispose();
    super.dispose();
  }

  void _add() {
    final key = _key.text.trim();
    if (key.isEmpty) return;
    final value = _value.text.trim();
    widget.rules.add(TagRule(key: key, value: value.isEmpty ? null : value));
    _key.clear();
    _value.clear();
    widget.onChanged();
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final colors = WaxColors.of(context);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: widget.label),
        if (widget.help case final help?)
          Text(
            help,
            style: WaxType.bodySmall.copyWith(color: colors.textSecondary),
          ),
        const SizedBox(height: WaxSpace.s8),
        if (widget.rules.isNotEmpty)
          Wrap(
            spacing: WaxSpace.s8,
            runSpacing: WaxSpace.s8,
            children: <Widget>[
              for (final (index, rule) in widget.rules.indexed)
                WaxPill(
                  label: rule.value == null
                      ? rule.key
                      : '${rule.key}=${rule.value}',
                  selected: true,
                  semanticsId: SemanticsIds.tagRule(widget.keyPrefix, index),
                  onPressed: () {
                    widget.rules.removeAt(index);
                    widget.onChanged();
                  },
                ),
            ],
          ),
        const SizedBox(height: WaxSpace.s8),
        ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 520),
          child: Row(
            // Bottom-aligned so the add control lines up with the two
            // boxes rather than with the labels now over them.
            crossAxisAlignment: CrossAxisAlignment.end,
            children: <Widget>[
              Expanded(
                child: WaxTextField(
                  label: l10n.adminUserTagKeyLabel,
                  controller: _key,
                  semanticsId: SemanticsIds.tagRuleKey(widget.keyPrefix),
                ),
              ),
              const SizedBox(width: WaxSpace.s8),
              Expanded(
                child: WaxTextField(
                  label: l10n.adminUserTagValueLabel,
                  controller: _value,
                  semanticsId: SemanticsIds.tagRuleValue(widget.keyPrefix),
                ),
              ),
              const SizedBox(width: WaxSpace.s8),
              WaxIconButton(
                glyph: WaxIcons.add,
                label: l10n.adminUserTagAddRule,
                semanticsId: SemanticsIds.tagRuleAdd(widget.keyPrefix),
                onPressed: _add,
              ),
            ],
          ),
        ),
      ],
    );
  }
}
