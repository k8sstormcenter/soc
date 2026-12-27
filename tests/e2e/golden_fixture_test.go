package e2e

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"px.dev/pixie/src/api/proto/vizierpb"
)

const (
	goldenNamespace       = "golden-probe"
	goldenAppName         = "golden-app"
	goldenAppContainer    = "app"
	goldenGatewayName     = "golden-otlp-gateway"
	goldenSBOBName        = "golden-app-sbob"
	goldenAppArmorProfile = "golden-app-aa-c"
	goldenInstanceID      = "apiVersion-apps-v1/namespace-golden-probe/kind-Deployment/name-golden-app/containerName-app"
	goldenImage           = "busybox:1.36.1"
	goldenSPOCRDBase      = "https://raw.githubusercontent.com/kubernetes-sigs/security-profiles-operator/v1.1.3/deploy/base-crds/crds"
)

const goldenAppArmorComplainProfileText = `#include <tunables/global>

profile golden-app-aa-c flags=(attach_disconnected, complain) {
  #include <abstractions/base>

  capability,
  network,
  signal,
  ptrace,

  /bin/** rix,
  /usr/bin/** rix,
  /lib/** mr,
  /usr/lib/** mr,
  /proc/** r,
  /sys/** r,
  /dev/** rw,
  /etc/** r,
  /tmp/** rw,
}
`

type tier1GoldenSpec struct {
	Version     int                            `json:"version"`
	Description string                         `json:"description"`
	Tables      map[string]tier1GoldenTableDef `json:"tables"`
}

type tier1GoldenTableDef struct {
	RequiredColumns     []string          `json:"required_columns"`
	Where               string            `json:"where"`
	MinRows             int               `json:"min_rows"`
	ExpectedInvariants  map[string]string `json:"expected_invariants,omitempty"`
	ExpectedActionsAny  []string          `json:"expected_actions_any_of,omitempty"`
	Final               bool              `json:"final,omitempty"`
	OptionalIfAbsent    bool              `json:"optional_if_absent,omitempty"`
	NormalizedSampleRow map[string]any    `json:"normalized_sample_row,omitempty"`
}

type tier2GoldenSpec struct {
	Version     int                           `json:"version"`
	Description string                        `json:"description"`
	ViewCount   int                           `json:"view_count"`
	Views       map[string]tier2GoldenViewDef `json:"views"`
}

type tier2GoldenViewDef struct {
	ExpectedTables        []string          `json:"expected_tables"`
	RequireNonEmptyTables []string          `json:"require_non_empty_tables,omitempty"`
	Vars                  map[string]string `json:"vars,omitempty"`
}

func ensureGoldenSPOCRDs(t *testing.T) bool {
	t.Helper()
	if _, err := kubectlRun("", "get", "crd", "apparmorprofiles.security-profiles-operator.x-k8s.io"); err == nil {
		return true
	}
	t.Log("Installing upstream SPO v1.1.3 CRDs for golden-probe AppArmor fixtures...")
	for _, crd := range []string{"apparmorprofile.yaml", "securityprofilenodestatus.yaml", "selinuxpolicy.yaml"} {
		url := goldenSPOCRDBase + "/" + crd
		if _, err := kubectlRun("", "apply", "--server-side", "-f", url); err != nil {
			t.Logf("warning: failed to install SPO CRD %s: %v", crd, err)
			return false
		}
	}
	if _, err := kubectlRun("", "wait", "--for=condition=Established", "--timeout=60s",
		"crd/apparmorprofiles.security-profiles-operator.x-k8s.io",
		"crd/securityprofilenodestatuses.security-profiles-operator.x-k8s.io",
	); err != nil {
		t.Logf("warning: SPO CRDs did not reach Established: %v", err)
		return false
	}
	return true
}

func deployGoldenProbeWorkload(t *testing.T, nodeName, chPod string, hasSPO, deleteOnCleanup bool) {
	t.Helper()

	appArmorSecurityContext := ""
	if hasSPO {
		// Load the complain-mode kernel AppArmor profile before creating the Deployment
		// so kubelet can attach it to the golden-app container at pod start.
		if deleteOnCleanup {
			loadKernelAppArmorProfile(t, goldenAppArmorProfile, goldenAppArmorComplainProfileText)
		} else {
			profilePath := filepath.Join("/etc/apparmor.d", goldenAppArmorProfile)
			if _, err := runHostCmd("sudo", "sh", "-c", fmt.Sprintf("cat > %s <<'EOF'\n%sEOF", profilePath, goldenAppArmorComplainProfileText)); err != nil {
				t.Fatalf("write AppArmor profile %s: %v", profilePath, err)
			}
			if _, err := runHostCmd("sudo", "apparmor_parser", "-r", profilePath); err != nil {
				t.Fatalf("load AppArmor profile %s via apparmor_parser -r: %v", profilePath, err)
			}
		}
		appArmorSecurityContext = fmt.Sprintf(`          securityContext:
            appArmorProfile:
              type: Localhost
              localhostProfile: %s
`, goldenAppArmorProfile)
	}

	manifest := fmt.Sprintf(`apiVersion: v1
kind: Namespace
metadata:
  name: %s
  labels:
    app.kubernetes.io/part-of: soc-golden-fixture
---
apiVersion: v1
kind: Service
metadata:
  name: %s
  namespace: %s
spec:
  selector:
    app: %s
  ports:
    - name: otlp-http
      port: 4318
      targetPort: 4318
    - name: readyz
      port: 8080
      targetPort: 8080
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: %s
  namespace: %s
  labels:
    app: %s
spec:
  replicas: 1
  selector:
    matchLabels:
      app: %s
  template:
    metadata:
      labels:
        app: %s
    spec:
      terminationGracePeriodSeconds: 1
      containers:
        - name: gateway
          image: %s
          imagePullPolicy: IfNotPresent
          ports:
            - containerPort: 4318
              name: otlp-http
            - containerPort: 8080
              name: readyz
          readinessProbe:
            httpGet:
              path: /readyz
              port: 8080
            initialDelaySeconds: 1
            periodSeconds: 2
          command:
            - sh
            - -c
            - |
              echo 0 > /tmp/probe_count
              cat <<'EOF' > /tmp/otlp_resp.sh
              #!/bin/sh
              printf 'HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}'
              EOF
              cat <<'EOF' > /tmp/readyz_resp.sh
              #!/bin/sh
              n=$(cat /tmp/probe_count 2>/dev/null || echo 0)
              n=$((n + 1))
              echo "$n" > /tmp/probe_count
              if [ "$n" -le 2 ]; then
                body='{"p2":1,"req":1,"refused":0,"red":1,"cls":{"email":1}}'
              else
                body='{"p2":1,"req":4,"refused":1,"red":3,"cls":{"email":3}}'
              fi
              printf 'HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %%d\r\nConnection: close\r\n\r\n%%s' "${#body}" "$body"
              EOF
              chmod +x /tmp/otlp_resp.sh /tmp/readyz_resp.sh
              (while true; do nc -lk -p 4318 -e /tmp/otlp_resp.sh; done) &
              exec sh -c 'while true; do nc -lk -p 8080 -e /tmp/readyz_resp.sh; done'
---
apiVersion: profiles.sbob/v1beta1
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
    sbob/workload-container-name: %s
    sbob/workload-kind: Deployment
    sbob/workload-name: %s
    sbob/workload-namespace: %s
spec:
  architectures:
    - amd64
  execs:
    - path: /bin/sh
      args: ["sh"]
  opens:
    - path: /tmp/golden-allowed
      flags: ["O_RDONLY"]
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: %s
  namespace: %s
  labels:
    app: %s
spec:
  replicas: 1
  selector:
    matchLabels:
      app: %s
  template:
    metadata:
      labels:
        app: %s
        sbob/user-defined-profile: %s
    spec:
      terminationGracePeriodSeconds: 1
      containers:
        - name: %s
          image: %s
          imagePullPolicy: IfNotPresent
%s          command:
            - sh
            - -c
            - |
              touch /tmp/golden-allowed
              while true; do
                /usr/bin/id >/dev/null 2>&1 || true
                cat /etc/hostname >/dev/null 2>&1 || true
                printf 'POST /v1/traces HTTP/1.1\r\nHost: %s.%s.svc.cluster.local\r\nContent-Type: application/json\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}' | nc -w 2 %s.%s.svc.cluster.local 4318 >/dev/null 2>&1 || true
                sleep 3
              done
`,
		goldenNamespace,
		goldenGatewayName, goldenNamespace, goldenGatewayName,
		goldenGatewayName, goldenNamespace, goldenGatewayName, goldenGatewayName, goldenGatewayName, goldenImage,
		goldenSBOBName, goldenNamespace, goldenAppContainer, goldenAppName, goldenNamespace,
		goldenAppName, goldenNamespace, goldenAppName, goldenAppName, goldenAppName, goldenSBOBName, goldenAppContainer, goldenImage, appArmorSecurityContext,
		goldenGatewayName, goldenNamespace, goldenGatewayName, goldenNamespace,
	)

	if err := kubectlApplyYAML(manifest); err != nil {
		t.Fatalf("apply golden-probe manifest: %v", err)
	}
	if _, err := kubectlRun("", "-n", goldenNamespace, "rollout", "status", "deploy/"+goldenGatewayName, "--timeout=2m"); err != nil {
		t.Fatalf("rollout %s/%s: %v", goldenNamespace, goldenGatewayName, err)
	}
	if _, err := kubectlRun("", "-n", goldenNamespace, "rollout", "status", "deploy/"+goldenAppName, "--timeout=2m"); err != nil {
		t.Fatalf("rollout %s/%s: %v", goldenNamespace, goldenAppName, err)
	}

	if hasSPO {
		spoManifest := fmt.Sprintf(`apiVersion: security-profiles-operator.x-k8s.io/v1
kind: AppArmorProfile
metadata:
  name: %s
  annotations:
    sbob/instance-id: %q
    sbob/created-by: %q
    sbob/spec-checksum: "sha256:golden-app-aa-c-v1"
spec:
  mode: Complain
  state: Enabled
  abstract:
    filesystem:
      readOnlyPaths:
        - /tmp/golden-allowed
---
apiVersion: security-profiles-operator.x-k8s.io/v1
kind: SecurityProfileNodeStatus
metadata:
  name: aap-%s-%s
  labels:
    spo.x-k8s.io/node-name: %s
    spo.x-k8s.io/profile-id: AppArmorProfile-%s
spec:
  nodeName: %s
`,
			goldenAppArmorProfile, goldenInstanceID, goldenNamespace+"/"+goldenSBOBName,
			goldenAppArmorProfile, nodeName, nodeName, goldenAppArmorProfile, nodeName,
		)
		if err := kubectlApplyYAML(spoManifest); err != nil {
			t.Fatalf("apply golden AppArmorProfile/NodeStatus: %v", err)
		}
		if err := patchClusterCRStatus("apparmorprofile.security-profiles-operator.x-k8s.io", goldenAppArmorProfile, `{"status":{"status":"Installed"}}`); err != nil {
			t.Fatalf("patch golden AppArmorProfile status: %v", err)
		}
		if err := patchClusterCRStatus("securityprofilenodestatus.security-profiles-operator.x-k8s.io", "aap-"+goldenAppArmorProfile+"-"+nodeName, `{"status":{"status":"Installed"}}`); err != nil {
			t.Fatalf("patch golden SecurityProfileNodeStatus status: %v", err)
		}

		// Ensure /var/log/audit/audit.log exists without truncating existing audit history.
		if _, err := runHostCmd("sudo", "mkdir", "-p", filepath.Dir(lsmAuditLogPath)); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(lsmAuditLogPath), err)
		}
		if _, err := runHostCmd("sudo", "touch", lsmAuditLogPath); err != nil {
			t.Fatalf("touch %s: %v", lsmAuditLogPath, err)
		}

		// Wait for dx-daemon's collector to index golden-app-aa-c with active_mode='Complain'
		// BEFORE appending synthetic AVC audit lines so auditPoll resolves namespace='golden-probe'.
		pollUntil(t, "forensic_db.dx_apparmor_profiles FINAL active_mode=Complain", 3*time.Minute, 5*time.Second, func() (bool, string, error) {
			q := fmt.Sprintf("SELECT count() FROM forensic_db.dx_apparmor_profiles FINAL WHERE namespace = %s AND workload_name = %s AND active_mode = 'Complain'", sqlQuote(goldenNamespace), sqlQuote(goldenAppName))
			out, qErr := chExec(chPod, q)
			if qErr != nil {
				return false, "", qErr
			}
			cnt, _ := strconv.Atoi(strings.TrimSpace(out))
			return cnt >= 1, fmt.Sprintf("count=%d", cnt), nil
		})

		nowSec := time.Now().Unix()
		appendAuditLogLines(t, []string{
			fmt.Sprintf(`type=AVC msg=audit(%d.101:8801): apparmor="ALLOWED" operation="open" class="file" profile="%s" name="/tmp/golden-allowed" pid=5101 comm="cat" requested_mask="r" denied_mask="r" fsuid=0 ouid=0`, nowSec, goldenAppArmorProfile),
			fmt.Sprintf(`type=AVC msg=audit(%d.102:8802): apparmor="DENIED" operation="open" class="file" profile="%s" name="/etc/shadow" pid=5102 comm="cat" requested_mask="r" denied_mask="r" fsuid=0 ouid=0`, nowSec, goldenAppArmorProfile),
		})
	}
}

func compileGoldenViewPxL(pxlCode string, vis visSpec, dsn string, overrides map[string]string) (string, int, error) {
	patched := vis
	if len(overrides) > 0 {
		vars := make([]visVar, len(vis.Variables))
		copy(vars, vis.Variables)
		for i := range vars {
			if val, ok := overrides[vars[i].Name]; ok {
				v := val
				vars[i].DefaultValue = &v
			}
		}
		patched.Variables = vars
	}
	compiled, nCalls, err := compileViewPxL(pxlCode, patched, dsn)
	if err != nil {
		return "", 0, err
	}
	// Widen default -5m window so golden-probe rows generated earlier never age out.
	compiled = strings.ReplaceAll(compiled, "'-5m'", "'-1h'")
	compiled = strings.ReplaceAll(compiled, `"-5m"`, `"-1h"`)
	return compiled, nCalls, nil
}

func TestDeterministicGoldenFixtureGate(t *testing.T) {
	if isStandalonePEMMode() && strings.TrimSpace(os.Getenv("RUN_GOLDEN_IN_STANDALONE")) != "1" {
		t.Skip("skipping golden fixture gate in standalone-pem mode (set RUN_GOLDEN_IN_STANDALONE=1 to force)")
	}

	nodes := discoverReadyNodes(t)
	nodeName := nodes[0].name
	chPod := clickHousePod()
	normCtx := GoldenNormalizeContext{
		NodeHostnames: []string{nodeName},
		ClusterNames:  []string{envOr("PX_CLUSTER_NAME", "soc-ci")},
	}
	updateGolden := strings.TrimSpace(os.Getenv("UPDATE_GOLDEN")) == "1"

	deleteGoldenProbe := strings.TrimSpace(os.Getenv("DELETE_GOLDEN_PROBE")) == "1"
	if deleteGoldenProbe {
		t.Cleanup(func() {
			_, _ = kubectlRun("", "delete", "namespace", goldenNamespace, "--ignore-not-found")
			_, _ = kubectlRun("", "delete", "securityprofilenodestatus.security-profiles-operator.x-k8s.io", "aap-"+goldenAppArmorProfile+"-"+nodeName, "--ignore-not-found")
			_, _ = kubectlRun("", "delete", "apparmorprofile.security-profiles-operator.x-k8s.io", goldenAppArmorProfile, "--ignore-not-found")
		})
	}

	hasSPO := ensureGoldenSPOCRDs(t)
	deployGoldenProbeWorkload(t, nodeName, chPod, hasSPO, deleteGoldenProbe)

	// Load Tier 1 Golden Fixture specification.
	tier1Path := filepath.Join("testdata", "golden", "tier1_clickhouse_golden.json")
	tier1Bytes, err := os.ReadFile(tier1Path)
	if err != nil {
		t.Fatalf("read %s: %v", tier1Path, err)
	}
	var tier1Spec tier1GoldenSpec
	if err := json.Unmarshal(tier1Bytes, &tier1Spec); err != nil {
		t.Fatalf("parse %s: %v", tier1Path, err)
	}

	t.Run("tier1_clickhouse_golden", func(t *testing.T) {
		tblNames := make([]string, 0, len(tier1Spec.Tables))
		for name := range tier1Spec.Tables {
			tblNames = append(tblNames, name)
		}
		sort.Strings(tblNames)

		for _, tbl := range tblNames {
			tbl := tbl
			def := tier1Spec.Tables[tbl]
			t.Run(tbl, func(t *testing.T) {
				if (tbl == "dx_apparmor_profiles" || tbl == "dx_apparmor_events") && !hasSPO {
					t.Skipf("SPO CRDs unavailable; skipping %s", tbl)
				}
				existsOut, err := chExec(chPod, fmt.Sprintf("SELECT count() FROM system.tables WHERE database = 'forensic_db' AND name = %s", sqlQuote(tbl)))
				if err != nil {
					t.Fatalf("check table existence for %s: %v", tbl, err)
				}
				if strings.TrimSpace(existsOut) == "0" {
					if def.OptionalIfAbsent {
						t.Skipf("optional table forensic_db.%s not present", tbl)
					}
					t.Fatalf("required table forensic_db.%s does not exist", tbl)
				}

				colOut, err := chExec(chPod, fmt.Sprintf("SELECT name FROM system.columns WHERE database = 'forensic_db' AND table = %s", sqlQuote(tbl)))
				if err != nil {
					t.Fatalf("list columns for %s: %v", tbl, err)
				}
				colSet := make(map[string]bool)
				for _, line := range strings.Split(strings.TrimSpace(colOut), "\n") {
					if c := strings.TrimSpace(line); c != "" {
						colSet[c] = true
					}
				}
				for _, req := range def.RequiredColumns {
					if !colSet[req] {
						t.Errorf("forensic_db.%s missing required column %q", tbl, req)
					}
				}

				where := def.Where
				if strings.TrimSpace(where) == "" {
					where = "1=1"
				}
				tableExpr := fmt.Sprintf("forensic_db.`%s`", tbl)
				if def.Final {
					tableExpr += " FINAL"
				}
				if def.MinRows > 0 {
					pollUntil(t, fmt.Sprintf("%s >= %d rows", tableExpr, def.MinRows), 3*time.Minute, 5*time.Second, func() (bool, string, error) {
						q := fmt.Sprintf("SELECT count() FROM %s WHERE %s", tableExpr, where)
						out, qErr := chExec(chPod, q)
						if qErr != nil {
							return false, "", qErr
						}
						cnt, _ := strconv.Atoi(strings.TrimSpace(out))
						return cnt >= def.MinRows, fmt.Sprintf("count=%d", cnt), nil
					})
				}

				if len(def.ExpectedInvariants) > 0 || updateGolden {
					selCols := strings.Join(def.RequiredColumns, ", ")
					q := fmt.Sprintf("SELECT %s FROM %s WHERE %s LIMIT 1", selCols, tableExpr, where)
					rowOut, err := chExec(chPod, q)
					if err != nil {
						t.Fatalf("sample row query for %s: %v", tbl, err)
					}
					line := strings.TrimSpace(rowOut)
					if line != "" {
						parts := strings.Split(line, "\t")
						norm := normalizeGoldenRow(def.RequiredColumns, parts, normCtx)
						for k, want := range def.ExpectedInvariants {
							if got, ok := norm[k]; !ok || fmt.Sprint(got) != want {
								t.Errorf("%s invariant %s: got %v, want %q", tableExpr, k, got, want)
							}
						}
						if updateGolden {
							def.NormalizedSampleRow = norm
							tier1Spec.Tables[tbl] = def
						}
					}
				}

				if len(def.ExpectedActionsAny) > 0 {
					quoted := make([]string, len(def.ExpectedActionsAny))
					for i, a := range def.ExpectedActionsAny {
						quoted[i] = sqlQuote(a)
					}
					q := fmt.Sprintf("SELECT count() FROM %s WHERE %s AND action IN (%s)", tableExpr, where, strings.Join(quoted, ","))
					out, err := chExec(chPod, q)
					if err != nil {
						t.Fatalf("check expected actions on %s: %v", tbl, err)
					}
					cnt, _ := strconv.Atoi(strings.TrimSpace(out))
					if cnt < 1 {
						t.Fatalf("forensic_db.%s expected >= 1 row matching action in %v, got %d", tbl, def.ExpectedActionsAny, cnt)
					}
				}
			})
		}

		if updateGolden {
			encoded, err := json.MarshalIndent(tier1Spec, "", "  ")
			if err != nil {
				t.Fatalf("marshal updated tier1 golden spec: %v", err)
			}
			if err := os.WriteFile(tier1Path, append(encoded, '\n'), 0644); err != nil {
				t.Fatalf("write updated %s: %v", tier1Path, err)
			}
		}
	})

	// Load Tier 2 Golden Fixture specification covering all 25 dx/* views.
	t.Run("tier2_pxl_views_golden", func(t *testing.T) {
		viewsDir := strings.TrimSpace(os.Getenv("PXL_DX_VIEWS_DIR"))
		if viewsDir == "" {
			t.Skip("PXL_DX_VIEWS_DIR not set; skipping Tier 2 25-view PxL golden check")
		}
		tier2Path := filepath.Join("testdata", "golden", "tier2_pxl_views_golden.json")
		tier2Bytes, err := os.ReadFile(tier2Path)
		if err != nil {
			t.Fatalf("read %s: %v", tier2Path, err)
		}
		var tier2Spec tier2GoldenSpec
		if err := json.Unmarshal(tier2Bytes, &tier2Spec); err != nil {
			t.Fatalf("parse %s: %v", tier2Path, err)
		}

		dsn := envOr("PX_CH_DSN", defaultCHDSN)
		viewNames := make([]string, 0, len(tier2Spec.Views))
		for name := range tier2Spec.Views {
			viewNames = append(viewNames, name)
		}
		sort.Strings(viewNames)

		var directClient vizierpb.VizierServiceClient
		var directToken string
		standalone := isStandalonePEMMode()
		if standalone {
			addr := startPEMPortForward(t)
			tokOut, err := kubectlRun("", "-n", "pl", "create", "token", "pl-adaptive-export-service-account", "--audience=px-soc")
			if err != nil {
				t.Fatalf("create bound SA token: %v", err)
			}
			directToken = strings.TrimSpace(tokOut)
			dialCtx, dialCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer dialCancel()
			conn, err := grpc.DialContext(dialCtx, addr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{InsecureSkipVerify: true})), grpc.WithBlock())
			if err != nil {
				t.Fatalf("dial standalone-pem :50305 (%s): %v", addr, err)
			}
			defer conn.Close()
			directClient = vizierpb.NewVizierServiceClient(conn)
		}

		for _, name := range viewNames {
			name := name
			def := tier2Spec.Views[name]
			t.Run("dx/"+name, func(t *testing.T) {
				pxlBytes, err := os.ReadFile(filepath.Join(viewsDir, name, name+".pxl"))
				if err != nil {
					t.Fatalf("read dx/%s/%s.pxl: %v", name, name, err)
				}
				visBytes, err := os.ReadFile(filepath.Join(viewsDir, name, "vis.json"))
				if err != nil {
					t.Fatalf("read dx/%s/vis.json: %v", name, err)
				}
				var vis visSpec
				if err := json.Unmarshal(visBytes, &vis); err != nil {
					t.Fatalf("parse dx/%s/vis.json: %v", name, err)
				}
				compiled, nCalls, err := compileGoldenViewPxL(string(pxlBytes), vis, dsn, def.Vars)
				if err != nil {
					t.Fatalf("compile dx/%s: %v", name, err)
				}

				if standalone {
					ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
					defer cancel()
					authCtx := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+directToken))
					rowCounts, _, err := execDirectScriptCapture(authCtx, directClient, compiled)
					if err != nil {
						t.Fatalf("FAIL standalone dx/%s (funcs=%d): %v", name, nCalls, err)
					}
					for _, reqTbl := range def.RequireNonEmptyTables {
						if name == "apparmor" && !hasSPO {
							continue
						}
						if rowCounts[reqTbl] <= 0 {
							t.Errorf("dx/%s table %q expected >0 rows, got counts=%v", name, reqTbl, rowCounts)
						}
					}
					t.Logf("PASS standalone dx/%s (funcs=%d tables=%d)", name, nCalls, len(rowCounts))
					return
				}

				vz := getVizierClient(t)
				rowsMap, colsMap, dur, err := execPxL(vz, compiled, 60*time.Second)
				if isTransientCloudErr(err) {
					time.Sleep(2 * time.Second)
					rowsMap, colsMap, dur, err = execPxL(vz, compiled, 60*time.Second)
				}
				if err != nil {
					t.Fatalf("FAIL dx/%s (funcs=%d dur=%s): %v", name, nCalls, dur.Round(time.Millisecond), err)
				}
				for _, expTbl := range def.ExpectedTables {
					if _, ok := colsMap[expTbl]; !ok {
						if _, hasRows := rowsMap[expTbl]; !hasRows {
							t.Logf("note: dx/%s expected table %q returned no metadata (0 rows or skipped)", name, expTbl)
						}
					}
				}
				for _, reqTbl := range def.RequireNonEmptyTables {
					if name == "apparmor" && !hasSPO {
						continue
					}
					if len(rowsMap[reqTbl]) == 0 {
						t.Errorf("dx/%s required non-empty table %q returned 0 rows (all=%v)", name, reqTbl, keysOfMap(rowsMap))
					}
				}
				t.Logf("PASS dx/%s (funcs=%d tables=%d dur=%s)", name, nCalls, len(colsMap), dur.Round(time.Millisecond))
			})
		}
	})
}

func keysOfMap(m map[string][][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
