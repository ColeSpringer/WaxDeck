import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../books/book_dimension.dart';
import '../l10n/l10n.dart';
import '../music/music_controllers.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/navigation_history.dart';
import '../shell/routes.dart';
import '../shell/sheet_note.dart';
import '../shell/shell_messages.dart';
import '../sync/catalog_writes.dart';
import 'edit_refused.dart';
import 'leave_guard.dart';
import 'metadata_form.dart';
import 'tags_owed.dart';

/// Where an edit's answer takes the page whose record it edited. Read from
/// that page while it is mounted, before the server is asked, so the
/// follow is the same once the pane, sheet or page that asked has gone.
/// [pid] is the record's; [closing], a sheet that asked, closes as the
/// follow is made. What it says is worded where it is drawn, in the
/// locale then.
class EditFollow {
  EditFollow.of(BuildContext context, {required this.pid, this.closing})
    : _router = GoRouter.of(context),
      _from = pageIn(context),
      _messenger = ShellMessenger.of(context);

  final String pid;
  final Route<Object?>? closing;
  final GoRouter _router;
  final PageId _from;
  final ShellMessenger _messenger;

  /// The record was merged into [survivor]. While the visitor is on the
  /// page that asked or on another of the record's (any visit of its
  /// editor, its album, artist or release group page, an artist's author
  /// page), the survivor's takes its place, saying [said]; otherwise one
  /// message offers the survivor where they are. Either way no page of
  /// the record is shown again and none is lost: each is the survivor's
  /// from then on, under the page on top, in every visit behind or ahead
  /// and in a branch off screen, so back reaches the survivor's page
  /// whichever door opened the record's. Only a page that would then lie
  /// directly on itself goes (see [WaxHistory.forget]). Each release the
  /// write [folded] is followed the same way, into the one it became. What
  /// the files still owe is said once this is done, a message of its own.
  Future<void> merged(
    String survivor, {
    required String Function(AppLocalizations l10n) said,
    List<FoldedEntity> folded = const [],
  }) async {
    final to = WaxRoute.metadata(survivor);
    final pages = [..._pagesOf(pid, survivor), ..._foldedPages(folded)];
    final instead = _insteadOf(pages);
    closeFinished(closing);
    String? swapTo;
    final on = await stillOnTop(_router, (page) {
      swapTo = page == _from ? to : instead(page.location);
      return swapTo != null;
    });
    if (on) {
      _messenger.answerLocalized(said);
      _swap(swapTo!);
    }
    _rewrite(pages, instead);
    if (on) return;
    _messenger.reportLocalized(
      (l10n) => l10n.metadataMergedReady,
      about: NotificationKind.library,
      // Not over itself, where back has reached it since.
      open: () {
        if (pageOnTop(_router)?.location == to) return;
        unawaited(_router.pushInShell<void>(to));
      },
    );
  }

  /// The write kept the record and dissolved the releases in [folded]:
  /// each one's pages are the one it became, as [merged] makes a merged
  /// record's, on screen where one is on top and everywhere behind it.
  /// Nothing is said: the record's own message says what the write did.
  Future<void> folded(List<FoldedEntity> folded) async {
    if (folded.isEmpty) return;
    final pages = _foldedPages(folded);
    final instead = _insteadOf(pages);
    String? swapTo;
    final on = await stillOnTop(_router, (page) {
      swapTo = instead(page.location);
      return swapTo != null;
    });
    if (on) _swap(swapTo!);
    _rewrite(pages, instead);
  }

  /// Each page of [pages]' first, and every location beneath it, as the
  /// second's; null for a location of none of them.
  static String? Function(String location) _insteadOf(
    List<(String, String)> pages,
  ) => (location) {
    for (final (gone, kept) in pages) {
      if (location == gone || location.startsWith('$gone/')) {
        return kept + location.substring(gone.length);
      }
    }
    return null;
  };

  /// Puts [instead]'s page in place of each of [pages]' gone ones under
  /// the page on top, in every visit and the browser's entries.
  void _rewrite(
    List<(String, String)> pages,
    String? Function(String location) instead,
  ) {
    final history = WaxHistory.of(_router);
    history?.takeOutFromUnder(
      (location, _) => instead(Uri.parse(location).path) != null,
      instead: instead,
    );
    for (final (gone, kept) in pages) {
      history?.forget(gone, instead: kept);
    }
  }

  static List<(String, String)> _foldedPages(List<FoldedEntity> folded) => [
    for (final fold in folded) ..._pagesOf(fold.pid, fold.into),
  ];

  /// The pages of [gone], each with the page of [survivor] it stands for:
  /// its editor, for an album, artist or release group its own page, and
  /// for an artist the author and narrator pages the books open under the
  /// same pid.
  static List<(String, String)> _pagesOf(String gone, String survivor) => [
    (WaxRoute.metadata(gone), WaxRoute.metadata(survivor)),
    for (final dimension in MusicDimension.values)
      if (dimension.entityPrefix case final prefix?
          when gone.startsWith(prefix)) ...[
        (
          WaxRoute.musicBucket(dimension, gone),
          WaxRoute.musicBucket(dimension, survivor),
        ),
        for (final books in BookDimension.values)
          if (books.entityPrefix == prefix)
            (
              WaxRoute.bookBucket(books, gone),
              WaxRoute.bookBucket(books, survivor),
            ),
      ],
  ];

  /// Opens [location], as the visitor asked: in place of the page while
  /// they are still on it, else where they are.
  Future<void> open(String location) async {
    closeFinished(closing);
    if (await stillOnTop(_router, (page) => page == _from)) {
      _swap(location);
    } else {
      unawaited(_router.pushInShell<void>(location));
    }
  }

  /// [WaxBack.swap] from under the router, as the page may have gone.
  void _swap(String location) =>
      _router.routerDelegate.navigatorKey.currentContext?.swap(location);
}

/// The copy one rename section draws.
///
/// Stated by the caller rather than derived from the entity type: what
/// the section is renaming is the same operation every time, but the
/// sentence that explains it is not - a release's members are its
/// tracks, an artist's are every credit of the name, a book's included,
/// and a release group's are whole albums.
class RenameSectionCopy {
  const RenameSectionCopy({
    required this.title,
    required this.help,
    required this.applyLabel,
    required this.confirmTitle,
    required this.confirmBody,
    required this.merged,
    required this.renamed,
  });

  final String title;
  final String help;

  /// The button, and the confirmation's own confirm button with it.
  final String applyLabel;

  final String confirmTitle;
  final String confirmBody;

  /// Shown when a taken name folded this entity into an incumbent and
  /// the caller is about to follow it, worded where it is drawn.
  final String Function(AppLocalizations l10n) merged;

  /// Shown when the entity kept its row, given the member count the
  /// rename carried.
  final String Function(int members) renamed;
}

/// The semantics identifiers one rename section hangs on its controls.
///
/// Per caller and not derived, because they are a contract: the e2e
/// suite imports these same constants, so the album pane's `albumRewrite*`
/// names have to survive being served by shared code.
class RenameSectionIds {
  const RenameSectionIds({
    required this.field,
    required this.writeBack,
    required this.apply,
    required this.confirm,
    this.section,
  });

  final String Function(String field) field;
  final String writeBack;
  final String apply;
  final String confirm;

  /// Wraps the whole section when the caller's surface needs to address
  /// it as one node; null leaves the rows in their parent's tree.
  final String? section;
}

/// The keying fields of an entity, edited together and applied through
/// the rename verb.
///
/// One component for both surfaces that offer this - the release
/// workbench's album pane and the artist/release-group editor - because
/// what they do is identical and only the copy differs. Two copies of
/// it drifted immediately: the merge branch, the deliberate `force`,
/// the write-back warning and the "did the row survive" question are
/// all subtle enough that a later fix would land on one and be missed
/// on the other.
///
/// It owns the inputs and the write; the caller owns the seed (the two
/// read different things to find the current values) and where a merge
/// takes the surface.
class EntityRenameSection extends ConsumerStatefulWidget {
  const EntityRenameSection({
    super.key,
    required this.entityType,
    required this.pid,
    required this.title,
    required this.fields,
    required this.seed,
    required this.onRetrySeed,
    required this.copy,
    required this.ids,
    required this.busy,
    required this.onBusyChanged,
    required this.follow,
    this.owedLabel,
    this.canApply = true,
    this.onDirtyChanged,
  });

  /// The wire entity type the rename endpoint takes.
  final String entityType;
  final String pid;

  /// What the record is called, once known.
  final String? title;

  /// The keying fields this rung owns, in the order they are drawn.
  final List<String> fields;

  /// The values the inputs start from, keyed by field. The caller reads
  /// them: an album pane has a member's metadata in hand, and the
  /// entity editor names an artist from its card.
  final AsyncValue<Map<String, String>> seed;
  final VoidCallback onRetrySeed;

  final RenameSectionCopy copy;
  final RenameSectionIds ids;

  /// The host's busy flag, so its other forms disable together with
  /// this one rather than each holding a flag of its own.
  final bool busy;
  final ValueChanged<bool> onBusyChanged;

  /// Where the surface goes when a taken name merged this entity away,
  /// read as the rename is sent; none where the page it was opened from has
  /// gone, and then the merge is only said. The caller owns the move
  /// because a pane in a sheet has a sheet to close and a screen has a
  /// route to replace.
  final EditFollow? Function() follow;

  /// The button's words while nothing is typed and write-back is on, where
  /// some of the record's files lack the names it has: it then writes them
  /// there. Null where none does.
  final String? owedLabel;

  /// Extra precondition on the apply button, for a caller that knows
  /// one: the album pane refuses a release it counts no members on.
  final bool canApply;

  /// Reports whether the inputs hold anything unsaved, for a host that
  /// tracks dirtiness across several forms.
  final ValueChanged<Unsaved>? onDirtyChanged;

  @override
  ConsumerState<EntityRenameSection> createState() =>
      _EntityRenameSectionState();
}

class _EntityRenameSectionState extends ConsumerState<EntityRenameSection> {
  final _controllers = <String, TextEditingController>{};

  /// What each controller was last seeded with, which is what a staged
  /// value is diffed against.
  final _seeded = <String, String>{};

  var _writeBack = false;
  var _reportedDirty = Unsaved.nothing;

  /// The names the last rename was sent, unless it was refused.
  var _sent = const <String, String>{};

  /// What the last rename came to, said here while this is in a sheet, and
  /// what of it was refused wherever it is.
  SheetLine? _note;

  /// Takes a seed that changed into the fields nobody has typed in: the
  /// record can be renamed elsewhere while this is open. One that is only
  /// drawn again is older than a rename sent from here.
  @override
  void didUpdateWidget(EntityRenameSection old) {
    super.didUpdateWidget(old);
    final seeds = widget.seed.value;
    if (seeds == null) return;
    for (final MapEntry(key: field, value: controller)
        in _controllers.entries) {
      final now = seeds[field] ?? '';
      if (now == old.seed.value?[field]) continue;
      final was = _seeded[field];
      _seeded[field] = now;
      if (controller.text == was) controller.text = now;
    }
    // The host rebuilds for it, and is building now.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) _reportDirty();
    });
  }

  @override
  void dispose() {
    for (final controller in _controllers.values) {
      controller.dispose();
    }
    super.dispose();
  }

  TextEditingController _controllerFor(String field, String initial) =>
      _controllers.putIfAbsent(field, () {
        _seeded[field] = initial;
        final controller = TextEditingController(text: initial);
        controller.addListener(() {
          setState(() {});
          _reportDirty();
        });
        return controller;
      });

  /// Only the fields that differ from what the members carry.
  Map<String, String> _staged() {
    final staged = <String, String>{};
    for (final field in widget.fields) {
      final controller = _controllers[field];
      if (controller == null) continue;
      if (controller.text != _seeded[field]) {
        staged[field] = controller.text;
      }
    }
    return staged;
  }

  void _reportDirty() {
    final onDirty = widget.onDirtyChanged;
    if (onDirty == null) return;
    final dirty = Unsaved.of(_staged(), _sent);
    if (dirty != _reportedDirty) {
      _reportedDirty = dirty;
      onDirty(dirty);
    }
  }

  /// What one keying field is called. A property of the field rather
  /// than of the caller: `name` is the artist rung's own, and the rest
  /// are item fields the editor vocabulary already names.
  String _labelOf(AppLocalizations l10n, String field) => field == 'name'
      ? l10n.musicFieldArtistName
      : metadataFieldLabel(l10n, field);

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final staged = _staged();
    final owed = staged.isEmpty && _writeBack ? widget.owedLabel : null;
    final body = Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: <Widget>[
        SectionHeader(title: widget.copy.title),
        WaxProse(
          widget.copy.help,
          style: WaxType.bodySmall.copyWith(color: colors.textSecondary),
        ),
        const SizedBox(height: WaxSpace.s12),
        // Rows only from a resolved seed. The controllers seed on first
        // sight, so building them from an error would leave them empty
        // for good and a named entity would read blank until the
        // surface was remounted.
        ...switch (widget.seed) {
          AsyncValue(value: final seeds?) => <Widget>[
            for (final field in widget.fields) ...<Widget>[
              WaxTextField(
                label: _labelOf(l10n, field),
                controller: _controllerFor(field, seeds[field] ?? ''),
                semanticsId: widget.ids.field(field),
              ),
              const SizedBox(height: WaxSpace.s12),
            ],
            WaxSettingRow(
              title: l10n.metadataWriteBackTitle,
              // The widest write on the screen: every member's file.
              info: l10n.musicEntityRenameWriteBackHelp,
              control: WaxSwitch(
                label: l10n.metadataWriteBackTitle,
                value: _writeBack,
                semanticsId: widget.ids.writeBack,
                onChanged: (v) => setState(() => _writeBack = v),
              ),
            ),
            const SizedBox(height: WaxSpace.s8),
            if (_note case final note?) ...<Widget>[
              SheetNote(note.text, failed: note.failed),
              const SizedBox(height: WaxSpace.s8),
            ],
            WaxButton(
              label: owed ?? widget.copy.applyLabel,
              icon: WaxIcons.edit,
              kind: WaxButtonKind.tonal,
              semanticsId: widget.ids.apply,
              onPressed:
                  staged.isEmpty && owed == null ||
                      widget.busy ||
                      !widget.canApply
                  ? null
                  : () => _apply(staged),
            ),
          ],
          AsyncValue(hasError: true) => <Widget>[
            AsyncFailureCard.from(
              widget.seed,
              title: l10n.metadataLoadError,
              onRetry: widget.onRetrySeed,
            ),
          ],
          _ => const <Widget>[SkeletonShapes(shape: SkeletonShape.list)],
        },
      ],
    );
    final id = widget.ids.section;
    if (id == null) return body;
    return Semantics(
      container: true,
      explicitChildNodes: true,
      identifier: id,
      child: body,
    );
  }

  Future<bool> _confirmed() async {
    final l10n = context.l10n;
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(widget.copy.confirmTitle),
        content: WaxProse(widget.copy.confirmBody),
        actions: <Widget>[
          WaxButton(
            label: l10n.commonCancel,
            kind: WaxButtonKind.text,
            onPressed: () => Navigator.of(dialogContext).pop(false),
          ),
          WaxButton(
            label: widget.copy.applyLabel,
            semanticsId: widget.ids.confirm,
            onPressed: () => Navigator.of(dialogContext).pop(true),
          ),
        ],
      ),
    );
    return confirmed ?? false;
  }

  /// Renames the record to [fields], or with none writes the names it has
  /// into the files that lack them, which changes nothing worth asking about.
  Future<void> _apply(Map<String, String> fields) async {
    final l10n = context.l10n;
    if (fields.isNotEmpty && !await _confirmed()) return;
    if (!mounted || widget.busy) return;
    widget.onBusyChanged(true);
    setState(() {
      _note = null;
      _sent = fields;
    });
    _reportDirty();
    final asked = AskedFrom.of(context);
    final pid = widget.pid;
    void note(String text, {bool failed = true}) =>
        setState(() => _note = (text: text, failed: failed));
    // A sheet hides the bar the page under it draws, so it says its own.
    bool inSheet() => asked.overPage && asked.stillThere;
    final subject = 'rename:$pid';
    final title = widget.title;
    final name = title == null
        ? null
        : l10n.bellNameOf(title, widget.copy.title);
    // Says what it came to, and keeps what the files of [now] still owe.
    void say(String text, EntityRenameResult result, {required String now}) {
      final failures = result.writeBackFailures;
      final location = WaxRoute.metadata(now);
      if (inSheet()) {
        note(
          <String>[
            text,
            if (failures.isNotEmpty) l10n.metadataWriteBackWarning,
          ].join('\n'),
          failed: failures.isNotEmpty,
        );
      } else {
        asked.say(text, about: NotificationKind.library, location: location);
      }
    }

    final copy = widget.copy;
    final names = widget.fields;
    final writeBack = _writeBack;
    final follow = widget.follow();
    final writes = ref.read(catalogWritesProvider);
    try {
      // The rename enumerates the members server-side, which is the
      // point: a client-drained list that stopped short would move the
      // ones it had and strand the rest, splitting the entity.
      //
      // Force, deliberately: the rename locks these fields on every
      // member, so a second one would otherwise refuse on the locks the
      // first took.
      final result = await ref
          .read(repositoryProvider)
          .renameEntity(
            widget.entityType,
            widget.pid,
            fields: fields,
            writeBack: writeBack,
            force: true,
          );
      // Merged or not: the members moved under every read that holds
      // them.
      writes.landed();
      final merged = result.outcome == EntityRenameOutcome.merged;
      asked.settled(ShellChannel.metadata, subject);
      if (merged) settleMerged(asked, pid);
      // The names the files still owe, which are the survivor's once merged.
      void owe(String of) {
        final failures = result.writeBackFailures;
        if (failures.isEmpty && !writeBack) return;
        sayWriteBack(
          asked,
          l10n,
          // With none typed it wrote every name the record has.
          parts: tagsOwedOfAll(of, fields.isEmpty ? names : fields.keys),
          failures: failures,
          // By the name it has now.
          titleOf: (_) => fields['name'] ?? fields['album'] ?? title,
          location: WaxRoute.metadata(of),
        );
      }

      // The write may land while the surface is being left - a merge
      // moves it, and a sheet can be closed under it. Reading through a
      // disposed ref throws past the catch, which only knows the
      // server's refusals.
      if (mounted) {
        for (final entry in fields.entries) {
          _seeded[entry.key] = entry.value;
        }
        _reportDirty();
      }
      // Followed whether or not this section is still up: what it renamed
      // is gone.
      if (result.mergedInto case final survivor? when merged) {
        if (follow != null) {
          unawaited(
            follow
                .merged(survivor, said: copy.merged, folded: result.folded)
                .then((_) => owe(survivor)),
          );
        } else {
          say(copy.merged(l10n), result, now: survivor);
          owe(survivor);
        }
        return;
      }
      // The record stayed, and the releases it left are gone all the same.
      unawaited(follow?.folded(result.folded));
      // Said where the visitor is, this section up or not.
      say(
        merged ? copy.merged(l10n) : copy.renamed(result.members),
        result,
        now: pid,
      );
      owe(pid);
    } on WaxDeckApiException catch (e) {
      _sent = const {};
      if (mounted) _reportDirty();
      final refusal = explainRefusal(l10n, e);
      if (fields.isEmpty) {
        // With no name typed it refuses none.
        if (inSheet()) note(refusal);
        asked.failed(
          refusal,
          about: NotificationKind.library,
          location: WaxRoute.metadata(pid),
          channel: ShellChannel.metadata,
          subject: subject,
          name: name,
        );
      } else {
        sayEditRefused(
          asked,
          refusal,
          e,
          location: WaxRoute.metadata(pid),
          subject: subject,
          name: name,
          inline: asked.left ? null : note,
          // A name that would split the record.
          clashes: true,
        );
      }
    } finally {
      if (mounted) widget.onBusyChanged(false);
    }
  }
}
