package platform

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/adedaryorh/release-delivery-platform/api/src/services"
	"github.com/google/uuid"
)

func (a *App) deploy(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "developer") {
		return
	}
	var in struct {
		ServiceID string `json:"service_id"`
	}
	if e := decode(w, r, &in); e != nil {
		bad(w, e)
		return
	}
	if !actor(r).Can("development") {
		reply(w, 403, map[string]string{"error": "development permission required"})
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if len(key) < 8 || len(key) > 200 {
		bad(w, errors.New("Idempotency-Key of 8–200 characters required"))
		return
	}
	id := uuid.NewString()
	if a.mutate(w, r, "deployment.requested", id, func(s *State) error {
		receipt := "deploy:" + actor(r).ID + ":" + key
		if old, ok := s.Receipts[receipt]; ok {
			d := s.Deployments[old]
			if d.ServiceID != in.ServiceID {
				return errors.New("idempotency key belongs to another request")
			}
			id = old
			return nil
		}
		if _, ok := s.Services[in.ServiceID]; !ok {
			return errors.New("service not found")
		}
		for _, d := range s.Deployments {
			if d.ServiceID == in.ServiceID && (d.State == "pending" || d.State == "building" || d.State == "needs_attention") {
				return errors.New("service already has an active job")
			}
		}
		now := time.Now().UTC()
		s.Deployments[id] = Deployment{ID: id, ServiceID: in.ServiceID, Environment: "development", State: "pending", CreatedAt: now, UpdatedAt: now, Logs: []string{}}
		s.Receipts[receipt] = id
		queue(s, "deploy", id)
		return nil
	}) {
		reply(w, 202, map[string]string{"id": id})
	}
}
func (a *App) deploys(w http.ResponseWriter, r *http.Request) {
	s, e := a.Store.View(r.Context())
	if e != nil {
		bad(w, e)
		return
	}
	out := []Deployment{}
	for _, d := range s.Deployments {
		if actor(r).Can(d.Environment) {
			d.Logs = nil
			out = append(out, d)
		}
	}
	reply(w, 200, out)
}
func (a *App) rollback(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "developer") {
		return
	}
	if !actor(r).Can("development") {
		reply(w, 403, map[string]string{"error": "development permission required"})
		return
	}
	id := uuid.NewString()
	if a.mutate(w, r, "deployment.rollback_requested", r.PathValue("id"), func(s *State) error {
		old, ok := s.Deployments[r.PathValue("id")]
		if !ok || s.Active[old.ServiceID] != old.ID || old.State != "running" {
			return errors.New("only the active development deployment can be rolled back")
		}
		prev, ok := s.Deployments[old.PreviousID]
		if !ok || prev.Image == "" {
			return errors.New("no previous healthy artifact")
		}
		for _, d := range s.Deployments {
			if d.ServiceID == old.ServiceID && (d.State == "pending" || d.State == "building" || d.State == "needs_attention") {
				return errors.New("service has an active operation")
			}
		}
		now := time.Now().UTC()
		s.Deployments[id] = Deployment{ID: id, ServiceID: old.ServiceID, Environment: "development", State: "pending", Image: prev.Image, CreatedAt: now, UpdatedAt: now, Logs: []string{}}
		queue(s, "rollback", id)
		return nil
	}) {
		reply(w, 202, map[string]string{"id": id})
	}
}
func (a *App) logs(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		reply(w, 500, map[string]string{"error": "streaming unavailable"})
		return
	}
	s, e := a.Store.View(r.Context())
	if e != nil {
		bad(w, e)
		return
	}
	d, ok := s.Deployments[r.PathValue("id")]
	if !ok {
		reply(w, 404, map[string]string{"error": "deployment not found"})
		return
	}
	if !actor(r).Can(d.Environment) {
		reply(w, 403, map[string]string{"error": "environment not permitted"})
		return
	}
	cursor, _ := strconv.Atoi(r.Header.Get("Last-Event-ID"))
	if cursor < 0 {
		cursor = 0
	}
	w.Header().Set("Content-Type", "text/event-stream")
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if cursor > len(d.Logs) {
			cursor = 0
		}
		for cursor < len(d.Logs) {
			line := strings.ReplaceAll(d.Logs[cursor], "\n", "\ndata: ")
			cursor++
			fmt.Fprintf(w, "id: %d\ndata: %s\n\n", cursor, line)
		}
		if d.State != "pending" && d.State != "building" {
			fmt.Fprint(w, "event: done\ndata: complete\n\n")
			flusher.Flush()
			return
		}
		fmt.Fprint(w, ": heartbeat\n\n")
		flusher.Flush()
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
		s, e = a.Store.View(r.Context())
		if e != nil {
			return
		}
		d = s.Deployments[d.ID]
	}
}
func command(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	out, e := cmd.CombinedOutput()
	if e != nil {
		return "", fmt.Errorf("%s operation failed: %w", args[0], e)
	}
	return strings.TrimSpace(string(out)), nil
}
func (a *App) appendLog(id, line string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = a.Store.Update(ctx, Event{}, func(s *State) error {
		d := s.Deployments[id]
		if len(d.Logs) < 10000 {
			if len(line) > 8192 {
				line = line[:8192] + " [truncated]"
			}
			d.Logs = append(d.Logs, line)
		}
		d.UpdatedAt = time.Now().UTC()
		s.Deployments[id] = d
		return nil
	})
}
func (a *App) localDeploy(ctx context.Context, id string, rollback bool) (err error) {
	routeSwitched := false
	s, e := a.Store.View(ctx)
	if e != nil {
		return e
	}
	d, ok := s.Deployments[id]
	if !ok {
		return errors.New("deployment not found")
	}
	svc := s.Services[d.ServiceID]
	name := "uptech-" + id
	old := s.Deployments[s.Active[svc.ID]]
	defer func() {
		if err != nil && !routeSwitched {
			a.appendLog(id, "Deployment failed; previous route retained. "+err.Error())
			cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, _ = command(cleanup, "docker", "rm", "-f", name)
		}
	}()
	if e = a.Store.Update(ctx, event("worker", "deployment.building", id), func(s *State) error {
		v := s.Deployments[id]
		v.State = "building"
		v.Container = name
		s.Deployments[id] = v
		return nil
	}); e != nil {
		return e
	}
	image := d.Image
	if !rollback {
		root, e := filepath.EvalSymlinks(a.Config.SourceRoot)
		if e != nil {
			return e
		}
		source, e := filepath.EvalSymlinks(filepath.Join(root, svc.Source))
		if e != nil {
			return e
		}
		rel, e := filepath.Rel(root, source)
		if e != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return errors.New("source escapes allowed root")
		}
		image = "uptech/" + svc.ID + ":" + id
		a.appendLog(id, "Building registered local source with Railpack")
		reader, done, e := services.NewRailpackService().Build(ctx, source, image)
		if e != nil {
			return e
		}
		scan := bufio.NewScanner(reader)
		scan.Buffer(make([]byte, 65536), 1024*1024)
		for scan.Scan() {
			a.appendLog(id, scan.Text())
		}
		if e = scan.Err(); e != nil {
			if closer, ok := reader.(interface{ Close() error }); ok {
				_ = closer.Close()
			}
			return fmt.Errorf("build output exceeded limit or failed: %w", e)
		}
		if e = <-done; e != nil {
			return errors.New("Railpack build failed; inspect build log")
		}
		image, e = command(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", image)
		if e != nil {
			return e
		}
	}
	a.appendLog(id, "Starting candidate; previous container remains running")
	if _, e = command(ctx, "docker", "run", "-d", "--name", name, "--label", "uptech.managed=true", "--label", "uptech.service="+svc.ID, "--network", a.Config.DockerNetwork, "--restart", "unless-stopped", "--memory", "512m", "--cpus", "1", "--pids-limit", "256", "--security-opt", "no-new-privileges:true", image); e != nil {
		return e
	}
	target := "http://" + name + ":" + strconv.Itoa(svc.Port) + svc.HealthPath
	if e = health(ctx, target, 60*time.Second); e != nil {
		return e
	}
	a.appendLog(id, "Candidate is healthy; switching the service route")
	route := map[string]any{"@id": "service-" + svc.ID, "match": []any{map[string]any{"path": []string{"/apps/" + svc.ID + "/*"}}}, "handle": []any{map[string]any{"handler": "rewrite", "strip_path_prefix": "/apps/" + svc.ID}, map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": name + ":" + strconv.Itoa(svc.Port)}}}}, "terminal": true}
	// Named slots are created once through Caddy's route array. Updates use stable IDs.
	endpoint := "/id/service-" + svc.ID
	method := "PATCH"
	if old.ID == "" {
		endpoint = "/config/apps/http/servers/main/routes/0"
		method = "PUT"
	}
	if e = a.caddyRequest(ctx, method, endpoint, route, nil); e != nil {
		// A timeout may follow a successful route change. Preserve both containers.
		routeSwitched = true
		return errors.New("RECONCILE_REQUIRED: Caddy update outcome uncertain; inspect route before removing either container")
	}
	routeSwitched = true
	// Route changed: do not delete a healthy candidate on an uncertain persistence result.
	if e = a.Store.Update(ctx, event("worker", "deployment.running", id), func(s *State) error {
		v := s.Deployments[id]
		v.Image = image
		v.State = "running"
		v.PreviousID = old.ID
		v.UpdatedAt = time.Now().UTC()
		s.Deployments[id] = v
		s.Active[svc.ID] = id
		if old.ID != "" {
			prior := s.Deployments[old.ID]
			prior.State = "superseded"
			s.Deployments[old.ID] = prior
		}
		return nil
	}); e != nil {
		return errors.New("RECONCILE_REQUIRED: route switched but persistence failed; candidate retained")
	}
	a.appendLog(id, "Deployment complete")
	if old.Container != "" {
		_, _ = command(ctx, "docker", "rm", "-f", old.Container)
	}
	return nil
}
func (a *App) caddyRequest(ctx context.Context, method, path string, body, out any) error {
	if a.Config.CaddySocket == "" {
		return request(ctx, method, strings.TrimRight(a.Config.CaddyURL, "/")+path, "", "", body, out)
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "unix", a.Config.CaddySocket)
	}}
	defer transport.CloseIdleConnections()
	hc := client()
	hc.Transport = transport
	return requestWithClient(ctx, hc, method, "http://localhost"+path, "", "", body, out)
}

func health(ctx context.Context, target string, timeout time.Duration) error {
	u, e := url.Parse(target)
	if e != nil || u.Scheme != "http" {
		return errors.New("invalid local health URL")
	}
	deadline := time.Now().Add(timeout)
	hc := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
		if err != nil {
			return errors.New("invalid local health request")
		}
		resp, e := hc.Do(req)
		if e == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return errors.New("candidate readiness timed out")
}
