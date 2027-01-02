import 'package:dio/dio.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_api/waxdeck_api.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import 'auth/auth_controller.dart';
import 'auth/credential_store.dart';
import 'connectivity/connectivity_port.dart';
import 'fonts_warmup.dart';
import 'sync/session_gate.dart';
import 'sync/test_env/test_env.dart';
import 'auth/loopback/loopback.dart';
import 'auth/oidc_flow.dart';
import 'auth/oidc_ports.dart';
import 'uploads/share_intake.dart';

/// Whether a failed read is worth trying again.
///
/// Riverpod retries a failed provider with backoff, which is right for a
/// dropped connection and wrong for a refusal: an item the server does
/// not have will not appear on the fourth ask, and a surface that
/// quietly re-asks every few seconds for a pid that will never resolve
/// is a background loop nobody can see - and, for the ten seconds it
/// runs, an error state the reader never gets shown. Anything that is
/// not the server saying no keeps the default - literally: a supplied
/// policy replaces [ProviderContainer.defaultRetry] rather than wrapping
/// it, so the cap of ten attempts and the refusal to re-run an `Error`
/// only survive by being asked for here. Without that, an unreachable
/// server had a provider re-asking forever, and everything awaiting its
/// future waited with it.
Duration? retryUnlessRefused(int attempt, Object error) {
  if (error case WaxDeckApiException(isRefusal: true)) return null;
  return ProviderContainer.defaultRetry(attempt, error);
}

/// The compile-time server base, for native builds only: the
/// `--dart-define=WAXDECK_BASE_URL=<url>` override when set, else the
/// dev default. What every install used before addresses became a
/// runtime choice, which is why the migration in `main()` adopts it.
///
/// Note the Android loopback gotcha: an emulator reaches the host at
/// http://10.0.2.2:4420 (not localhost, which is the emulator itself),
/// and a physical device needs the host's LAN IP; pass either via
/// WAXDECK_BASE_URL, or use the connect screen.
const compileTimeBaseOverride = String.fromEnvironment('WAXDECK_BASE_URL');
String get compileTimeBaseUrl => compileTimeBaseOverride.isNotEmpty
    ? compileTimeBaseOverride
    : 'http://localhost:4420';

/// The server address adopted before the first frame: `main()` reads
/// the credential store (native) and overrides this. Null means no
/// server is configured yet; web never reads it. Widget tests pump the
/// app without `main()` and over a fake repository, so they default to
/// a stand-in address; a test standing on the connect gate overrides
/// this with null.
final bootServerAddressProvider = Provider<String?>(
  (ref) => inFlutterTest ? 'http://server.test' : null,
);

/// The adopted server address: seeded from [bootServerAddressProvider],
/// moved by the connect screen when a new address is adopted. Null
/// gates a native build behind the connect screen.
final serverAddressProvider =
    NotifierProvider<ServerAddressController, String?>(
      ServerAddressController.new,
    );

class ServerAddressController extends Notifier<String?> {
  @override
  String? build() => ref.watch(bootServerAddressProvider);

  /// Adopts a probed address: persisted, with the stored bearer token
  /// dropped first - a token minted by server A is never presented
  /// elsewhere, which costs one re-login even on a same-server rename.
  /// The mirror and downloads are kept: sync cursors are
  /// generation-bound, so a genuinely different server answers
  /// sync-reset and the mirror rebuilds itself, and a re-mirror asks a
  /// server only about the downloads that came from it, so no other
  /// server frees them.
  Future<void> adopt(String address) async {
    final store = ref.read(credentialStoreProvider);
    await store.clearToken();
    await store.writeServerAddress(address);
    state = address;
    ref.read(serverAdoptionsProvider.notifier).count();
  }

  /// Drops the address, which leaves the connect screen empty.
  Future<void> forget() async {
    await ref.read(credentialStoreProvider).clearServerAddress();
    state = null;
  }
}

/// How many addresses have been adopted, the same one again included: a
/// sign-in or setup form is keyed on it, so connecting always ends on a
/// fresh one.
final serverAdoptionsProvider = NotifierProvider<ServerAdoptions, int>(
  ServerAdoptions.new,
);

class ServerAdoptions extends Notifier<int> {
  @override
  int build() => 0;

  void count() => state++;
}

/// The base URL every transport derives from. Empty on web, where the
/// SPA is served by the WaxDeck server itself and every URL stays
/// origin-relative; the adopted address on native.
final serverBaseUrlProvider = Provider<String>(
  (ref) => kIsWeb ? '' : (ref.watch(serverAddressProvider) ?? ''),
);

/// Whether this client knows which server it talks to. Web always does
/// (its own origin); native needs an adopted address. Everything that
/// probes the server pre-auth gates on this, so Riverpod's retry
/// ladder never hammers a localhost nobody chose.
final serverConfiguredProvider = Provider<bool>(
  (ref) => kIsWeb || ref.watch(serverAddressProvider) != null,
);

/// Where a browser's session holds the API transport while it is in
/// doubt; bound by the sync binder there, and by nothing natively.
final sessionGateProvider = Provider<SessionGate>((_) => SessionGate());

/// The one API client: the transport and the credentials every repository
/// view sends through, and what the session's own road calls (the sign-in
/// routes, the session reads, the revoke a sign-out owes), which no one
/// account's view carries. Tests override this with a fake.
///
/// The transport carries the font-warmup interceptor: every response is
/// where library metadata first arrives, so the deferred script faces
/// (the deferred scripts) start loading before any screen lays the
/// text out, with no per-screen wiring to forget. It carries the session
/// gate too, ahead of the client's own credentials, so a request it held
/// goes with the credentials of the session that answered. Rebuilt
/// whenever the server address moves; everything downstream watches this
/// and cascades.
final apiClientProvider = Provider<WaxDeckRepository>((ref) {
  final dio = Dio()
    ..interceptors.addAll([
      FontWarmupInterceptor(),
      SessionGateInterceptor(ref.watch(sessionGateProvider)),
    ]);
  final adapter = ref.watch(httpAdapterProvider);
  if (adapter != null) dio.httpClientAdapter = adapter;
  // A rebuild (the server address moved) replaces the transport; the
  // old one's socket pool goes with it instead of lingering. An injected
  // adapter is its owner's, and the next build uses it again.
  if (adapter == null) ref.onDispose(dio.close);
  return WaxDeckClient(baseUrl: ref.watch(serverBaseUrlProvider), dio: dio);
});

/// The repository signed-in code reads: the client as the signed-in
/// account's view, so every call made through it carries that account, and
/// what work that outlives the account sends through it (a loop carried on
/// past a swap, a write queued behind a slow one) is refused unsent once
/// the client holds another. Signed out, the client itself; a repository
/// that lends no account's credentials (a test's fake) as it is.
final repositoryProvider = Provider<WaxDeckRepository>((ref) {
  final client = ref.watch(apiClientProvider);
  if (client case final AccountCredentials credentials) {
    final account = ref.watch(signedInAccountProvider);
    if (account != null) return credentials.forAccount(account);
  }
  return client;
});

/// What the API transport sends through: null is Dio's own, which every
/// build uses. A test answers here to run the real client over a fake
/// server.
final httpAdapterProvider = Provider<HttpClientAdapter?>((_) => null);

/// Where the bearer token persists between launches. Web builds keep
/// nothing: the HttpOnly session cookie is the credential there.
final credentialStoreProvider = Provider<CredentialStorePort>(
  (ref) => kIsWeb ? InMemoryCredentialStore() : const SecureCredentialStore(),
);

/// Browser opening, wrapped so widget code never touches url_launcher.
final urlOpenerProvider = Provider<UrlOpenerPort>(
  (ref) => const LauncherUrlOpener(),
);

/// What this device's connection costs, wrapped so widget code never
/// touches connectivity_plus. Read by the two wifi-only settings.
final connectivityProvider = Provider<ConnectivityPort>(
  // No platform channel answers under flutter test, and a stream the
  // plugin cannot open reports an error into the test.
  (ref) =>
      inFlutterTest ? const UnmeteredConnectivity() : createConnectivityPort(),
);

/// Whether this is a machine somebody walks away from.
///
/// A desktop build and nothing else: not web, whose tab is not a room's
/// stereo and whose window the app does not own, and not a phone, which
/// locks its own screen. A provider rather than a bare check because it
/// is a fact about the platform that surfaces branch on, and a test has
/// to be able to say which platform it is standing on - the harness pins
/// the target platform to Android, and resetting that global is checked
/// for. Same shape and same reason as `localVolumeAvailableProvider`,
/// which asks a different question about the same set.
final desktopProvider = Provider<bool>(
  (ref) =>
      !kIsWeb &&
      (defaultTargetPlatform == TargetPlatform.linux ||
          defaultTargetPlatform == TargetPlatform.windows),
);

/// Whether this device rides a mobile OS, where the connection in use
/// can be metered and is worth asking about separately. A provider for
/// the same reason [desktopProvider] is: tests stand on a pinned
/// platform.
final mobileProvider = Provider<bool>(
  (ref) =>
      !kIsWeb &&
      (defaultTargetPlatform == TargetPlatform.android ||
          defaultTargetPlatform == TargetPlatform.iOS),
);

/// Whether the keys and the mouse button that mean back are the app's to
/// bind: a native build on Linux, Windows or macOS. On the web they are the
/// browser's, which already steps its own history; a phone has the system
/// back and the arrow. Wider than [desktopProvider], which is the set the
/// app owns a window on. A provider for the same reason: a test says which
/// machine it is standing on.
final desktopBackProvider = Provider<bool>(
  (ref) =>
      !kIsWeb &&
      (defaultTargetPlatform == TargetPlatform.linux ||
          defaultTargetPlatform == TargetPlatform.windows ||
          defaultTargetPlatform == TargetPlatform.macOS),
);

/// Incoming deep links, wrapped so widget code never touches app_links.
final deepLinkProvider = Provider<DeepLinkPort>((ref) => AppLinksDeepLinks());

/// Share-sheet payloads, wrapped so widget code never touches the
/// platform channel. Inert everywhere but Android.
final shareIntakeProvider = Provider<ShareIntakePort>(
  (ref) => createShareIntakePort(),
);

/// The OIDC client flow with its platform ports plugged in.
final oidcFlowProvider = Provider<OidcLoginFlow>(
  (ref) => OidcLoginFlow(
    repository: ref.watch(apiClientProvider),
    urlOpener: ref.watch(urlOpenerProvider),
    deepLinks: ref.watch(deepLinkProvider),
    bindLoopbackReceiver: bindLoopbackReceiver,
  ),
);

/// The wall clock for whatever is judged by elapsed time (the sleep
/// countdown, how long ago a failure was), so tests can drive it in step
/// with their fake timers.
final wallClockProvider = Provider<DateTime Function()>((_) => DateTime.now);

/// A clock that only moves forward, as the time since an arbitrary start,
/// for a span measured on this device alone (how long since a read): unlike
/// [wallClockProvider], setting the device's clock does not move it. Tests
/// drive it in step with their fake timers.
final monotonicClockProvider = Provider<Duration Function()>(
  (_) =>
      () => _sinceStart.elapsed,
);

final _sinceStart = Stopwatch()..start();

/// The one audio engine. Tests override this with a [FakeEngine].
///
/// It plays on two players, which is what a silence or a crossfade between
/// two items takes. In a browser those are wrapped so a music queue can play
/// as one server-rendered stream, which is the only way a browser joins two
/// tracks to the sample or fades between them; the wrapper is inert until
/// something asks it for a timeline.
final audioEngineProvider = Provider<AudioEnginePort>((ref) {
  final engine = createWebGaplessEngine(DeckedEngine());
  ref.onDispose(engine.dispose);
  return engine;
});

/// Makes a player for a few seconds beside [audioEngineProvider]'s, which
/// keeps its item. Whoever makes one disposes it.
final sideEngineProvider = Provider<AudioEnginePort Function()>(
  (_) => JustAudioEngine.new,
);

/// The app's handle on the OS media session's extra control.
///
/// Bound by `initMediaSession` where the platform registers one, and a
/// no-op everywhere else, so a caller raising a control never has to
/// ask which platform it is on.
final mediaSessionProvider = Provider<MediaSessionHandle>(
  (ref) => MediaSessionHandle(),
);

/// Whether new playback is refused because the signed-in account is on
/// its way out: from the first step of its cleanup until the next account
/// is adopted. Its screens stay up while the cleanup runs, and a play
/// started there would outlive it, queued and saved, for whoever signs in
/// next.
final playbackHeldProvider = NotifierProvider<PlaybackHold, bool>(
  PlaybackHold.new,
);

class PlaybackHold extends Notifier<bool> {
  @override
  bool build() => false;

  void hold() => state = true;

  void release() => state = false;
}

/// Client identifier reported with listen sessions.
String get listenClientId {
  if (kIsWeb) return 'waxdeck-flutter-web';
  return switch (defaultTargetPlatform) {
    TargetPlatform.android => 'waxdeck-flutter-android',
    TargetPlatform.linux => 'waxdeck-flutter-linux',
    TargetPlatform.windows => 'waxdeck-flutter-windows',
    // Nothing else builds; the arm keeps the switch total.
    _ => 'waxdeck-flutter',
  };
}

/// Device-list label sent with native logins. Null on web, where the
/// server labels the session from the user agent instead.
String? get waxDeckDeviceName {
  if (kIsWeb) return null;
  return switch (defaultTargetPlatform) {
    TargetPlatform.android => 'WaxDeck Android',
    TargetPlatform.linux => 'WaxDeck Linux',
    TargetPlatform.windows => 'WaxDeck Windows',
    _ => 'WaxDeck',
  };
}
