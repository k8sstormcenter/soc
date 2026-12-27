package e2e

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// GoldenNormalizeContext carries cluster-specific values (node hostnames, cluster
// names) that should be replaced with deterministic placeholders.
type GoldenNormalizeContext struct {
	NodeHostnames []string
	ClusterNames  []string
}

var (
	// Timestamp fields whose values are unconditionally replaced with "<TS>".
	goldenTSFields = map[string]bool{
		"time_":               true,
		"event_time":          true,
		"updated_at":          true,
		"first":               true,
		"last":                true,
		"first_seen":          true,
		"last_seen":           true,
		"observation_since":   true,
		"last_mode_change_at": true,
		"ts":                  true,
		"row_time":            true,
	}

	// Process identifier fields replaced with "<PID>".
	goldenPIDFields = map[string]bool{
		"pid":      true,
		"ppid":     true,
		"upid":     true,
		"tgid":     true,
		"host_pid": true,
	}

	// Volatile UUID / hash identifier fields replaced with "<ID>".
	goldenIDFields = map[string]bool{
		"pod_uid":        true,
		"container_id":   true,
		"unique_id":      true,
		"order_id":       true,
		"dedup_order_id": true,
		"incident":       true,
		"anomaly_hash":   true,
	}

	// Node / cluster identity fields.
	goldenNodeFields = map[string]bool{
		"hostname":  true,
		"node_name": true,
		"node":      true,
	}
	goldenClusterFields = map[string]bool{
		"cluster_name": true,
		"cluster_id":   true,
	}
	goldenPortFields = map[string]bool{
		"port":        true,
		"src_port":    true,
		"dst_port":    true,
		"remote_port": true,
		"local_port":  true,
	}

	goldenDurationFields = map[string]bool{
		"observation_seconds": true,
	}

	reISO8601     = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?\b`)
	reEpochLong   = regexp.MustCompile(`\b1[6-9]\d{8}(?:\d{3}|\d{6}|\d{9})?\b`)
	reUUID        = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)
	reHexHash     = regexp.MustCompile(`\b[0-9a-fA-F]{32,64}\b`)
	reK8sIP       = regexp.MustCompile(`\b10\.(?:42|43)\.\d{1,3}\.\d{1,3}\b`)
	reRSPod       = regexp.MustCompile(`\b((?:golden|soc|pl|honey|bob|dx|vizier|adaptive|clickhouse|chi)[a-z0-9-]*)-[a-z0-9]{6,10}-[bcdfghjklmnpqrstvwxz2456789]{5}\b`)
	reDSPod       = regexp.MustCompile(`\b((?:golden|soc|pl|honey|bob-daemon|dx-daemon|vizier-pem|adaptive-export)[a-z0-9-]*)-[bcdfghjklmnpqrstvwxz2456789]{5}\b`)
	reSBOBProfile = regexp.MustCompile(`\bsbob-([a-z0-9-]+)-([0-9a-f]{8})-([0-9a-f]{8})(-c|-e)?(\.process)?\b`)
	reEphPortStr  = regexp.MustCompile(`:([3-6]\d{4})\b`)
)

func normalizeGoldenString(s string, ctx GoldenNormalizeContext) string {
	out := s
	for _, host := range ctx.NodeHostnames {
		if host != "" {
			out = strings.ReplaceAll(out, host, "<NODE>")
		}
	}
	for _, cl := range ctx.ClusterNames {
		if cl != "" {
			out = strings.ReplaceAll(out, cl, "<CLUSTER>")
		}
	}
	out = reISO8601.ReplaceAllString(out, "<TS>")
	out = reUUID.ReplaceAllString(out, "<ID>")
	out = reHexHash.ReplaceAllString(out, "<ID>")
	out = reK8sIP.ReplaceAllString(out, "<K8S_IP>")
	out = reRSPod.ReplaceAllStringFunc(out, func(m string) string {
		parts := strings.Split(m, "-")
		if len(parts) < 3 {
			return m
		}
		rsHash := parts[len(parts)-2]
		if !strings.ContainsAny(rsHash, "0123456789") {
			return m
		}
		return strings.Join(parts[:len(parts)-2], "-") + "-<POD>"
	})
	out = reDSPod.ReplaceAllString(out, "$1-<POD>")
	out = reSBOBProfile.ReplaceAllString(out, "sbob-$1-<ID>-<SPEC>$4$5")
	out = reEpochLong.ReplaceAllString(out, "<TS>")
	out = reEphPortStr.ReplaceAllStringFunc(out, func(m string) string {
		p, err := strconv.Atoi(strings.TrimPrefix(m, ":"))
		if err == nil && p >= 32768 && p <= 65535 {
			return ":<EPH_PORT>"
		}
		return m
	})
	return out
}

func isEphemeralPortNumber(v any) bool {
	var p int64
	switch n := v.(type) {
	case int:
		p = int64(n)
	case int32:
		p = int64(n)
	case int64:
		p = n
	case uint16:
		p = int64(n)
	case uint32:
		p = int64(n)
	case uint64:
		p = int64(n)
	case float64:
		if n != float64(int64(n)) {
			return false
		}
		p = int64(n)
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		if err != nil {
			return false
		}
		p = parsed
	default:
		return false
	}
	return p >= 32768 && p <= 65535
}

// normalizeGoldenValue recursively normalizes volatile fields in maps, slices,
// and strings into deterministic placeholders for Tier 1 / Tier 2 comparisons.
func normalizeGoldenValue(key string, val any, ctx GoldenNormalizeContext) any {
	k := strings.ToLower(strings.TrimSpace(key))
	if k != "" {
		if goldenTSFields[k] {
			return "<TS>"
		}
		if goldenPIDFields[k] {
			return "<PID>"
		}
		if goldenIDFields[k] {
			return "<ID>"
		}
		if goldenNodeFields[k] {
			if s, ok := val.(string); ok && s != "" {
				return "<NODE>"
			}
		}
		if goldenClusterFields[k] {
			if s, ok := val.(string); ok && s != "" {
				return "<CLUSTER>"
			}
		}
		if goldenDurationFields[k] {
			return "<DURATION>"
		}
		if goldenPortFields[k] && isEphemeralPortNumber(val) {
			return "<EPH_PORT>"
		}
	}

	switch typed := val.(type) {
	case map[string]any:
		res := make(map[string]any, len(typed))
		for mk, mv := range typed {
			res[mk] = normalizeGoldenValue(mk, mv, ctx)
		}
		return res
	case []any:
		res := make([]any, len(typed))
		for i, elem := range typed {
			res[i] = normalizeGoldenValue("", elem, ctx)
		}
		return res
	case string:
		return normalizeGoldenString(typed, ctx)
	default:
		return val
	}
}

func normalizeGoldenRow(cols []string, row []string, ctx GoldenNormalizeContext) map[string]any {
	out := make(map[string]any, len(cols))
	for i, c := range cols {
		var raw any = ""
		if i < len(row) {
			raw = row[i]
		}
		out[c] = normalizeGoldenValue(c, raw, ctx)
	}
	return out
}

func normalizeGoldenJSON(raw []byte, ctx GoldenNormalizeContext) ([]byte, error) {
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	norm := normalizeGoldenValue("", parsed, ctx)
	return json.MarshalIndent(norm, "", "  ")
}

func TestGoldenNormalizeVolatileFields(t *testing.T) {
	ctx := GoldenNormalizeContext{
		NodeHostnames: []string{"ci-k3s-node-01"},
		ClusterNames:  []string{"soc-ci-pr-42"},
	}

	input := map[string]any{
		"time_":               "2026-12-27 21:00:01.123456789",
		"event_time":          "2026-12-27T21:00:02Z",
		"updated_at":          int64(1798405200),
		"first_seen":          "1798405200123456789",
		"last_seen":           "2026-12-27T21:05:00+00:00",
		"observation_since":   "2026-12-27T20:55:00Z",
		"last_mode_change_at": "2026-12-27T20:59:00Z",
		"ts":                  "1798405200000",
		"row_time":            "2026-12-27 21:00:01",
		"pid":                 4242,
		"ppid":                101,
		"upid":                "550e8400-e29b-41d4-a716-446655440000",
		"tgid":                4243,
		"host_pid":            99999,
		"pod_uid":             "123e4567-e89b-12d3-a456-426614174000",
		"container_id":        "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
		"unique_id":           "abc123",
		"order_id":            "ord-123",
		"dedup_order_id":      "dedup-123",
		"incident":            "inc-789",
		"anomaly_hash":        "0123456789abcdef0123456789abcdef",
		"hostname":            "ci-k3s-node-01",
		"cluster_name":        "soc-ci-pr-42",
		"src_port":            49152,
		"dst_port":            4318,
		"pod":                 "golden-probe/golden-app-7f8b9c6d4f-x7k2p",
		"daemon_pod":          "honey/dx-daemon-9k7m2",
		"endpoint":            "10.42.0.15:54321",
		"service_ip":          "10.43.100.22",
		"observation_seconds": 142,
		"profile_c":           "sbob-golden-app-1234abcd-5678ef01-c",
		"profile_e":           "sbob-golden-app-deadbeef-cafebabe-e",
		"profile_selinux":     "sbob-golden-app-1234abcd-5678ef01.process",
		"profile_plain":       "sbob-golden-app-1234abcd-5678ef01",
		"stable_label":        "golden-probe",
	}

	got := normalizeGoldenValue("", input, ctx).(map[string]any)

	wants := map[string]any{
		"time_":               "<TS>",
		"event_time":          "<TS>",
		"updated_at":          "<TS>",
		"first_seen":          "<TS>",
		"last_seen":           "<TS>",
		"observation_since":   "<TS>",
		"last_mode_change_at": "<TS>",
		"ts":                  "<TS>",
		"row_time":            "<TS>",
		"pid":                 "<PID>",
		"ppid":                "<PID>",
		"upid":                "<PID>",
		"tgid":                "<PID>",
		"host_pid":            "<PID>",
		"pod_uid":             "<ID>",
		"container_id":        "<ID>",
		"unique_id":           "<ID>",
		"order_id":            "<ID>",
		"dedup_order_id":      "<ID>",
		"incident":            "<ID>",
		"anomaly_hash":        "<ID>",
		"hostname":            "<NODE>",
		"cluster_name":        "<CLUSTER>",
		"src_port":            "<EPH_PORT>",
		"dst_port":            4318,
		"pod":                 "golden-probe/golden-app-<POD>",
		"daemon_pod":          "honey/dx-daemon-<POD>",
		"endpoint":            "<K8S_IP>:<EPH_PORT>",
		"service_ip":          "<K8S_IP>",
		"observation_seconds": "<DURATION>",
		"profile_c":           "sbob-golden-app-<ID>-<SPEC>-c",
		"profile_e":           "sbob-golden-app-<ID>-<SPEC>-e",
		"profile_selinux":     "sbob-golden-app-<ID>-<SPEC>.process",
		"profile_plain":       "sbob-golden-app-<ID>-<SPEC>",
		"stable_label":        "golden-probe",
	}

	for k, want := range wants {
		if !reflect.DeepEqual(got[k], want) {
			t.Errorf("field %q: got %#v, want %#v", k, got[k], want)
		}
	}
}

func TestGoldenNormalizeDeterministicJSON(t *testing.T) {
	ctx := GoldenNormalizeContext{NodeHostnames: []string{"node-a"}, ClusterNames: []string{"cluster-1"}}
	a := []byte(`{"event_time":"2026-12-27T01:02:03Z","pid":123,"pod":"golden-app-6b8f7d9c4f-x7k2p","ip":"10.42.1.5","node":"node-a"}`)
	b := []byte(`{"event_time":"2026-12-27T23:59:59Z","pid":9876,"pod":"golden-app-9f7d6c8b4f-m4q8r","ip":"10.42.9.22","node":"node-a"}`)

	na, err := normalizeGoldenJSON(a, ctx)
	if err != nil {
		t.Fatalf("normalize a: %v", err)
	}
	nb, err := normalizeGoldenJSON(b, ctx)
	if err != nil {
		t.Fatalf("normalize b: %v", err)
	}
	if string(na) != string(nb) {
		t.Fatalf("expected identical normalized JSON:\na=%s\nb=%s", na, nb)
	}
}

func TestGoldenNormalizeRow(t *testing.T) {
	ctx := GoldenNormalizeContext{NodeHostnames: []string{"worker-0"}, ClusterNames: []string{"soc-ci"}}
	cols := []string{"namespace", "workload_name", "hostname", "event_time", "remote_port"}
	row := []string{"golden-probe", "golden-app", "worker-0", "2026-12-27T12:00:00Z", "41234"}
	got := normalizeGoldenRow(cols, row, ctx)
	if got["namespace"] != "golden-probe" || got["workload_name"] != "golden-app" {
		t.Fatalf("unexpected stable fields: %#v", got)
	}
	if got["hostname"] != "<NODE>" || got["event_time"] != "<TS>" || got["remote_port"] != "<EPH_PORT>" {
		t.Fatalf("unexpected normalized fields: %#v", got)
	}
}
