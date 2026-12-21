import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/settings/about_screen.dart';
import 'package:waxdeck/src/shell/web_runtime_info.dart';

import 'app_host.dart';

Future<void> _about(WidgetTester tester, WebRuntimeInfo? runtime) async {
  await pumpApp(
    tester,
    const AboutScreen(),
    container: appContainer(
      extra: [
        if (runtime != null) webRuntimeInfoProvider.overrideWithValue(runtime),
      ],
    ),
  );
}

void main() {
  testWidgets('the wasm build with threads says so', (tester) async {
    await _about(
      tester,
      const WebRuntimeInfo(web: true, wasm: true, threads: true),
    );
    expect(find.text('Renderer'), findsOneWidget);
    expect(find.text('WebAssembly build (skwasm)'), findsOneWidget);
    expect(find.text('Threads'), findsOneWidget);
    expect(find.text('On'), findsOneWidget);
  });

  testWidgets('the wasm build without isolation says why threads are off', (
    tester,
  ) async {
    await _about(tester, const WebRuntimeInfo(web: true, wasm: true));
    expect(find.text('WebAssembly build (skwasm)'), findsOneWidget);
    expect(find.textContaining('not cross-origin isolated'), findsOneWidget);
    expect(find.textContaining('https or localhost'), findsOneWidget);
  });

  testWidgets('the JavaScript build names CanvasKit and has no threads row', (
    tester,
  ) async {
    await _about(tester, const WebRuntimeInfo(web: true));
    expect(find.text('JavaScript build (CanvasKit)'), findsOneWidget);
    expect(find.text('Threads'), findsNothing);
  });

  testWidgets('off the web neither row shows', (tester) async {
    await _about(tester, null);
    expect(find.text('Renderer'), findsNothing);
    expect(find.text('Threads'), findsNothing);
  });
}
