"""Rotate the registered test selection without rewriting rollback inputs."""
import re

from ops_common import OperationError, read_environment

LEGACY_BUCKET = 'health-ai-test'
APPROVAL = '.platform-test/volcengine.env'
KEY_NAME = 'api-key-v2.txt'
KEY_SETTING = 'PLATFORM_TEST_TTS_KEY_NAME'
AUDIO = 'JOURNAL_AUDIO_STORY_API_KEY'
RATE = 'JOURNAL_AUDIO_STORY_NANOS_PER_SECOND'
SECRETS = {'TOS_ACCESS_KEY', 'TOS_SECRET_KEY', 'HEALTH_ARK_API_KEY', 'JOURNAL_ARK_API_KEY',
           'JOURNAL_IMAGE_API_KEY', 'JOURNAL_SPEECH_API_KEY', AUDIO}
JOURNAL_ENDPOINTS = {'JOURNAL_ARK_LITE_MODEL_ID', 'JOURNAL_ARK_PRO_MODEL_ID',
                     'JOURNAL_VOICE_MODEL_ID', 'JOURNAL_IMAGE_MODEL_ID'}


def migrated(app):
    return app.get('TOS_BUCKET', LEGACY_BUCKET) != LEGACY_BUCKET


def fields():
    from platform_test_deploy import HEALTH_ENDPOINTS
    return HEALTH_ENDPOINTS | JOURNAL_ENDPOINTS | (SECRETS - {AUDIO}) | {'TOS_BUCKET'}


def approved(runtime):
    from platform_test_deploy import HEALTH_ENDPOINTS, private_file
    path = runtime.root / APPROVAL
    private_file(runtime, path, 16384)
    config = read_environment(path)
    pins = {'PREVIOUS_SOURCE', 'TARGET_SOURCE'}
    if (set(config) != fields() | pins | {AUDIO, RATE, 'JOURNAL_IMAGE_MAX_COST_NANOS'}
            or any(not re.fullmatch('[a-f0-9]{40}', config[k]) for k in pins)
            or config['PREVIOUS_SOURCE'] == config['TARGET_SOURCE']
            or not migrated(config) or not re.fullmatch('[a-z0-9][a-z0-9-]{1,56}[a-z0-9]-test', config['TOS_BUCKET'])
            or any(not re.fullmatch('[A-Za-z0-9._+/=-]{16,256}', config[k]) for k in SECRETS)
            or any(not re.fullmatch('ep-[a-z0-9-]{1,125}', config[k]) for k in HEALTH_ENDPOINTS | JOURNAL_ENDPOINTS)):
        raise OperationError('invalid test Volcengine rotation approval')
    # Only image and text may share an inference credential. Keep speech, audio and storage separate.
    other = SECRETS - {'JOURNAL_IMAGE_API_KEY'}
    if (len({config[k] for k in other}) != len(other)
            or config['JOURNAL_IMAGE_API_KEY'] in {config[k] for k in other - {'JOURNAL_ARK_API_KEY'}}
            or {config[k] for k in HEALTH_ENDPOINTS} & {config[k] for k in JOURNAL_ENDPOINTS}
            or {config[k] for k in fields() | {AUDIO}} & set(runtime.config.values())):
        raise OperationError('test Volcengine rotation crosses a credential boundary')
    return config


def replace(path, updates):
    current = read_environment(path)
    if not updates.keys() <= current.keys() | {KEY_SETTING}:
        raise OperationError('test Volcengine rotation requires an existing service selection')
    lines = [line for line in path.read_text().splitlines() if line.strip().partition('=')[0] not in updates]
    path.write_text('\n'.join([*lines, *(k + '=' + updates[k] for k in sorted(updates))]) + '\n')


def require_pins(config, previous, target):
    if config['PREVIOUS_SOURCE'] != previous or config['TARGET_SOURCE'] != target:
        raise OperationError('test Volcengine rotation must match the approved source pair')


def stage(runtime, folder, previous, target):
    from platform_test_admin import MODELS
    from platform_test_journal import AUDIO_PREFIX
    path = runtime.root / APPROVAL
    app = read_environment(folder / 'runtime.env')
    if migrated(app) or not (path.exists() or path.is_symlink()):
        return
    config = approved(runtime)
    require_pins(config, previous, target)
    replace(folder / 'runtime.env', {**{k: config[k] for k in fields()},
                                    'JOURNAL_TTS_API_KEY_FILE': '/journal-read-aloud/' + KEY_NAME})
    replace(folder / 'admin.env', {k: config[k] for k in MODELS})
    replace(folder / 'compose.env', {AUDIO_PREFIX + AUDIO: config[AUDIO], KEY_SETTING: KEY_NAME})


def validate(runtime, app, compose):
    from platform_test_journal import AUDIO_PREFIX
    if not migrated(app):
        if KEY_SETTING in compose:
            raise OperationError('unexpected test speech key selection')
        return
    config = approved(runtime)
    if (any(app.get(k) != config[k] for k in fields() | {'JOURNAL_IMAGE_MAX_COST_NANOS'})
            or any(compose.get(AUDIO_PREFIX + k) != config[k] for k in (AUDIO, RATE))
            or compose.get(KEY_SETTING) != KEY_NAME or app.get('PLATFORM_APPS') != 'health,journal'
            or app.get('JOURNAL_TTS_API_KEY_FILE') != '/journal-read-aloud/' + KEY_NAME):
        raise OperationError('test Volcengine selection differs from the private approval')


def rotating(runtime, old, folder):
    before, after = (read_environment(f / 'runtime.env') for f in (old, folder))
    if before['TOS_BUCKET'] == after['TOS_BUCKET']:
        return False
    if migrated(before) or not migrated(after):
        raise OperationError('unsupported test Volcengine account transition')
    config = approved(runtime)
    require_pins(config, old.name, folder.name)
    prior = set(before.values()) | set(read_environment(old / 'compose.env').values())
    if prior & {config[k] for k in fields() | {AUDIO}}:
        raise OperationError('test Volcengine rotation must replace all account resources')
    validate(runtime, after, read_environment(folder / 'compose.env'))
    return True


def check_production(runtime, tag, production):
    from platform_test_deploy import HEALTH_ENDPOINTS
    folder = runtime.root / '.platform-test/releases' / tag
    test = read_environment(folder / 'runtime.env')
    if not migrated(test):
        return
    config = approved(runtime)
    if ({config[k] for k in fields() | {AUDIO}} & set(production.values())
            or production.get('TOS_BUCKET') != test['TOS_BUCKET'].removesuffix('-test')):
        raise OperationError('production Volcengine resources must match the isolated test account migration')
    if runtime.config.get('TOS_BUCKET') == production['TOS_BUCKET']:
        retained = {k: v for k, v in runtime.config.items() if k.startswith('HEALTH_PREVIOUS_ARK_ENDPOINT_')}
        if any(production.get(k) != v for k, v in retained.items()):
            raise OperationError('production must retain historical Health endpoint bindings')
        return
    require_pins(config, runtime.config.get('IMAGE_TAG'), tag)
    # Direct image model names are account independent. Historical Health policies retain endpoint IDs.
    required = (fields() | {AUDIO}) - {'JOURNAL_IMAGE_MODEL_ID', 'JOURNAL_VOICE_MODEL_ID'}
    if runtime.config.get('JOURNAL_VOICE_MODEL_ID') or production.get('JOURNAL_VOICE_MODEL_ID'):
        required.add('JOURNAL_VOICE_MODEL_ID')
    if (any(not production.get(k) or production[k] in runtime.config.values() for k in required)
            or len({production[k] for k in HEALTH_ENDPOINTS}) != len(HEALTH_ENDPOINTS)
            or any(production.get(k.replace('HEALTH_', 'HEALTH_PREVIOUS_', 1)) != runtime.config.get(k)
                   for k in HEALTH_ENDPOINTS)):
        raise OperationError('incomplete production Volcengine rotation or missing historical Health bindings')
