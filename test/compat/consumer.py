"""Exercise the local module boundaries without publishing or using replace in a host."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[2]
CORE = 'github.com/romanrublev/turnrelay'
RELEASE = json.loads((ROOT / 'release/versions.json').read_text())
# Until the new core is published, adapter go.mod files must still resolve
# against a public version. Only temporary manifests use the upcoming pin.
ADAPTER_CORE = RELEASE.pop('adapter_core', RELEASE['core'])
CORE_ONLY = RELEASE.pop('core_only', False)
ADAPTERS = ('xray', 'singbox')


def versions_for(mode):
    if mode == 'candidate':
        return {key: version if CORE_ONLY and key in ADAPTERS else version + '-rc.1'
                for key, version in RELEASE.items()}
    if mode == 'development':
        return dict(core=ADAPTER_CORE, **dict.fromkeys(ADAPTERS, 'v0.0.0'))
    return RELEASE


def prepare_manifest(source, module, manifest, mode, root_version):
    manifest.write_bytes((source / 'go.mod').read_bytes())

    def edit(*args):
        return subprocess.check_output(['go', 'mod', 'edit', *args, str(manifest)],
                                       cwd=source, env=dict(os.environ, GOWORK='off'))

    parsed = json.loads(edit('-json'))
    if parsed['Module']['Path'] != module:
        raise ValueError(f'wrong module path in {source.name}')
    if source != ROOT:
        requirements = {r['Path']: r['Version'] for r in parsed['Require']}
        if requirements.get(CORE) != ADAPTER_CORE:
            raise ValueError(f'{module} must require {CORE}@{ADAPTER_CORE}')
        for rule in parsed.get('Replace') or []:
            if rule['Old'] != {'Path': CORE} or rule['New'] != {'Path': '..'}:
                raise ValueError(f'unexpected replacement in {module}')
        if mode != 'development':
            edit(f'-dropreplace={CORE}', f'-require={CORE}@{root_version}')
            parsed = json.loads(edit('-json'))
    if (source == ROOT or mode != 'development') and parsed.get('Replace'):
        raise ValueError(f'unexpected replacement in {module}')


def module_files(names):
    # Go omits the entire subtree of each nested module from the parent zip.
    nested = tuple(name[:-len('go.mod')] for name in names if name.endswith('/go.mod'))
    return (name for name in names if not name.startswith(nested))


def package(proxy, module, source, versions, mode):
    version = versions['core' if source == ROOT else source.name]
    dest = proxy / module / '@v'
    dest.mkdir(parents=True)
    (dest / 'list').write_text(version + '\n')
    (dest / f'{version}.info').write_text(json.dumps({
        'Version': version, 'Time': '2000-01-01T00:00:00Z',
    }))
    manifest = dest / f'{version}.mod'
    prepare_manifest(source, module, manifest, mode, versions['core'])
    with zipfile.ZipFile(dest / f'{version}.zip', 'w') as archive:
        files = subprocess.check_output(['git', 'ls-files', '-z', '--', '.'], cwd=source)
        for name in module_files(files.decode().split('\0')[:-1]):
            archive.write(manifest if name == 'go.mod' else source / name, f'{module}@{version}/{name}')
        if source != ROOT:
            archive.write(ROOT / 'LICENSE', f'{module}@{version}/LICENSE')


def published_adapter(proxy, module, version):
    # A Core-only rehearsal must use the released zip and its original Core pin.
    # Fetch it outside the checkout with the host's normal cache and sum checks.
    info = json.loads(subprocess.check_output(
        ['go', 'mod', 'download', '-json', f'{module}@{version}'],
        cwd=proxy, env=dict(os.environ, GOWORK='off')))
    dest = proxy / module / '@v'
    dest.mkdir(parents=True)
    for key, ext in [('Info', 'info'), ('GoMod', 'mod'), ('Zip', 'zip')]:
        shutil.copyfile(info[key], dest / f'{version}.{ext}')


def clean_revision():
    def git(*args):
        return subprocess.check_output(['git', *args], cwd=ROOT, text=True).strip()

    if git('status', '--porcelain'):
        raise RuntimeError('stage release manifests from a clean checkout')
    return git('rev-parse', 'HEAD')


def stage_manifests(proxy, revision):
    # Reuse the exact manifests tested by the hosts. Local sums and archives
    # are not authoritative for an eventual public proxy.
    if revision != clean_revision():
        raise RuntimeError('HEAD changed during the release rehearsal')
    parent = ROOT / 'dist' / 'rehearsal'
    parent.mkdir(parents=True, exist_ok=True)
    target = parent / revision
    with tempfile.TemporaryDirectory(dir=parent) as tmp:
        work = Path(tmp)
        modules = {}
        for component, version in RELEASE.items():
            if CORE_ONLY and component in ADAPTERS:
                continue
            prefix = '' if component == 'core' else component + '/'
            module = CORE if not prefix else f'{CORE}/{component}'
            data = (proxy / module / '@v' / f'{version}.mod').read_bytes()
            path = work / prefix / 'go.mod'
            path.parent.mkdir(exist_ok=True)
            path.write_bytes(data)
            modules[module] = dict(tag=prefix + version, manifest=prefix + 'go.mod',
                                   sha256=hashlib.sha256(data).hexdigest())
        (work / 'manifest.json').write_text(json.dumps(
            dict(status='unpublished', revision=revision, modules=modules), indent=2) + '\n')
        if target.exists():
            def contents(directory):
                return {p.relative_to(directory): p.read_bytes()
                        for p in directory.rglob('*') if p.is_file()}

            if contents(work) != contents(target):
                raise RuntimeError(f'different manifests already exist in {target}')
        else:
            work.rename(target)
    print(f'Unpublished local manifests: {target}')


def seed_external_sums(host, source):
    # A fresh module cache otherwise contacts sum.golang.org even with
    # GOPROXY=off. Reuse trusted dependency hashes, never any previous
    # hashes for our own modules, whose local copies are being tested.
    sums = (source / 'go.sum').read_text().splitlines(keepends=True)
    (host / 'go.sum').write_text(''.join(
        line for line in sums if not line.startswith((CORE + ' ', CORE + '/'))))


def prepare_host(host, proxy, component, versions, mode):
    module = CORE if component == 'core' else f'{CORE}/{component}'
    version = versions[component]
    requirements = f'require {module} {version}\n'
    if component in ADAPTERS and CORE_ONLY and mode != 'development':
        published_adapter(proxy, module, version)
        requirements += f'require {CORE} {versions["core"]}\n'
    elif component != 'core':
        package(proxy, module, ROOT / component, versions, mode)
    host.mkdir()
    (host / 'go.mod').write_text(
        f'module example.org/{component}host\n\ngo 1.27.0\n\n{requirements}')
    return module


def check(mode, stage=False):
    versions = versions_for(mode)
    revision = clean_revision() if stage else None
    cache = Path(subprocess.check_output(['go', 'env', 'GOMODCACHE'], text=True).strip())
    upstream = subprocess.check_output(['go', 'env', 'GOPROXY'], text=True).strip()
    with tempfile.TemporaryDirectory() as temp:
        tmp = Path(temp)
        proxy = tmp / 'proxy'
        package(proxy, CORE, ROOT, versions, mode)
        # A separate cache prevents a stale module from hiding a broken checkout.
        env = dict(os.environ, GOWORK='off', GOFLAGS='-modcacherw',
                   GOMODCACHE=str(tmp / 'cache'), GONOSUMDB=CORE, GONOPROXY='none',
                   GOPROXY=f'{proxy.as_uri()},{(cache/"cache/download").as_uri()},{upstream}')
        for component in ('core', *ADAPTERS):
            host = tmp / component
            module = prepare_host(host, proxy, component, versions, mode)
            if upstream == 'off':
                seed_external_sums(host, ROOT if component == 'core' else ROOT / component)
            # Populate the fresh cache from this checkout alone before allowing
            # fallback to the user's cache and upstream for other dependencies.
            expected = {CORE: versions['core'], module: versions[component]}
            subprocess.run(['go', 'mod', 'download', *(f'{k}@{v}' for k, v in expected.items())],
                           env=dict(env, GOPROXY=proxy.as_uri()), cwd=host, check=True)
            packages = [module]
            if component == 'core':
                packages.extend([f'{CORE}/exit', f'{CORE}/provider/...'])
            subprocess.run(['go', 'test', '-mod=mod', '-race', '-count=1', *packages],
                           env=env, cwd=host, check=True)
            for name, want in expected.items():
                selected = json.loads(subprocess.check_output(
                    ['go', 'list', '-m', '-json', name], env=env, cwd=host))
                if selected.get('Replace') or selected.get('Version') != want:
                    raise RuntimeError(f'unexpected module selection for {name}')
                print(f'{name} {want} from temporary proxy')

        if stage:
            stage_manifests(proxy, revision)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument('--candidate', action='store_true')
    modes.add_argument('--release', action='store_true')
    modes.add_argument('--stage', action='store_true', help='save validated release manifests under dist')
    args = parser.parse_args()
    mode = 'release' if args.release or args.stage else 'candidate' if args.candidate else 'development'
    check(mode, args.stage)
