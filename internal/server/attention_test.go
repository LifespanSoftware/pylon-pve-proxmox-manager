package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
)

func TestAttention(t *testing.T) {
	e := newEnv(t)
	c := e.login("root@pam")
	get := func() map[string]attentionItem {
		w := e.do("GET", "/api/attention", c, nil)
		var list []attentionItem
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		m := map[string]attentionItem{}
		for _, it := range list {
			m[it.ID] = it
		}
		return m
	}
	if got := get(); len(got) != 0 {
		t.Fatalf("a fresh Pylon needs nothing: %+v", got)
	}

	// A scheduled job with no API token, whose last run failed, on a
	// target nobody can reach.
	_ = e.cfg.Update(func(c *config.Config) error {
		c.PVE.APIToken = ""
		c.Targets = []config.Target{{ID: "t", Name: "Gone", Endpoint: "127.0.0.1:1", Bucket: "b", AccessKey: "a", SecretKey: "s", PathStyle: true}}
		c.Jobs = []config.Job{{ID: "j", Name: "Nightly", Enabled: true, Schedule: "30 2 * * *", TargetID: "t", VMIDs: []int{100}}}
		return nil
	})
	started := time.Now().Add(-3 * time.Hour)
	runs := `[{"id":"r1","kind":"backup","jobId":"j","jobName":"Nightly","targetId":"t","trigger":"schedule","started":"` + started.Format(time.RFC3339) +
		`","finished":"` + started.Add(time.Minute).Format(time.RFC3339) + `","status":"error","guests":[{"vmid":100,"type":"qemu","name":"gateway","status":"error","error":"vzdump failed: disk full","bytes":0,"durationSeconds":1,"pruned":0}]}]`
	_ = os.WriteFile(filepath.Join(e.dir, "runs.json"), []byte(runs), 0o600)
	e.restart()
	c = e.login("root@pam")
	got := get()
	if it := got["job-failed-j"]; it.Level != "err" || !strings.Contains(it.Detail, "disk full") || it.Link == "" {
		t.Errorf("failed job: %+v", it)
	}
	if it := got["no-token"]; it.Level != "err" {
		t.Errorf("missing token: %+v", got)
	}
	if it := got["target-t"]; it.Level != "err" {
		t.Errorf("unreachable target: %+v", got)
	}
}
