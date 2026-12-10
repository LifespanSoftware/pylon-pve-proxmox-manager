package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/totp"
)

// Two-step sign-in. Pylon signs in with Proxmox accounts, so the second
// step is Proxmox's own two-factor authentication: an authenticator app
// (TOTP) and recovery codes, kept by Proxmox in /etc/pve/priv/tfa.cfg and
// asked for by Proxmox's stock UI too. Pylon sets them up through the
// /access/tfa API as the signed-in person, and every change needs that
// person's password, as Proxmox requires. An admin with User.Modify can
// reset someone's two-step sign-in (remove all of it) when they've lost
// their phone and their codes.

type tfaEntry struct {
	ID          string `json:"id"`
	Type        string `json:"type"` // totp | recovery | webauthn | yubico | u2f
	Description string `json:"description,omitempty"`
	Created     int64  `json:"created,omitempty"`
	Enable      *int   `json:"enable,omitempty"`
}

func tfaPath(userid string) string { return "/access/tfa/" + url.PathEscape(userid) }

func (s *Server) tfaEntries(r *http.Request, a pve.Auth, userid string) ([]tfaEntry, error) {
	var list []tfaEntry
	err := s.PVE.Do(r.Context(), a, http.MethodGet, tfaPath(userid), nil, &list)
	if list == nil {
		list = []tfaEntry{}
	}
	return list, err
}

type tfaSummary struct {
	Enabled  bool       `json:"enabled"`  // any second step at all
	TOTP     int        `json:"totp"`     // authenticator apps
	Recovery bool       `json:"recovery"` // has recovery codes
	Other    int        `json:"other"`    // security keys and others, set up in Proxmox
	Entries  []tfaEntry `json:"entries,omitempty"`
}

func summarize(list []tfaEntry) tfaSummary {
	var sum tfaSummary
	for _, e := range list {
		if e.Enable != nil && *e.Enable == 0 {
			continue
		}
		switch e.Type {
		case "totp":
			sum.TOTP++
		case "recovery":
			sum.Recovery = true
		default:
			sum.Other++
		}
	}
	sum.Enabled = sum.TOTP+sum.Other > 0 || sum.Recovery
	return sum
}

// getMyTFA: GET /api/me/tfa.
func (s *Server) getMyTFA(w http.ResponseWriter, r *http.Request, ss *session) {
	list, err := s.tfaEntries(r, s.sessionAuth(ss), ss.User)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	sum := summarize(list)
	sum.Entries = list
	writeJSON(w, http.StatusOK, sum)
}

// newTOTP: POST /api/me/tfa/totp/new gives a fresh secret and its QR code.
// Nothing is stored until the person confirms it with a code.
func (s *Server) newTOTP(w http.ResponseWriter, r *http.Request, ss *session) {
	secret := totp.NewSecret()
	uri := totp.URI("Pylon ("+s.Cfg.Get().PVE.Node+")", ss.User, secret)
	svg, err := totp.QRSVG(uri)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"secret": secret, "uri": uri, "qr": svg})
}

type tfaInput struct {
	Secret      string `json:"secret"`
	Code        string `json:"code"`
	Password    string `json:"password"` // the signed-in person's own password
	Description string `json:"description"`
	ID          string `json:"id"`
}

// addTOTP: POST /api/me/tfa/totp {secret, code, password, description}.
func (s *Server) addTOTP(w http.ResponseWriter, r *http.Request, ss *session) {
	var in tfaInput
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.Code = strings.ReplaceAll(in.Code, " ", "")
	switch {
	case in.Secret == "":
		writeErr(w, http.StatusBadRequest, errors.New("start again: no secret"))
		return
	case !pve.IsTOTPCode(in.Code):
		writeErr(w, http.StatusBadRequest, errors.New("enter the 6-digit code your app shows"))
		return
	case in.Password == "":
		writeErr(w, http.StatusBadRequest, errors.New("enter your password to confirm"))
		return
	}
	desc := strings.TrimSpace(in.Description)
	if desc == "" {
		desc = "Authenticator app (added in Pylon)"
	}
	uri := totp.URI("Pylon ("+s.Cfg.Get().PVE.Node+")", ss.User, in.Secret)
	err := s.PVE.Do(r.Context(), s.sessionAuth(ss), http.MethodPost, tfaPath(ss.User), url.Values{"type": {"totp"},
		"totp": {uri}, "value": {in.Code}, "password": {in.Password}, "description": {clipText(desc, 200)}}, nil)
	s.audit(r, ss.User, "tfa.add", ss.User, "authenticator app", err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, tfaError(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// newRecovery: POST /api/me/tfa/recovery {password} makes a new set of
// recovery codes, replacing any old ones. They're shown once.
func (s *Server) newRecovery(w http.ResponseWriter, r *http.Request, ss *session) {
	var in tfaInput
	if err := decode(r, &in); err != nil || in.Password == "" {
		writeErr(w, http.StatusBadRequest, errors.New("enter your password to confirm"))
		return
	}
	a := s.sessionAuth(ss)
	list, err := s.tfaEntries(r, a, ss.User)
	if err == nil {
		for _, e := range list {
			if e.Type == "recovery" {
				if err = s.PVE.Do(r.Context(), a, http.MethodDelete, tfaPath(ss.User)+"/"+url.PathEscape(e.ID),
					url.Values{"password": {in.Password}}, nil); err != nil {
					break
				}
			}
		}
	}
	var res struct {
		ID       string   `json:"id"`
		Recovery []string `json:"recovery"`
	}
	if err == nil {
		err = s.PVE.Do(r.Context(), a, http.MethodPost, tfaPath(ss.User), url.Values{"type": {"recovery"},
			"password": {in.Password}, "description": {"Recovery codes (Pylon)"}}, &res)
	}
	if err == nil && len(res.Recovery) == 0 {
		err = errors.New("Proxmox didn't return any codes")
	}
	s.audit(r, ss.User, "tfa.recovery", ss.User, "new recovery codes", err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, tfaError(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"codes": res.Recovery})
}

// removeMyTFA: POST /api/me/tfa/remove {id, password}.
func (s *Server) removeMyTFA(w http.ResponseWriter, r *http.Request, ss *session) {
	var in tfaInput
	if err := decode(r, &in); err != nil || in.ID == "" || in.Password == "" {
		writeErr(w, http.StatusBadRequest, errors.New("enter your password to confirm"))
		return
	}
	err := s.PVE.Do(r.Context(), s.sessionAuth(ss), http.MethodDelete, tfaPath(ss.User)+"/"+url.PathEscape(in.ID),
		url.Values{"password": {in.Password}}, nil)
	s.audit(r, ss.User, "tfa.remove", ss.User, in.ID, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, tfaError(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// usersTFA: GET /api/users/tfa, whether each user has two-step sign-in.
func (s *Server) usersTFA(w http.ResponseWriter, r *http.Request, ss *session) {
	var all []struct {
		UserID  string     `json:"userid"`
		Entries []tfaEntry `json:"entries"`
	}
	if err := s.PVE.Do(r.Context(), s.sessionAuth(ss), http.MethodGet, "/access/tfa", nil, &all); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	out := map[string]tfaSummary{}
	for _, u := range all {
		out[u.UserID] = summarize(u.Entries)
	}
	writeJSON(w, http.StatusOK, out)
}

// resetTFA: POST /api/users/{id}/tfa/reset {confirmPassword} removes all of
// a user's two-step sign-in, so they can sign in with their password and
// set it up again. The admin confirms with their own password.
func (s *Server) resetTFA(w http.ResponseWriter, r *http.Request, ss *session) {
	userid := r.PathValue("id")
	var in userInput
	if err := decode(r, &in); err != nil || in.ConfirmPassword == "" {
		writeErr(w, http.StatusBadRequest, errors.New("enter your own password to confirm"))
		return
	}
	a := s.sessionAuth(ss)
	list, err := s.tfaEntries(r, a, userid)
	removed := 0
	if err == nil {
		for _, e := range list {
			if err = s.PVE.Do(r.Context(), a, http.MethodDelete, tfaPath(userid)+"/"+url.PathEscape(e.ID),
				url.Values{"password": {in.ConfirmPassword}}, nil); err != nil {
				break
			}
			removed++
		}
	}
	if err == nil && removed == 0 {
		err = fmt.Errorf("%s has no two-step sign-in to reset", userid)
	}
	s.audit(r, ss.User, "tfa.reset", userid, plural(removed, "method")+" removed", err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, tfaError(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"removed": removed})
}

// tfaError makes Proxmox's usual refusals readable.
func tfaError(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "wrong password") || strings.Contains(msg, "authentication failure") || strings.Contains(msg, "confirmation password"):
		return errors.New("your password wasn't right")
	case strings.Contains(msg, "does not match") || strings.Contains(msg, "TOTP"):
		return errors.New("that code didn't match: check the time on your phone and try the newest code")
	}
	return err
}
