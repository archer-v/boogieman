package model

import "fmt"

// taskCounts tracks only the current run, independently of retained task results.
// Script's mutex protects all reads and updates.
type taskCounts struct {
	Total, Started, Succeeded, Failed int
}

// TaskSummary returns a consistent snapshot, including tasks not launched in this run.
func (s *Script) TaskSummary() string {
	s.Lock()
	c := s.counts
	s.Unlock()
	completed := c.Succeeded + c.Failed
	return fmt.Sprintf("completed %d/%d; succeeded: %d; failed: %d; running: %d; not started: %d", completed, c.Total, c.Succeeded, c.Failed, c.Started-completed, c.Total-c.Started)
}

// silentLogger suppresses task output without changing process-wide logging.
type silentLogger struct{}

func (silentLogger) Print(...any)          {}
func (silentLogger) Println(...any)        {}
func (silentLogger) Printf(string, ...any) {}
