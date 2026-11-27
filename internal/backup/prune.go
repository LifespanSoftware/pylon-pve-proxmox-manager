package backup

import (
	"fmt"
	"sort"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/s3store"
)

// Prune decides which backups of ONE guest to keep, using the same rules as
// Proxmox Backup Server: keep-last first, then one backup per hour/day/week/
// month/year period, newest first. Anything not selected is removed.
// The input may be in any order. If r is empty everything is kept.
func Prune(list []s3store.Backup, r config.Retention, loc *time.Location) (keep, remove []s3store.Backup) {
	if r.Empty() {
		return list, nil
	}
	if loc == nil {
		loc = time.Local
	}
	sorted := append([]s3store.Backup(nil), list...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Time.After(sorted[j].Time) })

	mark := map[string]bool{} // key -> keep(true)/remove(false)
	sel := func(n int, id func(t time.Time) string) {
		if n <= 0 {
			return
		}
		// Periods already covered by an earlier rule don't count toward n.
		already := map[string]bool{}
		for _, b := range sorted {
			if k, ok := mark[b.Key]; ok && k {
				already[id(b.Time.In(loc))] = true
			}
		}
		included := map[string]bool{}
		for _, b := range sorted {
			if _, done := mark[b.Key]; done {
				continue
			}
			p := id(b.Time.In(loc))
			if already[p] {
				continue
			}
			if !included[p] {
				if len(included) >= n {
					break
				}
				included[p] = true
				mark[b.Key] = true
			} else {
				// Older backup in a period that already has one: drop it.
				mark[b.Key] = false
			}
		}
	}
	sel(r.KeepLast, func(t time.Time) string { return t.Format(time.RFC3339Nano) })
	sel(r.KeepDaily, func(t time.Time) string { return t.Format("2006-01-02") })
	sel(r.KeepWeekly, func(t time.Time) string { y, w := t.ISOWeek(); return fmt.Sprintf("%d-%02d", y, w) })
	sel(r.KeepMonthly, func(t time.Time) string { return t.Format("2006-01") })
	sel(r.KeepYearly, func(t time.Time) string { return t.Format("2006") })

	for _, b := range sorted {
		if mark[b.Key] {
			keep = append(keep, b)
		} else {
			remove = append(remove, b)
		}
	}
	return keep, remove
}
