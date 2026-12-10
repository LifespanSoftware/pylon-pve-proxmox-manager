package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/mail"
	"github.com/pylon-ve/pylon/internal/pve"
)

// Invite by email (Users → Invite): Pylon creates the Proxmox account with
// its role and a temporary password nobody sees, and emails a link. The
// person opens it, chooses a password, and Pylon changes it as them (signed
// in with the temporary password). The temporary password is derived from
// the link's token with Pylon's secret, so it's never stored, and only a
// hash of the token is kept. Cancelling an invite that wasn't accepted
// removes the account.

const inviteLife = 7 * 24 * time.Hour

type invite struct {
	ID        string    `json:"id"`
	TokenHash string    `json:"tokenHash"`
	UserID    string    `json:"userid"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	By        string    `json:"by"`
	Created   time.Time `json:"created"`
	Expires   time.Time `json:"expires"`
	Accepted  time.Time `json:"accepted,omitzero"`
	Status    string    `json:"status"` // waiting | accepted | cancelled | expired (computed)
}

type inviteStore struct {
	mu   sync.Mutex
	path string
	all  []*invite
}

func openInvites(dataDir string) *inviteStore {
	st := &inviteStore{}
	if dataDir != "" {
		st.path = filepath.Join(dataDir, "invites.json")
		if b, err := os.ReadFile(st.path); err == nil {
			_ = json.Unmarshal(b, &st.all)
		}
	}
	return st
}

func (st *inviteStore) saveLocked() {
	if st.path == "" {
		return
	}
	// Keep a month of finished invites.
	kept := st.all[:0]
	for _, i := range st.all {
		if i.Status == "waiting" || time.Since(i.Created) < 30*24*time.Hour {
			kept = append(kept, i)
		}
	}
	st.all = kept
	b, _ := json.Marshal(st.all)
	if os.WriteFile(st.path+".tmp", b, 0o600) == nil {
		_ = os.Rename(st.path+".tmp", st.path)
	}
}

func (i invite) view() invite {
	i.TokenHash = ""
	if i.Status == "waiting" && time.Now().After(i.Expires) {
		i.Status = "expired"
	}
	return i
}

func (st *inviteStore) list() []invite {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := []invite{}
	for _, i := range st.all {
		out = append(out, i.view())
	}
	return out
}

func inviteHash(tok string) string {
	h := sha256.Sum256([]byte("pylon-invite:" + tok))
	return hex.EncodeToString(h[:])
}

// tempPassword is the account's password until the invite is accepted.
func (s *Server) tempPassword(tok string) string {
	m := hmac.New(sha256.New, []byte(s.Cfg.Get().SessionSecret))
	m.Write([]byte("pylon-invite-password:" + tok))
	return "Pi-" + hex.EncodeToString(m.Sum(nil))[:40]
}

func (st *inviteStore) byToken(tok string) *invite {
	h := inviteHash(tok)
	for _, i := range st.all {
		if hmac.Equal([]byte(i.TokenHash), []byte(h)) {
			return i
		}
	}
	return nil
}

func (s *Server) listInvites(w http.ResponseWriter, r *http.Request, _ *session) {
	writeJSON(w, http.StatusOK, map[string]any{"invites": s.invites.list(), "emailReady": s.Cfg.Get().Email.Configured(), "on": s.on("invites")})
}

// POST /api/invites {username, email, role, firstname, lastname}
func (s *Server) createInvite(w http.ResponseWriter, r *http.Request, ss *session) {
	var in userInput
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	cfg := s.Cfg.Get()
	name := strings.TrimSuffix(strings.TrimSpace(in.Username), "@pve")
	email := strings.TrimSpace(in.Email)
	role, ok := roleByID(in.Role)
	switch {
	case !cfg.Email.Configured():
		writeErr(w, http.StatusBadRequest, errors.New("set up email first (Settings → Email)"))
		return
	case !usernameRE.MatchString(name) || strings.EqualFold(name, "root"):
		writeErr(w, http.StatusBadRequest, errors.New("user names use letters, numbers, '.', '_' or '-', starting with a letter or number (not root)"))
		return
	case mail.CheckAddress(email) != nil:
		writeErr(w, http.StatusBadRequest, errors.New("enter the email address to send the invite to"))
		return
	case !ok:
		writeErr(w, http.StatusBadRequest, errors.New("choose a role"))
		return
	}
	userid := name + "@pve"
	tok := config.NewID(32)
	a := s.sessionAuth(ss)
	ctx := r.Context()
	p := url.Values{"userid": {userid}, "password": {s.tempPassword(tok)}, "enable": {"1"}, "email": {email},
		"comment": {"Invited by " + ss.User + " from Pylon"}}
	for k, v := range map[string]string{"firstname": in.FirstName, "lastname": in.LastName} {
		if v = strings.TrimSpace(v); v != "" {
			p.Set(k, v)
		}
	}
	err := s.ensureRole(ctx, a, role)
	if err == nil {
		err = s.PVE.Do(ctx, a, http.MethodPost, "/access/users", p, nil)
	}
	created := err == nil
	if err == nil {
		err = s.setRole(ctx, a, userid, nil, role)
	}
	inv := &invite{ID: config.NewID(6), TokenHash: inviteHash(tok), UserID: userid, Email: email, Role: role.Label, By: ss.User,
		Created: time.Now().UTC(), Expires: time.Now().Add(inviteLife).UTC(), Status: "waiting"}
	if err == nil {
		link := publicBase(r) + "/#/invite/" + tok
		greet := "Hello"
		if n := strings.TrimSpace(in.FirstName); n != "" {
			greet += " " + n
		}
		body := fmt.Sprintf("%s,\n\n%s has invited you to Pylon, which manages the Proxmox VE servers %s.\n\nYour user name is %s and your role is %s. Choose your password here (the link works once, for 7 days):\n\n%s\n\nIf you weren't expecting this, you can ignore it.\n",
			greet, ss.User, cfg.PVE.Node, name, role.Label, link)
		err = mail.Send(ctx, cfg.Email, mail.Message{To: []string{email}, Subject: "You're invited to Pylon", Body: body})
		if err != nil {
			err = fmt.Errorf("the invite email couldn't be sent, so the account was removed: %w", err)
		}
	}
	if err != nil && created {
		// Don't leave an account nobody can sign in to.
		_ = s.PVE.Do(ctx, a, http.MethodDelete, "/access/users/"+url.PathEscape(userid), nil, nil)
	}
	s.audit(r, ss.User, "invite.create", userid, role.Label+", to "+email, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	s.invites.mu.Lock()
	s.invites.all = append([]*invite{inv}, s.invites.all...)
	s.invites.saveLocked()
	s.invites.mu.Unlock()
	writeJSON(w, http.StatusOK, inv.view())
}

// DELETE /api/invites/{id}: cancel it; an account not yet used is removed.
func (s *Server) cancelInvite(w http.ResponseWriter, r *http.Request, ss *session) {
	st := s.invites
	st.mu.Lock()
	var inv *invite
	for _, i := range st.all {
		if i.ID == r.PathValue("id") {
			inv = i
		}
	}
	if inv == nil || inv.Status != "waiting" {
		st.mu.Unlock()
		writeErr(w, http.StatusConflict, errors.New("that invite isn't waiting any more"))
		return
	}
	inv.Status = "cancelled"
	st.saveLocked()
	userid := inv.UserID
	st.mu.Unlock()
	err := s.PVE.Do(r.Context(), s.sessionAuth(ss), http.MethodDelete, "/access/users/"+url.PathEscape(userid), nil, nil)
	if err != nil && strings.Contains(err.Error(), "no such user") {
		err = nil
	}
	s.audit(r, ss.User, "invite.cancel", userid, "account removed", err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("the invite is cancelled, but removing the account failed: %w", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// findInvite: the waiting invite for a token, or why not.
func (s *Server) findInvite(tok string) (*invite, error) {
	st := s.invites
	st.mu.Lock()
	defer st.mu.Unlock()
	inv := st.byToken(tok)
	switch {
	case inv == nil:
		return nil, errors.New("this invite link isn't valid. Ask for a new one.")
	case inv.Status == "accepted":
		return nil, errors.New("this invite was already used. Sign in with your user name and password.")
	case inv.Status == "cancelled":
		return nil, errors.New("this invite was cancelled.")
	case time.Now().After(inv.Expires):
		return nil, errors.New("this invite has expired. Ask for a new one.")
	}
	c := *inv
	return &c, nil
}

// GET /api/invite/{token}: who it's for (no sign-in).
func (s *Server) inviteInfo(w http.ResponseWriter, r *http.Request) {
	if who, wait := s.limits.blocked("", clientIP(r)); who != "" {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": limitMessage(who, wait)})
		return
	}
	inv, err := s.findInvite(r.PathValue("token"))
	if err != nil {
		s.limits.failed("", clientIP(r))
		writeErr(w, http.StatusNotFound, err)
		return
	}
	user := strings.TrimSuffix(inv.UserID, "@pve")
	writeJSON(w, http.StatusOK, map[string]any{"username": user, "userid": inv.UserID, "email": inv.Email, "role": inv.Role, "by": inv.By, "expires": inv.Expires})
}

// POST /api/invite/{token} {password}: set the password and finish.
func (s *Server) acceptInvite(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Pylon") != "1" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing X-Pylon header"})
		return
	}
	if who, wait := s.limits.blocked("", clientIP(r)); who != "" {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": limitMessage(who, wait)})
		return
	}
	tok := r.PathValue("token")
	var in struct {
		Password string `json:"password"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := checkPassword(in.Password); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	inv, err := s.findInvite(tok)
	if err != nil {
		s.limits.failed("", clientIP(r))
		writeErr(w, http.StatusNotFound, err)
		return
	}
	temp := s.tempPassword(tok)
	ctx := r.Context()
	var a pve.Auth
	a, err = s.PVE.Login(ctx, inv.UserID, temp, "")
	if err == nil {
		err = s.PVE.Do(ctx, a, http.MethodPut, "/access/password", url.Values{"userid": {inv.UserID}, "password": {in.Password}, "confirmation-password": {temp}}, nil)
	}
	s.audit(r, inv.UserID, "invite.accept", inv.UserID, "invited by "+inv.By, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("the password couldn't be set: %w", err))
		return
	}
	st := s.invites
	st.mu.Lock()
	if x := st.byToken(tok); x != nil {
		x.Status, x.Accepted = "accepted", time.Now().UTC()
	}
	st.saveLocked()
	st.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"username": strings.TrimSuffix(inv.UserID, "@pve")})
}
