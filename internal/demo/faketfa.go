package demo

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/pylon-ve/pylon/internal/totp"
)

// Simulated Proxmox two-factor authentication (PVE 7.2+): /access/tfa and
// the challenge step of /access/ticket, with TOTP and recovery codes.

type demoTFA struct {
	ID          string `json:"id"`
	Type        string `json:"type"` // totp | recovery
	Description string `json:"description"`
	Created     int64  `json:"created"`
	Enable      int    `json:"enable"`
	secret      string
	recovery    []string // "" once used
}

// tfaFor is a user's entries (map key: userid).
func (a *access) tfaFor(user string) []*demoTFA {
	if a.tfa == nil {
		a.tfa = map[string][]*demoTFA{}
	}
	return a.tfa[user]
}

// ticket serves POST /access/ticket: the password step, and the second step
// when the user has two-factor authentication.
func (a *access) ticket(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	u, pw := f.Get("username"), f.Get("password")
	if ch := f.Get("tfa-challenge"); ch != "" {
		if ch != "PVETFA:"+u || !a.checkTFA(u, pw) {
			w.WriteHeader(401)
			data(w, nil)
			return
		}
		data(w, map[string]any{"ticket": "PVE:" + u + ":DEMO", "CSRFPreventionToken": "demo", "username": u})
		return
	}
	if !a.login(u, pw) {
		w.WriteHeader(401)
		data(w, nil)
		return
	}
	// Renewing with a ticket needs no second factor, as in Proxmox.
	if len(a.tfaFor(u)) > 0 && pw != "PVE:"+u+":DEMO" {
		data(w, map[string]any{"ticket": "PVETFA:" + u, "username": u, "NeedTFA": 1})
		return
	}
	data(w, map[string]any{"ticket": "PVE:" + u + ":DEMO", "CSRFPreventionToken": "demo", "username": u})
}

func (a *access) checkTFA(user, answer string) bool {
	kind, code, _ := strings.Cut(answer, ":")
	for _, t := range a.tfaFor(user) {
		switch {
		case kind == "totp" && t.Type == "totp" && totp.Valid(t.secret, code, time.Now()):
			return true
		case kind == "recovery" && t.Type == "recovery":
			for i, c := range t.recovery {
				if c != "" && c == strings.TrimSpace(code) {
					t.recovery[i] = ""
					return true
				}
			}
		}
	}
	return false
}

// routeTFA serves /access/tfa and /access/tfa/{userid}[/{id}].
func (a *access) routeTFA(w http.ResponseWriter, r *http.Request, path, caller string) {
	rest := strings.Trim(strings.TrimPrefix(path, "/access/tfa"), "/")
	if rest == "" {
		out := []map[string]any{}
		for id := range a.users {
			if caller != id && !a.can(caller, "User.Modify") {
				continue
			}
			out = append(out, map[string]any{"userid": id, "entries": a.entries(id)})
		}
		sort.Slice(out, func(i, j int) bool { return out[i]["userid"].(string) < out[j]["userid"].(string) })
		data(w, out)
		return
	}
	userPart, id, _ := strings.Cut(rest, "/")
	user, _ := url.PathUnescape(userPart)
	if a.users[user] == nil {
		failMsg(w, 500, "no such user ('"+user+"')")
		return
	}
	if caller != user && !a.can(caller, "User.Modify") {
		failMsg(w, 403, "Permission check failed")
		return
	}
	// Changes need the caller's own password, except root's own sessions.
	pwOK := func() bool {
		me := a.users[caller]
		if me == nil || r.Form.Get("password") != me.password {
			failMsg(w, 403, "authentication failure: wrong password")
			return false
		}
		return true
	}
	switch {
	case r.Method == http.MethodGet:
		data(w, a.entries(user))
	case r.Method == http.MethodPost && id == "":
		if !pwOK() {
			return
		}
		e := &demoTFA{ID: fmt.Sprintf("%s-%d", r.Form.Get("type"), time.Now().UnixNano()%1e9), Type: r.Form.Get("type"),
			Description: r.Form.Get("description"), Created: time.Now().Unix(), Enable: 1}
		switch e.Type {
		case "totp":
			e.secret = totp.SecretOf(r.Form.Get("totp"))
			if e.secret == "" || !totp.Valid(e.secret, r.Form.Get("value"), time.Now()) {
				failMsg(w, 400, "failed to add tfa entry: TOTP code does not match")
				return
			}
			a.tfa[user] = append(a.tfaFor(user), e)
			data(w, map[string]any{"id": e.ID})
		case "recovery":
			for _, x := range a.tfaFor(user) {
				if x.Type == "recovery" {
					failMsg(w, 400, "user already has recovery keys")
					return
				}
			}
			e.ID = "recovery"
			for i := 0; i < 10; i++ {
				b := totp.NewSecret()
				e.recovery = append(e.recovery, strings.ToLower(b[:4]+"-"+b[4:8]+"-"+b[8:12]+"-"+b[12:16]))
			}
			a.tfa[user] = append(a.tfaFor(user), e)
			data(w, map[string]any{"id": e.ID, "recovery": e.recovery})
		default:
			failMsg(w, 400, "unsupported tfa type")
		}
	case r.Method == http.MethodDelete && id != "":
		if !pwOK() {
			return
		}
		list := a.tfaFor(user)
		for i, x := range list {
			if x.ID == id {
				a.tfa[user] = append(list[:i:i], list[i+1:]...)
				data(w, nil)
				return
			}
		}
		failMsg(w, 404, "no such tfa entry")
	default:
		failMsg(w, 501, "not implemented")
	}
}

func (a *access) entries(user string) []map[string]any {
	out := []map[string]any{}
	for _, t := range a.tfaFor(user) {
		e := map[string]any{"id": t.ID, "type": t.Type, "description": t.Description, "created": t.Created, "enable": t.Enable}
		if t.Type == "recovery" {
			left := 0
			for _, c := range t.recovery {
				if c != "" {
					left++
				}
			}
			e["description"] = fmt.Sprintf("%d of %d left", left, len(t.recovery))
		}
		out = append(out, e)
	}
	return out
}
