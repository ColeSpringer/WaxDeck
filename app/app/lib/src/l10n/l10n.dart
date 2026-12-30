import 'package:flutter/widgets.dart';
import 'package:intl/locale.dart' as intl;
import 'package:waxdeck_ui/waxdeck_ui.dart' show waxLocalizationsDelegates;

import 'explain_error.dart';
import 'gen/app_localizations.dart';

export 'explain_error.dart';
export 'formats.dart';
export 'gen/app_localizations.dart';

/// The single import for the app's copy: `context.l10n.<key>`.
///
/// Non-widget code never reaches through a BuildContext for this. A
/// controller hands the widget layer a code, a token, or a value, and the
/// leaf that draws it is what localizes.
extension L10nX on BuildContext {
  AppLocalizations get l10n => AppLocalizations.of(this);

  /// The one sentence an error surface shows. See [explainError]: the
  /// boundary is the code, and the server's message is the fallback.
  String explain(Object error) => explainError(l10n, error);
}

/// Every delegate a WaxDeck host installs, in one list so the app and
/// the test hosts cannot drift apart: the app's table, then the design
/// system's list, which carries Material's.
const List<LocalizationsDelegate<dynamic>> appLocalizationsDelegates =
    <LocalizationsDelegate<dynamic>>[
      AppLocalizations.delegate,
      ...waxLocalizationsDelegates,
    ];

/// The locales the app offers, English first by construction.
///
/// `basicLocaleListResolution` falls back to `supportedLocales.first`,
/// and gen-l10n emits its list alphabetically: correct today, because
/// en sorts before es, and silently wrong the day a ca or de ARB lands.
/// Pinning it here makes the accident a contract instead.
///
/// Only plain `en` is hoisted: an `en_GB` ARB is a locale of its own,
/// and dropping it would resolve a British device to the template it
/// was written to differ from.
final List<Locale> appSupportedLocales = List<Locale>.unmodifiable([
  const Locale('en'),
  ...AppLocalizations.supportedLocales.where((l) => l != const Locale('en')),
]);

/// What each supported language calls itself.
///
/// Not in the ARB, and beside the list it names rather than in the
/// screen that draws it: a language names itself the same on every
/// screen, and a Spanish reader looking for Spanish on an English
/// interface is looking for "Español". A locale missing from here falls
/// back to its own tag, which `settings_screen_test.dart` asserts never
/// happens for a locale [appSupportedLocales] offers.
const Map<String, String> languageEndonyms = <String, String>{
  'en': 'English',
  'es': 'Español',
};

/// Case and diacritics folded away, both spellings of an accent alike:
/// composed letters mapped, combining marks dropped. Here rather than
/// in any of its callers (the searches, the genre names), which would be
/// two answers to one query.
String foldForSearch(String text) {
  final lower = text.toLowerCase();
  final out = <int>[];
  for (var i = 0; i < lower.length; i++) {
    final unit = lower.codeUnitAt(i);
    if (unit < 0x80) {
      out.add(unit);
      continue;
    }
    // Combining Diacritical Marks: what a decomposed letter carries its
    // accent in, and nothing a query is ever typed with.
    if (unit >= 0x0300 && unit <= 0x036F) continue;
    out.add(_folded[unit] ?? unit);
  }
  return String.fromCharCodes(out);
}

/// The precomposed lowercase Latin letters, by their base.
const Map<String, String> _accented = <String, String>{
  'a': 'àáâãäåāăąǎǟǡǻȁȃȧḁạảấầẩẫậắằẳẵặ',
  'b': 'ḃḅḇ',
  'c': 'çćĉċčḉ',
  'd': 'ďḋḍḏḑḓ',
  'e': 'èéêëēĕėęěȅȇȩḕḗḙḛḝẹẻẽếềểễệ',
  'f': 'ḟ',
  'g': 'ĝğġģǧǵḡ',
  'h': 'ĥȟḣḥḧḩḫẖ',
  'i': 'ìíîïĩīĭįǐȉȋḭḯỉị',
  'j': 'ĵǰ',
  'k': 'ķǩḱḳḵ',
  'l': 'ĺļľḷḹḻḽ',
  'm': 'ḿṁṃ',
  'n': 'ñńņňǹṅṇṉṋ',
  'o': 'òóôõöōŏőơǒǫǭȍȏȫȭȯȱṍṏṑṓọỏốồổỗộớờởỡợ',
  'p': 'ṕṗ',
  'r': 'ŕŗřȑȓṙṛṝṟ',
  's': 'śŝşšșṡṣṥṧṩ',
  't': 'ţťțṫṭṯṱẗ',
  'u': 'ùúûüũūŭůűųưǔǖǘǚǜȕȗṳṵṷṹṻụủứừửữự',
  'v': 'ṽṿ',
  'w': 'ŵẁẃẅẇẉẘ',
  'x': 'ẋẍ',
  'y': 'ýÿŷȳẏẙỳỵỷỹ',
  'z': 'źżžẑẓẕ',
};

final Map<int, int> _folded = <int, int>{
  for (final MapEntry(key: base, value: letters) in _accented.entries)
    for (final unit in letters.codeUnits) unit: base.codeUnitAt(0),
};

/// A stored BCP 47 tag as a Flutter Locale, via intl's parser (dart:ui
/// has no Locale.parse). An unparseable tag answers null: follow the
/// system rather than force a garbage locale.
Locale? localeFromTag(String tag) {
  final parsed = intl.Locale.tryParse(tag);
  if (parsed == null) return null;
  return Locale.fromSubtags(
    languageCode: parsed.languageCode,
    scriptCode: parsed.scriptCode,
    countryCode: parsed.countryCode,
  );
}

/// The locale this build would draw for a stored tag, or null where it
/// would draw none of them.
///
/// `es-MX` is a Spanish this build has and resolves to `es`; `fr` is not
/// a language it has at all. The difference matters because
/// `MaterialApp.locale` is a pin rather than a preference: a locale set
/// there is resolved on its own and the device's own languages are never
/// consulted (`widgets/localizations.dart`, where a non-null locale
/// resolves as a one-element list). Pinning a tag this build cannot draw
/// would answer a Spanish device in English and call it the listener's
/// choice, so an unresolvable tag answers null and the system decides.
Locale? supportedLocaleFor(String tag) {
  final parsed = localeFromTag(tag);
  if (parsed == null) return null;
  final resolved = basicLocaleListResolution(<Locale>[
    parsed,
  ], appSupportedLocales);
  // Resolution always answers something - the first supported locale is
  // its fallback - so what says a tag was understood is that the answer
  // is in the language that was asked for.
  return resolved.languageCode == parsed.languageCode ? resolved : null;
}
