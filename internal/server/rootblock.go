package server

import (
	"bufio"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/pylon-ve/pylon/internal/config"
)

// Root sign-in on custom domains. When Pylon is reached through a domain
// name (a tunnel or reverse proxy, e.g. pylon.example.com), root@pam may not
// sign in unless Settings allows it: the account can't be locked out or
// limited, so it shouldn't face the internet. On localhost, an IP address or
// the node's own name, root works as before, which keeps a way back in.

func isRootUser(user string) bool { return strings.EqualFold(strings.TrimSpace(user), "root@pam") }

// requestHost is the host name the browser used, without port, lower case.
// A proxy's X-Forwarded-Host wins over Host, because a proxy may rewrite Host
// to the node's address.
func requestHost(r *http.Request) string {
	h := r.Host
	if fh := r.Header.Get("X-Forwarded-Host"); fh != "" {
		h = strings.TrimSpace(strings.Split(fh, ",")[0])
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.TrimSuffix(strings.Trim(strings.ToLower(h), "[]"), ".")
	return h
}

// localNames are the node's own names: its hostname, the node name in
// Settings, names on /etc/hosts lines that include the hostname (Proxmox
// writes "10.0.0.11 pve1.lan pve1" there), plus Settings' extra names.
func (s *Server) localNames(acc config.Access) map[string]bool {
	cfg := s.Cfg.Get()
	names := map[string]bool{}
	add := func(n string) {
		n = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(n)), ".")
		if n != "" {
			names[n] = true
		}
	}
	add(cfg.PVE.Node)
	for _, n := range acc.LocalNames {
		add(n)
	}
	host, _ := os.Hostname()
	add(host)
	short := strings.ToLower(strings.Split(host, ".")[0])
	add(short)
	if short != "" {
		add(short + ".local")
	}
	if f, err := os.Open(s.hostsFile()); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := sc.Text()
			if i := strings.IndexByte(line, '#'); i >= 0 {
				line = line[:i]
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			mine := false
			for _, n := range fields[1:] {
				if l := strings.ToLower(n); l == short || l == strings.ToLower(host) || l == strings.ToLower(cfg.PVE.Node) {
					mine = true
				}
			}
			if mine {
				for _, n := range fields[1:] {
					add(n)
				}
			}
		}
	}
	return names
}

func (s *Server) hostsFile() string {
	if s.HostsFile != "" {
		return s.HostsFile
	}
	return "/etc/hosts"
}

// customDomain reports whether this request reached Pylon by a domain name
// other than the node's own. Requests through a Cloudflare Tunnel always
// count, whatever Host says.
func (s *Server) customDomain(r *http.Request) bool {
	return s.customDomainWith(r, s.Cfg.Get().Access)
}

func (s *Server) customDomainWith(r *http.Request, acc config.Access) bool {
	if r.Header.Get("Cf-Connecting-Ip") != "" {
		return true
	}
	h := requestHost(r)
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return false
	}
	if net.ParseIP(h) != nil {
		return false
	}
	return !s.localNames(acc)[h]
}

// rootBlocked: root@pam may not sign in from this request.
func (s *Server) rootBlocked(r *http.Request, user string) bool {
	return isRootUser(user) && s.rootBlockedHere(r)
}

func (s *Server) rootBlockedHere(r *http.Request) bool {
	return !s.Cfg.Get().Access.AllowRootOnCustomDomain && s.customDomain(r)
}

const rootBlockedMsg = "root@pam can't sign in on this address. Sign in with your own account, or use the node's IP address to sign in as root"

// loginInfo tells the sign-in page whether root is refused here.
func (s *Server) loginInfo(w http.ResponseWriter, r *http.Request) {
	res := map[string]any{"rootBlocked": s.rootBlockedHere(r), "host": requestHost(r)}
	if m := s.Cfg.Get().Maintenance; m.Enabled {
		res["maintenance"] = map[string]any{"message": maintenanceMessage(m), "since": m.Since}
	}
	writeJSON(w, http.StatusOK, res)
}

func allowed(b bool) string {
	if b {
		return "allowed"
	}
	return "blocked"
}
