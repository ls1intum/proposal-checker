package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/ls1intum/proposal-checker/server/internal/config"
)

// A cross-site request must not end the session: no cookie is cleared and the
// browser goes back to the app.
func TestFederatedSignOutRefusesCrossSite(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Service{cfg: &config.Config{AuthURL: "https://app.example"}}
	for _, site := range []string{"cross-site", "same-site"} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/auth/federated-signout", nil)
		c.Request.Header.Set("Sec-Fetch-Site", site)
		c.Request.AddCookie(&http.Cookie{Name: sessionCookie, Value: "x"})
		s.FederatedSignOut(c)
		if w.Code != http.StatusFound || w.Header().Get("Location") != "https://app.example" {
			t.Fatalf("%s: got %d %q", site, w.Code, w.Header().Get("Location"))
		}
		if len(w.Result().Cookies()) != 0 {
			t.Fatalf("%s: session cookie was cleared", site)
		}
	}
}
