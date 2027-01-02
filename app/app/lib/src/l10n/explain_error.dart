import 'package:waxdeck_api/waxdeck_api.dart';

import '../notifications/notifications_controller.dart' show NotificationKind;
import '../shell/asked_from.dart' show AskedFrom;
import '../shell/shell_messages.dart' show ShellChannel;
import 'formats.dart';
import 'gen/app_localizations.dart';

/// One sentence for an error surface.
///
/// The boundary between the two halves of WaxDeck is the machine `code`,
/// not the `message`: a known code renders this client's own translation,
/// an unknown one falls back to the server's sentence (the contract says
/// unknown codes stay opaque, and an English sentence beats no sentence),
/// and anything that is not an API failure at all gets the generic line -
/// a stack trace belongs to the defect log, never to a snackbar.
///
/// The server never localizes; it words its messages for a human reading
/// a log, and this is where they become copy.
String explainError(AppLocalizations l10n, Object error) {
  if (error is WaxDeckApiException) {
    return _byCode(l10n, error) ?? error.message;
  }
  return l10n.errorUnexpected;
}

/// [explainError] for the station directory's own card.
///
/// One `directory-unavailable` answers for the podcast directory too, so
/// the table's sentence cannot name the way out; only the station search
/// knows it asked the station directory, which adding a station by its
/// stream URL does without.
String explainStationDirectory(AppLocalizations l10n, Object error) =>
    error is WaxDeckApiException && error.code == 'directory-unavailable'
    ? l10n.errorStationDirectoryUnavailable
    : explainError(l10n, error);

/// The sentence for a code this client knows, or null for one it does not.
String? _byCode(AppLocalizations l, WaxDeckApiException e) => switch (e.code) {
  // Every code the spec's `Error` currently defines. A code added there
  // and not here fails `error_table_test.dart`, which reads the list out
  // of the committed bundle rather than out of a second copy of it.
  'invalid-request' =>
    _invalidRequest(l, e) ?? _refusedAddress(l, e) ?? l.errorInvalidRequest,
  'unauthenticated' => l.errorUnauthenticated,
  'forbidden' => l.errorForbidden,
  'not-found' => l.errorNotFound,
  'conflict' => _conflict(l, e) ?? l.errorConflict,
  'internal' => l.errorInternal,
  'rate-limited' => l.errorRateLimited,
  'join-refused' => _joinRefused(l, e),
  'account-pending' => l.errorAccountPending,
  'request-declined' => switch (e.params?['words']) {
    final words? when words.isNotEmpty => l.errorRequestDeclinedWords(words),
    _ => l.errorRequestDeclined,
  },
  'stream-stale' => l.errorStreamStale,
  'catalog-maintenance' => l.errorCatalogMaintenance,
  'catalog-busy' => l.errorCatalogBusy,
  'sync-reset' => l.errorSyncReset,
  'feed-unreachable' =>
    explainFeedReason(l, e.params?['reason']) ?? l.errorFeedUnreachable,
  'source-unavailable' => l.errorSourceUnavailable,
  'source-refused' => _sourceRefused(l, e),
  'directory-unavailable' => l.errorDirectoryUnavailable,
  'service-unreachable' => l.errorServiceUnreachable,
  'feature-unavailable' => _featureUnavailable(l, e),
  'endpoint-offline' => l.errorEndpointOffline,
  'endpoint-busy' => l.errorEndpointBusy,
  'endpoint-failed' => l.errorEndpointFailed,
  'endpoint-idle' => l.errorEndpointIdle,
  'no-session' => l.errorNoSession,
  'queue-end' => l.errorQueueEnd,
  'queue-start' => l.errorQueueStart,
  'quota-exceeded' => _quota(l, e),
  'storage-full' => _storageFull(l, e),
  'storage-unwritable' =>
    e.params?['reason'] == 'backup-folder'
        ? l.errorBackupFolderUnwritable
        : l.errorStorageUnwritable,
  'field-locked' => l.errorFieldLocked,
  'unsupported-format' => switch (e.params?['reason']) {
    'unreadable' => l.errorUnreadableFile,
    _ => l.errorUnsupportedFormat,
  },
  'drm-protected' => l.errorDrmProtected,
  'read-only' => l.errorReadOnly,
  'transcode-limited' => l.errorTranscodeLimited,
  'timeout' => l.errorTimeout,
  // The codes the client mints for itself, which never appear in the
  // spec's list. Keying on the code is what neutralizes the English the
  // HTTP layer would otherwise put on screen. `waxdeck_api` owns the
  // transport four; the `local-` ones name a failure of this device,
  // and they exist because borrowing a spec code for one would tell a
  // listener the server said something it never said.
  'transport' => l.errorNetwork,
  'transport-timeout' => l.errorTransportTimeout,
  'transport-empty' => l.errorTransportEmpty,
  'transport-decode' => l.errorTransportDecode,
  'local-channel-offline' => l.errorLocalChannelOffline,
  'local-command-timeout' => l.errorLocalCommandTimeout,
  'local-unregistered' => l.errorLocalUnregistered,
  // `local-protocol` deliberately has no arm: a malformed frame is a
  // defect, and its own diagnostic says more than a sentence could.
  _ => null,
};

/// The sentence for a write that carried values somebody just typed.
///
/// The table answers on the code, which is right for an operation that
/// failed and wrong for a field that was refused: `invalid-request`
/// translated says only that something was wrong, while the server's own
/// sentence names the cron field it could not parse, the root that
/// already covers that path, or the alias two genres share. Those
/// endpoints validate precisely so they can say which value refused, and
/// flattening that leaves a form with nothing to look at.
///
/// So a refusal of the input keeps the server's words, and everything
/// else - a timeout, a 500, a code carrying no detail - reads from the
/// table. The same split the timezone dialog already makes, hoisted to
/// where the other forms can reach it.
/// `feature-unavailable` joins them under one condition: that it names
/// no `feature`. That code is an umbrella, and its params are what say
/// which refusal it is - so a parameterised one still reads from the
/// table, where the sentence is translated and specific. One with no
/// params has nothing there but the umbrella's own "this server is not
/// running the feature that request needs", which is exactly wrong for
/// the refusals that are about the request: an .nsp export saying no
/// part of this rule can be written is a sentence about what the person
/// built, and the server is running the feature fine.
String explainRefusal(AppLocalizations l10n, Object error) {
  if (error is! WaxDeckApiException || error.message.trim().isEmpty) {
    return explainError(l10n, error);
  }
  if (_invalidRequest(l10n, error) case final refined?) return refined;
  // An entry someone already decided, or one another decision still holds,
  // one whose files or songs are gone or changed, one whose song an album
  // has, a name that is not free, an invite that is over, and a track with
  // no file to trim or no length to trim it by: the sentence names nothing,
  // so the table words it.
  if (error.code == 'conflict' &&
      const {
        'decided',
        'busy',
        'later-decision',
        'staged-files-gone',
        'songs-gone',
        'file-changed',
        'track-held',
        'request-decided',
        'username-taken',
        'username-asked-for',
        'invite-revoked',
        'invite-used',
        'trim-no-file',
        'trim-unmeasured',
      }.contains(error.params?['reason'])) {
    return _conflict(l10n, error)!;
  }
  if (const {
    'invalid-request',
    'conflict',
    // `endpoint-busy` exists to name what is playing, and the contract
    // says the message carries it. The table's sentence can only say
    // "something else" - which leaves a listener looking at a device
    // they were about to test with nothing to go and stop.
    'endpoint-busy',
  }.contains(error.code)) {
    return error.message;
  }
  if (error.code == 'feature-unavailable' && error.params?['feature'] == null) {
    return error.message;
  }
  // `source-unavailable` is the same shape: the sentence names which
  // bridge is missing and how to start it, which no umbrella copy can.
  if (error.code == 'source-unavailable') {
    return error.message;
  }
  return explainError(l10n, error);
}

/// Whether [error] refuses what somebody just typed, which is said beside
/// the field alone. Any other failure is kept on the bell, the form there or
/// not. [clashes] is for a form whose `conflict` is over a value it sent: a
/// name that is taken, a folder another library covers.
/// A locked field is refused where Force stands beside it.
bool refusesInput(WaxDeckApiException error, {bool clashes = false}) =>
    const {'invalid-request', 'field-locked'}.contains(error.code) ||
    clashes && error.code == 'conflict';

/// Shows [text] for something refused, with a Retry for the requests in
/// [refused] (keyed, with the code each was refused with) whose refusal
/// clears on its own: a busy catalog lets go once the job holding it
/// ends, so those are offered again rather than left to be redone.
/// [retry] gets their keys and runs only while [mounted] holds, since
/// what it sends again was started from the caller's own state. Once that
/// is gone the button leads to where it can be sent again: it is Open where
/// the caller had gone already, and a Retry pressed after it went does the
/// same. With none of them, the message stands alone.
///
/// Said as [AskedFrom.failed] where [problem] says that anything in it was
/// refused, held back or warned of, and as [AskedFrom.say] where all of it
/// went well, which settles what failed before. Their [about], [details],
/// [location], [channel], [subject] and [interrupts] these are,
/// [alsoSubjects] naming what else a run over several things failed for.
/// [name] and [names] are the problem's alone.
void showRefusal<K>(
  AskedFrom asked,
  AppLocalizations l10n,
  String text, {
  required NotificationKind about,
  String? location,
  required ShellChannel channel,
  required String subject,
  List<String> alsoSubjects = const <String>[],
  String? name,
  Map<String, String> names = const <String, String>{},
  required bool problem,
  List<String> details = const <String>[],
  required Map<K, String?> refused,
  required bool Function() mounted,
  required void Function(List<K> again) retry,
  bool interrupts = false,
}) {
  final again = <K>[
    for (final MapEntry(:key, :value) in refused.entries)
      if (value == 'catalog-busy') key,
  ];
  if (!problem) {
    for (final also in alsoSubjects) {
      asked.settled(channel, also);
    }
    asked.say(
      text,
      about: about,
      details: details,
      location: location,
      channel: channel,
      subject: subject,
      interrupts: interrupts,
    );
    return;
  }
  final gone = !mounted();
  asked.failed(
    text,
    about: about,
    channel: channel,
    subject: subject,
    alsoSubjects: alsoSubjects,
    name: name,
    names: names,
    details: details,
    location: location,
    actionLabel: again.isEmpty
        ? null
        : gone
        ? l10n.commonOpen
        : l10n.commonRetry,
    onAction: again.isEmpty
        ? null
        : () =>
              mounted() ? retry(again) : asked.goTo(location ?? about.location),
    // Open leads where the row does, which has the lines the bar left out.
    actionReads: gone && names.isEmpty && details.isEmpty,
    interrupts: interrupts,
  );
}

/// The sentence for an `invalid-request` whose `reason` this client words
/// itself, or null for a plain one.
String? _invalidRequest(AppLocalizations l, WaxDeckApiException e) =>
    e.code != 'invalid-request'
    ? null
    : switch (e.params?['reason']) {
        'cue-rip' => l.errorCueRipDelete,
        'incompatible-schema' => l.errorIncompatibleBackup,
        'list-too-long' => l.errorListTooLong,
        'detach-folded' => l.errorDetachFolded,
        'detach-no-album' => l.errorDetachNoAlbum,
        'detach-no-id' => l.errorDetachNoId,
        'detach-not-track' => l.errorDetachNotTrack,
        'detach-own-tags' => l.errorDetachOwnTags,
        'detach-strip-owed' => l.errorDetachStripOwed,
        'detach-unmoved' => l.errorDetachUnmoved,
        'trim-book' => l.errorTrimBook,
        'trim-cue-track' => l.errorTrimCueTrack,
        'trim-empty' => l.errorTrimEmpty,
        'trim-episode' => l.errorTrimEpisode,
        'trim-outside' => l.errorTrimOutside,
        _ => null,
      };

/// The sentence for a `conflict` whose params say which refusal it is: a
/// file tool refused before it was queued, a cancel the server cannot
/// give, or a review entry someone already decided or another decision
/// still holds. Null for any other, which the table's `conflict`
/// sentence answers.
String? _conflict(AppLocalizations l, WaxDeckApiException e) {
  final p = e.params ?? const <String, String>{};
  return switch (p['reason']) {
    'single-file' => l.errorBookToolSingleFile,
    'multi-file' => l.errorBookToolMultiFile,
    'no-chapters' => l.errorBookToolNoChapters,
    'no-cuts' => l.errorBookToolNoCuts,
    'no-sample-rate' => l.errorBookToolNoSampleRate,
    'no-file' => l.errorBookToolNoFile,
    'no-sheet' => l.errorCueSplitNoSheet,
    'name-taken' => l.errorBookToolNameTaken(
      p['name'] ?? '',
      p['folder'] ?? '',
    ),
    'copy-elsewhere' => switch (p['library']) {
      final library? when library.isNotEmpty => l.errorBookToolCopyElsewhereIn(
        p['copy'] ?? '',
        library,
      ),
      _ => l.errorBookToolCopyElsewhere(p['copy'] ?? ''),
    },
    'task-committed' => l.errorToolTaskCommitted,
    'job-runs-to-end' => l.errorJobRunsToEnd,
    'job-not-held' => l.errorJobNotHeld,
    'decided' => l.errorReviewDecided,
    'busy' => l.errorReviewBusy,
    'later-decision' => l.errorReviewLaterDecision,
    'staged-files-gone' => l.errorReviewFilesGone,
    'songs-gone' => l.errorReviewSongsGone,
    'file-changed' => l.errorReviewFileChanged,
    'track-held' => l.errorReviewTrackHeld,
    'waits-together' => l.errorReviewWaitsTogether,
    'request-decided' => l.errorRequestDecided,
    'username-taken' => l.errorUsernameTaken,
    'username-asked-for' => l.errorUsernameAskedFor,
    'invite-revoked' => l.errorInviteRevoked,
    'invite-used' => l.errorInviteUsedUp,
    'trim-no-file' => l.errorTrimNoFile,
    'trim-unmeasured' => l.errorTrimUnmeasured,
    'task-running' => l.errorToolTaskRunning,
    'task-parked' => l.errorToolTaskParked,
    'library-unreachable' => l.errorLibraryUnreachable(p['library'] ?? ''),
    'no-library' => l.errorNoLibrary(p['library'] ?? ''),
    'parts-in-trash' => l.errorBookToolPartsInTrash(
      int.tryParse(p['count'] ?? '') ??
          (p['files'] ?? '').split(', ').where((f) => f.isNotEmpty).length,
      p['files'] ?? '',
      int.tryParse(p['more'] ?? '') ?? 0,
    ),
    'outputs-hidden' => l.errorToolOutputsHidden(
      p['folder'] ?? '',
      p['cause'] ?? '',
    ),
    _ => null,
  };
}

/// The sentence for a file restore that broke off on [code], or null for a
/// cause [explainError] words. What it had put back stays, so none of these
/// says that nothing was changed, as a refusal before the start does.
String? explainRestoreStopped(
  AppLocalizations l,
  String code,
  Map<String, String>? params,
) {
  final library = params?['library'];
  if (library == null) return null;
  final need = int.tryParse(params?['needBytes'] ?? '');
  final free = int.tryParse(params?['freeBytes'] ?? '');
  return switch ((code, params?['reason'])) {
    ('conflict', 'library-unreachable') => l.errorRestoreLibraryUnreachable(
      library,
    ),
    ('storage-unwritable', null) => l.errorRestoreUnwritable(library),
    // A quota refuses without saying how much.
    ('storage-full', _) =>
      need == null || free == null
          ? l.errorRestoreFull(library)
          : l.errorRestoreFullNeeds(
              library,
              l.formatBytes(need),
              l.formatBytes(free),
            ),
    _ => null,
  };
}

/// An archive too big to upload has somewhere else to go; any other limit
/// keeps the general sentence.
String _quota(AppLocalizations l, WaxDeckApiException e) {
  final most = int.tryParse(e.params?['maxBytes'] ?? '');
  return e.params?['reason'] == 'backup-upload' && most != null
      ? l.errorBackupUploadTooBig(l.formatBytes(most))
      : l.errorQuotaExceeded;
}

/// Both figures where the refusal carries them: how much was needed and
/// how much is free.
String _storageFull(AppLocalizations l, WaxDeckApiException e) {
  final need = int.tryParse(e.params?['needBytes'] ?? '');
  final free = int.tryParse(e.params?['freeBytes'] ?? '');
  return need == null || free == null
      ? l.errorStorageFull
      : l.errorStorageFullNeeds(l.formatBytes(need), l.formatBytes(free));
}

/// Why the server does not let somebody join by an invite or a request.
String _joinRefused(AppLocalizations l, WaxDeckApiException e) =>
    switch (e.params?['reason']) {
      'requests-off' => l.errorJoinRequestsOff,
      'requests-full' => l.errorJoinRequestsFull,
      'invite-unknown' => l.errorJoinInviteUnknown,
      'invite-revoked' => l.errorJoinInviteRevoked,
      'invite-expired' => l.errorJoinInviteExpired,
      'invite-used' => l.errorJoinInviteUsed,
      _ => l.errorJoinRefused,
    };

/// The sentence for how the feed side failed, by the `reason` a
/// `feed-unreachable` or an import entry carries, or null to keep the
/// server's words.
///
/// A form that shows the address somebody typed keeps the server's
/// sentence for the four a subscribe or a download refuses as
/// `invalid-request` instead; see [explainRefusal].
String? explainFeedReason(AppLocalizations l, String? reason) =>
    switch (reason) {
      'not-a-feed' => l.errorFeedNotAFeed,
      'too-large' => l.errorFeedTooLarge,
      'blocked-address' => l.errorFeedBlockedAddress,
      'invalid-address' => l.errorInvalidAddress,
      'host-refused' => l.errorFeedRefused,
      'host-missing' => l.errorFeedNotFound,
      'host-error' => l.errorFeedHostError,
      'unreachable' => l.errorFeedHostUnreachable,
      _ => null,
    };

/// The `reason`s a subscribe or a link check refuses an address with as
/// an `invalid-request`.
const _addressReasons = {
  'not-a-feed',
  'too-large',
  'blocked-address',
  'invalid-address',
};

/// The server's own refusals of an address it was asked to download from:
/// not a feed's, which a download link never meets.
const _downloadAddressReasons = {'blocked-address', 'invalid-address'};

/// Whether an `invalid-request` is about the address that was typed for a
/// download. The server uses the same code for a library, a media type or
/// a format it refuses, which say nothing about the address.
bool refusesAddress(WaxDeckApiException e) =>
    e.code == 'invalid-request' &&
    _downloadAddressReasons.contains(e.params?['reason']);

/// The sentence for an address a subscribe refused, for a surface that
/// words refusals from the table: nothing was typed there for the
/// server's own sentence to name.
String? _refusedAddress(AppLocalizations l, WaxDeckApiException e) =>
    switch (e.params?['reason']) {
      final reason? when _addressReasons.contains(reason) => explainFeedReason(
        l,
        reason,
      ),
      _ => null,
    };

/// The sentence for a `source-refused` by the `reason` it carries; the
/// general one for a reason this build does not know, or none.
///
/// [explainRefusal] reads it from here too: a private playlist is the
/// source's answer, not a typo in the field the link was typed into.
String _sourceRefused(AppLocalizations l, WaxDeckApiException e) =>
    switch (e.params?['reason']) {
      'playlist-private' => l.errorSourcePlaylistPrivate,
      'playlist-not-found' => l.errorSourcePlaylistNotFound,
      'playlist-unavailable' => l.errorSourcePlaylistUnavailable,
      'playlist-empty' => l.errorSourcePlaylistEmpty,
      'video-private' => l.errorSourceVideoPrivate,
      'video-unavailable' => l.errorSourceVideoUnavailable,
      'age-restricted' => l.errorSourceAgeRestricted,
      'region-blocked' => l.errorSourceRegionBlocked,
      'members-only' => l.errorSourceMembersOnly,
      'live' => l.errorSourceLive,
      'not-started' => l.errorSourceNotStarted,
      'no-audio' => l.errorSourceNoAudio,
      'unsupported-url' => l.errorSourceUnsupportedUrl,
      'rate-limited' => l.errorSourceRateLimited,
      'bot-check' => l.errorSourceBotCheck,
      'source-broken' => l.errorSourceBroken,
      'timed-out' => l.errorSourceTimedOut,
      'unreachable' => l.errorSourceUnreachable,
      _ => l.errorSourceRefused,
    };

/// `feature-unavailable` is an umbrella, and its `params` are what say
/// which refusal it is.
///
/// Params are best-effort by contract - a refusal that has them fills
/// them, one that does not is an ordinary error of that code - so an
/// unrecognised feature, or none at all, falls back to the general
/// sentence rather than guessing.
String _featureUnavailable(AppLocalizations l, WaxDeckApiException e) =>
    switch (e.params?['feature']) {
      'windowed-track' => l.errorWindowedTrack,
      'cast-format' => l.errorCastFormat,
      'podcasts' => l.errorPodcastsOff,
      'matching' => l.errorMatchingOff,
      'streaming-engine' => l.errorStreamingEngine,
      _ => l.errorFeatureUnavailable,
    };
