package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRepositoryProvidersPromoteThroughGitOps(t *testing.T) {
	for _, provider := range []string{"github", "gitlab"} {
		t.Run(provider, func(t *testing.T) {
			ctx := context.Background()
			a := testApp(t)
			a.Config.Users[0].Role = "admin"
			admin, reviewer := a.Config.Users[0].Token, a.Config.Users[1].Token
			root := t.TempDir()
			remote, checkout := filepath.Join(root, "remote.git"), filepath.Join(root, "checkout")
			git := func(args ...string) string {
				t.Helper()
				out, err := command(ctx, append([]string{"git"}, args...)...)
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			git("init", "--bare", "--initial-branch=main", remote)
			git("clone", remote, checkout)
			git("-C", checkout, "-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "--allow-empty", "-m", "Initialize")
			git("-C", checkout, "push", "origin", "main")
			a.Config.GitOpsDir, a.Config.GitOpsRemote, a.Config.GitOpsBranch = filepath.Join(root, "worker-checkout"), remote, "main"

			commit := strings.Repeat("a", 40)
			var ciFailed atomic.Bool
			var argoRevision atomic.Value
			argoRevision.Store("")
			integration := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/applications/uptech-p-staging" {
					json.NewEncoder(w).Encode(map[string]any{
						"spec": map[string]any{
							"source":      map[string]string{"repoURL": remote, "path": "environments/staging/p", "targetRevision": "main"},
							"destination": map[string]string{"namespace": "staging"},
						},
						"status": map[string]any{
							"sync":   map[string]any{"revision": argoRevision.Load(), "status": "Synced"},
							"health": map[string]string{"status": "Healthy"},
						},
					})
					return
				}
				path := r.URL.Path
				if provider == "github" {
					if !strings.HasPrefix(path, "/repos/acme/service/") || r.Header.Get("Authorization") != "Bearer test-token" {
						t.Errorf("unexpected GitHub request %s", path)
					}
					switch strings.TrimPrefix(path, "/repos/acme/service") {
					case "/pulls":
						fmt.Fprintf(w, `[{"number":1,"state":"closed","merge_commit_sha":%q,"merged_at":"2026-01-01T00:00:00Z"}]`, commit)
					case "/commits/" + commit:
						fmt.Fprintf(w, `{"sha":%q}`, commit)
					case "/commits/" + commit + "/status":
						fmt.Fprintf(w, `{"sha":%q,"total_count":0}`, commit)
					case "/commits/" + commit + "/check-runs":
						conclusion := "success"
						if ciFailed.Load() {
							conclusion = "failure"
						}
						fmt.Fprintf(w, `{"check_runs":[{"head_sha":%q,"status":"completed","conclusion":%q}]}`, commit, conclusion)
					default:
						t.Errorf("unexpected GitHub path %s", path)
						http.NotFound(w, r)
					}
				} else {
					if !strings.HasPrefix(path, "/api/v4/projects/42/") || r.Header.Get("PRIVATE-TOKEN") != "test-token" {
						t.Errorf("unexpected GitLab request %s", path)
					}
					switch strings.TrimPrefix(path, "/api/v4/projects/42") {
					case "/merge_requests":
						fmt.Fprintf(w, `[{"iid":1,"state":"merged","merge_commit_sha":%q}]`, commit)
					case "/pipelines":
						if r.URL.Query().Get("sha") != commit {
							t.Error("GitLab checked the wrong commit")
						}
						status := "success"
						if ciFailed.Load() {
							status = "failed"
						}
						fmt.Fprintf(w, `[{"sha":%q,"status":%q}]`, commit, status)
					case "/repository/commits/" + commit:
						fmt.Fprint(w, `{}`)
					default:
						t.Errorf("unexpected GitLab path %s", path)
						http.NotFound(w, r)
					}
				}
			}))
			defer integration.Close()
			a.Config.GitHubAPIURL, a.Config.GitLabURL = integration.URL, integration.URL
			a.Config.ArgoURL, a.Config.ArgoToken = integration.URL, "argo-read-token"

			token, err := a.Config.Encrypt("test-token")
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Store.Update(ctx, Event{}, func(s *State) error {
				project := s.Projects["p"]
				project.EncryptedToken = token
				if provider == "github" {
					project.GitHubRepo = "acme/service"
				} else {
					project.GitLabID = 42
				}
				s.Projects["p"] = project
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := a.syncRepository(ctx, "p"); err != nil {
				t.Fatal(err)
			}
			created := call(a, "POST", "/api/releases", admin, `{"project_id":"p","environment":"staging","changes":["p-1"]}`)
			if created.Code != http.StatusCreated {
				t.Fatal(created.Code, created.Body.String())
			}
			var release Release
			if err := json.Unmarshal(created.Body.Bytes(), &release); err != nil {
				t.Fatal(err)
			}
			releaseAPI := "/api/releases/" + release.ID
			if w := call(a, "POST", releaseAPI+"/approve", reviewer, "{}"); w.Code != http.StatusOK {
				t.Fatal(w.Code, w.Body.String())
			}
			if w := call(a, "POST", releaseAPI+"/promote", admin, "{}"); w.Code != http.StatusAccepted {
				t.Fatal(w.Code, w.Body.String())
			}
			ciFailed.Store(true)
			if err := a.gitops(ctx, release.ID); err == nil || !strings.Contains(err.Error(), "release evidence changed") {
				t.Fatalf("promotion accepted failing %s CI: %v", provider, err)
			}
			ciFailed.Store(false)
			if err := a.syncRepository(ctx, "p"); err != nil {
				t.Fatal(err)
			}
			if err := a.gitops(ctx, release.ID); err != nil {
				t.Fatal(err)
			}
			pushed := git("--git-dir", remote, "rev-parse", "refs/heads/main")
			manifest := git("--git-dir", remote, "show", "main:environments/staging/p/api.json")
			if !strings.Contains(manifest, release.Changes[0].Image) {
				t.Fatal("registry digest missing from committed manifest")
			}
			if err := a.argo(ctx, release.ID); err == nil {
				t.Fatal("Argo accepted the wrong revision")
			}
			argoRevision.Store(pushed)
			if err := a.argo(ctx, release.ID); err != nil {
				t.Fatal(err)
			}
			s, err := a.Store.View(ctx)
			if err != nil || s.Releases[release.ID].Status != "succeeded" || s.Releases[release.ID].GitCommit != pushed {
				t.Fatal("pushed revision was not recorded as healthy", err)
			}
		})
	}
}
