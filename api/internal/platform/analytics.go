package platform

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"net/http"
	"strconv"
	"time"
)

func (a *App) incident(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "reviewer") {
		return
	}
	var in struct {
		ReleaseID string    `json:"release_id"`
		Started   time.Time `json:"started"`
	}
	if e := decode(w, r, &in); e != nil {
		bad(w, e)
		return
	}
	v := Incident{ID: uuid.NewString(), ReleaseID: in.ReleaseID, Started: in.Started}
	if a.mutate(w, r, "incident.created", v.ID, func(s *State) error {
		rel, ok := s.Releases[in.ReleaseID]
		if !ok || rel.Environment != "production" || !actor(r).Can("production") || in.Started.IsZero() || in.Started.After(time.Now()) || in.Started.Before(rel.CreatedAt) {
			return errors.New("valid production release and incident start required")
		}
		s.Incidents[v.ID] = v
		return nil
	}) {
		reply(w, 201, v)
	}
}
func (a *App) resolveIncident(w http.ResponseWriter, r *http.Request) {
	if !role(w, r, "admin", "reviewer") {
		return
	}
	id := r.PathValue("id")
	if !actor(r).Can("production") {
		reply(w, 403, map[string]string{"error": "production permission required"})
		return
	}
	if a.mutate(w, r, "incident.resolved", id, func(s *State) error {
		v, ok := s.Incidents[id]
		if !ok {
			return errors.New("incident not found")
		}
		if v.Resolved == nil {
			now := time.Now().UTC()
			v.Resolved = &now
			s.Incidents[id] = v
		}
		return nil
	}) {
		reply(w, 200, map[string]string{"status": "resolved"})
	}
}
func Metrics(s State, now time.Time) map[string]any {
	cutoff := now.Add(-30 * 24 * time.Hour)
	count := 0
	failed := map[string]bool{}
	lead := []float64{}
	recovery := []float64{}
	unresolved := 0
	for _, r := range s.Releases {
		if r.Environment != "production" || r.Status != "succeeded" || r.CompletedAt == nil || r.CompletedAt.Before(cutoff) {
			continue
		}
		count++
		for _, c := range r.Changes {
			if !c.CommittedAt.IsZero() && !c.CommittedAt.After(*r.CompletedAt) {
				lead = append(lead, r.CompletedAt.Sub(c.CommittedAt).Hours())
			}
		}
		for _, i := range s.Incidents {
			if i.ReleaseID == r.ID {
				failed[r.ID] = true
			}
		}
	}
	for _, i := range s.Incidents {
		if i.Started.Before(cutoff) {
			continue
		}
		if i.Resolved == nil {
			unresolved++
		} else {
			recovery = append(recovery, i.Resolved.Sub(i.Started).Hours())
		}
	}
	var rate any
	if count > 0 {
		rate = float64(len(failed)) / float64(count)
	}
	usage := map[string]int{"drafts": len(s.Drafts), "prompt_tokens": 0, "completion_tokens": 0, "calls_with_usage": 0}
	for _, d := range s.Drafts {
		calls, ok := d.Output["usage_calls"].([]any)
		if !ok {
			calls = []any{d.Output["usage"]}
		}
		for _, raw := range calls {
			if u, ok := raw.(map[string]any); ok {
				usage["calls_with_usage"]++
				for _, k := range []string{"prompt_tokens", "completion_tokens"} {
					if n, ok := u[k].(float64); ok {
						usage[k] += int(n)
					}
				}
			}
		}
	}
	knownCost := map[string]float64{}
	unpriced := 0
	for _, d := range s.Drafts {
		cost, ok := d.Output["cost"].(map[string]any)
		if !ok {
			unpriced++
			continue
		}
		amount, ok := cost["amount"].(string)
		currency, cok := cost["currency"].(string)
		n, e := strconv.ParseFloat(amount, 64)
		if !ok || !cok || e != nil || n < 0 {
			unpriced++
			continue
		}
		knownCost[currency] += n
	}
	var totalCost any
	if len(s.Drafts) > 0 && unpriced == 0 {
		totalCost = knownCost
	}
	daily := map[string]int{}
	for day := 0; day < 30; day++ {
		daily[now.AddDate(0, 0, -day).Format("2006-01-02")] = 0
	}
	duration := []float64{}
	for _, r := range s.Releases {
		if r.Environment == "production" && r.Status == "succeeded" && r.CompletedAt != nil && !r.CompletedAt.Before(cutoff) {
			daily[r.CompletedAt.Format("2006-01-02")]++
			duration = append(duration, r.CompletedAt.Sub(r.CreatedAt).Hours())
		}
	}
	statuses := map[string]int{}
	for _, r := range s.Releases {
		statuses[r.Status]++
	}
	return map[string]any{"ai_usage": usage, "release_status_counts": statuses, "window_days": 30, "successful_production_releases": count, "deployments_per_day": float64(count) / 30, "change_failure_rate": rate, "lead_time_hours": lead, "recovery_time_hours": recovery, "unresolved_incidents": unresolved, "ai_cost": totalCost, "ai_known_cost": knownCost, "ai_unpriced_drafts": unpriced, "daily_successful_releases": daily, "batch_elapsed_hours": duration, "definitions": "Release-level counts. Failure rate: incident-linked successful production releases / successful production releases in window. Lead time: commit to release completion. Recovery: reported incident onset to reported restoration. AI cost covers successful recorded drafts using configured rates; unknown costs are excluded from known subtotals, not counted as zero. Batch elapsed time includes review and deployment."}
}
func (a *App) analytics(w http.ResponseWriter, r *http.Request) {
	if !actor(r).Can("production") {
		reply(w, 403, map[string]string{"error": "production read permission required"})
		return
	}
	s, e := a.Store.View(r.Context())
	if e != nil {
		bad(w, e)
		return
	}
	reply(w, 200, Metrics(s, time.Now().UTC()))
}
func (a *App) metrics(w http.ResponseWriter, r *http.Request) {
	token := a.Config.MetricsToken
	scraper := token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) == 1
	if !scraper {
		identity, ok := a.Config.Authenticate(r)
		if !ok {
			reply(w, 401, map[string]string{"error": "authentication required"})
			return
		}
		if identity.Role != "admin" {
			reply(w, 403, map[string]string{"error": "admin or metrics credential required"})
			return
		}
	}
	s, e := a.Store.View(r.Context())
	if e != nil {
		reply(w, 503, map[string]string{"error": "unavailable"})
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	counts := map[string]int{}
	for _, j := range s.Jobs {
		counts[j.State]++
	}
	fmt.Fprint(w, "# HELP uptech_jobs Current durable job count by state.\n# TYPE uptech_jobs gauge\n")
	for _, state := range []string{"queued", "running", "succeeded", "failed", "needs_attention"} {
		fmt.Fprintf(w, "uptech_jobs{state=%q} %d\n", state, counts[state])
	}
}
