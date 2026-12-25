import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/join_link/join_link_store.dart';
import 'package:waxdeck/src/auth/join_link_provider.dart';

import 'app_host.dart';
import 'join_support.dart';

void main() {
  group('what somebody pastes', () {
    const site = 'https://music.example.com';
    const invite = InviteLink('wxi_Ab-3_x');
    const request = RequestLink('wxr_Zz9');
    const table = <String, ({String? base, JoinLink link})>{
      '$site/join#wxi_Ab-3_x': (base: site, link: invite),
      '  $site/join#wxi_Ab-3_x \r\n': (base: site, link: invite),
      'http://192.168.1.20:4420/join#wxi_Ab-3_x': (
        base: 'http://192.168.1.20:4420',
        link: invite,
      ),
      // A server a proxy mounts under a path.
      'https://example.com/wax/join#wxi_Ab-3_x': (
        base: 'https://example.com/wax',
        link: invite,
      ),
      // The link a request's status is followed by.
      '$site/join#wxr_Zz9': (base: site, link: request),
      'wxi_Ab-3_x': (base: null, link: invite),
      '\n\t wxi_Ab-3_x  ': (base: null, link: invite),
      'wxr_Zz9': (base: null, link: request),
      // A whole message, as a chat app copies one.
      'Here you go: $site/join#wxi_Ab-3_x': (base: site, link: invite),
      '$site/join#wxi_Ab-3_x\nIt works for a week.': (base: site, link: invite),
      'Ask me (or use $site/join#wxi_Ab-3_x).': (base: site, link: invite),
      // Out of a page that leads there and names it as it is.
      'https://away.example/?$site/join#wxi_Ab-3_x': (base: site, link: invite),
    };
    for (final MapEntry(key: pasted, value: expected) in table.entries) {
      test('reads ${pasted.trim()}', () {
        final read = readJoinLink(pasted);
        expect(read?.link, expected.link);
        expect(read?.base, expected.base);
      });
    }

    for (final pasted in <String>[
      '',
      '   ',
      'music.example.com',
      site,
      '$site/join',
      '$site/join#',
      '$site/join#wxi_',
      '$site/join#something-else',
      '$site/share/abc#wxi_Ab-3_x',
      '$site/?next=/join#wxi_Ab-3_x',
      'ftp://music.example.com/join#wxi_Ab-3_x',
      'wxi_',
      'wxi_Ab 3',
      'wax invite',
    ]) {
      test('is no link: "$pasted"', () {
        expect(readJoinLink(pasted), isNull);
      });
    }

    test('an invite and a request with the same words are not one', () {
      expect(const InviteLink('x'), isNot(const RequestLink('x')));
      expect(const InviteLink('x'), const InviteLink('x'));
    });
  });

  group('the link in hand', () {
    test('is what the page kept, told apart by its prefix', () {
      final secret = 'wxi_${'Ab-3' * 8}';
      for (final (kept, expected) in <(String?, JoinLink?)>[
        ('wxi_abc', const InviteLink('wxi_abc')),
        ('wxr_abc', const RequestLink('wxr_abc')),
        // Copied with what stood after it in the message.
        ('wxi_abc.', const InviteLink('wxi_abc')),
        ('$secret).', InviteLink(secret)),
        ('${secret}_', InviteLink(secret)),
        ('nonsense', null),
        (null, null),
      ]) {
        final container = appContainer(
          extra: [
            joinLinkStoreProvider.overrideWithValue(FakeJoinLinkStore(kept)),
          ],
        );
        expect(container.read(joinLinkProvider), expected, reason: '$kept');
      }
    });

    test('is kept while held, and gone once dropped', () {
      final store = FakeJoinLinkStore();
      final container = appContainer(
        extra: [joinLinkStoreProvider.overrideWithValue(store)],
      );
      final hand = container.read(joinLinkProvider.notifier);
      hand.hold(const InviteLink('wxi_one'));
      expect(container.read(joinLinkProvider), const InviteLink('wxi_one'));
      expect(store.kept, 'wxi_one');

      // Dropping another link than the one in hand leaves it.
      hand.drop(const InviteLink('wxi_two'));
      expect(store.kept, 'wxi_one');

      hand.drop(const InviteLink('wxi_one'));
      expect(container.read(joinLinkProvider), isNull);
      expect(store.kept, isNull);
    });

    test('dropped with none named, goes whatever it is', () {
      final store = FakeJoinLinkStore('wxr_abc');
      final container = appContainer(
        extra: [joinLinkStoreProvider.overrideWithValue(store)],
      );
      container.read(joinLinkProvider.notifier).drop();
      expect(container.read(joinLinkProvider), isNull);
      expect(store.kept, isNull);
    });

    test('a native build has nothing to read', () {
      expect(createJoinLinkStore().read(), isNull);
    });
  });
}
