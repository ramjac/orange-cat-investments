import 'package:flutter/material.dart';
import '../models/employee_session.dart';
import '../services/api_service.dart';
import '../services/sync_engine.dart';
import 'firmware_ota_screen.dart';
import 'login_screen.dart';
import 'maintenance_log_form.dart';
import 'offline_queue_screen.dart';
import 'qr_scanner_screen.dart';
import 'server_settings_screen.dart';

class HomeScreen extends StatefulWidget {
  final SyncEngine syncEngine;
  final ApiService apiService;
  final EmployeeSession? initialSession;

  const HomeScreen({
    super.key,
    required this.syncEngine,
    required this.apiService,
    this.initialSession,
  });

  @override
  State<HomeScreen> createState() => _HomeScreenState();
}

class _HomeScreenState extends State<HomeScreen> {
  int _pendingCount = 0;
  EmployeeSession? _session;

  @override
  void initState() {
    super.initState();
    _session = widget.initialSession ?? widget.apiService.currentSession;
    _updatePendingCount();
  }

  Future<void> _updatePendingCount() async {
    final unsynced = await widget.syncEngine.dbHelper.getUnsyncedLogs();
    if (!mounted) return;
    setState(() {
      _pendingCount = unsynced.length;
    });
  }

  Future<void> _openLoginScreen() async {
    final session = await Navigator.of(context).push<EmployeeSession>(
      MaterialPageRoute(
        builder: (_) => LoginScreen(
          apiService: widget.apiService,
          dbHelper: widget.syncEngine.dbHelper,
        ),
      ),
    );
    if (!mounted) return;
    if (session != null) {
      setState(() => _session = session);
    }
  }

  Future<void> _openSettingsScreen() async {
    final signedOut = await Navigator.of(context).push<bool>(
      MaterialPageRoute(
        builder: (_) => ServerSettingsScreen(
          apiService: widget.apiService,
          dbHelper: widget.syncEngine.dbHelper,
          onSignedOut: () {
            if (mounted) {
              setState(() => _session = null);
            }
          },
        ),
      ),
    );
    if (!mounted) return;
    if (signedOut == true) {
      setState(() => _session = null);
    } else {
      setState(() => _session = widget.apiService.currentSession);
    }
  }

  Future<void> _syncNow() async {
    final result = await widget.syncEngine.syncPendingLogs();
    await _updatePendingCount();
    if (!mounted) return;

    if (result.requiresAuth) {
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(
          content: Text(
            result.errorMessage ?? 'Authentication required to sync logs.',
          ),
          action: SnackBarAction(
            label: 'Sign In',
            onPressed: _openLoginScreen,
          ),
        ),
      );
    } else if (!result.isSuccess && result.errorMessage != null) {
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(result.errorMessage!)),
      );
    }
  }

  Future<void> _scanQRCodeAndLog() async {
    final qrResult = await Navigator.of(context).push<String>(
      MaterialPageRoute(builder: (_) => const QRScannerScreen()),
    );
    if (!mounted) return;
    if (qrResult != null && qrResult.isNotEmpty) {
      await Navigator.of(context).push(
        MaterialPageRoute(
          builder: (_) => MaintenanceLogFormScreen(
            syncEngine: widget.syncEngine,
            initialQrCode: qrResult,
          ),
        ),
      );
      _updatePendingCount();
    }
  }

  @override
  Widget build(BuildContext context) {
    final operatorName = _session?.name ?? 'Offline Operator';
    final operatorRole = _session != null
        ? '${_session!.role} • ${_session!.email}'
        : 'Not signed in — offline SQLite queue active';
    final operatorDept = _session?.department ?? widget.apiService.serverOrigin;

    return Scaffold(
      appBar: AppBar(
        title: const Text('OCI Field Maintenance'),
        backgroundColor: Colors.orange.shade800,
        foregroundColor: Colors.white,
        actions: [
          IconButton(
            key: const Key('settings-nav-btn'),
            icon: const Icon(Icons.settings),
            tooltip: 'Server & Auth Settings',
            onPressed: _openSettingsScreen,
          ),
        ],
      ),
      body: SingleChildScrollView(
        padding: const EdgeInsets.all(16.0),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Card(
              color: Colors.grey.shade900,
              child: Padding(
                padding: const EdgeInsets.all(16.0),
                child: Row(
                  children: [
                    CircleAvatar(
                      radius: 28,
                      backgroundColor:
                          _session != null ? Colors.orange : Colors.grey.shade700,
                      child: Icon(
                        _session != null ? Icons.verified_user : Icons.person_outline,
                        color: Colors.white,
                        size: 32,
                      ),
                    ),
                    const SizedBox(width: 16),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            operatorName,
                            style: const TextStyle(
                              color: Colors.white,
                              fontSize: 18,
                              fontWeight: FontWeight.bold,
                            ),
                          ),
                          Text(
                            operatorRole,
                            style: const TextStyle(
                              color: Colors.orangeAccent,
                              fontSize: 13,
                            ),
                          ),
                          Text(
                            operatorDept,
                            style: const TextStyle(
                              color: Colors.white70,
                              fontSize: 12,
                            ),
                          ),
                        ],
                      ),
                    ),
                    if (_session == null)
                      TextButton.icon(
                        key: const Key('home-signin-btn'),
                        onPressed: _openLoginScreen,
                        icon: const Icon(Icons.login, color: Colors.orangeAccent),
                        label: const Text(
                          'Sign In',
                          style: TextStyle(color: Colors.orangeAccent),
                        ),
                      ),
                  ],
                ),
              ),
            ),
            const SizedBox(height: 16),
            Card(
              elevation: 2,
              child: ListTile(
                leading: CircleAvatar(
                  backgroundColor: _pendingCount > 0
                      ? Colors.orange.shade100
                      : Colors.green.shade100,
                  child: Icon(
                    _pendingCount > 0 ? Icons.sync_problem : Icons.check_circle,
                    color: _pendingCount > 0 ? Colors.deepOrange : Colors.green,
                  ),
                ),
                title: const Text('Local SQLite Sync Status'),
                subtitle: Text('$_pendingCount log(s) pending offline sync'),
                trailing: ElevatedButton(
                  onPressed: _syncNow,
                  child: const Text('Sync'),
                ),
              ),
            ),
            const SizedBox(height: 20),
            const Text(
              'Field Operations',
              style: TextStyle(fontSize: 16, fontWeight: FontWeight.bold),
            ),
            const SizedBox(height: 12),
            GridView.count(
              crossAxisCount: 2,
              shrinkWrap: true,
              crossAxisSpacing: 12,
              mainAxisSpacing: 12,
              physics: const NeverScrollableScrollPhysics(),
              children: [
                _buildOptionCard(
                  icon: Icons.qr_code_scanner,
                  title: 'Scan QR Code',
                  subtitle: 'Scan edge asset',
                  color: Colors.orange,
                  onTap: _scanQRCodeAndLog,
                ),
                _buildOptionCard(
                  icon: Icons.note_add,
                  title: 'Log Maintenance',
                  subtitle: 'New offline log',
                  color: Colors.blue,
                  onTap: () async {
                    await Navigator.of(context).push(
                      MaterialPageRoute(
                        builder: (_) => MaintenanceLogFormScreen(
                          syncEngine: widget.syncEngine,
                        ),
                      ),
                    );
                    _updatePendingCount();
                  },
                ),
                _buildOptionCard(
                  icon: Icons.sync,
                  title: 'Offline Queue',
                  subtitle: 'View local SQLite logs',
                  color: Colors.purple,
                  onTap: () async {
                    await Navigator.of(context).push(
                      MaterialPageRoute(
                        builder: (_) => OfflineQueueScreen(
                          syncEngine: widget.syncEngine,
                        ),
                      ),
                    );
                    _updatePendingCount();
                  },
                ),
                _buildOptionCard(
                  icon: Icons.system_update_alt,
                  title: 'Firmware OTA',
                  subtitle: 'Edge OTA status',
                  color: Colors.teal,
                  onTap: () {
                    Navigator.of(context).push(
                      MaterialPageRoute(
                        builder: (_) => FirmwareOTAScreen(
                          apiService: widget.apiService,
                        ),
                      ),
                    );
                  },
                ),
              ],
            ),
          ],
        ),
      ),
    );
  }

  Widget _buildOptionCard({
    required IconData icon,
    required String title,
    required String subtitle,
    required Color color,
    required VoidCallback onTap,
  }) {
    return Card(
      elevation: 2,
      child: InkWell(
        onTap: onTap,
        borderRadius: BorderRadius.circular(12),
        child: Padding(
          padding: const EdgeInsets.all(16.0),
          child: Column(
            mainAxisAlignment: MainAxisAlignment.center,
            children: [
              Icon(icon, size: 40, color: color),
              const SizedBox(height: 12),
              Text(
                title,
                style:
                    const TextStyle(fontWeight: FontWeight.bold, fontSize: 15),
                textAlign: TextAlign.center,
              ),
              const SizedBox(height: 4),
              Text(
                subtitle,
                style: TextStyle(color: Colors.grey.shade600, fontSize: 12),
                textAlign: TextAlign.center,
              ),
            ],
          ),
        ),
      ),
    );
  }
}
