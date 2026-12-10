package server

import (
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Failed sign-ins are limited per account and per address, and the counts
// survive restarts (login-limits.json), so a restart doesn't reset a
// password-guessing run. Proxmox is never asked while a limit is in force.
const (
	limitWindow   = 15 * time.Minute
	limitLockFor  = 15 * time.Minute
	limitPerUser  = 10 // failures per account within the window
	limitPerAddr  = 20 // failures per address within the window
	limitFileName = "login-limits.json"
)

type limitEntry struct {
	Fails       []time.Time `json:"fails"`
	LockedUntil time.Time   `json:"lockedUntil,omitzero"`
}

type loginLimiter struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
	User map[string]*limitEntry `json:"user"`
	Addr map[string]*limitEntry `json:"addr"`
}

func openLimiter(dataDir string) *loginLimiter {
	l := &loginLimiter{now: time.Now, User: map[string]*limitEntry{}, Addr: map[string]*limitEntry{}}
	if dataDir == "" {
		return l
	}
	l.path = filepath.Join(dataDir, limitFileName)
	if b, err := os.ReadFile(l.path); err == nil {
		_ = json.Unmarshal(b, l)
		if l.User == nil {
			l.User = map[string]*limitEntry{}
		}
		if l.Addr == nil {
			l.Addr = map[string]*limitEntry{}
		}
	}
	return l
}

// blocked says whether a sign-in for user from addr must be refused now, and
// how long until it's allowed again.
func (l *loginLimiter) blocked(user, addr string) (string, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if e := l.User[strings.ToLower(user)]; user != "" && e != nil && now.Before(e.LockedUntil) {
		return "this account", e.LockedUntil.Sub(now)
	}
	if e := l.Addr[addr]; e != nil && now.Before(e.LockedUntil) {
		return "your address", e.LockedUntil.Sub(now)
	}
	return "", 0
}

// failed counts a failed sign-in; it may start a lock.
func (l *loginLimiter) failed(user, addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	hit := func(m map[string]*limitEntry, k string, max int) {
		e := m[k]
		if e == nil {
			e = &limitEntry{}
			m[k] = e
		}
		kept := e.Fails[:0]
		for _, t := range e.Fails {
			if now.Sub(t) < limitWindow {
				kept = append(kept, t)
			}
		}
		e.Fails = append(kept, now)
		if len(e.Fails) >= max {
			e.LockedUntil = now.Add(limitLockFor)
			e.Fails = nil
		}
	}
	if user != "" { // "" counts against the address only (invite links)
		hit(l.User, strings.ToLower(user), limitPerUser)
	}
	hit(l.Addr, addr, limitPerAddr)
	l.saveLocked()
}

// succeeded clears the account's failures (not the address's: one good
// password doesn't excuse guessing others from the same place).
func (l *loginLimiter) succeeded(user string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.User[strings.ToLower(user)]; ok {
		delete(l.User, strings.ToLower(user))
		l.saveLocked()
	}
}

func (l *loginLimiter) saveLocked() {
	now := l.now()
	for _, m := range []map[string]*limitEntry{l.User, l.Addr} {
		for k, e := range m {
			fresh := now.Before(e.LockedUntil)
			for _, t := range e.Fails {
				if now.Sub(t) < limitWindow {
					fresh = true
				}
			}
			if !fresh {
				delete(m, k)
			}
		}
	}
	if l.path == "" {
		return
	}
	b, _ := json.Marshal(l)
	tmp := l.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, l.path)
	}
}

func limitMessage(who string, wait time.Duration) string {
	m := int(math.Ceil(wait.Minutes()))
	unit := "minutes"
	if m == 1 {
		unit = "minute"
	}
	return fmt.Sprintf("Too many failed sign-ins for %s. Try again in %d %s.", who, m, unit)
}

// clientIP is the address a request really came from. Behind a proxy or a
// Cloudflare tunnel on this node or network, every request comes from the
// proxy, so its CF-Connecting-IP or X-Forwarded-For is used, but only when
// the connection itself is from loopback or a private address (a header from
// anywhere else could be made up).
func clientIP(r *http.Request) string {
	peer := remoteIP(r)
	ip := net.ParseIP(peer)
	if ip == nil || !(ip.IsLoopback() || ip.IsPrivate()) {
		return peer
	}
	if c := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); net.ParseIP(c) != nil {
		return c
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		if c := strings.TrimSpace(parts[len(parts)-1]); net.ParseIP(c) != nil {
			return c
		}
	}
	return peer
}
