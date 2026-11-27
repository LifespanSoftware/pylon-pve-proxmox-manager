package backup

import (
	"context"
	"strings"
	"testing"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/demo"
	"github.com/pylon-ve/pylon/internal/pve"
)

// The demo cluster has 100-106 on pve1, 200-203 on pve2 and template 900 on pve2.
func TestNoGuestsExplained(t *testing.T) {
	r := &Runner{PVE: pve.New(demo.NewPVE().Start(), false)}
	ctx := context.Background()
	token := pve.Auth{APIToken: "root@pam!pylon=good"}
	cases := []struct {
		name string
		job  config.Job
		auth pve.Auth
		want string
	}{
		{"token without permissions (the reported case)", config.Job{VMIDs: []int{100}}, pve.Auth{APIToken: "root@pam!privsep=x"}, "Privilege Separation"},
		{"guest on another node", config.Job{VMIDs: []int{200}}, token, "is on node pve2"},
		{"template", config.Job{VMIDs: []int{900}}, token, "is on node pve2"},
		{"missing guest", config.Job{VMIDs: []int{999}}, token, "guest 999 doesn't exist, or the API token root@pam!pylon can't see it"},
		{"excluded", config.Job{All: false, VMIDs: []int{101}, Exclude: []int{101}}, token, "excluded"},
	}
	for _, c := range cases {
		_, err := r.guests(ctx, c.job, c.auth, "pve1")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want it to mention %q", c.name, err, c.want)
		}
	}
	// And the happy path still works with a logged-in user's ticket.
	g, err := r.guests(ctx, config.Job{VMIDs: []int{100, 103}}, pve.Auth{Ticket: "PVE:root@pam:DEMO"}, "pve1")
	if err != nil || len(g) != 2 {
		t.Fatalf("happy path: %v %v", g, err)
	}
}
