package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/kb"
	"github.com/pylon-ve/pylon/internal/mail"
)

// Settings pages added for the admin standard: email (SMTP), the Knowledge
// Bank, feature flags and maintenance mode.

// ---- email ----

type emailView struct {
	config.Email
	HasPassword bool `json:"hasPassword"`
}

func (s *Server) getEmail(w http.ResponseWriter, r *http.Request, _ *session) {
	e := s.Cfg.Get().Email
	v := emailView{Email: e, HasPassword: e.Password != ""}
	v.Password = ""
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) putEmail(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		config.Email
		ClearPassword bool `json:"clearPassword"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.Host = strings.TrimSpace(in.Host)
	in.From = strings.TrimSpace(in.From)
	in.Username = strings.TrimSpace(in.Username)
	switch {
	case in.Security != "" && in.Security != "starttls" && in.Security != "tls" && in.Security != "none":
		writeErr(w, http.StatusBadRequest, errors.New("security is starttls, tls or none"))
		return
	case in.Port < 0 || in.Port > 65535:
		writeErr(w, http.StatusBadRequest, errors.New("that port doesn't exist"))
		return
	case strings.ContainsAny(in.Host, " /:"):
		writeErr(w, http.StatusBadRequest, errors.New("the server is a host name such as smtp.example.com, without https:// or a port"))
		return
	case in.Host != "" && in.From == "":
		writeErr(w, http.StatusBadRequest, errors.New("fill in the From address"))
		return
	}
	if in.From != "" {
		if err := mail.CheckAddress(in.From); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	if in.Security == "" {
		in.Security = "starttls"
	}
	before := s.Cfg.Get().Email
	err := s.Cfg.Update(func(c *config.Config) error {
		pw := c.Email.Password
		c.Email = in.Email
		switch {
		case in.ClearPassword:
			c.Email.Password = ""
		case in.Password == "":
			c.Email.Password = pw
		}
		return nil
	})
	s.audit(r, ss.User, "email.settings", "", changes("server", before.Host, in.Host, "security", before.Security, in.Security,
		"from", before.From, in.From, "user", before.Username, in.Username), err)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.getEmail(w, r, ss)
}

// POST /api/email/test {to}: sends a test email with the saved settings.
func (s *Server) testEmail(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		To string `json:"to"`
	}
	_ = decode(r, &in)
	to := strings.TrimSpace(in.To)
	if to == "" {
		writeErr(w, http.StatusBadRequest, errors.New("who should the test go to?"))
		return
	}
	cfg := s.Cfg.Get()
	err := mail.Send(r.Context(), cfg.Email, mail.Message{To: []string{to}, Subject: "Pylon test email",
		Body: "This is a test from Pylon on " + cfg.PVE.Node + ", sent by " + ss.User + " from Settings → Email.\n\nIf you can read it, Pylon can send alerts and invites."})
	s.audit(r, ss.User, "email.test", to, "", err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- Knowledge Bank ----

// kb is the Knowledge Bank client: TAVVI_APP_KEY (and TAVVI_API_URL, if it
// isn't the usual address) when set, otherwise Settings.
func (s *Server) kb() (*kb.Client, string) {
	if k := strings.TrimSpace(os.Getenv("TAVVI_APP_KEY")); k != "" {
		return kb.New(os.Getenv("TAVVI_API_URL"), k), "environment"
	}
	c := s.Cfg.Get().KnowledgeBank
	return kb.New(c.URL, c.Key), "settings"
}

// kbRemember and kbFeedback send to the bank in the background, when it's
// set up; a failure goes in the error log, never back to the caller.
func (s *Server) kbRemember(kind, content, topic string) {
	c, _ := s.kb()
	if !c.Configured() {
		return
	}
	go func() {
		if err := c.Remember(context.Background(), kind, content, topic); err != nil {
			s.recordJob("Knowledge Bank", err)
		}
	}()
}

func (s *Server) kbFeedback(content string, approved bool, topic, note string) {
	c, _ := s.kb()
	if !c.Configured() {
		return
	}
	go func() {
		if err := c.Feedback(context.Background(), content, approved, topic, note); err != nil {
			s.recordJob("Knowledge Bank", err)
		}
	}()
}

func (s *Server) getKB(w http.ResponseWriter, r *http.Request, _ *session) {
	c, from := s.kb()
	saved := s.Cfg.Get().KnowledgeBank
	writeJSON(w, http.StatusOK, map[string]any{"url": c.URL, "hasKey": c.Key != "", "from": from, "configured": c.Configured(),
		"savedUrl": saved.URL, "savedHasKey": saved.Key != ""})
}

func (s *Server) putKB(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		URL      string `json:"url"`
		Key      string `json:"key"`
		ClearKey bool   `json:"clearKey"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.URL = strings.TrimRight(strings.TrimSpace(in.URL), "/")
	if in.URL != "" && !strings.HasPrefix(in.URL, "https://") && !strings.HasPrefix(in.URL, "http://") {
		writeErr(w, http.StatusBadRequest, errors.New("the address starts with https://, e.g. https://api.tavvi.app"))
		return
	}
	before := s.Cfg.Get().KnowledgeBank
	err := s.Cfg.Update(func(c *config.Config) error {
		c.KnowledgeBank.URL = in.URL
		switch {
		case in.ClearKey:
			c.KnowledgeBank.Key = ""
		case strings.TrimSpace(in.Key) != "":
			c.KnowledgeBank.Key = strings.TrimSpace(in.Key)
		}
		return nil
	})
	keyNote := ""
	if in.ClearKey {
		keyNote = "key removed"
	} else if in.Key != "" {
		keyNote = "new key"
	}
	s.audit(r, ss.User, "kb.settings", "", joinNonEmpty(changes("address", before.URL, in.URL), keyNote), err)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.getKB(w, r, ss)
}

// POST /api/knowledge-bank/test: asks the bank what it knows for Pylon.
func (s *Server) testKB(w http.ResponseWriter, r *http.Request, ss *session) {
	c, _ := s.kb()
	p, err := c.Profile(r.Context())
	s.audit(r, ss.User, "kb.test", c.URL, "", err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	n := 0
	for _, k := range []string{"memories", "app", "global"} {
		if l, ok := p[k].([]any); ok {
			n += len(l)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "memories": n})
}

// ---- feature flags ----

// feature is a part of Pylon an admin can switch off without a release.
type feature struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Help    string `json:"help"`
	Default bool   `json:"default"`
}

var Features = []feature{
	{ID: "library", Label: "ISO & template library", Default: true,
		Help: "The Protection → ISO library page: keep ISOs and container templates in the backup target and copy them between nodes."},
	{ID: "cleanup", Label: "Host cleanup", Default: true,
		Help: "The System → Host cleanup page and its daily run, which delete old logs and local backups on the nodes."},
	{ID: "browser_errors", Label: "Report web app errors", Default: true,
		Help: "Errors in the web app are sent to the error log (System → Errors). Off: they're only in the browser's console."},
	{ID: "invites", Label: "Invite by email", Default: true,
		Help: "Users → Invite sends a link to set a password, instead of the admin choosing one. Needs email (Settings → Email)."},
	{ID: "kb_feedback", Label: "Send feedback to the Knowledge Bank", Default: true,
		Help: "Approving or turning down Claude's requests and suggestions, and settings that show a preference, are sent to the Knowledge Bank when it's set up."},
}

// on says whether a feature is on.
func (s *Server) on(id string) bool {
	if v, ok := s.Cfg.Get().Features[id]; ok {
		return v
	}
	for _, f := range Features {
		if f.ID == id {
			return f.Default
		}
	}
	return true
}

// feature wraps a handler that only works while the feature is on.
func (s *Server) feature(id string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.on(id) {
			label := id
			for _, f := range Features {
				if f.ID == id {
					label = f.Label
				}
			}
			writeJSON(w, http.StatusForbidden, map[string]any{"error": label + " is switched off (Settings → Features)", "featureOff": id})
			return
		}
		h(w, r)
	}
}

// onlyIf is feature for handlers that take a session.
func (s *Server) onlyIf(id string, h func(http.ResponseWriter, *http.Request, *session)) func(http.ResponseWriter, *http.Request, *session) {
	return func(w http.ResponseWriter, r *http.Request, ss *session) {
		s.feature(id, func(w http.ResponseWriter, r *http.Request) { h(w, r, ss) })(w, r)
	}
}

// featureStates: each feature and whether it's on, for /api/me and the page.
func (s *Server) featureStates() map[string]bool {
	out := map[string]bool{}
	for _, f := range Features {
		out[f.ID] = s.on(f.ID)
	}
	return out
}

func (s *Server) getFeatures(w http.ResponseWriter, r *http.Request, _ *session) {
	type view struct {
		feature
		On bool `json:"on"`
	}
	out := []view{}
	for _, f := range Features {
		out = append(out, view{f, s.on(f.ID)})
	}
	writeJSON(w, http.StatusOK, out)
}

func featureByID(id string) (feature, bool) {
	for _, f := range Features {
		if f.ID == id {
			return f, true
		}
	}
	return feature{}, false
}

// setFeatures saves known features; one at its default isn't stored.
func (s *Server) setFeatures(in map[string]bool) error {
	return s.Cfg.Update(func(c *config.Config) error {
		if c.Features == nil {
			c.Features = map[string]bool{}
		}
		for id, on := range in {
			if f, _ := featureByID(id); on == f.Default {
				delete(c.Features, id)
			} else {
				c.Features[id] = on
			}
		}
		return nil
	})
}

// PUT /api/features {id: on, ...}
func (s *Server) putFeatures(w http.ResponseWriter, r *http.Request, ss *session) {
	var in map[string]bool
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var changed []string
	for id, on := range in {
		f, ok := featureByID(id)
		if !ok {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("no feature %q", id))
			return
		}
		if s.on(id) != on {
			changed = append(changed, f.Label+" "+onOff(on))
		}
	}
	err := s.setFeatures(in)
	s.audit(r, ss.User, "features", "", strings.Join(changed, ", "), err)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.getFeatures(w, r, ss)
}

// ---- maintenance mode ----

const maintenanceDefault = "Pylon is being looked after and will be back shortly."

// inMaintenance: Pylon is in maintenance mode and this person isn't an admin.
func (s *Server) maintenanceFor(rights Rights) (config.Maintenance, bool) {
	m := s.Cfg.Get().Maintenance
	return m, m.Enabled && !rights.Configure
}

func maintenanceMessage(m config.Maintenance) string {
	if strings.TrimSpace(m.Message) == "" {
		return maintenanceDefault
	}
	return m.Message
}

// setMaintenance saves the switch, noting since when and by whom it's on.
func (s *Server) setMaintenance(in config.Maintenance, by string) (config.Maintenance, error) {
	before := s.Cfg.Get().Maintenance
	switch {
	case in.Enabled && !before.Enabled:
		in.Since, in.By = time.Now().UTC(), by
	case in.Enabled:
		in.Since, in.By = before.Since, before.By
	default:
		in.Since, in.By = time.Time{}, ""
	}
	return in, s.Cfg.Update(func(c *config.Config) error { c.Maintenance = in; return nil })
}

func (s *Server) getMaintenance(w http.ResponseWriter, r *http.Request, _ *session) {
	writeJSON(w, http.StatusOK, s.Cfg.Get().Maintenance)
}

func (s *Server) putMaintenance(w http.ResponseWriter, r *http.Request, ss *session) {
	var in config.Maintenance
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.Message = strings.TrimSpace(in.Message)
	if len(in.Message) > 500 {
		writeErr(w, http.StatusBadRequest, errors.New("keep the message under 500 characters"))
		return
	}
	in, err := s.setMaintenance(in, ss.User)
	detail := "off"
	if in.Enabled {
		detail = "on: " + maintenanceMessage(in)
	}
	s.audit(r, ss.User, "maintenance", "", detail, err)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	// Signed-in non-admins see the message on their next request.
	writeJSON(w, http.StatusOK, in)
}
