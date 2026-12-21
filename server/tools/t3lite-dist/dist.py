"""Offline pack, verify and per-user install for t3lite. Standard library only."""
import argparse
from contextlib import contextmanager
import fcntl
import gzip
import http.client
import hashlib
import io
import json
import os
from pathlib import Path
import platform
import re
import select
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import zipfile


RTC = {'rtc/' + name + suffix for name in ('LICENSES.txt', 'tailcat.wasm', 'wasm_exec.js')
       for suffix in ('', '.gz')}
ROOT = {'index.html', 'manifest.webmanifest', 'third-party-licenses.json', 'favicon.ico',
        'apple-touch-icon.png', 'favicon-16x16.png', 'favicon-32x32.png',
        'icon-192x192.png', 'icon-512x512.png', 't3lite-assets-sw.js'}
PDF = {'jbig2.wasm', 'jbig2_nowasm_fallback.js', 'openjpeg.wasm', 'openjpeg_nowasm_fallback.js',
       'qcms_bg.wasm', 'quickjs-eval.js', 'quickjs-eval.wasm'}
ASSET = re.compile(r'assets/([A-Za-z0-9_][A-Za-z0-9_.-]*)-[A-Za-z0-9_-]{8}\.'
                   r'(?:js|mjs|css|woff2|ttf|pfb|bcmap|otf|png|glb|mp3|wasm)')
PRIVATE = re.compile(r'fixture|(?:^|[._-])(?:env|sqlite3?|db|pem|key|p12|pfx|crt|credentials?|'
                     r'identity|private|config|secrets?|tokens?|passwords?|database)(?:$|[._-])', re.I)
SENSITIVE = re.compile(rb'\ASQLite format 3\x00|-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY-----|'
                       rb'\b(?:gh[pousr]_|github_pat_|sk_live_|sk-proj-|pk_live_)[\w-]{20,}|'
                       rb'(?im:^\s*(?:export\s+)?(?:T3CODE_|VITE_|TAILCAT_|TS_AUTHKEY)[A-Z_0-9]*=\S+)|'
                       rb'''(?i:["'](?:privateKey|environmentId|accessToken|refreshToken|apiKey|clientSecret|pairingToken)["']\s*:\s*["'][^"']{8,}["'])|'''
                       rb'(?i:https?://[^/\s"\']+:[^/\s"\']+@|[?&](?:pairingToken|access_token|token)=[\w.-]{16,})')
TARGETS = {f'{system}-{arch}' for system in ('linux', 'darwin') for arch in ('amd64', 'arm64')}
LAUNCH = b'''#!/bin/sh
set -eu
umask 077
unset T3CODE_GUEST_PUBLIC_URL T3LITE_RTC_ASSETS T3LITE_RTC_STUN T3LITE_TRANSPORT_DEBUG
here=$(CDPATH= cd -P "$(dirname "$0")" && pwd)
data=$(dirname "$(dirname "$here")")/data
[ -d "$data" ] && [ ! -L "$data" ] || exit 1
[ "$#" -eq 0 ] || { [ "$#" -eq 1 ] && [ "$1" = --json ]; } || exit 2
exec "$here/t3lite" server --base-dir "$data" --web-root "$here/web" --host 127.0.0.1 --port 0 "$@"
'''


def require(condition, message):
    if not condition:
        raise ValueError(message)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def check_path(path):
    require('..' not in path.parts and not any(p.is_symlink() for p in (path, *path.parents)),
            f'unsafe path: {path}')


def regular(path):
    check_path(path)
    info = path.lstat()
    require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1, f'expected regular private file: {path}')
    return path.read_bytes()


def web_name(name):
    if name in ROOT or re.fullmatch(r'assets/LICENSE_LIBERATION-[A-Za-z0-9_-]{8}', name):
        return True
    if re.fullmatch(r'assets/pdfjs-\d+\.\d+\.\d+/[^/]+', name):
        return name.split('/')[-1] in PDF
    match = ASSET.fullmatch(name)
    if not match or '..' in name:
        return False
    stem = match[1]
    # Refuse stale full-Web inputs rather than stripping assets referenced by live chunks.
    if name.endswith('.glb') or stem in {
        'docx_edit_bg', 'docx_parse_bg', 'docx_layout_bg', 'pptx_wasm_bg', 'xlsx_wasm_bg',
        'NotoSerifSC-Regular', 'NotoSansSC-Regular', 'NotoSansTC-Regular',
        'NotoSansJP-Regular', 'NotoSansKR-Regular',
    }:
        return False
    return stem in ('ssh-config', '_chat.settings.secrets') or not PRIVATE.search(stem)


def collect(root, build=False):
    check_path(root)
    result = {}

    def visit(folder):
        for path in sorted(folder.iterdir()):
            name = path.relative_to(root).as_posix()
            require(not path.is_symlink(), f'symlink: {name}')
            if path.is_dir():
                allowed = name == 'rtc' if build else re.fullmatch(r'assets(?:/pdfjs-\d+\.\d+\.\d+)?|\.vite|\.well-known', name)
                require(allowed, f'unexpected directory: {name}')
                visit(path)
                continue
            excluded = {'.vite/manifest.json', '.well-known/assetlinks.json',
                        '.well-known/apple-app-site-association.json'}
            if not build and (name in excluded or (name.endswith(('.js.map', '.mjs.map', '.css.map'))
                                                      and web_name(name[:-4]))):
                require(path.is_file() and path.stat().st_nlink == 1, 'unsafe Web metadata')
                continue  # never distribute source maps, build metadata or site associations
            require(name in RTC | {'build.json', 't3lite'} if build else web_name(name),
                    f'unexpected input: {name}')
            result[name] = regular(path)
    visit(root)
    return result


def go_target(path):
    metadata = subprocess.check_output(['go', 'version', '-m', str(path.absolute())], text=True,
                                       env={**os.environ, 'GOTOOLCHAIN': 'local', 'GOPROXY': 'off'})
    lines = metadata.splitlines()
    settings = dict(line.split('\t', 2)[2].split('=', 1) for line in lines
                    if line.startswith('\tbuild\t') and '=' in line)
    require(lines[0].endswith(': go1.27.4') and '\tpath\tt3lite.local/server/cmd/t3lite' in lines
            and settings.get('-tags') == 'tailcatrtc' and settings.get('-trimpath') == 'true',
            'expected formal tailcatrtc worker')
    return settings.get('GOOS', '') + '-' + settings.get('GOARCH', '')


def installer():
    if Path(__file__).name == '__main__.py':
        with zipfile.ZipFile(sys.argv[0]) as archive:
            return archive.read('__main__.py')
    return regular(Path(__file__))


def manifest(files, version, target):
    require(isinstance(version, str) and re.fullmatch(r'[0-9]+(?:\.[0-9]+){0,3}(?:-[A-Za-z0-9-]+)?', version)
            and len(version) <= 64 and target in TARGETS, 'invalid version or target')
    required = {'__main__.py', 't3lite', 'start', 'web/index.html'} | {'web/' + name for name in RTC}
    require(files.keys() >= required and files['start'] == LAUNCH and files['__main__.py'] == installer(),
            'incomplete bundle or different installer')
    require(len({name.lower() for name in files}) == len(files), 'case collision')
    for name, content in files.items():
        require(name in required or (name.startswith('web/') and web_name(name[4:])), f'unexpected file: {name}')
        require(content, f'empty file: {name}')
        if name.startswith('web/') and not name.startswith('web/rtc/'):
            require(not SENSITIVE.search(content), f'sensitive content: {name}')
    for name in RTC:
        if name.endswith('.gz'):
            plain = files['web/' + name[:-3]]
            with gzip.GzipFile(fileobj=io.BytesIO(files['web/' + name])) as stream:
                require(stream.read(len(plain) + 1) == plain, 'RTC gzip mismatch')
    refs = re.findall(rb'(?:src|href)=["\']/?(assets/[^"\']+)["\']', files['web/index.html'])
    require(any(ref.endswith(b'.js') for ref in refs) and all('web/' + ref.decode() in files for ref in refs),
            'missing Web entry assets')
    entries = {name: {'sha256': sha(data), 'size': len(data)} for name, data in files.items()}
    return (json.dumps(dict(format=1, version=version, target=target, files=entries),
                       sort_keys=True, separators=(',', ':')) + '\n').encode()


def check_sizes(sizes):
    require(len(sizes) <= 16384 and max(sizes, default=0) <= 128 << 20
            and sum(sizes) <= 512 << 20, 'bundle exceeds unpacked size limits')


def pack(build, web, version, output, *, compress=False):
    check_path(output)
    source = collect(build, build=True)
    pin = Path(__file__).resolve().parents[1] / 'tailcatrtc' / 'manifest.json'
    report = source.pop('build.json')
    expected = dict(go='go1.27.4', fixture=False, manifest=sha(regular(pin)),
                    sha256={name: sha(source[name]) for name in sorted(source)})
    require(source.keys() == RTC | {'t3lite'} and report == (json.dumps(expected, indent=2) + '\n').encode(),
            'formal build manifest mismatch')
    with tempfile.TemporaryDirectory() as temp:
        worker = Path(temp) / 't3lite'
        worker.write_bytes(source.pop('t3lite'))
        target = go_target(worker)
        files = {'t3lite': worker.read_bytes(), 'start': LAUNCH, '__main__.py': installer()}
    files.update({'web/' + name: data for name, data in (source | collect(web)).items()})
    files['manifest.json'] = manifest(files, version, target)
    check_sizes([len(data) for data in files.values()])
    with zipfile.ZipFile(output, 'x') as archive:
        for name in sorted(files):
            # The manifest describes installed files. Ship one representation in compact bundles.
            if compress and name == 'web/rtc/tailcat.wasm':
                continue
            entry = zipfile.ZipInfo(name)  # fixed epoch, no host metadata
            if compress and name != '__main__.py' and not name.endswith(('.gz', '.woff2', '.png', '.mp3')):
                entry.compress_type = zipfile.ZIP_DEFLATED
            entry.create_system = 3
            entry.external_attr = (stat.S_IFREG | (0o700 if name in ('start', 't3lite') else 0o600)) << 16
            archive.writestr(entry, files[name])
    return sha(output.read_bytes())


def verify(bundle, digest):
    raw = regular(bundle)
    require(sha(raw) == digest, 'archive digest mismatch')
    files = {}
    with zipfile.ZipFile(io.BytesIO(raw)) as archive:
        check_sizes([entry.file_size for entry in archive.infolist()])
        for entry in archive.infolist():
            name = entry.filename
            require(name == entry.orig_filename and name not in files
                    and entry.compress_type in (zipfile.ZIP_STORED, zipfile.ZIP_DEFLATED)
                    and stat.S_ISREG(entry.external_attr >> 16), 'unsafe ZIP entry')
            files[name] = archive.read(entry)
    record = files.pop('manifest.json')
    info = json.loads(record)
    version, target = info['version'], info['target']
    wasm = 'web/rtc/tailcat.wasm'
    if wasm not in files:
        size = info['files'][wasm]['size']
        require(type(size) is int and size > 0, 'invalid WASM size')
        check_sizes([len(record), size, *(len(data) for data in files.values())])
        with gzip.GzipFile(fileobj=io.BytesIO(files[wasm + '.gz'])) as stream:
            payload = stream.read(size + 1)
        require(len(payload) == size, 'invalid expanded WASM size')
        files[wasm] = payload
    require(record == manifest(files, version, target), 'invalid manifest or file hashes')
    files['manifest.json'] = record
    return version, target, files


def install(version, target, files, *, reuse=False):
    machine = platform.machine().lower()
    arch = {'x86_64': 'amd64', 'aarch64': 'arm64'}.get(machine, machine)
    require(target == f'{sys.platform}-{arch}', 'wrong platform')
    root = Path.home() / '.t3lite'
    releases = root / 'releases'
    for folder in (root, releases, root / 'data'):
        check_path(folder)
        folder.mkdir(mode=0o700, exist_ok=True)
        info = folder.stat()
        require(info.st_uid == os.getuid() and not info.st_mode & 0o077, 'need private user directory')
    final = releases / version
    check_path(final)
    if reuse and final.exists():
        remaining = set(files)
        for path in final.rglob('*'):
            name = path.relative_to(final).as_posix()
            check_path(path)
            if path.is_dir():
                continue
            require(name in remaining and regular(path) == files[name], f'changed release file: {name}')
            remaining.remove(name)
        require(not remaining, 'incomplete installed release')
        return final / 'start'
    require(not final.exists(), 'version already installed')
    with tempfile.TemporaryDirectory(dir=releases) as temp:
        stage = Path(temp)
        for name, data in files.items():
            path = stage / name
            path.parent.mkdir(parents=True, exist_ok=True)
            with path.open('xb') as stream:
                stream.write(data)
            path.chmod(0o700 if name in ('start', 't3lite') else 0o600)
        stage.rename(final)
    return final / 'start'


@contextmanager
def exclusive(path):
    check_path(path)
    with path.open('ab') as handle:
        info = os.fstat(handle.fileno())
        require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1, 'invalid lock file')
        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        yield handle


def backup(root):
    # Match supervisor's stopped SQLite snapshot, including uncheckpointed WALs.
    user = root / 'data/userdata'
    check_path(user)
    if not user.exists():
        return
    names = ['environment-id'] + [db + suffix for db in ('go-state.sqlite', 'statev2.sqlite')
                                  for suffix in ('', '-wal', '-shm', '-journal')]
    with tempfile.TemporaryDirectory(dir=root) as tmp:
        stage = Path(tmp)
        for name in names:
            source = user / name
            check_path(source)
            if source.exists():
                require(source.is_file() and source.stat().st_nlink == 1, 'unsafe backup source')
                shutil.copyfile(source, stage / name)
        if any(stage.iterdir()):
            destination = root / ('backup-' + stage.name)
            stage.rename(destination)
            print(f'SQLite backup: {destination}', file=sys.stderr, flush=True)


def configure_rtc(data, source):
    path = data / 'rtc-web.json'
    check_path(path)
    previous = regular(path) if path.exists() else None
    if source is None:
        return False
    require(source.stat().st_size <= 8192, 'rtc-web.json too large')
    content = regular(source)
    config = json.loads(content)
    require(isinstance(config, dict) and type(config.get('enabled')) is bool
            and config.keys() <= {'enabled', 'derpHost', 'derpPort', 'regionId', 'stun', 'sharedBytesPerSec'},
            'expected rtc-web.json configuration')
    if previous is not None:
        require(json.loads(previous) == config, 'existing rtc-web.json differs; edit it offline')
        return False
    # The Go runtime validates all endpoints and limits before listening.
    with tempfile.TemporaryDirectory(dir=data) as tmp:
        staged = Path(tmp) / path.name
        staged.write_bytes(content)
        staged.chmod(0o600)
        staged.rename(path)
    return True


def health(state):
    match = re.fullmatch(r'http://127\.0\.0\.1:([0-9]{1,5})', state['url'])
    require(match and 0 < int(match[1]) <= 65535, 'invalid loopback listener')
    os.kill(state['pid'], 0)
    for path in ('/api/auth/session', '/'):
        conn = http.client.HTTPConnection('127.0.0.1', int(match[1]), timeout=3)
        try:
            conn.request('GET', path)
            response = conn.getresponse()
            require(response.status == 200, f'health check failed: {path}')
            if path == '/':
                require(response.read(1), 'empty Web response')
            else:
                session = json.loads(response.read(65536))
                require(isinstance(session, dict) and session.get('authenticated') is False
                        and 'auth' in session, 'unexpected session response')
        finally:
            conn.close()
    return json.dumps(dict(state, healthy=True))


def status():
    root = Path.home() / '.t3lite'
    path = root / 'running.json'
    check_path(path)
    require(path.exists(), 'no active deployment')
    try:
        with exclusive(root / 'deploy.lock'):
            raise ValueError('deployment stopped')
    except BlockingIOError:
        print(health(json.loads(regular(path))))


def deploy(bundle, digest, rtc, *, tailcat=False, pairing_file=None, transport_debug=False):
    if pairing_file is not None:
        require(tailcat, '--tailcat-pairing-file requires --tailcat')
        check_path(pairing_file)
        require(pairing_file.is_absolute() and not pairing_file.exists()
                and not pairing_file.is_relative_to(Path.home() / '.t3lite'),
                'choose a new absolute pairing path outside ~/.t3lite')
        parent = pairing_file.parent.stat()
        require(stat.S_ISDIR(parent.st_mode) and parent.st_uid == os.getuid() and not parent.st_mode & 0o077,
                'pairing directory must be private and owned by you')
    version, target, files = verify(bundle, digest)
    start = install(version, target, files, reuse=True)
    del files
    root = start.parents[2]
    data = root / 'data'
    # Keep standalone start restricted to its original arguments. Build the
    # complete deploy command here so no caller-supplied flags reach Go.
    command = [start.parent / 't3lite', 'server', '--base-dir', data, '--web-root', start.parent / 'web',
               '--host', '127.0.0.1', '--port', '0', '--json']
    if tailcat:
        command.append('--tailcat')
    if pairing_file is not None:
        require(not any(p.samefile(root) for p in pairing_file.parents), 'choose a path outside ~/.t3lite')
        command.extend(['--tailcat-pairing-file', pairing_file])
    env = os.environ.copy()
    for key in ('T3CODE_GUEST_PUBLIC_URL', 'T3LITE_RTC_ASSETS', 'T3LITE_RTC_STUN', 'T3LITE_TRANSPORT_DEBUG'):
        env.pop(key, None)
    if transport_debug:
        env['T3LITE_TRANSPORT_DEBUG'] = '1'
    running = root / 'running.json'
    last = root / 'last-version'
    with exclusive(root / 'deploy.lock') as lock:
        check_path(running)
        running.unlink(missing_ok=True)
        supervisor = data / 'supervisor'
        check_path(supervisor)
        supervisor.mkdir(mode=0o700, exist_ok=True)
        # Coordinate with standalone starts as well as other deploy commands.
        with exclusive(supervisor / 'master.lock'):
            check_path(last)
            if not last.exists() or regular(last) != version.encode():
                backup(root)
            created = configure_rtc(data, rtc)
        try:
            with subprocess.Popen(command, env=env, umask=0o077, stdout=subprocess.PIPE,
                                  pass_fds=(lock.fileno(),)) as proc:
                try:
                    require(select.select([proc.stdout], [], [], 30)[0], 'startup timed out')
                    line = proc.stdout.readline(65536)
                    require(line, 'server exited before listening')
                    event = json.loads(line)
                    require(event['event'] == 'listening' and event['pid'] == proc.pid, 'unexpected server event')
                    require(event.get('tailcatEnabled', False) is tailcat, 'unexpected Tailcat startup state')
                    state = dict(pid=proc.pid, version=version, url=event['url'])
                    with tempfile.TemporaryDirectory(dir=root) as tmp:
                        staged = Path(tmp) / running.name
                        staged.write_text(json.dumps(state))
                        report = health(state)
                        staged.replace(running)
                        marker = Path(tmp) / last.name
                        marker.write_text(version)
                        marker.replace(last)
                    created = False
                    print(report, flush=True)
                    require(proc.wait() == 0, 'server exited unexpectedly')
                finally:
                    if proc.poll() is None:
                        proc.terminate()
                        try:
                            proc.wait(timeout=10)
                        except subprocess.TimeoutExpired:
                            proc.kill()
        finally:
            running.unlink(missing_ok=True)
            if created:
                (data / 'rtc-web.json').unlink()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='command', required=True)
    embedded = Path(__file__).name == '__main__.py'
    if not embedded:
        create = commands.add_parser('pack')
        create.add_argument('build', type=Path)
        create.add_argument('web', type=Path)
        create.add_argument('version')
        create.add_argument('output', type=Path)
        create.add_argument('--compress', action='store_true', help='deflate large executable and Web payloads')
    commands.add_parser('status', help='probe the foreground deployment')
    for action in ('verify', 'install', 'deploy'):
        command = commands.add_parser(action, allow_abbrev=False)
        if action == 'deploy':
            command.add_argument('--tailcat', action='store_true', help='enable native mobile Tailcat via DERP')
            command.add_argument('--tailcat-pairing-file', type=Path,
                                 help='with --tailcat, create a new file in a private directory')
            command.add_argument('--transport-debug', action='store_true', help='enable transport diagnostics')
            command.add_argument('--rtc-web', type=Path, help='initialize private rtc-web.json from this file')
        if embedded:
            command.set_defaults(bundle=Path(sys.argv[0]))
        else:
            command.add_argument('bundle', type=Path)
        command.add_argument('sha256')
    args = parser.parse_args()
    if args.command == 'status':
        status()
    elif args.command == 'deploy':
        os.umask(0o077)
        signal.signal(signal.SIGTERM, signal.default_int_handler)
        signal.signal(signal.SIGHUP, signal.default_int_handler)
        deploy(args.bundle, args.sha256, args.rtc_web, tailcat=args.tailcat,
               pairing_file=args.tailcat_pairing_file, transport_debug=args.transport_debug)
    elif args.command == 'pack':
        print(pack(args.build, args.web, args.version, args.output, compress=args.compress))
    else:
        version, target, files = verify(args.bundle, args.sha256)
        print(install(version, target, files) if args.command == 'install' else f'{version} {target} OK')


if __name__ == '__main__':
    try:
        main()
    except KeyboardInterrupt:
        sys.exit(130)
    except BlockingIOError:
        sys.exit('t3lite-dist: deployment busy; stop the active server first')
    except (ValueError, OSError, TypeError, KeyError, http.client.HTTPException, zipfile.BadZipFile, subprocess.CalledProcessError) as exc:
        sys.exit(f't3lite-dist: {exc}')
