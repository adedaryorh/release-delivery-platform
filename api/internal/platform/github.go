package platform

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var githubRepository = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}/[a-z0-9._-]{1,100}$`)

func (a *App) syncRepository(ctx context.Context, id string) error {
	s, err := a.Store.View(ctx)
	if err != nil {
		return err
	}
	p := s.Projects[id]
	switch p.repositoryJob() {
	case "github":
		return a.syncGitHub(ctx, p)
	case "gitlab":
		return a.syncGitLab(ctx, id)
	default:
		return errors.New("repository connection not configured")
	}
}

type githubPull struct {
	Number    int        `json:"number"`
	Title     string     `json:"title"`
	State     string     `json:"state"`
	MergeSHA  string     `json:"merge_commit_sha"`
	MergedAt  *time.Time `json:"merged_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	Head      struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

func (a *App) syncGitHub(ctx context.Context, p Project) error {
	token, err := a.Config.repositoryToken(p)
	if err != nil {
		return err
	}
	base := strings.TrimRight(a.Config.GitHubAPIURL, "/") + "/repos/" + p.GitHubRepo
	get := func(path string, out any) error {
		return request(ctx, "GET", base+path, "Authorization", "Bearer "+token, nil, out)
	}
	var changes []Change
	for page := 1; page <= 100; page++ {
		var pulls []githubPull
		if err := get(fmt.Sprintf("/pulls?state=all&per_page=100&page=%d", page), &pulls); err != nil {
			return err
		}
		for _, pr := range pulls {
			c := Change{ID: fmt.Sprintf("%s-%d", p.ID, pr.Number), ProjectID: p.ID, IID: pr.Number, Title: pr.Title, State: pr.State, SHA: pr.Head.SHA, UpdatedAt: pr.UpdatedAt}
			if pr.MergedAt != nil {
				c.State, c.SHA = "merged", pr.MergeSHA
			} else if c.State == "open" {
				c.State = "opened"
			}
			if sha.MatchString(c.SHA) {
				if err := githubCommitEvidence(get, &c); err != nil {
					return fmt.Errorf("GitHub pull request #%d: %w", pr.Number, err)
				}
			}
			changes = append(changes, c)
		}
		if len(pulls) < 100 {
			return a.saveRepositoryChanges(ctx, p, changes)
		}
	}
	return errors.New("GitHub synchronization exceeded its pull request page limit")
}

func githubCommitEvidence(get func(string, any) error, c *Change) error {
	path := "/commits/" + c.SHA
	var commit struct {
		SHA    string `json:"sha"`
		Commit struct {
			Committer struct {
				Date time.Time `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
		Stats struct {
			Total int `json:"total"`
		} `json:"stats"`
	}
	if err := get(path+"?per_page=1", &commit); err != nil {
		return err
	}
	if commit.SHA != c.SHA {
		return errors.New("unexpected GitHub commit SHA")
	}
	c.CommittedAt, c.ChangedLines = commit.Commit.Committer.Date, commit.Stats.Total

	var status struct {
		SHA   string `json:"sha"`
		State string `json:"state"`
		Total int    `json:"total_count"`
	}
	if err := get(path+"/status?per_page=1", &status); err != nil {
		return err
	}
	if status.SHA != c.SHA {
		return errors.New("unexpected GitHub status SHA")
	}
	passed := status.Total > 0 && status.State == "success"
	failed := status.Total > 0 && (status.State == "failure" || status.State == "error")
	pending := status.Total > 0 && !passed && !failed
	for page := 1; page <= 100; page++ {
		var checks struct {
			Runs []struct {
				HeadSHA    string `json:"head_sha"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
			} `json:"check_runs"`
		}
		if err := get(fmt.Sprintf("%s/check-runs?filter=latest&per_page=100&page=%d", path, page), &checks); err != nil {
			return err
		}
		for _, run := range checks.Runs {
			if run.HeadSHA != c.SHA {
				return errors.New("unexpected GitHub check SHA")
			}
			if run.Status != "completed" {
				pending = true
				continue
			}
			switch run.Conclusion {
			case "success":
				passed = true
			case "neutral", "skipped":
			default:
				failed = true
			}
		}
		if len(checks.Runs) < 100 {
			switch {
			case failed:
				c.Pipeline = "failed"
			case pending:
				c.Pipeline = "pending"
			case passed:
				c.Pipeline = "success"
			}
			if c.Pipeline != "" {
				c.PipelineSHA = c.SHA
			}
			return nil
		}
	}
	return errors.New("GitHub synchronization exceeded its check run page limit")
}

func (a *App) githubWebhook(w http.ResponseWriter, r *http.Request) {
	secret := a.Config.GitHubWebhookSecret
	if len(secret) < 32 {
		reply(w, 401, map[string]string{"error": "GitHub webhook is disabled"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		bad(w, err)
		return
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(r.Header.Get("X-Hub-Signature-256")), []byte(expected)) {
		reply(w, 401, map[string]string{"error": "invalid GitHub webhook signature"})
		return
	}
	var payload struct {
		Repository struct {
			Name string `json:"full_name"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		bad(w, err)
		return
	}
	id := r.PathValue("project")
	switch r.Header.Get("X-GitHub-Event") {
	case "pull_request", "push", "workflow_run", "check_run", "status":
	case "ping":
		w.WriteHeader(http.StatusNoContent)
		return
	default:
		w.WriteHeader(http.StatusNoContent)
		return
	}
	sum := sha256.Sum256(body)
	key := "github:" + id + ":" + hex.EncodeToString(sum[:])
	var job string
	err = a.Store.Update(r.Context(), event("github", "webhook.received", id), func(s *State) error {
		repo := s.Projects[id].GitHubRepo
		if repo == "" || !strings.EqualFold(repo, payload.Repository.Name) {
			return errors.New("webhook repository mismatch")
		}
		if old, ok := s.Receipts[key]; ok {
			job = old
			return nil
		}
		job = queue(s, "github", id)
		s.Receipts[key] = job
		return nil
	})
	if err != nil {
		bad(w, err)
		return
	}
	reply(w, http.StatusAccepted, map[string]string{"job_id": job})
}
