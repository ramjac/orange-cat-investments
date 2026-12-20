import 'package:flutter_test/flutter_test.dart';
import 'package:oci_field_maintenance/main.dart';
import 'package:oci_field_maintenance/models/employee_session.dart';
import 'package:oci_field_maintenance/models/maintenance_log.dart';
import 'package:oci_field_maintenance/services/api_service.dart';
import 'package:oci_field_maintenance/services/database_helper.dart';
import 'package:oci_field_maintenance/services/sync_engine.dart';

class DummyApiService extends ApiService {
  @override
  Future<bool> syncMaintenanceLogs(logs) async => true;
}

class MockDatabaseHelper implements DatabaseHelper {
  final List<MaintenanceLog> _logs = [];
  final Map<String, String> _configs = {};
  EmployeeSession? _session;

  @override
  Future<int> insertLog(MaintenanceLog log) async {
    _logs.add(log);
    return 1;
  }

  @override
  Future<List<MaintenanceLog>> getUnsyncedLogs() async {
    return _logs.where((l) => !l.synced).toList();
  }

  @override
  Future<List<MaintenanceLog>> getAllLogs() async {
    return List.from(_logs);
  }

  @override
  Future<int> markAsSynced(List<String> logIds, DateTime syncedAt) async {
    return logIds.length;
  }

  @override
  Future<String?> getConfig(String key) async => _configs[key];

  @override
  Future<void> setConfig(String key, String value) async {
    _configs[key] = value;
  }

  @override
  Future<EmployeeSession?> getAuthSession() async => _session;

  @override
  Future<void> saveAuthSession(EmployeeSession session) async {
    _session = session;
  }

  @override
  Future<void> clearAuthSession() async {
    _session = null;
  }

  @override
  Future<void> close() async {}

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

void main() {
  testWidgets('Flutter UI Dashboard renders authenticated operator and action cards', (WidgetTester tester) async {
    final dbHelper = MockDatabaseHelper();
    final apiService = DummyApiService();
    final session = EmployeeSession(
      employeeId: 'tech-001',
      name: 'Sample Operator',
      email: 'operator@oci.local',
      role: 'facilities',
      department: 'Habitat Infrastructure',
      cookieHeader: '__Host-employee-session=sess',
      csrfToken: 'csrf',
      serverUrl: 'https://employee.oci.local',
      authenticatedAt: DateTime.utc(2026, 4, 1),
    );
    apiService.restoreSession(session);
    final syncEngine = SyncEngine(dbHelper: dbHelper, apiService: apiService);

    await tester.pumpWidget(OCIFieldMaintenanceApp(
      syncEngine: syncEngine,
      apiService: apiService,
      initialSession: session,
    ));

    await tester.pumpAndSettle();

    expect(find.text('Sample Operator'), findsOneWidget);
    expect(find.text('Scan QR Code'), findsOneWidget);
    expect(find.text('Log Maintenance'), findsOneWidget);
    expect(find.text('Offline Queue'), findsOneWidget);
    expect(find.text('Firmware OTA'), findsOneWidget);
  });

  testWidgets('Flutter UI Dashboard shows Sign In action when unauthenticated', (WidgetTester tester) async {
    final dbHelper = MockDatabaseHelper();
    final apiService = DummyApiService();
    final syncEngine = SyncEngine(dbHelper: dbHelper, apiService: apiService);

    await tester.pumpWidget(OCIFieldMaintenanceApp(
      syncEngine: syncEngine,
      apiService: apiService,
    ));

    await tester.pumpAndSettle();

    expect(find.text('Offline Operator'), findsOneWidget);
    expect(find.text('Sign In'), findsOneWidget);
  });
}
