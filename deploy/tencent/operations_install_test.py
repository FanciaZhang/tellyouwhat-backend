from pathlib import Path
import tempfile
import shutil
import unittest
import hashlib
from unittest.mock import patch

from ops_common import install_operations, OperationError


class OperationsOwnershipTests(unittest.TestCase):
    def test_production_installs_the_verified_toolset_together(self):
        with tempfile.TemporaryDirectory() as directory:
            root, stage = Path(directory) / 'host', Path(directory) / 'candidate'
            installed, source = root / 'deploy/tencent', stage / 'deploy/tencent'
            installed.mkdir(parents=True)
            source.mkdir(parents=True)
            (root / '.operations').mkdir()
            (root / '.operations/platform-test.json').write_text('independent test selection')
            for name in ('ops_backup.py', 'platform_test_deploy.py', 'test_routes.py'):
                (installed / name).write_text('installed ' + name)
                (source / name).write_text('candidate ' + name)
            (source / 'platform_test_future.py').write_text('future test helper')
            install_operations(stage, root)
            self.assertEqual((installed / 'ops_backup.py').read_text(), 'candidate ops_backup.py')
            for name in ('platform_test_deploy.py', 'test_routes.py'):
                self.assertEqual((installed / name).read_text(), 'candidate ' + name)
            self.assertTrue((installed / 'platform_test_future.py').exists())
            install_operations(root, root)

    def test_retired_tools_are_removed_only_when_unmodified_and_restored_on_error(self):
        with tempfile.TemporaryDirectory() as directory:
            root, stage = Path(directory) / 'host', Path(directory) / 'candidate'
            target = root / 'deploy/tencent'
            target.mkdir(parents=True)
            (stage / 'deploy/tencent').mkdir(parents=True)
            first, second, custom = [target / name for name in ('one.py', 'two.py', 'custom.py')]
            for path in (first, second, custom):
                path.write_text('managed')
            custom.write_text('user')
            tools = {p.name: hashlib.sha256(b'managed').hexdigest() for p in (first, second, custom)}
            unlink = Path.unlink
            def stop(path, *args, **kwargs):
                if path == second:
                    raise OSError('interrupted')
                return unlink(path, *args, **kwargs)
            with patch('ops_common.RETIRED_TOOLS', tools):
                with patch.object(Path, 'unlink', stop), self.assertRaises(OSError):
                    install_operations(stage, root)
                self.assertEqual(first.read_text(), 'managed')
                install_operations(stage, root)
                self.assertFalse(first.exists() or second.exists())
                self.assertEqual(custom.read_text(), 'user')

    def test_first_install_bootstraps_tools_but_never_follows_a_symlink(self):
        with tempfile.TemporaryDirectory() as directory:
            root, stage = Path(directory) / 'host', Path(directory) / 'candidate'
            source = stage / 'deploy/tencent'
            source.mkdir(parents=True)
            (source / 'platform_test_deploy.py').write_text('bootstrap')
            install_operations(stage, root)
            self.assertEqual((root / 'deploy/tencent/platform_test_deploy.py').read_text(), 'bootstrap')
            (source / 'unsafe.py').symlink_to(source / 'platform_test_deploy.py')
            with self.assertRaises(OperationError):
                install_operations(stage, root)


if __name__ == '__main__':
    unittest.main()
