/// Reading an invite link, or the link a request to join is followed by:
/// `<address>/join#<secret>`, the one shape both have.
library;

const _invitePrefix = 'wxi_';
const _requestPrefix = 'wxr_';

/// A secret is 32 characters, and past them is what it was copied with: a
/// full stop, or the next line of its message, which a field of one line
/// runs into it.
const _secret = '(?:$_invitePrefix|$_requestPrefix)(?:[\\w-]{32}|[\\w-]+)';

/// What a link to `/join` carries, told apart by how it starts.
sealed class JoinLink {
  const JoinLink(this.secret);

  /// As it rides the link's fragment.
  final String secret;

  /// The link [secret] is, or null where it is neither kind.
  static JoinLink? of(String secret) {
    if (!_token.hasMatch(secret)) return null;
    return secret.startsWith(_invitePrefix)
        ? InviteLink(secret)
        : RequestLink(secret);
  }

  /// The link an address's [fragment] starts with, for one that brought
  /// along what stood after it.
  static JoinLink? leading(String fragment) =>
      of(_start.stringMatch(fragment) ?? '');

  static final _token = RegExp('^$_secret\$');
  static final _start = RegExp('^$_secret');

  @override
  bool operator ==(Object other) =>
      other.runtimeType == runtimeType &&
      other is JoinLink &&
      other.secret == secret;

  @override
  int get hashCode => Object.hash(runtimeType, secret);
}

/// An invite's token.
final class InviteLink extends JoinLink {
  const InviteLink(super.secret);
}

/// The status secret of a request to join.
final class RequestLink extends JoinLink {
  const RequestLink(super.secret);
}

/// The link in what somebody pasted, which can be the whole message it came
/// in, or an address that names it in its query.
final _link = RegExp(
  'https?://[^\\s<>"?#]+/join#$_secret',
  caseSensitive: false,
);

/// What somebody pasted: a link, with or without words around it, whose
/// server is [base], or the secret alone, with none. Null for anything
/// else.
({String? base, JoinLink link})? readJoinLink(String pasted) {
  if (JoinLink.of(pasted.trim()) case final link?) {
    return (base: null, link: link);
  }
  final uri = Uri.tryParse(_link.stringMatch(pasted) ?? '');
  if (uri == null || uri.host.isEmpty || uri.userInfo.isNotEmpty) return null;
  final link = JoinLink.of(uri.fragment);
  if (link == null) return null;
  // Whatever is ahead of the page is where a proxy mounts the server.
  final mount = uri.path.substring(0, uri.path.length - '/join'.length);
  return (base: '${uri.origin}$mount', link: link);
}
