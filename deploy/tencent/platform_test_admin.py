"""Unified administration uses only the existing isolated test resources."""

import base64
import hashlib
import json
import re
import urllib.request

from ops_common import OperationError, read_environment
import platform_test_journal as journal
import platform_test_volcengine as volcengine

OVERLAY = 'compose.platform-admin-test.yaml'
OVERLAY_SHA256 = '9a5af1c6353f7bb1e51c2796a63016c45a911e66db708d1a7f6809421a49ad00'
ORIGINAL_KEY_SHA256 = 'eecacf9a3267dea2f9852abfca7096bd8e307ef1b7239e681debabbde3d9d9a2'
LEGACY_UNIFIED_SHA256 = '51bd6a314d43ee078e9c166fa11d31aa330d3d808cbfb9c5e896bd131e5e45fe'
PREVIOUS_OVERLAY_SHA256 = 'b56b568f325e3cb31d4b3a35da74e88d2715f9d7290ecfc3ada0575b1985b887'
ROLLBACK_OVERLAY_SHA256 = 'd8b51b450846c7b28553ee05d98b0afcc8c607627e7b50b7d4dfab706683d51e'
HOST = 'admin-test.tellyouwhat.cn'
FILES = {OVERLAY: 32768, 'admin.env': 8192}
MODELS = {'JOURNAL_ARK_LITE_MODEL_ID', 'JOURNAL_ARK_PRO_MODEL_ID', 'JOURNAL_VOICE_MODEL_ID'}
KEY_FILE = '/journal-api-key.txt'
FIXED = {'APP_ENV': 'development', 'ADMIN_PORT': '8082', 'ADMIN_APPS': 'health,journal',
         'ADMIN_RP_ID': HOST, 'ADMIN_ORIGIN': 'https://' + HOST,
         'ADMIN_WRITES_ENABLED': 'true', 'PLATFORM_OPERATIONS_WRITES_ENABLED': 'true',
         'HEALTH_APP_STORE_CONNECT_ENABLED': 'false',
         'JOURNAL_APP_STORE_CONNECT_ENABLED': 'false',
         'JOURNAL_TTS_WRITES_ENABLED': 'true', 'JOURNAL_TTS_API_KEY_FILE': KEY_FILE,
         'JOURNAL_TTS_PROBE_DAILY_CHARACTERS': '10000'}


# Historical overlays can only be verified, backed up or rolled back with their own binary.
LEGACY_UNIFIED = {**FIXED, 'AI_PROJECT_MONTHLY_BUDGET_CNY': '10'}
ROLLBACK_FIXED = {k: v for k, v in {**LEGACY_UNIFIED, 'ADMIN_APPS': 'journal',
    'ADMIN_RP_ID': journal.HOST, 'ADMIN_ORIGIN': 'https://' + journal.HOST,
    'ADMIN_WRITES_ENABLED': 'false'}.items() if k not in {
        'PLATFORM_OPERATIONS_WRITES_ENABLED', 'HEALTH_APP_STORE_CONNECT_ENABLED'}}
OVERLAY_SETTINGS = {OVERLAY_SHA256: FIXED, ORIGINAL_KEY_SHA256: FIXED,
                    LEGACY_UNIFIED_SHA256: LEGACY_UNIFIED, ROLLBACK_OVERLAY_SHA256: ROLLBACK_FIXED}


def previous(folder):
    return selected(folder) and hashlib.sha256((folder / OVERLAY).read_bytes()).hexdigest() == PREVIOUS_OVERLAY_SHA256


def settings(folder):
    if previous(folder):
        # Read the pinned previous recipe only for verification, backup and rollback.
        apps = read_environment(folder / 'runtime.env')['PLATFORM_APPS']
        if not re.fullmatch(r'health,journal,[a-z]+', apps) or ('ADMIN_APPS: ' + apps) not in [line.strip() for line in (folder / OVERLAY).read_text().splitlines()]:
            raise OperationError('previous admin selection does not match its reviewed application list')
        return {**LEGACY_UNIFIED, 'ADMIN_APPS': apps, apps.split(',')[-1].upper() + '_APP_STORE_CONNECT_ENABLED': 'false'}
    result = OVERLAY_SETTINGS.get(hashlib.sha256((folder / OVERLAY).read_bytes()).hexdigest())
    if result is None:
        raise OperationError('test admin overlay differs from its reviewed source')
    return result


def selected(folder):
    return (folder / 'admin.env').exists()


def validate_config(values, app):
    if set(values) != {'PAYLOAD_ENCRYPTION_KEY', 'ADMIN_PREVIEW_SIGNING_KEY'} | MODELS:
        raise OperationError('test admin cannot receive unrelated service credentials')
    if any(not re.fullmatch('ep-[a-z0-9-]+', values[k]) or values[k] != app.get(k) for k in MODELS):
        raise OperationError('test admin model identifiers must match the selected Journal configuration')
    try:
        payload = base64.b64decode(values['PAYLOAD_ENCRYPTION_KEY'], validate=True)
        preview = base64.b64decode(values['ADMIN_PREVIEW_SIGNING_KEY'] + '=', validate=True)
        if (len(payload) != 32 or len(preview) != 32 or payload == preview
                or values['PAYLOAD_ENCRYPTION_KEY'] != app.get('PAYLOAD_ENCRYPTION_KEY')):
            raise ValueError()
    except ValueError as error:
        raise OperationError('test admin requires distinct private preview and test payload keys') from error


def validate(folder, compose, archive):
    if not selected(folder):
        if 'PLATFORM_TEST_ADMIN_ENV_FILE' in compose:
            raise OperationError('test admin configuration was not selected')
        return
    app = read_environment(folder / 'runtime.env')
    if ('journal' not in app.get('PLATFORM_APPS', '').split(',') or not journal.read_aloud_selected(folder)
            or compose.get('PLATFORM_TEST_ADMIN_ENV_FILE') != str(folder / 'admin.env')):
        raise OperationError('test admin requires the selected Journal read-aloud test service')
    validate_config(read_environment(folder / 'admin.env'), app)
    body = (folder / OVERLAY).read_bytes()
    try:
        original = archive.extractfile(OVERLAY)
    except KeyError as error:
        raise OperationError('test admin overlay is absent from its source') from error
    if original is None or original.read() != body:
        raise OperationError('test admin overlay differs from its reviewed source')
    settings(folder)
    if volcengine.migrated(app) and hashlib.sha256(body).hexdigest() != OVERLAY_SHA256:
        raise OperationError('test admin must select the reviewed speech credential mount')


def require_transition(before, after, *, rotate_models=False):
    if selected(before) and selected(after) and rotate_models:
        original = read_environment(before / 'admin.env')
        candidate = read_environment(after / 'admin.env')
        if any(original[k] != candidate[k] for k in original.keys() - MODELS):
            raise OperationError('test admin rotation cannot replace private configuration')
    elif selected(before) and (not selected(after) or (before / 'admin.env').read_bytes() != (after / 'admin.env').read_bytes()):
        raise OperationError('test admin update must preserve its active private configuration')
    if selected(before):
        removed = set(settings(before)['ADMIN_APPS'].split(',')) - set(settings(after)['ADMIN_APPS'].split(','))
        if removed and not (previous(before) and settings(after) == FIXED):
            raise OperationError('test admin update cannot narrow its active application scope')


def verify(container, folder):
    config = container.get('Config', {})
    env = dict(item.split('=', 1) for item in config.get('Env', []) if '=' in item)
    compose = read_environment(folder / 'compose.env')
    fixed = settings(folder)
    expected = {**fixed, **read_environment(folder / 'admin.env'),
                'DATABASE_DSN': 'platform_test:' + compose['PLATFORM_TEST_MYSQL_PASSWORD'] + '@tcp(mysql:3306)/platform_test?charset=utf8mb4&collation=utf8mb4_0900_ai_ci&parseTime=true',
                'REDIS_URL': 'redis://:' + compose['PLATFORM_TEST_REDIS_PASSWORD'] + '@redis:6379/1'}
    mounts = container.get('Mounts', [])
    key = compose.get(volcengine.KEY_SETTING, 'api-key.txt')
    host = container.get('HostConfig', {})
    if (not selected(folder) or config.get('User') != '65532:65532'
            or any(env.get(k) != v for k, v in expected.items())
            or any(k.startswith(('HEALTH_', 'ARK_', 'JOURNAL_')) and k not in fixed and k not in MODELS and k != 'HEALTH_SCHEMA_MANIFEST_PATH' for k in env)
            or len(mounts) != 1 or mounts[0].get('Source') != str(journal.PRIVATE_BASE / 'development' / key)
            or mounts[0].get('Destination') != KEY_FILE or mounts[0].get('Type') != 'bind' or mounts[0].get('RW') is not False
            or host.get('PortBindings') != {'8082/tcp': [{'HostIp': '127.0.0.1', 'HostPort': '18792'}]}
            or host.get('ReadonlyRootfs') is not True
            or set(container.get('NetworkSettings', {}).get('Networks', {})) != {'tellyouwhat-platform-test_platform-test'}):
        raise OperationError('test admin process escaped its reviewed credential, network or mount boundary')


def ready():
    from test_routes import RejectRedirects
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), RejectRedirects)
    with opener.open('http://127.0.0.1:18792/readyz', timeout=2) as response:
        if response.status != 200 or json.load(response).get('status') != 'ready':
            raise OperationError('test admin dependencies are not ready')
