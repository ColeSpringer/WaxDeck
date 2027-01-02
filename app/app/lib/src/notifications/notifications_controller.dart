import 'dart:async';
import 'dart:convert';

import 'package:flutter/foundation.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_data/waxdeck_data.dart' show ClientSettingKeys;
import 'package:waxdeck_ui/waxdeck_ui.dart';

import '../auth/auth_controller.dart';
import '../l10n/l10n.dart';
import '../providers.dart';
import '../settings/client_settings_providers.dart';
import '../settings/notify_labels.dart';
import '../shell/router.dart';
import '../shell/routes.dart';
import '../shell/semantics_ids.dart';
import '../shell/shell_messages.dart' show ShellChannel;

/// What a notification is about, and where it goes.
///
/// Two families under one enum. The first is this device's own: its
/// finished transfer, and the surfaces a report or a problem is about (see
/// `ShellMessenger`), which nothing on the server keeps. The rest are the notification catalog's own events, which the server files
/// in an inbox and which word themselves from the same table the
/// per-target checklist reads. The sync stream's review, upload and task
/// markers refetch their surfaces and mint no row.
///
/// A closed set rather than free text, so the destination is decided in
/// one place. A catalog event this build does not know still draws, in
/// the server's own words, with nowhere better to go than this screen.
enum NotificationKind {
  download('download', WaxIcons.downloads, WaxRoute.downloads, isHint: true),
  playback('playback', WaxIcons.play, WaxRoute.nowPlaying, isHint: true),
  radio('radio', WaxIcons.radio, WaxRoute.radio, isHint: true),
  library('library', WaxIcons.library, WaxRoute.music, isHint: true),
  playlists('playlists', WaxIcons.playlists, WaxRoute.playlists, isHint: true),
  podcasts('podcasts', WaxIcons.podcasts, WaxRoute.podcasts, isHint: true),
  uploads('uploads', WaxIcons.upload, WaxRoute.uploads, isHint: true),
  reviewQueue(
    'review-queue',
    WaxIcons.hourglass,
    WaxRoute.review,
    isHint: true,
  ),
  settings('settings', WaxIcons.settings, WaxRoute.settings, isHint: true),
  health('health', WaxIcons.warning, WaxRoute.health, isHint: true),
  tasks('tasks', WaxIcons.refresh, WaxRoute.tasks, isHint: true),
  administration(
    'administration',
    WaxIcons.admin,
    WaxRoute.admin,
    isHint: true,
  ),
  joinRequested('join-requested', WaxIcons.hourglass, WaxRoute.people),
  inviteUsed('invite-used', WaxIcons.addPerson, WaxRoute.people),
  backupCompleted('backup-completed', WaxIcons.success, WaxRoute.backups),
  backupFailed('backup-failed', WaxIcons.warning, WaxRoute.backups),
  catalogReset('catalog-reset', WaxIcons.warning, WaxRoute.libraries),
  reviewReady('review-ready', WaxIcons.hourglass, WaxRoute.review),
  feedDisabled('feed-disabled', WaxIcons.warning, WaxRoute.podcasts),
  subscriptionFailed(
    'subscription-failed',
    WaxIcons.warning,
    WaxRoute.podcasts,
  ),
  gpodderDeviceRemoved(
    'gpodder-device-removed',
    WaxIcons.podcasts,
    WaxRoute.podcasts,
  ),
  episodeDownloaded('episode-downloaded', WaxIcons.podcasts, WaxRoute.podcasts),
  episodeArrived('episode-arrived', WaxIcons.podcasts, WaxRoute.podcasts),
  importCompleted('import-completed', WaxIcons.success, WaxRoute.review),
  playlistSynced('playlist-synced', WaxIcons.refresh, WaxRoute.playlists),
  jobFinished('job-finished', WaxIcons.success, WaxRoute.tasks),
  jobFailed('job-failed', WaxIcons.warning, WaxRoute.tasks),
  toolTaskFailed('tool-task-failed', WaxIcons.warning, WaxRoute.tasks),
  downloadIncomplete('download-incomplete', WaxIcons.warning, WaxRoute.tasks),
  healthFixFinished('health-fix-finished', WaxIcons.success, WaxRoute.health),
  coverNotFound('cover-not-found', WaxIcons.warning, WaxRoute.review);

  const NotificationKind(
    this.token,
    this.glyph,
    this.location, {
    this.isHint = false,
  });

  /// The one name this kind has outside Dart: the server's event name,
  /// and what a row's identifier is built from. A Dart value's `name`
  /// would let a rename break the driver silently.
  final String token;

  final WaxGlyph glyph;

  /// Where tapping the row goes when the row names nowhere better.
  final String location;

  /// Whether this kind is a session-local row rather than a catalog
  /// event. A download words itself from the bell's own copy and a report
  /// brings its words; the catalog events word themselves from the notify
  /// table.
  final bool isHint;

  /// Whether the row is a queue of work somebody answers, which is
  /// what a resolve means for it: the check glyph marks the queue as
  /// done, where another kind resolved by a deletion keeps its own.
  bool get isQueue =>
      this == NotificationKind.reviewReady ||
      this == NotificationKind.joinRequested;

  /// Whether news of this kind is about one entity rather than about a
  /// surface - which is what makes a pid worth recording, what
  /// [locationFor] opens, and what keeps two broken feeds two rows.
  bool get namesEntity =>
      this == NotificationKind.feedDisabled ||
      this == NotificationKind.episodeArrived ||
      this == NotificationKind.episodeDownloaded ||
      this == NotificationKind.playlistSynced ||
      this == NotificationKind.importCompleted ||
      this == NotificationKind.coverNotFound;

  /// The kind one catalog event means, or null for an event this build
  /// does not know.
  static NotificationKind? forEvent(String event) {
    for (final kind in NotificationKind.values) {
      if (!kind.isHint && kind.token == event) return kind;
    }
    return null;
  }

  /// The kind [token] names, one of this device's own included, or null.
  static NotificationKind? forToken(String token) {
    for (final kind in NotificationKind.values) {
      if (kind.token == token) return kind;
    }
    return null;
  }

  /// What the row's overline says: the surface, not the change.
  String labelOf(AppLocalizations l10n) => switch (this) {
    NotificationKind.playback => l10n.settingsSectionPlaybackTitle,
    NotificationKind.radio => l10n.shellNavRadio,
    NotificationKind.library => l10n.searchLibraryOverline,
    NotificationKind.uploads => l10n.uploadsTitle,
    NotificationKind.settings => l10n.settingsTitle,
    NotificationKind.administration => l10n.shellNavAdmin,
    NotificationKind.reviewReady ||
    NotificationKind.coverNotFound ||
    NotificationKind.reviewQueue => l10n.bellSurfaceReview,
    NotificationKind.download => l10n.bellSurfaceDownloads,
    NotificationKind.joinRequested ||
    NotificationKind.inviteUsed => l10n.bellSurfacePeople,
    NotificationKind.backupCompleted ||
    NotificationKind.backupFailed => l10n.bellSurfaceBackups,
    NotificationKind.catalogReset => l10n.bellSurfaceLibraries,
    NotificationKind.feedDisabled ||
    NotificationKind.subscriptionFailed ||
    NotificationKind.gpodderDeviceRemoved ||
    NotificationKind.episodeArrived ||
    NotificationKind.episodeDownloaded ||
    NotificationKind.podcasts => l10n.bellSurfacePodcasts,
    NotificationKind.importCompleted => l10n.bellSurfaceImports,
    NotificationKind.playlistSynced ||
    NotificationKind.playlists => l10n.bellSurfacePlaylists,
    NotificationKind.jobFinished ||
    NotificationKind.jobFailed ||
    NotificationKind.toolTaskFailed ||
    NotificationKind.downloadIncomplete ||
    NotificationKind.tasks => l10n.bellSurfaceTasks,
    NotificationKind.healthFixFinished ||
    NotificationKind.health => l10n.bellSurfaceHealth,
  };

  /// The one sentence a finished transfer says, or null for a report,
  /// which brings its own, and a catalog event.
  ///
  /// The kind's own rather than the recorder's, so a controller can
  /// record a row with no table to word it. Null rather than a fallback,
  /// because a catalog event has better words waiting in the notify
  /// table and a wire token is not a sentence.
  String? hintMessageOf(AppLocalizations l10n) => switch (this) {
    NotificationKind.download => l10n.bellDownloadFinished,
    _ => null,
  };

  /// Where a row goes: the entity the marker named where it named one,
  /// the kind's own surface otherwise. Only [namesEntity] kinds carry a
  /// pid, which is what makes kind and pid together a row's identity.
  String locationFor(String? pid) => switch (this) {
    NotificationKind.feedDisabled ||
    NotificationKind.episodeArrived when pid != null => WaxRoute.show(pid),
    NotificationKind.episodeDownloaded when pid != null => WaxRoute.episode(
      pid,
    ),
    NotificationKind.playlistSynced when pid != null => WaxRoute.playlist(pid),
    NotificationKind.importCompleted || NotificationKind.coverNotFound
        when pid != null =>
      WaxRoute.reviewEntry(pid),
    _ => location,
  };

  /// The entity a visit at [location] is at or under, for the kinds whose
  /// rows point at one; null for every other kind and for a location
  /// outside the entity's own. What lets a visit settle a row this client
  /// never loaded, by the pid the address names.
  String? entityAt(String location) {
    if (!namesEntity) return null;
    const probe = '\u0000';
    final parts = locationFor(probe).split(probe);
    final path = Uri.parse(location).path;
    if (parts.length != 2 || !path.startsWith(parts.first)) return null;
    final pid = path.substring(parts.first.length).split('/').first;
    return pid.isEmpty ? null : pid;
  }
}

/// One failure a problem's row stands for: what of it is still unsettled,
/// and how often it was said in the row's words.
@immutable
class ProblemSaying {
  const ProblemSaying(
    this.channel,
    this.open, {
    this.names = const <String, String>{},
    this.count = 1,
  });

  /// The [ShellChannel], by its name, as it is stored.
  final String channel;

  /// The subjects still to be settled.
  final Set<String> open;

  /// What a person knows them by, a line each, for those the sentence does
  /// not name. No part of what tells two failures apart.
  final Map<String, String> names;

  /// How often it was said. Once for a bulk run, however many it was about.
  final int count;

  bool sameAs(ProblemSaying other) =>
      channel == other.channel && setEquals(open, other.open);

  bool isAbout(Object run, Set<Object?> subjects) =>
      run is ShellChannel && run.name == channel && open.any(subjects.contains);

  /// This with [subjects] settled, their lines gone with them.
  ProblemSaying _settling(Set<Object?> subjects) => ProblemSaying(
    channel,
    <String>{...open}..removeAll(subjects),
    names: <String, String>{...names}
      ..removeWhere((subject, _) => subjects.contains(subject)),
    count: count,
  );

  /// This, said again as [older] was before it.
  ProblemSaying _after(ProblemSaying older) => ProblemSaying(
    channel,
    open,
    names: <String, String>{...older.names, ...names},
    count: count + older.count,
  );
}

/// One thing worth telling somebody about.
///
/// Either an inbox row the server kept, which carries an [id] and reaches
/// every device, or one of this device's own, which carries a [localId]: a
/// finished transfer or a report (`ShellMessenger.report`), kept while the
/// app is open, or a [problem] (`ShellMessenger.problem`), which outlives
/// it here.
class WaxNotification {
  const WaxNotification({
    required this.at,
    this.id,
    this.localId,
    this.words,
    this.text,
    this.sayings = const <ProblemSaying>[],
    this.details = const <String>[],
    this.leadsTo,
    this.open,
    this.run,
    this.subject,
    this.kind,
    this.event = '',
    this.serverTitle = '',
    this.serverBody = '',
    this.targetPid,
    this.read = false,
    this._count = 1,
    this.resolved = false,
  });

  /// The inbox row this is, or null for a session-local one.
  final String? id;

  /// Which of this device's own rows this is, a new one for every time
  /// something was said; null for an inbox row.
  final int? localId;

  /// A report's sentence in the locale drawing it, null for every other
  /// row.
  final String Function(AppLocalizations l10n)? words;

  /// A problem's sentence, worded as it was raised; null for every other
  /// row.
  final String? text;

  /// The failures a problem's row stands for, each until it is settled.
  final List<ProblemSaying> sayings;

  /// The lines a report has under its sentence on the Notifications screen,
  /// which neither its bar nor the bell draws: the bell opens that screen
  /// for them.
  final List<String> details;

  /// Where a report leads when that is not its kind's own surface.
  final String? leadsTo;

  /// Opens what a report holds and no location names; null where it only
  /// leads somewhere.
  final void Function()? open;

  /// What a report's message coalesced by, and what it was about there: a
  /// later report takes this row's place only with the same of both and the
  /// same [location], and neither holding a result ([open]). The two are
  /// what it is taken back by.
  final Object? run;
  final Object? subject;

  /// Null only for a catalog event this build does not know.
  final NotificationKind? kind;

  /// The wire token, which is what words an unknown event's row and what
  /// its identifier is built from.
  final String event;

  /// The server's own English, drawn only where [kind] is null.
  final String serverTitle;
  final String serverBody;

  /// The row's latest occurrence, which is when it is drawn and what the
  /// merge orders by: a keyed row that folds a new occurrence rises under
  /// the same id.
  final DateTime at;

  final int _count;

  /// How many occurrences the row folds.
  int get count => problem
      ? sayings.fold(0, (total, saying) => total + saying.count)
      : _count;

  /// Whether what the row reports has been dealt with: a queue emptied, a
  /// request to join decided, the playlist or subscription it names deleted. A
  /// resolved row never navigates.
  final bool resolved;

  /// The entity the row named, where it named one: the show whose feed
  /// was disabled, the episode that arrived. Null where the kind's own
  /// surface is the whole answer.
  final String? targetPid;

  /// Whether this has been dealt with: an inbox row stamped read, or one of
  /// this device's own somebody has been shown.
  final bool read;

  /// Whether this is a failure, kept until it is read and settled.
  bool get problem => text != null;

  bool get fromInbox => id != null;

  /// Whether this is what a message left (see `ShellMessenger.report` and
  /// `ShellMessenger.problem`).
  bool get isReport => words != null || problem;

  /// Whether [other] is a problem in the same words about the same place,
  /// which one row says. One that holds a result is a row of its own.
  bool saysAs(WaxNotification other) =>
      open == null && other.open == null && _wordedAs(other);

  bool _wordedAs(WaxNotification other) =>
      problem &&
      text == other.text &&
      kind == other.kind &&
      location == other.location &&
      listEquals(details, other.details);

  /// What a message said, in its own words, and how often a problem was.
  String? _saidIn(AppLocalizations l10n) => switch (text) {
    final text? => count > 1 ? l10n.bellRepeated(text, count) : text,
    null => words?.call(l10n),
  };

  /// [_saidIn], and under it a problem's [openNames].
  String? _saidAndNamedIn(AppLocalizations l10n) => switch (_saidIn(l10n)) {
    final said? => <String>[said, ...openNames].join('\n'),
    null => null,
  };

  /// The lines of what is still open of a problem, the last said first. Two
  /// files of one failure can have one title, and are a line each; what was
  /// asked of one thing twice is a line once.
  List<String> get openNames {
    final lines = <String>[];
    final said = <(String, String)>{};
    for (final saying in sayings) {
      final own = <String>[
        for (final subject in saying.open)
          if (said.add((saying.channel, subject))) ?saying.names[subject],
      ];
      lines.addAll(own.where((line) => !lines.contains(line)).toList());
    }
    return lines;
  }

  /// A problem's whole text, for copying.
  String get wholeText => <String>[?text, ...openNames, ...details].join('\n');

  /// Whether the bell cuts this problem short, so that only the
  /// Notifications screen says it whole.
  bool cutOnBell(AppLocalizations l10n) {
    if (!problem) return false;
    final line = bellLineOf(l10n);
    return details.isNotEmpty ||
        line.length > 160 ||
        '\n'.allMatches(line).length > 2;
  }

  /// What a row that can be deleted is deleted by, and addressed by: the
  /// inbox row's id, or a report's own; null for a finished transfer,
  /// which a visit takes away.
  String? get rowId => id ?? (isReport ? 'local-$localId' : null);

  String get location =>
      leadsTo ?? kind?.locationFor(targetPid) ?? WaxRoute.notifications;

  /// The check means done, so only a queue that was answered wears it.
  WaxGlyph get glyph => resolved && (kind?.isQueue ?? false)
      ? WaxIcons.check
      : kind?.glyph ?? WaxIcons.bell;

  /// What the row says. A finished transfer says the bell's own sentence;
  /// a report names its surface, since a title is one line and its
  /// sentence, which can be several, is its [detailOf]; a catalog event
  /// says what the per-target checklist calls it, and an event this build
  /// does not know says what the server called it.
  String messageOf(AppLocalizations l10n) => isReport
      ? surfaceOf(l10n)
      : kind?.hintMessageOf(l10n) ??
            notifyRowTitle(
              l10n,
              event,
              serverTitle,
              count: count,
              resolved: resolved,
            );

  /// What the bell's line says after the surface: a report's sentence and
  /// what it is about, its [details] left to the screen, the count where the
  /// row folded, the server's detail where it did not, so two rows of one
  /// event read differently.
  String bellLineOf(AppLocalizations l10n) =>
      _saidAndNamedIn(l10n) ??
      (kind == null ||
              kind!.isHint ||
              resolved ||
              count > 1 ||
              serverBody.isEmpty
          ? messageOf(l10n)
          : serverBody);

  /// The line under the message: what happened, in a report's own words
  /// or the server's.
  ///
  /// The server's rather than the catalogue's, and this way round on
  /// purpose. The heading says which kind of thing happened and stays
  /// localized; the body is the only place the *which one* lives - the
  /// episode, the show and its failure count, the playlist and what
  /// moved in it - so drawing the catalogue's generic help instead
  /// would render five episodes from five shows as five identical rows.
  /// Empty for a row the server sent no body for, and the catalogue's
  /// help is what fills that in.
  String detailOf(AppLocalizations l10n) {
    if (_saidAndNamedIn(l10n) case final said?) {
      return [said, ...details].join('\n');
    }
    // A queue that was answered says so in its heading; the body names the
    // last entry that waited in it, which would contradict "cleared".
    if (resolved && (kind?.isQueue ?? false)) return '';
    return serverBody.isNotEmpty
        ? serverBody
        : notifyTokenHelp(l10n, event, '');
  }

  /// The overline: which surface this is about, or the raw token for an
  /// event with no surface this build knows.
  String surfaceOf(AppLocalizations l10n) => kind?.labelOf(l10n) ?? event;

  WaxNotification asRead() => _copy(read: true);

  /// This row as it is stored, with what only [own] knows of it: the two
  /// are one, said last at the same moment.
  WaxNotification? _ownedBy(WaxNotification own) =>
      _wordedAs(own) && at.isAtSameMomentAs(own.at)
      ? _copy(localId: own.localId, open: own.open)
      : null;

  WaxNotification _copy({
    int? localId,
    void Function()? open,
    bool? read,
    List<ProblemSaying>? sayings,
  }) => WaxNotification(
    at: at,
    id: id,
    localId: localId ?? this.localId,
    words: words,
    text: text,
    sayings: sayings ?? this.sayings,
    details: details,
    leadsTo: leadsTo,
    open: open ?? this.open,
    run: run,
    subject: subject,
    kind: kind,
    event: event,
    serverTitle: serverTitle,
    serverBody: serverBody,
    targetPid: targetPid,
    read: read ?? this.read,
    count: _count,
    resolved: resolved,
  );

  /// This problem without the sayings [which] picks, null with none left.
  WaxNotification? _without(bool Function(ProblemSaying saying) which) {
    if (!sayings.any(which)) return this;
    final left = <ProblemSaying>[
      for (final saying in sayings)
        if (!which(saying)) saying,
    ];
    return left.isEmpty ? null : _copy(sayings: left);
  }

  /// This row with [subjects] settled in the sayings [about] picks, null
  /// where nothing of a problem is left open.
  WaxNotification? _settling(
    bool Function(ProblemSaying saying) about,
    Set<Object?> subjects,
  ) => !sayings.any(about)
      ? this
      : _copy(
          sayings: <ProblemSaying>[
            for (final saying in sayings)
              about(saying) ? saying._settling(subjects) : saying,
          ],
        )._without((saying) => saying.open.isEmpty);

  /// What this row is about rather than where it sits. Two templates,
  /// because the stand-in for a missing pid is vocabulary the driver
  /// writes too, and the registry is where that lives (rule 8).
  ///
  /// An inbox row is addressed by its own id, not by what it is about:
  /// the inbox keeps ninety days, so two nightly backups and two
  /// failures of one feed are all legitimately on the list at once, and
  /// anything coarser would be one handle naming several rows. So are two
  /// reports about one surface, each with an id for the session. A
  /// finished transfer keeps the (kind, pid) form, which is unique because
  /// there is one at most.
  String get semanticsId {
    final row = rowId;
    if (row != null) {
      return SemanticsIds.notificationRow(kind?.token ?? event, row);
    }
    final token = kind?.token ?? event;
    final pid = targetPid;
    return pid == null
        ? SemanticsIds.notificationRowPlain(token)
        : SemanticsIds.notificationRow(token, pid);
  }
}

/// What only this device knows: its own finished transfer, what it reported
/// that nobody had just asked for (`ShellMessenger.report`), and what went
/// wrong here (`ShellMessenger.problem`).
///
/// The first two last as long as the session, by design and not by
/// omission: nothing on the server describes them, and nothing a second
/// device would want told to it. A problem may be all that is left of what
/// was lost, so it is kept on this device, filed per account, until it is
/// settled, deleted or [problemAge] old. The catalog events are the inbox's.
///
/// One row for the transfers, the latest: a sweep finishing forty
/// downloads is one thing to say, most recently. By the same reasoning one
/// for each run of reports about one thing, and [reportCap] at most.
class LocalNotifications extends Notifier<List<WaxNotification>>
    with StoredSetting<List<WaxNotification>> {
  /// How many reports are kept, the oldest going first, and how many
  /// problems apart from them.
  static const int reportCap = 20;
  static const int problemCap = 50;

  /// How long a problem is kept after it last happened.
  static const Duration problemAge = Duration(days: 30);

  String? _account;

  @override
  String? get settingKey => switch (_account) {
    final account? => ClientSettingKeys.bellProblemsOf(account),
    null => null,
  };

  @override
  List<WaxNotification> get defaultValue => const <WaxNotification>[];

  /// Newest first.
  @override
  List<WaxNotification> build() {
    // Rebuilt when the account changes, which is what empties the list:
    // what the previous session observed is not this one's, and the next
    // person to sign in on this device saw none of it. Watched rather
    // than cleared from the binder's disposal, because a disposal
    // callback may not modify another provider at all - riverpod asserts
    // on it in debug and swallows it in release.
    final account = ref.watch(signedInAccountProvider);
    if (account != _account) _early.clear();
    _account = account;
    return hydrate();
  }

  /// The changes made while the stored rows were still being read.
  final _early = <List<WaxNotification> Function(List<WaxNotification> rows)>[];

  /// Makes [change], which answers the list it was given where it changes
  /// nothing, on the rows shown and on the stored ones, once they are read
  /// if they are still to come. The two differ where another tab of the
  /// browser has kept, read or deleted a problem since.
  void _change(
    List<WaxNotification> Function(List<WaxNotification> rows) change,
  ) {
    final shown = state;
    final next = change(shown);
    if (reading) {
      _early.add(change);
      put(next);
      return;
    }
    _early.clear();
    final stored = storedNow;
    if (stored == null) {
      if (!identical(next, shown)) put(next);
      return;
    }
    final rows = <WaxNotification>[
      for (final row in stored.value)
        shown.map(row._ownedBy).nonNulls.firstOrNull ?? row,
    ];
    if (!identical(next, shown)) keep(next);
    final kept = change(rows);
    if (encode(kept) != encode(rows)) persist(kept);
  }

  /// The [WaxNotification.localId]s of the rows shown that [which] picks:
  /// what is read or taken off is what was here to be seen, not what
  /// another tab stored since.
  Set<int?> _shown(bool Function(WaxNotification row) which) => <int?>{
    for (final row in state)
      if (which(row)) row.localId,
  };

  @override
  List<WaxNotification> merge(
    List<WaxNotification> mine,
    List<WaxNotification> stored,
  ) {
    var rows = stored;
    for (final change in _early) {
      rows = change(rows);
    }
    _early.clear();
    return rows;
  }

  /// The problems alone: what else is here lasts the session.
  @override
  String encode(List<WaxNotification> value) => jsonEncode(<Object>[
    for (final row in value)
      if (row.problem)
        <String, Object?>{
          'text': row.text,
          'details': row.details,
          'kind': row.kind?.token,
          'location': row.leadsTo,
          'at': row.at.toUtc().toIso8601String(),
          'read': row.read,
          'sayings': <Object>[
            for (final saying in row.sayings)
              <String, Object>{
                'channel': saying.channel,
                'subjects': saying.open.toList(),
                'names': saying.names,
                'count': saying.count,
              },
          ],
        },
  ]);

  @override
  List<WaxNotification>? decode(String raw) {
    try {
      final decoded = jsonDecode(raw);
      if (decoded is! List) return null;
      return _capped(<WaxNotification>[
        for (final row in decoded) ?_storedRow(row),
      ]);
    } on FormatException {
      return null;
    }
  }

  /// One stored row, or null for one this build cannot read.
  WaxNotification? _storedRow(Object? raw) {
    if (raw case {
      'text': final String text,
      'details': final List<Object?> details,
      'kind': final String token,
      'location': final String? location,
      'at': final String at,
      'read': final bool read,
      'sayings': final List<Object?> sayings,
    }) {
      final kind = NotificationKind.forToken(token);
      final when = DateTime.tryParse(at);
      final said = <ProblemSaying>[
        for (final saying in sayings)
          if (saying case {
            'channel': final String channel,
            'subjects': final List<Object?> subjects,
            'count': final int count,
          })
            ProblemSaying(
              channel,
              subjects.whereType<String>().toSet(),
              names: switch (saying['names']) {
                final Map<String, Object?> names => <String, String>{
                  for (final MapEntry(:key, :value) in names.entries)
                    if (value is String) key: value,
                },
                _ => const <String, String>{},
              },
              count: count,
            ),
      ];
      if (kind == null || when == null || said.isEmpty) return null;
      return WaxNotification(
        localId: ++_lastId,
        kind: kind,
        event: token,
        text: text,
        sayings: said,
        details: details.whereType<String>().toList(),
        leadsTo: location,
        at: when.toLocal(),
        read: read,
      );
    }
    return null;
  }

  /// [rows] within what is kept, the oldest going first.
  static List<WaxNotification> _capped(List<WaxNotification> rows) {
    final since = DateTime.now().subtract(problemAge);
    var reports = 0;
    var problems = 0;
    return <WaxNotification>[
      for (final row in rows)
        if (row.problem
            ? row.at.isAfter(since) && ++problems <= problemCap
            : !row.isReport || ++reports <= reportCap)
          row,
    ];
  }

  /// The last [WaxNotification.localId] given out.
  int _lastId = 0;

  /// Where the visitor is, as the router last reported it. Null before
  /// the first navigation, which is a launch that has not been anywhere
  /// yet.
  String? _here;

  /// Whether standing at [location] deals with news pointing at
  /// [target]: the same place, or somewhere inside it, carrying every
  /// query parameter [target] names.
  ///
  /// The prefix half is what makes one rule cover every kind. Review
  /// news points at the queue and is dealt with by opening an entry in
  /// it; a show's news is dealt with by opening one of its episodes.
  /// Neither is the row's own location, and both are unmistakably "I
  /// went and looked". A query names a view of a screen (who waits to
  /// join), which the screen's other views do not deal with.
  static bool under(String location, String target) {
    final at = Uri.parse(location);
    final to = Uri.parse(target);
    return (at.path == to.path || at.path.startsWith('${to.path}/')) &&
        _carries(at, to);
  }

  /// Whether [at] carries every query parameter [target] names, each with
  /// the same value.
  static bool _carries(Uri at, Uri target) => target.queryParameters.entries
      .every((p) => at.queryParameters[p.key] == p.value);

  /// Whether the visitor is already looking at exactly what [target]
  /// names.
  ///
  /// Exact, where [dismissUnder] is a prefix. The two rules are asking
  /// different questions: "I went and looked" is answered by arriving
  /// anywhere inside the thing, while "this is not news, it is the
  /// screen in front of me" is only true of the screen itself. Matching
  /// downward on insert would swallow news about a show while its
  /// reader was looking at a different one, since a row with no pid
  /// points at the bare surface those all sit under - and swallowed is
  /// worse than a badge, because nothing brings it back.
  bool _dealtWith(String target) {
    final here = _here;
    if (here == null) return false;
    final at = Uri.parse(here);
    final to = Uri.parse(target);
    return at.path == to.path && _carries(at, to);
  }

  /// Whether the page the visitor is on can be seen: the app is in front,
  /// a desktop window without the focus included, and nothing (a sheet, a
  /// dialog, a menu) lies over the page. The router's location says
  /// neither, and a locked phone keeps the player's. True with no router of
  /// the app's, whose history this asks first: without one there may be no
  /// binding either.
  bool get pageInSight {
    final history = ref.read(waxHistoryProvider);
    if (history == null) return true;
    return !history.pagelessOnTop &&
        switch (WidgetsBinding.instance.lifecycleState) {
          null ||
          AppLifecycleState.resumed ||
          AppLifecycleState.inactive => true,
          AppLifecycleState.hidden ||
          AppLifecycleState.paused ||
          AppLifecycleState.detached => false,
        };
  }

  /// Where the visitor is, for the inbox half's own dismissal rule.
  String? get here => _here;

  /// How many rows nobody has been shown.
  int get unseen => state.where((row) => !row.read).length;

  /// Marks read exactly the news the bell drew, once its menu has been
  /// read: these rows rather than everything so far, so one landing after
  /// the build stays unread. Inbox rows have a stamp of their own.
  void markSeen(Iterable<WaxNotification> drawn) {
    final shown = {for (final row in drawn) row.localId};
    _read((row) => shown.contains(row.localId));
  }

  /// Marks [row] read, or the one that says it since, for a message whose
  /// result was opened or whose bar was closed by hand.
  void markRead(WaxNotification row) =>
      _read((r) => r.localId == row.localId || r.saysAs(row));

  /// Marks every row read, drawn or not: reading everything is what the
  /// reader asked for, where opening the bell only says what it managed
  /// to show them.
  void markAllSeen() => _read((_) => true);

  void _read(bool Function(WaxNotification row) which) {
    final ids = _shown(which);
    if (ids.isEmpty) return;
    bool due(WaxNotification row) => !row.read && ids.contains(row.localId);
    _change(
      (rows) => !rows.any(due)
          ? rows
          : <WaxNotification>[
              for (final row in rows)
                if (due(row)) row.asRead() else row,
            ],
    );
  }

  void clear() => _drop((_) => true);

  /// Takes [row], one of this device's own, off the list for good.
  void delete(WaxNotification row) => _drop((r) => r.localId == row.localId);

  void _drop(bool Function(WaxNotification row) which) {
    final ids = _shown(which);
    if (ids.isEmpty) return;
    _change(
      (rows) => <WaxNotification>[
        for (final row in rows)
          if (!ids.contains(row.localId)) row,
      ],
    );
  }

  /// Drops the finished transfer [location] deals with, reads the rows a
  /// visit to the Notifications screen showed, and remembers where the
  /// visitor now is.
  ///
  /// A transfer is dealt with when its destination is visited. That
  /// is the whole rule, and it is the router that knows when it
  /// happens - which is what makes it hold for every way of getting
  /// there: a row in the bell, a row on the notifications screen, a
  /// link, the sidebar, or a search result. A row the visit does not
  /// answer stays, and a later event for the same thing arrives as a new
  /// row, because news arriving after you looked is news.
  ///
  /// A report is not: its surface never says what it said, the player
  /// least of all what it skipped. The Notifications screen shows both, so
  /// every row is read once that is left, and still reads Unread while it
  /// is being read there.
  void dismissUnder(String location) {
    final from = _here;
    _here = location;
    _drop((row) => !row.isReport && under(location, row.location));
    if (from != null &&
        under(from, WaxRoute.notifications) &&
        !under(location, WaxRoute.notifications)) {
      markAllSeen();
    }
  }

  /// Native only: web has no local download manager, so no transfer of
  /// its own to announce. Server-side fetches ride the stream above.
  void recordDownloadCompleted({DateTime? at}) {
    const kind = NotificationKind.download;
    // News about the screen in front of you is not news. Recording it
    // would badge the bell with a row whose only instruction is "go
    // where you already are", and there is nothing the reader could do
    // to make it go away.
    if (_dealtWith(kind.location)) return;
    final row = WaxNotification(
      localId: ++_lastId,
      kind: kind,
      event: kind.token,
      at: at ?? DateTime.now(),
    );
    _change(
      (rows) => <WaxNotification>[
        row,
        for (final other in rows)
          if (other.isReport) other,
      ],
    );
  }

  /// Records a message raised through `ShellMessenger.report`, which is
  /// the one caller, and answers its row.
  ///
  /// It takes the place of the last one of its [run] about the same
  /// [subject] that leads to the same place, unread again: a run of skipped
  /// tracks is one row with the count it reached, and two mixes are two. One
  /// with no run is a row of its own, and so is one that holds a result,
  /// which its row is the only way back to. As good news it settles a
  /// problem of the same two. Raised with the place it leads to in sight it
  /// was seen as it was said, so it is on record and badges nothing. One
  /// that holds a result leads to something not on screen, so it badges
  /// wherever the visitor is.
  WaxNotification recordReport(
    String Function(AppLocalizations l10n) words, {
    required NotificationKind about,
    List<String> details = const <String>[],
    String? location,
    void Function()? open,
    Object? run,
    Object? subject,
  }) {
    final row = WaxNotification(
      localId: ++_lastId,
      kind: about,
      event: about.token,
      words: words,
      details: details,
      leadsTo: location,
      open: open,
      run: run,
      subject: subject,
      at: DateTime.now(),
      read:
          open == null && _dealtWith(location ?? about.location) && pageInSight,
    );
    bool replaced(WaxNotification other) =>
        !other.problem &&
        run != null &&
        open == null &&
        other.open == null &&
        other.run == run &&
        other.subject == subject &&
        other.location == row.location;
    _change(
      (rows) => _capped(<WaxNotification>[
        row,
        for (final other in _settle(rows, run, {subject}))
          if (!replaced(other)) other,
      ]),
    );
    return row;
  }

  /// Records a failure raised through `ShellMessenger.problem`, which is the
  /// one caller, and answers its row: unread, whatever is in sight, and on
  /// top.
  ///
  /// The same words about the same place are one row with a count, which
  /// stands for each failure they were said of until that is settled: two
  /// settings refused in one outage read alike and are saved one at a time.
  /// Each of [subjects] is known by its line in [names], which is no part of
  /// that. Other words take the place of what was said on the same [channel]
  /// about the same [subjects], all of them. One that holds a result does
  /// neither, its row being the only way back to it.
  WaxNotification recordProblem(
    String text, {
    required NotificationKind about,
    required ShellChannel channel,
    required Set<String> subjects,
    Map<String, String> names = const <String, String>{},
    List<String> details = const <String>[],
    String? location,
    void Function()? open,
  }) {
    final said = ProblemSaying(channel.name, subjects, names: names);
    final row = WaxNotification(
      localId: ++_lastId,
      kind: about,
      event: about.token,
      text: text,
      sayings: <ProblemSaying>[said],
      details: details,
      leadsTo: location,
      open: open,
      at: DateTime.now(),
    );
    _change((rows) {
      var sayings = row.sayings;
      final others = <WaxNotification>[];
      for (final other in rows) {
        if (other.saysAs(row)) {
          sayings = _joined(sayings, other.sayings);
        } else if (open != null || other.open != null) {
          others.add(other);
        } else if (other.problem) {
          if (other._without((s) => s.sameAs(said)) case final left?) {
            others.add(left);
          }
        } else if (other.run != channel ||
            !setEquals(<Object?>{other.subject}, subjects)) {
          others.add(other);
        }
      }
      return _capped(<WaxNotification>[row._copy(sayings: sayings), ...others]);
    });
    return row;
  }

  /// [sayings] and [others], those of just the same things counted together.
  static List<ProblemSaying> _joined(
    List<ProblemSaying> sayings,
    List<ProblemSaying> others,
  ) => <ProblemSaying>[
    for (final saying in sayings)
      others
          .where(saying.sameAs)
          .fold(saying, (total, other) => total._after(other)),
    for (final other in others)
      if (!sayings.any(other.sameAs)) other,
  ];

  /// Takes what was said on [run] about [subjects] off the list, as its bar
  /// is taken back or good news comes of it: an offline start that made
  /// itself once the server was back is no news.
  void withdrawReports(Object run, Set<Object> subjects) => _change((rows) {
    final left = _settle(rows, run, subjects);
    bool about(WaxNotification row) =>
        !row.problem &&
        row.isReport &&
        row.run == run &&
        subjects.contains(row.subject);
    return left.any(about)
        ? <WaxNotification>[
            for (final row in left)
              if (!about(row)) row,
          ]
        : left;
  });

  /// Settles every problem about [thing] on [channels], those another tab
  /// has kept since included, and answers what of it was shown here.
  Map<ShellChannel, Set<String>> withdrawAllOf(
    String thing,
    List<ShellChannel> channels,
  ) {
    Map<ShellChannel, Set<String>> about(List<WaxNotification> rows) =>
        <ShellChannel, Set<String>>{
          for (final channel in channels)
            if (_openAbout(rows, channel, thing) case final open
                when open.isNotEmpty)
              channel: open,
        };
    final shown = about(state);
    _change((rows) {
      var left = rows;
      about(rows)
          .forEach((channel, open) => left = _settle(left, channel, open));
      return left;
    });
    return shown;
  }

  /// The open subjects on [channel], each with the [WaxNotification.localId]
  /// of the last row about it, which is another once it is said again.
  Map<String, int?> openOn(ShellChannel channel) => <String, int?>{
    if (ref.mounted)
      for (final row in state.reversed)
        for (final saying in row.sayings)
          if (saying.channel == channel.name)
            for (final subject in saying.open) subject: row.localId,
  };

  /// The open subjects of [rows] on [channel] that are [thing], or have it
  /// among their parts.
  static Set<String> _openAbout(
    List<WaxNotification> rows,
    ShellChannel channel,
    String thing,
  ) => <String>{
    for (final row in rows)
      for (final saying in row.sayings)
        if (saying.channel == channel.name)
          for (final subject in saying.open)
            if (subject.split(':').contains(thing) ||
                // A control's own identifier, which joins them otherwise.
                subject.endsWith('-$thing'))
              subject,
  };

  /// [rows] with [subjects] on [run] settled in every problem said of them.
  static List<WaxNotification> _settle(
    List<WaxNotification> rows,
    Object? run,
    Set<Object?> subjects,
  ) {
    bool about(ProblemSaying saying) =>
        run != null && saying.isAbout(run, subjects);
    if (!rows.any((row) => row.sayings.any(about))) return rows;
    return <WaxNotification>[
      for (final row in rows) ?row._settling(about, subjects),
    ];
  }
}

final localNotificationsProvider =
    NotifierProvider<LocalNotifications, List<WaxNotification>>(
      LocalNotifications.new,
    );

/// What the bell leaves behind when [account]'s session ends: nothing, as
/// `forgetSearchesOnSignOut` leaves of what it searched for. Never throws.
Future<void> forgetProblemsOnSignOut(Ref ref, String account) async {
  // Through the container: the rows watch the signed-in account, so a read
  // through the auth controller's own ref is a cycle to Riverpod.
  final container = ref.container;
  if (container.exists(localNotificationsProvider)) {
    await container.read(localNotificationsProvider.notifier).clearStored();
  }
  try {
    await container
        .read(clientSettingsStoreProvider)
        .remove(ClientSettingKeys.bellProblemsOf(account));
  } on Object catch (error) {
    debugPrint('bell: the problems did not clear: $error');
  }
}

/// The account's inbox, as one read of it left it.
class InboxState {
  const InboxState({required this.rows, required this.unread});

  static const empty = InboxState(rows: <WaxNotification>[], unread: 0);

  final List<WaxNotification> rows;

  /// Unread rows across the whole inbox, not just the page held here.
  final int unread;
}

/// The account's inbox, and the writes that change it.
///
/// The read never fails loudly, and never blanks what it already had: a
/// server that cannot be reached leaves the rows it last saw standing
/// rather than putting an empty bell where a dozen unread rows were.
/// Riverpod would otherwise retry a thrown read ten times over thirteen
/// seconds and report loading in between, which for a surface that is
/// only ever a peek is a worse answer than showing what is known.
///
/// Deliberately not merged with this device's own rows here: this half is
/// asynchronous, and one that had to wait for a round trip to badge
/// the bell would be slower than the thing it is announcing.
class NotificationsController extends AsyncNotifier<InboxState> {
  /// How much of the inbox one read holds. The screen is a list, not an
  /// archive; older rows are pruned server-side anyway.
  static const int pageSize = 50;

  /// The last state anybody published, which is what a failed or
  /// overtaken read falls back to.
  InboxState _held = InboxState.empty;

  /// Bumped by every optimistic write. A read that started before one
  /// landed is answering a question that has since changed - it would
  /// put back rows the writer just deleted or re-mark ones it just
  /// read - so it discards its page and keeps what the writer left.
  int _writes = 0;

  /// The by-event writes that reached past the held page since the inbox
  /// last changed. One call settles every unread row of its events, hidden
  /// ones included, so asking again is noise until a marker's refetch or
  /// Mark all read changes what the server holds.
  final Set<String> _reached = <String>{};

  /// Set by this controller's own read-back, which is not the inbox
  /// changing.
  bool _readingBack = false;

  @override
  Future<InboxState> build() async {
    // No account, no inbox: signing out rebuilds this, and asking would
    // answer 401 on the way to the login screen.
    if (ref.watch(signedInAccountProvider) == null) {
      _held = InboxState.empty;
      return _held;
    }
    final repository = ref.watch(repositoryProvider);
    if (!_readingBack) _reached.clear();
    _readingBack = false;
    final epoch = _writes;
    final ServerNotificationPage page;
    try {
      page = await repository.listMyNotifications(limit: pageSize);
    } on Object {
      // Offline, a server too old to hold an inbox, or a payload this
      // build cannot read. Every one of them is a peek that failed, and
      // what was last known is a better answer than nothing.
      return _held;
    }
    if (epoch != _writes) return _held;
    _held = InboxState(
      rows: page.notifications.map(_inboxRow).toList(growable: false),
      unread: page.unreadCount,
    );
    // Where the visitor already is, applied to what just arrived. The
    // router announces an arrival once, and a cold start into a deep
    // link announces it while this is still loading - so without this
    // the one arrival every session has would leave its row unread.
    _dismiss(ref.read(localNotificationsProvider.notifier).here, visit: false);
    return _held;
  }

  static WaxNotification _inboxRow(ServerNotification row) => WaxNotification(
    id: row.id,
    kind: NotificationKind.forEvent(row.event),
    event: row.event,
    serverTitle: row.title,
    serverBody: row.body,
    at: row.updatedAt,
    targetPid: row.targetPid,
    read: row.read,
    count: row.count,
    resolved: row.resolvedAt != null,
  );

  /// Publishes without a refetch, so an optimistic write shows at once
  /// and the server call settles behind it.
  void _publish(List<WaxNotification> rows, int unread) {
    _writes++;
    _held = InboxState(
      rows: List<WaxNotification>.unmodifiable(rows),
      unread: unread < 0 ? 0 : unread,
    );
    state = AsyncData(_held);
  }

  /// Marks every unread inbox row read, and this device's own rows.
  Future<void> markAllRead() async {
    ref.read(localNotificationsProvider.notifier).markAllSeen();
    _reached.clear();
    if (_held.unread == 0) return;
    _publish(<WaxNotification>[for (final row in _held.rows) row.asRead()], 0);
    await _quietly(
      () => ref.read(repositoryProvider).markMyNotificationsRead(),
    );
  }

  /// Empties both halves: the inbox on the server, and this session's
  /// own rows. Destructive and irreversible, so the affordance that calls
  /// it confirms first.
  Future<void> clear() async {
    ref.read(localNotificationsProvider.notifier).clear();
    _publish(const <WaxNotification>[], 0);
    await _quietly(
      () => ref.read(repositoryProvider).clearMyNotifications(),
      readBack: true,
    );
  }

  /// Removes the resolved rows, which carry no news nobody has acted on.
  Future<void> clearCompleted() async {
    final gone = <WaxNotification>[
      for (final row in _held.rows)
        if (row.resolved) row,
    ];
    if (gone.isEmpty) return;
    _publish(<WaxNotification>[
      for (final row in _held.rows)
        if (!row.resolved) row,
    ], _held.unread - gone.where((row) => !row.read).length);
    await _quietly(
      () => ref.read(repositoryProvider).clearMyNotifications(resolved: true),
      readBack: true,
    );
  }

  /// Removes one inbox row for good.
  Future<void> delete(String id) async {
    final wasUnread = _held.rows.any((row) => row.id == id && !row.read);
    _publish(<WaxNotification>[
      for (final row in _held.rows)
        if (row.id != id) row,
    ], _held.unread - (wasUnread ? 1 : 0));
    await _quietly(
      () => ref.read(repositoryProvider).deleteMyNotification(id),
      readBack: true,
    );
  }

  /// Deals with the rows [location] answers: the transfer it drops, the
  /// inbox rows it stamps read.
  ///
  /// A visited row leaves the bell and stays on the screen, greyed: the
  /// inbox is history, so the answer to "I already dealt with that" is
  /// to stop badging it rather than to forget it happened.
  void dismissUnder(String location) {
    ref.read(localNotificationsProvider.notifier).dismissUnder(location);
    _dismiss(location, visit: true);
  }

  /// The inbox half of [dismissUnder], which the build also runs so an
  /// arrival that happened before the first read is not lost.
  ///
  /// The loaded rows the visit answers read at once; the server is told
  /// by event, so a row past the page held here settles too, and the
  /// count is read back when such a row may have been among them. Only a
  /// visit reaches past the page: a refetch re-applying where the visitor
  /// already is would otherwise ask again on every read.
  void _dismiss(String? location, {required bool visit}) {
    if (location == null) return;
    final answered = <WaxNotification>[
      for (final row in _held.rows)
        if (!row.read && LocalNotifications.under(location, row.location)) row,
    ];
    final loadedUnread = _held.rows.where((row) => !row.read).length;
    final unloaded = visit && _held.unread > loadedUnread;
    final all = _readsByEvent(location);
    // What is sent: the calls that settle a row held here, and, past the
    // page, each call not yet made since the inbox last changed.
    final reads = <_EventRead>[
      for (final read in all)
        if (answered.any(read.covers) ||
            (unloaded && !_reached.contains(read.key)))
          read,
    ];
    if (answered.isEmpty && reads.isEmpty) return;
    final reachedPast = unloaded && reads.any((r) => !_reached.contains(r.key));
    _reached.addAll(reads.map((read) => read.key));
    if (answered.isNotEmpty) {
      final read = answered.map((row) => row.id).toSet();
      _publish(<WaxNotification>[
        for (final row in _held.rows)
          if (read.contains(row.id)) row.asRead() else row,
      ], _held.unread - read.length);
    }
    // Rows the by-event calls do not name still go by id: the ones that
    // point at a surface the kind's own address does not reach.
    final covered = <String>{
      for (final row in answered)
        if (reads.any((read) => read.covers(row))) row.id!,
    };
    final byId = <String>[
      for (final row in answered)
        if (!covered.contains(row.id)) row.id!,
    ];
    unawaited(_settle(reads, byId, refetch: reachedPast));
  }

  /// The by-event writes a visit at [location] calls for: one for every
  /// kind that points at a surface the visit is at or under, and one per
  /// entity the visit is at, for the kinds whose rows point at one.
  List<_EventRead> _readsByEvent(String location) {
    final surface = <String>[];
    final entities = <String, List<String>>{};
    for (final kind in NotificationKind.values) {
      if (kind.isHint) continue;
      if (kind.namesEntity) {
        final pid = kind.entityAt(location);
        if (pid != null) {
          entities.putIfAbsent(pid, () => <String>[]).add(kind.token);
        }
      } else if (LocalNotifications.under(location, kind.location)) {
        surface.add(kind.token);
      }
    }
    return <_EventRead>[
      if (surface.isNotEmpty) _EventRead(surface),
      for (final entry in entities.entries) _EventRead(entry.value, entry.key),
    ];
  }

  Future<void> _settle(
    List<_EventRead> reads,
    List<String> ids, {
    required bool refetch,
  }) async {
    final repository = ref.read(repositoryProvider);
    for (final read in reads) {
      final sent = await _quietly(
        () => repository.markMyNotificationsRead(
          events: read.events,
          targetPid: read.pid,
        ),
      );
      // Marked on asking so a second visit does not repeat a call in
      // flight; a refused one is asked again on the next visit.
      if (!sent) _reached.remove(read.key);
    }
    if (ids.isNotEmpty) {
      await _quietly(() => repository.markMyNotificationsRead(ids: ids));
    }
    if (refetch && ref.mounted) {
      _readingBack = true;
      ref.invalidateSelf();
    }
  }

  /// Runs a write whose failure is not worth a message: the optimistic
  /// state already published is what the reader sees, and the next read
  /// of the inbox is what corrects it.
  ///
  /// [readBack] reads the inbox again when the write fails, for the
  /// writes that took rows out of the list and the badge on a guess: a
  /// refused clear would otherwise leave both wrong until the next marker.
  ///
  /// Answers whether the write went through.
  Future<bool> _quietly(
    Future<void> Function() write, {
    bool readBack = false,
  }) async {
    try {
      await write();
      return true;
    } on WaxDeckApiException {
      if (readBack && ref.mounted) {
        _readingBack = true;
        ref.invalidateSelf();
      }
      return false;
    }
  }
}

/// One by-event mark-read: the events, and the entity they are narrowed to
/// where the visit was at one.
class _EventRead {
  const _EventRead(this.events, [this.pid]);

  final List<String> events;
  final String? pid;

  /// Whether the server settles [row] by this call.
  bool covers(WaxNotification row) =>
      events.contains(row.event) && (pid == null || row.targetPid == pid);

  /// What makes two calls the same call.
  String get key => '${events.join(',')}|${pid ?? ''}';
}

final notificationsProvider =
    AsyncNotifierProvider<NotificationsController, InboxState>(
      NotificationsController.new,
      // Nothing here throws - a failed read keeps what it had - and a
      // ladder of ten attempts over thirteen seconds would be the wrong
      // answer for a peek even if it did. The binder's marker is the
      // recovery.
      retry: (_, _) => null,
    );

/// What the bell and the notifications screen draw: the account's inbox
/// merged with this device's own rows, newest first.
class NotificationsView {
  const NotificationsView({
    required this.rows,
    required this.unreadInbox,
    required this.unseenLocal,
  });

  final List<WaxNotification> rows;

  /// Unread rows across the whole inbox, not just the page held here.
  final int unreadInbox;

  final int unseenLocal;

  /// The badge: what has not been dealt with, from either half.
  int get badge => unreadInbox + unseenLocal;

  /// The peek: what has not been dealt with, from either half. A row
  /// of this device's own is dealt with by being shown; an inbox row by
  /// going where it points or by saying so.
  List<WaxNotification> get pending =>
      rows.where((row) => !row.read).toList(growable: false);
}

/// The two halves as one list, newest first.
///
/// A plain provider over both, rather than one async read that owns
/// them: this device's rows are synchronous, and merging here is what lets a
/// finished download badge the bell in the frame it finished in.
final notificationsViewProvider = Provider<NotificationsView>((ref) {
  final inbox = ref.watch(notificationsProvider).value ?? InboxState.empty;
  final own = ref.watch(localNotificationsProvider);
  final rows = <WaxNotification>[...inbox.rows, ...own]
    ..sort((a, b) => b.at.compareTo(a.at));
  return NotificationsView(
    rows: List<WaxNotification>.unmodifiable(rows),
    unreadInbox: inbox.unread,
    unseenLocal: own.where((row) => !row.read).length,
  );
});

/// What the bell holds right now.
final notificationRowsProvider = Provider<List<WaxNotification>>(
  (ref) => ref.watch(notificationsViewProvider).pending,
);

/// How many rows have not been dealt with, in either half.
final unseenNotificationsProvider = Provider<int>(
  (ref) => ref.watch(notificationsViewProvider).badge,
);
