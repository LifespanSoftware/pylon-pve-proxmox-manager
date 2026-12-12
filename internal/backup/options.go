package backup

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/pylon-ve/pylon/internal/config"
)

// OptionSpec describes a vzdump option a job may set. Only these are allowed:
// options that change where or how the archive is written (--storage,
// --dumpdir, --stdout, --compress, --mode, --remove, --script …) would break
// streaming to S3 or are set by Pylon itself.
type OptionSpec struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Kind        string `json:"kind"` // int | string | path
	Min         int    `json:"min,omitempty"`
	Max         int    `json:"max,omitempty"`
	Repeatable  bool   `json:"repeatable,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
	Help        string `json:"help"`
}

var OptionSpecs = []OptionSpec{
	{Key: "ionice", Label: "I/O priority", Kind: "int", Min: 0, Max: 8, Placeholder: "7",
		Help: "Disk I/O priority for the backup, 0 (highest) to 8 (idle). Lower the impact on running guests with 7 or 8."},
	{Key: "bwlimit", Label: "Read limit (KiB/s)", Kind: "int", Min: 0, Max: 1 << 30, Placeholder: "102400",
		Help: "Limits how fast vzdump reads the guest's disks. The job's upload limit is separate."},
	{Key: "lockwait", Label: "Lock wait (minutes)", Kind: "int", Min: 0, Max: 1440, Placeholder: "180",
		Help: "How long to wait for the guest's lock (e.g. another backup or a migration) before giving up."},
	{Key: "stopwait", Label: "Stop wait (minutes)", Kind: "int", Min: 0, Max: 1440, Placeholder: "10",
		Help: "Stop mode only: how long to wait for the guest to shut down cleanly."},
	{Key: "zstd", Label: "zstd threads", Kind: "int", Min: 0, Max: 256, Placeholder: "0",
		Help: "Compression threads when using zstd. 0 uses half the CPU cores (Pylon's default)."},
	{Key: "pigz", Label: "pigz threads", Kind: "int", Min: 0, Max: 256, Placeholder: "4",
		Help: "Use pigz with this many threads when compression is gzip. 0 = plain gzip."},
	{Key: "exclude-path", Label: "Exclude path (containers)", Kind: "path", Repeatable: true, Placeholder: "/var/cache/**",
		Help: "Containers only. Leaves files matching this path or glob out of the backup. Add one row per path."},
	{Key: "notes-template", Label: "Notes template", Kind: "string", Placeholder: "{{guestname}} on {{node}}",
		Help: "Notes vzdump attaches to the backup. Supports {{cluster}}, {{guestname}}, {{node}}, {{vmid}}."},
	{Key: "tmpdir", Label: "Temp directory", Kind: "path", Placeholder: "/var/tmp",
		Help: "Containers in suspend mode copy data here first. Needs space for the container."},
	{Key: "fleecing", Label: "Fleecing (VMs)", Kind: "string", Placeholder: "enabled=1,storage=local-lvm",
		Help: "VMs only. Buffers writes made during the backup on fast local storage so slow uploads don't slow the guest."},
	{Key: "performance", Label: "Performance", Kind: "string", Placeholder: "max-workers=16",
		Help: "Advanced vzdump performance settings, e.g. max-workers=16 for VMs."},
}

var specByKey = func() map[string]OptionSpec {
	m := map[string]OptionSpec{}
	for _, s := range OptionSpecs {
		m[s.Key] = s
	}
	return m
}()

var safeValue = regexp.MustCompile(`^[^\x00-\x1f\x7f]+$`)

// ValidateOptions checks a job's extra vzdump options and returns them cleaned
// (trimmed, empty rows dropped).
func ValidateOptions(opts []config.VzdumpOption) ([]config.VzdumpOption, error) {
	var out []config.VzdumpOption
	seen := map[string]bool{}
	for _, o := range opts {
		key := strings.TrimPrefix(strings.TrimSpace(o.Key), "--")
		val := strings.TrimSpace(o.Value)
		if key == "" && val == "" {
			continue
		}
		spec, ok := specByKey[key]
		if !ok {
			return nil, fmt.Errorf("vzdump option %q isn't allowed", key)
		}
		if val == "" {
			return nil, fmt.Errorf("%s: value is empty", spec.Label)
		}
		if seen[key] && !spec.Repeatable {
			return nil, fmt.Errorf("%s is set more than once", spec.Label)
		}
		seen[key] = true
		if len(val) > 512 || !safeValue.MatchString(val) || strings.HasPrefix(val, "-") {
			return nil, fmt.Errorf("%s: invalid value", spec.Label)
		}
		switch spec.Kind {
		case "int":
			n, err := strconv.Atoi(val)
			if err != nil || n < spec.Min || n > spec.Max {
				return nil, fmt.Errorf("%s must be a whole number from %d to %d", spec.Label, spec.Min, spec.Max)
			}
		case "path":
			if !strings.HasPrefix(val, "/") && spec.Key == "tmpdir" {
				return nil, fmt.Errorf("%s must be an absolute path", spec.Label)
			}
		}
		out = append(out, config.VzdumpOption{Key: key, Value: val})
	}
	return out, nil
}

// optionArgs turns validated options into vzdump arguments.
func optionArgs(opts []config.VzdumpOption) []string {
	var args []string
	for _, o := range opts {
		args = append(args, "--"+o.Key, o.Value)
	}
	return args
}

func hasOption(opts []config.VzdumpOption, key string) bool {
	for _, o := range opts {
		if o.Key == key {
			return true
		}
	}
	return false
}

// mailArgs keeps Proxmox from emailing when a backup succeeds. In
// legacy-sendmail mode vzdump mails only the mailto in /etc/vzdump.conf (none
// by default) and, with --mailnotification failure, only when a backup
// fails; the default "auto" mode would otherwise send every result through
// Proxmox's notification system to root's address.
func mailArgs(job config.Job) []string {
	if !job.NoSuccessEmail {
		return nil
	}
	return []string{"--notification-mode", "legacy-sendmail", "--mailnotification", "failure"}
}
