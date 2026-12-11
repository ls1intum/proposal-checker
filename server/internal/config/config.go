// Package config reads the server configuration from environment variables.
// The variable names are the same as in the former Next.js server, so existing
// deployments keep working.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds every setting the server needs at runtime.
type Config struct {
	Port        string
	MetricsPort string
	// MetricsToken protects the metrics endpoint. Empty disables the metrics listener.
	MetricsToken string
	WebDir       string

	DatabaseURL string

	AuthSecret      string
	AuthURL         string
	KeycloakID      string
	KeycloakSecret  string
	KeycloakIssuer  string
	DevMode         bool
	RoleMappingEnv  map[string]string // AUTH_ROLE_ADMIN etc. (raw values)
	SessionMaxAge   time.Duration
	UploadDir       string
	MaxPDFSizeMB    int
	MaxPagesProp    int
	MaxPagesThesis  int
	RateLimitMax    int
	RateLimitWindow time.Duration
	RetentionDays   int

	// Env is the raw environment, used by the LLM provider configuration
	// (which reads provider-specific variables lazily, like the old server).
	Env map[string]string
}

// Load builds a Config from the process environment.
func Load() (*Config, error) {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i > 0 {
			env[kv[:i]] = kv[i+1:]
		}
	}
	get := func(k, def string) string {
		if v := strings.TrimSpace(env[k]); v != "" {
			return v
		}
		return def
	}

	c := &Config{
		Port:           get("PORT", "3000"),
		MetricsPort:    get("METRICS_PORT", "9090"),
		MetricsToken:   get("METRICS_TOKEN", ""),
		WebDir:         get("WEB_DIR", "./web"),
		DatabaseURL:    withSSL(get("DATABASE_URL", ""), get("DATABASE_SSL", "") == "true"),
		AuthSecret:     get("AUTH_SECRET", ""),
		AuthURL:        strings.TrimRight(get("AUTH_URL", ""), "/"),
		KeycloakID:     get("AUTH_KEYCLOAK_ID", ""),
		KeycloakSecret: get("AUTH_KEYCLOAK_SECRET", ""),
		KeycloakIssuer: get("AUTH_KEYCLOAK_ISSUER", ""),
		DevMode:        get("AUTH_DEV_MODE", "") == "true",
		RoleMappingEnv: map[string]string{
			"admin":   env["AUTH_ROLE_ADMIN"],
			"phd":     env["AUTH_ROLE_PHD"],
			"student": env["AUTH_ROLE_STUDENT"],
		},
		SessionMaxAge:   8 * time.Hour,
		UploadDir:       get("UPLOAD_DIR", "/tmp/proposal-checker-uploads"),
		MaxPDFSizeMB:    intOr(env["MAX_PDF_SIZE_MB"], 10),
		MaxPagesProp:    intOr(env["MAX_PDF_PAGES"], 20),
		MaxPagesThesis:  intOr(env["MAX_PDF_PAGES_THESIS"], 100),
		RateLimitMax:    positiveIntOr(env["RATE_LIMIT_MAX"], 10),
		RateLimitWindow: time.Duration(positiveIntOr(env["RATE_LIMIT_WINDOW_MS"], 60*60*1000)) * time.Millisecond,
		RetentionDays:   positiveIntOr(env["RETENTION_DAYS"], 365),
		Env:             env,
	}

	if c.AuthSecret == "" {
		return nil, fmt.Errorf("AUTH_SECRET is required")
	}
	if len(c.AuthSecret) < 32 {
		return nil, fmt.Errorf("AUTH_SECRET must be at least 32 characters")
	}
	if c.DevMode && c.AuthURL != "" {
		u, err := url.Parse(c.AuthURL)
		if err == nil && u.Scheme == "https" && u.Hostname() != "localhost" {
			return nil, fmt.Errorf("AUTH_DEV_MODE must not be enabled on a public HTTPS deployment")
		}
	}
	if !c.DevMode && (c.KeycloakID == "" || c.KeycloakSecret == "" || c.KeycloakIssuer == "") {
		return nil, fmt.Errorf("AUTH_KEYCLOAK_ID, AUTH_KEYCLOAK_SECRET and AUTH_KEYCLOAK_ISSUER are required")
	}
	// The login callback URL and the cookie Secure flag come from AUTH_URL, so
	// request headers (Host, X-Forwarded-*) never decide them in production.
	if !c.DevMode && c.AuthURL == "" {
		return nil, fmt.Errorf("AUTH_URL is required (for example https://proposal.example.org)")
	}
	return c, nil
}

// parseInt mirrors JavaScript parseInt(x, 10) for the simple cases the old
// server relied on: leading digits are read, anything else falls back.
func intOr(raw string, def int) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def
	}
	end := 0
	for end < len(raw) && (raw[end] >= '0' && raw[end] <= '9' || (end == 0 && raw[end] == '-')) {
		end++
	}
	n, err := strconv.Atoi(raw[:end])
	if err != nil {
		return def
	}
	return n
}

func positiveIntOr(raw string, def int) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// withSSL keeps the former DATABASE_SSL=true meaning (TLS with certificate and
// host check) by adding sslmode=verify-full when the URL sets no sslmode.
func withSSL(dbURL string, ssl bool) string {
	if !ssl || dbURL == "" || strings.Contains(dbURL, "sslmode=") {
		return dbURL
	}
	sep := "?"
	if strings.Contains(dbURL, "?") {
		sep = "&"
	}
	return dbURL + sep + "sslmode=verify-full"
}
