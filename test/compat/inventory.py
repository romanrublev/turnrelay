"""List external Go modules used by the four production imports on this platform."""
from collections import defaultdict
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess

ROOT = Path(__file__).resolve().parents[2]
IMPORTS = {'core': ('.', '.'), 'exit': ('.', './exit'),
           'xray': ('xray', '.'), 'singbox': ('singbox', '.')}
NOTICE = re.compile(r'^(licen[cs]e|copying|notice|copyright|unlicense)($|[.-])', re.I)


def go(cwd, *args):
    return subprocess.check_output(['go', *args], cwd=ROOT / cwd,
                                   env=dict(os.environ, GOWORK='off'), text=True).strip()


def inventory():
    root = go('.', 'list', '-m')
    modules = defaultdict(set)
    locations = {}
    for component, (cwd, package) in IMPORTS.items():
        listing = go(cwd, 'list', '-mod=readonly', '-deps', '-json=Module', package)
        decoder = json.JSONDecoder()
        while listing:
            item, end = decoder.raw_decode(listing)
            listing = listing[end:].lstrip()
            mod = item.get('Module')
            if not mod:
                continue
            if mod.get('Main') or mod['Path'] == root:
                continue
            selected = mod.get('Replace', mod)
            if not selected.get('Version'):
                raise ValueError(f"unversioned external dependency of {component}")
            key = selected['Path'], selected['Version']
            modules[key].add(component)
            locations[key] = Path(selected['Dir'])
    for key in sorted(modules):
        files = {f.name: hashlib.sha256(f.read_bytes()).hexdigest()
                 for f in sorted(locations[key].iterdir()) if f.is_file() and NOTICE.match(f.name)}
        yield dict(module=key[0], version=key[1], components=sorted(modules[key]),
                   notice_file_sha256=files)


if __name__ == '__main__':
    print(json.dumps(dict(toolchain=go('.', 'version'), modules=list(inventory())), indent=2))
