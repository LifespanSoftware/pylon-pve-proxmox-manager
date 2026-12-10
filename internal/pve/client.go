// Package pve is a small client for the Proxmox VE REST API (/api2/json).
package pve

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Auth carries either a login ticket or an API token.
type Auth struct {
	Ticket    string // PVEAuthCookie value
	CSRFToken string
	APIToken  string // USER@REALM!TOKENID=SECRET
	Username  string
}

func (a Auth) Apply(r *http.Request) {
	if a.APIToken != "" {
		r.Header.Set("Authorization", "PVEAPIToken="+a.APIToken)
		return
	}
	if a.Ticket != "" {
		r.AddCookie(&http.Cookie{Name: "PVEAuthCookie", Value: a.Ticket})
		if r.Method != http.MethodGet && a.CSRFToken != "" {
			r.Header.Set("CSRFPreventionToken", a.CSRFToken)
		}
	}
}

type Client struct {
	Base string // e.g. https://127.0.0.1:8006
	HTTP *http.Client
}

func New(base string, insecure bool) *Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: insecure} //nolint:gosec // PVE default cert is self-signed; user opts in
	return &Client{Base: strings.TrimRight(base, "/"), HTTP: &http.Client{Transport: tr, Timeout: 60 * time.Second}}
}

type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string { return "proxmox: " + e.Body }

// Do calls the API and decodes the "data" member into out (if non-nil).
func (c *Client) Do(ctx context.Context, auth Auth, method, path string, params url.Values, out any) error {
	u := c.Base + "/api2/json" + path
	var body io.Reader
	if method == http.MethodGet || method == http.MethodDelete {
		if len(params) > 0 {
			u += "?" + params.Encode()
		}
	} else if params != nil {
		body = strings.NewReader(params.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	auth.Apply(req)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		msg := strings.TrimSpace(resp.Status)
		if i := strings.IndexByte(msg, ' '); i > 0 {
			msg = msg[i+1:] // "500 unable to ..." -> "unable to ..."
		}
		var e struct {
			Errors  map[string]string `json:"errors"`
			Message string            `json:"message"`
		}
		if json.Unmarshal(b, &e) == nil {
			if e.Message != "" {
				msg += ": " + e.Message
			}
			for k, v := range e.Errors {
				msg += fmt.Sprintf(" [%s: %s]", k, strings.TrimSpace(v))
			}
		}
		return &APIError{Status: resp.StatusCode, Body: msg}
	}
	if out == nil {
		return nil
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return json.Unmarshal(env.Data, out)
}

// Login exchanges a username/password for a ticket. When the account has
// two-step sign-in, otp is either a code from the authenticator app or one
// of its recovery codes; Proxmox's challenge flow (PVE 7.2+) takes both.
func (c *Client) Login(ctx context.Context, username, password, otp string) (Auth, error) {
	type ticket struct {
		Ticket   string `json:"ticket"`
		CSRF     string `json:"CSRFPreventionToken"`
		Username string `json:"username"`
		NeedTFA  int    `json:"NeedTFA"`
	}
	var res ticket
	if err := c.Do(ctx, Auth{}, http.MethodPost, "/access/ticket", url.Values{"username": {username}, "password": {password}}, &res); err != nil {
		return Auth{}, err
	}
	if res.NeedTFA != 1 {
		return Auth{Ticket: res.Ticket, CSRFToken: res.CSRF, Username: res.Username}, nil
	}
	otp = strings.TrimSpace(otp)
	if otp == "" {
		return Auth{}, ErrNeedTFA
	}
	// Answer the challenge in the ticket: "totp:123456" or "recovery:abcd-…".
	answer := "recovery:" + otp
	if IsTOTPCode(otp) {
		answer = "totp:" + strings.ReplaceAll(otp, " ", "")
	}
	var done ticket
	err := c.Do(ctx, Auth{}, http.MethodPost, "/access/ticket", url.Values{"username": {username},
		"tfa-challenge": {res.Ticket}, "password": {answer}}, &done)
	if err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
			return Auth{}, ErrBadTFA
		}
		return Auth{}, err
	}
	return Auth{Ticket: done.Ticket, CSRFToken: done.CSRF, Username: done.Username}, nil
}

// IsTOTPCode: six digits (spaces allowed), as opposed to a recovery code.
func IsTOTPCode(s string) bool {
	s = strings.ReplaceAll(s, " ", "")
	if len(s) != 6 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// ErrBadTFA: the password was right but the code wasn't.
var ErrBadTFA = errors.New("that code didn't work")

var ErrNeedTFA = fmt.Errorf("two-factor code required")

type Resource struct {
	ID       string  `json:"id"`
	Type     string  `json:"type"` // qemu | lxc | node | storage
	Node     string  `json:"node"`
	VMID     int     `json:"vmid"`
	Name     string  `json:"name"`
	Status   string  `json:"status"`
	Storage  string  `json:"storage"`
	Tags     string  `json:"tags"`
	CPU      float64 `json:"cpu"`
	MaxCPU   float64 `json:"maxcpu"`
	Mem      int64   `json:"mem"`
	MaxMem   int64   `json:"maxmem"`
	Disk     int64   `json:"disk"`
	MaxDisk  int64   `json:"maxdisk"`
	Uptime   int64   `json:"uptime"`
	Template int     `json:"template"`
}

func (c *Client) Resources(ctx context.Context, a Auth, typ string) ([]Resource, error) {
	var out []Resource
	p := url.Values{}
	if typ != "" {
		p.Set("type", typ)
	}
	err := c.Do(ctx, a, http.MethodGet, "/cluster/resources", p, &out)
	return out, err
}

type TaskStatus struct {
	Status     string `json:"status"` // running | stopped
	ExitStatus string `json:"exitstatus"`
}

// WaitTask polls a task UPID until it stops.
func (c *Client) WaitTask(ctx context.Context, a Auth, node, upid string) error {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		var st TaskStatus
		if err := c.Do(ctx, a, http.MethodGet, fmt.Sprintf("/nodes/%s/tasks/%s/status", node, url.PathEscape(upid)), nil, &st); err != nil {
			return err
		}
		if st.Status == "stopped" {
			if st.ExitStatus != "OK" && !strings.HasPrefix(st.ExitStatus, "WARNINGS") {
				return fmt.Errorf("task failed: %s", st.ExitStatus)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}
