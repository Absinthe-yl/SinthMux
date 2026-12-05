package auth

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func (s *Server) brokerStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.rateLimit(s.clientAddress(r)) {
		s.respondOAuthError(w, 429, "登录尝试过于频繁，请稍后再试。", "too many attempts")
		return
	}
	state, err := Random()
	if err != nil {
		s.respondOAuthError(w, 500, "服务器暂时无法生成安全状态，请稍后重试。", "randomness unavailable")
		return
	}
	s.mu.Lock()
	for id, item := range s.states {
		if time.Now().After(item.Expires) {
			delete(s.states, id)
		}
	}
	if len(s.states) >= 10000 {
		s.mu.Unlock()
		s.respondOAuthError(w, 429, "当前登录请求过多，请稍后再试。", "too many login attempts")
		return
	}
	s.states[state] = OAuthState{Expires: time.Now().Add(10 * time.Minute)}
	s.mu.Unlock()
	public, _ := url.Parse(s.OAuth.PublicURL)
	http.SetCookie(w, &http.Cookie{Name: "sinthmux_oauth_state", Value: state, Path: "/api/v1/auth/github", HttpOnly: true, Secure: public.Scheme == "https", SameSite: http.SameSiteLaxMode, MaxAge: 600})
	callback := strings.TrimRight(s.OAuth.PublicURL, "/") + "/api/v1/auth/github/broker/callback"
	destination, _ := url.Parse(strings.TrimRight(s.OAuth.BrokerURL, "/") + "/start")
	destination.RawQuery = url.Values{"return_to": {callback}, "state": {state}}.Encode()
	http.Redirect(w, r, destination.String(), http.StatusFound)
}

func (s *Server) brokerCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.BrokerEnabled() {
		s.respondOAuthError(w, 503, "统一登录服务尚未配置，请返回登录页使用令牌登录。", "login broker not configured")
		return
	}
	state := r.URL.Query().Get("state")
	cookie, err := r.Cookie("sinthmux_oauth_state")
	if err != nil || state == "" || cookie.Value != state {
		s.respondOAuthError(w, 400, "登录状态校验失败，请返回登录页重新发起。", "invalid login state")
		return
	}
	s.mu.Lock()
	item, ok := s.states[state]
	delete(s.states, state)
	s.mu.Unlock()
	if !ok || time.Now().After(item.Expires) {
		s.respondOAuthError(w, 400, "登录授权已过期，请返回登录页重试。", "expired login state")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "sinthmux_oauth_state", Path: "/api/v1/auth/github", MaxAge: -1, HttpOnly: true})
	code := r.URL.Query().Get("code")
	if len(code) < 32 || len(code) > 128 {
		s.respondOAuthError(w, 400, "登录授权码无效，请返回登录页重新尝试。", "invalid exchange code")
		return
	}
	body, _ := json.Marshal(map[string]string{"code": code})
	request, err := http.NewRequestWithContext(r.Context(), http.MethodPost, strings.TrimRight(s.OAuth.BrokerURL, "/")+"/exchange", bytes.NewReader(body))
	if err != nil {
		s.respondOAuthError(w, 500, "构造登录凭证交换请求失败，请返回登录页重试。", "login exchange failed")
		return
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		s.respondOAuthError(w, 502, "暂时无法连接统一登录服务，请返回登录页稍后重试。", "login broker unavailable")
		return
	}
	defer response.Body.Close()
	var exchanged struct {
		Ticket string `json:"ticket"`
	}
	if response.StatusCode != 200 || json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&exchanged) != nil {
		s.respondOAuthError(w, 502, "登录凭证交换失败，请返回登录页重新登录。", "login exchange failed")
		return
	}
	key, _ := base64.RawURLEncoding.DecodeString(s.OAuth.BrokerPublicKey)
	callback := strings.TrimRight(s.OAuth.PublicURL, "/") + "/api/v1/auth/github/broker/callback"
	ticket, err := VerifyBrokerTicket(ed25519.PublicKey(key), exchanged.Ticket, callback, state)
	if err != nil {
		s.respondOAuthError(w, 401, "登录票据校验失败，请返回登录页重新尝试。", "invalid login ticket")
		return
	}
	user, err := s.Store.GithubUser(r.Context(), ticket.GithubID, ticket.Login)
	if err != nil {
		s.respondOAuthError(w, 403, "当前账号已被禁用或无法加入，请联系管理员。", "user disabled")
		return
	}
	secret, _, err := s.Store.NewSession(r.Context(), user.ID, "")
	if err != nil {
		s.respondOAuthError(w, 500, "创建登录会话失败，请返回登录页重试。", "database error")
		return
	}
	s.setCookie(w, secret)
	s.Store.Audit(r.Context(), user.ID, "", user.ID, "auth.github_broker_login", "ok")
	http.Redirect(w, r, s.OAuth.PublicURL, http.StatusFound)
}
