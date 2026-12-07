package platform

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type Identity struct {
	ID           string   `json:"id"`
	Token        string   `json:"token"`
	Role         string   `json:"role"`
	Environments []string `json:"environments"`
}
type Config struct {
	DatabaseURL           string
	MetricsToken          string
	Key                   []byte
	Users                 []Identity
	GitLabURL             string
	GitLabRepositoryToken string
	GitHubAPIURL          string
	GitHubRepositoryToken string
	GitHubWebhookSecret   string
	WebhookToken          string
	OpenProjectURL        string
	OpenProjectToken      string
	AIURL                 string
	AIToken               string
	DockerNetwork         string
	SourceRoot            string
	CaddyURL              string
	CaddySocket           string
	Production            bool
	GitOpsDir             string
	GitOpsRemote          string
	GitOpsBranch          string
	GitOpsUsername        string
	GitOpsToken           string
	ArgoURL               string
	ArgoToken             string
	ArgoApp               string
}

func LoadConfig() (Config, error) {
	c := Config{GitHubRepositoryToken: os.Getenv("GITHUB_REPOSITORY_TOKEN"), GitLabRepositoryToken: os.Getenv("GITLAB_REPOSITORY_TOKEN"), GitHubAPIURL: os.Getenv("GITHUB_API_URL"), GitHubWebhookSecret: os.Getenv("GITHUB_WEBHOOK_SECRET"), DatabaseURL: os.Getenv("DATABASE_URL"), GitLabURL: os.Getenv("GITLAB_URL"),
		WebhookToken: os.Getenv("GITLAB_WEBHOOK_TOKEN"), OpenProjectURL: os.Getenv("OPENPROJECT_URL"),
		OpenProjectToken: os.Getenv("OPENPROJECT_TOKEN"), AIURL: os.Getenv("AI_SERVICE_URL"),
		AIToken: os.Getenv("AI_SERVICE_TOKEN"), DockerNetwork: os.Getenv("DOCKER_NETWORK"),
		SourceRoot: os.Getenv("SOURCE_ROOT"), CaddyURL: os.Getenv("CADDY_ADMIN_URL"), CaddySocket: os.Getenv("CADDY_ADMIN_SOCKET"), Production: os.Getenv("ENABLE_PRODUCTION") == "true",
		GitOpsUsername: os.Getenv("GITOPS_USERNAME"), GitOpsToken: os.Getenv("GITOPS_TOKEN"), GitOpsDir: os.Getenv("GITOPS_DIR"), GitOpsRemote: os.Getenv("GITOPS_REMOTE"), GitOpsBranch: os.Getenv("GITOPS_BRANCH"),
		ArgoURL: os.Getenv("ARGO_URL"), ArgoToken: os.Getenv("ARGO_TOKEN"), ArgoApp: os.Getenv("ARGO_APP"),
	}
	if path := os.Getenv("METRICS_TOKEN_FILE"); path != "" {
		token, err := os.ReadFile(path)
		c.MetricsToken = strings.TrimSpace(string(token))
		if err != nil || len(c.MetricsToken) < 32 {
			return c, errors.New("METRICS_TOKEN_FILE must contain a token of at least 32 characters")
		}
	}
	if c.DatabaseURL == "" {
		password, host := os.Getenv("POSTGRES_PASSWORD"), os.Getenv("POSTGRES_HOST")
		if password == "" || host == "" {
			return c, errors.New("set DATABASE_URL or POSTGRES_HOST and POSTGRES_PASSWORD")
		}
		c.DatabaseURL = (&url.URL{
			Scheme: "postgres", User: url.UserPassword("uptech", password),
			Host: host, Path: "/uptech", RawQuery: "sslmode=disable",
		}).String()
	}
	key, e := base64.StdEncoding.DecodeString(os.Getenv("ENCRYPTION_KEY"))
	if e != nil || len(key) != 32 {
		return c, errors.New("ENCRYPTION_KEY must be base64 encoded 32 bytes")
	}
	c.Key = key
	if e = json.Unmarshal([]byte(os.Getenv("API_IDENTITIES")), &c.Users); e != nil || len(c.Users) == 0 {
		return c, errors.New("API_IDENTITIES must be a nonempty JSON array")
	}
	ids := map[string]bool{}
	tokens := map[string]bool{}
	for _, u := range c.Users {
		if !slug.MatchString(u.ID) || len(u.Token) < 32 || ids[u.ID] || tokens[u.Token] || !(u.Role == "admin" || u.Role == "developer" || u.Role == "reviewer" || u.Role == "viewer") {
			return c, errors.New("invalid or duplicate API identity; use unique 32+ character tokens")
		}
		ids[u.ID] = true
		tokens[u.Token] = true
	}
	if c.GitLabURL == "" {
		c.GitLabURL = "https://gitlab.com"
	}
	if c.GitHubAPIURL == "" {
		c.GitHubAPIURL = "https://api.github.com"
	}
	for _, v := range []string{c.GitHubAPIURL, c.GitLabURL, c.OpenProjectURL, c.ArgoURL} {
		if v != "" {
			u, e := url.Parse(v)
			if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
				return c, errors.New("external integrations require configured HTTPS URLs without credentials/query")
			}
		}
	}
	if c.DockerNetwork == "" {
		c.DockerNetwork = "uptech"
	}
	if c.SourceRoot == "" {
		c.SourceRoot = "/workspace"
	}
	if c.GitOpsBranch == "" {
		c.GitOpsBranch = "main"
	}
	if c.GitOpsToken != "" {
		remote, err := url.Parse(c.GitOpsRemote)
		if err != nil || remote.Scheme != "https" || remote.Hostname() == "" || remote.User != nil ||
			remote.RawQuery != "" || remote.Fragment != "" || c.GitOpsUsername == "" {
			return c, errors.New("GITOPS_TOKEN requires GITOPS_USERNAME and a credential-free HTTPS GITOPS_REMOTE")
		}
	}
	return c, nil
}

func (c Config) defaultRepositoryToken(p Project) string {
	switch p.repositoryJob() {
	case "github":
		return c.GitHubRepositoryToken
	case "gitlab":
		return c.GitLabRepositoryToken
	default:
		return ""
	}
}

func (c Config) repositoryToken(p Project) (string, error) {
	if p.EncryptedToken != "" {
		return c.Decrypt(p.EncryptedToken)
	}
	if token := c.defaultRepositoryToken(p); token != "" {
		return token, nil
	}
	return "", errors.New("repository access token required")
}

func (c Config) Encrypt(value string) (string, error) {
	block, e := aes.NewCipher(c.Key)
	if e != nil {
		return "", e
	}
	a, e := cipher.NewGCM(block)
	if e != nil {
		return "", e
	}
	n := make([]byte, a.NonceSize())
	if _, e = rand.Read(n); e != nil {
		return "", e
	}
	return base64.StdEncoding.EncodeToString(a.Seal(n, n, []byte(value), []byte("uptech-gitlab-v1"))), nil
}
func (c Config) Decrypt(value string) (string, error) {
	b, e := base64.StdEncoding.DecodeString(value)
	if e != nil {
		return "", e
	}
	block, e := aes.NewCipher(c.Key)
	if e != nil {
		return "", e
	}
	a, e := cipher.NewGCM(block)
	if e != nil {
		return "", e
	}
	if len(b) < a.NonceSize() {
		return "", errors.New("invalid encrypted token")
	}
	p, e := a.Open(nil, b[:a.NonceSize()], b[a.NonceSize():], []byte("uptech-gitlab-v1"))
	return string(p), e
}
func (c Config) Authenticate(r *http.Request) (Identity, bool) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	for _, u := range c.Users {
		if subtle.ConstantTimeCompare([]byte(token), []byte(u.Token)) == 1 {
			return u, true
		}
	}
	return Identity{}, false
}
func (u Identity) Can(env string) bool {
	for _, v := range u.Environments {
		if v == env {
			return true
		}
	}
	return false
}
func client() *http.Client {
	return &http.Client{Timeout: 110 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return fmt.Errorf("integration redirects are disabled")
	}}
}
