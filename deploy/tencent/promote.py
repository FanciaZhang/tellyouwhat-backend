"""Stage one CI image set for the registered test producer, then verify it before production."""
import argparse
import concurrent.futures
import hashlib
import json
import os
from pathlib import Path
import re
import sys
import tarfile
import tempfile

import blue_green
import platform_test_deploy as test
from operations_guard import verify_bundle
from ops_artifacts import require_operator
from ops_common import OperationError, Runtime, atomic_json
from release import require_disk_space

REGISTRY = 'ghcr.io/fanciazhang/tellyouwhat-ai'
ROLES = (*blue_green.SERVICES, 'migrate', 'maintenance', 'adminctl')
VERIFIED = 'verified-test.json'


def stage_selection(runtime, bundle, tag, previous):
    """Clone only the active test environment. No input from production is copied."""
    old, original, _ = test.selection(runtime, previous['source'])
    if previous['release'] != str(old) or previous['files'] != original['files']:
        raise OperationError('active test selection changed')
    folder = old.parent / tag
    source = test.private_file(runtime, bundle / 'source.tar', test.FILES['source.tar'])
    archive_hash = hashlib.sha256(source).hexdigest()
    if not folder.exists():
        with tempfile.TemporaryDirectory(dir=old.parent) as tmp:
            temp = Path(tmp)
            (temp / 'source.tar').write_bytes(source)
            with tarfile.open(temp / 'source.tar') as archive:
                for name in original['files']:
                    if name == 'source.tar':
                        continue
                    if name.endswith('.env'):
                        data = (old / name).read_bytes()
                        if name == 'compose.env':
                            data = data.replace(str(old).encode(), str(folder).encode())
                            data = data.replace(('PLATFORM_TEST_IMAGE_TAG=' + previous['source']).encode(),
                                                ('PLATFORM_TEST_IMAGE_TAG=' + tag).encode())
                    else:
                        member = archive.getmember(name)
                        if not member.isfile() or member.size > 32768:
                            raise OperationError('invalid test overlay')
                        data = archive.extractfile(member).read()
                    (temp / name).write_bytes(data)
            test.volcengine.stage(runtime, temp, previous['source'], tag)
            test.journal.stage_audio(runtime, temp)
            for path in temp.iterdir():
                path.chmod(0o600)
            files = {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in temp.iterdir()}
            atomic_json(temp / 'selection.json', {'source': tag, 'files': files})
            temp.rename(folder)
    folder, record, _ = test.selection(runtime, tag)
    if record['files']['source.tar'] != archive_hash:
        raise OperationError('test archive differs from the CI candidate')
    verify_bundle(runtime, bundle, folder)
    return folder, archive_hash


def image(runtime, role, tag, archive_hash, run, *, pull):
    name = REGISTRY + '-' + role
    ref = name + ':' + tag
    if pull:
        runtime.execute('promote-pull-' + role, ['docker', 'pull', '--quiet', ref], timeout=600)
    item = json.loads(runtime.execute('promote-inspect-' + role, ['docker', 'image', 'inspect', ref]))[0]
    labels = item['Config']['Labels']
    digests = [v for v in item['RepoDigests'] if v.startswith(name + '@sha256:')]
    if (labels.get('org.opencontainers.image.revision') != tag
            or labels.get('cn.tellyouwhat.source-tar-sha256') != archive_hash
            or labels.get('cn.tellyouwhat.source-run') != run or len(digests) != 1
            or not re.fullmatch('[a-f0-9]{64}', digests[0].split(':')[-1])):
        raise OperationError('image provenance mismatch for ' + role)
    return digests[0], item['Id']


def bind_test_images(runtime, folder, tag, images):
    for role in test.image_services(folder):
        alias = test.PROJECT + '-' + role + ':' + tag
        digest, expected = images[role]
        found = runtime.execute('promote-existing', ['docker', 'image', 'ls', '-q', '--no-trunc', alias]).decode().strip()
        if found and found != expected:
            raise OperationError('registered test tag already identifies different bytes')
        if not found:
            runtime.execute('promote-tag', ['docker', 'tag', digest, alias])


def read_selection(runtime):
    return json.loads(test.private_file(runtime, runtime.state / 'platform-test.json', 65536))


def check_test(runtime, tag, images):
    state = read_selection(runtime)
    folder, record, _ = test.selection(runtime, tag)
    owner = json.loads(test.private_file(runtime, runtime.state / 'artifact-owners/platform-test.json', 16384))
    current = owner['current']
    if (state['source'] != tag or state['release'] != str(folder) or state['files'] != record['files']
            or current['source'] != tag or str(folder) not in current['paths']
            or set(state['apps']) != {'health','journal'} or not test.admin.selected(folder)):
        raise OperationError('registered test environment does not match this promotion')
    test.ready(folder)
    test.verify_running(runtime, folder, tag, 'promotion-check')
    for role in test.running_services(folder):
        name = test.PROJECT + '-' + role + '-1'
        actual = runtime.execute('promotion-image', ['docker', 'inspect', '--format', '{{.Image}}', name])
        if actual.decode().strip() != images[role][1]:
            raise OperationError('test container image mismatch: ' + role)


def verify_selection(runtime, receipt, tag, run):
    if receipt['source'] != tag or receipt['run'] != run:
        raise OperationError('promotion source changed')
    selected = read_selection(runtime)
    if selected['source'] != tag or selected['files'] != receipt['files']:
        raise OperationError('the tested version or configuration has changed')
    archive_hash = selected['files']['source.tar']
    images = {k: image(runtime, k, tag, archive_hash, run, pull=False) for k in ROLES}
    if {k: v[0] for k,v in images.items()} != receipt['images']:
        raise OperationError('image selection changed after test')
    check_test(runtime, tag, images)
    return receipt['images']


def read_receipt(runtime, path):
    return json.loads(test.private_file(runtime, path, 8192))


def verify_promotion(runtime, bundle, tag, registry, run):
    receipt = read_receipt(runtime, bundle / 'promotion.json')
    if registry != REGISTRY or receipt != read_receipt(runtime, runtime.state / VERIFIED):
        raise OperationError('production requires the current HTTPS-verified test release')
    return verify_selection(runtime, receipt, tag, run)


def transfer_receipt(runtime, bundle, tag, run, *, confirm):
    # Only the workflow step following successful external probes confirms a release.
    # Reuse never pulls, re-tags or changes the running test selection.
    pending, verified = bundle / 'promotion.json', runtime.state / VERIFIED
    source, destination = (pending, verified) if confirm else (verified, pending)
    receipt = read_receipt(runtime, source)
    verify_selection(runtime, receipt, tag, run)
    atomic_json(destination, receipt)


def promote(runtime, tag, run, action='test'):
    require_operator(runtime.root)
    if not re.fullmatch('[0-9a-f]{40}', tag) or not re.fullmatch('[0-9]+', run):
        raise OperationError('invalid promotion source')
    bundle = runtime.root / ('.incoming-' + tag)
    if bundle.is_symlink() or bundle != Path(__file__).resolve().parents[2]:
        raise OperationError('run the exact staged release')
    with runtime.lock(wait_seconds=600):
        runtime.refresh()
        if action in ('confirm', 'reuse'):
            transfer_receipt(runtime, bundle, tag, run, confirm=action == 'confirm')
            return
        if action != 'test':
            raise OperationError('unsupported test action')
        require_disk_space(runtime)
        before = read_selection(runtime)
        folder, archive_hash = stage_selection(runtime, bundle, tag, before)
        with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
            jobs = {k:pool.submit(image, runtime, k, tag, archive_hash, run, pull=True) for k in ROLES}
            images = {k:job.result() for k,job in jobs.items()}
        bind_test_images(runtime, folder, tag, images)
    if before['source'] != tag:
        # This producer owns both locks, schema checks, failed-start rollback and registration.
        runtime.execute('promote-test', [sys.executable, '-B', str(Path(test.__file__).resolve()),
            '--backend-dir', str(runtime.root), '--source', tag, '--source-run', run,
            '--update-from', before['source']], timeout=1800)
    check_test(runtime, tag, images)
    atomic_json(bundle / 'promotion.json', {'source': tag, 'run': run, 'files': read_selection(runtime)['files'],
                                           'images': {k: v[0] for k, v in images.items()}})
    print(json.dumps({'platform_test': tag, 'already_active': before['source'] == tag, 'verified': True}))


if __name__ == '__main__':
    os.umask(0o077)
    parser = argparse.ArgumentParser()
    parser.add_argument('--source', required=True)
    parser.add_argument('--source-run', required=True)
    parser.add_argument('--action', choices=['test', 'confirm', 'reuse'], default='test')
    args = parser.parse_args()
    try:
        promote(Runtime('/opt/tellyouwhat/backend'), args.source, args.source_run, args.action)
    except (OperationError, OSError, ValueError, KeyError, tarfile.TarError) as error:
        sys.exit(str(error) if isinstance(error, OperationError) else 'test promotion input invalid')
