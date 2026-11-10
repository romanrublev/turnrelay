"""Exercise the local module boundaries without publishing or using replace in a host."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[2]
CORE = 'github.com/romanrublev/turnrelay'
VERSION = 'v0.0.0'


def package(proxy, module, source):
    dest = proxy / module / '@v'
    dest.mkdir(parents=True)
    (dest / 'list').write_text(VERSION + '\n')
    (dest / f'{VERSION}.info').write_text(json.dumps({
        'Version': VERSION, 'Time': '2000-01-01T00:00:00Z',
    }))
    (dest / f'{VERSION}.mod').write_bytes((source / 'go.mod').read_bytes())
    with zipfile.ZipFile(dest / f'{VERSION}.zip', 'w') as archive:
        files = subprocess.check_output(['git', 'ls-files', '-z', '--', '.'], cwd=source)
        for name in files.decode().split('\0'):
            if not name or (source == ROOT and name.split('/')[0] in ('singbox', 'xray')):
                continue
            archive.write(source / name, f'{module}@{VERSION}/{name}')
        if source != ROOT:
            archive.write(ROOT / 'LICENSE', f'{module}@{VERSION}/LICENSE')


def check():
    cache = Path(subprocess.check_output(['go', 'env', 'GOMODCACHE'], text=True).strip())
    upstream = subprocess.check_output(['go', 'env', 'GOPROXY'], text=True).strip()
    with tempfile.TemporaryDirectory() as temp:
        tmp = Path(temp)
        proxy = tmp / 'proxy'
        package(proxy, CORE, ROOT)
        # A separate cache prevents a stale v0.0.0 from hiding a broken checkout.
        env = dict(os.environ, GOWORK='off', GOFLAGS='-modcacherw',
                   GOMODCACHE=str(tmp / 'cache'), GONOSUMDB=CORE,
                   GOPROXY=f'{proxy.as_uri()},{(cache/"cache/download").as_uri()},{upstream}')
        for adapter in ('xray', 'singbox'):
            module = f'{CORE}/{adapter}'
            package(proxy, module, ROOT / adapter)
            host = tmp / adapter
            host.mkdir()
            (host / 'go.mod').write_text(
                f'module example.org/{adapter}host\n\ngo 1.27.0\n\nrequire {module} {VERSION}\n')
            subprocess.run(['go', 'test', '-mod=mod', '-race', '-count=1', module],
                           env=env, cwd=host, check=True)


if __name__ == '__main__':
    check()
