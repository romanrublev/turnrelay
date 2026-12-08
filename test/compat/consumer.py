"""Exercise the local module boundaries without publishing or using replace in a host."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[2]
CORE = 'github.com/romanrublev/turnrelay'
# Local file-proxy versions only. These names do not create tags.
CANDIDATES = {'': 'v1.0.0-rc.1', 'singbox': 'v1.0.0-rc.1', 'xray': 'v0.1.0-rc.1'}


def package(proxy, module, source, version, candidate):
    dest = proxy / module / '@v'
    dest.mkdir(parents=True)
    (dest / 'list').write_text(version + '\n')
    (dest / f'{version}.info').write_text(json.dumps({
        'Version': version, 'Time': '2000-01-01T00:00:00Z',
    }))
    manifest = dest / f'{version}.mod'
    manifest.write_bytes((source / 'go.mod').read_bytes())
    if candidate and source != ROOT:
        # Only the temporary manifest changes. Keep the .mod and zip identical.
        subprocess.run(['go', 'mod', 'edit', f'-dropreplace={CORE}',
                        f'-require={CORE}@{CANDIDATES[""]}', str(manifest)],
                       cwd=source, check=True, env=dict(os.environ, GOWORK='off'))
        parsed = json.loads(subprocess.check_output(
            ['go', 'mod', 'edit', '-json', str(manifest)], cwd=source))
        if parsed.get('Replace'):
            raise RuntimeError(f'unexpected replacement in {module}')
    with zipfile.ZipFile(dest / f'{version}.zip', 'w') as archive:
        files = subprocess.check_output(['git', 'ls-files', '-z', '--', '.'], cwd=source)
        for name in files.decode().split('\0'):
            if not name or (source == ROOT and name.split('/')[0] in ('singbox', 'xray')):
                continue
            archive.write(manifest if name == 'go.mod' else source / name, f'{module}@{version}/{name}')
        if source != ROOT:
            archive.write(ROOT / 'LICENSE', f'{module}@{version}/LICENSE')


def check(candidate):
    versions = CANDIDATES if candidate else dict.fromkeys(CANDIDATES, 'v0.0.0')
    cache = Path(subprocess.check_output(['go', 'env', 'GOMODCACHE'], text=True).strip())
    upstream = subprocess.check_output(['go', 'env', 'GOPROXY'], text=True).strip()
    with tempfile.TemporaryDirectory() as temp:
        tmp = Path(temp)
        proxy = tmp / 'proxy'
        package(proxy, CORE, ROOT, versions[''], candidate)
        # A separate cache prevents a stale v0.0.0 from hiding a broken checkout.
        env = dict(os.environ, GOWORK='off', GOFLAGS='-modcacherw',
                   GOMODCACHE=str(tmp / 'cache'), GONOSUMDB=CORE, GONOPROXY='none',
                   GOPROXY=f'{proxy.as_uri()},{(cache/"cache/download").as_uri()},{upstream}')
        for adapter in ('xray', 'singbox'):
            module = f'{CORE}/{adapter}'
            version = versions[adapter]
            package(proxy, module, ROOT / adapter, version, candidate)
            host = tmp / adapter
            host.mkdir()
            (host / 'go.mod').write_text(
                f'module example.org/{adapter}host\n\ngo 1.27.0\n\nrequire {module} {version}\n')
            # Populate the fresh cache from this checkout alone before allowing
            # fallback to the user's cache and upstream for other dependencies.
            subprocess.run(['go', 'mod', 'download', f'{CORE}@{versions[""]}', f'{module}@{version}'],
                           env=dict(env, GOPROXY=proxy.as_uri()), cwd=host, check=True)
            subprocess.run(['go', 'test', '-mod=mod', '-race', '-count=1', module],
                           env=env, cwd=host, check=True)
            for name, want in ((CORE, versions['']), (module, version)):
                selected = json.loads(subprocess.check_output(
                    ['go', 'list', '-m', '-json', name], env=env, cwd=host))
                if selected.get('Replace') or selected.get('Version') != want:
                    raise RuntimeError(f'unexpected module selection for {name}')
                print(f'{name} {want} from temporary proxy')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--candidate", action="store_true")
    check(parser.parse_args().candidate)
