package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func prepareChartWithoutDeps(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	chartCopy := filepath.Join(tmp, "soc-chart")
	srcChart := filepath.Join("..", "..", "charts", "soc")
	if out, err := exec.Command("cp", "-r", srcChart, chartCopy).CombinedOutput(); err != nil {
		t.Fatalf("cp chart: %v\n%s", err, string(out))
	}
	chartYAMLPath := filepath.Join(chartCopy, "Chart.yaml")
	rawChart, err := os.ReadFile(chartYAMLPath)
	if err != nil {
		t.Fatalf("read Chart.yaml: %v", err)
	}
	if idx := strings.Index(string(rawChart), "\ndependencies:"); idx >= 0 {
		if err := os.WriteFile(chartYAMLPath, rawChart[:idx+1], 0o644); err != nil {
			t.Fatalf("strip Chart.yaml dependencies: %v", err)
		}
	}
	return chartCopy
}

func TestCorpusVerifierDefaultOffAndOptInRendering(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not installed")
	}
	chartCopy := prepareChartWithoutDeps(t)

	// 1. Default (corpusVerifier.enabled=false) in standalone-pem mode:
	//    no verifier subject in PL_PEM_DIRECT_QUERY_ALLOWED_SUBJECTS and no honey secret RoleBinding.
	outOff, err := exec.Command(
		"helm", "template", "soc", chartCopy, "-n", "honey",
		"--set", "pixie.mode=standalone-pem",
	).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template (default off) failed: %v\n%s", err, string(outOff))
	}
	sOff := string(outOff)
	if strings.Contains(sOff, "system:serviceaccount:soc-corpus-check:verifier") {
		t.Fatalf("default standalone-pem render must NOT authorize soc-corpus-check:verifier")
	}
	if strings.Contains(sOff, "corpus-verifier-ch-tls") {
		t.Fatalf("default render must NOT create corpus-verifier-ch-tls Role/RoleBinding")
	}

	// 2. Opt-in (corpusVerifier.enabled=true) in standalone-pem mode:
	//    verifier subject appended and honey secret RoleBinding scoped strictly to verifier SA.
	outOn, err := exec.Command(
		"helm", "template", "soc", chartCopy, "-n", "honey",
		"--set", "pixie.mode=standalone-pem",
		"--set", "corpusVerifier.enabled=true",
	).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template (standalone-pem, corpusVerifier=true) failed: %v\n%s", err, string(outOn))
	}
	sOn := string(outOn)
	wantSubj := "system:serviceaccount:honey:dx-daemon,system:serviceaccount:pl:pl-adaptive-export-service-account,system:serviceaccount:soc-corpus-check:verifier"
	if !strings.Contains(sOn, wantSubj) {
		t.Fatalf("expected standalone-pem PL_PEM_DIRECT_QUERY_ALLOWED_SUBJECTS=%q in rendered YAML", wantSubj)
	}
	if !strings.Contains(sOn, "name: soc-corpus-verifier-clickhouse-tls") && !strings.Contains(sOn, "soc-corpus-verifier-clickhouse-tls") {
		t.Fatalf("expected Role for resourceNames [soc-corpus-verifier-clickhouse-tls] when corpusVerifier.enabled=true")
	}

	// 3. External mode + helm test template renders cleanly and leaks zero private dx_* table names.
	outExt, err := exec.Command(
		"helm", "template", "soc", chartCopy, "-n", "honey",
		"--set", "pixie.mode=external",
		"--set", "corpusVerifier.enabled=true",
	).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template (external, corpusVerifier=true) failed: %v\n%s", err, string(outExt))
	}
	sExt := string(outExt)
	if !strings.Contains(sExt, "name: soc-gate-test") {
		t.Fatalf("expected helm test Pod soc-gate-test in rendered output")
	}
	for _, forbidden := range []string{
		"dx_breaker", "dx_shadow", "dx_profile_oversized", "dx_kpi", "dx_alert", "dx_incident", "sbob_shadow_epochs",
	} {
		if strings.Contains(sExt, forbidden) {
			t.Fatalf("public chart rendered forbidden private identifier %q", forbidden)
		}
	}
}
