package platform

import (
	"errors"
	"net/http"
	"sort"
	"strings"
)

type Plan struct {
	Changes  []string            `json:"changes"`
	Excluded map[string][]string `json:"excluded"`
	Risk     Risk                `json:"risk"`
}

func PlanBatch(s State, project string) Plan {
	return planBatch(s, project, "")
}

func planBatch(s State, project, environment string) Plan {
	out := Plan{Changes: []string{}, Excluded: map[string][]string{}}
	candidates := []Change{}
	for _, c := range s.Changes {
		if c.ProjectID == project {
			candidates = append(candidates, c)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		return changeIsNewer(candidates[i], candidates[j])
	})
	delivered := latestDeliveredChanges(s, project, environment)
	seen := map[string]bool{}
	selected := []Change{}
	for _, c := range candidates {
		r := Assess(s, []Change{c})
		if len(r.Blockers) > 0 {
			out.Excluded[c.ID] = r.Blockers
			continue
		}
		if seen[c.ServiceID] {
			out.Excluded[c.ID] = []string{"newer eligible artifact selected for this service"}
			continue
		}
		seen[c.ServiceID] = true
		if previous, ok := delivered[c.ServiceID]; ok {
			if sameArtifact(previous.Image, c.Image) {
				out.Excluded[c.ID] = []string{"artifact already recorded as delivered in " + environment}
				continue
			}
			if !changeIsNewer(c, previous) {
				out.Excluded[c.ID] = []string{"a newer change is already recorded as delivered in " + environment}
				continue
			}
		}
		selected = append(selected, c)
		out.Changes = append(out.Changes, c.ID)
	}
	out.Risk = Assess(s, selected)
	return out
}
func changeIsNewer(a, b Change) bool {
	if a.CommittedAt.Equal(b.CommittedAt) {
		return a.IID > b.IID
	}
	return a.CommittedAt.After(b.CommittedAt)
}

func sameArtifact(a, b string) bool {
	_, aDigest, aOK := strings.Cut(a, "@")
	_, bDigest, bOK := strings.Cut(b, "@")
	return aOK && bOK && aDigest == bDigest
}

func latestDeliveredChanges(s State, project, environment string) map[string]Change {
	latest := map[string]Release{}
	if environment != "" {
		for _, release := range s.Releases {
			if release.ProjectID != project || release.Environment != environment || release.Status != "succeeded" || release.CompletedAt == nil {
				continue
			}
			for _, change := range release.Changes {
				prev, ok := latest[change.ServiceID]
				if !ok || release.CompletedAt.After(*prev.CompletedAt) || (release.CompletedAt.Equal(*prev.CompletedAt) && release.ID > prev.ID) {
					latest[change.ServiceID] = release
				}
			}
		}
	}
	delivered := map[string]Change{}
	for service, release := range latest {
		for _, change := range release.Changes {
			if change.ServiceID == service {
				delivered[service] = change
				break
			}
		}
	}
	return delivered
}

func (a *App) plan(w http.ResponseWriter, r *http.Request) {
	s, e := a.Store.View(r.Context())
	if e != nil {
		bad(w, e)
		return
	}
	id := r.PathValue("id")
	if _, ok := s.Projects[id]; !ok {
		bad(w, errors.New("unknown project"))
		return
	}
	env := r.URL.Query().Get("environment")
	if env != "" && ((env != "staging" && env != "production") || !actor(r).Can(env)) {
		reply(w, http.StatusForbidden, map[string]string{"error": "environment not permitted"})
		return
	}
	reply(w, 200, planBatch(s, id, env))
}
