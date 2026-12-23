package e2e

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestWipeStateLearnedProfilesPreservesHelmWrappedUserSBoBs(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not installed")
	}
	realKubectl, err := exec.LookPath("kubectl")
	if err != nil {
		t.Skip("kubectl not installed")
	}

	var mu sync.Mutex
	var deleted []string
	var warningsPatched []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/openapi/v3":
			_, _ = w.Write([]byte(`{"paths":{}}`))
		case strings.HasPrefix(r.URL.Path, "/openapi"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		case r.URL.Path == "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"],"serverAddressByClientCIDRs":[{"clientCIDR":"0.0.0.0/0","serverAddress":"127.0.0.1"}]}`))
		case r.URL.Path == "/api/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"configmaps","singularName":"configmap","shortNames":["cm"],"namespaced":true,"kind":"ConfigMap","verbs":["get","list","create","update","patch","delete"]},{"name":"pods","singularName":"pod","shortNames":["po"],"namespaced":true,"kind":"Pod","verbs":["get","list","delete"]}]}`))
		case r.URL.Path == "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"apps","versions":[{"groupVersion":"apps/v1","version":"v1"}],"preferredVersion":{"groupVersion":"apps/v1","version":"v1"}},{"name":"profiles.sbob","versions":[{"groupVersion":"profiles.sbob/v1beta1","version":"v1beta1"}],"preferredVersion":{"groupVersion":"profiles.sbob/v1beta1","version":"v1beta1"}}]}`))
		case r.URL.Path == "/apis/apps/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"apps/v1","resources":[{"name":"daemonsets","singularName":"daemonset","shortNames":["ds"],"namespaced":true,"kind":"DaemonSet","verbs":["get","list","patch"]},{"name":"statefulsets","singularName":"statefulset","shortNames":["sts"],"namespaced":true,"kind":"StatefulSet","verbs":["get","list","patch"]}]}`))
		case r.URL.Path == "/apis/profiles.sbob/v1beta1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"profiles.sbob/v1beta1","resources":[{"name":"runtimeprofiles","singularName":"runtimeprofile","namespaced":true,"kind":"RuntimeProfile","verbs":["get","list","delete"]}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/apis/profiles.sbob/v1beta1/runtimeprofiles":
			_, _ = w.Write([]byte(`{
  "apiVersion": "profiles.sbob/v1beta1",
  "kind": "RuntimeProfileList",
  "items": [
    {
      "apiVersion": "profiles.sbob/v1beta1",
      "kind": "RuntimeProfile",
      "metadata": {
        "namespace": "ns1",
        "name": "p1-learned",
        "annotations": {"sbob/status": "ready"}
      }
    },
    {
      "apiVersion": "profiles.sbob/v1beta1",
      "kind": "RuntimeProfile",
      "metadata": {
        "namespace": "ns1",
        "name": "p2-user-ann",
        "annotations": {"sbob/managed-by": "User", "sbob/status": "ready"}
      }
    },
    {
      "apiVersion": "profiles.sbob/v1beta1",
      "kind": "RuntimeProfile",
      "metadata": {
        "namespace": "ns1",
        "name": "p3-helm-user",
        "labels": {"app.kubernetes.io/managed-by": "Helm"},
        "annotations": {"sbob/managed-by": "User", "sbob/status": "ready"}
      }
    },
    {
      "apiVersion": "profiles.sbob/v1beta1",
      "kind": "RuntimeProfile",
      "metadata": {
        "namespace": "ns1",
        "name": "p4-no-ann-no-status"
      }
    }
  ]
}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/apis/profiles.sbob/v1beta1/namespaces/"):
			mu.Lock()
			deleted = append(deleted, r.URL.Path)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Success"}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/configmaps/soc-wipe-state-ledger"):
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"soc-wipe-state-ledger","namespace":"pl"},"data":{"db_wiped":"","completed":""}}`))
		case strings.Contains(r.URL.Path, "/configmaps"):
			mu.Lock()
			warningsPatched = append(warningsPatched, r.Method+" "+r.URL.Path)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"soc-wipe-state-ledger","namespace":"pl"},"data":{"db_wiped":"","completed":"test-gen-1"}}`))
		case strings.Contains(r.URL.Path, "/daemonsets/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		default:
			_, _ = w.Write([]byte(`{"kind":"List","apiVersion":"v1","items":[]}`))
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	kubeconfig := filepath.Join(tmp, "kubeconfig")
	kcfgYAML := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: mock
  cluster:
    server: %s
contexts:
- name: mock
  context:
    cluster: mock
current-context: mock
users: []
`, srv.URL)
	if err := os.WriteFile(kubeconfig, []byte(kcfgYAML), 0o600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}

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

	renderedBytes, err := exec.Command(
		"helm", "template", "soc", chartCopy,
		"-s", "templates/hooks/wipe-state.yaml",
		"--set", "wipeState.generation=test-gen-1",
		"--set", "wipeState.recorded=true",
		"--set", "wipeState.forensicDb=false",
		"--set", "wipeState.pixieMetadata=false",
		"--set", "wipeState.learnedProfiles=true",
	).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, string(renderedBytes))
	}

	rendered := string(renderedBytes)
	marker := "- |\n"
	idx := strings.Index(rendered, marker)
	if idx < 0 {
		t.Fatalf("could not locate inline script in rendered wipe-state.yaml:\n%s", rendered)
	}
	rest := rendered[idx+len(marker):]
	var scriptLines []string
	for _, line := range strings.Split(rest, "\n") {
		if strings.TrimSpace(line) == "" {
			scriptLines = append(scriptLines, "")
			continue
		}
		if !strings.HasPrefix(line, "              ") {
			break
		}
		scriptLines = append(scriptLines, strings.TrimPrefix(line, "              "))
	}
	script := strings.Join(scriptLines, "\n")

	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	wrap := fmt.Sprintf("#!/bin/sh\ncase \" $* \" in *\" apply \"*) exec %q \"$@\" --validate=false ;; esac\nexec %q \"$@\"\n", realKubectl, realKubectl)
	if err := os.WriteFile(filepath.Join(binDir, "kubectl"), []byte(wrap), 0o755); err != nil {
		t.Fatalf("write kubectl wrapper: %v", err)
	}

	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"), "KUBECONFIG="+kubeconfig, "HOME="+tmp)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wipe-state script failed: %v\n%s", err, string(out))
	}

	want := []string{"/apis/profiles.sbob/v1beta1/namespaces/ns1/runtimeprofiles/p1-learned"}
	if !reflect.DeepEqual(deleted, want) {
		t.Fatalf("deleted runtimeprofiles = %v, want %v", deleted, want)
	}
}
