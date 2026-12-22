import pytest
from click.testing import CliRunner

from operator_ui import main, spiloutils


@pytest.fixture
def client(monkeypatch):
    monkeypatch.setattr(main, 'TARGET_NAMESPACE', '*')
    monkeypatch.setenv('TEAMS', '["acid"]')
    monkeypatch.setattr(main, 'SUPERUSER_TEAM', 'acid')
    main.app.secret_key = 'test'
    return main.app.test_client()


@pytest.fixture
def stored(monkeypatch):
    '''The cluster in Kubernetes. "applied" has the last change.'''
    state = {
        'cluster': {'metadata': {}, 'spec': {'teamId': 'acid', 'enableMasterLoadBalancer': False}},
        'result': True,
    }

    def apply(cluster, namespace, name, definition):
        state['applied'] = definition
        return state['result']

    monkeypatch.setattr(main, 'read_postgresql', lambda *_: state['cluster'])
    monkeypatch.setattr(main, 'apply_postgresql', apply)
    monkeypatch.setattr(main, 'remove_postgresql', lambda *_: state['result'])
    return state


@pytest.fixture
def operator(monkeypatch):
    '''Collects the URLs of the requests to the operator'''
    urls = []

    class Response:
        def raise_for_status(self):
            pass

        def json(self):
            return []

    def get(url, **_):
        urls.append(url)
        return Response()

    monkeypatch.setattr(main.requests, 'get', get)
    return urls


@pytest.mark.parametrize('path', [
    '/operator/clusters/../config/logs',
    '/operator/clusters/%2e%2e/config/logs',
    '/operator/clusters/ns/c1%3Fx/logs',
    '/operator/clusters/ns/c1%23/logs',
    '/operator/clusters/NS/c1/logs',
    '/operator/workers/../queue',
    '/operator/workers/1%3Fx/logs',
    '/operator/workers/all/queue',
    '/postgresqls/ns/%2e%2e',
])
def test_crafted_segments_are_refused(client, operator, path):
    assert client.get(path).status_code in (400, 404)
    assert operator == []


def test_valid_segments(client, operator):
    assert client.get('/operator/clusters/my-ns/c1/logs').status_code == 200
    assert client.get('/operator/workers/3/logs').status_code == 200
    assert client.get('/operator/workers/3/queue').status_code == 200
    assert [url.split('/', 3)[3] for url in operator] == [
        'clusters/my-ns/c1/logs/', 'workers/3/logs', 'workers/3/queue',
    ]


def test_save_result(client, stored):
    assert client.post('/postgresqls/ns/c1', json={'spec': {}}).status_code == 200
    stored['result'] = False
    response = client.post('/postgresqls/ns/c1', json={'spec': {}})
    assert response.status_code == 500
    assert response.get_json()['error']


def test_delete_result(client, stored):
    assert client.delete('/postgresqls/ns/c1').status_code == 200
    stored['result'] = False
    assert client.delete('/postgresqls/ns/c1').status_code == 500


@pytest.mark.parametrize('before, sent, after', [
    ({'enableConnectionPooler': False}, {'enableConnectionPooler': False}, {'enableConnectionPooler': False}),
    ({'enableConnectionPooler': True}, {'enableConnectionPooler': False}, {'enableConnectionPooler': False}),
    ({'enableConnectionPooler': False}, {'enableConnectionPooler': True}, {'enableConnectionPooler': True}),
    ({'enableConnectionPooler': False}, {}, {}),  # the user removed the key
    ({}, {'enableConnectionPooler': False}, {}),  # the form shows false for a missing key
])
def test_false_flags_are_kept(client, stored, before, sent, after):
    stored['cluster'] = {'metadata': {}, 'spec': {'teamId': 'acid', **before}}
    assert client.post('/postgresqls/ns/c1', json={'spec': sent}).status_code == 200
    assert stored['applied']['spec'] == {'teamId': 'acid', **after}


def test_namespaces(client, monkeypatch):
    monkeypatch.setattr(main, 'read_namespaces', lambda _: {'items': [{'metadata': {'name': 'a'}}]})
    response = client.get('/namespaces')
    assert response.status_code == 200
    assert response.get_json() == ['a']


@pytest.mark.parametrize('authorize_url, args, starts', [
    (None, [], True),
    ('https://example.com', [], False),
    ('https://example.com', ['--secret-key', ''], False),
    ('https://example.com', ['--secret-key', 'random'], True),
])
def test_session_key(monkeypatch, authorize_url, args, starts):
    class Started(Exception):
        pass

    def init_cluster():
        raise Started

    monkeypatch.delenv('SECRET_KEY', raising=False)
    monkeypatch.setattr(main, 'AUTHORIZE_URL', authorize_url)
    monkeypatch.setattr(main, 'init_cluster', init_cluster)
    result = CliRunner().invoke(main.main, args)
    assert isinstance(result.exception, Started) == starts
    assert ('SECRET_KEY' in result.output) != starts


def test_backups_of_all_supported_versions():
    for version in range(13, 19):
        assert f'{version}/' in spiloutils.BACKUP_VERSION_PREFIXES
