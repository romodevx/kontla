@Tags(['store'])
library;

import 'dart:io';
import 'dart:ui' as ui;

import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:kontla/core/widgets/kontla_mark.dart';

import '../helpers/golden_harness.dart' show loadGoldenFonts;

/// Composes the store images from the raw app screens the golden tests wrote
/// in store-asset mode (`store-assets/build.sh` runs both steps). Skipped
/// unless `STORE_ASSETS=1`.

const String _build = '../store-assets/_build';

const Color _cobalt = Color(0xFF2340C8);
const Color _cobaltDeep = Color(0xFF1D37B4);
const Color _night = Color(0xFF0F1A3D);
const Color _primary100 = Color(0xFFDFE6FF);
const Color _splashLight = Color(0xFFF3F5FB);
const Color _splashDark = Color(0xFF0B1230);

/// One store screenshot: the raw golden it frames and its headline.
typedef _Shot = ({String file, String raw, String headline});

const List<_Shot> _shots = [
  (
    file: '01-inicio',
    raw: 'inicio_payable_light_x1_0',
    headline: 'Sabe cuánto pagarás de impuestos este mes',
  ),
  (
    file: '02-escanear-factura',
    raw: 'ai_review_light_x1_0',
    headline: 'Toma foto a tu factura y se llena sola',
  ),
  (
    file: '03-es-deducible',
    raw: 'ai_advice_grounded_light_x1_0',
    headline: 'Pregunta si un gasto es deducible',
  ),
  (
    file: '04-movimientos',
    raw: 'movements_todos_light_x1_0',
    headline: 'Tus ingresos y gastos en un solo lugar',
  ),
  (
    file: '05-como-se-calcula',
    raw: 'como_se_calcula_light_x1_0',
    headline: 'Mira de dónde sale cada peso',
  ),
  (
    file: '06-anual',
    raw: 'anual_light_x1_0',
    headline: 'Mira tus impuestos de todo el año',
  ),
];

/// A store screenshot size and how the device sits on it.
typedef _Target = ({
  String dir,
  String rawDevice,
  Size size,
  double headlineScale,
  double deviceWidth,
  double deviceTop,
  double cornerRadius,
});

const List<_Target> _targets = [
  (
    dir: 'apple/iphone-6.9',
    rawDevice: 'phone',
    size: Size(1320, 2868),
    headlineScale: 0.074,
    deviceWidth: 0.80,
    deviceTop: 0.19,
    cornerRadius: 0.12,
  ),
  (
    dir: 'apple/iphone-6.5',
    rawDevice: 'phone',
    size: Size(1284, 2778),
    headlineScale: 0.074,
    deviceWidth: 0.80,
    deviceTop: 0.19,
    cornerRadius: 0.12,
  ),
  (
    dir: 'apple/iphone-6.1',
    rawDevice: 'phone',
    size: Size(1206, 2622),
    headlineScale: 0.074,
    deviceWidth: 0.80,
    deviceTop: 0.19,
    cornerRadius: 0.12,
  ),
  (
    dir: 'apple/ipad-13',
    rawDevice: 'ipad',
    size: Size(2064, 2752),
    headlineScale: 0.052,
    deviceWidth: 0.82,
    deviceTop: 0.17,
    cornerRadius: 0.035,
  ),
  (
    dir: 'google-play/phone',
    rawDevice: 'phone',
    size: Size(1080, 1920),
    headlineScale: 0.068,
    deviceWidth: 0.70,
    deviceTop: 0.215,
    cornerRadius: 0.12,
  ),
];

void main() {
  final enabled = Platform.environment['STORE_ASSETS'] == '1';
  final skip = enabled ? false : 'set STORE_ASSETS=1 (store-assets/build.sh)';

  setUpAll(loadGoldenFonts);

  for (final target in _targets) {
    testWidgets('store screenshots: ${target.dir}', skip: skip != false, (
      tester,
    ) async {
      for (final shot in _shots) {
        final screen = await _load(
          tester,
          '$_build/raw/${target.rawDevice}/${shot.raw}.png',
        );
        await _render(
          tester,
          '$_build/out/${target.dir}/${shot.file}.png',
          target.size,
          _Screenshot(target: target, headline: shot.headline, screen: screen),
        );
      }
    });
  }

  testWidgets(
    'feature graphic, launch marks and splash previews',
    skip: skip != false,
    (tester) async {
      await _render(
        tester,
        '$_build/out/google-play/feature-graphic-1024x500.png',
        const Size(1024, 500),
        const _FeatureGraphic(),
      );
      for (final (brightness, suffix) in [
        (Brightness.light, ''),
        (Brightness.dark, '-dark'),
      ]) {
        for (final ratio in [1, 2, 3]) {
          final at = ratio == 1 ? '' : '@${ratio}x';
          await _render(
            tester,
            '$_build/launch/LaunchImage$suffix$at.png',
            const Size.square(96),
            _Mark(brightness: brightness, size: 96),
            pixelRatio: ratio.toDouble(),
          );
        }
        await _render(
          tester,
          '$_build/out/splash/preview${suffix.isEmpty ? '-light' : suffix}.png',
          const Size(393, 852),
          ColoredBox(
            color: brightness == Brightness.light ? _splashLight : _splashDark,
            child: Center(child: _Mark(brightness: brightness, size: 96)),
          ),
          pixelRatio: 3,
        );
      }
    },
  );
}

/// Decodes the PNG at [path].
Future<ui.Image> _load(WidgetTester tester, String path) async {
  final image = await tester.runAsync(() async {
    final bytes = await File(path).readAsBytes();
    final codec = await ui.instantiateImageCodec(bytes);
    return (await codec.getNextFrame()).image;
  });
  return image!;
}

/// Draws [child] at [size] logical pixels × [pixelRatio] and writes a PNG.
Future<void> _render(
  WidgetTester tester,
  String path,
  Size size,
  Widget child, {
  double pixelRatio = 1,
}) async {
  final key = GlobalKey();
  tester.view
    ..physicalSize = size * pixelRatio
    ..devicePixelRatio = pixelRatio;
  addTearDown(tester.view.reset);
  await tester.pumpWidget(
    Directionality(
      textDirection: TextDirection.ltr,
      child: MediaQuery(
        data: MediaQueryData(size: size, devicePixelRatio: pixelRatio),
        child: RepaintBoundary(key: key, child: child),
      ),
    ),
  );
  await tester.pump();
  final boundary =
      key.currentContext!.findRenderObject()! as RenderRepaintBoundary;
  await tester.runAsync(() async {
    final image = await boundary.toImage(pixelRatio: pixelRatio);
    final png = await image.toByteData(format: ui.ImageByteFormat.png);
    image.dispose();
    final file = File(path);
    await file.parent.create(recursive: true);
    await file.writeAsBytes(png!.buffer.asUint8List());
  });
}

/// The K on a transparent background, in the kit's color (light) or white
/// (dark) version.
class _Mark extends StatelessWidget {
  const new({required this.brightness, required this.size});

  final Brightness brightness;
  final double size;

  @override
  Widget build(BuildContext context) => Theme(
    data: ThemeData(brightness: brightness),
    child: KontlaMark(size: size),
  );
}

/// A large, low-contrast K silhouette: the fold of the logo as background.
class _FoldBackdrop extends CustomPainter {
  const new({required this.origin, required this.scale});

  final Offset origin;
  final double scale;

  @override
  void paint(Canvas canvas, Size size) {
    canvas.drawRect(Offset.zero & size, Paint()..color = _cobalt);
    final k = Path()
      ..moveTo(0, 81)
      ..lineTo(0, 22)
      ..quadraticBezierTo(0, 17, 5, 15)
      ..lineTo(35, 1)
      ..lineTo(35, 30)
      ..lineTo(65, 6)
      ..quadraticBezierTo(67, 5, 69, 5)
      ..lineTo(99, 5)
      ..lineTo(36, 57)
      ..lineTo(86, 75)
      ..lineTo(57, 99)
      ..close();
    canvas
      ..save()
      ..translate(origin.dx, origin.dy)
      ..scale(scale)
      ..drawPath(k, Paint()..color = _cobaltDeep)
      ..restore();
  }

  @override
  bool shouldRepaint(_FoldBackdrop oldDelegate) => false;
}

TextStyle _display(double size, {Color color = Colors.white}) => TextStyle(
  fontFamily: 'BricolageGrotesque',
  fontSize: size,
  height: 1.08,
  fontWeight: FontWeight.w700,
  fontVariations: const [FontVariation('wght', 700)],
  letterSpacing: -0.02 * size,
  color: color,
);

/// One store screenshot: headline over the brand background and the real
/// screen inside a device silhouette that bleeds off the bottom edge.
class _Screenshot extends StatelessWidget {
  const new({
    required this.target,
    required this.headline,
    required this.screen,
  });

  final _Target target;
  final String headline;
  final ui.Image screen;

  @override
  Widget build(BuildContext context) {
    final size = target.size;
    final w = size.width;
    final deviceW = w * target.deviceWidth;
    final bezel = w * 0.018;
    final screenW = deviceW - 2 * bezel;
    final screenH = screenW * screen.height / screen.width;
    final radius = deviceW * target.cornerRadius;
    final margin = w * 0.085;
    return CustomPaint(
      painter: _FoldBackdrop(
        origin: Offset(w * 0.30, size.height * 0.50),
        scale: w * 0.0115,
      ),
      child: Stack(
        children: [
          Positioned(
            left: margin,
            right: margin,
            top: size.height * 0.075,
            child: Text(
              headline,
              maxLines: 2,
              style: _display(w * target.headlineScale),
            ),
          ),
          Positioned(
            left: (w - deviceW) / 2,
            top: size.height * target.deviceTop,
            width: deviceW,
            height: screenH + 2 * bezel,
            child: DecoratedBox(
              decoration: BoxDecoration(
                color: _night,
                borderRadius: BorderRadius.circular(radius),
                boxShadow: [
                  BoxShadow(
                    color: const Color(0x55081040),
                    blurRadius: w * 0.05,
                    offset: Offset(0, w * 0.02),
                  ),
                ],
              ),
              child: Padding(
                padding: EdgeInsets.all(bezel),
                child: ClipRRect(
                  borderRadius: BorderRadius.circular(radius - bezel),
                  child: RawImage(
                    image: screen,
                    width: screenW,
                    height: screenH,
                    fit: BoxFit.fill,
                    filterQuality: FilterQuality.high,
                  ),
                ),
              ),
            ),
          ),
        ],
      ),
    );
  }
}

/// Google Play's feature graphic: the white K, the name and one line, kept
/// in the center where Play does not overlay its own controls.
class _FeatureGraphic extends StatelessWidget {
  const new();

  @override
  Widget build(BuildContext context) => CustomPaint(
    painter: const _FoldBackdrop(origin: Offset(640, 120), scale: 6.2),
    child: Center(
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              const _Mark(brightness: Brightness.dark, size: 120),
              const SizedBox(width: 22),
              Text('Kontla', style: _display(112)),
            ],
          ),
          const SizedBox(height: 18),
          Text(
            'Tus impuestos claros, cada mes',
            style: _display(40, color: _primary100).copyWith(
              fontWeight: FontWeight.w500,
              fontVariations: const [FontVariation('wght', 500)],
              letterSpacing: 0,
            ),
          ),
        ],
      ),
    ),
  );
}
