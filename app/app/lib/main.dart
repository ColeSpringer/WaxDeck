import 'package:flutter/widgets.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:waxdeck_player/waxdeck_player.dart';

import 'src/app.dart';
import 'src/artwork/artwork_providers.dart';
import 'src/auth/credential_store.dart';
import 'src/auth/server_address.dart';
import 'src/auto/media_session_init.dart';
import 'src/connectivity/connectivity_linux.dart';
import 'src/diagnostics/defect_log.dart';
import 'src/desktop/desktop_ports_io.dart'
    if (dart.library.js_interop) 'src/desktop/desktop_ports_stub.dart';
import 'src/providers.dart';
import 'src/shell/automation_semantics.dart';
import 'src/shell/semantics_placeholder/semantics_placeholder.dart';
import 'src/shell/url_strategy/url_strategy.dart';
import 'src/sync/refresh_pacing.dart';

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  // Before the router reads the launch location: the web build's
  // locations live in the path, so this has to be set before anything
  // parses one. No-op off the web.
  useWaxUrlStrategy();
  // Before anything can decode a cover: this app draws grids of them,
  // and the framework's defaults are sized for apps that draw a few.
  applyArtworkImageCacheBounds();
  // The e2e harness drives the web build through the semantics tree, so a
  // page it marks holds the tree from the first frame. Everywhere else the
  // tree waits for a screen reader to turn it on.
  holdSemanticsForAutomation();
  // Points just_audio at mpv on desktop and bounds its player release on the
  // web; no-op on mobile.
  ensureAudioEngineInitialized();
  // Before the downloader subscribes to connectivity; Linux only.
  installTolerantConnectivity();
  // Tells the window plugin the window exists, before anything asks it
  // to shrink; no-op off the desktops.
  ensureDesktopWindowInitialized();
  // The server address has to be known before the container exists:
  // apiClientProvider builds from it, and everything builds from the
  // client. Read from the credential store on native; a no-op null
  // on web, which talks to its own origin.
  final bootAddress = await resolveBootServerAddress(
    const SecureCredentialStore(),
  );
  // The media session and the app share one provider world, so the
  // Android Auto browse tree reads the same mirror the UI does. The
  // observer is the live fan-out's ledger of in-flight first builds; it
  // only works registered here, from the first element.
  final container = ProviderContainer(
    observers: [FirstBuildObserver()],
    overrides: [bootServerAddressProvider.overrideWithValue(bootAddress)],
  );
  // Before anything else can raise: the paged controllers rethrow the
  // defects they cannot handle on purpose, and until this is installed
  // there is nothing on the other end of that.
  installDefectHandlers(container);
  // In the app's language before the first frame, since a reader can reach
  // the web engine's placeholder during the boot screen. No-op off the web.
  labelSemanticsPlaceholder(container);
  await initMediaSession(container);
  runApp(
    UncontrolledProviderScope(container: container, child: const WaxDeckApp()),
  );
}
