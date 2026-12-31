"""Release failures must leave application Deployments untouched."""
import argparse
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('deployment', Path(__file__).resolve().parents[2] / 'dev/k8s.py')
deployment = importlib.util.module_from_spec(spec)
spec.loader.exec_module(deployment)


class ReleaseFailureTests(unittest.TestCase):
    def setUp(self):
        self.args = argparse.Namespace(profile='hosted', namespace='scheduler-check', context='kind-test',
            image_prefix='registry.example/scheduler', tag='release-test', network='approved.yaml', trust_secret='')
        self.settings = {'DEPLOYMENT_ENV': 'hosted', 'DB_SSLMODE': 'verify-full', 'REDIS_TLS': 'true',
            'AUTH_PUBLIC_URL': 'https://scheduler.example', 'OIDC_ISSUER_URL': 'https://identity.example'}
        self.items = [deployment.configmap('app-config', self.settings),
            {'kind': 'Deployment', 'metadata': {'name': 'api-service'}}]
        self.migration = {'kind': 'Job', 'metadata': {'name': 'db-migration'}, 'spec': {}}

    def test_invalid_hosted_transport_changes_nothing(self):
        for key, value in [('DB_SSLMODE', 'disable'), ('REDIS_TLS', 'false'),
                           ('AUTH_PUBLIC_URL', 'http://scheduler.example')]:
            with self.subTest(key=key), patch.dict(self.settings, {key: value}), \
                    patch.object(deployment, 'objects', return_value=self.items), \
                    patch.object(deployment, 'apply') as apply, patch.object(deployment, 'kub') as kub:
                with self.assertRaises(RuntimeError):
                    deployment.deploy(self.args)
                apply.assert_not_called()
                kub.assert_not_called()

    def test_failed_migration_never_applies_applications(self):
        def kub(args, *parts, **kwargs):
            if parts[:2] == ('get', 'job'):
                if '--ignore-not-found' in parts:
                    return ''
                return json.dumps({'status': {'conditions': [{'type': 'Failed', 'status': 'True'}]}})
            return ''

        with patch.object(deployment, 'objects', side_effect=[self.items, [self.migration]]), \
                patch.object(deployment, 'kub', side_effect=kub), patch.object(deployment, 'apply') as apply:
            with self.assertRaisesRegex(RuntimeError, 'application rollout stopped'):
                deployment.deploy(self.args)
            applied = [item for call in apply.call_args_list for item in call.args[1]]
            self.assertTrue(any(item['kind'] == 'Job' for item in applied))
            self.assertFalse(any(item['kind'] == 'Deployment' for item in applied))

    def test_bootstrap_handles_empty_context_and_restores_existing_context(self):
        args = argparse.Namespace(context='kind-scheduler-test', cluster='scheduler-test')
        for previous in ['', 'kind-personal']:
            calls = []

            def run(command, **kwargs):
                calls.append(command)
                if command[:3] == ['kubectl', 'config', 'view']:
                    return previous
                if command[:3] == ['kind', 'create', 'cluster']:
                    raise RuntimeError('simulated cluster creation failure')
                return ''

            with self.subTest(previous=previous), tempfile.TemporaryDirectory() as directory, \
                    patch.object(deployment, 'LOCAL', Path(directory)), patch.object(deployment, 'run', side_effect=run):
                with self.assertRaisesRegex(RuntimeError, 'simulated cluster creation failure'):
                    deployment.bootstrap(args)
                restores = [call for call in calls if call[:3] == ['kubectl', 'config', 'use-context']]
                self.assertEqual(restores, [['kubectl', 'config', 'use-context', previous]] if previous else [])


if __name__ == '__main__':
    unittest.main()
