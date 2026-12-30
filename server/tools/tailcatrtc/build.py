"""Reproduce the opt-in Tailcat RTC worker and browser runtime from verified, cached modules.

uv run --offline --no-project python -I tools/tailcatrtc/build.py /new/output
The output is private staging, not the Web root. Only publish its rtc/ subdirectory.
"""
import argparse
import base64
import gzip
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
SERVER = HERE.parents[1]
ENV = {**os.environ, 'GOWORK': 'off', 'GOPROXY': 'off', 'GOTOOLCHAIN': 'local',
       'GOTELEMETRY': 'off', 'GOFLAGS': '', 'GOENV': 'off'}


def go(*args, cwd=SERVER, env=ENV, capture=False):
    result = subprocess.run(['go', *args], cwd=cwd, env=env, check=True, text=True,
                            stdout=subprocess.PIPE if capture else None)
    return result.stdout.strip() if capture else None


def sha(data):
    return hashlib.sha256(data).hexdigest()


def prepare(name, spec, cache, work):
    module, version = spec['module'], spec['version']
    prefix = f'{module}@{version}'
    if f'{module} {version} {spec["goSum"]}' not in (SERVER / 'go.sum').read_text().splitlines():
        raise ValueError(f'{name}: pinned version missing from go.sum')
    if not any(line.split()[:2] == [module, version] for line in (SERVER / 'go.mod').read_text().splitlines()):
        raise ValueError(f'{name}: update the fork for the new upstream before building')
    source, dest = cache / prefix, work / name
    shutil.copytree(source, dest, symlinks=True)
    digest = hashlib.sha256()
    for p in sorted(dest.rglob('*'), key=lambda v: v.as_posix()):
        if p.is_symlink():
            raise ValueError('unexpected symlink in module')
        if p.is_file():
            key = p.relative_to(dest).as_posix()
            digest.update(f'{sha(p.read_bytes())}  {prefix}/{key}\n'.encode())
        p.chmod(p.stat().st_mode | 0o200)
    dest.chmod(0o700)
    if 'h1:' + base64.b64encode(digest.digest()).decode() != spec['goSum']:
        raise ValueError(f'{name}: upstream checksum mismatch')
    patch = (HERE / f'{name}.patch').read_bytes()
    if sha(patch) != spec['patchSHA256']:
        raise ValueError(f'{name}: patch checksum mismatch')
    subprocess.run(['git', 'apply', '--whitespace=error', '-'], cwd=dest, input=patch, check=True)
    for key, expected in spec['sources'].items():
        if sha((dest / key).read_bytes()) != expected:
            raise ValueError(f'{name}: patch output mismatch: {key}')


def wasm(work, out):
    rtc = out / 'rtc'
    rtc.mkdir()
    env = {**ENV, 'GOOS': 'js', 'GOARCH': 'wasm', 'CGO_ENABLED': '0'}
    tags = '-tags=' + (HERE / 'wasm.tags').read_text().strip()
    go('build', '-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags=-s -w', tags,
       '-o', str(rtc / 'tailcat.wasm'), './web', cwd=work / 'tailcat', env=env)
    root = Path(go('env', 'GOROOT', capture=True))
    shutil.copyfile(root / 'lib/wasm/wasm_exec.js', rtc / 'wasm_exec.js')
    deps = go('list', '-deps', '-mod=readonly', tags, '-f',
              '{{if .Module}}{{.Module.Path}}\t{{.Module.Dir}}{{end}}', './web',
              cwd=work / 'tailcat', env=env, capture=True)
    notices = [f'Go runtime\n{(root / "LICENSE").read_text()}']
    for line in sorted(set(deps.splitlines())):
        if not line.strip():
            continue
        module, folder = line.split('\t')
        licenses = [p for p in sorted(Path(folder).iterdir()) if p.is_file() and
                    p.name.upper().startswith(('LICENSE', 'LICENCE', 'NOTICE', 'COPYING'))]
        if not licenses:
            raise ValueError('missing dependency license for ' + module)
        notices.extend(f'{module} / {p.name}\n{p.read_text()}' for p in licenses)
    (rtc / 'LICENSES.txt').write_text('\n\n'.join(notices))
    for file in list(rtc.iterdir()):
        (rtc / (file.name + '.gz')).write_bytes(gzip.compress(file.read_bytes(), compresslevel=6, mtime=0))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('out', type=Path)
    parser.add_argument('--fixture', action='store_true', help='loopback test build; never deploy')
    parser.add_argument('--only', choices=('wasm', 'worker', 'both'), default='both')
    parser.add_argument('--test', action='store_true')
    args = parser.parse_args()
    version = go('env', 'GOVERSION', capture=True)
    if version != 'go1.27.4':
        raise ValueError('use pinned Go 1.27.4 in PATH')
    out = args.out.resolve()
    out.mkdir(mode=0o700, parents=True, exist_ok=False)
    manifest = json.loads((HERE / 'manifest.json').read_text())
    cache = Path(go('env', 'GOMODCACHE', capture=True))
    with tempfile.TemporaryDirectory(prefix='tailcat-rtc-') as temp:
        work = Path(temp)
        for name, spec in manifest.items():
            prepare(name, spec, cache, work)
        if args.only != 'worker':
            wasm(work, out)
        if args.only != 'wasm':
            for file in ('go.mod', 'go.sum'):
                shutil.copyfile(SERVER / file, work / file)
            flag = f'-modfile={work / "go.mod"}'
            go('mod', 'edit', flag,
               f'-replace=github.com/t3tools/t3-tailcat={SERVER.parent / "packages/tailcat"}',
               *(f'-replace={spec["module"]}={work / name}' for name, spec in manifest.items()))
            flags = [flag, '-mod=readonly', '-tags=tailcatrtc' + (',rtcfixture' if args.fixture else '')]
            if args.test:
                go('test', *flags, '-count=1', './internal/rtcpath', './internal/rtc', './internal/assets', './internal/host', './internal/auth', './internal/tailcat', './cmd/t3lite')
            binary = out / ('t3lite-fixture' if args.fixture else 't3lite')
            # -trimpath does not strip absolute local replace paths from Go build info.
            # Keep the module layout stable without modifying the source checkout.
            module = work / 'server'
            module.mkdir(parents=True)
            for name in ('cmd', 'internal'):
                (module / name).symlink_to(SERVER / name, target_is_directory=True)
            (work / 'packages').mkdir()
            (work / 'packages/tailcat').symlink_to(SERVER.parent / 'packages/tailcat', target_is_directory=True)
            for file in ('go.mod', 'go.sum'):
                shutil.copyfile(SERVER / file, module / file)
            go('mod', 'edit', *(f'-replace={spec["module"]}=../{name}' for name, spec in manifest.items()), cwd=module)
            go('build', *flags[1:], '-trimpath', '-buildvcs=false', '-ldflags=-s -w', '-o', str(binary), './cmd/t3lite', cwd=module)
    hashes = {p.relative_to(out).as_posix(): sha(p.read_bytes()) for p in sorted(out.rglob('*')) if p.is_file()}
    (out / 'build.json').write_text(json.dumps(dict(go=version, fixture=args.fixture,
        manifest=sha((HERE / 'manifest.json').read_bytes()), sha256=hashes), indent=2) + '\n')


if __name__ == '__main__':
    main()
