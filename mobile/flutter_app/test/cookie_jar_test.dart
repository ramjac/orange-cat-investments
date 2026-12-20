import 'package:flutter_test/flutter_test.dart';
import 'package:oci_field_maintenance/services/cookie_jar.dart';

void main() {
  group('CookieJar Tests', () {
    test('parses comma-joined Set-Cookie headers with RFC-1123 Expires dates', () {
      const combined =
          '__Host-employee-session=sess-abc123; Path=/; HttpOnly; Secure; SameSite=Lax; Expires=Wed, 21 Oct 2026 07:28:00 GMT, '
          'employee_csrf_token=csrf-xyz789; Path=/; Secure; SameSite=Lax; Expires=Thu, 22 Oct 2026 07:28:00 GMT';

      final jar = CookieJar();
      jar.absorbSetCookieHeader(combined);

      expect(jar.sessionCookieValue, 'sess-abc123');
      expect(jar.csrfTokenValue, 'csrf-xyz789');
      expect(jar.hasSession, isTrue);
      expect(jar.toCookieHeader(), contains('__Host-employee-session=sess-abc123'));
      expect(jar.toCookieHeader(), contains('employee_csrf_token=csrf-xyz789'));
    });

    test('expires cookies when Max-Age<=0 or value is empty', () {
      final jar = CookieJar.fromCookieHeader(
        '__Host-employee-session=sess-1; employee_csrf_token=csrf-1',
      );
      expect(jar.hasSession, isTrue);

      jar.absorbSetCookieHeader(
        '__Host-employee-session=; Path=/; Max-Age=0, employee_csrf_token=deleted; Max-Age=-1',
      );

      expect(jar.hasSession, isFalse);
      expect(jar.csrfTokenValue, isNull);
      expect(jar.toCookieHeader(), isEmpty);
    });
  });
}
