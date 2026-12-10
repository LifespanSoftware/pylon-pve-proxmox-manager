package demo

import (
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// Simulated Proxmox users, roles and permissions (/access/...), enough for
// Pylon's sign-in, rights and Users page. root@pam can do everything; other
// users get the privileges of the roles they hold on "/".

type demoUser struct {
	UserID    string `json:"userid"`
	Enable    int    `json:"enable"`
	Expire    int64  `json:"expire"`
	Email     string `json:"email,omitempty"`
	FirstName string `json:"firstname,omitempty"`
	LastName  string `json:"lastname,omitempty"`
	Comment   string `json:"comment,omitempty"`
	password  string
}

type demoACL struct {
	Path      string `json:"path"`
	Type      string `json:"type"`
	UGID      string `json:"ugid"`
	RoleID    string `json:"roleid"`
	Propagate int    `json:"propagate"`
}

var allPrivs = []string{"Sys.Audit", "Sys.Modify", "VM.Audit", "VM.Backup", "VM.Allocate", "VM.PowerMgmt", "VM.Console",
	"Datastore.Audit", "Datastore.AllocateSpace", "SDN.Use", "User.Modify", "Permissions.Modify"}

type access struct {
	tfa   map[string][]*demoTFA
	users map[string]*demoUser
	roles map[string][]string
	acl   []demoACL
}

// newAccess seeds root plus two users to try Pylon's rights with (password
// "demo"): operator@pve can back up and restore, viewer@pve can only look.
func newAccess() *access {
	a := &access{
		users: map[string]*demoUser{},
		roles: map[string][]string{
			"Administrator": allPrivs,
			"PVEAuditor":    {"Sys.Audit", "VM.Audit", "Datastore.Audit"},
			"PylonOperator": {"VM.Audit", "VM.Backup", "VM.Allocate", "VM.PowerMgmt", "VM.Console", "Datastore.Audit", "Datastore.AllocateSpace", "Sys.Audit", "SDN.Use"},
		},
	}
	for _, u := range []*demoUser{
		{UserID: "root@pam", Enable: 1, Email: "root@example.com", Comment: "Built-in superuser", password: "demo"},
		{UserID: "operator@pve", Enable: 1, FirstName: "Olive", LastName: "Operator", password: "demo"},
		{UserID: "viewer@pve", Enable: 1, FirstName: "Victor", LastName: "Viewer", password: "demo"},
	} {
		a.users[u.UserID] = u
	}
	a.acl = []demoACL{
		{Path: "/", Type: "user", UGID: "operator@pve", RoleID: "PylonOperator", Propagate: 1},
		{Path: "/", Type: "user", UGID: "viewer@pve", RoleID: "PVEAuditor", Propagate: 1},
	}
	return a
}

func (a *access) privs(user string) []string {
	if user == "root@pam" {
		return allPrivs
	}
	if u := a.users[user]; u == nil || u.Enable == 0 {
		return nil
	}
	set := map[string]bool{}
	for _, e := range a.acl {
		if e.Path == "/" && e.Type == "user" && e.UGID == user {
			for _, p := range a.roles[e.RoleID] {
				set[p] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (a *access) can(user, priv string) bool {
	for _, p := range a.privs(user) {
		if p == priv {
			return true
		}
	}
	return false
}

func (a *access) login(user, pw string) bool {
	u := a.users[user]
	if u == nil || u.Enable == 0 {
		return false
	}
	return pw == u.password || pw == "PVE:"+user+":DEMO"
}

func failMsg(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(`{"data":null,"message":` + quoteJSON(msg) + `}`))
}

func quoteJSON(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}

// route serves /access/* except /access/ticket. caller is the signed-in user
// ("" for an API token, which acts as root in the demo).
func (a *access) route(w http.ResponseWriter, r *http.Request, path string, caller string) bool {
	if caller == "" {
		caller = "root@pam"
	}
	f := r.Form
	needAdmin := func() bool {
		if !a.can(caller, "User.Modify") || !a.can(caller, "Permissions.Modify") {
			failMsg(w, 403, "Permission check failed")
			return false
		}
		return true
	}
	switch {
	case path == "/access/tfa" || strings.HasPrefix(path, "/access/tfa/"):
		a.routeTFA(w, r, path, caller)
	case path == "/access/permissions":
		perms := map[string]int{}
		for _, p := range a.privs(caller) {
			perms[p] = 1
		}
		data(w, map[string]any{"/": perms})
	case path == "/access/users" && r.Method == http.MethodGet:
		out := []*demoUser{}
		for _, u := range a.users {
			out = append(out, u)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].UserID < out[j].UserID })
		data(w, out)
	case path == "/access/users" && r.Method == http.MethodPost:
		if !needAdmin() {
			return true
		}
		id := f.Get("userid")
		if a.users[id] != nil {
			failMsg(w, 500, "create user failed: user '"+id+"' already exists")
			return true
		}
		a.users[id] = &demoUser{UserID: id, Enable: 1, Email: f.Get("email"), FirstName: f.Get("firstname"),
			LastName: f.Get("lastname"), Comment: f.Get("comment"), password: f.Get("password")}
		data(w, nil)
	case strings.HasPrefix(path, "/access/users/"):
		id, _ := url.PathUnescape(strings.TrimPrefix(path, "/access/users/"))
		u := a.users[id]
		if u == nil {
			failMsg(w, 500, "no such user ('"+id+"')")
			return true
		}
		switch r.Method {
		case http.MethodGet:
			data(w, u)
		case http.MethodPut:
			if !needAdmin() {
				return true
			}
			for _, k := range []string{"email", "firstname", "lastname", "comment"} {
				if v := f.Get(k); v != "" {
					*userField(u, k) = v
				}
			}
			for _, k := range strings.Split(f.Get("delete"), ",") {
				if fld := userField(u, k); fld != nil {
					*fld = ""
				}
			}
			if v := f.Get("enable"); v != "" {
				u.Enable = map[bool]int{true: 1, false: 0}[v == "1"]
			}
			data(w, nil)
		case http.MethodDelete:
			if !needAdmin() {
				return true
			}
			delete(a.users, id)
			kept := a.acl[:0]
			for _, e := range a.acl {
				if e.UGID != id {
					kept = append(kept, e)
				}
			}
			a.acl = kept
			data(w, nil)
		}
	case path == "/access/password" && r.Method == http.MethodPut:
		target := a.users[f.Get("userid")]
		me := a.users[caller]
		switch {
		case target == nil:
			failMsg(w, 500, "no such user")
		case f.Get("userid") != caller && !needAdmin():
		case me == nil || f.Get("confirmation-password") != me.password:
			failMsg(w, 403, "confirmation password is wrong")
		default:
			target.password = f.Get("password")
			data(w, nil)
		}
	case path == "/access/roles" && r.Method == http.MethodGet:
		out := []map[string]any{}
		for id, p := range a.roles {
			out = append(out, map[string]any{"roleid": id, "privs": strings.Join(p, ",")})
		}
		data(w, out)
	case path == "/access/roles" && r.Method == http.MethodPost:
		if !needAdmin() {
			return true
		}
		a.roles[f.Get("roleid")] = strings.Split(f.Get("privs"), ",")
		data(w, nil)
	case strings.HasPrefix(path, "/access/roles/") && r.Method == http.MethodPut:
		if !needAdmin() {
			return true
		}
		a.roles[strings.TrimPrefix(path, "/access/roles/")] = strings.Split(f.Get("privs"), ",")
		data(w, nil)
	case path == "/access/acl" && r.Method == http.MethodGet:
		data(w, a.acl)
	case path == "/access/acl" && r.Method == http.MethodPut:
		if !needAdmin() {
			return true
		}
		p, del := f.Get("path"), f.Get("delete") == "1"
		for _, user := range strings.Split(f.Get("users"), ",") {
			for _, role := range strings.Split(f.Get("roles"), ",") {
				if _, ok := a.roles[role]; !ok && !del {
					failMsg(w, 500, "role '"+role+"' does not exist")
					return true
				}
				kept := a.acl[:0]
				for _, e := range a.acl {
					if !(e.Path == p && e.UGID == user && e.RoleID == role) {
						kept = append(kept, e)
					}
				}
				a.acl = kept
				if !del {
					a.acl = append(a.acl, demoACL{Path: p, Type: "user", UGID: user, RoleID: role, Propagate: 1})
				}
			}
		}
		data(w, nil)
	default:
		return false
	}
	return true
}

func userField(u *demoUser, k string) *string {
	switch k {
	case "email":
		return &u.Email
	case "firstname":
		return &u.FirstName
	case "lastname":
		return &u.LastName
	case "comment":
		return &u.Comment
	}
	return nil
}
