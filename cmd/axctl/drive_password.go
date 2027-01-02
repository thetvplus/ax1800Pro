package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const rounds = 600000
const maxPasswordChars = 128
const maxPasswordBytes = maxPasswordChars * utf8.UTFMax

type credentials struct {
	Digest [32]byte
	Volume string
	Salt   [16]byte
	Rounds int
}

func (c credentials) valid() bool {
	return c.Volume != "" && c.Digest != [32]byte{} &&
		(c.Rounds == 0 && c.Salt == [16]byte{} || c.Rounds == rounds && c.Salt != [16]byte{})
}

func derivePassword(s string, salt [16]byte) ([32]byte, error) {
	b, e := pbkdf2.Key(sha256.New, s, salt[:], rounds, 32)
	if e != nil {
		return [32]byte{}, e
	}
	return [32]byte(b), nil
}

var errDrivePassword = errors.New("请输入 1–128 个字符，不能换行")

func newPassword(id, key string) (credentials, error) {
	if id == "" || key == "" || !utf8.ValidString(key) || utf8.RuneCountInString(key) > maxPasswordChars || strings.ContainsAny(key, "\r\n") {
		return credentials{}, errDrivePassword
	}
	c := credentials{Volume: id, Rounds: rounds}
	rand.Read(c.Salt[:])
	var e error
	c.Digest, e = derivePassword(key, c.Salt)
	return c, e
}

func sameDigest(a, b [32]byte) bool { return subtle.ConstantTimeCompare(a[:], b[:]) == 1 }

// Keep only one verified login in RAM. A replaced key invalidates the cache
// immediately. Never queue a pile of expensive derivations on the router.
type driveAuth struct {
	load    func() (credentials, bool)
	replace func(credentials, credentials) error
	mu      sync.Mutex
	cached  credentials
	token   [32]byte
	retry   time.Time
}

func (a *driveAuth) login(key string) (credentials, int) {
	if key == "" || len(key) > maxPasswordBytes || utf8.RuneCountInString(key) > maxPasswordChars {
		return credentials{}, 401
	}
	if !a.mu.TryLock() {
		return credentials{}, 429
	}
	defer a.mu.Unlock()
	c, ok := a.load()
	if !ok || !c.valid() {
		return credentials{}, 503
	}
	digest := sha256.Sum256([]byte(key))
	if c == a.cached && sameDigest(digest, a.token) {
		return c, 0
	}
	if time.Now().Before(a.retry) {
		return credentials{}, 429
	}
	candidate := digest
	if c.Rounds != 0 {
		var e error
		candidate, e = derivePassword(key, c.Salt)
		if e != nil {
			return credentials{}, 503
		}
	}
	if !sameDigest(candidate, c.Digest) {
		a.retry = time.Now().Add(time.Second)
		return credentials{}, 401
	}
	a.cached, a.token, a.retry = c, digest, time.Time{}
	return c, 0
}

func (a *driveAuth) change(w http.ResponseWriter, r *http.Request, c credentials) {
	var req struct{ Current, Password string }
	b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 12*maxPasswordBytes+128))
	if e != nil || !utf8.Valid(b) || json.Unmarshal(b, &req) != nil {
		driveError(w, "请核对当前密码", "Check the current password", 400)
		return
	}
	if current, code := a.login(req.Current); code != 0 || current != c {
		driveError(w, "请核对当前密码", "Check the current password", 400)
		return
	}
	if req.Password == req.Current {
		driveError(w, "新密码与原密码相同", "New password matches the old password", 400)
		return
	}
	next, e := newPassword(c.Volume, req.Password)
	if e != nil {
		if e == errDrivePassword {
			driveError(w, e.Error(), "Enter 1–128 characters without line breaks", 400)
		} else {
			driveError(w, "密码处理失败", "Could not process the password", 503)
		}
		return
	}
	if a.replace(c, next) != nil {
		driveError(w, "凭据已变更或服务忙，请重新登录后再试", "Credentials changed or service busy. Sign in again.", 409)
		return
	}
	a.mu.Lock()
	a.cached, a.token, a.retry = credentials{}, [32]byte{}, time.Time{}
	a.mu.Unlock()
	setDriveCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func replacePassword(old, next credentials) error {
	f, e := tryLock(run + "/lock")
	if e != nil {
		return e
	}
	defer f.Close()
	id, _ := volume()
	if c, ok := credentialsForVolume(id); !ok || c != old || id != next.Volume || !policy().Drive.active(time.Now()) {
		return staleErr
	}
	return saveJSON(driveKey, next)
}

// Called under the LuCI configuration lock. Read from the unlinked multipart
// upload rather than placing the password in an argument or the request plan.
func resetPassword(reader io.Reader) error {
	id, _ := volume()
	if _, ok := credentialsForVolume(id); !ok {
		return errors.New("请先挂载数据盘并启用文件服务")
	}
	b, err := io.ReadAll(io.LimitReader(reader, maxPasswordBytes+1))
	if err != nil {
		return errors.New("读取新密码失败")
	}
	c, e := newPassword(id, string(b))
	if e != nil {
		return e
	}
	return saveJSON(driveKey, c)
}
