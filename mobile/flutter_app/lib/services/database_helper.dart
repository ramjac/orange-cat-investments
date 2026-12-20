import 'package:sqflite/sqflite.dart';
import 'package:path/path.dart' as p;
import '../models/employee_session.dart';
import '../models/maintenance_log.dart';

class DatabaseHelper {
  static final DatabaseHelper instance = DatabaseHelper._init();
  static Database? _database;

  DatabaseHelper._init();

  DatabaseHelper.withDb(Database db) {
    _database = db;
  }

  Future<Database> get database async {
    if (_database != null) return _database!;
    _database = await _initDB('oci_maintenance.db');
    return _database!;
  }

  Future<Database> _initDB(String filePath) async {
    final dbPath = await getDatabasesPath();
    final path = p.join(dbPath, filePath);

    return await openDatabase(
      path,
      version: 2,
      onCreate: _createDB,
      onUpgrade: _onUpgrade,
    );
  }

  Future<void> _createDB(Database db, int version) async {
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
    await _ensureAuxiliaryTables(db);
  }

  Future<void> _onUpgrade(Database db, int oldVersion, int newVersion) async {
    if (oldVersion < 2) {
      await _ensureAuxiliaryTables(db);
    }
  }

  Future<void> _ensureAuxiliaryTables(Database db) async {
    await db.execute('''
      CREATE TABLE IF NOT EXISTS app_config (
        key TEXT PRIMARY KEY,
        value TEXT NOT NULL
      )
    ''');
    await db.execute('''
      CREATE TABLE IF NOT EXISTS auth_session (
        id INTEGER PRIMARY KEY CHECK (id = 1),
        employee_id TEXT NOT NULL,
        name TEXT NOT NULL,
        email TEXT NOT NULL,
        role TEXT NOT NULL,
        department TEXT NOT NULL,
        cookie_header TEXT NOT NULL,
        csrf_token TEXT NOT NULL,
        server_url TEXT NOT NULL,
        authenticated_at TEXT NOT NULL
      )
    ''');
  }

  Future<int> insertLog(MaintenanceLog log) async {
    final db = await database;
    return await db.insert(
      'maintenance_logs',
      log.toMap(),
      conflictAlgorithm: ConflictAlgorithm.replace,
    );
  }

  Future<List<MaintenanceLog>> getUnsyncedLogs() async {
    final db = await database;
    final maps = await db.query(
      'maintenance_logs',
      where: 'synced = ?',
      whereArgs: [0],
      orderBy: 'created_at ASC',
    );
    return maps.map((map) => MaintenanceLog.fromMap(map)).toList();
  }

  Future<List<MaintenanceLog>> getAllLogs() async {
    final db = await database;
    final maps = await db.query(
      'maintenance_logs',
      orderBy: 'created_at DESC',
    );
    return maps.map((map) => MaintenanceLog.fromMap(map)).toList();
  }

  Future<int> markAsSynced(List<String> logIds, DateTime syncedAt) async {
    if (logIds.isEmpty) return 0;
    final db = await database;
    final batch = db.batch();
    const chunkSize = 500;

    for (var i = 0; i < logIds.length; i += chunkSize) {
      final chunk = logIds.sublist(
        i,
        i + chunkSize > logIds.length ? logIds.length : i + chunkSize,
      );
      final placeholders = List.filled(chunk.length, '?').join(',');
      batch.update(
        'maintenance_logs',
        {
          'synced': 1,
          'synced_at': syncedAt.toIso8601String(),
        },
        where: 'id IN ($placeholders)',
        whereArgs: chunk,
      );
    }

    final results = await batch.commit(noResult: false);
    int count = 0;
    for (final res in results) {
      if (res is int) {
        count += res;
      }
    }
    return count;
  }

  Future<String?> getConfig(String key) async {
    final db = await database;
    await _ensureAuxiliaryTables(db);
    final rows = await db.query(
      'app_config',
      columns: ['value'],
      where: 'key = ?',
      whereArgs: [key],
      limit: 1,
    );
    if (rows.isEmpty) return null;
    return rows.first['value']?.toString();
  }

  Future<void> setConfig(String key, String value) async {
    final db = await database;
    await _ensureAuxiliaryTables(db);
    await db.insert(
      'app_config',
      {'key': key, 'value': value},
      conflictAlgorithm: ConflictAlgorithm.replace,
    );
  }

  Future<EmployeeSession?> getAuthSession() async {
    final db = await database;
    await _ensureAuxiliaryTables(db);
    final rows = await db.query(
      'auth_session',
      where: 'id = 1',
      limit: 1,
    );
    if (rows.isEmpty) return null;
    return EmployeeSession.fromMap(rows.first);
  }

  Future<void> saveAuthSession(EmployeeSession session) async {
    final db = await database;
    await _ensureAuxiliaryTables(db);
    await db.insert(
      'auth_session',
      session.toMap(),
      conflictAlgorithm: ConflictAlgorithm.replace,
    );
  }

  Future<void> clearAuthSession() async {
    final db = await database;
    await _ensureAuxiliaryTables(db);
    await db.delete('auth_session', where: 'id = 1');
  }

  Future<void> close() async {
    final db = _database;
    if (db != null) {
      await db.close();
      _database = null;
    }
  }
}
