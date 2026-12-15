package model

import (
	"time"

	"github.com/go-co-op/gocron"
)

type ScheduleJob struct {
	Name       string        `json:"name"`
	ScriptFile string        `json:"script"`
	Schedule   string        `json:"schedule"`
	Once       bool          `json:"once"`
	Timeout    time.Duration `json:"timeout"`
	// LogMode selects full probe logs (default) or compact progress and summary logs.
	LogMode string `json:"log_mode,omitempty"`
	// LogProgressInterval is a duration such as "30s"; empty defaults to 30s, "0s" disables progress.
	LogProgressInterval string `json:"log_progress_interval,omitempty"`
	// StartInterval is the delay between task starts, e.g. "50ms"; empty or "0s" disables pacing.
	StartInterval string `json:"start_interval,omitempty"`
	// MaxParallel is the maximum number of tasks executing Task.Start concurrently; zero means unlimited.
	// A task releases its slot when Task.Start returns, even if its probe stays in the background.
	MaxParallel int         `json:"max_parallel,omitempty"`
	NextStartAt time.Time   `json:"nextStartAt"` // exclusively for JSON export
	Script      *Script     `json:"-"`
	CronJob     *gocron.Job `json:"-"`
	Vars        map[string]map[string]string
}
