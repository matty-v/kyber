"""Fail-closed ledger/probe tests; no provider calls or injected credentials."""
import contextlib
import http.server
import importlib.util
import io
import json
import os
from pathlib import Path
import tempfile
import threading
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('smoke', Path(__file__).with_name('smoke.py'))
smoke = importlib.util.module_from_spec(spec)
spec.loader.exec_module(smoke)


class LedgerTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.run = self.root / 'run'
        self.manifest = self.root / 'manifest.json'
        self.m = dict(baseline='v1.8.0', candidate='a' * 40, changes=[dict(sha='b' * 40, cases=['observe'])], cases=[
            dict(id='live-build', mode='live', steps=['probe'], expected=['same SHA'], cleanup='none'),
            dict(id='observe', mode='agent', steps=['work'], expected=['done'], cleanup='remove'),
            dict(id='suite', mode='source', steps=['test'], expected=['green'], cleanup='none', commands=[['python3', '-c', 'pass']])])
        self.manifest.write_text(json.dumps(self.m))
        self.addCleanup(patch.stopall)
        patch.object(smoke, 'MANIFEST', self.manifest).start()
        patch.object(smoke, 'git', return_value='b' * 40).start()
        self.invoke('init', '--run-dir', str(self.run), '--url', 'https://test.invalid', '--context', 'test', '--namespace', 'test', '--test-environment')
        self.context = json.loads((self.run / 'context.json').read_text())

    def invoke(self, *args):
        with contextlib.redirect_stdout(io.StringIO()):
            return smoke.main(list(args))

    def passed_probe(self):
        smoke.record(self.run, self.context, 'live-build', 'passed', 'test probe')

    def attest(self, status='passed', evidence=True):
        args = ['attest', '--run-dir', str(self.run), '--case', 'observe', '--status', status,
                '--summary', 'Observed expected behavior on the exact pinned test candidate.']
        if evidence:
            file = self.root / 'evidence.md'
            file.write_text('Sanitized real observations would go here.')
            args += ['--evidence', str(file)]
        return self.invoke(*args)

    def test_inventory_rejects_unmapped_commit(self):
        self.m['changes'][0]['cases'] = []
        self.manifest.write_text(json.dumps(self.m))
        with self.assertRaises(ValueError):
            smoke.load_manifest()

    def test_inventory_rejects_git_drift(self):
        with patch.object(smoke, 'git', return_value='c' * 40):
            with self.assertRaises(ValueError):
                smoke.load_manifest()

    def test_duplicate_case_rejected(self):
        self.m['cases'].append(self.m['cases'][0])
        self.manifest.write_text(json.dumps(self.m))
        with self.assertRaises(ValueError):
            smoke.load_manifest()

    def test_untested_blocks_gate(self):
        self.assertEqual(self.invoke('report', '--run-dir', str(self.run)), 1)

    def test_attestation_needs_live_identity(self):
        with self.assertRaises(ValueError):
            self.attest()

    def test_passing_requires_nonempty_evidence(self):
        self.passed_probe()
        with self.assertRaises(ValueError):
            self.attest(evidence=False)

    def test_failed_or_blocked_not_ready(self):
        self.passed_probe()
        self.attest('blocked', evidence=False)
        self.assertEqual(smoke.result_status(self.run, self.context, self.m['cases'][1]), 'blocked')
        self.assertEqual(self.invoke('report', '--run-dir', str(self.run)), 1)

    def test_changed_or_missing_evidence_invalidates_pass(self):
        self.passed_probe()
        self.attest()
        self.assertEqual(smoke.result_status(self.run, self.context, self.m['cases'][1]), 'passed')
        (self.root / 'evidence.md').write_text('changed')
        self.assertEqual(smoke.result_status(self.run, self.context, self.m['cases'][1]), 'stale')
        (self.root / 'evidence.md').unlink()
        self.assertEqual(smoke.result_status(self.run, self.context, self.m['cases'][1]), 'stale')

    def test_other_run_or_candidate_cannot_pass(self):
        for key in ('run_id', 'candidate'):
            self.passed_probe()
            p = self.run / 'live-build.json'
            r = json.loads(p.read_text()); r[key] = 'other'; p.write_text(json.dumps(r))
            self.assertEqual(smoke.result_status(self.run, self.context, self.m['cases'][0]), 'stale')

    def test_manifest_change_demands_new_run(self):
        self.m['proposed_version'] = 'changed'
        self.manifest.write_text(json.dumps(self.m))
        with self.assertRaises(ValueError):
            self.invoke('report', '--run-dir', str(self.run))

    def test_automated_record_cannot_be_attested(self):
        self.passed_probe()
        with self.assertRaises(ValueError):
            self.invoke('attest', '--run-dir', str(self.run), '--case', 'suite', '--status', 'passed', '--summary', 'Do not replace automated result')

    def test_missing_required_service_blocks_source(self):
        with patch.dict(os.environ, {}, clear=True):
            with self.assertRaises(ValueError):
                smoke.source(dict(requires_env=['KYBER_PG_DSN'], commands=[['python3', '-c', 'pass']]))

    def test_source_timeout_override_is_bounded_and_recorded(self):
        for seconds in (0, 14401):
            with self.assertRaises(ValueError):
                smoke.source(dict(commands=[]), seconds)
        _, rows = smoke.source(dict(commands=[['python3', '-c', 'pass']], timeout_seconds=0.001), 30)
        self.assertEqual(rows[0]['timeout_seconds'], 30)

    def test_source_failure_not_success(self):
        with self.assertRaises(ValueError):
            smoke.source(dict(commands=[['python3', '-c', 'raise SystemExit(1)']]))

    def test_required_go_coverage_rejects_empty_skipped_or_omitted_suite(self):
        case = dict(required_go_packages=['chart'], no_skip_go_packages=['chart'])
        passed = [json.dumps({'Package': 'chart', 'Action': 'pass', 'Test': 'TestRender'}),
                  json.dumps({'Package': 'chart', 'Action': 'pass'})]
        self.assertEqual(smoke.go_coverage(passed, case)['passed_packages'], 1)
        for events in ([], passed[1:], passed + [json.dumps({'Package': 'chart', 'Action': 'skip', 'Test': 'TestMissingHelm'})]):
            with self.assertRaises(ValueError):
                smoke.go_coverage(events, case)

    def test_missing_helm_blocks_before_suite_execution(self):
        with patch.object(smoke.shutil, 'which', return_value=None), patch.object(smoke.subprocess, 'Popen') as start:
            with self.assertRaises(ValueError):
                smoke.source(dict(requires_tools=['helm'], commands=[['go', 'test', './...']]))
            start.assert_not_called()

    def test_missing_envtest_binary_blocks_even_with_variable_present(self):
        with patch.dict(os.environ, {'KUBEBUILDER_ASSETS': str(self.root / 'missing-assets')}):
            with self.assertRaises(ValueError):
                smoke.source(dict(requires_env=['KUBEBUILDER_ASSETS'], commands=[['go', 'test', './...']]))

    def test_source_strips_injected_credentials_and_preserves_results(self):
        cmd = ['python3', '-c', 'import os; assert not any(k.startswith("USER_") for k in os.environ); assert "GH_TOKEN" not in os.environ; assert "AGENT_NAME" not in os.environ; assert "KYBER_AGENT_NAME" not in os.environ; assert os.environ["PYTHONDONTWRITEBYTECODE"] == "1"']
        with patch.dict(os.environ, {'USER_DUMMY': 'fixture', 'GH_TOKEN': 'fixture', 'AGENT_NAME': 'runner', 'KYBER_AGENT_NAME': 'runner'}):
            _, rows = smoke.source(dict(commands=[cmd, ['python3', '-c', 'pass']]))
        self.assertEqual(len(rows), 2)
        self.assertEqual(len(rows[0]['output_sha256']), 64)

    def test_source_tree_guard_accepts_preparation_but_rejects_product_drift(self):
        with patch.object(smoke, 'git', side_effect=['docs/releases/plan.md\n.github/workflows/test.yml', '', '']):
            smoke.check_source('a' * 40)
        for changed, dirty, untracked in [('pkg/api/server.go', '', ''), ('', ' M scripts/release/smoke.py', ''), ('', '', 'pkg/api/extra_test.go')]:
            with patch.object(smoke, 'git', side_effect=[changed, dirty, untracked]):
                with self.assertRaises(ValueError):
                    smoke.check_source('a' * 40)

    def test_failed_probe_overwrites_old_success(self):
        self.passed_probe()
        with patch.dict(os.environ, {'KYBER_SMOKE_API_KEY': 'fixture-only'}), patch.object(smoke, 'probe', side_effect=ValueError('mismatch')):
            with self.assertRaises(ValueError):
                self.invoke('run', '--run-dir', str(self.run), '--case', 'live-build')
        self.assertEqual(smoke.result_status(self.run, self.context, self.m['cases'][0]), 'failed')

    def test_can_record_blocker_before_environment_is_available(self):
        self.attest('blocked', evidence=False)
        self.assertEqual(smoke.result_status(self.run, self.context, self.m['cases'][1]), 'blocked')
        self.assertEqual(self.invoke('report', '--run-dir', str(self.run)), 1)

    def test_source_timeout_terminates_owned_process(self):
        processes = []
        original = smoke.subprocess.Popen
        def capture(*args, **kwargs):
            proc = original(*args, **kwargs)
            processes.append(proc)
            return proc
        with patch.object(smoke.subprocess, 'Popen', side_effect=capture):
            with self.assertRaises(RuntimeError):
                smoke.source(dict(commands=[['python3', '-c', 'import time; time.sleep(60)']], timeout_seconds=0.02))
        self.assertIsNotNone(processes[0].poll())

    def test_only_complete_ledger_is_ready(self):
        self.passed_probe(); self.attest()
        smoke.record(self.run, self.context, 'suite', 'passed', 'test fixture')
        self.assertEqual(self.invoke('report', '--run-dir', str(self.run)), 0)

    def test_url_rejects_credential_query_and_remote_http(self):
        for url in ('https://user:password@test.invalid', 'https://test.invalid/?code=fixture', 'http://test.invalid', 'https://test.invalid/path', 'https://test.invalid/#fragment'):
            with self.subTest(url=url), self.assertRaises(ValueError):
                smoke.target_url(url)
        self.assertEqual(smoke.target_url('http://127.0.0.1:1234/'), 'http://127.0.0.1:1234')


class ProbeTest(unittest.TestCase):
    def serve(self, sha='a' * 40, namespace='test', redirect=False):
        observed = []
        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                observed.append((self.path, self.headers.get('Authorization')))
                if redirect and self.path.endswith('/version'):
                    self.send_response(302); self.send_header('Location', '/leaked'); self.end_headers(); return
                self.send_response(200); self.end_headers()
                self.wfile.write(json.dumps({'sha': sha, 'substrate': namespace}).encode())
            def log_message(self, *args):
                pass
        server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        context = dict(url=f'http://127.0.0.1:{server.server_port}', candidate='a' * 40, namespace='test')
        return context, observed

    def test_auth_only_version_and_exact_identity(self):
        context, observed = self.serve()
        smoke.probe(context, 'fixture-only')
        self.assertEqual(observed, [('/healthz', None), ('/readyz', None), ('/api/v1/version', 'Bearer fixture-only')])

    def test_short_or_wrong_sha_rejected(self):
        for sha in ('aaaaaaa', 'b' * 40):
            context, _ = self.serve(sha=sha)
            with self.assertRaises(ValueError):
                smoke.probe(context, 'fixture-only')

    def test_namespace_mismatch_rejected(self):
        context, _ = self.serve(namespace='other')
        with self.assertRaises(ValueError):
            smoke.probe(context, 'fixture-only')

    def test_redirect_never_forwards_auth(self):
        context, observed = self.serve(redirect=True)
        with self.assertRaises(Exception):
            smoke.probe(context, 'fixture-only')
        self.assertFalse(any(path == '/leaked' for path, _ in observed))


if __name__ == '__main__':
    unittest.main()
