package updates

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The time automatic updates run. pylon-update.timer ships with 05:15 and a
// random delay of up to 45 minutes; an admin's own time goes in a drop-in,
// which updates leave alone.

// DefaultTime is the shipped timer's time.
const DefaultTime = "05:15"

// Window is how long after the time an update may start (the timer's
// RandomizedDelaySec), so a cluster's nodes don't all restart at once.
const Window = 45 * time.Minute

// When automatic updates run: a time of day and an IANA time zone ("" for
// the node's own).
type When struct {
	Time string `json:"time"`
	Zone string `json:"zone,omitempty"`
}

var hhmm = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)$`)

func (w When) Validate() error {
	if !hhmm.MatchString(w.Time) {
		return errors.New("the time is HH:MM, e.g. 03:30")
	}
	if w.Zone != "" {
		if strings.ContainsAny(w.Zone, " \n\"'") {
			return errors.New("that isn't a time zone")
		}
		if _, err := time.LoadLocation(w.Zone); err != nil {
			return fmt.Errorf("unknown time zone %q", w.Zone)
		}
	}
	return nil
}

func (s *Systemd) dropIn() string {
	dir := s.UnitDir
	if dir == "" {
		dir = "/etc/systemd/system"
	}
	return filepath.Join(dir, timerUnit+".d", "pylon-time.conf")
}

var onCalendar = regexp.MustCompile(`(?m)^OnCalendar=\*-\*-\* (\d\d:\d\d)(?::00)?(?: (\S+))?\s*$`)

// When reads the time set in Pylon, or the default.
func (s *Systemd) When() When {
	b, err := os.ReadFile(s.dropIn())
	if err == nil {
		if m := onCalendar.FindStringSubmatch(string(b)); m != nil {
			return When{Time: m[1], Zone: m[2]}
		}
	}
	return When{Time: DefaultTime}
}

// SetWhen writes the time into the timer's drop-in and reloads systemd. The
// default time removes the drop-in.
func (s *Systemd) SetWhen(ctx context.Context, w When) error {
	if err := w.Validate(); err != nil {
		return err
	}
	p := s.dropIn()
	if w.Time == DefaultTime && w.Zone == "" {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else {
		cal := "*-*-* " + w.Time + ":00"
		if w.Zone != "" {
			cal += " " + w.Zone
		}
		body := "# Set on Pylon's Updates page. Remove this file for the default time.\n[Timer]\nOnCalendar=\nOnCalendar=" + cal + "\n"
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p+".tmp", []byte(body), 0o644); err != nil {
			return err
		}
		if err := os.Rename(p+".tmp", p); err != nil {
			return err
		}
	}
	if out, err := s.Exec(ctx, "systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %s", strings.TrimSpace(out+" "+err.Error()))
	}
	if s.TimerEnabled(ctx) {
		if out, err := s.Exec(ctx, "systemctl", "restart", timerUnit); err != nil {
			return fmt.Errorf("systemctl restart %s: %s", timerUnit, strings.TrimSpace(out+" "+err.Error()))
		}
	}
	return nil
}

// Describe says when updates run, in words: "Daily between 03:30 and 04:15 (Europe/London)".
func (w When) Describe() string {
	t, err := time.Parse("15:04", w.Time)
	if err != nil {
		return "Daily"
	}
	out := "Daily between " + w.Time + " and " + t.Add(Window).Format("15:04")
	if w.Zone != "" {
		out += " (" + w.Zone + ")"
	}
	return out
}
