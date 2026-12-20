"""Verify what is included in a local notice archive without a module download."""
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
import zipfile

import inventory


class NoticeTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.dep = self.root / 'dependency'
        for folder in ('used/pkg', 'unused'):
            (self.dep / folder).mkdir(parents=True)
        for file in ('LICENSE', 'PATENTS', 'used/NOTICE', 'used/pkg/LICENSE.md',
                     'used/pkg/license.go', 'unused/LICENSE'):
            (self.dep / file).write_text(file)
        go = patch.object(inventory, 'go', self.fake_go)
        go.start()
        self.addCleanup(go.stop)

    def fake_go(self, cwd, *args):
        if args == ('list', '-m'):
            return 'example.org/core'
        if args[:2] == ('list', '-mod=readonly'):
            return json.dumps(dict(Dir=str(self.dep / 'used/pkg'),
                                   Module=dict(Path='example.org/dep', Version='v1.0.0',
                                               Dir=str(self.dep))))
        if args == ('env', 'GOROOT'):
            return str(self.dep)
        return 'go test' if args == ('version',) else '{}'

    def test_import_ancestors_and_all_components(self):
        output = self.root / 'result.zip'
        inventory.collect(output)
        with zipfile.ZipFile(output) as bundle:
            mod, = json.loads(bundle.read('inventory.json'))['modules']
            self.assertEqual(mod['components'], sorted(inventory.IMPORTS))
            self.assertEqual(set(mod['notice_file_sha256']),
                             {'LICENSE', 'PATENTS', 'used/NOTICE', 'used/pkg/LICENSE.md'})
            self.assertEqual(bundle.read('modules/example.org/dep@v1.0.0/used/NOTICE'),
                             b'used/NOTICE')
            for name in ('go/LICENSE', 'NOTICE', 'xray/NOTICE', 'singbox/NOTICE'):
                self.assertIn(name, bundle.namelist())

    def test_nested_notice_does_not_replace_module_license(self):
        (self.dep / 'LICENSE').unlink()
        output = self.root / 'result.zip'
        output.write_bytes(b'previous')
        with self.assertRaisesRegex(ValueError, 'no module license'):
            inventory.collect(output)
        self.assertEqual(output.read_bytes(), b'previous')
