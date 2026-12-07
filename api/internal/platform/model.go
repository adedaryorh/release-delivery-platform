package platform

import "time"

type Project struct {
	GitHubRepo     string `json:"github_repo,omitempty"`
	ID             string `json:"id"`
	Name           string `json:"name"`
	GitLabID       int    `json:"gitlab_id"`
	Token          string `json:"-"`
	EncryptedToken string `json:"encrypted_token,omitempty"`
	OpenProjectID  int    `json:"openproject_id"`
}

func (p Project) repositoryJob() string {
	if p.GitHubRepo != "" {
		return "github"
	}
	if p.GitLabID > 0 {
		return "gitlab"
	}
	return ""
}

type Service struct {
	ID         string   `json:"id"`
	ProjectID  string   `json:"project_id"`
	Name       string   `json:"name"`
	Source     string   `json:"source"`
	Port       int      `json:"port"`
	HealthPath string   `json:"health_path"`
	Critical   bool     `json:"critical"`
	DependsOn  []string `json:"depends_on"`
}
type Change struct {
	ID            string    `json:"id"`
	ProjectID     string    `json:"project_id"`
	ServiceID     string    `json:"service_id"`
	IID           int       `json:"iid"`
	Title         string    `json:"title"`
	SHA           string    `json:"sha"`
	State         string    `json:"state"`
	Pipeline      string    `json:"pipeline"`
	PipelineSHA   string    `json:"pipeline_sha"`
	Image         string    `json:"image"`
	ChangedLines  int       `json:"changed_lines"`
	SchemaChange  bool      `json:"schema_change"`
	Breaking      bool      `json:"breaking"`
	RollbackReady bool      `json:"rollback_ready"`
	CommittedAt   time.Time `json:"committed_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}
type Risk struct {
	Score    int      `json:"score"`
	Policy   string   `json:"policy"`
	Factors  []string `json:"factors"`
	Blockers []string `json:"blockers"`
	Impact   []string `json:"impact"`
	Order    []string `json:"order"`
}
type Release struct {
	ServiceHash  string     `json:"service_hash"`
	ID           string     `json:"id"`
	ProjectID    string     `json:"project_id"`
	Environment  string     `json:"environment"`
	Changes      []Change   `json:"changes"`
	Risk         Risk       `json:"risk"`
	Status       string     `json:"status"`
	CreatedBy    string     `json:"created_by"`
	ApprovedBy   string     `json:"approved_by,omitempty"`
	ApprovalHash string     `json:"approval_hash,omitempty"`
	Hash         string     `json:"hash"`
	CreatedAt    time.Time  `json:"created_at"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
	GitCommit    string     `json:"git_commit,omitempty"`
	Error        string     `json:"error,omitempty"`
}
type Deployment struct {
	ID          string    `json:"id"`
	ServiceID   string    `json:"service_id"`
	Environment string    `json:"environment"`
	State       string    `json:"state"`
	Image       string    `json:"image_tag"`
	Container   string    `json:"container_name"`
	PreviousID  string    `json:"previous_id,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	Error       string    `json:"error,omitempty"`
	Logs        []string  `json:"logs"`
}
type Job struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Target   string    `json:"target"`
	State    string    `json:"state"`
	Attempts int       `json:"attempts"`
	Next     time.Time `json:"next"`
	Error    string    `json:"error,omitempty"`
}
type AIDraft struct {
	ID        string         `json:"id"`
	ProjectID string         `json:"project_id"`
	Task      string         `json:"task"`
	Output    map[string]any `json:"output"`
	Reviewed  bool           `json:"reviewed"`
	CreatedAt time.Time      `json:"created_at"`
}
type Incident struct {
	ID        string     `json:"id"`
	ReleaseID string     `json:"release_id"`
	Started   time.Time  `json:"started"`
	Resolved  *time.Time `json:"resolved,omitempty"`
}
type WorkItem struct {
	LinkedChanges []string `json:"linked_changes"`
	ID            int      `json:"id"`
	ProjectID     string   `json:"project_id"`
	Subject       string   `json:"subject"`
	LockVersion   int      `json:"lock_version"`
	Status        string   `json:"status"`
	URL           string   `json:"url"`
}
type Event struct {
	At     time.Time `json:"at"`
	Actor  string    `json:"actor"`
	Action string    `json:"action"`
	Target string    `json:"target"`
}
type State struct {
	Policy      Weights               `json:"policy"`
	Projects    map[string]Project    `json:"projects"`
	Services    map[string]Service    `json:"services"`
	Changes     map[string]Change     `json:"changes"`
	Releases    map[string]Release    `json:"releases"`
	Deployments map[string]Deployment `json:"deployments"`
	Active      map[string]string     `json:"active"`
	Jobs        map[string]Job        `json:"jobs"`
	Receipts    map[string]string     `json:"receipts"`
	Drafts      map[string]AIDraft    `json:"drafts"`
	Incidents   map[string]Incident   `json:"incidents"`
	WorkItems   map[string]WorkItem   `json:"work_items"`
}

func EmptyState() State {
	return State{Policy: DefaultWeights(), Projects: map[string]Project{}, Services: map[string]Service{}, Changes: map[string]Change{}, Releases: map[string]Release{}, Deployments: map[string]Deployment{}, Active: map[string]string{}, Jobs: map[string]Job{}, Receipts: map[string]string{}, Drafts: map[string]AIDraft{}, Incidents: map[string]Incident{}, WorkItems: map[string]WorkItem{}}
}
