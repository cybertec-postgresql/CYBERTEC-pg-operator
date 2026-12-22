'''Flask-OAuthlib imports three helpers which werkzeug removed in version 3. Import this module before flask_oauthlib.'''

from urllib.parse import parse_qsl, quote, urlencode

import werkzeug.urls
from werkzeug.datastructures import MultiDict


def url_quote(string, charset='utf-8', errors='strict', safe='/:'):
    return quote(string, safe=safe, encoding=charset, errors=errors)


def url_encode(obj, charset='utf-8'):
    items = obj.items() if hasattr(obj, 'items') else obj
    return urlencode([(k, v) for k, v in items if v is not None], doseq=True, encoding=charset)


def url_decode(s, charset='utf-8', errors='replace'):
    if isinstance(s, bytes):
        s = s.decode(charset, errors)
    return MultiDict(parse_qsl(s, keep_blank_values=True, encoding=charset, errors=errors))


for helper in (url_quote, url_encode, url_decode):
    if not hasattr(werkzeug.urls, helper.__name__):
        setattr(werkzeug.urls, helper.__name__, helper)
