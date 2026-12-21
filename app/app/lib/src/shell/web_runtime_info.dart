import 'package:flutter/foundation.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import 'web_runtime/web_runtime.dart';

/// Which web runtime the page got, for a report about a slow page.
///
/// [web] is false off the web. [wasm] is the dart2wasm build with the
/// skwasm renderer, otherwise the JavaScript build runs CanvasKit.
/// [threads] is whether the page is cross-origin isolated, and only
/// the wasm build uses it.
class WebRuntimeInfo {
  const WebRuntimeInfo({
    required this.web,
    this.wasm = false,
    this.threads = false,
  });

  final bool web;
  final bool wasm;
  final bool threads;
}

/// Read once from the compile-time build and the window. A test overrides it.
final webRuntimeInfoProvider = Provider<WebRuntimeInfo>(
  (ref) => WebRuntimeInfo(
    web: kIsWeb,
    wasm: kIsWasm,
    threads: kIsWeb && readCrossOriginIsolated(),
  ),
);
