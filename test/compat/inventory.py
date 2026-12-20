"""List production dependencies and collect notices for one Go build target."""
import argparse
from collections import defaultdict
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[2]
IMPORTS = {'core': ('.', '.'), 'exit': ('.', './exit'),
           'xray': ('xray', '.'), 'singbox': ('singbox', '.')}
NOTICE = re.compile(r'^(licen[cs]e|copying|notice|copyright|unlicense|patents|authors)($|[.-])', re.I)


def go(cwd, *args):
    return subprocess.check_output(['go', *args], cwd=ROOT / cwd,
                                   env=dict(os.environ, GOWORK='off'), text=True).strip()


def notice_files(root, directory):
    # Include nested licensing terms on the path to each imported package.
    directory.relative_to(root)
    while True:
        for path in directory.iterdir():
            if (path.is_file() and NOTICE.match(path.name) and path.suffix != '.go'
                    and not path.is_symlink()):
                yield path.relative_to(root).as_posix()
        if directory == root:
            break
        directory = directory.parent


def inventory(bundle=None):
    root = go('.', 'list', '-m')
    modules = defaultdict(set)
    locations = {}
    notices = defaultdict(set)
    for component, (cwd, package) in IMPORTS.items():
        listing = go(cwd, 'list', '-mod=readonly', '-deps', '-json=Module,Dir', package)
        decoder = json.JSONDecoder()
        while listing:
            item, end = decoder.raw_decode(listing)
            listing = listing[end:].lstrip()
            mod = item.get('Module')
            if not mod or mod.get('Main') or mod['Path'] == root:
                continue
            selected = mod.get('Replace', mod)
            if not selected.get('Version'):
                raise ValueError(f"unversioned external dependency of {component}")
            key = selected['Path'], selected['Version']
            modules[key].add(component)
            locations[key] = Path(selected['Dir'])
            notices[key].update(notice_files(locations[key], Path(item['Dir'])))
    for key in sorted(modules):
        hashes = {}
        for name in sorted(notices[key]):
            data = (locations[key] / name).read_bytes()
            hashes[name] = hashlib.sha256(data).hexdigest()
            if bundle is not None:
                bundle.writestr(f'modules/{key[0]}@{key[1]}/{name}', data)
        if bundle is not None and not any('/' not in n and n.lower().startswith(
                ('licen', 'copying', 'unlicense')) for n in hashes):
            raise ValueError(f'no module license found for {key}')
        yield dict(module=key[0], version=key[1], components=sorted(modules[key]),
                   notice_file_sha256=hashes)


def manifest(bundle=None):
    target = go('.', 'env', '-json', 'GOOS', 'GOARCH', 'CGO_ENABLED')
    return json.dumps(dict(toolchain=go('.', 'version'), target=json.loads(target),
                           modules=list(inventory(bundle))), indent=2)


def collect(dest):
    dest.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=dest.parent) as tmp:
        archive = Path(tmp) / 'notices.zip'
        with zipfile.ZipFile(archive, 'w', compression=zipfile.ZIP_DEFLATED) as bundle:
            bundle.writestr('inventory.json', manifest(bundle) + '\n')
            for name in ('LICENSE', 'NOTICE', 'singbox/NOTICE', 'xray/NOTICE',
                         'docs/attribution.md', 'CHANGELOG.md'):
                bundle.write(ROOT / name, name)
            goroot = Path(go('.', 'env', 'GOROOT'))
            for name in ('LICENSE', 'PATENTS'):
                if (goroot / name).is_file():
                    bundle.write(goroot / name, 'go/' + name)
        with zipfile.ZipFile(archive) as check:
            data = json.loads(check.read('inventory.json'))
            if not data['modules'] or check.testzip() is not None:
                raise ValueError('incomplete notice archive')
            for mod in data['modules']:
                prefix = f"modules/{mod['module']}@{mod['version']}/"
                for name, digest in mod['notice_file_sha256'].items():
                    if hashlib.sha256(check.read(prefix + name)).hexdigest() != digest:
                        raise ValueError(f'notice hash mismatch for {prefix}{name}')
        archive.replace(dest)
    print(dest)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--bundle', type=Path, help='write notice texts and inventory to a local ZIP')
    args = parser.parse_args()
    if args.bundle:
        collect(args.bundle)
    else:
        print(manifest())
