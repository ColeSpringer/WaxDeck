import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../l10n/l10n.dart';
import '../library/item_menu.dart';
import '../playlists/add_to_playlist_sheet.dart';
import '../sharing/share_dialog.dart';
import '../shell/routes.dart';

/// The item menu of what is playing, here or on another device, as the deck
/// bar and the remote screen open it: the item's own, and the rows a row of
/// a list has no need of.
Future<void> showNowPlayingMenu(
  BuildContext context,
  WidgetRef ref,
  ItemSummary item, {
  required int positionMs,
  List<Widget> Function(VoidCallback close)? extras,
}) {
  // What opened it can be gone by the time a row is tapped; this is not.
  final rootContext = Navigator.of(context, rootNavigator: true).context;
  final l10n = context.l10n;
  return showItemMenuForSummary(
    context,
    ref,
    item,
    withOpen: true,
    sharePositionMs: positionMs,
    // Both stand beside the shell's pages, on none of them.
    from: GoRouter.of(context).topLocation,
    extras: (close) => <Widget>[
      WaxOptionRow(
        glyph: WaxIcons.playlists,
        title: l10n.playerAddToPlaylist,
        onTap: () {
          close();
          unawaited(showAddToPlaylistSheet(rootContext, item: item));
        },
      ),
      // The menu shares a track's album, and an episode or a book itself.
      if (item.mediaType == MediaType.music)
        WaxOptionRow(
          glyph: WaxIcons.share,
          title: l10n.playerShareLink,
          onTap: () {
            close();
            unawaited(
              showShareLinkDialog(
                rootContext,
                pid: item.pid,
                title: item.title,
              ),
            );
          },
        ),
      ...?extras?.call(close),
    ],
  );
}
