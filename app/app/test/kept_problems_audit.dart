/// A problem is said through a call that keeps it.
///
/// Every error and warning the app raises is a row on the bell until it is
/// read there or its bar is closed by hand: `ShellMessenger.problem` and
/// `problemLocalized`, and `AskedFrom.failed`. The others, `answer`,
/// `answerLocalized`, `report`, `reportLocalized` and `AskedFrom.say`, are
/// for what went well, and forget it. Nothing in the compiler says which a
/// sentence is. This reads every library of `lib/` that names one of them
/// and fails a call of those five
///
///  * in a `catch`, or in the closure a `catchError`, a `handleError` or an
///    `onError:` is given;
///  * whose text (or `details`) comes from a function of
///    `l10n/explain_error.dart` that words a failure, or from a
///    `warnings` or a `writeBackFailures`, the condition that picks a line
///    of it included; or that is made because one of those two is not empty.
///
/// The text is read through locals and what is added to them, private
/// fields, closures, conditions, and what the functions and getters of
/// `lib/` return. A function that passes its own parameter on as the text is
/// judged where it is called, in any library. One that hands the same
/// parameter to a call that keeps it too chooses between the two itself: it
/// is judged only where a `bool` parameter makes the choice and the call
/// leaves it, or writes it out, on the side that forgets.
///
/// It also fails a problem whose channel and subject no code of `lib/`
/// settles: no `answer` or `say` names both, and no `withdraw` or `settled`,
/// so what was mended stays on the bell. Subjects are compared by the text
/// around what is filled in (`cover:$pid`), and one with none matches any. A
/// function given the two settles them for the callers that may reach its
/// settling call: one that writes out, or leaves, the other side of a `bool`
/// parameter that call is under does not. `AskedFrom.refused` is held to
/// this too, as it keeps a refusal whose dialog is gone.
///
/// What it cannot see:
///
///  * a problem in fixed words outside a `catch` ("Could not load more"),
///    or one told by anything but those two lists: `stripsOwed`, an
///    outcome's name, a failed job's own `error`;
///  * a function with no text of its own that says something, called in a
///    `catch`; a `catch` that only sets what is said after it;
///  * a closure written in a `catch`, which runs later: a Retry's outcome;
///  * a text handed over through a constructor, or as the argument of a
///    callback or of a call torn off;
///  * a function that chooses by anything but a `bool` parameter.
///
/// `AskedFrom.refused` keeps what it is given, or shows it beside the field
/// it is about, so what it is told is not looked at. A page outside a session
/// has no bell: it says so with `about: null`, and has nothing to settle.
library;

import 'package:analyzer/dart/analysis/results.dart';
import 'package:analyzer/dart/ast/ast.dart';
import 'package:analyzer/dart/ast/token.dart';
import 'package:analyzer/dart/ast/visitor.dart';
import 'package:analyzer/dart/element/element.dart';
import 'package:analyzer/dart/element/type.dart';
import 'package:flutter_test/flutter_test.dart';

import 'analysis_host.dart';

const _messages = 'package:waxdeck/src/shell/shell_messages.dart';
const _askedFrom = 'package:waxdeck/src/shell/asked_from.dart';
const _explained = 'package:waxdeck/src/l10n/explain_error.dart';

/// The calls that say something and forget it.
const _forgets = {
  'answer',
  'answerLocalized',
  'report',
  'reportLocalized',
  'say',
};

/// The calls that keep what they say.
const _keeps = {'problem', 'problemLocalized', 'failed'};

/// The calls whose problem is to be settled: `refused` keeps one once the
/// dialog it was asked in is gone.
const _owes = {..._keeps, 'refused'};

/// The calls that settle a problem, given its channel and its subject.
const _settles = {'withdraw', 'withdrawAll', 'settled', 'settledAll'};

/// The lists that name what a write could not do.
const _notDone = {'warnings', 'writeBackFailures'};

/// Good news the rule would take for a problem: the words, where they are
/// said, and why they are no problem. Said in a `catch`; or, with a `keptBy`,
/// only picked by whether a write was whole, where that function, called
/// beside it with what the write answered, keeps what was not.
const _goodNews = <_GoodNews>[
  (
    file: 'lib/src/health/catalog_check_section.dart',
    member: 'CatalogCheckSection._repair',
    words: 'healthCatalogRepairRunning',
    keptBy: null,
    why: 'the repair that was asked for is running already',
  ),
  (
    file: 'lib/src/health/folds_section.dart',
    member: '_FoldGroups._unfold',
    words: 'adminFoldsAlreadyUnfolded',
    keptBy: null,
    why: 'the fold is gone already, which is what was asked for',
  ),
  (
    file: 'lib/src/health/health_screen.dart',
    member: '_startFix',
    words: 'healthFixRunning',
    keptBy: null,
    why: 'the fix that was asked for is running already',
  ),
  (
    file: 'lib/src/review/review_entry_screen.dart',
    member: '_takeBack',
    words: 'reviewUndoneShortImport',
    keptBy: '_warnDecided',
    why:
        'the import was taken back and is still in the library, which is all '
        'it says where some of its tags or its cover could not be put back',
  ),
];

typedef _GoodNews = ({
  String file,
  String member,
  String words,
  String? keptBy,
  String why,
});

/// The rule on `lib/` and on fixtures, over the host [host] returns.
void keptProblemsAudit(AnalysisHost Function() host) {
  test('every problem is said through a call that keeps it', () async {
    final found = await _forgottenIn(host(), libFiles(host()), _goodNews);
    expect(
      found,
      isEmpty,
      reason:
          'An error or a warning is said with AskedFrom.failed, or with '
          'ShellMessenger.problem where no page asked, on a channel and '
          'about a subject, and what goes well after it settles that pair: '
          'an answer or a say naming both, or settled. A refusal of what '
          'was just typed goes to AskedFrom.refused. Good news said in a '
          'catch, or worded by what a call beside it keeps, is named in '
          '_goodNews with why.\n\n${found.join('\n')}',
    );
  }, timeout: const Timeout(Duration(minutes: 5)));
}

/// The rule on fixtures.
void keptProblemsCases(AnalysisHost Function() host) {
  group('the kept problems check', () {
    // The extensions stand in for the members while the two classes lack
    // them; a member of the class comes before one of an extension.
    const preamble = """
import 'dart:async';

import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/notifications/notifications_controller.dart';
import 'package:waxdeck/src/shell/asked_from.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

extension on ShellMessenger {
  void problem(
    String text, {
    required NotificationKind about,
    required ShellChannel channel,
    required String subject,
  }) {}
}

extension on AskedFrom {
  void failed(
    String text, {
    required NotificationKind about,
    required ShellChannel channel,
    required String subject,
  }) {}

  void settled(ShellChannel channel, String subject) {}
}

const about = NotificationKind.library;
Future<void> work() async {}

""";

    var count = 0;

    /// What the audit says of the library [source], and of [other] beside it
    /// as `b.dart`, each line as the text its place holds and what is said.
    Future<List<(String, String)>> check(
      String source, {
      String? other,
      List<_GoodNews> goodNews = const [],
      bool compiles = true,
    }) async {
      final folder = 'lib/kept_problems_fixture${count++}';
      final written = {
        '$folder/a.dart': '$preamble$source',
        if (other != null)
          '$folder/b.dart': "import 'a.dart';\n$preamble$other",
      };
      written.forEach(host().write);
      if (compiles) {
        for (final path in written.keys) {
          expect(
            host().errors(await host().resolve(host().absolute(path))),
            isEmpty,
          );
        }
      }
      final found = await _forgottenIn(host(), written.keys, [
        for (final entry in goodNews)
          (
            file: '$folder/${entry.file}',
            member: entry.member,
            words: entry.words,
            keptBy: entry.keptBy,
            why: entry.why,
          ),
      ]);
      return [
        for (final line in found)
          if (RegExp(r'^(\S+?):(\d+): (.*)$').firstMatch(line)
              case final match?)
            (
              written[match[1]]!.split('\n')[int.parse(match[2]!) - 1].trim(),
              match[3]!,
            )
          else
            ('', line),
      ];
    }

    Matcher at(String place, String why) => isA<(String, String)>()
        .having((found) => found.$1, 'where', contains(place))
        .having((found) => found.$2, 'what', contains(why));

    test('reports whatever is said in a catch, and where a future or a '
        'stream is told of an error', () async {
      expect(
        await check("""
Future<void> run(
  AskedFrom asked,
  ShellMessenger messenger,
  AppLocalizations l10n,
  Stream<int> stream,
) async {
  try {
    await work();
    messenger.answer(l10n.healthSweepQueued);
  } on Exception {
    messenger.answer(l10n.healthFixBusy);
    messenger.answerLocalized((l10n) => l10n.healthFixBusy);
    messenger.report(l10n.healthFixBusy, about: about);
    messenger.reportLocalized((l10n) => l10n.healthFixBusy, about: about);
    asked.say(l10n.healthFixBusy, about: about);
  }
  unawaited(
    work().catchError((Object _) => messenger.answer('caught ahead')),
  );
  stream.listen((_) {}, onError: (_) => messenger.answer('told of one'));
}
"""),
        [
          at('messenger.answer(l10n.healthFixBusy)', 'answer forgets'),
          at('messenger.answerLocalized(', 'answerLocalized forgets'),
          at('messenger.report(', 'ShellMessenger.problem'),
          at('messenger.reportLocalized(', 'reportLocalized forgets'),
          at('asked.say(', '(in a catch): say it with AskedFrom.failed'),
          at('caught ahead', 'in a catch'),
          at('told of one', 'in a catch'),
        ],
      );
    });

    test('passes a problem that is kept, and what a Retry in a catch '
        'comes to', () async {
      expect(
        await check("""
Future<void> run(AskedFrom asked, AppLocalizations l10n) async {
  const on = ShellChannel.tasks;
  void retry(void Function() again) {}
  try {
    await work();
    asked.settled(on, 'run');
  } on Exception catch (e) {
    asked.failed(explainError(l10n, e), about: about, channel: on, subject: 'run');
    asked.messenger.problem('No', about: about, channel: on, subject: 'run');
    retry(() => asked.messenger.answer(l10n.healthSweepQueued));
  }
}
"""),
        isEmpty,
      );
    });

    test("follows a failure's sentence through locals, conditions, lists, "
        'closures and helpers', () async {
      expect(
        await check("""
String _why(AppLocalizations l10n, Object? error) {
  if (error == null) return '';
  return explainFeedReason(l10n, 'x') ?? l10n.errorUnexpected;
}

void run(
  AskedFrom asked,
  ShellMessenger messenger,
  AppLocalizations l10n,
  Object? error,
  bool typed,
) {
  final local = typed ? explainRefusal(l10n, error!) : l10n.commonOpen;
  messenger.answer(local);
  String? later;
  if (error != null) later ??= explainError(l10n, error);
  asked.say('Queued: \$later', about: about);
  final lines = <String>[l10n.commonOpen];
  lines.add(explainError(l10n, error!));
  asked.say(lines.join(', '), about: about);
  messenger.answerLocalized((l10n) => explainError(l10n, error));
  asked.say(_why(l10n, error), about: about);
  messenger.report(l10n.commonOpen, about: about, details: [local]);
  messenger.answer(l10n.commonOpen);
}
"""),
        [
          at('messenger.answer(local)', 'its text is from explainRefusal'),
          at('Queued', 'explainError'),
          at('lines.join', 'explainError'),
          at('answerLocalized', 'explainError'),
          at('_why(l10n, error)', 'explainFeedReason'),
          at('details: [local]', 'explainRefusal'),
        ],
      );
    });

    test('follows what a write could not do, and the condition that words '
        'it', () async {
      expect(
        await check("""
void run(
  AskedFrom asked,
  AppLocalizations l10n,
  ReviewDecideResult decided,
  MetadataEditResult result,
  Map<String, Object?> job,
) {
  asked.say(decided.warnings.join(', '), about: about);
  final unwritten = result.writeBackFailures.isNotEmpty;
  asked.say(
    [l10n.commonOpen, if (unwritten) l10n.metadataWriteBackWarning].join(', '),
    about: about,
  );
  final failures = job['writeBackFailures'];
  final failed = failures is List && failures.isNotEmpty;
  asked.say(failed ? 'Some' : 'All', about: about);
}
"""),
        [
          at('decided.warnings', 'its text reads decided.warnings'),
          at('asked.say(', 'its text reads result.writeBackFailures'),
          at('failed ?', "its text reads job['writeBackFailures']"),
        ],
      );
    });

    test('reports fixed words said because a write was not whole, and not '
        'those said because it was', () async {
      expect(
        await check("""
void run(
  AskedFrom asked,
  AppLocalizations l10n,
  MetadataEditResult result,
  Object? error,
  bool owed,
) {
  if (result.writeBackFailures.isEmpty) {
    asked.messenger.answer('All written');
  } else {
    asked.say('Not all written', about: about);
  }
  final said = [
    'Moved',
    if (result.writeBackFailures.isNotEmpty) l10n.metadataWriteBackWarning,
  ].join(', ');
  if (owed || result.writeBackFailures.isNotEmpty) {
    asked.say(said, about: about);
  } else {
    asked.messenger.answer(said);
  }
  final why = error == null ? null : explainError(l10n, error);
  final told = ['Cleared', ?why].join(', ');
  if (why == null) {
    asked.messenger.answer(told);
  } else {
    asked.say(told, about: about);
  }
}
"""),
        [
          at('Not all written', 'result.writeBackFailures is not empty'),
          at('asked.say(said', 'its text reads result.writeBackFailures'),
          at('asked.say(told', 'explainError'),
        ],
      );
    });

    test('judges a function that passes its text on where it is called, in '
        'any library', () async {
      const helpers = """
void tell(ShellMessenger messenger, String text) => messenger.answer(text);

class Failures {
  Failures(this._messenger);

  final ShellMessenger _messenger;
  final _failed = <String>[];

  void add(String name, String reason) {
    _failed.add('\$name: \$reason');
    _messenger.report(_failed.join(', '), about: about);
  }
}
""";
      expect(
        await check(
          helpers,
          other: """
Future<void> run(
  ShellMessenger messenger,
  AppLocalizations l10n,
  Object error,
) async {
  void say(String text) => tell(messenger, text);
  say(l10n.commonOpen);
  say(explainError(l10n, error));
  try {
    await work();
  } on Exception {
    tell(messenger, 'in the catch');
    Failures(messenger).add('a file', 'gone');
  }
}
""",
        ),
        [
          at('say(explainError', 'say forgets'),
          at('in the catch', 'tell forgets a problem (in a catch)'),
          at("add('a file'", 'add forgets a problem (in a catch)'),
        ],
      );
    });

    test('leaves the choice to a function that may keep its text, but for '
        'a call that chooses to forget it', () async {
      expect(
        await check("""
void run(
  AskedFrom asked,
  AppLocalizations l10n,
  Object error,
  Map<String, String> refused,
) {
  const on = ShellChannel.tasks;
  void say(String text, {bool failed = false}) {
    if (failed) {
      asked.failed(text, about: about, channel: on, subject: 'run');
    } else {
      asked.say(text, about: about, channel: on, subject: 'run');
    }
  }

  void outcome(String text) => refused.isEmpty
      ? asked.say(text, about: about)
      : asked.failed(text, about: about, channel: on, subject: 'run');

  say(l10n.commonOpen);
  say(explainError(l10n, error), failed: true);
  say(explainError(l10n, error), failed: refused.isNotEmpty);
  say(explainError(l10n, error));
  say(explainError(l10n, error), failed: false);
  outcome(explainError(l10n, error));
}
"""),
        [
          at('say(explainError(l10n, error));', 'explainError'),
          at('failed: false', 'explainError'),
        ],
      );
    });

    test('passes the good news it is told of, by its words and where they '
        'are said, and no failure with it', () async {
      const source = """
class Folds {
  Future<void> unfold(ShellMessenger messenger, AppLocalizations l10n) async {
    try {
      await work();
    } on Exception catch (e) {
      messenger.answer(l10n.adminFoldsAlreadyUnfolded);
      messenger.answer(l10n.healthFixBusy);
      messenger.answer('\${l10n.adminFoldsAlreadyUnfolded} \${explainError(l10n, e)}');
    }
  }
}

Future<void> unfold(ShellMessenger messenger, AppLocalizations l10n) async {
  try {
    await work();
  } on Exception {
    messenger.answer(l10n.adminFoldsAlreadyUnfolded);
  }
}
""";
      const named = (
        file: 'a.dart',
        member: 'Folds.unfold',
        words: 'adminFoldsAlreadyUnfolded',
        keptBy: null,
        why: 'a reason',
      );
      expect(await check(source, goodNews: const [named]), [
        at('healthFixBusy', 'in a catch'),
        at('explainError(l10n, e)', 'explainError'),
        at('adminFoldsAlreadyUnfolded);', 'in a catch'),
      ]);
    });

    test('fails good news no catch says', () async {
      expect(
        await check(
          'void run(ShellMessenger messenger, AppLocalizations l10n) =>\n'
          '    messenger.answer(l10n.healthFixRunning("x"));',
          goodNews: const [
            (
              file: 'a.dart',
              member: 'run',
              words: 'healthFixRunning',
              keptBy: null,
              why: 'a reason',
            ),
          ],
        ),
        [at('', 'no catch there says it (any more): drop the entry')],
      );
    });

    test('passes good news worded by whether a write was whole only where '
        'what was not is kept beside it', () async {
      const source = """
const on = ShellChannel.review;

void keep(AskedFrom asked, ReviewDecideResult undone) => asked.failed(
  undone.warnings.join(', '),
  about: about,
  channel: on,
  subject: 'undone',
);

String told(AppLocalizations l10n, {required bool short}) =>
    short ? l10n.commonOpen : l10n.commonRetry;

void undo(
  AskedFrom asked,
  AppLocalizations l10n,
  ReviewDecideResult undone,
  Object error,
) {
  final short = undone.warnings.isNotEmpty;
  asked.say(told(l10n, short: short), about: about, channel: on, subject: 'undone');
  asked.say('\${told(l10n, short: short)} \${explainError(l10n, error)}', about: about);
  asked.say('\${told(l10n, short: short)} \${undone.warnings.first}', about: about);
  keep(asked, undone);
}

void other(
  AskedFrom asked,
  AppLocalizations l10n,
  ReviewDecideResult undone,
  ReviewDecideResult earlier,
) {
  asked.say(told(l10n, short: undone.warnings.isNotEmpty), about: about);
  keep(asked, earlier);
}

void forget(AskedFrom asked, AppLocalizations l10n, ReviewDecideResult undone) {
  asked.say(told(l10n, short: undone.warnings.isNotEmpty), about: about);
}
""";
      _GoodNews entry(String member) => (
        file: 'a.dart',
        member: member,
        words: 'commonOpen',
        keptBy: 'keep',
        why: 'a reason',
      );
      final named = [entry('undo'), entry('other'), entry('forget')];
      const stale = 'keep, called beside it, keeps (any more)';
      expect(await check(source, goodNews: named), [
        at('explainError(l10n, error)', 'explainError'),
        at('undone.warnings.first', 'undone.warnings'),
        at('short: undone.warnings.isNotEmpty)', 'undone.warnings'),
        at('short: undone.warnings.isNotEmpty)', 'undone.warnings'),
        at('', 'in other of'),
        at('', stale),
      ]);
    });

    test('reports a problem nothing settles, by its channel and the text of '
        'its subject', () async {
      expect(
        await check(
          """
void refuse(AskedFrom asked, String pid, ShellChannel on, String subject) =>
    asked.failed('No', about: about, channel: on, subject: subject);

void run(AskedFrom asked, ShellMessenger messenger, String pid) {
  final cover = 'cover:\$pid';
  asked.failed('A', about: about, channel: ShellChannel.pins, subject: cover);
  asked.failed('B', about: about, channel: ShellChannel.pins, subject: 'tags');
  asked.failed('C', about: about, channel: ShellChannel.radio, subject: cover);
  messenger.problem('D', about: about, channel: ShellChannel.opml, subject: pid);
  messenger.problem('E', about: about, channel: ShellChannel.mixes, subject: pid);
}
""",
          other: """
void settle(AskedFrom asked, ShellMessenger messenger, String pid) {
  asked.settled(ShellChannel.pins, 'cover:\${pid.trim()}');
  messenger.withdraw(ShellChannel.opml, pid);
  asked.say('Done', about: about, channel: ShellChannel.tasks, subject: 'ran');
  refuse(asked, pid, ShellChannel.tasks, 'ran');
  refuse(asked, pid, ShellChannel.tasks, 'never');
}
""",
        ),
        [
          at("asked.failed('No'", "failed on tasks about 'never' is settled"),
          at("asked.failed('B'", "on pins about 'tags'"),
          at("asked.failed('C'", "on radio about 'cover:...'"),
          at("messenger.problem('E'", 'on mixes about its subject'),
        ],
      );
    });

    test('reports a refusal nothing settles, but for one on a page with no '
        'bell', () async {
      expect(
        await check("""
void run(AskedFrom asked, String pid) {
  const on = ShellChannel.playlists;
  asked.refused('A', about: about, channel: on, subject: 'new');
  asked.refused('B', about: about, channel: on, subject: 'cover:\$pid');
  asked.refused('C', about: null, channel: on, subject: 'join');
  asked.settled(on, 'cover:\$pid');
}
"""),
        [
          at(
            "asked.refused('A'",
            "refused on playlists about 'new' is settled",
          ),
        ],
      );
    });

    test('takes nothing for settled by a function its caller has say that it '
        'failed', () async {
      expect(
        await check("""
void outcome(AskedFrom asked, String subject, {required bool problem}) {
  const on = ShellChannel.review;
  if (!problem) {
    asked.say('Done', about: about, channel: on, subject: subject);
    return;
  }
  asked.failed('No', about: about, channel: on, subject: subject);
}

void run(AskedFrom asked, List<String> refused) {
  outcome(asked, 'only failed', problem: true);
  outcome(asked, 'done after', problem: true);
  outcome(asked, 'done after', problem: false);
  outcome(asked, 'either', problem: refused.isNotEmpty);
}
"""),
        [at("asked.failed('No'", "about 'only failed' is settled nowhere")],
      );
    });

    test('a library that does not compile fails on its first error', () async {
      expect(
        await check(
          'void run(ShellMessenger messenger) => messenger.answer(missing);',
          compiles: false,
        ),
        [at('messenger.answer(missing)', 'does not compile')],
      );
    });
  });
}

/// One line per call of [files] that forgets a problem, and per problem
/// nothing settles, after one per unit of a library read that does not
/// compile, then one per entry of [goodNews] that excuses nothing.
Future<List<String>> _forgottenIn(
  AnalysisHost host,
  Iterable<String> files,
  List<_GoodNews> goodNews,
) async {
  final code = _Code(host, {...files});
  final kept = await _Said.through(code, files, _keeps, {});
  final said = await _Said.through(code, files, _forgets, kept.doors);
  final used = <_GoodNews>{};
  final found = <(String, int, String)>[];
  for (final call in said.calls) {
    final reasons = [
      if (call.inCatch) 'in a catch',
      for (final source in call.sources) source,
    ];
    if (reasons.isEmpty) continue;
    final (path, line) = code.placeOf(call.node);
    if (!call.explains) {
      final member = _memberOf(call.node);
      final excuse = goodNews
          .where(
            (entry) =>
                entry.file == path &&
                entry.member == member &&
                call.words.contains(entry.words) &&
                switch (entry.keptBy) {
                  null => call.sources.isEmpty,
                  final keeper =>
                    !call.inCatch &&
                        _keptBeside(call.node, keeper, call.notDone),
                },
          )
          .firstOrNull;
      if (excuse != null) {
        used.add(excuse);
        continue;
      }
    }
    found.add((
      path,
      line,
      '${_nameOf(call.node)} forgets a problem (${reasons.join(', ')}): say '
          'it with ${call.keeper}',
    ));
  }
  for (final (:node, :pair) in await _Pairs(code).unsettled(files)) {
    final (path, line) = code.placeOf(node);
    found.add((
      path,
      line,
      '${_nameOf(node)} on ${pair.channel} about ${_shown(pair.subject)} is '
          'settled nowhere: answer or say what goes well naming both, or call '
          'settled with them',
    ));
  }
  found.sort((a, b) {
    final byPath = a.$1.compareTo(b.$1);
    return byPath != 0 ? byPath : a.$2.compareTo(b.$2);
  });
  return [
    ...code.errors,
    for (final (path, line, what) in found) '$path:$line: $what',
    for (final entry in goodNews)
      if (!used.contains(entry))
        '${entry.words} in ${entry.member} of ${entry.file} is named good '
            'news, but ${switch (entry.keptBy) {
              null => 'no catch there says it',
              final keeper => 'nothing there is picked by what $keeper, called beside it, '
                  'keeps',
            }} (any more): drop the entry',
  ];
}

/// The libraries the audit reads, resolved as they are asked for, and what
/// each says its variables hold, its functions return and its calls pass.
class _Code {
  _Code(this.host, this.files);

  final AnalysisHost host;

  /// Every library a call may be made in: a fixture's own alone, so that
  /// what `lib/` settles never decides a case.
  final Set<String> files;

  /// One line per unit that does not compile.
  final errors = <String>[];
  final _indexes = <String, Future<_Index>>{};

  /// The words of each library's source, read once: which are worth
  /// resolving is asked again for every function followed to its calls.
  final _words = <String, Set<String>>{};

  /// What is in the libraries, of [among] or of all of them, whose source
  /// has one of [names] as a word.
  Future<List<_Index>> naming(
    Set<String> names, {
    Iterable<String>? among,
  }) async => [
    for (final file in among ?? files)
      if (_wordsOf(file).any(names.contains))
        await indexOf(host.absolute(file)),
  ];

  Set<String> _wordsOf(String file) => _words[file] ??= switch (host.session
      .getParsedLibrary(host.absolute(file))) {
    final ParsedLibraryResult parsed => {
      for (final unit in parsed.units)
        for (final word in RegExp(r'\w+').allMatches(unit.content)) word[0]!,
    },
    // A part, read with its library.
    _ => const {},
  };

  Future<_Index> indexOf(String path) => _indexes[path] ??= () async {
    final library = await host.resolve(path);
    errors.addAll(host.errors(library));
    final index = _Index();
    for (final unit in library.units) {
      unit.unit.accept(index);
    }
    return index;
  }();

  /// What this package says [element] holds or returns.
  Future<List<AstNode>> valuesOf(Element element) async {
    final library = element.library;
    final uri = library?.uri.toString() ?? '';
    if (!uri.startsWith('package:waxdeck/') || uri.contains('/l10n/gen/')) {
      return const [];
    }
    final index = await indexOf(library!.firstFragment.source.fullName);
    return index.values[element] ??
        (element is PropertyAccessorElement
            ? index.values[element.variable]
            : null) ??
        const [];
  }

  /// The argument lists of every call of the function [parameter] is of.
  Future<List<ArgumentList>> callsOf(FormalParameterElement parameter) async {
    final function = parameter.enclosingElement;
    final name = function?.name;
    if (function is! ExecutableElement || name == null) return const [];
    final own = function.library.firstFragment.source.fullName;
    final indexes = function is LocalFunctionElement || function.isPrivate
        ? [await indexOf(own)]
        : await naming({name});
    return [for (final index in indexes) ...?index.calls[function.baseElement]];
  }

  (String, int) placeOf(AstNode node) {
    final unit = node.thisOrAncestorOfType<CompilationUnit>()!;
    final path = unit.declaredFragment!.source.fullName;
    return (
      host.relative(path),
      unit.lineInfo.getLocation(_nameNodeOf(node).offset).lineNumber,
    );
  }
}

/// What one library's variables are given, its functions return and its
/// calls pass.
class _Index extends RecursiveAstVisitor<void> {
  final values = <Element, List<AstNode>>{};
  final calls = <Element, List<ArgumentList>>{};
  final invocations = <MethodInvocation>[];

  void _add(Element? element, Iterable<AstNode> nodes) {
    final held = element is PropertyAccessorElement && element is SetterElement
        ? element.variable
        : element;
    if (held != null) (values[held.baseElement] ??= []).addAll(nodes);
  }

  @override
  void visitVariableDeclaration(VariableDeclaration node) {
    if (node.initializer case final initializer?) {
      _add(node.declaredFragment?.element, [initializer]);
    }
    super.visitVariableDeclaration(node);
  }

  @override
  void visitForEachPartsWithDeclaration(ForEachPartsWithDeclaration node) {
    _add(node.loopVariable.declaredFragment?.element, [node.iterable]);
    super.visitForEachPartsWithDeclaration(node);
  }

  @override
  void visitDeclaredVariablePattern(DeclaredVariablePattern node) {
    if (_matched(node) case final value?) {
      _add(node.declaredFragment?.element, [value]);
    }
    super.visitDeclaredVariablePattern(node);
  }

  /// What [pattern] is matched against, when it is a variable that binds
  /// the whole of it.
  static Expression? _matched(DartPattern pattern) {
    var at = pattern.parent;
    while (at is NullCheckPattern ||
        at is NullAssertPattern ||
        at is CastPattern ||
        at is ParenthesizedPattern) {
      at = at!.parent;
    }
    return switch (at) {
      PatternVariableDeclaration(:final expression) => expression,
      GuardedPattern(parent: SwitchExpressionCase(:final parent?))
          when parent is SwitchExpression =>
        parent.expression,
      GuardedPattern(parent: SwitchPatternCase(:final parent?))
          when parent is SwitchStatement =>
        parent.expression,
      GuardedPattern(parent: CaseClause(:final parent?)) => switch (parent) {
        IfStatement(:final expression) => expression,
        IfElement(:final expression) => expression,
        _ => null,
      },
      _ => null,
    };
  }

  @override
  void visitAssignmentExpression(AssignmentExpression node) {
    _add(node.writeElement, [node.rightHandSide]);
    super.visitAssignmentExpression(node);
  }

  @override
  void visitMethodInvocation(MethodInvocation node) {
    invocations.add(node);
    if (const {
      'add',
      'addAll',
      'insert',
      'insertAll',
      'write',
      'writeln',
    }.contains(node.methodName.name)) {
      final target = switch (node.realTarget) {
        SimpleIdentifier(:final element) => element,
        PropertyAccess(target: ThisExpression(), :final propertyName) =>
          propertyName.element,
        _ => null,
      };
      if (target case PropertyAccessorElement(:final variable)) {
        _add(variable, [node.argumentList]);
      } else {
        _add(target, [node.argumentList]);
      }
    }
    super.visitMethodInvocation(node);
  }

  @override
  void visitArgumentList(ArgumentList node) {
    final called = switch (node.parent) {
      MethodInvocation(:final methodName) => methodName.element,
      FunctionExpressionInvocation(:final element) => element,
      InstanceCreationExpression(:final constructorName) =>
        constructorName.element,
      _ => null,
    };
    if (called != null) (calls[called.baseElement] ??= []).add(node);
    super.visitArgumentList(node);
  }

  @override
  void visitFunctionDeclaration(FunctionDeclaration node) {
    _add(
      node.declaredFragment?.element,
      _returns(node.functionExpression.body),
    );
    super.visitFunctionDeclaration(node);
  }

  @override
  void visitMethodDeclaration(MethodDeclaration node) {
    _add(node.declaredFragment?.element, _returns(node.body));
    super.visitMethodDeclaration(node);
  }
}

/// What [body] returns, outside the closures and functions in it.
Iterable<Expression> _returns(FunctionBody body) => switch (body) {
  ExpressionFunctionBody(:final expression) => [expression],
  BlockFunctionBody() => (_Returns()..visitBlockFunctionBody(body)).found,
  _ => const [],
};

class _Returns extends RecursiveAstVisitor<void> {
  final found = <Expression>[];

  @override
  void visitReturnStatement(ReturnStatement node) {
    if (node.expression case final expression?) found.add(expression);
  }

  @override
  void visitFunctionExpression(FunctionExpression node) {}
}

/// A call that says something, and what is known of it.
typedef _Call = ({
  AstNode node,
  bool inCatch,

  /// Where a failure comes into it.
  Set<String> sources,

  /// The lists of what a write could not do among those, as written.
  Set<String> notDone,

  /// Whether it says what failed, rather than only being picked by whether
  /// anything did.
  bool explains,

  /// The app's strings its text is made of.
  Set<String> words,

  /// What would have kept it.
  String keeper,
});

/// The calls of some members of the messenger and of `AskedFrom`, and of
/// the functions that hand them their text.
class _Said {
  _Said._(this._code, this._decided);

  final _Code _code;

  /// The parameters whose function may keep them too.
  final Set<Element> _decided;

  final _byNode = <AstNode, _Call>{};

  Iterable<_Call> get calls => _byNode.values;

  /// The parameters handed on as the text, each with the values of other
  /// parameters under which alone it is.
  final doors = <FormalParameterElement>{};

  static Future<_Said> through(
    _Code code,
    Iterable<String> files,
    Set<String> members,
    Set<Element> decided,
  ) async {
    final said = _Said._(code, decided);
    for (final index in await code.naming(members, among: files)) {
      for (final node in index.invocations) {
        if (!_isMember(node, members) || _isApi(node)) continue;
        await said._judge(node, _textOf(node), switch (_ownerOf(node)) {
          'AskedFrom' => 'AskedFrom.failed',
          _ => 'ShellMessenger.problem',
        });
      }
    }
    return said;
  }

  Future<void> _judge(
    AstNode node,
    List<Expression> text,
    String keeper,
  ) async {
    final facts = await _factsAt(node, _code);
    final trace = _Trace(_code, {
      for (final MapEntry(:key, :value) in facts.entries)
        if (key is LocalVariableElement && !value) key,
    });
    for (final expression in text) {
      await trace.read(expression);
    }
    // A call handed two of the texts is one call.
    final known = _byNode[node];
    _byNode[node] = (
      node: node,
      inCatch: _inCatch(node),
      sources: {
        ...?known?.sources,
        for (final MapEntry(:key, :value) in trace.sources.entries)
          if (facts[key] != false) value,
        for (final MapEntry(:key, :value) in facts.entries)
          if (key is String && value) '$key is not empty',
      },
      notDone: {
        ...?known?.notDone,
        for (final source in trace.sources.keys)
          if (facts[source] != false) source,
        for (final MapEntry(:key, :value) in facts.entries)
          if (key is String && value) key,
      },
      explains:
          (known?.explains ?? false) ||
          trace.said.any((source) => facts[source] != false),
      words: {...?known?.words, ...trace.words},
      keeper: keeper,
    );
    final chosenBy = {
      for (final MapEntry(:key, :value) in facts.entries)
        if (key is FormalParameterElement) key: value,
    };
    for (final parameter in trace.parameters) {
      if (!_encloses(parameter.enclosingElement, node)) continue;
      final decides = _decided.contains(parameter);
      if (decides && chosenBy.isEmpty) continue;
      if (!doors.add(parameter)) continue;
      for (final list in await _code.callsOf(parameter)) {
        final given = _argumentFor(list, parameter);
        if (given == null) continue;
        if (decides &&
            !chosenBy.entries.every((e) => _isGiven(list, e.key, e.value))) {
          continue;
        }
        await _judge(list.parent!, [given], keeper);
      }
    }
  }
}

/// Whether [list] leaves or writes out [parameter] as [value].
bool _isGiven(
  ArgumentList list,
  FormalParameterElement parameter,
  bool value,
) => switch (_argumentFor(list, parameter)) {
  BooleanLiteral(value: final given) => given == value,
  null => parameter.computeConstantValue()?.toBoolValue() == value,
  _ => false,
};

/// What [list] gives [parameter].
Expression? _argumentFor(ArgumentList list, FormalParameterElement parameter) =>
    list.arguments
        .where((a) => a.correspondingParameter?.baseElement == parameter)
        .firstOrNull
        ?.argumentExpression;

/// Whether [node] is a call of one of [members] on a `ShellMessenger` or an
/// `AskedFrom`, told by the receiver's class.
bool _isMember(MethodInvocation node, Set<String> members) =>
    members.contains(node.methodName.name) && _ownerOf(node) != null;

String? _ownerOf(MethodInvocation node) {
  final type = node.realTarget?.staticType?.element;
  return switch ((type?.name, type?.library?.uri.toString())) {
    (final name && 'ShellMessenger', _messages) ||
    (final name && 'AskedFrom', _askedFrom) => name,
    _ => null,
  };
}

/// Whether [node] is in one of the two classes' own libraries, which hand
/// on what they are given.
bool _isApi(AstNode node) => const {_messages, _askedFrom}.contains(
  node
      .thisOrAncestorOfType<CompilationUnit>()
      ?.declaredFragment
      ?.element
      .uri
      .toString(),
);

/// The text of a message, and the lines under it.
List<Expression> _textOf(MethodInvocation node) => [
  ?_positional(node, 0),
  ?_named(node, 'details'),
];

Expression? _positional(MethodInvocation node, int at) => node
    .argumentList
    .arguments
    .where((argument) => argument is! NamedArgument)
    .elementAtOrNull(at)
    ?.argumentExpression;

Expression? _named(MethodInvocation node, String name) => node
    .argumentList
    .arguments
    .whereType<NamedArgument>()
    .where((argument) => argument.name.lexeme == name)
    .firstOrNull
    ?.argumentExpression;

AstNode _nameNodeOf(AstNode node) =>
    node is MethodInvocation ? node.methodName : node;

String _nameOf(AstNode node) => switch (node) {
  MethodInvocation(:final methodName) => methodName.name,
  FunctionExpressionInvocation(:final function) => function.toSource(),
  InstanceCreationExpression(:final constructorName) =>
    constructorName.toSource(),
  _ => node.toSource(),
};

/// The class and the member that hold [node], or the function.
String _memberOf(AstNode node) {
  final names = <String>[];
  for (AstNode? at = node; at != null; at = at.parent) {
    final element = switch (at) {
      MethodDeclaration(:final declaredFragment) => declaredFragment?.element,
      ConstructorDeclaration(:final declaredFragment) =>
        declaredFragment?.element,
      FunctionDeclaration(:final declaredFragment, :final parent)
          when parent is CompilationUnit =>
        declaredFragment?.element,
      _ => null,
    };
    if (element == null) continue;
    names.add(element.displayName);
    if (element.enclosingElement case final InstanceElement owner) {
      names.add(owner.displayName);
    }
    break;
  }
  return names.reversed.join('.');
}

/// Whether the member or the function that holds [node] hands [keeper] each
/// of [lists], or what it is read from.
bool _keptBeside(AstNode node, String keeper, Set<String> lists) {
  final index = _Index();
  node
      .thisOrAncestorMatching(
        (at) =>
            at is MethodDeclaration ||
            at is FunctionDeclaration && at.parent is CompilationUnit,
      )
      ?.accept(index);
  final given = {
    for (final call in index.invocations)
      if (call.methodName.name == keeper)
        for (final argument in call.argumentList.arguments)
          argument.argumentExpression.toSource(),
  };
  return lists.every(
    (list) => given.any((what) => list == what || list.startsWith('$what.')),
  );
}

/// Whether [function]'s body holds [node].
bool _encloses(Element? function, AstNode node) {
  for (AstNode? at = node; at != null; at = at.parent) {
    final element = switch (at) {
      MethodDeclaration(:final declaredFragment) => declaredFragment?.element,
      ConstructorDeclaration(:final declaredFragment) =>
        declaredFragment?.element,
      FunctionDeclaration(:final declaredFragment) => declaredFragment?.element,
      _ => null,
    };
    if (element != null && element == function) return true;
  }
  return false;
}

/// Whether [node] runs as an error is caught: in a `catch` clause, or in
/// the closure given to what a future or a stream calls with one. Any
/// other closure runs later.
bool _inCatch(AstNode node) {
  for (AstNode? at = node; at != null; at = at.parent) {
    if (at is CatchClause) return true;
    if (at is! FunctionExpression) continue;
    return switch (at.parent) {
      NamedArgument(:final name) => name.lexeme == 'onError',
      ArgumentList(parent: MethodInvocation(:final methodName)) => const {
        'catchError',
        'handleError',
      }.contains(methodName.name),
      _ => false,
    };
  }
  return false;
}

/// What the branches [node] is in say: for the source of a list of what was
/// not done, whether it is not empty, for a `bool` parameter its value, and
/// for a local whether it is not null.
Future<Map<Object, bool>> _factsAt(AstNode node, _Code code) async {
  final facts = <Object, bool>{};

  Future<void> learn(Expression condition, bool holds) async {
    switch (condition) {
      case ParenthesizedExpression(:final expression):
        await learn(expression, holds);
      case PrefixExpression(:final operand)
          when condition.operator.type == TokenType.BANG:
        await learn(operand, !holds);
      case BinaryExpression(:final leftOperand, :final rightOperand)
          when condition.operator.type ==
              (holds ? TokenType.AMPERSAND_AMPERSAND : TokenType.BAR_BAR):
        await learn(leftOperand, holds);
        await learn(rightOperand, holds);
      case BinaryExpression(
            leftOperand: SimpleIdentifier(:final LocalVariableElement element),
            rightOperand: NullLiteral(),
            operator: Token(:final type),
          )
          when type == TokenType.EQ_EQ || type == TokenType.BANG_EQ:
        facts[element.baseElement] = (type == TokenType.BANG_EQ) == holds;
      case PropertyAccess(target: final list?, :final propertyName):
        if (_sourceOf(list) case final source?) {
          if (propertyName.name == 'isNotEmpty') facts[source] = holds;
          if (propertyName.name == 'isEmpty') facts[source] = !holds;
        }
      case PrefixedIdentifier(:final prefix, :final identifier):
        if (_sourceOf(prefix) case final source?) {
          if (identifier.name == 'isNotEmpty') facts[source] = holds;
          if (identifier.name == 'isEmpty') facts[source] = !holds;
        }
      case SimpleIdentifier(:final FormalParameterElement element):
        facts[element.baseElement] = holds;
      case SimpleIdentifier(:final LocalVariableElement element):
        final values = await code.valuesOf(element);
        if (values case [final Expression value]) await learn(value, holds);
    }
  }

  for (AstNode at = node; at.parent != null; at = at.parent!) {
    final parent = at.parent;
    if (parent is FunctionDeclaration || parent is MethodDeclaration) break;
    switch (parent) {
      case IfStatement(:final expression, caseClause: null)
          when at != expression:
        await learn(expression, at == parent.thenStatement);
      case ConditionalExpression(:final condition) when at != condition:
        await learn(condition, at == parent.thenExpression);
    }
  }
  return facts;
}

/// How [expression] reads when it is a list of what a write did not do.
String? _sourceOf(Expression expression) {
  final name = switch (expression) {
    PropertyAccess(:final propertyName) => propertyName,
    PrefixedIdentifier(:final identifier) => identifier,
    SimpleIdentifier() => expression,
    _ => null,
  };
  if (name != null && _namesNotDone(name)) return expression.toSource();
  if (expression case IndexExpression(index: SimpleStringLiteral(:final value))
      when _notDone.contains(value)) {
    return expression.toSource();
  }
  return null;
}

/// Whether [name] reads a `warnings` or a `writeBackFailures` of the
/// client's models or of the app's own outcomes.
bool _namesNotDone(SimpleIdentifier name) {
  final element = name.element;
  return _notDone.contains(name.name) &&
      element is GetterElement &&
      element.enclosingElement is InstanceElement &&
      element.library.uri.toString().startsWith('package:waxdeck');
}

/// What a text is made of, read through the package.
class _Trace {
  _Trace(this._code, this._seen);

  final _Code _code;

  /// What has been read, and the locals known to be null.
  final Set<Element> _seen;

  /// Where a failure comes into it, by how it is written.
  final sources = <String, String>{};

  /// Those of [sources] whose words are in it: all but a list only asked
  /// whether it is empty.
  final said = <String>{};

  /// The app's strings in it.
  final words = <String>{};

  /// The parameters in it.
  final parameters = <FormalParameterElement>{};

  Future<void> read(AstNode node) async {
    final reads = _Reads(this);
    node.accept(reads);
    for (final element in reads.follow) {
      if (!_seen.add(element)) continue;
      for (final value in await _code.valuesOf(element)) {
        await read(value);
      }
    }
  }
}

/// What an expression names: the sources, words and parameters in it for
/// its trace, and what is to be followed.
class _Reads extends RecursiveAstVisitor<void> {
  _Reads(this.trace);

  final _Trace trace;
  final follow = <Element>{};

  /// Notes [list], one of what a write could not do.
  void _reads(Expression list) {
    final source = _sourceOf(list)!;
    trace.sources[source] = 'its text reads $source';
    final asked = switch (list.parent) {
      PropertyAccess(:final target, :final propertyName) when target == list =>
        propertyName.name,
      PrefixedIdentifier(:final prefix, :final identifier)
          when prefix == list =>
        identifier.name,
      _ => null,
    };
    if (asked != 'isEmpty' && asked != 'isNotEmpty') trace.said.add(source);
  }

  @override
  void visitIndexExpression(IndexExpression node) {
    if (_sourceOf(node) != null) _reads(node);
    super.visitIndexExpression(node);
  }

  @override
  void visitSimpleIdentifier(SimpleIdentifier node) {
    final element = node.element?.baseElement;
    if (element == null) return;
    if (_namesNotDone(node)) {
      _reads(switch (node.parent) {
        final PropertyAccess whole when whole.propertyName == node => whole,
        final PrefixedIdentifier whole when whole.identifier == node => whole,
        _ => node,
      });
      return;
    }
    final library = element.library?.uri.toString();
    if (library == _explained &&
        element is TopLevelFunctionElement &&
        element.isPublic) {
      if (_isText(element.returnType)) {
        trace.said.add(element.displayName);
        trace.sources[element.displayName] =
            'its text is from ${element.displayName}';
      }
      return;
    }
    if (element.enclosingElement?.name == 'AppLocalizations') {
      trace.words.add(element.displayName);
      return;
    }
    switch (element) {
      case FormalParameterElement():
        if (_isText(element.type)) trace.parameters.add(element);
      // A condition is read through a local alone: anything else decides
      // by more than it names.
      case LocalVariableElement(:final type):
        if (_isText(type) || type.isDartCoreBool || _isAnything(type)) {
          follow.add(element);
        }
      case VariableElement(:final type):
        if (_isText(type)) follow.add(element);
      case ExecutableElement(:final returnType):
        if (_isText(returnType)) follow.add(element);
    }
  }
}

bool _isAnything(DartType type) => type is DynamicType || type.isDartCoreObject;

/// Whether [type] is a text, or something of the core libraries that holds
/// one or a function that returns one.
bool _isText(DartType type) => switch (type) {
  FunctionType(:final returnType) => _isText(returnType),
  RecordType(:final positionalFields, :final namedFields) =>
    positionalFields.any((field) => _isText(field.type)) ||
        namedFields.any((field) => _isText(field.type)),
  InterfaceType(:final element, :final typeArguments) =>
    type.isDartCoreString ||
        element.name == 'StringBuffer' ||
        element.library.uri.isScheme('dart') && typeArguments.any(_isText),
  _ => false,
};

/// A channel and what a message on it is about, the subject as its text
/// with a [_hole] for each part filled in.
typedef _Pair = ({String channel, String subject});

const _hole = '\u0000';

String _shown(String subject) =>
    subject == _hole ? 'its subject' : "'${subject.replaceAll(_hole, '...')}'";

/// The pairs problems are said under and the pairs that are settled.
class _Pairs {
  _Pairs(this._code);

  final _Code _code;

  /// The problems of [files] whose pair nothing in the package settles.
  Future<List<({AstNode node, _Pair pair})>> unsettled(
    Iterable<String> files,
  ) async {
    final problems = <({AstNode node, _Pair pair})>[];
    for (final index in await _code.naming(_owes, among: files)) {
      for (final node in index.invocations) {
        if (!_isMember(node, _owes) || _isApi(node)) continue;
        if (_named(node, 'about') is NullLiteral) continue;
        for (final pair in await _of(node)) {
          problems.add((node: node, pair: pair));
        }
      }
    }
    if (problems.isEmpty) return const [];
    final settled = <_Pair>{};
    const members = {..._forgets, ..._settles};
    for (final index in await _code.naming(members)) {
      for (final node in index.invocations) {
        if (_isMember(node, members) && !_isApi(node)) {
          settled.addAll(await _of(node));
        }
      }
    }
    return [
      for (final problem in problems)
        if (!settled.any((pair) => _covers(pair, problem.pair))) problem,
    ];
  }

  static bool _covers(_Pair settled, _Pair problem) =>
      settled.channel == problem.channel &&
      (settled.subject == problem.subject ||
          settled.subject == _hole ||
          problem.subject == _hole);

  /// The pairs [node] names, one per call of a function that is given them
  /// and may come to [node].
  Future<Set<_Pair>> _of(MethodInvocation node) async {
    final positional = _settles.contains(node.methodName.name);
    final channel =
        _named(node, 'channel') ?? (positional ? _positional(node, 0) : null);
    final subject =
        _named(node, 'subject') ?? (positional ? _positional(node, 1) : null);
    if (channel == null || subject == null) return const {};
    return _given(node, channel, subject, {});
  }

  Future<Set<_Pair>> _given(
    AstNode at,
    Expression channel,
    Expression subject,
    Set<Element> seen,
  ) async {
    final parameter = _parameter(channel) ?? _parameter(subject);
    final function = parameter?.enclosingElement;
    final calls = parameter != null && function != null && seen.add(function)
        ? await _code.callsOf(parameter)
        : const <ArgumentList>[];
    if (calls.isNotEmpty) {
      final facts = await _factsAt(at, _code);
      final under = {
        for (final MapEntry(:key, :value) in facts.entries)
          if (key is FormalParameterElement && key.enclosingElement == function)
            key: value,
      };
      final pairs = <_Pair>{};
      for (final list in calls) {
        if (under.entries.any((e) => _isGiven(list, e.key, !e.value))) continue;
        Expression given(Expression e) => switch (_parameter(e)) {
          final p? when p.enclosingElement == function =>
            _argumentFor(list, p) ?? e,
          _ => e,
        };
        pairs.addAll(await _given(list, given(channel), given(subject), seen));
      }
      return pairs;
    }
    final on = await _channel(channel);
    return on == null
        ? const {}
        : {(channel: on, subject: await _subject(subject, {}))};
  }

  static FormalParameterElement? _parameter(Expression e) => switch (e) {
    SimpleIdentifier(:final FormalParameterElement element) =>
      element.baseElement,
    _ => null,
  };

  /// The channel [e] is, by name; null where it is not one written out.
  Future<String?> _channel(Expression e) async {
    final element = _elementOf(e);
    if (element is! PropertyAccessorElement && element is! VariableElement) {
      return null;
    }
    final variable = element is PropertyAccessorElement
        ? element.variable
        : element;
    if (variable is FieldElement && variable.isEnumConstant) {
      return variable.displayName;
    }
    return switch (await _code.valuesOf(variable!)) {
      [final Expression value] => _channel(value),
      _ => null,
    };
  }

  /// [e] as text, with a [_hole] for what is not written out.
  Future<String> _subject(Expression e, Set<Element> seen) async {
    switch (e) {
      case SimpleStringLiteral(:final value):
        return value;
      case AdjacentStrings(:final strings):
        return [for (final s in strings) await _subject(s, seen)].join();
      case StringInterpolation(:final elements):
        return [
          for (final part in elements)
            switch (part) {
              InterpolationString(:final value) => value,
              InterpolationExpression(:final expression) => await _subject(
                expression,
                seen,
              ),
            },
        ].join();
    }
    final element = _elementOf(e);
    if (element == null ||
        element is FormalParameterElement ||
        !seen.add(element)) {
      return _hole;
    }
    return switch (await _code.valuesOf(element)) {
      [final Expression value] => _subject(value, seen),
      _ => _hole,
    };
  }

  static Element? _elementOf(Expression e) => switch (e) {
    SimpleIdentifier(:final element) => element?.baseElement,
    PrefixedIdentifier(:final identifier) => identifier.element?.baseElement,
    PropertyAccess(:final propertyName) => propertyName.element?.baseElement,
    MethodInvocation(:final methodName) => methodName.element?.baseElement,
    _ => null,
  };
}
