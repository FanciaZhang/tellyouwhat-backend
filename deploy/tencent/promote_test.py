import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch

import promote
import smoke
from ops_common import OperationError, install_operations, atomic_json
from ops_artifacts import image_owner


class PromotionTests(unittest.TestCase):
    def test_only_verified_running_candidate_can_be_reused_without_redeploying_test(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            tag, run = 'a' * 40, '832'
            stage = root / ('.incoming-' + tag)
            runtime = Mock(root=root, state=root / '.operations')
            folder = root / 'selected'
            files = {'source.tar': 'b'*64, 'runtime.env': 'c'*64}
            selection = {'source': tag, 'files': files, 'apps': ['health','journal'], 'release': str(folder)}
            images = {role: ('digest-' + role, 'id-' + role) for role in promote.ROLES}
            receipt = {'source': tag, 'files': files, 'run': run,
                       'images': {role: pair[0] for role, pair in images.items()}}
            atomic_json(runtime.state / 'platform-test.json', selection)
            atomic_json(runtime.state / 'artifact-owners/platform-test.json',
                        {'current': {'source': tag, 'paths': [str(folder)]}})
            atomic_json(stage / 'promotion.json', receipt)
            with self.assertRaises(OperationError):
                promote.verify_promotion(runtime, stage, tag, promote.REGISTRY, run)

            def image(_runtime, role, sha, archive, source_run, *, pull):
                self.assertFalse(pull)
                self.assertEqual((sha, archive, source_run), (tag, files['source.tar'], run))
                return images[role]

            def inspect(_, command):
                self.assertEqual(command[:2], ['docker', 'inspect'])
                return ('id-' + command[-1].split('-')[-2]).encode()

            runtime.execute.side_effect = inspect
            with patch.object(promote, 'image', side_effect=image), patch.object(
                    promote.test, 'selection', return_value=(folder, selection, [])), patch.object(
                    promote.test.admin, 'selected', return_value=True), patch.object(
                    promote.test, 'ready'), patch.object(promote.test, 'verify_running'):
                promote.transfer_receipt(runtime, stage, tag, run, confirm=True)
                (stage / 'promotion.json').unlink()
                promote.transfer_receipt(runtime, stage, tag, run, confirm=False)
                self.assertEqual(promote.verify_promotion(runtime, stage, tag, promote.REGISTRY, run), receipt['images'])
                for changes in ({'source': 'd'*40}, {'files': {**files, 'runtime.env': 'e'*64}}):
                    atomic_json(runtime.state / 'platform-test.json', {**selection, **changes})
                    with self.assertRaises(OperationError):
                        promote.transfer_receipt(runtime, stage, tag, run, confirm=False)
                atomic_json(runtime.state / 'platform-test.json', selection)
                with self.assertRaises(OperationError):
                    promote.transfer_receipt(runtime, stage, tag, '833', confirm=False)
                with patch.dict(images, adminctl=('replaced', 'id-adminctl')), self.assertRaises(OperationError):
                    promote.transfer_receipt(runtime, stage, tag, run, confirm=False)
                runtime.execute.side_effect = None
                runtime.execute.return_value = b'other-image'
                with self.assertRaisesRegex(OperationError, 'container image mismatch'):
                    promote.verify_promotion(runtime, stage, tag, promote.REGISTRY, run)

    def test_image_selection_requires_run_revision_archive_and_digest(self):
        runtime = Mock()
        ref = promote.REGISTRY + '-gateway@sha256:' + 'a' * 64
        labels = {'org.opencontainers.image.revision':'a' * 40,
                  'cn.tellyouwhat.source-run':'732', 'cn.tellyouwhat.source-tar-sha256':'b' * 64}
        for field in [None, *labels, 'digest']:
            item = {'RepoDigests':[ref], 'Config':{'Labels':dict(labels)}, 'Id':'local-image'}
            if field == 'digest':
                item['RepoDigests'] = []
            elif field:
                item['Config']['Labels'][field] = 'changed'
            runtime.execute.return_value = json.dumps([item]).encode()
            def select():
                return promote.image(runtime, 'gateway', 'a' * 40, 'b' * 64, '732', pull=False)
            if field:
                with self.assertRaises(OperationError):
                    select()
            else:
                self.assertEqual(select(), (ref, 'local-image'))

    def test_shared_image_alias_is_exact_and_never_replaces_other_bytes(self):
        test = 'tellyouwhat-platform-test-admin:' + 'a' * 40
        prod = promote.REGISTRY + '-admin:' + 'a' * 40
        self.assertEqual(image_owner([test,prod]), 'shared')
        self.assertIsNone(image_owner([test,prod.replace('admin','worker')]))
        self.assertIsNone(image_owner([test,prod,'outside:latest']))
        runtime = Mock()
        runtime.execute.return_value = b'other-id'
        with patch.object(promote.test, 'image_services', return_value=['admin']):
            with self.assertRaises(OperationError):
                promote.bind_test_images(runtime, None, 'a' * 40, {'admin':('digest','expected')})
        runtime.execute.assert_called_once()

    def test_script_install_failure_reverts_written_members(self):
        import ops_common
        with tempfile.TemporaryDirectory() as path:
            root, source = Path(path)/'live', Path(path)/'new'
            for parent in [root, source]:
                directory = parent/'deploy/tencent'
                directory.mkdir(parents=True)
                for name in ('first.py','second.py'):
                    (directory/name).write_text(parent.name)
            call = ops_common.atomic_text
            def fail_second(path, content):
                if content == 'new' and any(p.read_text() == 'new' for p in path.parent.iterdir()):
                    raise OSError('full')
                call(path, content)
            with patch('ops_common.atomic_text', side_effect=fail_second), self.assertRaises(OSError):
                install_operations(source, root)
            self.assertTrue(all(p.read_text() == 'live' for p in (root/'deploy/tencent').iterdir()))

    def test_business_checks_reject_redirects_empty_catalog_and_open_admin(self):
        with patch('smoke.urllib.request.build_opener') as opener:
            response = opener.return_value.open.return_value
            response.status = 200
            response.read.return_value = b'{"defaultVoiceID":"a","voices":[]}'
            with self.assertRaises(OperationError):
                smoke.check('gateway.example', '/', 200)
            with self.assertRaises(OperationError):
                smoke.check('admin.example', '/', 401, 'authentication_required')
            response.read.return_value = b'{"defaultVoiceID":"a","voices":[{"id":"a"}]}'
            smoke.check('gateway.example', '/', 200)
            response.status = 302
            with self.assertRaises(OperationError):
                smoke.check('gateway.example', '/', 200)
