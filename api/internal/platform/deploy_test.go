package platform

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestCandidateDeploymentFailureBoundaries(t *testing.T) {
	for _, scenario := range []string{"healthy", "unhealthy", "uncertain-route"} {
		t.Run(scenario, func(t *testing.T) {
			a := testApp(t)
			root := t.TempDir()
			logFile := filepath.Join(root, "commands")
			t.Setenv("COMMAND_LOG", logFile)
			t.Setenv("PATH", root+":"+os.Getenv("PATH"))
			t.Setenv("RAILPACK_CACHE_DIR", filepath.Join(root, "cache"))
			os.WriteFile(filepath.Join(root, "docker"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$COMMAND_LOG\"\nif [ \"$1\" = image ]; then echo sha256:test; fi\n"), 0755)
			os.WriteFile(filepath.Join(root, "railpack"), []byte("#!/bin/sh\necho build-complete\n"), 0755)
			os.Mkdir(filepath.Join(root, "source"), 0755)
			a.Config.SourceRoot = root
			a.Config.CaddyURL = "http://caddy"
			a.Config.DockerNetwork = "test"
			a.Store.Update(context.Background(), Event{}, func(s *State) error {
				svc := s.Services["api"]
				svc.Source = "source"
				svc.Port = 3000
				svc.HealthPath = "/health"
				s.Services["api"] = svc
				s.Deployments["old"] = Deployment{ID: "old", ServiceID: "api", Container: "old-container", Image: "old-image", State: "running"}
				s.Active["api"] = "old"
				s.Deployments["candidate"] = Deployment{ID: "candidate", ServiceID: "api", State: "pending"}
				return nil
			})
			original := http.DefaultTransport
			defer func() { http.DefaultTransport = original }()
			http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "caddy" {
					commands, _ := os.ReadFile(logFile)
					if strings.Contains(string(commands), "rm -f old-container") {
						t.Error("old container removed before routing")
					}
					if scenario == "uncertain-route" {
						return nil, fmt.Errorf("connection lost after request")
					}
				} else if scenario == "unhealthy" {
					return nil, fmt.Errorf("readiness refused")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			})
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			err := a.localDeploy(ctx, "candidate", false)
			commands, _ := os.ReadFile(logFile)
			s, _ := a.Store.View(context.Background())
			switch scenario {
			case "healthy":
				if err != nil || s.Active["api"] != "candidate" || !strings.Contains(string(commands), "rm -f old-container") {
					t.Fatal(err, string(commands))
				}
			case "unhealthy":
				if err == nil || s.Active["api"] != "old" || strings.Contains(string(commands), "rm -f old-container") || !strings.Contains(string(commands), "rm -f uptech-candidate") {
					t.Fatal(err, string(commands))
				}
			case "uncertain-route":
				if err == nil || !strings.Contains(err.Error(), "RECONCILE_REQUIRED") || strings.Contains(string(commands), "rm -f") {
					t.Fatal(err, string(commands))
				}
			}
		})
	}
}

func TestCaddyRequestUsesUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "uptech-caddy-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "admin.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PATCH" || r.URL.Path != "/id/service-api" {
			t.Errorf("unexpected Caddy request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	server.Listener = listener
	server.Start()
	defer server.Close()

	a := &App{Config: Config{CaddySocket: socket}}
	if err := a.caddyRequest(context.Background(), "PATCH", "/id/service-api", nil, nil); err != nil {
		t.Fatal(err)
	}
}
