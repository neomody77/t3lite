import gzip
import importlib.util
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch
import zipfile

spec = importlib.util.spec_from_file_location('dist', Path(__file__).with_name('dist.py'))
dist = importlib.util.module_from_spec(spec)
spec.loader.exec_module(dist)


class Distribution(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.build = self.root / 'build'
        self.web = self.root / 'web'
        self.out = self.root / 'test.zip'
        (self.build / 'rtc').mkdir(parents=True)
        (self.web / 'assets').mkdir(parents=True)
        (self.web / 'index.html').write_bytes(b'<script src="/assets/index-Abcdef12.js"></script>')
        self.js = self.web / 'assets/index-Abcdef12.js'
        self.js.write_bytes(b'1')
        self.js.with_suffix('.js.map').write_bytes(b'omit')
        (self.build / 't3lite').write_bytes(b'worker')
        for name in dist.RTC:
            (self.build / name).write_bytes(gzip.compress(b'rtc') if name.endswith('.gz') else b'rtc')
        self.report = self.build / 'build.json'
        pin = Path(__file__).resolve().parents[1] / 'tailcatrtc/manifest.json'
        self.meta = dict(go='go1.27.4', fixture=False, manifest=dist.sha(pin.read_bytes()),
                         sha256={n: dist.sha((self.build / n).read_bytes()) for n in sorted(dist.RTC | {'t3lite'})})
        self.save()
        for mock in (patch.dict(os.environ, HOME=str(self.root)), patch.object(dist, 'go_target', return_value='linux-amd64'),
                     patch.object(sys, 'platform', 'linux'), patch.object(dist.platform, 'machine', return_value='x86_64')):
            mock.start()
            self.addCleanup(mock.stop)

    def save(self):
        self.report.write_text(json.dumps(self.meta, indent=2) + '\n')

    def pack(self, version='1', out=None):
        return dist.pack(self.build, self.web, version, out or self.out)

    def test_reproducibility_and_install(self):
        worker = b'self.addEventListener("fetch", () => {});'
        (self.web / 't3lite-assets-sw.js').write_bytes(worker)
        digest = self.pack()
        os.utime(self.js, (1, 1))
        self.assertEqual(digest, self.pack(out=self.root / 'second.zip'))
        args = dist.verify(self.out, digest)
        self.assertNotIn('web/assets/index-Abcdef12.js.map', args[2])
        self.assertEqual(args[2]['web/t3lite-assets-sw.js'], worker)
        start = dist.install(*args)
        self.assertEqual(start.stat().st_mode & 0o777, 0o700)
        data = self.root / '.t3lite/data'
        self.assertFalse(list(data.iterdir()))
        (data / 'identity').write_bytes(b'local')
        with self.assertRaises(ValueError):
            dist.install(*args)
        other = self.root / 'next.zip'
        second = dist.install(*dist.verify(other, self.pack('2', other)))
        self.assertTrue(start.exists() and second.exists())
        self.assertEqual((data / 'identity').read_bytes(), b'local')
        subprocess.run([sys.executable, '-I', self.out, 'verify', digest], check=True, capture_output=True)

    def test_reuse_requires_exact_files(self):
        args = dist.verify(self.out, self.pack())
        start = dist.install(*args, reuse=True)
        self.assertEqual(start, dist.install(*args, reuse=True))
        extra = start.parent / 'web/unlisted.js'
        extra.write_bytes(b'extra')
        with self.assertRaisesRegex(ValueError, 'changed release'):
            dist.install(*args, reuse=True)
        extra.unlink()
        start.write_bytes(b'changed')
        with self.assertRaisesRegex(ValueError, 'changed release'):
            dist.install(*args, reuse=True)
        start.unlink()
        with self.assertRaisesRegex(ValueError, 'incomplete installed'):
            dist.install(*args, reuse=True)

    def test_deploy_transport(self):
        worker = b'''#!/bin/sh
exec "$TEST_PYTHON" -I - "$@" <<'PY'
import json, os, sys
with open(os.path.join(os.environ['HOME'], 'observed'), 'w') as f:
    json.dump([sys.argv[1:], os.getenv('T3LITE_TRANSPORT_DEBUG'), os.getenv('T3LITE_RTC_ASSETS')], f)
event = dict(event='listening', pid=os.getpid(), url='http://127.0.0.1:1234', secret='hidden')
if os.environ['TEST_EVENT'] != 'missing':
    event['tailcatEnabled'] = json.loads(os.environ['TEST_EVENT'])
print(json.dumps(event))
PY
'''
        (self.build / 't3lite').write_bytes(worker)
        self.meta['sha256']['t3lite'] = dist.sha(worker)
        self.save()
        digest = self.pack()
        root = self.root / '.t3lite'
        release = root / 'releases/1'
        base = ['server', '--base-dir', str(root / 'data'), '--web-root', str(release / 'web'),
                '--host', '127.0.0.1', '--port', '0', '--json']
        pairing = self.root / 'private link'
        for tail, file, debug, event, valid in (
                (False, None, False, 'missing', True), (True, None, False, 'true', True),
                (True, pairing, True, 'true', True), (False, None, True, 'true', False),
                (True, None, False, 'missing', False), (True, None, False, '1', False)):
            with self.subTest(event=event, file=file), patch.dict(
                    os.environ, TEST_PYTHON=sys.executable, TEST_EVENT=event,
                    T3LITE_TRANSPORT_DEBUG='1', T3LITE_RTC_ASSETS='1'), patch.object(
                    dist, 'health', side_effect=json.dumps) as health, patch('builtins.print') as output:
                options = dict(tailcat=tail, pairing_file=file, transport_debug=debug)
                if valid:
                    dist.deploy(self.out, digest, None, **options)
                    self.assertNotIn('hidden', str(output.call_args_list))
                else:
                    with self.assertRaisesRegex(ValueError, 'Tailcat startup'):
                        dist.deploy(self.out, digest, None, **options)
                    health.assert_not_called()
                expected = base + (['--tailcat'] if tail else [])
                if file:
                    expected.extend(['--tailcat-pairing-file', str(file)])
                self.assertEqual(json.loads((self.root / 'observed').read_text()),
                                 [expected, '1' if debug else None, None])
        for args in (['--tailcat'], ['--json', '--host', '0.0.0.0'], ['--transport-debug']):
            self.assertEqual(subprocess.run([release / 'start', *args]).returncode, 2)

    def test_pairing_path(self):
        public = self.root / 'public'
        public.mkdir()
        public.chmod(0o755)
        link = self.root / 'link'
        link.symlink_to(self.root / 'missing')
        with self.assertRaisesRegex(ValueError, 'requires --tailcat'):
            dist.deploy(self.out, '', None, pairing_file=self.root / 'new')
        for path in (Path('relative'), self.js, public / 'new', link, self.root / '.t3lite/new'):
            with self.subTest(path=path), self.assertRaises(ValueError):
                dist.deploy(self.out, '', None, tailcat=True, pairing_file=path)
        self.assertEqual(self.js.read_bytes(), b'1')

    def test_private_rtc_and_backup(self):
        data = self.root / 'data'
        user = data / 'userdata'
        user.mkdir(parents=True)
        config = self.root / 'input.json'
        config.write_text('{"enabled":false}')
        self.assertTrue(dist.configure_rtc(data, config))
        self.assertFalse(dist.configure_rtc(data, config))
        self.assertFalse(dist.configure_rtc(data, None))
        self.assertEqual((data / 'rtc-web.json').stat().st_mode & 0o777, 0o600)
        config.write_text('{"enabled":true}')
        with self.assertRaisesRegex(ValueError, 'differs'):
            dist.configure_rtc(data, config)
        for name in ('go-state.sqlite', 'go-state.sqlite-wal', 'statev2.sqlite', 'environment-id'):
            (user / name).write_text(name)
        dist.backup(self.root)
        saved, = self.root.glob('backup-*')
        self.assertEqual({p.read_text() for p in saved.iterdir()}, {p.name for p in user.iterdir()})
        (user / 'go-state.sqlite-shm').symlink_to(config)
        with self.assertRaisesRegex(ValueError, 'unsafe path'):
            dist.backup(self.root)

    def test_status_refuses_stale_or_nonlocal_listener(self):
        root = self.root / '.t3lite'
        root.mkdir()
        (root / 'running.json').write_text('{"url":"http://example.invalid:80"}')
        with self.assertRaisesRegex(ValueError, 'stopped'):
            dist.status()
        with dist.exclusive(root / 'deploy.lock'), self.assertRaisesRegex(ValueError, 'loopback'):
            dist.status()

    def test_compressed_payload_and_limits(self):
        self.js.write_bytes(b'const data = 42;\n' * 4096)
        original = dist.verify(self.out, self.pack())
        compressed = self.root / 'compact.zip'
        digest = dist.pack(self.build, self.web, '1', compressed, compress=True)
        with zipfile.ZipFile(compressed) as archive:
            self.assertNotIn('web/rtc/tailcat.wasm', archive.namelist())
            self.assertIn('web/rtc/tailcat.wasm.gz', archive.namelist())
        verified = dist.verify(compressed, digest)
        self.assertEqual(verified, original)
        start = dist.install(*verified)
        self.assertEqual((start.parent / 'web/rtc/tailcat.wasm').read_bytes(), b'rtc')
        self.assertLess(compressed.stat().st_size, self.out.stat().st_size)
        subprocess.run([sys.executable, '-I', compressed, 'verify', digest], check=True, capture_output=True)
        for sizes in ([1] * 16385, [(128 << 20) + 1], [128 << 20] * 5):
            with self.assertRaises(ValueError):
                dist.check_sizes(sizes)

    def test_wrong_platform_and_linked_home(self):
        args = dist.verify(self.out, self.pack())
        with self.assertRaises(ValueError):
            dist.install('1', 'linux-arm64', args[2])
        (self.root / '.t3lite').symlink_to(self.web)
        with self.assertRaises(ValueError):
            dist.install(*args)
        self.assertFalse((self.web / 'data').exists())

    def test_compact_wasm_reconstruction_is_bounded_and_verified(self):
        dist.pack(self.build, self.web, '1', self.out, compress=True)
        for index, payload in enumerate((b'bad', b'longer than declared')):
            bad = self.root / f'bad-{index}.zip'
            with zipfile.ZipFile(self.out) as source, zipfile.ZipFile(bad, 'x') as target:
                for entry in source.infolist():
                    data = source.read(entry)
                    if entry.filename == 'web/rtc/tailcat.wasm.gz':
                        data = gzip.compress(payload)
                    target.writestr(entry, data)
            with self.assertRaisesRegex(ValueError, 'invalid manifest|invalid expanded WASM size'):
                dist.verify(bad, dist.sha(bad.read_bytes()))

    def test_stale_full_web_build(self):
        for name in ('iphone-duo-1234abcd.glb', 'docx_edit_bg-1234abcd.wasm',
                     'xlsx_wasm_bg-1234abcd.wasm', 'NotoSansSC-Regular-1234abcd.otf'):
            path = self.web / 'assets' / name
            path.write_bytes(b'old build')
            with self.subTest(name=name), self.assertRaisesRegex(ValueError, 'unexpected input'):
                self.pack()
            path.unlink()
        self.assertTrue(dist.web_name('assets/SymbolsNerdFontMono-Regular-1234abcd.woff2'))
        self.assertTrue(dist.web_name('assets/LiberationSans-Regular-1234abcd.ttf'))

    def test_private_inputs(self):
        for name in ['.env', 'config.json', 'identity', 'key.pem', 'db.sqlite', 't3lite-fixture',
                     'assets/config-ABCDEFGH.js', 'assets/fixture-ABCDEFGH.js', 'assets/a.db-ABCDEFGH.png',
                     'assets/identity-ABCDEFGH.js', 'assets/secret-ABCDEFGH.js', 'assets/../key']:
            path = self.web / name
            path.write_bytes(b'x')
            with self.subTest(name=name), self.assertRaises(ValueError):
                self.pack()
            path.unlink()
        for data in (b'SQLite format 3\x00', b'-----BEGIN OPENSSH PRIVATE KEY-----',  # security-check: allow
                     b'{"environmentId":"sensitive"}', b'VITE_HTTP_URL=private'):
            self.js.write_bytes(data)
            with self.assertRaises(ValueError):
                self.pack()

    def test_links_and_traversal(self):
        for version in ('../x', '/etc', '1\\evil', '1/.'):
            with self.assertRaises(ValueError):
                self.pack(version)
        self.js.unlink()
        self.js.symlink_to(self.report)
        with self.assertRaises(ValueError):
            self.pack()
        self.js.unlink()
        os.link(self.report, self.js)
        with self.assertRaises(ValueError):
            self.pack()

    def test_build_integrity(self):
        for key, value in [('fixture', True), ('go', 'wrong'), ('manifest', 'changed')]:
            with patch.dict(self.meta, {key: value}):
                self.save()
                with self.assertRaises(ValueError):
                    self.pack()
        self.save()
        (self.build / 't3lite').write_bytes(b'changed')
        with self.assertRaises(ValueError):
            self.pack()

    def test_tampered_archive(self):
        digest = self.pack()
        with self.assertRaises(ValueError):
            dist.verify(self.out, '0' * 64)
        files = dist.verify(self.out, digest)[2]
        for name in ('../escape', '/absolute', 'web/config.json', 'web/index.html', 'link'):
            path = self.root / 'bad.zip'
            with zipfile.ZipFile(path, 'w') as archive:
                for key, data in (files | {name: b'bad'}).items():
                    entry = zipfile.ZipInfo(key)
                    entry.external_attr = (stat.S_IFLNK if key == 'link' else stat.S_IFREG) << 16
                    archive.writestr(entry, data)
            with self.subTest(name=name), self.assertRaises(ValueError):
                dist.verify(path, dist.sha(path.read_bytes()))


class GoMetadata(unittest.TestCase):
    def test_renamed_fixture(self):
        report = ('t3lite: go1.27.4\n\tpath\tt3lite.local/server/cmd/t3lite\n\tbuild\t-trimpath=true\n'
                  '\tbuild\t-tags=tailcatrtc,rtcfixture\n\tbuild\tGOOS=linux\n\tbuild\tGOARCH=amd64\n')
        with patch.object(subprocess, 'check_output', return_value=report), self.assertRaises(ValueError):
            dist.go_target(Path('t3lite'))


@unittest.skipUnless(os.getenv('TEST_BUILD') and os.getenv('TEST_WEB'), 'requires local formal artifacts')
class NativeSmoke(unittest.TestCase):
    def test_foreground_deploy(self):
        import select
        import sqlite3

        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp).resolve()
            env = dict(PATH=os.environ['PATH'], HOME=str(home), TMPDIR=str(home), GOENV='off',
                       GOTELEMETRY='off', GOTOOLCHAIN='local', T3LITE_RTC_ASSETS='1',
                       T3LITE_RTC_STUN='invalid', T3CODE_GUEST_PUBLIC_URL='invalid')
            root = home / '.t3lite'
            data = root / 'data'
            identity = data / 'userdata/environment-id'
            db = data / 'userdata/go-state.sqlite'
            inputs = [Path(os.environ[k]).absolute() for k in ('TEST_BUILD', 'TEST_WEB')]
            commands = {}
            for version in ('1', '2'):
                bundle = home / (version + '.zip')
                digest = dist.pack(*inputs, version, bundle, compress=version == '2')
                commands[version] = [sys.executable, '-I', bundle, 'deploy', digest]
            status = [sys.executable, '-I', bundle, 'status']

            def invoke(cmd):
                return subprocess.run(cmd, cwd=home, env=env, capture_output=True, text=True, timeout=45)

            def marker(path, create=False):
                conn = sqlite3.connect(path.as_uri() + '?mode=rw', uri=True)
                try:
                    if create:
                        conn.execute('CREATE TABLE dist_test AS SELECT 42 AS value')
                        conn.commit()
                    self.assertEqual(conn.execute('SELECT value FROM dist_test').fetchone(), (42,))
                finally:
                    conn.close()

            rtc = home / 'input.json'
            rtc.write_text(json.dumps(dict(enabled=True, derpHost='127.0.0.1', derpPort=443, regionId=901,
                                           stun='stun:127.0.0.1:3478', sharedBytesPerSec=524288)))
            for i, version in enumerate(('1', '1', '2', '1')):
                cmd = commands[version]
                if i == 1:
                    invalid = home / 'bad.json'
                    invalid.write_text('{"enabled":true}')
                    rejected = invoke([*cmd, '--rtc-web', invalid])
                    self.assertNotEqual(rejected.returncode, 0)
                    self.assertFalse((data / 'rtc-web.json').exists())
                    marker(db)
                    cmd = [*cmd, '--rtc-web', rtc]
                with subprocess.Popen(cmd, cwd=home, env=env, stdout=subprocess.PIPE, text=True) as proc:
                    try:
                        self.assertTrue(select.select([proc.stdout], [], [], 45)[0])
                        state = json.loads(proc.stdout.readline())
                        self.assertTrue(state['healthy'])
                        self.assertEqual(state['version'], version)
                        self.assertEqual(json.loads(invoke(status).stdout), state)
                        if i:
                            self.assertEqual((data / 'rtc-web.json').read_bytes(), rtc.read_bytes())
                        else:
                            self.assertFalse((data / 'rtc-web.json').exists())
                            original = identity.read_bytes()
                            self.assertTrue(original)
                            self.assertIn('busy', invoke(commands['2']).stderr)
                        self.assertEqual(identity.read_bytes(), original)
                    finally:
                        proc.terminate()
                        proc.wait(timeout=15)
                self.assertNotEqual(invoke(status).returncode, 0)
                marker(db, create=i == 0)
                self.assertEqual(len(list(root.glob('backup-*'))), max(0, i - 1))
            for saved in root.glob('backup-*'):
                marker(saved / db.name)
                self.assertEqual((saved / identity.name).read_bytes(), original)

    def test_native_upgrade(self):
        import http.client
        import select

        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp).resolve()
            env = {'PATH': os.environ['PATH'], 'HOME': str(home), 'TMPDIR': str(home), 'GOENV': 'off',
                   'GOTELEMETRY': 'off', 'GOTOOLCHAIN': 'local'}

            def run(*args):
                return subprocess.check_output([sys.executable, '-I', *args], env=env, cwd=home, text=True).strip()

            identity = home / '.t3lite/data/userdata/environment-id'
            for version in ('1', '2'):
                archive = home / (version + '.zip')
                inputs = [Path(dist.__file__).resolve(), 'pack', Path(os.environ['TEST_BUILD']).absolute(),
                          Path(os.environ['TEST_WEB']).absolute(), version]
                digest = run(*inputs, archive, *(['--compress'] if version == '2' else []))
                if version == '1':
                    self.assertEqual(run(*inputs, home / 'repeat.zip'), digest)
                self.assertEqual(dist.sha(archive.read_bytes()), digest)
                start = run(archive, 'install', digest)
                if version == '1':
                    self.assertFalse(identity.exists())
                else:
                    self.assertEqual(identity.read_bytes(), original)
                with subprocess.Popen([start], env=env, cwd=home, stdout=subprocess.PIPE, text=True) as proc:
                    try:
                        self.assertTrue(select.select([proc.stdout], [], [], 15)[0])
                        line = proc.stdout.readline().strip()
                        self.assertRegex(line, r'^t3lite Go listening on http://127\.0\.0\.1:\d+$')
                        for path in ('/', '/rtc/wasm_exec.js'):
                            conn = http.client.HTTPConnection('127.0.0.1', int(line.rsplit(':', 1)[1]), timeout=5)
                            try:
                                conn.request('GET', path)
                                response = conn.getresponse()
                                self.assertEqual(response.status, 200)
                                self.assertTrue(response.read())
                            finally:
                                conn.close()
                        if version == '1':
                            original = identity.read_bytes()
                            self.assertTrue(original)
                        else:
                            self.assertEqual(identity.read_bytes(), original)
                    finally:
                        proc.terminate()
                        proc.wait(timeout=10)


if __name__ == '__main__':
    unittest.main()
