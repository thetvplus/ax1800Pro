package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDriveSessions(t *testing.T) {
	d := &cloud{addr: driveAddr, auth: testDriveLogin(), page: []byte("private"), space: func() (uint64, bool) { return reserve * 2, true }}
	request := func(path, body string, cookie *http.Cookie, remember, local bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		method := "POST"
		if path == "/" || strings.HasPrefix(path, "/list") {
			method = "GET"
		}
		r := httptest.NewRequest(method, "https://"+driveAddr+path, strings.NewReader(body))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		r.Header.Set("X-AX-Drive", "1")
		if local {
			r.Header.Set("Origin", "https://"+driveAddr)
		}
		if remember {
			r.Header.Set("X-AX-Remember", "1")
		}
		if path == "/" {
			r.Header.Set("Accept", "text/html")
		}
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s status %d, want %d", path, w.Code, want)
		}
		return w
	}
	check := func(cookie *http.Cookie, allowed bool) {
		t.Helper()
		w := request("/", "", cookie, false, true, 200)
		if (w.Body.String() == "private") != allowed || (!allowed && !strings.Contains(w.Body.String(), `value="disk"`)) || w.Header().Get("WWW-Authenticate") != "" {
			t.Fatal("incorrect browser login gate")
		}
	}
	check(nil, false)
	r := httptest.NewRequest("GET", "https://"+driveAddr+"/list?path=.", nil)
	r.Header.Set("Sec-Fetch-Mode", "cors")
	r.SetBasicAuth("disk", "test-only")
	w := httptest.NewRecorder()
	d.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("a stale browser credential bypassed logout")
	}
	request("/login", "test-only", nil, true, false, 403)
	request("/login", "wrong", nil, true, true, 401)
	request("/login", "test-only", nil, false, true, 429)
	d.auth.retry = time.Time{}
	login := func(remember bool) *http.Cookie {
		w := request("/login", "test-only", nil, remember, true, 204)
		cookies := w.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatal("missing session cookie")
		}
		c := cookies[0]
		if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Domain != "" || c.Path != "/" || c.Name != driveCookie || len(c.Value) != 43 || c.MaxAge != map[bool]int{false: 0, true: 604800}[remember] {
			t.Fatal("cookie attributes")
		}
		return c
	}
	a, b := login(false), login(true)
	check(a, true)
	check(b, true)
	request("/logout", "", b, false, false, 403)
	check(b, true)
	request("/logout", "", b, false, true, 204)
	check(b, false)
	check(a, true)
	request("/list?path=.", "", b, false, true, 401)
	d.sessions.slots[0].expiry = time.Now().Add(-time.Second)
	check(a, false)
	c := login(true)
	old, _ := d.auth.load()
	next, err := newPassword(old.Volume, "different-secret")
	if err != nil || d.auth.replace(old, next) != nil {
		t.Fatal("reset")
	}
	check(c, false)
	request("/list?path=.", "", c, false, true, 401)
}

func TestDriveLanguage(t *testing.T) {
	d := &cloud{addr: driveAddr, auth: testDriveLogin()}
	for _, tc := range []struct{ query, lang, message string }{
		{"", "zh-CN", "请重新登录本地存储"},
		{"?lang=zh", "zh-CN", "请重新登录本地存储"},
		{"?lang=invalid", "zh-CN", "请重新登录本地存储"},
		{"?lang=en&path=中文", "en", "Sign in to Local storage again"},
	} {
		req := httptest.NewRequest("GET", "https://"+driveAddr+"/list"+tc.query, nil)
		w := httptest.NewRecorder()
		d.ServeHTTP(w, req)
		if w.Code != 401 || w.Header().Get("Content-Language") != tc.lang || strings.TrimSpace(w.Body.String()) != tc.message {
			t.Fatalf("%s got %d, %s, %q", tc.query, w.Code, w.Header().Get("Content-Language"), w.Body.String())
		}
	}
}

func TestDrivePasswordSessionLanguage(t *testing.T) {
	d := &cloud{addr: driveAddr, auth: testDriveLogin(), busy: make(chan bool, 1),
		space: func() (uint64, bool) { return reserve * 2, true }}
	var cookie *http.Cookie
	post := func(path, body string, status int, text string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("POST", "https://"+driveAddr+path, strings.NewReader(body))
		r.Header.Set("Origin", "https://"+driveAddr)
		r.Header.Set("X-AX-Drive", "1")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != status || strings.TrimSpace(w.Body.String()) != text {
			t.Fatalf("%s got %d %q, want %d %q", path, w.Code, w.Body.String(), status, text)
		}
		return w
	}
	cookie = post("/login?lang=zh", "test-only", 204, "").Result().Cookies()[0]
	old, _ := d.auth.load()
	const bad = `{"current":"test-only","password":""}`
	const valid = `{"current":"test-only","password":"047219"}`
	post("/password?lang=en", bad, 400, "Enter 1–128 characters without line breaks")
	post("/password?lang=zh", bad, 400, "请输入 1–128 个字符，不能换行")
	replace := d.auth.replace
	d.auth.replace = func(credentials, credentials) error { return staleErr }
	busy := post("/password?lang=en", valid, 409, "Credentials changed or service busy. Sign in again.")
	if current, ok := d.auth.load(); !ok || current != old || len(busy.Result().Cookies()) != 0 {
		t.Fatal("failed change replaced credentials or cleared the session")
	}
	d.auth.replace = replace
	removed := post("/password?lang=en", valid, 204, "").Result().Cookies()
	if len(removed) != 1 || removed[0].Name != driveCookie || removed[0].Value != "" || removed[0].MaxAge >= 0 {
		t.Fatal("password change did not clear the browser cookie")
	}
	post("/password?lang=zh", valid, 401, "请重新登录本地存储")
	cookie = nil
	post("/login?lang=en", "047219", 204, "")
}
