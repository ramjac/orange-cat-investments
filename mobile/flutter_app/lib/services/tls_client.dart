import 'dart:convert';
import 'dart:io';
import 'package:http/http.dart' as http;
import 'package:http/io_client.dart';
import '../certs/oci_lan_root_ca.dart';

/// Builds a TLS [SecurityContext] trusting system roots (`withTrustedRoots: true`)
/// plus the bundled Orange Cat Investments Intranet Root CA so mobile clients
/// validate `*.oci.local` and `dev.*.oci.local` strictly without disabling
/// hostname or certificate verification.
SecurityContext createOciSecurityContext({String caPem = ociLanRootCaPem}) {
  final ctx = SecurityContext(withTrustedRoots: true);
  final trimmed = caPem.trim();
  if (trimmed.isNotEmpty) {
    ctx.setTrustedCertificatesBytes(utf8.encode(trimmed));
  }
  return ctx;
}

/// Returns an `http.Client` backed by `dart:io`'s [HttpClient] configured with
/// [createOciSecurityContext]. Certificate verification stays strictly enabled.
http.Client createOciHttpClient({String caPem = ociLanRootCaPem}) {
  final ioClient = HttpClient(context: createOciSecurityContext(caPem: caPem));
  return IOClient(ioClient);
}
