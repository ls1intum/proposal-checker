//go:build devlogin

package auth

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// DevLoginCompiled reports whether this binary contains the dev login.
// Release images are built without the devlogin tag.
const DevLoginCompiled = true

// DevLogin creates a session for a fixed test user (AUTH_DEV_MODE only).
func (s *Service) DevLogin(c *gin.Context) {
	if !s.cfg.DevMode {
		c.JSON(http.StatusNotFound, gin.H{"error": "Not found"})
		return
	}
	u, ok := DevUsers[c.Query("user")]
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Unknown dev user"})
		return
	}
	role := u.Role
	if err := s.startSession(c, u.ID, u.Name, u.Email, &role, "", "", time.Now().Add(s.cfg.SessionMaxAge)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Could not create session"})
		return
	}
	c.Redirect(http.StatusFound, safeReturn(c.Query("callbackUrl")))
}

