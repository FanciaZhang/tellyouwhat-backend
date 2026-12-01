"""Deploy the independent platform test database and selected development APIs."""

import argparse
import contextlib
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import sys
import tarfile
import time
import urllib.request

from blue_green import assert_route
from ops_artifacts import development_deploy, require_operator
from ops_common import OperationError, Runtime, atomic_json, read_environment
from test_routes import RejectRedirects
import platform_test_journal as journal
import platform_test_storage as recording
import platform_test_albums as albums
import platform_test_admin as admin

PROJECT = 'tellyouwhat-platform-test'
HOST = 'api-test.birthday.tellyouwhat.cn'
FILES = {'source.tar': 64 * 1024**2, 'compose.platform-test.yaml': 32768,
         'runtime.env': 32768, 'compose.env': 16384}
HEALTH_HOST = 'api-test.health.tellyouwhat.cn'
# Paired recovery implementations from the authenticated running and candidate source archives.
SHARED_BACKUP_UPGRADE = {
    'tencent/operations.py': ('cff6bbeb98fb1f866cbdce4b53ac8580addf7c175522e0c91d9c771b4d598dac',
                             '2574fb4a5f1328d66370c02036e00d92faaaa5490fc4b804cd74a73c4357b090'),
    'tencent/ops_backup.py': ('d67c0af3a21c7407e442ff68910293a91473dd1b777ca8783cf381bca327aedc',
                            '7580d3eb23c8dab69404275086bbaaa4c7e66d73021931599f739cf0dfdceb07'),
    'tencent/ops_offsite.py': ('2c3543c7417010cd61a620c25d70729953279e3cf520709c8db5d7e896c4ac93',
                             '52a8c23ecf0dfe4555cae32d5516e199b4ddb675876a7aad679dbc2a0b7a9b9a'),
    'tencent/ops_cos.py': ('ea15539f9de8ae68b1f0791384476da3669fb6665cbbbb69f078498dd4696f74',
                         '8154b72a91708c4c76d9d4eee3c1c288966ca8c329b0bde61745170423a99f59'),
}
# Also admit a partially or fully installed preceding, authenticated helper set.
SHARED_BACKUP_INTERMEDIATE = {
    'tencent/ops_backup.py': ('c02dacd404f12801517806f5458f27f6186b7b4bd3837e528c05033ba0d1bb9d',
                              'e2a9ecaa6c00b1451dbe9338608647ec5869ba4e1bd982ebd729f9eef697a5cc',
                              '6800ae85cd544350e9fd0fdd753d71b08d37ab501b6a5952bb5b8bfd01a90cff'),
    'tencent/ops_offsite.py': ('6d385a1ee60cf8c7d8b39243dd6b07e0d9ab29b85a1a4f28d8d5e08bbbcdf5b4',
                               'ef252175cb0208d7f85bb7aad649bfea92af19deb8a1fb8f17f0760dc13e4b35',
                               'aacfa90b30619c879d22deaac168cbb645f12d459552511e4da7b3ee6b8bae8f'),
    'tencent/ops_cos.py': ('10ec967217abb9d070623fede5bcb33862aa2423c4c836274c4e3f23fbdaa1d5',),
}
TOS_SETTINGS = {'TOS_ENDPOINT', 'TOS_REGION', 'TOS_BUCKET', 'TOS_ACCESS_KEY', 'TOS_SECRET_KEY'}
HEALTH_ENDPOINTS = {'HEALTH_ARK_ENDPOINT_' + name for name in (
    'VOICE_TRANSCRIPTION', 'MEAL_PHOTO_CAPTURE', 'HYDRATION_CUP_ESTIMATE', 'MEAL_TEXT_CAPTURE',
    'MEAL_DECISION', 'DIET_ANALYSIS', 'HEALTH_NUTRITION_ANALYSIS', 'HEALTH_BEHAVIOR_ANALYSIS')}
HEALTH_SETTINGS = HEALTH_ENDPOINTS | {'HEALTH_APPLE_BUNDLE_ID', 'HEALTH_APPLE_TEAM_ID', 'HEALTH_API_HOSTS',
    'HEALTH_APP_ATTEST_ENV', 'HEALTH_ALLOWED_APP_BUILDS', 'HEALTH_SCHEMA_MANIFEST_PATH',
    'HEALTH_ARK_API_KEY', 'HEALTH_ARK_BASE_URL',
    'HEALTH_ARK_MAX_INPUT_CNY_PER_MILLION', 'HEALTH_ARK_MAX_OUTPUT_CNY_PER_MILLION'}


STOREKIT_FIELDS = {'APP_STORE_ENV', 'APP_STORE_ISSUER_ID', 'APP_STORE_KEY_ID',
                  'APP_STORE_PRIVATE_KEY_PATH', 'APP_STORE_ROOT_PEM_PATH', 'APP_STORE_APP_APPLE_ID'}
STOREKIT_SETTINGS = {prefix + '_' + key for prefix in ('HEALTH', 'JOURNAL') for key in STOREKIT_FIELDS}
STOREKIT_OVERLAY = 'compose.platform-storekit-test.yaml'
STOREKIT_OVERLAY_SHA256 = '988fa558df167a744ecd833e70781bbefd0b72c2f14b23150c62598a261d0f47'
STOREKIT_KEY = Path('/opt/tellyouwhat/platform-test/secrets/storekit.p8')
STOREKIT_KEY_TARGET = '/platform-test-storekit.p8'
HEALTH_SETTINGS |= {k for k in STOREKIT_SETTINGS if k.startswith('HEALTH_')}

def validate_storekit(app, prefix, source=None, *, isolated=False):
    values = {k: app.get(prefix + '_' + k) for k in STOREKIT_FIELDS}
    if not any(v is not None for v in values.values()):
        return  # Retained selections used server development grants.
    # Read the exact retained rollback selection; new selections require the verified key.
    expected = {'APP_STORE_ENV': 'Sandbox', 'APP_STORE_ISSUER_ID': '1f4f7f07-26b1-4226-9518-5bd19f8440b8',
                'APP_STORE_KEY_ID': ('4TVBWNCPNR' if source == '0a6a8acd32414df5d55186c4a4f30e42f87f0b5e' else 'YTX5GYG2Z5'),
                'APP_STORE_PRIVATE_KEY_PATH': STOREKIT_KEY_TARGET if isolated else '/album-secrets/album-app-store.p8',
                'APP_STORE_ROOT_PEM_PATH': '/config/apple-app-store-roots.pem',
                'APP_STORE_APP_APPLE_ID': {'HEALTH': '6824089036', 'JOURNAL': '6824089154'}[prefix]}
    if values != expected or isolated == ('albums' in app.get('PLATFORM_APPS', '').split(',')):
        raise OperationError('development StoreKit must use the reviewed Sandbox app and mounted key')


def storekit_selected(folder):
    return (folder / STOREKIT_OVERLAY).exists()


def applications(folder):
    return read_environment(folder / 'runtime.env').get('PLATFORM_APPS', 'birthday').split(',')


def selection_files(folder):
    return {**FILES, **(albums.FILES if albums.selected(folder) else {}),
            **(albums.WORKER_FILES if albums.worker_selected(folder) else {}),
            **(journal.READ_ALOUD_FILES if journal.read_aloud_selected(folder) else {}),
            **(admin.FILES if admin.selected(folder) else {}),
            **({STOREKIT_OVERLAY: 4096} if storekit_selected(folder) else {})}


def running_services(folder):
    return (('gateway', 'worker') if 'health' in applications(folder) else ('gateway',)) + (('admin',) if admin.selected(folder) else ())


def image_services(folder):
    return (*running_services(folder), 'migrate', *(('maintenance',) if recording.available(folder) else ()),
            *(('albumworker',) if albums.worker_selected(folder) else ()))


def private_file(runtime, path, limit):
    if (path.is_symlink() or not path.is_file() or path.stat().st_uid != runtime.root.stat().st_uid
            or path.stat().st_mode & 0o077 or not 0 < path.stat().st_size <= limit):
        raise OperationError('platform test inputs must be private, bounded and operator owned')
    return path.read_bytes()


def selection(runtime, source):
    if not re.fullmatch('[a-f0-9]{40}', source or ''):
        raise OperationError('a complete platform test source revision is required')
    folder = runtime.root / '.platform-test/releases' / source
    for path in (folder.parent.parent, folder.parent, folder):
        if (path.is_symlink() or not path.is_dir() or path.stat().st_mode & 0o077
                or path.stat().st_uid != runtime.root.stat().st_uid):
            raise OperationError('platform test release must be private and operator owned')
    record = json.loads(private_file(runtime, folder / 'selection.json', 4096))
    private_file(runtime, folder / 'runtime.env', FILES['runtime.env'])
    files = selection_files(folder)
    if set(record) != {'source', 'files'} or record['source'] != source or set(record['files']) != set(files):
        raise OperationError('platform test source selection is incomplete')
    for name, limit in files.items():
        if hashlib.sha256(private_file(runtime, folder / name, limit)).hexdigest() != record['files'][name]:
            raise OperationError('platform test input changed after selection')
    compose = read_environment(folder / 'compose.env')
    required = {'PLATFORM_TEST_ENV_FILE': str(folder / 'runtime.env'), 'PLATFORM_TEST_IMAGE_TAG': source,
                'PLATFORM_TEST_API_PORT': '18790', 'PLATFORM_TEST_NETWORK_CIDR': '172.29.93.0/24'}
    if any(compose.get(k) != v for k, v in required.items()):
        raise OperationError('platform test resources are not isolated')
    passwords = [compose.get(k, '') for k in ('PLATFORM_TEST_MYSQL_PASSWORD', 'PLATFORM_TEST_MYSQL_ROOT_PASSWORD', 'PLATFORM_TEST_REDIS_PASSWORD')]
    if any(not re.fullmatch('[a-f0-9]{64}', p) for p in passwords) or len(set(passwords)) != 3:
        raise OperationError('independent platform test database and Redis credentials are required')
    app = read_environment(folder / 'runtime.env')
    required = {'BIRTHDAY_APPLE_BUNDLE_ID': 'cn.tellyouwhat.birthday.dev', 'BIRTHDAY_APPLE_TEAM_ID': 'T6DD96HY2B',
                'BIRTHDAY_API_HOSTS': HOST, 'BIRTHDAY_APP_ATTEST_ENV': 'production',
                'AI_PROJECT_MONTHLY_BUDGET_CNY': '10'}
    if (any(app.get(k) != v for k, v in required.items())
            or (app.get('BIRTHDAY_DEV_ACTIVATION_SECRET') and not re.fullmatch('[a-f0-9]{64}', app['BIRTHDAY_DEV_ACTIVATION_SECRET']))
            or not re.fullmatch(r'\d+(,\d+)*', app.get('BIRTHDAY_ALLOWED_APP_BUILDS', ''))
            or any(k.startswith('ARK_MANAGEMENT_') for k in app)
            or any(k in app for k in ('DATABASE_DSN', 'REDIS_URL', 'MYSQL_ROOT_PASSWORD'))
            or any(p in v for p in passwords for v in app.values())):
        raise OperationError('platform test identity, cost limit or credential boundary is invalid')
    with tarfile.open(folder / 'source.tar') as archive:
        members = archive.getmembers()
        if (sum(m.size for m in members) > 128 * 1024**2 or any(
                Path(m.name).is_absolute() or '..' in Path(m.name).parts or not (m.isfile() or m.isdir()) for m in members)):
            raise OperationError('unsafe platform test source archive')
        names = {m.name for m in members if m.isfile()}
        if not {'deploy/tencent/platform-test.Dockerfile', 'go.mod', 'go.sum', 'cmd/gateway/main.go', 'cmd/migrate/main.go'} <= names:
            raise OperationError('platform test build source is incomplete')
        if archive.extractfile('compose.platform-test.yaml').read() != (folder / 'compose.platform-test.yaml').read_bytes():
            raise OperationError('platform test Compose differs from selected source')
        if albums.selected(folder) and (albums.OVERLAY not in names or
                archive.extractfile(albums.OVERLAY).read() != (folder / albums.OVERLAY).read_bytes()):
            raise OperationError('Albums test routes require the matching overlay from their original source')
        journal.validate_read_aloud_overlay(folder, archive)
        admin.validate(folder, compose, archive)
        albums.validate_worker(folder, compose, archive)
        if storekit_selected(folder):
            overlay = (folder / STOREKIT_OVERLAY).read_bytes()
            if (STOREKIT_OVERLAY not in names or archive.extractfile(STOREKIT_OVERLAY).read() != overlay
                    or hashlib.sha256(overlay).hexdigest() != STOREKIT_OVERLAY_SHA256
                    or not any(app.get(k) == STOREKIT_KEY_TARGET for k in STOREKIT_SETTINGS)):
                raise OperationError('platform test StoreKit mount differs from the reviewed source')
        config = archive.extractfile('internal/config/platform.go') if 'internal/config/platform.go' in names else None
        explicit_apps = config is not None and b'"PLATFORM_APPS"' in config.read()
        # Retained recovery selections must be validated using their own configuration contract.
        if explicit_apps:
            if (app.get('PLATFORM_APPS') not in ('birthday', 'health,birthday', 'health,journal,birthday', 'health,journal,birthday,albums')
                    or any(k in app for k in ('BIRTHDAY_AI_ENABLED', 'BIRTHDAY_AI_ONLY', 'BIRTHDAY_DEV_ACTIVATION_SECRET'))):
                raise OperationError('platform test applications must be selected explicitly')
        elif (app.get('BIRTHDAY_AI_ENABLED') != 'true' or app.get('BIRTHDAY_AI_ONLY') != 'true'
              or 'PLATFORM_APPS' in app):
            raise OperationError('retained platform test configuration differs from its source contract')
        migrations = sorted(n.split('/')[-1] for n in names if re.fullmatch(r'migrations/\d{4}_[^/]+\.sql', n))
        if not migrations:
            raise OperationError('platform test source contains no migrations')
    if 'health' in applications(folder):
        health = {'HEALTH_APPLE_BUNDLE_ID': 'cn.tellyouwhat.healthapp.dev', 'HEALTH_APPLE_TEAM_ID': 'T6DD96HY2B',
                  'HEALTH_API_HOSTS': HEALTH_HOST, 'HEALTH_APP_ATTEST_ENV': 'production',
                  'HEALTH_SCHEMA_MANIFEST_PATH': '/config/schema-manifest.json',
                  'HEALTH_ARK_BASE_URL': 'https://ark.cn-beijing.volces.com',
                  # Current test mapping: mini audio up to 12, pro 2.1 output 30 CNY per million tokens.
                  'HEALTH_ARK_MAX_INPUT_CNY_PER_MILLION': '12',
                  'HEALTH_ARK_MAX_OUTPUT_CNY_PER_MILLION': '30',
                  'TOS_ENDPOINT': 'https://tos-cn-beijing.volces.com', 'TOS_REGION': 'cn-beijing',
                  'TOS_BUCKET': 'health-ai-test'}
        if (any(app.get(k) != v for k, v in health.items())
                or not re.fullmatch(r'\d+(,\d+)*', app.get('HEALTH_ALLOWED_APP_BUILDS', ''))
                or any(not app.get(k) for k in ('TOS_ACCESS_KEY', 'TOS_SECRET_KEY', 'HEALTH_ARK_API_KEY'))
                or any(not re.fullmatch('ep-[a-z0-9-]+', app.get(k, '')) for k in HEALTH_ENDPOINTS)
                or any(k.startswith('HEALTH_') and k not in HEALTH_SETTINGS for k in app)
                or any(k.startswith('TOS_') and k not in TOS_SETTINGS for k in app)):
            raise OperationError('Health test identity, media or model resources are invalid')
    elif any(k.startswith(('HEALTH_', 'TOS_')) for k in app):
        raise OperationError('Birthday-only test service cannot receive Health or media credentials')
    if recording.available(folder) and 'health' not in applications(folder):
        raise OperationError('shared test maintenance requires the isolated Health media configuration')
    if 'journal' in applications(folder):
        journal.validate(app)
        if app.get('JOURNAL_RECORDING_ENABLED') == 'true' and not recording.available(folder):
            raise OperationError('Journal recordings require the reviewed test storage mount')
    elif any(k.startswith('JOURNAL_') for k in app):
        raise OperationError('Journal credentials require its explicit test application selection')
    for prefix in ('HEALTH', 'JOURNAL'):
        validate_storekit(app, prefix, source, isolated=storekit_selected(folder))
    albums.validate(folder, app, compose)
    if albums.selected(folder) and not recording.available(folder):
        raise OperationError('Albums admission requires the reviewed shared test topology')
    return folder, record, migrations


def compose(folder, *args):
    return ['docker', 'compose', '--project-name', PROJECT, '--env-file', str(folder / 'compose.env'),
            '-f', str(folder / 'compose.platform-test.yaml'),
            *(['-f', str(folder / albums.OVERLAY)] if albums.selected(folder) else []),
            *(['-f', str(folder / journal.READ_ALOUD_OVERLAY)] if journal.read_aloud_selected(folder) else []),
            *(['-f', str(folder / admin.OVERLAY)] if admin.selected(folder) else []),
            *(['-f', str(folder / STOREKIT_OVERLAY)] if storekit_selected(folder) else []), *args]


def ready(folder=None):
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), RejectRedirects)
    for _ in range(30):
        try:
            hosts = [HOST]
            apps = applications(folder) if folder else []
            if 'health' in apps:
                hosts.append(HEALTH_HOST)
            if 'journal' in apps:
                hosts.append(journal.HOST)
            if 'albums' in apps:
                hosts.append(albums.HOST)
            for host in hosts:
                request = urllib.request.Request('http://127.0.0.1:18790/readyz', headers={'Host': host})
                with opener.open(request, timeout=2) as response:
                    payload = json.load(response)
                    if response.status != 200 or (payload.get('code') != 'ok' if host == albums.HOST else payload.get('status') != 'ready'):
                        raise ValueError('not ready')
            if folder and admin.selected(folder):
                admin.ready()
            return
        except (OSError, ValueError, OperationError):
            pass
        time.sleep(1)
    raise OperationError('platform test readiness failed')


def build_images(runtime, folder, record, source):
    try:
        for service in image_services(folder):
            image = PROJECT + '-' + service + ':' + source
            existing = runtime.execute('platform-test-image-existing', ['docker', 'image', 'ls', '-q', image]).strip()
            if existing:
                labels = json.loads(runtime.execute('platform-test-image-check', ['docker', 'image', 'inspect', image]))[0]['Config']['Labels']
                if labels.get('org.opencontainers.image.revision') != source or labels.get('cn.tellyouwhat.source-tar-sha256') != record['files']['source.tar']:
                    raise OperationError('platform test image tag identifies different source')
                continue
            runtime.execute('platform-test-build-' + service, ['docker', 'build', '--force-rm', '--network=default',
                '--memory=1024m', '--memory-swap=1536m', '--cpu-quota=100000',
                '--build-arg', 'GOPROXY=https://goproxy.cn,direct',
                '--build-arg', 'PLATFORM_TEST_BUILD_SOURCE=' + source, '--target', service,
                '-f', 'deploy/tencent/platform-test.Dockerfile', '--label', 'org.opencontainers.image.revision=' + source,
                '--label', 'cn.tellyouwhat.source-tar-sha256=' + record['files']['source.tar'], '-t', image, '-'],
                input=(folder / 'source.tar').read_bytes(), timeout=700)
    finally:
        # Runtime images start from scratch and never inherit this build-only label.
        runtime.execute('platform-test-cache-cleanup', ['docker', 'image', 'prune', '--force',
            '--filter', 'label=cn.tellyouwhat.platform-test-build-source=' + source], timeout=120)


def verify_running(runtime, folder, source, label):
    for service in running_services(folder):
        name = PROJECT + '-' + service + '-1'
        running = json.loads(runtime.execute(label + '-' + service, ['docker', 'inspect', name]))[0]
        if (running['Config']['Image'] != PROJECT + '-' + service + ':' + source or not running['State']['Running']
                or running['State'].get('OOMKilled') or running.get('RestartCount')):
            raise OperationError('platform test process differs from the selected healthy image')
        if service == 'gateway' and recording.available(folder):
            recording.verify_gateway(running)
        if service == 'admin':
            admin.verify(running, folder)
        else:
            journal.verify_read_aloud(running, folder, service)
        mounts = [m for m in running.get('Mounts', []) if m.get('Destination') == STOREKIT_KEY_TARGET]
        expected_mount = service == 'gateway' and storekit_selected(folder)
        if len(mounts) != int(expected_mount) or any(
                m.get('Type') != 'bind' or m.get('RW') is not False or m.get('Source') != str(STOREKIT_KEY) for m in mounts):
            raise OperationError('platform test StoreKit key escaped its read-only gateway mount')
        if albums.selected(folder):
            if service == 'gateway':
                albums.verify_gateway(running, folder)
            elif service == 'worker' and any(e.split('=', 1)[0].startswith('ALBUM_') and e.split('=', 1)[0] not in albums.REGISTRY
                     for e in running.get('Config', {}).get('Env', [])):
                raise OperationError('AI worker received Albums private credentials')
        if service == 'worker':
            for attempt in range(30):
                try:
                    status = json.loads(runtime.execute(label + '-worker-status', ['docker', 'exec', name,
                        '/servicecheck', '--lifecycle', 'status', '--role', 'worker'], timeout=5))
                    if status.get('httpEnabled') and status.get('backgroundEnabled'):
                        break
                except (OperationError, ValueError):
                    pass
                if attempt == 29:
                    raise OperationError('platform test worker is not accepting work')
                time.sleep(1)
    if albums.worker_selected(folder):
        albums.verify_worker(runtime, folder, source)


def require_separate_health_resources(runtime, folder):
    if 'health' not in applications(folder):
        return
    app = read_environment(folder / 'runtime.env')
    for key in ('HEALTH_ARK_API_KEY', 'TOS_ACCESS_KEY', 'TOS_SECRET_KEY', *HEALTH_ENDPOINTS):
        if not runtime.config.get(key) or app[key] == runtime.config[key]:
            raise OperationError('Health test credentials and endpoints must differ from verified production resources')


def require_installed_operations(runtime, folder):
    if not recording.available(folder) and 'journal' not in applications(folder):
        return
    # Scheduled jobs import the host copy, even when activation runs from a staged release.
    source = Path(__file__).resolve().parent
    installed = runtime.root / 'deploy/tencent'
    for name in ('operations.py', 'ops_common.py', 'ops_backup.py', 'ops_offsite.py', 'ops_cos.py', 'ops_recording.py', 'ops_albums.py', 'release.py', 'test_routes.py', 'platform_test_deploy.py',
                 'platform_test_artifacts.py', 'platform_test_maintenance.py', 'platform_test_storage.py',
                 'platform_test_journal.py', 'platform_test_albums.py', 'platform_test_admin.py', 'platform_test_schema.py',
                 'albums_checkpoint.py', 'albums_artifacts.py', 'albums_media.py', 'albums_recovery.py', '../albums/backup.py',
                 '../albums/deletion_ledger.py', '../albums/asset_deletion_ledger.py', '../albums/collection_deletion_ledger.py'):
        path = installed / name
        if (path.is_symlink() or not path.is_file() or path.stat().st_uid != runtime.root.stat().st_uid
                or path.stat().st_mode & 0o022 or path.read_bytes() != (source / name).read_bytes()):
            raise OperationError('install the matched scheduled operations through the production release before shared test admission')


def photo_worker_transition(before, after):
    from platform_test_schema import plan
    old, new = plan(before, after)
    return bool((set(new) - set(old)) & {
        '0080_album_photo_multipart.sql', '0081_album_photo_completion_fence.sql'})


def verify_transition_processes(runtime, before, after, old_source, source):
    # Recovery may replace only this exact reviewed pair, never an unrelated deployment.
    if running_services(before) != running_services(after):
        raise OperationError('photo writer migration must not also change the shared service topology')
    for service in (*running_services(before), 'albumworker'):
        project = albums.PROJECT if service == 'albumworker' else PROJECT
        images = {PROJECT + '-' + service + ':' + revision for revision in (old_source, source)}
        if service == 'albumworker' and not albums.worker_selected(before):
            images.add('tellyouwhat-albums-test-development-albumworker:' +
                       read_environment(before / 'compose.env')['PLATFORM_ALBUM_SOURCE'])
        container = json.loads(runtime.execute('platform-test-photo-transition-' + service,
            ['docker', 'inspect', project + '-' + service + '-1']))[0]
        config = container.get('Config', {})
        if (config.get('Image') not in images
                or config.get('Labels', {}).get('com.docker.compose.project') != project):
            raise OperationError('photo writer transition found an unrelated process; retain recovery state')


def rollback_update(runtime, before, after, old_source):
    try:
        if albums.worker_selected(after) or albums.worker_selected(before):
            albums.start_worker(runtime, before, recovering=True)
        added = tuple(service for service in running_services(after) if service not in running_services(before))
        if added:
            runtime.execute('platform-test-update-stop-added', compose(after, 'stop', '-t', '30', *added), timeout=90)
    finally:
        runtime.execute('platform-test-update-rollback', compose(before, 'up', '-d', '--no-build', '--no-deps', *running_services(before)), timeout=120)
        ready(before)
        verify_running(runtime, before, old_source, 'platform-test-rollback-check')
        if albums.worker_selected(after):
            albums.require_resources(runtime, before)


def recover_photo_worker_transition(runtime, source, previous_source, folder, record):
    path = runtime.state / 'platform-test.json'
    if not path.exists():
        return
    state = json.loads(private_file(runtime, path, 16384))
    pending = state.get('album_worker_transition')
    if pending is None:
        return
    before, old_record, _ = selection(runtime, previous_source)
    if (state.get('source') != previous_source or state.get('release') != str(before)
            or state.get('files') != old_record['files']
            or pending != {'source': source, 'files': record['files']}
            or not albums.selected(folder) or not photo_worker_transition(before, folder)):
        raise OperationError('photo writer recovery does not match the interrupted deployment')
    owner = json.loads(private_file(runtime, runtime.state / 'artifact-owners/platform-test.json', 16384))
    if (owner.get('current', {}).get('source') != previous_source
            or str(before) not in owner['current'].get('paths', [])):
        raise OperationError('photo writer recovery is not bound to its registered owner')
    verify_transition_processes(runtime, before, folder, previous_source, source)
    rollback_update(runtime, before, folder, previous_source)
    state.pop('album_worker_transition')
    atomic_json(path, state)


def update_configuration(runtime, source, previous_source, folder, record):
    state_path = runtime.state / 'platform-test.json'
    previous = json.loads(private_file(runtime, state_path, 16384))
    owner = json.loads(private_file(runtime, runtime.state / 'artifact-owners/platform-test.json', 16384))
    old, _, _ = selection(runtime, previous_source)
    if (source == previous_source or previous.get('source') != previous_source or previous.get('release') != str(old)
            or owner.get('current', {}).get('source') != previous_source
            or str(old) not in owner['current'].get('paths', [])):
        raise OperationError('platform test update does not match the registered running release')
    recording.require_transition(old, folder)
    admin.require_transition(old, folder)
    before_apps, after_apps = applications(old), applications(folder)
    retiring_albums = (before_apps == ['health', 'journal', 'birthday', 'albums']
                       and after_apps == ['health', 'journal', 'birthday'])
    if not retiring_albums and not set(before_apps) <= set(after_apps):
        raise OperationError('platform test update cannot silently disable an existing application')
    permitted = {'BIRTHDAY_DEV_ACTIVATION_SECRET', 'BIRTHDAY_ALLOWED_APP_BUILDS', 'HEALTH_ALLOWED_APP_BUILDS',
                 'BIRTHDAY_AI_ENABLED', 'BIRTHDAY_AI_ONLY', 'PLATFORM_APPS'}
    if 'health' not in before_apps and 'health' in after_apps:
        permitted |= HEALTH_SETTINGS | TOS_SETTINGS
    if 'journal' not in before_apps and 'journal' in after_apps:
        permitted |= journal.SETTINGS
    if 'journal' in after_apps:
        permitted |= {'JOURNAL_ALLOWED_APP_BUILDS', 'JOURNAL_RECORDING_ENABLED'} | journal.READ_ALOUD_SETTINGS
    permitted |= STOREKIT_SETTINGS
    compose_changes = {'PLATFORM_TEST_ENV_FILE', 'PLATFORM_TEST_IMAGE_TAG'}
    if admin.selected(folder):
        compose_changes.add('PLATFORM_TEST_ADMIN_ENV_FILE')
    if retiring_albums:
        permitted |= set(albums.REGISTRY)
        compose_changes |= albums.COMPOSE_KEYS
    if 'albums' in after_apps:
        compose_changes.add('PLATFORM_ALBUM_ENV_FILE')
        compose_changes.add('PLATFORM_ALBUM_WORKER_ENV_FILE')
        if 'albums' not in before_apps:
            permitted |= set(albums.REGISTRY)
            compose_changes |= albums.COMPOSE_KEYS
        else:
            albums.require_transition(old, folder)
        if albums.worker_selected(folder) and not albums.selected(old):
            raise OperationError('admit and back up Albums before activating its media processing')
        if albums.worker_selected(old) and not albums.worker_selected(folder):
            raise OperationError('platform test update cannot silently disable Albums media processing')
    for filename, allowed in [('compose.env', compose_changes),
                              ('runtime.env', permitted)]:
        before, after = read_environment(old / filename), read_environment(folder / filename)
        if {k: v for k, v in before.items() if k not in allowed} != {k: v for k, v in after.items() if k not in allowed}:
            raise OperationError('enrollment update cannot replace unrelated configuration or credentials')
    from platform_test_schema import plan, applied
    old_names, new_names = plan(old, folder)
    verify_running(runtime, old, previous_source, 'platform-test-update-running')
    rows = runtime.execute('platform-test-update-schema', ['docker', 'exec', PROJECT + '-mysql-1', 'sh', '-c',
        'MYSQL_PWD="$MYSQL_PASSWORD" exec mysql --user="$MYSQL_USER" --database=platform_test --batch --skip-column-names '
        '-e "SELECT COUNT(*),MAX(name) FROM schema_migrations;"']).decode().strip()
    actual = applied(runtime, PROJECT)
    recorded = (previous['migrations'], previous['latest_migration'])
    if (actual not in (old_names, new_names) or rows != str(len(actual)) + '\t' + actual[-1]
            or recorded not in ((len(old_names), old_names[-1]), (len(new_names), new_names[-1]))):
        raise OperationError('platform test schema does not match either reviewed release')
    pending_migration = actual != new_names
    album_schema = albums.schema_plan(runtime, folder, previous) if 'albums' in after_apps else None
    photo_fence = 'albums' in after_apps and photo_worker_transition(old, folder)
    if photo_fence and not albums.worker_selected(folder):
        raise OperationError('photo writer migration requires its matching selected media worker')
    snapshot = None
    if 'albums' in after_apps and ('albums' not in before_apps or photo_fence or (album_schema and album_schema[2])
                                  or (albums.worker_selected(folder) and not albums.worker_selected(old))):
        from ops_backup import create_backup, verify_backup
        snapshot = create_backup(runtime)
        manifest = verify_backup(runtime, runtime.backups / snapshot['filename'])
        if not manifest.get('recovery_platform_test') or not manifest.get('recovery_albums_development'):
            raise OperationError('Albums admission or migration requires its full authenticated development backup')
    recording.prepare(runtime, folder)
    journal.prepare_read_aloud(runtime, folder)
    runtime.execute('platform-test-compose', compose(folder, 'config', '--quiet'))
    if albums.worker_selected(folder):
        runtime.execute('platform-test-album-worker-compose', albums.worker_command(folder, 'config', '--quiet'))
    build_images(runtime, folder, record, source)
    if photo_fence:
        verify_transition_processes(runtime, old, folder, previous_source, source)
        previous = {**previous, 'album_worker_transition': {'source': source, 'files': record['files']}}
        atomic_json(state_path, previous)
    activation_started = False
    try:
        if photo_fence or (retiring_albums and albums.worker_selected(old)):
            activation_started = retiring_albums
            albums.stop_worker(runtime)
        if pending_migration:
            # Keep APIs available; photo writers have drained before either database is changed.
            runtime.execute('platform-test-update-migrate', compose(folder, 'run', '--rm', '--no-deps', 'migrate'), timeout=180)
            if applied(runtime, PROJECT) != new_names:
                raise OperationError('platform test migration result differs from its reviewed source')
        if pending_migration or recorded != (len(new_names), new_names[-1]):
            previous = {**previous, 'migrations': len(new_names), 'latest_migration': new_names[-1], 'schema_source': source}
            atomic_json(state_path, previous)
        if album_schema and album_schema[1]:
            album_names, extension, pending = album_schema
            if pending:
                runtime.execute('platform-test-update-album-migrate', compose(folder, 'run', '--rm', '--no-deps', 'album-migrate'), timeout=180)
                if albums.applied_schema(runtime) != album_names:
                    raise OperationError('Albums migration result differs from its reviewed source')
            # Keep forward DDL in recovery state even when candidate activation fails.
            previous = {**previous, 'album_schema_extensions': extension,
                        'album_migrations': len(album_names), 'album_latest_migration': album_names[-1]}
            atomic_json(state_path, previous)
        activation_started = True
        if albums.worker_selected(folder) or (albums.worker_selected(old) and not retiring_albums):
            albums.start_worker(runtime, folder)
        runtime.execute('platform-test-update-start', compose(folder, 'up', '-d', '--no-build', '--no-deps', *running_services(folder)), timeout=120)
        ready(folder)
        verify_running(runtime, folder, source, 'platform-test-update-check')
        if retiring_albums:
            previous = {k: v for k, v in previous.items() if not k.startswith('album_')}
        previous = {k: v for k, v in previous.items() if k != 'album_worker_transition'}
        result = {**previous, 'source': source, 'release': str(folder), 'files': record['files'],
                  'apps': after_apps,
                  'previous': {k: v for k, v in previous.items() if k != 'previous'},
                  'real_app_attest_verified': False}
        if snapshot:
            result['pre_update_backup'] = snapshot['filename']
        else:
            result.pop('pre_update_backup', None)
        atomic_json(state_path, result)
        return result
    except Exception:
        if not photo_fence and not activation_started:
            raise
        rollback_update(runtime, old, folder, previous_source)
        atomic_json(state_path, {k: v for k, v in previous.items() if k != 'album_worker_transition'})
        raise


@contextlib.contextmanager
def test_operations_transition(runtime, update_from):
    # Test validators travel with the release; the shared backup change is pinned below.
    recovery_sql = ('migrations/0077_album_collections.sql', 'migrations/0078_album_asset_deletion_ledger.sql')
    names = tuple('deploy/tencent/' + name for name in (
        'platform_test_deploy.py', 'platform_test_journal.py', 'platform_test_albums.py', 'platform_test_schema.py',
        'platform_test_artifacts.py', 'platform_test_admin.py', 'test_routes.py', 'albums_checkpoint.py', 'albums_artifacts.py', 'albums_media.py', 'albums_recovery.py')) + (
            'deploy/albums/backup.py', 'deploy/albums/deletion_ledger.py', 'deploy/albums/asset_deletion_ledger.py',
            'deploy/albums/collection_deletion_ledger.py') + recovery_sql
    source, installed = Path(__file__).resolve().parents[2], runtime.root
    from platform_test_schema import ADDITIONS
    for name in recovery_sql:
        expected, path = source / name, installed / name
        if (expected.is_symlink() or not expected.is_file()
                or hashlib.sha256(expected.read_bytes()).hexdigest() != ADDITIONS[name]):
            raise OperationError('unreviewed recovery SQL input')
        if (path.is_symlink() or path.parent.is_symlink()
                or (path.exists() and (not path.is_file() or path.stat().st_uid != runtime.root.stat().st_uid
                                       or path.stat().st_mode & 0o022))):
            raise OperationError('recovery SQL inputs must be operator owned regular files')
    changed = {n: (source / n).read_bytes() for n in names if not (installed / n).exists() or (installed / n).read_bytes() != (source / n).read_bytes()}
    shared, shared_sources = {}, {}
    for name in SHARED_BACKUP_UPGRADE:
        for base in (installed, source):
            path = base / 'deploy' / name
            if (path.is_symlink() or not path.is_file() or path.stat().st_uid != runtime.root.stat().st_uid
                    or path.stat().st_mode & 0o022 or path.stat().st_size > 131072):
                raise OperationError('shared backup operations must be bounded and operator owned')
        before, after = (installed / 'deploy' / name).read_bytes(), (source / 'deploy' / name).read_bytes()
        shared[name] = hashlib.sha256(before).hexdigest(), hashlib.sha256(after).hexdigest()
        shared_sources[name] = after
    shared_upgrade = False
    previous_shared = {name: (running, *SHARED_BACKUP_INTERMEDIATE.get(name, ()))
                       for name, (running, _) in SHARED_BACKUP_UPGRADE.items()}
    if any(before != after for before, after in shared.values()):
        # A killed producer may have copied only some members; all must still be from this exact pair.
        shared_upgrade = all(pair[1] == SHARED_BACKUP_UPGRADE[name][1]
                             and pair[0] in (*previous_shared[name], pair[1]) for name, pair in shared.items())
        backup = 'tencent/ops_backup.py'
        legacy = ('e367cbe4f1e5068664b3ad2ca9e152d9dbac73e2df46ae988d9d13ae8e50c577',
                  'c4f84df20f967623fbfe79c529ba04bf9a041bc52e323a4f6c8bfcbef8c98a59')
        if shared_upgrade:
            changed.update(('deploy/' + name, data) for name, data in shared_sources.items())
        elif shared[backup] == legacy and all(a == b for name, (a, b) in shared.items() if name != backup):
            changed['deploy/' + backup] = shared_sources[backup]
        else:
            raise OperationError('shared backup update is outside the reviewed recovery-helper transition')
    common = 'deploy/tencent/ops_common.py'
    if (installed / common).read_bytes() != (source / common).read_bytes():
        reviewed = ('f40f082086541ecf459d4e7558dd63440cc09de4c82c68daf65603d764a5eedc',
                    '99d57f833caec50508a8f0ddde4432f67fedada5465564ec4103511b2974f760')
        before, after = (hashlib.sha256((folder / common).read_bytes()).hexdigest() for folder in (installed, source))
        if before not in reviewed or after != '64779e74fa99c2c41a804c9c9803c8914ce0f0592386200d718494c653779d24':
            raise OperationError('shared operations update is outside the reviewed registered-test ownership protection')
        changed[common] = (source / common).read_bytes()
    if not changed:
        yield
        return
    if not update_from:
        raise OperationError('install matched scheduled operations or update an existing registered test release')
    state = json.loads(private_file(runtime, runtime.state / 'platform-test.json', 16384))
    if state.get('source') != update_from:
        raise OperationError('test operations update does not match the running source')
    previous, _, _ = selection(runtime, update_from)
    originals = {}
    with tarfile.open(previous / 'source.tar') as archive:
        for name in changed:
            path = installed / name
            if name.startswith(('deploy/albums/', 'migrations/')) and not path.exists() and not path.is_symlink():
                try:
                    member = archive.getmember(name)
                except KeyError:
                    if name == 'deploy/albums/backup.py' or name in recovery_sql:
                        raise OperationError('registered recovery implementation or SQL input is unavailable')
                else:
                    if not member.isfile() or not 0 < member.size < 65536:
                        raise OperationError('registered Albums snapshot implementation is unavailable')
                originals[name] = None
                continue
            if name in ('deploy/tencent/platform_test_admin.py', 'deploy/tencent/albums_media.py', 'deploy/tencent/albums_recovery.py') and not path.exists() and not path.is_symlink():
                try:
                    archive.getmember(name)
                except KeyError:
                    originals[name] = None
                    continue
                raise OperationError('registered test helper is unexpectedly missing')
            if path.is_symlink() or path.stat().st_uid != runtime.root.stat().st_uid or path.stat().st_mode & 0o022:
                raise OperationError('test operations must be operator owned')
            originals[name] = path.read_bytes()
            try:
                member = archive.getmember(name)
            except KeyError as error:
                raise OperationError('installed test operations are absent from the registered rollback source') from error
            if not member.isfile() or member.size > 131072:
                raise OperationError('registered test operations are unavailable')
            baseline = archive.extractfile(member).read()
            shared_name = name.removeprefix('deploy/')
            if shared_upgrade and shared_name in SHARED_BACKUP_UPGRADE:
                if (hashlib.sha256(baseline).hexdigest() not in previous_shared[shared_name]
                        or hashlib.sha256(originals[name]).hexdigest() not in (*previous_shared[shared_name], SHARED_BACKUP_UPGRADE[shared_name][1])):
                    raise OperationError('shared backup baseline differs from the registered rollback source')
                originals[name] = baseline
            elif baseline != originals[name]:
                raise OperationError('installed test operations differ from the registered rollback source')
    created_directories = []
    def replace(files):
        # Install imported modules first; remove new modules last on rollback.
        for name in sorted(files, key=lambda name: (files[name] is None, name not in ('deploy/tencent/platform_test_admin.py', 'deploy/tencent/albums_media.py'))):
            data = files[name]
            target = installed / name
            if data is None:
                target.unlink(missing_ok=True)
                continue
            if not target.parent.exists():
                target.parent.mkdir(mode=0o755)
                created_directories.append(target.parent)
            if (target.parent.is_symlink() or target.parent.stat().st_uid != runtime.root.stat().st_uid
                    or target.parent.stat().st_mode & 0o022):
                raise OperationError('test operations directory must be operator owned')
            temporary = target.parent / ('.' + target.name + '.transition')
            output = os.fdopen(os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), 'wb')
            created = os.fstat(output.fileno())
            try:
                with output:
                    output.write(data)
                    output.flush()
                    os.fchmod(output.fileno(), 0o644)
                    os.fsync(output.fileno())
                current = temporary.lstat()
                if (current.st_dev, current.st_ino, current.st_nlink) != (created.st_dev, created.st_ino, 1):
                    raise OperationError('pending test operations changed; preserved')
                temporary.replace(target)
            finally:
                if temporary.exists() or temporary.is_symlink():
                    current = temporary.lstat()
                    if (current.st_dev, current.st_ino, current.st_nlink) != (created.st_dev, created.st_ino, 1):
                        raise OperationError('pending test operations changed; preserved')
                    temporary.unlink()
    try:
        replace(changed)
        yield
    except BaseException:
        replace(originals)
        for directory in reversed(created_directories):
            directory.rmdir()
        raise


def activate(runtime, source, update_from=None):
    require_operator(runtime.root)
    for name in ('operations', 'deployment'):
        with (runtime.state / (name + '.lock')).open('r') as handle:
            try:
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                continue
            raise OperationError('platform test bootstrap requires both owner locks')
    with test_operations_transition(runtime, update_from):
        return activate_selected(runtime, source, update_from)


def activate_selected(runtime, source, update_from):
    folder, record, migrations = selection(runtime, source)
    require_installed_operations(runtime, folder)
    require_separate_health_resources(runtime, folder)
    stable = json.loads((runtime.state / 'blue-green.json').read_text())
    if stable.get('phase') != 'STABLE':
        raise OperationError('wait for a stable production release')
    assert_route(stable['current'])
    if update_from:
        recover_photo_worker_transition(runtime, source, update_from, folder, record)
    if 'journal' in applications(folder):
        journal.require_resources(runtime, read_environment(folder / 'runtime.env'))
    if albums.selected(folder):
        albums.require_resources(runtime, folder)
        if not update_from:
            raise OperationError('Albums admission requires an existing backed-up shared test service')
    if update_from:
        return update_configuration(runtime, source, update_from, folder, record)
    if ((runtime.state / 'platform-test.json').exists() or runtime.execute('platform-test-existing', [
            'docker', 'ps', '-aq', '--filter', 'label=com.docker.compose.project=' + PROJECT]).strip()
            or runtime.execute('platform-test-volumes', ['docker', 'volume', 'ls', '-q', '--filter', 'name=^' + PROJECT + '_']).strip()):
        raise OperationError('platform test data already exists; do not repeat bootstrap')
    recording.prepare(runtime, folder)
    journal.prepare_read_aloud(runtime, folder)
    runtime.execute('platform-test-compose', compose(folder, 'config', '--quiet'))
    build_images(runtime, folder, record, source)
    try:
        runtime.execute('platform-test-databases', compose(folder, 'up', '-d', '--wait', '--wait-timeout', '120', 'mysql', 'redis'), timeout=180)
        runtime.execute('platform-test-migrate', compose(folder, 'run', '--rm', '--no-deps', 'migrate'), timeout=180)
        runtime.execute('platform-test-start', compose(folder, 'up', '-d', '--no-build', '--no-deps', *running_services(folder)), timeout=120)
        ready(folder)
        verify_running(runtime, folder, source, 'platform-test-running')
        rows = runtime.execute('platform-test-schema', ['docker', 'exec', PROJECT + '-mysql-1', 'sh', '-c',
            'MYSQL_PWD="$MYSQL_PASSWORD" exec mysql --user="$MYSQL_USER" --database=platform_test --batch --skip-column-names '
            '-e "SELECT COUNT(*),MAX(name) FROM schema_migrations; SELECT COUNT(*) FROM apps WHERE app_id=\'birthday\'; SELECT COUNT(*) FROM app_attest_keys;"']).decode().splitlines()
        if rows != [str(len(migrations)) + '\t' + migrations[-1], '1', '0']:
            raise OperationError('fresh platform test schema or identity rows are unexpected')
        assert_route(stable['current'])
        result = {'source': source, 'release': str(folder), 'project': PROJECT, 'apps': applications(folder), 'api_host': HOST,
                  'port': 18790, 'files': record['files'], 'migrations': len(migrations), 'latest_migration': migrations[-1],
                  'previous': None, 'public_route_verified': False, 'real_app_attest_verified': False, 'backup_verified': False}
        atomic_json(runtime.state / 'platform-test.json', result)
        return result
    except Exception:
        runtime.execute('platform-test-stop-failed', compose(folder, 'stop', '-t', '30', *running_services(folder)), timeout=90)
        assert_route(stable['current'])
        raise


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--backend-dir', default='/opt/tellyouwhat/backend')
    parser.add_argument('--source', required=True)
    parser.add_argument('--source-run', default='platform-test-bootstrap')
    parser.add_argument('--update-from', help='exact current source; only explicitly reviewed additive schema changes')
    parser.add_argument('--activate', action='store_true', help=argparse.SUPPRESS)
    args = parser.parse_args()
    os.umask(0o077)
    runtime = Runtime(args.backend_dir)
    folder, _, _ = selection(runtime, args.source)
    if args.activate:
        activate(runtime, args.source, args.update_from)
        return
    command = [sys.executable, str(Path(__file__).resolve()), '--backend-dir', str(runtime.root), '--source', args.source, '--activate']
    if args.update_from:
        command += ['--update-from', args.update_from]
    result = development_deploy(runtime, 'platform-test', [str(folder)], [PROJECT + '-' + s + ':' + args.source for s in image_services(folder)],
                               args.source, args.source_run, command, 'http://127.0.0.1:18790/readyz', verify_host=HOST)
    print(json.dumps(result, sort_keys=True))


if __name__ == '__main__':
    try:
        main()
    except (OperationError, OSError, ValueError, tarfile.TarError):
        print(json.dumps({'passed': False, 'error': 'platform test bootstrap failed; inspect private operations diagnostics'}))
        sys.exit(1)
