package platform

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGitHubProjectSyncUsesMergedCommit(t *testing.T) {
	a := testApp(t)
	a.Config.Users[0].Role = "admin"
	commit := strings.Repeat("c", 40)
	head := strings.Repeat("a", 40)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer read-token" {
			t.Error("missing repository token")
		}
		switch strings.TrimPrefix(r.URL.Path, "/repos/acme/service") {
		case "/pulls":
			fmt.Fprintf(w, `[{"number":1,"state":"closed","head":{"sha":%q},"merge_commit_sha":%q,"merged_at":"2026-01-01T00:00:00Z"}]`, head, commit)
		case "/commits/" + commit:
			fmt.Fprintf(w, `{"sha":%q,"stats":{"total":42}}`, commit)
		case "/commits/" + commit + "/status":
			fmt.Fprintf(w, `{"sha":%q,"state":"pending","total_count":0}`, commit)
		case "/commits/" + commit + "/check-runs":
			fmt.Fprintf(w, `{"check_runs":[{"head_sha":%q,"status":"completed","conclusion":"success"}]}`, commit)
		default:
			t.Errorf("unexpected API path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	a.Config.GitHubAPIURL = api.URL
	token := a.Config.Users[0].Token
	if w := call(a, "POST", "/api/projects", token, `{"id":"gh","name":"GitHub","github_repo":"Acme/Service","token":"read-token"}`); w.Code != 201 || strings.Contains(w.Body.String(), "token") {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := call(a, "POST", "/api/projects/gh/sync", token, "{}"); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	ctx := context.Background()
	if err := a.syncRepository(ctx, "gh"); err != nil {
		t.Fatal(err)
	}
	s, err := a.Store.View(ctx)
	if err != nil {
		t.Fatal(err)
	}
	queued := false
	for _, job := range s.Jobs {
		queued = queued || (job.Target == "gh" && job.Kind == "github")
	}
	c := s.Changes["gh-1"]
	if !queued || c.State != "merged" || c.SHA != commit || c.PipelineSHA != commit || c.Pipeline != "success" || c.ChangedLines != 42 {
		t.Fatal("wrong sync result", queued, c)
	}
}

func TestGitHubWebhookAuthenticatesAndDeduplicates(t *testing.T) {
	a := testApp(t)
	a.Config.GitHubWebhookSecret = strings.Repeat("s", 32)
	err := a.Store.Update(context.Background(), Event{}, func(s *State) error {
		p := s.Projects["p"]
		p.GitHubRepo = "acme/service"
		s.Projects["p"] = p
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	send := func(body string, signed bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/webhooks/github/p", strings.NewReader(body))
		r.Header.Set("X-GitHub-Event", "pull_request")
		if signed {
			mac := hmac.New(sha256.New, []byte(a.Config.GitHubWebhookSecret))
			mac.Write([]byte(body))
			r.Header.Set("X-Hub-Signature-256", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
		}
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		return w
	}
	body := `{"repository":{"full_name":"Acme/Service"}}`
	if w := send(body, false); w.Code != 401 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := send(`{"repository":{"full_name":"acme/other"}}`, true); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	first, second := send(body, true), send(body, true)
	if first.Code != 202 || second.Code != 202 || first.Body.String() != second.Body.String() {
		t.Fatal(first.Code, first.Body.String(), second.Code, second.Body.String())
	}
	s, err := a.Store.View(context.Background())
	if err != nil || len(s.Receipts) != 1 {
		t.Fatal("expected one recorded delivery", err)
	}
}
