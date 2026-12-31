import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../music/album_detail.dart';
import '../music/entity_facts.dart';
import '../music/music_controllers.dart';
import '../presenters/media_tiles.dart';
import '../settings/client_prefs.dart';
import '../settings/settings_registry.dart';
import '../shell/async_box_face.dart';
import '../shell/forbidden_page.dart';
import '../shell/navigation_history.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shortcuts.dart';
import 'album_pane.dart';
import 'bulk_pane.dart';
import 'leave_guard.dart';
import 'metadata_screen.dart';
import 'rename_section.dart';

/// Where the workbench put its seam, in whole pixels; zero is "wherever
/// the layout puts it". Per device, beside the review queue's own, for
/// the same reason: a seam is a fact about the window it was dragged in.
class MetadataListWidth extends IntSetting {
  @override
  String get settingKey => ClientSettingKeys.metadataListWidth;

  @override
  int get defaultValue => 0;

  @override
  int get minValue => 0;

  /// A sanity ceiling rather than a layout bound; the screen clamps
  /// against the room it actually has, every frame.
  @override
  int get maxValue => 32000;
}

final metadataListWidthProvider = NotifierProvider<MetadataListWidth, int>(
  MetadataListWidth.new,
);

/// The release workbench, served at `/metadata/<al-...>`: the album
/// entity row and its member tracks on the left, the editor for
/// whatever is selected on the right. One track selected mounts the
/// item editor's own pane; checked tracks mount the bulk form; the
/// album row mounts the entity editor that used to be a screen of its
/// own.
///
/// Below the width that holds two panes it is the list alone: a track
/// pushes its own editor location, and the album and bulk forms open as
/// sheets. A pane holding unsaved typing as the window narrows takes the
/// list's place instead, until it is left.
///
/// For administrators, and for whoever uploaded every track on the
/// release ([AlbumDetail.mayCurate]), who gets the edition's own fields
/// and their tracks one at a time. This location is shareable, so anybody
/// else is refused here, once the album's read has said so.
class ReleaseWorkbench extends ConsumerStatefulWidget {
  const ReleaseWorkbench({super.key, required this.pid});

  final String pid;

  /// The narrowest the list may be squeezed to and still read as a
  /// track list, and the widest it grows to on its own.
  static const listMin = 280.0;
  static const listMax = 400.0;

  /// What the editor pane beside it needs, asked of the pane rather
  /// than guessed: below its own floor the surface is the list alone.
  static const paneMin = MetadataPane.minWidth;

  /// The narrowest content pane that holds both. Measured against the
  /// room this screen actually gets, not the window's size class: the
  /// shell sidebar takes its share before this screen starts, and the
  /// list and the pane take the window's side insets inside theirs.
  static const twoPaneMinWidth = listMin + WaxSplitter.hitWidth + paneMin;

  @override
  ConsumerState<ReleaseWorkbench> createState() => _ReleaseWorkbenchState();
}

class _ReleaseWorkbenchState extends ConsumerState<ReleaseWorkbench> {
  final _scroll = ScrollController();

  /// Keyboard cursor over the rows: 0 is the album row, 1..N the
  /// tracks; -1 before the first j/k.
  var _cursor = -1;

  /// The track the pane edits, or null for the album row. Only ever
  /// set where there is a pane to draw it in - on compact a track tap
  /// pushes its own location instead.
  String? _open;

  /// Multi-select mode with the checked track pids.
  var _selecting = false;
  final _checked = <String>{};

  /// Whether the last layout pass had room for two panes. A plain
  /// field, written during layout and read by the keyboard handlers,
  /// which run outside any build.
  var _twoPane = false;

  /// Whether the pane has the list's place, its typing unsaved as the
  /// window narrowed. It outlasts the save: only leaving the pane, or room
  /// for both, ends it. Written during layout, as [_twoPane] is.
  var _paneAlone = false;

  /// Part of the pane's key: a draft dropped with nothing swapped in its
  /// place starts the pane afresh.
  var _drafts = 0;

  /// The row pitch the last build measured, for the keyboard scroll
  /// arithmetic. Asked of the row component so it tracks the text
  /// scale; a fixed number clips the rows the moment the OS setting
  /// moves.
  var _rowExtent = 64.0;

  /// Whether the mounted pane reported unsaved edits. A plain field:
  /// it is only read at the moment a swap would discard the pane.
  var _paneUnsaved = Unsaved.nothing;

  bool get _paneDirty => _paneUnsaved != Unsaved.nothing;

  /// Where a drag in flight has the seam; null outside a gesture.
  double? _dragging;

  MusicListing get _listing => (
    dimension: MusicDimension.albums,
    segment: widget.pid,
    domain: BrowseDomain.wholeLibrary,
    order: null,
  );

  List<ItemSummary> get _tracks => albumOrder(
    ref.read(musicItemsProvider(_listing)).value?.items ?? const [],
  );

  /// The album or bulk sheet open over this workbench, which goes with it.
  Route<Object?>? _sheet;

  @override
  void dispose() {
    // Its sheet goes with it: a go to another release reuses this page, and
    // the sheet left over it would edit a release nothing there shows.
    // After the frame, as the tree is locked while this is disposed.
    if (_sheet case final sheet?) {
      WidgetsBinding.instance.addPostFrameCallback((_) => closeFinished(sheet));
    }
    _scroll.dispose();
    super.dispose();
  }

  /// [available] here and in [_listWidth] is the room inside the side
  /// insets, and the widths are the list's own inside them.
  double _listMax(double available) =>
      (available - WaxSplitter.hitWidth - ReleaseWorkbench.paneMin).clamp(
        ReleaseWorkbench.listMin,
        double.infinity,
      );

  /// The list's width beside the pane: a third of the room, bounded,
  /// unless a dragged seam said otherwise - a drag is not a guess and
  /// is allowed past [ReleaseWorkbench.listMax], as far as the pane's
  /// own floor.
  double _listWidth(double available, int stored) {
    final room = available - WaxSplitter.hitWidth;
    final wanted =
        _dragging ??
        (stored > 0
            ? stored.toDouble()
            : (room / 3).clamp(
                ReleaseWorkbench.listMin,
                ReleaseWorkbench.listMax,
              ));
    return wanted.clamp(ReleaseWorkbench.listMin, _listMax(available));
  }

  void _paneDirtyChanged(Unsaved unsaved) {
    _paneUnsaved = unsaved;
    // The refusal waited for this ([build]).
    if (!_paneDirty && !_mayStay) setState(() {});
  }

  bool get _mayStay =>
      ref.read(isAdminProvider) ||
      (ref.read(albumDetailProvider(widget.pid)).value?.mayCurate ?? true);

  /// Whether a swap that replaces the pane may go ahead. True straight
  /// away when nothing is at stake, a save having what is typed; otherwise
  /// the person decides - every selection change re-keys the pane, and the
  /// State under it owns the draft.
  Future<bool> _confirmDiscard() async {
    if (_paneUnsaved != Unsaved.typed) {
      _paneUnsaved = Unsaved.nothing;
      return true;
    }
    if (!await confirmDiscardEdits(context)) return false;
    if (!mounted) return true;
    // The window may have turned while it was asked.
    setState(() {
      _paneUnsaved = Unsaved.nothing;
      _paneAlone = false;
      _drafts++;
    });
    return true;
  }

  /// Back to the list from a pane that has its place.
  Future<void> _leavePane() async {
    if (!await _confirmDiscard()) return;
    if (!mounted) return;
    setState(() => _paneAlone = false);
  }

  void _back() {
    if (_paneAlone) {
      unawaited(_leavePane());
    } else {
      context.back(fallback: WaxRoute.music);
    }
  }

  void _move(int delta) {
    if (_paneAlone) return;
    final tracks = _tracks;
    setState(() {
      _cursor = (_cursor + delta).clamp(0, tracks.length);
    });
    _ensureVisible(_cursor);
  }

  void _ensureVisible(int index) {
    if (!_scroll.hasClients) return;
    final position = _scroll.position;
    final target = index * _rowExtent;
    final top = position.pixels;
    final bottom = top + position.viewportDimension - _rowExtent;
    final double? to = target < top
        ? target
        : target > bottom
        ? target - position.viewportDimension + _rowExtent
        : null;
    if (to == null) return;
    _scroll.animateTo(
      to.clamp(0, position.maxScrollExtent),
      duration: const Duration(milliseconds: 120),
      curve: Curves.easeOut,
    );
  }

  /// Space on a track checks it, entering selection the way a
  /// long-press does; on the album row it has nothing to check.
  void _toggleAtCursor() {
    if (_paneAlone) return;
    final tracks = _tracks;
    if (_cursor < 1 || _cursor > tracks.length) return;
    unawaited(_toggleChecked(tracks[_cursor - 1]));
  }

  Future<void> _toggleChecked(ItemSummary track) async {
    // Entering selection replaces the pane, and changing the checked
    // set re-keys the bulk form; either would drop a dirty draft.
    if (!await _confirmDiscard()) return;
    if (!mounted) return;
    setState(() {
      _selecting = true;
      if (!_checked.add(track.pid)) _checked.remove(track.pid);
    });
  }

  void _openAtCursor() {
    if (_paneAlone || _cursor < 0) return;
    final tracks = _tracks;
    if (_cursor == 0) {
      unawaited(_openAlbum());
    } else if (_cursor <= tracks.length) {
      unawaited(_openTrack(tracks[_cursor - 1]));
    }
  }

  Future<void> _openAlbum() async {
    if (!_twoPane) {
      await _albumSheet();
      return;
    }
    if (_open == null && !_selecting) return;
    if (!await _confirmDiscard()) return;
    if (!mounted) return;
    setState(() {
      _open = null;
      _selecting = false;
      _checked.clear();
    });
  }

  Future<void> _openTrack(ItemSummary track) async {
    if (_selecting) {
      await _toggleChecked(track);
      return;
    }
    if (!_twoPane) {
      // The item editor is a canonical location of its own; the
      // workbench only hosts it where there is a pane to hold it.
      unawaited(context.push(WaxRoute.metadata(track.pid)));
      return;
    }
    if (_open == track.pid) return;
    if (!await _confirmDiscard()) return;
    if (!mounted) return;
    setState(() => _open = track.pid);
  }

  Future<void> _escape() async {
    if (_paneAlone) {
      await _leavePane();
      return;
    }
    if (_selecting) {
      if (!await _confirmDiscard()) return;
      if (!mounted) return;
      setState(() {
        _selecting = false;
        _checked.clear();
      });
      return;
    }
    if (_open == null) return;
    if (!await _confirmDiscard()) return;
    if (!mounted) return;
    setState(() => _open = null);
  }

  Future<void> _toggleSelecting() async {
    if (!await _confirmDiscard()) return;
    if (!mounted) return;
    setState(() {
      _selecting = !_selecting;
      if (!_selecting) _checked.clear();
    });
  }

  /// Where a pane's answer takes the workbench, read as the pane writes
  /// (see [EditFollow]): a merge replaces it with the album the release
  /// joined rather than going there, so a workbench pushed from an album's
  /// overflow keeps its way back. [sheet], a pane's sheet, closes with it.
  /// None once the workbench has gone (its sheet then closing after it).
  EditFollow? _follow([BuildContext? sheet]) => mounted
      ? EditFollow.of(
          context,
          pid: widget.pid,
          closing: sheet == null ? null : ModalRoute.of(sheet),
        )
      : null;

  /// Opens [pane] as the workbench's sheet, kept as [_sheet] while it is up.
  Future<void> _openSheet(Widget Function(BuildContext sheet) pane) async {
    await showWaxSheet<void>(
      context: context,
      isScrollControlled: true,
      builder: (sheetContext) {
        _sheet = ModalRoute.of(sheetContext);
        return Padding(
          // Over the keyboard its fields raise: a scroll-controlled sheet
          // is not lifted for it.
          padding: EdgeInsets.only(
            bottom: MediaQuery.viewInsetsOf(sheetContext).bottom,
          ),
          child: FractionallySizedBox(
            heightFactor: 0.95,
            child: pane(sheetContext),
          ),
        );
      },
    );
    if (mounted) _sheet = null;
  }

  // The album pane takes no insets of its own; the bulk pane takes them
  // under its save bar.
  Future<void> _albumSheet() => _openSheet(
    (sheet) => SafeArea(
      top: false,
      child: AlbumPane(pid: widget.pid, follow: () => _follow(sheet)),
    ),
  );

  Future<void> _bulkSheet() async {
    final ordered = _orderedChecked();
    // Checks can outlive their rows - a regroup moves tracks off the
    // release - and a form over nothing has nothing to fetch.
    if (ordered.isEmpty) return;
    await _openSheet(
      (sheet) => WorkbenchBulkPane(
        pids: ordered,
        albumPid: widget.pid,
        follow: () => _follow(sheet),
      ),
    );
  }

  /// The checked pids in list order, which is the order the batch
  /// reports its outcomes back in. Filtered against the live rows, so
  /// a check whose track left the release stops counting.
  List<String> _orderedChecked() => [
    for (final track in _tracks)
      if (_checked.contains(track.pid)) track.pid,
  ];

  /// Keeps the cursor on a row that exists once the list shortens
  /// under it - a bulk edit that regrouped part of the release does
  /// exactly that.
  void _clampCursor(int trackCount) {
    if (_cursor > trackCount) {
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted) setState(() => _cursor = trackCount);
      });
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    // On the screen, not only on the doors that open it: this location
    // is shareable and the web build puts it in the path, so a member
    // following a pasted link would otherwise get a form whose every
    // Save answers 403.
    final album = ref.watch(albumDetailProvider(widget.pid));
    final access = ref.watch(adminAccessProvider);
    if (access == AdminAccess.resolving) {
      return SessionPendingPage(
        pageTitle: l10n.musicAlbumTitle,
        fallback: WaxRoute.music,
      );
    }
    final admin = access == AdminAccess.granted;
    if (!admin) {
      switch (album) {
        case AsyncValue(value: AlbumDetail(mayCurate: true)):
          break;
        // Somebody else's track joined the album meanwhile. What is typed
        // here stays until it is saved or dropped: a track of their own
        // still takes it, and the album's save says why it does not.
        case AsyncValue(value: AlbumDetail()) when _paneDirty:
          break;
        case AsyncValue(value: AlbumDetail()):
          return ForbiddenPage(
            pageTitle: l10n.musicAlbumTitle,
            heading: l10n.musicAlbumEditorForbiddenTitle,
            glyph: WaxIcons.edit,
            fallback: WaxRoute.music,
          );
        case AsyncValue(hasError: true):
          return WaxScaffold(
            title: l10n.musicAlbumTitle,
            largeTitle: false,
            onBack: () => context.back(fallback: WaxRoute.music),
            backSemanticsId: SemanticsIds.navBack,
            body: Padding(
              padding: const EdgeInsets.all(WaxSpace.s16),
              child: AsyncFailureCard.from(
                album,
                title: l10n.musicAlbumLoadError,
                onRetry: () => ref.invalidate(albumDetailProvider(widget.pid)),
              ),
            ),
          );
        case _:
          return SessionPendingPage(
            pageTitle: l10n.musicAlbumTitle,
            fallback: WaxRoute.music,
          );
      }
    }
    final members = ref.watch(musicItemsProvider(_listing));
    final seamAt = ref.watch(metadataListWidthProvider);
    _rowExtent = MediaListRow.heightFor(context);
    _clampCursor(members.value?.items.length ?? 0);
    return AppShortcuts(
      // No Enter binding, deliberately: a focused Save is activated by
      // Enter, and a screen-level binding would swallow it and swap
      // the pane instead. `e` opens, like the review queue.
      bindings: {
        const SingleActivator(LogicalKeyboardKey.keyJ): () => _move(1),
        const SingleActivator(LogicalKeyboardKey.arrowDown): () => _move(1),
        const SingleActivator(LogicalKeyboardKey.keyK): () => _move(-1),
        const SingleActivator(LogicalKeyboardKey.arrowUp): () => _move(-1),
        // Several at once is the bulk edit, which is administrators' alone.
        if (admin)
          const SingleActivator(LogicalKeyboardKey.space): _toggleAtCursor,
        const SingleActivator(LogicalKeyboardKey.keyE): _openAtCursor,
        const SingleActivator(LogicalKeyboardKey.escape): () =>
            unawaited(_escape()),
      },
      child: WaxScaffold(
        title: album.value?.title ?? l10n.musicAlbumTitle,
        largeTitle: false,
        semanticsId: SemanticsIds.metadataWorkbench,
        onBack: _back,
        backSemanticsId: SemanticsIds.navBack,
        // A fill, not a body: the list needs a bounded height and a
        // scroll position of its own for j/k to move by arithmetic, and
        // the pane keeps its save bar under its own scroll, on the
        // page's foot.
        fill: LayoutBuilder(
          builder: (context, constraints) {
            // The floors hold for what the list and the pane get once
            // each has taken the side inset it stands against.
            final insets = MediaQuery.paddingOf(context);
            final room = constraints.maxWidth - insets.horizontal;
            _twoPane = room >= ReleaseWorkbench.twoPaneMinWidth;
            // A clean pane goes with its room, one with typing stays.
            // The bulk form goes too once its tracks have left the album.
            _paneAlone =
                !_twoPane &&
                (_paneAlone || _paneDirty) &&
                !(_selecting && _orderedChecked().isEmpty);
            final seam = _listWidth(room, seamAt);
            final width = _twoPane
                ? seam +
                      (Directionality.of(context) == TextDirection.rtl
                          ? insets.right
                          : insets.left)
                : constraints.maxWidth;
            final bulkBar = !_twoPane && !_paneAlone && _selecting;
            // One position in the tree whether or not there is a
            // pane: moving the list between shapes rebuilds its
            // Scrollable, and a fresh scroll position starts at
            // the top - the rule the review surface states. The pane
            // keeps its place by its key. Each part
            // takes the window's insets on the edges it stands
            // against: the bulk bar the foot, under its surface; the
            // list its start, the foot when no bar is there and, alone,
            // its end; the pane its end and foot.
            return Column(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: <Widget>[
                Expanded(
                  child: WaxInsetsTaken(
                    bottom: bulkBar,
                    child: Row(
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: <Widget>[
                        Visibility(
                          visible: !_paneAlone,
                          maintainState: true,
                          child: SizedBox(
                            width: width,
                            child: WaxInsetsTaken(
                              end: _twoPane,
                              child: SafeArea(
                                top: false,
                                child: Column(
                                  crossAxisAlignment:
                                      CrossAxisAlignment.stretch,
                                  children: <Widget>[
                                    if (admin) _selectHeader(),
                                    Expanded(
                                      child: _list(
                                        members,
                                        album.value,
                                        selects: admin,
                                      ),
                                    ),
                                  ],
                                ),
                              ),
                            ),
                          ),
                        ),
                        if (_twoPane)
                          SafeArea(
                            top: false,
                            left: false,
                            right: false,
                            child: WaxSplitter(
                              position: seam,
                              min: ReleaseWorkbench.listMin,
                              max: _listMax(room),
                              semanticsId: SemanticsIds.workbenchSplitter,
                              onChanged: (w) => setState(() => _dragging = w),
                              onSettled: (w) {
                                setState(() => _dragging = null);
                                ref
                                    .read(metadataListWidthProvider.notifier)
                                    .set(w.round());
                              },
                              onReset: () {
                                setState(() => _dragging = null);
                                ref
                                    .read(metadataListWidthProvider.notifier)
                                    .set(0);
                              },
                            ),
                          ),
                        if (_twoPane || _paneAlone)
                          Expanded(
                            key: const ValueKey('pane'),
                            child: WaxInsetsTaken(
                              start: _twoPane,
                              // Its room is the list's: back is there.
                              child: LeaveGuard.step(
                                holds: () => _paneAlone,
                                stepBack: _leavePane,
                                child: _pane(),
                              ),
                            ),
                          ),
                      ],
                    ),
                  ),
                ),
                if (bulkBar) _bulkBar(),
              ],
            );
          },
        ),
      ),
    );
  }

  Widget _pane() {
    final l10n = context.l10n;
    // The item and bulk editors take their own insets, under their save
    // bars; the others in a box.
    final Widget pane;
    if (_selecting) {
      final ordered = _orderedChecked();
      pane = ordered.isEmpty
          ? SafeArea(
              top: false,
              child: Center(
                child: EmptyState(
                  glyph: WaxIcons.check,
                  title: l10n.metadataWorkbenchSelectEmptyTitle,
                  message: l10n.metadataWorkbenchSelectEmptyMessage,
                ),
              ),
            )
          // Keyed by the selection: a different set of tracks is a
          // different set of common values, so the form reseeds.
          : WorkbenchBulkPane(
              key: ValueKey((ordered.join(' '), _drafts)),
              pids: ordered,
              albumPid: widget.pid,
              follow: _follow,
              onDirtyChanged: _paneDirtyChanged,
            );
    } else if (_open case final pid?) {
      // The item editor itself, one member at a time. Keyed by pid so
      // a move to the next track starts a fresh draft rather than
      // carrying the last one's staged edits onto it.
      pane = MetadataPane(
        key: ValueKey((pid, _drafts)),
        pid: pid,
        embedded: true,
        onDirtyChanged: _paneDirtyChanged,
      );
    } else {
      pane = SafeArea(
        top: false,
        child: AlbumPane(
          key: ValueKey(_drafts),
          pid: widget.pid,
          follow: _follow,
          onDirtyChanged: _paneDirtyChanged,
        ),
      );
    }
    return Semantics(
      container: true,
      identifier: SemanticsIds.workbenchPane,
      child: pane,
    );
  }

  /// [selects] is whether a long press checks a track.
  Widget _list(
    AsyncValue<MusicItemsState> members,
    AlbumDetail? album, {
    required bool selects,
  }) {
    // Rows first, whatever the load state: every save invalidates the
    // members, and flashing the list to a skeleton would lose the
    // scroll position and the checks.
    final state = members.value;
    if (state == null) {
      // The album row stays above the failure: on compact it is the
      // only door to the entity form, and a member listing that will
      // not load is no reason to lose the release's own fields.
      return Semantics(
        container: true,
        explicitChildNodes: true,
        identifier: SemanticsIds.workbenchList,
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: <Widget>[
            _albumRow(album, trackCount: 0),
            Expanded(
              child: switch (members) {
                AsyncValue(hasError: true) => Padding(
                  padding: const EdgeInsets.all(WaxSpace.s16),
                  child: AsyncFailureCard.from(
                    members,
                    title: context.l10n.musicAlbumLoadError,
                    onRetry: () => ref.invalidate(musicItemsProvider(_listing)),
                  ),
                ),
                _ => const SkeletonShapes(shape: SkeletonShape.list),
              },
            ),
          ],
        ),
      );
    }
    final tracks = albumOrder(state.items);
    return Semantics(
      container: true,
      explicitChildNodes: true,
      identifier: SemanticsIds.workbenchList,
      child: ListView.builder(
        controller: _scroll,
        itemExtent: _rowExtent,
        itemCount: 1 + tracks.length,
        itemBuilder: (context, index) => index == 0
            ? _albumRow(album, trackCount: tracks.length)
            : _trackRow(index, tracks[index - 1], selects: selects),
      ),
    );
  }

  /// The selection toggle, in a slim header pinned over the list -
  /// beside the rows it selects, not in the app bar away from them,
  /// and outside the builder so scrolling a long release can never
  /// virtualise the only pointer affordance for leaving the mode away.
  Widget _selectHeader() {
    final l10n = context.l10n;
    return Align(
      alignment: AlignmentDirectional.centerEnd,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s8),
        child: WaxIconButton(
          glyph: _selecting ? WaxIcons.close : WaxIcons.check,
          label: _selecting
              ? l10n.metadataWorkbenchSelectLeave
              : l10n.metadataWorkbenchSelectEnter,
          active: _selecting,
          semanticsId: SemanticsIds.workbenchSelectToggle,
          onPressed: () => unawaited(_toggleSelecting()),
        ),
      ),
    );
  }

  /// The release itself, as the list's first row: what the workbench
  /// is open on, and the door to its entity fields.
  Widget _albumRow(AlbumDetail? album, {required int trackCount}) {
    final l10n = context.l10n;
    return _cursorTint(
      cursor: _cursor == 0,
      child: MediaListRow(
        data: workbenchAlbumTile(
          album,
          trackCount: trackCount,
          l10n: l10n,
          semanticsId: SemanticsIds.workbenchAlbumRow,
        ),
        selected: _twoPane && !_selecting && _open == null,
        onTap: () => unawaited(_openAlbum()),
      ),
    );
  }

  Widget _trackRow(int index, ItemSummary track, {required bool selects}) {
    return _cursorTint(
      cursor: index == _cursor,
      child: MediaListRow(
        data: workbenchTrackTile(
          track,
          semanticsId: SemanticsIds.workbenchRow(track.pid),
        ),
        leadingIndex: track.trackNumber ?? index,
        selected: _selecting
            ? _checked.contains(track.pid)
            : _twoPane && track.pid == _open,
        onSelect: _selecting ? (_) => unawaited(_toggleChecked(track)) : null,
        onTap: () => unawaited(_openTrack(track)),
        onLongPress: selects ? () => unawaited(_toggleChecked(track)) : null,
      ),
    );
  }

  /// The keyboard cursor's highlight, under the row's own surface: the
  /// row paints itself transparent unless selected, so the tint shows
  /// through exactly where the cursor sits.
  Widget _cursorTint({required bool cursor, required Widget child}) {
    final colors = WaxColors.of(context);
    return ColoredBox(
      color: cursor ? colors.accentContainer : colors.canvas,
      child: child,
    );
  }

  /// The compact bulk bar: the count, and the door to the bulk form as
  /// a sheet. On two panes the form is already beside the list, so the
  /// bar only exists where it is the way in. Counted over the checks
  /// that still have rows, not the raw set: a regroup can move a
  /// checked track off the release.
  Widget _bulkBar() {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final ordered = _orderedChecked();
    return Semantics(
      container: true,
      explicitChildNodes: true,
      identifier: SemanticsIds.workbenchBulkBar,
      // On the page's foot: its surface runs under the insets there, its
      // contents keep clear of them.
      child: ColoredBox(
        color: colors.surface2,
        child: SafeArea(
          top: false,
          child: Padding(
            padding: const EdgeInsets.symmetric(
              horizontal: WaxSpace.s16,
              vertical: WaxSpace.s8,
            ),
            child: Row(
              children: <Widget>[
                Text(
                  l10n.metadataWorkbenchSelectedCount(ordered.length),
                  style: WaxType.label.copyWith(color: colors.textSecondary),
                ),
                const Spacer(),
                WaxButton(
                  label: l10n.metadataWorkbenchEditSelection,
                  kind: WaxButtonKind.text,
                  semanticsId: SemanticsIds.workbenchBulkEdit,
                  onPressed: ordered.isEmpty
                      ? null
                      : () => unawaited(_bulkSheet()),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}
