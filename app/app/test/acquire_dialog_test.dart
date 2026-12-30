import 'dart:async';

import 'package:flutter/rendering.dart' show RenderCustomPaint;
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/auth/auth_controller.dart';
import 'package:waxdeck/src/l10n/l10n.dart';
import 'package:waxdeck/src/playlists/playlist_screen.dart';
import 'package:waxdeck/src/playlists/playlists_controller.dart';
import 'package:waxdeck/src/shell/semantics_ids.dart';
import 'package:waxdeck/src/shell/shell_messages.dart';
import 'package:waxdeck/src/uploads/add_to_library.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_ui/waxdeck_ui.dart';

import 'app_host.dart';
import 'bundled_type.dart';
import 'fakes.dart';
import 'scroll_lane.dart';

/// The add-from-URL dialog while the server checks the link: it stays
/// open and says so, a refusal is worded inline, and what was queued is
/// named. A link that names a music playlist also offers a playlist here.

const _user = WaxDeckUser(id: 'us-1', username: 'admin', roles: ['admin']);

const _video = 'https://tube.example/watch?v=one';
const _both = 'https://tube.example/watch?v=one&list=PL1';
const _list = 'https://tube.example/playlist?list=PL1';
const _otherList = 'https://tube.example/playlist?list=PL2';

AcquisitionProbe _names(String? title, {String shape = 'playlist'}) =>
    AcquisitionProbe(shape: shape, title: title);

WaxDeckApiException _refused(String? reason) => WaxDeckApiException(
  code: 'source-refused',
  statusCode: 422,
  message: 'the server says no, in English',
  params: reason == null ? null : <String, String>{'reason': reason},
);

FakeRepository _repo() =>
    FakeRepository()
      ..sessionState = const SessionState(authenticated: true, user: _user);

Finder _url() => find.bySemanticsIdentifier(SemanticsIds.acquireUrl);

Finder _switch(String id) => find.ancestor(
  of: find.bySemanticsIdentifier(id),
  matching: find.byType(WaxSwitch),
);

Finder _playlistSwitch() => _switch(SemanticsIds.acquirePlaylist);
Finder _copySwitch() => _switch(SemanticsIds.acquirePlaylistCopy);
Finder _syncSwitch() => _switch(SemanticsIds.acquirePlaylistSync);

Finder _name() => find.bySemanticsIdentifier(SemanticsIds.acquirePlaylistName);

String _named(WidgetTester tester) => tester
    .widget<WaxTextField>(
      find.ancestor(of: _name(), matching: find.byType(WaxTextField)),
    )
    .controller!
    .text;

/// Lets the link rest long enough to be asked about.
Future<void> _rest(WidgetTester tester) async {
  await tester.pump(const Duration(milliseconds: 600));
  await tester.pumpAndSettle();
}

Future<void> _tapShown(WidgetTester tester, Finder target) async {
  await tester.ensureVisible(target);
  await tester.pumpAndSettle();
  await tester.tap(target);
  await tester.pumpAndSettle();
}

Rect _surface(WidgetTester tester) => tester.getRect(
  find
      .descendant(of: find.byType(Dialog), matching: find.byType(Material))
      .first,
);

void _window(WidgetTester tester, Size size) {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
}

/// Two libraries for music, so that the dialog asks which.
final _libraries = <UploadTarget>[
  for (final name in ['Tapes', 'Records'])
    UploadTarget(
      pid: 'lb-$name',
      name: name,
      mediaTypes: const [MediaType.music],
      managed: true,
    ),
];

/// What the dialog's own bar draws, its thumb when there is more to see.
void Function(Canvas) _bar(WidgetTester tester) {
  final bar = tester.renderObject<RenderCustomPaint>(
    find
        .descendant(
          of: find.descendant(
            of: find.byType(Dialog),
            matching: find.byType(Scrollbar),
          ),
          matching: find.byWidgetPredicate(
            (w) => w is CustomPaint && w.foregroundPainter is ScrollbarPainter,
          ),
        )
        .first,
  );
  return (canvas) => bar.foregroundPainter!.paint(canvas, bar.size);
}

/// Everything the dialog can show for a link: its [_libraries], and what a
/// link that names a video and a playlist offers, all of it on.
Future<void> _showAll(WidgetTester tester) async {
  await _type(tester, _both);
  await _tapShown(tester, _playlistSwitch());
  await _tapShown(tester, _copySwitch());
  await _tapShown(tester, _syncSwitch());
}

Finder _submit() => find.ancestor(
  of: find.bySemanticsIdentifier(SemanticsIds.acquireSubmit),
  matching: find.byType(WaxButton),
);

Future<void> _open(
  WidgetTester tester,
  ProviderContainer container,
  Locale locale, {
  String? initialUrl,
  MediaType initial = MediaType.music,
  bool kindFixed = false,
}) async {
  // The heights a person sees come from the app's own faces and theme.
  await tester.runAsync(loadBundledType);
  // The bell keeps a report only for an account signed in.
  await container.read(authControllerProvider.future);
  await mountApp(
    tester,
    Theme(
      data: buildWaxTheme(),
      child: Consumer(
        builder: (context, ref, _) => Scaffold(
          body: Center(
            child: WaxButton(
              label: 'Open',
              onPressed: () => acquireFromUrl(
                context,
                ref,
                initial: initial,
                kindFixed: kindFixed,
                initialUrl: initialUrl,
              ),
            ),
          ),
        ),
      ),
    ),
    container: container,
    locale: locale,
  );
  await tester.tap(find.text('Open'));
  await tester.pumpAndSettle();
}

Future<void> _type(WidgetTester tester, String url) async {
  await tester.enterText(_url(), url);
  await tester.pumpAndSettle();
}

/// Picks [medium] in the dialog's selector.
Future<void> _flipTo(WidgetTester tester, String medium) async {
  await _tapShown(
    tester,
    find.bySemanticsIdentifier(SemanticsIds.uploadMediaType),
  );
  await tester.tap(find.text(medium).last);
  await tester.pumpAndSettle();
}

Future<void> _send(WidgetTester tester) async {
  await tester.tap(find.bySemanticsIdentifier(SemanticsIds.acquireSubmit));
  await tester.pumpAndSettle();
}

void main() {
  for (final locale in const [Locale('en'), Locale('es')]) {
    group('the acquire dialog in ${locale.languageCode}', () {
      late AppLocalizations l10n;

      setUpAll(() async {
        l10n = await AppLocalizations.delegate.load(locale);
      });

      String? message(ProviderContainer container) =>
          container.read(shellMessagesProvider)?.resolve(l10n);

      testWidgets('stays open and says it is checking while it waits', (
        tester,
      ) async {
        final gate = Completer<void>();
        final repo = _repo()..createAcquisitionGate = gate;
        final container = appContainer(repo: repo);
        await _open(tester, container, locale);
        await _type(tester, _video);
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.acquireSubmit),
        );
        await tester.pump();

        expect(_url(), findsOne);
        expect(find.text(l10n.uploadsAcquireChecking), findsOne);
        expect(tester.widget<WaxButton>(_submit()).busy, isTrue);

        // Pressed again, it sends nothing more.
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.acquireSubmit),
          warnIfMissed: false,
        );
        await tester.pump();
        gate.complete();
        await tester.pumpAndSettle();
        expect(repo.acquisitionCalls, hasLength(1));
        expect(_url(), findsNothing);
      });

      testWidgets('shows a refusal inline, keeping the dialog and the link', (
        tester,
      ) async {
        final repo = _repo()
          ..uploadError = _refused('playlist-private')
          ..acquireItemTitle = 'Night Drive'
          ..acquireSource = 'playlist';
        final container = appContainer(repo: repo);
        await _open(tester, container, locale);
        await _type(tester, _video);
        await _send(tester);

        expect(find.text(l10n.errorSourcePlaylistPrivate), findsOne);
        expect(find.text('the server says no, in English'), findsNothing);
        expect(message(container), isNull);
        expect(_url(), findsOne);
        expect(tester.widget<WaxButton>(_submit()).busy, isFalse);
        expect(tester.widget<WaxButton>(_submit()).onPressed, isNotNull);

        // Correcting the link clears it, and the next send goes through.
        await _type(tester, 'https://tube.example/playlist?list=PL2');
        expect(find.text(l10n.errorSourcePlaylistPrivate), findsNothing);
        repo.uploadError = null;
        await _send(tester);
        expect(_url(), findsNothing);
        expect(repo.acquisitionCalls.single.url, contains('PL2'));
        expect(
          message(container),
          l10n.uploadsAcquireQueuedTitled('playlist', 'Night Drive'),
        );
      });

      testWidgets('words an unknown reason, and none, as the general case', (
        tester,
      ) async {
        final repo = _repo()..uploadError = _refused('holo-projection');
        final container = appContainer(repo: repo);
        await _open(tester, container, locale);
        await _type(tester, _video);
        await _send(tester);
        expect(find.text(l10n.errorSourceRefused), findsOne);

        repo.uploadError = _refused(null);
        await _type(tester, '$_video&t=1');
        await _send(tester);
        expect(find.text(l10n.errorSourceRefused), findsOne);
      });

      testWidgets('keeps a refusal of what was typed in the server words', (
        tester,
      ) async {
        final repo = _repo()
          ..uploadError = const WaxDeckApiException(
            code: 'invalid-request',
            statusCode: 400,
            message: 'that host is on a private network',
          );
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _video);
        await _send(tester);
        expect(find.text('that host is on a private network'), findsOne);
        expect(_url(), findsOne);
      });

      /// What the URL field shows as its error, if anything.
      String? fieldError(WidgetTester tester) =>
          tester.widget<WaxTextField>(find.byType(WaxTextField)).errorText;

      testWidgets('says a failure that is not about the link under the form, '
          'not under the field', (tester) async {
        final repo = _repo();
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _video);
        for (final (code, sentence) in <(String, String)>[
          ('storage-full', l10n.errorStorageFull),
          ('internal', l10n.errorInternal),
          ('timeout', l10n.errorTimeout),
          ('read-only', l10n.errorReadOnly),
        ]) {
          repo.uploadError = WaxDeckApiException(
            code: code,
            statusCode: 500,
            message: 'the server says no, in English',
          );
          await _send(tester);
          expect(find.text(sentence), findsOne, reason: code);
          expect(fieldError(tester), isNull, reason: code);
          expect(
            tester.getTopLeft(find.text(sentence)).dy,
            greaterThan(
              tester.getBottomLeft(_switch(SemanticsIds.acquireAcceptBest)).dy,
            ),
            reason: code,
          );
          // Open, editable, and ready to try again.
          expect(_url(), findsOne);
          expect(tester.widget<WaxButton>(_submit()).busy, isFalse);
          expect(tester.widget<WaxButton>(_submit()).onPressed, isNotNull);
        }

        // The next send clears the line, and success closes the dialog.
        repo.uploadError = null;
        await _send(tester);
        expect(_url(), findsNothing);
      });

      testWidgets('keeps a refusal of the link under the field, whatever the '
          'code that carries it', (tester) async {
        final repo = _repo();
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _video);
        for (final error in [
          _refused('live'),
          const WaxDeckApiException(
            code: 'invalid-request',
            statusCode: 400,
            message: 'that host is on a private network',
            params: {'reason': 'blocked-address'},
          ),
          const WaxDeckApiException(
            code: 'invalid-request',
            statusCode: 400,
            message: 'the host does not resolve',
            params: {'reason': 'invalid-address'},
          ),
        ]) {
          repo.uploadError = error;
          await _send(tester);
          expect(fieldError(tester), isNotNull, reason: error.message);
        }
      });

      testWidgets('says an invalid request about anything else under the '
          'form, in the server words', (tester) async {
        final repo = _repo();
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _video);
        for (final params in <Map<String, String>?>[
          null,
          {'field': 'library'},
          {'field': 'url'},
          // A feed's refusals say nothing about a video link.
          {'reason': 'not-a-feed'},
          {'reason': 'too-large'},
        ]) {
          repo.uploadError = WaxDeckApiException(
            code: 'invalid-request',
            statusCode: 400,
            message: 'that library does not take audiobooks',
            params: params,
          );
          await _send(tester);
          expect(
            find.text('that library does not take audiobooks'),
            findsOne,
            reason: '$params',
          );
          expect(fieldError(tester), isNull, reason: '$params');
          expect(_url(), findsOne);
        }
      });

      testWidgets('says a bridge that is not running under the form: it is '
          'not about the link', (tester) async {
        final repo = _repo()
          ..uploadError = const WaxDeckApiException(
            code: 'source-unavailable',
            statusCode: 503,
            message: 'start the bridge first',
          );
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _video);
        await _send(tester);

        expect(find.text('start the bridge first'), findsOne);
        expect(fieldError(tester), isNull);
        expect(_url(), findsOne);
      });

      testWidgets('clears the line under the form when the link is edited', (
        tester,
      ) async {
        final repo = _repo()
          ..uploadError = const WaxDeckApiException(
            code: 'storage-full',
            statusCode: 507,
            message: 'the server says no, in English',
          );
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _video);
        await _send(tester);
        expect(find.text(l10n.errorStorageFull), findsOne);

        await _type(tester, '$_video&t=1');
        expect(find.text(l10n.errorStorageFull), findsNothing);
      });

      testWidgets('a refusal that lands after the link was edited is a '
          'message, and the field is left alone', (tester) async {
        final gate = Completer<void>();
        final repo = _repo()
          ..createAcquisitionGate = gate
          ..uploadError = _refused('live');
        final container = appContainer(repo: repo);
        await _open(tester, container, locale);
        await _type(tester, _video);
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.acquireSubmit),
        );
        await tester.pump();
        // The busy spinner never settles: type and pump, do not settle.
        await tester.enterText(_url(), '$_video&t=1');
        await tester.pump();

        gate.complete();
        await tester.pumpAndSettle();
        expect(message(container), l10n.errorSourceLive);
        expect(reportedOnBell(container), [
          '${l10n.errorSourceLive}\n$_video',
        ], reason: 'its field holds another link');
        expect(fieldError(tester), isNull);
        expect(_url(), findsOne);
        expect(tester.widget<WaxButton>(_submit()).busy, isFalse);
        expect(tester.widget<WaxButton>(_submit()).onPressed, isNotNull);
      });

      testWidgets('an error that is not the server\'s answer frees the '
          'dialog, says so, and still reaches the log', (tester) async {
        final repo = _repo()..acquireFailure = StateError('boom');
        final container = appContainer(repo: repo);
        await _open(tester, container, locale);
        await _type(tester, _video);
        await _send(tester);

        expect(tester.takeException(), isStateError);
        expect(find.text(l10n.errorUnexpected), findsOne);
        expect(fieldError(tester), isNull);
        expect(_url(), findsOne);
        expect(message(container), isNull);
        expect(tester.widget<WaxButton>(_submit()).busy, isFalse);
        expect(tester.widget<WaxButton>(_submit()).onPressed, isNotNull);
      });

      testWidgets('fits the longest refusal in a narrow dialog', (
        tester,
      ) async {
        tester.view.physicalSize = const Size(320, 640);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);
        final reasons = <String, String>{
          'playlist-private': l10n.errorSourcePlaylistPrivate,
          'playlist-not-found': l10n.errorSourcePlaylistNotFound,
          'playlist-unavailable': l10n.errorSourcePlaylistUnavailable,
          'playlist-empty': l10n.errorSourcePlaylistEmpty,
          'video-private': l10n.errorSourceVideoPrivate,
          'video-unavailable': l10n.errorSourceVideoUnavailable,
          'age-restricted': l10n.errorSourceAgeRestricted,
          'region-blocked': l10n.errorSourceRegionBlocked,
          'members-only': l10n.errorSourceMembersOnly,
          'live': l10n.errorSourceLive,
          'not-started': l10n.errorSourceNotStarted,
          'no-audio': l10n.errorSourceNoAudio,
          'unsupported-url': l10n.errorSourceUnsupportedUrl,
          'rate-limited': l10n.errorSourceRateLimited,
          'bot-check': l10n.errorSourceBotCheck,
          'source-broken': l10n.errorSourceBroken,
          'timed-out': l10n.errorSourceTimedOut,
        };
        final longest = reasons.entries.reduce(
          (a, b) => b.value.length > a.value.length ? b : a,
        );
        final repo = _repo()..uploadError = _refused(longest.key);
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _video);
        await _send(tester);

        // A RenderFlex overflow would be the exception taken here.
        expect(tester.takeException(), isNull);
        final sentence = find.text(longest.value);
        expect(sentence, findsOne);
        final field = tester.getRect(find.byType(WaxTextField));
        final text = tester.getRect(sentence);
        expect(text.left, greaterThanOrEqualTo(field.left));
        expect(text.right, lessThanOrEqualTo(field.right));
        final screen = tester.view.physicalSize / tester.view.devicePixelRatio;
        expect(text.right, lessThanOrEqualTo(screen.width));
        // The same sentence also in the general line.
        repo.uploadError = WaxDeckApiException(
          code: 'conflict',
          statusCode: 409,
          message: longest.value,
        );
        await _send(tester);
        expect(tester.takeException(), isNull);
        expect(find.text(longest.value), findsOne);
      });

      testWidgets('closes on success and names what was queued', (
        tester,
      ) async {
        final repo = _repo()
          ..acquireItemTitle = 'Long Division'
          ..acquireSource = 'video';
        final container = appContainer(repo: repo);
        await _open(tester, container, locale);
        await _type(tester, _video);
        await _send(tester);

        expect(_url(), findsNothing);
        expect(
          message(container),
          l10n.uploadsAcquireQueuedTitled('video', 'Long Division'),
        );
        expect(message(container), contains('Long Division'));
      });

      testWidgets('quotes a title that ends in its own punctuation', (
        tester,
      ) async {
        final repo = _repo()
          ..acquireItemTitle = 'Help!'
          ..acquireSource = 'video';
        final container = appContainer(repo: repo);
        await _open(tester, container, locale);
        await _type(tester, _video);
        await _send(tester);

        final text = message(container)!;
        expect(text, contains('"Help!". '));
        expect(text, isNot(contains('!.')));
        if (locale.languageCode == 'en') {
          expect(text, 'Downloading "Help!". Appears in review when ready.');
        }
      });

      testWidgets('names the count the source states, and the cap past it', (
        tester,
      ) async {
        final queued = l10n.uploadsAcquireQueuedTitled(
          'playlist',
          'Night Drive',
        );
        for (final (count, said) in [
          (40, l10n.uploadsAcquireQueuedCount(queued, 40)),
          (1000, l10n.uploadsAcquireQueuedCount(queued, 1000)),
          (1500, l10n.uploadsAcquireQueuedPastCap(queued, 1500, 1000)),
        ]) {
          final repo = _repo()
            ..acquireItemTitle = 'Night Drive'
            ..acquireSource = 'playlist'
            ..acquireVideoCount = count;
          final container = appContainer(repo: repo);
          await _open(tester, container, locale);
          await _type(tester, 'https://tube.example/playlist?list=PL$count');
          await _send(tester);
          expect(message(container), said, reason: '$count videos');
        }
      });

      testWidgets('puts one full stop between the queued and count sentences', (
        tester,
      ) async {
        final queued = l10n.uploadsAcquireQueuedTitled(
          'playlist',
          'Night Drive',
        );
        for (final count in [40, 500]) {
          final repo = _repo()
            ..acquireItemTitle = 'Night Drive'
            ..acquireSource = 'playlist'
            ..acquireVideoCount = count;
          final container = appContainer(repo: repo);
          await _open(tester, container, locale);
          await _type(tester, 'https://tube.example/playlist?list=PL$count');
          await _send(tester);
          final said = message(container);
          expect(said, startsWith('$queued '), reason: '$count videos');
          expect(said, isNot(contains('..')), reason: '$count videos');
        }
      });

      testWidgets('says the plain sentence when the answer has no title', (
        tester,
      ) async {
        final container = appContainer(repo: _repo());
        await _open(tester, container, locale);
        await _type(tester, _video);
        await _send(tester);
        expect(message(container), l10n.uploadsAcquireQueued);
      });

      testWidgets('closed during the check, it reports the outcome', (
        tester,
      ) async {
        final gate = Completer<void>();
        final repo = _repo()
          ..createAcquisitionGate = gate
          ..acquireItemTitle = 'Night Drive'
          ..acquireSource = 'channel';
        final container = appContainer(repo: repo);
        await _open(tester, container, locale);
        await _type(tester, _video);
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.acquireSubmit),
        );
        await tester.pump();
        await tester.tap(find.text(l10n.commonCancel));
        await tester.pumpAndSettle();
        expect(_url(), findsNothing);
        expect(message(container), isNull);

        gate.complete();
        await tester.pumpAndSettle();
        expect(repo.acquisitionCalls, hasLength(1));
        expect(
          message(container),
          l10n.uploadsAcquireQueuedTitled('channel', 'Night Drive'),
        );
      });

      testWidgets('closed during the check, a refusal is a message', (
        tester,
      ) async {
        final gate = Completer<void>();
        final repo = _repo()
          ..createAcquisitionGate = gate
          ..uploadError = _refused('live');
        final container = appContainer(repo: repo);
        await _open(tester, container, locale);
        await _type(tester, _video);
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.acquireSubmit),
        );
        await tester.pump();
        await tester.tap(find.text(l10n.commonCancel));
        await tester.pumpAndSettle();

        gate.complete();
        await tester.pumpAndSettle();
        expect(message(container), l10n.errorSourceLive);
        expect(reportedOnBell(container), hasLength(1));
      });

      testWidgets('answered while it closes, it pops nothing more', (
        tester,
      ) async {
        final gate = Completer<void>();
        final repo = _repo()
          ..createAcquisitionGate = gate
          ..acquireItemTitle = 'Night Drive'
          ..acquireSource = 'video';
        final container = appContainer(repo: repo);
        await _open(tester, container, locale);
        await _type(tester, _video);
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.acquireSubmit),
        );
        await tester.pump();
        await tester.tap(find.text(l10n.commonCancel));
        // Mid exit transition: the dialog is still built, but gone.
        await tester.pump(const Duration(milliseconds: 10));
        gate.complete();
        await tester.pumpAndSettle();

        expect(find.text('Open'), findsOne);
        expect(
          message(container),
          l10n.uploadsAcquireQueuedTitled('video', 'Night Drive'),
        );
      });

      testWidgets('offers the playlist only for a video and a playlist', (
        tester,
      ) async {
        await _open(tester, appContainer(repo: _repo()), locale);
        expect(_playlistSwitch(), findsNothing);

        await _type(tester, _video);
        expect(_playlistSwitch(), findsNothing);
        await _type(tester, 'https://tube.example/playlist?list=PL1');
        expect(_playlistSwitch(), findsNothing);

        await _type(tester, _both);
        expect(_playlistSwitch(), findsOne);
        expect(find.text(l10n.uploadsAcquirePlaylist), findsOne);
        expect(tester.widget<WaxSwitch>(_playlistSwitch()).value, isFalse);

        await _type(tester, 'https://youtu.be/abc123?list=PL1');
        expect(_playlistSwitch(), findsOne);
        await _type(tester, 'https://youtu.be/abc123');
        expect(_playlistSwitch(), findsNothing);
      });

      testWidgets('sends playlist only when the switch is shown and on', (
        tester,
      ) async {
        final repo = _repo();
        await _open(tester, appContainer(repo: repo), locale);

        await _type(tester, _both);
        await _send(tester);
        expect(repo.acquisitionCalls.last.playlist, isNull);

        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _both);
        await _tapShown(tester, _playlistSwitch());
        expect(tester.widget<WaxSwitch>(_playlistSwitch()).value, isTrue);
        await _send(tester);
        expect(repo.acquisitionCalls.last.playlist, isTrue);

        // On, then the link stops naming both: off, and not sent.
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _both);
        await _tapShown(tester, _playlistSwitch());
        await _type(tester, _video);
        expect(_playlistSwitch(), findsNothing);
        await _send(tester);
        expect(repo.acquisitionCalls.last.playlist, isNull);

        // And back to naming both: it opens off again.
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _both);
        await _tapShown(tester, _playlistSwitch());
        await _type(tester, _video);
        await _type(tester, _both);
        expect(tester.widget<WaxSwitch>(_playlistSwitch()).value, isFalse);
      });

      testWidgets('offers a playlist for a music playlist link alone', (
        tester,
      ) async {
        final repo = _repo();
        await _open(tester, appContainer(repo: repo), locale);
        for (final (shape, link, offered) in [
          ('playlist', _list, true),
          ('video', _video, false),
          ('playlist', _otherList, true),
          ('channel', 'https://tube.example/@someone', false),
        ]) {
          repo.acquireProbe = _names('Night Drive', shape: shape);
          await _type(tester, link);
          await _rest(tester);
          expect(
            _copySwitch(),
            offered ? findsOne : findsNothing,
            reason: shape,
          );
        }

        repo.acquireProbe = _names('Night Drive');
        await _type(tester, _list);
        await _rest(tester);
        expect(find.text(l10n.uploadsAcquirePlaylistCopy), findsOne);
        expect(tester.widget<WaxSwitch>(_copySwitch()).value, isFalse);
        expect(_name(), findsNothing);
        expect(_syncSwitch(), findsNothing);
        // Under the rest of the form.
        expect(
          tester.getTopLeft(_copySwitch()).dy,
          greaterThan(
            tester.getBottomLeft(_switch(SemanticsIds.acquireAcceptBest)).dy,
          ),
        );

        await _tapShown(tester, _copySwitch());
        expect(_named(tester), 'Night Drive');
        expect(tester.widget<WaxSwitch>(_syncSwitch()).value, isFalse);
        expect(
          tester
              .widget<WaxSettingRow>(
                find.ancestor(
                  of: _syncSwitch(),
                  matching: find.byType(WaxSettingRow),
                ),
              )
              .info,
          l10n.uploadsAcquirePlaylistSyncHelp,
        );

        // An audiobook is offered none, and none is sent.
        await _flipTo(tester, l10n.uploadsMediaBook);
        expect(_copySwitch(), findsNothing);
        expect(_name(), findsNothing);
        await _send(tester);
        expect(repo.acquisitionCalls.single.playlistCopy, isNull);
      });

      testWidgets('shows nothing for a link that is refused or cannot be '
          'checked', (tester) async {
        final repo = _repo()..acquireProbe = _names('Night Drive');
        final container = appContainer(repo: repo);
        await _open(tester, container, locale);
        for (final (link, failure) in <(String, Object)>[
          (_otherList, _refused('playlist-private')),
          ('$_otherList&a=1', StateError('boom')),
        ]) {
          repo.probeFailure = null;
          await _type(tester, _list);
          await _rest(tester);
          expect(_copySwitch(), findsOne);

          repo.probeFailure = failure;
          await _type(tester, link);
          await _rest(tester);
          expect(repo.probeCalls.last.url, link);
          expect(_copySwitch(), findsNothing);
          expect(find.text(l10n.errorSourcePlaylistPrivate), findsNothing);
          expect(find.text(l10n.errorUnexpected), findsNothing);
          expect(message(container), isNull);
          expect(tester.takeException(), isNull);
        }
      });

      testWidgets('asks once the link has rested, and only about a web link', (
        tester,
      ) async {
        final repo = _repo();
        await _open(tester, appContainer(repo: repo), locale);
        await tester.enterText(_url(), 'night drive');
        await tester.pump(const Duration(seconds: 2));
        expect(repo.probeCalls, isEmpty);

        await tester.enterText(_url(), _list);
        await tester.pump(const Duration(milliseconds: 599));
        expect(repo.probeCalls, isEmpty);
        // An edit starts the wait over.
        await tester.enterText(_url(), _otherList);
        await tester.pump(const Duration(milliseconds: 599));
        expect(repo.probeCalls, isEmpty);
        await tester.pump(const Duration(milliseconds: 1));
        expect(repo.probeCalls, [(url: _otherList, playlist: null)]);
        await tester.pumpAndSettle();
      });

      testWidgets('asks at once about a link it opens with', (tester) async {
        final repo = _repo()..acquireProbe = _names('Night Drive');
        await _open(
          tester,
          appContainer(repo: repo),
          locale,
          initialUrl: _list,
        );
        // The dialog's entrance is well inside the wait.
        expect(repo.probeCalls, [(url: _list, playlist: null)]);
        expect(_copySwitch(), findsOne);
      });

      testWidgets('asks nothing once it is closed', (tester) async {
        final repo = _repo();
        await _open(tester, appContainer(repo: repo), locale);
        await tester.enterText(_url(), _list);
        await tester.pump(const Duration(milliseconds: 550));
        await tester.tap(find.text(l10n.commonCancel));
        // The wait ends while the dialog is still on its way out.
        await tester.pump(const Duration(milliseconds: 60));
        expect(_url(), findsOne);
        await tester.pumpAndSettle();
        await tester.pump(const Duration(seconds: 1));
        expect(repo.probeCalls, isEmpty);
      });

      testWidgets('ignores an answer for a link the form has left', (
        tester,
      ) async {
        for (final oldFirst in [true, false]) {
          final first = Completer<void>();
          final second = Completer<void>();
          final repo = _repo()..probeGate = first;
          await _open(tester, appContainer(repo: repo), locale);
          await _type(tester, _list);
          await _rest(tester);
          repo.probeGate = second;
          await _type(tester, _otherList);
          await _rest(tester);
          expect(repo.probeCalls, hasLength(2));

          Future<void> answer(Completer<void> gate, String title) async {
            repo.acquireProbe = _names(title);
            gate.complete();
            await tester.pumpAndSettle();
          }

          if (oldFirst) {
            await answer(first, 'Old list');
            expect(_copySwitch(), findsNothing);
            await answer(second, 'New list');
          } else {
            await answer(second, 'New list');
            await answer(first, 'Old list');
          }
          await _tapShown(tester, _copySwitch());
          expect(_named(tester), 'New list', reason: 'old first: $oldFirst');
          await tester.tap(find.text(l10n.commonCancel));
          await tester.pumpAndSettle();
        }
      });

      testWidgets('asks again at once when the whole-playlist switch moves', (
        tester,
      ) async {
        final gate = Completer<void>();
        final repo = _repo()..acquireProbe = _names(null, shape: 'video');
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _both);
        await _rest(tester);
        expect(repo.probeCalls, [(url: _both, playlist: null)]);
        expect(_copySwitch(), findsNothing);

        repo.acquireProbe = _names('Night Drive');
        await _tapShown(tester, _playlistSwitch());
        expect(repo.probeCalls.last, (url: _both, playlist: true));
        expect(_copySwitch(), findsOne);
        // Under the whole-playlist switch.
        expect(
          tester.getTopLeft(_copySwitch()).dy,
          greaterThan(tester.getTopLeft(_playlistSwitch()).dy),
        );

        // Off again, and the answer for the list is not the video's.
        repo.probeGate = gate;
        await _tapShown(tester, _playlistSwitch());
        expect(repo.probeCalls, hasLength(3));
        expect(_copySwitch(), findsNothing);
        repo.probeGate = null;
        await _tapShown(tester, _playlistSwitch());
        expect(_copySwitch(), findsOne);
        repo.acquireProbe = _names(null, shape: 'video');
        gate.complete();
        await tester.pumpAndSettle();
        expect(_copySwitch(), findsOne);
      });

      testWidgets('names the playlist for the source until somebody does', (
        tester,
      ) async {
        final repo = _repo()..acquireProbe = _names('Night Drive');
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _list);
        await _rest(tester);
        await _tapShown(tester, _copySwitch());
        expect(_named(tester), 'Night Drive');

        // Cut in characters, not in the two units some of them take.
        repo.acquireProbe = _names('\u{1D11E}' * 210);
        await _type(tester, _otherList);
        await _rest(tester);
        expect(_named(tester), '\u{1D11E}' * 200);

        repo.acquireProbe = _names('Road Songs');
        await _type(tester, _list);
        await _rest(tester);
        expect(_named(tester), 'Road Songs');

        await tester.ensureVisible(_name());
        await tester.enterText(_name(), 'Mine');
        await tester.pumpAndSettle();
        repo.acquireProbe = _names('Night Drive');
        await _type(tester, _otherList);
        await _rest(tester);
        expect(_named(tester), 'Mine');

        // Emptied, it stays empty and no name is sent.
        await tester.ensureVisible(_name());
        await tester.enterText(_name(), '  ');
        await tester.pumpAndSettle();
        await _type(tester, _list);
        await _rest(tester);
        expect(_named(tester), '  ');
        await _send(tester);
        final sent = repo.acquisitionCalls.single.playlistCopy!;
        expect(sent.name, isNull);
        expect(sent.sync, isFalse);
      });

      testWidgets('sends the playlist only while it is offered and on', (
        tester,
      ) async {
        final repo = _repo()..acquireProbe = _names('Night Drive');
        Future<AcquisitionPlaylistCopy?> send({
          bool copy = false,
          bool sync = false,
          String? then,
        }) async {
          await _open(tester, appContainer(repo: repo), locale);
          await _type(tester, _list);
          await _rest(tester);
          if (copy) await _tapShown(tester, _copySwitch());
          if (sync) await _tapShown(tester, _syncSwitch());
          if (then != null) await _type(tester, then);
          await _send(tester);
          return repo.acquisitionCalls.last.playlistCopy;
        }

        expect(await send(), isNull);
        final once = await send(copy: true);
        expect(once?.name, 'Night Drive');
        expect(once?.sync, isFalse);
        final synced = await send(copy: true, sync: true);
        expect(synced?.sync, isTrue);
        // The link has moved on: the new one is asked about first.
        expect(await send(copy: true, then: _otherList), isNotNull);
      });

      testWidgets('keeps what was chosen while the group is away', (
        tester,
      ) async {
        final repo = _repo()..acquireProbe = _names('Night Drive');
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _list);
        await _rest(tester);
        await _tapShown(tester, _copySwitch());
        await _tapShown(tester, _syncSwitch());

        await _type(tester, 'https://tube.example/playli');
        expect(_copySwitch(), findsNothing);
        repo.acquireProbe = _names(null, shape: 'video');
        await _rest(tester);
        expect(_copySwitch(), findsNothing);
        repo.acquireProbe = _names('Night Drive');
        await _type(tester, _list);
        await _rest(tester);
        expect(tester.widget<WaxSwitch>(_copySwitch()).value, isTrue);
        expect(tester.widget<WaxSwitch>(_syncSwitch()).value, isTrue);
        expect(_named(tester), 'Night Drive');

        await _flipTo(tester, l10n.uploadsMediaBook);
        expect(_copySwitch(), findsNothing);
        await _flipTo(tester, l10n.uploadsMediaMusic);
        expect(tester.widget<WaxSwitch>(_copySwitch()).value, isTrue);
        expect(tester.widget<WaxSwitch>(_syncSwitch()).value, isTrue);
        expect(_named(tester), 'Night Drive');
      });

      testWidgets('takes the playlist asked for along with a link corrected '
          'just before Download', (tester) async {
        for (final (names, copies) in [
          (_names('Other Drive'), true),
          (_names(null, shape: 'video'), false),
          (null, false),
        ]) {
          final repo = _repo()..acquireProbe = _names('Night Drive');
          final container = appContainer(repo: repo);
          await _open(tester, container, locale);
          await _type(tester, _list);
          await _rest(tester);
          await _tapShown(tester, _copySwitch());
          await _tapShown(tester, _syncSwitch());
          if (names == null) {
            repo.probeFailure = _refused('timed-out');
          } else {
            repo.acquireProbe = names;
          }
          await _type(tester, _otherList);
          expect(_copySwitch(), findsNothing);
          final asked = repo.probeCalls.length;
          await _send(tester);

          expect(repo.probeCalls.skip(asked).map((c) => c.url), [_otherList]);
          final sent = repo.acquisitionCalls.single;
          expect(sent.url, _otherList);
          expect(sent.playlistCopy?.sync, copies ? isTrue : isNull);
          // The source names it, not the list it was corrected from.
          expect(sent.playlistCopy?.name, isNull);
        }
      });

      testWidgets('sends a corrected link although the dialog is closed while '
          'it asks', (tester) async {
        final repo = _repo()..acquireProbe = _names('Night Drive');
        final container = appContainer(repo: repo);
        await _open(tester, container, locale);
        await _type(tester, _list);
        await _rest(tester);
        await _tapShown(tester, _copySwitch());
        await _type(tester, _otherList);
        final gate = repo.probeGate = Completer<void>();
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.acquireSubmit),
        );
        await tester.pump();
        expect(tester.widget<WaxButton>(_submit()).busy, isTrue);
        await tester.tap(find.text(l10n.commonCancel));
        await tester.pumpAndSettle();
        expect(repo.acquisitionCalls, isEmpty);
        gate.complete();
        await tester.pumpAndSettle();
        expect(repo.acquisitionCalls.single.playlistCopy, isNotNull);
        expect(message(container), isNotNull);
      });

      testWidgets('asks nothing where the dialog is fixed to audiobooks', (
        tester,
      ) async {
        final repo = _repo();
        await _open(
          tester,
          appContainer(repo: repo),
          locale,
          initial: MediaType.audiobook,
          kindFixed: true,
          initialUrl: _list,
        );
        await _type(tester, _otherList);
        await _rest(tester);
        await _type(tester, _both);
        await _tapShown(tester, _playlistSwitch());
        expect(repo.probeCalls, isEmpty);
        await tester.tap(find.text(l10n.commonCancel));
        await tester.pumpAndSettle();

        // Where the medium can still be changed, it asks.
        await _open(
          tester,
          appContainer(repo: repo),
          locale,
          initial: MediaType.audiobook,
          initialUrl: _list,
        );
        expect(repo.probeCalls, [(url: _list, playlist: null)]);
      });

      const tooLong = WaxDeckApiException(
        code: 'invalid-request',
        statusCode: 400,
        message: 'the server says no, in English',
        params: <String, String>{'reason': 'list-too-long'},
      );

      testWidgets('words a list too long to sync for its own switch', (
        tester,
      ) async {
        final repo = _repo()
          ..acquireProbe = _names('Night Drive')
          ..uploadError = tooLong;
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _list);
        await _rest(tester);
        await _tapShown(tester, _copySwitch());
        await _tapShown(tester, _syncSwitch());
        final sentence = find.text(l10n.uploadsAcquireSyncTooLongRefused);
        await _send(tester);
        expect(sentence, findsOne);
        expect(find.text(l10n.errorListTooLong), findsNothing);

        // Not true of a form that asks for no synced copy.
        await _tapShown(tester, _syncSwitch());
        expect(sentence, findsNothing);
        await _tapShown(tester, _syncSwitch());
        await _send(tester);
        expect(sentence, findsOne);
        await _tapShown(tester, _copySwitch());
        expect(sentence, findsNothing);
        await _tapShown(tester, _copySwitch());
        await _send(tester);
        await _type(tester, _otherList);
        expect(sentence, findsNothing);
        await _rest(tester);

        await _send(tester);
        expect(sentence, findsOne);
        await _tapShown(tester, _syncSwitch());
        repo.uploadError = null;
        await _send(tester);
        expect(_url(), findsNothing);
        expect(repo.acquisitionCalls.single.playlistCopy!.sync, isFalse);
      });

      testWidgets('words it the same once the dialog is gone', (tester) async {
        final gate = Completer<void>();
        final repo = _repo()
          ..acquireProbe = _names('Night Drive')
          ..createAcquisitionGate = gate
          ..uploadError = tooLong;
        final container = appContainer(repo: repo);
        await _open(tester, container, locale);
        await _type(tester, _list);
        await _rest(tester);
        await _tapShown(tester, _copySwitch());
        await _tapShown(tester, _syncSwitch());
        await tester.tap(
          find.bySemanticsIdentifier(SemanticsIds.acquireSubmit),
        );
        await tester.pump();
        await tester.tap(find.text(l10n.commonCancel));
        await tester.pumpAndSettle();
        gate.complete();
        await tester.pumpAndSettle();
        expect(message(container), l10n.uploadsAcquireSyncTooLongRefused);
      });

      /// Queues [_list] with a playlist the server answers as `pl-1`,
      /// closing the dialog first where [unseen].
      Future<ProviderContainer> copied(
        WidgetTester tester, {
        String? itemTitle = 'Night Drive',
        int? videoCount,
        bool unseen = false,
      }) async {
        final gate = unseen ? Completer<void>() : null;
        final repo = _repo()
          ..acquireProbe = _names('Night Drive')
          ..createAcquisitionGate = gate
          ..acquireItemTitle = itemTitle
          ..acquireSource = 'playlist'
          ..acquireVideoCount = videoCount
          ..acquirePlaylistPid = 'pl-1';
        final container = appContainer(repo: repo);
        container.listen(playlistsProvider, (_, _) {});
        expect(await container.read(playlistsProvider.future), isEmpty);
        await _open(tester, container, locale);
        await _type(tester, _list);
        await _rest(tester);
        await _tapShown(tester, _copySwitch());
        // What the server makes as it queues.
        repo.playlistsByPid['pl-1'] = Playlist(
          pid: 'pl-1',
          name: 'Night Drive',
          kind: 'static',
          visibility: 'private',
          ownerName: 'admin',
          isOwner: true,
          itemCount: 0,
          createdAt: DateTime.utc(2026, 7, 1),
          updatedAt: DateTime.utc(2026, 7, 1),
        );
        if (gate == null) {
          await _send(tester);
        } else {
          await tester.tap(
            find.bySemanticsIdentifier(SemanticsIds.acquireSubmit),
          );
          await tester.pump();
          await tester.tap(find.text(l10n.commonCancel));
          await tester.pumpAndSettle();
          gate.complete();
          await tester.pumpAndSettle();
        }
        return container;
      }

      testWidgets('says the playlist was made and opens it', (tester) async {
        for (final unseen in [false, true]) {
          final container = await copied(
            tester,
            videoCount: 40,
            unseen: unseen,
          );
          final said = container.read(shellMessagesProvider)!;
          expect(
            said.resolve(l10n),
            l10n.uploadsAcquireQueuedCount(
              l10n.uploadsAcquireQueuedCopy('Night Drive'),
              40,
            ),
          );
          expect(said.actionLabel, l10n.uploadsAcquirePlaylistOpen);
          expect(said.actionSemanticsId, SemanticsIds.acquirePlaylistOpen);
          expect(container.read(playlistsProvider).value!.map((p) => p.pid), [
            'pl-1',
          ]);
          said.onAction!();
          await tester.pumpAndSettle();
          expect(
            tester.widget<PlaylistScreen>(find.byType(PlaylistScreen)).pid,
            'pl-1',
          );
        }
      });

      testWidgets('names the cap for a copy of a longer list', (tester) async {
        final container = appContainer(
          repo: _repo()
            ..acquireProbe = _names('Night Drive')
            ..acquireItemTitle = 'Night Drive'
            ..acquireSource = 'playlist'
            ..acquireVideoCount = 1500
            ..acquirePlaylistPid = 'pl-1',
        );
        await _open(tester, container, locale);
        await _type(tester, _list);
        await _rest(tester);
        await _tapShown(tester, _copySwitch());
        await _send(tester);
        expect(
          message(container),
          l10n.uploadsAcquireQueuedPastCap(
            l10n.uploadsAcquireQueuedCopy('Night Drive'),
            1500,
            1000,
          ),
        );
      });

      testWidgets('names the playlist when the download has no title yet', (
        tester,
      ) async {
        final container = await copied(tester, itemTitle: null);
        expect(
          message(container),
          l10n.uploadsAcquireQueuedCopy('Night Drive'),
        );
      });

      testWidgets('keeps the Tasks action when no playlist was made', (
        tester,
      ) async {
        final container = appContainer(repo: _repo());
        await _open(tester, container, locale);
        await _type(tester, _video);
        await _send(tester);
        final said = container.read(shellMessagesProvider)!;
        expect(said.actionLabel, l10n.uploadsAcquireTasks);
        expect(said.actionSemanticsId, SemanticsIds.acquireTasks);
      });

      testWidgets('puts what a link offers under the rest of the form', (
        tester,
      ) async {
        _window(tester, const Size(1280, 900));
        final repo = _repo()
          ..uploadTargets.addAll(_libraries)
          ..acquireProbe = _names('Night Drive');
        await _open(tester, appContainer(repo: repo), locale);
        await _showAll(tester);
        final tops = <String, double>{
          for (final id in [
            SemanticsIds.acquireUrl,
            SemanticsIds.uploadMediaType,
            SemanticsIds.uploadLibrary,
            SemanticsIds.acquireFormat,
            SemanticsIds.acquireIdentify,
            SemanticsIds.acquireAcceptBest,
            SemanticsIds.acquirePlaylist,
            SemanticsIds.acquirePlaylistCopy,
            SemanticsIds.acquirePlaylistName,
            SemanticsIds.acquirePlaylistSync,
          ])
            id: tester.getTopLeft(find.bySemanticsIdentifier(id)).dy,
        };
        final order = tops.keys.toList()
          ..sort((a, b) => tops[a]!.compareTo(tops[b]!));
        expect(order, tops.keys);
      }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

      testWidgets('stays put while the link is looked up', (tester) async {
        _window(tester, const Size(1280, 900));
        final gate = Completer<void>();
        final repo = _repo()
          ..acquireProbe = _names('Night Drive')
          ..probeGate = gate;
        await _open(tester, appContainer(repo: repo), locale);
        List<Rect> held() => [
          tester.getRect(find.text(l10n.uploadsFromUrl)),
          tester.getRect(_url()),
          tester.getRect(_switch(SemanticsIds.acquireIdentify)),
        ];
        await _type(tester, _list);
        expect(repo.probeCalls, isEmpty);
        final before = held();
        await _rest(tester);
        expect(repo.probeCalls, hasLength(1));
        expect(held(), before, reason: 'asked, and not yet answered');
        gate.complete();
        await tester.pumpAndSettle();
        expect(_copySwitch(), findsOne);
        expect(held(), before, reason: 'answered');
      }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

      testWidgets('does not move what is above a switch it turns on', (
        tester,
      ) async {
        _window(tester, const Size(1280, 900));
        final repo = _repo()..acquireProbe = _names('Night Drive');
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _both);
        for (final (pressed, appears) in [
          (_playlistSwitch(), _copySwitch()),
          (_copySwitch(), _syncSwitch()),
        ]) {
          List<Rect> held() => [
            tester.getRect(find.text(l10n.uploadsFromUrl)),
            tester.getRect(_url()),
            tester.getRect(pressed),
          ];
          final before = held();
          await tester.tap(pressed);
          await tester.pumpAndSettle();
          expect(appears, findsOne);
          expect(held(), before);
        }
      }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

      testWidgets('keeps one width whatever is pasted', (tester) async {
        _window(tester, const Size(1280, 900));
        final repo = _repo()..acquireProbe = _names('Night Drive ' * 12);
        await _open(tester, appContainer(repo: repo), locale);
        final width = _surface(tester).width;
        await _type(tester, '$_list&index=${'1' * 200}');
        expect(_surface(tester).width, width, reason: 'a long link');
        await _rest(tester);
        await _tapShown(tester, _copySwitch());
        expect(_surface(tester).width, width, reason: 'a long name');
        repo.uploadError = const WaxDeckApiException(
          code: 'storage-full',
          statusCode: 507,
          message: 'the server says no, in English',
        );
        await _send(tester);
        expect(_surface(tester).width, width, reason: 'a failure');
      }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

      testWidgets('over a phone keyboard the thumb shows once a link offers '
          'something', (tester) async {
        _window(tester, const Size(412, 915));
        final repo = _repo()..acquireProbe = _names('Night Drive');
        // As from the Music screen, which names the kind itself.
        await _open(tester, appContainer(repo: repo), locale, kindFixed: true);
        tester.view.viewInsets = const FakeViewPadding(bottom: 300);
        await tester.pumpAndSettle();
        expect(_bar(tester), isNot(paints..rrect()));

        await _type(tester, _both);
        await _rest(tester);
        expect(_bar(tester), paints..rrect());
        expect(_submit().hitTestable(), findsOne);
        await _tapShown(tester, _playlistSwitch());
        await _tapShown(tester, _copySwitch());
        await _tapShown(tester, _syncSwitch());
        expect(tester.widget<WaxSwitch>(_syncSwitch()).value, isTrue);
        expect(_submit().hitTestable(), findsOne);
        expect(find.text(l10n.commonCancel).hitTestable(), findsOne);
      });

      testWidgets('a failure is brought into view', (tester) async {
        _window(tester, const Size(1280, 600));
        final repo = _repo()
          ..uploadTargets.addAll(_libraries)
          ..acquireProbe = _names('Night Drive')
          ..uploadError = const WaxDeckApiException(
            code: 'storage-full',
            statusCode: 507,
            message: 'the server says no, in English',
          );
        await _open(tester, appContainer(repo: repo), locale);
        await _showAll(tester);
        await tester.ensureVisible(_url());
        await tester.pumpAndSettle();
        expect(_syncSwitch().hitTestable(), findsNothing);
        await _send(tester);
        final failure = find.text(l10n.errorStorageFull);
        expect(failure.hitTestable(), findsOne);
        expect(
          tester.getTopLeft(failure).dy,
          greaterThan(tester.getBottomLeft(_syncSwitch()).dy),
        );
        expect(
          tester.getSemantics(failure).flagsCollection.isLiveRegion,
          isTrue,
        );
      }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

      testWidgets('a refusal of the link is brought into view', (tester) async {
        _window(tester, const Size(1280, 600));
        final repo = _repo()
          ..uploadTargets.addAll(_libraries)
          ..acquireProbe = _names('Night Drive')
          ..uploadError = _refused('rate-limited');
        await _open(tester, appContainer(repo: repo), locale);
        await _showAll(tester);
        expect(_url().hitTestable(), findsNothing);
        await _send(tester);
        expect(_url().hitTestable(), findsOne);
        expect(find.text(l10n.errorSourceRateLimited).hitTestable(), findsOne);
      }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

      testWidgets('what is no link is said at the field, from the foot of the '
          'form too', (tester) async {
        _window(tester, const Size(844, 390));
        final repo = _repo()..uploadTargets.addAll(_libraries);
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, 'youtu.be/abc');
        await tester.ensureVisible(
          find.bySemanticsIdentifier(SemanticsIds.acquireAcceptBest),
        );
        await tester.pumpAndSettle();
        expect(_url().hitTestable(), findsNothing);
        for (var i = 0; i < 2; i++) {
          await _send(tester);
          expect(_url().hitTestable(), findsOne);
          await tester.ensureVisible(
            find.bySemanticsIdentifier(SemanticsIds.acquireAcceptBest),
          );
          await tester.pumpAndSettle();
        }
        expect(repo.acquisitionCalls, isEmpty);
      });

      testWidgets('is held where its tallest form is centred', (tester) async {
        _window(tester, const Size(1280, 900));
        final repo = _repo()
          ..uploadTargets.addAll(_libraries)
          ..acquireProbe = _names('Night Drive');
        await _open(tester, appContainer(repo: repo), locale);
        await _showAll(tester);
        final tallest = tester
            .widget<WaxFormDialog>(find.byType(WaxFormDialog))
            .tallest!;
        expect(
          _surface(tester).height,
          inExclusiveRange(tallest - 10, tallest + 1),
        );
      }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

      testWidgets('keeps its fields clear of the scrollbar', (tester) async {
        _window(tester, const Size(1280, 600));
        final repo = _repo()
          ..uploadTargets.addAll(_libraries)
          ..acquireProbe = _names('Night Drive');
        await _open(tester, appContainer(repo: repo), locale);
        await _showAll(tester);
        expect(_bar(tester), paints..rrect());
        expectScrollLanesClear(tester, 'the add-from-URL dialog');
      }, variant: TargetPlatformVariant.only(TargetPlatform.linux));

      testWidgets('scrolls a narrow window at twice the text size', (
        tester,
      ) async {
        tester.view.physicalSize = const Size(390, 640);
        tester.view.devicePixelRatio = 1;
        tester.platformDispatcher.textScaleFactorTestValue = 2;
        addTearDown(tester.view.reset);
        addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
        final repo = _repo()..acquireProbe = _names('Night Drive ' * 12);
        await _open(tester, appContainer(repo: repo), locale);
        await _type(tester, _both);
        await _tapShown(tester, _playlistSwitch());
        await _tapShown(tester, _copySwitch());
        await _tapShown(tester, _syncSwitch());
        await _tapShown(tester, _switch(SemanticsIds.acquireIdentify));

        expect(tester.takeException(), isNull);
        await _send(tester);
        expect(repo.acquisitionCalls.single.playlistCopy?.sync, isTrue);
      });
    });
  }
}
