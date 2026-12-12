package server

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/config"
)

// Helpers that describe changes for the audit log. They never include
// secrets: S3 secret keys, token secrets and passphrases are reported only as
// "changed".

// tokenName is the Token ID part of "user@realm!name=secret".
func tokenName(token string) string {
	if i := strings.Index(token, "="); i > 0 {
		return token[:i]
	}
	return ""
}

func quoted(kind, name string) string { return fmt.Sprintf("%s %q", kind, name) }

func runRef(id string) string {
	if id == "" {
		return ""
	}
	return "run " + id
}

func joinNonEmpty(parts ...string) string {
	out := parts[:0:0]
	for _, p := range parts {
		if p != "" && p != "to target " && p != "from target " {
			out = append(out, p)
		}
	}
	return strings.Join(out, ", ")
}

func (s *Server) targetName(id string) string {
	if t, ok := s.Cfg.Get().Target(id); ok {
		return strconv.Quote(t.Name)
	}
	return id
}

// changes takes (label, old, new) triples and describes the ones that differ.
func changes(triples ...any) string {
	var out []string
	for i := 0; i+2 < len(triples); i += 3 {
		label := fmt.Sprint(triples[i])
		a, b := fmt.Sprint(triples[i+1]), fmt.Sprint(triples[i+2])
		if a == b {
			continue
		}
		if a == "" {
			a = "none"
		}
		if b == "" {
			b = "none"
		}
		out = append(out, fmt.Sprintf("%s %s → %s", label, a, b))
	}
	return strings.Join(out, "; ")
}

func targetChanges(old, new config.Target) string {
	c := changes(
		"name", old.Name, new.Name,
		"kind", old.KindOf(), new.KindOf(),
		"folder", old.Path, new.Path,
		"share", old.Share, new.Share,
		"domain", old.Domain, new.Domain,
		"SMB version", old.SMBVersion, new.SMBVersion,
		"endpoint", old.Endpoint, new.Endpoint,
		"region", old.Region, new.Region,
		"bucket", old.Bucket, new.Bucket,
		"prefix", old.Prefix, new.Prefix,
		"access key or user name", old.AccessKey, new.AccessKey,
		"TLS", old.UseSSL, new.UseSSL,
		"path-style", old.PathStyle, new.PathStyle,
		"storage class", old.StorageClass, new.StorageClass,
		"part size MB", old.PartSizeMB, new.PartSizeMB)
	if old.SecretKey != new.SecretKey {
		what := "secret key"
		if new.KindOf() == config.TargetSMB {
			what = "password"
		}
		c = joinChanges(c, what+" changed")
	}
	if c == "" {
		return "no changes"
	}
	return c
}

func joinChanges(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

func guestList(all bool, ids []int) string {
	if all {
		return "all"
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = strconv.Itoa(id)
	}
	return strings.Join(s, ",")
}

func intList(ids []int) string { return guestList(false, ids) }

func optionList(o []config.VzdumpOption) string {
	s := make([]string, len(o))
	for i, x := range o {
		s[i] = x.Key + "=" + x.Value
	}
	return strings.Join(s, " ")
}

func retentionText(r config.Retention) string {
	return fmt.Sprintf("last %d, daily %d, weekly %d, monthly %d, yearly %d", r.KeepLast, r.KeepDaily, r.KeepWeekly, r.KeepMonthly, r.KeepYearly)
}

func (s *Server) jobChanges(old, new config.Job, clearedEncryption bool) string {
	c := changes(
		"name", old.Name, new.Name,
		"enabled", old.Enabled, new.Enabled,
		"schedule", old.Schedule, new.Schedule,
		"target", s.targetName(old.TargetID), s.targetName(new.TargetID),
		"guests", guestList(old.All, old.VMIDs), guestList(new.All, new.VMIDs),
		"excluded", intList(old.Exclude), intList(new.Exclude),
		"mode", old.Mode, new.Mode,
		"compression", old.Compress, new.Compress,
		"retention", retentionText(old.Retention), retentionText(new.Retention),
		"bandwidth MB/s", old.BandwidthMBps, new.BandwidthMBps,
		"options", optionList(old.Options), optionList(new.Options),
		"check after upload", old.VerifyAfter, new.VerifyAfter,
		"email when a backup succeeds", !old.NoSuccessEmail, !new.NoSuccessEmail,
		"encryption key", old.EncryptRecipient, new.EncryptRecipient)
	switch {
	case clearedEncryption:
		c = joinChanges(c, "encryption removed")
	case old.EncryptPassphrase != new.EncryptPassphrase:
		c = joinChanges(c, "passphrase changed")
	}
	if old.Notes != new.Notes {
		c = joinChanges(c, "notes changed")
	}
	if c == "" {
		return "no changes"
	}
	return c
}

func restoreDetail(o backup.RestoreOptions) string {
	var p []string
	if o.VMID != 0 {
		p = append(p, fmt.Sprintf("as guest %d", o.VMID))
	} else {
		p = append(p, "to the original guest ID")
	}
	if o.Storage != "" {
		p = append(p, "storage "+o.Storage)
	}
	if o.Force {
		p = append(p, "overwrite")
	}
	if o.Start {
		p = append(p, "start after")
	}
	return strings.Join(p, ", ")
}
