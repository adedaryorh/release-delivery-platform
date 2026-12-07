package platform

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

type App struct {
	Store  Store
	Config Config
}
type actorKey struct{}

func event(actor, action, target string) Event {
	return Event{At: time.Now().UTC(), Actor: actor, Action: action, Target: target}
}
func actor(r *http.Request) Identity { v, _ := r.Context().Value(actorKey{}).(Identity); return v }
func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func bad(w http.ResponseWriter, e error) { reply(w, 400, map[string]string{"error": e.Error()}) }
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return fmt.Errorf("invalid request: %w", e)
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return errors.New("exactly one JSON object required")
	}
	return nil
}
func (a *App) mutate(w http.ResponseWriter, r *http.Request, action, target string, f func(*State) error) bool {
	if e := a.Store.Update(r.Context(), event(actor(r).ID, action, target), f); e != nil {
		bad(w, e)
		return false
	}
	return true
}
func role(w http.ResponseWriter, r *http.Request, roles ...string) bool {
	for _, v := range roles {
		if actor(r).Role == v {
			return true
		}
	}
	reply(w, 403, map[string]string{"error": "insufficient role"})
	return false
}
func (a *App) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { reply(w, 200, map[string]string{"status": "alive"}) })
	m.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if _, e := a.Store.View(ctx); e != nil {
			reply(w, 503, map[string]string{"status": "unavailable"})
			return
		}
		reply(w, 200, map[string]string{"status": "ready"})
	})
	m.HandleFunc("POST /api/webhooks/gitlab/{project}", a.webhook)
	m.HandleFunc("POST /api/webhooks/github/{project}", a.githubWebhook)
	m.HandleFunc("GET /api/state", a.state)
	m.HandleFunc("PUT /api/policy", a.policy)
	m.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) { u := actor(r); u.Token = ""; reply(w, 200, u) })
	m.HandleFunc("GET /api/audit", func(w http.ResponseWriter, r *http.Request) {
		if !role(w, r, "admin", "reviewer") {
			return
		}
		v, e := a.Store.Audit(r.Context())
		if e != nil {
			reply(w, 503, map[string]string{"error": "audit store unavailable"})
			return
		}
		reply(w, 200, v)
	})
	m.HandleFunc("POST /api/projects", a.project)
	m.HandleFunc("GET /api/projects/{id}/plan", a.plan)
	m.HandleFunc("PATCH /api/work-items/{project}/{id}", a.updateWorkItem)
	m.HandleFunc("POST /api/projects/{id}/work-items", a.createWorkItem)
	m.HandleFunc("POST /api/services", a.service)
	m.HandleFunc("POST /api/projects/{id}/sync", func(w http.ResponseWriter, r *http.Request) { a.enqueue(w, r, "repository") })
	m.HandleFunc("POST /api/projects/{id}/openproject-sync", func(w http.ResponseWriter, r *http.Request) { a.enqueue(w, r, "openproject") })
	m.HandleFunc("PATCH /api/changes/{id}", a.change)
	m.HandleFunc("POST /api/releases", a.release)
	m.HandleFunc("POST /api/releases/{id}/approve", a.approve)
	m.HandleFunc("POST /api/releases/{id}/reject", a.reject)
	m.HandleFunc("POST /api/releases/{id}/promote", a.promote)
	m.HandleFunc("POST /api/releases/{id}/reconcile", a.reconcile)
	m.HandleFunc("POST /api/ai", a.ai)
	m.HandleFunc("PATCH /api/ai/{id}", a.reviewAI)
	m.HandleFunc("GET /api/analytics", a.analytics)
	m.HandleFunc("POST /api/incidents", a.incident)
	m.HandleFunc("POST /api/incidents/{id}/resolve", a.resolveIncident)
	m.HandleFunc("POST /api/deploy", a.deploy)
	m.HandleFunc("GET /api/deploys", a.deploys)
	m.HandleFunc("POST /api/deploys/{id}/rollback", a.rollback)
	m.HandleFunc("GET /api/deploys/{id}/logs", a.logs)
	m.HandleFunc("GET /metrics", a.metrics)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path == "/health" || r.URL.Path == "/ready" || r.URL.Path == "/metrics" || (strings.HasPrefix(r.URL.Path, "/api/webhooks/gitlab/") || strings.HasPrefix(r.URL.Path, "/api/webhooks/github/")) {
			m.ServeHTTP(w, r)
			return
		}
		u, ok := a.Config.Authenticate(r)
		if !ok {
			reply(w, 401, map[string]string{"error": "authentication required"})
			return
		}
		m.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, u)))
	})
}
func (a *App) state(w http.ResponseWriter, r *http.Request) {
	s, e := a.Store.View(r.Context())
	if e != nil {
		reply(w, 503, map[string]string{"error": "state store unavailable"})
		return
	}
	for id, p := range s.Projects {
		p.EncryptedToken = ""
		s.Projects[id] = p
	}
	s.Receipts = nil
	for id, v := range s.Deployments {
		if !actor(r).Can(v.Environment) {
			delete(s.Deployments, id)
		}
	}
	for id, v := range s.Releases {
		if !actor(r).Can(v.Environment) {
			delete(s.Releases, id)
		}
	}
	if !actor(r).Can("production") {
		s.Incidents = nil
	}
	if actor(r).Role == "viewer" {
		s.Jobs = nil
	}
	reply(w, 200, s)
}
func (a *App) project(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin") {
		return
	}
	var in struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		GitHubRepo    string `json:"github_repo"`
		GitLabID      int    `json:"gitlab_id"`
		Token         string `json:"token"`
		OpenProjectID int    `json:"openproject_id"`
	}
	if e := decode(w, r, &in); e != nil {
		bad(w, e)
		return
	}
	if !slug.MatchString(in.ID) || in.Name == "" || in.GitLabID < 0 || in.OpenProjectID < 0 {
		bad(w, errors.New("invalid project"))
		return
	}
	repo := strings.ToLower(strings.TrimSpace(in.GitHubRepo))
	if repo != "" && (!githubRepository.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") || in.GitLabID != 0) {
		bad(w, errors.New("use a GitHub owner/repository or a GitLab project number"))
		return
	}
	p := Project{GitHubRepo: repo, ID: in.ID, Name: in.Name, GitLabID: in.GitLabID, OpenProjectID: in.OpenProjectID}
	if in.Token != "" {
		var e error
		p.EncryptedToken, e = a.Config.Encrypt(in.Token)
		if e != nil {
			bad(w, e)
			return
		}
	}
	if a.mutate(w, r, "project.saved", p.ID, func(s *State) error {
		old, exists := s.Projects[p.ID]
		if exists && (old.GitLabID != p.GitLabID || old.GitHubRepo != p.GitHubRepo) {
			return errors.New("repository identity is immutable; create another project")
		}
		if p.EncryptedToken == "" {
			p.EncryptedToken = old.EncryptedToken
		}
		if p.repositoryJob() != "" && p.EncryptedToken == "" && a.Config.defaultRepositoryToken(p) == "" {
			return errors.New("repository access token required")
		}
		s.Projects[p.ID] = p
		return nil
	}) {
		p.EncryptedToken = ""
		reply(w, 201, p)
	}
}
func (a *App) service(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin") {
		return
	}
	var v Service
	if e := decode(w, r, &v); e != nil {
		bad(w, e)
		return
	}
	_, err := url.ParseRequestURI(v.HealthPath)
	if !slug.MatchString(v.ID) || v.Name == "" || v.Port < 1 || v.Port > 65535 || err != nil || !strings.HasPrefix(v.HealthPath, "/") || strings.HasPrefix(v.HealthPath, "//") || strings.ContainsAny(v.HealthPath, " \t\r\n#") {
		bad(w, errors.New("invalid service; require ID, name, port and health_path"))
		return
	}
	if a.mutate(w, r, "service.saved", v.ID, func(s *State) error {
		if _, ok := s.Projects[v.ProjectID]; !ok {
			return errors.New("unknown project")
		}
		if old, ok := s.Services[v.ID]; ok && old.ProjectID != v.ProjectID {
			return errors.New("service project is immutable")
		}
		for _, dep := range v.DependsOn {
			d, ok := s.Services[dep]
			if !ok || d.ProjectID != v.ProjectID {
				return errors.New("dependencies must be registered in this project")
			}
		}
		s.Services[v.ID] = v
		_, e := Order(s.Services, []string{v.ID})
		return e
	}) {
		reply(w, 201, v)
	}
}
func queue(s *State, kind, target string) string {
	for _, j := range s.Jobs {
		if j.Kind == kind && j.Target == target && (j.State == "queued" || j.State == "running") {
			return j.ID
		}
	}
	id := uuid.NewString()
	s.Jobs[id] = Job{ID: id, Kind: kind, Target: target, State: "queued", Next: time.Now().UTC()}
	return id
}
func (a *App) enqueue(w http.ResponseWriter, r *http.Request, kind string) {
	if !role(w, r, "admin", "developer") {
		return
	}
	id := r.PathValue("id")
	job := ""
	if a.mutate(w, r, kind+".requested", id, func(s *State) error {
		p, ok := s.Projects[id]
		if !ok {
			return errors.New("project not found")
		}
		jobKind := kind
		if kind == "repository" {
			jobKind = p.repositoryJob()
			if jobKind == "" {
				return errors.New("repository connection not configured")
			}
		}
		job = queue(s, jobKind, id)
		return nil
	}) {
		reply(w, 202, map[string]string{"job_id": job})
	}
}
func (a *App) webhook(w http.ResponseWriter, r *http.Request) {
	if len(a.Config.WebhookToken) < 32 || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Gitlab-Token")), []byte(a.Config.WebhookToken)) != 1 {
		reply(w, 401, map[string]string{"error": "invalid webhook token"})
		return
	}
	b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if e != nil {
		bad(w, e)
		return
	}
	var payload struct {
		Project struct {
			ID int `json:"id"`
		} `json:"project"`
	}
	if e = json.Unmarshal(b, &payload); e != nil {
		bad(w, e)
		return
	}
	id := r.PathValue("project")
	sum := sha256.Sum256(b)
	key := id + ":" + hex.EncodeToString(sum[:])
	receipt := r.Header.Get("Idempotency-Key")
	if receipt != "" && len(receipt) <= 200 {
		key = id + ":" + receipt
	}
	job := ""
	e = a.Store.Update(r.Context(), event("gitlab", "webhook.received", id), func(s *State) error {
		p, ok := s.Projects[id]
		if !ok || p.GitLabID <= 0 || p.GitLabID != payload.Project.ID {
			return errors.New("webhook project mismatch")
		}
		if old, ok := s.Receipts[key]; ok {
			job = old
			return nil
		}
		job = queue(s, "gitlab", id)
		s.Receipts[key] = job
		return nil
	})
	if e != nil {
		bad(w, e)
		return
	}
	reply(w, 202, map[string]string{"job_id": job})
}
func (a *App) change(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "developer") {
		return
	}
	var in struct {
		ServiceID string `json:"service_id"`
		Image     string `json:"image"`
		Schema    bool   `json:"schema_change"`
		Breaking  bool   `json:"breaking"`
		Rollback  bool   `json:"rollback_ready"`
	}
	if e := decode(w, r, &in); e != nil {
		bad(w, e)
		return
	}
	id := r.PathValue("id")
	if !digest.MatchString(in.Image) {
		bad(w, errors.New("image must use @sha256 digest"))
		return
	}
	if a.mutate(w, r, "change.annotated", id, func(s *State) error {
		c, ok := s.Changes[id]
		if !ok {
			return errors.New("change not found; synchronize the repository first")
		}
		svc, ok := s.Services[in.ServiceID]
		if !ok || svc.ProjectID != c.ProjectID {
			return errors.New("service project mismatch")
		}
		c.ServiceID = in.ServiceID
		c.Image = in.Image
		c.SchemaChange = in.Schema
		c.Breaking = in.Breaking
		c.RollbackReady = in.Rollback
		s.Changes[id] = c
		return nil
	}) {
		reply(w, 200, map[string]string{"status": "updated"})
	}
}
func (a *App) release(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "developer") {
		return
	}
	var in struct {
		ProjectID   string   `json:"project_id"`
		Environment string   `json:"environment"`
		Changes     []string `json:"changes"`
	}
	if e := decode(w, r, &in); e != nil {
		bad(w, e)
		return
	}
	if (in.Environment != "staging" && in.Environment != "production") || !actor(r).Can(in.Environment) {
		reply(w, 403, map[string]string{"error": "environment not allowed"})
		return
	}
	v := Release{ID: uuid.NewString(), ProjectID: in.ProjectID, Environment: in.Environment, CreatedBy: actor(r).ID, CreatedAt: time.Now().UTC(), Status: "draft"}
	if a.mutate(w, r, "release.created", v.ID, func(s *State) error {
		if _, ok := s.Projects[in.ProjectID]; !ok {
			return errors.New("unknown project")
		}
		seen := map[string]bool{}
		for _, id := range in.Changes {
			c, ok := s.Changes[id]
			if !ok || c.ProjectID != in.ProjectID || seen[id] {
				return errors.New("invalid or duplicate change")
			}
			seen[id] = true
			v.Changes = append(v.Changes, c)
		}
		sort.Slice(v.Changes, func(i, j int) bool { return v.Changes[i].ID < v.Changes[j].ID })
		v.ServiceHash = serviceHash(*s, v.Changes)
		v.Risk = Assess(*s, v.Changes)
		v.Hash = ReleaseHash(v)
		s.Releases[v.ID] = v
		return nil
	}) {
		reply(w, 201, v)
	}
}
func (a *App) approve(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "reviewer") {
		return
	}
	id := r.PathValue("id")
	if a.mutate(w, r, "release.approved", id, func(s *State) error {
		v, ok := s.Releases[id]
		if !ok {
			return errors.New("release not found")
		}
		if !actor(r).Can(v.Environment) || v.CreatedBy == actor(r).ID {
			return errors.New("independent reviewer with environment permission required")
		}
		if v.Status != "draft" {
			return errors.New("only draft releases can be approved")
		}
		if e := validateRelease(*s, v); e != nil {
			return e
		}
		v.Status = "approved"
		v.ApprovedBy = actor(r).ID
		v.ApprovalHash = v.Hash
		s.Releases[id] = v
		return nil
	}) {
		reply(w, 200, map[string]string{"status": "approved"})
	}
}
func (a *App) reject(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "reviewer") {
		return
	}
	id := r.PathValue("id")
	if a.mutate(w, r, "release.rejected", id, func(s *State) error {
		v, ok := s.Releases[id]
		if !ok || !actor(r).Can(v.Environment) || (v.Status != "draft" && v.Status != "approved") {
			return errors.New("release cannot be rejected")
		}
		v.Status = "rejected"
		v.ApprovalHash = ""
		s.Releases[id] = v
		return nil
	}) {
		reply(w, 200, map[string]string{"status": "rejected"})
	}
}
func (a *App) promote(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "developer") {
		return
	}
	id := r.PathValue("id")
	job := ""
	if a.mutate(w, r, "release.promotion_requested", id, func(s *State) error {
		v, ok := s.Releases[id]
		if !ok || !actor(r).Can(v.Environment) {
			return errors.New("release/environment not found or not permitted")
		}
		if v.Environment == "production" && !a.Config.Production {
			return errors.New("production promotion is disabled by configuration")
		}
		if v.Status != "approved" || v.ApprovalHash != v.Hash {
			return errors.New("matching human approval required")
		}
		if e := validateRelease(*s, v); e != nil {
			return e
		}
		for _, other := range s.Releases {
			if other.Status == "promoting" {
				return errors.New("another release is awaiting completion on the shared GitOps branch")
			}
			if other.Environment == v.Environment && other.Status == "needs_attention" && other.GitCommit != "" {
				return errors.New("another release in this environment requires reconciliation")
			}
		}
		v.Status = "promoting"
		s.Releases[id] = v
		job = queue(s, "promote", id)
		return nil
	}) {
		reply(w, 202, map[string]string{"job_id": job})
	}
}
func (a *App) reconcile(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "developer") {
		return
	}
	id := r.PathValue("id")
	job := ""
	if a.mutate(w, r, "release.reconcile_requested", id, func(s *State) error {
		v, ok := s.Releases[id]
		if !ok || !actor(r).Can(v.Environment) || v.GitCommit == "" {
			return errors.New("release has no GitOps commit or permission denied")
		}
		if v.Status != "promoting" && v.Status != "needs_attention" {
			return errors.New("release cannot be reconciled")
		}
		job = queue(s, "reconcile", id)
		return nil
	}) {
		reply(w, 202, map[string]string{"job_id": job})
	}
}
func (a *App) ai(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "developer", "reviewer") {
		return
	}
	var in struct {
		ProjectID string `json:"project_id"`
		Task      string `json:"task"`
		Text      string `json:"text"`
	}
	if e := decode(w, r, &in); e != nil {
		bad(w, e)
		return
	}
	if a.Config.AIURL == "" || a.Config.AIToken == "" {
		reply(w, 503, map[string]string{"error": "AI service not configured"})
		return
	}
	s, e := a.Store.View(r.Context())
	if e != nil {
		bad(w, e)
		return
	}
	if _, ok := s.Projects[in.ProjectID]; !ok {
		bad(w, errors.New("unknown project"))
		return
	}
	payload := map[string]any{"task": in.Task, "text": in.Text}
	if in.Task == "delivery_question" {
		contextData := map[string]any{}
		changes := []Change{}
		releases := []Release{}
		items := []WorkItem{}
		for _, c := range s.Changes {
			if c.ProjectID == in.ProjectID {
				changes = append(changes, c)
			}
		}
		for _, v := range s.Releases {
			if v.ProjectID == in.ProjectID && actor(r).Can(v.Environment) {
				releases = append(releases, v)
			}
		}
		for _, v := range s.WorkItems {
			if v.ProjectID == in.ProjectID {
				items = append(items, v)
			}
		}
		contextData["changes"] = changes
		contextData["releases"] = releases
		contextData["work_items"] = items
		payload["context"] = contextData
	}
	var output map[string]any
	if e = request(r.Context(), "POST", a.Config.AIURL+"/generate", "Authorization", "Bearer "+a.Config.AIToken, payload, &output); e != nil {
		bad(w, e)
		return
	}
	v := AIDraft{ID: uuid.NewString(), ProjectID: in.ProjectID, Task: in.Task, Output: output, CreatedAt: time.Now().UTC()}
	if a.mutate(w, r, "ai.draft_created", v.ID, func(s *State) error { s.Drafts[v.ID] = v; return nil }) {
		reply(w, 201, v)
	}
}
func (a *App) reviewAI(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "reviewer", "developer") {
		return
	}
	var in struct {
		Output   map[string]any `json:"output"`
		Reviewed bool           `json:"reviewed"`
	}
	if e := decode(w, r, &in); e != nil {
		bad(w, e)
		return
	}
	id := r.PathValue("id")
	if a.mutate(w, r, "ai.draft_reviewed", id, func(s *State) error {
		d, ok := s.Drafts[id]
		if !ok {
			return errors.New("draft not found")
		}
		if content, ok := in.Output["content"]; ok {
			d.Output["content"] = content
		} else {
			return errors.New("editable content required; usage/provenance remain immutable")
		}
		d.Reviewed = in.Reviewed
		s.Drafts[id] = d
		return nil
	}) {
		reply(w, 200, map[string]string{"status": "saved"})
	}
}

func (a *App) policy(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin") {
		return
	}
	var v Weights
	if e := decode(w, r, &v); e != nil {
		bad(w, e)
		return
	}
	for _, n := range []int{v.Schema, v.Rollback, v.LargeChange, v.Critical, v.Impact, v.History} {
		if n < 0 || n > 100 {
			bad(w, errors.New("weights must be between 0 and 100"))
			return
		}
	}
	if a.mutate(w, r, "policy.updated", "risk", func(s *State) error { s.Policy = v; return nil }) {
		reply(w, 200, v)
	}
}
