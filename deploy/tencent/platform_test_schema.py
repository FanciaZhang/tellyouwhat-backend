"""Reviewed forward-only test migrations whose old APIs can still run safely."""

import hashlib
import json
from pathlib import Path
import re
import tarfile

from ops_common import OperationError

# Exact reviewed changes preserve existing data and the previous API. Do not infer safety from SQL keywords.
ADDITIONS = {'migrations/0088_journal_audio_stories.sql': '230592ecc0a5d8f6ae36962bb973f5142e257e5cdc2d2b8202f4e2882f3f4da0',
             'migrations/0087_journal_metadata_jobs.sql': 'bc7fe4f612a555ecafd54e2e4f5aa6337e8591e4d38ca1bfb7760726c87f8495',
             'migrations/0085_prompt_voice_debug_samples.sql': '5792d54a5ce8ef99890028cbfea44a8077dc5201957b66989972b766404d88c2',
             'migrations/0086_prompt_recording_inputs.sql': 'bcc6040a222f62c25cc5b25910d13ebc419ae78704390f79c359d54243694f30',
             'migrations/0084_journal_voice_organization_jobs.sql': '26fed8215a2ed95c813ed6f5f7a48641d8ca245ec836be13949ea7faa33a4e25',
             'migrations/0066_privacy_consent_scopes.sql': 'd9c4daee552a498e258166107dbce5a79b4da91e3aa84abe7ffd204dd0b05068',
             'migrations/0065_journal_illustration_jobs.sql':
             '7788905018d96b960c109bad7a810fdfa503486c47975dbc59287811437c5ca6',
             'migrations/0066_verified_entitlement_environments.sql': '04b74a306bb945b495a7b842207a95234ea84d9d2f0df3f9d6090653ebeb00e9',
             'migrations/0067_journal_illustration_consent_scope.sql': '8e1ba4642191b15c8a5efe7891e6c445679ff38d9b49799bfce613baafff22cf',
             'migrations/0068_journal_read_aloud_quota.sql': '0133b95c95ae8d7297e8bc507d4f8aad9eff31089e4c1a2529ce55379533f7e0',
             'migrations/0069_journal_voice_catalog.sql': '3cc56f88627e5f31f952891e9ecc4bc829fb208d57d8f2d031a406cd60459c60',
             'migrations/0070_journal_read_aloud_consent.sql': '4b26bac5e6ef50e28c2284c888e077fb2fe7bff3ccef358daef4fd3a4e2e0a95',
             'migrations/0071_journal_simulator_read_aloud_consents.sql': '968c1b49952a41965312e9c47c88c08dc9c95affe5ea5d9a90dafb7b6f2b4631',
             'migrations/0072_health_guardian_consent_scope.sql': '987e13cd0bb2c6e06f3c9ef34349ff277dd58738d14cbe61724cc38982943574',
}

# Exact manifest of retired, already-applied DDL. A release can omit this entire
# group from fresh installs; existing tables, rows and receipts stay untouched.
RETIRED_MANIFEST = '7178a3593c62ff0a8d451b382ebff550331b001fe9a2da2badc3cc5ffeee1492'
RETIRED_RECEIPTS = 'c361c2a1d18d3579b25c7b29560c629fd6fabcf743052da4c9b36854335d99ff'


def with_retained_receipts(actual, before, after):
    # During a retry, the new DDL may have finished before the receipt count was
    # recorded. Compare both source trees against the same database history.
    extra = set(actual) - set(after)
    if not extra:
        if set(before) - set(after):
            raise OperationError('missing retained migration receipts')
        return before, after
    if hashlib.sha256('\n'.join(sorted(extra)).encode()).hexdigest() != RETIRED_RECEIPTS:
        raise OperationError('database schemas contain migration receipts outside either reviewed release')
    return sorted(set(before) | extra), sorted(set(after) | extra)


# These revisions preserve the later, already-applied guardian and Journal scopes on replay.
CONSENT_REVISIONS = {
    'migrations/0067_journal_illustration_consent_scope.sql': (
        '8e1ba4642191b15c8a5efe7891e6c445679ff38d9b49799bfce613baafff22cf',
        '8e3c69abe8d8d93be346f10fb4b1baeec2c532a20f7e2aef467631553e4db7c1'),
    'migrations/0070_journal_read_aloud_consent.sql': (
        '4b26bac5e6ef50e28c2284c888e077fb2fe7bff3ccef358daef4fd3a4e2e0a95',
        '6b99f5815d58d2817d663789f7157e2a52a86004c81141d7ccd34e2c0c19ab53'),
}


def hashes(folder):
    with tarfile.open(folder / 'source.tar') as archive:
        members = [m for m in archive.getmembers() if m.isfile() and re.fullmatch(r'migrations/\d{4}_[^/]+\.sql', m.name)]
        if len({m.name for m in members}) != len(members):
            raise OperationError('duplicate database schemas in selected source')
        return {m.name: hashlib.sha256(archive.extractfile(m).read()).hexdigest() for m in members}


def plan(before, after):
    old, new = hashes(before), hashes(after)
    removed = {k: v for k, v in old.items() if k not in new}
    if removed and hashlib.sha256(json.dumps(removed, sort_keys=True).encode()).hexdigest() != RETIRED_MANIFEST:
        raise OperationError('unreviewed database schemas cannot be removed')
    additions = {k: v for k, v in new.items() if k not in old}
    revisions = {k: (v, new.get(k)) for k, v in old.items() if k in new and new[k] != v}
    guardian = 'migrations/0072_health_guardian_consent_scope.sql'
    if (not old or any(CONSENT_REVISIONS.get(k) != v for k, v in revisions.items())
            or (revisions and old.get(guardian) != ADDITIONS[guardian])
            or any(v not in (ADDITIONS.get(k), CONSENT_REVISIONS.get(k, (None, None))[1])
                   or (k <= max(old) and k != 'migrations/0066_privacy_consent_scopes.sql')
                   for k, v in additions.items())):
        raise OperationError('unreviewed database schemas cannot be migrated or rolled back')
    return sorted(Path(k).name for k in old), sorted(Path(k).name for k in new)


def applied(runtime, project):
    return runtime.execute('platform-test-migration-names', [
        'docker', 'exec', project + '-mysql-1', 'sh', '-c',
        'MYSQL_PWD="$MYSQL_PASSWORD" exec mysql --user="$MYSQL_USER" --database=platform_test '
        '--batch --skip-column-names -e "SELECT name FROM schema_migrations ORDER BY name;"']).decode().splitlines()
