#!/usr/bin/env python3
"""Exercise a temporary workload on a disposable UPTECH Compose stack."""
import argparse
import base64
import json
import os
import subprocess
from pathlib import Path
import time
from urllib.parse import urlencode
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen
from uuid import uuid4

GRAFANA_URL = os.environ.get("UPTECH_GRAFANA_URL", "http://127.0.0.1:3000").rstrip("/")
BASE_URL = os.environ.get("UPTECH_BASE_URL", "http://127.0.0.1:8080").rstrip("/")
ROOT = Path(__file__).resolve().parents[1]
ENV_FILE = ROOT / ".env"
FIXTURE = "ci-deployment-fixture"


def prepare_fixture():
    source_root = ROOT / os.environ.get("UPTECH_SOURCE_DIR", "workspace")
    source = source_root / FIXTURE
    source.mkdir(parents=True)
    (source / "package.json").write_text(json.dumps({
        "name": FIXTURE, "version": "1.0.0",
        "scripts": {"start": "node index.js"},
        "engines": {"node": "22.x"},
    }))
    (source / "index.js").write_text(
        "const http = require('node:http');\n"
        "http.createServer((req, res) => {\n"
        "  if (req.url !== '/health') { res.writeHead(404).end(); return; }\n"
        "  res.writeHead(200, {'Content-Type': 'application/json'});\n"
        "  res.end(JSON.stringify({status: 'ok'}));\n"
        "}).listen(3000, '0.0.0.0');\n"
    )


def admin_token():
    line = next(line for line in ENV_FILE.read_text().splitlines() if line.startswith("API_IDENTITIES="))
    return next(user["token"] for user in json.loads(line.split("=", 1)[1].strip("'"))
                if user["role"] == "admin")


def call(path, *, token=None, body=None, headers=None, status=200):
    request_headers = dict(headers or {})
    if token:
        request_headers["Authorization"] = "Bearer " + token
    data = None
    if body is not None:
        data = json.dumps(body).encode()
        request_headers["Content-Type"] = "application/json"
    try:
        response = urlopen(Request(BASE_URL + path, data=data, headers=request_headers), timeout=5)
    except HTTPError as error:
        response = error
    with response:
        if response.code != status:
            raise RuntimeError(f"{path}: expected HTTP {status}, got {response.code}: {response.read(512)!r}")
        return json.load(response)


def wait_for(check, description, timeout=300):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        result = check()
        if result:
            return result
        time.sleep(2)
    raise RuntimeError(f"Timed out waiting for {description}")


def check_observability():
    password = subprocess.check_output(
        ["docker", "compose", "exec", "-T", "grafana", "cat", "/run/uptech-grafana/admin-password"]
    ).strip()
    credentials = base64.b64encode(b"admin:" + password).decode()

    def grafana(path):
        request = Request(GRAFANA_URL + path, headers={"Authorization": "Basic " + credentials})
        with urlopen(request, timeout=5) as response:
            return json.load(response)

    def has_data():
        query = urlencode({"query": 'up{job="uptech"} == 1'})
        try:
            dashboard = grafana("/api/dashboards/uid/uptech-operations")
            result = grafana("/api/datasources/proxy/uid/uptech-prometheus/api/v1/query?" + query)
        except URLError:
            return False
        return dashboard.get("dashboard", {}).get("uid") == "uptech-operations" and bool(
            result.get("data", {}).get("result")
        )

    wait_for(has_data, "Grafana dashboard and authenticated Prometheus scrape", timeout=120)
    print("Grafana served the provisioned dashboard and queried the UPTECH scrape")


def main():
    def ready():
        try:
            return call("/ready").get("status") == "ready"
        except (URLError, RuntimeError):
            return False

    wait_for(ready, "API readiness", timeout=120)
    check_observability()
    token = admin_token()
    call("/api/state", status=401)
    suffix = uuid4().hex[:12]
    project, service = f"smoke-{suffix}", f"sample-{suffix}"
    call("/api/projects", token=token, body={"id": project, "name": "Smoke"}, status=201)
    definition = {"id": service, "name": "Sample", "project_id": project,
                  "source": FIXTURE, "port": 3000, "health_path": "/health"}
    call("/api/services", token=token, body=definition, status=201)

    def deploy():
        headers = {"Idempotency-Key": uuid4().hex}
        body = {"service_id": service}
        first = call("/api/deploy", token=token, body=body, status=202, headers=headers)
        repeat = call("/api/deploy", token=token, body=body, status=202, headers=headers)
        if repeat["id"] != first["id"]:
            raise RuntimeError("The idempotent deploy request returned a second deployment")
        return first["id"]

    def wait_deployment(deployment_id, expected):
        def check():
            deployments = call("/api/deploys", token=token)
            deployment = next((item for item in deployments if item["id"] == deployment_id), None)
            if deployment and deployment["state"] == expected:
                return deployment
            if deployment and deployment["state"] in {"running", "failed", "needs_attention"}:
                raise RuntimeError(f"Unexpected deployment state: {deployment}")
            return None

        return wait_for(check, f"{deployment_id} to become {expected}", timeout=900)

    def check_route():
        if call(f"/apps/{service}/health").get("status") != "ok":
            raise RuntimeError("Sample route is unhealthy")

    first = wait_deployment(deploy(), "running")
    check_route()
    second = wait_deployment(deploy(), "running")
    if second.get("previous_id") != first["id"]:
        raise RuntimeError("The second deploy did not retain the previous deployment")
    check_route()

    call("/api/services", token=token, body={**definition, "port": 3001}, status=201)
    wait_deployment(deploy(), "failed")
    check_route()
    call("/api/services", token=token, body=definition, status=201)

    rollback = call(f"/api/deploys/{second['id']}/rollback", token=token, body={}, status=202)
    restored = wait_deployment(rollback["id"], "running")
    if restored["image_tag"] != first["image_tag"]:
        raise RuntimeError("Rollback did not restore the first image")
    check_route()
    subprocess.run(["docker", "compose", "restart", "db", "caddy"], check=True)
    wait_for(ready, "API readiness after restart", timeout=120)
    persisted = wait_deployment(rollback["id"], "running")
    if persisted["image_tag"] != first["image_tag"]:
        raise RuntimeError("The rolled-back image changed after restart")
    check_route()

    database = ["docker", "compose", "exec", "-T", "db"]
    restored_db = f"restore_{suffix}"
    archive = subprocess.check_output(database + ["pg_dump", "-U", "uptech",
                                                 "--format=custom", "uptech"])
    subprocess.run(database + ["createdb", "-U", "uptech", restored_db], check=True)
    try:
        subprocess.run(database + ["pg_restore", "-U", "uptech", "--single-transaction",
                                   "--dbname", restored_db], input=archive, check=True)
        query = ("SELECT md5(document::text) FROM platform_state;"
                 "SELECT count(*) FROM audit_events;")
        def fingerprint(name):
            return subprocess.check_output(database + ["psql", "-U", "uptech", "-At",
                                                       "--set", "ON_ERROR_STOP=1",
                                                       "--dbname", name, "--command", query])
        if fingerprint("uptech") != fingerprint(restored_db):
            raise RuntimeError("Restored database differs from live deployment and audit data")
    finally:
        subprocess.run(database + ["dropdb", "-U", "uptech", restored_db], check=True)
    print(f"Deployment, failed readiness, rollback, restart and restore passed for {service}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--prepare-fixture", action="store_true", help="generate the workload before starting Compose")
    if parser.parse_args().prepare_fixture:
        prepare_fixture()
    else:
        main()
