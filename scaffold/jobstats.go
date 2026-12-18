package main

import (
	"fmt"
	"path/filepath"
)

// watchJobs lets module m read what every module's job queue holds (scaffold
// job-stats): its app gets jobstats.go, which says so, and a JobStats port,
// which the root gives every module's queue.
func (p *project) watchJobs(m string) error {
	if !p.isModule(m) {
		return fmt.Errorf("no module %s", m)
	}
	if !p.postgres() {
		return fmt.Errorf("the job queues are PostgreSQL's: scaffold enable postgres first")
	}
	file := p.moduleFile(m, "internal", "app", "jobstats.go")
	if exists(file) {
		return fmt.Errorf("module %s reads the job queues already (internal/app/jobstats.go)", m)
	}
	if err := p.create(filepath.Clean(file), "jobstats", tmplJobStats, data{M: m}); err != nil {
		return err
	}
	return p.sync()
}

const tmplJobStats = `package app

// The {{.M}} module reads what every module's job queue holds, for a page
// showing the service's health: s.ports.JobStats.Stats(ctx) returns, for
// each kind of job of each module, how many wait, are scheduled, run,
// will be retried or were discarded, and when the longest-waiting one
// could have started (scaffold job-stats). Each module counts its own
// queue. Delete this file to stop.
`
