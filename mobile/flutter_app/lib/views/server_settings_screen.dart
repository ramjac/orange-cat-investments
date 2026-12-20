import 'package:flutter/material.dart';
import '../services/api_service.dart';
import '../services/database_helper.dart';

class ServerSettingsScreen extends StatefulWidget {
  final ApiService apiService;
  final DatabaseHelper dbHelper;
  final VoidCallback? onSignedOut;

  const ServerSettingsScreen({
    super.key,
    required this.apiService,
    required this.dbHelper,
    this.onSignedOut,
  });

  @override
  State<ServerSettingsScreen> createState() => _ServerSettingsScreenState();
}

class _ServerSettingsScreenState extends State<ServerSettingsScreen> {
  final _formKey = GlobalKey<FormState>();
  late final TextEditingController _serverController;

  bool _isChecking = false;
  String? _statusMessage;
  bool _statusOk = false;

  @override
  void initState() {
    super.initState();
    _serverController =
        TextEditingController(text: widget.apiService.serverOrigin);
  }

  @override
  void dispose() {
    _serverController.dispose();
    super.dispose();
  }

  Future<void> _saveServerUrl() async {
    if (!_formKey.currentState!.validate()) return;
    final previousOrigin = widget.apiService.serverOrigin;
    widget.apiService.updateBaseUrl(_serverController.text.trim());
    if (widget.apiService.serverOrigin != previousOrigin) {
      await widget.dbHelper.clearAuthSession();
    }
    await widget.dbHelper.setConfig('server_url', widget.apiService.serverOrigin);
    if (!mounted) return;
    setState(() {
      _statusOk = true;
      _statusMessage = 'Saved server URL: ${widget.apiService.serverOrigin}';
    });
  }

  Future<void> _testConnection() async {
    if (!_formKey.currentState!.validate()) return;
    setState(() {
      _isChecking = true;
      _statusMessage = null;
    });
    final candidate = _serverController.text.trim();
    final healthy =
        await widget.apiService.checkHealth(overrideServerUrl: candidate);
    if (!mounted) return;
    setState(() {
      _isChecking = false;
      _statusOk = healthy;
      _statusMessage = healthy
          ? 'Connected over trusted OCI LAN TLS (/healthz OK).'
          : 'Health check failed. Verify VPN/LAN DNS and OCI LAN Root CA trust.';
    });
  }

  Future<void> _signOut() async {
    await widget.apiService.logout();
    await widget.dbHelper.clearAuthSession();
    widget.onSignedOut?.call();
    if (!mounted) return;
    if (Navigator.of(context).canPop()) {
      Navigator.of(context).pop(true);
    }
  }

  @override
  Widget build(BuildContext context) {
    final session = widget.apiService.currentSession;
    return Scaffold(
      appBar: AppBar(
        title: const Text('Server & Auth Settings'),
        backgroundColor: Colors.orange.shade800,
        foregroundColor: Colors.white,
      ),
      body: SingleChildScrollView(
        padding: const EdgeInsets.all(20.0),
        child: Form(
          key: _formKey,
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              const Text(
                'LAN Gateway Configuration',
                style: TextStyle(fontSize: 16, fontWeight: FontWeight.bold),
              ),
              const SizedBox(height: 8),
              TextFormField(
                key: const Key('settings-server-url-field'),
                controller: _serverController,
                decoration: const InputDecoration(
                  labelText: 'Employee BFF Base URL',
                  hintText: 'https://employee.oci.local',
                  helperText:
                      'Prod: https://employee.oci.local | Staging: https://dev.employee.oci.local',
                  border: OutlineInputBorder(),
                ),
                validator: (val) => val == null || val.trim().isEmpty
                    ? 'Server URL is required'
                    : null,
              ),
              const SizedBox(height: 12),
              Row(
                children: [
                  Expanded(
                    child: OutlinedButton.icon(
                      key: const Key('test-connection-btn'),
                      onPressed: _isChecking ? null : _testConnection,
                      icon: const Icon(Icons.network_check),
                      label: Text(_isChecking ? 'Checking...' : 'Test TLS'),
                    ),
                  ),
                  const SizedBox(width: 12),
                  Expanded(
                    child: ElevatedButton.icon(
                      key: const Key('save-server-btn'),
                      onPressed: _saveServerUrl,
                      icon: const Icon(Icons.save),
                      label: const Text('Save URL'),
                      style: ElevatedButton.styleFrom(
                        backgroundColor: Colors.orange.shade800,
                        foregroundColor: Colors.white,
                      ),
                    ),
                  ),
                ],
              ),
              if (_statusMessage != null) ...[
                const SizedBox(height: 12),
                Text(
                  _statusMessage!,
                  style: TextStyle(
                    color: _statusOk ? Colors.green.shade800 : Colors.red.shade700,
                    fontSize: 13,
                  ),
                ),
              ],
              const SizedBox(height: 24),
              const Divider(),
              const SizedBox(height: 12),
              const Text(
                'Session Status',
                style: TextStyle(fontSize: 16, fontWeight: FontWeight.bold),
              ),
              const SizedBox(height: 8),
              if (session != null) ...[
                ListTile(
                  contentPadding: EdgeInsets.zero,
                  leading: const Icon(Icons.verified_user, color: Colors.green),
                  title: Text(session.name),
                  subtitle: Text('${session.email} (${session.role})'),
                ),
                const SizedBox(height: 8),
                ElevatedButton.icon(
                  key: const Key('signout-btn'),
                  onPressed: _signOut,
                  icon: const Icon(Icons.logout),
                  label: const Text('Sign Out'),
                  style: ElevatedButton.styleFrom(
                    backgroundColor: Colors.red.shade700,
                    foregroundColor: Colors.white,
                  ),
                ),
              ] else
                const Text(
                  'Not signed in. Offline queuing remains available; sign in to sync.',
                  style: TextStyle(color: Colors.black54),
                ),
            ],
          ),
        ),
      ),
    );
  }
}
