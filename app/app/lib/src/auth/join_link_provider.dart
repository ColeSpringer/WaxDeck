import 'package:flutter_riverpod/flutter_riverpod.dart';

import 'join_link/join_link_store.dart';
import 'join_link_text.dart';

export 'join_link_text.dart';

/// Where the page keeps the link it was opened by.
final joinLinkStoreProvider = Provider<JoinLinkStore>(
  (_) => createJoinLinkStore(),
);

/// The link in hand, an invite's or a request's, or none: what `/join` is
/// about. It is dropped when the account is made, when the server says the
/// invite is not known, and when the person moves on from it.
final joinLinkProvider = NotifierProvider<JoinLinkInHand, JoinLink?>(
  JoinLinkInHand.new,
);

class JoinLinkInHand extends Notifier<JoinLink?> {
  @override
  JoinLink? build() =>
      JoinLink.leading(ref.watch(joinLinkStoreProvider).read() ?? '');

  /// Takes up [link], kept for a page loaded again.
  void hold(JoinLink link) {
    ref.read(joinLinkStoreProvider).write(link.secret);
    state = link;
  }

  /// Lets the link go: [only] that one where it is named, so a link taken
  /// up since stays.
  void drop([JoinLink? only]) {
    if (only != null && state != only) return;
    ref.read(joinLinkStoreProvider).clear();
    state = null;
  }
}
