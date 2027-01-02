package main

import (
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

//go:embed drive_login.html
var driveLogin []byte

const driveCookie = "__Host-axdrive"
const rememberDrive = 7 * 24 * time.Hour

// Keep a bounded set of session hashes in this process only. Each request
// also checks the current volume and credentials before touching files.
type driveSession struct {
	id     [32]byte
	host   string
	expiry time.Time
	cred   credentials
}

type driveSessions struct {
	mu    sync.Mutex
	slots [16]driveSession
}

func sessionID(r *http.Request) [32]byte {
	if cookie, err := r.Cookie(driveCookie); err == nil && len(cookie.Value) == 43 {
		return sha256.Sum256([]byte(cookie.Value))
	}
	return [32]byte{}
}

func (s *driveSessions) lookup(r *http.Request) (credentials, bool) {
	id := sessionID(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, slot := range s.slots {
		if slot.host == r.Host && time.Now().Before(slot.expiry) && sameDigest(slot.id, id) {
			return slot.cred, true
		}
	}
	return credentials{}, false
}

func (s *driveSessions) issue(w http.ResponseWriter, r *http.Request, c credentials, remember bool) {
	var raw [32]byte
	rand.Read(raw[:])
	value := base64.RawURLEncoding.EncodeToString(raw[:])
	lifetime, age := 12*time.Hour, 0
	if remember {
		lifetime, age = rememberDrive, int(rememberDrive/time.Second)
	}
	previous := sessionID(r)
	s.mu.Lock()
	index := 0
	for i, slot := range s.slots {
		if slot.host == r.Host && sameDigest(previous, slot.id) {
			index = i
			break
		}
		if slot.expiry.Before(s.slots[index].expiry) {
			index = i
		}
	}
	s.slots[index] = driveSession{sha256.Sum256([]byte(value)), r.Host, time.Now().Add(lifetime), c}
	s.mu.Unlock()
	setDriveCookie(w, value, age)
}

func setDriveCookie(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: driveCookie, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: age})
}

func (s *driveSessions) logout(w http.ResponseWriter, r *http.Request) {
	id := sessionID(r)
	s.mu.Lock()
	for i, slot := range s.slots {
		if slot.host == r.Host && sameDigest(id, slot.id) {
			s.slots[i] = driveSession{}
		}
	}
	s.mu.Unlock()
	setDriveCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func (d *cloud) authenticate(w http.ResponseWriter, r *http.Request) (credentials, int) {
	if r.Method == "POST" && r.URL.Path == "/login" {
		http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second))
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPasswordBytes))
		if err != nil || len(b) == 0 {
			return credentials{}, 401
		}
		return d.auth.login(string(b))
	}
	// An old browser tab may keep sending Basic credentials after logout.
	// Browsers use the revocable session. Keep preemptive Basic for API clients.
	if r.Header.Get("Authorization") != "" && r.Header.Get("Sec-Fetch-Mode") == "" {
		user, key, ok := r.BasicAuth()
		if ok && user == "disk" {
			return d.auth.login(key)
		}
	} else if c, ok := d.sessions.lookup(r); ok {
		return c, 0
	}
	return credentials{}, 401
}

func driveDenied(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" && r.URL.Path == "/" && strings.Contains(r.Header.Get("Accept"), "text/html") {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(driveLogin)
		return
	}
	driveError(w, "请重新登录本地存储", "Sign in to Local storage again", 401)
}
