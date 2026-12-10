package updates

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestUpdateTime(t *testing.T) {
	var calls []string
	s := &Systemd{UnitDir: t.TempDir(), Exec: func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if len(args) > 0 && args[0] == "is-enabled" {
			return "enabled", nil
		}
		return "", nil
	}}
	ctx := context.Background()
	if w := s.When(); w.Time != DefaultTime || w.Zone != "" {
		t.Fatalf("default: %+v", w)
	}
	for _, bad := range []When{{Time: "3:30"}, {Time: "24:00"}, {Time: "03:30", Zone: "Mars/Base"}, {Time: "03:30", Zone: "UTC\nOnCalendar=x"}} {
		if s.SetWhen(ctx, bad) == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if err := s.SetWhen(ctx, When{Time: "03:30", Zone: "Europe/London"}); err != nil {
		t.Fatal(err)
	}
	if w := s.When(); w.Time != "03:30" || w.Zone != "Europe/London" {
		t.Errorf("read back %+v", w)
	}
	b, _ := os.ReadFile(s.dropIn())
	if !strings.Contains(string(b), "OnCalendar=\nOnCalendar=*-*-* 03:30:00 Europe/London\n") {
		t.Errorf("drop-in:\n%s", b)
	}
	if got := strings.Join(calls, ";"); !strings.Contains(got, "systemctl daemon-reload") || !strings.Contains(got, "systemctl restart pylon-update.timer") {
		t.Errorf("calls: %s", got)
	}
	if d := (When{Time: "23:30"}).Describe(); d != "Daily between 23:30 and 00:15" {
		t.Errorf("describe: %s", d)
	}
	// Back to the default removes the drop-in.
	if err := s.SetWhen(ctx, When{Time: DefaultTime}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.dropIn()); !os.IsNotExist(err) {
		t.Errorf("drop-in left: %v", err)
	}
}
