package scheduler

import (
	"boogieman/src/model"
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"
)

func TestCompactJobLogs(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "timeout"}[timeout], func(t *testing.T) {
			var output bytes.Buffer
			logger := model.NewChainLogger(log.New(&output, "", 0), "test-job")
			s := &model.Script{LogMode: "compact"}
			if timeout {
				s.Timeout = 10 * time.Millisecond
				s.StartInterval = time.Second
			}
			for i := 0; i < 2; i++ {
				p := &model.ProbeHandler{Name: "hidden"}
				p.SetRunner(func(ctx context.Context) (bool, any) { model.GetLogger(ctx).Print("probe details"); return true, nil })
				s.AddTask(model.NewTask("hidden", "same", model.TaskMetric{}, p))
			}
			runScript(context.Background(), s, logger)
			logs := output.String()
			for _, want := range []string{"[test-job] starting the job; tasks: 2", "[test-job] job has been finished; duration:"} {
				if !strings.Contains(logs, want) {
					t.Fatalf("missing %q: %s", want, logs)
				}
			}
			if strings.Contains(logs, "probe details") || strings.Contains(logs, "[hidden]") {
				t.Fatalf("probe logs leaked: %s", logs)
			}
			if timeout {
				if !strings.Contains(logs, "timeout exceeded (10ms)") || !strings.Contains(logs, "success: false; completed 1/2;") || !strings.Contains(logs, "not started: 1") {
					t.Fatal(logs)
				}
			} else if !strings.Contains(logs, "success: true; completed 2/2; succeeded: 2; failed: 0; running: 0; not started: 0") {
				t.Fatal(logs)
			}
		})
	}
}
