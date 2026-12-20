import 'package:flutter_test/flutter_test.dart';
import 'package:sqflite_common_ffi/sqflite_ffi.dart';
import 'package:oci_field_maintenance/models/employee_session.dart';
import 'package:oci_field_maintenance/services/database_helper.dart';

void main() {
  setUpAll(() {
    sqfliteFfiInit();
    databaseFactory = databaseFactoryFfi;
  });

  group('SQLite Session & Config Persistence Tests', () {
    late DatabaseHelper dbHelper;

    setUp(() async {
      final db = await openDatabase(
        inMemoryDatabasePath,
        version: 2,
        onCreate: (db, version) async {
          await db.execute('''
            CREATE TABLE maintenance_logs (
              id TEXT PRIMARY KEY,
              ticket_id TEXT,
              asset_id TEXT NOT NULL,
              technician_id TEXT,
              qr_code_scanned TEXT NOT NULL,
              action_taken TEXT NOT NULL,
              notes TEXT,
              synced INTEGER NOT NULL DEFAULT 0,
              created_at TEXT NOT NULL,
              synced_at TEXT
            )
          ''');
        },
      );
      dbHelper = DatabaseHelper.withDb(db);
    });

    tearDown(() async {
      await dbHelper.close();
    });

    test('persists and restores server_url in app_config', () async {
      expect(await dbHelper.getConfig('server_url'), isNull);
      await dbHelper.setConfig('server_url', 'https://dev.employee.oci.local');
      expect(
        await dbHelper.getConfig('server_url'),
        'https://dev.employee.oci.local',
      );
    });

    test('persists, restores, and clears EmployeeSession cleanly', () async {
      expect(await dbHelper.getAuthSession(), isNull);

      final session = EmployeeSession(
        employeeId: '018f3a9a-f111-7000-8000-000000000001',
        name: 'Field Technician',
        email: 'tech@oci.local',
        role: 'facilities',
        department: 'Habitat Infrastructure',
        cookieHeader: '__Host-employee-session=tok-123',
        csrfToken: 'csrf-456',
        serverUrl: 'https://dev.employee.oci.local',
        authenticatedAt: DateTime.utc(2026, 4, 1, 12, 0, 0),
      );

      await dbHelper.saveAuthSession(session);
      final restored = await dbHelper.getAuthSession();
      expect(restored, isNotNull);
      expect(restored!.employeeId, session.employeeId);
      expect(restored.cookieHeader, session.cookieHeader);
      expect(restored.csrfToken, session.csrfToken);
      expect(restored.serverUrl, session.serverUrl);

      await dbHelper.clearAuthSession();
      expect(await dbHelper.getAuthSession(), isNull);
    });
  });
}
