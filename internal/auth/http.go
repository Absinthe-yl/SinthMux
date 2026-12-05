package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/sinthmux/sinthmux/internal/devicecert"
)

const cookieName = "sinthmux_session"

type OAuthConfig struct{ ClientID, ClientSecret, PublicURL, LANOrigin, AuthorizeURL, TokenURL, UserURL, BrokerURL, BrokerPublicKey string }
type OAuthState struct {
	Verifier string
	Expires  time.Time
}
type Server struct {
	Store           *Store
	OAuth           OAuthConfig
	OnDeviceRevoked func(string)
	Authority       *devicecert.Authority
	mu              sync.Mutex
	states          map[string]OAuthState
	attempts        map[string][]time.Time
	renewAttempts   map[string][]time.Time
	nonces          map[string]time.Time
	proxySecret     string // Set once at startup; never exposed to clients or logs.
}

type contextKey int

const (
	sessionKey     contextKey = 1
	deviceSpaceKey contextKey = 2
)

func NewServer(store *Store, oauth OAuthConfig) *Server {
	if oauth.AuthorizeURL == "" {
		oauth.AuthorizeURL = "https://github.com/login/oauth/authorize"
	}
	if oauth.TokenURL == "" {
		oauth.TokenURL = "https://github.com/login/oauth/access_token"
	}
	if oauth.UserURL == "" {
		oauth.UserURL = "https://api.github.com/user"
	}
	return &Server{Store: store, OAuth: oauth, states: map[string]OAuthState{}, attempts: map[string][]time.Time{}, renewAttempts: map[string][]time.Time{}, nonces: map[string]time.Time{}}
}
func (s *Server) BrokerEnabled() bool {
	key, err := base64.RawURLEncoding.DecodeString(s.OAuth.BrokerPublicKey)
	broker, urlErr := url.Parse(s.OAuth.BrokerURL)
	return err == nil && len(key) == ed25519.PublicKeySize && urlErr == nil && broker != nil && broker.Host != "" && broker.User == nil && broker.Path == "" && broker.RawQuery == "" && broker.Fragment == "" && (broker.Scheme == "https" || broker.Scheme == "http" && (broker.Hostname() == "localhost" || broker.Hostname() == "127.0.0.1"))
}
func (s *Server) GithubEnabled() bool {
	return s.BrokerEnabled() || (s.OAuth.ClientID != "" && s.OAuth.ClientSecret != "")
}
func FromContext(ctx context.Context) (Session, bool) {
	s, ok := ctx.Value(sessionKey).(Session)
	return s, ok
}

func DeviceSpaceFromContext(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(deviceSpaceKey).(string)
	return id, ok && id != ""
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func readBody(w http.ResponseWriter, r *http.Request, out any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(out) != nil || !errors.Is(decoder.Decode(&struct{}{}), io.EOF) {
		respond(w, 400, map[string]string{"error": "invalid JSON body"})
		return false
	}
	return true
}

func (s *Server) originAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if s.OAuth.LANOrigin != "" && origin == s.OAuth.LANOrigin {
		return true
	}
	public, err := url.Parse(s.OAuth.PublicURL)
	if err != nil {
		return false
	}
	parsed, err := url.Parse(origin)
	return err == nil && parsed.Scheme == public.Scheme && parsed.Host == public.Host
}

func (s *Server) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(cookieName)
		if err != nil {
			respond(w, 401, map[string]string{"error": "login required"})
			return
		}
		session, err := s.Store.Session(r.Context(), cookie.Value)
		if err != nil {
			respond(w, 401, map[string]string{"error": "login required"})
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if !s.originAllowed(r) || r.Header.Get("X-Sinthmux-CSRF") != session.CSRF {
				respond(w, 403, map[string]string{"error": "CSRF check failed"})
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey, session)))
	})
}

func (s *Server) Device(action string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := FromContext(r.Context())
		if !ok {
			respond(w, 401, map[string]string{"error": "login required"})
			return
		}
		spaceID, role, err := s.Store.DeviceRole(r.Context(), session.User.ID, chi.URLParam(r, "deviceId"))
		if err != nil {
			respond(w, 404, map[string]string{"error": "device not found"})
			return
		}
		if !Allowed(role, action) {
			respond(w, 403, map[string]string{"error": "permission denied"})
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), deviceSpaceKey, spaceID)))
	}
}

func (s *Server) Mount(r chi.Router) {
	r.Get("/api/v1/auth/github/start", s.githubStart)
	r.Get("/api/v1/auth/github/callback", s.githubCallback)
	r.Get("/api/v1/auth/github/broker/callback", s.brokerCallback)
	r.Post("/api/v1/auth/token", s.tokenLogin)
	r.Post("/api/v1/connectors/pair", s.redeemDevicePairing)
	r.Post("/api/v1/connectors/nonce", s.deviceNonce)
	r.Post("/api/v1/connectors/certificate", s.renewDeviceCertificate)
	r.Group(func(r chi.Router) {
		r.Use(s.Require)
		r.Get("/api/v1/auth/me", s.me)
		r.Post("/api/v1/auth/logout", s.logout)
		r.Get("/api/v1/auth/tokens", s.tokens)
		r.Post("/api/v1/auth/tokens", s.createToken)
		r.Delete("/api/v1/auth/tokens/{tokenId}", s.revokeToken)
		r.Get("/api/v1/spaces", s.spaces)
		r.Post("/api/v1/spaces", s.createSpace)
		r.Delete("/api/v1/spaces/{spaceId}", s.deleteSpace)
		r.Post("/api/v1/spaces/{spaceId}/members", s.addMember)
		r.Get("/api/v1/spaces/{spaceId}/members", s.members)
		r.Patch("/api/v1/spaces/{spaceId}/members/{userId}", s.changeMember)
		r.Delete("/api/v1/spaces/{spaceId}/members/{userId}", s.removeMember)
		r.Post("/api/v1/spaces/{spaceId}/devices", s.createDevice)
		r.Post("/api/v1/spaces/{spaceId}/device-pairings", s.createDevicePairing)
		r.Delete("/api/v1/spaces/{spaceId}/devices/{deviceId}", s.revokeDevice)
		r.Get("/api/v1/spaces/{spaceId}/audit", s.auditEvents)
	})
}

func (s *Server) setCookie(w http.ResponseWriter, value string) {
	public, _ := url.Parse(s.OAuth.PublicURL)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: value, Path: "/", HttpOnly: true, Secure: public != nil && public.Scheme == "https", SameSite: http.SameSiteLaxMode, MaxAge: 7 * 24 * 3600})
}

func (s *Server) clearCookie(w http.ResponseWriter) {
	public, _ := url.Parse(s.OAuth.PublicURL)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", HttpOnly: true, Secure: public != nil && public.Scheme == "https", SameSite: http.SameSiteLaxMode, MaxAge: -1})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	session, _ := FromContext(r.Context())
	spaces, err := s.Store.Spaces(r.Context(), session.User.ID)
	if err != nil {
		respond(w, 500, map[string]string{"error": "database error"})
		return
	}
	respond(w, 200, map[string]any{"user": session.User, "spaces": spaces, "csrf": session.CSRF})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	session, _ := FromContext(r.Context())
	_ = s.Store.RevokeSession(r.Context(), session.IDHash)
	s.Store.Audit(r.Context(), session.User.ID, "", session.User.ID, "auth.logout", "ok")
	s.clearCookie(w)
	w.WriteHeader(204)
}

func (s *Server) rateLimit(key string) bool {
	return s.rateLimitBucket(s.attempts, key)
}

func (s *Server) rateLimitRenew(deviceID string) bool {
	return s.rateLimitBucket(s.renewAttempts, "renew:"+deviceID)
}

func (s *Server) rateLimitBucket(bucket map[string][]time.Time, key string) bool {
	// Only a remote address is reduced to its IP; keys such as "renew:<id>"
	// would otherwise split into one bucket shared by every device.
	if host, _, err := net.SplitHostPort(key); err == nil && net.ParseIP(host) != nil {
		key = host
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if len(bucket) > 10000 {
		for address, times := range bucket {
			if len(times) == 0 || now.Sub(times[len(times)-1]) > time.Minute {
				delete(bucket, address)
			}
		}
		if len(bucket) > 10000 && bucket[key] == nil {
			return false
		}
	}
	recent := bucket[key][:0]
	for _, attempt := range bucket[key] {
		if now.Sub(attempt) < time.Minute {
			recent = append(recent, attempt)
		}
	}
	if len(recent) >= 10 {
		bucket[key] = recent
		return false
	}
	bucket[key] = append(recent, now)
	return true
}

func (s *Server) tokenLogin(w http.ResponseWriter, r *http.Request) {
	if !s.originAllowed(r) {
		respond(w, 403, map[string]string{"error": "origin denied"})
		return
	}
	if !s.rateLimit(s.clientAddress(r)) {
		respond(w, 429, map[string]string{"error": "too many attempts"})
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	if !readBody(w, r, &body) {
		return
	}
	user, tokenID, err := s.Store.TokenUser(r.Context(), body.Token)
	if err != nil {
		s.Store.Audit(r.Context(), "", "", r.RemoteAddr, "auth.token_login", "denied")
		respond(w, 401, map[string]string{"error": "invalid login token"})
		return
	}
	secret, _, err := s.Store.NewSession(r.Context(), user.ID, tokenID)
	if err != nil {
		respond(w, 500, map[string]string{"error": "database error"})
		return
	}
	s.setCookie(w, secret)
	s.Store.Audit(r.Context(), user.ID, "", user.ID, "auth.token_login", "ok")
	respond(w, 200, map[string]any{"user": user})
}

func (s *Server) tokens(w http.ResponseWriter, r *http.Request) {
	session, _ := FromContext(r.Context())
	items, err := s.Store.Tokens(r.Context(), session.User.ID)
	if err != nil {
		respond(w, 500, map[string]string{"error": "database error"})
		return
	}
	respond(w, 200, map[string]any{"tokens": items})
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !readBody(w, r, &body) {
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if len(body.Name) < 1 || len(body.Name) > 80 {
		respond(w, 400, map[string]string{"error": "invalid name"})
		return
	}
	session, _ := FromContext(r.Context())
	token, err := s.Store.NewToken(r.Context(), session.User.ID, body.Name, 90*24*time.Hour)
	if err != nil {
		respond(w, 500, map[string]string{"error": "database error"})
		return
	}
	s.Store.Audit(r.Context(), session.User.ID, "", session.User.ID, "auth.token_create", "ok")
	respond(w, 201, map[string]string{"token": token})
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) {
	session, _ := FromContext(r.Context())
	err := s.Store.RevokeToken(r.Context(), session.User.ID, chi.URLParam(r, "tokenId"))
	if err != nil {
		respond(w, 404, map[string]string{"error": "token not found"})
		return
	}
	s.Store.Audit(r.Context(), session.User.ID, "", chi.URLParam(r, "tokenId"), "auth.token_revoke", "ok")
	w.WriteHeader(204)
}

func (s *Server) spaces(w http.ResponseWriter, r *http.Request) {
	session, _ := FromContext(r.Context())
	items, err := s.Store.Spaces(r.Context(), session.User.ID)
	if err != nil {
		respond(w, 500, map[string]string{"error": "database error"})
		return
	}
	respond(w, 200, map[string]any{"spaces": items})
}

func (s *Server) createSpace(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !readBody(w, r, &body) {
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if len(body.Name) < 1 || len(body.Name) > 80 {
		respond(w, 400, map[string]string{"error": "invalid name"})
		return
	}
	session, _ := FromContext(r.Context())
	space, err := s.Store.CreateSpace(r.Context(), session.User.ID, body.Name)
	if err != nil {
		respond(w, 500, map[string]string{"error": "database error"})
		return
	}
	s.Store.Audit(r.Context(), session.User.ID, space.ID, space.ID, "space.create", "ok")
	respond(w, 201, space)
}

func (s *Server) deleteSpace(w http.ResponseWriter, r *http.Request) {
	session, _ := FromContext(r.Context())
	spaceID := chi.URLParam(r, "spaceId")
	role, err := s.Store.Role(r.Context(), session.User.ID, spaceID)
	if err != nil {
		respond(w, 404, map[string]string{"error": "space not found"})
		return
	}
	if !Allowed(role, "space") {
		respond(w, 403, map[string]string{"error": "only the space owner can delete it"})
		return
	}
	devices, err := s.Store.DeleteSpace(r.Context(), spaceID)
	if errors.Is(err, ErrPersonalSpace) {
		respond(w, 409, map[string]string{"error": "personal space cannot be deleted"})
		return
	}
	if err != nil {
		respond(w, 404, map[string]string{"error": "space not found"})
		return
	}
	for _, id := range devices {
		if s.OnDeviceRevoked != nil {
			s.OnDeviceRevoked(id)
		}
	}
	s.Store.Audit(r.Context(), session.User.ID, "", spaceID, "space.delete", fmt.Sprintf("ok devices=%d", len(devices)))
	w.WriteHeader(204)
}

func (s *Server) auditEvents(w http.ResponseWriter, r *http.Request) {
	session, _ := FromContext(r.Context())
	spaceID := chi.URLParam(r, "spaceId")
	role, err := s.Store.Role(r.Context(), session.User.ID, spaceID)
	if err != nil {
		respond(w, 404, map[string]string{"error": "space not found"})
		return
	}
	if !Allowed(role, "audit") {
		respond(w, 403, map[string]string{"error": "permission denied"})
		return
	}
	items, err := s.Store.AuditEvents(r.Context(), spaceID)
	if err != nil {
		respond(w, 500, map[string]string{"error": "database error"})
		return
	}
	respond(w, 200, map[string]any{"events": items})
}

func (s *Server) addMember(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     string `json:"name"`
		Role     string `json:"role"`
		GithubID int64  `json:"githubId"`
	}
	if !readBody(w, r, &body) {
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if body.GithubID < 0 || (body.GithubID == 0 && (len(body.Name) < 1 || len(body.Name) > 80)) || body.Role == "owner" || !Allowed(body.Role, "list") {
		respond(w, 400, map[string]string{"error": "invalid member"})
		return
	}
	session, _ := FromContext(r.Context())
	spaceID := chi.URLParam(r, "spaceId")
	role, err := s.Store.Role(r.Context(), session.User.ID, spaceID)
	if err != nil {
		respond(w, 404, map[string]string{"error": "space not found"})
		return
	}
	if !Allowed(role, "member") {
		respond(w, 403, map[string]string{"error": "permission denied"})
		return
	}
	var user User
	if body.GithubID > 0 {
		user, err = s.Store.AddGithubMember(r.Context(), spaceID, body.GithubID, body.Role)
	} else {
		user, err = s.Store.AddMember(r.Context(), spaceID, body.Name, body.Role)
	}
	if err != nil {
		respond(w, 400, map[string]string{"error": "could not create member"})
		return
	}
	s.Store.Audit(r.Context(), session.User.ID, spaceID, user.ID, "member.create", "ok")
	if body.GithubID > 0 {
		respond(w, 201, map[string]any{"user": user})
		return
	}
	token, err := s.Store.NewToken(r.Context(), user.ID, "初始登录令牌", 7*24*time.Hour)
	if err != nil {
		respond(w, 500, map[string]string{"error": "database error"})
		return
	}
	respond(w, 201, map[string]any{"user": user, "token": token})
}

func (s *Server) members(w http.ResponseWriter, r *http.Request) {
	session, _ := FromContext(r.Context())
	spaceID := chi.URLParam(r, "spaceId")
	if _, err := s.Store.Role(r.Context(), session.User.ID, spaceID); err != nil {
		respond(w, 404, map[string]string{"error": "space not found"})
		return
	}
	items, err := s.Store.Members(r.Context(), spaceID)
	if err != nil {
		respond(w, 500, map[string]string{"error": "database error"})
		return
	}
	respond(w, 200, map[string]any{"members": items})
}

func (s *Server) changeMember(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Role string `json:"role"`
	}
	if !readBody(w, r, &body) {
		return
	}
	session, _ := FromContext(r.Context())
	spaceID := chi.URLParam(r, "spaceId")
	role, err := s.Store.Role(r.Context(), session.User.ID, spaceID)
	if err != nil {
		respond(w, 404, map[string]string{"error": "space not found"})
		return
	}
	if !Allowed(role, "member") {
		respond(w, 403, map[string]string{"error": "permission denied"})
		return
	}
	userID := chi.URLParam(r, "userId")
	if err := s.Store.ChangeMemberRole(r.Context(), spaceID, userID, body.Role); err != nil {
		respond(w, 400, map[string]string{"error": "role change denied"})
		return
	}
	s.Store.Audit(r.Context(), session.User.ID, spaceID, userID, "member.role", "ok")
	w.WriteHeader(204)
}

func (s *Server) removeMember(w http.ResponseWriter, r *http.Request) {
	session, _ := FromContext(r.Context())
	spaceID := chi.URLParam(r, "spaceId")
	role, err := s.Store.Role(r.Context(), session.User.ID, spaceID)
	if err != nil {
		respond(w, 404, map[string]string{"error": "space not found"})
		return
	}
	if !Allowed(role, "member") {
		respond(w, 403, map[string]string{"error": "permission denied"})
		return
	}
	userID := chi.URLParam(r, "userId")
	if err := s.Store.RemoveMember(r.Context(), spaceID, userID); err != nil {
		respond(w, 400, map[string]string{"error": "member removal denied"})
		return
	}
	s.Store.Audit(r.Context(), session.User.ID, spaceID, userID, "member.remove", "ok")
	w.WriteHeader(204)
}

func (s *Server) revokeDevice(w http.ResponseWriter, r *http.Request) {
	session, _ := FromContext(r.Context())
	spaceID := chi.URLParam(r, "spaceId")
	role, err := s.Store.Role(r.Context(), session.User.ID, spaceID)
	if err != nil {
		respond(w, 404, map[string]string{"error": "space not found"})
		return
	}
	if !Allowed(role, "device") {
		respond(w, 403, map[string]string{"error": "permission denied"})
		return
	}
	deviceID := chi.URLParam(r, "deviceId")
	if err := s.Store.RevokeDevice(r.Context(), spaceID, deviceID); err != nil {
		respond(w, 404, map[string]string{"error": "device not found"})
		return
	}
	if s.OnDeviceRevoked != nil {
		s.OnDeviceRevoked(deviceID)
	}
	s.Store.Audit(r.Context(), session.User.ID, spaceID, deviceID, "device.revoke", "ok")
	w.WriteHeader(204)
}

func (s *Server) createDevice(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !readBody(w, r, &body) {
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if len(body.Name) < 1 || len(body.Name) > 80 {
		respond(w, 400, map[string]string{"error": "invalid name"})
		return
	}
	session, _ := FromContext(r.Context())
	spaceID := chi.URLParam(r, "spaceId")
	role, err := s.Store.Role(r.Context(), session.User.ID, spaceID)
	if err != nil {
		respond(w, 404, map[string]string{"error": "space not found"})
		return
	}
	if !Allowed(role, "device") {
		respond(w, 403, map[string]string{"error": "permission denied"})
		return
	}
	device, token, err := s.Store.NewDevice(r.Context(), spaceID, body.Name)
	if err != nil {
		respond(w, 500, map[string]string{"error": "database error"})
		return
	}
	s.Store.Audit(r.Context(), session.User.ID, spaceID, device.ID, "device.create", "ok")
	respond(w, 201, map[string]any{"device": device, "token": token})
}

func (s *Server) createDevicePairing(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !readBody(w, r, &body) {
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if len(body.Name) < 1 || len(body.Name) > 80 {
		respond(w, 400, map[string]string{"error": "invalid name"})
		return
	}
	session, _ := FromContext(r.Context())
	spaceID := chi.URLParam(r, "spaceId")
	role, err := s.Store.Role(r.Context(), session.User.ID, spaceID)
	if err != nil {
		respond(w, 404, map[string]string{"error": "space not found"})
		return
	}
	if !Allowed(role, "device") {
		respond(w, 403, map[string]string{"error": "permission denied"})
		return
	}
	if !s.rateLimit("pair-issue:" + session.User.ID) {
		respond(w, 429, map[string]string{"error": "too many pairing requests"})
		return
	}
	code, expires, err := s.Store.NewDevicePairing(r.Context(), spaceID, session.User.ID, body.Name)
	if err != nil {
		respond(w, 500, map[string]string{"error": "database error"})
		return
	}
	s.Store.Audit(r.Context(), session.User.ID, spaceID, body.Name, "device.pairing.create", "ok")
	w.Header().Set("Cache-Control", "no-store")
	respond(w, 201, map[string]any{"code": code, "expiresAt": expires, "hubUrl": strings.TrimRight(s.OAuth.PublicURL, "/")})
}

func (s *Server) redeemDevicePairing(w http.ResponseWriter, r *http.Request) {
	if !s.rateLimit(s.clientAddress(r)) {
		respond(w, 429, map[string]string{"error": "too many attempts"})
		return
	}
	var body struct {
		Code string `json:"code"`
		CSR  string `json:"csr,omitempty"`
	}
	if !readBody(w, r, &body) {
		return
	}
	var keyHash []byte
	var public *ecdsa.PublicKey
	if body.CSR != "" {
		var err error
		if public, err = csrKey(body.CSR); err != nil || s.Authority == nil {
			respond(w, 400, map[string]string{"error": "invalid certificate request"})
			return
		}
		keyHash = devicecert.KeyHash(public)
	}
	device, token, err := s.Store.RedeemDevicePairing(r.Context(), body.Code, keyHash)
	if err != nil {
		if errors.Is(err, ErrDenied) {
			respond(w, 401, map[string]string{"error": "invalid or expired pairing code"})
		} else {
			respond(w, 500, map[string]string{"error": "database error"})
		}
		return
	}
	hubURL, err := url.Parse(s.OAuth.PublicURL)
	if err != nil {
		respond(w, 500, map[string]string{"error": "invalid public URL"})
		return
	}
	if hubURL.Scheme == "https" {
		hubURL.Scheme = "wss"
	} else {
		hubURL.Scheme = "ws"
	}
	hubURL.Path = "/ws/v1/connectors/connect"
	hubURL.RawQuery = ""
	result := map[string]string{"deviceId": device.ID, "hubUrl": hubURL.String(), "name": device.Name}
	if public != nil {
		certificate, err := s.Authority.Issue(public, device.SpaceID, device.ID, time.Now())
		if err != nil {
			respond(w, 500, map[string]string{"error": "certificate unavailable"})
			return
		}
		result["certificate"] = base64.RawURLEncoding.EncodeToString(certificate)
	} else {
		result["deviceToken"] = token
	}
	s.Store.Audit(r.Context(), "", device.SpaceID, device.ID, "device.pairing.redeem", "ok")
	w.Header().Set("Cache-Control", "no-store")
	respond(w, 201, result)
}

func (s *Server) githubStart(w http.ResponseWriter, r *http.Request) {
	if s.BrokerEnabled() {
		s.brokerStart(w, r)
		return
	}
	if s.OAuth.ClientID == "" || s.OAuth.ClientSecret == "" {
		s.respondOAuthError(w, 503, "当前服务尚未配置 GitHub 登录。", "GitHub login not configured")
		return
	}
	if !s.rateLimit(s.clientAddress(r)) {
		s.respondOAuthError(w, 429, "登录尝试过于频繁，请稍后再试。", "too many attempts")
		return
	}
	state, err := Random()
	if err != nil {
		s.respondOAuthError(w, 500, "服务器暂时无法生成安全状态，请稍后重试。", "randomness unavailable")
		return
	}
	verifier, err := Random()
	if err != nil {
		s.respondOAuthError(w, 500, "服务器暂时无法生成安全状态，请稍后重试。", "randomness unavailable")
		return
	}
	s.mu.Lock()
	for old, transaction := range s.states {
		if time.Now().After(transaction.Expires) {
			delete(s.states, old)
		}
	}
	if len(s.states) > 10000 {
		s.mu.Unlock()
		s.respondOAuthError(w, 429, "当前登录请求过多，请稍后再试。", "too many login attempts")
		return
	}
	s.states[state] = OAuthState{Verifier: verifier, Expires: time.Now().Add(10 * time.Minute)}
	s.mu.Unlock()
	public, _ := url.Parse(s.OAuth.PublicURL)
	http.SetCookie(w, &http.Cookie{Name: "sinthmux_oauth_state", Value: state, Path: "/api/v1/auth/github", HttpOnly: true, Secure: public != nil && public.Scheme == "https", SameSite: http.SameSiteLaxMode, MaxAge: 600})
	challenge := sha256.Sum256([]byte(verifier))
	values := url.Values{"client_id": {s.OAuth.ClientID}, "redirect_uri": {strings.TrimRight(s.OAuth.PublicURL, "/") + "/api/v1/auth/github/callback"}, "state": {state}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"}}
	http.Redirect(w, r, s.OAuth.AuthorizeURL+"?"+values.Encode(), http.StatusFound)
}

func (s *Server) githubCallback(w http.ResponseWriter, r *http.Request) {
	if s.BrokerEnabled() {
		s.respondOAuthError(w, 404, "当前实例已启用统一登录服务，请从登录页重新发起。", "direct GitHub login disabled")
		return
	}
	state := r.URL.Query().Get("state")
	cookie, err := r.Cookie("sinthmux_oauth_state")
	if err != nil || state == "" || cookie.Value != state {
		s.respondOAuthError(w, 400, "登录状态校验失败，请返回登录页重新尝试。", "invalid OAuth state")
		return
	}
	s.mu.Lock()
	transaction, ok := s.states[state]
	delete(s.states, state)
	s.mu.Unlock()
	if !ok || time.Now().After(transaction.Expires) {
		s.respondOAuthError(w, 400, "登录授权已过期，请返回登录页重试。", "expired OAuth state")
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		s.respondOAuthError(w, 400, "未收到 GitHub 授权码，请返回登录页重试。", "missing OAuth code")
		return
	}
	values := url.Values{"client_id": {s.OAuth.ClientID}, "client_secret": {s.OAuth.ClientSecret}, "code": {code}, "redirect_uri": {strings.TrimRight(s.OAuth.PublicURL, "/") + "/api/v1/auth/github/callback"}, "code_verifier": {transaction.Verifier}}
	// GitHub routes are periodically unreachable from mainland-hosted hubs,
	// usually recovering within seconds, so each call retries within a bound.
	githubCtx, cancelGitHub := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancelGitHub()
	if _, err := http.NewRequestWithContext(githubCtx, "POST", s.OAuth.TokenURL, strings.NewReader("")); err != nil {
		s.respondOAuthError(w, 500, "构造 GitHub 授权请求失败，请返回登录页重试。", "OAuth request failed")
		return
	}
	client := &http.Client{Timeout: 10 * time.Second}
	// The authorization code is single-use; a retry only helps when an attempt
	// failed before GitHub saw it, which is the common blocked-route case.
	response, err := doWithRetry(githubCtx, client, func(ctx context.Context) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, "POST", s.OAuth.TokenURL, strings.NewReader(values.Encode()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
		return req, nil
	})
	if err != nil {
		s.respondOAuthError(w, 502, "暂时无法连接 GitHub，请返回登录页稍后重试。", "GitHub unavailable")
		return
	}
	defer response.Body.Close()
	var exchange struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if response.StatusCode != 200 || json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&exchange) != nil || exchange.AccessToken == "" {
		s.respondOAuthError(w, 502, "GitHub 授权验证失败，请返回登录页重新登录。", "GitHub authorization failed")
		return
	}
	if _, err := http.NewRequestWithContext(githubCtx, "GET", s.OAuth.UserURL, nil); err != nil {
		s.respondOAuthError(w, 500, "构造 GitHub 用户信息请求失败，请返回登录页重试。", "GitHub request failed")
		return
	}
	profile, err := doWithRetry(githubCtx, client, func(ctx context.Context) (*http.Request, error) {
		request, err := http.NewRequestWithContext(ctx, "GET", s.OAuth.UserURL, nil)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Authorization", "Bearer "+exchange.AccessToken)
		request.Header.Set("Accept", "application/vnd.github+json")
		return request, nil
	})
	if err != nil {
		s.respondOAuthError(w, 502, "暂时无法读取 GitHub 账号信息，请返回登录页稍后重试。", "GitHub unavailable")
		return
	}
	defer profile.Body.Close()
	var info struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	}
	if profile.StatusCode != 200 || json.NewDecoder(io.LimitReader(profile.Body, 4096)).Decode(&info) != nil || info.ID <= 0 {
		s.respondOAuthError(w, 502, "读取 GitHub 账号资料失败，请返回登录页重试。", "GitHub profile failed")
		return
	}
	user, err := s.Store.GithubUser(r.Context(), info.ID, info.Login)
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
	s.Store.Audit(r.Context(), user.ID, "", user.ID, "auth.github_login", "ok")
	http.Redirect(w, r, s.OAuth.PublicURL, http.StatusFound)
}

func (s *Server) oauthHomeURL() string {
	trimmed := strings.TrimRight(s.OAuth.PublicURL, "/")
	if trimmed == "" {
		return "/"
	}
	return trimmed + "/"
}

func (s *Server) respondOAuthError(w http.ResponseWriter, status int, message, detail string) {
	home := html.EscapeString(s.oauthHomeURL())
	safeMsg := html.EscapeString(message)
	safeDetail := html.EscapeString(detail)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>GitHub 登录未完成 · SinthMux</title><style>body{margin:0;min-height:100vh;display:grid;place-items:center;padding:24px;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;background:#f2f5f2;color:#14221b}main{width:min(420px,100%%);padding:28px 24px;border-radius:16px;background:#fff;border:1px solid rgba(24,52,38,.12);box-shadow:0 16px 48px rgba(0,0,0,.08);text-align:center}h1{margin:0 0 10px;font-size:20px}p{margin:0 0 14px;color:#526359;font-size:14px;line-height:1.6}code{display:inline-block;margin-bottom:20px;padding:4px 8px;border-radius:6px;background:#f4f7f5;color:#c93b42;font-size:12px}.actions{display:flex;gap:10px;justify-content:center;flex-wrap:wrap}a{display:inline-flex;align-items:center;justify-content:center;min-height:38px;padding:0 16px;border-radius:8px;text-decoration:none;font-size:13px;font-weight:600}.primary{background:#1d7a59;color:#fff}.secondary{border:1px solid rgba(24,52,38,.18);color:#14221b;background:#fff}@media (prefers-color-scheme:dark){body{background:#0c1210;color:#eef5f0}main{background:#151e1a;border-color:rgba(210,238,222,.12)}p{color:#98ab9f}code{background:#1b2722;color:#ff9a9e}.primary{background:#6ce0a6;color:#0c1210}.secondary{border-color:rgba(210,238,222,.18);color:#eef5f0;background:#1b2722}}</style></head><body><main><h1>GitHub 登录未完成</h1><p>%s</p><code>%s</code><div class="actions"><a class="primary" href="%s">返回登录页</a><a class="secondary" href="/api/v1/auth/github/start">重试 GitHub 登录</a></div></main></body></html>`, safeMsg, safeDetail, home)
}

// doWithRetry runs a GitHub call up to three times, backing off between
// transport errors. The build callback issues a fresh request per attempt so
// bodies and headers stay intact, and ctx caps the total wait.
func doWithRetry(ctx context.Context, client *http.Client, build func(context.Context) (*http.Request, error)) (*http.Response, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 400 * time.Millisecond):
			}
		}
		request, err := build(ctx)
		if err != nil {
			return nil, err
		}
		response, err := client.Do(request)
		if err == nil {
			return response, nil
		}
		lastErr = err
	}
	return nil, lastErr
}
