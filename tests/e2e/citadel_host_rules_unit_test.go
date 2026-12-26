package e2e

import (
	"os/exec"
	"strings"
	"testing"
)

func parseRuleTags(rendered string) map[string][]string {
	out := map[string][]string{}
	var curID string
	inTags := false
	for _, raw := range strings.Split(rendered, "\n") {
		trim := strings.TrimSpace(raw)
		if strings.HasPrefix(trim, "id: ") {
			curID = strings.TrimSpace(strings.TrimPrefix(trim, "id:"))
			inTags = false
			continue
		}
		if trim == "tags:" {
			inTags = true
			continue
		}
		if inTags {
			if strings.HasPrefix(trim, "- ") {
				tag := strings.Trim(strings.TrimSpace(strings.TrimPrefix(trim, "-")), `"'`)
				if curID != "" {
					out[curID] = append(out[curID], tag)
				}
			} else if trim != "" && !strings.HasPrefix(trim, "#") {
				inTags = false
			}
		}
	}
	return out
}

func TestCitadelHostRulesDefaultAndOverride(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not installed")
	}
	chartDir := prepareChartWithoutDeps(t)
	wantHost := []string{"R1000", "R1002", "R1005", "R1007", "R1008", "R1015"}

	out, err := exec.Command("helm", "template", "soc", chartDir, "-s", "templates/kubescape/default-rules.yaml").CombinedOutput()
	if err != nil {
		t.Fatalf("helm template default-rules.yaml failed: %v\n%s", err, string(out))
	}
	got := parseRuleTags(string(out))
	for _, id := range wantHost {
		tags := "," + strings.Join(got[id], ",") + ","
		if !strings.Contains(tags, ",context:kubernetes,") || !strings.Contains(tags, ",context:host,") {
			t.Errorf("rule %s missing context:kubernetes + context:host tags: %v", id, got[id])
		}
	}
	for _, tg := range got["R1006"] {
		if tg == "context:host" || tg == "context:kubernetes" {
			t.Errorf("rule R1006 should not carry context tags in default render, got: %v", got["R1006"])
		}
	}

	outOff, err := exec.Command("helm", "template", "soc", chartDir, "--set", "kubescape.hostRules={}", "-s", "templates/kubescape/default-rules.yaml").CombinedOutput()
	if err != nil {
		t.Fatalf("helm template empty hostRules failed: %v\n%s", err, string(outOff))
	}
	gotOff := parseRuleTags(string(outOff))
	for _, id := range wantHost {
		for _, tg := range gotOff[id] {
			if tg == "context:host" {
				t.Errorf("rule %s still had context:host when kubescape.hostRules={}", id)
			}
		}
	}
}
