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
