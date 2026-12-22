"""Validate one complete operations package against the selected CI source."""
import hashlib
import json
from pathlib import Path
import tarfile

from ops_common import OperationError, require_supported_apps
from platform_test_deploy import private_file, selection

SHELL = {'deploy-production.sh', 'readiness.sh', 'install-operations.sh'}


def package_files(archive):
    scripts = {}
    for member in archive.getmembers():
        path = Path(member.name)
        if path.parent != Path('deploy/tencent') or not (path.name in SHELL or
                (path.suffix == '.py' and not path.name.endswith('_test.py'))):
            continue
        if not member.isfile() or not 0 < member.size <= 256 * 1024 or path.name in scripts:
            raise OperationError('invalid operations package member')
        scripts[path.name] = archive.extractfile(member).read()
    if not {'operations.py', 'release.py', 'platform_test_deploy.py', 'install-operations.sh'} <= scripts.keys():
        raise OperationError('incomplete operations package')
    return scripts


def verify_bundle(runtime, bundle, folder):
    """Only candidate code is used during test. Installed files change at promotion."""
    directory = Path(bundle) / 'deploy/tencent'
    if directory.is_symlink() or directory.parent.is_symlink():
        raise OperationError('invalid operations directory')
    with tarfile.open(folder / 'source.tar') as archive:
        files = package_files(archive)
    if {p.name for p in directory.iterdir() if p.suffix in ('.py', '.sh')} != set(files):
        raise OperationError('operations bundle inventory differs from selected source')
    for name, expected in files.items():
        path = directory / name
        if (path.is_symlink() or not path.is_file() or path.stat().st_uid != runtime.root.stat().st_uid
                or path.stat().st_mode & 0o022 or path.read_bytes() != expected):
            raise OperationError('operations bundle differs from selected source: ' + name)
    return {key: hashlib.sha256(value).hexdigest() for key, value in files.items()}


def verify(runtime, bundle):
    require_supported_apps(runtime.config)
    state = runtime.state / 'platform-test.json'
    if not state.exists() and not state.is_symlink():
        return {'passed': True, 'registered_test_operations': False}
    current = json.loads(private_file(runtime, state, 16384))
    folder, record, _ = selection(runtime, current.get('source', ''))
    if (bundle.name != '.incoming-' + current['source'] or bundle.parent != runtime.root
            or current.get('files') != record['files']):
        raise OperationError('production must follow the registered test selection')
    return {'passed': True, 'source': current['source'], 'tools': verify_bundle(runtime, bundle, folder)}
