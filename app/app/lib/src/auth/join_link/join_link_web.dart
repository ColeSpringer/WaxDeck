import 'dart:js_interop';

import 'package:web/web.dart' as web;

import 'join_link_port.dart';

/// The names `web/index.html` keeps the link under.
const _key = 'waxdeck.join';

@JS('waxdeckJoin')
external JSString? get _onWindow;

@JS('waxdeckJoin')
external set _onWindow(JSString? value);

/// The tab's session storage, or the window itself where storage is
/// refused, which lasts as long as the page does. Session storage because a
/// phone drops a tab in the background and loads it again.
class _PageJoinLink implements JoinLinkStore {
  const _PageJoinLink();

  @override
  String? read() {
    try {
      if (web.window.sessionStorage.getItem(_key) case final kept?) return kept;
    } catch (_) {
      // Refused: the window holds it.
    }
    return _onWindow?.toDart;
  }

  @override
  void write(String secret) {
    try {
      web.window.sessionStorage.setItem(_key, secret);
      _onWindow = null;
    } catch (_) {
      _onWindow = secret.toJS;
    }
  }

  @override
  void clear() {
    try {
      web.window.sessionStorage.removeItem(_key);
    } catch (_) {
      // Refused: nothing was kept there.
    }
    _onWindow = null;
  }
}

JoinLinkStore createJoinLinkStore() => const _PageJoinLink();
