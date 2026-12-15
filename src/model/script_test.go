package model

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"
)

func addScriptTestTask(s *Script, name string, runner ProbeRunner) *ProbeHandler {
	p := &ProbeHandler{Name: name}
	p.SetRunner(runner)
	s.AddTask(NewTask(name, name, TaskMetric{}, p))
	return p
}

func TestScriptTimeout(t *testing.T) {
	var logs bytes.Buffer
	ctx := ContextWithLogger(context.Background(), log.New(&logs, "", 0))
	s := &Script{Timeout: 20 * time.Millisecond}
	cleaned := false
	background := addScriptTestTask(s, "background", func(context.Context) (bool, any) { return true, nil })
	background.CanStayBackground = true
	background.StayBackground = true
	background.SetFinisher(func(context.Context) { cleaned = true })
	var runErr error
	addScriptTestTask(s, "waiting", func(ctx context.Context) (bool, any) {
		select {
		case <-ctx.Done():
			runErr = ctx.Err()
		case <-time.After(time.Second):
			t.Error("script timeout did not cancel the runner")
		}
		// Even a runner reporting success must not make an expired script succeed.
		return true, nil
	})
	laterRuns := 0
	addScriptTestTask(s, "later", func(context.Context) (bool, any) { laterRuns++; return true, nil })
	s.Run(ctx)
	if !strings.Contains(logs.String(), "[script] timeout exceeded (20ms); skipped 1 cgroups") {
		t.Fatalf("missing script timeout log: %s", logs.String())
	}
	if runErr != context.DeadlineExceeded {
		t.Fatalf("runner error = %v, want deadline exceeded", runErr)
	}
	if laterRuns != 0 {
		t.Fatal("next group started after timeout")
	}
	if s.Result().Success {
		t.Fatal("expired script succeeded")
	}
	if !cleaned || background.IsAlive() {
		t.Fatal("background probe was not finished")
	}

	// A scheduled script must be reusable after its previous deadline expires.
	s.Tasks[1].Probe.(*ProbeHandler).SetRunner(func(ctx context.Context) (bool, any) {
		if ctx.Err() != nil {
			t.Errorf("new run inherited cancellation: %v", ctx.Err())
		}
		return true, nil
	})
	s.Run(context.Background())
	if !s.Result().Success || laterRuns != 1 {
		t.Fatal("script did not recover on the next run")
	}
}

func TestScriptCancellation(t *testing.T) {
	for _, alreadyCancelled := range []bool{false, true} {
		t.Run(map[bool]string{false: "between groups", true: "before start"}[alreadyCancelled], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := &Script{}
			firstRuns, laterRuns := 0, 0
			addScriptTestTask(s, "first", func(context.Context) (bool, any) { firstRuns++; cancel(); return true, nil })
			addScriptTestTask(s, "later", func(context.Context) (bool, any) { laterRuns++; return true, nil })
			if alreadyCancelled {
				cancel()
			}
			s.Run(ctx)
			if laterRuns != 0 || (alreadyCancelled && firstRuns != 0) {
				t.Fatal("task started after cancellation")
			}
			if s.Result().Success {
				t.Fatal("cancelled script succeeded")
			}
		})
	}
}

func TestScriptWithoutTimeout(t *testing.T) {
	s := &Script{}
	addScriptTestTask(s, "first", func(ctx context.Context) (bool, any) {
		if _, ok := ctx.Deadline(); ok {
			t.Error("zero timeout introduced a deadline")
		}
		return true, nil
	})
	s.Run(context.Background())
	if !s.Result().Success {
		t.Fatal("script failed")
	}
}

func TestScriptStartIntervalAcrossGroups(t *testing.T) {
	s := &Script{StartInterval: 30 * time.Millisecond}
	starts := make(chan time.Time, 6)
	for _, group := range []string{"first", "first", "second"} {
		p := &ProbeHandler{Name: group}
		p.SetRunner(func(context.Context) (bool, any) { starts <- time.Now(); return true, nil })
		s.AddTask(NewTask(group, group, TaskMetric{}, p))
	}
	for run := 0; run < 2; run++ {
		s.Run(context.Background())
		if !s.Result().Success {
			t.Fatal("paced script failed")
		}
		previous := <-starts
		for i := 1; i < 3; i++ {
			current := <-starts
			if gap := current.Sub(previous); gap < 25*time.Millisecond {
				t.Fatalf("starts too close across tasks/groups: %v", gap)
			}
			previous = current
		}
	}
}

func TestScriptMaxParallel(t *testing.T) {
	s := &Script{MaxParallel: 2}
	entered := make(chan struct{}, 10)
	release := make(chan struct{})
	for i := 0; i < 10; i++ {
		p := &ProbeHandler{Name: "parallel"}
		p.SetRunner(func(ctx context.Context) (bool, any) {
			entered <- struct{}{}
			select {
			case <-release:
				return true, nil
			case <-ctx.Done():
				return false, nil
			}
		})
		s.AddTask(NewTask("parallel", "same", TaskMetric{}, p))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	defer close(release)
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("parallel tasks did not start")
		}
	}
	select {
	case <-entered:
		t.Fatal("parallel limit exceeded")
	case <-time.After(30 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("waiting for a slot ignored cancellation")
	}
	if s.Result().Success {
		t.Fatal("cancelled script succeeded")
	}
	if len(entered) != 0 {
		t.Fatal("queued tasks started after cancellation")
	}
}

func TestScriptTimeoutWhilePacing(t *testing.T) {
	s := &Script{Timeout: 30 * time.Millisecond, StartInterval: time.Second}
	runs := 0
	for i := 0; i < 3; i++ {
		p := &ProbeHandler{Name: "paced"}
		p.SetRunner(func(context.Context) (bool, any) { runs++; return true, nil })
		s.AddTask(NewTask("paced", "same", TaskMetric{}, p))
	}
	start := time.Now()
	s.Run(context.Background())
	if runs != 1 || s.Result().Success {
		t.Fatalf("runs=%d success=%v", runs, s.Result().Success)
	}
	if time.Since(start) >= 500*time.Millisecond {
		t.Fatal("pacing ignored script timeout")
	}
}

func TestScriptCompactLogging(t *testing.T) {
	var logs bytes.Buffer
	logger := log.New(&logs, "", 0)
	ctx := ContextWithLogger(context.Background(), logger)
	s := &Script{LogMode: "compact", LogProgressInterval: 5 * time.Millisecond}
	addScriptTestTask(s, "success", func(ctx context.Context) (bool, any) {
		GetLogger(ctx).Println("probe details must be hidden")
		time.Sleep(25 * time.Millisecond)
		return true, nil
	})
	addScriptTestTask(s, "failure", func(ctx context.Context) (bool, any) { return false, nil })
	s.Run(ctx)
	output := logs.String()
	if strings.Contains(output, "probe details") || strings.Contains(output, "SUCCESS") || strings.Contains(output, "FAIL") {
		t.Fatalf("probe logs leaked: %s", output)
	}
	if !strings.Contains(output, "progress: completed 0/2;") || !strings.Contains(output, "running: 1") {
		t.Fatalf("missing progress: %s", output)
	}
	if summary := s.TaskSummary(); summary != "completed 2/2; succeeded: 1; failed: 1; running: 0; not started: 0" {
		t.Fatal(summary)
	}
	// Completed results from the preceding run must not count as current progress.
	s.LogProgressInterval = 0
	s.Timeout = 20 * time.Millisecond
	s.StartInterval = time.Second
	logs.Reset()
	s.Run(ctx)
	if summary := s.TaskSummary(); summary != "completed 1/2; succeeded: 1; failed: 0; running: 0; not started: 1" {
		t.Fatal(summary)
	}
	if strings.Contains(logs.String(), "progress:") {
		t.Fatal("disabled progress was logged")
	}
	if !strings.Contains(logs.String(), "timeout exceeded (20ms)") {
		t.Fatalf("missing timeout: %s", logs.String())
	}
}

func TestScriptFullLogging(t *testing.T) {
	for _, mode := range []string{"", "full"} {
		var logs bytes.Buffer
		s := &Script{LogMode: mode, LogProgressInterval: time.Millisecond}
		addScriptTestTask(s, "visible", func(ctx context.Context) (bool, any) { GetLogger(ctx).Print("probe details"); return true, nil })
		s.Run(ContextWithLogger(context.Background(), log.New(&logs, "", 0)))
		if !strings.Contains(logs.String(), "probe details") || !strings.Contains(logs.String(), "SUCCESS") {
			t.Fatal("full logging suppressed")
		}
		if strings.Contains(logs.String(), "progress:") {
			t.Fatal("full mode logged progress")
		}
	}
}
