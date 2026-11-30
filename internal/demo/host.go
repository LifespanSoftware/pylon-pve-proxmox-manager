package demo

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/pylon-ve/pylon/internal/cleanup"
)

// SeedHost fills dir with a pretend node's /var/log (rotated logs, archived
// journal files, Proxmox task logs, some old and some new) so the demo's
// cleanup has something to find. Files already there are kept, so a
// cleanup's effect lasts until the demo's data dir is removed.
func SeedHost(dir string) cleanup.Paths {
	p := cleanup.Paths{
		LogDir:     filepath.Join(dir, "var/log"),
		JournalDir: filepath.Join(dir, "var/log/journal"),
		TaskDir:    filepath.Join(dir, "var/log/pve/tasks"),
	}
	if _, err := os.Stat(p.LogDir); err == nil {
		return p
	}
	now := time.Now()
	file := func(rel string, size int, age time.Duration) {
		path := filepath.Join(p.LogDir, rel)
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if os.WriteFile(path, make([]byte, size), 0o640) == nil {
			_ = os.Chtimes(path, now.Add(-age), now.Add(-age))
		}
	}
	day := 24 * time.Hour
	for _, n := range []string{"syslog", "daemon.log", "kern.log", "messages"} {
		file(n, 40<<10, 0)
		file(n+".1", 900<<10, day)
		for i := 2; i <= 8; i++ {
			file(fmt.Sprintf("%s.%d.gz", n, i), (i*130)<<10, time.Duration(i*7)*day)
		}
	}
	file("pveproxy/access.log", 80<<10, 0)
	for i := 1; i <= 12; i++ {
		file(fmt.Sprintf("pveproxy/access.log.%d.gz", i), 2<<20, time.Duration(i*5)*day)
	}
	file("apt/history.log", 4<<10, 0)
	file("apt/history.log.1.gz", 30<<10, 45*day)
	file("journal/4f2c9a/system.journal", 8<<20, 0)
	for i := 1; i <= 10; i++ {
		file(fmt.Sprintf("journal/4f2c9a/system@00062a%02x-%016x.journal", i, i), 16<<20, time.Duration(i*9)*day)
	}
	file("pve/tasks/index", 64<<10, 0)
	file("pve/tasks/active", 1<<10, 0)
	for i := 0; i < 60; i++ {
		age := time.Duration(i*6) * day
		start := now.Add(-age).Unix()
		file(fmt.Sprintf("pve/tasks/%X/UPID:pve1:%08X:%08X:%08X:vzdump:%d:root@pam:", i%16, 1000+i, 5000+i, start, 100+i%7), 6<<10, age)
	}
	return p
}
