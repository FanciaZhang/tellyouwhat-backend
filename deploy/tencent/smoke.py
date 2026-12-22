"""Read-only routing checks. No customer data, login, synthesis or provider calls."""
import argparse
import concurrent.futures
import json
import time
import urllib.error
import urllib.request
import uuid

from ops_common import OperationError


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def check(host, path, status, code=None, port=None):
    url = ('http://127.0.0.1:' + str(port) if port else 'https://' + host) + path
    request = urllib.request.Request(url, headers={'Host': host, 'X-Tellyouwhat-Request-ID': str(uuid.uuid4())})
    client = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect)
    try:
        response = client.open(request, timeout=8)
    except urllib.error.HTTPError as error:
        response = error
    with response:
        data = json.loads(response.read(1024 * 1024))
        if response.status == status and isinstance(data, dict):
            if code == 'ready' and data.get('status') == 'ready':
                return
            if code and code != 'ready' and data.get('error', {}).get('code') == code:
                return
            if not code and data.get('defaultVoiceID') and any(
                    voice.get('id') == data['defaultVoiceID'] for voice in data.get('voices', [])):
                return
    raise OperationError('unexpected response from ' + host + path)


def verify(environment, ports=None, readiness=False):
    suffix = '-test' if environment == 'test' else ''
    gateway, _, admin = ports or (None, None, None)
    hosts = ['api' + suffix + '.' + app + '.tellyouwhat.cn' for app in ('health', 'journal')]
    hosts.append('admin' + suffix + '.tellyouwhat.cn')
    requests = [(hosts[0], '/v1/ai/jobs/00000000-0000-4000-a000-000000000000', 401, 'authentication_failed', gateway),
                (hosts[1], '/v1/journal/read-aloud/voices', 200, None, gateway),
                (hosts[2], '/api/v1/journal/read-aloud/catalog', 401, 'authentication_required', admin)]
    if readiness:
        requests.extend((host, '/readyz', 200, 'ready', None) for host in hosts)
    def probe(args):
        for attempt in range(3):
            try:
                return check(*args)
            except (OperationError, OSError, ValueError, AttributeError):
                if attempt == 2:
                    raise OperationError('route check failed: ' + args[0] + args[1]) from None
                time.sleep(2)
    with concurrent.futures.ThreadPoolExecutor(max_workers=4) as pool:
        list(pool.map(probe, requests))


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('environment', choices=('test', 'production'))
    args = parser.parse_args()
    verify(args.environment, readiness=True)
    print(args.environment + ': HTTPS readiness, voice catalog and protected routes verified')
