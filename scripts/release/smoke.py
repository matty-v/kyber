#!/usr/bin/env python3
"""Release smoke ledger. Standard library only; no deployment or publication."""
import argparse
import datetime
import hashlib
import json
import os
from pathlib import Path
import signal
import shutil
import subprocess
import sys
import tempfile
import urllib.parse
import urllib.error
import urllib.request

ROOT = Path(__file__).resolve().parents[2]
MANIFEST = ROOT / 'docs/releases/v1.10.0-smoke.json'


def require(condition, message):
    if not condition:
        raise ValueError(message)


def now():
    return datetime.datetime.now(datetime.timezone.utc).isoformat()


def git(*args):
    return subprocess.check_output(['git', *args], cwd=ROOT, text=True).strip()


def digest(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def write(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, temp = tempfile.mkstemp(dir=path.parent)
    try:
        with os.fdopen(fd, 'w') as out:
            json.dump(value, out, indent=2)
            out.write('\n')
        os.replace(temp, path)
    finally:
        Path(temp).unlink(missing_ok=True)


def load_manifest():
    m = json.loads(MANIFEST.read_text())
    ids = [c['id'] for c in m['cases']]
    require(len(ids) == len(set(ids)), 'duplicate case IDs')
    require(all(c['mode'] in ('source', 'live', 'agent') for c in m['cases']), 'invalid smoke state')
    actual = git('log', '--reverse', '--format=%H', f"{m['baseline']}..{m['candidate']}").splitlines()
    require(actual == [c['sha'] for c in m['changes']], 'release inventory differs from git')
    for change in m['changes']:
        require(change['cases'] and set(change['cases']) <= set(ids), 'uncovered commit')
    for case in m['cases']:
        require(case['steps'] and case['expected'] and case['cleanup'], 'invalid smoke state')
        if case['mode'] == 'source':
            require(case['commands'] and all(isinstance(c, list) and c for c in case['commands']), 'invalid smoke state')
    if 'operator_review' in m:
        numbers = sorted(c['operator_number'] for c in m['cases'] if c.get('classification') == 'operator')
        require(numbers == list(range(1, 23)), 'approved operator inventory must contain exactly tests 1-22')
    return m


def target_url(url):
    p = urllib.parse.urlsplit(url)
    require(p.hostname and not p.username and not p.password, 'invalid origin')
    require(p.path in ('', '/') and not p.query and not p.fragment, 'supply only an origin')
    require(p.scheme == 'https' or (p.scheme == 'http' and p.hostname in ('localhost', '127.0.0.1', '::1')), 'HTTPS required outside loopback')
    return url.rstrip('/')


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def probe(context, key):
    # No proxy credential forwarding, redirects, cookies, payload logging or mutations.
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
    for path in ('/healthz', '/readyz', '/api/v1/version'):
        headers = {'User-Agent': 'kyber-release-smoke/1.0'}
        if path.endswith('/version'):
            headers['Authorization'] = f'Bearer {key}'
        req = urllib.request.Request(context['url'] + path, headers=headers)
        try:
            with opener.open(req, timeout=15) as response:
                require(response.status == 200, 'probe did not return 200')
                body = response.read(65537)
                require(len(body) <= 65536, 'probe response too large')
        except urllib.error.HTTPError as error:
            error.close()
            raise RuntimeError('probe HTTP failure or redirect') from None
        if path.endswith('/version'):
            version = json.loads(body)
            require(version.get('sha') == context['candidate'], 'served SHA differs from candidate')
            require(version.get('substrate') == context['namespace'], 'served namespace differs from target')
    return 'Health, readiness, exact full build SHA and namespace verified; runtime images require separate inventory.'


def context_for(directory, m):
    p = Path(directory)
    c = json.loads((p / 'context.json').read_text())
    require(c['manifest_sha256'] == digest(MANIFEST), 'manifest changed; start a fresh run')
    require(c['candidate'] == m['candidate'], 'candidate changed; start a fresh run')
    return p, c


def record(directory, context, case_id, status, summary, **extra):
    write(directory / f'{case_id}.json', dict(case=case_id, status=status,
          candidate=context['candidate'], run_id=context['run_id'], time=now(), summary=summary, **extra))


def go_coverage(output, case, validate=True):
    """Require actual execution, rather than a green suite with missing coverage."""
    passed, skipped, completed = set(), set(), set()
    failures = []
    for line in output:
        try:
            event = json.loads(line)
        except (ValueError, UnicodeDecodeError):
            continue
        package, test = event.get('Package'), event.get('Test')
        if event.get('Action') == 'pass':
            (passed if test else completed).add(package)
        if event.get('Action') == 'skip':
            skipped.add(package)
        if event.get('Action') == 'fail':
            failures.append({'package': package, 'test': test})
    if validate:
        for package in case.get('required_go_packages', []):
            require(package in passed and package in completed, 'required Go package did not execute tests')
        require(not skipped.intersection(case.get('no_skip_go_packages', [])), 'required tests skipped')
    return {'passed_packages': len(completed), 'packages_with_skips': sorted(skipped), 'failures': failures}


class SourceCheckError(ValueError):
    def __init__(self, details):
        super().__init__('source command failed')
        self.details = details


def source(case, timeout_seconds=None):
    if timeout_seconds is not None:
        require(1 <= timeout_seconds <= 14400, 'source timeout must be 1..14400 seconds')
    timeout = timeout_seconds if timeout_seconds is not None else case.get('timeout_seconds', 1800)
    for tool in case.get('requires_tools', []):
        require(shutil.which(tool), 'required source tool unavailable')
    for name in case.get('requires_env', []):
        require(os.environ.get(name), f'{name} is required; do not count skipped infrastructure tests')
    if 'KUBEBUILDER_ASSETS' in case.get('requires_env', []):
        for binary in ('etcd', 'kube-apiserver'):
            require(os.access(Path(os.environ['KUBEBUILDER_ASSETS']) / binary, os.X_OK), 'envtest assets missing')
    # Source suites do not need injected operator credentials or pod identity.
    test_environment = {'KYBER_PG_DSN', 'KYBER_REDIS_ADDR'}
    env = {k: v for k, v in os.environ.items()
           if not k.startswith('USER_') and (not k.startswith('KYBER_') or k in test_environment)
           and k not in ('GH_TOKEN', 'GITHUB_TOKEN', 'KUBECONFIG', 'AGENT_NAME')}
    env['PYTHONDONTWRITEBYTECODE'] = '1'
    fingerprints = []
    for argv in case['commands']:
        with tempfile.TemporaryFile() as output:
            proc = subprocess.Popen(argv, cwd=ROOT, env=env, stdout=output,
                                    stderr=subprocess.STDOUT, start_new_session=True)
            try:
                code = proc.wait(timeout=timeout)
            except (subprocess.TimeoutExpired, KeyboardInterrupt):
                os.killpg(proc.pid, signal.SIGTERM)
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    os.killpg(proc.pid, signal.SIGKILL)
                    proc.wait()
                raise RuntimeError('source suite interrupted or timed out') from None
            output.seek(0)
            fingerprint = hashlib.file_digest(output, 'sha256').hexdigest()
            coverage = {}
            if argv[:2] == ['go', 'test'] and '-json' in argv:
                output.seek(0)
                coverage = go_coverage(output, case, validate=code == 0)
        # Deliberately do not persist raw test output (fixtures may contain secrets).
        if code != 0:
            raise SourceCheckError({'argv': argv, 'exit_code': code, 'output_sha256': fingerprint, **coverage})
        fingerprints.append({'argv': argv, 'timeout_seconds': timeout, 'output_sha256': fingerprint, **coverage})
    return 'All source commands exited zero; this is not live capability evidence.', fingerprints


def check_source(candidate):
    # These files affect release preparation only, not the implementation under test.
    allowed = ('AGENTS.md', '.github/workflows/test.yml')
    changed = git('diff', '--name-only', candidate, '--', '.').splitlines()
    require(all(p.startswith(('docs/', 'scripts/release/')) or p in allowed for p in changed),
            'source differs from candidate; repin and rerun')
    require(not git('status', '--porcelain', '--untracked-files=no'),
            'commit tracked edits before running source suites')
    untracked = git('ls-files', '--others', '--exclude-standard').splitlines()
    require(all(p.startswith(('docs/', 'scripts/release/')) for p in untracked),
            'untracked source can alter test coverage')


def result_status(directory, context, case):
    file = directory / f"{case['id']}.json"
    if not file.exists():
        return 'untested'
    r = json.loads(file.read_text())
    if r.get('case') != case['id'] or r.get('candidate') != context['candidate'] or r.get('run_id') != context['run_id']:
        return 'stale'
    if r.get('status') == 'passed' and case['mode'] == 'agent':
        evidence = r.get('evidence', [])
        if not evidence or any(not Path(e['path']).is_file() or digest(e['path']) != e['sha256'] for e in evidence):
            return 'stale'
    return r.get('status', 'invalid')


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest='action', required=True)
    sub.add_parser('validate')
    sub.add_parser('plan')
    init = sub.add_parser('init')
    init.add_argument('--run-dir', required=True)
    init.add_argument('--url', required=True)
    init.add_argument('--context', required=True, help='explicit test Kubernetes context (record only)')
    init.add_argument('--namespace', required=True)
    init.add_argument('--test-environment', action='store_true', required=True)
    run = sub.add_parser('run')
    run.add_argument('--run-dir', required=True)
    run.add_argument('--case', required=True)
    run.add_argument('--timeout-seconds', type=int, help='source command timeout, 1..14400 seconds; recorded with evidence')
    att = sub.add_parser('attest')
    att.add_argument('--run-dir', required=True)
    att.add_argument('--case', required=True)
    att.add_argument('--status', choices=('passed', 'failed', 'blocked'), required=True)
    att.add_argument('--summary', required=True, help='sanitized observations; never auth values')
    att.add_argument('--evidence', action='append', default=[], help='sanitized file, retained until approval')
    report = sub.add_parser('report')
    report.add_argument('--run-dir', required=True)
    args = parser.parse_args(argv)
    m = load_manifest()
    if args.action == 'validate':
        print(f"Validated {len(m['changes'])} commits and {len(m['cases'])} smoke cases.")
        return 0
    if args.action == 'plan':
        for case in m['cases']:
            label = f"Operator {case['operator_number']}" if 'operator_number' in case else case.get('classification', 'prerequisite')
            print(f"[ ] {label}: {case['id']} ({case['mode']}): {case['title']}")
        return 0
    if args.action == 'init':
        directory = Path(args.run_dir)
        require(not directory.exists(), 'run directory already exists; do not mix executions')
        url = target_url(args.url)
        directory.mkdir(parents=True, mode=0o700)
        write(directory / 'context.json', dict(run_id=os.urandom(16).hex(), started=now(),
              baseline=m['baseline'], candidate=m['candidate'], manifest_sha256=digest(MANIFEST),
              url=url, context=args.context, namespace=args.namespace))
        print('Initialized test run; no deployment or tests executed.')
        return 0
    directory, context = context_for(args.run_dir, m)
    if args.action == 'report':
        statuses = {c['id']: result_status(directory, context, c) for c in m['cases']}
        write(directory / 'report.json', dict(context=context, cases=statuses,
              ready_for_approval=all(s == 'passed' for s in statuses.values())))
        for case_id, status in statuses.items():
            print(f'{status:10} {case_id}')
        ready = all(s == 'passed' for s in statuses.values())
        print('READY FOR OPERATOR REVIEW (not release authorization)' if ready else 'HOLD: incomplete or failed release coverage')
        return 0 if ready else 1
    case = next((c for c in m['cases'] if c['id'] == args.case), None)
    require(case, 'unknown case')
    if args.action == 'attest':
        require(case['mode'] == 'agent', 'automated results cannot be replaced with an attestation')
        if args.status == 'passed':
            require(result_status(directory, context, {'id': 'live-build', 'mode': 'live'}) == 'passed', 'run live-build before passing agent checks')
        evidence = []
        for file in args.evidence:
            path = Path(file).resolve()
            require(path.is_file() and path.stat().st_size > 0, 'evidence must be a nonempty file')
            evidence.append(dict(path=str(path), sha256=digest(path)))
        require(args.status != 'passed' or (evidence and len(args.summary.strip()) >= 20), 'passing needs evidence and observations')
        record(directory, context, case['id'], args.status, args.summary, evidence=evidence)
    else:
        require(case['mode'] != 'agent', 'follow the checklist and attest with evidence; no automatic pass')
        try:
            if case['mode'] == 'live':
                require(args.timeout_seconds is None, 'source timeout cannot change live probes')
                key = os.environ.get('KYBER_SMOKE_API_KEY')
                require(key, 'KYBER_SMOKE_API_KEY required (value is never saved)')
                summary = probe(context, key)
                extra = {}
            else:
                check_source(m['candidate'])
                summary, fingerprints = source(case, args.timeout_seconds)
                extra = {'commands': fingerprints, 'source_sha': git('rev-parse', 'HEAD')}
            record(directory, context, case['id'], 'passed', summary, **extra)
        except Exception as error:
            # Error strings from HTTP/children can contain sensitive data: record only the type.
            record(directory, context, case['id'], 'failed', 'Automated check failed; inspect prerequisites and rerun without logging credentials.',
                   diagnostics=error.details if isinstance(error, SourceCheckError) else {})
            raise
    print(f"Recorded {case['id']}; use report to inspect the whole gate.")
    return 0


if __name__ == '__main__':
    try:
        sys.exit(main())
    except Exception as error:
        print(f'Smoke check stopped ({type(error).__name__}); no credentials or response payloads logged.', file=sys.stderr)
        sys.exit(2)
