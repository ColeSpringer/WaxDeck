import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../metadata/metadata_form.dart' show splitMetadataGenres;
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/in_flight.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'admin_console.dart';
import 'admin_providers.dart';

/// The canonical genre vocabulary: the tree every scanned genre folds
/// onto, and the aliases that reach it.
///
/// Two panes where there is room: the tree on the left, one genre's
/// detail on the right. The edits are local until they are saved, so
/// moving a genre and renaming it is one write rather than two catalog
/// re-sweeps - the contract replaces the whole vocabulary in one call
/// and rewinds the normalization sweeper afterwards, and every
/// intermediate save would rewind it again.
class GenreTreeScreen extends ConsumerStatefulWidget {
  const GenreTreeScreen({super.key});

  @override
  ConsumerState<GenreTreeScreen> createState() => _GenreTreeScreenState();
}

/// The tree's two writes, for the button that started one to draw.
enum _GenreWork { save, revert, preview, normalize }

class _GenreTreeScreenState extends ConsumerState<GenreTreeScreen>
    with InFlight<GenreTreeScreen, _GenreWork> {
  /// The working copy. Null until the stored tree lands.
  List<GenreNode>? _draft;

  /// The name of the genre the detail pane is editing.
  String? _selected;

  /// Bumped only when a *different* genre is picked, never when the one
  /// on screen is renamed. The detail pane is keyed by it, so renaming
  /// keeps the same State and the caret stays where the typing is -
  /// which is what lets the name commit on every keystroke instead of
  /// waiting for a key nobody presses.
  int _selectionEpoch = 0;

  void _select(String? name) {
    setState(() {
      _selected = name;
      _selectionEpoch++;
    });
  }

  bool _dirty = false;

  void _adopt(GenreTree tree) {
    _draft = List<GenreNode>.of(tree.genres);
    _dirty = false;
  }

  List<GenreNode> get _genres => _draft ?? const <GenreNode>[];

  GenreNode? get _current {
    for (final node in _genres) {
      if (node.name == _selected) return node;
    }
    return null;
  }

  /// Top-level genres, each followed by what groups under it. The
  /// contract already answers in this order; the draft may not be, once
  /// a genre has been re-parented locally.
  List<GenreNode> get _ordered {
    final parents = _genres.where((g) => g.parent == null).toList()
      ..sort((a, b) => a.name.toLowerCase().compareTo(b.name.toLowerCase()));
    final out = <GenreNode>[];
    for (final parent in parents) {
      out.add(parent);
      final children = _genres.where((g) => g.parent == parent.name).toList()
        ..sort((a, b) => a.name.toLowerCase().compareTo(b.name.toLowerCase()));
      out.addAll(children);
    }
    // A genre whose parent is not in the tree would otherwise vanish from
    // the editor while still being sent back on save.
    final placed = out.map((g) => g.name).toSet();
    out.addAll(_genres.where((g) => !placed.contains(g.name)));
    return out;
  }

  void _mutate(void Function() change) {
    setState(() {
      change();
      _dirty = true;
    });
  }

  void _add() {
    final l10n = context.l10n;
    var name = l10n.adminGenreNewName;
    var n = 2;
    while (_genres.any((g) => g.name.toLowerCase() == name.toLowerCase())) {
      name = l10n.adminGenreNewNameNumbered(n);
      n++;
    }
    _mutate(() {
      _draft = <GenreNode>[..._genres, GenreNode(name: name)];
      _selected = name;
      _selectionEpoch++;
    });
  }

  /// Whether [candidate] is already some other genre's name. The tree
  /// is keyed by name - a parent reference is a name, and so is the
  /// alias resolution - so two nodes sharing one would merge their
  /// children on the next edit and post a vocabulary the server cannot
  /// resolve one way.
  bool _nameTaken(String candidate, GenreNode except) {
    final needle = candidate.toLowerCase();
    for (final node in _genres) {
      if (node.name == except.name) continue;
      if (node.name.toLowerCase() == needle) return true;
    }
    return false;
  }

  void _replace(GenreNode was, GenreNode now) {
    if (now.name != was.name && _nameTaken(now.name, was)) return;
    _mutate(() {
      _draft = <GenreNode>[
        for (final node in _genres)
          if (node.name == was.name)
            now
          // A rename carries its children with it: a parent reference is
          // by name, so leaving them pointing at the old spelling would
          // orphan them silently.
          else if (node.parent == was.name)
            node.copyWith(parent: now.name)
          else
            node,
      ];
      if (_selected == was.name) _selected = now.name;
    });
  }

  void _remove(GenreNode node) {
    _mutate(() {
      _draft = <GenreNode>[
        for (final other in _genres)
          if (other.name != node.name)
            // What grouped under a removed parent comes up a level
            // rather than disappearing with it.
            other.parent == node.name
                ? other.copyWith(clearParent: true)
                : other,
      ];
      if (_selected == node.name) _selected = null;
    });
  }

  Future<void> _save() {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    return runAs(_GenreWork.save, () async {
      try {
        await ref.read(genreTreeProvider.notifier).save(_genres);
        // Said with the screen left meanwhile too, through the messenger
        // read before the await.
        if (mounted) setState(() => _dirty = false);
        asked.messenger.answer(
          l10n.adminGenreSaved,
          channel: ShellChannel.genres,
          subject: 'tree',
        );
      } on WaxDeckApiException catch (error) {
        // The vocabulary somebody just edited: the server names the node
        // or the alias it refused, which is what makes a 200-genre tree
        // searchable.
        asked.failed(
          explainRefusal(l10n, error),
          about: NotificationKind.administration,
          location: asked.location,
          channel: ShellChannel.genres,
          subject: 'tree',
          name: l10n.adminGenreTreeTitle,
        );
      }
    });
  }

  /// Clearing the override is an empty vocabulary, which is the
  /// contract's own revert: there is no separate endpoint, and sending
  /// the shipped list back would store a custom tree identical to the
  /// default and stop tracking it.
  Future<void> _revert() async {
    final l10n = context.l10n;
    final confirmed = await showTypedConfirm(
      context,
      title: l10n.adminGenreRevertTitle,
      message: l10n.adminGenreRevertBody,
      confirmWord: l10n.adminGenreRevertWord,
      confirmLabel: l10n.adminGenreRevertAction,
      fieldSemanticsId: SemanticsIds.confirmField,
      confirmSemanticsId: SemanticsIds.confirmAccept,
      cancelSemanticsId: SemanticsIds.confirmCancel,
    );
    if (!confirmed || !mounted) return;
    final asked = AskedFrom.of(context);
    await runAs(_GenreWork.revert, () async {
      try {
        await ref.read(genreTreeProvider.notifier).save(const <GenreNode>[]);
        if (mounted) {
          setState(() {
            _draft = null;
            _selected = null;
            _dirty = false;
          });
        }
        // The draft a save was refused is gone.
        asked.settled(ShellChannel.genres, 'tree');
        asked.messenger.answer(
          l10n.adminGenreReverted,
          channel: ShellChannel.genres,
          subject: 'revert',
        );
      } on WaxDeckApiException catch (error) {
        asked.failed(
          explainError(l10n, error),
          about: NotificationKind.administration,
          location: asked.location,
          channel: ShellChannel.genres,
          subject: 'revert',
          name: l10n.bellNameOf(
            l10n.adminGenreTreeTitle,
            l10n.adminGenreRevertToDefault,
          ),
        );
      }
    });
  }

  Future<void> _normalize({required bool dryRun}) {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context);
    // Hoisted: the offer outlives this screen.
    final router = GoRouter.of(context);
    // Each press queues a whole-catalog pass, so a second one waits.
    final work = dryRun ? 'preview' : 'apply';
    final subject = 'normalize:$work';
    return runAs(dryRun ? _GenreWork.preview : _GenreWork.normalize, () async {
      try {
        await ref.read(repositoryProvider).normalizeGenres(dryRun: dryRun);
        asked.messenger.answer(
          dryRun ? l10n.adminGenreDryRunStarted : l10n.adminGenreNormalizing,
          actionLabel: l10n.adminOpenTasks,
          actionSemanticsId: SemanticsIds.adminAction('genre-tasks'),
          onAction: () => router.go(WaxRoute.tasks),
          channel: ShellChannel.genres,
          subject: subject,
        );
      } on WaxDeckApiException catch (error) {
        asked.failed(
          explainError(l10n, error),
          about: NotificationKind.administration,
          location: asked.location,
          channel: ShellChannel.genres,
          subject: subject,
          name: dryRun
              ? l10n.adminGenrePreviewNormalize
              : l10n.adminGenreNormalize,
        );
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    final sizeClass = WaxSizeClass.of(context);
    final l10n = context.l10n;
    final tree = ref.watch(genreTreeProvider);
    // Adopting inside build rather than through a listener: the draft is
    // this screen's own state, and the stored tree only arrives once
    // unless a save replaces it, which sets the draft itself.
    if (_draft == null && tree.hasValue) _adopt(tree.requireValue);

    return WaxScaffold(
      title: l10n.adminGenreTreeTitle,
      largeTitle: false,
      semanticsId: SemanticsIds.adminGenres,
      onBack: adminBack(context),
      backSemanticsId: SemanticsIds.navBack,
      actions: <Widget>[
        WaxButton(
          label: l10n.commonSave,
          kind: WaxButtonKind.text,
          semanticsId: SemanticsIds.genreSave,
          busy: busyBy(_GenreWork.save),
          onPressed: _dirty && !busy ? _save : null,
        ),
      ],
      body: switch (tree) {
        AsyncValue(hasError: true) => Padding(
          padding: sizeClass.gutter,
          child: AsyncFailureCard.from(
            tree,
            title: l10n.adminGenreTreeLoadError,
            onRetry: () => ref.invalidate(genreTreeProvider),
          ),
        ),
        AsyncData(:final value) => Padding(
          padding: sizeClass.gutter.add(
            const EdgeInsets.only(bottom: WaxSpace.s32),
          ),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              _Header(
                source: value.source,
                busy: busy,
                previewing: busyBy(_GenreWork.preview),
                normalizing: busyBy(_GenreWork.normalize),
                reverting: busyBy(_GenreWork.revert),
                onRevert: value.isDefault ? null : _revert,
                onNormalize: (dryRun) => _normalize(dryRun: dryRun),
              ),
              const SizedBox(height: WaxSpace.s16),
              // No IntrinsicHeight around this: it would bound both
              // panes to the taller one's intrinsic height, and the pane
              // that is an empty state does not fit in what the other
              // asks for. Each column takes the height it needs and the
              // page scrolls.
              if (sizeClass.hasSidebar)
                Row(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: <Widget>[
                    Expanded(flex: 3, child: _tree()),
                    const SizedBox(width: WaxSpace.s24),
                    Expanded(flex: 2, child: _detail()),
                  ],
                )
              else ...<Widget>[
                _tree(),
                const SizedBox(height: WaxSpace.s24),
                _detail(),
              ],
            ],
          ),
        ),
        _ => const SkeletonShapes(shape: SkeletonShape.list),
      },
    );
  }

  Widget _tree() {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(
          title: l10n.adminGenreVocabulary,
          actionLabel: l10n.adminGenreAdd,
          semanticsId: SemanticsIds.genreAdd,
          onAction: busy ? null : _add,
        ),
        if (_genres.isEmpty)
          EmptyState(
            glyph: WaxIcons.filter,
            title: l10n.adminGenreEmptyTitle,
            message: l10n.adminGenreEmptyMessage,
          )
        else
          Container(
            decoration: BoxDecoration(
              borderRadius: WaxRadius.card,
              border: Border.all(color: colors.hairline),
            ),
            clipBehavior: Clip.antiAlias,
            child: Column(
              children: <Widget>[
                for (final node in _ordered)
                  _GenreRow(
                    node: node,
                    selected: node.name == _selected,
                    onTap: () => _select(node.name),
                  ),
              ],
            ),
          ),
      ],
    );
  }

  Widget _detail() {
    final node = _current;
    if (node == null) {
      final l10n = context.l10n;
      return EmptyState(glyph: WaxIcons.info, title: l10n.adminGenrePickTitle);
    }
    return _GenreDetail(
      // Keyed by the selection rather than by the name, so switching
      // genres rebuilds the fields while renaming the current one does
      // not throw away the text being typed into them.
      key: ValueKey<int>(_selectionEpoch),
      node: node,
      isNameTaken: (candidate) => _nameTaken(candidate, node),
      parents: <String>[
        for (final other in _genres)
          if (other.parent == null && other.name != node.name) other.name,
      ],
      hasChildren: _genres.any((g) => g.parent == node.name),
      onChanged: (updated) => _replace(node, updated),
      onDelete: () => _remove(node),
    );
  }
}

class _Header extends StatelessWidget {
  const _Header({
    required this.source,
    required this.busy,
    required this.previewing,
    required this.normalizing,
    required this.reverting,
    required this.onRevert,
    required this.onNormalize,
  });

  final String source;
  final bool busy;

  /// Which of the three is the write in flight, which its own button
  /// draws.
  final bool previewing;
  final bool normalizing;
  final bool reverting;
  final VoidCallback? onRevert;
  final void Function(bool dryRun) onNormalize;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        if (source == 'default') ...<Widget>[
          Text(
            l10n.adminGenreSourceDefault,
            style: WaxType.body.copyWith(color: colors.textSecondary),
          ),
          const SizedBox(height: WaxSpace.s12),
        ],
        Wrap(
          spacing: WaxSpace.s8,
          runSpacing: WaxSpace.s8,
          children: <Widget>[
            WaxButton(
              label: l10n.adminGenrePreviewNormalize,
              kind: WaxButtonKind.tonal,
              semanticsId: SemanticsIds.genreNormalizeDryRun,
              busy: previewing,
              onPressed: busy ? null : () => onNormalize(true),
            ),
            WaxButton(
              label: l10n.adminGenreNormalize,
              detail: l10n.adminGenreNormalizeHelp,
              kind: WaxButtonKind.tonal,
              semanticsId: SemanticsIds.genreNormalize,
              busy: normalizing,
              onPressed: busy ? null : () => onNormalize(false),
            ),
            WaxButton(
              label: l10n.adminGenreRevertToDefault,
              kind: WaxButtonKind.destructive,
              semanticsId: SemanticsIds.genreRevert,
              busy: reverting,
              onPressed: busy ? null : onRevert,
            ),
          ],
        ),
      ],
    );
  }
}

class _GenreRow extends StatelessWidget {
  const _GenreRow({
    required this.node,
    required this.selected,
    required this.onTap,
  });

  final GenreNode node;
  final bool selected;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final child = node.parent != null;
    return WaxInkTappable(
      label: node.name,
      semanticsId: SemanticsIds.genreNode(node.name),
      selected: selected,
      color: selected ? colors.accentContainer : Colors.transparent,
      surface: colors.canvas,
      onPressed: onTap,
      child: Padding(
        padding: EdgeInsets.only(
          left: child ? WaxSpace.s32 : WaxSpace.s12,
          right: WaxSpace.s12,
          top: WaxSpace.s8,
          bottom: WaxSpace.s8,
        ),
        child: Row(
          children: <Widget>[
            Expanded(
              child: Text(
                node.name,
                style: (child ? WaxType.body : WaxType.titleItem).copyWith(
                  color: selected
                      ? colors.onAccentContainer
                      : colors.textPrimary,
                ),
                overflow: TextOverflow.ellipsis,
              ),
            ),
            if (node.aliases.isNotEmpty)
              Text(
                context.l10n.adminGenreAliasCount(node.aliases.length),
                style: WaxType.caption.copyWith(color: colors.textTertiary),
              ),
          ],
        ),
      ),
    );
  }
}

/// One genre's fields.
///
/// Every keystroke commits to the draft. It used to wait for Enter,
/// which meant typing an alias and pressing Save wrote the vocabulary
/// without it - silently, because Save was enabled by whatever edit came
/// before. Committing as you type is safe here because the draft is
/// local until Save and because the pane is keyed by the selection
/// rather than by the name, so a rename does not rebuild the field
/// underneath the caret.
class _GenreDetail extends StatefulWidget {
  const _GenreDetail({
    required this.node,
    required this.parents,
    required this.hasChildren,
    required this.isNameTaken,
    required this.onChanged,
    required this.onDelete,
    super.key,
  });

  final GenreNode node;
  final List<String> parents;

  /// Whether anything groups under this genre. The tree is two levels
  /// deep, so a genre with children cannot itself take a parent.
  final bool hasChildren;

  /// Whether a name belongs to some other genre already. Asked before
  /// committing, so the refusal is a message on the field rather than a
  /// second node quietly sharing the name.
  final bool Function(String candidate) isNameTaken;

  final ValueChanged<GenreNode> onChanged;
  final VoidCallback onDelete;

  @override
  State<_GenreDetail> createState() => _GenreDetailState();
}

class _GenreDetailState extends State<_GenreDetail> {
  late final TextEditingController _name = TextEditingController(
    text: widget.node.name,
  );
  late final TextEditingController _aliases = TextEditingController(
    text: widget.node.aliases.join(', '),
  );

  /// Why the typed name has not been taken, when it has not.
  String? _nameError;

  @override
  void dispose() {
    _name.dispose();
    _aliases.dispose();
    super.dispose();
  }

  void _commitName(String raw) {
    final name = raw.trim();
    // An empty field is somebody part way through retyping, not a
    // request to erase the genre's name: nothing is committed and
    // nothing is reported until there is a name to judge.
    if (name.isEmpty || name == widget.node.name) {
      if (_nameError != null) setState(() => _nameError = null);
      return;
    }
    // No track could hold it: a tag that names it names its halves.
    if (splitMetadataGenres(name) case final parts
        when parts.length != 1 || parts.single != name) {
      setState(() => _nameError = context.l10n.adminGenreNameSplits);
      return;
    }
    if (widget.isNameTaken(name)) {
      setState(() => _nameError = context.l10n.adminGenreNameTaken(name));
      return;
    }
    if (_nameError != null) setState(() => _nameError = null);
    widget.onChanged(widget.node.copyWith(name: name));
  }

  void _commitAliases(String raw) {
    final aliases = <String>[
      for (final part in raw.split(','))
        if (part.trim().isNotEmpty) part.trim(),
    ];
    widget.onChanged(widget.node.copyWith(aliases: aliases));
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final noParent = l10n.adminGenreNoParent;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: l10n.adminGenreGroup),
        WaxTextField(
          label: l10n.adminGenreNameLabel,
          controller: _name,
          errorText: _nameError,
          semanticsId: SemanticsIds.genreName,
          onChanged: _commitName,
          onSubmitted: _commitName,
        ),
        const SizedBox(height: WaxSpace.s16),
        WaxSettingRow(
          title: l10n.adminGenreParentTitle,
          help: widget.hasChildren
              ? l10n.adminGenreParentHasChildrenHelp
              : null,
          control: WaxChoice<String>(
            label: l10n.adminGenreParentLabel,
            value: widget.node.parent ?? noParent,
            semanticsId: SemanticsIds.genreParent,
            options: <String>[noParent, ...widget.parents],
            labelFor: (value) => value,
            onChanged: widget.hasChildren
                ? null
                : (value) => widget.onChanged(
                    value == noParent
                        ? widget.node.copyWith(clearParent: true)
                        : widget.node.copyWith(parent: value),
                  ),
          ),
        ),
        const SizedBox(height: WaxSpace.s16),
        WaxTextField(
          label: l10n.adminGenreAliasesLabel,
          hint: l10n.adminGenreAliasesHint,
          controller: _aliases,
          semanticsId: SemanticsIds.genreAliases,
          onChanged: _commitAliases,
          onSubmitted: _commitAliases,
        ),
        const SizedBox(height: WaxSpace.s8),
        Text(
          l10n.adminGenreAliasesBlurb,
          style: WaxType.caption.copyWith(color: colors.textTertiary),
        ),
        const SizedBox(height: WaxSpace.s16),
        WaxButton(
          label: l10n.adminGenreRemove,
          kind: WaxButtonKind.destructive,
          semanticsId: SemanticsIds.genreDelete,
          onPressed: widget.onDelete,
        ),
      ],
    );
  }
}
