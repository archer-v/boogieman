package configuration

import (
	"boogieman/src/model"
	"boogieman/src/probefactory"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/creasty/defaults"
	"sigs.k8s.io/yaml" // use it instead gopkg.in/yaml.v3 as it also supports json attributes in struct
)

type GlobalOptions struct {
	DefaultSchedule    string `json:"default_schedule"`
	BindTo             string `json:"bind_to" default:"localhost:9091"`
	ExitOnConfigChange bool   `json:"exit_on_config_change" default:"false"`
}

type DaemonConfig struct {
	Global GlobalOptions
	Jobs   []model.ScheduleJob
}

func DaemonYMLConfiguration(data []byte) (config DaemonConfig, err error) {
	// Initialize defaults and decode the daemon's global settings and job definitions.
	if err = defaults.Set(&config); err != nil {
		return
	}
	if err = yaml.Unmarshal(data, &config); err != nil {
		return
	}

	for i, j := range config.Jobs {
		// Validate ProbeDefaults entry
		for probeName, raw := range j.ProbeDefaults {
			var object map[string]json.RawMessage
			if e := json.Unmarshal(raw, &object); e != nil || object == nil {
				return config, fmt.Errorf("[%s] probe_defaults.%s must be a configuration object", j.Name, probeName)
			}
			probeConfig, e := probefactory.NewProbeConfiguration(probeName)
			if e != nil {
				return config, fmt.Errorf("[%s] probe_defaults.%s: %w", j.Name, probeName, e)
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if e = decoder.Decode(probeConfig); e != nil {
				return config, fmt.Errorf("[%s] probe_defaults.%s: %w", j.Name, probeName, e)
			}
		}
		// Validate the logging mode and parse the progress interval (30s by default; zero disables it).
		if j.LogMode != "" && j.LogMode != "full" && j.LogMode != "compact" {
			return config, fmt.Errorf("[%s] log_mode must be full or compact", j.Name)
		}
		logProgressInterval := 30 * time.Second
		if j.LogProgressInterval != "" {
			logProgressInterval, err = time.ParseDuration(j.LogProgressInterval)
			if err != nil || logProgressInterval < 0 {
				return config, fmt.Errorf("[%s] invalid log_progress_interval %q: expected a nonnegative duration", j.Name, j.LogProgressInterval)
			}
		}
		// Validate launch pacing and concurrency limits; zero values leave launches unrestricted.
		var startInterval time.Duration
		if j.StartInterval != "" {
			startInterval, err = time.ParseDuration(j.StartInterval)
			if err != nil {
				return config, fmt.Errorf("[%s] invalid start_interval: %w", j.Name, err)
			}
		}
		if startInterval < 0 || j.MaxParallel < 0 {
			return config, fmt.Errorf("[%s] start_interval and max_parallel must not be negative", j.Name)
		}
		// Read and parse the job's script, applying task configuration overrides from vars.
		var scriptData []byte
		scriptData, err = os.ReadFile(j.ScriptFile)
		if err != nil {
			return
		}
		config.Jobs[i].Script, err = scriptYMLConfiguration(scriptData, j.Vars, j.ProbeDefaults)
		if err != nil {
			err = fmt.Errorf("can't parse configuration from %v: %w", j.ScriptFile, err)
			return
		}
		// Transfer job execution/logging settings to the script; YAML timeout is in milliseconds.
		config.Jobs[i].Script.Timeout = time.Millisecond * j.Timeout
		config.Jobs[i].Script.LogMode = j.LogMode
		config.Jobs[i].Script.LogProgressInterval = logProgressInterval
		config.Jobs[i].Script.StartInterval = startInterval
		config.Jobs[i].Script.MaxParallel = j.MaxParallel
		// Use the global schedule when the job does not specify its own.
		if config.Jobs[i].Schedule == "" {
			config.Jobs[i].Schedule = config.Global.DefaultSchedule
		}
	}
	return
}
