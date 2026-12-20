import 'dart:io';
import 'package:flutter_test/flutter_test.dart';
import 'package:oci_field_maintenance/models/maintenance_log.dart';
import 'package:oci_field_maintenance/services/api_service.dart';

void main() {
  final devUrl = Platform.environment['OCI_DEV_E2E_URL'] ?? '';
  final username = Platform.environment['OCI_DEV_E2E_USER'] ?? '';
  final password = Platform.environment['OCI_DEV_E2E_PASS'] ?? '';

  test(
    'Live oci-dev TLS + Forgejo login + CSRF sync integration',
    () async {
      final api = ApiService(baseUrl: devUrl);
      expect(await api.checkHealth(), isTrue);

      final session = await api.loginWithForgejo(
        username: username,
        password: password,
      );
      expect(session.cookieHeader, isNotEmpty);
      expect(session.csrfToken, isNotEmpty);

      final assets = await api.fetchHardwareAssets();
      expect(assets, isNotEmpty);

      final log = MaintenanceLog(
        id: 'flutter-int-${DateTime.now().millisecondsSinceEpoch}',
        assetId: assets.first.assetId,
        technicianId: session.employeeId,
        qrCodeScanned: assets.first.serialNumber,
        actionTaken: 'Flutter integration test check',
        createdAt: DateTime.now().toUtc(),
      );
      final synced = await api.syncMaintenanceLogs([log]);
      expect(synced, isTrue);

      await api.logout();
    },
    skip: devUrl.isEmpty || username.isEmpty || password.isEmpty
        ? 'Opt-in cluster test: set OCI_DEV_E2E_URL, OCI_DEV_E2E_USER, OCI_DEV_E2E_PASS'
        : false,
  );
}
