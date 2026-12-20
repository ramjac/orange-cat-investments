import 'dart:convert';
import 'package:http/http.dart' as http;
import '../models/employee_session.dart';
import '../models/hardware_asset.dart';
import '../models/maintenance_log.dart';
import '../models/ota_job.dart';
import 'cookie_jar.dart';
import 'tls_client.dart';

class ApiAuthException implements Exception {
  final String message;
  final int? statusCode;

  ApiAuthException(this.message, {this.statusCode});

  @override
  String toString() => message;
}

class ApiService {
  static const String defaultServerUrl = 'https://employee.oci.local';
  static const String defaultApiBaseUrl = '$defaultServerUrl/api/v1';

  String baseUrl;
  final http.Client client;
  String? cookieHeader;
  String? csrfToken;
  int? lastSyncStatusCode;
  EmployeeSession? currentSession;

  late CookieJar _cookieJar;

  ApiService({
    String baseUrl = defaultApiBaseUrl,
    http.Client? client,
    this.cookieHeader,
    this.csrfToken,
    this.currentSession,
  })  : baseUrl = normalizeBaseUrl(baseUrl),
        client = client ?? createOciHttpClient() {
    _cookieJar = CookieJar.fromCookieHeader(cookieHeader);
    if ((csrfToken == null || csrfToken!.isEmpty) &&
        _cookieJar.csrfTokenValue != null) {
      csrfToken = _cookieJar.csrfTokenValue;
    }
  }

  /// Normalizes a user-supplied server origin (e.g. `https://dev.employee.oci.local`
  /// or `https://employee.oci.local:32061/`) into its `/api/v1` base URL.
  static String normalizeBaseUrl(String raw) {
    var trimmed = raw.trim();
    if (trimmed.isEmpty) {
      return defaultApiBaseUrl;
    }
    if (!trimmed.startsWith('http://') && !trimmed.startsWith('https://')) {
      trimmed = 'https://$trimmed';
    }
    while (trimmed.endsWith('/')) {
      trimmed = trimmed.substring(0, trimmed.length - 1);
    }
    if (trimmed.endsWith('/api/v1')) {
      return trimmed;
    }
    return '$trimmed/api/v1';
  }

  String get serverOrigin {
    if (baseUrl.endsWith('/api/v1')) {
      return baseUrl.substring(0, baseUrl.length - '/api/v1'.length);
    }
    return baseUrl;
  }

  void updateBaseUrl(String rawServerUrl) {
    final previousOrigin = serverOrigin;
    baseUrl = normalizeBaseUrl(rawServerUrl);
    // Credentials belong to the previous origin: never send its cookie jar,
    // CSRF token, or session to a different host.
    if (serverOrigin != previousOrigin) {
      clearSessionState();
    }
  }

  void restoreSession(EmployeeSession session) {
    updateBaseUrl(session.serverUrl);
    cookieHeader = session.cookieHeader;
    csrfToken = session.csrfToken;
    currentSession = session;
    _cookieJar = CookieJar.fromCookieHeader(session.cookieHeader);
    if ((csrfToken == null || csrfToken!.isEmpty) &&
        _cookieJar.csrfTokenValue != null) {
      csrfToken = _cookieJar.csrfTokenValue;
    }
  }

  void clearSessionState() {
    cookieHeader = null;
    csrfToken = null;
    currentSession = null;
    _cookieJar.clear();
  }

  void _captureResponseCookies(http.Response response) {
    final setCookie = response.headers['set-cookie'];
    if (setCookie != null && setCookie.isNotEmpty) {
      _cookieJar.absorbSetCookieHeader(setCookie);
      final rebuilt = _cookieJar.toCookieHeader();
      cookieHeader = rebuilt.isEmpty ? null : rebuilt;
      final cookieCsrf = _cookieJar.csrfTokenValue;
      if (cookieCsrf != null && cookieCsrf.isNotEmpty) {
        csrfToken = cookieCsrf;
      }
    }
    final headerCsrf = response.headers['x-csrf-token'];
    if (headerCsrf != null && headerCsrf.isNotEmpty) {
      csrfToken = headerCsrf;
    }
  }

  Map<String, String> _headers({bool jsonBody = false, bool mutating = false}) {
    final headers = <String, String>{};
    if (jsonBody) {
      headers['Content-Type'] = 'application/json';
    }
    if (cookieHeader != null && cookieHeader!.isNotEmpty) {
      headers['Cookie'] = cookieHeader!;
    }
    if (mutating && csrfToken != null && csrfToken!.isNotEmpty) {
      headers['X-CSRF-Token'] = csrfToken!;
    }
    return headers;
  }

  /// Checks `/healthz` at the configured gateway origin and returns `true` if
  /// the upstream Employee BFF responds with HTTP 200.
  Future<bool> checkHealth({String? overrideServerUrl}) async {
    final origin = overrideServerUrl != null
        ? ApiService(baseUrl: overrideServerUrl, client: client).serverOrigin
        : serverOrigin;
    try {
      final response = await client.get(Uri.parse('$origin/healthz'));
      return response.statusCode == 200;
    } catch (_) {
      return false;
    }
  }

  /// Authenticates against Employee BFF `POST /api/v1/employee/auth/forgejo/login` with
  /// Forgejo/portal credentials, storing session and CSRF cookies dynamically.
  Future<EmployeeSession> loginWithForgejo({
    required String username,
    required String password,
    String? serverUrl,
  }) async {
    if (serverUrl != null && serverUrl.trim().isNotEmpty) {
      updateBaseUrl(serverUrl);
    }
    final trimmedUser = username.trim();
    if (trimmedUser.isEmpty || password.isEmpty) {
      throw ApiAuthException('Username and password are required.');
    }

    http.Response response;
    try {
      response = await client.post(
        Uri.parse('$baseUrl/employee/auth/forgejo/login'),
        headers: const {'Content-Type': 'application/json'},
        body: jsonEncode({
          'username': trimmedUser,
          'password': password,
        }),
      );
    } catch (e) {
      throw ApiAuthException('Unable to reach $serverOrigin ($e)');
    }

    _captureResponseCookies(response);

    if (response.statusCode != 200 && response.statusCode != 201) {
      var detail = 'Sign-in failed (HTTP ${response.statusCode})';
      try {
        final decoded = jsonDecode(response.body);
        if (decoded is Map<String, dynamic> && decoded['error'] != null) {
          detail = decoded['error'].toString();
        }
      } catch (_) {}
      throw ApiAuthException(detail, statusCode: response.statusCode);
    }

    if ((csrfToken == null || csrfToken!.isEmpty) &&
        cookieHeader != null &&
        cookieHeader!.isNotEmpty) {
      await fetchCsrfToken();
    }

    Map<String, dynamic> payload = {};
    try {
      final decoded = jsonDecode(response.body);
      if (decoded is Map<String, dynamic>) {
        // The BFF wraps employee fields in `session` alongside
        // status/csrf_token; unwrap so the model sees the fields.
        final inner = decoded['session'];
        payload = inner is Map<String, dynamic> ? inner : decoded;
        if (decoded['csrf_token'] != null &&
            decoded['csrf_token'].toString().isNotEmpty) {
          csrfToken = decoded['csrf_token'].toString();
        }
      }
    } catch (_) {}

    final session = EmployeeSession.fromLoginJson(
      payload,
      cookieHeader: cookieHeader ?? '',
      csrfToken: csrfToken ?? '',
      serverUrl: serverOrigin,
    );
    currentSession = session;
    return session;
  }

  /// Calls `GET /api/v1/employee/csrf` to mint/refresh the Double-Submit CSRF
  /// token and returns it, or `null` if unavailable.
  Future<String?> fetchCsrfToken() async {
    try {
      final response = await client.get(
        Uri.parse('$baseUrl/employee/csrf'),
        headers: _headers(),
      );
      _captureResponseCookies(response);
      if (response.statusCode == 200) {
        final decoded = jsonDecode(response.body);
        if (decoded is Map<String, dynamic> &&
            decoded['csrf_token'] != null &&
            decoded['csrf_token'].toString().isNotEmpty) {
          csrfToken = decoded['csrf_token'].toString();
        }
      }
    } catch (_) {}
    return csrfToken;
  }

  /// Signs out from the Employee BFF via `POST /api/v1/employee/auth/logout`
  /// with Double-Submit CSRF headers and clears local cookie/session state.
  Future<void> logout() async {
    try {
      if (cookieHeader != null &&
          cookieHeader!.isNotEmpty &&
          (csrfToken == null || csrfToken!.isEmpty)) {
        await fetchCsrfToken();
      }
      await client.post(
        Uri.parse('$baseUrl/employee/auth/logout'),
        headers: _headers(jsonBody: true, mutating: true),
        body: '{}',
      );
    } catch (_) {
      // Clear local credentials even if network is unreachable.
    } finally {
      clearSessionState();
    }
  }

  Future<bool> syncMaintenanceLogs(List<MaintenanceLog> logs) async {
    lastSyncStatusCode = null;
    if (logs.isEmpty) return true;
    try {
      if (cookieHeader != null &&
          cookieHeader!.isNotEmpty &&
          (csrfToken == null || csrfToken!.isEmpty)) {
        await fetchCsrfToken();
      }
      final body = jsonEncode(logs.map((l) => l.toJson()).toList());
      final response = await client.post(
        Uri.parse('$baseUrl/facilities/sync/maintenance-logs'),
        headers: _headers(jsonBody: true, mutating: true),
        body: body,
      );
      lastSyncStatusCode = response.statusCode;
      _captureResponseCookies(response);
      return response.statusCode == 200 || response.statusCode == 201;
    } catch (_) {
      return false;
    }
  }

  Future<List<HardwareAsset>> fetchHardwareAssets() async {
    try {
      final response = await client.get(
        Uri.parse('$baseUrl/facilities/assets'),
        headers: _headers(),
      );
      if (response.statusCode == 200) {
        final dynamic decoded = jsonDecode(response.body);
        final List<dynamic> items = decoded is Map<String, dynamic>
            ? (decoded['items'] as List<dynamic>? ?? const [])
            : (decoded is List<dynamic> ? decoded : const []);
        return items
            .whereType<Map<String, dynamic>>()
            .map(HardwareAsset.fromJson)
            .toList();
      }
    } catch (_) {}
    return [];
  }

  Future<List<OTAJob>> fetchOTAJobs(String assetId) async {
    if (assetId.trim().isEmpty) return [];
    try {
      final query = Uri.encodeQueryComponent(assetId.trim());
      final response = await client.get(
        Uri.parse('$baseUrl/facilities/ota/jobs?asset_id=$query'),
        headers: _headers(),
      );
      if (response.statusCode == 200) {
        final dynamic decoded = jsonDecode(response.body);
        final List<dynamic> items = decoded is Map<String, dynamic>
            ? (decoded['items'] as List<dynamic>? ?? const [])
            : (decoded is List<dynamic> ? decoded : const []);
        return items
            .whereType<Map<String, dynamic>>()
            .map(OTAJob.fromJson)
            .toList();
      }
    } catch (_) {}
    return [];
  }
}
