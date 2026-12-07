package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func fixture() State {
	s := EmptyState()
	s.Projects["p"] = Project{ID: "p"}
	s.Services["auth"] = Service{ID: "auth", ProjectID: "p"}
	s.Services["api"] = Service{ID: "api", ProjectID: "p", DependsOn: []string{"auth"}}
	c := Change{ID: "p-1", ProjectID: "p", ServiceID: "api", SHA: strings.Repeat("a", 40), PipelineSHA: strings.Repeat("a", 40), Pipeline: "success", State: "merged", Image: "registry/app@sha256:" + strings.Repeat("b", 64), RollbackReady: true}
	s.Changes[c.ID] = c
	return s
}
func TestDependencyCycleAndOrder(t *testing.T) {
	s := fixture()
	order, e := Order(s.Services, []string{"api"})
	if e != nil || strings.Join(order, ",") != "auth,api" {
		t.Fatalf("bad order %v %v", order, e)
	}
	v := s.Services["auth"]
	v.DependsOn = []string{"api"}
	s.Services["auth"] = v
	if _, e = Order(s.Services, []string{"api"}); e == nil {
		t.Fatal("accepted cycle")
	}
}
func TestTransitiveImpact(t *testing.T) {
	s := fixture()
	s.Services["web"] = Service{ID: "web", DependsOn: []string{"api"}}
	if got := strings.Join(Impact(s.Services, []string{"auth"}), ","); got != "api,auth,web" {
		t.Fatal(got)
	}
}
func TestReadinessBlocksUnknownCIAndMutableTags(t *testing.T) {
	s := fixture()
	c := s.Changes["p-1"]
	if r := Assess(s, []Change{c}); len(r.Blockers) > 0 {
		t.Fatal(r.Blockers)
	}
	c.PipelineSHA = strings.Repeat("c", 40)
	c.Image = "registry/app:latest"
	r := Assess(s, []Change{c})
	if len(r.Blockers) != 2 {
		t.Fatal(r.Blockers)
	}
}
func TestReleaseInvalidatedByNewCommit(t *testing.T) {
	s := fixture()
	r := Release{Environment: "staging", Changes: []Change{s.Changes["p-1"]}}
	r.ServiceHash = serviceHash(s, r.Changes)
	r.Risk = Assess(s, r.Changes)
	r.Hash = ReleaseHash(r)
	if e := validateRelease(s, r); e != nil {
		t.Fatal(e)
	}
	c := s.Changes["p-1"]
	c.SHA = strings.Repeat("c", 40)
	s.Changes[c.ID] = c
	if validateRelease(s, r) == nil {
		t.Fatal("stale release accepted")
	}
}
func TestStoreRollbackAndSnapshotIsolation(t *testing.T) {
	m := NewMemory()
	_ = m.Update(context.Background(), Event{}, func(s *State) error { *s = fixture(); return nil })
	s, _ := m.View(context.Background())
	delete(s.Services, "api")
	again, _ := m.View(context.Background())
	if _, ok := again.Services["api"]; !ok {
		t.Fatal("mutable state escaped")
	}
}
func TestConcurrentStoreCommands(t *testing.T) {
	m := NewMemory()
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = m.Update(context.Background(), event("test", "x", ""), func(s *State) error { s.Projects["p"] = Project{ID: "p"}; return nil })
			_, _ = m.View(context.Background())
		}()
	}
	wg.Wait()
	events, _ := m.Audit(context.Background())
	if len(events) != 30 {
		t.Fatal(len(events))
	}
}
func testApp(t *testing.T) *App {
	m := NewMemory()
	_ = m.Update(context.Background(), Event{}, func(s *State) error { *s = fixture(); return nil })
	return &App{Store: m, Config: Config{Key: []byte(strings.Repeat("k", 32)), Users: []Identity{{ID: "dev", Token: strings.Repeat("d", 32), Role: "developer", Environments: []string{"development", "staging", "production"}}, {ID: "review", Token: strings.Repeat("r", 32), Role: "reviewer", Environments: []string{"staging", "production"}}}}}
}
func call(a *App, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}
func TestAuthAndIndependentApproval(t *testing.T) {
	a := testApp(t)
	if w := call(a, "GET", "/api/state", "", ""); w.Code != 401 {
		t.Fatal(w.Code)
	}
	w := call(a, "POST", "/api/releases", strings.Repeat("d", 32), `{"project_id":"p","environment":"staging","changes":["p-1"]}`)
	if w.Code != 201 {
		t.Fatal(w.Body.String())
	}
	var r Release
	_ = json.Unmarshal(w.Body.Bytes(), &r)
	if w = call(a, "POST", "/api/releases/"+r.ID+"/approve", strings.Repeat("d", 32), `{}`); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w = call(a, "POST", "/api/releases/"+r.ID+"/approve", strings.Repeat("r", 32), `{}`); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if w = call(a, "POST", "/api/releases/"+r.ID+"/promote", strings.Repeat("d", 32), `{}`); w.Code != 202 {
		t.Fatal(w.Body.String())
	}
}
func TestProductionDisabled(t *testing.T) {
	a := testApp(t)
	w := call(a, "POST", "/api/releases", strings.Repeat("d", 32), `{"project_id":"p","environment":"production","changes":["p-1"]}`)
	var r Release
	_ = json.Unmarshal(w.Body.Bytes(), &r)
	call(a, "POST", "/api/releases/"+r.ID+"/approve", strings.Repeat("r", 32), `{}`)
	w = call(a, "POST", "/api/releases/"+r.ID+"/promote", strings.Repeat("d", 32), `{}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "disabled") {
		t.Fatal(w.Code, w.Body.String())
	}
}
func TestEncryptedTokenRoundTrip(t *testing.T) {
	a := testApp(t)
	v, e := a.Config.Encrypt("secret-token")
	if e != nil {
		t.Fatal(e)
	}
	got, e := a.Config.Decrypt(v)
	if e != nil || got != "secret-token" {
		t.Fatal(got, e)
	}
	a.Config.Key = []byte(strings.Repeat("x", 32))
	if _, e = a.Config.Decrypt(v); e == nil {
		t.Fatal("accepted wrong encryption key")
	}
}
func TestMetricsNoInventedRates(t *testing.T) {
	m := Metrics(EmptyState(), time.Now())
	if m["change_failure_rate"] != nil || m["ai_cost"] != nil {
		t.Fatal(m)
	}
}
func TestWebhookDeduplicationAndProjectBinding(t *testing.T) {
	a := testApp(t)
	a.Config.WebhookToken = strings.Repeat("w", 32)
	_ = a.Store.Update(context.Background(), Event{}, func(s *State) error { p := s.Projects["p"]; p.GitLabID = 42; s.Projects["p"] = p; return nil })
	for i := 0; i < 2; i++ {
		r := httptest.NewRequest("POST", "/api/webhooks/gitlab/p", strings.NewReader(`{"project":{"id":42}}`))
		r.Header.Set("X-Gitlab-Token", a.Config.WebhookToken)
		r.Header.Set("Idempotency-Key", "stable-event")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusAccepted {
			t.Fatal(w.Code)
		}
	}
	s, _ := a.Store.View(context.Background())
	if len(s.Jobs) != 1 || len(s.Receipts) != 1 {
		t.Fatal("duplicate webhook created duplicate work")
	}
}
