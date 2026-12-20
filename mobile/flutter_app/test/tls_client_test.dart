import 'dart:io';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/io_client.dart';
import 'package:oci_field_maintenance/certs/oci_lan_root_ca.dart';
import 'package:oci_field_maintenance/services/tls_client.dart';

void main() {
  group('OCI LAN Root CA & TLS Client Tests', () {
    test('bundled OCI LAN Root CA PEM is valid PEM and accepted by SecurityContext', () {
      expect(ociLanRootCaPem, contains('-----BEGIN CERTIFICATE-----'));
      expect(ociLanRootCaPem, contains('-----END CERTIFICATE-----'));

      final ctx = createOciSecurityContext();
      expect(ctx, isA<SecurityContext>());

      final client = createOciHttpClient();
      expect(client, isA<IOClient>());
      client.close();
    });
  });
}
