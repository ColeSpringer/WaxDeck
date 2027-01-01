import 'dart:io';

import 'package:flutter/widgets.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/health/health_labels.dart';
import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/settings/notify_labels.dart';
import 'package:waxdeck_api/waxdeck_api.dart';

import 'repo_files.dart';

/// The error table, and the two token tables shaped like it.
///
/// The completeness check reads the contract rather than a second copy of
/// it. A duplicated list of codes would be a third place the vocabulary
/// lives (spec prose, explainer, list) and would go stale silently,
/// because an unknown code falling back to the server's message is by
/// design and so reports nothing. Reading the committed bundle means a
/// code added on the server side fails here, asking for a translation.
void main() {
  late AppLocalizations en;
  late AppLocalizations es;

  setUpAll(() async {
    en = await AppLocalizations.delegate.load(const Locale('en'));
    es = await AppLocalizations.delegate.load(const Locale('es'));
  });

  group('explainError', () {
    test('every code the contract defines has a sentence', () {
      final codes = _specCodes();
      // A guard on the guard: a parse that quietly found nothing would
      // pass every assertion under it.
      expect(codes, contains('not-found'));
      expect(codes.length, greaterThan(15));

      final missing = <String>[];
      for (final code in codes) {
        for (final l10n in <AppLocalizations>[en, es]) {
          final answer = explainError(l10n, _fake(code));
          if (answer == _serverMessage) {
            missing.add('$code (${l10n.localeName})');
          }
        }
      }
      expect(
        missing,
        isEmpty,
        reason:
            'these codes fall through to the server\'s English sentence; add '
            'an arm to explain_error.dart and a key to both ARBs:\n'
            '${missing.join('\n')}',
      );
    });

    test('the codes this client mints for itself have one too', () {
      // Deliberately absent from the contract's list: nothing on the
      // server can produce them, so the check above cannot see them.
      // `waxdeck_api` owns the transport four; the `local-` ones name a
      // failure of this device, and they are why nothing here borrows a
      // spec code for a failure the server never reported.
      for (final code in const <String>[
        'transport',
        'transport-timeout',
        'transport-empty',
        'transport-decode',
        'local-channel-offline',
        'local-command-timeout',
        'local-unregistered',
      ]) {
        expect(explainError(en, _fake(code)), isNot(_serverMessage));
        expect(explainError(es, _fake(code)), isNot(_serverMessage));
      }
    });

    test('the app mints no spec code for a failure of its own', () {
      // The trap this namespace exists to close: a locally-minted spec
      // code would be worded as if the server had said it, so a listener
      // whose own socket dropped would be told an outside service is
      // down. Scanned rather than reasoned about, because the next mint
      // is written by somebody who has not read this.
      final codes = _specCodes();
      final offenders = <String>[];
      for (final file in _appSources()) {
        final source = file.readAsStringSync();
        for (final match in RegExp(
          r"code:\s*'([a-z][a-z-]*)'",
        ).allMatches(source)) {
          final code = match.group(1)!;
          if (!codes.contains(code)) continue;
          if (_wireCodeFiles.any(file.path.replaceAll('\\', '/').endsWith)) {
            continue;
          }
          offenders.add('${file.path}: $code');
        }
      }
      expect(
        offenders,
        isEmpty,
        reason:
            'these mint a code the contract defines for a failure this '
            'device had; give it a `local-` name and a sentence, or add '
            'the file to _wireCodeFiles if the code is going out over the '
            'connect socket:\n${offenders.join('\n')}',
      );
    });

    test('a refusal for want of room gives both figures', () {
      const full = WaxDeckApiException(
        code: 'storage-full',
        message: _serverMessage,
        params: <String, String>{
          'needBytes': '8589934592',
          'freeBytes': '1073741824',
        },
      );
      expect(
        explainError(en, full),
        'The server has no room for this: it needs 8.0 GB and 1.0 GB is '
        'free.',
      );
      expect(explainError(es, full), contains('8,0 GB'));
      const bare = WaxDeckApiException(
        code: 'storage-full',
        message: _serverMessage,
      );
      expect(explainError(en, bare), en.errorStorageFull);
    });

    test('a backup folder that refuses the server is not a library folder', () {
      const folder = WaxDeckApiException(
        code: 'storage-unwritable',
        message: _serverMessage,
        params: <String, String>{'reason': 'backup-folder'},
      );
      expect(explainError(en, folder), en.errorBackupFolderUnwritable);
      expect(explainError(es, folder), es.errorBackupFolderUnwritable);
      const library = WaxDeckApiException(
        code: 'storage-unwritable',
        message: _serverMessage,
      );
      expect(explainError(en, library), en.errorStorageUnwritable);
    });

    test('an upload over the limit says where the archive goes instead', () {
      const big = WaxDeckApiException(
        code: 'quota-exceeded',
        message: _serverMessage,
        params: <String, String>{
          'reason': 'backup-upload',
          'maxBytes': '17179869184',
        },
      );
      expect(
        explainError(en, big),
        'That archive is over 16.0 GB, the most that can be uploaded. Copy '
        'it into the backup folder on the server, where the backups screen '
        'lists it.',
      );
      expect(explainError(es, big), contains('16,0 GB'));
      const other = WaxDeckApiException(
        code: 'quota-exceeded',
        message: _serverMessage,
      );
      expect(explainError(en, other), en.errorQuotaExceeded);
    });

    test('a backup folder that refuses names its drive first', () {
      const folder = WaxDeckApiException(
        code: 'storage-unwritable',
        message: _serverMessage,
        params: <String, String>{'reason': 'backup-folder'},
      );
      expect(
        explainError(en, folder),
        'The server cannot write to its backup folder, so nothing was '
        "changed. Check that its drive is connected and mounted, then the "
        "folder's owner and permissions.",
      );
    });

    test('a library out of reach is named', () {
      const gone = WaxDeckApiException(
        code: 'conflict',
        message: _serverMessage,
        params: <String, String>{
          'reason': 'library-unreachable',
          'library': 'Music',
        },
      );
      expect(explainError(en, gone), en.errorLibraryUnreachable('Music'));
      expect(explainError(es, gone), contains('Music'));
      const none = WaxDeckApiException(
        code: 'conflict',
        message: _serverMessage,
        params: <String, String>{'reason': 'no-library', 'library': 'Music'},
      );
      expect(explainError(en, none), en.errorNoLibrary('Music'));
      expect(explainError(es, none), contains('Music'));
    });

    test('an unknown code keeps the server sentence', () {
      // The contract says unknown codes stay opaque, and English prose
      // beats a shrug.
      expect(explainError(en, _fake('holo-cube')), _serverMessage);
    });

    test('anything that is not an API failure gets the generic line', () {
      expect(explainError(en, StateError('boom')), en.errorUnexpected);
      expect(explainError(es, 'a bare string'), es.errorUnexpected);
    });

    test('feature-unavailable is refined by its params, not its prose', () {
      const umbrella = WaxDeckApiException(
        code: 'feature-unavailable',
        message: _serverMessage,
      );
      expect(explainError(en, umbrella), en.errorFeatureUnavailable);

      const window = WaxDeckApiException(
        code: 'feature-unavailable',
        message: _serverMessage,
        params: <String, String>{'feature': 'windowed-track', 'pid': 'tr-1'},
      );
      expect(explainError(en, window), en.errorWindowedTrack);
      expect(explainError(es, window), es.errorWindowedTrack);

      const format = WaxDeckApiException(
        code: 'feature-unavailable',
        message: _serverMessage,
        params: <String, String>{'feature': 'cast-format', 'pid': 'tr-1'},
      );
      expect(explainError(en, format), en.errorCastFormat);
      expect(explainError(es, format), es.errorCastFormat);

      // Podcasts turned off is the server's, not the request's, so a
      // refusal of what was typed says it in this client's words too.
      const podcasts = WaxDeckApiException(
        code: 'feature-unavailable',
        message: _serverMessage,
        params: <String, String>{'feature': 'podcasts'},
      );
      expect(explainError(en, podcasts), en.errorPodcastsOff);
      expect(explainError(es, podcasts), es.errorPodcastsOff);
      expect(explainRefusal(en, podcasts), en.errorPodcastsOff);

      // So is one that looks nothing up.
      const matching = WaxDeckApiException(
        code: 'feature-unavailable',
        message: _serverMessage,
        params: <String, String>{'feature': 'matching'},
      );
      expect(explainError(en, matching), en.errorMatchingOff);
      expect(explainError(es, matching), es.errorMatchingOff);
      expect(explainRefusal(en, matching), en.errorMatchingOff);

      // The engine being away is the server's state too, and passes.
      const engine = WaxDeckApiException(
        code: 'feature-unavailable',
        message: _serverMessage,
        statusCode: 503,
        params: <String, String>{'feature': 'streaming-engine'},
      );
      expect(explainError(en, engine), en.errorStreamingEngine);
      expect(explainError(es, engine), es.errorStreamingEngine);
      expect(explainRefusal(en, engine), en.errorStreamingEngine);

      // A feature named by a newer server is still a feature-unavailable.
      const later = WaxDeckApiException(
        code: 'feature-unavailable',
        message: _serverMessage,
        params: <String, String>{'feature': 'holo-projection'},
      );
      expect(explainError(en, later), en.errorFeatureUnavailable);
    });

    test('invalid-request is refined by its reason, refusal or not', () {
      const cueRip = WaxDeckApiException(
        code: 'invalid-request',
        message: _serverMessage,
        params: <String, String>{'reason': 'cue-rip'},
      );
      expect(explainError(en, cueRip), en.errorCueRipDelete);
      expect(explainError(es, cueRip), es.errorCueRipDelete);
      expect(explainRefusal(en, cueRip), en.errorCueRipDelete);

      const schema = WaxDeckApiException(
        code: 'invalid-request',
        message: _serverMessage,
        params: <String, String>{'reason': 'incompatible-schema'},
      );
      expect(explainError(en, schema), en.errorIncompatibleBackup);
      expect(explainError(es, schema), es.errorIncompatibleBackup);

      const tooLong = WaxDeckApiException(
        code: 'invalid-request',
        message: _serverMessage,
        params: <String, String>{'reason': 'list-too-long'},
      );
      expect(explainError(en, tooLong), en.errorListTooLong);
      expect(explainError(es, tooLong), es.errorListTooLong);
      expect(explainRefusal(en, tooLong), en.errorListTooLong);

      // The operation's own list of the reasons a detach is refused for.
      final detach = <String, String Function(AppLocalizations)>{
        'detach-not-track': (l) => l.errorDetachNotTrack,
        'detach-no-album': (l) => l.errorDetachNoAlbum,
        'detach-no-id': (l) => l.errorDetachNoId,
        'detach-own-tags': (l) => l.errorDetachOwnTags,
        'detach-folded': (l) => l.errorDetachFolded,
        'detach-strip-owed': (l) => l.errorDetachStripOwed,
        'detach-unmoved': (l) => l.errorDetachUnmoved,
      };
      expect(detach.keys.toSet(), _specDetachReasons());
      for (final MapEntry(key: reason, value: sentence) in detach.entries) {
        final e = WaxDeckApiException(
          code: 'invalid-request',
          message: _serverMessage,
          params: <String, String>{'reason': reason},
        );
        for (final l10n in <AppLocalizations>[en, es]) {
          expect(explainError(l10n, e), sentence(l10n), reason: reason);
          expect(explainRefusal(l10n, e), sentence(l10n), reason: reason);
        }
      }
      expect(detach.values.map((s) => s(en)).toSet(), hasLength(7));

      const later = WaxDeckApiException(
        code: 'invalid-request',
        message: _serverMessage,
        params: <String, String>{'reason': 'holo-projection'},
      );
      expect(explainError(en, later), en.errorInvalidRequest);
      expect(explainRefusal(en, later), _serverMessage);
    });

    test('source-refused is worded by its reason, refusal or not', () {
      WaxDeckApiException refused(String? reason) => WaxDeckApiException(
        code: 'source-refused',
        statusCode: 422,
        message: _serverMessage,
        params: reason == null ? null : <String, String>{'reason': reason},
      );
      final words = <String, (String, String)>{
        'playlist-private': (
          en.errorSourcePlaylistPrivate,
          es.errorSourcePlaylistPrivate,
        ),
        'playlist-not-found': (
          en.errorSourcePlaylistNotFound,
          es.errorSourcePlaylistNotFound,
        ),
        'playlist-unavailable': (
          en.errorSourcePlaylistUnavailable,
          es.errorSourcePlaylistUnavailable,
        ),
        'playlist-empty': (
          en.errorSourcePlaylistEmpty,
          es.errorSourcePlaylistEmpty,
        ),
        'video-private': (
          en.errorSourceVideoPrivate,
          es.errorSourceVideoPrivate,
        ),
        'video-unavailable': (
          en.errorSourceVideoUnavailable,
          es.errorSourceVideoUnavailable,
        ),
        'age-restricted': (
          en.errorSourceAgeRestricted,
          es.errorSourceAgeRestricted,
        ),
        'region-blocked': (
          en.errorSourceRegionBlocked,
          es.errorSourceRegionBlocked,
        ),
        'members-only': (en.errorSourceMembersOnly, es.errorSourceMembersOnly),
        'live': (en.errorSourceLive, es.errorSourceLive),
        'not-started': (en.errorSourceNotStarted, es.errorSourceNotStarted),
        'no-audio': (en.errorSourceNoAudio, es.errorSourceNoAudio),
        'unsupported-url': (
          en.errorSourceUnsupportedUrl,
          es.errorSourceUnsupportedUrl,
        ),
        'rate-limited': (en.errorSourceRateLimited, es.errorSourceRateLimited),
        'bot-check': (en.errorSourceBotCheck, es.errorSourceBotCheck),
        'source-broken': (en.errorSourceBroken, es.errorSourceBroken),
        'timed-out': (en.errorSourceTimedOut, es.errorSourceTimedOut),
        'unreachable': (en.errorSourceUnreachable, es.errorSourceUnreachable),
      };
      // The closed set the contract lists: a reason added there asks for
      // a sentence here.
      expect(words.keys.toSet(), _specSourceRefusedReasons());
      for (final MapEntry(key: reason, value: (inEn, inEs)) in words.entries) {
        expect(explainError(en, refused(reason)), inEn, reason: reason);
        expect(explainError(es, refused(reason)), inEs, reason: reason);
        // A private playlist is not a field typo: the table's words, not
        // the server's.
        expect(explainRefusal(en, refused(reason)), inEn, reason: reason);
        expect(explainRefusal(es, refused(reason)), inEs, reason: reason);
      }
      expect(
        words.values.map((w) => w.$1).toSet(),
        hasLength(words.length),
        reason: 'each reason has a sentence of its own',
      );

      for (final unknown in <String?>['holo-projection', null]) {
        expect(explainError(en, refused(unknown)), en.errorSourceRefused);
        expect(explainError(es, refused(unknown)), es.errorSourceRefused);
        expect(explainRefusal(en, refused(unknown)), en.errorSourceRefused);
      }
    });

    test('conflict is refined by a file tool refusal\'s reason', () {
      WaxDeckApiException refusal(Map<String, String> params) =>
          WaxDeckApiException(
            code: 'conflict',
            message: _serverMessage,
            params: params,
          );
      for (final (reason, sentence) in [
        ('single-file', en.errorBookToolSingleFile),
        ('multi-file', en.errorBookToolMultiFile),
        ('no-chapters', en.errorBookToolNoChapters),
        ('no-cuts', en.errorBookToolNoCuts),
        ('no-sample-rate', en.errorBookToolNoSampleRate),
        ('no-file', en.errorBookToolNoFile),
        ('no-sheet', en.errorCueSplitNoSheet),
        ('task-running', en.errorToolTaskRunning),
        ('task-parked', en.errorToolTaskParked),
        ('job-runs-to-end', en.errorJobRunsToEnd),
        ('job-not-held', en.errorJobNotHeld),
        ('decided', en.errorReviewDecided),
        ('busy', en.errorReviewBusy),
        ('later-decision', en.errorReviewLaterDecision),
        ('songs-gone', en.errorReviewSongsGone),
        ('waits-together', en.errorReviewWaitsTogether),
        ('file-changed', en.errorReviewFileChanged),
        ('invite-revoked', en.errorInviteRevoked),
        ('invite-used', en.errorInviteUsedUp),
      ]) {
        expect(explainError(en, refusal({'reason': reason})), sentence);
      }
      // A review entry another decision holds: the server's sentence names
      // nothing, so the table words it, in a refusal of a press too.
      expect(
        explainRefusal(es, refusal({'reason': 'busy'})),
        'Esta entrada se está decidiendo. Inténtalo de nuevo en un momento.',
      );
      // So does an invite that is over, under the change somebody typed.
      expect(
        explainRefusal(es, refusal({'reason': 'invite-revoked'})),
        es.errorInviteRevoked,
      );
      expect(
        explainRefusal(es, refusal({'reason': 'invite-used'})),
        es.errorInviteUsedUp,
      );
      // A parked task holds the book until it is dismissed, which is the
      // word its row's button carries.
      expect(
        explainError(es, refusal({'reason': 'task-parked'})),
        allOf(es.errorToolTaskParked, contains('Descártala en Tareas')),
      );
      expect(
        explainError(
          en,
          refusal({'reason': 'name-taken', 'name': 'B.m4b', 'folder': 'A/B'}),
        ),
        en.errorBookToolNameTaken('B.m4b', 'A/B'),
      );
      expect(
        explainError(
          es,
          refusal({
            'reason': 'copy-elsewhere',
            'copy': 'A/B/1.m4b',
            'library': 'Spare',
          }),
        ),
        es.errorBookToolCopyElsewhereIn('A/B/1.m4b', 'Spare'),
      );
      expect(
        explainError(
          en,
          refusal({
            'reason': 'copy-elsewhere',
            'copy': 'A/B/1.m4b',
            'library': '',
          }),
        ),
        en.errorBookToolCopyElsewhere('A/B/1.m4b'),
      );
      // Files a merge or split that did not finish left in the trash: a
      // few named, the rest counted, the number agreeing, and how to
      // finish what it started.
      WaxDeckApiException inTrash(String count, String files, String more) =>
          refusal({
            'reason': 'parts-in-trash',
            'count': count,
            'files': files,
            'more': more,
          });
      expect(
        explainError(en, inTrash('2', 'A/B/1.m4b, A/B/2.m4b', '0')),
        "2 of this book's files went to the trash with a merge or split "
        'that did not finish: A/B/1.m4b, A/B/2.m4b. Restore them from the '
        'trash, then merge or split the book again.',
      );
      expect(
        explainError(en, inTrash('1', 'A/B/1.m4b', '0')),
        "1 of this book's files went to the trash with a merge or split "
        'that did not finish: A/B/1.m4b. Restore it from the trash, then '
        'merge or split the book again.',
      );
      final five = [for (var i = 1; i <= 5; i++) 'A/B/$i.m4b'].join(', ');
      expect(
        explainError(en, inTrash('60', five, '55')),
        "60 of this book's files went to the trash with a merge or split "
        'that did not finish: $five, and 55 more. Restore them from the '
        'trash, then merge or split the book again.',
      );
      expect(
        explainError(es, inTrash('1', 'A/B/1.m4b', '0')),
        '1 de los archivos de este libro fue a la papelera con una fusión o '
        'división que no terminó: A/B/1.m4b. Restáuralo desde la papelera y '
        'vuelve a fusionar o dividir el libro.',
      );
      expect(
        explainError(es, inTrash('60', five, '55')),
        '60 de los archivos de este libro fueron a la papelera con una '
        'fusión o división que no terminó: $five y 55 más. Restáuralos '
        'desde la papelera y vuelve a fusionar o dividir el libro.',
      );
      // A clear that could not give a task's hidden files their names.
      expect(
        explainError(
          en,
          refusal({
            'reason': 'outputs-hidden',
            'folder': 'Ada/Book',
            'cause': 'permission denied',
          }),
        ),
        "This task's new files in Ada/Book could not be named or removed "
        '(permission denied), so the task stays. Fix the folder, then clear '
        'it again.',
      );
      expect(
        explainError(
          es,
          refusal({
            'reason': 'outputs-hidden',
            'folder': 'Ada/Book',
            'cause': 'permission denied',
          }),
        ),
        'Los archivos nuevos de esta tarea en Ada/Book no se pudieron '
        'nombrar ni quitar (permission denied), así que la tarea se queda. '
        'Arregla la carpeta y vuelve a borrarla.',
      );
      // A conflict with no reason, or one this client does not know, is
      // the plain one.
      expect(explainError(en, refusal({})), en.errorConflict);
      expect(
        explainError(en, refusal({'reason': 'holo-projection'})),
        en.errorConflict,
      );
    });

    test('a station directory that will not answer names the way out', () {
      // One code serves both directories, and only the station surface
      // knows it asked that one, so it takes its own sentence.
      final down = _fake('directory-unavailable');
      expect(
        explainStationDirectory(en, down),
        en.errorStationDirectoryUnavailable,
      );
      expect(
        explainStationDirectory(es, down),
        es.errorStationDirectoryUnavailable,
      );
      expect(explainError(en, down), en.errorDirectoryUnavailable);
      // Anything else reads from the table.
      expect(explainStationDirectory(en, _fake('timeout')), en.errorTimeout);
      expect(
        explainStationDirectory(es, StateError('boom')),
        es.errorUnexpected,
      );
    });

    test('unsupported-format is refined by its reason', () {
      const unreadable = WaxDeckApiException(
        code: 'unsupported-format',
        message: _serverMessage,
        params: <String, String>{'reason': 'unreadable'},
      );
      expect(
        explainError(en, unreadable),
        'That file could not be read as audio. It may be damaged, or not '
        'audio at all.',
      );
      expect(explainError(es, unreadable), es.errorUnreadableFile);
      expect(explainRefusal(en, unreadable), en.errorUnreadableFile);

      const plain = WaxDeckApiException(
        code: 'unsupported-format',
        message: _serverMessage,
      );
      expect(explainError(en, plain), en.errorUnsupportedFormat);
    });
  });

  group('feed failures', () {
    WaxDeckApiException failed(String code, String? reason) =>
        WaxDeckApiException(
          code: code,
          message: _serverMessage,
          statusCode: code == 'invalid-request' ? 400 : 502,
          params: reason == null ? null : {'reason': reason},
        );

    test('a host failure is worded by its reason', () {
      final byReason = <String, String Function(AppLocalizations)>{
        'blocked-address': (l) => l.errorFeedBlockedAddress,
        'host-refused': (l) => l.errorFeedRefused,
        'host-missing': (l) => l.errorFeedNotFound,
        'host-error': (l) => l.errorFeedHostError,
        'unreachable': (l) => l.errorFeedHostUnreachable,
      };
      for (final MapEntry(key: reason, value: sentence) in byReason.entries) {
        final e = failed('feed-unreachable', reason);
        for (final l10n in <AppLocalizations>[en, es]) {
          expect(explainError(l10n, e), sentence(l10n), reason: reason);
          // Nothing the caller typed was refused, so the table words it
          // on a form too.
          expect(explainRefusal(l10n, e), sentence(l10n), reason: reason);
        }
      }
      final sentences = {
        for (final s in byReason.values) s(en),
        en.errorFeedUnreachable,
      };
      expect(sentences, hasLength(6), reason: 'each reason reads apart');
    });

    test('a reason this build does not know, or none, reads as the code', () {
      for (final reason in <String?>['holo-outage', null]) {
        expect(
          explainError(en, failed('feed-unreachable', reason)),
          en.errorFeedUnreachable,
          reason: '$reason',
        );
      }
    });

    test('an address refused as invalid is worded by its reason where '
        'the table words refusals', () {
      final byReason = <String, String Function(AppLocalizations)>{
        'not-a-feed': (l) => l.errorFeedNotAFeed,
        'too-large': (l) => l.errorFeedTooLarge,
        'blocked-address': (l) => l.errorFeedBlockedAddress,
        'invalid-address': (l) => l.errorInvalidAddress,
      };
      for (final MapEntry(key: reason, value: sentence) in byReason.entries) {
        for (final l10n in <AppLocalizations>[en, es]) {
          expect(
            explainError(l10n, failed('invalid-request', reason)),
            sentence(l10n),
            reason: reason,
          );
          // The same reasons under feed-unreachable, an address a feed
          // supplied, read the same.
          expect(
            explainError(l10n, failed('feed-unreachable', reason)),
            sentence(l10n),
            reason: reason,
          );
        }
      }
      expect({
        for (final s in byReason.values) s(en),
        en.errorInvalidRequest,
      }, hasLength(5));
    });

    test('an address refused as invalid keeps the server sentence on a '
        'form', () {
      // It names what was wrong with the address just typed, which the
      // table cannot.
      for (final reason in <String>[
        'not-a-feed',
        'too-large',
        'blocked-address',
        'invalid-address',
      ]) {
        expect(
          explainRefusal(en, failed('invalid-request', reason)),
          _serverMessage,
        );
      }
    });
  });

  group('explainRefusal', () {
    test('a refused value keeps the sentence naming it', () {
      // The endpoints that validate say which value refused, and that is
      // the whole use of a form's error line. Translating the code would
      // leave a 200-genre tree with nothing to search for.
      const refused = WaxDeckApiException(
        code: 'invalid-request',
        message: 'cron field 4 is not a weekday',
        statusCode: 400,
      );
      expect(explainRefusal(en, refused), 'cron field 4 is not a weekday');
      expect(explainRefusal(es, refused), 'cron field 4 is not a weekday');
    });

    test('a claimed path keeps the conflict that names it', () {
      const taken = WaxDeckApiException(
        code: 'conflict',
        message: 'library "Vinyl" already covers /srv/media',
        statusCode: 409,
      );
      expect(explainRefusal(en, taken), contains('/srv/media'));
    });

    test('anything else reads from the table', () {
      // Not a refusal of an input: there is nothing for the server to
      // name, and its own wording is English.
      const failed = WaxDeckApiException(
        code: 'catalog-maintenance',
        message: 'the catalog is being rebuilt',
        statusCode: 503,
      );
      expect(explainRefusal(en, failed), en.errorCatalogMaintenance);
      expect(explainRefusal(es, failed), es.errorCatalogMaintenance);
      expect(explainRefusal(en, StateError('x')), en.errorUnexpected);
    });

    test('a refusal with nothing to say falls back to the table', () {
      const bare = WaxDeckApiException(
        code: 'invalid-request',
        message: '   ',
        statusCode: 400,
      );
      expect(explainRefusal(en, bare), en.errorInvalidRequest);
    });
  });

  group('health rule labels', () {
    HealthRuleCount rule(String token, {String? label}) =>
        HealthRuleCount(rule: token, failing: 1, fixable: false, label: label);

    test('every rule the contract names has a word of its own', () {
      // Read out of the bundle, like the error codes and for the same
      // reason: the fallback to the server's English label is by design,
      // so a rule with no arm reports nothing on its own.
      final rules = _specHealthRules();
      expect(rules, contains('missing-art'));
      expect(rules.length, greaterThan(8));

      final missing = <String>[];
      for (final token in rules) {
        for (final l10n in <AppLocalizations>[en, es]) {
          if (healthRuleName(l10n, token) == null) {
            missing.add('$token (${l10n.localeName})');
          }
        }
      }
      expect(
        missing,
        isEmpty,
        reason:
            'these rules fall through to the label the server sends, which '
            'is always English; add an arm to health_labels.dart and a key '
            'to both ARBs:\n${missing.join('\n')}',
      );
    });

    test('a known rule takes the client word over the server label', () {
      expect(
        healthRuleLabel(en, rule('missing-art', label: 'Missing cover art')),
        'Missing cover art',
      );
      expect(
        healthRuleLabel(es, rule('missing-art', label: 'Missing cover art')),
        'Sin portada',
      );
    });

    test('an unknown rule falls back to the label, then to the token', () {
      expect(
        healthRuleLabel(es, rule('holo-check', label: 'Holograms out of true')),
        'Holograms out of true',
      );
      expect(healthRuleLabel(es, rule('holo-check')), 'holo-check');
    });
  });

  group('notification event labels', () {
    NotifyEvent event(String name) =>
        NotifyEvent(name: name, scope: 'user', description: 'From the server.');

    test('a known event gets a title of its own, not the wire token', () {
      expect(notifyEventTitle(en, event('review-ready')), 'Waiting for review');
      expect(
        notifyEventTitle(es, event('review-ready')),
        'Pendiente de revisión',
      );
      // The title says it; the checklist row draws no line under it.
      expect(notifyEventHelp(es, event('review-ready')), isNull);
      expect(
        notifyEventHelp(es, event('job-finished')),
        es.notifJobFinishedHelp,
      );
    });

    test('an unknown event falls back to what the server sent', () {
      expect(notifyEventTitle(es, event('holo-arrived')), 'holo-arrived');
      expect(notifyEventHelp(es, event('holo-arrived')), 'From the server.');
    });
  });
}

/// A message no translation can equal, so "the table answered" and "the
/// fallback answered" are always tellable apart.
const _serverMessage = 'server prose, verbatim, never translated';

WaxDeckApiException _fake(String code) =>
    WaxDeckApiException(code: code, message: _serverMessage);

/// The codes the committed bundle documents, read out of its prose.
///
/// The list lives between two fixed sentences, and every code in it is
/// backticked. Parenthesised descriptions are dropped first: they quote
/// codes too (`catalog-busy` explains itself against a plain `conflict`),
/// and they name a request field - `force` - that is not a code at all.
Set<String> _specCodes() {
  final spec = specProse();
  const opening = 'currently defined codes:';
  const closing = 'New codes may appear';
  final start = spec.indexOf(opening);
  expect(start, isNonNegative, reason: 'the spec no longer says "$opening"');
  final end = spec.indexOf(closing, start);
  expect(end, isNonNegative, reason: 'the spec no longer says "$closing"');

  final outside = StringBuffer();
  var depth = 0;
  for (final char in spec.substring(start, end).split('')) {
    if (char == '(') {
      depth++;
    } else if (char == ')') {
      depth--;
    } else if (depth == 0) {
      outside.write(char);
    }
  }
  return RegExp(r'`([a-z][a-z-]*)`')
      .allMatches(outside.toString())
      .map((m) => m.group(1)!)
      .toSet();
}

/// The reasons the committed bundle says a detach is refused for.
Set<String> _specDetachReasons() =>
    RegExp(r'`(detach-[a-z-]+)`')
        .allMatches(specProse())
        .map((m) => m.group(1)!)
        .toSet();

/// The reasons the committed bundle lists under `source-refused`, read out
/// of its prose like the codes are.
Set<String> _specSourceRefusedReasons() {
  final spec = specProse();
  const opening = 'Under `source-refused`, `reason` says why, one of';
  const closing = 'a client treats a reason it does not know';
  final start = spec.indexOf(opening);
  expect(start, isNonNegative, reason: 'the spec no longer says "$opening"');
  final end = spec.indexOf(closing, start);
  expect(end, isNonNegative, reason: 'the spec no longer says "$closing"');
  final outside = StringBuffer();
  var depth = 0;
  for (final char in spec.substring(start, end).split('')) {
    if (char == '(') {
      depth++;
    } else if (char == ')') {
      depth--;
    } else if (depth == 0) {
      outside.write(char);
    }
  }
  return RegExp(r'`([a-z][a-z-]*)`')
      .allMatches(outside.toString())
      .map((m) => m.group(1)!)
      .toSet()
    ..remove('reason')
    ..remove('source-refused');
}

/// The health rules the committed bundle documents, read out of its
/// prose the way the error codes are.
///
/// The health endpoint's description carries the current set, and it is
/// the only machine-readable place they are all written down: the server
/// holds them as Go constants and the schema types the field as a free
/// string, deliberately, so a newer server can add one.
Set<String> _specHealthRules() {
  final spec = specProse();
  const opening = 'the current set is';
  final start = spec.indexOf(opening);
  expect(start, isNonNegative, reason: 'the spec no longer says "$opening"');
  final last = spec.indexOf('`corrupt-audio`', start);
  final end = last < 0 ? -1 : spec.indexOf('.', last);
  expect(end, isNonNegative, reason: 'the rule list no longer ends as it did');
  return RegExp(r'`([a-z][a-z-]*)`')
      .allMatches(spec.substring(start, end))
      .map((m) => m.group(1)!)
      .toSet();
}

/// The files whose `code:` literals are answers going out over the
/// connect socket rather than sentences drawn on this device.
///
/// A client endpoint refusing a remote controller's command replies in
/// the contract's own vocabulary, which is the point: the code crosses
/// the wire and the other end reads it. `account_sections` is here for a
/// narrower reason - `unauthenticated` is exactly what happened, so it
/// is the honest code rather than a borrowed one.
const _wireCodeFiles = <String>[
  'lib/src/connect/connect_controller.dart',
  'lib/src/connect/queue_gateway.dart',
  'lib/src/settings/account_sections.dart',
];

/// Every Dart source in the app, for the scan above.
List<File> _appSources() =>
    Directory('lib')
        .listSync(recursive: true)
        .whereType<File>()
        .where((f) => f.path.endsWith('.dart'))
        .toList();
