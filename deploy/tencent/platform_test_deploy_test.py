import hashlib
import base64
import copy
import io
import json
import os
import signal
import subprocess
import sys
import shutil
from contextlib import nullcontext
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest.mock import Mock, patch

import platform_test_deploy as dev
from ops_common import OperationError

READ_ALOUD_MIGRATIONS = ('0068_journal_read_aloud_quota.sql', '0069_journal_voice_catalog.sql',
                         '0070_journal_read_aloud_consent.sql', '0071_journal_simulator_read_aloud_consents.sql')


class PlatformTestBootstrapTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name) / 'backend'
        self.root.mkdir(mode=0o700)
        self.source = 'a' * 40
        self.folder = self.root / '.platform-test/releases' / self.source
        self.folder.mkdir(parents=True, mode=0o700)
        for parent in (self.folder.parent, self.folder.parent.parent):
            parent.chmod(0o700)
        self.runtime = Mock(root=self.root, state=self.root / '.operations', config={})
        self.runtime.state.mkdir()
        scripts = self.root / 'deploy/tencent'
        scripts.mkdir(parents=True, mode=0o755)
        scripts.parent.chmod(0o755)
        for path in Path(__file__).resolve().parent.glob('*.py'):
            if not path.name.endswith('_test.py'):
                shutil.copy2(path, scripts / path.name)
        producer = self.root.parent / 'registered-producer'
        shutil.copytree(self.root / 'deploy', producer / 'deploy')
        producer_file = patch.object(dev, '__file__', str(producer / 'deploy/tencent/platform_test_deploy.py'))
        producer_file.start(); self.addCleanup(producer_file.stop)
        producer_imports = patch.dict(os.environ, {'PYTHONPATH': str(producer / 'deploy/tencent') + os.pathsep + os.environ.get('PYTHONPATH', '')})
        producer_imports.start(); self.addCleanup(producer_imports.stop)
        (self.runtime.state / 'blue-green.json').write_text('{"phase":"STABLE","current":{"path":"production"}}')
        for name in ('operations', 'deployment'):
            (self.runtime.state / (name + '.lock')).touch(mode=0o600)
        self.app = {}
        self.app['PAYLOAD_ENCRYPTION_KEY'] = base64.b64encode(b'p' * 32).decode()
        self.compose = {'PLATFORM_TEST_ENV_FILE': str(self.folder / 'runtime.env'), 'PLATFORM_TEST_IMAGE_TAG': self.source,
                        'PLATFORM_TEST_API_PORT': '18790', 'PLATFORM_TEST_NETWORK_CIDR': '172.29.93.0/24',
                        'PLATFORM_TEST_MYSQL_PASSWORD': '1' * 64, 'PLATFORM_TEST_MYSQL_ROOT_PASSWORD': '2' * 64,
                        'PLATFORM_TEST_REDIS_PASSWORD': '3' * 64}
        self.write_archive()
        (self.folder / 'compose.platform-test.yaml').write_bytes(b'name: fixture\n')
        self.enable_health()

    def write_archive(self, explicit_apps=True, migration=b'x'):
        with tarfile.open(self.folder / 'source.tar', 'w') as archive:
            for name in ('go.mod', 'go.sum', 'cmd/gateway/main.go',
                         'cmd/migrate/main.go', 'compose.platform-test.yaml', 'migrations/0001_example.sql',
                         'internal/config/platform.go'):
                data = b'name: fixture\n' if name == 'compose.platform-test.yaml' else b'x'
                if name == 'internal/config/platform.go' and explicit_apps:
                    data = b'value("PLATFORM_APPS", "health,journal")'
                if name.startswith('migrations/'):
                    data = migration
                item = tarfile.TarInfo(name)
                item.size = len(data)
                archive.addfile(item, io.BytesIO(data))

    def enable_health(self):
        self.app.update(PLATFORM_APPS='health',
                        HEALTH_APPLE_BUNDLE_ID='cn.tellyouwhat.healthapp.dev', HEALTH_APPLE_TEAM_ID='T6DD96HY2B',
                        HEALTH_API_HOSTS=dev.HEALTH_HOST, HEALTH_APP_ATTEST_ENV='production', HEALTH_ALLOWED_APP_BUILDS='4',
                        HEALTH_SCHEMA_MANIFEST_PATH='/config/schema-manifest.json',
                        HEALTH_ARK_BASE_URL='https://ark.cn-beijing.volces.com', HEALTH_ARK_API_KEY='health-test-key',
                        HEALTH_ARK_MAX_INPUT_CNY_PER_MILLION='12', HEALTH_ARK_MAX_OUTPUT_CNY_PER_MILLION='30',
                        TOS_ENDPOINT='https://tos-cn-beijing.volces.com', TOS_REGION='cn-beijing', TOS_BUCKET='health-ai-test',
                        TOS_ACCESS_KEY='test-access', TOS_SECRET_KEY='test-secret')
        self.app.update({k: 'ep-health-test' for k in dev.HEALTH_ENDPOINTS})
        self.runtime.config = {k: 'production-' + k for k in ('HEALTH_ARK_API_KEY', 'TOS_ACCESS_KEY', 'TOS_SECRET_KEY', *dev.HEALTH_ENDPOINTS)}
        self.save()

    def register_current_test(self):
        folder = self.folder
        manifest = json.loads((folder / 'selection.json').read_text())
        dev.atomic_json(self.runtime.state / 'platform-test.json', {
            'source': self.source, 'release': str(folder), 'files': manifest['files'],
            'migrations': 1, 'latest_migration': '0001_example.sql'})
        dev.atomic_json(self.runtime.state / 'artifact-owners/platform-test.json', {
            'owner': 'platform-test', 'current': {
                'source': self.source, 'paths': [str(folder)],
                'images': [dev.PROJECT + '-' + service + ':' + self.source for service in dev.image_services(folder)]}})
        self.runtime.lock.side_effect = lambda *args, **kwargs: nullcontext()

        def configuration():
            return dev.read_environment(folder / 'runtime.env')

        self.running_config = configuration()
        worker_config = dev.read_environment(folder / 'runtime.env')
        image_id = 'sha256:' + 'd' * 64

        def execute(label, command, **kwargs):
            if label == 'test-build-image':
                return json.dumps([{'Id': image_id, 'Config': {'Labels': {
                    'org.opencontainers.image.revision': self.source,
                    'cn.tellyouwhat.source-tar-sha256': manifest['files']['source.tar']}}}])
            if label in ('test-build-gateway', 'test-build-ready-gateway', 'test-build-ready-worker'):
                service = 'worker' if label.endswith('-worker') else 'gateway'
                env = {**(worker_config if service == 'worker' else self.running_config), 'APP_ENV': 'development'}
                container = {'Image': image_id, 'State': {'Running': True}, 'Config': {
                    'User': '65532:65532', 'Image': dev.PROJECT + '-' + service + ':' + self.source,
                    'Labels': {'com.docker.compose.project': dev.PROJECT}}}
                if service == 'gateway' and dev.recording.available(folder):
                    env['JOURNAL_RECORDING_ROOT'] = dev.recording.ROOT
                    container['Mounts'] = [{'Type': 'bind', 'Source': dev.recording.ROOT,
                                            'Destination': dev.recording.ROOT, 'RW': True}]
                container['Config']['Env'] = [k + '=' + v for k, v in env.items()]
                return json.dumps([container])
            if label == 'test-build-ready-worker-status':
                return '{"httpEnabled":true,"backgroundEnabled":true}'
            if label == 'test-build-apply':
                self.assertEqual(command[-8:], [
                    'up', '-d', '--no-build', '--pull', 'never', '--no-deps', '--force-recreate', 'gateway'
                ])
                self.running_config = configuration()
                return b''
            self.fail(f'unexpected operation in build admission: {label}')

        self.runtime.execute.side_effect = execute
        return manifest

    def test_journal_build_admits_only_one_value_and_reuses_current_image(self):
        self.enable_journal()
        original = self.register_current_test()
        config = self.folder / 'runtime.env'
        old_config = config.read_bytes()
        owner = self.runtime.state / 'artifact-owners/platform-test.json'
        old_owner = owner.read_bytes()
        with patch.object(dev, 'ready'):
            result = dev.admit_test_build(self.runtime, self.source, 'journal', '21')
            self.assertTrue(result['changed'])
            self.assertTrue(result['running_configuration_verified'])
            self.assertFalse(dev.admit_test_build(self.runtime, self.source, 'journal', '21')['changed'])
        self.assertEqual(config.read_bytes(), old_config.replace(b'JOURNAL_ALLOWED_APP_BUILDS=20\n',
                                                               b'JOURNAL_ALLOWED_APP_BUILDS=20,21\n'))
        _, selected, _ = dev.selection(self.runtime, self.source)
        self.assertEqual(selected, {**original, 'files': {**original['files'],
                         'runtime.env': hashlib.sha256(config.read_bytes()).hexdigest()}})
        state = json.loads((self.runtime.state / 'platform-test.json').read_text())
        self.assertEqual(state['source'], self.source)
        self.assertEqual(state['files'], selected['files'])
        self.assertEqual(owner.read_bytes(), old_owner)
        self.assertEqual(self.running_config['JOURNAL_ALLOWED_APP_BUILDS'], '20,21')
        self.assertFalse((self.runtime.state / dev.BUILD_ADMISSION_PENDING).exists())
        self.assertEqual(sum(c.args[0] == 'test-build-apply' for c in self.runtime.execute.call_args_list), 1)
        self.assertEqual([c.args for c in self.runtime.lock.call_args_list], [(), ('deployment',)] * 2)

    def test_journal_build_restores_original_on_readiness_failure(self):
        self.enable_journal()
        original = self.register_current_test()
        config = self.folder / 'runtime.env'
        old_config = config.read_bytes()
        with patch.object(dev, 'ready', side_effect=[OperationError('controlled not ready'), None]), \
                self.assertRaisesRegex(OperationError, 'controlled not ready'):
            dev.admit_test_build(self.runtime, self.source, 'journal', '21')
        self.assertEqual(config.read_bytes(), old_config)
        self.assertEqual(dev.selection(self.runtime, self.source)[1], original)
        self.assertEqual(self.running_config['JOURNAL_ALLOWED_APP_BUILDS'], '20')
        self.assertFalse((self.runtime.state / dev.BUILD_ADMISSION_PENDING).exists())

    def test_journal_build_recovers_interrupted_config_write_on_retry(self):
        self.enable_journal()
        original = self.register_current_test()
        marker = self.runtime.state / dev.BUILD_ADMISSION_PENDING
        dev.atomic_json(marker, {'source': self.source, 'app': 'journal', 'before': '20', 'build': '21', 'files': original['files']})
        config = self.folder / 'runtime.env'
        dev.atomic_text(config, config.read_text().replace('JOURNAL_ALLOWED_APP_BUILDS=20\n',
                                                           'JOURNAL_ALLOWED_APP_BUILDS=20,21\n'))
        with patch.object(dev, 'ready'):
            self.assertTrue(dev.admit_test_build(self.runtime, self.source, 'journal', '21')['changed'])
        self.assertEqual(self.running_config['JOURNAL_ALLOWED_APP_BUILDS'], '20,21')
        self.assertFalse(marker.exists())

    def test_journal_build_rejects_unregistered_or_invalid_input_before_docker(self):
        self.enable_journal()
        self.register_current_test()
        for build in ('', '0', '21,22', '21\nAPP_ENV=production'):
            with self.assertRaisesRegex(OperationError, 'positive numeric'):
                dev.admit_test_build(self.runtime, self.source, 'journal', build)
        owner = self.runtime.state / 'artifact-owners/platform-test.json'
        owner_data = json.loads(owner.read_text())
        owner_data['current']['source'] = 'b' * 40
        dev.atomic_json(owner, owner_data)
        with self.assertRaisesRegex(OperationError, 'registered active test release'):
            dev.admit_test_build(self.runtime, self.source, 'journal', '21')
        self.runtime.execute.assert_not_called()

    def test_health_accepts_preview_number_and_preserves_it_on_next_admission(self):
        self.enable_journal()
        self.register_current_test()
        with patch.object(dev, 'ready'):
            for build in ('2.4.1', '2.5.1'):
                self.assertTrue(dev.admit_test_build(self.runtime, self.source, 'health', build)['changed'])
            self.assertFalse(dev.admit_test_build(self.runtime, self.source, 'health', '2.4.1')['changed'])
            for bad in ('2..1', '2.4.1.3', '2.4,1', '2.4.1\n'):
                with self.assertRaises(OperationError):
                    dev.admit_test_build(self.runtime, self.source, 'health', bad)
        self.assertEqual(self.running_config['HEALTH_ALLOWED_APP_BUILDS'], '4,2.4.1,2.5.1')
        self.assertEqual(self.running_config['JOURNAL_ALLOWED_APP_BUILDS'], '20')

    def test_each_api_app_updates_only_its_own_list(self):
        self.enable_journal()
        self.register_current_test()
        for app in ('health', 'journal'):
            key = app.upper() + '_ALLOWED_APP_BUILDS'
            config = self.folder / 'runtime.env'
            original = dev.read_environment(config)
            with self.subTest(app=app), patch.object(dev, 'ready'):
                result = dev.admit_test_build(self.runtime, self.source, app, '21')
                self.assertTrue(result['changed'])
                self.assertEqual(dev.read_environment(config), {**original, key: original[key] + ',21'})

    def test_admit_build_cli_uses_active_image_without_deployment(self):
        from contextlib import redirect_stdout
        self.enable_journal()
        self.register_current_test()
        output = io.StringIO()
        args = ['platform_test_deploy.py', '--source', self.source, '--admit-build', 'journal', '20']
        with patch.object(sys, 'argv', args), patch.object(dev, 'Runtime', return_value=self.runtime), \
                patch.object(dev, 'development_deploy') as deploy, patch.object(dev, 'ready'), redirect_stdout(output):
            dev.main()
        result = json.loads(output.getvalue())
        self.assertEqual((result['app'], result['build'], result['test_source']), ('journal', '20', self.source))
        self.assertTrue(result['verified'] and result['running_configuration_verified'])
        self.assertFalse(result['changed'])
        deploy.assert_not_called()

    def test_check_build_cli_never_repairs_or_admits(self):
        from contextlib import redirect_stdout
        self.enable_journal()
        self.register_current_test()
        args = ['platform_test_deploy.py', '--source', self.source, '--check-build', 'journal', '20']
        with patch.object(sys, 'argv', args), patch.object(dev, 'Runtime', return_value=self.runtime), \
                patch.object(dev, 'recover_build_admission') as recover, patch.object(dev, 'apply_test_build') as apply, \
                patch.object(dev, 'ready'), redirect_stdout(io.StringIO()) as output:
            dev.main()
            result = json.loads(output.getvalue())
            self.assertTrue(result['verified'])
            self.assertFalse(result['changed'])
            args[-1] = '21'
            with self.assertRaisesRegex(OperationError, 'not admitted'):
                dev.main()
            args[-1] = '20'
            (self.runtime.state / dev.BUILD_ADMISSION_PENDING).touch()
            with self.assertRaisesRegex(OperationError, 'pending'):
                dev.main()
            recover.assert_not_called()
            apply.assert_not_called()

    def test_admission_rejects_local_apps_and_stale_gateways(self):
        self.enable_journal()
        original = self.register_current_test()
        for app in ('birthday', 'albums'):
            with self.assertRaisesRegex(OperationError, 'unknown Ad Hoc'):
                dev.admit_test_build(self.runtime, self.source, app, '21')
        self.runtime.execute.assert_not_called()
        self.running_config['JOURNAL_ALLOWED_APP_BUILDS'] = '18'
        with self.assertRaisesRegex(OperationError, 'running test gateway'):
            dev.admit_test_build(self.runtime, self.source, 'journal', '21')
        self.assertEqual(dev.selection(self.runtime, self.source)[1], original)

    def enable_journal(self):
        self.enable_health()
        self.app.update(dev.journal.FIXED)
        self.app.update(PLATFORM_APPS='health,journal', JOURNAL_ALLOWED_APP_BUILDS='20', JOURNAL_RECORDING_ENABLED='false')
        for key in dev.journal.RESOURCE_KEYS:
            self.app[key] = 'ep-journal-test' if key.endswith('_MODEL_ID') else 'journal-test-key'
        self.app['JOURNAL_IMAGE_MAX_COST_NANOS'] = '100000000'
        approved = self.root.parent / 'journal-development/runtime.env'
        approved.parent.mkdir(mode=0o700, exist_ok=True)
        approved.write_text(''.join(source + '=' + self.app[key] + '\n' for key, source in dev.journal.RESOURCE_KEYS.items()))
        approved.chmod(0o600)
        self.save()

    def add_illustration_migration(self, contents=None, name='0065_journal_illustration_jobs.sql'):
        if contents is None:
            fixture = Path(__file__).resolve().parent / 'testdata/registered-recovery-schema' / name
            contents = (fixture if fixture.is_file() else Path(__file__).resolve().parents[2] / 'migrations' / name).read_bytes()
        with tarfile.open(self.folder / 'source.tar', 'a') as archive:
            item = tarfile.TarInfo('migrations/' + name)
            item.size = len(contents)
            archive.addfile(item, io.BytesIO(contents))
        self.save()

    def enable_read_aloud(self, *, previous=False):
        self.enable_journal()
        self.app.update(JOURNAL_TTS_ENABLED='true', JOURNAL_TTS_API_KEY_FILE=dev.journal.KEY_FILE,
                        JOURNAL_TTS_MONTHLY_CHARACTERS='10000', JOURNAL_TTS_PREVIEW_DAILY_CHARACTERS='1000',
                        JOURNAL_READ_ALOUD_SIMULATOR_CREDENTIALS_FILE=dev.journal.SIMULATOR_FILE)
        name = dev.journal.READ_ALOUD_OVERLAY
        path = Path(__file__).parent / 'testdata/previous-platform-read-aloud-test.yaml' if previous else Path(__file__).resolve().parents[2] / name
        body = path.read_bytes()
        (self.folder / name).write_bytes(body)
        with tarfile.open(self.folder / 'source.tar', 'a') as archive:
            item = tarfile.TarInfo(name)
            item.size = len(body)
            archive.addfile(item, io.BytesIO(body))
        self.save()

    def set_topology(self, *, mounted):
        root = Path(__file__).resolve().parents[2]
        path = root / ('compose.platform-test.yaml' if mounted else 'deploy/tencent/testdata/platform-test-before-recording.yaml')
        data = path.read_bytes()
        with tarfile.open(self.folder / 'source.tar') as archive:
            entries = [(m.name, archive.extractfile(m).read()) for m in archive.getmembers()]
        with tarfile.open(self.folder / 'source.tar', 'w') as archive:
            for name, content in entries:
                if name == 'compose.platform-test.yaml':
                    content = data
                item = tarfile.TarInfo(name)
                item.size = len(content)
                archive.addfile(item, io.BytesIO(content))
        (self.folder / 'compose.platform-test.yaml').write_bytes(data)
        self.save()

    def save(self):
        for name, values in [('runtime.env', self.app), ('compose.env', self.compose)]:
            (self.folder / name).write_text(''.join(k + '=' + v + '\n' for k, v in values.items()))
        record = {'source': self.source, 'files': {n: hashlib.sha256((self.folder / n).read_bytes()).hexdigest() for n in dev.selection_files(self.folder)}}
        (self.folder / 'selection.json').write_text(json.dumps(record))
        for p in self.folder.iterdir():
            p.chmod(0o600)

    def test_promotion_clones_only_the_registered_test_inputs_and_reuses_staging(self):
        import promote
        self.enable_journal()
        stage = self.root / (".incoming-" + "b" * 40)
        stage.mkdir()
        (stage / "source.tar").write_bytes((self.folder / 'source.tar').read_bytes())
        (stage / "source.tar").chmod(0o600)
        (stage / ".env.production").write_text("PRODUCTION_INPUT=do-not-copy")
        previous = {"source": self.source, "release": str(self.folder),
                    "files": json.loads((self.folder / "selection.json").read_text())["files"]}
        with patch.object(promote, "verify_bundle"):
            for _ in range(2):
                folder, checksum = promote.stage_selection(self.runtime, stage, "b" * 40, previous)
                self.assertEqual((folder / "runtime.env").read_bytes(), (self.folder / "runtime.env").read_bytes())
                self.assertFalse((folder / ".env.production").exists())
                self.assertEqual(dev.read_environment(folder / "compose.env")["PLATFORM_TEST_IMAGE_TAG"], "b" * 40)
            (stage / "source.tar").write_bytes(b"changed")
            with self.assertRaisesRegex(OperationError, "archive differs"):
                promote.stage_selection(self.runtime, stage, "b" * 40, previous)

    def provision_audio(self):
        self.enable_journal()
        self.set_topology(mounted=True)
        config = self.root / '.platform-test/journal-audio.env'
        config.write_text('JOURNAL_AUDIO_STORY_API_KEY=dedicated-test-audio-secret\n'
                          'JOURNAL_AUDIO_STORY_NANOS_PER_SECOND=16666667\n')
        config.chmod(0o600)
        return config

    def prepare_rotation(self):
        self.enable_read_aloud()
        self.set_topology(mounted=True)
        self.enable_admin()
        self.compose.update(PLATFORM_TEST_JOURNAL_AUDIO_STORY_API_KEY='dedicated-test-audio-secret',
                            PLATFORM_TEST_JOURNAL_AUDIO_STORY_NANOS_PER_SECOND='16666667')
        self.save()
        self.prepare_update()
        self.previous['files'] = json.loads((self.old_folder / 'selection.json').read_text())['files']
        (self.runtime.state / 'platform-test.json').write_text(json.dumps(self.previous))
        self.approval = self.root / dev.volcengine.APPROVAL
        self.approved = {k: 'new-test-credential-' + k.lower() for k in dev.volcengine.SECRETS}
        self.approved.update(PREVIOUS_SOURCE=self.old_source, TARGET_SOURCE=self.source, TOS_BUCKET='example-ai-test',
                             JOURNAL_AUDIO_STORY_NANOS_PER_SECOND='16666667',
                             JOURNAL_IMAGE_MAX_COST_NANOS=self.app['JOURNAL_IMAGE_MAX_COST_NANOS'])
        self.approved.update({k: 'ep-new-' + str(i) for i, k in enumerate(sorted(
            dev.HEALTH_ENDPOINTS | dev.volcengine.JOURNAL_ENDPOINTS))})
        self.approved['JOURNAL_VOICE_MODEL_ID'] = self.approved['JOURNAL_ARK_PRO_MODEL_ID']
        self.approved['JOURNAL_IMAGE_API_KEY'] = self.approved['JOURNAL_ARK_API_KEY']
        self.approval.write_text(''.join(k + '=' + v + '\n' for k, v in self.approved.items()))
        self.approval.chmod(0o600)

    def stage_rotation(self):
        import promote
        shutil.rmtree(self.folder)
        stage = self.root / ('.incoming-' + self.source)
        stage.mkdir()
        shutil.copy2(self.old_folder / 'source.tar', stage / 'source.tar')
        with patch.object(promote, 'verify_bundle'):
            result, _ = promote.stage_selection(self.runtime, stage, self.source, self.previous)
            self.assertEqual(result, self.folder)
        self.app = dev.read_environment(self.folder / 'runtime.env')
        self.compose = dev.read_environment(self.folder / 'compose.env')

    def test_volcengine_rotation_preserves_rollback_and_normal_following_release(self):
        import promote
        self.prepare_rotation()
        original = {p.name: p.read_bytes() for p in self.old_folder.iterdir()}
        self.stage_rotation()
        self.assertEqual(self.app['TOS_BUCKET'], 'example-ai-test')
        self.assertEqual(self.app['JOURNAL_TTS_API_KEY_FILE'], '/journal-read-aloud/api-key-v2.txt')
        self.assertEqual(self.compose['PLATFORM_TEST_JOURNAL_AUDIO_STORY_API_KEY'], self.approved[dev.volcengine.AUDIO])
        self.assertNotIn(dev.volcengine.AUDIO, self.app)
        self.assertEqual(self.app['PAYLOAD_ENCRYPTION_KEY'], dev.read_environment(self.old_folder / 'runtime.env')['PAYLOAD_ENCRYPTION_KEY'])
        self.assertEqual(self.update()['previous'], self.previous)
        self.assertEqual(original, {p.name: p.read_bytes() for p in self.old_folder.iterdir()})
        next_tag = 'c' * 40
        stage = self.root / ('.incoming-' + next_tag)
        stage.mkdir()
        shutil.copy2(self.folder / 'source.tar', stage / 'source.tar')
        with patch.object(promote, 'verify_bundle'):
            after, _ = promote.stage_selection(self.runtime, stage, next_tag,
                json.loads((self.runtime.state / 'platform-test.json').read_text()))
        self.assertEqual(self.app, dev.read_environment(after / 'runtime.env'))
        self.assertFalse(dev.volcengine.rotating(self.runtime, self.folder, after))

    def test_volcengine_rotation_rejects_unapproved_or_cross_environment_credentials(self):
        self.prepare_rotation()
        original = self.approval.read_text()
        for old, new in [(self.old_source, 'd' * 40), (self.source, 'c' * 40),
                         ('example-ai-test', 'example-ai'), ('example-ai-test', 'example-ai-test\nUNRELATED=bad'),
                         (self.approved[dev.volcengine.AUDIO], self.approved['JOURNAL_SPEECH_API_KEY']),
                         (self.approved['TOS_ACCESS_KEY'], self.runtime.config['HEALTH_ARK_API_KEY'])]:
            self.approval.write_text(original.replace(old, new))
            with self.assertRaises(OperationError):
                dev.volcengine.stage(self.runtime, self.folder, self.old_source, self.source)
        self.approval.write_text(original)
        self.approval.chmod(0o640)
        with self.assertRaises(OperationError):
            dev.volcengine.approved(self.runtime)
        self.approval.chmod(0o600)
        self.stage_rotation()
        self.app['JOURNAL_SPEECH_API_KEY'] = self.approved['HEALTH_ARK_API_KEY']
        self.save()
        with self.assertRaisesRegex(OperationError, 'private approval'):
            self.update()

    def test_volcengine_rotation_cannot_replace_admin_or_database_credentials(self):
        self.prepare_rotation()
        self.stage_rotation()
        self.compose['PLATFORM_TEST_REDIS_PASSWORD'] = 'f' * 64
        self.save()
        with self.assertRaisesRegex(OperationError, 'unrelated configuration'):
            self.update()
        self.compose['PLATFORM_TEST_REDIS_PASSWORD'] = '3' * 64
        dev.volcengine.replace(self.folder / 'admin.env',
                               {'ADMIN_PREVIEW_SIGNING_KEY': base64.b64encode(b'n' * 32).decode().rstrip('=')})
        self.save()
        with self.assertRaisesRegex(OperationError, 'cannot replace private'):
            self.update()

    def test_production_rotation_requires_isolation_and_correct_previous_endpoint_mapping(self):
        self.prepare_rotation()
        self.stage_rotation()
        self.runtime.config.update(IMAGE_TAG=self.old_source, TOS_BUCKET='old-production')
        prod = {k: 'prod-new-' + k for k in dev.volcengine.fields() | {dev.volcengine.AUDIO}}
        prod.update(TOS_BUCKET='example-ai')
        del prod['JOURNAL_VOICE_MODEL_ID']
        prod.update({k.replace('HEALTH_', 'HEALTH_PREVIOUS_', 1): self.runtime.config[k] for k in dev.HEALTH_ENDPOINTS})
        dev.volcengine.check_production(self.runtime, self.source, prod)
        for key, value in [('TOS_BUCKET', 'other'), ('HEALTH_ARK_API_KEY', self.approved['JOURNAL_SPEECH_API_KEY']),
                           ('TOS_ACCESS_KEY', self.runtime.config['TOS_ACCESS_KEY']),
                           ('HEALTH_PREVIOUS_ARK_ENDPOINT_MEAL_TEXT_CAPTURE', 'ep-stale')]:
            with self.assertRaises(OperationError):
                dev.volcengine.check_production(self.runtime, self.source, {**prod, key: value})
        self.runtime.config.update(prod)
        dev.volcengine.check_production(self.runtime, self.source, prod)
        del prod['HEALTH_PREVIOUS_ARK_ENDPOINT_MEAL_TEXT_CAPTURE']
        with self.assertRaisesRegex(OperationError, 'retain historical'):
            dev.volcengine.check_production(self.runtime, self.source, prod)

    def test_audio_is_pinned_only_for_the_selected_gateway_and_not_copied_from_production(self):
        import promote
        settings = self.provision_audio()
        self.prepare_update()
        old = self.old_folder
        # Use the real promotion path, keeping the existing rollback selection.
        shutil.rmtree(self.folder)
        stage = self.root / ('.incoming-' + self.source)
        stage.mkdir()
        shutil.copy2(old / 'source.tar', stage / 'source.tar')
        self.previous['files'] = json.loads((old / 'selection.json').read_text())['files']
        with patch.object(promote, 'verify_bundle'):
            folder, _ = promote.stage_selection(self.runtime, stage, self.source, self.previous)
            promote.stage_selection(self.runtime, stage, self.source, self.previous)
        self.assertEqual((folder / 'runtime.env').read_bytes(), (old / 'runtime.env').read_bytes())
        self.assertNotIn('AUDIO_STORY', (old / 'compose.env').read_text())
        self.assertEqual(dev.journal.audio_settings(dev.read_environment(folder / 'compose.env')),
                         dev.read_environment(settings))
        self.assertEqual(self.update()['previous']['source'], self.old_source)
        container = {'Config': {'Env': settings.read_text().splitlines()}}
        for service in ('worker', 'admin'):
            with self.assertRaises(OperationError):
                dev.journal.verify_audio(container, folder, service)
        with self.assertRaises(OperationError):
            dev.journal.verify_audio({'Config': {}}, folder, 'gateway')
        with (folder / 'compose.env').open('a') as fh:
            fh.write('OTHER=1\n')
        with self.assertRaisesRegex(OperationError, 'changed after selection'):
            dev.selection(self.runtime, self.source)

    def test_audio_requires_private_dedicated_test_settings_and_no_silent_changes(self):
        settings = self.provision_audio()
        valid = settings.read_text()
        for invalid in (valid.splitlines()[0], valid.replace('16666667','0'),
                        valid+'EXTRA=1\n', valid.replace('secret', 'bad$var')):
            settings.write_text(invalid)
            with self.assertRaises(OperationError):
                dev.journal.stage_audio(self.runtime, self.folder)
        settings.write_text(valid)
        settings.chmod(0o640)
        with self.assertRaises(OperationError):
            dev.journal.stage_audio(self.runtime, self.folder)
        settings.chmod(0o600)
        with patch.dict(self.runtime.config, JOURNAL_AUDIO_STORY_API_KEY='dedicated-test-audio-secret'):
            with self.assertRaises(OperationError):
                dev.journal.stage_audio(self.runtime, self.folder)
        dev.journal.stage_audio(self.runtime, self.folder)
        settings.unlink()
        with self.assertRaisesRegex(OperationError, 'rotation'):
            dev.journal.stage_audio(self.runtime, self.folder)
        self.app.update(JOURNAL_AUDIO_STORY_API_KEY='dedicated-test-audio-secret')
        with self.assertRaises(OperationError):
            dev.journal.validate(self.app)

    def test_rejects_images_from_different_source(self):
        self.runtime.execute.return_value = b'[{"Config":{"Labels":{}}}]'
        with self.assertRaisesRegex(OperationError, 'selected CI archive'):
            dev.require_images(self.runtime, self.folder, {'files':{'source.tar':'abc'}}, self.source)

    def image(self):
        return json.dumps([{'Config': {'Labels': {
            'org.opencontainers.image.revision': self.source,
            'cn.tellyouwhat.source-tar-sha256': hashlib.sha256((self.folder/'source.tar').read_bytes()).hexdigest()}}}]).encode()

    def test_storekit_configuration_is_sandbox_only_and_app_specific(self):
        app = {'PLATFORM_APPS': 'health,journal',
               'HEALTH_APP_STORE_ENV': 'Sandbox',
               'HEALTH_APP_STORE_ISSUER_ID': '1f4f7f07-26b1-4226-9518-5bd19f8440b8',
               'HEALTH_APP_STORE_KEY_ID': 'YTX5GYG2Z5',
               'HEALTH_APP_STORE_PRIVATE_KEY_PATH': dev.STOREKIT_KEY_TARGET,
               'HEALTH_APP_STORE_ROOT_PEM_PATH': '/config/apple-app-store-roots.pem',
               'HEALTH_APP_STORE_APP_APPLE_ID': '6824089036'}
        dev.validate_storekit(app, 'HEALTH', isolated=True)
        historical = {**app, 'HEALTH_APP_STORE_KEY_ID': '4TVBWNCPNR'}
        dev.validate_storekit(historical, 'HEALTH', '0a6a8acd32414df5d55186c4a4f30e42f87f0b5e', isolated=True)
        with self.assertRaises(OperationError):
            dev.validate_storekit(historical, 'HEALTH', isolated=True)
        for key, value in [('HEALTH_APP_STORE_ENV', 'Both'), ('HEALTH_APP_STORE_APP_APPLE_ID', '6804425507'),
                           ('HEALTH_APP_STORE_PRIVATE_KEY_PATH', '/production/key.p8')]:
            with self.subTest(key=key), self.assertRaises(OperationError):
                dev.validate_storekit({**app, key:value}, 'HEALTH', isolated=True)
        with self.assertRaises(OperationError):
            dev.validate_storekit(app, 'HEALTH')

    def test_selected_source_rejects_mixed_identity_credentials_and_configuration(self):
        self.assertEqual(dev.selection(self.runtime, self.source)[2], ['0001_example.sql'])
        for target, key, value in [(self.app, 'HEALTH_APPLE_BUNDLE_ID', 'cn.tellyouwhat.healthapp'),
                                   (self.app, 'HEALTH_APP_ATTEST_ENV', 'development'),
                                   (self.app, 'ARK_MANAGEMENT_API_KEY', 'unexpected'),
                                   (self.app, 'TOS_BUCKET', 'production'),
                                   (self.app, 'DATABASE_DSN', 'production'),
                                   (self.compose, 'PLATFORM_TEST_NETWORK_CIDR', '172.29.92.0/24')]:
            old = target.get(key)
            target[key] = value
            self.save()
            with self.subTest(key=key), self.assertRaises(OperationError):
                dev.selection(self.runtime, self.source)
            if old is None:
                target.pop(key)
            else:
                target[key] = old
        self.save()
        (self.folder / 'source.tar').write_bytes(b'tampered')
        with self.assertRaisesRegex(OperationError, 'changed'):
            dev.selection(self.runtime, self.source)

    def test_private_boundary_and_source_compose_are_checked(self):
        (self.folder / 'runtime.env').chmod(0o640)
        with self.assertRaises(OperationError):
            dev.selection(self.runtime, self.source)
        (self.folder / 'compose.platform-test.yaml').write_bytes(b'other: source\n')
        self.save()
        with self.assertRaisesRegex(OperationError, 'Compose differs'):
            dev.selection(self.runtime, self.source)

    def test_automatic_enrollment_still_requires_approved_builds(self):
        self.save()
        dev.selection(self.runtime, self.source)
        self.app['HEALTH_ALLOWED_APP_BUILDS'] = ''
        self.save()
        with self.assertRaises(OperationError):
            dev.selection(self.runtime, self.source)

    def test_health_requires_its_own_complete_test_resources(self):
        self.enable_health()
        dev.selection(self.runtime, self.source)
        self.assertEqual(dev.running_services(self.folder), ('gateway', 'worker'))
        for key, invalid in [('HEALTH_APPLE_BUNDLE_ID', 'cn.tellyouwhat.healthapp'),
                             ('HEALTH_API_HOSTS', 'api.health.tellyouwhat.cn'),
                             ('TOS_BUCKET', 'health-ai'), ('TOS_SECRET_KEY', ''),
                             ('HEALTH_ARK_ENDPOINT_MEAL_PHOTO_CAPTURE', 'doubao-direct-model'),
                             ('HEALTH_ALLOWED_APP_BUILDS', ''), ('HEALTH_APP_STORE_PRIVATE_KEY_PATH', '/secrets/formal.p8'),
                             ('HEALTH_ARK_MAX_INPUT_CNY_PER_MILLION', ''),
                             ('HEALTH_ARK_MAX_INPUT_CNY_PER_MILLION', '0.8'),
                             ('HEALTH_ARK_MAX_OUTPUT_CNY_PER_MILLION', '8'),
                             ('PLATFORM_APPS', 'health,journal')]:
            old = self.app.get(key)
            self.app[key] = invalid
            self.save()
            with self.subTest(key=key), self.assertRaises(OperationError):
                dev.selection(self.runtime, self.source)
            if old is None:
                self.app.pop(key)
            else:
                self.app[key] = old

    def execute(self, label, command, **kwargs):
        if label == "platform-test-image-check": return self.image()
        if label == 'platform-test-schema':
            return b'1\t0001_example.sql\n2\n0\n'
        if label.endswith('-worker-status'):
            return b'{"httpEnabled":true,"backgroundEnabled":true}'
        if label in ('platform-test-running-gateway', 'platform-test-running-worker'):
            service = 'worker' if label.endswith('-worker') else 'gateway'
            return json.dumps([{'State': {'Running': True, 'OOMKilled': False}, 'RestartCount': 0,
                                'Config': {'Image': dev.PROJECT + '-' + service + ':' + self.source}}]).encode()
        return b''

    def activate(self):
        with patch.object(dev.fcntl, 'flock', side_effect=BlockingIOError), patch.object(dev, 'assert_route'), patch.object(dev, 'ready'):
            return dev.activate(self.runtime, self.source)

    def test_fresh_stack_starts_only_health_and_preserves_existing_services(self):
        self.runtime.execute.side_effect = self.execute
        result = self.activate()
        self.assertEqual(result['apps'], ['health'])
        self.assertFalse(result['real_app_attest_verified'])
        commands = [c.args[1] for c in self.runtime.execute.call_args_list]
        self.assertFalse(any('down' in c or '--volumes' in c for c in commands))
        starts = [c for c in commands if 'up' in c]
        self.assertEqual(starts[-1][-2:], ['gateway', 'worker'])
        with self.assertRaisesRegex(OperationError, 'already exists'):
            self.activate()

    def test_failed_start_keeps_database_and_stops_only_new_services(self):
        self.runtime.execute.side_effect = self.execute
        with patch.object(dev.fcntl, 'flock', side_effect=BlockingIOError), patch.object(dev, 'assert_route'), \
                patch.object(dev, 'ready', side_effect=OperationError('not ready')):
            with self.assertRaisesRegex(OperationError, 'not ready'):
                dev.activate(self.runtime, self.source)
        self.assertFalse((self.runtime.state / 'platform-test.json').exists())
        self.assertEqual(self.runtime.execute.call_args.args[1][-5:], ['stop', '-t', '30', 'gateway', 'worker'])

    def test_unlocked_execution_and_preexisting_data_are_rejected_before_build(self):
        with self.assertRaisesRegex(OperationError, 'both owner locks'):
            dev.activate(self.runtime, self.source)
        self.runtime.execute.side_effect = lambda label, *a, **k: b'volume' if label == 'platform-test-volumes' else b''
        with self.assertRaisesRegex(OperationError, 'already exists'):
            self.activate()
        self.assertFalse(any(c.args[0].startswith('platform-test-build') for c in self.runtime.execute.call_args_list))

    def prepare_update(self):
        self.old_source, self.old_folder = self.source, self.folder
        self.previous = {'source': self.source, 'release': str(self.folder), 'migrations': 1, 'latest_migration': '0001_example.sql'}
        (self.runtime.state / 'platform-test.json').write_text(json.dumps(self.previous))
        (self.runtime.state / 'platform-test.json').chmod(0o600)
        owner = self.runtime.state / 'artifact-owners/platform-test.json'
        owner.parent.mkdir()
        owner.write_text(json.dumps({'current': {'source': self.source, 'paths': [str(self.folder)]}}))
        owner.chmod(0o600)
        self.source = 'b' * 40
        self.folder = self.old_folder.parent / self.source
        shutil.copytree(self.old_folder, self.folder)
        self.compose.update(PLATFORM_TEST_ENV_FILE=str(self.folder / 'runtime.env'), PLATFORM_TEST_IMAGE_TAG=self.source)
        if dev.admin.selected(self.folder):
            self.compose['PLATFORM_TEST_ADMIN_ENV_FILE'] = str(self.folder / 'admin.env')
        self.app['HEALTH_ALLOWED_APP_BUILDS'] = '4'
        self.save()
        self.runtime.backups = self.root / 'backups'
        def execute(label, command, **kwargs):
            if label == "platform-test-image-check": return self.image()
            if label in ('platform-test-update-running-admin', 'platform-test-update-check-admin', 'platform-test-rollback-check-admin'):
                folder = self.folder if label.startswith('platform-test-update-check') else self.old_folder
                return json.dumps([self.admin_container(folder)]).encode()
            if label.endswith('-worker-status'):
                return b'{"httpEnabled":true,"backgroundEnabled":true}'
            if label in ('platform-test-update-running-gateway', 'platform-test-update-check-gateway',
                         'platform-test-rollback-check-gateway', 'platform-test-update-check-worker',
                         'platform-test-update-running-worker', 'platform-test-rollback-check-worker'):
                source = self.source if label.startswith('platform-test-update-check') else self.old_source
                service = 'worker' if label.endswith('-worker') else 'gateway'
                container = {'State': {'Running': True}, 'RestartCount': 0,
                             'Config': {'Image': dev.PROJECT + '-' + service + ':' + source}}
                folder = self.folder if source == self.source else self.old_folder
                if service == 'gateway' and dev.recording.available(folder):
                    container['Config'].update(User='65532:65532', Env=['APP_ENV=development', 'JOURNAL_RECORDING_ROOT=' + dev.recording.ROOT])
                    container['Mounts'] = [{'Type': 'bind', 'Source': dev.recording.ROOT,
                                            'Destination': dev.recording.ROOT, 'RW': True}]
                if service == 'gateway':
                    audio = dev.journal.audio_settings(dev.read_environment(folder / 'compose.env'))
                    container['Config'].setdefault('Env', []).extend(k+'='+v for k,v in audio.items())
                if dev.journal.read_aloud_selected(folder):
                    env = dict(e.split('=', 1) for e in container['Config'].get('Env', []))
                    if service == 'gateway':
                        env['APP_ENV'] = 'development'
                        env.update({k: v for k, v in dev.read_environment(folder / 'runtime.env').items() if k in dev.journal.READ_ALOUD_SETTINGS})
                        container['Config']['User'] = '65532:65532'
                        container.setdefault('Mounts', []).append({'Type': 'bind', 'Source': str(dev.journal.PRIVATE_BASE / 'development'),
                                                                  'Destination': '/journal-read-aloud', 'RW': False})
                        if dev.journal.read_aloud_digest(folder) == dev.journal.READ_ALOUD_OVERLAY_SHA256:
                            key = dev.read_environment(folder / 'compose.env').get('PLATFORM_TEST_TTS_KEY_NAME', 'api-key.txt')
                            container['Mounts'].append({'Type': 'bind', 'Source': str(dev.journal.PRIVATE_BASE / 'development' / key),
                                                        'Destination': '/journal-read-aloud/api-key.txt', 'RW': False})
                    else:
                        env.update({k: 'false' if k == 'JOURNAL_TTS_ENABLED' else '' for k in dev.journal.READ_ALOUD_SETTINGS})
                    container['Config']['Env'] = [k + '=' + v for k, v in env.items()]
                return json.dumps([container]).encode()
            if label == 'platform-test-update-schema':
                return b'1\t0001_example.sql\n'
            if label == 'platform-test-migration-names':
                return b'0001_example.sql\n'
            return b''
        self.runtime.execute.side_effect = execute

    def update(self, *, ready_error=None, backup_error=None):
        with patch.object(dev.fcntl, 'flock', side_effect=BlockingIOError), patch.object(dev, 'assert_route'), \
                patch.object(dev, 'ready', side_effect=ready_error), \
                patch('ops_backup.create_backup', return_value={'filename': 'verified-checkpoint'}, side_effect=backup_error), \
                patch('ops_backup.verify_backup', return_value={'recovery_platform_test': {'state.json': 'verified'}}):
            return dev.activate(self.runtime, self.source, self.old_source)

    def test_normal_update_uses_no_backup_and_preserves_existing_database(self):
        self.prepare_update()
        result = self.update(backup_error=AssertionError('normal update attempted a backup'))
        self.assertEqual(result['previous'], self.previous)
        self.assertNotIn('pre_update_backup', result)
        commands = [c.args[1] for c in self.runtime.execute.call_args_list]
        starts = [c for c in commands if 'up' in c]
        self.assertEqual(len(starts), 1)
        self.assertEqual(starts[0][-5:], ['-d', '--no-build', '--no-deps', 'gateway', 'worker'])
        self.assertFalse(any('down' in c or '--volumes' in c or 'run' in c for c in commands))

    def test_update_rejects_changed_credentials_before_build(self):
        self.prepare_update()
        self.app['HEALTH_ARK_API_KEY'] = 'changed-provider'
        self.save()
        with self.assertRaisesRegex(OperationError, 'unrelated configuration'):
            self.update()
        self.assertFalse(any(c.args[0].startswith('platform-test-build') for c in self.runtime.execute.call_args_list))

    def test_failed_update_restores_old_configuration_without_replacing_state(self):
        self.prepare_update()
        with self.assertRaisesRegex(OperationError, 'not ready'):
            self.update(ready_error=[OperationError('not ready'), None])
        self.assertEqual(json.loads((self.runtime.state / 'platform-test.json').read_text()), self.previous)
        rollback = next(c.args[1] for c in self.runtime.execute.call_args_list if c.args[0] == 'platform-test-update-rollback')
        self.assertIn(str(self.old_folder / 'compose.env'), rollback)
        self.assertEqual(rollback[-5:], ['-d', '--no-build', '--no-deps', 'gateway', 'worker'])

    def test_health_admission_starts_and_registers_worker_without_changing_existing_database(self):
        self.prepare_update()
        self.enable_health()
        result = self.update()
        self.assertEqual(result['apps'], ['health'])
        self.assertEqual(result['previous'], self.previous)
        commands = [c.args[1] for c in self.runtime.execute.call_args_list]
        start = next(c for c in commands if 'up' in c)
        self.assertEqual(start[-2:], ['gateway', 'worker'])
        self.assertFalse(any('down' in c or '--volumes' in c or 'run' in c for c in commands))
        self.assertFalse(any('build' in c for c in commands))
        self.assertEqual(sum('inspect' in c and 'image' in c for c in commands), 3)

    def test_health_bootstrap_also_checks_worker_and_rejects_shared_credentials(self):
        self.enable_health()
        self.runtime.execute.side_effect = self.execute
        self.app['TOS_ACCESS_KEY'] = self.runtime.config['TOS_ACCESS_KEY']
        self.save()
        with self.assertRaisesRegex(OperationError, 'differ from verified production'):
            self.activate()
        self.app['TOS_ACCESS_KEY'] = 'test-access'
        self.save()
        result = self.activate()
        self.assertEqual(result['apps'], ['health'])
        self.assertIn('platform-test-running-worker-status', [c.args[0] for c in self.runtime.execute.call_args_list])

    def test_worker_must_report_active_lifecycle_after_startup(self):
        self.enable_health()
        calls = []
        def execute(label, command, **kwargs):
            if label == "platform-test-image-check": return self.image()
            calls.append(label)
            if label.endswith('-worker-status'):
                return b'{"httpEnabled":false,"backgroundEnabled":false}'
            return self.execute(label, command, **kwargs)
        self.runtime.execute.side_effect = execute
        with patch.object(dev.time, 'sleep'), self.assertRaisesRegex(OperationError, 'not accepting work'):
            dev.verify_running(self.runtime, self.folder, self.source, 'platform-test-running')
        self.assertEqual(calls.count('platform-test-running-worker-status'), 30)

    def test_health_admission_rejects_production_resources_before_backup_or_build(self):
        self.prepare_update()
        self.enable_health()
        for key in ('HEALTH_ARK_API_KEY', 'TOS_ACCESS_KEY', 'TOS_SECRET_KEY', *dev.HEALTH_ENDPOINTS):
            old = self.app[key]
            self.app[key] = self.runtime.config[key]
            if key in dev.HEALTH_ENDPOINTS:
                self.runtime.config[key] = self.app[key] = 'ep-production'
            self.save()
            with self.subTest(key=key), self.assertRaisesRegex(OperationError, 'differ from verified production'):
                self.update()
            self.app[key] = old
        self.assertFalse(any(c.args[0].startswith('platform-test-build') for c in self.runtime.execute.call_args_list))

    def test_health_start_failure_restores_existing_gateway_and_worker(self):
        self.prepare_update()
        self.enable_health()
        with self.assertRaisesRegex(OperationError, 'not ready'):
            self.update(ready_error=[OperationError('not ready'), None])
        self.assertEqual(json.loads((self.runtime.state / 'platform-test.json').read_text()), self.previous)
        labels = [c.args[0] for c in self.runtime.execute.call_args_list]
        self.assertNotIn('platform-test-update-stop-added', labels)
        self.assertIn('platform-test-rollback-check-worker', labels)
        self.assertIn('platform-test-rollback-check-gateway', labels)

    def test_admin_cleanup_failure_still_restores_old_gateway_and_reports_failure(self):
        self.enable_journal(); self.enable_read_aloud(); self.prepare_update(); self.enable_admin()
        execute = self.runtime.execute.side_effect
        def fail_admin_stop(label, command, **kwargs):
            if label == 'platform-test-update-stop-added':
                raise OperationError('admin stop failed')
            return execute(label, command, **kwargs)
        self.runtime.execute.side_effect = fail_admin_stop
        with self.assertRaisesRegex(OperationError, 'admin stop failed'):
            self.update(ready_error=[OperationError('not ready'), None])
        self.assertEqual(json.loads((self.runtime.state / 'platform-test.json').read_text()), self.previous)
        self.assertIn('platform-test-rollback-check-gateway', [c.args[0] for c in self.runtime.execute.call_args_list])

    def test_schema_retirement_preserves_complete_receipts_and_rejects_unknown_removals(self):
        import platform_test_schema as schema
        current, retired, added = '0001_current.sql', '0002_retired.sql', '0003_added.sql'
        old, new = [current, retired], [current]
        retired_hash = hashlib.sha256(retired.encode()).hexdigest()
        with patch.object(schema, 'RETIRED_RECEIPTS', retired_hash):
            self.assertEqual(schema.with_retained_receipts(old, old, new), (old, old))
            self.assertEqual(schema.with_retained_receipts(new, new, new), (new, new))
            self.assertEqual(schema.with_retained_receipts(old + [added], new, new + [added]),
                             (old, old + [added]))
            for unexpected in (new, old + ['extra.sql']):
                with self.assertRaises(OperationError):
                    schema.with_retained_receipts(unexpected, old, new)
        with patch.object(schema, 'hashes', side_effect=[{current:'a', retired:'b'}, {current:'a'}]):
            with self.assertRaisesRegex(OperationError, 'cannot be removed'):
                schema.plan(self.folder, self.folder)

    def test_previous_unified_admin_is_readable_only_for_recovery(self):
        self.enable_journal()
        self.enable_read_aloud()
        self.enable_admin()
        overlay = self.folder / dev.admin.OVERLAY
        current = overlay.read_bytes()
        self.assertEqual(dev.admin.settings(self.folder), dev.admin.FIXED)
        self.assertNotIn('AI_PROJECT_MONTHLY_BUDGET_CNY', dev.admin.FIXED)
        marker = b'      JOURNAL_TTS_PROBE_DAILY_CHARACTERS: "10000"\n'
        self.assertIn(marker, current)
        current = current.replace(b'${PLATFORM_TEST_TTS_KEY_NAME:-api-key.txt}', b'api-key.txt')
        self.assertEqual(hashlib.sha256(current).hexdigest(), dev.admin.ORIGINAL_KEY_SHA256)
        prior = current.replace(marker, marker + b'      AI_PROJECT_MONTHLY_BUDGET_CNY: "10"\n')
        overlay.write_bytes(prior)
        self.assertEqual(dev.admin.settings(self.folder), dev.admin.LEGACY_UNIFIED)
        self.assertNotEqual(dev.admin.settings(self.folder), dev.admin.FIXED)
        overlay.write_bytes(prior.replace(b'BUDGET_CNY: "10"', b'BUDGET_CNY: "99"'))
        with self.assertRaises(OperationError):
            dev.admin.settings(self.folder)

    def test_previous_admin_scope_can_only_shrink_to_the_pinned_current_recipe(self):
        self.enable_journal()
        self.enable_read_aloud()
        self.enable_admin()
        overlay = self.folder / dev.admin.OVERLAY
        previous = overlay.read_bytes().replace(b'ADMIN_APPS: health,journal',
              b'ADMIN_APPS: health,journal,retired\n      RETIRED_APP_STORE_CONNECT_ENABLED: "false"')
        self.app.update(PLATFORM_APPS='health,journal,retired', RETIRED_ALLOWED_APP_BUILDS='7')
        overlay.write_bytes(previous)
        with tarfile.open(self.folder / 'source.tar', 'a') as archive:
            entry = tarfile.TarInfo(dev.admin.OVERLAY)
            entry.size = len(previous)
            archive.addfile(entry, io.BytesIO(previous))
        self.save()
        with patch.object(dev.admin, 'PREVIOUS_OVERLAY_SHA256', hashlib.sha256(previous).hexdigest()):
            with self.assertRaisesRegex(OperationError, 'new selections'):
                self.activate()
            self.prepare_update()
            self.app['PLATFORM_APPS'] = 'health,journal'
            self.enable_admin()
            with self.assertRaisesRegex(OperationError, 'unrelated configuration'):
                self.update()
            del self.app['RETIRED_ALLOWED_APP_BUILDS']
            self.save()
            self.assertEqual(self.update()['apps'], ['health', 'journal'])

    def test_configuration_update_rejects_schema_changes(self):
        self.prepare_update()
        self.write_archive(migration=b'ALTER TABLE existing_users DROP COLUMN data;')
        self.save()
        with self.assertRaisesRegex(OperationError, 'database schemas'):
            self.update()

    def test_journal_admission_uses_one_gateway_and_existing_test_resources(self):
        self.prepare_update()
        self.enable_journal()
        result = self.update()
        self.assertEqual(result['apps'], ['health', 'journal'])
        commands = [c.args[1] for c in self.runtime.execute.call_args_list]
        starts = [c for c in commands if 'up' in c]
        self.assertEqual(len(starts), 1)
        self.assertEqual(starts[0][-2:], ['gateway', 'worker'])
        self.assertFalse(any('journal-private-development' in c or 'down' in c for c in commands))

    def enable_admin(self, previous=False):
        values = {'PAYLOAD_ENCRYPTION_KEY': self.app['PAYLOAD_ENCRYPTION_KEY'],
                  'ADMIN_PREVIEW_SIGNING_KEY': base64.b64encode(b's' * 32).decode().rstrip('='),
                  **{key: self.app[key] for key in dev.admin.MODELS}}
        (self.folder / 'admin.env').write_text(''.join(k + '=' + v + '\n' for k, v in values.items()))
        path = Path(__file__).parent / 'testdata/previous-platform-admin-test.yaml' if previous else Path(__file__).resolve().parents[2] / dev.admin.OVERLAY
        body = path.read_bytes()
        (self.folder / dev.admin.OVERLAY).write_bytes(body)
        with tarfile.open(self.folder / 'source.tar', 'a') as archive:
            entry = tarfile.TarInfo(dev.admin.OVERLAY); entry.size = len(body)
            archive.addfile(entry, io.BytesIO(body))
        self.compose['PLATFORM_TEST_ADMIN_ENV_FILE'] = str(self.folder / 'admin.env')
        self.save()

    def admin_container(self, folder):
        compose = dev.read_environment(folder / 'compose.env')
        env = {**dev.admin.settings(folder), **dev.read_environment(folder / 'admin.env'),
               'DATABASE_DSN': 'platform_test:' + compose['PLATFORM_TEST_MYSQL_PASSWORD'] + '@tcp(mysql:3306)/platform_test?charset=utf8mb4&collation=utf8mb4_0900_ai_ci&parseTime=true',
               'REDIS_URL': 'redis://:' + compose['PLATFORM_TEST_REDIS_PASSWORD'] + '@redis:6379/1'}
        return {'State': {'Running': True}, 'RestartCount': 0,
                'Config': {'Image': dev.PROJECT + '-admin:' + folder.name, 'User': '65532:65532',
                           'Env': [k + '=' + v for k, v in env.items()]},
                'Mounts': [{'Source': str(dev.journal.PRIVATE_BASE / 'development' / compose.get('PLATFORM_TEST_TTS_KEY_NAME', 'api-key.txt')),
                            'Destination': dev.admin.KEY_FILE, 'Type': 'bind', 'RW': False}],
                'HostConfig': {'ReadonlyRootfs': True, 'PortBindings': {'8082/tcp': [{'HostIp': '127.0.0.1', 'HostPort': '18792'}]}},
                'NetworkSettings': {'Networks': {dev.PROJECT + '_platform-test': {}}}}


    def test_admin_update_uses_selected_private_inputs_and_keeps_existing_keys(self):
        self.enable_journal(); self.enable_read_aloud(); self.prepare_update(); self.enable_admin()
        result = self.update()
        self.assertEqual(dev.running_services(self.folder), ('gateway', 'worker', 'admin'))
        self.assertIn('admin.env', result['files'])
        self.assertIn(str(self.folder / dev.admin.OVERLAY), dev.compose(self.folder, 'config', '--quiet'))
        self.assertEqual(result['previous']['source'], self.old_source)
        next_folder = self.folder.parent / ('c' * 40)
        shutil.copytree(self.folder, next_folder)
        old = dev.read_environment(next_folder / 'admin.env')
        old['ADMIN_PREVIEW_SIGNING_KEY'] = base64.b64encode(b'n' * 32).decode().rstrip('=')
        (next_folder / 'admin.env').write_text(''.join(k + '=' + v + '\n' for k, v in old.items()))
        with self.assertRaisesRegex(OperationError, 'preserve its active private'):
            dev.admin.require_transition(self.folder, next_folder)

    def test_journal_admin_migrates_to_unified_recipe_with_unchanged_private_keys(self):
        self.enable_journal(); self.enable_read_aloud(); self.enable_admin(previous=True)
        self.prepare_update(); self.enable_admin()
        self.assertEqual((self.old_folder/'admin.env').read_bytes(), (self.folder/'admin.env').read_bytes())
        result = self.update()
        self.assertEqual(result['previous']['source'], self.old_source)
        self.assertEqual(dev.admin.settings(self.old_folder)['ADMIN_APPS'], 'journal')
        self.assertEqual(dev.admin.settings(self.folder)['ADMIN_APPS'], 'health,journal')
        with self.assertRaisesRegex(OperationError, 'narrow'):
            dev.admin.require_transition(self.folder, self.old_folder)

    def test_unified_admin_activation_failure_restores_the_matched_journal_admin(self):
        self.enable_journal(); self.enable_read_aloud(); self.enable_admin(previous=True)
        self.prepare_update(); self.enable_admin()
        with self.assertRaises(OperationError):
            self.update(ready_error=[OperationError('new admin unavailable'), None])
        self.assertEqual(json.loads((self.runtime.state/'platform-test.json').read_text()), self.previous)
        rollback = next(c.args[1] for c in self.runtime.execute.call_args_list if c.args[0]=='platform-test-update-rollback')
        self.assertEqual(rollback[-3:], ['gateway','worker','admin'])
        self.assertEqual(dev.admin.settings(self.old_folder)['ADMIN_RP_ID'], 'api-test.journal.tellyouwhat.cn')

    def test_first_admin_failure_stops_added_service_and_restores_prior_gateway(self):
        self.enable_journal(); self.enable_read_aloud(); self.prepare_update(); self.enable_admin()
        with self.assertRaises(OperationError):
            self.update(ready_error=[OperationError('admin did not become ready'), None])
        calls = self.runtime.execute.call_args_list
        stop = next(c.args[1] for c in calls if c.args[0] == 'platform-test-update-stop-added')
        rollback = next(c.args[1] for c in calls if c.args[0] == 'platform-test-update-rollback')
        self.assertEqual(stop[-1], 'admin')
        self.assertEqual(rollback[-2:], ['gateway', 'worker'])
        self.assertEqual(json.loads((self.runtime.state / 'platform-test.json').read_text()), self.previous)

    def test_admin_rejects_unrelated_secrets_and_unreviewed_overlay(self):
        self.enable_journal(); self.enable_read_aloud(); self.enable_admin()
        dev.selection(self.runtime, self.source)
        with (self.folder / 'admin.env').open('a') as output: output.write('HEALTH_ARK_API_KEY=unexpected\n')
        self.save()
        with self.assertRaisesRegex(OperationError, 'unrelated service credentials'):
            dev.selection(self.runtime, self.source)
        self.enable_admin()
        (self.folder / dev.admin.OVERLAY).write_text('services: {admin: {privileged: true}}'); self.save()
        with self.assertRaisesRegex(OperationError, 'reviewed source'):
            dev.selection(self.runtime, self.source)

    def test_admin_requires_the_existing_journal_models_before_deployment(self):
        self.enable_journal(); self.enable_read_aloud(); self.enable_admin()
        values = dev.read_environment(self.folder / 'admin.env')
        for key in dev.admin.MODELS:
            missing = {k: v for k, v in values.items() if k != key}
            with self.assertRaises(OperationError): dev.admin.validate_config(missing, self.app)
            with self.assertRaisesRegex(OperationError, 'model identifiers'):
                dev.admin.validate_config({**values, key: 'ep-unselected-project'}, self.app)

    def test_admin_process_rejects_public_ports_production_credentials_and_simulator_mount(self):
        self.enable_journal(); self.enable_read_aloud(); self.enable_admin()
        original = self.admin_container(self.folder)
        dev.admin.verify(original, self.folder)
        mutations = [lambda c: c['HostConfig']['PortBindings']['8082/tcp'][0].update(HostIp='0.0.0.0'),
                     lambda c: c['Mounts'][0].update(RW=True),
                     lambda c: c['Mounts'][0].update(Source='/production/key.txt'),
                     lambda c: c['Mounts'].append({'Destination': '/journal-read-aloud'}),
                     lambda c: c['Config']['Env'].append('HEALTH_ARK_API_KEY=production'),
                     lambda c: c['Config']['Env'].append('HEALTH_TOS_SECRET_KEY=production'),
                     lambda c: c['Config']['Env'].append('JOURNAL_READ_ALOUD_SIMULATOR_CREDENTIALS_FILE=/private.json'),
                     lambda c: c['Config']['Env'].append('ADMIN_ORIGIN=https://admin.tellyouwhat.cn'),
                     lambda c: c['Config']['Env'].append('ADMIN_WRITES_ENABLED=false'),
                     lambda c: c['Config']['Env'].append('DATABASE_DSN=production'),
                     lambda c: c['NetworkSettings']['Networks'].update(production={})]
        for mutate in mutations:
            candidate = copy.deepcopy(original); mutate(candidate)
            with self.assertRaises(OperationError): dev.admin.verify(candidate, self.folder)

    def test_read_aloud_update_selects_private_mount_and_preserves_rollback(self):
        self.enable_journal()
        self.prepare_update()
        self.enable_read_aloud()
        result = self.update()
        self.assertEqual(result['previous']['source'], self.old_source)
        self.assertIn(dev.journal.READ_ALOUD_OVERLAY, result['files'])
        commands = self.runtime.execute.call_args_list
        labels = [c.args[0] for c in commands]
        self.assertLess(labels.index('journal-read-aloud-private-prepare'), labels.index('platform-test-update-start'))
        prepare = next(c.args[1] for c in commands if c.args[0] == 'journal-read-aloud-private-prepare')
        self.assertEqual(prepare[:3], ['sudo', '-n', 'python3'])
        self.assertEqual(prepare[-1], str(self.folder / 'runtime.env'))
        self.assertIn(str(self.folder / dev.journal.READ_ALOUD_OVERLAY), dev.compose(self.folder, 'config', '--quiet'))
        self.assertNotIn(str(self.old_folder / dev.journal.READ_ALOUD_OVERLAY), dev.compose(self.old_folder, 'config', '--quiet'))

    def test_read_aloud_configuration_rejects_arbitrary_files_and_excessive_allowances(self):
        self.enable_read_aloud()
        for key, value in [('JOURNAL_TTS_API_KEY_FILE', '/other/private-key'),
                           ('JOURNAL_READ_ALOUD_SIMULATOR_CREDENTIALS_FILE', '/tmp/identities.json'),
                           ('JOURNAL_TTS_ENABLED', 'yes'), ('JOURNAL_TTS_MONTHLY_CHARACTERS', '100001'),
                           ('JOURNAL_TTS_PREVIEW_DAILY_CHARACTERS', '10001')]:
            before = dict(self.app)
            self.app[key] = value
            self.save()
            with self.subTest(key=key), self.assertRaises(OperationError):
                dev.selection(self.runtime, self.source)
            self.app = before
        self.save()
        overlay = self.folder / dev.journal.READ_ALOUD_OVERLAY
        overlay.write_bytes(overlay.read_bytes().replace(b'read_only: true', b'read_only: false'))
        self.save()
        with self.assertRaisesRegex(OperationError, 'reviewed source'):
            dev.selection(self.runtime, self.source)

    def test_retained_read_aloud_directory_can_roll_back_but_cannot_be_redeployed(self):
        self.enable_read_aloud(previous=True)
        self.assertEqual(dev.journal.read_aloud_digest(self.folder), dev.journal.PREVIOUS_READ_ALOUD_OVERLAY_SHA256)
        dev.selection(self.runtime, self.source)
        self.prepare_update()
        with self.assertRaisesRegex(OperationError, 'current isolated test mount'):
            self.update()
        self.assertFalse(any(c.args[0] == 'platform-test-update-start' for c in self.runtime.execute.call_args_list))
        self.enable_read_aloud()
        with self.assertRaisesRegex(OperationError, 'failed activation'):
            self.update(ready_error=[OperationError('failed activation'), None])
        self.assertIn('platform-test-rollback-check-gateway', [c.args[0] for c in self.runtime.execute.call_args_list])

    def test_migrated_read_aloud_masks_the_previous_key_and_keeps_live_revocations(self):
        self.prepare_rotation()
        self.stage_rotation()
        directory = dev.journal.PRIVATE_BASE / 'development'
        key = {'Type': 'bind', 'Source': str(directory / 'api-key-v2.txt'),
               'Destination': '/journal-read-aloud/api-key.txt', 'RW': False}
        registry = {'Type': 'bind', 'Source': str(directory), 'Destination': '/journal-read-aloud', 'RW': False}
        env = ['APP_ENV=development'] + [k + '=' + v for k, v in self.app.items() if k in dev.journal.READ_ALOUD_SETTINGS]
        container = {'Config': {'User': '65532:65532', 'Env': env}, 'Mounts': [key, registry]}
        dev.journal.verify_read_aloud(container, self.folder, 'gateway')
        for mounts in ([registry], [key], [registry, dict(key, Source=str(directory / 'api-key.txt'))],
                       [registry, dict(key, RW=True)], [registry, dict(key, Destination='/journal-read-aloud/api-key-v2.txt')],
                       [registry, key, dict(key, Destination='/other')], [registry, key, key]):
            with self.subTest(mounts=mounts), self.assertRaises(OperationError):
                dev.journal.verify_read_aloud(dict(container, Mounts=mounts), self.folder, 'gateway')
        with self.assertRaises(OperationError):
            dev.journal.verify_read_aloud({'Mounts': [dict(key, Destination='/other')]}, self.folder, 'worker')

    def test_read_aloud_mount_never_reaches_worker_or_an_unselected_gateway(self):
        self.enable_read_aloud()
        mount = {'Type': 'bind', 'Source': str(dev.journal.PRIVATE_BASE / 'development'),
                 'Destination': '/journal-read-aloud', 'RW': False}
        env = ['APP_ENV=development'] + [k + '=' + v for k, v in self.app.items() if k in dev.journal.READ_ALOUD_SETTINGS]
        key = {'Type': 'bind', 'Source': str(dev.journal.PRIVATE_BASE / 'development/api-key.txt'),
               'Destination': dev.journal.KEY_FILE, 'RW': False}
        container = {'Config': {'User': '65532:65532', 'Env': env}, 'Mounts': [mount, key]}
        dev.journal.verify_read_aloud(container, self.folder, 'gateway')
        with self.assertRaises(OperationError):
            dev.journal.verify_read_aloud(container, self.folder, 'worker')
        mount['RW'] = True
        with self.assertRaises(OperationError):
            dev.journal.verify_read_aloud(container, self.folder, 'gateway')
        container['Mounts'] = []
        with self.assertRaises(OperationError):
            dev.journal.verify_read_aloud(container, self.folder, 'gateway')
        for k in dev.journal.READ_ALOUD_SETTINGS:
            self.app.pop(k)
        self.save()
        with self.assertRaises(OperationError):
            dev.journal.verify_read_aloud(container, self.folder, 'gateway')

    def test_journal_rejects_formal_identity_and_unmounted_or_unscoped_credentials(self):
        self.enable_journal()
        for key, bad in [('JOURNAL_APPLE_BUNDLE_ID', 'cn.tellyouwhat.journalapp'),
                         ('JOURNAL_API_HOSTS', 'api.journal.tellyouwhat.cn'),
                         ('JOURNAL_APP_ATTEST_ENV', 'development'),
                         ('JOURNAL_RECORDING_ENABLED', 'true'),
                         ('JOURNAL_APP_STORE_PRIVATE_KEY_PATH', '/secrets/formal.p8'),
                         ('JOURNAL_IMAGE_MAX_COST_NANOS', '2000000000')]:
            before = dict(self.app)
            self.app[key] = bad
            self.save()
            with self.subTest(key=key), self.assertRaises(OperationError):
                dev.selection(self.runtime, self.source)
            self.app = before
        self.save()
        for key in ('JOURNAL_ARK_API_KEY', 'JOURNAL_SPEECH_API_KEY', 'JOURNAL_IMAGE_API_KEY', 'JOURNAL_ARK_PRO_MODEL_ID'):
            self.runtime.config[key] = self.app[key]
            with self.subTest(key=key), self.assertRaisesRegex(OperationError, 'differ from production'):
                self.activate()
            self.runtime.config.pop(key)
        self.app['JOURNAL_SPEECH_API_KEY'] = 'unapproved'
        self.save()
        with self.assertRaisesRegex(OperationError, 'restricted development resources'):
            self.activate()
        self.assertFalse(any('build' in c.args[1] for c in self.runtime.execute.call_args_list))

    def test_readiness_checks_every_selected_app_host(self):
        self.enable_journal()
        seen = []
        def respond(request, **kwargs):
            seen.append(request.get_header('Host'))
            result = io.BytesIO(b'{"status":"ready"}')
            result.status = 200
            return result
        opener = Mock()
        opener.open.side_effect = respond
        with patch.object(dev.urllib.request, 'build_opener', return_value=opener):
            dev.ready(self.folder)
        self.assertEqual(seen, [dev.HEALTH_HOST, dev.journal.HOST])

    def prepare_migration(self, names=('0065_journal_illustration_jobs.sql',)):
        self.prepare_update()
        for name in names:
            self.add_illustration_migration(name=name)
        execute = self.runtime.execute.side_effect
        self.migrated = False
        def migrate(label, command, **kwargs):
            if label == 'platform-test-update-migrate':
                self.migrated = True
            if label == 'platform-test-migration-names':
                return ('0001_example.sql\n' + (''.join(name + '\n' for name in names) if self.migrated else '')).encode()
            return execute(label, command, **kwargs)
        self.runtime.execute.side_effect = migrate

    def test_reviewed_additive_migration_updates_database_metadata_before_activation(self):
        self.prepare_migration()
        result = self.update()
        self.assertEqual(result['migrations'], 2)
        self.assertEqual(result['schema_source'], self.source)
        self.assertEqual(result['previous']['source'], self.old_source)
        self.assertEqual(result['previous']['migrations'], 2)
        labels = [c.args[0] for c in self.runtime.execute.call_args_list]
        self.assertLess(labels.index('platform-test-update-migrate'), labels.index('platform-test-update-start'))
        self.assertFalse(any('down' in c.args[1] or '--volumes' in c.args[1] for c in self.runtime.execute.call_args_list))

    def test_failed_candidate_keeps_additive_schema_and_restores_old_api(self):
        self.prepare_migration()
        with self.assertRaisesRegex(OperationError, 'not ready'):
            self.update(ready_error=[OperationError('not ready'), None])
        retained = json.loads((self.runtime.state / 'platform-test.json').read_text())
        self.assertEqual(retained['source'], self.old_source)
        self.assertEqual(retained['migrations'], 2)
        self.assertEqual(retained['schema_source'], self.source)
        self.assertIn('platform-test-update-rollback', [c.args[0] for c in self.runtime.execute.call_args_list])

    def test_failed_migration_does_not_switch_or_restore_data(self):
        self.prepare_migration()
        execute = self.runtime.execute.side_effect
        def fail(label, command, **kwargs):
            if label == 'platform-test-update-migrate':
                raise OperationError('migration failed')
            return execute(label, command, **kwargs)
        self.runtime.execute.side_effect = fail
        with self.assertRaisesRegex(OperationError, 'migration failed'):
            self.update()
        self.assertEqual(json.loads((self.runtime.state / 'platform-test.json').read_text()), self.previous)
        self.assertFalse(any('up' in c.args[1] or 'stop' in c.args[1] for c in self.runtime.execute.call_args_list))

    def test_unknown_or_changed_additive_migration_is_rejected(self):
        self.prepare_update()
        self.add_illustration_migration(b'CREATE TABLE unreviewed (id INT);')
        with self.assertRaisesRegex(OperationError, 'unreviewed database schemas'):
            self.update()
        self.assertFalse(any('build' in c.args[1] for c in self.runtime.execute.call_args_list))

    def test_reviewed_illustration_consent_upgrade_is_bound_to_exact_sql(self):
        from platform_test_schema import plan
        self.prepare_update()
        self.add_illustration_migration(name='0067_journal_illustration_consent_scope.sql')
        before, after = plan(self.old_folder, self.folder)
        self.assertEqual(before, ['0001_example.sql'])
        self.assertEqual(after, ['0001_example.sql', '0067_journal_illustration_consent_scope.sql'])
        self.write_archive()
        self.add_illustration_migration(b'ALTER TABLE privacy_consents DROP CHECK privacy_consents_scope_chk;',
                                       name='0067_journal_illustration_consent_scope.sql')
        with self.assertRaisesRegex(OperationError, 'unreviewed database schemas'):
            plan(self.old_folder, self.folder)

    def test_registered_consent_history_accepts_only_reviewed_revisions(self):
        from platform_test_schema import plan
        self.prepare_update()
        names = ('0067_journal_illustration_consent_scope.sql', '0070_journal_read_aloud_consent.sql')
        guardian = '0072_health_guardian_consent_scope.sql'
        fixtures = Path(__file__).resolve().parent / 'testdata/registered-recovery-schema'
        current = Path(__file__).resolve().parents[2] / 'migrations'

        def write(folder, values):
            with tarfile.open(folder / 'source.tar', 'w') as archive:
                for name, data in values.items():
                    item = tarfile.TarInfo('migrations/' + name)
                    item.size = len(data)
                    archive.addfile(item, io.BytesIO(data))

        old = {name: (fixtures / name).read_bytes() for name in names}
        new = {name: (current / name).read_bytes() for name in names}
        old[guardian] = new[guardian] = (current / guardian).read_bytes()
        write(self.old_folder, old)
        write(self.folder, new)
        self.assertEqual(plan(self.old_folder, self.folder), (sorted(old), sorted(new)))

        for name in names:
            with self.subTest(unreviewed=name):
                write(self.folder, {**new, name: new[name] + b'-- unreviewed'})
                with self.assertRaisesRegex(OperationError, 'unreviewed database schemas'):
                    plan(self.old_folder, self.folder)
                write(self.old_folder, {**old, name: old[name] + b'-- unreviewed'})
                write(self.folder, new)
                with self.assertRaisesRegex(OperationError, 'unreviewed database schemas'):
                    plan(self.old_folder, self.folder)
                write(self.old_folder, old)
        write(self.old_folder, new)
        write(self.folder, old)
        with self.assertRaisesRegex(OperationError, 'unreviewed database schemas'):
            plan(self.old_folder, self.folder)
        write(self.old_folder, {name: data for name, data in old.items() if name != guardian})
        write(self.folder, {name: data for name, data in new.items() if name != guardian})
        with self.assertRaisesRegex(OperationError, 'unreviewed database schemas'):
            plan(self.old_folder, self.folder)

    def test_new_consent_migrations_accept_the_reviewed_current_sql(self):
        from platform_test_schema import plan
        self.prepare_update()
        for name in ('0067_journal_illustration_consent_scope.sql', '0070_journal_read_aloud_consent.sql'):
            with self.subTest(name=name):
                self.write_archive()
                current = Path(__file__).resolve().parents[2] / 'migrations' / name
                self.add_illustration_migration(current.read_bytes(), name=name)
                self.assertEqual(plan(self.old_folder, self.folder)[1], ['0001_example.sql', name])

    def test_voice_recording_upgrade_requires_exact_reviewed_sql(self):
        from platform_test_schema import plan
        self.prepare_update()
        self.add_illustration_migration(name='0085_prompt_voice_debug_samples.sql')
        shutil.copy2(self.folder / 'source.tar', self.old_folder / 'source.tar')
        name = '0086_prompt_recording_inputs.sql'
        self.add_illustration_migration(name=name)
        before, after = plan(self.old_folder, self.folder)
        self.assertEqual(after, before + [name])
        self.write_archive()
        self.add_illustration_migration(name='0085_prompt_voice_debug_samples.sql')
        self.add_illustration_migration(b'DELETE FROM prompt_eval_samples;', name=name)
        with self.assertRaisesRegex(OperationError, 'unreviewed database schemas'):
            plan(self.old_folder, self.folder)

    def test_main_consent_history_insertion_is_exact_and_does_not_admit_other_backfills(self):
        from platform_test_schema import plan
        self.prepare_update()
        last = '0084_journal_voice_organization_jobs.sql'
        name = '0066_privacy_consent_scopes.sql'
        self.add_illustration_migration(name=last)
        shutil.copyfile(self.folder / 'source.tar', self.old_folder / 'source.tar')
        self.add_illustration_migration(name=name)
        before, after = plan(self.old_folder, self.folder)
        self.assertEqual(before, ['0001_example.sql', last])
        self.assertEqual(after, ['0001_example.sql', name, last])
        for backfill, contents in ((name, b'ALTER TABLE privacy_consents DROP CHECK privacy_consents_scope_chk;'),
                                   ('0072_health_guardian_consent_scope.sql', None)):
            with self.subTest(backfill=backfill):
                shutil.copyfile(self.old_folder / 'source.tar', self.folder / 'source.tar')
                self.add_illustration_migration(contents, name=backfill)
                with self.assertRaisesRegex(OperationError, 'unreviewed database schemas'):
                    plan(self.old_folder, self.folder)

    def test_guardian_consent_migration_requires_exact_reviewed_sql(self):
        from platform_test_schema import plan
        self.prepare_update()
        name = '0072_health_guardian_consent_scope.sql'
        self.add_illustration_migration(name=name)
        self.assertEqual(plan(self.old_folder, self.folder)[1], ['0001_example.sql', name])
        self.write_archive()
        self.add_illustration_migration(b'ALTER TABLE privacy_consents DROP CHECK privacy_consents_scope_chk;', name=name)
        with self.assertRaisesRegex(OperationError, 'unreviewed database schemas'):
            plan(self.old_folder, self.folder)

    def test_read_aloud_migrations_require_each_exact_reviewed_sql(self):
        from platform_test_schema import plan
        self.prepare_update()
        for name in READ_ALOUD_MIGRATIONS:
            with self.subTest(name=name):
                self.write_archive()
                self.add_illustration_migration(name=name)
                self.assertEqual(plan(self.old_folder, self.folder)[1], ['0001_example.sql', name])
                self.write_archive()
                self.add_illustration_migration(b'CREATE TABLE unreviewed (id INT);', name=name)
                with self.assertRaisesRegex(OperationError, 'unreviewed database schemas'):
                    plan(self.old_folder, self.folder)

    def test_read_aloud_migrations_finish_before_candidate_activation(self):
        self.enable_journal()
        self.prepare_migration(READ_ALOUD_MIGRATIONS)
        result = self.update()
        self.assertEqual(result['migrations'], 5)
        self.assertEqual(result['latest_migration'], READ_ALOUD_MIGRATIONS[-1])
        self.assertEqual(result['previous']['migrations'], 5)
        labels = [c.args[0] for c in self.runtime.execute.call_args_list]
        self.assertLess(labels.index('platform-test-update-migrate'), labels.index('platform-test-update-start'))

    def test_read_aloud_failed_candidate_retains_schema_and_recovers_previous_selection(self):
        self.enable_journal()
        self.prepare_migration(READ_ALOUD_MIGRATIONS)
        with self.assertRaisesRegex(OperationError, 'not ready'):
            self.update(ready_error=[OperationError('not ready'), None])
        retained = json.loads((self.runtime.state / 'platform-test.json').read_text())
        self.assertEqual(retained['source'], self.old_source)
        self.assertEqual(retained['migrations'], 5)
        self.assertEqual(retained['schema_source'], self.source)
        rollback = next(c.args[1] for c in self.runtime.execute.call_args_list if c.args[0] == 'platform-test-update-rollback')
        self.assertIn(str(self.old_folder / 'compose.env'), rollback)
        self.assertFalse(any('down' in c.args[1] or '--volumes' in c.args[1] for c in self.runtime.execute.call_args_list))

    def test_candidate_retry_after_rollback_does_not_repeat_migration(self):
        self.prepare_migration()
        with self.assertRaises(OperationError):
            self.update(ready_error=[OperationError('not ready'), None])
        execute = self.runtime.execute.side_effect
        def already_migrated(label, command, **kwargs):
            if label == 'platform-test-update-schema':
                return b'2\t0065_journal_illustration_jobs.sql\n'
            return execute(label, command, **kwargs)
        self.runtime.execute.side_effect = already_migrated
        self.runtime.execute.reset_mock()
        result = self.update()
        self.assertEqual(result['migrations'], 2)
        self.assertNotIn('platform-test-update-migrate', [c.args[0] for c in self.runtime.execute.call_args_list])

    def test_different_applied_names_are_rejected_even_if_count_and_latest_match(self):
        self.prepare_update()
        execute = self.runtime.execute.side_effect
        def altered(label, command, **kwargs):
            if label == 'platform-test-migration-names':
                return b'0001_unexpected.sql\n'
            return execute(label, command, **kwargs)
        self.runtime.execute.side_effect = altered
        with self.assertRaisesRegex(OperationError, 'either reviewed release'):
            self.update()
        self.assertFalse(any('build' in c.args[1] for c in self.runtime.execute.call_args_list))

    def test_reviewed_storage_transition_prepares_directory_and_builds_maintenance(self):
        self.set_topology(mounted=False)
        self.prepare_update()
        self.enable_journal()
        self.set_topology(mounted=True)
        result = self.update()
        self.assertEqual(result['apps'], ['health', 'journal'])
        self.assertEqual(dev.image_services(self.folder), ('gateway', 'worker', 'migrate', 'maintenance'))
        labels = [c.args[0] for c in self.runtime.execute.call_args_list]
        self.assertLess(labels.index('recording-storage-prepare'), labels.index('platform-test-update-start'))
        self.assertEqual(labels.count('platform-test-image-check'), 4)
        self.assertFalse(any('down' in c.args[1] or '--volumes' in c.args[1] for c in self.runtime.execute.call_args_list))

    def test_recordings_enable_only_after_mounted_journal_baseline(self):
        self.set_topology(mounted=False)
        self.prepare_update()
        self.enable_journal()
        self.set_topology(mounted=True)
        self.app['JOURNAL_RECORDING_ENABLED'] = 'true'
        self.save()
        with self.assertRaisesRegex(OperationError, 'disabled before enabling'):
            self.update()
        self.assertFalse(any(c.args[0] == 'recording-storage-prepare' for c in self.runtime.execute.call_args_list))

    def test_mounted_journal_can_enable_recording_generation(self):
        self.enable_journal()
        self.set_topology(mounted=True)
        self.prepare_update()
        self.app['JOURNAL_RECORDING_ENABLED'] = 'true'
        self.save()
        self.update()
        self.assertEqual(dev.read_environment(self.folder / 'runtime.env')['JOURNAL_RECORDING_ENABLED'], 'true')

    def test_disabling_recordings_keeps_storage_and_maintenance(self):
        self.enable_journal()
        self.app['JOURNAL_RECORDING_ENABLED'] = 'true'
        self.set_topology(mounted=True)
        self.prepare_update()
        self.app['JOURNAL_RECORDING_ENABLED'] = 'false'
        self.save()
        self.update()
        self.assertTrue(dev.recording.available(self.folder))
        self.assertIn('maintenance', dev.image_services(self.folder))

    def test_unreviewed_topology_and_removing_storage_are_rejected(self):
        self.enable_journal()
        self.set_topology(mounted=True)
        self.prepare_update()
        self.set_topology(mounted=False)
        with self.assertRaisesRegex(OperationError, 'topology'):
            self.update()
        self.assertFalse(any('build' in c.args[1] for c in self.runtime.execute.call_args_list))

    def test_new_maintenance_topology_requires_test_media_cleanup_credentials(self):
        self.set_topology(mounted=True)
        self.app.pop('TOS_SECRET_KEY')
        self.save()
        with self.assertRaisesRegex(OperationError, 'Health test identity, media'):
            dev.selection(self.runtime, self.source)

    def test_standalone_admission_requires_matched_maintenance_before_any_mutation(self):
        self.enable_journal()
        scripts = self.root / 'deploy/tencent'
        for name in ('operations.py', 'platform_test_artifacts.py', 'platform_test_maintenance.py', 'platform_test_journal.py'):
            path = scripts / name
            expected = path.read_bytes()
            path.write_bytes(b'old operations version')
            error = 'matched scheduled operations'
            with self.subTest(name=name), self.assertRaisesRegex(OperationError, error):
                self.activate()
            path.write_bytes(expected)
        self.runtime.execute.assert_not_called()
        path = scripts / 'platform_test_maintenance.py'
        path.unlink()
        with self.assertRaisesRegex(OperationError, 'matched scheduled operations'):
            self.activate()
        path.symlink_to(Path(__file__).resolve().parent / path.name)
        with self.assertRaisesRegex(OperationError, 'matched scheduled operations'):
            self.activate()




if __name__ == '__main__':
    unittest.main()
