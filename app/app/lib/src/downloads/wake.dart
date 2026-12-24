import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

const _channel = MethodChannel('waxdeck/wake');

/// Whether the platform freezes an app in the background that moves nothing,
/// timers and all, as only Android does.
bool get _freezes => !kIsWeb && defaultTargetPlatform == TargetPlatform.android;

/// Has the platform run the app for a moment for [what], once [wait] is over
/// and there is a connection, and say so to [onAppWoken].
void wakeApp(WakeFor what, Duration wait) {
  if (!_freezes) return;
  unawaited(
    _channel
        .invokeMethod<void>('after', {
          'for': what.name,
          'seconds': wait.inSeconds,
        })
        // Without it the app waits to be opened, as it would have.
        .then((_) {}, onError: (Object _) {}),
  );
}

/// Calls [woken] each time the platform runs the app as [wakeApp] asked, and
/// has it do so until that completes.
void onAppWoken(Future<void> Function(WakeFor what) woken) {
  if (!_freezes) return;
  _channel.setMethodCallHandler((call) async {
    if (call.method != 'woke') return;
    await woken(WakeFor.values.byName(call.arguments as String));
  });
}
