import 'package:flutter/material.dart';
import 'models/employee_session.dart';
import 'services/api_service.dart';
import 'services/database_helper.dart';
import 'services/sync_engine.dart';
import 'views/home_screen.dart';

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  final dbHelper = DatabaseHelper.instance;
  final savedUrl = await dbHelper.getConfig('server_url');
  final savedSession = await dbHelper.getAuthSession();

  final apiService = ApiService(
    baseUrl: savedSession?.serverUrl ??
        savedUrl ??
        ApiService.defaultApiBaseUrl,
  );
  if (savedSession != null) {
    apiService.restoreSession(savedSession);
  }
  final syncEngine = SyncEngine(dbHelper: dbHelper, apiService: apiService);

  runApp(OCIFieldMaintenanceApp(
    syncEngine: syncEngine,
    apiService: apiService,
    initialSession: savedSession,
  ));
}

class OCIFieldMaintenanceApp extends StatelessWidget {
  final SyncEngine syncEngine;
  final ApiService apiService;
  final EmployeeSession? initialSession;

  const OCIFieldMaintenanceApp({
    super.key,
    required this.syncEngine,
    required this.apiService,
    this.initialSession,
  });

  @override
  Widget build(BuildContext context) {
    return MaterialApp(
      title: 'OCI Field Maintenance',
      debugShowCheckedModeBanner: false,
      theme: ThemeData(
        useMaterial3: true,
        colorScheme: ColorScheme.fromSeed(
          seedColor: Colors.deepOrange,
          primary: Colors.orange.shade800,
        ),
      ),
      home: HomeScreen(
        syncEngine: syncEngine,
        apiService: apiService,
        initialSession: initialSession,
      ),
    );
  }
}
