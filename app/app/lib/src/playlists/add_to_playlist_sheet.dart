import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../notifications/notifications_controller.dart';
import '../providers.dart';
import '../shell/asked_from.dart';
import '../shell/async_box_face.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart';
import 'playlist_create.dart';
import 'playlists_controller.dart';

/// Opens the add-to-playlist sheet for [item]. A sheet because it is a
/// list to pick from, opened from a row's menu on a phone.
Future<void> showAddToPlaylistSheet(
  BuildContext context, {
  required ItemSummary item,
}) => showWaxSheet<void>(
  context: context,
  isScrollControlled: true,
  builder: (_) => AddToPlaylistSheet(item: item),
);

/// Picks a manual playlist to append [item] to, marking the ones that
/// already hold it, with an inline new-playlist row.
class AddToPlaylistSheet extends ConsumerStatefulWidget {
  const AddToPlaylistSheet({required this.item, super.key});

  final ItemSummary item;

  @override
  ConsumerState<AddToPlaylistSheet> createState() => _AddToPlaylistSheetState();
}

class _AddToPlaylistSheetState extends ConsumerState<AddToPlaylistSheet> {
  /// The playlists already holding this item, or null while the probe is
  /// out; both draw the same.
  Set<String>? _holding;
  var _busy = false;

  /// A refused add: the shell's toast would sit under this sheet.
  String? _refusal;

  // In the sheet while it is still there: swiped away it is mounted
  // until it has gone, with nobody to read it.
  void _refused(AskedFrom from, String subject, String name, String message) =>
      from.refused(
        message,
        inline: (message) => setState(() => _refusal = message),
        about: NotificationKind.playlists,
        channel: ShellChannel.playlists,
        subject: subject,
        name: name,
      );

  @override
  void initState() {
    super.initState();
    // Marks the lists that already hold it; a failure leaves the marks
    // off, since the sheet's job is adding.
    unawaited(_probe());
  }

  Future<void> _probe() async {
    try {
      final page = await ref
          .read(repositoryProvider)
          .listPlaylists(containsItem: widget.item.pid, limit: 200);
      if (!mounted) return;
      setState(
        () => _holding = <String>{for (final pl in page.playlists) pl.pid},
      );
    } on WaxDeckApiException {
      // Nothing to say: the sheet works without the marks.
    }
  }

  Future<void> _add(Playlist playlist) async {
    if (_busy) return;
    setState(() {
      _busy = true;
      _refusal = null;
    });
    final from = AskedFrom.of(context);
    final l10n = context.l10n;
    final subject = playlistAddSubject(widget.item.pid, playlist.pid);
    try {
      await ref.read(playlistsProvider.notifier).appendTo(playlist, <String>[
        widget.item.pid,
      ]);
      // A request outlives a sheet somebody swiped away, and popping
      // then takes the screen underneath.
      from.closeFinished();
      from.messenger.answer(
        l10n.playlistAddedTo(widget.item.title, playlist.name),
        channel: ShellChannel.playlists,
        subject: subject,
      );
    } on WaxDeckApiException catch (e) {
      _refused(
        from,
        subject,
        l10n.bellNameOf(playlist.name, widget.item.title),
        explainError(l10n, e),
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _createAndAdd() async {
    if (_busy) return;
    final from = AskedFrom.of(context);
    final l10n = context.l10n;
    final name = await promptPlaylistName(
      context,
      title: l10n.playlistsNew,
      confirmLabel: l10n.playlistCreateAction,
    );
    if (name == null || name.isEmpty || !mounted) return;
    // Held across the create so a second confirm posts nothing.
    setState(() {
      _busy = true;
      _refusal = null;
    });
    try {
      await ref
          .read(playlistsProvider.notifier)
          .create(
            name: name,
            kind: 'static',
            itemPids: <String>[widget.item.pid],
          );
      from.closeFinished();
      from.messenger.answer(
        l10n.playlistAddedTo(widget.item.title, name),
        channel: ShellChannel.playlists,
        subject: playlistCreateSubject(name),
      );
    } on WaxDeckApiException catch (e) {
      // A name somebody just typed, so the server's own refusal.
      _refused(
        from,
        playlistCreateSubject(name),
        l10n.bellNameOf(name, widget.item.title),
        explainRefusal(l10n, e),
      );
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final colors = WaxColors.of(context);
    final l10n = context.l10n;
    final playlists = ref.watch(playlistsProvider);
    // Only the lists this caller can append to: a smart playlist's
    // membership is its rule, and somebody else's is theirs.
    final targets = <Playlist>[
      for (final pl in playlists.value ?? const <Playlist>[])
        if (pl.isOwner && !pl.isSmart) pl,
    ];
    return SafeArea(
      child: Padding(
        padding: const EdgeInsets.symmetric(vertical: WaxSpace.s16),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: <Widget>[
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: WaxSpace.s16),
              child: Text(
                l10n.playlistAddToTitle,
                style: WaxType.headline.copyWith(color: colors.textPrimary),
              ),
            ),
            const SizedBox(height: WaxSpace.s8),
            if (_refusal case final refusal?)
              Padding(
                padding: const EdgeInsets.fromLTRB(
                  WaxSpace.s16,
                  0,
                  WaxSpace.s16,
                  WaxSpace.s8,
                ),
                child: Text(
                  refusal,
                  style: WaxType.bodySmall.copyWith(color: colors.error),
                ),
              ),
            switch (playlists) {
              AsyncData() when targets.isEmpty => Padding(
                padding: const EdgeInsets.fromLTRB(
                  WaxSpace.s16,
                  WaxSpace.s8,
                  WaxSpace.s16,
                  WaxSpace.s8,
                ),
                child: Text(
                  l10n.playlistNoManualLists,
                  style: WaxType.bodySmall.copyWith(
                    color: colors.textSecondary,
                  ),
                ),
              ),
              AsyncData() => Flexible(
                child: ListView.builder(
                  shrinkWrap: true,
                  itemCount: targets.length,
                  itemBuilder: (context, index) {
                    final playlist = targets[index];
                    final held = _holding?.contains(playlist.pid) ?? false;
                    return WaxOptionRow(
                      title: playlist.name,
                      // Said, not only ticked: a check mark is a fact
                      // only sighted people get.
                      subtitle: held ? l10n.playlistAlreadyIn : null,
                      glyph: WaxIcons.playlists,
                      selected: held,
                      semanticsId: SemanticsIds.addToPlaylistTarget(
                        playlist.pid,
                      ),
                      trailing: held
                          ? WaxIcon(
                              WaxIcons.check,
                              size: 16,
                              color: colors.accent,
                            )
                          : null,
                      // Still tappable: the contract allows a playlist
                      // to repeat a track.
                      onTap: _busy ? null : () => unawaited(_add(playlist)),
                    );
                  },
                ),
              ),
              AsyncValue(hasError: true) => Flexible(
                child: AsyncFailureCard.from(
                  playlists,
                  title: l10n.playlistsLoadError,
                  onRetry: () => ref.invalidate(playlistsProvider),
                ),
              ),
              _ => const Flexible(
                child: SkeletonShapes(shape: SkeletonShape.list, count: 3),
              ),
            },
            const SizedBox(height: WaxSpace.s8),
            WaxOptionRow(
              title: l10n.playlistsNew,
              glyph: WaxIcons.add,
              semanticsId: SemanticsIds.addToPlaylistNew,
              onTap: _busy ? null : () => unawaited(_createAndAdd()),
            ),
          ],
        ),
      ),
    );
  }
}
