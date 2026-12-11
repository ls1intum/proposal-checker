//go:build !devlogin

package auth

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// DevLoginCompiled reports whether this binary contains the dev login.
const DevLoginCompiled = false

// DevLogin is not available in release builds.
func (s *Service) DevLogin(c *gin.Context) {
	c.JSON(http.StatusNotFound, gin.H{"error": "Not found"})
}
