package e2e

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"px.dev/pixie/src/api/proto/vizierpb"
)

var standalonePEMTables = []string{
	"http_events",
	"tls_events",
	"websocket_events",
	"connections",
	"dns_events",
	"conn_stats",
	"process_stats",
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate free local port: %v", err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func startPEMPortForward(t *testing.T) string {
	t.Helper()
	podName, err := kubectlRun("", "-n", "pl", "get", "pods", "-l", "name=vizier-pem", "-o", "jsonpath={.items[0].metadata.name}")
	if err != nil || strings.TrimSpace(podName) == "" {
		t.Fatalf("locate vizier-pem pod in namespace pl: err=%v out=%q", err, podName)
	}
	podName = strings.TrimSpace(podName)
	localPort := freeLocalPort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", localPort)

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, kubectlBin(), "-n", "pl", "port-forward", fmt.Sprintf("pod/%s", podName), fmt.Sprintf("%d:50305", localPort))
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start port-forward to pl/%s:50305: %v", podName, err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		conn, dialErr := net.DialTimeout("tcp", addr, 500*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			t.Logf("port-forward ready: %s -> pl/%s:50305", addr, podName)
			return addr
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for port-forward %s -> pl/%s:50305", addr, podName)
	return ""
}

func execDirectScript(ctx context.Context, client vizierpb.VizierServiceClient, pxl string) (int64, error) {
	stream, err := client.ExecuteScript(ctx, &vizierpb.ExecuteScriptRequest{
		QueryStr: pxl,
	})
	if err != nil {
		return 0, err
	}
	var totalRows int64
	for {
		resp, recvErr := stream.Recv()
		if recvErr == io.EOF {
			return totalRows, nil
		}
		if recvErr != nil {
			return totalRows, recvErr
		}
		if st := resp.GetStatus(); st != nil && st.GetCode() != 0 {
			return totalRows, fmt.Errorf("script status code=%d msg=%s", st.GetCode(), st.GetMessage())
		}
		if batch := resp.GetData().GetBatch(); batch != nil {
			totalRows += batch.GetNumRows()
		}
	}
}

func TestStandalonePEMDirectTables(t *testing.T) {
	if !isStandalonePEMMode() {
		t.Skip("skipping standalone-pem direct :50305 test outside standalone-pem mode")
	}

	addr := startPEMPortForward(t)

	tokOut, err := kubectlRun("", "-n", "pl", "create", "token", "pl-adaptive-export-service-account", "--audience=px-soc")
	if err != nil {
		t.Fatalf("create bound SA token for pl/pl-adaptive-export-service-account: %v", err)
	}
	token := strings.TrimSpace(tokOut)
	if token == "" {
		t.Fatalf("empty bound SA token returned for pl/pl-adaptive-export-service-account")
	}

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer dialCancel()
	conn, err := grpc.DialContext(
		dialCtx,
		addr,
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{InsecureSkipVerify: true})),
		grpc.WithBlock(),
	)
	if err != nil {
		t.Fatalf("dial standalone-pem direct gRPC %s: %v", addr, err)
	}
	defer conn.Close()

	client := vizierpb.NewVizierServiceClient(conn)

	t.Run("unauthenticated_rejected", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, err := execDirectScript(ctx, client, "import px; px.display(px.DataFrame(table='http_events', start_time='-5m').head(1))")
		if err == nil {
			t.Fatalf("expected unauthenticated ExecuteScript on :50305 to be rejected, got nil error")
		}
		code := status.Code(err)
		if code != codes.Unauthenticated {
			t.Fatalf("expected gRPC Unauthenticated for unauthenticated ExecuteScript, got code=%s err=%v", code, err)
		}
		t.Logf("PASS unauthenticated ExecuteScript rejected with %s: %v", code, err)
	})

	for _, tbl := range standalonePEMTables {
		tbl := tbl
		t.Run("table/"+tbl, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			authCtx := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+token))
			pxl := fmt.Sprintf("import px; px.display(px.DataFrame(table='%s', start_time='-5m').head(5))", tbl)
			start := time.Now()
			rows, err := execDirectScript(authCtx, client, pxl)
			dur := time.Since(start).Round(time.Millisecond)
			if err != nil {
				t.Fatalf("FAIL standalone-pem direct table=%s dur=%s err=%v", tbl, dur, err)
			}
			t.Logf("PASS standalone-pem direct table=%s dur=%s rows=%d", tbl, dur, rows)
		})
	}
}
