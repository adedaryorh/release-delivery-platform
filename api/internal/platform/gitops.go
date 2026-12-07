package platform

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func (a *App) gitops(ctx context.Context, id string) error {
	s, e := a.Store.View(ctx)
	if e != nil {
		return e
	}
	r, ok := s.Releases[id]
	if !ok || r.Status != "promoting" || r.ApprovalHash != r.Hash || r.ApprovedBy == "" {
		return errors.New("approved release required")
	}
	if r.Environment == "production" && !a.Config.Production {
		return errors.New("production is disabled")
	}
	if e = validateRelease(s, r); e != nil {
		return e
	}
	if a.Config.GitOpsDir == "" || a.Config.GitOpsRemote == "" || a.Config.GitOpsBranch == "" {
		return errors.New("GitOps checkout, remote and branch must be configured")
	}
	if _, e = a.argoStatus(ctx, r); e != nil {
		return fmt.Errorf("Argo preflight: %w", e)
	}
	// Re-fetch authoritative CI immediately before promotion, then compare snapshots.
	if e = a.syncRepository(ctx, r.ProjectID); e != nil {
		return e
	}
	s, e = a.Store.View(ctx)
	if e != nil {
		return e
	}
	if e = validateRelease(s, r); e != nil {
		return e
	}
	dir := a.Config.GitOpsDir
	if e = a.prepareGitOpsCheckout(ctx); e != nil {
		return e
	}
	remote, e := command(ctx, "git", "-C", dir, "remote", "get-url", "origin")
	if e != nil || remote != a.Config.GitOpsRemote {
		return errors.New("GitOps origin does not match configured remote")
	}
	pushRemote, e := command(ctx, "git", "-C", dir, "remote", "get-url", "--push", "origin")
	if e != nil || pushRemote != a.Config.GitOpsRemote {
		return errors.New("GitOps push URL does not match configured remote")
	}
	branch, e := command(ctx, "git", "-C", dir, "branch", "--show-current")
	if e != nil || branch != a.Config.GitOpsBranch {
		return errors.New("GitOps checkout branch mismatch")
	}
	dirty, e := command(ctx, "git", "-C", dir, "status", "--porcelain")
	if e != nil || dirty != "" {
		return errors.New("GitOps checkout must be clean")
	}
	if e = a.gitOpsNetwork(ctx, "-C", dir, "pull", "--ff-only", "origin", a.Config.GitOpsBranch); e != nil {
		return e
	}
	head, e := command(ctx, "git", "-C", dir, "rev-parse", "HEAD")
	if e != nil {
		return e
	}
	base, e := command(ctx, "git", "-C", dir, "rev-parse", "FETCH_HEAD")
	if e != nil {
		return e
	}
	if head != base {
		return errors.New("GitOps checkout contains unpublished commits; inspect it before promotion")
	}
	// Each release records complete snapshots for affected services, never raw AI YAML.
	rel := filepath.Join("environments", r.Environment, r.ProjectID)
	dest := filepath.Join(dir, rel)
	if e = os.MkdirAll(dest, 0755); e != nil {
		return e
	}
	for wave, sid := range r.Risk.Order {
		var change Change
		for _, c := range r.Changes {
			if c.ServiceID == sid {
				change = c
			}
		}
		svc := s.Services[sid]
		labels := map[string]string{"app": sid, "app.kubernetes.io/managed-by": "uptech"}
		annotations := map[string]string{"argocd.argoproj.io/sync-wave": fmt.Sprint(wave), "uptech/release": r.ID, "uptech/approval-hash": r.Hash}
		manifest := map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": sid, "namespace": r.Environment, "annotations": annotations}, "spec": map[string]any{"replicas": 2, "selector": map[string]any{"matchLabels": labels}, "strategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxUnavailable": 0, "maxSurge": 1}}, "template": map[string]any{"metadata": map[string]any{"labels": labels, "annotations": annotations}, "spec": map[string]any{"securityContext": map[string]any{"runAsNonRoot": true, "seccompProfile": map[string]string{"type": "RuntimeDefault"}}, "containers": []any{map[string]any{"name": sid, "image": change.Image, "ports": []any{map[string]any{"containerPort": svc.Port}}, "readinessProbe": map[string]any{"httpGet": map[string]any{"path": svc.HealthPath, "port": svc.Port}, "initialDelaySeconds": 5, "periodSeconds": 5}, "securityContext": map[string]any{"allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []string{"ALL"}}}, "resources": map[string]any{"requests": map[string]string{"cpu": "100m", "memory": "128Mi"}, "limits": map[string]string{"cpu": "1", "memory": "512Mi"}}}}}}}}
		service := map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": sid, "namespace": r.Environment, "annotations": annotations}, "spec": map[string]any{"selector": labels, "ports": []any{map[string]any{"port": svc.Port, "targetPort": svc.Port}}}}
		sb, _ := json.MarshalIndent(service, "", "  ")
		if e = os.WriteFile(filepath.Join(dest, sid+"-service.json"), sb, 0644); e != nil {
			return e
		}
		b, _ := json.MarshalIndent(manifest, "", "  ")
		if e = os.WriteFile(filepath.Join(dest, sid+".json"), b, 0644); e != nil {
			return e
		}
	}
	if _, e = command(ctx, "git", "-C", dir, "add", "--", rel); e != nil {
		return e
	}
	if _, e = command(ctx, "git", "-C", dir, "-c", "user.name=UPTECH", "-c", "user.email=uptech@localhost", "commit", "-m", "Promote approved release "+r.ID); e != nil {
		return e
	}
	commit, e := command(ctx, "git", "-C", dir, "rev-parse", "HEAD")
	if e != nil {
		return e
	}
	// Record intent before pushing, so uncertain push outcomes can be reconciled.
	if e = a.Store.Update(ctx, event("worker", "release.git_commit", id), func(s *State) error { v := s.Releases[id]; v.GitCommit = commit; s.Releases[id] = v; return nil }); e != nil {
		return e
	}
	if e = a.gitOpsNetwork(ctx, "-C", dir, "push", "origin", commit+":refs/heads/"+a.Config.GitOpsBranch); e != nil {
		return e
	}
	return nil
}
func (a *App) prepareGitOpsCheckout(ctx context.Context) error {
	dir := a.Config.GitOpsDir
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("prepare GitOps directory: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return a.gitOpsNetwork(ctx, "clone", "--branch", a.Config.GitOpsBranch, "--", a.Config.GitOpsRemote, dir)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return errors.New("GitOps directory must be empty or contain its own Git checkout")
	}
	return nil
}

func (a *App) gitOpsNetwork(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "http.followRedirects=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if a.Config.GitOpsToken != "" {
		credentials := base64.StdEncoding.EncodeToString([]byte(a.Config.GitOpsUsername + ":" + a.Config.GitOpsToken))
		cmd.Env = append(cmd.Env,
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http."+a.Config.GitOpsRemote+".extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic "+credentials,
		)
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("GitOps network operation failed: %w", err)
	}
	return nil
}

func (a *App) argo(ctx context.Context, id string) error {
	s, e := a.Store.View(ctx)
	if e != nil {
		return e
	}
	r, ok := s.Releases[id]
	if !ok || r.GitCommit == "" {
		return errors.New("no GitOps revision to reconcile")
	}
	if r.Status != "promoting" && r.Status != "needs_attention" {
		return nil
	}
	status, e := a.argoStatus(ctx, r)
	if e != nil {
		return e
	}
	if status.Status.Sync.Revision != r.GitCommit || status.Status.Sync.Status != "Synced" || status.Status.Health.Status != "Healthy" {
		return errors.New("waiting for exact Git revision to become Synced and Healthy; reconcile again")
	}
	return a.Store.Update(ctx, event("worker", "release.healthy", id), func(s *State) error {
		v := s.Releases[id]
		if v.Status != "promoting" && v.Status != "needs_attention" {
			return nil
		}
		now := time.Now().UTC()
		v.Status = "succeeded"
		v.Error = ""
		v.CompletedAt = &now
		s.Releases[id] = v
		return nil
	})
}

type argoApplicationStatus struct {
	Spec struct {
		Source struct {
			RepoURL        string `json:"repoURL"`
			Path           string `json:"path"`
			TargetRevision string `json:"targetRevision"`
		} `json:"source"`
		Destination struct {
			Namespace string `json:"namespace"`
		} `json:"destination"`
	} `json:"spec"`
	Status struct {
		Sync struct {
			Status   string `json:"status"`
			Revision string `json:"revision"`
		} `json:"sync"`
		Health struct {
			Status string `json:"status"`
		} `json:"health"`
	} `json:"status"`
}

func (a *App) argoStatus(ctx context.Context, r Release) (argoApplicationStatus, error) {
	var status argoApplicationStatus
	if a.Config.ArgoURL == "" || a.Config.ArgoToken == "" {
		return status, errors.New("Argo monitoring must be configured")
	}
	app := "uptech-" + r.ProjectID + "-" + r.Environment
	if err := request(ctx, "GET", strings.TrimRight(a.Config.ArgoURL, "/")+"/api/v1/applications/"+app+"?refresh=normal", "Authorization", "Bearer "+a.Config.ArgoToken, nil, &status); err != nil {
		return status, err
	}
	source := status.Spec.Source
	if source.RepoURL != a.Config.GitOpsRemote || source.Path != "environments/"+r.Environment+"/"+r.ProjectID || source.TargetRevision != a.Config.GitOpsBranch || status.Spec.Destination.Namespace != r.Environment {
		return status, errors.New("Argo application source, branch or destination namespace does not match release")
	}
	return status, nil
}
