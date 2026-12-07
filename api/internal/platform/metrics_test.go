package platform

import (
	"net/http"
	"strings"
	"testing"
)

func TestMetricsCredentialIsScopedToScraping(t *testing.T) {
	a := testApp(t)
	a.Config.MetricsToken = strings.Repeat("m", 32)
	if w := call(a, "GET", "/metrics", a.Config.MetricsToken, ""); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `uptech_jobs{state="queued"} 0`) {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := call(a, "GET", "/api/state", a.Config.MetricsToken, ""); w.Code != http.StatusUnauthorized {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := call(a, "GET", "/metrics", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatal(w.Code, w.Body.String())
	}
	token := a.Config.Users[0].Token
	if w := call(a, "GET", "/metrics", token, ""); w.Code != http.StatusForbidden {
		t.Fatal(w.Code, w.Body.String())
	}
	a.Config.Users[0].Role = "admin"
	if w := call(a, "GET", "/metrics", token, ""); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
}
