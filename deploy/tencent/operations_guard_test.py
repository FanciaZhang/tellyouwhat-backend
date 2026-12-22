import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest
from types import SimpleNamespace
from unittest.mock import patch

from ops_common import OperationError
from operations_guard import verify_bundle, verify
SHARED = ("operations.py", "release.py", "platform_test_deploy.py", "install-operations.sh")


class OperationsGuardTests(unittest.TestCase):
    def test_matching_toolchain_passes_and_changed_missing_or_linked_files_are_rejected(self):
        for fault in (None, 'old-bundle', 'missing', 'symlink', 'writable'):
            with self.subTest(fault=fault), tempfile.TemporaryDirectory() as directory:
                base = Path(directory)
                root, bundle, registered = (base / n for n in ('host', 'candidate', 'registered'))
                for path in (root / 'deploy/tencent', bundle / 'deploy/tencent', registered, root / '.operations'):
                    path.mkdir(parents=True)
                runtime = SimpleNamespace(root=root, state=root / '.operations', config={})
                runtime.state.chmod(0o700)
                (runtime.state / 'platform-test.json').write_text(json.dumps({'source': 'a' * 40}))
                (runtime.state / 'platform-test.json').chmod(0o600)
                with tarfile.open(registered / 'source.tar', 'w') as archive:
                    for name in SHARED:
                        data = ('registered ' + name).encode()
                        member = tarfile.TarInfo('deploy/tencent/' + name); member.size = len(data)
                        archive.addfile(member, io.BytesIO(data))
                        for folder in (root, bundle):
                            (folder / 'deploy/tencent' / name).write_bytes(data)
                victim = bundle / 'deploy/tencent/operations.py'
                if fault == 'old-bundle': victim.write_text('obsolete backup API')
                if fault == 'missing': victim.unlink()
                if fault == 'symlink': victim.unlink(); victim.symlink_to(root / 'deploy/tencent/operations.py')
                if fault == 'writable': victim.chmod(0o664)
                before = {p: p.read_bytes() for p in (root / 'deploy/tencent').iterdir()}
                if fault is None:
                    self.assertEqual(set(verify_bundle(runtime, bundle, registered)), set(SHARED))
                else:
                    with self.assertRaises(OperationError):
                        verify_bundle(runtime, bundle, registered)
                self.assertEqual({p: p.read_bytes() for p in before}, before)

    def test_unregistered_host_keeps_the_normal_first_install_path(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            runtime = SimpleNamespace(root=root, state=root / '.operations', config={})
            self.assertFalse(verify(runtime, root / 'candidate')['registered_test_operations'])

    def test_unverified_registered_source_is_rejected(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory); state = root / '.operations'; state.mkdir()
            state.chmod(0o700)
            (state / 'platform-test.json').write_text(json.dumps({'source': 'a' * 40}))
            (state / 'platform-test.json').chmod(0o600)
            runtime = SimpleNamespace(root=root, state=state, config={})
            with patch('operations_guard.selection', side_effect=OperationError('archive changed')):
                with self.assertRaises(OperationError): verify(runtime, root / 'candidate')
