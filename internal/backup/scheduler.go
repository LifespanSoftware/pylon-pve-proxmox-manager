package backup

import (
	"errors"
	"log"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/pylon-ve/pylon/internal/pve"
)

// Scheduler fires enabled jobs on their cron schedule using the configured
// API token (scheduled runs have no logged-in user).
type Scheduler struct {
	Runner *Runner
	// OnError is told when a scheduled job couldn't start (the error log
	// records it). May be nil.
	OnError func(where string, err error)
	mu      sync.Mutex
	c       *cron.Cron
	ids     map[string]cron.EntryID
}

var Parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

func NewScheduler(r *Runner) *Scheduler {
	s := &Scheduler{Runner: r, c: cron.New(cron.WithParser(Parser)), ids: map[string]cron.EntryID{}}
	s.c.Start()
	s.Reload()
	return s
}

// Reload re-reads jobs from the config. Call after any job change.
func (s *Scheduler) Reload() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.ids {
		s.c.Remove(id)
	}
	s.ids = map[string]cron.EntryID{}
	cfg := s.Runner.Cfg.Get()
	for _, j := range cfg.Jobs {
		if !j.Enabled || j.Schedule == "" {
			continue
		}
		jobID := j.ID
		id, err := s.c.AddFunc(j.Schedule, func() {
			c := s.Runner.Cfg.Get()
			job, ok := c.Job(jobID)
			if !ok || !job.Enabled {
				return
			}
			if c.PVE.APIToken == "" {
				log.Printf("job %q skipped: no API token configured for scheduled backups", job.Name)
				s.failed("backup: "+job.Name, errors.New("skipped: scheduled backups need an API token (Settings)"))
				return
			}
			if _, err := s.Runner.StartJob(job, pve.Auth{APIToken: c.PVE.APIToken}, "schedule", ""); err != nil {
				log.Printf("job %q: %v", job.Name, err)
				s.failed("backup: "+job.Name, err)
			}
		})
		if err != nil {
			log.Printf("job %q: bad schedule %q: %v", j.Name, j.Schedule, err)
			continue
		}
		s.ids[j.ID] = id
	}
	if hb := cfg.HostBackup; hb.Enabled && hb.Schedule != "" {
		id, err := s.c.AddFunc(hb.Schedule, func() {
			c := s.Runner.Cfg.Get()
			if !c.HostBackup.Enabled {
				return
			}
			if c.PVE.APIToken == "" {
				log.Printf("host config backup skipped: no API token configured for scheduled backups")
				s.failed("host: Host config backup", errors.New("skipped: scheduled copies need an API token (Settings)"))
				return
			}
			if _, err := s.Runner.StartHostBackup(nil, pve.Auth{APIToken: c.PVE.APIToken}, "schedule", ""); err != nil {
				log.Printf("host config backup: %v", err)
				s.failed("host: Host config backup", err)
			}
		})
		if err != nil {
			log.Printf("host config backup: bad schedule %q: %v", hb.Schedule, err)
		} else {
			s.ids[HostBackupID] = id
		}
	}
}

func (s *Scheduler) failed(where string, err error) {
	if s.OnError != nil {
		s.OnError(where, err)
	}
}

// HostBackupID is the scheduler entry of the host config backup (Next).
const HostBackupID = "__host-config"

// Next returns the next fire time of a job, if scheduled.
func (s *Scheduler) Next(jobID string) *time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.ids[jobID]
	if !ok {
		return nil
	}
	t := s.c.Entry(id).Next
	if t.IsZero() {
		return nil
	}
	return &t
}

func ValidateSchedule(spec string) error {
	_, err := Parser.Parse(spec)
	return err
}

// NextRuns returns the next n times a schedule fires, in the server's time zone.
func NextRuns(spec string, from time.Time, n int) ([]time.Time, error) {
	sched, err := Parser.Parse(spec)
	if err != nil {
		return nil, err
	}
	out := make([]time.Time, 0, n)
	t := from
	for i := 0; i < n; i++ {
		t = sched.Next(t)
		if t.IsZero() {
			break
		}
		out = append(out, t)
	}
	return out, nil
}
