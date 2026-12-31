"""Deploy the independent platform test database and selected development APIs."""

import argparse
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
from ops_common import OperationError, Runtime, atomic_json, atomic_text, read_environment
from test_routes import RejectRedirects
import platform_test_journal as journal
import platform_test_storage as recording
import platform_test_admin as admin
import platform_test_volcengine as volcengine

PROJECT = 'tellyouwhat-platform-test'
FILES = {'source.tar': 64 * 1024**2, 'compose.platform-test.yaml': 32768,
         'runtime.env': 32768, 'compose.env': 16384}
HEALTH_HOST = 'api-test.health.tellyouwhat.cn'
AD_HOC_APPS = {
    'health': 'cn.tellyouwhat.healthapp.dev',
    'journal': journal.FIXED['JOURNAL_APPLE_BUNDLE_ID'],
}
# Health preview derives CFBundleVersion from the workflow run number and attempt.
BUILD_NUMBER = {'health': r'[1-9][0-9]{0,11}(?:\.[0-9]{1,2}){0,2}', 'journal': r'[1-9][0-9]{0,11}'}
BUILD_ADMISSION_PENDING = 'platform-test-build-admission.pending.json'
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
                'APP_STORE_PRIVATE_KEY_PATH': STOREKIT_KEY_TARGET,
                'APP_STORE_ROOT_PEM_PATH': '/config/apple-app-store-roots.pem',
                'APP_STORE_APP_APPLE_ID': {'HEALTH': '6824089036', 'JOURNAL': '6824089154'}[prefix]}
    if values != expected or not isolated:
        raise OperationError('development StoreKit must use the reviewed Sandbox app and mounted key')


def storekit_selected(folder):
    return (folder / STOREKIT_OVERLAY).exists()


def valid_build_list(app, value):
    return all(re.fullmatch(BUILD_NUMBER[app], part) for part in value.split(','))


def applications(folder):
    return read_environment(folder / 'runtime.env').get('PLATFORM_APPS', '').split(',')


def selection_files(folder):
    return {**FILES,
            **(journal.READ_ALOUD_FILES if journal.read_aloud_selected(folder) else {}),
            **(admin.FILES if admin.selected(folder) else {}),
            **({STOREKIT_OVERLAY: 4096} if storekit_selected(folder) else {})}


def running_services(folder):
    return ('gateway', 'worker') + (('admin',) if admin.selected(folder) else ())


def image_services(folder):
    return (*running_services(folder), 'migrate', *(('maintenance',) if recording.available(folder) else ()))


def private_file(runtime, path, limit):
    if (path.is_symlink() or not path.is_file() or path.stat().st_uid != runtime.root.stat().st_uid
            or path.stat().st_mode & 0o077 or not 0 < path.stat().st_size <= limit):
        raise OperationError('platform test inputs must be private, bounded and operator owned')
    return path.read_bytes()


def release_folder(runtime, source):
    if not re.fullmatch('[a-f0-9]{40}', source or ''):
        raise OperationError('a complete platform test source revision is required')
    folder = runtime.root / '.platform-test/releases' / source
    for path in (folder.parent.parent, folder.parent, folder):
        if (path.is_symlink() or not path.is_dir() or path.stat().st_mode & 0o077
                or path.stat().st_uid != runtime.root.stat().st_uid):
            raise OperationError('platform test release must be private and operator owned')
    return folder


def selection(runtime, source):
    folder = release_folder(runtime, source)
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
    if (any(k.startswith('ARK_MANAGEMENT_') for k in app)
            or any(k in app for k in ('DATABASE_DSN', 'REDIS_URL', 'MYSQL_ROOT_PASSWORD'))
            or any(p in v for p in passwords for v in app.values())):
        raise OperationError('platform test identity or credential boundary is invalid')
    with tarfile.open(folder / 'source.tar') as archive:
        members = archive.getmembers()
        if (sum(m.size for m in members) > 128 * 1024**2 or any(
                Path(m.name).is_absolute() or '..' in Path(m.name).parts or not (m.isfile() or m.isdir()) for m in members)):
            raise OperationError('unsafe platform test source archive')
        names = {m.name for m in members if m.isfile()}
        if not {'go.mod', 'go.sum', 'cmd/gateway/main.go', 'cmd/migrate/main.go'} <= names:
            raise OperationError('platform test build source is incomplete')
        if archive.extractfile('compose.platform-test.yaml').read() != (folder / 'compose.platform-test.yaml').read_bytes():
            raise OperationError('platform test Compose differs from selected source')
        journal.validate_read_aloud_overlay(folder, archive)
        admin.validate(folder, compose, archive)
        if storekit_selected(folder):
            overlay = (folder / STOREKIT_OVERLAY).read_bytes()
            if (STOREKIT_OVERLAY not in names or archive.extractfile(STOREKIT_OVERLAY).read() != overlay
                    or hashlib.sha256(overlay).hexdigest() != STOREKIT_OVERLAY_SHA256
                    or not any(app.get(k) == STOREKIT_KEY_TARGET for k in STOREKIT_SETTINGS)):
                raise OperationError('platform test StoreKit mount differs from the reviewed source')
        config = archive.extractfile('internal/config/platform.go') if 'internal/config/platform.go' in names else None
        explicit_apps = config is not None and b'"PLATFORM_APPS"' in config.read()
        if not explicit_apps or (app.get('PLATFORM_APPS') not in ('health', 'health,journal') and not admin.previous(folder)):
            raise OperationError('platform test applications must be selected explicitly')
        migrations = sorted(n.split('/')[-1] for n in names if re.fullmatch(r'migrations/\d{4}_[^/]+\.sql', n))
        if not migrations:
            raise OperationError('platform test source contains no migrations')
    health = {'HEALTH_APPLE_BUNDLE_ID': 'cn.tellyouwhat.healthapp.dev', 'HEALTH_APPLE_TEAM_ID': 'T6DD96HY2B',
              'HEALTH_API_HOSTS': HEALTH_HOST, 'HEALTH_APP_ATTEST_ENV': 'production',
              'HEALTH_SCHEMA_MANIFEST_PATH': '/config/schema-manifest.json',
              'HEALTH_ARK_BASE_URL': 'https://ark.cn-beijing.volces.com',
              # Current test mapping: mini audio up to 12, pro 2.1 output 30 CNY per million tokens.
              'HEALTH_ARK_MAX_INPUT_CNY_PER_MILLION': '12',
              'HEALTH_ARK_MAX_OUTPUT_CNY_PER_MILLION': '30',
              'TOS_ENDPOINT': 'https://tos-cn-beijing.volces.com', 'TOS_REGION': 'cn-beijing'}
    volcengine.validate(runtime, app, compose)
    if (not app.get('TOS_BUCKET') or any(app.get(k) != v for k, v in health.items())
            or not valid_build_list('health', app.get('HEALTH_ALLOWED_APP_BUILDS', ''))
            or any(not app.get(k) for k in ('TOS_ACCESS_KEY', 'TOS_SECRET_KEY', 'HEALTH_ARK_API_KEY'))
            or any(not re.fullmatch('ep-[a-z0-9-]+', app.get(k, '')) for k in HEALTH_ENDPOINTS)
            or any(k.startswith('HEALTH_') and k not in HEALTH_SETTINGS for k in app)
            or any(k.startswith('TOS_') and k not in TOS_SETTINGS for k in app)):
        raise OperationError('Health test identity, media or model resources are invalid')
    audio = journal.audio_settings(compose)
    if audio and ('journal' not in applications(folder) or recording.digest(folder) != recording.AUDIO_COMPOSE
                  or set(audio) != journal.AUDIO_STORY_SETTINGS):
        raise OperationError('Journal test audio must be scoped to its gateway')
    if 'journal' in applications(folder):
        journal.validate(app)
        if app.get('JOURNAL_RECORDING_ENABLED') == 'true' and not recording.available(folder):
            raise OperationError('Journal recordings require the reviewed test storage mount')
    elif any(k.startswith('JOURNAL_') for k in app):
        raise OperationError('Journal credentials require its explicit test application selection')
    for prefix in ('HEALTH', 'JOURNAL'):
        validate_storekit(app, prefix, source, isolated=storekit_selected(folder))
    return folder, record, migrations


def compose(folder, *args):
    return ['docker', 'compose', '--project-name', PROJECT, '--env-file', str(folder / 'compose.env'),
            '-f', str(folder / 'compose.platform-test.yaml'),
            *(['-f', str(folder / journal.READ_ALOUD_OVERLAY)] if journal.read_aloud_selected(folder) else []),
            *(['-f', str(folder / admin.OVERLAY)] if admin.selected(folder) else []),
            *(['-f', str(folder / STOREKIT_OVERLAY)] if storekit_selected(folder) else []), *args]


def ready(folder):
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), RejectRedirects)
    for _ in range(30):
        try:
            hosts = [HEALTH_HOST]
            apps = applications(folder)
            if 'journal' in apps:
                hosts.append(journal.HOST)
            for host in hosts:
                request = urllib.request.Request('http://127.0.0.1:18790/readyz', headers={'Host': host})
                with opener.open(request, timeout=2) as response:
                    payload = json.load(response)
                    if response.status != 200 or payload.get('status') != 'ready':
                        raise ValueError('not ready')
            if folder and admin.selected(folder):
                admin.ready()
            return
        except (OSError, ValueError, OperationError):
            pass
        time.sleep(1)
    raise OperationError('platform test readiness failed')


def require_images(runtime, folder, record, source):
    for service in image_services(folder):
        image = PROJECT + '-' + service + ':' + source
        raw = runtime.execute('platform-test-image-check', ['docker', 'image', 'inspect', image])
        labels = json.loads(raw)[0]['Config']['Labels']
        if (labels.get('org.opencontainers.image.revision') != source
                or labels.get('cn.tellyouwhat.source-tar-sha256') != record['files']['source.tar']):
            raise OperationError('test images must come from the selected CI archive')


def verify_running(runtime, folder, source, label):
    for service in running_services(folder):
        name = PROJECT + '-' + service + '-1'
        running = json.loads(runtime.execute(label + '-' + service, ['docker', 'inspect', name]))[0]
        if (running['Config']['Image'] != PROJECT + '-' + service + ':' + source or not running['State']['Running']
                or running['State'].get('OOMKilled') or running.get('RestartCount')):
            raise OperationError('platform test process differs from the selected healthy image')
        journal.verify_audio(running, folder, service)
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


def require_separate_health_resources(runtime, folder):
    app = read_environment(folder / 'runtime.env')
    for key in ('HEALTH_ARK_API_KEY', 'TOS_ACCESS_KEY', 'TOS_SECRET_KEY', *HEALTH_ENDPOINTS):
        if not runtime.config.get(key) or app[key] == runtime.config[key]:
            raise OperationError('Health test credentials and endpoints must differ from verified production resources')


def registered_build_release(runtime, source, app):
    folder = release_folder(runtime, source)
    private_file(runtime, folder / 'runtime.env', FILES['runtime.env'])
    state_path = runtime.state / 'platform-test.json'
    state = json.loads(private_file(runtime, state_path, 65536))
    owner = json.loads(private_file(runtime, runtime.state / 'artifact-owners/platform-test.json', 16384))
    current = owner.get('current') or {}
    images = {PROJECT + '-' + service + ':' + source for service in image_services(folder)}
    if (state.get('source') != source or state.get('release') != str(folder)
            or owner.get('owner') != 'platform-test' or current.get('source') != source
            or str(folder) not in current.get('paths', []) or set(current.get('images', [])) != images
            or app not in applications(folder)):
        raise OperationError('Ad Hoc build admission requires the registered active test release and app')
    return folder, state_path, state


def replace_build_list(config, key, before, after):
    # Preserve the bytes of every setting except this one value, including its quoting.
    pattern = r'(?m)^([ \t]*' + key + r'=)(["\']?)' + re.escape(before) + r'\2([ \t]*\r?)$'
    updated, count = re.subn(pattern, lambda m: m[1] + m[2] + after + m[2] + m[3], config)
    if count != 1:
        raise OperationError('test build list differs from its configuration')
    return updated


def admission_gateway_image(runtime, source, source_digest):
    ref = PROJECT + '-gateway:' + source
    image, = json.loads(runtime.execute('test-build-image', ['docker', 'image', 'inspect', ref]))
    labels = image.get('Config', {}).get('Labels') or {}
    image_id = image.get('Id', '')
    if (labels.get('org.opencontainers.image.revision') != source
            or labels.get('cn.tellyouwhat.source-tar-sha256') != source_digest
            or not re.fullmatch(r'sha256:[a-f0-9]{64}', image_id)):
        raise OperationError('test gateway image differs from its registered source')
    return image_id


def verify_build_gateway(runtime, source, image_id, app, builds):
    prefix, bundle = app.upper(), AD_HOC_APPS[app]
    gateway, = json.loads(runtime.execute('test-build-gateway', ['docker', 'inspect', PROJECT + '-gateway-1']))
    config = gateway.get('Config', {})
    env = dict(item.split('=', 1) for item in config.get('Env', []) if '=' in item)
    if (gateway.get('Image') != image_id or config.get('Image') != PROJECT + '-gateway:' + source
            or not gateway.get('State', {}).get('Running') or gateway.get('RestartCount')
            or gateway.get('State', {}).get('OOMKilled')
            or config.get('Labels', {}).get('com.docker.compose.project') != PROJECT
            or env.get('APP_ENV') != 'development' or env.get(prefix + '_ALLOWED_APP_BUILDS', '') != builds
            or env.get(prefix + '_APPLE_BUNDLE_ID') != bundle):
        raise OperationError('running test gateway differs from the admitted build list or image')


def apply_test_build(runtime, transition, *, admit):
    source, app, before, build, files = (transition[k] for k in ('source', 'app', 'before', 'build', 'files'))
    if (app not in AD_HOC_APPS or not valid_build_list(app, before)
            or not re.fullmatch(BUILD_NUMBER[app], build)
            or build in before.split(',')):
        raise OperationError('invalid pending Ad Hoc build admission')
    prefix, filename = app.upper(), 'runtime.env'
    key = prefix + '_ALLOWED_APP_BUILDS'
    after = before + ',' + build
    folder, state_path, state = registered_build_release(runtime, source, app)
    limit = FILES[filename]
    config_path = folder / filename
    selected_path = folder / 'selection.json'
    selected = json.loads(private_file(runtime, selected_path, 4096))
    current = private_file(runtime, config_path, limit).decode()

    def config_hash(value):
        return hashlib.sha256(value.encode()).hexdigest()

    original = current if config_hash(current) == files[filename] else replace_build_list(current, key, after, before)
    updated = replace_build_list(original, key, before, after)
    changed = {**files, filename: config_hash(updated)}
    if (config_hash(original) != files[filename] or len(updated.encode()) > limit
            or selected.get('source') != source or selected.get('files') not in (files, changed)
            or state.get('files') not in (files, changed)):
        raise OperationError('test configuration changed outside the pending build admission')
    image_id = admission_gateway_image(runtime, source, files['source.tar'])
    value, hashes, builds = (updated, changed, after) if admit else (original, files, before)
    if current != value:
        atomic_text(config_path, value)
    if selected['files'] != hashes:
        atomic_json(selected_path, {**selected, 'files': hashes})
    if state['files'] != hashes:
        atomic_json(state_path, {**state, 'files': hashes})
    selection(runtime, source)
    runtime.execute('test-build-apply', compose(folder, 'up', '-d', '--no-build', '--pull', 'never',
                                                        '--no-deps', '--force-recreate', 'gateway'), timeout=120)
    ready(folder)
    verify_running(runtime, folder, source, 'test-build-ready')
    verify_build_gateway(runtime, source, image_id, app, builds)


def clear_build_admission(path):
    path.unlink()
    descriptor = os.open(path.parent, os.O_RDONLY)
    try:
        os.fsync(descriptor)
    finally:
        os.close(descriptor)


def recover_build_admission(runtime, source):
    pending = runtime.state / BUILD_ADMISSION_PENDING
    if pending.exists() or pending.is_symlink():
        transition = json.loads(private_file(runtime, pending, FILES['runtime.env'] + 4096))
        if not isinstance(transition, dict) or set(transition) != {'source', 'app', 'before', 'build', 'files'}:
            raise OperationError('invalid pending Ad Hoc build admission')
        if transition['source'] != source:
            raise OperationError('interrupted build admission belongs to a different test release')
        apply_test_build(runtime, transition, admit=False)
        clear_build_admission(pending)


def admit_test_build(runtime, source, app, build, *, check_only=False):
    require_operator(runtime.root)
    if app not in AD_HOC_APPS:
        raise OperationError('unknown Ad Hoc app')
    if not re.fullmatch(BUILD_NUMBER[app], build):
        raise OperationError('a positive numeric Ad Hoc build is required')
    prefix, filename = app.upper(), 'runtime.env'
    with runtime.lock(wait_seconds=600), runtime.lock('deployment', wait_seconds=600):
        runtime.refresh()
        if check_only:
            pending = runtime.state / BUILD_ADMISSION_PENDING
            if pending.exists() or pending.is_symlink():
                raise OperationError('finish the pending build admission before checking')
        else:
            recover_build_admission(runtime, source)
        folder, _, state = registered_build_release(runtime, source, app)
        _, record, _ = selection(runtime, source)
        if state.get('files') != record['files']:
            raise OperationError('test release registration differs from its selected files')
        before = read_environment(folder / filename).get(prefix + '_ALLOWED_APP_BUILDS', '')
        if not valid_build_list(app, before):
            raise OperationError('test build list is missing or malformed')
        image_id = admission_gateway_image(runtime, source, record['files']['source.tar'])
        verify_build_gateway(runtime, source, image_id, app, before)
        change = build not in before.split(',')
        if change and check_only:
            raise OperationError('this build is not admitted on the active test gateway')
        if change:
            transition = {'source': source, 'app': app, 'before': before, 'build': build, 'files': record['files']}
            pending = runtime.state / BUILD_ADMISSION_PENDING
            atomic_json(pending, transition)
            try:
                apply_test_build(runtime, transition, admit=True)
            except BaseException:
                recover_build_admission(runtime, source)
                raise
            clear_build_admission(pending)
        else:
            ready(folder)
        return {'verified': True, 'app': app, 'build': build, 'test_source': source,
                'running_configuration_verified': True, 'image_id': image_id, 'changed': change,
                'build_allowlist': True}


def require_installed_operations(runtime, folder):
    # Scheduled jobs import the host copy, even when activation runs from a staged release.
    source = Path(__file__).resolve().parent
    installed = runtime.root / 'deploy/tencent'
    for name in ('operations.py', 'ops_common.py', 'ops_recording.py', 'release.py', 'test_routes.py', 'platform_test_deploy.py',
                 'platform_test_artifacts.py', 'platform_test_maintenance.py', 'platform_test_storage.py',
                 'platform_test_journal.py', 'platform_test_admin.py', 'platform_test_schema.py', 'platform_test_volcengine.py'):
        path = installed / name
        if (path.is_symlink() or not path.is_file() or path.stat().st_uid != runtime.root.stat().st_uid
                or path.stat().st_mode & 0o022 or path.read_bytes() != (source / name).read_bytes()):
            raise OperationError('install the matched scheduled operations through the production release before shared test admission')


def rollback_update(runtime, before, after, old_source):
    try:
        added = tuple(service for service in running_services(after) if service not in running_services(before))
        if added:
            runtime.execute('platform-test-update-stop-added', compose(after, 'stop', '-t', '30', *added), timeout=90)
    finally:
        runtime.execute('platform-test-update-rollback', compose(before, 'up', '-d', '--no-build', '--no-deps', *running_services(before)), timeout=120)
        ready(before)
        verify_running(runtime, before, old_source, 'platform-test-rollback-check')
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
    rotation = volcengine.rotating(runtime, old, folder)
    admin.require_transition(old, folder, rotate_models=rotation)
    before_apps, after_apps = applications(old), applications(folder)
    retained = set(before_apps) & {'health', 'journal'}
    if not retained <= set(after_apps):
        raise OperationError('platform test update cannot silently disable an existing application')
    permitted = {'HEALTH_ALLOWED_APP_BUILDS', 'PLATFORM_APPS'}
    if 'journal' not in before_apps and 'journal' in after_apps:
        permitted |= journal.SETTINGS
    if 'journal' in after_apps:
        permitted |= {'JOURNAL_ALLOWED_APP_BUILDS', 'JOURNAL_RECORDING_ENABLED'} | journal.READ_ALOUD_SETTINGS
    permitted |= STOREKIT_SETTINGS
    compose_changes = {'PLATFORM_TEST_ENV_FILE', 'PLATFORM_TEST_IMAGE_TAG'}
    if rotation:
        permitted |= volcengine.fields()
        compose_changes |= {journal.AUDIO_PREFIX + volcengine.AUDIO, volcengine.KEY_SETTING}
    if 'journal' in after_apps and not journal.audio_settings(read_environment(old / 'compose.env')):
        compose_changes.update(journal.AUDIO_PREFIX + k for k in journal.AUDIO_STORY_SETTINGS)
    if admin.selected(folder):
        compose_changes.add('PLATFORM_TEST_ADMIN_ENV_FILE')
    for filename, allowed in [('compose.env', compose_changes),
                              ('runtime.env', permitted)]:
        before, after = read_environment(old / filename), read_environment(folder / filename)
        if filename == 'runtime.env' and admin.previous(old):
            prefix = before_apps[-1].upper() + '_'
            before = {k: v for k, v in before.items() if not k.startswith(prefix)}
        if {k: v for k, v in before.items() if k not in allowed} != {k: v for k, v in after.items() if k not in allowed}:
            raise OperationError('enrollment update cannot replace unrelated configuration or credentials')
    from platform_test_schema import plan, applied, with_retained_receipts
    old_names, new_names = plan(old, folder)
    verify_running(runtime, old, previous_source, 'platform-test-update-running')
    rows = runtime.execute('platform-test-update-schema', ['docker', 'exec', PROJECT + '-mysql-1', 'sh', '-c',
        'MYSQL_PWD="$MYSQL_PASSWORD" exec mysql --user="$MYSQL_USER" --database=platform_test --batch --skip-column-names '
        '-e "SELECT COUNT(*),MAX(name) FROM schema_migrations;"']).decode().strip()
    actual = applied(runtime, PROJECT)
    old_names, new_names = with_retained_receipts(actual, old_names, new_names)
    recorded = (previous['migrations'], previous['latest_migration'])
    if (actual not in (old_names, new_names) or rows != str(len(actual)) + '\t' + actual[-1]
            or recorded not in ((len(old_names), old_names[-1]), (len(new_names), new_names[-1]))):
        raise OperationError('platform test schema does not match either reviewed release')
    pending_migration = actual != new_names
    recording.prepare(runtime, folder)
    journal.prepare_read_aloud(runtime, folder)
    runtime.execute('platform-test-compose', compose(folder, 'config', '--quiet'))
    require_images(runtime, folder, record, source)
    activation_started = False
    try:
        if pending_migration:
            runtime.execute('platform-test-update-migrate', compose(folder, 'run', '--rm', '--no-deps', 'migrate'), timeout=180)
            if applied(runtime, PROJECT) != new_names:
                raise OperationError('platform test migration result differs from its reviewed source')
        if pending_migration or recorded != (len(new_names), new_names[-1]):
            previous = {**previous, 'migrations': len(new_names), 'latest_migration': new_names[-1], 'schema_source': source}
            atomic_json(state_path, previous)
        activation_started = True
        runtime.execute('platform-test-update-start', compose(folder, 'up', '-d', '--no-build', '--no-deps', *running_services(folder)), timeout=120)
        ready(folder)
        verify_running(runtime, folder, source, 'platform-test-update-check')
        if Path(__file__).resolve().parents[2] == runtime.root / ('.incoming-' + source):
            from smoke import verify
            verify('test', (18790, None, 18792))
        result = {**previous, 'source': source, 'release': str(folder), 'files': record['files'],
                  'apps': after_apps, 'api_host': HEALTH_HOST,
                  'previous': {k: v for k, v in previous.items() if k != 'previous'},
                  'real_app_attest_verified': False}
        result.pop('pre_update_backup', None)
        atomic_json(state_path, result)
        return result
    except Exception:
        if not activation_started:
            raise
        rollback_update(runtime, old, folder, previous_source)
        atomic_json(state_path, previous)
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
    if update_from:
        recover_build_admission(runtime, update_from)
    return activate_selected(runtime, source, update_from)


def activate_selected(runtime, source, update_from):
    folder, record, migrations = selection(runtime, source)
    if applications(folder) not in (['health'], ['health', 'journal']) or (admin.selected(folder) and admin.settings(folder) != admin.FIXED):
        raise OperationError('new selections must use the current platform applications and admin overlay')
    # CI candidates use their own complete archive. Standalone admissions
    # continue to require the same validators as the installed operations.
    bundle = Path(__file__).resolve().parents[2]
    if bundle == runtime.root / ('.incoming-' + source):
        from operations_guard import verify_bundle
        verify_bundle(runtime, bundle, folder)
    else:
        require_installed_operations(runtime, folder)
    require_separate_health_resources(runtime, folder)
    stable = json.loads((runtime.state / 'blue-green.json').read_text())
    if stable.get('phase') != 'STABLE':
        raise OperationError('wait for a stable production release')
    assert_route(stable['current'])
    if 'journal' in applications(folder):
        app = read_environment(folder / 'runtime.env')
        journal.require_resources(runtime, app)
        if journal.audio_settings(read_environment(folder / 'compose.env')) != journal.approved_audio(runtime, app):
            raise OperationError('Journal audio selection differs from approved development resources')
    if update_from:
        return update_configuration(runtime, source, update_from, folder, record)
    if ((runtime.state / 'platform-test.json').exists() or runtime.execute('platform-test-existing', [
            'docker', 'ps', '-aq', '--filter', 'label=com.docker.compose.project=' + PROJECT]).strip()
            or runtime.execute('platform-test-volumes', ['docker', 'volume', 'ls', '-q', '--filter', 'name=^' + PROJECT + '_']).strip()):
        raise OperationError('platform test data already exists; do not repeat bootstrap')
    recording.prepare(runtime, folder)
    journal.prepare_read_aloud(runtime, folder)
    runtime.execute('platform-test-compose', compose(folder, 'config', '--quiet'))
    require_images(runtime, folder, record, source)
    try:
        runtime.execute('platform-test-databases', compose(folder, 'up', '-d', '--wait', '--wait-timeout', '120', 'mysql', 'redis'), timeout=180)
        runtime.execute('platform-test-migrate', compose(folder, 'run', '--rm', '--no-deps', 'migrate'), timeout=180)
        runtime.execute('platform-test-start', compose(folder, 'up', '-d', '--no-build', '--no-deps', *running_services(folder)), timeout=120)
        ready(folder)
        verify_running(runtime, folder, source, 'platform-test-running')
        rows = runtime.execute('platform-test-schema', ['docker', 'exec', PROJECT + '-mysql-1', 'sh', '-c',
            'MYSQL_PWD="$MYSQL_PASSWORD" exec mysql --user="$MYSQL_USER" --database=platform_test --batch --skip-column-names '
            '-e "SELECT COUNT(*),MAX(name) FROM schema_migrations; SELECT COUNT(*) FROM apps WHERE app_id IN (\'health\',\'journal\'); SELECT COUNT(*) FROM app_attest_keys;"']).decode().splitlines()
        if rows != [str(len(migrations)) + '\t' + migrations[-1], '2', '0']:
            raise OperationError('fresh platform test schema or identity rows are unexpected')
        assert_route(stable['current'])
        result = {'source': source, 'release': str(folder), 'project': PROJECT, 'apps': applications(folder), 'api_host': HEALTH_HOST,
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
    parser.add_argument('--update-from', help='exact current source; only reviewed schema transitions')
    builds = parser.add_mutually_exclusive_group()
    builds.add_argument('--check-build', nargs=2, metavar=('APP', 'BUILD'),
                        help='verify the current test gateway and an existing build without changing either')
    builds.add_argument('--admit-build', nargs=2, metavar=('APP', 'BUILD'),
                        help='allow a signed health or journal development build on the active test gateway')
    parser.add_argument('--activate', action='store_true', help=argparse.SUPPRESS)
    args = parser.parse_args()
    os.umask(0o077)
    runtime = Runtime(args.backend_dir)
    if args.admit_build or args.check_build:
        if args.update_from or args.activate:
            parser.error('build operations require the already active --source')
        requested = args.check_build or args.admit_build
        result = admit_test_build(runtime, args.source, *requested, check_only=bool(args.check_build))
        print(json.dumps(result, sort_keys=True))
        return
    folder, _, _ = selection(runtime, args.source)
    if args.activate:
        activate(runtime, args.source, args.update_from)
        return
    command = [sys.executable, '-B', str(Path(__file__).resolve()), '--backend-dir', str(runtime.root), '--source', args.source, '--activate']
    if args.update_from:
        command += ['--update-from', args.update_from]
    result = development_deploy(runtime, 'platform-test', [str(folder)], [PROJECT + '-' + s + ':' + args.source for s in image_services(folder)],
                               args.source, args.source_run, command, 'http://127.0.0.1:18790/readyz', verify_host=HEALTH_HOST)
    print(json.dumps(result, sort_keys=True))


if __name__ == '__main__':
    try:
        main()
    except (OperationError, OSError, ValueError, tarfile.TarError):
        print(json.dumps({'passed': False, 'error': 'platform test bootstrap failed; inspect private operations diagnostics'}))
        sys.exit(1)
