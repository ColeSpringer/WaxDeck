import 'package:web/web.dart' as web;

/// Whether the page is cross-origin isolated, which a browser grants only
/// to a secure context (https or localhost) that the server's isolation
/// headers reach, and which the wasm renderer needs to raster on threads.
bool readCrossOriginIsolated() => web.window.crossOriginIsolated;
