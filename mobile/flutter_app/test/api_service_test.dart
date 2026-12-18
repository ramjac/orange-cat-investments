import 'dart:convert';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:oci_field_maintenance/models/maintenance_log.dart';
import 'package:oci_field_maintenance/services/api_service.dart';

void main() {
  group('ApiService Tests', () {
    test('fetchOTAJobs uses /facilities/ota/jobs and parses items envelope', () async {
      Uri? capturedUri;
      Map<String, String>? capturedHeaders;
      final mockClient = MockClient((request) async {
        capturedUri = request.url;
        capturedHeaders = request.headers;
        return http.Response(
          jsonEncode({
            'items': [
              {
                'job_id': 'job-101',
                'asset_id': '018e0000-0000-7000-8000-000000000001',
                'release_id': 'rel-202',
                'status': 'in_progress',
                'scheduled_at': '2026-03-30T10:00:00Z',
                'completed_at': '',
              }
            ],
            'total': 1,
          }),
          200,
        );
      });

      final api = ApiService(
        baseUrl: 'https://employee.oci.local/api/v1',
        client: mockClient,
        cookieHeader: 'employee_session=sess-123',
        csrfToken: 'csrf-abc',
      );

      final jobs = await api.fetchOTAJobs('018e0000-0000-7000-8000-000000000001');
      expect(capturedUri?.path, '/api/v1/facilities/ota/jobs');
      expect(capturedUri?.queryParameters['asset_id'], '018e0000-0000-7000-8000-000000000001');
      expect(capturedHeaders?['Cookie'], 'employee_session=sess-123');
      expect(capturedHeaders?.containsKey('X-CSRF-Token'), isFalse);
      expect(jobs.length, 1);
      expect(jobs.first.jobId, 'job-101');
      expect(jobs.first.completedAt, isNull);
    });

    test('syncMaintenanceLogs omits hardcoded CSRF and forwards configured headers', () async {
      Map<String, String>? capturedHeaders;
      final mockClient = MockClient((request) async {
        capturedHeaders = request.headers;
        return http.Response(jsonEncode({'status': 'success', 'synced': 1}), 200);
      });

      final unconfiguredApi = ApiService(client: mockClient);
      final log = MaintenanceLog(
        id: 'log-1',
        assetId: '018e0000-0000-7000-8000-000000000001',
        qrCodeScanned: 'QR-CAM-01',
        actionTaken: 'Cleaned lens',
        createdAt: DateTime.utc(2026, 3, 30, 12, 0, 0),
      );

      expect(await unconfiguredApi.syncMaintenanceLogs([log]), isTrue);
      expect(capturedHeaders?.containsKey('X-CSRF-Token'), isFalse);

      final configuredApi = ApiService(
        client: mockClient,
        cookieHeader: '__Host-employee-session=sess-1; employee_csrf_token=tok-1',
        csrfToken: 'tok-1',
      );
      expect(await configuredApi.syncMaintenanceLogs([log]), isTrue);
      expect(capturedHeaders?['Cookie'], '__Host-employee-session=sess-1; employee_csrf_token=tok-1');
      expect(capturedHeaders?['X-CSRF-Token'], 'tok-1');
    });
  });
}
