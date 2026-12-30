import 'package:cupertino_ui/cupertino_ui.dart'
    show CupertinoPageTransitionsBuilder;
import 'package:flutter/foundation.dart' show kIsWeb;
import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import '../fonts/wax_fonts.dart';
import '../tokens/colors.dart';
import '../tokens/density.dart';
import '../tokens/radii.dart';
import '../tokens/spacing.dart';
import '../tokens/typography.dart';
import 'scroll_lane.dart';
import 'wax_layout.dart';

/// Which of the three themes to build.
enum WaxThemeVariant {
  dark,
  light,

  /// True black for OLED panels: a substitution variant of dark, not a
  /// third hand-maintained palette.
  oled;

  WaxColors get colors => switch (this) {
    WaxThemeVariant.dark => WaxColors.dark,
    WaxThemeVariant.light => WaxColors.light,
    WaxThemeVariant.oled => WaxColors.oled,
  };

  Brightness get brightness =>
      this == WaxThemeVariant.light ? Brightness.light : Brightness.dark;
}

/// What the platform draws its own bars in, for one theme.
///
/// Android forces edge-to-edge, so the status-bar band is the app's
/// canvas with the system's glyphs over it; left unsaid, those glyphs are
/// whatever the framework last decided, which on a dark app under a light
/// system is dark-on-dark. Transparent bands rather than tinted ones,
/// because the content behind them is already the page.
///
/// `statusBarBrightness` is iOS's spelling and takes the *background's*
/// brightness; `statusBarIconBrightness` is Android's and takes the
/// icons'. They are opposites on purpose.
SystemUiOverlayStyle waxOverlayStyle(WaxThemeVariant variant) {
  final light = variant.brightness == Brightness.light;
  return SystemUiOverlayStyle(
    statusBarColor: Colors.transparent,
    statusBarBrightness: variant.brightness,
    statusBarIconBrightness: light ? Brightness.dark : Brightness.light,
    systemNavigationBarColor: Colors.transparent,
    systemNavigationBarIconBrightness: light
        ? Brightness.dark
        : Brightness.light,
  );
}

/// Builds the app theme from the tokens.
///
/// Material still renders the primitives underneath WaxDeck's components,
/// so the token set is mapped onto [ColorScheme] and the component themes
/// as well as onto the [WaxColors] and [WaxLayout] extensions. A stray
/// Material widget then inherits the house look instead of Roboto on
/// purple, and the components on top read their tokens directly.
ThemeData buildWaxTheme({
  WaxThemeVariant variant = WaxThemeVariant.dark,
  WaxDensity density = WaxDensity.comfortable,
  bool artworkGlow = true,
  WaxCaptionMode captions = WaxCaptionMode.always,
  bool web = kIsWeb,
}) {
  // Glow strength is a token, so turning it off is zeroing the token
  // rather than a parameter threaded through the backdrop and every
  // caller of it. Light already ships at zero, which makes the off state
  // a rendering that has always been drawn rather than a new one.
  final colors = artworkGlow
      ? variant.colors
      : variant.colors.copyWith(glowOpacity: 0);
  final layout = WaxLayout.forDensity(density, captions: captions);
  final text = WaxType.textTheme(colors.textPrimary, colors.textSecondary);

  final scheme = ColorScheme(
    brightness: variant.brightness,
    primary: colors.accent,
    onPrimary: colors.onAccent,
    primaryContainer: colors.accentContainer,
    onPrimaryContainer: colors.onAccentContainer,
    secondary: colors.accent,
    onSecondary: colors.onAccent,
    secondaryContainer: colors.accentContainer,
    onSecondaryContainer: colors.onAccentContainer,
    tertiary: colors.podcasts.hue,
    onTertiary: colors.onAccent,
    tertiaryContainer: colors.podcasts.container,
    onTertiaryContainer: colors.podcasts.onContainer,
    error: colors.error,
    onError: colors.onError,
    errorContainer: colors.error.withValues(alpha: 0.16),
    onErrorContainer: colors.error,
    surface: colors.canvas,
    onSurface: colors.textPrimary,
    surfaceContainerLowest: colors.canvas,
    surfaceContainerLow: colors.surface1,
    surfaceContainer: colors.surface1,
    surfaceContainerHigh: colors.surface2,
    surfaceContainerHighest: colors.surface3,
    onSurfaceVariant: colors.textSecondary,
    outline: colors.outline,
    outlineVariant: colors.hairline,
    shadow: const Color(0xFF000000),
    scrim: colors.scrim,
    inverseSurface: colors.textPrimary,
    onInverseSurface: colors.canvas,
    inversePrimary: colors.accentContainer,
  );

  return ThemeData(
    useMaterial3: true,
    brightness: variant.brightness,
    colorScheme: scheme,
    scaffoldBackgroundColor: colors.canvas,
    canvasColor: colors.canvas,
    dividerColor: colors.hairline,
    textTheme: text,
    primaryTextTheme: text,
    // The floor for any text style that names no family of its own.
    // Without it, web text asks Google's CDN for Roboto and non-Latin
    // metadata asks for a script face, which a LAN-only instance cannot
    // answer. The tokens above name their own faces and win the merge,
    // so this never flattens Archivo or the mono readout voice.
    fontFamily: WaxFonts.uiQualified,
    fontFamilyFallback: WaxFonts.fallbacksQualified,
    extensions: <ThemeExtension<dynamic>>[colors, layout],
    // Density is WaxDeck's own setting; Material's visual density stays
    // standard so its metrics do not compound with ours.
    visualDensity: VisualDensity.standard,
    splashFactory: InkSparkle.splashFactory,
    iconTheme: IconThemeData(color: colors.textSecondary, size: 20),
    primaryIconTheme: IconThemeData(color: colors.textPrimary, size: 20),
    appBarTheme: AppBarTheme(
      backgroundColor: colors.canvas,
      surfaceTintColor: Colors.transparent,
      foregroundColor: colors.textPrimary,
      elevation: 0,
      scrolledUnderElevation: 0,
      centerTitle: false,
      titleTextStyle: WaxType.titleScreen.copyWith(color: colors.textPrimary),
      iconTheme: IconThemeData(color: colors.textPrimary, size: 22),
      systemOverlayStyle: waxOverlayStyle(variant),
    ),
    cardTheme: CardThemeData(
      color: colors.surface1,
      surfaceTintColor: Colors.transparent,
      elevation: 0,
      margin: EdgeInsets.zero,
      shape: const RoundedRectangleBorder(borderRadius: WaxRadius.card),
    ),
    dialogTheme: DialogThemeData(
      backgroundColor: colors.surface3,
      surfaceTintColor: Colors.transparent,
      shape: const RoundedRectangleBorder(borderRadius: WaxRadius.sheet),
      titleTextStyle: WaxType.headline.copyWith(color: colors.textPrimary),
      contentTextStyle: WaxType.body.copyWith(color: colors.textSecondary),
    ),
    bottomSheetTheme: BottomSheetThemeData(
      backgroundColor: colors.surface2,
      surfaceTintColor: Colors.transparent,
      modalBarrierColor: colors.scrim,
      shape: const RoundedRectangleBorder(borderRadius: WaxRadius.sheetTop),
      showDragHandle: true,
      dragHandleColor: colors.textTertiary,
    ),
    popupMenuTheme: PopupMenuThemeData(
      color: colors.surface2,
      surfaceTintColor: Colors.transparent,
      shape: const RoundedRectangleBorder(borderRadius: WaxRadius.card),
      textStyle: WaxType.body.copyWith(color: colors.textPrimary),
    ),
    menuTheme: MenuThemeData(
      style: MenuStyle(
        backgroundColor: WidgetStatePropertyAll<Color>(colors.surface2),
        surfaceTintColor: const WidgetStatePropertyAll<Color>(
          Colors.transparent,
        ),
        shape: const WidgetStatePropertyAll<OutlinedBorder>(
          RoundedRectangleBorder(borderRadius: WaxRadius.card),
        ),
      ),
    ),
    tooltipTheme: TooltipThemeData(
      decoration: BoxDecoration(
        color: colors.surface3,
        borderRadius: WaxRadius.chip,
        border: Border.all(color: colors.hairline),
      ),
      textStyle: WaxType.caption.copyWith(color: colors.textPrimary),
      waitDuration: const Duration(milliseconds: 400),
    ),
    dividerTheme: DividerThemeData(
      color: colors.hairline,
      space: 1,
      thickness: layout.hairlineWidth,
    ),
    listTileTheme: ListTileThemeData(
      iconColor: colors.textSecondary,
      textColor: colors.textPrimary,
      titleTextStyle: WaxType.titleItem.copyWith(color: colors.textPrimary),
      subtitleTextStyle: WaxType.caption.copyWith(color: colors.textSecondary),
      shape: const RoundedRectangleBorder(borderRadius: WaxRadius.thumb),
    ),
    chipTheme: ChipThemeData(
      backgroundColor: colors.surface2,
      selectedColor: colors.accentContainer,
      disabledColor: colors.surface2,
      labelStyle: WaxType.label.copyWith(color: colors.textPrimary),
      secondaryLabelStyle: WaxType.label.copyWith(
        color: colors.onAccentContainer,
      ),
      side: BorderSide(color: colors.hairline),
      shape: const RoundedRectangleBorder(borderRadius: WaxRadius.chip),
      padding: const EdgeInsets.symmetric(
        horizontal: WaxSpace.s8,
        vertical: WaxSpace.s4,
      ),
    ),
    sliderTheme: SliderThemeData(
      activeTrackColor: colors.accent,
      inactiveTrackColor: colors.hairline,
      thumbColor: colors.accent,
      overlayColor: colors.accent.withValues(alpha: 0.12),
      trackHeight: 4,
    ),
    progressIndicatorTheme: ProgressIndicatorThemeData(
      color: colors.accent,
      linearTrackColor: colors.hairline,
      circularTrackColor: colors.hairline,
    ),
    switchTheme: SwitchThemeData(
      thumbColor: WidgetStateProperty.resolveWith(
        (states) => states.contains(WidgetState.selected)
            ? colors.onAccent
            : colors.textSecondary,
      ),
      trackColor: WidgetStateProperty.resolveWith(
        (states) => states.contains(WidgetState.selected)
            ? colors.accent
            : colors.surface3,
      ),
      trackOutlineColor: WidgetStatePropertyAll<Color>(colors.outline),
    ),
    checkboxTheme: CheckboxThemeData(
      fillColor: WidgetStateProperty.resolveWith(
        (states) => states.contains(WidgetState.selected)
            ? colors.accent
            : Colors.transparent,
      ),
      checkColor: WidgetStatePropertyAll<Color>(colors.onAccent),
      side: BorderSide(color: colors.outline, width: 1.5),
      shape: const RoundedRectangleBorder(
        borderRadius: BorderRadius.all(Radius.circular(4)),
      ),
    ),
    radioTheme: RadioThemeData(
      fillColor: WidgetStateProperty.resolveWith(
        (states) => states.contains(WidgetState.selected)
            ? colors.accent
            : colors.outline,
      ),
    ),
    inputDecorationTheme: InputDecorationTheme(
      filled: true,
      fillColor: colors.surface2,
      hintStyle: WaxType.body.copyWith(color: colors.textTertiary),
      labelStyle: WaxType.label.copyWith(color: colors.textSecondary),
      contentPadding: const EdgeInsets.symmetric(
        horizontal: WaxSpace.s12,
        vertical: WaxSpace.s12,
      ),
      border: OutlineInputBorder(
        borderRadius: WaxRadius.thumb,
        borderSide: BorderSide(color: colors.outline),
      ),
      enabledBorder: OutlineInputBorder(
        borderRadius: WaxRadius.thumb,
        borderSide: BorderSide(color: colors.outline),
      ),
      focusedBorder: OutlineInputBorder(
        borderRadius: WaxRadius.thumb,
        borderSide: BorderSide(color: colors.accent, width: 2),
      ),
      errorBorder: OutlineInputBorder(
        borderRadius: WaxRadius.thumb,
        borderSide: BorderSide(color: colors.error),
      ),
    ),
    scrollbarTheme: ScrollbarThemeData(
      thumbColor: WidgetStatePropertyAll<Color>(
        colors.textTertiary.withValues(alpha: 0.5),
      ),
      radius: const Radius.circular(WaxRadius.r6),
      thickness: const WidgetStatePropertyAll<double>(WaxScrollLane.thickness),
      crossAxisMargin: WaxScrollLane.margin,
    ),
    textSelectionTheme: TextSelectionThemeData(
      cursorColor: colors.accent,
      selectionColor: colors.accent.withValues(alpha: 0.32),
      selectionHandleColor: colors.accent,
    ),
    pageTransitionsTheme: web
        ? const PageTransitionsTheme(
            builders: <TargetPlatform, PageTransitionsBuilder>{
              TargetPlatform.android: _WebFadePageTransitionsBuilder(),
              TargetPlatform.iOS: CupertinoPageTransitionsBuilder(),
              TargetPlatform.linux: _WebFadePageTransitionsBuilder(),
              TargetPlatform.macOS: _WebFadePageTransitionsBuilder(),
              TargetPlatform.windows: _WebFadePageTransitionsBuilder(),
            },
          )
        : const PageTransitionsTheme(
            builders: <TargetPlatform, PageTransitionsBuilder>{
              TargetPlatform.android: FadeForwardsPageTransitionsBuilder(),
              TargetPlatform.iOS: CupertinoPageTransitionsBuilder(),
              TargetPlatform.linux: FadeForwardsPageTransitionsBuilder(),
              TargetPlatform.macOS: CupertinoPageTransitionsBuilder(),
              TargetPlatform.windows: FadeForwardsPageTransitionsBuilder(),
            },
          ),
  );
}

/// The web page transition on every platform but iOS: the incoming page
/// fades in over the outgoing one, which stays as it is, and a pop fades the
/// leaving page out over the one it reveals. The web cannot snapshot a page,
/// so a transition that animates both pages re-rasters two live trees under
/// opacity every frame. iOS (iPadOS included) keeps Cupertino's slide, which
/// uses no opacity layers and is the edge-swipe back gesture of an installed
/// home-screen app.
class _WebFadePageTransitionsBuilder extends PageTransitionsBuilder {
  const _WebFadePageTransitionsBuilder();

  @override
  Duration get transitionDuration => const Duration(milliseconds: 150);

  @override
  Widget buildTransitions<T>(
    PageRoute<T> route,
    BuildContext context,
    Animation<double> animation,
    Animation<double> secondaryAnimation,
    Widget child,
  ) => FadeTransition(
    opacity: animation.drive(CurveTween(curve: Curves.easeOut)),
    child: child,
  );
}
