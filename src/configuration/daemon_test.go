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

	"boogieman/src/probes/web"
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

func TestDaemonJobLaunchLimits(t *testing.T) {
	scriptPath := filepath.Join(t.TempDir(), "script.yml")
	if err := os.WriteFile(scriptPath, []byte("script: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, options string
		interval      time.Duration
		parallel      int
		invalid       bool
	}{
		{name: "defaults"},
		{name: "limits", options: "    start_interval: 50ms\n    max_parallel: 25\n", interval: 50 * time.Millisecond, parallel: 25},
		{name: "disabled", options: "    start_interval: 0s\n    max_parallel: 0\n"},
		{name: "negative interval", options: "    start_interval: -1s\n", invalid: true},
		{name: "negative parallel", options: "    max_parallel: -1\n", invalid: true},
		{name: "invalid duration", options: "    start_interval: banana\n", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conf, err := DaemonYMLConfiguration([]byte(fmt.Sprintf("jobs:\n  - name: limits\n    script: %q\n%s", scriptPath, tc.options)))
			if tc.invalid {
				if err == nil {
					t.Fatal("invalid limits accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			s := conf.Jobs[0].Script
			if s.StartInterval != tc.interval || s.MaxParallel != tc.parallel {
				t.Fatalf("limits = %v/%d, want %v/%d", s.StartInterval, s.MaxParallel, tc.interval, tc.parallel)
			}
		})
	}
}

func TestDaemonJobLogging(t *testing.T) {
	scriptPath := filepath.Join(t.TempDir(), "script.yml")
	if err := os.WriteFile(scriptPath, []byte("script: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, options, mode string
		interval            time.Duration
		invalid             bool
	}{
		{name: "default", interval: 30 * time.Second},
		{name: "compact default", options: "    log_mode: compact\n", mode: "compact", interval: 30 * time.Second},
		{name: "compact", options: "    log_mode: compact\n    log_progress_interval: 10s\n", mode: "compact", interval: 10 * time.Second},
		{name: "disabled", options: "    log_mode: compact\n    log_progress_interval: 0s\n", mode: "compact"},
		{name: "full", options: "    log_mode: full\n", mode: "full", interval: 30 * time.Second},
		{name: "bad mode", options: "    log_mode: bad\n", invalid: true},
		{name: "bad interval", options: "    log_progress_interval: bad\n", invalid: true},
		{name: "negative interval", options: "    log_progress_interval: -1s\n", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conf, err := DaemonYMLConfiguration([]byte(fmt.Sprintf("jobs:\n  - name: logging\n    script: %q\n%s", scriptPath, tc.options)))
			if tc.invalid {
				if err == nil {
					t.Fatal("invalid logging options accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			s := conf.Jobs[0].Script
			if s.LogMode != tc.mode || s.LogProgressInterval != tc.interval {
				t.Fatalf("logging options: %s %v", s.LogMode, s.LogProgressInterval)
			}
		})
	}
}

func TestProbeDefaultsPrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probes.yml")
	script := `script:
  - name: inherited
    probe:
      name: web
  - name: explicit
    probe:
      name: web
      configuration:
        httpStatusZeroOnError: false
        httpStatus: 0
        urls: [https://explicit.test/]
  - name: vars-win
    probe:
      name: web
      configuration:
        httpStatusZeroOnError: false
  - name: inherited-again
    probe:
      name: web
`
	if err := os.WriteFile(path, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	conf, err := DaemonYMLConfiguration([]byte(fmt.Sprintf(`jobs:
  - name: defaults
    script: %q
    probe_defaults:
      web:
        urls: [https://default.test/]
        httpStatus: 200
        httpStatusZeroOnError: true
    vars:
      vars-win:
        httpStatusZeroOnError: "true"
        httpStatus: "201"
      inherited-again:
        httpStatus: "202"
`, path)))
	if err != nil {
		t.Fatal(err)
	}
	wantFlags := []bool{true, false, true, true}
	wantStatus := []int{200, 0, 201, 202}
	for i, task := range conf.Jobs[0].Script.Tasks {
		c := task.Probe.(*web.Probe).Config
		if c.HTTPStatusZeroOnError != wantFlags[i] || c.HTTPStatus != wantStatus[i] {
			t.Fatalf("%s: %+v", task.Name, c)
		}
		wantURL := "https://default.test/"
		if i == 1 {
			wantURL = "https://explicit.test/"
		}
		if len(c.Urls) != 1 || c.Urls[0] != wantURL {
			t.Fatalf("%s urls: %v", task.Name, c.Urls)
		}
	}
}

func TestProbeDefaultsValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.yml")
	if err := os.WriteFile(path, []byte("script: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{
		"web: null", "web: true", "web: []", "unknown-probe: {}",
		"web: {httpStatusZeroOnError: wrong}", "web: {typoField: true}",
	} {
		t.Run(entry, func(t *testing.T) {
			_, err := DaemonYMLConfiguration([]byte(fmt.Sprintf("jobs:\n  - name: validation\n    script: %q\n    probe_defaults:\n      %s\n", path, entry)))
			if err == nil {
				t.Fatal("invalid defaults accepted")
			}
		})
	}
}
