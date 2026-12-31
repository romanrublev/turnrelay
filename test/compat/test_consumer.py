"""Regression tests for local release rehearsal. No remote modules required."""
import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import consumer


class ManifestTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        root = patch.object(consumer, 'ROOT', self.root)
        root.start()
        self.addCleanup(root.stop)
        self.core = consumer.CORE
        self.version = consumer.ADAPTER_CORE
        self.adapter = self.root / 'xray'
        self.adapter.mkdir()
        self.original = (f'module {self.core}/xray\n\nrequire {self.core} {self.version}\n\n'
                         f'replace {self.core} => ..\n')
        self.out = self.root / 'out.mod'

    def prepare(self, data, mode='release'):
        source = self.adapter / 'go.mod'
        source.write_text(data)
        consumer.prepare_manifest(self.adapter, self.core + '/xray', self.out, mode,
                                  consumer.versions_for(mode)['core'])
        self.assertEqual(source.read_text(), data)
        return self.out.read_text()

    def test_release_archive_stops_at_nested_go_modules(self):
        names = ['go.mod', 'main.go', 'examples/README.md', 'examples/demo/main.go',
                 'examples/demo/go.mod', 'examples/demo/docs/help.md',
                 'experiments/lab/go.mod', 'experiments/lab/lab_test.go',
                 'xray/go.mod', 'xray/handler.go', 'examples/demo-extra/guide.md']
        self.assertEqual(list(consumer.module_files(names)), [
            'go.mod', 'main.go', 'examples/README.md', 'examples/demo-extra/guide.md'])
        self.assertEqual(list(consumer.module_files(['go.mod', 'main.go'])), ['go.mod', 'main.go'])

    def test_versions_in_copies_only(self):
        self.assertEqual(self.prepare(self.original, 'development'), self.original)
        release = consumer.RELEASE['core']
        for mode, version in [('candidate', release + '-rc.1'), ('release', release)]:
            copy = self.prepare(self.original, mode)
            self.assertIn(f'require {self.core} {version}\n', copy)
            self.assertNotIn('replace', copy)

    def test_upcoming_release_without_development_replace(self):
        manifest = self.original.split('replace')[0]
        with patch.dict(consumer.RELEASE, core='v1.99.0'):
            self.assertEqual(consumer.versions_for('development')['core'], self.version)
            self.assertEqual(self.prepare(manifest, 'development'), manifest)
            for mode, suffix in [('candidate', '-rc.1'), ('release', '')]:
                actual = self.prepare(manifest, mode)
                self.assertIn(f'require {self.core} v1.99.0{suffix}\n', actual)
                self.assertNotIn('replace', actual)
                self.assertEqual(set(consumer.versions_for(mode)), {'core', 'xray', 'singbox'})

    def test_offline_host_reuses_only_external_hashes(self):
        external = 'example.org/dependency v1.2.3 h1:checksum\n'
        source = self.adapter / 'go.sum'
        source.write_text(f'{self.core} v1.1.0 h1:published\n'
                          f'{self.core}/xray v0.2.0/go.mod h1:published\n' + external)
        consumer.seed_external_sums(self.root, self.adapter)
        self.assertEqual((self.root / 'go.sum').read_text(), external)
        self.assertIn('published', source.read_text())

    @patch.object(consumer, 'CORE_ONLY', True)
    def test_core_patch_keeps_published_adapter_versions(self):
        versions = consumer.versions_for('candidate')
        self.assertEqual(versions['core'], consumer.RELEASE['core'] + '-rc.1')
        for component in consumer.ADAPTERS:
            self.assertEqual(versions[component], consumer.RELEASE[component])
            self.assertEqual(consumer.versions_for('development')[component], 'v0.0.0')

    @patch.object(consumer, 'CORE_ONLY', True)
    def test_patch_host_selects_core_without_repacking_the_adapter(self):
        versions = consumer.versions_for('candidate')
        version = versions['xray']
        proxy = self.root / 'proxy'
        proxy.mkdir()
        published = {}
        for key, data in [('GoMod', self.original.split('replace')[0]),
                          ('Info', 'published metadata'), ('Zip', 'published archive')]:
            path = self.root / key
            path.write_text(data)
            published[key] = str(path)
        host = self.root / 'host'
        with patch.object(consumer.subprocess, 'check_output', return_value=json.dumps(published)):
            consumer.prepare_host(host, proxy, 'xray', versions, 'candidate')
        module = self.core + '/xray'
        files = proxy / module / '@v'
        self.assertEqual((files / f'{version}.zip').read_text(), 'published archive')
        self.assertEqual((files / f'{version}.mod').read_bytes(), Path(published['GoMod']).read_bytes())
        manifest = (host / 'go.mod').read_text()
        self.assertIn(f'require {module} {version}\n', manifest)
        self.assertIn(f'require {self.core} {versions["core"]}\n', manifest)
        self.assertNotIn('replace', manifest)

    @patch.object(consumer, 'CORE_ONLY', True)
    @patch.object(consumer, 'clean_revision', return_value='abc')
    def test_core_patch_only_stages_the_root(self, revision):
        proxy = self.root / 'proxy'
        root = proxy / self.core / '@v'
        root.mkdir(parents=True)
        (root / f"{consumer.RELEASE['core']}.mod").write_bytes(b'core')
        consumer.stage_manifests(proxy, 'abc')
        out = self.root / 'dist/rehearsal/abc'
        index = json.loads((out / 'manifest.json').read_text())
        self.assertEqual(set(index['modules']), {self.core})
        self.assertEqual({p.name for p in out.iterdir()}, {'go.mod', 'manifest.json'})

    def test_reject_manifest_drift(self):
        for old, new in [('/xray', '/wrong'), (self.version, 'v0.0.0'), ('..', '../wrong')]:
            with self.subTest(old=old), self.assertRaises(ValueError):
                self.prepare(self.original.replace(old, new))

    @patch.object(consumer, 'CORE_ONLY', False)
    @patch.object(consumer, 'clean_revision', return_value='abc')
    def test_stage_validated_bytes(self, revision):
        proxy = self.root / 'proxy'
        for component, version in consumer.RELEASE.items():
            suffix = '' if component == 'core' else '/' + component
            directory = proxy / (self.core + suffix) / '@v'
            directory.mkdir(parents=True)
            (directory / f'{version}.mod').write_text(component)
        with self.assertRaises(RuntimeError):
            consumer.stage_manifests(proxy, 'stale')
        consumer.stage_manifests(proxy, 'abc')
        consumer.stage_manifests(proxy, 'abc')
        out = self.root / 'dist/rehearsal/abc'
        index = json.loads((out / 'manifest.json').read_text())
        self.assertEqual(index['status'], 'unpublished')
        self.assertEqual({m['tag'] for m in index['modules'].values()},
                         {consumer.RELEASE['core'], 'xray/' + consumer.RELEASE['xray'],
                          'singbox/' + consumer.RELEASE['singbox']})
        for module in index['modules'].values():
            data = (out / module['manifest']).read_bytes()
            self.assertEqual(module['sha256'], hashlib.sha256(data).hexdigest())
        (out / 'go.mod').write_text('changed')
        with self.assertRaises(RuntimeError):
            consumer.stage_manifests(proxy, 'abc')
