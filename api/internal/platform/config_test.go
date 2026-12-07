package platform

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestLoadConfigFromComposeDatabaseSettings(t *testing.T) {
	password := "p@ss:#/?%word"
	t.Setenv("DATABASE_URL", "")
	t.Setenv("POSTGRES_HOST", "db")
	t.Setenv("POSTGRES_PASSWORD", password)
	t.Setenv("ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	identities, err := json.Marshal([]Identity{{ID: "admin", Role: "admin", Token: strings.Repeat("x", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("API_IDENTITIES", string(identities))
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := url.Parse(cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := dsn.User.Password()
	if !ok || got != password || dsn.Host != "db" || dsn.Path != "/uptech" {
		t.Fatal("database password or endpoint did not round-trip")
	}
}

func TestProjectCanUseRepositoryCredentialFromEnvironmentConfig(t *testing.T) {
	a := testApp(t)
	a.Config.Users[0].Role = "admin"
	a.Config.GitHubRepositoryToken = "server-github-token"
	a.Config.GitLabRepositoryToken = "server-gitlab-token"
	tests := []struct{ id, provider, want string }{
		{"gh", `"github_repo":"acme/service"`, a.Config.GitHubRepositoryToken},
		{"gl", `"gitlab_id":42`, a.Config.GitLabRepositoryToken},
	}
	for _, tc := range tests {
		body := `{"id":"` + tc.id + `","name":"Test",` + tc.provider + `}`
		if w := call(a, "POST", "/api/projects", a.Config.Users[0].Token, body); w.Code != http.StatusCreated {
			t.Fatal(w.Code, w.Body.String())
		}
		s, err := a.Store.View(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		p := s.Projects[tc.id]
		if token, err := a.Config.repositoryToken(p); err != nil || token != tc.want || p.EncryptedToken != "" {
			t.Fatal("expected runtime credential from configuration")
		}
		p.EncryptedToken, err = a.Config.Encrypt("project-token")
		if err != nil {
			t.Fatal(err)
		}
		if token, err := a.Config.repositoryToken(p); err != nil || token != "project-token" {
			t.Fatal("expected project token override")
		}
	}
}
