import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../connect/queue_gateway.dart';
import '../l10n/l10n.dart';
import '../metadata/metadata_controller.dart';
import '../metadata/tags_owed.dart';
import '../music/music_controllers.dart';
import '../notifications/notifications_controller.dart';
import '../player/now_playing_controller.dart';
import '../player/now_playing_slot.dart';
import '../providers.dart';
import '../queue/queue_controller.dart';
import '../queue/queue_item.dart';
import '../settings/settings_registry.dart';
import '../shell/asked_from.dart';
import '../shell/navigation_history.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import '../sync/catalog_writes.dart';

/// How often the dialog asks after a running kind change, and how many
/// times before it lets the change carry on unwatched: a part is a file
/// read, so even a long book is seconds, and a minute is a stall.
const kindChangePoll = Duration(milliseconds: 500);
const kindChangePolls = 120;

/// The most items one kind change may name, the request's own limit.
const kindChangeMaxItems = 500;

/// Asks before turning [pids] into [to] (`audiobook` or `music`), runs
/// the change with the dialog showing it, and goes to what they became:
/// the book, or the album the first part landed on. Tracks named
/// together whose tags name one book become that one book. More [pids]
/// than one change may name (an album's, the one caller naming several)
/// are refused here rather than sent in part.
///
/// [titles] names the [pids], for what is said of a change that failed.
///
/// [pages] are locations that go with the items once the change is done
/// (an album's screen and its editor, every track of it changed): no
/// page of them is shown again, as none of an item's old kind is.
Future<void> confirmSetKind(
  BuildContext context, {
  required List<String> pids,
  required String to,
  Map<String, String> titles = const <String, String>{},
  List<String> pages = const <String>[],
}) async {
  final l10n = context.l10n;
  final container = ProviderScope.containerOf(context, listen: false);
  final asked = AskedFrom.of(context);
  final messenger = asked.messenger;
  final writes = container.read(catalogWritesProvider);
  final router = GoRouter.of(context);
  // Gone from only while the page it was asked on is still on top.
  final from = pageOnTop(router);
  final outcome = await showDialog<_KindOutcome>(
    context: context,
    barrierDismissible: false,
    builder: (_) => _SetKindDialog(pids: pids, to: to),
  );
  if (outcome == null) return;
  // Named without the prefix, which the change itself moves.
  final subjects = [for (final pid in pids) 'kind:${ulidOf(pid)}'];
  String owedBy(String pid) => tagsOwedOf(ulidOf(pid), 'kind');
  void failed(String text, String? location) => asked.failed(
    text,
    about: NotificationKind.library,
    location: location,
    channel: ShellChannel.itemKind,
    subject: subjects.first,
    alsoSubjects: subjects.skip(1).toList(),
    names: {for (final (i, pid) in pids.indexed) subjects[i]: ?titles[pid]},
  );
  final error = outcome.error;
  if (error != null) {
    failed(explainRefusal(l10n, error), asked.location);
    return;
  }
  final job = outcome.job!;
  // Whatever the job did by the time it was last read moved items
  // between the listings, the indexes that count by kind, the books and
  // their series. Who may curate one is asked under its new pid.
  void reread() {
    writes.landed();
    container.invalidate(mayCurateItemProvider);
  }

  switch (job.state) {
    case 'done':
      break;
    case 'failed' || 'crashed' || 'canceled':
      // What it did before it ended stands: a part it folded away is
      // let go of as on success, and why it stopped is what is said, in
      // the server's words, as a failed job carries no code to translate.
      await _letGoOfFolded(container, job.result);
      _forgetConverted(container, job.result);
      final gone = _oldPages(job.result, to);
      _forgetOldPages(router, gone);
      reread();
      final why = job.error?.trim() ?? '';
      failed(
        why.isEmpty ? l10n.libraryKindFailed : l10n.libraryKindFailedWhy(why),
        _leadsTo(asked, pids, gone),
      );
      return;
    default:
      // Running, or a state this build does not know, which the
      // contract says is not finished yet.
      reread();
      if (container.read(isAdminProvider)) {
        messenger.answer(
          l10n.libraryKindStillRunning,
          actionLabel: l10n.bookToolTasks,
          onAction: () => router.go(WaxRoute.tasks),
          actionSemanticsId: SemanticsIds.openTasks,
          persist: true,
        );
      } else {
        messenger.answer(l10n.libraryKindQueued);
      }
      return;
  }
  for (final subject in subjects) {
    asked.settled(ShellChannel.itemKind, subject);
  }
  final result = job.result ?? const <String, Object?>{};
  if (_unchanged(result)) {
    // Every item named already had the kind (a view drawn before another
    // device changed it), which the server skips rather than refuses.
    reread();
    messenger.answer(
      to == 'audiobook'
          ? l10n.libraryKindAlreadyBook(pids.length)
          : l10n.libraryKindAlreadyMusic(pids.length),
    );
    return;
  }
  final stopped = await _letGoOfFolded(container, result);
  _forgetConverted(container, result);
  final joinedUnseen = _joinedUnseen(result);
  // [here] is whether the page of what it became opens under the message,
  // which one of them names ("Play from here").
  List<String> notes({required bool here}) => <String>[
    if (stopped)
      here ? l10n.libraryKindStoppedPlaying : l10n.libraryKindStoppedElsewhere,
    if (joinedUnseen) l10n.libraryKindJoinedUnseen,
  ];
  // The files that kept their old tags, a message after the good news, until
  // a change of their kind is written.
  void oweTags(String? location) {
    final unwritten = _unwritten(result);
    final changed = _converted(result);
    if (unwritten.isEmpty) {
      if (outcome.writeBack) {
        asked.settledAll(ShellChannel.tagsOwed, [
          for (final pid in [...pids, ...changed]) owedBy(pid),
        ]);
      }
      return;
    }
    final owing = changed.isEmpty ? [pids.first] : changed;
    sayTagsOwed(
      asked,
      l10n,
      subject: owedBy(owing.first),
      alsoSubjects: [for (final pid in owing.skip(1)) owedBy(pid)],
      names: {
        for (final MapEntry(:key, :value) in titles.entries)
          if (owing.any((pid) => ulidOf(pid) == ulidOf(key)))
            owedBy(key): value,
      },
      failures: unwritten,
      location: location,
    );
  }

  // Where to go is read before the listings are dropped, so the screen
  // still showing the old kind does not refetch it and draw its error
  // while the destination loads.
  final destination = await _destination(container, _landedPid(result), to);
  final old = [..._oldPages(result, to), ...pages];
  final history = WaxHistory.of(router)
    ?..disown((page) => _isUnder(page.location, old));
  // From the page it was asked on, or one of the items' old pages, which
  // the move leaves behind.
  final on =
      destination != null &&
      await stillOnTop(
        router,
        (page) => page == from || _isUnder(page.location, old),
      );
  // Asked before the listings are read again too, or the page would draw its
  // error under the question.
  final goes = on && await router.mayGo(destination);
  reread();
  if (goes) {
    final said = notes(here: true);
    if (said.isNotEmpty) messenger.answer(said.join('\n'));
    oweTags(destination);
    router.goUnasked(destination);
  } else if (destination != null) {
    // Elsewhere by now, or kept from going: offered, not forced on them.
    messenger.report(
      [
        to == 'audiobook'
            ? l10n.libraryKindReadyBook
            : l10n.libraryKindReadyMusic,
        ...notes(here: false),
      ].join('\n'),
      about: NotificationKind.library,
      open: () => unawaited(router.pushInShell<void>(destination)),
    );
    oweTags(destination);
  } else {
    final said = notes(here: false);
    if (said.isNotEmpty) {
      asked.say(
        said.join('\n'),
        about: NotificationKind.library,
        location: _leadsTo(asked, pids, old),
      );
    }
    oweTags(_leadsTo(asked, pids, old));
  }
  // Kept from going, they are not left on a page of what is gone.
  if (on && !goes && _isUnder(pageOnTop(router)?.location ?? '', old)) {
    history?.back(asked: true);
  }
  // After the move, so the visit it leaves goes with the rest.
  _forgetOldPages(router, old);
}

/// Where a row about [pids] leads: back to the page asked on, unless it is
/// one of [gone], which showed them as they no longer are.
String? _leadsTo(AskedFrom asked, List<String> pids, List<String> gone) {
  final from = asked.location;
  return from != null && _isUnder(from, gone)
      ? WaxRoute.hubOf(pids.first)
      : from;
}

/// What [result] says became the kind asked for, by its new pid.
List<String> _converted(Map<String, Object?> result) => switch (result) {
  {'converted': final List<Object?> converted} =>
    converted.whereType<String>().toList(),
  _ => const <String>[],
};

/// The files [result] says kept their old tags.
List<WriteBackFailure> _unwritten(Map<String, Object?> result) =>
    <WriteBackFailure>[
      if (result['writeBackFailures'] case final List<Object?> failures)
        for (final failure in failures)
          if (failure is Map)
            WriteBackFailure(
              filePid: '${failure['filePid'] ?? ''}',
              path: failure['path'] as String?,
              key: failure['key'] as String?,
              reason: '${failure['reason'] ?? ''}',
            ),
    ];

/// The pages that show what [result] says changed as it no longer is:
/// each converted item's under the kind it was, and each folded-away
/// item's under either prefix.
List<String> _oldPages(Map<String, Object?>? result, String to) {
  final was = to == 'audiobook' ? 'tr-' : 'bk-';
  final converted = result?['converted'];
  final absorbed = result?['absorbed'];
  final pids = <String>{
    if (converted is List)
      for (final pid in converted)
        if (pid is String) '$was${ulidOf(pid)}',
    if (absorbed is Map)
      for (final pid in absorbed.keys)
        if (pid is String)
          for (final prefix in const ['tr-', 'bk-']) '$prefix${ulidOf(pid)}',
  };
  return [
    for (final pid in pids) ...[
      if (pid.startsWith('bk-')) WaxRoute.book(pid),
      WaxRoute.metadata(pid),
    ],
  ];
}

/// Whether [location] is at or beneath one of [pages].
bool _isUnder(String location, List<String> pages) {
  final path = Uri.parse(location).path;
  return pages.any((page) {
    final root = Uri.parse(page).path;
    return path == root || path.startsWith('$root/');
  });
}

/// Makes sure none of [pages] is shown again, as a delete does for the
/// pages of what it deleted: taken out from under what is on top, and
/// every visit of them forgotten, so neither back nor a tab brings one
/// back.
void _forgetOldPages(GoRouter router, List<String> pages) {
  final history = WaxHistory.of(router);
  if (history == null || pages.isEmpty) return;
  history.takeOutFromUnder((location, _) => _isUnder(location, pages));
  for (final page in pages) {
    history.forget(page);
  }
}

/// Lets go of what [result] says was folded away, gone under either
/// prefix: the queue drops it, and where it was playing it stops and
/// goes too, what followed it waiting rather than starting. Answers
/// whether that stopped playback. A station tuned over the queue is
/// what plays then, and a parked entry is not playing: either way the
/// entry just goes, and what follows it takes over the park.
Future<bool> _letGoOfFolded(
  ProviderContainer container,
  Map<String, Object?>? result,
) async {
  final absorbed = result?['absorbed'];
  if (absorbed is! Map || absorbed.isEmpty) return false;
  final gone = {
    for (final pid in absorbed.keys)
      if (pid is String) ulidOf(pid),
  };
  final current = container
      .read(queueControllerProvider.notifier)
      .dropItems(gone);
  if (!current) return false;
  final playback = container.read(nowPlayingProvider.notifier);
  switch (container.read(nowPlayingSlotProvider)) {
    case StationSlot() || ParkedSlot():
      playback.dropCurrent();
      return false;
    case _:
      await container.read(queueGatewayProvider).stop();
      playback.dropCurrent();
      return true;
  }
}

/// Forgets what playback held of the items [result] says changed kind in
/// place, under either prefix, so each starts as what it is now, and has
/// the queue rows naming them read them again. A converted entry that is
/// not the one playing leaves the queue: a queue holds one kind of item,
/// and the entry playing keeps its place until it ends.
void _forgetConverted(
  ProviderContainer container,
  Map<String, Object?>? result,
) {
  final converted = result?['converted'];
  if (converted is! List || converted.isEmpty) return;
  final ulids = {
    for (final pid in converted)
      if (pid is String) ulidOf(pid),
  };
  container.read(queueControllerProvider.notifier).dropItems(ulids);
  container.read(nowPlayingProvider.notifier).forgetItems(ulids);
  container.invalidate(queueItemProvider);
}

/// The location of what the change made of [landed]: the book, or the
/// album its first part sits on (the track listing when it sits on none,
/// or cannot be read).
Future<String?> _destination(
  ProviderContainer container,
  String? landed,
  String to,
) async {
  if (landed == null) return null;
  if (to == 'audiobook') return WaxRoute.book(landed);
  try {
    final albumPid = (await container.read(repositoryProvider).getItem(landed))
        .albumPid;
    return albumPid == null
        ? WaxRoute.musicTracks
        : WaxRoute.musicBucket(MusicDimension.albums, albumPid);
  } on WaxDeckApiException {
    return WaxRoute.musicTracks;
  }
}

/// Whether a finished change converted, folded and created nothing: the
/// tally the server reports, empty in every part.
bool _unchanged(Map<String, Object?> result) => switch (result) {
  {
    'converted': List<Object?>(isEmpty: true),
    'absorbed': Map<Object?, Object?>(isEmpty: true),
    'created': List<Object?>(isEmpty: true),
  } =>
    true,
  _ => false,
};

/// The item the change landed the first named one on: the first
/// converted, else the first item an absorbed one went into that the
/// reader may open.
String? _landedPid(Map<String, Object?> result) {
  final converted = result['converted'];
  if (converted is List && converted.isNotEmpty) {
    return converted.first as String?;
  }
  final absorbed = result['absorbed'];
  if (absorbed is Map) {
    for (final to in absorbed.values) {
      if (to is String && to.isNotEmpty) return to;
    }
  }
  return null;
}

/// Whether the change folded something into an item in a library the
/// reader is not granted, which the server names by an empty string.
bool _joinedUnseen(Map<String, Object?> result) => switch (result['absorbed']) {
  final Map<Object?, Object?> absorbed => absorbed.values.contains(''),
  _ => false,
};

/// What the dialog came back with: the job as it last read, or the
/// refusal that kept it from starting.
class _KindOutcome {
  const _KindOutcome({this.job, this.error, this.writeBack = false});

  final Job? job;
  final WaxDeckApiException? error;

  /// Whether the job was to write the tags too.
  final bool writeBack;
}

class _SetKindDialog extends ConsumerStatefulWidget {
  const _SetKindDialog({required this.pids, required this.to});

  final List<String> pids;
  final String to;

  @override
  ConsumerState<_SetKindDialog> createState() => _SetKindDialogState();
}

class _SetKindDialogState extends ConsumerState<_SetKindDialog> {
  var _writeBack = false;
  var _running = false;

  bool get _toBook => widget.to == 'audiobook';

  bool get _tooMany => widget.pids.length > kindChangeMaxItems;

  Future<void> _run() async {
    setState(() => _running = true);
    final repository = ref.read(repositoryProvider);
    final writes = ref.read(catalogWritesProvider);
    final navigator = Navigator.of(context);
    final route = ModalRoute.of(context)!;
    // This dialog's own route, never what is on top: something can open
    // over it while the change runs (a shared link, a notice), and a pop
    // would close that instead and leave this one spinning. False when
    // the dialog has gone and nobody is left to hear the outcome.
    bool close(_KindOutcome outcome) {
      if (!mounted || !route.isActive) return false;
      if (route.isCurrent) {
        navigator.pop(outcome);
      } else {
        navigator.removeRoute(route, outcome);
      }
      return true;
    }

    Job job;
    try {
      job = await repository.setItemKind(
        widget.pids,
        mediaType: widget.to,
        writeBack: _writeBack,
      );
    } on WaxDeckApiException catch (e) {
      close(_KindOutcome(error: e));
      return;
    }
    // Started: a poll that goes unanswered leaves the job as it last
    // read, still running, rather than reading as a refusal. Watched to
    // its end even with the dialog gone, as the change runs on.
    for (var i = 0; !job.ended && i < kindChangePolls; i++) {
      await Future<void>.delayed(kindChangePoll);
      try {
        job = await repository.getJob(job.pid);
      } on WaxDeckApiException {
        break;
      }
    }
    // Whoever asked takes it from the outcome. With the dialog gone the
    // open reads still follow what the job did.
    if (!close(_KindOutcome(job: job, writeBack: _writeBack))) writes.landed();
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    // Once started the change runs on the server whatever happens here,
    // so a back press must not close the dialog that reports it: the
    // listings, the queue and the person would never hear how it ended.
    return PopScope(canPop: !_running, child: _dialog(l10n));
  }

  Widget _dialog(AppLocalizations l10n) {
    return AlertDialog(
      title: Text(
        _toBook ? l10n.libraryKindToBookTitle : l10n.libraryKindToMusicTitle,
      ),
      content: _tooMany
          ? WaxProse(l10n.libraryKindAlbumTooLarge(kindChangeMaxItems))
          : Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.start,
              children: <Widget>[
                WaxProse(
                  _toBook
                      ? l10n.libraryKindToBookBody(widget.pids.length)
                      : l10n.libraryKindToMusicBody,
                ),
                const SizedBox(height: WaxSpace.s12),
                WaxSettingRow(
                  title: l10n.metadataWriteBackTitle,
                  info: l10n.libraryKindWriteBackHelp,
                  control: WaxSwitch(
                    label: l10n.metadataWriteBackTitle,
                    value: _writeBack,
                    semanticsId: SemanticsIds.kindWriteBack,
                    onChanged: _running
                        ? null
                        : (v) => setState(() => _writeBack = v),
                  ),
                ),
                // The body stays while the change runs, with what it is
                // doing under it; the confirm button carries the wait.
                if (_running) ...<Widget>[
                  const SizedBox(height: WaxSpace.s12),
                  Text(
                    l10n.libraryKindWorking,
                    style: WaxType.bodySmall.copyWith(
                      color: WaxColors.of(context).textSecondary,
                    ),
                  ),
                ],
              ],
            ),
      actions: _tooMany
          ? <Widget>[
              WaxButton(
                label: l10n.commonClose,
                kind: WaxButtonKind.text,
                onPressed: () => Navigator.of(context).pop(),
              ),
            ]
          : <Widget>[
              // Once started the change runs on the server whatever this
              // dialog does, so there is nothing left to cancel.
              WaxButton(
                label: l10n.commonCancel,
                kind: WaxButtonKind.text,
                onPressed: _running ? null : () => Navigator.of(context).pop(),
              ),
              WaxButton(
                label: l10n.libraryKindConfirm,
                semanticsId: SemanticsIds.kindConfirm,
                busy: _running,
                onPressed: _run,
              ),
            ],
    );
  }
}
