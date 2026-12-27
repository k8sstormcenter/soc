package e2e

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"px.dev/pixie/src/api/go/pxapi"
	"px.dev/pixie/src/api/go/pxapi/types"
)

const (
	defaultCloudAddr    = "soc.k8sstormcenter.com:443"
	defaultCHDSN        = "forensic_analyst@clickhouse-forensic-soc-db.clickhouse.svc.cluster.local:9440/forensic_db"
	defaultKubectlBin   = "kubectl"
	defaultClickHouseNS = "clickhouse"
	defaultCHPod        = "chi-forensic-soc-db-soc-cluster-0-0-0"

	minClickHouseBaseTables = 71
	minClickHouseViews      = 69
	minDXViews              = 22
)

// Mandatory public Stirling + dynamic bpftrace tables expected on a healthy Vizier cluster.
var mandatoryPixieTables = []string{
	"amqp_events",
	"conn_stats",
	"connections",
	"cql_events",
	"creds_change",
	"dentry_cache",
	"dns_events",
	"dx_nsswitch",
	"http_events",
	"jvm_stats",
	"kafka_events.beta",
	"mongodb_events",
	"mux_events",
	"mysql_events",
	"nats_events.beta",
	"network_stats",
	"pgsql_events",
	"probe_status",
	"proc_exit_events",
	"process_forest_v2",
	"process_stats",
	"redis_events",
	"stack_traces.beta",
	"stirling_error",
	"tls_events",
	"websocket_events",
}

var (
	sharedVZOnce sync.Once
	sharedVZ     *pxapi.VizierClient
	sharedVZErr  error
)

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func isStandalonePEMMode() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("PIXIE_MODE")), "standalone-pem")
}

func isTransientCloudErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "DeadlineExceeded") ||
		strings.Contains(msg, "Unavailable") ||
		strings.Contains(msg, "Auth middleware failed") ||
		strings.Contains(msg, "missing table metadata")
}

func hostHasKernelSymbol(sym string) bool {
	data, err := os.ReadFile("/proc/kallsyms")
	if err != nil {
		return true
	}
	needle := " " + sym + "\n"
	needleMod := " " + sym + "\t"
	s := string(data)
	return strings.Contains(s, needle) || strings.Contains(s, needleMod)
}

func kubectlBin() string {
	return envOr("KUBECTL_BIN", defaultKubectlBin)
}

func clickHouseNS() string {
	return envOr("CLICKHOUSE_NS", defaultClickHouseNS)
}

func kubectlRun(stdin string, args ...string) (string, error) {
	cmd := exec.Command(kubectlBin(), args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("%s %s: %w: %s", kubectlBin(), strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func clickHousePod() string {
	if p := strings.TrimSpace(os.Getenv("CLICKHOUSE_POD")); p != "" {
		return p
	}
	out, err := kubectlRun("", "-n", clickHouseNS(), "get", "pods", "-l", "clickhouse.altinity.com/chi=forensic-soc-db", "-o", "jsonpath={.items[0].metadata.name}")
	if err == nil && strings.TrimSpace(out) != "" {
		return strings.TrimSpace(out)
	}
	return defaultCHPod
}

func chExec(pod, query string) (string, error) {
	return kubectlRun("", "exec", "-i", "-n", clickHouseNS(), pod, "--", "clickhouse-client", "--format=TabSeparated", "--query", query)
}

func getVizierClient(t *testing.T) *pxapi.VizierClient {
	t.Helper()
	sharedVZOnce.Do(func() {
		apiKey := strings.TrimSpace(os.Getenv("PX_API_KEY"))
		if apiKey == "" {
			sharedVZErr = fmt.Errorf("PX_API_KEY environment variable is required")
			return
		}
		clusterID := strings.TrimSpace(os.Getenv("PX_CLUSTER_ID"))
		if clusterID == "" {
			sharedVZErr = fmt.Errorf("PX_CLUSTER_ID environment variable is required")
			return
		}
		cloudAddr := envOr("PX_CLOUD_ADDR", defaultCloudAddr)
		ctx := context.Background()
		client, err := pxapi.NewClient(ctx, pxapi.WithAPIKey(apiKey), pxapi.WithCloudAddr(cloudAddr))
		if err != nil {
			sharedVZErr = fmt.Errorf("pxapi.NewClient(%s): %w", cloudAddr, err)
			return
		}
		vz, err := client.NewVizierClient(ctx, clusterID)
		if err != nil {
			sharedVZErr = fmt.Errorf("NewVizierClient(%s): %w", clusterID, err)
			return
		}
		sharedVZ = vz
	})
	if sharedVZErr != nil {
		t.Fatalf("failed to initialize VizierClient: %v", sharedVZErr)
	}
	return sharedVZ
}

type tableRowsMux struct {
	mu     sync.Mutex
	tables map[string][][]string
	cols   map[string][]string
}

func newTableRowsMux() *tableRowsMux {
	return &tableRowsMux{
		tables: make(map[string][][]string),
		cols:   make(map[string][]string),
	}
}

func (m *tableRowsMux) AcceptTable(ctx context.Context, metadata types.TableMetadata) (pxapi.TableRecordHandler, error) {
	colNames := make([]string, len(metadata.ColInfo))
	for i, c := range metadata.ColInfo {
		colNames[i] = c.Name
	}
	m.mu.Lock()
	m.cols[metadata.Name] = colNames
	m.mu.Unlock()
	return &rowsCaptureHandler{mux: m, name: metadata.Name}, nil
}

type rowsCaptureHandler struct {
	mux  *tableRowsMux
	name string
}

func (h *rowsCaptureHandler) HandleInit(ctx context.Context, metadata types.TableMetadata) error {
	return nil
}

func (h *rowsCaptureHandler) HandleRecord(ctx context.Context, r *types.Record) error {
	row := make([]string, len(r.Data))
	for i, d := range r.Data {
		row[i] = d.String()
	}
	h.mux.mu.Lock()
	h.mux.tables[h.name] = append(h.mux.tables[h.name], row)
	h.mux.mu.Unlock()
	return nil
}

func (h *rowsCaptureHandler) HandleDone(ctx context.Context) error { return nil }

func execPxLOnce(vz *pxapi.VizierClient, pxl string, timeout time.Duration) (map[string][][]string, map[string][]string, time.Duration, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	start := time.Now()
	mux := newTableRowsMux()
	rs, err := vz.ExecuteScript(ctx, pxl, mux)
	if err != nil {
		return nil, nil, time.Since(start), err
	}
	defer rs.Close()
	if err := rs.Stream(); err != nil && err != io.EOF {
		return mux.tables, mux.cols, time.Since(start), err
	}
	return mux.tables, mux.cols, time.Since(start), nil
}

func execPxL(vz *pxapi.VizierClient, pxl string, timeout time.Duration) (map[string][][]string, map[string][]string, time.Duration, error) {
	var (
		tables map[string][][]string
		cols   map[string][]string
		dur    time.Duration
		err    error
	)
	for attempt := 0; attempt < 3; attempt++ {
		tables, cols, dur, err = execPxLOnce(vz, pxl, timeout)
		if !isTransientCloudErr(err) {
			return tables, cols, dur, err
		}
		time.Sleep(2 * time.Second)
	}
	return tables, cols, dur, err
}

type k8sPodList struct {
	Items []struct {
		Metadata struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		Status struct {
			Phase             string `json:"phase"`
			ContainerStatuses []struct {
				Name  string `json:"name"`
				Ready bool   `json:"ready"`
				State struct {
					Waiting *struct {
						Reason string `json:"reason"`
					} `json:"waiting"`
				} `json:"state"`
			} `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

func readSecretCert(t *testing.T, namespace, secretName string) *x509.Certificate {
	t.Helper()
	b64, err := kubectlRun("", "-n", namespace, "get", "secret", secretName, "-o", "jsonpath={.data.tls\\.crt}")
	if err != nil {
		t.Fatalf("get secret %s/%s: %v", namespace, secretName, err)
	}
	pemBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		t.Fatalf("decode tls.crt in %s/%s: %v", namespace, secretName, err)
	}
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		t.Fatalf("no PEM block found in %s/%s tls.crt", namespace, secretName)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse X.509 certificate in %s/%s: %v", namespace, secretName, err)
	}
	return cert
}

func hasEKU(cert *x509.Certificate, want x509.ExtKeyUsage) bool {
	for _, e := range cert.ExtKeyUsage {
		if e == want {
			return true
		}
	}
	return false
}

func TestClusterPodsAndCerts(t *testing.T) {
	t.Run("pods_running_and_ready", func(t *testing.T) {
		for _, ns := range []string{clickHouseNS(), "pl", "honey"} {
			ns := ns
			t.Run(ns, func(t *testing.T) {
				out, err := kubectlRun("", "-n", ns, "get", "pods", "-o", "json")
				if err != nil {
					t.Fatalf("list pods in %s: %v", ns, err)
				}
				var list k8sPodList
				if err := json.Unmarshal([]byte(out), &list); err != nil {
					t.Fatalf("parse pods json in %s: %v", ns, err)
				}
				if len(list.Items) == 0 {
					t.Fatalf("no pods found in namespace %s", ns)
				}
				runningCount := 0
				for _, p := range list.Items {
					if p.Status.Phase == "Succeeded" {
						continue
					}
					if p.Status.Phase != "Running" {
						t.Errorf("pod %s/%s phase=%s (want Running)", ns, p.Metadata.Name, p.Status.Phase)
						continue
					}
					runningCount++
					for _, cs := range p.Status.ContainerStatuses {
						if cs.State.Waiting != nil && cs.State.Waiting.Reason == "CrashLoopBackOff" {
							t.Errorf("pod %s/%s container %s is in CrashLoopBackOff", ns, p.Metadata.Name, cs.Name)
						}
						if !cs.Ready {
							t.Errorf("pod %s/%s container %s is not Ready", ns, p.Metadata.Name, cs.Name)
						}
					}
				}
				if runningCount == 0 {
					t.Fatalf("no Running pods found in namespace %s", ns)
				}
				t.Logf("namespace %s: %d Running pods verified", ns, runningCount)
			})
		}
	})

	t.Run("tls_eku_separation", func(t *testing.T) {
		clientCert := readSecretCert(t, "honey", "dx-clickhouse-tls")
		if !hasEKU(clientCert, x509.ExtKeyUsageClientAuth) || hasEKU(clientCert, x509.ExtKeyUsageServerAuth) {
			t.Errorf("honey/dx-clickhouse-tls must have TLS Web Client Authentication ONLY, got EKUs=%v", clientCert.ExtKeyUsage)
		}
		serverCert := readSecretCert(t, "honey", "dx-server-tls")
		if !hasEKU(serverCert, x509.ExtKeyUsageServerAuth) || hasEKU(serverCert, x509.ExtKeyUsageClientAuth) {
			t.Errorf("honey/dx-server-tls must have TLS Web Server Authentication ONLY, got EKUs=%v", serverCert.ExtKeyUsage)
		}
	})

	t.Run("dx_daemon_no_auth_errors", func(t *testing.T) {
		out, err := kubectlRun("", "-n", "honey", "logs", "ds/dx-daemon", "--all-containers=true", "--tail=2000")
		if err != nil {
			t.Fatalf("read dx-daemon logs: %v", err)
		}
		var bad []string
		for _, line := range strings.Split(out, "\n") {
			lower := strings.ToLower(line)
			if strings.Contains(lower, "invalid bearer token") || strings.Contains(lower, "unauthenticated") {
				bad = append(bad, line)
			}
		}
		if len(bad) > 0 {
			if len(bad) > 10 {
				bad = bad[:10]
			}
			t.Fatalf("found auth errors in dx-daemon logs:\n%s", strings.Join(bad, "\n"))
		}
	})
}

type chObject struct {
	Name   string
	Engine string
	Cols   map[string]bool
}

func TestAllClickHouseObjects(t *testing.T) {
	var vz *pxapi.VizierClient
	if !isStandalonePEMMode() {
		vz = getVizierClient(t)
	}
	pod := clickHousePod()
	dsn := envOr("PX_CH_DSN", defaultCHDSN)

	out, err := chExec(pod, "SELECT name, engine FROM system.tables WHERE database = 'forensic_db' ORDER BY engine, name;")
	if err != nil {
		t.Fatalf("list ClickHouse forensic_db tables on pod %s: %v", pod, err)
	}
	var objs []chObject
	objMap := make(map[string]*chObject)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) != 2 {
			continue
		}
		objs = append(objs, chObject{Name: parts[0], Engine: parts[1], Cols: make(map[string]bool)})
	}
	for i := range objs {
		objMap[objs[i].Name] = &objs[i]
	}

	colOut, err := chExec(pod, "SELECT table, name FROM system.columns WHERE database = 'forensic_db' ORDER BY table, name;")
	if err != nil {
		t.Fatalf("list ClickHouse forensic_db columns on pod %s: %v", pod, err)
	}
	for _, line := range strings.Split(strings.TrimSpace(colOut), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) != 2 {
			continue
		}
		if o, ok := objMap[parts[0]]; ok {
			o.Cols[parts[1]] = true
		}
	}

	baseCount, viewCount := 0, 0
	for _, o := range objs {
		if o.Engine == "View" {
			viewCount++
		} else {
			baseCount++
		}
	}
	t.Logf("Discovered %d ClickHouse objects in forensic_db (%d base tables, %d views) on pod %s", len(objs), baseCount, viewCount, pod)
	if baseCount < minClickHouseBaseTables {
		t.Errorf("expected >= %d ClickHouse base tables, got %d", minClickHouseBaseTables, baseCount)
	}
	if viewCount < minClickHouseViews {
		t.Errorf("expected >= %d ClickHouse SQL views, got %d", minClickHouseViews, viewCount)
	}

	t.Run("adaptive_export_no_view_errors", func(t *testing.T) {
		logs, err := kubectlRun("", "-n", "pl", "logs", "ds/adaptive-export", "--all-containers=true", "--tail=5000")
		if err != nil {
			t.Fatalf("read adaptive-export logs: %v", err)
		}
		var bad []string
		for _, line := range strings.Split(logs, "\n") {
			if strings.Contains(line, "ERROR view") || strings.Contains(line, "not (re)created") {
				bad = append(bad, line)
			}
		}
		if len(bad) > 0 {
			if len(bad) > 20 {
				bad = bad[:20]
			}
			t.Fatalf("found %d view creation error(s) in adaptive-export logs:\n%s", len(bad), strings.Join(bad, "\n"))
		}
	})

	// Run SELECT * LIMIT 1 on EVERY object inside ClickHouse via a single POSIX shell invocation.
	var shBuf strings.Builder
	for _, o := range objs {
		fmt.Fprintf(&shBuf, "err=$(clickhouse-client --query 'SELECT * FROM forensic_db.`%s` LIMIT 1 FORMAT Null' 2>&1 >/dev/null)\n", o.Name)
		fmt.Fprintf(&shBuf, "if [ $? -eq 0 ]; then printf '%s\\tOK\\n'; else printf '%s\\tERR\\t%%s\\n' \"$(printf '%%s' \"$err\" | head -n1 | tr '\\t\\r\\n' '   ')\"; fi\n", o.Name, o.Name)
	}
	batchOut, err := kubectlRun(shBuf.String(), "exec", "-i", "-n", clickHouseNS(), pod, "--", "sh", "-s")
	if err != nil {
		t.Fatalf("ClickHouse batch SELECT * LIMIT 1 failed: %v", err)
	}
	chResults := make(map[string]string, len(objs))
	for _, line := range strings.Split(strings.TrimSpace(batchOut), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) < 2 {
			continue
		}
		if parts[1] == "OK" {
			chResults[parts[0]] = ""
		} else if len(parts) == 3 {
			chResults[parts[0]] = parts[2]
		} else {
			chResults[parts[0]] = "unknown error"
		}
	}

	t.Run("ch_sql", func(t *testing.T) {
		pass, fail := 0, 0
		for _, o := range objs {
			o := o
			t.Run(o.Name, func(t *testing.T) {
				errMsg, ok := chResults[o.Name]
				if !ok {
					fail++
					t.Fatalf("missing result for %s (%s)", o.Name, o.Engine)
				}
				if errMsg != "" {
					fail++
					t.Fatalf("FAIL [%s] %s: %s", o.Engine, o.Name, errMsg)
				}
				pass++
			})
		}
		t.Logf("ClickHouse direct SELECT * LIMIT 1 summary: %d/%d PASS (%d FAIL)", pass, pass+fail, fail)
	})

	var carnotTargets []chObject
	for _, o := range objs {
		if o.Cols["event_time"] && o.Cols["hostname"] {
			carnotTargets = append(carnotTargets, o)
		}
	}
	t.Logf("Found %d ClickHouse tables/views with BOTH event_time and hostname columns for Carnot testing", len(carnotTargets))

	// Base tables intentionally carrying ClickHouse Map/Array columns that Carnot's
	// scalar ClickHouseSourceNode does not ingest directly (queried via scalar SQL views).
	carnotNonScalarAllowlist := map[string]string{
		"dx_component_config": "contains Map(String, String) settings column; queried via scalar view",
	}

	t.Run("carnot_ch", func(t *testing.T) {
		if isStandalonePEMMode() {
			t.Skip("skipping Cloud/Broker test in standalone-pem mode")
		}
		pass, fail := 0, 0
		for _, o := range carnotTargets {
			o := o
			t.Run(o.Name, func(t *testing.T) {
				if reason, skip := carnotNonScalarAllowlist[o.Name]; skip {
					t.Skipf("skipping %s: %s", o.Name, reason)
				}
				pxl := fmt.Sprintf("import px; px.display(px.DataFrame('%s', clickhouse_dsn='%s', start_time='-5m').head(1))", o.Name, dsn)
				rowsMap, _, dur, err := execPxL(vz, pxl, 60*time.Second)
				if isTransientCloudErr(err) {
					t.Logf("RETRY carnot [%s] %s after transient err: %v", o.Engine, o.Name, err)
					time.Sleep(2 * time.Second)
					rowsMap, _, dur, err = execPxL(vz, pxl, 60*time.Second)
				}
				if err != nil {
					fail++
					t.Fatalf("FAIL carnot [%s] %s dur=%s err=%v", o.Engine, o.Name, dur.Round(time.Millisecond), err)
				}
				rows := 0
				for _, r := range rowsMap {
					rows += len(r)
				}
				pass++
				t.Logf("PASS carnot [%s] %s dur=%s rows=%d", o.Engine, o.Name, dur.Round(time.Millisecond), rows)
			})
		}
		t.Logf("Carnot ClickHouse summary: %d/%d PASS (%d FAIL)", pass, pass+fail, fail)
	})
}

func TestAllPixieTables(t *testing.T) {
	if isStandalonePEMMode() {
		t.Skip("skipping Cloud/Broker test in standalone-pem mode")
	}
	vz := getVizierClient(t)

	var (
		registered []string
		regSet     map[string]bool
		dur        time.Duration
		err        error
	)
	for attempt := 1; attempt <= 12; attempt++ {
		var tablesOut map[string][][]string
		tablesOut, _, dur, err = execPxL(vz, "import px; px.display(px.GetTables())", 30*time.Second)
		if err != nil {
			t.Fatalf("px.GetTables() failed on attempt %d after %s: %v", attempt, dur.Round(time.Millisecond), err)
		}
		registered = nil
		regSet = make(map[string]bool)
		for _, rows := range tablesOut {
			for _, row := range rows {
				if len(row) > 0 && row[0] != "" {
					name := row[0]
					if !regSet[name] {
						regSet[name] = true
						registered = append(registered, name)
					}
				}
			}
		}
		sort.Strings(registered)
		if regSet["http_events"] {
			break
		}
		if attempt < 12 {
			t.Logf("px.GetTables() attempt %d/12 missing http_events (%d tables); retrying in 5s...", attempt, len(registered))
			time.Sleep(5 * time.Second)
		}
	}
	t.Logf("px.GetTables() returned %d tables in %s: %s", len(registered), dur.Round(time.Millisecond), strings.Join(registered, ", "))

	missingMandatory := false
	for _, name := range mandatoryPixieTables {
		if !regSet[name] {
			missingMandatory = true
			break
		}
	}
	if missingMandatory && regSet["stirling_error"] {
		seOut, _, seDur, seErr := execPxL(vz, "import px; px.display(px.DataFrame('stirling_error'))", 30*time.Second)
		if seErr != nil {
			t.Logf("failed to query stirling_error for diagnostics after %s: %v", seDur.Round(time.Millisecond), seErr)
		} else {
			for tblName, rows := range seOut {
				t.Logf("stirling_error diagnostics (%s): %d row(s)", tblName, len(rows))
				for _, row := range rows {
					t.Logf("  stirling_error: %s", strings.Join(row, " | "))
				}
			}
		}
	}

	t.Run("mandatory_tables_present", func(t *testing.T) {
		for _, name := range mandatoryPixieTables {
			name := name
			t.Run(name, func(t *testing.T) {
				if !regSet[name] {
					if name == "dentry_cache" && !hostHasKernelSymbol("do_renameat2") {
						t.Skip("skipping dentry_cache: kernel symbol do_renameat2 is inlined on this host kernel")
					}
					t.Errorf("mandatory table %q is NOT present in px.GetTables()", name)
				}
			})
		}
	})

	t.Run("table", func(t *testing.T) {
		for _, tbl := range registered {
			tbl := tbl
			t.Run(tbl, func(t *testing.T) {
				pxl := fmt.Sprintf("import px; px.display(px.DataFrame(table='%s', start_time='-5m').head(5))", tbl)
				rowsMap, _, dur, err := execPxL(vz, pxl, 30*time.Second)
				if isTransientCloudErr(err) {
					t.Logf("RETRY table=%s after transient err: %v", tbl, err)
					time.Sleep(2 * time.Second)
					rowsMap, _, dur, err = execPxL(vz, pxl, 30*time.Second)
				}
				if err != nil {
					t.Fatalf("FAIL table=%s dur=%s err=%v", tbl, dur.Round(time.Millisecond), err)
				}
				totalRows := 0
				for _, r := range rowsMap {
					totalRows += len(r)
				}
				t.Logf("PASS table=%s dur=%s rows=%d", tbl, dur.Round(time.Millisecond), totalRows)
			})
		}
	})
}

type k8sNodeList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Status struct {
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
			Addresses []struct {
				Type    string `json:"type"`
				Address string `json:"address"`
			} `json:"addresses"`
		} `json:"status"`
	} `json:"items"`
}

type readyNodeInfo struct {
	name     string
	matchSet map[string]bool
}

func discoverReadyNodes(t *testing.T) []readyNodeInfo {
	t.Helper()
	out, err := kubectlRun("", "get", "nodes", "-o", "json")
	if err != nil {
		t.Fatalf("list kubernetes nodes: %v", err)
	}
	var list k8sNodeList
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("parse nodes json: %v", err)
	}
	var nodes []readyNodeInfo
	for _, item := range list.Items {
		ready := false
		for _, c := range item.Status.Conditions {
			if c.Type == "Ready" && c.Status == "True" {
				ready = true
				break
			}
		}
		if !ready {
			continue
		}
		m := map[string]bool{item.Metadata.Name: true}
		for _, addr := range item.Status.Addresses {
			if addr.Type == "Hostname" && addr.Address != "" {
				m[addr.Address] = true
			}
		}
		nodes = append(nodes, readyNodeInfo{name: item.Metadata.Name, matchSet: m})
	}
	if len(nodes) == 0 {
		t.Fatalf("no Ready Kubernetes nodes discovered")
	}
	return nodes
}

type processForestHostStats struct {
	hostname    string
	total       int64
	forks       int64
	execs       int64
	noStart     int64
	futureStart int64
	newestUnix  int64
	nowUnix     int64
}

func parseProcessForestStats(raw string) ([]processForestHostStats, error) {
	var stats []processForestHostStats
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 8 {
			return nil, fmt.Errorf("unexpected column count %d in row %q (want 8)", len(parts), line)
		}
		vals := make([]int64, 7)
		for i := 0; i < 7; i++ {
			v, err := strconv.ParseInt(strings.TrimSpace(parts[i+1]), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("parse col %d (%q) in row %q: %w", i+1, parts[i+1], line, err)
			}
			vals[i] = v
		}
		stats = append(stats, processForestHostStats{
			hostname:    strings.TrimSpace(parts[0]),
			total:       vals[0],
			forks:       vals[1],
			execs:       vals[2],
			noStart:     vals[3],
			futureStart: vals[4],
			newestUnix:  vals[5],
			nowUnix:     vals[6],
		})
	}
	return stats, nil
}

func colIndex(cols []string, want string) int {
	for i, c := range cols {
		if c == want {
			return i
		}
	}
	return -1
}

// TestProcessForestAndClockHealth (T7 regression gate) verifies that
// forensic_db.dx_process_forest is populated across every Ready node with valid
// start timestamps and non-future clocks, and in Vizier mode validates live
// process_forest and conn_stats tables directly through PxL.
func TestProcessForestAndClockHealth(t *testing.T) {
	nodes := discoverReadyNodes(t)
	t.Logf("Discovered %d Ready node(s)", len(nodes))
	pod := clickHousePod()
	standalone := isStandalonePEMMode()

	const chQuery = `
SELECT
  hostname,
  count() AS total,
  countIf(origin = 'fork') AS forks,
  countIf(origin = 'exec') AS execs,
  countIf(start_ns = 0) AS no_start,
  countIf(start_ns > toUnixTimestamp64Nano(now64(9)) + 60000000000) AS future_start,
  toUnixTimestamp(max(updated_at)) AS newest_unix,
  toUnixTimestamp(now()) AS now_unix
FROM forensic_db.dx_process_forest
WHERE updated_at > now() - INTERVAL 10 MINUTE
GROUP BY hostname`

	t.Run("clickhouse_dx_process_forest", func(t *testing.T) {
		deadline := time.Now().Add(60 * time.Second)
		triggeredExec := false
		var lastErrs []string
		var lastRaw string

		for {
			raw, err := chExec(pod, chQuery)
			lastRaw = strings.TrimSpace(raw)
			var errs []string
			if err != nil {
				errs = append(errs, fmt.Sprintf("chExec failed: %v", err))
			} else {
				rows, parseErr := parseProcessForestStats(raw)
				if parseErr != nil {
					errs = append(errs, fmt.Sprintf("parse dx_process_forest stats: %v", parseErr))
				} else {
					byHost := make(map[string]processForestHostStats, len(rows))
					for _, r := range rows {
						byHost[r.hostname] = r
					}
					needActivity := false
					for _, n := range nodes {
						var matched *processForestHostStats
						for h, r := range byHost {
							if n.matchSet[h] {
								rc := r
								matched = &rc
								break
							}
						}
						if matched == nil || matched.total <= 0 {
							errs = append(errs, fmt.Sprintf("node %s: missing or total==0 in forensic_db.dx_process_forest (last 10m)", n.name))
							needActivity = true
							continue
						}
						if matched.noStart != 0 {
							errs = append(errs, fmt.Sprintf("node %s (%s): found %d row(s) with start_ns == 0", n.name, matched.hostname, matched.noStart))
						}
						if !standalone {
							if matched.forks <= 0 || matched.execs <= 0 {
								errs = append(errs, fmt.Sprintf("node %s (%s): expected forks>0 and execs>0, got forks=%d execs=%d", n.name, matched.hostname, matched.forks, matched.execs))
								needActivity = true
							}
							if matched.futureStart != 0 {
								errs = append(errs, fmt.Sprintf("node %s (%s): found %d row(s) with future start_ns (> now+60s)", n.name, matched.hostname, matched.futureStart))
							}
							if matched.newestUnix > matched.nowUnix+60 {
								errs = append(errs, fmt.Sprintf("node %s (%s): newest updated_at=%d is >60s in the future (now=%d)", n.name, matched.hostname, matched.newestUnix, matched.nowUnix))
							}
							if matched.newestUnix < matched.nowUnix-600 {
								errs = append(errs, fmt.Sprintf("node %s (%s): newest updated_at=%d is older than 10m (now=%d)", n.name, matched.hostname, matched.newestUnix, matched.nowUnix))
							}
						}
					}
					if !standalone && needActivity && !triggeredExec {
						triggeredExec = true
						// Best-effort fork+exec trigger so a quiet cluster produces fresh events.
						_, _ = kubectlRun("", "-n", "honey", "exec", "ds/dx-daemon", "--", "true")
					}
				}
			}
			if len(errs) == 0 {
				t.Logf("PASS dx_process_forest health across %d Ready node(s):\n%s", len(nodes), lastRaw)
				return
			}
			lastErrs = errs
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(3 * time.Second)
		}
		t.Fatalf("dx_process_forest health check failed after 60s polling:\n  - %s\nLast ClickHouse output:\n%s", strings.Join(lastErrs, "\n  - "), lastRaw)
	})

	t.Run("pxl_process_forest_and_conn_stats", func(t *testing.T) {
		if standalone {
			t.Skip("skipping Cloud/Broker PxL check in standalone-pem mode")
		}
		vz := getVizierClient(t)

		t.Run("process_forest_v2", func(t *testing.T) {
			const pxl = `import px
df = px.DataFrame(table='process_forest_v2', start_time='-5m')
df = df[df.pid > 0]
df.time_ns = px.time_to_int64(df.time_)
px.display(df[['time_ns', 'pid', 'pid_start']].head(50), 'process_forest_check')`
			tables, cols, dur, err := execPxL(vz, pxl, 45*time.Second)
			if err != nil {
				t.Fatalf("execPxL process_forest failed after %s: %v", dur.Round(time.Millisecond), err)
			}
			rows := tables["process_forest_check"]
			hdr := cols["process_forest_check"]
			if len(rows) == 0 {
				t.Fatalf("process_forest returned 0 rows in last 5m (dur=%s)", dur.Round(time.Millisecond))
			}
			idxTime := colIndex(hdr, "time_ns")
			idxPID := colIndex(hdr, "pid")
			idxStart := colIndex(hdr, "pid_start")
			if idxTime < 0 || idxPID < 0 || idxStart < 0 {
				t.Fatalf("process_forest missing expected columns in %v", hdr)
			}
			nowNS := time.Now().UnixNano()
			minNS := nowNS - int64(15*time.Minute)
			maxNS := nowNS + int64(60*time.Second)
			for i, r := range rows {
				ts, err := strconv.ParseInt(strings.TrimSpace(r[idxTime]), 10, 64)
				if err != nil {
					t.Fatalf("row %d: parse time_ns %q: %v", i, r[idxTime], err)
				}
				pid, err := strconv.ParseInt(strings.TrimSpace(r[idxPID]), 10, 64)
				if err != nil {
					t.Fatalf("row %d: parse pid %q: %v", i, r[idxPID], err)
				}
				pidStart, err := strconv.ParseInt(strings.TrimSpace(r[idxStart]), 10, 64)
				if err != nil {
					t.Fatalf("row %d: parse pid_start %q: %v", i, r[idxStart], err)
				}
				if pid <= 0 {
					t.Fatalf("row %d: expected pid > 0, got %d", i, pid)
				}
				if pidStart <= 0 {
					t.Fatalf("row %d: expected pid_start > 0, got %d", i, pidStart)
				}
				if ts < minNS || ts > maxNS {
					t.Fatalf("row %d: time_ns=%d outside [%d, %d] (now=%d) — possible clock-base mismatch", i, ts, minNS, maxNS, nowNS)
				}
			}
			t.Logf("PASS PxL process_forest: verified %d row(s) in %s", len(rows), dur.Round(time.Millisecond))
		})

		t.Run("conn_stats", func(t *testing.T) {
			const pxl = `import px
df = px.DataFrame(table='conn_stats', start_time='-5m')
df.pid = px.upid_to_pid(df.upid)
px.display(df[['upid', 'pid']].head(50), 'conn_stats_check')`
			tables, cols, dur, err := execPxL(vz, pxl, 45*time.Second)
			if err != nil {
				t.Fatalf("execPxL conn_stats failed after %s: %v", dur.Round(time.Millisecond), err)
			}
			rows := tables["conn_stats_check"]
			hdr := cols["conn_stats_check"]
			idxUPID := colIndex(hdr, "upid")
			idxPID := colIndex(hdr, "pid")
			if idxUPID < 0 || idxPID < 0 {
				t.Fatalf("conn_stats missing expected columns in %v", hdr)
			}
			for i, r := range rows {
				upid := strings.TrimSpace(r[idxUPID])
				pid, err := strconv.ParseInt(strings.TrimSpace(r[idxPID]), 10, 64)
				if err != nil {
					t.Fatalf("row %d: parse pid %q: %v", i, r[idxPID], err)
				}
				hasUPID := upid != "" && upid != "00000000-0000-0000-0000-000000000000"
				if hasUPID && pid <= 0 {
					t.Fatalf("row %d: conn_stats has upid=%q but px.upid_to_pid(upid)=%d", i, upid, pid)
				}
				if pid > 0 && !hasUPID {
					t.Fatalf("row %d: conn_stats has pid=%d but empty/zero upid=%q", i, pid, upid)
				}
			}
			t.Logf("PASS PxL conn_stats: verified %d row(s) in %s", len(rows), dur.Round(time.Millisecond))
		})
	})
}

type visSpec struct {
	Variables   []visVar        `json:"variables"`
	GlobalFuncs []visGlobalFunc `json:"globalFuncs"`
	Widgets     []visWidget     `json:"widgets"`
}

type visVar struct {
	Name         string  `json:"name"`
	Type         string  `json:"type"`
	DefaultValue *string `json:"defaultValue"`
}

type visGlobalFunc struct {
	OutputName string  `json:"outputName"`
	Func       visFunc `json:"func"`
}

type visWidget struct {
	Name                 string   `json:"name"`
	Func                 *visFunc `json:"func"`
	GlobalFuncOutputName string   `json:"globalFuncOutputName"`
}

type visFunc struct {
	Name string       `json:"name"`
	Args []visFuncArg `json:"args"`
}

type visFuncArg struct {
	Name     string  `json:"name"`
	Value    *string `json:"value"`
	Variable *string `json:"variable"`
}

func pyLiteral(val, typ string) string {
	switch typ {
	case "PX_INT64", "PX_INT":
		if _, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil {
			return strings.TrimSpace(val)
		}
	case "PX_FLOAT64", "PX_FLOAT":
		if _, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
			return strings.TrimSpace(val)
		}
	case "PX_BOOL":
		if strings.EqualFold(val, "true") {
			return "True"
		}
		if strings.EqualFold(val, "false") {
			return "False"
		}
	case "PX_STRING_LIST":
		parts := strings.Split(val, ",")
		quoted := make([]string, len(parts))
		for i, p := range parts {
			quoted[i] = strconv.Quote(p)
		}
		return "[" + strings.Join(quoted, ",") + "]"
	}
	return strconv.Quote(val)
}

func compileViewPxL(pxlCode string, vis visSpec, dsn string) (string, int, error) {
	varVals := make(map[string]string)
	varTypes := make(map[string]string)
	for _, v := range vis.Variables {
		varTypes[v.Name] = v.Type
		if v.DefaultValue != nil {
			varVals[v.Name] = *v.DefaultValue
		} else {
			varVals[v.Name] = ""
		}
	}
	if _, ok := varTypes["start_time"]; ok {
		varVals["start_time"] = "-5m"
	}
	if _, ok := varTypes["clickhouse_dsn"]; ok {
		varVals["clickhouse_dsn"] = dsn
	}

	var b strings.Builder
	b.WriteString(pxlCode)
	b.WriteString("\n\n# --- auto-generated display calls from vis.json ---\n")

	emitCall := func(fn visFunc, outputName string) error {
		var args []string
		for _, a := range fn.Args {
			var lit string
			if a.Value != nil {
				lit = strconv.Quote(*a.Value)
			} else if a.Variable != nil {
				vName := *a.Variable
				val, ok := varVals[vName]
				if !ok {
					return fmt.Errorf("func %s arg %s references undefined variable %s", fn.Name, a.Name, vName)
				}
				lit = pyLiteral(val, varTypes[vName])
			} else {
				return fmt.Errorf("func %s arg %s has neither value nor variable", fn.Name, a.Name)
			}
			args = append(args, fmt.Sprintf("%s=%s", a.Name, lit))
		}
		fmt.Fprintf(&b, "px.display(%s(%s), %s)\n", fn.Name, strings.Join(args, ", "), strconv.Quote(outputName))
		return nil
	}

	count := 0
	for _, gf := range vis.GlobalFuncs {
		if err := emitCall(gf.Func, gf.OutputName); err != nil {
			return "", 0, err
		}
		count++
	}
	for i, w := range vis.Widgets {
		if w.Func == nil {
			continue
		}
		outName := w.Name
		if outName == "" {
			outName = fmt.Sprintf("widget_%d", i)
		}
		if err := emitCall(*w.Func, outName); err != nil {
			return "", 0, err
		}
		count++
	}
	return b.String(), count, nil
}

func TestAllDXViews(t *testing.T) {
	if isStandalonePEMMode() {
		t.Skip("skipping Cloud/Broker test in standalone-pem mode")
	}
	vz := getVizierClient(t)
	dsn := envOr("PX_CH_DSN", defaultCHDSN)
	viewsDir := strings.TrimSpace(os.Getenv("PXL_DX_VIEWS_DIR"))
	if viewsDir == "" {
		t.Fatalf("PXL_DX_VIEWS_DIR environment variable is required")
	}

	entries, err := os.ReadDir(viewsDir)
	if err != nil {
		t.Fatalf("read PXL_DX_VIEWS_DIR %s: %v", viewsDir, err)
	}
	var viewDirs []string
	for _, e := range entries {
		if e.IsDir() {
			viewDirs = append(viewDirs, e.Name())
		}
	}
	sort.Strings(viewDirs)
	if len(viewDirs) < minDXViews {
		t.Fatalf("expected >= %d dx/* views in %s, found %d", minDXViews, viewsDir, len(viewDirs))
	}
	t.Logf("Discovered %d dx/* views in %s", len(viewDirs), viewsDir)

	pass, fail := 0, 0
	for _, name := range viewDirs {
		name := name
		t.Run("view/dx/"+name, func(t *testing.T) {
			pxlPath := filepath.Join(viewsDir, name, name+".pxl")
			visPath := filepath.Join(viewsDir, name, "vis.json")
			pxlBytes, err := os.ReadFile(pxlPath)
			if err != nil {
				fail++
				t.Fatalf("read %s: %v", pxlPath, err)
			}
			visBytes, err := os.ReadFile(visPath)
			if err != nil {
				fail++
				t.Fatalf("read %s: %v", visPath, err)
			}
			var vis visSpec
			if err := json.Unmarshal(visBytes, &vis); err != nil {
				fail++
				t.Fatalf("parse %s: %v", visPath, err)
			}
			compiled, nCalls, err := compileViewPxL(string(pxlBytes), vis, dsn)
			if err != nil {
				fail++
				t.Fatalf("compile view dx/%s: %v", name, err)
			}
			rowsMap, _, dur, err := execPxL(vz, compiled, 60*time.Second)
			if isTransientCloudErr(err) {
				t.Logf("RETRY dx/%s after transient err: %v", name, err)
				time.Sleep(2 * time.Second)
				rowsMap, _, dur, err = execPxL(vz, compiled, 60*time.Second)
			}
			if err != nil {
				fail++
				t.Fatalf("FAIL dx/%s (funcs=%d dur=%s): %v", name, nCalls, dur.Round(time.Millisecond), err)
			}
			pass++
			totalRows := 0
			for _, r := range rowsMap {
				totalRows += len(r)
			}
			t.Logf("PASS dx/%s (funcs=%d tables=%d rows=%d dur=%s)", name, nCalls, len(rowsMap), totalRows, dur.Round(time.Millisecond))
		})
	}
	t.Logf("dx/* views summary: %d/%d PASS (%d FAIL)", pass, pass+fail, fail)
}
