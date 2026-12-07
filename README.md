# — AI-assisted SDLC and release management

synchronizes GitHub and GitLab changes, checks CI evidence, and coordinates approved releases. The React workspace connects to a Go API and worker, PostgreSQL, and a separate Go service for editable AI drafts.

**Project status.** Go tests with PostgreSQL, the frontend build, and Compose configuration passed locally. Live Docker, vendor, and Argo acceptance requires a configured test environment.

## Run locally

Run from `uptech-platform/`. From the workspace root, use `make -C uptech-platform <target>`. Install GNU Make, Docker with Compose v2, and Python 3. Image builds require registry access. Use a trusted Docker host because the worker has access to the Docker socket.

```bash
make env
# Edit the project .env for any integrations you want to enable.
make up
make status
make health
```

Run `make health` once the API container is healthy. Open [UPTECH](http://localhost:8080) and sign in with the admin token in `API_IDENTITIES` from your `.env`. Keep the separate reviewer token for approvals. Open the [Grafana dashboard](http://localhost:3000/d/uptech-operations), sign in as `admin`, and retrieve the initial password privately with `make grafana-password`. The default ports are set by `UPTECH_PORT` and `UPTECH_GRAFANA_PORT`. Prometheus scrapes the API every 15 seconds and the provisioned dashboard shows scrape status and background job counts.

## Deploy a local workload

Supply your own source. The CI smoke tests generate a temporary workload.

1. In Projects create `demo`, name `Demo`, and select Local only.
2. Put your service source under `workspace/my-service`, or set `UPTECH_SOURCE_DIR` to an external source root before starting Compose. In Dependencies register `demo-api` under `demo` with source `my-service`, its container port and its health path.
3. In Deployments select the service and Build & deploy. Open live logs; after readiness succeeds open `/apps/demo-api/`.
4. Deploy again, then use Rollback on the active deployment. The previous successful image is restarted and health-checked before switching traffic.

## Configure deployment with .env

Use `make env` for a new installation. For an existing installation, copy any needed settings from [`.env.example`](.env.example) into your current `.env` and keep your database password and encryption key. Run `make config` to validate interpolation without printing credentials, then `make up` to apply the settings.

| Settings | Purpose |
| --- | --- |
| `POSTGRES_PASSWORD`, `ENCRYPTION_KEY`, `API_IDENTITIES`, `AI_SERVICE_TOKEN` | Generated credentials for the platform services and dashboard sign-in |
| `UPTECH_SOURCE_DIR`, `UPTECH_DOCKER_SOCKET` | Host source root and Docker socket used by local builds |
| `UPTECH_BIND_HOST`, `UPTECH_PORT` | Dashboard and API gateway listener |
| `UPTECH_GRAFANA_BIND_HOST`, `UPTECH_GRAFANA_PORT` | Grafana listener |
| `GRAFANA_ADMIN_PASSWORD`, `UPTECH_METRICS_TOKEN` | Optional initial overrides for generated observability credentials |

The default stack generates the initial Grafana password and metrics token on its first start. Supply `GRAFANA_ADMIN_PASSWORD` or `UPTECH_METRICS_TOKEN` before first startup to use your own values. Existing credentials stay in their volumes across restarts.

## Configure integrations

- **GitHub.** In **Projects**, select **GitHub**, enter `owner/repository`, and supply a fine-grained token scoped to that repository or set `GITHUB_REPOSITORY_TOKEN` in `.env`. Give it read access to Contents, Pull requests, Checks, and Commit statuses. Save, then select **Sync repository**. A merged change qualifies for promotion only if CI succeeds on the resulting commit. Use `GITHUB_API_URL` to override the default API base `https://api.github.com`.
- **GitHub webhooks.** Set `GITHUB_WEBHOOK_SECRET` to a random secret of at least 32 characters. Use that same secret in the repository webhook with content type `application/json` and an HTTPS payload URL ending in `/api/webhooks/github/{project-id}`. Subscribe to pull requests, pushes, and available workflow run, check run, or commit status events. Manual sync and five-minute polling also work without a webhook.
- **GitLab.** Set `GITLAB_URL` and connect a project in the UI with a read-scoped token or set `GITLAB_REPOSITORY_TOKEN` in `.env`. Configure its webhook at `/api/webhooks/gitlab/{project-id}` with the generated `GITLAB_WEBHOOK_TOKEN`. Use HTTPS for external access. MR/push/pipeline events enqueue an authoritative synchronization; a five-minute poll catches missed events.
- **AI.** Set `LLM_API_KEY`, `LLM_MODEL`, and optionally `LLM_BASE_URL` for a provider supporting Chat Completions strict JSON schema and function calling. Run `make up` after changing AI settings. The Go service creates reviewable drafts and answers delivery questions using a read-only project snapshot.
- **OpenProject.** Set HTTPS `OPENPROJECT_URL` and `OPENPROJECT_TOKEN`; assign the project's numeric OpenProject ID. Sync, create a work item with the server's type ID, or use the API to edit with its current lock version. Review drafts before copying them into work items.
- **GitOps and Argo.** Set `GITOPS_REMOTE`, `GITOPS_BRANCH`, `GITOPS_USERNAME`, `GITOPS_TOKEN`, `ARGO_URL` and `ARGO_TOKEN` for HTTPS GitOps. Supply a credential-free Git URL and configure the Argo Application and image registry access on your cluster. The worker clones into an empty checkout on the first promotion. Sync the source repository and associate immutable image digests with eligible changes before creating a staging release for independent approval. Production starts disabled.

## Operations

```bash
make up                  # Apply .env changes
make status              # Show services
make logs SERVICE=worker # Follow worker logs
make down                # Preserve named data volumes
```

## Tests

`make test` runs the API and AI Go tests with the race detector, runs `go vet`, and installs dependencies and builds the frontend. Install Go, a C compiler, Node.js, and npm before running it.

```bash
make test
```

The PostgreSQL tests skip when `TEST_DATABASE_URL` is absent. `.gitlab-ci.yml` and `.github/workflows/ci.yml` supply a disposable database. Use `uptech-platform` as the repository root for these CI files. The GitHub Actions and GitLab CI deployment smoke jobs exercise Docker, Railpack, Caddy and PostgreSQL on a disposable runner. Live vendor connections and Argo promotion require a configured test environment.

Original services and legacy controller packages are retained under `api/src`. The active application starts at `api/main.go` and uses `api/internal/platform`; the old unauthenticated controllers are not registered.
