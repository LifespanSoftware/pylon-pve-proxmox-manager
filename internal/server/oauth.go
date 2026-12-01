package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
)

// OAuth 2.1 for the Claude connector, as MCP clients expect it:
//
//	/.well-known/oauth-protected-resource      where to sign in (RFC 9728)
//	/.well-known/oauth-authorization-server    the endpoints (RFC 8414)
//	POST /oauth/register                       dynamic client registration (RFC 7591)
//	GET  /oauth/authorize                      → the web app's consent page
//	POST /api/oauth/decide                     a signed-in admin allows or denies
//	POST /oauth/token                          code (with PKCE S256) or refresh token
//
// Clients are public (no secret); PKCE protects the code. Access tokens live
// an hour, refresh tokens 30 days and are replaced on every use. Only hashes
// of tokens are stored (connector.json). Disconnecting a client removes all
// its tokens at once.

const (
	accessTTL  = time.Hour
	refreshTTL = 30 * 24 * time.Hour
	codeTTL    = 2 * time.Minute
	consentTTL = 10 * time.Minute
	maxClients = 200
)

type oauthClient struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	RedirectURIs []string  `json:"redirectUris"`
	Created      time.Time `json:"created"`
}

// grant is one approved connection: a client acting for the admin who
// approved it.
type grant struct {
	ID          string    `json:"id"`
	ClientID    string    `json:"clientId"`
	ClientName  string    `json:"clientName"`
	User        string    `json:"user"` // the admin who approved it
	Created     time.Time `json:"created"`
	LastUsed    time.Time `json:"lastUsed,omitzero"`
	AccessHash  string    `json:"accessHash"`
	AccessExp   time.Time `json:"accessExp"`
	RefreshHash string    `json:"refreshHash"`
	RefreshExp  time.Time `json:"refreshExp"`
}

type pendingConsent struct {
	ClientID, RedirectURI, Challenge, State, Resource string
	Expires                                           time.Time
}

type authCode struct {
	ClientID, RedirectURI, Challenge, User, Resource string
	Expires                                          time.Time
}

// connectorStore keeps OAuth clients and grants, Claude's change requests and
// suggestions in connector.json. Consents and codes are short-lived and only
// in memory.
type connectorStore struct {
	mu   sync.Mutex
	path string
	now  func() time.Time

	Clients     map[string]*oauthClient `json:"clients"`
	Grants      map[string]*grant       `json:"grants"`
	Requests    []*changeRequest        `json:"requests"`
	Suggestions []*suggestion           `json:"suggestions"`

	consents map[string]*pendingConsent
	codes    map[string]*authCode
}

func openConnector(dataDir string) *connectorStore {
	c := &connectorStore{now: time.Now, Clients: map[string]*oauthClient{}, Grants: map[string]*grant{},
		consents: map[string]*pendingConsent{}, codes: map[string]*authCode{}}
	if dataDir == "" {
		return c
	}
	c.path = filepath.Join(dataDir, "connector.json")
	if b, err := os.ReadFile(c.path); err == nil {
		_ = json.Unmarshal(b, c)
	}
	if c.Clients == nil {
		c.Clients = map[string]*oauthClient{}
	}
	if c.Grants == nil {
		c.Grants = map[string]*grant{}
	}
	return c
}

func (c *connectorStore) saveLocked() {
	if c.path == "" {
		return
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := c.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, c.path)
	}
}

func tokenHash(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// grantFor finds the grant an access token belongs to.
func (c *connectorStore) grantFor(token string) *grant {
	if token == "" {
		return nil
	}
	h := tokenHash(token)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	for _, g := range c.Grants {
		if subtle.ConstantTimeCompare([]byte(g.AccessHash), []byte(h)) == 1 && now.Before(g.AccessExp) {
			if now.Sub(g.LastUsed) > time.Minute { // don't write the file on every call
				g.LastUsed = now
				c.saveLocked()
			}
			cp := *g
			return &cp
		}
	}
	return nil
}

// ---- URLs ----

// publicBase is how the client reached Pylon (it may be behind a tunnel).
func publicBase(r *http.Request) string { return hubURL(r) }

func (s *Server) connectorOn() bool { return s.Cfg.Get().Connector.Enabled }

func (s *Server) protectedResource(w http.ResponseWriter, r *http.Request) {
	base := publicBase(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 base + "/mcp",
		"authorization_servers":    []string{base},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "Pylon",
	})
}

func (s *Server) authServerMeta(w http.ResponseWriter, r *http.Request) {
	base := publicBase(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                base,
		"authorization_endpoint":                base + "/oauth/authorize",
		"token_endpoint":                        base + "/oauth/token",
		"registration_endpoint":                 base + "/oauth/register",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                      []string{"pylon"},
	})
}

func oauthErr(w http.ResponseWriter, code int, kind, desc string) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, code, map[string]string{"error": kind, "error_description": desc})
}

// validRedirect allows https anywhere and http only to this machine (MCP
// clients running locally).
func validRedirect(u string) bool {
	p, err := url.Parse(u)
	if err != nil || p.Fragment != "" || p.Host == "" {
		return false
	}
	switch p.Scheme {
	case "https":
		return true
	case "http":
		h := p.Hostname()
		return h == "localhost" || h == "127.0.0.1" || h == "::1"
	}
	return false
}

// register serves POST /oauth/register (RFC 7591). Registering grants
// nothing: an admin still has to approve the client when it signs in.
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	if !s.connectorOn() {
		oauthErr(w, http.StatusForbidden, "access_denied", "The Claude connector is turned off in Pylon (System → Claude connector).")
		return
	}
	var in struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := decode(r, &in); err != nil || len(in.RedirectURIs) == 0 {
		oauthErr(w, http.StatusBadRequest, "invalid_client_metadata", "redirect_uris is required")
		return
	}
	for _, u := range in.RedirectURIs {
		if !validRedirect(u) {
			oauthErr(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect URIs must be https (or http to localhost): "+u)
			return
		}
	}
	name := strings.TrimSpace(in.ClientName)
	if name == "" {
		name = "MCP client"
	}
	if len(name) > 80 {
		name = name[:80]
	}
	c := s.connector
	c.mu.Lock()
	now := c.now()
	// Registrations nobody approved within a day are dropped, and their
	// number is capped: registering needs no sign-in.
	for id, cl := range c.Clients {
		used := false
		for _, g := range c.Grants {
			if g.ClientID == id {
				used = true
			}
		}
		if !used && now.Sub(cl.Created) > 24*time.Hour {
			delete(c.Clients, id)
		}
	}
	if len(c.Clients) >= maxClients {
		c.mu.Unlock()
		oauthErr(w, http.StatusTooManyRequests, "invalid_client_metadata", "too many registered clients")
		return
	}
	cl := &oauthClient{ID: "pylon-" + config.NewID(12), Name: name, RedirectURIs: in.RedirectURIs, Created: now}
	c.Clients[cl.ID] = cl
	c.saveLocked()
	c.mu.Unlock()
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id": cl.ID, "client_name": cl.Name, "redirect_uris": cl.RedirectURIs,
		"token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}, "client_id_issued_at": now.Unix(),
	})
}

// authorize serves GET /oauth/authorize: it checks the request and sends the
// browser to the web app's consent page, which asks a signed-in admin.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c := s.connector
	c.mu.Lock()
	cl := c.Clients[q.Get("client_id")]
	c.mu.Unlock()
	redirect := q.Get("redirect_uri")
	// Without a known client and its own redirect URI, never redirect.
	if cl == nil || !contains(cl.RedirectURIs, redirect) {
		http.Error(w, "Unknown client or redirect URI. Remove the connector in Claude and add it again.", http.StatusBadRequest)
		return
	}
	fail := func(kind, desc string) {
		u, _ := url.Parse(redirect)
		v := u.Query()
		v.Set("error", kind)
		v.Set("error_description", desc)
		if st := q.Get("state"); st != "" {
			v.Set("state", st)
		}
		u.RawQuery = v.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	}
	switch {
	case !s.connectorOn():
		fail("access_denied", "The Claude connector is turned off in Pylon.")
		return
	case q.Get("response_type") != "code":
		fail("unsupported_response_type", "only response_type=code")
		return
	case q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256":
		fail("invalid_request", "PKCE with S256 is required")
		return
	}
	id := config.NewID(16)
	c.mu.Lock()
	now := c.now()
	for k, p := range c.consents {
		if now.After(p.Expires) {
			delete(c.consents, k)
		}
	}
	c.consents[id] = &pendingConsent{ClientID: cl.ID, RedirectURI: redirect, Challenge: q.Get("code_challenge"),
		State: q.Get("state"), Resource: q.Get("resource"), Expires: now.Add(consentTTL)}
	c.mu.Unlock()
	http.Redirect(w, r, "/#/connect/"+id, http.StatusFound)
}

// consentInfo serves GET /api/oauth/consent/{id}: what the consent page shows.
func (s *Server) consentInfo(w http.ResponseWriter, r *http.Request, ss *session) {
	c := s.connector
	c.mu.Lock()
	p := c.consents[r.PathValue("id")]
	var cl *oauthClient
	if p != nil {
		cl = c.Clients[p.ClientID]
	}
	c.mu.Unlock()
	if p == nil || cl == nil || c.now().After(p.Expires) {
		writeErr(w, http.StatusNotFound, errors.New("this sign-in request has expired. Start connecting again from Claude"))
		return
	}
	u, _ := url.Parse(p.RedirectURI)
	s.mu.Lock()
	admin := ss.Rights.Configure
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"client": cl.Name, "redirectHost": u.Host, "user": ss.User, "canApprove": admin,
		"allowRequests": s.Cfg.Get().Connector.AllowRequests})
}

// decideConsent serves POST /api/oauth/decide {id, allow}: an admin's answer.
// It returns where to send the browser back to (the client, with a code or
// an error).
func (s *Server) decideConsent(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		ID    string `json:"id"`
		Allow bool   `json:"allow"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	c := s.connector
	c.mu.Lock()
	p := c.consents[in.ID]
	delete(c.consents, in.ID) // one answer per request
	var cl *oauthClient
	if p != nil {
		cl = c.Clients[p.ClientID]
	}
	c.mu.Unlock()
	if p == nil || cl == nil || c.now().After(p.Expires) {
		writeErr(w, http.StatusNotFound, errors.New("this sign-in request has expired. Start connecting again from Claude"))
		return
	}
	u, _ := url.Parse(p.RedirectURI)
	v := u.Query()
	if p.State != "" {
		v.Set("state", p.State)
	}
	var err error
	if !in.Allow {
		v.Set("error", "access_denied")
		v.Set("error_description", "The Pylon admin didn't allow this connection.")
	} else if !ss.Rights.Configure || !s.connectorOn() {
		err = errors.New("only a Pylon admin (Sys.Modify) can connect Claude, and the connector must be on")
	} else {
		code := config.NewID(24)
		c.mu.Lock()
		c.codes[tokenHash(code)] = &authCode{ClientID: cl.ID, RedirectURI: p.RedirectURI, Challenge: p.Challenge, User: ss.User,
			Resource: p.Resource, Expires: c.now().Add(codeTTL)}
		c.mu.Unlock()
		v.Set("code", code)
	}
	decision := "denied"
	if in.Allow {
		decision = "allowed"
	}
	s.audit(r, ss.User, "connector.connect", cl.Name, decision, err)
	if err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	u.RawQuery = v.Encode()
	writeJSON(w, http.StatusOK, map[string]string{"redirect": u.String()})
}

// token serves POST /oauth/token.
func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthErr(w, http.StatusBadRequest, "invalid_request", "form body expected")
		return
	}
	if !s.connectorOn() {
		oauthErr(w, http.StatusBadRequest, "invalid_grant", "the Claude connector is turned off in Pylon")
		return
	}
	f := r.PostForm
	c := s.connector
	clientID := f.Get("client_id")
	var g *grant
	switch f.Get("grant_type") {
	case "authorization_code":
		c.mu.Lock()
		h := tokenHash(f.Get("code"))
		ac := c.codes[h]
		delete(c.codes, h) // single use
		cl := c.Clients[clientID]
		c.mu.Unlock()
		if ac == nil || cl == nil || ac.ClientID != clientID || ac.RedirectURI != f.Get("redirect_uri") || c.now().After(ac.Expires) {
			oauthErr(w, http.StatusBadRequest, "invalid_grant", "the code is wrong, used or expired")
			return
		}
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != ac.Challenge {
			oauthErr(w, http.StatusBadRequest, "invalid_grant", "code_verifier doesn't match")
			return
		}
		g = &grant{ID: config.NewID(8), ClientID: cl.ID, ClientName: cl.Name, User: ac.User, Created: c.now()}
	case "refresh_token":
		h := tokenHash(f.Get("refresh_token"))
		c.mu.Lock()
		for _, x := range c.Grants {
			if subtle.ConstantTimeCompare([]byte(x.RefreshHash), []byte(h)) == 1 && (clientID == "" || x.ClientID == clientID) && c.now().Before(x.RefreshExp) {
				g = x
			}
		}
		c.mu.Unlock()
		if g == nil {
			oauthErr(w, http.StatusBadRequest, "invalid_grant", "the refresh token is wrong, used or expired; connect again")
			return
		}
	default:
		oauthErr(w, http.StatusBadRequest, "unsupported_grant_type", "authorization_code or refresh_token")
		return
	}
	access, refresh := config.NewID(32), config.NewID(32)
	c.mu.Lock()
	now := c.now()
	g.AccessHash, g.AccessExp = tokenHash(access), now.Add(accessTTL)
	g.RefreshHash, g.RefreshExp = tokenHash(refresh), now.Add(refreshTTL)
	c.Grants[g.ID] = g
	c.saveLocked()
	c.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(accessTTL.Seconds()),
		"refresh_token": refresh, "scope": "pylon"})
}

// ---- connected clients (for the admin page) ----

type grantView struct {
	ID         string    `json:"id"`
	ClientName string    `json:"clientName"`
	User       string    `json:"user"`
	Created    time.Time `json:"created"`
	LastUsed   time.Time `json:"lastUsed,omitzero"`
	Active     bool      `json:"active"` // refresh token still valid
}

func (c *connectorStore) grants() []grantView {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []grantView{}
	for _, g := range c.Grants {
		out = append(out, grantView{ID: g.ID, ClientName: g.ClientName, User: g.User, Created: g.Created, LastUsed: g.LastUsed,
			Active: c.now().Before(g.RefreshExp)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out
}

func (c *connectorStore) disconnect(id string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	g, ok := c.Grants[id]
	if !ok {
		return "", false
	}
	delete(c.Grants, id)
	c.saveLocked()
	return fmt.Sprintf("%s (connected by %s)", g.ClientName, g.User), true
}
