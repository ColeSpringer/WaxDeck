import 'dart:convert';

import 'package:test/test.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

/// A preference change made offline waits as a patch: the fields it
/// changed, in the wire's own spelling, laid over whatever the document
/// holds when it is finally sent. A whole document replayed later would
/// put back every field another device changed in the meantime.
void main() {
  const base = Prefs(
    timezone: 'America/Denver',
    locale: 'en-US',
    radioFavorites: ['RS-1'],
    pinned: ['AL-1'],
  );

  group('a patch', () {
    test('names only what changed', () {
      final to = base.copyWith(pinned: ['AL-1', 'AL-2']);

      expect(prefsPatch(base, to), {
        'pinned': ['AL-1', 'AL-2'],
      });
    });

    test('names a cleared field as null', () {
      const to = Prefs(
        timezone: 'America/Denver',
        radioFavorites: ['RS-1'],
        pinned: ['AL-1'],
      );

      expect(prefsPatch(base, to), {'locale': null});
    });

    test('carries an emptied list as a value, not a clear', () {
      // What makes the last unpin stick once it is sent.
      final to = base.copyWith(radioFavorites: const <String>[]);

      expect(prefsPatch(base, to), {'radioFavorites': <Object?>[]});
    });

    test('is empty when nothing changed', () {
      const same = Prefs(
        timezone: 'America/Denver',
        locale: 'en-US',
        radioFavorites: ['RS-1'],
        pinned: ['AL-1'],
      );

      expect(prefsPatch(base, same), isEmpty);
    });
  });

  group('the list orders', () {
    // Merged per list rather than replaced, as setListOrder writes them:
    // another device's order for another list is not this change's to
    // overwrite.
    const ordered = Prefs(listOrders: {'artists': 'count', 'albums': 'label'});

    test('a patch names only the order that changed', () {
      final to = ordered.copyWith(
        listOrders: {'artists': 'count', 'albums': 'added'},
      );

      expect(prefsPatch(ordered, to), {
        'listOrders': {'albums': 'added'},
      });
    });

    test('a patch names an order that went as null', () {
      final to = ordered.copyWith(listOrders: {'artists': 'count'});

      expect(prefsPatch(ordered, to), {
        'listOrders': {'albums': null},
      });
    });

    test('an order merges into those the document holds', () {
      const elsewhere = Prefs(listOrders: {'artists': 'count'});

      final patched = applyPrefsPatch(elsewhere, {
        'listOrders': {'albums': 'added'},
      });

      expect(patched.listOrders, {'artists': 'count', 'albums': 'added'});
    });

    test('a null order removes that order alone', () {
      final patched = applyPrefsPatch(ordered, {
        'listOrders': {'albums': null},
      });

      expect(patched.listOrders, {'artists': 'count'});
    });

    test('two waiting patches keep both orders', () {
      expect(
        mergePrefsPatches(
          {
            'listOrders': {'albums': 'label'},
            'locale': 'es',
          },
          {
            'listOrders': {'artists': 'count'},
            'pinned': ['AL-1'],
          },
        ),
        {
          'listOrders': {'albums': 'label', 'artists': 'count'},
          'locale': 'es',
          'pinned': ['AL-1'],
        },
      );
    });

    test('what was sent of them is settled per sort', () {
      expect(
        unsettledPrefsPatch(
          {
            'listOrders': {'albums': 'label', 'artists': 'count'},
          },
          {
            'listOrders': {'albums': 'label'},
          },
        ),
        {
          'listOrders': {'artists': 'count'},
        },
      );
    });
  });

  test('a later patch replaces a list rather than joining it', () {
    expect(
      mergePrefsPatches(
        {
          'pinned': ['AL-1'],
        },
        {
          'pinned': ['AL-2'],
        },
      ),
      {
        'pinned': ['AL-2'],
      },
    );
  });

  group('what is left of a patch once another is settled', () {
    test('keeps the fields the settled one does not name', () {
      expect(
        unsettledPrefsPatch(
          {
            'pinned': ['AL-1', 'AL-2'],
            'locale': 'es',
          },
          {
            'pinned': ['AL-1', 'AL-2'],
          },
        ),
        {'locale': 'es'},
      );
    });

    test('keeps a field whose value moved on since', () {
      expect(
        unsettledPrefsPatch(
          {
            'pinned': ['AL-1', 'AL-2', 'AL-3'],
          },
          {
            'pinned': ['AL-1', 'AL-2'],
          },
        ),
        {
          'pinned': ['AL-1', 'AL-2', 'AL-3'],
        },
      );
    });

    test('drops a field settled at the same value, however spelled', () {
      expect(
        unsettledPrefsPatch(
          {
            'listOrders': {'year': 'name', 'genre': 'count'},
            'locale': null,
          },
          {
            'listOrders': {'genre': 'count', 'year': 'name'},
            'locale': null,
          },
        ),
        isEmpty,
      );
    });
  });

  group('applying a patch', () {
    test('keeps every field it does not name', () {
      // The document moved on another device since the patch was made.
      const moved = Prefs(
        timezone: 'Europe/Madrid',
        pinned: ['AL-9'],
        crossfadeSeconds: 4,
      );

      final patched = applyPrefsPatch(moved, {
        'locale': 'es',
        'crossfadeSeconds': 2.5,
      });

      expect(patched.timezone, 'Europe/Madrid');
      expect(patched.pinned, ['AL-9']);
      expect(patched.locale, 'es');
      expect(patched.crossfadeSeconds, 2.5);
    });

    test('clears a field the patch names as null', () {
      final patched = applyPrefsPatch(base, {'locale': null});

      expect(patched.locale, isNull);
      expect(patched.timezone, 'America/Denver');
    });

    test('survives the patch being stored as text', () {
      const to = Prefs(
        timezone: 'Europe/Madrid',
        radioFavorites: ['RS-2'],
        radioScrobbleMutedStations: ['RS-3'],
        pinned: <String>[],
        sharedStatsOptOut: true,
        crossfadeSeconds: 2.5,
        replayGain: true,
        radioScrobbleOptOut: false,
        identifyOptOut: true,
        browseShowUnknown: false,
        listOrders: {'genre': 'count', 'year': 'name'},
        autoplay: false,
      );

      final stored = jsonDecode(jsonEncode(prefsPatch(base, to)));
      final patched = applyPrefsPatch(base, stored as Map<String, Object?>);

      expect(patched.timezone, 'Europe/Madrid');
      expect(patched.locale, isNull);
      expect(patched.radioFavorites, ['RS-2']);
      expect(patched.radioScrobbleMutedStations, ['RS-3']);
      expect(patched.pinned, isEmpty);
      expect(patched.sharedStatsOptOut, isTrue);
      expect(patched.crossfadeSeconds, 2.5);
      expect(patched.replayGain, isTrue);
      expect(patched.radioScrobbleOptOut, isFalse);
      expect(patched.identifyOptOut, isTrue);
      expect(patched.browseShowUnknown, isFalse);
      expect(patched.listOrders, {'genre': 'count', 'year': 'name'});
      expect(patched.autoplay, isFalse);
    });
  });
}
