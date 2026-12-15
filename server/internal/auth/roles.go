// Package auth implements the Keycloak OIDC login, the server-side sessions and
// the role checks. Behaviour follows the former next-auth setup (src/auth.ts,
// src/lib/auth/*), with the tokens now verified against the realm keys.
package auth

import (
	"log/slog"
	"strings"
)

// Roles in priority order (highest first).
const (
	RoleAdmin   = "admin"
	RolePhD     = "phd"
	RoleStudent = "student"
)

// AppRoles lists the roles, highest priority first.
var AppRoles = []string{RoleAdmin, RolePhD, RoleStudent}

// RoleLevel is the numeric hierarchy used by RequireRole.
var RoleLevel = map[string]int{RoleAdmin: 3, RolePhD: 2, RoleStudent: 1}

// IsRole reports whether r is a known app role.
func IsRole(r string) bool { _, ok := RoleLevel[r]; return ok }

// RoleMapping maps Keycloak role or group names to app roles. Configured via
// AUTH_ROLE_ADMIN, AUTH_ROLE_PHD and AUTH_ROLE_STUDENT (comma-separated);
// each defaults to the app role name. Higher-priority roles win collisions.
func RoleMapping(raw map[string]string) map[string]string {
	mapping := map[string]string{}
	for i := len(AppRoles) - 1; i >= 0; i-- { // lowest priority first
		role := AppRoles[i]
		v := raw[role]
		if strings.TrimSpace(v) == "" {
			v = role
		}
		var names []string
		for _, n := range strings.Split(v, ",") {
			if n = strings.TrimSpace(n); n != "" {
				names = append(names, n)
			}
		}
		if len(names) == 0 {
			slog.Warn("role mapping contains no valid names, falling back", "role", role)
			names = []string{role}
		}
		for _, n := range names {
			if prev, ok := mapping[n]; ok && prev != role {
				slog.Warn("role mapping collision, using higher-priority role", "keycloak_role", n, "role", role)
			}
			mapping[n] = role
		}
	}
	return mapping
}

// accessClaims is the part of a Keycloak access token used for roles.
type accessClaims struct {
	Azp            string                              `json:"azp"`
	Sub            string                              `json:"sub"`
	RealmAccess    struct{ Roles []string }            `json:"realm_access"`
	ResourceAccess map[string]struct{ Roles []string } `json:"resource_access"`
	Groups         []string                            `json:"groups"`
}

// extractRole returns the highest-priority app role found in the client
// roles, realm roles and groups of an access token, or "" if none matches.
func extractRole(c accessClaims, clientID string, mapping map[string]string) string {
	var all []string
	if clientID != "" {
		all = append(all, c.ResourceAccess[clientID].Roles...)
	}
	all = append(all, c.RealmAccess.Roles...)
	all = append(all, c.Groups...)
	have := map[string]bool{}
	for _, r := range all {
		have[r] = true
	}
	for _, appRole := range AppRoles {
		for kc, ar := range mapping {
			if ar == appRole && have[kc] {
				return appRole
			}
		}
	}
	return ""
}
