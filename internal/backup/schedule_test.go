package backup

import (
	"testing"
	"time"
)

// Every cron form the UI's schedule builder produces must be accepted by the
// scheduler and fire when the builder says it will.
func TestBuilderSchedules(t *testing.T) {
	from := time.Date(2026, 11, 27, 22, 40, 0, 0, time.UTC) // a Friday
	cases := []struct {
		spec string
		want []string
	}{
		{"5 23 * * *", []string{"Fri 27 23:05", "Sat 28 23:05", "Sun 29 23:05"}},        // daily, edited time
		{"30 2/6 * * *", []string{"Sat 28 02:30", "Sat 28 08:30", "Sat 28 14:30"}},      // every 6h from 02:30
		{"0 0/8 * * *", []string{"Sat 28 00:00", "Sat 28 08:00", "Sat 28 16:00"}},       // every 8h from 00:00
		{"15 * * * *", []string{"Fri 27 23:15", "Sat 28 00:15", "Sat 28 01:15"}},        // hourly at :15
		{"45 1 * * 1,3,5", []string{"Mon 30 01:45", "Wed 02 01:45", "Fri 04 01:45"}},    // Mon, Wed, Fri
		{"0 3 * * 1,2,3,4,5", []string{"Mon 30 03:00", "Tue 01 03:00", "Wed 02 03:00"}}, // weekdays
		{"0 4 1 * *", []string{"Tue 01 04:00", "Fri 01 04:00", "Mon 01 04:00"}},         // monthly on the 1st
		{"0 */6 * * *", []string{"Sat 28 00:00", "Sat 28 06:00", "Sat 28 12:00"}},       // old preset still works
	}
	for _, c := range cases {
		got, err := NextRuns(c.spec, from.In(time.UTC), 3)
		if err != nil {
			t.Errorf("%q rejected: %v", c.spec, err)
			continue
		}
		for i, g := range got {
			if s := g.Format("Mon 02 15:04"); s != c.want[i] {
				t.Errorf("%q run %d = %s, want %s", c.spec, i+1, s, c.want[i])
			}
		}
	}
	if _, err := NextRuns("61 * * * *", from, 1); err == nil {
		t.Error("invalid minute accepted")
	}
}
