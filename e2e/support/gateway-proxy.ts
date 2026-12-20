import http from 'node:http';
import net from 'node:net';

export interface GatewayProxyHandle {
  port: number;
  close: () => Promise<void>;
}

function isOciHost(hostname: string): boolean {
  const h = hostname.toLowerCase();
  return h === 'oci.local' || h.endsWith('.oci.local');
}

/**
 * Starts an unprivileged HTTP CONNECT tunnel on 127.0.0.1 so Playwright's
 * Chromium routes canonical *.oci.local:443 URLs (matching ZITADEL/Forgejo
 * OIDC redirect URIs) to `${ingressIp}:${gatewayPort}` without /etc/hosts or root.
 */
export async function startGatewayConnectProxy({
  listenPort = 18443,
  ingressIp = '127.0.0.1',
  gatewayPort = 443,
}: {
  listenPort?: number;
  ingressIp?: string;
  gatewayPort?: number;
} = {}): Promise<GatewayProxyHandle> {
  const sockets = new Set<net.Socket>();
  const trackSocket = (sock: net.Socket) => {
    sockets.add(sock);
    sock.once('close', () => sockets.delete(sock));
  };

  const server = http.createServer((_req, res) => {
    res.writeHead(405, { 'Content-Type': 'text/plain' });
    res.end('CONNECT proxy only');
  });

  server.on('connection', trackSocket);

  server.on('connect', (req, clientSocket, head) => {
    trackSocket(clientSocket as net.Socket);
    const rawTarget = req.url || '';
    const lastColon = rawTarget.lastIndexOf(':');
    const host = lastColon > 0 ? rawTarget.slice(0, lastColon) : rawTarget;
    const reqPort = lastColon > 0 ? Number(rawTarget.slice(lastColon + 1)) || 443 : 443;

    const targetHost = isOciHost(host) ? ingressIp : host;
    const targetPort = isOciHost(host) && reqPort === 443 ? gatewayPort : reqPort;

    const upstream = net.connect(targetPort, targetHost, () => {
      trackSocket(upstream);
      clientSocket.write('HTTP/1.1 200 Connection Established\r\n\r\n');
      if (head && head.length > 0) {
        upstream.write(head);
      }
      upstream.pipe(clientSocket);
      clientSocket.pipe(upstream);
    });

    upstream.on('error', () => {
      clientSocket.destroy();
    });
    clientSocket.on('error', () => {
      upstream.destroy();
    });
  });

  await new Promise<void>((resolve, reject) => {
    server.once('error', reject);
    server.listen(listenPort, '127.0.0.1', () => {
      server.removeListener('error', reject);
      resolve();
    });
  });

  const addr = server.address();
  const port = typeof addr === 'object' && addr ? addr.port : listenPort;

  return {
    port,
    close: () =>
      new Promise<void>((resolve) => {
        for (const sock of sockets) {
          sock.destroy();
        }
        sockets.clear();
        if (typeof server.closeAllConnections === 'function') {
          server.closeAllConnections();
        }
        server.close(() => resolve());
      }),
  };
}
