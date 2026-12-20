/// Lightweight RFC-6265 Set-Cookie parser and Cookie header builder for
/// managing Employee BFF session and Double-Submit CSRF cookies across HTTP requests.
class CookieJar {
  final Map<String, String> _cookies = {};

  CookieJar();

  factory CookieJar.fromCookieHeader(String? cookieHeader) {
    final jar = CookieJar();
    if (cookieHeader != null && cookieHeader.trim().isNotEmpty) {
      for (final part in cookieHeader.split(';')) {
        final idx = part.indexOf('=');
        if (idx <= 0) continue;
        final name = part.substring(0, idx).trim();
        final value = part.substring(idx + 1).trim();
        if (name.isNotEmpty) {
          jar._cookies[name] = value;
        }
      }
    }
    return jar;
  }

  Map<String, String> get cookies => Map.unmodifiable(_cookies);

  String? operator [](String name) => _cookies[name];

  static final RegExp _cookieStartPattern =
      RegExp(r"^\s*[!#$%&'*+\-.^_`|~0-9A-Za-z]+=");

  /// Splits a combined comma-joined Set-Cookie header without breaking on
  /// RFC-1123 Expires dates such as "Wed, 21 Oct 2026 07:28:00 GMT".
  static List<String> splitCombinedSetCookieHeader(String rawHeader) {
    final result = <String>[];
    if (rawHeader.trim().isEmpty) return result;

    var start = 0;
    for (var i = 0; i < rawHeader.length; i++) {
      if (rawHeader[i] != ',') continue;
      final rest = rawHeader.substring(i + 1);
      final nextSemi = rest.indexOf(';');
      final nextComma = rest.indexOf(',');
      var end = rest.length;
      if (nextSemi >= 0 && nextSemi < end) end = nextSemi;
      if (nextComma >= 0 && nextComma < end) end = nextComma;
      final candidate = rest.substring(0, end);
      if (_cookieStartPattern.hasMatch(candidate)) {
        final slice = rawHeader.substring(start, i).trim();
        if (slice.contains('=')) {
          result.add(slice);
          start = i + 1;
        }
      }
    }
    final tail = rawHeader.substring(start).trim();
    if (tail.isNotEmpty) {
      result.add(tail);
    }
    return result;
  }

  /// Parses raw `Set-Cookie` header values (either from `http.BaseResponse`
  /// comma-joined `headers['set-cookie']` or a list of individual headers) and
  /// updates the stored cookie map, honoring `Max-Age<=0` / empty-value deletion.
  void absorbSetCookieHeader(String? rawSetCookieHeader) {
    if (rawSetCookieHeader == null || rawSetCookieHeader.trim().isEmpty) {
      return;
    }
    for (final entry in splitCombinedSetCookieHeader(rawSetCookieHeader)) {
      _absorbSingleSetCookie(entry);
    }
  }

  void _absorbSingleSetCookie(String setCookieLine) {
    final segments = setCookieLine.split(';');
    if (segments.isEmpty) return;

    final pair = segments.first.trim();
    final eqIdx = pair.indexOf('=');
    if (eqIdx <= 0) return;

    final name = pair.substring(0, eqIdx).trim();
    var value = pair.substring(eqIdx + 1).trim();
    if (value.length >= 2 && value.startsWith('"') && value.endsWith('"')) {
      value = value.substring(1, value.length - 1);
    }

    var expired = false;
    for (var i = 1; i < segments.length; i++) {
      final attr = segments[i].trim();
      final lower = attr.toLowerCase();
      if (lower.startsWith('max-age=')) {
        final maxAge = int.tryParse(attr.substring(8).trim());
        if (maxAge != null && maxAge <= 0) {
          expired = true;
        }
      }
    }

    if (expired || value.isEmpty) {
      _cookies.remove(name);
    } else {
      _cookies[name] = value;
    }
  }

  String toCookieHeader() {
    if (_cookies.isEmpty) return '';
    return _cookies.entries.map((e) => '${e.key}=${e.value}').join('; ');
  }

  String? get sessionCookieValue =>
      _cookies['__Host-employee-session'] ??
      _cookies['employee_session_id'] ??
      _cookies['employee_session'];

  String? get csrfTokenValue =>
      _cookies['__Host-employee-csrf-token'] ?? _cookies['employee_csrf_token'];

  bool get hasSession =>
      sessionCookieValue != null && sessionCookieValue!.isNotEmpty;

  void clear() {
    _cookies.clear();
  }
}
