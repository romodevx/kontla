import 'dart:io';
import 'dart:typed_data';
import 'dart:ui';

import 'package:flutter/rendering.dart';
import 'package:flutter/widgets.dart';
import 'package:flutter_test/flutter_test.dart';

/// Store-asset mode: with `STORE_ASSETS=1` the golden tests draw their
/// screens at a store device's size and pixel ratio and write each image to
/// [outputDir] instead of comparing it (`store-assets/build.sh`).
///
/// `STORE_DEVICE` picks the device: `phone` (default, 390×844 at 3×) or
/// `ipad` (1032×1376 at 2×, the 13" iPad).
class StoreCapture {
  /// Creates a capture mode for one device.
  const new({
    required this.device,
    required this.logicalSize,
    required this.pixelRatio,
    required this.outputDir,
  });

  /// The mode [environment] asks for, or null outside store-asset mode.
  static StoreCapture? fromEnvironment(Map<String, String> environment) {
    if (environment['STORE_ASSETS'] != '1') return null;
    final device = environment['STORE_DEVICE'] ?? 'phone';
    final root = environment['STORE_OUTPUT'] ?? '../store-assets/_build/raw';
    return switch (device) {
      'phone' => StoreCapture(
        device: device,
        logicalSize: const Size(390, 844),
        pixelRatio: 3,
        outputDir: '$root/$device',
      ),
      'ipad' => StoreCapture(
        device: device,
        logicalSize: const Size(1032, 1376),
        pixelRatio: 2,
        outputDir: '$root/$device',
      ),
      _ => throw ArgumentError.value(device, 'STORE_DEVICE', 'phone or ipad'),
    };
  }

  /// `phone` or `ipad`.
  final String device;

  /// The screen's size in logical pixels.
  final Size logicalSize;

  /// Physical pixels per logical pixel.
  final double pixelRatio;

  /// Where the images are written.
  final String outputDir;
}

/// Encloses the whole app in store-asset mode; [StoreWritingComparator]
/// draws it at full resolution (a golden's own capture is logical-size).
final GlobalKey storeBoundaryKey = GlobalKey(debugLabel: 'store');

/// The store-asset mode of this test run, null in a normal run.
final StoreCapture? storeCapture = StoreCapture.fromEnvironment(
  Platform.environment,
);

/// A golden comparator that writes every image under
/// [StoreCapture.outputDir] (named after its golden file) and never fails.
class StoreWritingComparator extends GoldenFileComparator {
  /// Creates the comparator for [capture].
  new(this.capture);

  /// The device the images are drawn for.
  final StoreCapture capture;

  @override
  Future<bool> compare(Uint8List imageBytes, Uri golden) async {
    final boundary =
        storeBoundaryKey.currentContext!.findRenderObject()!
            as RenderRepaintBoundary;
    final image = await boundary.toImage(pixelRatio: capture.pixelRatio);
    final png = await image.toByteData(format: ImageByteFormat.png);
    image.dispose();
    final name = golden.pathSegments.last;
    final file = File('${capture.outputDir}/$name');
    await file.parent.create(recursive: true);
    await file.writeAsBytes(png!.buffer.asUint8List());
    return true;
  }

  @override
  Future<void> update(Uri golden, Uint8List imageBytes) =>
      compare(imageBytes, golden);
}
