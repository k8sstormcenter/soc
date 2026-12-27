package e2e

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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
	lsmTestNS            = "default"
	lsmTestWorkload      = "lsm-e2e-app"
	lsmTestContainer     = "app"
	lsmTestSBOBName      = "default/lsm-e2e-sbob"
	lsmTestInstanceID    = "apiVersion-apps-v1/namespace-default/kind-Deployment/name-lsm-e2e-app/containerName-app"
	lsmComplainProfile   = "lsm-e2e-app-c"
	lsmEnforceProfile    = "lsm-e2e-app-e"
	lsmSelinuxWorkload   = "lsm-e2e-selinux-app"
	lsmSelinuxInstanceID = "apiVersion-apps-v1/namespace-default/kind-Deployment/name-lsm-e2e-selinux-app/containerName-app"
	lsmSelinuxComplain   = "lsm-e2e-selinux-c"
	lsmSelinuxEnforce    = "lsm-e2e-selinux-e"
	lsmSelinuxTypeC      = "lsm_e2e_selinux_c.process"
	lsmSelinuxTypeE      = "lsm_e2e_selinux_e.process"
	lsmAuditLogPath      = "/var/log/audit/audit.log"
	lsmTestImage         = "busybox:1.36.1"
	lsmBlockedSecret     = "/tmp/lsm-blocked-secret"
	lsmAuditProbePath    = "/tmp/lsm-audit-probe"
)

const apparmorComplainProfileText = `#include <tunables/global>

profile lsm-e2e-app-c flags=(attach_disconnected, complain) {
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
  /tmp/lsm-allowed r,
}
`

const apparmorEnforceProfileText = `#include <tunables/global>

profile lsm-e2e-app-e flags=(attach_disconnected, enforce) {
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
  /tmp/lsm-allowed r,
}
`

func runHostCmd(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func kubectlApplyYAML(manifest string) error {
	_, err := kubectlRun(manifest, "apply", "-f", "-")
	return err
}

func patchClusterCRStatus(resource, name, statusJSON string) error {
	_, err := kubectlRun("", "patch", resource, name, "--subresource=status", "--type=merge", "-p", statusJSON)
	return err
}

func pollUntil(t *testing.T, desc string, timeout, interval time.Duration, check func() (bool, string, error)) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastDiag string
	var lastErr error
	for {
		ok, diag, err := check()
		if err != nil {
			lastErr = err
			lastDiag = diag
		} else if ok {
			if diag != "" {
				t.Logf("PASS %s: %s", desc, diag)
			} else {
				t.Logf("PASS %s", desc)
			}
			return
		} else {
			lastErr = nil
			lastDiag = diag
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(interval)
	}
	if lastErr != nil {
		t.Fatalf("timed out waiting for %s after %s (last err=%v, last diag=%s)", desc, timeout, lastErr, lastDiag)
	}
	t.Fatalf("timed out waiting for %s after %s (last diag=%s)", desc, timeout, lastDiag)
}

func sqlQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func loadKernelAppArmorProfile(t *testing.T, profileName, content string) {
	t.Helper()
	profilePath := filepath.Join("/etc/apparmor.d", profileName)
	cmd := exec.Command("sudo", "tee", profilePath)
	cmd.Stdin = strings.NewReader(content)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("write AppArmor profile %s: %v: %s", profilePath, err, strings.TrimSpace(string(out)))
	}
	if _, err := runHostCmd("sudo", "apparmor_parser", "-r", profilePath); err != nil {
		t.Fatalf("load AppArmor profile %s via apparmor_parser -r: %v", profilePath, err)
	}
	t.Cleanup(func() {
		_, _ = runHostCmd("sudo", "apparmor_parser", "-R", profilePath)
		_, _ = runHostCmd("sudo", "rm", "-f", profilePath)
	})
}

func ensureEmptyAuditLog(t *testing.T) {
	t.Helper()
	if _, err := runHostCmd("sudo", "mkdir", "-p", filepath.Dir(lsmAuditLogPath)); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(lsmAuditLogPath), err)
	}
	if _, err := runHostCmd("sudo", "touch", lsmAuditLogPath); err != nil {
		t.Fatalf("touch %s: %v", lsmAuditLogPath, err)
	}
	if _, err := runHostCmd("sudo", "truncate", "-s", "0", lsmAuditLogPath); err != nil {
		t.Fatalf("truncate %s: %v", lsmAuditLogPath, err)
	}
}

func appendAuditLogLines(t *testing.T, lines []string) {
	t.Helper()
	payload := strings.Join(lines, "\n") + "\n"
	cmd := exec.Command("sudo", "tee", "-a", lsmAuditLogPath)
	cmd.Stdin = strings.NewReader(payload)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("append audit log lines to %s: %v: %s", lsmAuditLogPath, err, strings.TrimSpace(string(out)))
	}
}

func applyAppArmorSPOResources(t *testing.T, nodeName string) {
	t.Helper()
	profilesYAML := fmt.Sprintf(`apiVersion: security-profiles-operator.x-k8s.io/v1
kind: AppArmorProfile
metadata:
  name: %s
  annotations:
    sbob/instance-id: %q
    sbob/created-by: %q
    sbob/spec-checksum: "sha256:lsm-e2e-complain-v1"
spec:
  mode: Complain
  state: Enabled
  abstract:
    filesystem:
      readOnlyPaths:
        - /tmp/lsm-allowed
        - /tmp/lsm-overlap
---
apiVersion: security-profiles-operator.x-k8s.io/v1
kind: AppArmorProfile
metadata:
  name: %s
  annotations:
    sbob/instance-id: %q
    sbob/created-by: %q
    sbob/spec-checksum: "sha256:lsm-e2e-enforce-v1"
spec:
  mode: Enforce
  state: Enabled
  abstract:
    filesystem:
      readOnlyPaths:
        - /tmp/lsm-allowed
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
---
apiVersion: sbob.k8sstormcenter.io/v1alpha1
kind: AppArmorAttachment
metadata:
  name: %s
  namespace: %s
spec:
  workloadKind: Deployment
  workloadName: %s
  containerName: %s
  complainProfile: %s
  enforceProfile: %s
  activeProfile: %s
  activeMode: Complain
`,
		lsmComplainProfile, lsmTestInstanceID, lsmTestSBOBName,
		lsmEnforceProfile, lsmTestInstanceID, lsmTestSBOBName,
		lsmComplainProfile, nodeName, nodeName, lsmComplainProfile, nodeName,
		lsmEnforceProfile, nodeName, nodeName, lsmEnforceProfile, nodeName,
		lsmTestWorkload, lsmTestNS, lsmTestWorkload, lsmTestContainer, lsmComplainProfile, lsmEnforceProfile, lsmComplainProfile,
	)
	if err := kubectlApplyYAML(profilesYAML); err != nil {
		t.Fatalf("apply SPO AppArmorProfile/NodeStatus/Attachment manifests: %v", err)
	}
	t.Cleanup(func() {
		_, _ = kubectlRun("", "delete", "apparmorattachment.sbob.k8sstormcenter.io", lsmTestWorkload, "-n", lsmTestNS, "--ignore-not-found")
		_, _ = kubectlRun("", "delete", "securityprofilenodestatus.security-profiles-operator.x-k8s.io", "aap-"+lsmComplainProfile+"-"+nodeName, "aap-"+lsmEnforceProfile+"-"+nodeName, "--ignore-not-found")
		_, _ = kubectlRun("", "delete", "apparmorprofile.security-profiles-operator.x-k8s.io", lsmComplainProfile, lsmEnforceProfile, "--ignore-not-found")
	})

	for _, name := range []string{lsmComplainProfile, lsmEnforceProfile} {
		if err := patchClusterCRStatus("apparmorprofile.security-profiles-operator.x-k8s.io", name, `{"status":{"status":"Installed"}}`); err != nil {
			t.Fatalf("patch AppArmorProfile %s status: %v", name, err)
		}
		spnsName := "aap-" + name + "-" + nodeName
		if err := patchClusterCRStatus("securityprofilenodestatus.security-profiles-operator.x-k8s.io", spnsName, `{"status":{"status":"Installed"}}`); err != nil {
			t.Fatalf("patch SecurityProfileNodeStatus %s status: %v", spnsName, err)
		}
	}
}

func deployLSMWorkload(t *testing.T, workloadName, modeLabel, securityContextYAML, cmdScript string) {
	t.Helper()
	deployYAML := fmt.Sprintf(`apiVersion: apps/v1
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
        lsm-mode: %s
    spec:
      terminationGracePeriodSeconds: 1
      containers:
      - name: %s
        image: %s
        imagePullPolicy: IfNotPresent
        securityContext:
%s
        command: ["sh", "-c", %q]
`,
		workloadName, lsmTestNS, workloadName, workloadName, workloadName, modeLabel,
		lsmTestContainer, lsmTestImage, securityContextYAML, cmdScript,
	)
	if err := kubectlApplyYAML(deployYAML); err != nil {
		t.Fatalf("apply Deployment %s/%s (%s): %v", lsmTestNS, workloadName, modeLabel, err)
	}
	if _, err := kubectlRun("", "-n", lsmTestNS, "rollout", "status", "deploy/"+workloadName, "--timeout=2m"); err != nil {
		t.Fatalf("rollout Deployment %s/%s (%s): %v", lsmTestNS, workloadName, modeLabel, err)
	}
}

func execInLSMWorkload(cmd ...string) (string, error) {
	args := append([]string{"-n", lsmTestNS, "exec", "deploy/" + lsmTestWorkload, "-c", lsmTestContainer, "--"}, cmd...)
	return kubectlRun("", args...)
}

func applySelinuxSPOResources(t *testing.T, nodeName string) {
	t.Helper()
	manifest := fmt.Sprintf(`apiVersion: security-profiles-operator.x-k8s.io/v1
kind: RawSelinuxProfile
metadata:
  name: %s
  annotations:
    sbob/instance-id: %q
    sbob/created-by: %q
    sbob/spec-checksum: "sha256:lsm-e2e-selinux-c-v1"
spec:
  state: Enabled
  policy: |
    (block lsm_e2e_selinux_c
      (blockinherit container)
      (typepermissive process)
    )
---
apiVersion: security-profiles-operator.x-k8s.io/v1
kind: RawSelinuxProfile
metadata:
  name: %s
  annotations:
    sbob/instance-id: %q
    sbob/created-by: %q
    sbob/spec-checksum: "sha256:lsm-e2e-selinux-e-v1"
spec:
  state: Enabled
  policy: |
    (block lsm_e2e_selinux_e
      (blockinherit container)
    )
---
apiVersion: security-profiles-operator.x-k8s.io/v1
kind: SecurityProfileNodeStatus
metadata:
  name: rsp-%s-%s
  labels:
    spo.x-k8s.io/node-name: %s
    spo.x-k8s.io/profile-id: RawSelinuxProfile-%s
spec:
  nodeName: %s
---
apiVersion: security-profiles-operator.x-k8s.io/v1
kind: SecurityProfileNodeStatus
metadata:
  name: rsp-%s-%s
  labels:
    spo.x-k8s.io/node-name: %s
    spo.x-k8s.io/profile-id: RawSelinuxProfile-%s
spec:
  nodeName: %s
`,
		lsmSelinuxComplain, lsmSelinuxInstanceID, lsmTestSBOBName,
		lsmSelinuxEnforce, lsmSelinuxInstanceID, lsmTestSBOBName,
		lsmSelinuxComplain, nodeName, nodeName, lsmSelinuxComplain, nodeName,
		lsmSelinuxEnforce, nodeName, nodeName, lsmSelinuxEnforce, nodeName,
	)
	if err := kubectlApplyYAML(manifest); err != nil {
		t.Fatalf("apply SPO RawSelinuxProfile/NodeStatus manifests: %v", err)
	}
	t.Cleanup(func() {
		_, _ = kubectlRun("", "delete", "securityprofilenodestatus.security-profiles-operator.x-k8s.io", "rsp-"+lsmSelinuxComplain+"-"+nodeName, "rsp-"+lsmSelinuxEnforce+"-"+nodeName, "--ignore-not-found")
		_, _ = kubectlRun("", "delete", "rawselinuxprofile.security-profiles-operator.x-k8s.io", lsmSelinuxComplain, lsmSelinuxEnforce, "--ignore-not-found")
	})
	for _, name := range []string{lsmSelinuxComplain, lsmSelinuxEnforce} {
		if err := patchClusterCRStatus("rawselinuxprofile.security-profiles-operator.x-k8s.io", name, `{"status":{"status":"Installed"}}`); err != nil {
			t.Fatalf("patch RawSelinuxProfile %s status: %v", name, err)
		}
		spnsName := "rsp-" + name + "-" + nodeName
		if err := patchClusterCRStatus("securityprofilenodestatus.security-profiles-operator.x-k8s.io", spnsName, `{"status":{"status":"Installed"}}`); err != nil {
			t.Fatalf("patch SecurityProfileNodeStatus %s status: %v", spnsName, err)
		}
	}
}

func execDirectScriptCapture(ctx context.Context, client vizierpb.VizierServiceClient, pxl string) (map[string]int64, map[string][]string, error) {
	stream, err := client.ExecuteScript(ctx, &vizierpb.ExecuteScriptRequest{
		QueryStr: pxl,
	})
	if err != nil {
		return nil, nil, err
	}
	tableNames := make(map[string]string)
	rowCounts := make(map[string]int64)
	samples := make(map[string][]string)

	for {
		resp, recvErr := stream.Recv()
		if recvErr == io.EOF {
			return rowCounts, samples, nil
		}
		if recvErr != nil {
			return rowCounts, samples, recvErr
		}
		if st := resp.GetStatus(); st != nil && st.GetCode() != 0 {
			return rowCounts, samples, fmt.Errorf("script status code=%d msg=%s", st.GetCode(), st.GetMessage())
		}
		if md := resp.GetMetaData(); md != nil && md.GetID() != "" {
			tableNames[md.GetID()] = md.GetName()
		}
		if batch := resp.GetData().GetBatch(); batch != nil {
			name := tableNames[batch.GetTableID()]
			if name == "" {
				name = batch.GetTableID()
			}
			rowCounts[name] += batch.GetNumRows()
			for _, col := range batch.GetCols() {
				if sd := col.GetStringData(); sd != nil {
					for _, v := range sd.GetData() {
						if len(v) > 0 && len(samples[name]) < 500 {
							samples[name] = append(samples[name], string(v))
						}
					}
				}
			}
		}
	}
}

func TestLSMEndToEndPlumbing(t *testing.T) {
	if strings.TrimSpace(os.Getenv("SOC_LSM_E2E")) != "1" {
		t.Skip("skipping LSM E2E plumbing test (set SOC_LSM_E2E=1 to enable)")
	}

	nodes := discoverReadyNodes(t)
	nodeName := nodes[0].name
	chPod := clickHousePod()
	t.Logf("Running LSM E2E plumbing test on node=%s clickhousePod=%s", nodeName, chPod)

	t.Cleanup(func() {
		_, _ = kubectlRun("", "-n", lsmTestNS, "delete", "deploy", lsmTestWorkload, lsmSelinuxWorkload, "--ignore-not-found")
	})

	// Prepare host audit log, kernel AppArmor profiles, and SPO CRs at parent scope
	// so t.Cleanup persists across part1, part2, part3, and part4.
	ensureEmptyAuditLog(t)
	loadKernelAppArmorProfile(t, lsmComplainProfile, apparmorComplainProfileText)
	loadKernelAppArmorProfile(t, lsmEnforceProfile, apparmorEnforceProfileText)
	applyAppArmorSPOResources(t, nodeName)

	// Part 1: Real Kernel AppArmor Complain -> Audit Log -> dx-daemon -> ClickHouse.
	// Also ensures /var/log/audit/audit.log exists and is empty while kernel AppArmor
	// events land in /var/log/syslog or /var/log/kern.log (regression test for SingleActiveSource).
	t.Run("part1_apparmor_complain", func(t *testing.T) {
		deployLSMWorkload(
			t,
			lsmTestWorkload,
			"complain",
			"          appArmorProfile:\n            type: Localhost\n            localhostProfile: "+lsmComplainProfile,
			"touch "+lsmAuditProbePath+" && while true; do cat "+lsmAuditProbePath+" >/dev/null 2>&1 || true; sleep 2; done",
		)

		pollUntil(t, "dx_apparmor_profiles complain row", 3*time.Minute, 5*time.Second, func() (bool, string, error) {
			q := fmt.Sprintf(
				`SELECT active_mode, spo_status, pods_attached, sbob_name, enforce_overlap_warnings FROM forensic_db.dx_apparmor_profiles FINAL WHERE workload_name = %s ORDER BY updated_at DESC LIMIT 1`,
				sqlQuote(lsmTestWorkload),
			)
			out, err := chExec(chPod, q)
			if err != nil {
				return false, "", err
			}
			line := strings.TrimSpace(out)
			if line == "" {
				return false, "no row yet", nil
			}
			parts := strings.Split(line, "\t")
			if len(parts) < 5 {
				return false, line, nil
			}
			activeMode, spoStatus, podsStr, sbobName, overlapJSON := parts[0], parts[1], parts[2], parts[3], parts[4]
			podsAttached, _ := strconv.Atoi(strings.TrimSpace(podsStr))
			var overlap map[string]any
			hasOverlapLines := false
			if json.Unmarshal([]byte(overlapJSON), &overlap) == nil {
				if rawLines, ok := overlap["lines"].([]any); ok && len(rawLines) > 0 {
					hasOverlapLines = true
				}
			}
			if activeMode == "Complain" && spoStatus == "Installed" && podsAttached >= 1 && strings.TrimSpace(sbobName) != "" && hasOverlapLines {
				return true, line, nil
			}
			return false, line, nil
		})

		pollUntil(t, "dx_apparmor_events complain ALLOWED/AUDIT", 3*time.Minute, 5*time.Second, func() (bool, string, error) {
			q := fmt.Sprintf(
				`SELECT count() FROM forensic_db.dx_apparmor_events WHERE profile = %s AND workload_name = %s AND action IN ('ALLOWED', 'AUDIT')`,
				sqlQuote(lsmComplainProfile), sqlQuote(lsmTestWorkload),
			)
			out, err := chExec(chPod, q)
			if err != nil {
				return false, "", err
			}
			cnt, _ := strconv.Atoi(strings.TrimSpace(out))
			return cnt > 0, "count=" + strings.TrimSpace(out), nil
		})
	})

	// Part 2: Real Kernel AppArmor Enforce -> Kernel EACCES Block -> DENIED Telemetry.
	t.Run("part2_apparmor_enforce", func(t *testing.T) {
		patchJSON := fmt.Sprintf(`{"spec":{"activeProfile":%q,"activeMode":"Enforce"}}`, lsmEnforceProfile)
		if _, err := kubectlRun("", "patch", "apparmorattachment.sbob.k8sstormcenter.io", lsmTestWorkload, "-n", lsmTestNS, "--type=merge", "-p", patchJSON); err != nil {
			t.Fatalf("patch AppArmorAttachment %s to Enforce: %v", lsmTestWorkload, err)
		}

		deployLSMWorkload(
			t,
			lsmTestWorkload,
			"enforce",
			"          appArmorProfile:\n            type: Localhost\n            localhostProfile: "+lsmEnforceProfile,
			"echo secret > "+lsmBlockedSecret+" 2>/dev/null || true; sleep 3600",
		)

		// Wait until dx-daemon has indexed the Enforce pod before triggering the single DENIED event
		// so the 5s audit tailer never races ahead of the 30s profile collector.
		pollUntil(t, "dx_apparmor_profiles enforce active_mode", 3*time.Minute, 5*time.Second, func() (bool, string, error) {
			q := fmt.Sprintf(
				`SELECT active_mode FROM forensic_db.dx_apparmor_profiles FINAL WHERE workload_name = %s ORDER BY updated_at DESC LIMIT 1`,
				sqlQuote(lsmTestWorkload),
			)
			out, err := chExec(chPod, q)
			if err != nil {
				return false, "", err
			}
			mode := strings.TrimSpace(out)
			return mode == "Enforce", "active_mode=" + mode, nil
		})

		// Attempt disallowed access directly inside the container; Linux kernel must deny it.
		out, err := execInLSMWorkload("sh", "-c", "cat "+lsmBlockedSecret)
		if err == nil {
			t.Fatalf("expected kernel AppArmor enforce profile %s to block `cat %s`, but command succeeded (out=%q)", lsmEnforceProfile, lsmBlockedSecret, out)
		}
		if !strings.Contains(strings.ToLower(err.Error()+out), "permission denied") && !strings.Contains(strings.ToLower(err.Error()+out), "exit status") {
			t.Logf("disallowed access failed as expected: %v (out=%q)", err, out)
		} else {
			t.Logf("PASS kernel AppArmor enforce blocked `cat %s`: %v", lsmBlockedSecret, err)
		}

		pollUntil(t, "dx_apparmor_events enforce DENIED", 3*time.Minute, 5*time.Second, func() (bool, string, error) {
			q := fmt.Sprintf(
				`SELECT count() FROM forensic_db.dx_apparmor_events WHERE profile = %s AND workload_name = %s AND action = 'DENIED'`,
				sqlQuote(lsmEnforceProfile), sqlQuote(lsmTestWorkload),
			)
			out, err := chExec(chPod, q)
			if err != nil {
				return false, "", err
			}
			cnt, _ := strconv.Atoi(strings.TrimSpace(out))
			return cnt > 0, "count=" + strings.TrimSpace(out), nil
		})

		pollUntil(t, "dx_apparmor_profiles enforce active_mode & denied_events", 3*time.Minute, 5*time.Second, func() (bool, string, error) {
			q := fmt.Sprintf(
				`SELECT active_mode, denied_events FROM forensic_db.dx_apparmor_profiles FINAL WHERE workload_name = %s ORDER BY updated_at DESC LIMIT 1`,
				sqlQuote(lsmTestWorkload),
			)
			out, err := chExec(chPod, q)
			if err != nil {
				return false, "", err
			}
			line := strings.TrimSpace(out)
			parts := strings.Split(line, "\t")
			if len(parts) < 2 {
				return false, line, nil
			}
			denied, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
			return parts[0] == "Enforce" && denied >= 1, line, nil
		})
	})

	// Part 3: SELinux v1 RawSelinuxProfile + Pod seLinuxOptions.type + type=AVC Audit Ingestion.
	t.Run("part3_selinux_avc_ingestion", func(t *testing.T) {
		applySelinuxSPOResources(t, nodeName)

		deployLSMWorkload(
			t,
			lsmSelinuxWorkload,
			"selinux",
			"          seLinuxOptions:\n            type: "+lsmSelinuxTypeC,
			"sleep 3600",
		)

		// Wait until dx-daemon has indexed the SELinux profiles before injecting AVC lines
		// so the 5s audit tailer never deduplicates them with an empty workload_name ahead of
		// the 30s profile collector.
		pollUntil(t, "dx_apparmor_profiles selinux workload row", 3*time.Minute, 5*time.Second, func() (bool, string, error) {
			q := fmt.Sprintf(
				`SELECT count() FROM forensic_db.dx_apparmor_profiles FINAL WHERE workload_name = %s AND complain_profile = %s AND enforce_profile = %s`,
				sqlQuote(lsmSelinuxWorkload), sqlQuote(lsmSelinuxTypeC), sqlQuote(lsmSelinuxTypeE),
			)
			out, err := chExec(chPod, q)
			if err != nil {
				return false, "", err
			}
			cnt, _ := strconv.Atoi(strings.TrimSpace(out))
			return cnt > 0, "count=" + strings.TrimSpace(out), nil
		})

		nowSec := time.Now().Unix()
		avcLines := []string{
			fmt.Sprintf(
				`type=AVC msg=audit(%d.001:901): avc:  denied  { read } for  pid=4242 comm="cat" name="lsm-audit-probe" dev="overlay" ino=12345 scontext=system_u:system_r:%s:s0 tcontext=system_u:object_r:container_file_t:s0 tclass=file permissive=1`,
				nowSec, lsmSelinuxTypeC,
			),
			fmt.Sprintf(
				`type=AVC msg=audit(%d.002:902): avc:  denied  { read } for  pid=4243 comm="cat" name="lsm-blocked-secret" dev="overlay" ino=12346 scontext=system_u:system_r:%s:s0 tcontext=system_u:object_r:shadow_t:s0 tclass=file permissive=0`,
				nowSec, lsmSelinuxTypeE,
			),
		}
		appendAuditLogLines(t, avcLines)

		pollUntil(t, "dx_apparmor_events selinux ALLOWED and DENIED", 3*time.Minute, 5*time.Second, func() (bool, string, error) {
			q := fmt.Sprintf(
				`SELECT countIf(action = 'ALLOWED'), countIf(action = 'DENIED') FROM forensic_db.dx_apparmor_events WHERE operation LIKE 'selinux:%%' AND workload_name = %s`,
				sqlQuote(lsmSelinuxWorkload),
			)
			out, err := chExec(chPod, q)
			if err != nil {
				return false, "", err
			}
			line := strings.TrimSpace(out)
			parts := strings.Split(line, "\t")
			if len(parts) < 2 {
				return false, line, nil
			}
			allowed, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
			denied, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
			return allowed >= 1 && denied >= 1, line, nil
		})
	})

	// Part 4: PxL dx/apparmor End-to-End Query Execution via standalone-pem :50305 Carnot.
	t.Run("part4_pxl_dx_apparmor", func(t *testing.T) {
		viewsDir := strings.TrimSpace(os.Getenv("PXL_DX_VIEWS_DIR"))
		if viewsDir == "" {
			t.Skip("PXL_DX_VIEWS_DIR not set; skipping PxL dx/apparmor query execution")
		}
		pxlBytes, err := os.ReadFile(filepath.Join(viewsDir, "apparmor", "apparmor.pxl"))
		if err != nil {
			t.Fatalf("read apparmor.pxl: %v", err)
		}
		visBytes, err := os.ReadFile(filepath.Join(viewsDir, "apparmor", "vis.json"))
		if err != nil {
			t.Fatalf("read apparmor vis.json: %v", err)
		}
		var vis visSpec
		if err := json.Unmarshal(visBytes, &vis); err != nil {
			t.Fatalf("parse apparmor vis.json: %v", err)
		}
		dsn := envOr("PX_CH_DSN", defaultCHDSN)
		compiled, nCalls, err := compileViewPxL(string(pxlBytes), vis, dsn)
		if err != nil {
			t.Fatalf("compile dx/apparmor PxL: %v", err)
		}
		// compileViewPxL defaults start_time to -5m; widen to -1h so earlier subtests never age out.
		compiled = strings.ReplaceAll(compiled, "'-5m'", "'-1h'")
		compiled = strings.ReplaceAll(compiled, `"-5m"`, `"-1h"`)

		addr := startPEMPortForward(t)
		tokOut, err := kubectlRun("", "-n", "pl", "create", "token", "pl-adaptive-export-service-account", "--audience=px-soc")
		if err != nil {
			t.Fatalf("create bound SA token: %v", err)
		}
		token := strings.TrimSpace(tokOut)

		dialCtx, dialCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer dialCancel()
		conn, err := grpc.DialContext(
			dialCtx,
			addr,
			grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{InsecureSkipVerify: true})),
			grpc.WithBlock(),
		)
		if err != nil {
			t.Fatalf("dial standalone-pem :50305 (%s): %v", addr, err)
		}
		defer conn.Close()

		client := vizierpb.NewVizierServiceClient(conn)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		authCtx := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+token))

		rowCounts, samples, err := execDirectScriptCapture(authCtx, client, compiled)
		if err != nil {
			t.Fatalf("execute dx/apparmor PxL (funcs=%d): %v", nCalls, err)
		}
		for _, tbl := range []string{"g_profiles", "g_events"} {
			if rowCounts[tbl] <= 0 {
				t.Fatalf("expected %s to return >0 rows, got counts=%v", tbl, rowCounts)
			}
			for _, want := range []string{lsmTestWorkload, lsmSelinuxWorkload} {
				foundWorkload := false
				for _, v := range samples[tbl] {
					if strings.Contains(v, want) {
						foundWorkload = true
						break
					}
				}
				if !foundWorkload {
					t.Fatalf("expected %s sample data to contain %q (rows=%d)", tbl, want, rowCounts[tbl])
				}
			}
			t.Logf("PASS dx/apparmor %s: rows=%d contains %s and %s", tbl, rowCounts[tbl], lsmTestWorkload, lsmSelinuxWorkload)
		}
	})
}
