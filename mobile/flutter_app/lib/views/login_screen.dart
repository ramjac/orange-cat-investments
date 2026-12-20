import 'package:flutter/material.dart';
import '../models/employee_session.dart';
import '../services/api_service.dart';
import '../services/database_helper.dart';

class LoginScreen extends StatefulWidget {
  final ApiService apiService;
  final DatabaseHelper dbHelper;
  final void Function(EmployeeSession session)? onAuthenticated;

  const LoginScreen({
    super.key,
    required this.apiService,
    required this.dbHelper,
    this.onAuthenticated,
  });

  @override
  State<LoginScreen> createState() => _LoginScreenState();
}

class _LoginScreenState extends State<LoginScreen> {
  final _formKey = GlobalKey<FormState>();
  late final TextEditingController _serverController;
  final _usernameController = TextEditingController();
  final _passwordController = TextEditingController();

  bool _isSubmitting = false;
  String? _errorMessage;

  @override
  void initState() {
    super.initState();
    _serverController =
        TextEditingController(text: widget.apiService.serverOrigin);
  }

  @override
  void dispose() {
    _serverController.dispose();
    _usernameController.dispose();
    _passwordController.dispose();
    super.dispose();
  }

  Future<void> _submit() async {
    if (!_formKey.currentState!.validate()) return;
    setState(() {
      _isSubmitting = true;
      _errorMessage = null;
    });

    try {
      final serverUrl = _serverController.text.trim();
      final session = await widget.apiService.loginWithForgejo(
        username: _usernameController.text.trim(),
        password: _passwordController.text,
        serverUrl: serverUrl,
      );
      await widget.dbHelper.setConfig('server_url', session.serverUrl);
      await widget.dbHelper.saveAuthSession(session);
      if (!mounted) return;
      if (widget.onAuthenticated != null) {
        widget.onAuthenticated!(session);
      }
      if (Navigator.of(context).canPop()) {
        Navigator.of(context).pop(session);
      }
    } on ApiAuthException catch (e) {
      if (!mounted) return;
      setState(() => _errorMessage = e.message);
    } catch (e) {
      if (!mounted) return;
      setState(() => _errorMessage = e.toString());
    } finally {
      if (mounted) {
        setState(() => _isSubmitting = false);
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(
        title: const Text('OCI Employee Sign In'),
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
              Card(
                color: Colors.orange.shade50,
                child: const Padding(
                  padding: EdgeInsets.all(14.0),
                  child: Row(
                    children: [
                      Icon(Icons.verified_user, color: Colors.deepOrange),
                      SizedBox(width: 12),
                      Expanded(
                        child: Text(
                          'Sign in with your OCI Forgejo operator credentials to synchronize field logs with the LAN cluster.',
                          style: TextStyle(fontSize: 13),
                        ),
                      ),
                    ],
                  ),
                ),
              ),
              const SizedBox(height: 16),
              TextFormField(
                key: const Key('server-url-field'),
                controller: _serverController,
                decoration: const InputDecoration(
                  labelText: 'Employee Portal Server URL',
                  hintText: 'https://employee.oci.local',
                  prefixIcon: Icon(Icons.dns),
                  border: OutlineInputBorder(),
                ),
                keyboardType: TextInputType.url,
                validator: (val) => val == null || val.trim().isEmpty
                    ? 'Server URL is required'
                    : null,
              ),
              const SizedBox(height: 16),
              TextFormField(
                key: const Key('username-field'),
                controller: _usernameController,
                decoration: const InputDecoration(
                  labelText: 'Forgejo Username or Email',
                  prefixIcon: Icon(Icons.person),
                  border: OutlineInputBorder(),
                ),
                textInputAction: TextInputAction.next,
                validator: (val) => val == null || val.trim().isEmpty
                    ? 'Username is required'
                    : null,
              ),
              const SizedBox(height: 16),
              TextFormField(
                key: const Key('password-field'),
                controller: _passwordController,
                decoration: const InputDecoration(
                  labelText: 'Password',
                  prefixIcon: Icon(Icons.lock),
                  border: OutlineInputBorder(),
                ),
                obscureText: true,
                onFieldSubmitted: (_) => _submit(),
                validator: (val) => val == null || val.isEmpty
                    ? 'Password is required'
                    : null,
              ),
              if (_errorMessage != null) ...[
                const SizedBox(height: 14),
                Text(
                  _errorMessage!,
                  style: TextStyle(color: Colors.red.shade700, fontSize: 13),
                ),
              ],
              const SizedBox(height: 20),
              ElevatedButton.icon(
                key: const Key('login-submit-btn'),
                onPressed: _isSubmitting ? null : _submit,
                icon: _isSubmitting
                    ? const SizedBox(
                        width: 18,
                        height: 18,
                        child: CircularProgressIndicator(strokeWidth: 2),
                      )
                    : const Icon(Icons.login),
                label: Text(_isSubmitting ? 'Signing in...' : 'Sign In via Forgejo'),
                style: ElevatedButton.styleFrom(
                  backgroundColor: Colors.orange.shade800,
                  foregroundColor: Colors.white,
                  padding: const EdgeInsets.symmetric(vertical: 14),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
