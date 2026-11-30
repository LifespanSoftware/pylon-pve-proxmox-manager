package backup

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/demo"
	"github.com/pylon-ve/pylon/internal/pve"
)

// The demo cluster has 100-106 on pve1, 200-203 on pve2 and template 900 on pve2.
func TestNoGuestsExplained(t *testing.T) {
	cs, err := config.Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	_ = cs.Update(func(c *config.Config) error { c.PVE.Node = "pve1"; return nil })
	r := &Runner{Cfg: cs, PVE: pve.New(demo.NewPVE().Start(), false)}
	ctx := context.Background()
	token := pve.Auth{APIToken: "root@pam!pylon=good"}
	cases := []struct {
		name string
		job  config.Job
		auth pve.Auth
		want string
	}{
		{"token without permissions (the reported case)", config.Job{VMIDs: []int{100}}, pve.Auth{APIToken: "root@pam!privsep=x"}, "Privilege Separation"},
		{"template", config.Job{VMIDs: []int{900}}, token, "template"},
		{"missing guest", config.Job{VMIDs: []int{999}}, token, "guest 999 doesn't exist, or the API token root@pam!pylon can't see it"},
		{"excluded", config.Job{All: false, VMIDs: []int{101}, Exclude: []int{101}}, token, "excluded"},
	}
	for _, c := range cases {
		_, _, err := r.guests(ctx, c.job, c.auth, "pve1")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want it to mention %q", c.name, err, c.want)
		}
	}
	// And the happy path still works with a logged-in user's ticket.
	g, _, err := r.guests(ctx, config.Job{VMIDs: []int{100, 103}}, pve.Auth{Ticket: "PVE:root@pam:DEMO"}, "pve1")
	if err != nil || len(g) != 2 {
		t.Fatalf("happy path: %v %v", g, err)
	}
	// A chosen guest on another node is found where it is now (it runs there
	// if that node has an agent, and fails clearly if not).
	g, _, err = r.guests(ctx, config.Job{VMIDs: []int{200}}, token, "pve1")
	if err != nil || len(g) != 1 || g[0].Node != "pve2" {
		t.Fatalf("guest on pve2: %v %v", g, err)
	}
	// "All guests" leaves out nodes without Pylon and says how many.
	g, skipped, err := r.guests(ctx, config.Job{All: true}, token, "pve1")
	if err != nil || skipped["pve2"] == 0 {
		t.Fatalf("all, single node: %d guests, skipped %v, %v", len(g), skipped, err)
	}
	for _, x := range g {
		if x.Node != "pve1" {
			t.Errorf("guest %d on %s included without an agent there", x.VMID, x.Node)
		}
	}
	r.Remote = func(node string) Executor {
		if node == "pve2" {
			return r.Local // stands in for an agent
		}
		return nil
	}
	g, skipped, _ = r.guests(ctx, config.Job{All: true}, token, "pve1")
	if len(skipped) != 0 || !slices.ContainsFunc(g, func(x pve.Resource) bool { return x.Node == "pve2" }) {
		t.Errorf("all, with an agent on pve2: skipped %v", skipped)
	}
}
