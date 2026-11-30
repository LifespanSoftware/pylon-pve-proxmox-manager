package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/pylon-ve/pylon/internal/pve"
)

// Users: Pylon creates and manages Proxmox accounts in the "pve" realm, each
// with one Pylon role given as a Proxmox permission on "/". Every call is
// made with the signed-in person's own login, so Proxmox checks they may do
// it (User.Modify, Permissions.Modify) and its own logs see who did it.

type pylonRole struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	PVERole string `json:"pveRole"`
	Help    string `json:"help"`
}

var pylonRoles = []pylonRole{
	{"admin", "Administrator", "Administrator", "Everything in Pylon and Proxmox, including users."},
	{"operator", "Operator", "PylonOperator", "Run backups and restores, start and stop guests, read the audit log. Can't change targets, jobs, settings or users."},
	{"viewer", "Read-only", "PVEAuditor", "See everything, change nothing."},
}

// operatorPrivs make up the PylonOperator role Pylon creates in Proxmox.
// SDN.Use lets restores attach guests to bridges (Proxmox 8+).
var operatorPrivs = []string{"VM.Audit", "VM.Backup", "VM.Allocate", "VM.PowerMgmt", "VM.Console",
	"Datastore.Audit", "Datastore.AllocateSpace", "Sys.Audit", "SDN.Use"}

func roleByID(id string) (pylonRole, bool) {
	for _, r := range pylonRoles {
		if r.ID == id {
			return r, true
		}
	}
	return pylonRole{}, false
}

func roleByPVE(pveRole string) (pylonRole, bool) {
	for _, r := range pylonRoles {
		if r.PVERole == pveRole {
			return r, true
		}
	}
	return pylonRole{}, false
}

type pveUser struct {
	UserID    string `json:"userid"`
	Enable    *int   `json:"enable,omitempty"` // absent means enabled
	Expire    int64  `json:"expire,omitempty"`
	Email     string `json:"email,omitempty"`
	FirstName string `json:"firstname,omitempty"`
	LastName  string `json:"lastname,omitempty"`
	Comment   string `json:"comment,omitempty"`
}

type aclEntry struct {
	Path      string `json:"path"`
	Type      string `json:"type"` // user | group | token
	UGID      string `json:"ugid"`
	RoleID    string `json:"roleid"`
	Propagate int    `json:"propagate"`
}

type userView struct {
	UserID    string   `json:"userid"`
	Realm     string   `json:"realm"`
	Enabled   bool     `json:"enabled"`
	Expire    int64    `json:"expire,omitempty"`
	Email     string   `json:"email,omitempty"`
	FirstName string   `json:"firstname,omitempty"`
	LastName  string   `json:"lastname,omitempty"`
	Comment   string   `json:"comment,omitempty"`
	Role      string   `json:"role"`            // admin | operator | viewer | custom | none
	Other     []string `json:"other,omitempty"` // other Proxmox roles on /
	IsRoot    bool     `json:"isRoot"`
	IsYou     bool     `json:"isYou"`
}

func realmOf(userid string) string {
	if i := strings.LastIndexByte(userid, '@'); i >= 0 {
		return userid[i+1:]
	}
	return ""
}

func (s *Server) fetchUsers(ctx context.Context, a pve.Auth) ([]pveUser, []aclEntry, error) {
	var users []pveUser
	if err := s.PVE.Do(ctx, a, http.MethodGet, "/access/users", url.Values{"full": {"1"}}, &users); err != nil {
		return nil, nil, err
	}
	var acl []aclEntry
	if err := s.PVE.Do(ctx, a, http.MethodGet, "/access/acl", nil, &acl); err != nil {
		return nil, nil, err
	}
	return users, acl, nil
}

// rolesOnRoot are the Proxmox roles a user holds directly on "/".
func rolesOnRoot(acl []aclEntry, userid string) []string {
	var out []string
	for _, e := range acl {
		if e.Path == "/" && e.Type == "user" && e.UGID == userid {
			out = append(out, e.RoleID)
		}
	}
	return out
}

// pylonRoleOf picks the strongest Pylon role among roles, plus the others.
func pylonRoleOf(userid string, roles []string) (string, []string) {
	if isRootUser(userid) {
		return "admin", nil
	}
	best, bestIdx := "none", len(pylonRoles)
	var other []string
	for _, r := range roles {
		if pr, ok := roleByPVE(r); ok {
			if i := slices.IndexFunc(pylonRoles, func(x pylonRole) bool { return x.ID == pr.ID }); i < bestIdx {
				best, bestIdx = pr.ID, i
			}
			continue
		}
		other = append(other, r)
	}
	if best == "none" && len(other) > 0 {
		best = "custom"
	}
	return best, other
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request, ss *session) {
	users, acl, err := s.fetchUsers(r.Context(), s.sessionAuth(ss))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	out := []userView{}
	for _, u := range users {
		if strings.Contains(u.UserID, "!") { // API tokens aren't people
			continue
		}
		role, other := pylonRoleOf(u.UserID, rolesOnRoot(acl, u.UserID))
		out = append(out, userView{UserID: u.UserID, Realm: realmOf(u.UserID), Enabled: u.Enable == nil || *u.Enable == 1,
			Expire: u.Expire, Email: u.Email, FirstName: u.FirstName, LastName: u.LastName, Comment: u.Comment,
			Role: role, Other: other, IsRoot: isRootUser(u.UserID), IsYou: u.UserID == ss.User})
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].IsRoot != out[b].IsRoot {
			return out[a].IsRoot
		}
		return out[a].UserID < out[b].UserID
	})
	writeJSON(w, http.StatusOK, map[string]any{"users": out, "roles": pylonRoles})
}

// ensureRole makes sure the Proxmox role behind a Pylon role exists, and that
// PylonOperator has the privileges Pylon expects.
func (s *Server) ensureRole(ctx context.Context, a pve.Auth, role pylonRole) error {
	if role.PVERole != "PylonOperator" {
		return nil // built into Proxmox
	}
	var roles []struct {
		RoleID string `json:"roleid"`
	}
	if err := s.PVE.Do(ctx, a, http.MethodGet, "/access/roles", nil, &roles); err != nil {
		return err
	}
	privs := url.Values{"privs": {strings.Join(operatorPrivs, ",")}}
	for _, x := range roles {
		if x.RoleID == role.PVERole {
			return s.PVE.Do(ctx, a, http.MethodPut, "/access/roles/"+role.PVERole, privs, nil)
		}
	}
	privs.Set("roleid", role.PVERole)
	return s.PVE.Do(ctx, a, http.MethodPost, "/access/roles", privs, nil)
}

// setRole replaces the user's Pylon role on "/", leaving other roles alone.
func (s *Server) setRole(ctx context.Context, a pve.Auth, userid string, acl []aclEntry, role pylonRole) error {
	if err := s.ensureRole(ctx, a, role); err != nil {
		return fmt.Errorf("couldn't set up the %s role in Proxmox: %w", role.PVERole, err)
	}
	var drop []string
	for _, r := range rolesOnRoot(acl, userid) {
		if _, ok := roleByPVE(r); ok && r != role.PVERole {
			drop = append(drop, r)
		}
	}
	if err := s.PVE.Do(ctx, a, http.MethodPut, "/access/acl", url.Values{"path": {"/"}, "users": {userid},
		"roles": {role.PVERole}, "propagate": {"1"}}, nil); err != nil {
		return err
	}
	if len(drop) > 0 {
		return s.PVE.Do(ctx, a, http.MethodPut, "/access/acl", url.Values{"path": {"/"}, "users": {userid},
			"roles": {strings.Join(drop, ",")}, "delete": {"1"}}, nil)
	}
	return nil
}

var usernameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type userInput struct {
	Username        string `json:"username"`
	Password        string `json:"password"`
	Role            string `json:"role"`
	Enabled         *bool  `json:"enabled"`
	Email           string `json:"email"`
	FirstName       string `json:"firstname"`
	LastName        string `json:"lastname"`
	Comment         string `json:"comment"`
	ConfirmPassword string `json:"confirmPassword"` // your own password, for changing someone else's
}

func checkPassword(p string) error {
	if len(p) < 8 {
		return errors.New("the password must be at least 8 characters")
	}
	return nil
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request, ss *session) {
	var in userInput
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	name := strings.TrimSpace(in.Username)
	name = strings.TrimSuffix(name, "@pve")
	if !usernameRE.MatchString(name) {
		writeErr(w, http.StatusBadRequest, errors.New("user names use letters, numbers, '.', '_' or '-', starting with a letter or number"))
		return
	}
	if strings.EqualFold(name, "root") {
		writeErr(w, http.StatusBadRequest, errors.New("choose a name other than root"))
		return
	}
	role, ok := roleByID(in.Role)
	if !ok {
		writeErr(w, http.StatusBadRequest, errors.New("choose a role"))
		return
	}
	if err := checkPassword(in.Password); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	userid := name + "@pve"
	a := s.sessionAuth(ss)
	ctx := r.Context()
	p := url.Values{"userid": {userid}, "password": {in.Password}, "enable": {"1"}}
	for k, v := range map[string]string{"email": in.Email, "firstname": in.FirstName, "lastname": in.LastName, "comment": in.Comment} {
		if v = strings.TrimSpace(v); v != "" {
			p.Set(k, v)
		}
	}
	err := s.ensureRole(ctx, a, role)
	if err == nil {
		err = s.PVE.Do(ctx, a, http.MethodPost, "/access/users", p, nil)
	}
	if err == nil {
		if err = s.setRole(ctx, a, userid, nil, role); err != nil {
			// Don't leave an account without the role it was meant to have.
			_ = s.PVE.Do(ctx, a, http.MethodDelete, "/access/users/"+url.PathEscape(userid), nil, nil)
			err = fmt.Errorf("the account couldn't be given its role, so it wasn't kept: %w", err)
		}
	}
	s.audit(r, ss.User, "user.create", userid, role.Label, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"userid": userid})
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request, ss *session) {
	userid := r.PathValue("id")
	var in userInput
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	a := s.sessionAuth(ss)
	ctx := r.Context()
	users, acl, err := s.fetchUsers(ctx, a)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	i := slices.IndexFunc(users, func(u pveUser) bool { return u.UserID == userid })
	if i < 0 {
		writeErr(w, http.StatusNotFound, errors.New("user not found"))
		return
	}
	old := users[i]
	oldRole, _ := pylonRoleOf(userid, rolesOnRoot(acl, userid))
	wasEnabled := old.Enable == nil || *old.Enable == 1
	enabled := wasEnabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	var role pylonRole
	roleChange := in.Role != "" && in.Role != oldRole
	if roleChange {
		var ok bool
		if role, ok = roleByID(in.Role); !ok {
			writeErr(w, http.StatusBadRequest, errors.New("unknown role"))
			return
		}
	}
	switch {
	case isRootUser(userid) && (roleChange || !enabled):
		writeErr(w, http.StatusBadRequest, errors.New("root@pam always has full rights and can't be disabled here; it's already kept off custom domains"))
		return
	case userid == ss.User && (roleChange || !enabled):
		writeErr(w, http.StatusBadRequest, errors.New("you can't change your own role or disable yourself; ask another administrator"))
		return
	}

	p := url.Values{}
	set := func(k, oldV, newV string) {
		if newV = strings.TrimSpace(newV); newV != oldV {
			if newV == "" {
				p.Add("delete", k)
			} else {
				p.Set(k, newV)
			}
		}
	}
	set("email", old.Email, in.Email)
	set("firstname", old.FirstName, in.FirstName)
	set("lastname", old.LastName, in.LastName)
	set("comment", old.Comment, in.Comment)
	if enabled != wasEnabled {
		p.Set("enable", map[bool]string{true: "1", false: "0"}[enabled])
	}
	if d := p["delete"]; len(d) > 0 {
		p.Set("delete", strings.Join(d, ","))
	}
	if len(p) > 0 {
		err = s.PVE.Do(ctx, a, http.MethodPut, "/access/users/"+url.PathEscape(userid), p, nil)
	}
	if err == nil && roleChange {
		err = s.setRole(ctx, a, userid, acl, role)
	}
	detail := changes(
		"email", old.Email, strings.TrimSpace(in.Email),
		"first name", old.FirstName, strings.TrimSpace(in.FirstName),
		"last name", old.LastName, strings.TrimSpace(in.LastName),
		"comment", old.Comment, strings.TrimSpace(in.Comment),
		"enabled", wasEnabled, enabled)
	if roleChange {
		from, _ := roleByID(oldRole)
		detail = joinChanges(detail, changes("role", orStr(from.Label, oldRole), role.Label))
	}
	if detail == "" {
		detail = "no changes"
	}
	s.audit(r, ss.User, "user.update", userid, detail, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	s.endSessions(userid, !enabled || roleChange)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request, ss *session) {
	userid := r.PathValue("id")
	switch {
	case isRootUser(userid):
		writeErr(w, http.StatusBadRequest, errors.New("root@pam can't be removed"))
		return
	case userid == ss.User:
		writeErr(w, http.StatusBadRequest, errors.New("you can't remove your own account"))
		return
	}
	err := s.PVE.Do(r.Context(), s.sessionAuth(ss), http.MethodDelete, "/access/users/"+url.PathEscape(userid), nil, nil)
	s.audit(r, ss.User, "user.delete", userid, "", err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	s.endSessions(userid, true)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) setPassword(w http.ResponseWriter, r *http.Request, ss *session) {
	userid := r.PathValue("id")
	var in userInput
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if realmOf(userid) != "pve" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("%s signs in through the %q realm; change its password there (for pam, with passwd on the node)", userid, realmOf(userid)))
		return
	}
	if err := checkPassword(in.Password); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if in.ConfirmPassword == "" {
		writeErr(w, http.StatusBadRequest, errors.New("enter your own password to confirm"))
		return
	}
	err := s.PVE.Do(r.Context(), s.sessionAuth(ss), http.MethodPut, "/access/password", url.Values{"userid": {userid},
		"password": {in.Password}, "confirmation-password": {in.ConfirmPassword}}, nil)
	s.audit(r, ss.User, "user.password", userid, "", err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if userid != ss.User {
		s.endSessions(userid, true)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// endSessions signs a user out of Pylon everywhere (after they're disabled,
// removed, get a new role or a new password).
func (s *Server) endSessions(userid string, do bool) {
	if !do {
		return
	}
	s.mu.Lock()
	for k, ss := range s.sessions {
		if ss.User == userid {
			delete(s.sessions, k)
		}
	}
	s.mu.Unlock()
	s.saveSessions()
}
