package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/gin-gonic/gin"
	"github.com/ls1intum/proposal-checker/server/internal/config"
	"github.com/ls1intum/proposal-checker/server/internal/db"
	"golang.org/x/oauth2"
)

const (
	sessionCookie = "pc_session"
	attemptCookie = "pc_login"
	callbackPath  = "/api/auth/callback/keycloak"
)

// User is the authenticated user of a request.
type User struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

// Session is the result of authenticating a request.
type Session struct {
	User      User
	idHash    string
	IDToken   string
	ExpiresAt time.Time
}

// DevUsers are the fixed local test accounts (AUTH_DEV_MODE only).
var DevUsers = map[string]db.DevUser{
	"admin":    {ID: "dev-admin-00000000-0000-0000-0000-000000000001", Name: "Dev Admin", Email: "admin@test.local", Role: "admin"},
	"phd":      {ID: "dev-phd-00000000-0000-0000-0000-000000000002", Name: "Dr. Supervisor", Email: "phd@test.local", Role: "phd"},
	"student1": {ID: "dev-student-00000000-0000-0000-0000-000000000003", Name: "Alice Student", Email: "alice@test.local", Role: "student"},
	"student2": {ID: "dev-student-00000000-0000-0000-0000-000000000004", Name: "Bob Student", Email: "bob@test.local", Role: "student"},
	"phd2":     {ID: "dev-phd-00000000-0000-0000-0000-000000000005", Name: "Prof. Reviewer", Email: "phd2@test.local", Role: "phd"},
}

// Service handles login, logout and session lookup.
type Service struct {
	cfg     *config.Config
	db      *db.DB
	tokens  *sealer
	cookies *sealer
	mapping map[string]string

	mu       sync.Mutex
	provider *oidc.Provider
	locks    sync.Map // id hash -> *sync.Mutex (refresh serialization)
}

// NewService creates the auth service. OIDC discovery runs lazily so the
// server can start while Keycloak is unreachable.
func NewService(cfg *config.Config, d *db.DB) (*Service, error) {
	t, err := newSealer(cfg.AuthSecret, "token encryption v1")
	if err != nil {
		return nil, err
	}
	c, err := newSealer(cfg.AuthSecret, "login cookie v1")
	if err != nil {
		return nil, err
	}
	return &Service{cfg: cfg, db: d, tokens: t, cookies: c, mapping: RoleMapping(cfg.RoleMappingEnv)}, nil
}

func (s *Service) oidcProvider(ctx context.Context) (*oidc.Provider, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.provider != nil {
		return s.provider, nil
	}
	p, err := oidc.NewProvider(ctx, s.cfg.KeycloakIssuer)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	s.provider = p
	return p, nil
}

// baseURL is AUTH_URL, or the request origin when AUTH_URL is unset
// (the former AUTH_TRUST_HOST behaviour).
func (s *Service) baseURL(r *http.Request) string {
	if s.cfg.AuthURL != "" {
		return s.cfg.AuthURL
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	return scheme + "://" + host
}

func (s *Service) secureCookies(r *http.Request) bool {
	return strings.HasPrefix(s.baseURL(r), "https://")
}

func (s *Service) oauthConfig(r *http.Request, p *oidc.Provider) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     s.cfg.KeycloakID,
		ClientSecret: s.cfg.KeycloakSecret,
		Endpoint:     p.Endpoint(),
		RedirectURL:  s.baseURL(r) + callbackPath,
		Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
	}
}

type loginAttempt struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Return   string `json:"r"`
	Exp      int64  `json:"e"`
}

// safeReturn only allows same-site relative paths.
func safeReturn(p string) string {
	if p == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.Contains(p, "\\") {
		return "/"
	}
	// Browsers drop tabs and newlines in URLs, so "/\t/host" would become "//host".
	if strings.IndexFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return "/"
	}
	return p
}

// SignIn starts the Keycloak login (GET /api/auth/signin).
func (s *Service) SignIn(c *gin.Context) {
	if s.cfg.DevMode {
		c.Redirect(http.StatusFound, "/")
		return
	}
	p, err := s.oidcProvider(c.Request.Context())
	if err != nil {
		slog.Error("login unavailable", "error", err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Authentication service unavailable"})
		return
	}
	a := loginAttempt{State: randomToken(24), Nonce: randomToken(24), Verifier: oauth2.GenerateVerifier(),
		Return: safeReturn(c.Query("callbackUrl")), Exp: time.Now().Add(10 * time.Minute).Unix()}
	raw, _ := json.Marshal(a)
	http.SetCookie(c.Writer, &http.Cookie{Name: attemptCookie, Value: s.cookies.sealString(string(raw)), Path: "/api/auth",
		MaxAge: 600, HttpOnly: true, Secure: s.secureCookies(c.Request), SameSite: http.SameSiteLaxMode})
	u := s.oauthConfig(c.Request, p).AuthCodeURL(a.State, oidc.Nonce(a.Nonce), oauth2.S256ChallengeOption(a.Verifier))
	c.Redirect(http.StatusFound, u)
}

func (s *Service) failLogin(c *gin.Context, msg string, err error) {
	slog.Warn("login failed", "reason", msg, "error", err)
	c.Redirect(http.StatusFound, "/?error="+url.QueryEscape("LoginFailed"))
}

// Callback finishes the Keycloak login (GET /api/auth/callback/keycloak).
func (s *Service) Callback(c *gin.Context) {
	ctx := c.Request.Context()
	ck, err := c.Request.Cookie(attemptCookie)
	if err != nil {
		s.failLogin(c, "missing login attempt", err)
		return
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: attemptCookie, Value: "", Path: "/api/auth", MaxAge: -1, HttpOnly: true,
		Secure: s.secureCookies(c.Request), SameSite: http.SameSiteLaxMode})
	plain, err := s.cookies.openString(ck.Value)
	var a loginAttempt
	if err == nil {
		err = json.Unmarshal([]byte(plain), &a)
	}
	if err != nil || a.Exp < time.Now().Unix() || a.State == "" || c.Query("state") != a.State {
		s.failLogin(c, "state mismatch", err)
		return
	}
	if e := c.Query("error"); e != "" {
		s.failLogin(c, "keycloak error "+e, nil)
		return
	}
	p, err := s.oidcProvider(ctx)
	if err != nil {
		s.failLogin(c, "discovery", err)
		return
	}
	conf := s.oauthConfig(c.Request, p)
	tok, err := conf.Exchange(ctx, c.Query("code"), oauth2.VerifierOption(a.Verifier))
	if err != nil {
		s.failLogin(c, "code exchange", err)
		return
	}
	rawID, _ := tok.Extra("id_token").(string)
	idTok, err := p.Verifier(&oidc.Config{ClientID: s.cfg.KeycloakID}).Verify(ctx, rawID)
	if err != nil {
		s.failLogin(c, "id token", err)
		return
	}
	if idTok.Nonce != a.Nonce {
		s.failLogin(c, "nonce mismatch", nil)
		return
	}
	var profile struct {
		Sub   string `json:"sub"`
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if err := idTok.Claims(&profile); err != nil {
		s.failLogin(c, "id token claims", err)
		return
	}
	role, err := s.verifyAccessToken(ctx, p, tok.AccessToken, profile.Sub)
	if err != nil {
		s.failLogin(c, "access token", err)
		return
	}
	var rolePtr *string
	if role != "" {
		rolePtr = &role
	}
	if err := s.startSession(c, profile.Sub, profile.Name, profile.Email, rolePtr, rawID, tok.RefreshToken, tok.Expiry); err != nil {
		s.failLogin(c, "store session", err)
		return
	}
	c.Redirect(http.StatusFound, a.Return)
}

// verifyAccessToken checks signature, issuer and expiry against the realm keys,
// that the token was issued to this client (azp) for the same subject, and
// returns the app role.
func (s *Service) verifyAccessToken(ctx context.Context, p *oidc.Provider, raw, sub string) (string, error) {
	t, err := p.Verifier(&oidc.Config{SkipClientIDCheck: true}).Verify(ctx, raw)
	if err != nil {
		return "", err
	}
	var claims accessClaims
	if err := t.Claims(&claims); err != nil {
		return "", err
	}
	if claims.Azp != s.cfg.KeycloakID {
		return "", fmt.Errorf("access token issued to %q", claims.Azp)
	}
	if sub != "" && claims.Sub != sub {
		return "", errors.New("access token subject mismatch")
	}
	return extractRole(claims, s.cfg.KeycloakID, s.mapping), nil
}

func (s *Service) startSession(c *gin.Context, sub, name, email string, role *string, idToken, refreshToken string, accessExpiry time.Time) error {
	id := randomToken(32)
	now := time.Now()
	if accessExpiry.IsZero() {
		accessExpiry = now.Add(5 * time.Minute)
	}
	sess := db.AppSession{IDHash: hashID(id), UserID: sub, UserName: name, UserEmail: email, Role: role,
		AccessExpiresAt: accessExpiry, ExpiresAt: now.Add(s.cfg.SessionMaxAge)}
	if idToken != "" {
		sess.IDTokenEnc = s.tokens.seal([]byte(idToken))
	}
	if refreshToken != "" {
		sess.RefreshTokenEnc = s.tokens.seal([]byte(refreshToken))
	}
	if err := s.db.CreateAppSession(c.Request.Context(), sess); err != nil {
		return err
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: sessionCookie, Value: id, Path: "/", MaxAge: int(s.cfg.SessionMaxAge.Seconds()),
		HttpOnly: true, Secure: s.secureCookies(c.Request), SameSite: http.SameSiteLaxMode})
	return nil
}

// ErrSessionExpired means the refresh with Keycloak failed.
var ErrSessionExpired = errors.New("session expired")

// Lookup authenticates the request. It returns (nil, nil) when there is no session.
func (s *Service) Lookup(c *gin.Context) (*Session, error) {
	ck, err := c.Request.Cookie(sessionCookie)
	if err != nil || ck.Value == "" {
		return nil, nil
	}
	ctx := c.Request.Context()
	idHash := hashID(ck.Value)
	row, err := s.db.GetAppSession(ctx, idHash)
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Every Keycloak login stores an ID token; a session without one comes from
	// the dev login and is not valid when dev mode is off.
	if !s.cfg.DevMode && row.IDTokenEnc == nil {
		_ = s.db.DeleteAppSession(ctx, row.IDHash)
		return nil, nil
	}
	if time.Now().After(row.AccessExpiresAt) && !s.cfg.DevMode {
		row, err = s.refresh(ctx, row)
		if err != nil {
			return nil, err
		}
	}
	sess := &Session{idHash: row.IDHash, ExpiresAt: row.ExpiresAt,
		User: User{ID: row.UserID, Name: row.UserName, Email: row.UserEmail}}
	if row.Role != nil {
		sess.User.Role = *row.Role
	}
	if row.IDTokenEnc != nil {
		if b, err := s.tokens.open(row.IDTokenEnc); err == nil {
			sess.IDToken = string(b)
		}
	}
	return sess, nil
}

// refresh renews the Keycloak tokens. Concurrent requests of the same session
// wait for one refresh. On failure the session is deleted.
func (s *Service) refresh(ctx context.Context, row *db.AppSession) (*db.AppSession, error) {
	lk, _ := s.locks.LoadOrStore(row.IDHash, &sync.Mutex{})
	mu := lk.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	defer s.locks.Delete(row.IDHash)

	// Another request may have refreshed while we waited.
	fresh, err := s.db.GetAppSession(ctx, row.IDHash)
	if err != nil {
		return nil, ErrSessionExpired
	}
	if time.Now().Before(fresh.AccessExpiresAt) {
		return fresh, nil
	}
	fail := func(reason string, err error) (*db.AppSession, error) {
		slog.Warn("token refresh failed", "reason", reason, "error", err)
		_ = s.db.DeleteAppSession(ctx, row.IDHash)
		return nil, ErrSessionExpired
	}
	if fresh.RefreshTokenEnc == nil {
		return fail("no refresh token", nil)
	}
	rt, err := s.tokens.open(fresh.RefreshTokenEnc)
	if err != nil {
		return fail("decrypt", err)
	}
	p, err := s.oidcProvider(ctx)
	if err != nil {
		return nil, err // Keycloak unreachable: do not destroy the session
	}
	conf := &oauth2.Config{ClientID: s.cfg.KeycloakID, ClientSecret: s.cfg.KeycloakSecret, Endpoint: p.Endpoint()}
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tok, err := conf.TokenSource(tctx, &oauth2.Token{RefreshToken: string(rt), Expiry: time.Now().Add(-time.Minute)}).Token()
	if err != nil {
		return fail("refresh grant", err)
	}
	role, err := s.verifyAccessToken(ctx, p, tok.AccessToken, fresh.UserID)
	if err != nil {
		return fail("verify refreshed token", err)
	}
	var rolePtr *string
	if role != "" {
		rolePtr = &role
	}
	var idEnc, rtEnc []byte
	if v, _ := tok.Extra("id_token").(string); v != "" {
		idEnc = s.tokens.seal([]byte(v))
	}
	if tok.RefreshToken != "" {
		rtEnc = s.tokens.seal([]byte(tok.RefreshToken))
	}
	exp := tok.Expiry
	if exp.IsZero() {
		exp = time.Now().Add(5 * time.Minute)
	}
	if err := s.db.UpdateAppSessionTokens(ctx, fresh.IDHash, rolePtr, idEnc, rtEnc, exp); err != nil {
		return nil, err
	}
	fresh.Role, fresh.AccessExpiresAt = rolePtr, exp
	return fresh, nil
}

// SessionJSON returns the current user for the SPA (GET /api/auth/session).
func (s *Service) SessionJSON(c *gin.Context) {
	sess, err := s.Lookup(c)
	if err != nil || sess == nil {
		c.JSON(http.StatusOK, gin.H{})
		return
	}
	out := gin.H{"user": gin.H{"id": sess.User.ID, "name": sess.User.Name, "email": sess.User.Email, "role": nilIfEmpty(sess.User.Role)},
		"expires": sess.ExpiresAt.UTC().Format("2006-01-02T15:04:05.000Z")}
	if s.cfg.DevMode {
		out["devMode"] = true
	}
	c.JSON(http.StatusOK, out)
}

// Providers tells the SPA which login buttons to show (GET /api/auth/providers).
func (s *Service) Providers(c *gin.Context) {
	if s.cfg.DevMode {
		users := []gin.H{}
		for _, k := range []string{"admin", "phd", "student1", "student2", "phd2"} {
			u := DevUsers[k]
			users = append(users, gin.H{"key": k, "name": u.Name, "role": u.Role})
		}
		c.JSON(http.StatusOK, gin.H{"devMode": true, "devUsers": users})
		return
	}
	c.JSON(http.StatusOK, gin.H{"devMode": false})
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// FederatedSignOut ends the local session and the Keycloak SSO session
// (GET /api/auth/federated-signout).
func (s *Service) FederatedSignOut(c *gin.Context) {
	origin := s.baseURL(c.Request)
	// A link on another site must not end the user's sessions (logout CSRF).
	// Browsers send Sec-Fetch-Site; clients that do not send it are allowed.
	if site := c.GetHeader("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		c.Redirect(http.StatusFound, origin)
		return
	}
	redirect := origin
	var idToken string
	if sess, _ := s.Lookup(c); sess != nil {
		idToken = sess.IDToken
		_ = s.db.DeleteAppSession(c.Request.Context(), sess.idHash)
	} else if ck, err := c.Request.Cookie(sessionCookie); err == nil {
		_ = s.db.DeleteAppSession(c.Request.Context(), hashID(ck.Value))
	}
	if s.cfg.KeycloakIssuer != "" && !s.cfg.DevMode {
		u, err := url.Parse(strings.TrimRight(s.cfg.KeycloakIssuer, "/") + "/protocol/openid-connect/logout")
		if err == nil {
			q := u.Query()
			if idToken != "" {
				q.Set("id_token_hint", idToken)
			}
			q.Set("client_id", s.cfg.KeycloakID)
			q.Set("post_logout_redirect_uri", origin)
			u.RawQuery = q.Encode()
			redirect = u.String()
		}
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
		Secure: s.secureCookies(c.Request), SameSite: http.SameSiteLaxMode})
	c.Redirect(http.StatusFound, redirect)
}

// EndAllSessions removes every session of a user (account erasure).
func (s *Service) EndAllSessions(ctx context.Context, userID string) error {
	return s.db.DeleteAppSessionsForUser(ctx, userID)
}
