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

    test('normalizeBaseUrl appends /api/v1 once and adds https scheme when omitted', () {
      expect(ApiService.normalizeBaseUrl('employee.oci.local'), 'https://employee.oci.local/api/v1');
      expect(ApiService.normalizeBaseUrl('https://dev.employee.oci.local/'), 'https://dev.employee.oci.local/api/v1');
      expect(ApiService.normalizeBaseUrl('https://dev.employee.oci.local/api/v1/'), 'https://dev.employee.oci.local/api/v1');
    });

    test('updateBaseUrl clears auth state when the origin changes', () {
      final service = ApiService(
        cookieHeader: '__Host-employee-session=sess-1',
        csrfToken: 'csrf-1',
      );
      service.updateBaseUrl('https://dev.employee.oci.local');
      expect(service.cookieHeader, isNull);
      expect(service.csrfToken, isNull);
      expect(service.currentSession, isNull);
      expect(service.serverOrigin, 'https://dev.employee.oci.local');

      service.cookieHeader = '__Host-employee-session=sess-2';
      service.csrfToken = 'csrf-2';
      service.updateBaseUrl('https://dev.employee.oci.local/api/v1');
      expect(service.cookieHeader, '__Host-employee-session=sess-2');
      expect(service.csrfToken, 'csrf-2');
    });

    test('loginWithForgejo stores cookies, auto-fetches CSRF for mutations, and logout clears session', () async {
      final calls = <String>[];
      final mockClient = MockClient((request) async {
        calls.add('${request.method} ${request.url.path}');
        if (request.url.path == '/api/v1/employee/auth/forgejo/login') {
          return http.Response(
            jsonEncode({
              'status': 'authenticated',
              'session': {
                'employee_id': 'emp-1',
                'name': 'Field Tech',
                'email': 'tech@oci.local',
                'role': 'facilities',
                'department': 'Facilities',
              },
              'csrf_token': 'csrf-new',
            }),
            200,
            headers: {
              'set-cookie':
                  '__Host-employee-session=sess-new; Path=/; HttpOnly, employee_csrf_token=csrf-new; Path=/',
            },
          );
        }
        if (request.url.path == '/api/v1/facilities/sync/maintenance-logs') {
          expect(request.headers['Cookie'], contains('__Host-employee-session=sess-new'));
          expect(request.headers['X-CSRF-Token'], 'csrf-new');
          return http.Response(jsonEncode({'synced': 1}), 200);
        }
        if (request.url.path == '/api/v1/employee/auth/logout') {
          expect(request.headers['X-CSRF-Token'], 'csrf-new');
          return http.Response('{}', 200);
        }
        return http.Response('not found', 404);
      });

      final api = ApiService(
        baseUrl: 'https://dev.employee.oci.local',
        client: mockClient,
      );
      final session = await api.loginWithForgejo(
        username: 'tech@oci.local',
        password: 'secret',
      );
      expect(session.employeeId, 'emp-1');
      expect(api.csrfToken, 'csrf-new');

      final log = MaintenanceLog(
        id: 'log-2',
        assetId: 'asset-1',
        qrCodeScanned: 'QR-2',
        actionTaken: 'Tightened mount',
        createdAt: DateTime.utc(2026, 4, 1, 10, 0, 0),
      );
      expect(await api.syncMaintenanceLogs([log]), isTrue);
      expect(api.lastSyncStatusCode, 200);

      await api.logout();
      expect(api.currentSession, isNull);
      expect(api.cookieHeader, isNull);
      expect(api.csrfToken, isNull);
      expect(calls, containsAll(['POST /api/v1/employee/auth/forgejo/login', 'POST /api/v1/facilities/sync/maintenance-logs', 'POST /api/v1/employee/auth/logout']));
    });

    test('syncMaintenanceLogs records 401/403 statusCode on auth failure', () async {
      final mockClient = MockClient((request) async {
        if (request.url.path == '/api/v1/employee/csrf') {
          return http.Response('unauthorized', 401);
        }
        return http.Response('unauthorized', 401);
      });

      final api = ApiService(
        client: mockClient,
        cookieHeader: '__Host-employee-session=expired',
      );
      final log = MaintenanceLog(
        id: 'log-401',
        assetId: 'asset-1',
        qrCodeScanned: 'QR-401',
        actionTaken: 'Inspect power rail',
        createdAt: DateTime.utc(2026, 4, 1, 10, 0, 0),
      );
      expect(await api.syncMaintenanceLogs([log]), isFalse);
      expect(api.lastSyncStatusCode, 401);
    });
  });
}
