package configuration

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "boogieman/src/probes/web"
)

func TestDaemonJobTimeoutCancelsWebRequest(t *testing.T) {
	cancelled := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			close(cancelled)
		case <-time.After(2 * time.Second):
			w.WriteHeader(http.StatusGatewayTimeout)
		}
	}))
	defer server.Close()
	scriptPath := filepath.Join(t.TempDir(), "script.yml")
	script := fmt.Sprintf(`script:
  - name: slow-web
    probe:
      name: web
      options:
        timeout: 1500
      configuration:
        urls: [%q]
`, server.URL)
	if err := os.WriteFile(scriptPath, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := DaemonYMLConfiguration([]byte(fmt.Sprintf("jobs:\n  - name: timeout-test\n    script: %q\n    timeout: 100\n", scriptPath)))
	if err != nil {
		t.Fatal(err)
	}
	s := config.Jobs[0].Script
	if s.Timeout != 100*time.Millisecond {
		t.Fatalf("script timeout = %v", s.Timeout)
	}
	start := time.Now()
	s.Run(context.Background())
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("job timeout did not interrupt HTTP request: %v", elapsed)
	}
	if s.Result().Success {
		t.Fatal("timed out script succeeded")
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("server did not observe HTTP request cancellation")
	}
}
