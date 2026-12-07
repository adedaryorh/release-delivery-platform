package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestApprovalInvalidatedByRiskAnnotationAndServiceChanges(t *testing.T) {
	for _, mutate := range []func(*State){
		func(s *State) { c := s.Changes["p-1"]; c.Breaking = true; s.Changes[c.ID] = c },
		func(s *State) { c := s.Changes["p-1"]; c.RollbackReady = false; s.Changes[c.ID] = c },
		func(s *State) { v := s.Services["api"]; v.Port = 9090; s.Services[v.ID] = v },
	} {
		s := fixture()
		r := Release{Environment: "staging", Changes: []Change{s.Changes["p-1"]}}
		r.ServiceHash = serviceHash(s, r.Changes)
		r.Risk = Assess(s, r.Changes)
		r.Hash = ReleaseHash(r)
		if e := validateRelease(s, r); e != nil {
			t.Fatal(e)
		}
		mutate(&s)
		if validateRelease(s, r) == nil {
			t.Fatal("stale approval evidence accepted")
		}
	}
}
func TestFailedMutationDoesNotCommitOrAudit(t *testing.T) {
	m := NewMemory()
	e := m.Update(context.Background(), event("a", "bad", ""), func(s *State) error { s.Projects["x"] = Project{ID: "x"}; return errors.New("reject") })
	s, _ := m.View(context.Background())
	events, _ := m.Audit(context.Background())
	if e == nil || len(s.Projects) != 0 || len(events) != 0 {
		t.Fatal("failed command committed")
	}
}
func TestDeployIdempotencyAndEnvironment(t *testing.T) {
	a := testApp(t)
	run := func(service string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/deploy", strings.NewReader(`{"service_id":"`+service+`"}`))
		r.Header.Set("Authorization", "Bearer "+strings.Repeat("d", 32))
		r.Header.Set("Idempotency-Key", "repeatable-key")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		return w
	}
	first := run("api")
	second := run("api")
	if first.Code != 202 || second.Body.String() != first.Body.String() {
		t.Fatal(first.Body.String(), second.Body.String())
	}
	if run("auth").Code != 400 {
		t.Fatal("key reused for different request")
	}
	s, _ := a.Store.View(context.Background())
	if len(s.Deployments) != 1 || len(s.Jobs) != 1 {
		t.Fatal("duplicate deployment")
	}
}
func TestGitLabSyncUsesExactCommitAndResetsAttestations(t *testing.T) {
	a := testApp(t)
	commit := strings.Repeat("c", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "test" {
			t.Error("token missing")
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/merge_requests"):
			json.NewEncoder(w).Encode([]map[string]any{{"iid": 1, "title": "change", "state": "merged", "sha": strings.Repeat("a", 40), "merge_commit_sha": commit}})
		case strings.HasSuffix(r.URL.Path, "/pipelines"):
			if r.URL.Query().Get("sha") != commit {
				t.Error("wrong commit")
			}
			json.NewEncoder(w).Encode([]map[string]any{{"sha": commit, "status": "success"}})
		default:
			w.Write([]byte(`{"committed_date":"2026-01-01T00:00:00Z","stats":{"total":42}}`))
		}
	}))
	defer server.Close()
	a.Config.GitLabURL = server.URL
	encrypted, _ := a.Config.Encrypt("test")
	a.Store.Update(context.Background(), Event{}, func(s *State) error {
		p := s.Projects["p"]
		p.GitLabID = 1
		p.EncryptedToken = encrypted
		s.Projects["p"] = p
		return nil
	})
	if e := a.syncGitLab(context.Background(), "p"); e != nil {
		t.Fatal(e)
	}
	s, _ := a.Store.View(context.Background())
	c := s.Changes["p-1"]
	if c.SHA != commit || c.PipelineSHA != commit || c.Image != "" || c.RollbackReady {
		t.Fatal("stale artifact evidence survived commit change", c)
	}
}
func TestPlannerExcludesFailedCIAndDuplicateArtifacts(t *testing.T) {
	s := fixture()
	c := s.Changes["p-1"]
	c.ID = "p-2"
	c.IID = 2
	s.Changes[c.ID] = c
	c.ID = "p-3"
	c.IID = 3
	c.Pipeline = "failed"
	s.Changes[c.ID] = c
	p := PlanBatch(s, "p")
	if len(p.Changes) != 1 || p.Changes[0] != "p-2" || len(p.Excluded) != 2 {
		t.Fatal(p)
	}
}

func TestOpenProjectCreateReplayAndConflict(t *testing.T) {
	a := testApp(t)
	a.Config.Users[0].Role = "admin"
	a.Config.OpenProjectToken = "test"
	writes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes++
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":42,"subject":"A story","lockVersion":0}`))
	}))
	defer server.Close()
	a.Config.OpenProjectURL = server.URL
	a.Store.Update(context.Background(), Event{}, func(s *State) error { p := s.Projects["p"]; p.OpenProjectID = 1; s.Projects["p"] = p; return nil })
	run := func(subject string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/projects/p/work-items", strings.NewReader(`{"subject":"`+subject+`","description":"Reviewed","type_id":1}`))
		r.Header.Set("Authorization", "Bearer "+strings.Repeat("d", 32))
		r.Header.Set("Idempotency-Key", "create-story-1")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		return w
	}
	if w := run("A story"); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := run("A story"); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := run("Different"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if writes != 1 {
		t.Fatal("duplicate remote creation", writes)
	}
}

func TestInterruptedPromotionRecovery(t *testing.T) {
	a := testApp(t)
	err := a.Store.Update(context.Background(), event("test", "seed", ""), func(s *State) error {
		s.Releases["before"] = Release{ID: "before", Status: "promoting"}
		s.Releases["after"] = Release{ID: "after", Status: "promoting", GitCommit: "recorded"}
		s.Jobs["before"] = Job{ID: "before", Target: "before", Kind: "promote", State: "running"}
		s.Jobs["after"] = Job{ID: "after", Target: "after", Kind: "promote", State: "running"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.RunWorker(ctx) }()
	deadline := time.After(2 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-deadline:
			t.Fatal("worker did not recover interrupted jobs")
		case err := <-done:
			t.Fatalf("worker stopped before recovery: %v", err)
		case <-tick.C:
			s, err := a.Store.View(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if s.Releases["before"].Status == "promoting" {
				continue
			}
			if s.Releases["before"].Status != "failed" || s.Jobs["before"].State != "failed" ||
				s.Releases["after"].Status != "needs_attention" || s.Jobs["after"].State != "needs_attention" {
				t.Fatalf("unexpected recovery states: %+v %+v", s.Releases, s.Jobs)
			}
			for _, job := range s.Jobs {
				if job.Kind == "reconcile" && job.Target == "after" && job.State == "queued" {
					cancel()
					<-done
					return
				}
			}
			t.Fatal("missing reconciliation for the recorded commit")
		}
	}
}

func TestPlannerFiltersRecordedArtifactsPerEnvironment(t *testing.T) {
	s := fixture()
	delivered := s.Changes["p-1"]
	delivered.IID = 1
	s.Changes[delivered.ID] = delivered
	now := time.Now()
	s.Releases["delivered"] = Release{
		ID: "delivered", ProjectID: "p", Environment: "staging", Status: "succeeded",
		CompletedAt: &now, Changes: []Change{delivered},
	}
	newer := delivered
	newer.ID, newer.IID = "p-2", 2
	newer.Image = strings.Replace(newer.Image, "registry/app", "mirror/app", 1)
	s.Changes[newer.ID] = newer
	if plan := planBatch(s, "p", "staging"); len(plan.Changes) != 0 {
		t.Fatalf("suggested an already delivered artifact: %+v", plan)
	}
	if plan := planBatch(s, "p", "production"); len(plan.Changes) != 1 || plan.Changes[0] != newer.ID {
		t.Fatalf("staging delivery affected the production plan: %+v", plan)
	}
	newer.Image = "registry/app@sha256:" + strings.Repeat("c", 64)
	s.Changes[newer.ID] = newer
	if plan := planBatch(s, "p", "staging"); len(plan.Changes) != 1 || plan.Changes[0] != newer.ID {
		t.Fatalf("failed to suggest a new artifact: %+v", plan)
	}
}

func TestPromotionRequiresArgoBeforeGitLabSync(t *testing.T) {
	a := testApp(t)
	a.Config.GitOpsDir = t.TempDir()
	a.Config.GitOpsRemote = "https://git.example.test/team/gitops"
	a.Config.GitOpsBranch = "main"
	a.Config.ArgoURL = ""
	ctx := context.Background()
	err := a.Store.Update(ctx, event("test", "seed", ""), func(s *State) error {
		r := Release{
			ID: "release", ProjectID: "p", Environment: "staging", Status: "promoting",
			ApprovedBy: "reviewer", Changes: []Change{s.Changes["p-1"]},
		}
		r.ServiceHash = serviceHash(*s, r.Changes)
		r.Risk = Assess(*s, r.Changes)
		r.Hash = ReleaseHash(r)
		r.ApprovalHash = r.Hash
		s.Releases[r.ID] = r
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = a.gitops(ctx, "release"); err == nil || !strings.Contains(err.Error(), "Argo monitoring must be configured") {
		t.Fatalf("expected Argo preflight failure, got %v", err)
	}
}
