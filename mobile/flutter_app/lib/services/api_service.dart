import 'dart:convert';
import 'package:http/http.dart' as http;
import '../models/maintenance_log.dart';
import '../models/hardware_asset.dart';
import '../models/ota_job.dart';

class ApiService {
  final String baseUrl;
  final http.Client client;
  String? cookieHeader;
  String? csrfToken;

  ApiService({
    this.baseUrl = 'https://employee.oci.local/api/v1',
    http.Client? client,
    this.cookieHeader,
    this.csrfToken,
  }) : client = client ?? http.Client();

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

  Future<bool> syncMaintenanceLogs(List<MaintenanceLog> logs) async {
    if (logs.isEmpty) return true;
    try {
      final body = jsonEncode(logs.map((l) => l.toJson()).toList());
      final response = await client.post(
        Uri.parse('$baseUrl/facilities/sync/maintenance-logs'),
        headers: _headers(jsonBody: true, mutating: true),
        body: body,
      );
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
