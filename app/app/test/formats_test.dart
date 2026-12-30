import 'package:flutter/widgets.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:intl/date_symbol_data_local.dart';
import 'package:waxdeck/src/l10n/l10n.dart';

/// The app's dates, relative phrases, and byte sizes, at both locales.
///
/// `initializeDateFormatting` is here and nowhere in the app: the global
/// Material delegate loads the symbols for every bundled locale as it
/// resolves, and these tests bypass it by looking the table up directly.
void main() {
  late AppLocalizations en;
  late AppLocalizations es;

  setUpAll(() async {
    await initializeDateFormatting();
    en = await AppLocalizations.delegate.load(const Locale('en'));
    es = await AppLocalizations.delegate.load(const Locale('es'));
  });

  test('a day somebody plans by says its weekday, and one in another year '
      'its year', () {
    final day = DateTime(2027, 1, 1, 12);
    expect(en.formatWeekday(day), 'Friday, January 1');
    expect(es.formatWeekday(day), 'viernes, 1 de enero');
    expect(en.formatDay(day, now: DateTime(2027, 6)), 'Jan 1');
    expect(en.formatDay(day, now: DateTime(2026, 12, 25)), 'Jan 1, 2027');
  });

  group('dates', () {
    final at = DateTime(2026, 8, 12, 15, 4);

    test('a day reads as a day, not as an ISO stamp', () {
      expect(en.formatDate(at), 'Aug 12, 2026');
      expect(es.formatDate(at), '12 ago 2026');
    });

    test('the es month abbreviations the server pages hand-copy hold', () {
      // server/internal/pagetext/es.go copies these from intl, so the
      // share and status pages agree with the app; an intl bump that
      // moves one has to move both, and this is what reds first.
      const copied = [
        'ene',
        'feb',
        'mar',
        'abr',
        'may',
        'jun',
        'jul',
        'ago',
        'sept',
        'oct',
        'nov',
        'dic',
      ];
      for (var month = 1; month <= 12; month++) {
        expect(
          es.formatDate(DateTime(2026, month, 3)),
          '3 ${copied[month - 1]} 2026',
        );
      }
    });

    test('a stamp carries the time of day', () {
      // The gap before the meridiem is CLDR's narrow no-break space, not
      // a plain one. Pinned here because it is invisible in a diff and a
      // `find.text` written with a space would never match.
      expect(en.formatStamp(at), 'Aug 12, 2026 3:04 PM');
      // Spanish is a 24-hour locale, which is the whole reason this is
      // CLDR's job rather than a padLeft.
      expect(es.formatStamp(at), '12 ago 2026 15:04');
    });

    test('a day without its year keeps both shapes', () {
      expect(en.formatMonthDay(at), 'Aug 12');
      expect(en.formatMonthDayNumeric(at), '8/12');
      expect(es.formatMonthDay(at), '12 ago');
      expect(es.formatMonthDayNumeric(at), '12/8');
    });

    test('a date known no closer is said as its month or its year', () {
      expect(en.formatMonthYear(at), 'Aug 2026');
      expect(es.formatMonthYear(at), 'ago 2026');
      expect(en.formatYear(at), '2026');
      expect(es.formatYear(at), '2026');
    });
  });

  group('relative phrases', () {
    final now = DateTime.utc(2026, 8, 12, 12);
    DateTime ago(Duration d) => now.subtract(d);

    test('the compact family, as the audit log draws it', () {
      expect(en.relativeCompact(ago(Duration.zero), now: now), 'just now');
      expect(
        en.relativeCompact(ago(const Duration(seconds: 30)), now: now),
        'just now',
      );
      expect(
        en.relativeCompact(ago(const Duration(minutes: 3)), now: now),
        '3m ago',
      );
      expect(
        en.relativeCompact(ago(const Duration(hours: 2)), now: now),
        '2h ago',
      );
      expect(
        en.relativeCompact(ago(const Duration(days: 3)), now: now),
        '3d ago',
      );
      // Thirty days is the boundary: a month, not thirty days.
      expect(
        en.relativeCompact(ago(const Duration(days: 29)), now: now),
        '29d ago',
      );
      expect(
        en.relativeCompact(ago(const Duration(days: 30)), now: now),
        '1mo ago',
      );
      expect(
        en.relativeCompact(ago(const Duration(days: 400)), now: now),
        '13mo ago',
      );
    });

    test('the spaced family, as the dashboard draws it', () {
      expect(
        en.relativeSpaced(ago(const Duration(minutes: 12)), now: now),
        '12 min ago',
      );
      expect(
        en.relativeSpaced(ago(const Duration(hours: 3)), now: now),
        '3 h ago',
      );
      expect(
        en.relativeSpaced(ago(const Duration(days: 2)), now: now),
        '2 d ago',
      );
      // A server clock a little ahead of this one is not the future.
      expect(
        en.relativeSpaced(now.add(const Duration(minutes: 5)), now: now),
        'just now',
      );
      // Under a minute is not "0 min ago".
      expect(
        en.relativeSpaced(ago(const Duration(seconds: 40)), now: now),
        'just now',
      );
      expect(
        en.relativeSpaced(ago(const Duration(seconds: 61)), now: now),
        '1 min ago',
      );
    });

    test('the forward family, as a schedule draws it', () {
      expect(
        en.relativeUntil(now.subtract(const Duration(minutes: 1)), now: now),
        'due now',
      );
      expect(
        en.relativeUntil(now.add(const Duration(minutes: 12)), now: now),
        'in 12 min',
      );
      expect(
        en.relativeUntil(now.add(const Duration(seconds: 40)), now: now),
        'in under a minute',
      );
      expect(
        en.relativeUntil(now.add(const Duration(hours: 3)), now: now),
        'in 3 h',
      );
      expect(
        en.relativeUntil(now.add(const Duration(days: 2)), now: now),
        'in 2 d',
      );
    });

    test('another language puts the same phrases the other way round', () {
      expect(es.relativeCompact(ago(Duration.zero), now: now), 'ahora mismo');
      expect(
        es.relativeCompact(ago(const Duration(hours: 2)), now: now),
        'hace 2 h',
      );
      expect(
        es.relativeSpaced(ago(const Duration(minutes: 12)), now: now),
        'hace 12 min',
      );
      expect(
        es.relativeUntil(now.add(const Duration(days: 2)), now: now),
        'en 2 d',
      );
      expect(
        es.relativeUntil(now.add(const Duration(seconds: 40)), now: now),
        'en menos de un minuto',
      );
    });
  });

  group('bytes', () {
    test('the largest unit that leaves a number worth reading', () {
      expect(en.formatBytes(0), '0 B');
      expect(en.formatBytes(1), '1 B');
      expect(en.formatBytes(1024), '1 KB');
      expect(en.formatBytes(640 * 1024), '640 KB');
      expect(en.formatBytes(1024 * 1024), '1.0 MB');
      expect(en.formatBytes((12.4 * 1024 * 1024).round()), '12.4 MB');
      expect(en.formatBytes(1024 * 1024 * 1024), '1.0 GB');
      expect(en.formatBytes((1.5 * 1024 * 1024 * 1024).round()), '1.5 GB');
      expect(en.formatBytes(1024 * 1024 * 1024 * 1024), '1.0 TB');
      expect(en.formatBytes(1843 * 1024 * 1024 * 1024), '1.8 TB');
    });

    test('every unit groups, or none of them would agree', () {
      // Each unit's band runs to 1023, so all four reach four digits and
      // a screen showing two of them would otherwise draw one grouped
      // and one not.
      expect(en.formatBytes(1023), '1,023 B');
      expect(en.formatBytes(1023 * 1024), '1,023 KB');
      expect(en.formatBytes(1023 * 1024 * 1024), '1,023.0 MB');
    });

    test('the separators follow the locale', () {
      expect(es.formatBytes((12.4 * 1024 * 1024).round()), '12,4 MB');
      expect(es.formatBytes(640 * 1024), '640 KB');
      // Spanish groups with a period where English uses a comma, which
      // is the whole reason this is a number format rather than a
      // toStringAsFixed.
      expect(es.formatBytes(1023 * 1024), '1.023 KB');
    });
  });

  group('sentences', () {
    test('joins independent clauses with a full stop, the same in es', () {
      expect(
        en.sentences(['1 added to the queue', '2 had no audio to stream yet']),
        '1 added to the queue. 2 had no audio to stream yet',
      );
      expect(
        es.sentences(['1 añadido a la cola', '2 sin audio']),
        '1 añadido a la cola. 2 sin audio',
      );
    });

    test('keeps the commas inside a clause and a lone clause as it is', () {
      expect(
        en.sentences(['FLAC, lossless, 44.1 kHz', 'MP3, 128 kbps']),
        'FLAC, lossless, 44.1 kHz. MP3, 128 kbps',
      );
      expect(en.sentences(['1 added to the queue']), '1 added to the queue');
      expect(en.sentences(const <String>[]), '');
    });
  });

  group('speeds', () {
    test('a speed reads with the decimal mark of the language', () {
      expect(en.formatMbps(2.5), '2.5 Mbit/s');
      expect(es.formatMbps(2.5), '2,5 Mbit/s');
      expect(en.formatMbps(10), '10 Mbit/s');
    });

    test('either mark reads as a decimal mark', () {
      for (final l10n in [en, es]) {
        expect(l10n.readDecimal('2.5'), 2.5);
        expect(l10n.readDecimal('2,5'), 2.5);
        expect(l10n.readDecimal(' 12 '), 12);
        expect(l10n.readDecimal('.5'), 0.5);
        expect(l10n.readDecimal(',25'), 0.25);
      }
    });

    test("the language's own thousands mark before three digits groups", () {
      expect(en.readDecimal('1,000'), 1000);
      expect(en.readDecimal('1.000'), 1);
      expect(es.readDecimal('1.000'), 1000);
      expect(es.readDecimal('1,000'), 1);
      expect(en.readDecimal('1,50'), 1.5);
      expect(es.readDecimal('1.50'), 1.5);
      // Nobody groups a leading zero.
      expect(en.readDecimal('0,125'), 0.125);
      expect(es.readDecimal('0.125'), 0.125);
    });

    test('anything else is no number', () {
      for (final text in [
        '',
        '.',
        'fast',
        '2 Mbit/s',
        '-1',
        '1e3',
        '1,000.5',
        '1.2.3',
      ]) {
        expect(en.readDecimal(text), isNull, reason: text);
      }
    });

    test('a field shows the stored speed in Mbit/s', () {
      expect(en.mbpsField(1536), '1.536');
      expect(es.mbpsField(1536), '1,536');
      expect(en.mbpsField(10000000), '10000');
      expect(en.mbpsField(1), '0.001');
      expect(en.mbpsField(0), '0');
      // What it shows reads back as the same speed.
      for (final l10n in [en, es]) {
        for (final kbps in [1, 500, 1536, 1000000]) {
          expect(l10n.readMbps(l10n.mbpsField(kbps)), kbps);
        }
      }
    });

    test('a typed speed is read in kbit/s', () {
      expect(en.readMbps('2.5'), 2500);
      expect(es.readMbps('2,5'), 2500);
      expect(en.readMbps(''), 0);
      expect(en.readMbps('   '), 0);
      expect(en.readMbps('0'), 0);
      expect(en.readMbps('fast'), isNull);
      // Above zero never becomes no limit.
      expect(en.readMbps('0.0001'), 1);
    });
  });
}
