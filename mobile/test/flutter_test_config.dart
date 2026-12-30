import 'dart:async';

import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';

import 'helpers/store_capture.dart';

/// Runs before every test file: no test ever reaches the platform's
/// Keychain/Keystore. Each test starts with an empty secure store.
Future<void> testExecutable(FutureOr<void> Function() testMain) async {
  setUp(() => FlutterSecureStorage.setMockInitialValues({}));
  final store = storeCapture;
  if (store != null) goldenFileComparator = StoreWritingComparator(store);
  await testMain();
}
