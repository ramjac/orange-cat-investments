class EmployeeSession {
  final String employeeId;
  final String name;
  final String email;
  final String role;
  final String department;
  final String cookieHeader;
  final String csrfToken;
  final String serverUrl;
  final DateTime authenticatedAt;

  const EmployeeSession({
    required this.employeeId,
    required this.name,
    required this.email,
    this.role = '',
    this.department = '',
    required this.cookieHeader,
    required this.csrfToken,
    required this.serverUrl,
    required this.authenticatedAt,
  });

  factory EmployeeSession.fromLoginJson(
    Map<String, dynamic> json, {
    required String cookieHeader,
    required String csrfToken,
    required String serverUrl,
  }) {
    final empId = (json['employee_id'] ?? json['username'] ?? '').toString().trim();
    final displayName = (json['name'] ?? json['full_name'] ?? empId).toString().trim();
    return EmployeeSession(
      employeeId: empId,
      name: displayName.isNotEmpty ? displayName : 'Authenticated Operator',
      email: (json['email'] ?? '').toString().trim(),
      role: (json['role'] ?? 'staff').toString().trim(),
      department: (json['department'] ?? 'Operations').toString().trim(),
      cookieHeader: cookieHeader,
      csrfToken: csrfToken,
      serverUrl: serverUrl,
      authenticatedAt: DateTime.now().toUtc(),
    );
  }

  EmployeeSession copyWith({
    String? employeeId,
    String? name,
    String? email,
    String? role,
    String? department,
    String? cookieHeader,
    String? csrfToken,
    String? serverUrl,
    DateTime? authenticatedAt,
  }) {
    return EmployeeSession(
      employeeId: employeeId ?? this.employeeId,
      name: name ?? this.name,
      email: email ?? this.email,
      role: role ?? this.role,
      department: department ?? this.department,
      cookieHeader: cookieHeader ?? this.cookieHeader,
      csrfToken: csrfToken ?? this.csrfToken,
      serverUrl: serverUrl ?? this.serverUrl,
      authenticatedAt: authenticatedAt ?? this.authenticatedAt,
    );
  }

  Map<String, dynamic> toMap() {
    return {
      'id': 1,
      'employee_id': employeeId,
      'name': name,
      'email': email,
      'role': role,
      'department': department,
      'cookie_header': cookieHeader,
      'csrf_token': csrfToken,
      'server_url': serverUrl,
      'authenticated_at': authenticatedAt.toIso8601String(),
    };
  }

  factory EmployeeSession.fromMap(Map<String, dynamic> map) {
    return EmployeeSession(
      employeeId: (map['employee_id'] ?? '').toString(),
      name: (map['name'] ?? '').toString(),
      email: (map['email'] ?? '').toString(),
      role: (map['role'] ?? '').toString(),
      department: (map['department'] ?? '').toString(),
      cookieHeader: (map['cookie_header'] ?? '').toString(),
      csrfToken: (map['csrf_token'] ?? '').toString(),
      serverUrl: (map['server_url'] ?? 'https://employee.oci.local/api/v1').toString(),
      authenticatedAt: DateTime.tryParse((map['authenticated_at'] ?? '').toString()) ??
          DateTime.now().toUtc(),
    );
  }
}
