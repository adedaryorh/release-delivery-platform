package platform

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
)

var slug = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)
var digest = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9./:_-]*@sha256:[a-f0-9]{64}$`)
var sha = regexp.MustCompile(`^[a-f0-9]{40,64}$`)

func Order(services map[string]Service, selected []string) ([]string, error) {
	seen := map[string]int{}
	out := []string{}
	var visit func(string) error
	visit = func(id string) error {
		if seen[id] == 1 {
			return fmt.Errorf("dependency cycle at %s", id)
		}
		if seen[id] == 2 {
			return nil
		}
		s, ok := services[id]
		if !ok {
			return fmt.Errorf("unknown service %s", id)
		}
		seen[id] = 1
		deps := append([]string{}, s.DependsOn...)
		sort.Strings(deps)
		for _, d := range deps {
			if err := visit(d); err != nil {
				return err
			}
		}
		seen[id] = 2
		out = append(out, id)
		return nil
	}
	ids := append([]string{}, selected...)
	sort.Strings(ids)
	for _, id := range ids {
		if e := visit(id); e != nil {
			return nil, e
		}
	}
	return out, nil
}
func Impact(services map[string]Service, selected []string) []string {
	set := map[string]bool{}
	for _, id := range selected {
		set[id] = true
	}
	for changed := true; changed; {
		changed = false
		for id, s := range services {
			if set[id] {
				continue
			}
			for _, d := range s.DependsOn {
				if set[d] {
					set[id] = true
					changed = true
					break
				}
			}
		}
	}
	out := []string{}
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

type Weights struct {
	Schema      int `json:"schema"`
	Rollback    int `json:"rollback"`
	LargeChange int `json:"large_change"`
	Critical    int `json:"critical"`
	Impact      int `json:"impact"`
	History     int `json:"history"`
}

func DefaultWeights() Weights { return Weights{25, 20, 10, 15, 5, 10} }
func Assess(s State, changes []Change) Risk {
	weights := s.Policy
	policyBytes, _ := json.Marshal(weights)
	policyHash := sha256.Sum256(policyBytes)
	r := Risk{Policy: "rules-v1-" + hex.EncodeToString(policyHash[:])[:12], Factors: []string{}, Blockers: []string{}, Order: []string{}}
	ids := []string{}
	seen := map[string]bool{}
	for _, c := range changes {
		service, ok := s.Services[c.ServiceID]
		if !ok {
			r.Blockers = append(r.Blockers, "Unknown service: "+c.ServiceID)
			continue
		}
		if service.ProjectID != c.ProjectID {
			r.Blockers = append(r.Blockers, "Service/project mismatch")
		}
		if seen[c.ServiceID] {
			r.Blockers = append(r.Blockers, "Multiple artifacts for service: "+c.ServiceID)
		}
		seen[c.ServiceID] = true
		ids = append(ids, c.ServiceID)
		if c.State != "merged" {
			r.Blockers = append(r.Blockers, "MR must be merged: "+c.ID)
		}
		if !sha.MatchString(c.SHA) || c.Pipeline != "success" || c.PipelineSHA != c.SHA {
			r.Blockers = append(r.Blockers, "Successful exact-commit CI required: "+c.ID)
		}
		if !digest.MatchString(c.Image) {
			r.Blockers = append(r.Blockers, "Immutable image digest required: "+c.ID)
		}
		if c.Breaking {
			r.Blockers = append(r.Blockers, "Breaking change requires a separately reviewed migration plan: "+c.ID)
		}
		if c.SchemaChange {
			r.Score += weights.Schema
			r.Factors = append(r.Factors, fmt.Sprintf("%s: schema change +%d", c.ID, weights.Schema))
		}
		if !c.RollbackReady {
			r.Score += weights.Rollback
			r.Factors = append(r.Factors, fmt.Sprintf("%s: rollback not ready +%d", c.ID, weights.Rollback))
			r.Blockers = append(r.Blockers, "Rollback readiness required: "+c.ID)
		}
		if c.ChangedLines > 500 {
			r.Score += weights.LargeChange
			r.Factors = append(r.Factors, fmt.Sprintf("%s: large change +%d", c.ID, weights.LargeChange))
		}
		if service.Critical {
			r.Score += weights.Critical
			r.Factors = append(r.Factors, fmt.Sprintf("%s: critical service +%d", c.ID, weights.Critical))
		}
	}
	r.Impact = Impact(s.Services, ids)
	r.Score += len(r.Impact) * weights.Impact
	r.Factors = append(r.Factors, fmt.Sprintf("%d affected services: +%d", len(r.Impact), len(r.Impact)*weights.Impact))
	historical := map[string]bool{}
	for _, incident := range s.Incidents {
		rel, ok := s.Releases[incident.ReleaseID]
		if !ok {
			continue
		}
		for _, c := range rel.Changes {
			if seen[c.ServiceID] {
				historical[rel.ID] = true
			}
		}
	}
	if len(historical) > 0 {
		r.Score += weights.History
		r.Factors = append(r.Factors, fmt.Sprintf("Prior incident-linked release for selected services: +%d", weights.History))
	}
	order, e := Order(s.Services, ids)
	if e != nil {
		r.Blockers = append(r.Blockers, e.Error())
	} else {
		for _, id := range order {
			if seen[id] {
				r.Order = append(r.Order, id)
			}
		}
	}
	if len(changes) == 0 {
		r.Blockers = append(r.Blockers, "Empty release")
	}
	if r.Score > 100 {
		r.Score = 100
	}
	return r
}
func ReleaseHash(r Release) string {
	b, _ := json.Marshal(struct {
		Environment string
		ServiceHash string
		Changes     []Change
		Risk        Risk
	}{r.Environment, r.ServiceHash, r.Changes, r.Risk})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func serviceHash(s State, changes []Change) string {
	ids := []string{}
	for _, c := range changes {
		ids = append(ids, c.ServiceID)
	}
	snapshot := map[string]Service{}
	for _, id := range Impact(s.Services, ids) {
		snapshot[id] = s.Services[id]
	}
	order, _ := Order(s.Services, ids)
	for _, id := range order {
		snapshot[id] = s.Services[id]
	}
	b, _ := json.Marshal(snapshot)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func validateRelease(s State, r Release) error {
	if r.ServiceHash != serviceHash(s, r.Changes) {
		return fmt.Errorf("service configuration changed; create a new release")
	}

	for _, c := range r.Changes {
		live, ok := s.Changes[c.ID]
		if !ok || live.SHA != c.SHA || live.Image != c.Image || live.Pipeline != "success" || live.PipelineSHA != c.SHA || live.State != "merged" || live.ServiceID != c.ServiceID || live.SchemaChange != c.SchemaChange || live.Breaking != c.Breaking || live.RollbackReady != c.RollbackReady || live.ChangedLines != c.ChangedLines {
			return fmt.Errorf("release evidence changed: %s", c.ID)
		}
	}
	now := Assess(s, r.Changes)
	if len(now.Blockers) > 0 {
		return fmt.Errorf("release blocked: %v", now.Blockers)
	}
	copy := r
	copy.Risk = now
	if ReleaseHash(copy) != r.Hash {
		return fmt.Errorf("dependency or policy evidence changed; create a new release")
	}
	return nil
}
