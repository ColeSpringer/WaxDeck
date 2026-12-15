import 'dart:async';
import 'dart:collection';

import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/artwork/pin_refresh.dart';
import 'package:waxdeck_api/waxdeck_api.dart' show itemLookupCap;
import 'package:waxdeck_data/waxdeck_data.dart';

const _pace = Duration(milliseconds: 250);
const _retry = Duration(minutes: 2);
const _rungs = <int>[1024, 256];

String _art(String pid, String version) => '/api/v1/items/$pid/art?v=$version';

/// Pins held in memory, a gate the test moves, and a server that answers
/// what the test says.
class _Harness {
  _Harness() {
    refresh = PinRefresh(
      pins: store,
      gate: gate,
      reachable: () => reachable,
      versions: _versions,
      fetch: _fetch,
      drop: _drop,
      remember: (owed) async => remembered.add(owed),
      landed: landed.add,
      rungs: _rungs,
      pace: _pace,
      retryAfter: _retry,
    );
  }

  final _Pins store = _Pins();
  final _Gate gate = _Gate();
  late final PinRefresh refresh;

  /// Every request, in order: `look` and its pids, or the size fetched.
  final List<String> asked = <String>[];

  /// The version each item's cover has on the server, null for none; an
  /// item left out is not answered for.
  final Map<String, String?> server = <String, String?>{};

  /// What a fetch answers, by `pid/size`; anything else is pinned.
  final Map<String, PinAnswer> answers = <String, PinAnswer>{};

  /// Set, a lookup is not answered.
  bool lookupsFail = false;

  /// Whether the server is known to be reachable.
  bool reachable = true;

  /// Held, a fetch waits on it.
  Completer<void>? hold;

  final List<bool> remembered = <bool>[];
  final List<String> landed = <String>[];
  final List<String> dropped = <String>[];

  /// Pins [pid] at every size under [version].
  void pin(String pid, String version) {
    for (final rung in _rungs) {
      store.add(_record(pid, rung, _art(pid, version)));
    }
  }

  Future<Map<String, String?>> _versions(List<String> pids) async {
    asked.add('look ${pids.join(',')}');
    if (lookupsFail) throw StateError('no answer');
    return {
      for (final pid in pids)
        if (server.containsKey(pid))
          pid: switch (server[pid]) {
            final version? => _art(pid, version),
            null => null,
          },
    };
  }

  Future<PinAnswer> _fetch(PinCursor at, String artUrl) async {
    final name = '${at.pid}/${at.sizePx}';
    asked.add(name);
    if (hold case final held?) await held.future;
    final answer = answers[name] ?? PinAnswer.pinned;
    if (answer == PinAnswer.pinned) {
      store.add(_record(at.pid, at.sizePx, artUrl));
    }
    return answer;
  }

  Future<void> _drop(String pid, List<ArtworkPinRecord> pins) async {
    dropped.add(pid);
    pins.forEach(store.remove);
  }

  /// Lets a whole pass run: more than its paces add up to.
  Future<void> run(WidgetTester tester) => tester.pump(_pace * 40);
}

ArtworkPinRecord _record(String pid, int sizePx, String artUrl) =>
    ArtworkPinRecord(
      pid: pid,
      sizePx: sizePx,
      artUrl: artUrl,
      etag: '"$sizePx"',
      localPath: '/art/$pid-$sizePx.img',
      sizeBytes: 1,
      pinnedAt: DateTime.utc(2026, 11, 18),
    );

void main() {
  testWidgets('after a catalog move, only the sizes whose version moved '
      'are fetched again, one request at a time no faster than the '
      'pace', (tester) async {
    final h = _Harness()
      ..pin('tr-1', 'a')
      ..pin('tr-2', 'a')
      ..pin('tr-3', 'a');
    h.server.addAll({'tr-1': 'a', 'tr-2': 'b', 'tr-3': 'a'});
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await tester.pump();
    expect(h.asked, ['look tr-1,tr-2,tr-3']);
    await tester.pump(_pace - const Duration(milliseconds: 1));
    expect(h.asked, hasLength(1));
    await tester.pump(const Duration(milliseconds: 1));
    expect(h.asked.last, 'tr-2/1024');
    await h.run(tester);

    expect(h.asked, ['look tr-1,tr-2,tr-3', 'tr-2/1024', 'tr-2/256']);
    expect(h.store.urlOf('tr-2', 256), _art('tr-2', 'b'));
    expect(h.landed, ['tr-2']);
    expect(h.remembered, [true, false]);
  });

  testWidgets('a pin fetched under no version is fetched again under the '
      'versioned URL', (tester) async {
    final h = _Harness();
    for (final rung in _rungs) {
      h.store.add(_record('tr-1', rung, '/api/v1/items/tr-1/art'));
    }
    h.server['tr-1'] = 'a';
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await h.run(tester);

    expect(h.asked, ['look tr-1', 'tr-1/1024', 'tr-1/256']);
    expect(h.store.urlOf('tr-1', 1024), _art('tr-1', 'a'));
  });

  testWidgets('items are looked up a batch of the lookup cap at a time', (
    tester,
  ) async {
    final h = _Harness();
    for (var i = 0; i < itemLookupCap + 20; i++) {
      final pid = 'tr-${i.toString().padLeft(3, '0')}';
      h
        ..pin(pid, 'a')
        ..server[pid] = 'a';
    }
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await h.run(tester);

    expect(h.asked, hasLength(2));
    expect(h.asked.first.split(','), hasLength(itemLookupCap));
    expect(h.asked.last.split(','), hasLength(20));
  });

  testWidgets('an item answered with no cover has its pins dropped, and one '
      'not answered for keeps them', (tester) async {
    final h = _Harness()
      ..pin('tr-1', 'a')
      ..pin('tr-2', 'a');
    h.server['tr-1'] = null;
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await h.run(tester);

    expect(h.asked, ['look tr-1,tr-2']);
    expect(h.dropped, ['tr-1']);
    expect(h.landed, ['tr-1']);
    expect(h.store.urlOf('tr-2', 1024), _art('tr-2', 'a'));
  });

  testWidgets('a cover the server refuses keeps its pin, holds back none '
      'after it, and is fetched again at the next move', (tester) async {
    final h = _Harness()
      ..pin('tr-1', 'a')
      ..pin('tr-2', 'a');
    h.server.addAll({'tr-1': 'b', 'tr-2': 'b'});
    h.answers['tr-1/1024'] = PinAnswer.refused;
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await h.run(tester);
    expect(h.asked, [
      'look tr-1,tr-2',
      'tr-1/1024',
      'tr-1/256',
      'tr-2/1024',
      'tr-2/256',
    ]);
    expect(h.store.urlOf('tr-1', 1024), _art('tr-1', 'a'));
    expect(h.remembered.last, isFalse);

    h
      ..asked.clear()
      ..answers.clear()
      ..refresh.request();
    await h.run(tester);
    expect(h.asked, ['look tr-1,tr-2', 'tr-1/1024']);
  });

  group('a download held with a size unpinned', () {
    testWidgets('is looked up and pinned under its versioned URL', (
      tester,
    ) async {
      final h = _Harness()..store.add(_record('tr-1', 1024, _art('tr-1', 'a')));
      h.server.addAll({'tr-1': 'a', 'tr-2': 'c'});
      addTearDown(h.refresh.dispose);

      h.refresh.want({'tr-1', 'tr-2'});
      await h.run(tester);

      expect(h.asked, ['look tr-1,tr-2', 'tr-1/256', 'tr-2/1024', 'tr-2/256']);
      expect(h.store.urlOf('tr-2', 256), _art('tr-2', 'c'));
      expect(h.landed, ['tr-1', 'tr-2']);
      // Making pins owes no compare.
      expect(h.remembered, isEmpty);
    });

    testWidgets('one with no cover costs no fetch, and no lookup at the next '
        'reach until the catalog moves', (tester) async {
      final h = _Harness();
      h.server['tr-1'] = null;
      addTearDown(h.refresh.dispose);

      h.refresh.want({'tr-1'});
      await h.run(tester);
      h.refresh.want({'tr-1'});
      await h.run(tester);
      expect(h.asked, ['look tr-1']);

      h.server['tr-1'] = 'a';
      h.refresh.request();
      await h.run(tester);
      expect(h.asked, ['look tr-1', 'look tr-1', 'tr-1/1024', 'tr-1/256']);
    });

    testWidgets('one whose every size is pinned asks nothing, and nor does '
        'the gate', (tester) async {
      final h = _Harness()..pin('tr-1', 'a');
      addTearDown(h.refresh.dispose);

      h.refresh.want({'tr-1'});
      await h.run(tester);

      expect(h.asked, isEmpty);
      expect(h.gate.asks, 0);
    });
  });

  testWidgets('with nothing pinned a catalog move asks nothing, and nor does '
      'the gate', (tester) async {
    final h = _Harness();
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await h.run(tester);

    expect(h.asked, isEmpty);
    expect(h.gate.asks, 0);
    expect(h.remembered, [true, false]);
  });

  testWidgets('with the gate shut every item is still looked up and the '
      'version each names is served, and only the fetches wait for it', (
    tester,
  ) async {
    final h = _Harness()
      ..pin('tr-1', 'a')
      ..pin('tr-2', 'a')
      ..pin('tr-3', 'a');
    h.server.addAll({'tr-1': 'b', 'tr-2': 'c', 'tr-3': 'a'});
    h.gate.open = false;
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await h.run(tester);
    expect(h.asked, ['look tr-1,tr-2,tr-3']);
    expect(h.refresh.servedVersion('tr-1'), 'b');
    expect(h.refresh.servedVersion('tr-2'), 'c');
    expect(h.refresh.servedVersion('tr-3'), 'a');
    expect(h.landed, ['tr-1', 'tr-2'], reason: 'what draws them reads it');
    expect(h.remembered, [true]);

    // Nothing moved since: a wait later nothing is looked up again.
    await tester.pump(_retry);
    await h.run(tester);
    expect(h.asked, ['look tr-1,tr-2,tr-3']);
    expect(h.landed, ['tr-1', 'tr-2']);

    h.gate.set(true);
    await h.run(tester);
    expect(h.asked, [
      'look tr-1,tr-2,tr-3',
      'tr-1/1024',
      'tr-1/256',
      'tr-2/1024',
      'tr-2/256',
    ]);
    expect(h.remembered, [true, false]);
  });

  testWidgets('with the server out of reach nothing is looked up, and a '
      'wait after it is back the lookup goes out on a network that holds '
      'the fetches back', (tester) async {
    final h = _Harness()..pin('tr-1', 'a');
    h.server['tr-1'] = 'b';
    h.gate.open = false;
    h.reachable = false;
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await h.run(tester);
    await tester.pump(_retry);
    await h.run(tester);
    expect(h.asked, isEmpty);
    expect(h.remembered, [true]);

    h.reachable = true;
    await tester.pump(_retry);
    await h.run(tester);
    expect(h.asked, ['look tr-1']);
    expect(h.refresh.servedVersion('tr-1'), 'b');
    expect(h.remembered, [true]);
  });

  testWidgets('the gate shutting during a pass stops it before the next '
      'fetch', (tester) async {
    final h = _Harness()..pin('tr-1', 'a');
    h.server['tr-1'] = 'b';
    h.hold = Completer<void>();
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await h.run(tester);
    expect(h.asked, ['look tr-1', 'tr-1/1024']);
    h.gate.set(false);
    h.hold!.complete();
    h.hold = null;
    await h.run(tester);
    expect(h.asked, ['look tr-1', 'tr-1/1024']);

    h.gate.set(true);
    await h.run(tester);
    expect(h.asked, ['look tr-1', 'tr-1/1024', 'tr-1/256']);
    expect(h.remembered.last, isFalse);
  });

  testWidgets('a fetch not answered stops the pass, which is made again a '
      'wait later, asking nothing it brought up to date and looking nothing '
      'up again', (tester) async {
    final h = _Harness()
      ..pin('tr-1', 'a')
      ..pin('tr-2', 'a');
    h.server.addAll({'tr-1': 'b', 'tr-2': 'b'});
    h.answers['tr-2/1024'] = PinAnswer.unanswered;
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await h.run(tester);
    expect(h.asked, ['look tr-1,tr-2', 'tr-1/1024', 'tr-1/256', 'tr-2/1024']);
    expect(h.remembered, [true]);

    h
      ..asked.clear()
      ..answers.clear();
    await tester.pump(_retry);
    await h.run(tester);
    expect(h.asked, ['tr-2/1024', 'tr-2/256']);
    expect(h.remembered, [true, false]);
  });

  testWidgets('a lookup not answered stops the pass, which is made again a '
      'wait later', (tester) async {
    final h = _Harness()..pin('tr-1', 'a');
    h
      ..server['tr-1'] = 'b'
      ..lookupsFail = true;
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await h.run(tester);
    expect(h.asked, ['look tr-1']);
    expect(h.refresh.servedVersion('tr-1'), isNull);

    h.lookupsFail = false;
    await tester.pump(_retry);
    await h.run(tester);
    expect(h.asked, ['look tr-1', 'look tr-1', 'tr-1/1024', 'tr-1/256']);
    expect(h.remembered, [true, false]);
  });

  testWidgets('a move during a pass makes one more after it, and the compare '
      'stays owed until that one ends', (tester) async {
    final h = _Harness()..pin('tr-1', 'a');
    h.server['tr-1'] = 'b';
    h.hold = Completer<void>();
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await h.run(tester);
    h.server['tr-1'] = 'c';
    h.refresh
      ..request()
      ..request();
    h.hold!.complete();
    h.hold = null;
    await h.run(tester);

    expect(h.asked, [
      'look tr-1',
      'tr-1/1024',
      'tr-1/256',
      'look tr-1',
      'tr-1/1024',
      'tr-1/256',
    ]);
    expect(h.store.urlOf('tr-1', 256), _art('tr-1', 'c'));
    expect(h.remembered, [true, false]);
  });

  testWidgets('a compare owed while the catalog moves is kept past a pass '
      'under way, and made only at the move that follows', (tester) async {
    final h = _Harness()..pin('tr-1', 'a');
    h.server['tr-1'] = 'b';
    h.hold = Completer<void>();
    addTearDown(h.refresh.dispose);

    h.refresh.owe();
    await h.run(tester);
    expect(h.asked, isEmpty);
    expect(h.remembered, [true]);

    h.refresh.request();
    await h.run(tester);
    h.refresh.owe();
    h.hold!.complete();
    h.hold = null;
    await h.run(tester);
    expect(h.asked, ['look tr-1', 'tr-1/1024', 'tr-1/256']);
    expect(h.remembered, [true], reason: 'the catalog still moves');

    h.server['tr-1'] = 'c';
    h.refresh.request();
    await h.run(tester);
    expect(h.asked.skip(3), ['look tr-1', 'tr-1/1024', 'tr-1/256']);
    expect(h.remembered, [true, false]);
  });

  testWidgets('forgetting drops a pass under way: nothing more is asked', (
    tester,
  ) async {
    final h = _Harness()
      ..pin('tr-1', 'a')
      ..pin('tr-2', 'a');
    h.server.addAll({'tr-1': 'b', 'tr-2': 'b'});
    h.hold = Completer<void>();
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await h.run(tester);
    h.refresh.forget();
    h.hold!.complete();
    h.hold = null;
    await h.run(tester);
    await tester.pump(_retry);

    expect(h.asked, ['look tr-1,tr-2', 'tr-1/1024']);
  });

  testWidgets('a pin store that cannot be read is tried again a wait later, '
      'not at once', (tester) async {
    final h = _Harness()..pin('tr-1', 'a');
    h.server['tr-1'] = 'b';
    h.store.fails = true;
    addTearDown(h.refresh.dispose);

    h.refresh.request();
    await h.run(tester);
    expect(h.store.reads, 1);
    expect(h.asked, isEmpty);

    h.store.fails = false;
    await tester.pump(_retry);
    await h.run(tester);
    expect(h.asked, ['look tr-1', 'tr-1/1024', 'tr-1/256']);
  });
}

class _Gate implements TransferGate {
  bool open = true;
  final StreamController<bool> _changes = StreamController<bool>.broadcast(
    sync: true,
  );

  void set(bool value) {
    open = value;
    _changes.add(value);
  }

  /// How often it was asked in full.
  int asks = 0;

  @override
  Future<bool> isOpen() async {
    asks++;
    return open;
  }

  /// Like the gate the app builds, it tells each new listener where it
  /// stands, a moment after it listens.
  @override
  Stream<bool> get changes => Stream<bool>.multi((listener) {
    final heard = _changes.stream.listen(listener.add);
    scheduleMicrotask(() {
      if (!listener.isClosed) listener.add(open);
    });
    listener.onCancel = heard.cancel;
  });
}

/// Pins in memory, in the order the store reads them.
class _Pins implements ArtworkPinStore {
  final SplayTreeMap<String, ArtworkPinRecord> _held =
      SplayTreeMap<String, ArtworkPinRecord>();

  bool fails = false;

  /// How often a page was read.
  int reads = 0;

  String _key(String pid, int sizePx) => '$pid/${sizePx.toString().padLeft(5)}';

  String? urlOf(String pid, int sizePx) => _held[_key(pid, sizePx)]?.artUrl;

  void add(ArtworkPinRecord pin) => _held[_key(pin.pid, pin.sizePx)] = pin;

  void remove(ArtworkPinRecord pin) => _held.remove(_key(pin.pid, pin.sizePx));

  @override
  Future<List<ArtworkPinRecord>> pinsAfter(
    PinCursor? after, {
    required int limit,
  }) async {
    reads++;
    if (fails) throw StateError('the database is closed');
    final from = after == null ? null : _key(after.pid, after.sizePx);
    return [
      for (final entry in _held.entries)
        if (from == null || entry.key.compareTo(from) > 0) entry.value,
    ].take(limit).toList();
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}
