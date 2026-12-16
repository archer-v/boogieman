package configuration

import (
	"boogieman/src/model"
	"boogieman/src/probefactory"
	"encoding/json"
	"fmt"
	"github.com/creasty/defaults"
	"sigs.k8s.io/yaml" // uses it instead gopkg.in/yaml.v3 as it also supports json attributes in struct
)

type script struct {
	// Timeout time.Duration `default:"60s"`
	Script []task
}

type task struct {
	Name   string
	Probe  probe
	CGroup string
	Metric model.TaskMetric `json:"metric"`
}

type probe struct {
	Name             string
	RawConfiguration *json.RawMessage `json:"configuration"`
	Configuration    any              `json:"-"`
	Options          model.ProbeOptions
	Expect           bool
}

func ScriptYMLConfiguration(data []byte, overrideConfigOptions ...map[string]map[string]string) (s *model.Script, err error) {
	var overrides map[string]map[string]string
	if len(overrideConfigOptions) > 0 {
		overrides = overrideConfigOptions[0]
	}
	return scriptYMLConfiguration(data, overrides, nil)
}

// Apply built-in defaults, job defaults by probe type, explicit task configuration,
// and finally vars by task name. Decode in layers to preserve explicit false/zero values.
func scriptYMLConfiguration(data []byte, configOptions map[string]map[string]string, probeDefaults map[string]json.RawMessage) (s *model.Script, err error) {
	s = &model.Script{}
	parsed := script{}
	if err = defaults.Set(&parsed); err != nil {
		return
	}
	if err = yaml.Unmarshal(data, &parsed); err != nil {
		return
	}

	var p model.Prober
	for _, t := range parsed.Script {
		var config any
		// get the probe configuration struct
		config, err = probefactory.NewProbeConfiguration(t.Probe.Name)
		if err != nil {
			err = fmt.Errorf("[%v] %w", t.Name, err)
			return
		}
		// Job defaults are decoded first; a fresh config per task prevents cross-task mutations.
		jobDefaults, hasDefaults := probeDefaults[t.Probe.Name]
		if hasDefaults {
			if err = json.Unmarshal(jobDefaults, config); err != nil {
				return nil, fmt.Errorf("[%s] probe_defaults.%s: %w", t.Name, t.Probe.Name, err)
			}
		}
		// Explicit task values override defaults, including false, zero, and empty slices.
		structured := hasDefaults
		if t.Probe.RawConfiguration != nil {
			if e := json.Unmarshal(*t.Probe.RawConfiguration, config); e == nil {
				structured = true
			} else {
				if hasDefaults {
					return nil, fmt.Errorf("[%s] configuration must be an object compatible with probe_defaults.%s: %w", t.Name, t.Probe.Name, e)
				}
				// Preserve the existing raw configuration fallback when no job defaults apply.
				config = []byte(*t.Probe.RawConfiguration)
			}
		}
		// Task-specific vars have the highest priority, including defaults-only configurations.
		if structured {
			for fName, fValue := range configOptions[t.Name] {
				if err = setStructField(config, fName, fValue); err != nil {
					return nil, fmt.Errorf("[%s] %w", t.Name, err)
				}
			}
		}

		p, err = probefactory.NewProbe(t.Probe.Name, t.Probe.Options, config)
		if err != nil {
			err = fmt.Errorf("[%v] %w", t.Name, err)
			return
		}
		s.AddTask(model.NewTask(t.Name, t.CGroup, t.Metric, p))
	}
	return
}
