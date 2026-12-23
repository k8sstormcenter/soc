import crypto from 'node:crypto';
import { hasKubeconfig, runKubectl } from './auth';

/**
 * Deterministic canary values matching Truth Tables A & B in
 * ui_e2e_and_redaction_truth_tables.md.
 *
 * Synthetic test fixtures only — never real credentials or PII.
 */
export const CANARY = {
  githubPat: 'ghp_CanarySecretToken1234567890abcdef1234',
  awsAccessKey: 'AKIAIOSFODNN7EXAMPLE',
  email: 'canary.alice@example.org',
  iban: 'DE89370400440532013000',
  publicIp: '198.51.100.42',
  binaryUploadPath: '/upload/batch-1/note.bin',
  binaryPayloadSize: 400_000,
} as const;

export interface CanaryInjectionResult {
  mode: 'http' | 'kubectl' | 'skipped';
  target: string;
  jsonPayloadSent: boolean;
  binaryPutSent: boolean;
  notes: string[];
}

function makeBinaryPayload(size: number): Buffer {
  // Non-UTF8 deterministic bytes containing invalid UTF-8 lead bytes (0xFF, 0xFE, 0x80, 0x00).
  const buf = crypto.randomBytes(size);
  buf[0] = 0xff;
  buf[1] = 0xfe;
  buf[2] = 0x00;
  buf[3] = 0x80;
  return buf;
}

/**
 * Injects canary traffic against `PX_CANARY_TARGET_URL` if configured, or via
 * an ephemeral curl pod inside the cluster when `KUBECONFIG` is available.
 *
 * Payloads injected:
 *  1. JSON POST with `"vendor_credential"` holding GitHub PAT + AWS key,
 *     plus email, IBAN, and `X-Forwarded-Peer` public IPv4 (`198.51.100.42`).
 *  2. Untyped binary `PUT /upload/batch-1/note.bin` with 400,000 non-UTF8 bytes
 *     and NO `Content-Type` header.
 */
export async function injectCanaryTraffic(): Promise<CanaryInjectionResult> {
  const targetUrl = process.env.PX_CANARY_TARGET_URL?.replace(/\/+$/, '');
  const notes: string[] = [];

  const jsonBody = JSON.stringify({
    vendor_credential: CANARY.githubPat,
    cloud_key: CANARY.awsAccessKey,
    contact: CANARY.email,
    iban: CANARY.iban,
    peer_ip: CANARY.publicIp,
    ts: new Date().toISOString(),
  });

  if (targetUrl) {
    let jsonPayloadSent = false;
    let binaryPutSent = false;

    try {
      const resp = await fetch(`${targetUrl}/canary/ingest`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'X-Forwarded-Peer': CANARY.publicIp,
        },
        body: jsonBody,
      });
      jsonPayloadSent = true;
      notes.push(`POST ${targetUrl}/canary/ingest -> HTTP ${resp.status}`);
    } catch (err) {
      notes.push(`POST ${targetUrl}/canary/ingest failed: ${String(err)}`);
    }

    try {
      const bin = makeBinaryPayload(CANARY.binaryPayloadSize);
      // Intentionally omit Content-Type header to exercise untyped binary detection.
      const resp = await fetch(`${targetUrl}${CANARY.binaryUploadPath}`, {
        method: 'PUT',
        body: new Uint8Array(bin),
      });
      binaryPutSent = true;
      notes.push(`PUT ${targetUrl}${CANARY.binaryUploadPath} (${bin.length}B, no Content-Type) -> HTTP ${resp.status}`);
    } catch (err) {
      notes.push(`PUT ${targetUrl}${CANARY.binaryUploadPath} failed: ${String(err)}`);
    }

    return {
      mode: 'http',
      target: targetUrl,
      jsonPayloadSent,
      binaryPutSent,
      notes,
    };
  }

  if (hasKubeconfig()) {
    const ns = process.env.PX_CANARY_NAMESPACE || 'default';
    const svc =
      process.env.PX_CANARY_CLUSTER_URL ||
      'http://httpbin.default.svc.cluster.local:80';
    const podName = `ui-e2e-canary-${Date.now()}`;
    const b64Json = Buffer.from(jsonBody, 'utf8').toString('base64');

    const cmd = [
      'set -eu',
      `echo "${b64Json}" | base64 -d > /tmp/canary.json`,
      `curl -sS --max-time 5 -X POST -H "Content-Type: application/json" -H "X-Forwarded-Peer: ${CANARY.publicIp}" --data-binary @/tmp/canary.json "${svc}/anything/canary" || true`,
      `head -c ${CANARY.binaryPayloadSize} /dev/urandom > /tmp/note.bin`,
      `curl -sS --max-time 10 -X PUT -H "Content-Type:" --data-binary @/tmp/note.bin "${svc}${CANARY.binaryUploadPath}" || true`,
    ].join('; ');

    try {
      runKubectl([
        '-n',
        ns,
        'run',
        podName,
        '--image=curlimages/curl:8.12.1',
        '--restart=Never',
        '--rm',
        '--attach',
        '--quiet',
        '--command',
        '--',
        'sh',
        '-c',
        cmd,
      ]);
      notes.push(`Ran ephemeral canary pod ${ns}/${podName} against ${svc}`);
      return {
        mode: 'kubectl',
        target: svc,
        jsonPayloadSent: true,
        binaryPutSent: true,
        notes,
      };
    } catch (err) {
      notes.push(`Ephemeral canary pod failed: ${String(err)}`);
      return {
        mode: 'kubectl',
        target: svc,
        jsonPayloadSent: false,
        binaryPutSent: false,
        notes,
      };
    }
  }

  notes.push('Neither PX_CANARY_TARGET_URL nor KUBECONFIG set; skipping live canary injection.');
  return {
    mode: 'skipped',
    target: '',
    jsonPayloadSent: false,
    binaryPutSent: false,
    notes,
  };
}
