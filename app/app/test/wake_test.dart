import 'dart:async';
import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:waxdeck/src/downloads/wake.dart';
import 'package:waxdeck_data/waxdeck_data.dart';

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  const channel = MethodChannel('waxdeck/wake');
  final messenger =
      TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
  final calls = <MethodCall>[];

  setUp(() {
    calls.clear();
    messenger.setMockMethodCallHandler(channel, (call) async {
      calls.add(call);
      return null;
    });
    addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
    addTearDown(() => debugDefaultTargetPlatformOverride = null);
  });

  test('Android is told what for, and how long', () async {
    debugDefaultTargetPlatformOverride = TargetPlatform.android;

    wakeApp(WakeFor.retry, const Duration(seconds: 8));
    wakeApp(WakeFor.wifi, Duration.zero);
    await pumpEventQueue();

    expect(calls.map((call) => call.method), everyElement('after'));
    expect(calls.map((call) => call.arguments), [
      {'for': 'retry', 'seconds': 8},
      {'for': 'wifi', 'seconds': 0},
    ]);
  });

  test('and says when it has run the app again, and hears when the app is '
      'through', () async {
    debugDefaultTargetPlatformOverride = TargetPlatform.android;
    final woken = <WakeFor>[];
    final work = Completer<void>();
    onAppWoken((what) {
      woken.add(what);
      return work.future;
    });
    addTearDown(() => channel.setMethodCallHandler(null));

    var answers = 0;
    for (final what in WakeFor.values) {
      unawaited(
        messenger.handlePlatformMessage(
          channel.name,
          channel.codec.encodeMethodCall(MethodCall('woke', what.name)),
          (_) => answers++,
        ),
      );
    }
    await pumpEventQueue();
    expect(woken, WakeFor.values);
    expect(answers, 0);

    work.complete();
    await pumpEventQueue();
    expect(answers, WakeFor.values.length);
  });

  test("Android knows each by the app's own name for it", () {
    final kotlin = File(
      'android/app/src/main/kotlin/com/colespringer/waxdeck/Wake.kt',
    ).readAsStringSync();
    final names = WakeFor.values.map((what) => '"${what.name}"').join(', ');
    expect(kotlin, contains('KINDS = listOf($names)'));
  });

  test('a desktop, which freezes nothing, is not', () async {
    debugDefaultTargetPlatformOverride = TargetPlatform.linux;

    wakeApp(WakeFor.retry, Duration.zero);
    await pumpEventQueue();

    expect(calls, isEmpty);
  });

  test('a build that cannot leaves the wait as it was', () async {
    debugDefaultTargetPlatformOverride = TargetPlatform.android;
    messenger.setMockMethodCallHandler(channel, null);

    wakeApp(WakeFor.retry, Duration.zero);
    await pumpEventQueue();
  });
}
