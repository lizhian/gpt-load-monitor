package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"html/template"
	"log"
	"net"
	"net/http"
	"sync"
	"time"
)

const sessionDuration = 7 * 24 * time.Hour

type viewer struct {
	loginPage    *template.Template
	indexPage    []byte
	password     [sha256.Size]byte
	sessionKey   []byte
	secureCookie bool
	loginLimit   loginLimit
}

func newViewer(cfg config, index []byte) viewer {
	return viewer{
		loginPage:    template.Must(template.ParseFS(web, "web/login.html")),
		indexPage:    index,
		password:     sha256.Sum256([]byte(cfg.password)),
		sessionKey:   []byte(cfg.sessionKey),
		secureCookie: cfg.secureCookie,
	}
}

func (v *viewer) index(w http.ResponseWriter, r *http.Request) {
	if !v.authenticated(r) {
		v.renderLogin(w, http.StatusOK, "")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(v.indexPage)
}

func (v *viewer) renderLogin(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := v.loginPage.ExecuteTemplate(w, "login.html", struct{ Error string }{message}); err != nil {
		log.Printf("render login: %v", err)
	}
}

func (v *viewer) login(w http.ResponseWriter, r *http.Request) {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	if !v.loginLimit.allow(peer, time.Now()) {
		w.Header().Set("Retry-After", "60")
		v.renderLogin(w, http.StatusTooManyRequests, "登录尝试过多，请一分钟后再试。")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		v.renderLogin(w, http.StatusBadRequest, "无法读取登录表单，请重试。")
		return
	}
	provided := sha256.Sum256([]byte(r.PostForm.Get("password")))
	if !hmac.Equal(provided[:], v.password[:]) {
		v.renderLogin(w, http.StatusUnauthorized, "查看密码不正确。")
		return
	}
	expires := time.Now().Add(sessionDuration)
	value := v.makeSession(expires)
	http.SetCookie(w, v.cookie(value, int(sessionDuration.Seconds())))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (v *viewer) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, v.cookie("", -1))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (v *viewer) cookie(value string, maxAge int) *http.Cookie {
	name := "gpt_load_viewer"
	if v.secureCookie {
		name = "__Host-" + name
	}
	return &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: v.secureCookie, SameSite: http.SameSiteStrictMode,
	}
}

func (v *viewer) sessionMAC(payload []byte) []byte {
	mac := hmac.New(sha256.New, v.sessionKey)
	mac.Write(v.password[:])
	mac.Write(payload)
	return mac.Sum(nil)
}

func (v *viewer) makeSession(expires time.Time) string {
	var expiry [8]byte
	binary.BigEndian.PutUint64(expiry[:], uint64(expires.Unix()))
	return base64.RawURLEncoding.EncodeToString(append(expiry[:], v.sessionMAC(expiry[:])...))
}

func (v *viewer) authenticated(r *http.Request) bool {
	cookie, err := r.Cookie(v.cookie("", 0).Name)
	if err != nil || len(cookie.Value) != base64.RawURLEncoding.EncodedLen(8+sha256.Size) {
		return false
	}
	token, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil || len(token) != 8+sha256.Size || !hmac.Equal(token[8:], v.sessionMAC(token[:8])) {
		return false
	}
	return time.Now().Unix() < int64(binary.BigEndian.Uint64(token[:8]))
}

type loginLimit struct {
	mu            sync.Mutex
	windowExpires time.Time
	attempts      map[string]int
}

func (l *loginLimit) allow(peer string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !now.Before(l.windowExpires) {
		l.attempts = make(map[string]int)
		l.windowExpires = now.Add(time.Minute)
	}
	if l.attempts[peer] >= 20 {
		return false
	}
	l.attempts[peer]++
	return true
}
