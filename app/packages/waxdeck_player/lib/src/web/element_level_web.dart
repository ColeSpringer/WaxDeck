/// Browser variant, asked of an element.
library;

import 'dart:async';
import 'dart:js_interop';

import 'package:web/web.dart' as web;

/// Whether an audio element keeps the level it is set to.
///
/// On an iPhone only the device's own buttons set one. Safari there takes the
/// level a page writes, reads it back, and puts the old one back a task later
/// without a word, so a read straight after the write says nothing. Where the
/// level is kept the element says it changed, and that is waited for.
FutureOr<bool> elementKeepsLevel([web.HTMLAudioElement? element]) async {
  const level = 0.5;
  final audio =
      element ?? web.document.createElement('audio') as web.HTMLAudioElement;
  final said = Completer<void>();
  final onChange = ((web.Event _) {
    if (!said.isCompleted) said.complete();
  }).toJS;
  audio.addEventListener('volumechange', onChange);
  audio.volume = level;
  await said.future.timeout(const Duration(seconds: 1), onTimeout: () {});
  audio.removeEventListener('volumechange', onChange);
  return audio.volume == level;
}
