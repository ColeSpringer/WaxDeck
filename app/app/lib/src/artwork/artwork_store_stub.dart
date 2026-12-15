/// The web build's artwork store.
///
/// Little to implement: the browser attaches the session cookie, its
/// HTTP cache holds the bytes (a versioned art URL for good, any other
/// revalidated), and there is no offline mode to pin for. What is left
/// is asking for the right size, which [NetworkArtworkStore] does.
library;

import 'package:waxdeck_data/waxdeck_data.dart';

import 'artwork_store.dart';
import 'pin_refresh.dart' show CoverVersions;

ArtworkStore createArtworkStore({
  required String baseUrl,
  required ArtworkPinStore pins,
  String? Function()? token,
  TransferGate pinGate = const OpenGate(),
  CoverVersions? coverVersions,
  required bool Function() reachable,
}) => NetworkArtworkStore(baseUrl: baseUrl, token: token);
