"""Check live dependencies and the freshness of scheduled operations."""

import json
import re
from datetime import datetime, timezone
import shutil
import time

from release import probe, readiness_checks
from ops_common import OperationError


def recent_consent_failures(runtime, slot):
    from blue_green import compose
    container = runtime.execute("health-gateway-container", compose(runtime, slot, "ps", "--quiet", "gateway"), timeout=10).decode().strip()
    if not re.fullmatch(r"[a-f0-9]{12,64}", container):
        raise OperationError("active gateway container is unavailable")
    lines = runtime.execute("health-consent-requests", ["docker", "logs", "--since", "5m", "--tail", "5000", container], timeout=10).splitlines()
    if len(lines) >= 5000:
        raise OperationError("API log window exceeds the bounded health scan")
    failed = set()
    for line in lines:
        try:
            event = json.loads(line)
        except ValueError:
            continue
        if (isinstance(event, dict) and event.get("path") == "/v1/privacy/consents"
                and isinstance(event.get("status"), int) and event["status"] >= 500):
            failed.add(event.get("app_id"))
    return failed


def health(runtime):
    checks = []
    ports = (int(runtime.config.get("GATEWAY_HOST_PORT", "18080")),
             int(runtime.config.get("WORKER_HOST_PORT", "18081")),
             int(runtime.config.get("ADMIN_HOST_PORT", "18082")))
    from blue_green import read_state
    deployment = read_state(runtime)
    if deployment:
        checks.append({"name": "deployment_state", "passed": deployment["phase"] in ("STABLE", "DRAINING")})
        try:
            record = json.loads((runtime.state / "deployment_health.json").read_text())
            fresh = record.get("passed") is True and 0 <= time.time() - record["completed_at"] <= 90
        except (OSError, ValueError, KeyError):
            fresh = False
        checks.append({"name": "deployment_controller", "passed": fresh})
    services = {}
    for name, *request in readiness_checks(runtime.config, ports):
        passed = probe(*request)
        services[name] = services.get(name, True) and passed
    if deployment:
        try:
            failed_apps = recent_consent_failures(runtime, deployment["current"])
        except (OperationError, OSError, ValueError):
            failed_apps = {"health", "journal"}
        for app in failed_apps:
            if app and app + "_gateway" in services:
                services[app + "_gateway"] = False
    checks.extend({"name": name, "passed": passed} for name, passed in services.items())
    disk = shutil.disk_usage(runtime.root)
    checks.append({"name": "disk_space", "passed": disk.free >= max(2 * 1024**3, disk.total * 0.15),
                   "free_megabytes": disk.free // 1024**2})
    now = time.time()
    valid, age = False, None
    try:
        record = json.loads((runtime.state / "maintenance.json").read_text())
        age = int(now - record["completed_at"])
        valid = 0 <= age <= 30 * 3600 and record.get("passed", True) is True
        failure = runtime.state / "maintenance-failure.json"
        if failure.exists():
            valid = valid and json.loads(failure.read_text())["completed_at"] < record["completed_at"]
    except (OSError, ValueError, KeyError, TypeError):
        valid = False
    checks.append({"name": "maintenance_freshness", "passed": valid, "age_seconds": age})
    return runtime.record("health", passed=all(check["passed"] for check in checks), checks=checks)


def report_health(runtime, result):
    payload = {"checkedAt": datetime.fromtimestamp(result["completed_at"], timezone.utc).isoformat(),
               "checks": result["checks"]}
    runtime.execute("health-report", runtime.compose("run", "--rm", "--no-deps", "-T", "adminctl", "operations-health"),
                    input=json.dumps(payload).encode(), timeout=60)
