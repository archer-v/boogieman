package model

import (
	"context"
	"sync"
	"time"

	"github.com/enriquebris/goconcurrentqueue"
	"github.com/starshiptroopers/uidgenerator"
)

var uidGenerator *uidgenerator.UIDGenerator

func init() {
	conf := uidgenerator.Cfg{
		Alfa:      "1234567890abcdef",
		Format:    "XXXXX",
		Validator: "[0-9a-zA-Z]{5}",
	}
	uidGenerator = uidgenerator.New(
		&conf,
	)
}

type Script struct {
	// LogMode is "full" (or empty) for probe logs, "compact" for progress and totals only.
	LogMode string `json:"-"`
	// LogProgressInterval controls compact progress reporting; zero disables intermediate logs.
	LogProgressInterval time.Duration `json:"-"`
	counts              taskCounts
	// StartInterval spaces task starts across all groups; zero disables pacing.
	StartInterval time.Duration `json:"-"`
	// MaxParallel is the maximum number of tasks executing Task.Start concurrently; zero means unlimited.
	// A task releases its slot when Task.Start returns, even if its probe stays in the background.
	MaxParallel int           `json:"-"`
	Timeout     time.Duration `json:"-"`
	Tasks       []*Task
	CGroups     []*CGroup `json:"-"`
	Worker
	anonymousCGroup   *CGroup
	probesStayedAlive *goconcurrentqueue.FIFO
	logger            Logger
}

type ScriptResult struct {
	Result `json:"result"`
	Status string       `json:"status"`
	Tasks  []TaskResult `json:"tasks"`
}

// Run starts the script and blocks until finish
func (s *Script) Run(ctx context.Context) {
	if s.probesStayedAlive == nil {
		s.probesStayedAlive = goconcurrentqueue.NewFIFO()
	}
	s.logger = GetLogger(ctx)
	if err := s.EStatusRun(); err != nil {
		NewChainLogger(s.logger, "script").Println(err.Error())
		return
	}
	// Initialize logging for this run: reset counters so previous results cannot leak
	// into progress, and start periodic reporting only in compact mode. Full mode
	// keeps individual probe logs; compact mode suppresses them at task launch below.
	s.Lock()
	s.counts = taskCounts{Total: len(s.Tasks)}
	s.Unlock()
	if s.LogMode == "compact" && s.LogProgressInterval > 0 {
		stop, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			ticker := time.NewTicker(s.LogProgressInterval)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-ticker.C:
					s.logger.Printf("progress: %s", s.TaskSummary())
				}
			}
		}()
		// Stop and join the reporter before returning, so progress cannot follow the job summary.
		defer func() { close(stop); <-done }()
	}
	if s.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.Timeout)
		defer cancel()
	}

	startedGroups := 0
	// Earliest allowed start time for the next task, shared across all groups.
	// The zero value allows the first task to start immediately.
	var nextStart time.Time
	// Each occupied slot represents a task admitted for execution, including interval waiting.
	// Capacity enforces MaxParallel; nil means no concurrency limit.
	var slots chan struct{}
	if s.MaxParallel > 0 {
		slots = make(chan struct{}, s.MaxParallel)
	}
	for _, cGroup := range s.CGroups {
		if ctx.Err() != nil {
			break
		}
		s.runCgroup(ctx, cGroup, slots, &nextStart)
		startedGroups++
	}
	if ctx.Err() == context.DeadlineExceeded {
		NewChainLogger(s.logger, "script").Printf("timeout exceeded (%v); skipped %d cgroups", s.Timeout, len(s.CGroups)-startedGroups)
	}

	// finished
	succ := ctx.Err() == nil
	for _, t := range s.Tasks {
		taskResult, _ := t.Worker.Result()
		succ = succ && taskResult.Success
	}

	_ = s.EStatusFinish(succ)

	// finishing background probes stayed alive
	for i, e := s.probesStayedAlive.Dequeue(); e == nil; i, e = s.probesStayedAlive.Dequeue() {
		probe, ok := i.(Prober)
		if !ok {
			continue
		}
		probe.Finish(ctx)
	}
}

func (s *Script) AddTask(t *Task) {
	if s.EStatus != EStatusNew {
		return
	}
	// task without concurrent group will be assigned to a new created default concurrent group
	if t.CGroup == "" {
		if s.anonymousCGroup == nil || (len(s.Tasks) > 0 && s.Tasks[len(s.Tasks)-1].CGroup != s.anonymousCGroup.Name) {
			s.anonymousCGroup = s.newCGroup("")
		}
		t.CGroup = s.anonymousCGroup.Name
		s.anonymousCGroup.addTask(t)
	} else {
		if len(s.CGroups) == 0 || s.CGroups[len(s.CGroups)-1].Name != t.CGroup {
			cgroup := s.newCGroup(t.CGroup)
			cgroup.addTask(t)
		} else {
			s.CGroups[len(s.CGroups)-1].addTask(t)
		}
	}
	s.Tasks = append(s.Tasks, t)
}

func (s *Script) Result() (r ScriptResult) {
	rr, rs := s.Worker.Result()
	r.Result = rr
	r.Status = string(rs)
	r.Tasks = make([]TaskResult, len(s.Tasks))
	for i, t := range s.Tasks {
		r.Tasks[i] = t.Result()
	}
	return
}

func (s *Script) ResultFinished() (r ScriptResult) {
	r.Result = s.Worker.ResultFinished()
	if r.Result.Completed() {
		r.Status = string(EStatusFinished)
	} else {
		r.Status = string(EStatusNew)
	}
	r.Tasks = make([]TaskResult, len(s.Tasks))
	for i, t := range s.Tasks {
		r.Tasks[i] = t.ResultFinished()
	}
	return
}

func (s *Script) newCGroup(name string) (c *CGroup) {
	c = &CGroup{
		Worker: Worker{
			EStatus: EStatusNew,
		},
	}
	if name != "" {
		c.Name = name
	} else {
		c.Name = uidGenerator.New()
	}

	s.CGroups = append(s.CGroups, c)
	return
}

// runCgroup launches the group's tasks in declaration order and waits for their Task.Start calls to return.
//
//	slots bounds the number of tasks executing Task.Start concurrently (nil means unlimited)
//	nextStart stores the earliest allowed start time for the next task and is shared across groups.
//
// Cancellation stops further launches and marks the group unsuccessful. Probes that stay in the background are queued for cleanup at the end of the script.
func (s *Script) runCgroup(ctx context.Context, cgroup *CGroup, slots chan struct{}, nextStart *time.Time) (succ bool) {
	if err := cgroup.EStatusRun(); err != nil {
		NewChainLogger(s.logger, "cgroup", cgroup.Name).Println(err.Error())
		return
	}

	var wg sync.WaitGroup
	for _, task := range cgroup.Tasks {
		if !s.waitForTaskStart(ctx, slots, *nextStart) {
			break
		}
		started := make(chan struct{})
		wg.Add(1)
		go func(task *Task) {
			defer func() {
				if slots != nil {
					<-slots
				}
				wg.Done()
			}()
			// Count actual launches, excluding tasks still waiting for a slot or interval.
			s.Lock()
			s.counts.Started++
			s.Unlock()
			close(started)

			// Silence this task's probe output without suppressing script-level timeout/progress logs.
			taskCtx := ctx
			if s.LogMode == "compact" {
				taskCtx = ContextWithLogger(ctx, silentLogger{})
			}
			success, err := task.Start(taskCtx)
			// Record this run's result for progress and final totals under the same mutex.
			s.Lock()
			if success && err == nil {
				s.counts.Succeeded++
			} else {
				s.counts.Failed++
			}
			s.Unlock()
			if err != nil {
				NewChainLogger(s.logger, "task", task.Name).Print(err.Error(), "\n")
			}

			if task.Probe.IsAlive() {
				_ = s.probesStayedAlive.Enqueue(task.Probe)
			}
		}(task)
		<-started
		// Base the next delay on this launch, so slow tasks never accumulate catch-up bursts.
		*nextStart = time.Now().Add(s.StartInterval)
	}
	wg.Wait()
	succ = ctx.Err() == nil
	for _, t := range cgroup.Tasks {
		taskResult, _ := t.Worker.Result()
		succ = succ && taskResult.Success
	}
	_ = cgroup.EStatusFinish(succ)
	return
}

// Wait in the dispatcher rather than creating a goroutine for every queued task.
func (s *Script) waitForTaskStart(ctx context.Context, slots chan struct{}, nextStart time.Time) bool {
	// Reserve a slot before launching the task. A full channel means MaxParallel tasks
	// already hold slots; nil disables the concurrency limit. Cancellation stops waiting.
	if slots != nil {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return false
		}
	}
	// Wait only for the remaining interval since the previous launch. The reserved slot
	// is held during this wait; cancellation can interrupt it before the timer expires.
	if delay := time.Until(nextStart); s.StartInterval > 0 && delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
	}
	// Recheck cancellation even if a slot or the timer became ready at the same time.
	// No task will be launched on failure, so return its reserved slot here.
	if ctx.Err() != nil {
		if slots != nil {
			<-slots
		}
		return false
	}
	// The caller may launch the task and must release its slot when Task.Start returns.
	return true
}
