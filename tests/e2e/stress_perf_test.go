package e2e

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	stressNamespace       = "e2e-stress"
	defaultStressImage    = "python:3.12-alpine"
	defaultPerfReportPath = "/tmp/dx-view-perf-benchmark.json"
	benchWarmupRuns       = 1
	benchTimedRuns        = 5
	benchMaxP95Ms         = 30000.0
	benchMaxCHPeakMemMiB  = 512.0
)

var perfBenchmarkViews = []string{
	"sbob_topology",
	"shadow_sbob",
	"process_forest",
	"shadow_trace",
	"fragment_detail",
	"shadow_profiles",
	"fullchain",
}

// stressEchoPy serves HTTP (:8080), WebSocket upgrade + masked text frame echo (:8080),
// and TLS/HTTPS (:8443) using only the Python 3 standard library.
const stressEchoPy = `
import base64
import hashlib
import socket
import ssl
import struct
import threading

WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

def recv_exact(conn, n):
    buf = b""
    while len(buf) < n:
        chunk = conn.recv(n - len(buf))
        if not chunk:
            return None
        buf += chunk
    return buf

def handle_ws(conn):
    while True:
        hdr = recv_exact(conn, 2)
        if not hdr:
            break
        opcode = hdr[0] & 0x0F
        masked = (hdr[1] & 0x80) != 0
        length = hdr[1] & 0x7F
        if length == 126:
            ext = recv_exact(conn, 2)
            if not ext:
                break
            length = struct.unpack("!H", ext)[0]
        elif length == 127:
            ext = recv_exact(conn, 8)
            if not ext:
                break
            length = struct.unpack("!Q", ext)[0]
        mask_key = recv_exact(conn, 4) if masked else b"\x00\x00\x00\x00"
        if masked and not mask_key:
            break
        payload = recv_exact(conn, length) if length else b""
        if payload is None:
            break
        if masked:
            payload = bytes(b ^ mask_key[i % 4] for i, b in enumerate(payload))
        if opcode == 0x8:
            break
        if opcode == 0x1:
            resp = bytearray([0x81])
            n = len(payload)
            if n < 126:
                resp.append(n)
            elif n < 65536:
                resp.append(126)
                resp.extend(struct.pack("!H", n))
            else:
                resp.append(127)
                resp.extend(struct.pack("!Q", n))
            resp.extend(payload)
            conn.sendall(resp)

def handle_conn(conn):
    try:
        conn.settimeout(5.0)
        data = b""
        while b"\r\n\r\n" not in data and len(data) < 16384:
            chunk = conn.recv(4096)
            if not chunk:
                return
            data += chunk
        header_block = data.split(b"\r\n\r\n", 1)[0].decode("latin1", "ignore")
        lines = header_block.split("\r\n")
        headers = {}
        for line in lines[1:]:
            if ":" in line:
                k, v = line.split(":", 1)
                headers[k.strip().lower()] = v.strip()
        if headers.get("upgrade", "").lower() == "websocket" and "sec-websocket-key" in headers:
            accept = base64.b64encode(
                hashlib.sha1((headers["sec-websocket-key"] + WS_GUID).encode("ascii")).digest()
            ).decode("ascii")
            conn.sendall((
                "HTTP/1.1 101 Switching Protocols\r\n"
                "Upgrade: websocket\r\n"
                "Connection: Upgrade\r\n"
                f"Sec-WebSocket-Accept: {accept}\r\n\r\n"
            ).encode("ascii"))
            handle_ws(conn)
            return
        body = b"ok\n"
        conn.sendall((
            "HTTP/1.1 200 OK\r\n"
            "Content-Type: text/plain\r\n"
            f"Content-Length: {len(body)}\r\n"
            "Connection: close\r\n\r\n"
        ).encode("ascii") + body)
    except Exception:
        pass
    finally:
        try:
            conn.close()
        except Exception:
            pass

def serve(port, tls_ctx=None):
    srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    srv.bind(("0.0.0.0", port))
    srv.listen(128)
    while True:
        conn, _ = srv.accept()
        if tls_ctx is not None:
            try:
                conn = tls_ctx.wrap_socket(conn, server_side=True)
            except Exception:
                conn.close()
                continue
        threading.Thread(target=handle_conn, args=(conn,), daemon=True).start()

ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(certfile="/tls/tls.crt", keyfile="/tls/tls.key")
threading.Thread(target=serve, args=(8443, ctx), daemon=True).start()
serve(8080, None)
`

// stressClientPy executes either phase1 (steady baseline) or phase2 (concurrent burst + off-profile execs/reads).
const stressClientPy = `
import base64
import concurrent.futures
import os
import socket
import ssl
import struct
import subprocess
import sys
import time

HOST = os.environ.get("TARGET_HOST", "stress-echo.e2e-stress.svc.cluster.local")

def do_dns():
    try:
        socket.getaddrinfo(HOST, 8080)
    except Exception:
        pass

def do_http():
    try:
        s = socket.create_connection((HOST, 8080), timeout=2.0)
        s.sendall(f"GET /echo HTTP/1.1\r\nHost: {HOST}\r\nConnection: close\r\n\r\n".encode("ascii"))
        s.recv(1024)
        s.close()
    except Exception:
        pass

def do_tls():
    try:
        ctx = ssl._create_unverified_context()
        raw = socket.create_connection((HOST, 8443), timeout=2.0)
        s = ctx.wrap_socket(raw, server_hostname=HOST)
        s.sendall(f"GET /tls HTTP/1.1\r\nHost: {HOST}\r\nConnection: close\r\n\r\n".encode("ascii"))
        s.recv(1024)
        s.close()
    except Exception:
        pass

def do_ws(msg=b"stress-ping"):
    try:
        s = socket.create_connection((HOST, 8080), timeout=2.0)
        key = base64.b64encode(os.urandom(16)).decode("ascii")
        s.sendall((
            f"GET /ws HTTP/1.1\r\nHost: {HOST}\r\n"
            "Upgrade: websocket\r\nConnection: Upgrade\r\n"
            f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n"
        ).encode("ascii"))
        s.recv(1024)
        mask = os.urandom(4)
        frame = bytearray([0x81, 0x80 | len(msg)])
        frame.extend(mask)
        frame.extend(bytes(b ^ mask[i % 4] for i, b in enumerate(msg)))
        s.sendall(frame)
        s.recv(1024)
        s.sendall(bytearray([0x88, 0x80]) + os.urandom(4))
        s.close()
    except Exception:
        pass

def do_baseline_exec():
    try:
        subprocess.run(["cat", "/etc/hosts"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=2)
    except Exception:
        pass

def do_burst_exec(_):
    try:
        subprocess.run(
            ["sh", "-c", "id; uname -a; cat /etc/hosts; /usr/bin/env >/dev/null; cat /etc/crontab 2>/dev/null || cat /etc/passwd >/dev/null"],
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=3,
        )
    except Exception:
        pass

mode = sys.argv[1] if len(sys.argv) > 1 else "phase1"
duration = int(sys.argv[2]) if len(sys.argv) > 2 else 25
deadline = time.time() + duration

if mode == "phase1":
    iters = 0
    while time.time() < deadline:
        do_dns()
        do_http()
        do_tls()
        do_ws(b"baseline")
        do_baseline_exec()
        iters += 1
        time.sleep(0.5)
    print(f"phase1_iters={iters}")
else:
    exec_count = 0
    net_count = 0
    with concurrent.futures.ThreadPoolExecutor(max_workers=8) as pool:
        while time.time() < deadline:
            futs = [pool.submit(do_burst_exec, i) for i in range(12)]
            for _ in range(4):
                futs.append(pool.submit(do_dns))
                futs.append(pool.submit(do_http))
                futs.append(pool.submit(do_tls))
                futs.append(pool.submit(do_ws, b"burst-frame"))
                net_count += 4
            for f in futs:
                f.result()
            exec_count += 12
    print(f"phase2_execs={exec_count} phase2_net={net_count}")
`

type viewPerfResult struct {
	View             string  `json:"view"`
	WarmupRuns       int     `json:"warmup_runs"`
	Runs             int     `json:"runs"`
	OutputTables     int     `json:"output_tables"`
	TotalRows        int     `json:"total_rows"`
	MinMs            float64 `json:"min_ms"`
	P50Ms            float64 `json:"p50_ms"`
	P95Ms            float64 `json:"p95_ms"`
	MaxMs            float64 `json:"max_ms"`
	CHQueriesPerLoad float64 `json:"ch_queries_per_load"`
	CHReadRows       float64 `json:"ch_read_rows_per_load"`
	CHReadMiB        float64 `json:"ch_read_mib_per_load"`
	CHPeakMemMiB     float64 `json:"ch_peak_mem_mib"`
	CHExceptions     int64   `json:"ch_exceptions"`
}

type perfBenchmarkReport struct {
	Timestamp          string           `json:"timestamp"`
	ViewsDir           string           `json:"views_dir"`
	ConcurrentErrors   int              `json:"concurrent_errors"`
	NewPodRestarts     int              `json:"new_pod_restarts"`
	NewOOMKills        int              `json:"new_oom_kills"`
	SequentialResults  []viewPerfResult `json:"sequential_results"`
	ConcurrentDuration float64          `json:"concurrent_wall_ms"`
}

type containerHealthSnapshot struct {
	Restarts int
	OOMKills int
}

func generateSelfSignedTLS() (certPEM, keyPEM string, err error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return "", "", err
	}
	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "stress-echo.e2e-stress.svc.cluster.local"},
		NotBefore:    time.Now().Add(-1 * time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"stress-echo", "stress-echo.e2e-stress.svc", "stress-echo.e2e-stress.svc.cluster.local", "localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		return "", "", err
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return "", "", err
	}
	cPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	kPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return string(cPEM), string(kPEM), nil
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	idx := int(math.Ceil((p/100.0)*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func snapshotClusterHealth(t *testing.T) map[string]containerHealthSnapshot {
	t.Helper()
	snap := make(map[string]containerHealthSnapshot)
	for _, ns := range []string{clickHouseNS(), "pl", "honey"} {
		out, err := kubectlRun("", "-n", ns, "get", "pods", "-o", "json")
		if err != nil {
			t.Logf("warning: snapshotClusterHealth failed in %s: %v", ns, err)
			continue
		}
		var doc struct {
			Items []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
				Status struct {
					ContainerStatuses []struct {
						Name         string `json:"name"`
						RestartCount int    `json:"restartCount"`
						LastState    struct {
							Terminated *struct {
								Reason string `json:"reason"`
							} `json:"terminated"`
						} `json:"lastState"`
						State struct {
							Terminated *struct {
								Reason string `json:"reason"`
							} `json:"terminated"`
						} `json:"state"`
					} `json:"containerStatuses"`
				} `json:"status"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Logf("warning: parse pods json in %s: %v", ns, err)
			continue
		}
		for _, p := range doc.Items {
			for _, cs := range p.Status.ContainerStatuses {
				oom := 0
				if cs.LastState.Terminated != nil && cs.LastState.Terminated.Reason == "OOMKilled" {
					oom++
				}
				if cs.State.Terminated != nil && cs.State.Terminated.Reason == "OOMKilled" {
					oom++
				}
				key := ns + "/" + p.Metadata.Name + ":" + cs.Name
				snap[key] = containerHealthSnapshot{Restarts: cs.RestartCount, OOMKills: oom}
			}
		}
	}
	return snap
}

func compileDXView(t *testing.T, viewsDir, name, dsn string) (string, int) {
	t.Helper()
	pxlPath := filepath.Join(viewsDir, name, name+".pxl")
	visPath := filepath.Join(viewsDir, name, "vis.json")
	pxlBytes, err := os.ReadFile(pxlPath)
	if err != nil {
		t.Fatalf("read %s: %v", pxlPath, err)
	}
	visBytes, err := os.ReadFile(visPath)
	if err != nil {
		t.Fatalf("read %s: %v", visPath, err)
	}
	var vis visSpec
	if err := json.Unmarshal(visBytes, &vis); err != nil {
		t.Fatalf("parse %s: %v", visPath, err)
	}
	compiled, nCalls, err := compileViewPxL(string(pxlBytes), vis, dsn)
	if err != nil {
		t.Fatalf("compile view dx/%s: %v", name, err)
	}
	return compiled, nCalls
}

func ensureBoundRuntimeProfile(t *testing.T) {
	t.Helper()
	// If bob-auto-sbob CronJob is deployed, run a one-shot Job first.
	if _, err := kubectlRun("", "-n", "honey", "get", "cronjob", "bob-auto-sbob"); err == nil {
		jobName := "e2e-auto-sbob-run"
		_, _ = kubectlRun("", "-n", "honey", "delete", "job", jobName, "--ignore-not-found=true")
		if _, err := kubectlRun("", "-n", "honey", "create", "job", "--from=cronjob/bob-auto-sbob", jobName); err != nil {
			t.Logf("warning: create job from cronjob/bob-auto-sbob failed: %v", err)
		} else {
			t.Cleanup(func() {
				_, _ = kubectlRun("", "-n", "honey", "delete", "job", jobName, "--ignore-not-found=true")
			})
			if _, err := kubectlRun("", "-n", "honey", "wait", "--for=condition=complete", "job/"+jobName, "--timeout=90s"); err != nil {
				t.Logf("warning: wait for job/%s completion: %v", jobName, err)
			}
		}
	} else {
		t.Logf("cronjob/bob-auto-sbob not present (expected when bobAutoSBoB.image.repository is unset); binding baseline RuntimeProfile directly")
	}

	// Ensure stress-client has a bound profiles.sbob/v1beta1 RuntimeProfile so SBoB views always have bound data.
	existingLabel, err := kubectlRun("", "-n", stressNamespace, "get", "deploy", "stress-client", "-o", "jsonpath={.spec.template.metadata.labels.sbob/user-defined-profile}")
	if err == nil && strings.TrimSpace(existingLabel) != "" {
		t.Logf("stress-client already bound to RuntimeProfile %q", strings.TrimSpace(existingLabel))
		return
	}

	const profileName = "e2e-stress-client-sbob"
	rpManifest := fmt.Sprintf(`apiVersion: profiles.sbob/v1beta1
kind: RuntimeProfile
metadata:
  name: %s
  namespace: %s
  annotations:
    sbob/completion: complete
    sbob/status: ready
    sbob/workload-container-type: containers
  labels:
    sbob/workload-api-group: apps
    sbob/workload-api-version: v1
    sbob/workload-container-name: stress-client
    sbob/workload-kind: Deployment
    sbob/workload-name: stress-client
    sbob/workload-namespace: %s
spec:
  architectures:
    - amd64
  execs:
    - path: /usr/local/bin/python3
      args: ["python3"]
    - path: /bin/cat
      args: ["cat", "/etc/hosts"]
  opens:
    - path: /etc/hosts
      flags: ["O_RDONLY"]
    - path: /etc/resolv.conf
      flags: ["O_RDONLY"]
`, profileName, stressNamespace, stressNamespace)
	if _, err := kubectlRun(rpManifest, "apply", "-f", "-"); err != nil {
		t.Logf("warning: apply RuntimeProfile %s/%s failed: %v", stressNamespace, profileName, err)
		return
	}
	patch := fmt.Sprintf(`{"spec":{"template":{"metadata":{"labels":{"sbob/user-defined-profile":"%s"}}}}}`, profileName)
	if _, err := kubectlRun("", "-n", stressNamespace, "patch", "deploy", "stress-client", "-p", patch); err != nil {
		t.Logf("warning: patch stress-client binding label failed: %v", err)
		return
	}
	if _, err := kubectlRun("", "-n", stressNamespace, "rollout", "status", "deploy/stress-client", "--timeout=90s"); err != nil {
		t.Logf("warning: rollout status deploy/stress-client after binding: %v", err)
	}
	t.Logf("Bound RuntimeProfile %s/%s to deployment/stress-client", stressNamespace, profileName)
}

func deployStressWorkload(t *testing.T) {
	t.Helper()
	image := envOr("E2E_STRESS_IMAGE", defaultStressImage)

	certPEM, keyPEM, err := generateSelfSignedTLS()
	if err != nil {
		t.Fatalf("generate self-signed TLS cert: %v", err)
	}

	nsYAML := fmt.Sprintf(`apiVersion: v1
kind: Namespace
metadata:
  name: %s
`, stressNamespace)
	if _, err := kubectlRun(nsYAML, "apply", "-f", "-"); err != nil {
		t.Fatalf("create namespace %s: %v", stressNamespace, err)
	}
	t.Cleanup(func() {
		_, _ = kubectlRun("", "delete", "namespace", stressNamespace, "--wait=false", "--ignore-not-found=true")
	})

	secretYAML := fmt.Sprintf(`apiVersion: v1
kind: Secret
metadata:
  name: stress-tls
  namespace: %s
type: kubernetes.io/tls
data:
  tls.crt: %s
  tls.key: %s
`, stressNamespace,
		base64.StdEncoding.EncodeToString([]byte(certPEM)),
		base64.StdEncoding.EncodeToString([]byte(keyPEM)),
	)
	if _, err := kubectlRun(secretYAML, "apply", "-f", "-"); err != nil {
		t.Fatalf("apply stress-tls secret: %v", err)
	}

	cmYAML := fmt.Sprintf(`apiVersion: v1
kind: ConfigMap
metadata:
  name: stress-scripts
  namespace: %s
data:
  echo.py: |
%s
  client.py: |
%s
`, stressNamespace, indentBlock(stressEchoPy, 4), indentBlock(stressClientPy, 4))
	if _, err := kubectlRun(cmYAML, "apply", "-f", "-"); err != nil {
		t.Fatalf("apply stress-scripts configmap: %v", err)
	}

	workloadsYAML := fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: stress-echo
  namespace: %s
spec:
  replicas: 1
  selector:
    matchLabels:
      app: stress-echo
  template:
    metadata:
      labels:
        app: stress-echo
        sbob/learning-period: "45s"
    spec:
      containers:
        - name: stress-echo
          image: %s
          imagePullPolicy: IfNotPresent
          command: ["python3", "/scripts/echo.py"]
          ports:
            - containerPort: 8080
              name: http
            - containerPort: 8443
              name: https
          resources:
            requests: {cpu: 25m, memory: 32Mi}
            limits: {cpu: 500m, memory: 128Mi}
          volumeMounts:
            - name: scripts
              mountPath: /scripts
              readOnly: true
            - name: tls
              mountPath: /tls
              readOnly: true
      volumes:
        - name: scripts
          configMap:
            name: stress-scripts
        - name: tls
          secret:
            secretName: stress-tls
---
apiVersion: v1
kind: Service
metadata:
  name: stress-echo
  namespace: %s
spec:
  selector:
    app: stress-echo
  ports:
    - name: http
      port: 8080
      targetPort: 8080
    - name: https
      port: 8443
      targetPort: 8443
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: stress-client
  namespace: %s
spec:
  replicas: 1
  selector:
    matchLabels:
      app: stress-client
  template:
    metadata:
      labels:
        app: stress-client
        sbob/learning-period: "45s"
    spec:
      containers:
        - name: stress-client
          image: %s
          imagePullPolicy: IfNotPresent
          command: ["python3", "-c", "import time; time.sleep(3600)"]
          env:
            - name: TARGET_HOST
              value: stress-echo.%s.svc.cluster.local
          resources:
            requests: {cpu: 25m, memory: 32Mi}
            limits: {cpu: "1", memory: 256Mi}
          volumeMounts:
            - name: scripts
              mountPath: /scripts
              readOnly: true
      volumes:
        - name: scripts
          configMap:
            name: stress-scripts
`, stressNamespace, image, stressNamespace, stressNamespace, image, stressNamespace)
	if _, err := kubectlRun(workloadsYAML, "apply", "-f", "-"); err != nil {
		t.Fatalf("apply stress deployments: %v", err)
	}

	if _, err := kubectlRun("", "-n", stressNamespace, "rollout", "status", "deploy/stress-echo", "--timeout=120s"); err != nil {
		t.Fatalf("wait for deploy/stress-echo: %v", err)
	}
	if _, err := kubectlRun("", "-n", stressNamespace, "rollout", "status", "deploy/stress-client", "--timeout=120s"); err != nil {
		t.Fatalf("wait for deploy/stress-client: %v", err)
	}
}

func indentBlock(s string, spaces int) string {
	pad := strings.Repeat(" ", spaces)
	lines := strings.Split(strings.TrimPrefix(s, "\n"), "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = pad + l
		}
	}
	return strings.Join(lines, "\n")
}

func queryCHStats(pod, startTS string, runs int) (qPerLoad, readRowsPerLoad, readMiBPerLoad, peakMemMiB float64, exceptions int64, err error) {
	if _, err := chExec(pod, "SYSTEM FLUSH LOGS"); err != nil {
		return 0, 0, 0, 0, 0, fmt.Errorf("SYSTEM FLUSH LOGS: %w", err)
	}
	q := fmt.Sprintf(`SELECT
  countIf(type = 'QueryFinish'),
  sumIf(read_rows, type = 'QueryFinish'),
  sumIf(read_bytes, type = 'QueryFinish') / 1048576.0,
  maxIf(memory_usage, type = 'QueryFinish') / 1048576.0,
  countIf(type = 'ExceptionWhileProcessing')
FROM system.query_log
WHERE user = 'forensic_analyst'
  AND type IN ('QueryFinish', 'ExceptionWhileProcessing')
  AND event_time_microseconds >= toDateTime64('%s', 9)`, startTS)
	out, err := chExec(pod, q)
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	fields := strings.Split(strings.TrimSpace(out), "\t")
	if len(fields) < 5 {
		return 0, 0, 0, 0, 0, fmt.Errorf("unexpected query_log row: %q", out)
	}
	qCount, _ := strconv.ParseFloat(fields[0], 64)
	rRows, _ := strconv.ParseFloat(fields[1], 64)
	rMiB, _ := strconv.ParseFloat(fields[2], 64)
	pMem, _ := strconv.ParseFloat(fields[3], 64)
	exc, _ := strconv.ParseInt(fields[4], 10, 64)
	denom := float64(runs)
	if denom <= 0 {
		denom = 1
	}
	return qCount / denom, rRows / denom, rMiB / denom, pMem, exc, nil
}

func TestStressAndDXViewPerfBenchmark(t *testing.T) {
	if isStandalonePEMMode() {
		t.Skip("skipping Cloud/Broker test in standalone-pem mode")
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("E2E_RUN_STRESS_BENCHMARK")), "false") {
		t.Skip("E2E_RUN_STRESS_BENCHMARK=false")
	}

	vz := getVizierClient(t)
	pod := clickHousePod()
	dsn := envOr("PX_CH_DSN", defaultCHDSN)
	viewsDir := strings.TrimSpace(os.Getenv("PXL_DX_VIEWS_DIR"))
	if viewsDir == "" {
		t.Fatalf("PXL_DX_VIEWS_DIR environment variable is required")
	}

	// Build target view list (include evidence_graph only if still present).
	targetViews := append([]string(nil), perfBenchmarkViews...)
	if info, err := os.Stat(filepath.Join(viewsDir, "evidence_graph")); err == nil && info.IsDir() {
		targetViews = append(targetViews, "evidence_graph")
	} else {
		t.Logf("Skipping decommissioned dx/evidence_graph (not present in %s)", viewsDir)
	}

	// Phase 1: Deploy stress workload, drive baseline, bind SBoB, then run burst load.
	t.Log("Phase 1: Deploying e2e-stress workload (HTTP, WebSocket, TLS, DNS, process/file activity)")
	deployStressWorkload(t)

	t.Log("Phase 1a: Running 50s baseline traffic for bob-daemon ContainerProfile learning")
	if out, err := kubectlRun("", "-n", stressNamespace, "exec", "deploy/stress-client", "--", "python3", "/scripts/client.py", "phase1", "50"); err != nil {
		t.Fatalf("phase1 baseline client failed: %v", err)
	} else {
		t.Logf("Phase 1a output: %s", strings.TrimSpace(out))
	}

	t.Log("Phase 1b: Triggering bob-auto-sbob (if deployed) and ensuring bound RuntimeProfile")
	ensureBoundRuntimeProfile(t)

	t.Log("Phase 1c: Running 30s burst stress load (150+ rapid execs, DNS, HTTP, TLS, WebSocket, off-profile reads)")
	if out, err := kubectlRun("", "-n", stressNamespace, "exec", "deploy/stress-client", "--", "python3", "/scripts/client.py", "phase2", "30"); err != nil {
		t.Fatalf("phase2 burst client failed: %v", err)
	} else {
		t.Logf("Phase 1c output: %s", strings.TrimSpace(out))
	}

	t.Log("Waiting 15s for adaptive-export and dx-daemon batches to flush to ClickHouse...")
	time.Sleep(15 * time.Second)

	// Phase 2: Sequential multi-iteration benchmark per view with ClickHouse query_log profiling.
	compiledViews := make(map[string]string, len(targetViews))
	var results []viewPerfResult
	for _, view := range targetViews {
		compiled, nCalls := compileDXView(t, viewsDir, view, dsn)
		compiledViews[view] = compiled

		t.Run("bench/dx/"+view, func(t *testing.T) {
			// Warmup run (excluded from timed stats & query_log window).
			for w := 0; w < benchWarmupRuns; w++ {
				if _, _, dur, err := execPxL(vz, compiled, 60*time.Second); err != nil {
					t.Fatalf("warmup %d failed for dx/%s (funcs=%d dur=%s): %v", w+1, view, nCalls, dur.Round(time.Millisecond), err)
				}
			}

			tsOut, err := chExec(pod, "SELECT toString(now64(9))")
			if err != nil {
				t.Fatalf("read ClickHouse now64(9): %v", err)
			}
			startTS := strings.TrimSpace(tsOut)

			dursMs := make([]float64, 0, benchTimedRuns)
			lastTables := 0
			lastRows := 0
			for i := 0; i < benchTimedRuns; i++ {
				rowsMap, _, dur, err := execPxL(vz, compiled, 60*time.Second)
				if err != nil {
					t.Fatalf("run %d/%d failed for dx/%s (dur=%s): %v", i+1, benchTimedRuns, view, dur.Round(time.Millisecond), err)
				}
				dursMs = append(dursMs, float64(dur.Microseconds())/1000.0)
				lastTables = len(rowsMap)
				total := 0
				for _, r := range rowsMap {
					total += len(r)
				}
				lastRows = total
			}
			sort.Float64s(dursMs)

			qPerLoad, rRows, rMiB, peakMemMiB, exc, err := queryCHStats(pod, startTS, benchTimedRuns)
			if err != nil {
				t.Fatalf("query ClickHouse system.query_log for dx/%s: %v", view, err)
			}

			res := viewPerfResult{
				View:             "dx/" + view,
				WarmupRuns:       benchWarmupRuns,
				Runs:             benchTimedRuns,
				OutputTables:     lastTables,
				TotalRows:        lastRows,
				MinMs:            dursMs[0],
				P50Ms:            percentile(dursMs, 50),
				P95Ms:            percentile(dursMs, 95),
				MaxMs:            dursMs[len(dursMs)-1],
				CHQueriesPerLoad: qPerLoad,
				CHReadRows:       rRows,
				CHReadMiB:        rMiB,
				CHPeakMemMiB:     peakMemMiB,
				CHExceptions:     exc,
			}
			results = append(results, res)

			t.Logf("dx/%s: rows=%d tables=%d p50=%.1fms p95=%.1fms max=%.1fms ch_q=%.1f ch_read=%.2fMiB ch_peak=%.2fMiB ch_exc=%d",
				view, res.TotalRows, res.OutputTables, res.P50Ms, res.P95Ms, res.MaxMs,
				res.CHQueriesPerLoad, res.CHReadMiB, res.CHPeakMemMiB, res.CHExceptions)

			if res.P95Ms > benchMaxP95Ms {
				t.Errorf("dx/%s p95=%.1fms exceeds %.0fms budget", view, res.P95Ms, benchMaxP95Ms)
			}
			if res.CHExceptions > 0 {
				t.Errorf("dx/%s triggered %d ClickHouse ExceptionWhileProcessing event(s)", view, res.CHExceptions)
			}
			if res.CHPeakMemMiB >= benchMaxCHPeakMemMiB {
				t.Errorf("dx/%s ClickHouse peak memory %.2f MiB >= %.0f MiB limit", view, res.CHPeakMemMiB, benchMaxCHPeakMemMiB)
			}
		})
	}

	// Concurrent stress pass: execute all benchmarked views simultaneously.
	beforeHealth := snapshotClusterHealth(t)
	concStart := time.Now()
	var wg sync.WaitGroup
	errCh := make(chan error, len(targetViews))
	for _, view := range targetViews {
		view := view
		compiled := compiledViews[view]
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, dur, err := execPxL(vz, compiled, 90*time.Second); err != nil {
				errCh <- fmt.Errorf("concurrent dx/%s failed after %s: %w", view, dur.Round(time.Millisecond), err)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	concWallMs := float64(time.Since(concStart).Microseconds()) / 1000.0

	var concErrs []error
	for err := range errCh {
		concErrs = append(concErrs, err)
		t.Errorf("%v", err)
	}

	afterHealth := snapshotClusterHealth(t)
	newRestarts := 0
	newOOMs := 0
	for k, after := range afterHealth {
		before := beforeHealth[k]
		if after.Restarts > before.Restarts {
			newRestarts += after.Restarts - before.Restarts
			t.Errorf("container %s restarted during concurrent pass (%d -> %d)", k, before.Restarts, after.Restarts)
		}
		if after.OOMKills > before.OOMKills {
			newOOMs += after.OOMKills - before.OOMKills
			t.Errorf("container %s OOMKilled during concurrent pass (%d -> %d)", k, before.OOMKills, after.OOMKills)
		}
	}

	// Emit JSON + Markdown report.
	report := perfBenchmarkReport{
		Timestamp:          time.Now().UTC().Format(time.RFC3339),
		ViewsDir:           viewsDir,
		ConcurrentErrors:   len(concErrs),
		NewPodRestarts:     newRestarts,
		NewOOMKills:        newOOMs,
		SequentialResults:  results,
		ConcurrentDuration: concWallMs,
	}
	reportPath := envOr("E2E_PERF_REPORT_JSON", defaultPerfReportPath)
	if data, err := json.MarshalIndent(report, "", "  "); err != nil {
		t.Errorf("marshal perf report: %v", err)
	} else if err := os.WriteFile(reportPath, data, 0o644); err != nil {
		t.Errorf("write perf report %s: %v", reportPath, err)
	} else {
		t.Logf("Wrote perf benchmark JSON report to %s", reportPath)
	}

	var md strings.Builder
	md.WriteString("### `dx/*` View Performance Benchmark\n\n")
	md.WriteString("| View | Runs | Rows | p50 (ms) | p95 (ms) | Max (ms) | CH Queries/Load | CH Read (MiB) | CH Peak Mem (MiB) |\n")
	md.WriteString("| :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, r := range results {
		fmt.Fprintf(&md, "| `%s` | %d | %d | %.1f | %.1f | %.1f | %.1f | %.2f | %.2f |\n",
			r.View, r.Runs, r.TotalRows, r.P50Ms, r.P95Ms, r.MaxMs, r.CHQueriesPerLoad, r.CHReadMiB, r.CHPeakMemMiB)
	}
	fmt.Fprintf(&md, "\nConcurrent pass (%d views in parallel): wall=%.1f ms, errors=%d, new_restarts=%d, new_oom_kills=%d\n",
		len(targetViews), concWallMs, len(concErrs), newRestarts, newOOMs)

	fmt.Print(md.String())
	if summaryPath := strings.TrimSpace(os.Getenv("GITHUB_STEP_SUMMARY")); summaryPath != "" {
		f, err := os.OpenFile(summaryPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = f.WriteString("\n" + md.String() + "\n")
			_ = f.Close()
		}
	}
}
