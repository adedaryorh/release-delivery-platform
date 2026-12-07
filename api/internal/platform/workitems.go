package platform

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// An uncertain external write is never retried automatically under a fresh ID.
func (a *App) createWorkItem(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "developer") {
		return
	}
	var in struct {
		Subject     string `json:"subject"`
		Description string `json:"description"`
		TypeID      int    `json:"type_id"`
	}
	if e := decode(w, r, &in); e != nil {
		bad(w, e)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	project := r.PathValue("id")
	if len(key) < 8 || len(key) > 200 || in.Subject == "" || in.TypeID <= 0 {
		bad(w, fmt.Errorf("subject, type_id and Idempotency-Key required"))
		return
	}
	if a.Config.OpenProjectURL == "" || a.Config.OpenProjectToken == "" {
		bad(w, fmt.Errorf("OpenProject not configured"))
		return
	}
	bodyBytes, _ := json.Marshal(in)
	hash := fmt.Sprintf("%x", sha256.Sum256(bodyBytes))
	receipt := "workitem:" + project + ":" + actor(r).ID + ":" + key
	projectID := 0
	existing := ""
	if !a.mutate(w, r, "openproject.create_requested", project, func(s *State) error {
		p, ok := s.Projects[project]
		if !ok || p.OpenProjectID <= 0 {
			return fmt.Errorf("project not connected")
		}
		projectID = p.OpenProjectID
		if v, ok := s.Receipts[receipt]; ok {
			if !strings.HasPrefix(v, hash+":") {
				return fmt.Errorf("idempotency key reused for a different request")
			}
			existing = strings.TrimPrefix(v, hash+":")
			return nil
		}
		s.Receipts[receipt] = hash + ":pending"
		return nil
	}) {
		return
	}
	if existing != "" {
		if existing == "pending" {
			reply(w, 409, map[string]string{"error": "creation pending or uncertain; sync and inspect OpenProject before creating again"})
		} else {
			reply(w, 200, map[string]string{"id": existing})
		}
		return
	}
	var out struct {
		ID          int    `json:"id"`
		Subject     string `json:"subject"`
		LockVersion int    `json:"lockVersion"`
	}
	body := map[string]any{"subject": in.Subject, "description": map[string]string{"format": "markdown", "raw": in.Description}, "_links": map[string]any{"type": map[string]string{"href": fmt.Sprintf("/api/v3/types/%d", in.TypeID)}}}
	target := fmt.Sprintf("%s/api/v3/projects/%d/work_packages", strings.TrimRight(a.Config.OpenProjectURL, "/"), projectID)
	if e := request(r.Context(), "POST", target, "Authorization", "Bearer "+a.Config.OpenProjectToken, body, &out); e != nil {
		bad(w, fmt.Errorf("creation uncertain; synchronize before retrying: %w", e))
		return
	}
	if out.ID <= 0 {
		bad(w, fmt.Errorf("provider returned no work item ID; synchronize before retrying"))
		return
	}
	if a.mutate(w, r, "openproject.created", project, func(s *State) error {
		s.WorkItems[fmt.Sprintf("%s-%d", project, out.ID)] = WorkItem{ID: out.ID, ProjectID: project, Subject: out.Subject, LockVersion: out.LockVersion, URL: fmt.Sprintf("%s/work_packages/%d", a.Config.OpenProjectURL, out.ID)}
		s.Receipts[receipt] = fmt.Sprintf("%s:%d", hash, out.ID)
		queue(s, "openproject", project)
		return nil
	}) {
		reply(w, 201, out)
	}
}
