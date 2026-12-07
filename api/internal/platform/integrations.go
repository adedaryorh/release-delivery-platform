package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func request(ctx context.Context, method, target, header, token string, body any, out any) error {
	return requestWithClient(ctx, client(), method, target, header, token, body, out)
}
func requestWithClient(ctx context.Context, hc *http.Client, method, target, header, token string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		b, e := json.Marshal(body)
		if e != nil {
			return e
		}
		reader = bytes.NewReader(b)
	}
	req, e := http.NewRequestWithContext(ctx, method, target, reader)
	if e != nil {
		return e
	}
	if header != "" {
		req.Header.Set(header, token)
	}
	req.Header.Set("Content-Type", "application/json")
	res, e := hc.Do(req)
	if e != nil {
		return fmt.Errorf("integration request failed: %w", e)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("integration returned HTTP %d", res.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out)
}
func (a *App) gitlab(ctx context.Context, p Project, path string, out any) error {
	token, e := a.Config.repositoryToken(p)
	if e != nil {
		return e
	}
	return request(ctx, "GET", strings.TrimRight(a.Config.GitLabURL, "/")+"/api/v4/projects/"+strconv.Itoa(p.GitLabID)+path, "PRIVATE-TOKEN", token, nil, out)
}

type gitMR struct {
	IID       int       `json:"iid"`
	Title     string    `json:"title"`
	SHA       string    `json:"sha"`
	State     string    `json:"state"`
	MergedSHA string    `json:"merge_commit_sha"`
	SquashSHA string    `json:"squash_commit_sha"`
	Updated   time.Time `json:"updated_at"`
}

func (a *App) syncGitLab(ctx context.Context, id string) error {
	s, e := a.Store.View(ctx)
	if e != nil {
		return e
	}
	p, ok := s.Projects[id]
	if !ok {
		return fmt.Errorf("project not found")
	}
	changes := []Change{}
	// Paginate and fail explicitly if an unusually large project exceeds the cap.
	for page := 1; page <= 100; page++ {
		var mrs []gitMR
		if e = a.gitlab(ctx, p, fmt.Sprintf("/merge_requests?scope=all&state=all&per_page=100&page=%d", page), &mrs); e != nil {
			return e
		}
		for _, mr := range mrs {
			commit := mr.SHA
			if mr.State == "merged" {
				if mr.MergedSHA != "" {
					commit = mr.MergedSHA
				} else if mr.SquashSHA != "" {
					commit = mr.SquashSHA
				}
			}
			c := Change{ID: fmt.Sprintf("%s-%d", id, mr.IID), ProjectID: id, IID: mr.IID, Title: mr.Title, SHA: commit, State: mr.State, UpdatedAt: mr.Updated}
			if sha.MatchString(commit) {
				var pipelines []struct {
					SHA    string `json:"sha"`
					Status string `json:"status"`
				}
				if e = a.gitlab(ctx, p, "/pipelines?sha="+url.QueryEscape(commit)+"&order_by=id&sort=desc&per_page=1", &pipelines); e != nil {
					return e
				}
				if len(pipelines) > 0 {
					c.Pipeline = pipelines[0].Status
					c.PipelineSHA = pipelines[0].SHA
				}
				var co struct {
					Committed time.Time `json:"committed_date"`
					Stats     struct {
						Total int `json:"total"`
					} `json:"stats"`
				}
				if e = a.gitlab(ctx, p, "/repository/commits/"+commit, &co); e != nil {
					return e
				}
				c.CommittedAt = co.Committed
				c.ChangedLines = co.Stats.Total
			}
			changes = append(changes, c)
		}
		if len(mrs) < 100 {
			break
		}
		if page == 100 {
			return fmt.Errorf("GitLab synchronization exceeded 10000 MRs; use a smaller project scope")
		}
	}
	return a.saveRepositoryChanges(ctx, p, changes)
}
func (a *App) saveRepositoryChanges(ctx context.Context, p Project, changes []Change) error {
	return a.Store.Update(ctx, event("worker", p.repositoryJob()+".synced", p.ID), func(s *State) error {
		for _, c := range changes {
			old := s.Changes[c.ID]
			if c.UpdatedAt.Before(old.UpdatedAt) {
				continue
			}
			c.ServiceID = old.ServiceID
			if old.SHA == c.SHA {
				c.Image = old.Image
				c.SchemaChange = old.SchemaChange
				c.Breaking = old.Breaking
				c.RollbackReady = old.RollbackReady
			}
			s.Changes[c.ID] = c
		}
		return nil
	})
}
func (a *App) syncOpenProject(ctx context.Context, id string) error {
	s, e := a.Store.View(ctx)
	if e != nil {
		return e
	}
	p, ok := s.Projects[id]
	if !ok || p.OpenProjectID <= 0 || a.Config.OpenProjectURL == "" || a.Config.OpenProjectToken == "" {
		return fmt.Errorf("OpenProject connection not configured")
	}
	items := map[string]WorkItem{}
	for page := 1; page <= 100; page++ {
		var resp struct {
			Total    int `json:"total"`
			Embedded struct {
				Elements []struct {
					ID          int    `json:"id"`
					Subject     string `json:"subject"`
					LockVersion int    `json:"lockVersion"`
					Links       struct {
						Status struct {
							Title string `json:"title"`
						} `json:"status"`
					} `json:"_links"`
				} `json:"elements"`
			} `json:"_embedded"`
		}
		target := fmt.Sprintf("%s/api/v3/projects/%d/work_packages?pageSize=100&offset=%d", strings.TrimRight(a.Config.OpenProjectURL, "/"), p.OpenProjectID, page)
		if e = request(ctx, "GET", target, "Authorization", "Bearer "+a.Config.OpenProjectToken, nil, &resp); e != nil {
			return e
		}
		for _, v := range resp.Embedded.Elements {
			items[fmt.Sprintf("%s-%d", id, v.ID)] = WorkItem{ID: v.ID, ProjectID: id, Subject: v.Subject, LockVersion: v.LockVersion, Status: v.Links.Status.Title, URL: fmt.Sprintf("%s/work_packages/%d", a.Config.OpenProjectURL, v.ID)}
		}
		if page*100 >= resp.Total || len(resp.Embedded.Elements) == 0 {
			break
		}
		if page == 100 {
			return fmt.Errorf("OpenProject pagination limit exceeded")
		}
	}
	return a.Store.Update(ctx, event("worker", "openproject.synced", id), func(s *State) error {
		for k, v := range s.WorkItems {
			if next, ok := items[k]; ok {
				next.LinkedChanges = v.LinkedChanges
				items[k] = next
			}
			if v.ProjectID == id {
				delete(s.WorkItems, k)
			}
		}
		for k, v := range items {

			s.WorkItems[k] = v
		}
		return nil
	})
}

// Update an existing work package with optimistic locking. Creating external
// records is deliberately separate: uncertain writes must not be blindly retried.
func (a *App) updateWorkItem(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "developer") {
		return
	}
	var in struct {
		StatusID      int      `json:"status_id"`
		Subject       string   `json:"subject"`
		Description   string   `json:"description"`
		LockVersion   int      `json:"lock_version"`
		LinkedChanges []string `json:"linked_changes"`
	}
	if e := decode(w, r, &in); e != nil {
		bad(w, e)
		return
	}
	id, e := strconv.Atoi(r.PathValue("id"))
	if e != nil || id <= 0 || in.Subject == "" {
		bad(w, fmt.Errorf("valid work package ID and subject required"))
		return
	}
	project := r.PathValue("project")
	key := fmt.Sprintf("%s-%d", project, id)
	if !a.mutate(w, r, "openproject.update_requested", key, func(s *State) error {
		v, ok := s.WorkItems[key]
		if !ok || v.LockVersion != in.LockVersion {
			return fmt.Errorf("work package changed; synchronize before editing")
		}
		for _, cid := range in.LinkedChanges {
			c, ok := s.Changes[cid]
			if !ok || c.ProjectID != project {
				return fmt.Errorf("linked change must belong to this project")
			}
		}
		return nil
	}) {
		return
	}
	if a.Config.OpenProjectURL == "" || a.Config.OpenProjectToken == "" {
		bad(w, fmt.Errorf("OpenProject not configured"))
		return
	}
	var out struct {
		ID          int    `json:"id"`
		LockVersion int    `json:"lockVersion"`
		Subject     string `json:"subject"`
	}
	body := map[string]any{"lockVersion": in.LockVersion, "subject": in.Subject, "description": map[string]string{"format": "markdown", "raw": in.Description}}
	if in.StatusID > 0 {
		body["_links"] = map[string]any{"status": map[string]string{"href": fmt.Sprintf("/api/v3/statuses/%d", in.StatusID)}}
	}
	if e = request(r.Context(), "PATCH", fmt.Sprintf("%s/api/v3/work_packages/%d", strings.TrimRight(a.Config.OpenProjectURL, "/"), id), "Authorization", "Bearer "+a.Config.OpenProjectToken, body, &out); e != nil {
		bad(w, fmt.Errorf("update uncertain or rejected; synchronize before retry: %w", e))
		return
	}
	if a.mutate(w, r, "openproject.updated", key, func(s *State) error {
		v := s.WorkItems[key]
		v.Subject = out.Subject
		v.LockVersion = out.LockVersion
		v.LinkedChanges = in.LinkedChanges
		s.WorkItems[key] = v
		return nil
	}) {
		reply(w, 200, out)
	}
}
