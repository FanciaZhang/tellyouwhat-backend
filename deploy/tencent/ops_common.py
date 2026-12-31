"""Shared primitives for private, bounded server operations."""

import contextlib
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import time


class OperationError(RuntimeError):
    pass


def require_supported_apps(config):
    for key in ('PLATFORM_APPS', 'ADMIN_APPS'):
        apps = [name.strip() for name in config.get(key, 'health,journal').split(',')]
        if not set(apps) <= {'health', 'journal'} or len(set(apps)) != len(apps):
            raise OperationError('unsupported or duplicate application in ' + key)


# Only remove the exact copies previously installed by this producer.
RETIRED_TOOLS = {
    "apple_delivery_artifacts.py": "dea38d48a78f4f6f32364a2c67b82e58f18168bb4dff30ef118c1bde4db483e6",
    "apple_delivery_deploy.py": "1fa5f0aa98630cc665a4cb1e02834313f764eea59f85ed1323a1d8daf936fee5",
    "apple_delivery_routes.py": "5301ef10cae8a8ea1b79510c13dc18b1f060643c9c64e51a187865b21fc6f2aa",
}


def install_operations(source, root):
    source, root = Path(source), Path(root)
    if source.resolve() == root.resolve():
        return
    target = root / 'deploy/tencent'
    target.mkdir(mode=0o750, parents=True, exist_ok=True)
    if target.is_symlink() or target.parent.is_symlink():
        raise OperationError('unsafe operations directory')
    changes = {}
    for script in (source / 'deploy/tencent').iterdir():
        if script.suffix not in ('.py', '.sh') or script.name.endswith('_test.py'):
            continue
        destination = target / script.name
        if script.is_symlink() or destination.is_symlink() or not script.is_file():
            raise OperationError('operations scripts must be regular files')
        before = destination.read_text() if destination.exists() else None
        after = script.read_text()
        if before != after:
            changes[destination] = (before, after)
    for name, expected in RETIRED_TOOLS.items():
        path = target / name
        if path.is_symlink() or not path.is_file() or (source / 'deploy/tencent' / name).exists():
            continue
        original = path.read_bytes()
        if hashlib.sha256(original).hexdigest() == expected:
            changes[path] = (original.decode(), None)
    # The deployment/operations locks protect scheduled consumers. Keep a
    # complete version in the slot and restore installed bytes on write failure.
    written = []
    try:
        for path, (before, after) in changes.items():
            written.append((path, before))
            if after is None:
                path.unlink()
                continue
            atomic_text(path, after)
            if path.suffix == '.sh':
                path.chmod(0o700)
    except BaseException:
        for path, original in reversed(written):
            if original is None:
                path.unlink(missing_ok=True)
            else:
                atomic_text(path, original)
                if path.suffix == '.sh':
                    path.chmod(0o700)
        raise


def read_environment(path):
    values = {}
    for number, source in enumerate(Path(path).read_text().splitlines(), 1):
        line = source.strip()
        if not line or line.startswith("#"):
            continue
        name, separator, value = line.partition("=")
        if not separator or not re.fullmatch(r"[A-Z][A-Z0-9_]*", name):
            raise OperationError(f"invalid environment assignment on line {number}")
        if name in values:
            raise OperationError(f"duplicate environment key: {name}")
        if len(value) >= 2 and value[0] in "\"'" and value[-1] == value[0]:
            value = value[1:-1]
        values[name] = value
    return values


def atomic_text(path, text):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    descriptor, temporary = tempfile.mkstemp(prefix=".pending-", dir=path.parent)
    try:
        with os.fdopen(descriptor, "w") as output:
            output.write(text)
            output.flush()
            os.fsync(output.fileno())
        os.replace(temporary, path)
        directory = os.open(path.parent, os.O_RDONLY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
    finally:
        Path(temporary).unlink(missing_ok=True)


def atomic_json(path, value):
    atomic_text(path, json.dumps(value, sort_keys=True) + "\n")


def matching_credential(root, field, directory, source):
    # Installer filenames are random. Reuse a private, immutable active file
    # only when the newly supplied bytes match it, including on retries.
    state = root / ".operations/blue-green.json"
    if not state.is_file():
        return None
    config = Runtime(root).config
    if not config.get(field):
        return None
    path = Path(config[field])
    if (path.parent != directory or directory.is_symlink() or path.is_symlink()
            or not path.is_file() or path.stat().st_uid != 65532 or path.stat().st_mode & 0o077):
        raise OperationError("invalid active release credential")
    result = subprocess.run(["sudo", "-n", "cmp", "-s", "--", str(source), str(path)], capture_output=True)
    if result.returncode not in (0, 1):
        raise OperationError("could not compare active credential")
    return path if result.returncode == 0 else None


def compose_command(root, environment_file):
    root, environment_file = Path(root), Path(environment_file)
    config = read_environment(environment_file)
    command = ["docker", "compose", "--project-directory", str(root),
               "--env-file", str(environment_file), "-f", str(root / "compose.production.yaml")]
    credential = config.get("ARK_MANAGEMENT_CREDENTIAL_HOST_FILE", "")
    container_path = config.get("ARK_MANAGEMENT_CREDENTIAL_FILE", "")
    if credential:
        path = Path(credential)
        overlay = root / "compose.ark-management.yaml"
        if not path.is_absolute() or path.is_symlink() or not path.is_file():
            raise OperationError("Ark service credential must be an existing absolute regular file")
        info = path.stat()
        if info.st_uid != 65532 or info.st_mode & 0o077 or not 0 < info.st_size <= 8192:
            raise OperationError("Ark service credential must belong to UID 65532 with private permissions")
        if not overlay.is_file() or container_path != "/run/ark-management/credentials.json":
            raise OperationError("Ark service credential mount configuration is incomplete")
        command += ["-f", str(overlay)]
    elif container_path or config.get("AI_ENDPOINT_WRITES_ENABLED", "false").lower() == "true":
        raise OperationError("Ark endpoint writes require the isolated service credential mount")
    from ops_recording import compose_overlay
    command += compose_overlay(root, config)
    return command


class Runtime:
    def __init__(self, backend_dir, backup_dir=None, environment_file=None, *, require_active_slot=False):
        self.require_active_slot = require_active_slot
        self.root = Path(backend_dir).resolve()
        self.base_environment_file = Path(environment_file or self.root / ".env.production").resolve()
        self.state = self.root / ".operations"
        self.state.mkdir(mode=0o700, parents=True, exist_ok=True)
        self.backups = Path(backup_dir or "/var/backups/tellyouwhat")
        self.refresh()

    def refresh(self):
        self.environment_file = self.base_environment_file
        self.compose_root = self.root
        state_path = self.state / "blue-green.json"
        if state_path.exists():
            current = json.loads(state_path.read_text())["current"]
            path = (self.root / current["path"]).resolve()
            if path != self.root and not path.is_relative_to(self.root / ".slots"):
                raise OperationError("invalid active slot path")
            self.compose_root = path
            self.environment_file = path / ".env.production"
        if self.require_active_slot and self.compose_root == self.root:
            raise OperationError("scheduled operation requires an active release slot")
        self.config = read_environment(self.environment_file)

    @contextlib.contextmanager
    def lock(self, name="operations", *, wait_seconds=0):
        descriptor = os.open(self.state / (name + ".lock"), os.O_CREAT | os.O_RDWR, 0o600)
        with os.fdopen(descriptor, "w") as handle:
            deadline = time.monotonic() + wait_seconds
            while True:
                try:
                    fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    break
                except BlockingIOError as error:
                    remaining = deadline - time.monotonic()
                    if remaining <= 0:
                        raise OperationError(f"another {name} operation is running") from error
                    time.sleep(min(0.25, remaining))
            yield

    def execute(self, label, command, *, env=None, input=None, timeout=300):
        child_env = os.environ.copy()
        child_env.update(env or {})
        child_env["TELLYOUWHAT_ENV_FILE"] = str(self.environment_file)
        if "--env-file" in command:
            child_env["TELLYOUWHAT_ENV_FILE"] = command[command.index("--env-file") + 1]
        inherited = getattr(self, "_child_pass_fds", ())
        result = subprocess.run(command, input=input, capture_output=True, env=child_env, timeout=timeout,
                                **({"pass_fds": inherited} if inherited else {}))
        if result.returncode:
            # Tool errors can include SQL or credentials. Diagnostics stay on the server.
            diagnostic = self.state / (label + ".stderr")
            descriptor = os.open(diagnostic, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
            with os.fdopen(descriptor, "wb") as output:
                output.write(result.stderr)
            raise OperationError(f"{label} failed (exit {result.returncode})")
        return result.stdout

    def compose(self, *arguments):
        return [*compose_command(self.compose_root, self.environment_file), *arguments]

    def record(self, name, **details):
        result = {"operation": name, "completed_at": int(time.time()), **details}
        atomic_json(self.state / (name + ".json"), result)
        return result
