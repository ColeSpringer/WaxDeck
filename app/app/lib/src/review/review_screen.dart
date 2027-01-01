import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../admin/admin_providers.dart';
import '../artwork/artwork_providers.dart';
import '../auth/auth_controller.dart';
import '../l10n/l10n.dart';
import '../media_view.dart';
import '../notifications/notifications_controller.dart';
import '../settings/client_prefs.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/in_flight.dart';
import '../shell/navigation_history.dart';
import '../shell/pending_actions.dart';
import '../shell/router.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import '../shell/shortcuts.dart';
import 'review_controller.dart';
import 'review_entry_screen.dart';

/// The review surface: the queue, with one entry beside it where there
/// is room and in place of it where there is not. Both `/review`
/// locations land here, so an entry keeps its own URL either way.
class ReviewSurface extends StatefulWidget {
  const ReviewSurface({super.key, this.openEntryId});

  final String? openEntryId;

  /// The narrowest the list may be squeezed to and still read as a
  /// queue, and the widest it grows to on its own.
  static const listMin = 280.0;
  static const listMax = 380.0;

  /// What the entry beside it needs, asked of the entry rather than
  /// guessed: the diff table's own minimum plus the chrome between it
  /// and the pane's edge. Below this the table stacks each file's
  /// proposed values under its current ones, the crowding this
  /// threshold keeps the reviewer out of.
  static const paneMin = ReviewEntryView.minWidth;

  /// The narrowest content pane that holds both.
  ///
  /// Derived from what the entry needs rather than from what the list
  /// wants, so every window that gets two panes holds the table's
  /// current and proposed columns side by side.
  static const _twoPaneMinWidth = listMin + WaxSplitter.hitWidth + paneMin;

  @override
  State<ReviewSurface> createState() => _ReviewSurfaceState();
}

class _ReviewSurfaceState extends State<ReviewSurface> {
  GoRouterDelegate? _delegate;

  /// Where the queue stood, for the queue drawn again after an entry took
  /// its place: this state spans both locations, the queue's does not.
  final _place = _QueuePlace();

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final delegate = GoRouter.maybeOf(context)?.routerDelegate;
    if (delegate == _delegate) return;
    _delegate?.removeListener(_moved);
    _delegate = delegate?..addListener(_moved);
  }

  @override
  void dispose() {
    _delegate?.removeListener(_moved);
    super.dispose();
  }

  /// Puts the filter back to Pending once the location leaves review, so
  /// home's notice and the sidebar open the queue there. The shell keeps
  /// a branch's pages while another branch shows, so this surface, and
  /// the filter with it, would otherwise outlive the visit. A push leaves
  /// the location as it was, so a page pushed over an entry keeps it.
  void _moved() {
    final configuration = _delegate!.currentConfiguration;
    if (configuration.isEmpty) return;
    final path = configuration.uri.path;
    if (path == WaxRoute.review || path.startsWith('${WaxRoute.review}/')) {
      return;
    }
    final container = ProviderScope.containerOf(context, listen: false);
    // Off a microtask: the delegate notifies in the middle of resolving a
    // route, where provider state may not change. Selecting Pending again
    // changes nothing, so further moves elsewhere read nothing.
    scheduleMicrotask(
      () => container
          .read(reviewFilterProvider.notifier)
          .select(ReviewFilter.pending),
    );
  }

  @override
  Widget build(BuildContext context) {
    final openEntryId = widget.openEntryId;
    // Measured, not the window's size class: the shell sidebar and the
    // console list take ~500px before this screen starts, and the queue
    // and the entry take the window's side insets inside theirs.
    return LayoutBuilder(
      builder: (context, constraints) {
        final twoPane =
            constraints.maxWidth - MediaQuery.paddingOf(context).horizontal >=
            ReviewSurface._twoPaneMinWidth;
        if (openEntryId != null && !twoPane) {
          return ReviewEntryScreen(entryId: openEntryId);
        }
        return ReviewScreen(openEntryId: twoPane ? openEntryId : null);
      },
    );
  }
}

/// Starts the first list it attaches at [_offset], where the queue came
/// back to, and every later one at the top: the queue swaps its list for
/// the empty state on a filter with nothing in it, or an emptied queue,
/// and the list drawn after that is not the one it came back to. Nothing
/// else restores an offset.
class _ComeBackScroll extends ScrollController {
  _ComeBackScroll(this._offset) : super(keepScrollOffset: false);

  double _offset;

  @override
  double get initialScrollOffset => _offset;

  @override
  void attach(ScrollPosition position) {
    super.attach(position);
    _offset = 0;
  }
}

/// Where the queue stood as it last left the screen. Below the two-pane
/// width an entry takes the queue's place, and a window resized across
/// that width swaps one for the other, so the queue's own state goes each
/// time and the one drawn again comes back here.
class _QueuePlace {
  /// The filter and the listing (see [ReviewQueueState.listing]) the rows
  /// were drawn for. A queue drawn on another starts at its top.
  ReviewFilter? filter;
  int? listing;

  /// The cursor's entry, and the rows as last drawn, around which the
  /// cursor goes where its entry has left meanwhile.
  String? cursor;
  List<ReviewEntry> rows = const [];

  /// The scroll offset, with the viewport and the row extent it was drawn
  /// at. No viewport where no list was drawn.
  double offset = 0;
  double? viewport;
  double extent = _ReviewRow.extent;
}

/// Where the reviewer put the seam, in whole pixels; zero is "wherever
/// the layout puts it", which is what a fresh device reads and what the
/// double-tap reset writes back.
///
/// Per device, stored beside the sidebar's own fold rather than on the
/// account: a seam is a fact about the window it was dragged in, and the
/// screen clamps whatever comes back against the room it actually has.
class ReviewListWidth extends IntSetting {
  @override
  String get settingKey => ClientSettingKeys.reviewListWidth;

  @override
  int get defaultValue => 0;

  @override
  int get minValue => 0;

  /// A sanity ceiling rather than a layout bound, and deliberately past
  /// any panel a seam could be dragged across: [IntSetting.set] clamps
  /// writes as well as reads, so a bound near a real width would freeze
  /// the seam under a still-moving pointer on a wide enough screen. The
  /// screen bounds this against the room it actually has, every frame.
  @override
  int get maxValue => 32000;
}

final reviewListWidthProvider = NotifierProvider<ReviewListWidth, int>(
  ReviewListWidth.new,
);

/// The metadata review queue: filterable, cursor paged, keyboard-first.
/// j/k move (with an entry open, to the next entry), a/s/u decide, e
/// opens, Escape leaves. Long-press a row, press x or use the select
/// button for bulk decisions.
class ReviewScreen extends ConsumerStatefulWidget {
  const ReviewScreen({super.key, this.openEntryId});

  /// The entry drawn in the pane beside the list. Only ever set above
  /// sidebar width, where there is a pane to draw it in.
  final String? openEntryId;

  @override
  ConsumerState<ReviewScreen> createState() => _ReviewScreenState();
}

/// Every decision holds its entries' locks in [pendingActionsProvider],
/// shared with the pane: an entry's own (its keys) and a bulk one, which
/// also runs here, one at a time, keyed by [_bulkWork].
class _ReviewScreenState extends ConsumerState<ReviewScreen>
    with InFlight<ReviewScreen, String> {
  /// One height for every row, so keyboard selection can scroll by
  /// arithmetic instead of hunting for offscreen render objects: the one
  /// the last build measured for the text scale ([_ReviewRow.extentAt]),
  /// which the list and all of this state's row arithmetic read.
  var _rowExtent = _ReviewRow.extent;

  /// The list's own width once the pane is beside it.
  ///
  /// A third of the room, bounded, rather than a fixed 380: the pane is
  /// where the reading happens, so the majority goes to the submission
  /// somebody opened - which at the width this was reported at meant a
  /// queue of one-line rows holding 380 while the files under review
  /// had 343.
  ///
  /// A seam dragged by hand outranks that and is allowed past [listMax],
  /// as far as the entry's own floor: the default is a guess about what
  /// somebody wants, and a drag is not.
  ///
  /// [stored] is read in `build` and passed down rather than watched
  /// here: this runs from a `LayoutBuilder`, which builds during layout
  /// rather than during the build that owns this ref.
  ///
  /// [available] here and in [_listMax] is the room inside the side
  /// insets, and the widths are the list's own inside them.
  double _listWidth(double available, int stored) {
    final room = available - WaxSplitter.hitWidth;
    final wanted =
        _dragging ??
        (stored > 0
            ? stored.toDouble()
            : (room / 3).clamp(ReviewSurface.listMin, ReviewSurface.listMax));
    return wanted.clamp(ReviewSurface.listMin, _listMax(available));
  }

  /// Where a drag in flight has the seam, so the panes follow the
  /// pointer without a preference being written down per frame. Null
  /// outside a gesture, when the stored width is the answer again.
  double? _dragging;

  /// The widest the list may be drawn at this size, which is whatever
  /// leaves the entry its floor. Never below [ReviewSurface.listMin]:
  /// the surface only draws two panes above the threshold, and clamping
  /// to a smaller maximum than minimum throws.
  double _listMax(double available) =>
      (available - WaxSplitter.hitWidth - ReviewSurface.paneMin).clamp(
        ReviewSurface.listMin,
        double.infinity,
      );

  /// Started where the queue last left off ([_comeBack]).
  late final ScrollController _scroll;

  /// The surface's record of where the queue stood, none where the queue
  /// is drawn outside one.
  _QueuePlace? _place;

  /// The filter the list was last drawn on.
  ReviewFilter? _filter;

  /// The entry the keys act on, by id, found in the list as drawn each
  /// time it is read, so rows arriving or leaving never put another entry
  /// under it. With an entry open beside the list it is that entry, and
  /// stays on it once the pane closes. An entry opened in the list's
  /// place is where it comes back to. Null until a j or k, or an entry
  /// opened.
  String? _cursor;

  /// Multi-select mode with the checked entry ids.
  var _selecting = false;
  final _checked = <String>{};

  /// What the last bulk call left for its pane to decide, whose line says
  /// to open it: a tap opens one while select mode lasts, a long press
  /// still checks it. Cleared by the next toggle, check or bulk call.
  final _forPane = <String>{};

  /// Where back goes, and the router that goes there, held from the
  /// start: a decision can land after this screen has gone, and still has
  /// to be forgotten.
  WaxHistory? _history;
  GoRouter? _router;

  @override
  void initState() {
    super.initState();
    _history = ref.read(waxHistoryProvider);
    _router = GoRouter.maybeOf(context);
    _place = context.findAncestorStateOfType<_ReviewSurfaceState>()?._place;
    _scroll = _ComeBackScroll(_comeBack());
  }

  /// Notes where the queue stands as it leaves, while its list is still
  /// attached.
  @override
  void deactivate() {
    _leave();
    super.deactivate();
  }

  void _leave() {
    final place = _place;
    if (place == null) return;
    final position = _scroll.hasClients ? _scroll.position : null;
    final drawn = position != null && position.hasViewportDimension;
    place
      ..filter = _filter
      ..listing = _drawnListing
      ..cursor = _cursorId
      ..rows = _drawn
      ..offset = drawn ? position.pixels : 0
      ..viewport = drawn ? position.viewportDimension : null
      ..extent = _rowExtent;
  }

  /// Takes up where the queue last left off on the same filter and its
  /// listing unchanged: the cursor, moved off an entry decided meanwhile
  /// as [_syncCursor] moves it, and the scroll offset that puts its row
  /// where it was drawn, as [_keepPlace] would have. Answers that offset,
  /// or the top.
  double _comeBack() {
    final place = _place;
    final state = ref.read(reviewQueueProvider).value;
    final viewport = place?.viewport;
    if (place == null ||
        viewport == null ||
        state == null ||
        place.filter != ref.read(reviewFilterProvider) ||
        place.listing != state.listing) {
      return 0;
    }
    final entries = state.entries;
    final rows = entries.length + (state.loadingMore ? 1 : 0);
    final cursor = place.cursor;
    var was = -1;
    var now = -1;
    if (cursor != null) {
      _cursor = cursor;
      _aroundOf = cursor;
      _aroundIn = place.rows;
      final held = <String, int>{
        for (final (index, entry) in entries.indexed) entry.id: index,
      };
      final (after, before) = _around(cursor);
      was = place.rows.indexWhere((entry) => entry.id == cursor);
      now =
          [
            cursor,
            ...after,
            ...before,
          ].map((id) => held[id]).nonNulls.firstOrNull ??
          -1;
    }
    return _placed(
          was: was,
          now: now,
          rows: rows,
          pixels: place.offset,
          viewport: viewport,
          extent: place.extent,
        ) ??
        _clamped(
          place.offset,
          rows: rows,
          viewport: viewport,
          extent: place.extent,
        );
  }

  @override
  void dispose() {
    _scroll.dispose();
    super.dispose();
  }

  List<ReviewEntry> get _entries =>
      ref.read(reviewQueueProvider).value?.entries ?? const [];

  /// The cursor's entry: the one the pane shows, else the one the keys
  /// last moved to.
  String? get _cursorId => widget.openEntryId ?? _cursor;

  /// The cursor's row in the list as drawn, null where it holds none.
  ReviewEntry? get _cursorRow {
    final cursor = _cursorId;
    if (cursor == null) return null;
    return _entries.where((entry) => entry.id == cursor).firstOrNull;
  }

  /// j and k. With an entry open beside the list they open the next or
  /// previous one in its place, the pane's own move after a decision, so
  /// the keys act on what is shown and working down the queue is one
  /// visit. With none they move the cursor. Either way the row is
  /// scrolled into view, and more is read near the end.
  void _move(int delta) {
    final entries = _entries;
    if (entries.isEmpty) return;
    final index = _step(entries, delta);
    final target = entries[index].id;
    _ensureVisible(index);
    if (index >= entries.length - 3) {
      ref.read(reviewQueueProvider.notifier).loadMore();
    }
    final open = widget.openEntryId;
    if (open != null) {
      if (target != open) context.swap(WaxRoute.reviewEntry(target));
      return;
    }
    if (target != _cursor) setState(() => _cursor = target);
  }

  /// The row [delta] rows on from the cursor's in [entries]. From an
  /// entry the list does not hold (the pane open on one it dropped, or
  /// a filter excludes) the step goes from where that entry last stood:
  /// on to the nearest row the list still holds that way, else the
  /// nearest the other way. With no cursor, or one the list never held,
  /// it starts at the first row.
  int _step(List<ReviewEntry> entries, int delta) {
    final cursor = _cursorId;
    if (cursor == null) return 0;
    final at = entries.indexWhere((entry) => entry.id == cursor);
    if (at >= 0) return (at + delta).clamp(0, entries.length - 1);
    final held = <String, int>{
      for (final (index, entry) in entries.indexed) entry.id: index,
    };
    final (after, before) = _around(cursor);
    final ways = delta > 0 ? [...after, ...before] : [...before, ...after];
    for (final id in ways) {
      if (held[id] case final index?) return index;
    }
    return 0;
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
    // A jump: an animation's next tick would undo a [_keepPlace]
    // correction for rows arriving above meanwhile, and land the row
    // where the old list had it.
    _scroll.jumpTo(to.clamp(0, position.maxScrollExtent));
  }

  /// a, s and u. On the entry the pane shows each is the control it
  /// stands for there, by the rule the page form's keys read
  /// ([reviewKeyDecision]): `a` the pane's Approve with its picked
  /// answer, or why there is none, `u` the same with its unofficial switch
  /// on. Elsewhere they decide the
  /// cursor's row as it reads, after checks that answer in words and send
  /// nothing, or open the entry.
  Future<void> _decideSelected(String action) async {
    final open = widget.openEntryId;
    if (open != null) {
      // Decided and being moved off.
      if (_leaving == open) return;
      final args = reviewKeyDecision(ref, open, action);
      final detail = ref.read(reviewEntryProvider(open)).value;
      if (args == null || detail == null) {
        if (action == 'approve') answerNothingPicked(ref, context.l10n, open);
        return;
      }
      final mediaType = reviewDecisionMedium(
        ref,
        open,
        detail.origin,
        detail.mediaType,
        args.action,
      );
      return _send(open, action, args, mediaType);
    }
    final entry = _cursorRow;
    if (entry == null || entry.status != 'pending') return;
    final l10n = context.l10n;
    void refuse(String text) =>
        refuseReviewKey(ref, l10n, entry.id, entry.title, text);
    // The candidates it would approve belong to the search being
    // replaced. A skip or an unofficial release takes none of them.
    if (action == 'approve' && entry.identifying) {
      refuse(l10n.reviewApproveIdentifying);
      return;
    }
    // Opened, for the decision to be made where the duplicates, or the
    // album that has the song already, can be seen.
    if (_heldBack(entry, action) || _onAlbum(entry, action)) {
      _open(entry);
      return;
    }
    // Elsewhere `a` approves the best candidate, which an audiobook cannot
    // take: the server refuses a release for one.
    if (action == 'approve' &&
        reviewEntryMedium(ref, entry.id, entry.origin, entry.mediaType) ==
            MediaType.audiobook) {
      refuse(l10n.reviewApproveNotForAudiobook);
      return;
    }
    if (action == 'approve' && entry.best == null) {
      refuse(l10n.reviewApproveNoCandidate);
      return;
    }
    // No flag goes with `u`: the server files an unofficial release
    // under the suggested name wherever the entry offers one.
    final mediaType = reviewDecisionMedium(
      ref,
      entry.id,
      entry.origin,
      entry.mediaType,
      action,
    );
    return _send(entry.id, action, (
      action: action,
      candidateMbid: null,
      useSuggested: null,
    ), mediaType);
  }

  /// Sends one decision on [entryId] under its lock, keyed by the
  /// [action] the key asked for, which are the locks the pane's buttons
  /// take, and confirms it as the pane confirms its own. A refusal's
  /// Retry sends the same request again: by then the pane may show
  /// another entry and no longer hold this one's answer or medium.
  Future<void> _send(
    String entryId,
    String action,
    ReviewDecisionArgs args,
    MediaType? mediaType,
  ) => ref.read(pendingActionsProvider.notifier).runAll(
    [
      PendingAction.reviewEntry(entryId),
      PendingAction.reviewAction(entryId, action),
    ],
    () async {
      final l10n = context.l10n;
      final asked = _asked();
      final container = ProviderScope.containerOf(context, listen: false);
      final open = widget.openEntryId == entryId;
      // Read before the decision, which takes the row.
      final title =
          _entries.where((entry) => entry.id == entryId).firstOrNull?.title ??
          (open ? ref.read(reviewEntryProvider(entryId)).value?.title : null);
      try {
        final decided = await ref
            .read(reviewQueueProvider.notifier)
            .decide(
              entryId,
              args.action,
              candidateMbid: args.candidateMbid,
              mediaType: mediaType,
              useSuggested: args.useSuggested,
            );
        showReviewDecided(container, l10n, entryId, decided, asked: asked);
        _release({entryId});
        // A key on the entry the pane shows moves the pane as its buttons
        // do, the pane having come to that entry meanwhile included.
        if (open || widget.openEntryId == entryId) {
          unawaited(_follow(entryId));
          return;
        }
        forgetDecided(_history, [entryId]);
      } on WaxDeckApiException catch (e) {
        // A `conflict` names the file the library cannot take, which the
        // table's "something changed first" would hide.
        showRefusal(
          asked,
          l10n,
          entrySaid(l10n, title, explainRefusal(l10n, e)),
          about: NotificationKind.reviewQueue,
          location: WaxRoute.reviewEntry(entryId),
          refused: {entryId: e.code},
          mounted: () => mounted,
          retry: (_) => _send(entryId, action, args, mediaType),
          channel: ShellChannel.review,
          subject: entryId,
          problem: true,
          interrupts: true,
        );
      }
    },
  );

  /// Whether the list leaves [action] on [entry] to its pane: the pane
  /// offers no answer to pick where every file is a copy of the library's
  /// own audio, and a row only knows that some matched.
  static bool _heldBack(ReviewEntry entry, String action) =>
      entry.status == 'pending' &&
      entry.duplicateCount > 0 &&
      const {'approve', 'unofficial'}.contains(action);

  /// Whether [action] would put [entry]'s song a second time on an album
  /// the library has, which the list leaves to its pane too.
  static bool _onAlbum(ReviewEntry entry, String action) =>
      action == 'approve' &&
      entry.status == 'pending' &&
      (entry.best?.inLibrary?.heldTracks ?? 0) > 0;

  /// Whether a bulk [action] leaves [entry] to its pane for its medium: a
  /// bulk call carries none, so an entry the pane switched away from its
  /// own is decided there, and a bulk approve sends a release, which an
  /// audiobook cannot take.
  bool _bulkMediumHeld(ReviewEntry entry, String action) {
    if (entry.status != 'pending') return false;
    final medium = reviewDecisionMedium(
      ref,
      entry.id,
      entry.origin,
      entry.mediaType,
      action,
    );
    if (medium == null) return false;
    return medium != entry.mediaType ||
        (action == 'approve' && medium == MediaType.audiobook);
  }

  /// Why a bulk [action] leaves [entry] undecided, if it does, the first
  /// reason that applies: an approve takes the best candidate, which an
  /// entry still being identified has from the search being replaced and
  /// an entry with none does not have. A bulk as-is or skip uses no
  /// candidate.
  _BulkHold? _bulkHold(ReviewEntry entry, String action) {
    if (entry.status != 'pending') return null;
    final approve = action == 'approve';
    if (approve && entry.identifying) return _BulkHold.identifying;
    if (_heldBack(entry, action)) return _BulkHold.duplicates;
    if (_bulkMediumHeld(entry, action)) return _BulkHold.medium;
    if (_onAlbum(entry, action)) return _BulkHold.onAlbum;
    if (approve && entry.best == null) return _BulkHold.noCandidate;
    return null;
  }

  /// What a load of more rows is about.
  static const _listing = 'review';

  /// The in-flight key of a bulk [action], apart from every entry id.
  static String _bulkWork(String action) => 'bulk-$action';

  /// Decides the checked rows, or [only] those of them (a Retry's), that
  /// the list shows: a checked entry it does not (on another filter, or
  /// past the rows a read brought back) is neither sent nor counted.
  Future<void> _decideBulk(String action, [List<String>? only]) {
    final shown = {for (final entry in _entries) entry.id};
    final chosen = [
      for (final id in only ?? _checked)
        if (shown.contains(id)) id,
    ];
    if (chosen.isEmpty) return Future.value();
    return runAs(_bulkWork(action), () => _sendBulk(action, chosen));
  }

  Future<void> _sendBulk(String action, List<String> chosen) {
    _forPane.clear();
    // What a bulk call cannot decide stays undecided here, and is counted
    // by its reason, each entry once.
    final holds = {
      for (final entry in _entries) entry.id: ?_bulkHold(entry, action),
    };
    final ids = [
      for (final id in chosen)
        if (!holds.containsKey(id)) id,
    ];
    final held = <_BulkHold, int>{};
    final toPane = <String>{};
    for (final id in chosen) {
      if (holds[id] case final hold?) {
        held[hold] = (held[hold] ?? 0) + 1;
        if (hold.forPane) toPane.add(id);
      }
    }
    // Every entry it sends, or none: one whose own decision is out holds
    // the whole bulk back rather than going twice.
    return ref.read(pendingActionsProvider.notifier).runAll(
      [for (final id in ids) PendingAction.reviewEntry(id)],
      () => _sendClaimed(
        action,
        ids,
        held,
        holds.keys.where(chosen.contains),
        toPane,
      ),
    );
  }

  /// The queue as where a decision is asked from: beside it the pane goes
  /// from entry to entry, each a location of its own.
  AskedFrom _asked() => AskedFrom.of(context, within: WaxRoute.review);

  /// Sends [ids] and says how it went, [held] counting the entries held
  /// back, by the reason each is, [heldIds] those entries, [toPane] the ones
  /// held for their pane. What took is good news, with an Undo for what of
  /// it can be taken back, and how many that is where it is not all. What was
  /// refused or held back is one problem after it. What an entry that took
  /// was warned of is another, which loses its line once that is undone. Each
  /// is on a channel of its own, so that none cuts another's bar.
  Future<void> _sendClaimed(
    String action,
    List<String> ids,
    Map<_BulkHold, int> held,
    Iterable<String> heldIds,
    Set<String> toPane,
  ) async {
    final l10n = context.l10n;
    final asked = _asked();
    final container = ProviderScope.containerOf(context, listen: false);
    final shown = widget.openEntryId;
    // Read before the rows go: each line said of an entry names it.
    final titles = {for (final entry in _entries) entry.id: entry.title};
    final takesOut = {
      for (final entry in _entries)
        if (entry.kind == 'import' && action != 'skip') entry.id,
    };
    String of(String id, String said) => entrySaid(l10n, titles[id], said);
    try {
      final outcomes = ids.isEmpty
          ? const <ReviewBulkOutcome>[]
          : await ref
                .read(reviewQueueProvider.notifier)
                .decideBulk(ids, action);
      // Worded as the single decide words them.
      final failed = {
        for (final o in outcomes)
          if (!o.ok)
            o: explainRefusal(
              l10n,
              WaxDeckApiException(
                code: o.code ?? '',
                message: o.error ?? '',
                params: o.params,
              ),
            ),
      };
      final took = {
        for (final o in outcomes)
          if (o.ok) o.entryId,
      };
      // Decided at last, so what was said of an earlier try is settled.
      for (final id in took) {
        settleReviewEntry(asked, id);
      }
      final back = [
        for (final o in outcomes)
          if (o.ok && o.revertible) o.entryId,
      ];
      if (took.isNotEmpty) {
        asked.say(
          [
            reviewDecidedText(l10n, took.length, [
              for (final o in outcomes)
                for (final note in o.notes) of(o.entryId, note),
            ]),
            if (back.isNotEmpty && back.length < took.length)
              l10n.reviewBulkUndoes(back.length),
          ].join('\n'),
          about: NotificationKind.reviewQueue,
          channel: ShellChannel.review,
          subject: took.first,
          actionLabel: back.isEmpty ? null : l10n.reviewUndo,
          onAction: back.isEmpty
              ? null
              : () => unawaited(
                  undoReviewBulk(
                    container,
                    l10n,
                    back,
                    asked,
                    titles: titles,
                    takesOut: takesOut,
                    confirmed: took.first,
                  ),
                ),
          // As a single decision's, whose undo is no use late.
          interrupts: back.isNotEmpty,
        );
      }
      final short = <String>{
        for (final o in outcomes)
          if (!o.ok) o.entryId,
        ...heldIds,
      };
      if (short.isNotEmpty) {
        final reasons = {...failed.values}..remove('');
        showRefusal(
          asked,
          l10n,
          [
            if (failed.isNotEmpty) l10n.reviewBulkFailed(failed.length),
            // Said where the failures say one thing: the one entry that
            // failed, or a busy catalog behind all of them.
            if (reasons.length == 1) reasons.single,
            for (final hold in _BulkHold.values)
              if (held[hold] case final count?)
                switch (hold) {
                  _BulkHold.identifying => l10n.reviewBulkHeldIdentifying(
                    count,
                  ),
                  _BulkHold.duplicates => l10n.reviewBulkHeldDuplicates(count),
                  _BulkHold.onAlbum => l10n.reviewBulkHeldOnAlbum(count),
                  _BulkHold.medium => l10n.reviewBulkHeldMedium(count),
                  _BulkHold.noCandidate => l10n.reviewBulkHeldNoCandidate(
                    count,
                  ),
                },
          ].join('\n'),
          names: {
            for (final id in heldIds) id: titles[id] ?? l10n.reviewUntitled,
            for (final o in outcomes)
              if (failed[o] case final reason?)
                o.entryId: of(o.entryId, reason),
          },
          about: NotificationKind.reviewQueue,
          channel: ShellChannel.reviewBulk,
          subject: short.first,
          alsoSubjects: short.skip(1).toList(),
          problem: true,
          refused: {for (final o in failed.keys) o.entryId: o.code},
          mounted: () => mounted,
          retry: (again) => _decideBulk(action, again),
        );
      }
      final warned = {
        for (final o in outcomes)
          if (o.ok && o.warnings.isNotEmpty)
            o.entryId: [
              for (final warning in o.warnings) of(o.entryId, warning),
            ].join('\n'),
      };
      if (warned.isNotEmpty) {
        final one = outcomes.fold(0, (sum, o) => sum + o.warnings.length) == 1;
        asked.failed(
          one ? warned.values.single : l10n.reviewBulkWarned,
          about: NotificationKind.reviewQueue,
          channel: ShellChannel.reviewWarnings,
          subject: warned.keys.first,
          alsoSubjects: warned.keys.skip(1).toList(),
          names: one ? const <String, String>{} : warned,
        );
      }
      // The pane leaves an entry the bulk took, for one it did not: the
      // one it shows now, which may not be the one it showed at the send.
      // With this screen gone, the one it showed is what is left of it.
      final open = mounted ? widget.openEntryId : shown;
      if (open != null && took.contains(open)) {
        unawaited(_follow(open, gone: took));
      } else {
        forgetDecided(_history, took);
      }
      // What it decided leaves the selection with its row, and so does
      // what it left for a pane to decide, whose line says to open it: a
      // tap opens it, select mode or not. What a later bulk can still
      // take, a failure or an entry still identifying, stays checked and
      // keeps select mode on.
      _forPane.addAll(toPane);
      _release({...took, ...toPane});
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.reviewQueue,
        channel: ShellChannel.reviewBulk,
        subject: ids.first,
        alsoSubjects: ids.skip(1).toList(),
        names: {for (final id in ids) id: titles[id] ?? l10n.reviewUntitled},
      );
    }
  }

  void _openSelected() {
    if (_cursorRow case final entry?) _open(entry);
  }

  /// Opens [entry], which the cursor goes to: beside the list it is the
  /// open entry, and in place of the list the place it comes back to.
  void _open(ReviewEntry entry) {
    _cursor = entry.id;
    context.go(WaxRoute.reviewEntry(entry.id));
  }

  void _escape() {
    if (_selecting) {
      setState(() {
        _selecting = false;
        _checked.clear();
      });
      return;
    }
    // One page spans both locations, so leaving the entry is a move
    // rather than a pop.
    if (widget.openEntryId != null) context.go(WaxRoute.review);
  }

  void _toggleChecked(ReviewEntry entry) {
    setState(() {
      _forPane.clear();
      if (!_checked.add(entry.id)) _checked.remove(entry.id);
    });
  }

  /// Checks [entry] and starts selecting, as a long press does.
  void _startSelecting(ReviewEntry entry) => setState(() {
    _forPane.clear();
    _selecting = true;
    _checked.add(entry.id);
  });

  /// x: checks or unchecks the cursor's row, selecting from it when
  /// nothing is selected yet.
  void _checkCursor() {
    final entry = _cursorRow;
    if (entry == null) return;
    _selecting ? _toggleChecked(entry) : _startSelecting(entry);
  }

  /// Ctrl or Cmd with A while selecting: every row loaded.
  void _checkAll() => setState(() {
    _forPane.clear();
    _checked.addAll([for (final e in _entries) e.id]);
  });

  /// Takes [ids], decided or gone from the queue, out of the selection,
  /// ending select mode where that empties it. A selection holding none of
  /// them is left alone: by then it may be somebody's next one.
  void _release(Set<String> ids) {
    if (!mounted || !_checked.any(ids.contains)) return;
    setState(() => _uncheck(ids));
  }

  void _uncheck(Set<String> ids) {
    _checked.removeAll(ids);
    if (_checked.isEmpty) _selecting = false;
  }

  /// Keeps the selection to the queue as [state] is about to be drawn: a
  /// checked entry the listing no longer holds was decided, here or
  /// elsewhere, and leaves the selection. The queue's order never moves
  /// an entry, so one missing before the last row both draws hold would
  /// have been read again. Past that row the read may simply have stopped
  /// short, and rows of another listing (another filter) say nothing: a
  /// checked entry there stays checked, undrawn.
  void _syncChecked(ReviewQueueState? state) {
    if (state == null ||
        _checked.isEmpty ||
        identical(state.entries, _drawn) ||
        state.listing != _drawnListing) {
      return;
    }
    final held = {for (final entry in state.entries) entry.id};
    final reach = state.hasMore
        ? _drawn.lastIndexWhere((entry) => held.contains(entry.id))
        : _drawn.length - 1;
    final gone = {
      for (final entry in _drawn.take(reach + 1))
        if (!held.contains(entry.id)) entry.id,
    };
    if (_checked.any(gone.contains)) _uncheck(gone);
  }

  /// The entry [_aroundIn] was last drawn holding.
  String? _aroundOf;

  /// The list as last drawn holding the cursor's entry, around which the
  /// cursor goes once that entry leaves the list, and the pane once its
  /// entry is decided (see [_around]). Kept from every draw rather than
  /// taken as a decision starts, because the pane's buttons decide
  /// without this screen, and left alone once the entry drops out, which
  /// is the decision landing.
  List<ReviewEntry> _aroundIn = const [];

  /// The list as last drawn, its listing, and the cursor there, for the
  /// place of the cursor's row and what is checked.
  List<ReviewEntry> _drawn = const [];
  int? _drawnListing;
  String? _drawnCursor;

  /// Brings the cursor to [state]'s rows, the list about to be drawn:
  /// onto the entry the pane shows, and off an entry the list no longer
  /// holds onto the row that took its place, the nearest after it, else
  /// before. With the pane open it stays on the pane's entry wherever that
  /// is, so the keys never act on another entry than the pane shows. Its
  /// row on screen keeps its place there while rows arrive or leave above
  /// it.
  void _syncCursor(ReviewQueueState? state) {
    final entries = state?.entries ?? const <ReviewEntry>[];
    int indexOf(String? id) =>
        id == null ? -1 : entries.indexWhere((entry) => entry.id == id);
    final open = widget.openEntryId;
    if (open != null) _cursor = open;
    var at = indexOf(_cursor);
    if (_cursor case final gone? when at < 0 && open == null) {
      final ids = {for (final entry in entries) entry.id};
      final (after, before) = _around(gone);
      _cursor = [...after, ...before].where(ids.contains).firstOrNull;
      at = indexOf(_cursor);
    }
    // Rows of another listing (another filter, another account) start at
    // its top. Else the row drawn under the cursor, or the one that took
    // its place as it left: a cursor moved by a key or a tap is scrolled
    // to instead.
    final listing = state?.listing;
    final drawn = _drawnCursor;
    if (listing != null && _drawnListing != null && listing != _drawnListing) {
      _toTop();
    } else if (state != null && entries.isEmpty) {
      // Emptied with pages left: the next page starts at the top.
      _toTop();
    } else if (!identical(entries, _drawn) &&
        drawn != null &&
        (drawn == _cursor || indexOf(drawn) < 0)) {
      _keepPlace(
        _drawn.indexWhere((entry) => entry.id == drawn),
        at,
        rows: entries.length + ((state?.loadingMore ?? false) ? 1 : 0),
      );
    }
    _drawn = entries;
    _drawnListing = listing;
    _drawnCursor = _cursor;
    if (at >= 0) {
      _aroundOf = _cursor;
      _aroundIn = entries;
    } else if (_cursor != _aroundOf) {
      _aroundOf = _cursor;
      _aroundIn = const [];
    }
  }

  /// Holds the cursor's row, last drawn at [was] and now at [now] of
  /// [rows], where it stood on screen: rows arriving or leaving above it
  /// would slide it along, and keys pressed as it slides out of view would
  /// decide what cannot be seen. Whole rows, the extent being fixed, and
  /// as far as the list scrolls. Corrected before the list is laid out,
  /// so no frame draws it moved. A row off screen moves with the rest.
  void _keepPlace(int was, int now, {required int rows}) {
    if (was == now || !_scroll.hasClients) return;
    final position = _scroll.position;
    if (!position.hasPixels || !position.hasViewportDimension) return;
    final placed = _placed(
      was: was,
      now: now,
      rows: rows,
      pixels: position.pixels,
      viewport: position.viewportDimension,
      extent: _rowExtent,
    );
    if (placed != null) position.correctPixels(placed);
  }

  /// Puts the list at its top, corrected before it is laid out as
  /// [_keepPlace] corrects it.
  void _toTop() {
    if (!_scroll.hasClients) return;
    final position = _scroll.position;
    if (position.hasPixels && position.pixels != 0) position.correctPixels(0);
  }

  /// The scroll offset that holds the cursor's row where it stood on
  /// screen, drawn at [was] with the list at [pixels] in a [viewport] and
  /// now at [now] of [rows]: moved by whole rows of [extent], as far as
  /// the list scrolls. Null for a row that was off screen or is not in
  /// both lists, which moves with the rest.
  static double? _placed({
    required int was,
    required int now,
    required int rows,
    required double pixels,
    required double viewport,
    required double extent,
  }) {
    if (was < 0 || now < 0) return null;
    final top = was * extent;
    if (top >= pixels + viewport || top + extent <= pixels) return null;
    return _clamped(
      pixels + (now - was) * extent,
      rows: rows,
      viewport: viewport,
      extent: extent,
    );
  }

  /// [pixels] within the scroll range of [rows] rows of [extent] in a
  /// [viewport].
  static double _clamped(
    double pixels, {
    required int rows,
    required double viewport,
    required double extent,
  }) => pixels.clamp(0.0, math.max(0.0, rows * extent - viewport));

  /// The rows around [entryId] in [_aroundIn], nearest first each way:
  /// those after it, and those before. None where the list last drawn
  /// holding it is not there.
  (List<String>, List<String>) _around(String entryId) {
    final entries = _aroundOf == entryId ? _aroundIn : const <ReviewEntry>[];
    final at = entries.indexWhere((entry) => entry.id == entryId);
    if (at < 0) return (const <String>[], const <String>[]);
    return (
      [for (var i = at + 1; i < entries.length; i++) entries[i].id],
      [for (var i = at - 1; i >= 0; i--) entries[i].id],
    );
  }

  /// The entry the pane is moving off, decided here: the keys take
  /// nothing on it, and its Revert, drawn while the move lands, is the
  /// confirmation's undo. Held until the pane is drawn on another entry
  /// ([didUpdateWidget]): a key pressed before that frame would otherwise
  /// find the entry's lock free and its detail still pending.
  String? _leaving;

  @override
  void didUpdateWidget(ReviewScreen oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (_leaving != null && widget.openEntryId != _leaving) _leaving = null;
  }

  /// Moves the pane off [decided], decided here, at once: to the nearest
  /// row around it that the list still holds, after it, else before, else
  /// to the bare queue. Never onto [gone], what the same decision also
  /// took, and not at all when the pane has moved meanwhile. The decided
  /// rows have left the list already, and the read that reconciles it
  /// goes on without the pane waiting.
  Future<void> _follow(String decided, {Set<String> gone = const {}}) async {
    if (!mounted || widget.openEntryId != decided) {
      return _offScreen(decided, gone);
    }
    final ids = {for (final entry in _entries) entry.id}
      ..remove(decided)
      ..removeAll(gone);
    final (after, before) = _around(decided);
    final next = [...after, ...before].where(ids.contains).firstOrNull;
    setState(() => _leaving = decided);
    var moved = false;
    try {
      moved = await leaveDecided(
        context,
        decided,
        next == null ? WaxRoute.review : WaxRoute.reviewEntry(next),
        inPlace: next != null,
        alsoDecided: gone,
      );
    } finally {
      if (!moved && mounted && _leaving == decided) {
        setState(() => _leaving = null);
      }
    }
  }

  /// Forgets [decided] and [gone], for a pane no longer on [decided]. Where
  /// this screen has gone and what took its place still shows [decided] (a
  /// window narrowed to one pane), that leaves it for the queue, as a
  /// decision made there would.
  Future<void> _offScreen(String decided, Set<String> gone) async {
    final host = mounted
        ? null
        : _router?.routerDelegate.navigatorKey.currentContext;
    if (host == null) {
      forgetDecided(_history, {decided, ...gone});
      return;
    }
    await leaveDecided(host, decided, WaxRoute.review, alsoDecided: gone);
  }

  @override
  Widget build(BuildContext context) {
    final sizeClass = WaxSizeClass.of(context);
    final queue = ref.watch(reviewQueueProvider);
    final seamAt = ref.watch(reviewListWidthProvider);
    final pending = ref.watch(pendingActionsProvider);
    final l10n = context.l10n;
    _rowExtent = _ReviewRow.extentAt(MediaQuery.textScalerOf(context));
    _filter = ref.read(reviewFilterProvider);
    _syncChecked(queue.value);
    _syncCursor(queue.value);
    // What a bulk call would send: the checked rows the list shows.
    final checked = [
      for (final entry in queue.value?.entries ?? const <ReviewEntry>[])
        if (_checked.contains(entry.id)) entry.id,
    ];
    // Surface a failed "load more": the queue keeps its rows, so the
    // failure is otherwise invisible. Firing on the flag's rising edge
    // shows one notice per failure, and scrolling again retries.
    ref.listen(reviewQueueProvider, (prev, next) {
      final failedNow = next.value?.loadError ?? false;
      final failedBefore = prev?.value?.loadError ?? false;
      final messenger = ref.read(shellMessengerProvider);
      if (failedNow && !failedBefore) {
        messenger.problem(
          l10n.reviewLoadMoreFailed,
          about: NotificationKind.reviewQueue,
          channel: ShellChannel.listing,
          subject: _listing,
        );
      } else if ((prev?.value?.loadingMore ?? false) &&
          !(next.value?.loadingMore ?? true)) {
        messenger.withdraw(ShellChannel.listing, _listing);
      }
    });
    final page = AppShortcuts(
      bindings: {
        const SingleActivator(LogicalKeyboardKey.keyJ): () => _move(1),
        const SingleActivator(LogicalKeyboardKey.arrowDown): () => _move(1),
        const SingleActivator(LogicalKeyboardKey.keyK): () => _move(-1),
        const SingleActivator(LogicalKeyboardKey.arrowUp): () => _move(-1),
        const SingleActivator(LogicalKeyboardKey.keyA): () =>
            _decideSelected('approve'),
        const SingleActivator(LogicalKeyboardKey.keyS): () =>
            _decideSelected('skip'),
        const SingleActivator(LogicalKeyboardKey.keyU): () =>
            _decideSelected('unofficial'),
        const SingleActivator(LogicalKeyboardKey.keyE): _openSelected,
        const SingleActivator(LogicalKeyboardKey.keyX): _checkCursor,
        // Both chords, as the app's other chords are bound, and only while
        // selecting: elsewhere the key is left to whoever else takes it.
        if (_selecting) ...{
          const SingleActivator(LogicalKeyboardKey.keyA, control: true):
              _checkAll,
          const SingleActivator(LogicalKeyboardKey.keyA, meta: true): _checkAll,
        },
        const SingleActivator(LogicalKeyboardKey.escape): _escape,
        // Rows of the entry the pane shows, as on its own page.
        ...reviewRowKeys(ref, () => widget.openEntryId),
      },
      child: WaxScaffold(
        title: l10n.reviewTitle,
        largeTitle: false,
        semanticsId: SemanticsIds.adminReview,
        onBack: () => context.back(),
        backSemanticsId: SemanticsIds.navBack,
        actions: <Widget>[
          const _MatchingModeMenu(),
          WaxIconButton(
            glyph: _selecting ? WaxIcons.close : WaxIcons.check,
            label: _selecting ? l10n.reviewSelectLeave : l10n.reviewSelectEnter,
            active: _selecting,
            semanticsId: SemanticsIds.reviewSelectToggle,
            onPressed: () => setState(() {
              _forPane.clear();
              _selecting = !_selecting;
              if (!_selecting) _checked.clear();
            }),
          ),
        ],
        // The page's own foot bar, so the fill above it is handed none of
        // the bottom inset. A message rests above it, off its buttons.
        bottom: _selecting
            ? ShellMessageClearance(
                child: _BulkBar(
                  count: checked.length,
                  // Held while any entry it would send has a decision out,
                  // its own included.
                  busy:
                      busy ||
                      checked.any(
                        (id) => pending.contains(PendingAction.reviewEntry(id)),
                      ),
                  busyBy: (action) => busyBy(_bulkWork(action)),
                  onDecide: _decideBulk,
                ),
              )
            : null,
        // A fill, not a body: the list needs a bounded height and a scroll
        // position of its own for j/k to move by arithmetic. Each part
        // takes the window's insets on the edges it stands against: the
        // chips both sides, the list its start and foot and, alone, its
        // end, the pane its end and foot.
        fill: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: <Widget>[
            SafeArea(
              top: false,
              bottom: false,
              child: Padding(
                padding: EdgeInsets.symmetric(
                  horizontal: sizeClass.gutter.left,
                  vertical: WaxSpace.s8,
                ),
                child: const _FilterChips(),
              ),
            ),
            Expanded(
              // One position in the tree either way: moving the list
              // rebuilds its Scrollable, and a fresh scroll position
              // starts at the top.
              child: LayoutBuilder(
                builder: (context, constraints) {
                  // The floors hold for what the queue and the entry get
                  // once each has taken the side inset it stands against.
                  final insets = MediaQuery.paddingOf(context);
                  final room = constraints.maxWidth - insets.horizontal;
                  final seam = _listWidth(room, seamAt);
                  return Row(
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: <Widget>[
                      SizedBox(
                        width: widget.openEntryId == null
                            ? constraints.maxWidth
                            : seam +
                                  (Directionality.of(context) ==
                                          TextDirection.rtl
                                      ? insets.right
                                      : insets.left),
                        child: WaxInsetsTaken(
                          end: widget.openEntryId != null,
                          child: SafeArea(top: false, child: _queue(sizeClass)),
                        ),
                      ),
                      if (widget.openEntryId case final open?) ...<Widget>[
                        // The seam only exists where there are two panes,
                        // which is also why there is none on a phone: below
                        // the threshold the entry takes the screen and there
                        // is nothing to divide.
                        SafeArea(
                          top: false,
                          left: false,
                          right: false,
                          child: WaxSplitter(
                            position: seam,
                            min: ReviewSurface.listMin,
                            max: _listMax(room),
                            semanticsId: SemanticsIds.reviewSplitter,
                            onChanged: (width) =>
                                setState(() => _dragging = width),
                            onSettled: (width) {
                              setState(() => _dragging = null);
                              ref
                                  .read(reviewListWidthProvider.notifier)
                                  .set(width.round());
                            },
                            onReset: () {
                              setState(() => _dragging = null);
                              ref.read(reviewListWidthProvider.notifier).set(0);
                            },
                          ),
                        ),
                        Expanded(
                          child: WaxInsetsTaken(
                            start: true,
                            child: _pane(open),
                          ),
                        ),
                      ],
                    ],
                  );
                },
              ),
            ),
          ],
        ),
      ),
    );
    // With an entry beside the list, messages rest over the entry, whose
    // decisions they mostly confirm, clear of its decision bar: drawn
    // across both they would lie over the queue's rows. The list's width
    // is the one the panes are drawn at, so this follows the seam. A panel
    // over the entry can leave too little of it to read one in.
    return LayoutBuilder(
      builder: (context, constraints) {
        final insets = MediaQuery.paddingOf(context);
        final rtl = Directionality.of(context) == TextDirection.rtl;
        final entry =
            (rtl ? insets.right : insets.left) +
            _listWidth(constraints.maxWidth - insets.horizontal, seamAt) +
            WaxSplitter.hitWidth;
        final left = constraints.maxWidth - entry - WaxPanelCover.of(context);
        return ShellMessageMargin(
          start: widget.openEntryId == null || left < ShellMessageMargin.least
              ? 0
              : entry,
          child: page,
        );
      },
    );
  }

  Widget _pane(String entryId) {
    return Semantics(
      identifier: SemanticsIds.reviewPane,
      container: true,
      child: ReviewEntryView(
        key: ValueKey(entryId),
        entryId: entryId,
        onClose: () => context.go(WaxRoute.review),
        onDecided: () {
          _release({entryId});
          unawaited(_follow(entryId));
        },
        leaving: _leaving == entryId,
      ),
    );
  }

  Widget _queue(WaxSizeClass sizeClass) {
    final queue = ref.watch(reviewQueueProvider);
    // Rows first, whatever the load state: every decision invalidates
    // the queue, and flashing 200 rows to a skeleton would lose the
    // scroll position the pane exists to preserve.
    final rows = queue.value;
    if (rows != null) return _list(rows, sizeClass);
    return switch (queue) {
      // hasError rather than AsyncError: Riverpod retries a failed fetch
      // on its own, and a retry in flight is an AsyncLoading still
      // carrying the failure it is retrying. Matching the settled state
      // alone drops the error card to a skeleton for as long as the
      // fetch keeps failing, which is exactly when it must not.
      AsyncValue(hasError: true) => Padding(
        padding: sizeClass.gutter,
        child: AsyncFailureCard.from(
          queue,
          title: context.l10n.reviewLoadError,
          onRetry: () => ref.invalidate(reviewQueueProvider),
        ),
      ),
      _ => const SkeletonShapes(shape: SkeletonShape.list),
    };
  }

  /// The emptied rows a next page was last asked for, so each emptying
  /// asks once: a page that fails leaves the rows to the read that
  /// reconciles them, which asks again by itself.
  List<ReviewEntry>? _emptiedAsked;

  Widget _list(ReviewQueueState state, WaxSizeClass sizeClass) {
    // Rows a decision emptied with pages left draw the loading row while
    // the next page is read: the queue is not empty.
    final emptied = state.entries.isEmpty;
    if (emptied && state.hasMore && !identical(state.entries, _emptiedAsked)) {
      _emptiedAsked = state.entries;
      // After the frame: a read started in a build would change the
      // provider the build watches.
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted) {
          unawaited(ref.read(reviewQueueProvider.notifier).loadPastEmptied());
        }
      });
    }
    if (emptied && !state.hasMore) {
      return Padding(
        padding: sizeClass.gutter,
        child: EmptyState(
          glyph: WaxIcons.check,
          title: context.l10n.reviewEmptyTitle,
          message: context.l10n.reviewEmptyMessage,
        ),
      );
    }
    final store = ref.watch(artworkStoreProvider);
    return NotificationListener<ScrollNotification>(
      onNotification: (notification) {
        final metrics = notification.metrics;
        if (metrics.pixels >= metrics.maxScrollExtent - 400) {
          ref.read(reviewQueueProvider.notifier).loadMore();
        }
        return false;
      },
      child: ListView.builder(
        controller: _scroll,
        itemExtent: _rowExtent,
        itemCount:
            state.entries.length + (state.loadingMore || emptied ? 1 : 0),
        findChildIndexCallback: indexByKey(state.entries, _reviewKey),
        itemBuilder: (context, index) {
          if (index >= state.entries.length) {
            return const SkeletonShapes(shape: SkeletonShape.list, count: 1);
          }
          final entry = state.entries[index];
          return _ReviewRow(
            key: _reviewKey(entry),
            entry: entry,
            artwork: store.source(entry.artUrl),
            selected: entry.id == _cursorId,
            open: entry.id == widget.openEntryId,
            selecting: _selecting,
            checked: _checked.contains(entry.id),
            onTap: () => _selecting && !_forPane.contains(entry.id)
                ? _toggleChecked(entry)
                : _open(entry),
            onLongPress: () => _startSelecting(entry),
          );
        },
      ),
    );
  }
}

/// The bulk decision bar, along the page's foot while selecting, under
/// the queue and any pane beside it: it decides the checked rows, and the
/// pane keeps its own decision bar, standing on this one, for the entry
/// it shows.
class _BulkBar extends StatelessWidget {
  const _BulkBar({
    required this.count,
    required this.busy,
    required this.busyBy,
    required this.onDecide,
  });

  final int count;

  /// Whether a decision holds the selection (none takes a press), and
  /// whether it is this bar's [action], which draws busy.
  final bool busy;
  final bool Function(String action) busyBy;
  final void Function(String action) onDecide;

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    // On the page's foot: its surface runs under the insets there, its
    // contents keep clear of them.
    return ColoredBox(
      color: colors.surface2,
      child: SafeArea(
        top: false,
        child: Padding(
          padding: const EdgeInsets.symmetric(
            horizontal: WaxSpace.s16,
            vertical: WaxSpace.s8,
          ),
          // The count at the start and the buttons at the end where they
          // fit on one line. On a phone they do not, in Spanish or at
          // larger text, so the buttons take a line of their own, and
          // wrap within it where even that is short.
          child: SizedBox(
            width: double.infinity,
            child: Wrap(
              alignment: WrapAlignment.spaceBetween,
              crossAxisAlignment: WrapCrossAlignment.center,
              runSpacing: WaxSpace.s4,
              children: <Widget>[
                Text(
                  context.l10n.reviewSelectedCount(count),
                  style: WaxType.label.copyWith(color: colors.textSecondary),
                ),
                Wrap(
                  alignment: WrapAlignment.end,
                  crossAxisAlignment: WrapCrossAlignment.center,
                  children: <Widget>[
                    WaxButton(
                      label: context.l10n.reviewActionApprove,
                      kind: WaxButtonKind.text,
                      semanticsId: SemanticsIds.reviewBulkApprove,
                      busy: busyBy('approve'),
                      onPressed: busy ? null : () => onDecide('approve'),
                    ),
                    WaxButton(
                      label: context.l10n.reviewActionAsIs,
                      kind: WaxButtonKind.text,
                      semanticsId: SemanticsIds.reviewBulkAsIs,
                      busy: busyBy('as-is'),
                      onPressed: busy ? null : () => onDecide('as-is'),
                    ),
                    WaxButton(
                      label: context.l10n.reviewActionSkip,
                      kind: WaxButtonKind.text,
                      semanticsId: SemanticsIds.reviewBulkSkip,
                      busy: busyBy('skip'),
                      onPressed: busy ? null : () => onDecide('skip'),
                    ),
                  ],
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

/// The per-library matching mode, admin only. It stays here as well as
/// on the libraries table: this is where somebody notices a library is
/// asking too much, and another page would lose the thought.
class _MatchingModeMenu extends ConsumerWidget {
  const _MatchingModeMenu();

  static const _modes = ['auto', 'review', 'off'];

  /// The singles toggle rides the mode rows: not a mode (it composes
  /// with `auto`), so it carries its own action sentinel.
  static const _singlesAction = 'singles';

  /// The client's word for a mode, with the wire value as the last
  /// resort - the shape every other open vocabulary here keeps, so a
  /// mode a newer server invents draws as itself.
  static String _modeLabel(AppLocalizations l10n, String mode) =>
      switch (mode) {
        'auto' => l10n.reviewMatchingAuto,
        'review' => l10n.reviewMatchingReview,
        'off' => l10n.reviewMatchingOff,
        _ => mode,
      };

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final isAdmin =
        ref
            .watch(authControllerProvider)
            .value
            ?.user
            ?.roles
            .contains('admin') ??
        false;
    if (!isAdmin) return const SizedBox.shrink();
    final libraries = [
      ...?ref.watch(librariesProvider).value?.where(libraryTakesMatching),
    ];
    if (libraries.isEmpty) return const SizedBox.shrink();
    final l10n = context.l10n;
    return WaxMenuButton<(String, String)>(
      glyph: WaxIcons.filter,
      label: l10n.reviewMatchingMenu,
      semanticsId: SemanticsIds.matchingMenu,
      items: <WaxMenuItem<(String, String)>>[
        for (final library in libraries) ..._libraryRows(ref, l10n, library),
      ],
      onSelected: (choice) => choice.$2 == _singlesAction
          ? _toggleSingles(context, ref, _called(libraries, choice.$1))
          : _set(context, ref, _called(libraries, choice.$1), choice.$2),
    );
  }

  static LibraryInfo _called(List<LibraryInfo> libraries, String pid) =>
      libraries.firstWhere((library) => library.pid == pid);

  /// One library's rows: the three modes, then the singles toggle.
  /// Rows disable until the stored value is here - every write is a
  /// full replace, and a tap that cannot see the current state would
  /// write a guess over it.
  List<WaxMenuItem<(String, String)>> _libraryRows(
    WidgetRef ref,
    AppLocalizations l10n,
    LibraryInfo library,
  ) {
    final matching = ref.watch(libraryMatchingProvider(library.pid)).value;
    return <WaxMenuItem<(String, String)>>[
      for (final mode in _modes)
        WaxMenuItem<(String, String)>(
          value: (library.pid, mode),
          label: l10n.reviewMatchingRow(library.name, _modeLabel(l10n, mode)),
          semanticsId: SemanticsIds.matchingOption(library.pid, mode),
          selected: matching?.mode == mode,
          enabled: matching != null,
        ),
      WaxMenuItem<(String, String)>(
        value: (library.pid, _singlesAction),
        label: l10n.reviewMatchingRow(library.name, l10n.reviewMatchingSingles),
        help: l10n.reviewMatchingSinglesHelp,
        semanticsId: SemanticsIds.matchingSingles(library.pid),
        selected: matching?.singlesAutoApply ?? false,
        // A mode outside the fixed list cannot be echoed back on the
        // full-replace write, so the toggle waits for a build that
        // knows the mode.
        enabled: matching != null && _modes.contains(matching.mode),
      ),
    ];
  }

  /// Sends [write], one of a library's matching settings, the one [setting]
  /// names, which its row calls [name], and says [saved]: the menu closed
  /// as it was chosen.
  static Future<void> _save(
    BuildContext context,
    String setting,
    String name,
    String saved,
    Future<void> Function() write,
  ) async {
    final l10n = context.l10n;
    final asked = AskedFrom.of(context, within: WaxRoute.review);
    try {
      await write();
      asked.messenger.answer(
        saved,
        channel: ShellChannel.libraries,
        subject: setting,
      );
    } on WaxDeckApiException catch (e) {
      asked.failed(
        explainError(l10n, e),
        about: NotificationKind.reviewQueue,
        location: WaxRoute.review,
        channel: ShellChannel.libraries,
        subject: setting,
        name: name,
      );
    }
  }

  Future<void> _set(
    BuildContext context,
    WidgetRef ref,
    LibraryInfo library,
    String mode,
  ) => _save(
    context,
    'matching:${library.pid}',
    context.l10n.adminLibraryMatchingLabel(library.name),
    context.l10n.reviewMatchingSaved(
      library.name,
      _modeLabel(context.l10n, mode),
    ),
    () => ref.read(libraryMatchingProvider(library.pid).notifier).setMode(mode),
  );

  Future<void> _toggleSingles(
    BuildContext context,
    WidgetRef ref,
    LibraryInfo library,
  ) {
    final l10n = context.l10n;
    final on =
        ref
            .read(libraryMatchingProvider(library.pid))
            .value
            ?.singlesAutoApply ??
        false;
    return _save(
      context,
      'matching-singles:${library.pid}',
      l10n.reviewMatchingRow(library.name, l10n.reviewMatchingSingles),
      l10n.reviewMatchingSaved(
        library.name,
        on ? l10n.reviewMatchingSinglesOff : l10n.reviewMatchingSingles,
      ),
      () => ref
          .read(libraryMatchingProvider(library.pid).notifier)
          .setSinglesAutoApply(!on),
    );
  }
}

class _FilterChips extends ConsumerWidget {
  const _FilterChips();

  static String _label(
    AppLocalizations l10n,
    ReviewFilter filter,
    ReviewStats? stats,
  ) {
    if (stats == null) return filter.labelOf(l10n);
    final count = switch (filter) {
      ReviewFilter.pending => stats.pending,
      ReviewFilter.autoApplied => stats.autoApplied,
      ReviewFilter.decided => stats.decided,
    };
    return l10n.reviewFilterCount(filter.labelOf(l10n), count);
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final selected = ref.watch(reviewFilterProvider);
    final stats = ref.watch(reviewStatsProvider).value;
    return FilterChipRow(
      padding: EdgeInsets.zero,
      selected: selected.name,
      chips: <WaxFilterChip>[
        for (final filter in ReviewFilter.values)
          WaxFilterChip(
            name: filter.name,
            label: _label(context.l10n, filter, stats),
            semanticsId: SemanticsIds.reviewFilter(filter.name),
          ),
      ],
      onSelect: (name) => ref
          .read(reviewFilterProvider.notifier)
          .select(ReviewFilter.values.byName(name)),
    );
  }
}

/// A row's key, so the row moves with its entry (see [indexByKey]): an
/// entry with no title reads the same as every other one without.
Key _reviewKey(ReviewEntry entry) => ValueKey(SemanticsIds.reviewRow(entry.id));

/// Why a bulk decision left a checked entry undecided, in the order its
/// message counts them.
enum _BulkHold {
  identifying,
  duplicates,
  onAlbum,
  medium,
  noCandidate;

  /// Whether the entry is left for its pane to decide, which its line
  /// tells the person to open, rather than for a later bulk.
  bool get forPane => this != identifying;
}

class _ReviewRow extends StatelessWidget {
  const _ReviewRow({
    super.key,
    required this.entry,
    required this.artwork,
    required this.selected,
    required this.open,
    required this.selecting,
    required this.checked,
    required this.onTap,
    required this.onLongPress,
  });

  final ReviewEntry entry;

  /// The entry's picture, from its art URL: none draws its medium's glyph.
  final WaxArtwork? artwork;

  /// Where the keyboard cursor is. Distinct from [open], which is the
  /// entry the pane holds: they are the same row almost always, and are
  /// two different facts the moment the pane is closed.
  final bool selected;
  final bool open;
  final bool selecting;
  final bool checked;
  final VoidCallback onTap;
  final VoidCallback onLongPress;

  static const double _picture = 56;

  /// The library mark's side, no taller than the line it is on.
  static const double _mark = 14;

  /// A row's height at the default text size.
  static const double extent = 76;

  /// A row's height at [scaler]: [extent], until the tallest row needs
  /// more. That is a pending row holding duplicates, whose chip under the
  /// name is taller than the caption beside it, and every row is drawn at
  /// its height so the list can scroll by arithmetic. Each line is as
  /// tall as the painter draws it ([WaxTextRoom.lineOf]), which holds for a
  /// nonlinear scaler as on Android 14 and later.
  static double extentAt(TextScaler scaler) {
    final line = scaler.lineOf;
    // The origin badge and the duplicates chip: 2 px of padding above and
    // below their text, and the chip a 1 px border as well.
    final name = math.max(line(WaxType.titleItem), line(WaxType.caption) + 4);
    final second = math.max(
      math.max(line(WaxType.caption), const WaxSpinner().size),
      line(WaxType.monoData) + 6,
    );
    return math.max(extent, 2 * WaxSpace.s8 + name + WaxSpace.s4 + second);
  }

  static String bestLine(
    AppLocalizations l10n,
    WaxLocalizations wax,
    CandidateSummary best,
  ) {
    final percent = wax.percentOf(reviewPercent(best.similarityPct));
    final year = best.year;
    return year == null
        ? l10n.reviewCandidateLine(percent, best.title, best.artist)
        : l10n.reviewCandidateLineYear(
            percent,
            best.title,
            best.artist,
            '$year',
          );
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final best = entry.best;
    final inLibrary = _inLibrary(l10n);
    final name = entry.title ?? l10n.reviewUntitled;
    final title = entry.artist == null
        ? name
        : l10n.reviewEntryLine(name, entry.artist!);
    final surface = selected || open ? colors.accentContainer : colors.canvas;
    return WaxInkTappable(
      label: _spoken(l10n, context.waxL10n, title),
      semanticsId: SemanticsIds.reviewRow(entry.id),
      // The tick is inside this control and reports nothing of its own,
      // so the row says it. As its value, not as checked, which makes the
      // web's button a checkbox and drops the identifier with the old
      // element; not as selected, which the web reads as the open row's
      // current.
      selected: selecting ? null : open,
      value: selecting
          ? (checked ? l10n.reviewRowSelected : l10n.reviewRowNotSelected)
          : null,
      surface: surface,
      borderRadius: BorderRadius.zero,
      onPressed: onTap,
      onLongPress: onLongPress,
      color: surface,
      child: Padding(
        padding: const EdgeInsets.symmetric(
          horizontal: WaxSpace.s16,
          vertical: WaxSpace.s8,
        ),
        // The origin badge closes the name line, so a decided row's
        // status, which leads the second line, has the text's whole width
        // beside the picture: at the narrowest list and on a phone at
        // larger text a badge beside both lines cuts it.
        child: Row(
          children: <Widget>[
            _leading(colors),
            const SizedBox(width: WaxSpace.s12),
            Expanded(
              child: Column(
                mainAxisAlignment: MainAxisAlignment.center,
                crossAxisAlignment: CrossAxisAlignment.start,
                children: <Widget>[
                  Row(
                    children: <Widget>[
                      Expanded(
                        child: Text(
                          title,
                          style: WaxType.titleItem.copyWith(
                            color: colors.textPrimary,
                          ),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                        ),
                      ),
                      const SizedBox(width: WaxSpace.s8),
                      DomainBadge(
                        waxDomainOf(entry.mediaType),
                        label: _originLabel(l10n, context.waxL10n, entry),
                        compact: true,
                      ),
                    ],
                  ),
                  const SizedBox(height: WaxSpace.s4),
                  LayoutBuilder(
                    builder: (context, line) => Row(
                      children: <Widget>[
                        Expanded(
                          child: entry.identifying
                              ? Row(
                                  children: <Widget>[
                                    if (_stillGlyph case final glyph?)
                                      WaxIcon(
                                        glyph,
                                        size: 16,
                                        color: colors.textSecondary,
                                      )
                                    else
                                      const WaxSpinner(),
                                    const SizedBox(width: WaxSpace.s8),
                                    Flexible(
                                      child: Text(
                                        _identifying(l10n),
                                        style: WaxType.caption.copyWith(
                                          color: colors.textSecondary,
                                        ),
                                        maxLines: 1,
                                        overflow: TextOverflow.ellipsis,
                                      ),
                                    ),
                                  ],
                                )
                              : Text(
                                  _summary(l10n, context.waxL10n),
                                  style: WaxType.caption.copyWith(
                                    color: _failed || best == null
                                        ? colors.textTertiary
                                        : colors.textSecondary,
                                  ),
                                  maxLines: 1,
                                  overflow: TextOverflow.ellipsis,
                                ),
                        ),
                        if (inLibrary case final said?) ...<Widget>[
                          const SizedBox(width: WaxSpace.s8),
                          WaxIcon(
                            WaxIcons.library,
                            size: _mark,
                            color: colors.textSecondary,
                          ),
                          // Where the words would leave the candidate too
                          // little, a phone's line among them, the mark
                          // stands alone, as the row's label words it.
                          if (_wordsFit(
                            context,
                            line.maxWidth,
                            said,
                          )) ...<Widget>[
                            const SizedBox(width: WaxSpace.s4),
                            Text(
                              said,
                              style: WaxType.captionStrong.copyWith(
                                color: colors.textSecondary,
                              ),
                            ),
                          ],
                        ],
                        // The pane drops its warning once decided, and so
                        // does the row, whose status then leads this line.
                        if (_showsDuplicates) ...<Widget>[
                          const SizedBox(width: WaxSpace.s8),
                          // At the largest text in the narrowest list the
                          // chip is wider than the whole line: there it
                          // shrinks to fit rather than run past the row.
                          ConstrainedBox(
                            constraints: BoxConstraints(
                              maxWidth:
                                  line.maxWidth -
                                  WaxSpace.s8 -
                                  (inLibrary == null ? 0 : _mark + WaxSpace.s8),
                            ),
                            child: FittedBox(
                              fit: BoxFit.scaleDown,
                              child: CodecChip(
                                l10n.reviewDuplicateCount(entry.duplicateCount),
                                emphasis: true,
                              ),
                            ),
                          ),
                        ],
                      ],
                    ),
                  ),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }

  /// The entry's picture, with select mode's tick on its corner rather
  /// than beside it: a tick ahead of the picture takes the width the
  /// status needs at the narrowest list.
  Widget _leading(WaxColors colors) {
    final picture = ArtworkImage(
      size: _picture,
      artwork: artwork,
      domain: waxDomainOf(entry.mediaType),
    );
    if (!selecting) return picture;
    return Stack(
      children: <Widget>[
        picture,
        PositionedDirectional(
          top: WaxSpace.s4,
          start: WaxSpace.s4,
          child: DecoratedBox(
            decoration: BoxDecoration(
              color: colors.canvas,
              shape: BoxShape.circle,
            ),
            child: SizedBox.square(
              dimension: WaxSpace.s24,
              child: Center(
                child: WaxIcon(
                  checked ? WaxIcons.success : WaxIcons.check,
                  size: 18,
                  color: checked ? colors.accent : colors.textTertiary,
                  active: checked,
                ),
              ),
            ),
          ),
        ),
      ],
    );
  }

  /// The least of the second line the best candidate keeps, at the default
  /// text size.
  static const double _summaryLeast = 200;

  /// Whether [said] fits on a second line [width] wide, beside its mark and
  /// any duplicates chip, with [_summaryLeast] left.
  bool _wordsFit(BuildContext context, double width, String said) {
    final scaler = MediaQuery.textScalerOf(context);
    double wide(String text, TextStyle style) {
      final painter = TextPainter(
        text: TextSpan(text: text, style: style),
        textDirection: Directionality.of(context),
        textScaler: scaler,
        maxLines: 1,
      )..layout();
      final width = painter.width;
      painter.dispose();
      return width;
    }

    final chip = _showsDuplicates
        ? wide(
                context.l10n.reviewDuplicateCount(entry.duplicateCount),
                WaxType.monoData,
              ) +
              3 * WaxSpace.s8 +
              2
        : 0;
    return width -
            wide(said, WaxType.captionStrong) -
            (WaxSpace.s8 + _mark + WaxSpace.s4) -
            chip >=
        scaler.extentOf(WaxType.caption, _summaryLeast);
  }

  /// What the library has of the best candidate the second line names, or
  /// null for nothing.
  String? _inLibrary(AppLocalizations l10n) =>
      entry.status == 'pending' && !entry.identifying && !_failed
      ? reviewInLibrarySaid(l10n, entry.best?.inLibrary)
      : null;

  /// Whether the row draws its duplicates chip.
  bool get _showsDuplicates =>
      entry.status == 'pending' && entry.duplicateCount > 0;

  /// What the row says to a screen reader: its name line, its second line
  /// as drawn, what the library has of the candidate on it, the origin
  /// badge and the duplicates chip. The picture is decoration, and select
  /// mode's tick is the row's value.
  String _spoken(AppLocalizations l10n, WaxLocalizations wax, String title) =>
      <String>[
        title,
        entry.identifying ? _identifying(l10n) : _summary(l10n, wax),
        if (_inLibrary(l10n) case final said?) ...<String>[
          said,
          ?reviewHeldTracksSaid(l10n, entry.best?.inLibrary),
        ],
        _originLabel(l10n, wax, entry),
        if (_showsDuplicates) l10n.reviewDuplicateCount(entry.duplicateCount),
      ].join(', ');

  /// The glyph of an identifying entry that is waiting, its turn or a retry.
  /// Only a running lookup spins, and a state this build does not know
  /// reads as running.
  WaxGlyph? get _stillGlyph => switch (entry.identifyState) {
    'queued' => WaxIcons.hourglass,
    'retrying' => WaxIcons.refresh,
    _ => null,
  };

  /// The second line's words and the spoken label while identifying.
  String _identifying(AppLocalizations l10n) => switch (entry.identifyState) {
    'queued' => l10n.reviewIdentifyingQueued,
    'retrying' => l10n.reviewIdentifyingRetrying,
    _ => l10n.reviewIdentifying,
  };

  /// A pending entry whose search got no answer.
  bool get _failed =>
      entry.status == 'pending' && (entry.identifyFailure?.isNotEmpty ?? false);

  /// The row's second line: how many files and the best candidate, led
  /// on a decided row by how it was decided. In a chip beside the origin
  /// badge a worded status runs past the narrowest list and a phone at
  /// larger text. At the head of the line it stays whole, and only the
  /// line's tail gives way.
  String _summary(AppLocalizations l10n, WaxLocalizations wax) {
    final best = entry.best;
    // A search that got no answer leaves the earlier best in place, so the
    // failure is said over it: the row must not read as the search's result.
    final summary = _failed
        ? l10n.reviewRowIdentifyFailed(entry.trackCount)
        : best == null
        ? l10n.reviewRowNoCandidates(entry.trackCount)
        : l10n.reviewRowBest(entry.trackCount, bestLine(l10n, wax, best));
    return entry.status == 'pending'
        ? summary
        : l10n.reviewRowDecided(reviewStatusLabel(l10n, entry), summary);
  }

  /// Where the unit came from, in the badge that would otherwise say
  /// the media type twice: the queue is one domain deep at a time and
  /// "Upload" is the fact a reviewer is actually sorting by.
  static String _originLabel(
    AppLocalizations l10n,
    WaxLocalizations wax,
    ReviewEntry entry,
  ) => switch (entry.origin) {
    'upload' || 'acquisition' => reviewOriginLabel(l10n, entry.origin),
    _ => DomainBadge.defaultLabel(wax, waxDomainOf(entry.mediaType)),
  };
}
