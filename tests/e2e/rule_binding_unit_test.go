package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	legacyProfileLabel  = "kubescape.io/user-defined-profile"
	currentProfileLabel = "sbob/user-defined-profile"
)

type matchExpr struct {
	key      string
	operator string
	values   []string
}

type ruleAlertBindingDoc struct {
	name              string
	namespaceSelector []matchExpr
	podSelector       []matchExpr
}

func TestRuleAlertBindingSelectorPartitionAndNoLegacyLabel(t *testing.T) {
	helmBin, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not found on PATH")
	}

	chartDir := filepath.Join("..", "..", "charts", "soc")
	cmd := exec.Command(helmBin, "template", "soc", chartDir, "-n", "honey", "-f", "values-ci-external.yaml")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, string(out))
	}
	rendered := string(out)

	// Verify no rendered template document references the legacy label key.
	if strings.Contains(rendered, legacyProfileLabel) {
		t.Fatalf("rendered chart output contains legacy label %q", legacyProfileLabel)
	}

	// Verify standalone manifests in tree/kubescape/*.yaml do not reference the legacy label key.
	treeFiles, err := filepath.Glob(filepath.Join("..", "..", "tree", "kubescape", "*.yaml"))
	if err != nil {
		t.Fatalf("glob tree/kubescape/*.yaml: %v", err)
	}
	if len(treeFiles) == 0 {
		t.Fatal("expected at least one YAML file under tree/kubescape/")
	}
	for _, path := range treeFiles {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if strings.Contains(string(data), legacyProfileLabel) {
			t.Fatalf("%s contains legacy label %q", path, legacyProfileLabel)
		}
	}

	bindings := parseRuleAlertBindings(t, rendered)
	if len(bindings) == 0 {
		t.Fatal("expected rendered RuntimeRuleAlertBinding documents, found none")
	}

	byName := make(map[string]ruleAlertBindingDoc, len(bindings))
	for _, b := range bindings {
		byName[b.name] = b
	}

	allPods, ok := byName["all-rules-all-pods"]
	if !ok {
		t.Fatal("missing RuntimeRuleAlertBinding all-rules-all-pods")
	}
	boundPods, ok := byName["all-rules-bound-pods"]
	if !ok {
		t.Fatal("missing RuntimeRuleAlertBinding all-rules-bound-pods")
	}

	if !hasPodExpr(allPods.podSelector, currentProfileLabel, "DoesNotExist") {
		t.Fatalf("all-rules-all-pods podSelector must require %s DoesNotExist, got %+v", currentProfileLabel, allPods.podSelector)
	}
	if !hasPodExpr(boundPods.podSelector, currentProfileLabel, "Exists") {
		t.Fatalf("all-rules-bound-pods podSelector must require %s Exists, got %+v", currentProfileLabel, boundPods.podSelector)
	}

	cases := []struct {
		name      string
		namespace string
		labels    map[string]string
		want      []string
	}{
		{
			name:      "default namespace unlabeled pod",
			namespace: "default",
			labels:    map[string]string{},
			want:      []string{"all-rules-all-pods"},
		},
		{
			name:      "default namespace legacy label pod",
			namespace: "default",
			labels:    map[string]string{legacyProfileLabel: "legacy"},
			want:      []string{"all-rules-all-pods"},
		},
		{
			name:      "default namespace bound profile pod",
			namespace: "default",
			labels:    map[string]string{currentProfileLabel: "app-prof"},
			want:      []string{"all-rules-bound-pods"},
		},
		{
			name:      "otel-demo namespace unlabeled pod",
			namespace: "otel-demo",
			labels:    map[string]string{},
			want:      nil,
		},
		{
			name:      "otel-demo namespace bound profile pod",
			namespace: "otel-demo",
			labels:    map[string]string{currentProfileLabel: "app-prof"},
			want:      []string{"all-rules-bound-pods"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nsLabels := map[string]string{"kubernetes.io/metadata.name": tc.namespace}
			var got []string
			for _, b := range bindings {
				if matchAll(b.namespaceSelector, nsLabels) && matchAll(b.podSelector, tc.labels) {
					got = append(got, b.name)
				}
			}
			if !sameStringSet(got, tc.want) {
				t.Fatalf("matched bindings = %v, want %v", got, tc.want)
			}
		})
	}
}

func hasPodExpr(exprs []matchExpr, key, operator string) bool {
	for _, e := range exprs {
		if e.key == key && e.operator == operator {
			return true
		}
	}
	return false
}

func matchAll(exprs []matchExpr, labels map[string]string) bool {
	for _, e := range exprs {
		val, exists := labels[e.key]
		switch e.operator {
		case "Exists":
			if !exists {
				return false
			}
		case "DoesNotExist":
			if exists {
				return false
			}
		case "In":
			if !exists || !containsString(e.values, val) {
				return false
			}
		case "NotIn":
			if exists && containsString(e.values, val) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, s := range a {
		counts[s]++
	}
	for _, s := range b {
		counts[s]--
		if counts[s] < 0 {
			return false
		}
	}
	return true
}

// parseRuleAlertBindings extracts RuntimeRuleAlertBinding names and selector
// matchExpressions using only the standard library to avoid extra go.mod deps.
func parseRuleAlertBindings(t *testing.T, yamlStream string) []ruleAlertBindingDoc {
	t.Helper()
	var docs []ruleAlertBindingDoc
	for _, rawDoc := range strings.Split(yamlStream, "\n---") {
		if !strings.Contains(rawDoc, "kind: RuntimeRuleAlertBinding") {
			continue
		}
		var doc ruleAlertBindingDoc
		section := ""
		inMetadata := false
		inMatchExpr := false
		inValues := false
		var currentExpr *matchExpr

		flushExpr := func() {
			if currentExpr == nil {
				return
			}
			switch section {
			case "namespaceSelector":
				doc.namespaceSelector = append(doc.namespaceSelector, *currentExpr)
			case "podSelector":
				doc.podSelector = append(doc.podSelector, *currentExpr)
			}
			currentExpr = nil
		}

		for _, line := range strings.Split(rawDoc, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			indent := len(line) - len(strings.TrimLeft(line, " "))

			if indent == 0 {
				flushExpr()
				inMetadata = trimmed == "metadata:"
				section = ""
				inMatchExpr = false
				inValues = false
				continue
			}
			if inMetadata {
				if indent == 2 && strings.HasPrefix(trimmed, "name:") {
					doc.name = trimYAMLValue(strings.TrimPrefix(trimmed, "name:"))
				}
				continue
			}
			if indent == 2 {
				flushExpr()
				inMatchExpr = false
				inValues = false
				switch trimmed {
				case "namespaceSelector:":
					section = "namespaceSelector"
				case "podSelector:":
					section = "podSelector"
				default:
					section = ""
				}
				continue
			}
			if section == "" {
				continue
			}
			if indent == 4 && trimmed == "matchExpressions:" {
				inMatchExpr = true
				inValues = false
				continue
			}
			if !inMatchExpr {
				continue
			}
			if strings.HasPrefix(trimmed, "- key:") {
				flushExpr()
				inValues = false
				currentExpr = &matchExpr{
					key: trimYAMLValue(strings.TrimPrefix(trimmed, "- key:")),
				}
				continue
			}
			if currentExpr == nil {
				continue
			}
			if strings.HasPrefix(trimmed, "operator:") {
				inValues = false
				currentExpr.operator = trimYAMLValue(strings.TrimPrefix(trimmed, "operator:"))
				continue
			}
			if trimmed == "values:" {
				inValues = true
				continue
			}
			if inValues && strings.HasPrefix(trimmed, "- ") {
				currentExpr.values = append(currentExpr.values, trimYAMLValue(strings.TrimPrefix(trimmed, "- ")))
				continue
			}
		}
		flushExpr()
		if doc.name == "" {
			t.Fatalf("parsed RuntimeRuleAlertBinding without metadata.name:\n%s", rawDoc)
		}
		docs = append(docs, doc)
	}
	return docs
}

func trimYAMLValue(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}
