package app

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	adminLoginMaxFailures = 5
	adminLoginWindow      = 5 * time.Minute
)

type loginAttempt struct {
	failures []time.Time
}

type loginLimiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	entries map[string]*loginAttempt
}

func newLoginLimiter(max int, window time.Duration) *loginLimiter {
	return &loginLimiter{max: max, window: window, entries: map[string]*loginAttempt{}}
}

func (l *loginLimiter) allow(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
	e := l.entries[key]
	if e == nil {
		return true, 0
	}
	cutoff := now.Add(-l.window)
	kept := e.failures[:0]
	for _, t := range e.failures {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	e.failures = kept
	if len(kept) >= l.max {
		return false, kept[0].Add(l.window).Sub(now)
	}
	return true, 0
}

func (l *loginLimiter) fail(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[key]
	if e == nil {
		e = &loginAttempt{}
		l.entries[key] = e
	}
	e.failures = append(e.failures, now)
}

func (l *loginLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

func (l *loginLimiter) resetAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = map[string]*loginAttempt{}
}

func (l *loginLimiter) pruneLocked(now time.Time) {
	cutoff := now.Add(-l.window)
	for key, e := range l.entries {
		if len(e.failures) == 0 || !e.failures[len(e.failures)-1].After(cutoff) {
			delete(l.entries, key)
		}
	}
}

var adminLoginGuard = newLoginLimiter(adminLoginMaxFailures, adminLoginWindow)

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func sameOriginRequest(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func mutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

func requestUsesCookieAuth(r *http.Request) bool {
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return false
	}
	if r.URL.Query().Get("token") != "" {
		return false
	}
	c, err := r.Cookie(sessionCookieName)
	return err == nil && validSession(c.Value)
}
