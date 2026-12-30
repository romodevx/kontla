import 'package:flutter/widgets.dart';
import 'package:flutter_test/flutter_test.dart';

import 'store_capture.dart';

void main() {
  group('StoreCapture.fromEnvironment', () {
    test('is off unless STORE_ASSETS=1', () {
      expect(StoreCapture.fromEnvironment(const {}), isNull);
      expect(
        StoreCapture.fromEnvironment(const {'STORE_ASSETS': '0'}),
        isNull,
      );
    });

    test('draws a 6.1" iPhone at 3× into the default folder', () {
      final capture = StoreCapture.fromEnvironment(const {
        'STORE_ASSETS': '1',
      })!;

      expect(capture.logicalSize, const Size(390, 844));
      expect(capture.pixelRatio, 3);
      expect(capture.outputDir, '../store-assets/_build/raw/phone');
    });

    test('writes under STORE_OUTPUT when given', () {
      final capture = StoreCapture.fromEnvironment(const {
        'STORE_ASSETS': '1',
        'STORE_OUTPUT': '/tmp/out',
      })!;

      expect(capture.outputDir, '/tmp/out/phone');
    });

    test('rejects devices it cannot draw', () {
      expect(
        () => StoreCapture.fromEnvironment(const {
          'STORE_ASSETS': '1',
          'STORE_DEVICE': 'ipad',
        }),
        throwsArgumentError,
      );
    });
  });
}
