package platform

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
)

// A session advisory lock keeps one external-effect executor active. Connection
// loss cancels the worker rather than letting a stale leader keep making changes.
func (p *Postgres) WorkerLock(ctx context.Context) (*sql.Conn, error) {
	conn, e := p.db.Conn(ctx)
	if e != nil {
		return nil, e
	}
	var ok bool
	e = conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(739202)`).Scan(&ok)
	if e != nil || !ok {
		conn.Close()
		return nil, errors.New("another worker holds the execution lock")
	}
	return conn, nil
}
func (a *App) RunWorker(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if p, ok := a.Store.(*Postgres); ok {
		conn, e := p.WorkerLock(ctx)
		if e != nil {
			return e
		}
		defer conn.Close()
		go func() {
			t := time.NewTicker(time.Second * 5)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					ping, c := context.WithTimeout(ctx, time.Second*3)
					e := conn.PingContext(ping)
					c()
					if e != nil {
						cancel()
						return
					}
				}
			}
		}()
	}
	if e := a.Store.Update(ctx, event("worker", "worker.recovered", ""), func(s *State) error {
		for id, j := range s.Jobs {
			if j.State != "running" {
				continue
			}
			if j.Kind == "gitlab" || j.Kind == "github" || j.Kind == "openproject" || j.Kind == "reconcile" {
				j.State = "queued"
			} else {
				j.State = "needs_attention"
				j.Error = "interrupted external operation: inspect Docker/GitOps before retrying"
				if d, ok := s.Deployments[j.Target]; ok {
					d.State = "needs_attention"
					d.Error = j.Error
					s.Deployments[d.ID] = d
				}
				if j.Kind == "promote" {
					r := s.Releases[j.Target]
					j.State = recordPromotionFailure(s, j.Target, j.Error)
					if r.GitCommit != "" {
						queue(s, "reconcile", j.Target)
					}
				}
			}
			s.Jobs[id] = j
		}
		return nil
	}); e != nil {
		return e
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	syncTick := time.NewTicker(5 * time.Minute)
	defer syncTick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-syncTick.C:
			_ = a.Store.Update(ctx, Event{}, func(s *State) error {
				for id, p := range s.Projects {
					if kind := p.repositoryJob(); kind != "" {
						queue(s, kind, id)
					}
					if p.OpenProjectID > 0 {
						queue(s, "openproject", id)
					}
				}
				return nil
			})
		case <-tick.C:
			var job Job
			e := a.Store.Update(ctx, Event{}, func(s *State) error {
				ids := []string{}
				for id, j := range s.Jobs {
					if j.State == "queued" && !j.Next.After(time.Now()) {
						ids = append(ids, id)
					}
				}
				sort.Strings(ids)
				if len(ids) > 0 {
					job = s.Jobs[ids[0]]
					job.State = "running"
					job.Attempts++
					s.Jobs[job.ID] = job
				}
				return nil
			})
			if e != nil {
				log.Printf("worker claim failed")
				continue
			}
			if job.ID == "" {
				continue
			}
			runCtx, c := context.WithTimeout(ctx, 20*time.Minute)
			switch job.Kind {
			case "gitlab", "github":
				e = a.syncRepository(runCtx, job.Target)
			case "openproject":
				e = a.syncOpenProject(runCtx, job.Target)
			case "deploy":
				e = a.localDeploy(runCtx, job.Target, false)
			case "rollback":
				e = a.localDeploy(runCtx, job.Target, true)
			case "promote":
				e = a.gitops(runCtx, job.Target)
			case "reconcile":
				e = a.argo(runCtx, job.Target)
			default:
				e = fmt.Errorf("unknown job kind")
			}
			c()
			finish, c := context.WithTimeout(context.Background(), 5*time.Second)
			err := a.Store.Update(finish, event("worker", "job.finished", job.ID), func(s *State) error {
				j := s.Jobs[job.ID]
				j.State = "succeeded"
				j.Error = ""
				if e != nil {
					j.Error = e.Error()
					j.State = "failed"
					if (j.Kind == "gitlab" || j.Kind == "github" || j.Kind == "openproject" || j.Kind == "reconcile") && j.Attempts < 5 {
						j.State = "queued"
						delay := time.Duration(1<<j.Attempts) * time.Second
						if j.Kind == "reconcile" {
							delay *= 8
						}
						j.Next = time.Now().Add(delay)
					}
					if j.Kind == "deploy" || j.Kind == "rollback" {
						d := s.Deployments[j.Target]
						d.State = "failed"
						if strings.HasPrefix(j.Error, "RECONCILE_REQUIRED:") {
							d.State = "needs_attention"
						}
						d.Error = j.Error
						s.Deployments[d.ID] = d
					}
					if j.Kind == "promote" {
						j.State = recordPromotionFailure(s, j.Target, j.Error)
						if j.State == "needs_attention" {
							queue(s, "reconcile", j.Target)
						}
					}
					if j.Kind == "reconcile" && j.State == "failed" {
						recordPromotionFailure(s, j.Target, j.Error)
					}
				} else if j.Kind == "promote" {
					queue(s, "reconcile", j.Target)
				}
				s.Jobs[j.ID] = j
				return nil
			})
			c()
			if err != nil {
				return err
			}
		}
	}
}

// A push cannot be attempted until its commit is recorded durably.
func recordPromotionFailure(s *State, id, message string) string {
	r, ok := s.Releases[id]
	if !ok || (r.Status != "promoting" && r.Status != "needs_attention") {
		return "failed"
	}
	r.Status = "failed"
	if r.GitCommit != "" {
		r.Status = "needs_attention"
	}
	r.Error = message
	s.Releases[id] = r
	return r.Status
}
