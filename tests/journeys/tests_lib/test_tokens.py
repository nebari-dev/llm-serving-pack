"""llm_journeys.tokens: the password grant's shape, its errors, token freshness, and the browser login.

No cluster: a local http.server stands in for the Keycloak token endpoint,
and tests_lib.fakes' browser for Chromium, Keycloak and the SPA.
"""

import base64
import json
import shutil
from datetime import UTC, datetime, timedelta
from pathlib import Path
from urllib.parse import parse_qs

import pytest
from playwright.sync_api import Error as PlaywrightError

from llm_journeys import tokens, usage
from llm_journeys.target import REALM_TOKEN_PATH, Endpoint
from tests_lib.fakes import FakeBrowserContext, FakeBrowserPage, FakeIdentityProvider, http_fake, make_target, nebari_shaped

PASSWORD = "s3cret-pa55word"
NOW = 1_800_000_000.0


def jwt(exp: float, sub: str = "alice") -> str:
    def part(obj):
        return base64.urlsafe_b64encode(json.dumps(obj).encode()).decode().rstrip("=")

    return f"{part({'alg': 'RS256'})}.{part({'sub': sub, 'exp': int(exp)})}.signature"


class Clock:
    def __init__(self, now: float):
        self.now = now

    def __call__(self) -> float:
        return self.now


def minting(*tokens_in_order):
    """A token endpoint that hands out the given tokens, one per request."""
    queue = list(tokens_in_order)
    return lambda request: (200, {"access_token": queue.pop(0), "token_type": "Bearer"})


def test_password_grant_request_shape():
    token = jwt(NOW + 300)
    with http_fake(minting(token)) as (base_url, received):
        grant = tokens.PasswordGrant(Endpoint(base_url, True), "nebari-frontend-spa")
        assert grant.token("alice", PASSWORD) == token
    [request] = received
    assert (request.method, request.path) == ("POST", REALM_TOKEN_PATH)
    assert request.header_values("Content-Type") == ["application/x-www-form-urlencoded"]
    assert parse_qs(request.body.decode(), strict_parsing=True) == {
        "client_id": ["nebari-frontend-spa"],
        "username": ["alice"],
        "password": [PASSWORD],
        "grant_type": ["password"],
    }


@pytest.mark.parametrize(
    "reply",
    [
        (401, {"error": "invalid_grant", "error_description": "Invalid user credentials"}),
        (500, "internal error"),
        (200, {"access_token": ""}),
        (200, {"token_type": "Bearer"}),
        (200, "not json"),
    ],
    ids=["401", "500", "empty-token", "no-token", "not-json"],
)
def test_password_grant_error_raises(reply):
    with http_fake(lambda request: reply) as (base_url, _):
        grant = tokens.PasswordGrant(Endpoint(base_url, True), "nebari-frontend-spa")
        with pytest.raises(tokens.TokenError) as raised:
            grant.token("alice", PASSWORD)
    assert "alice" in str(raised.value)
    assert PASSWORD not in str(raised.value)
    assert PASSWORD not in repr(raised.value)


def test_token_reused_when_fresh():
    clock = Clock(NOW)
    first = jwt(NOW + 300)
    with http_fake(minting(first)) as (base_url, received):
        grant = tokens.PasswordGrant(Endpoint(base_url, True), "spa", clock=clock)
        assert grant.token("alice", PASSWORD) == first
        clock.now = NOW + 239  # 61 s left
        assert grant.token("alice", PASSWORD) == first
    assert len(received) == 1


def test_token_reminted_under_60s():
    clock = Clock(NOW)
    first, second = jwt(NOW + 300), jwt(NOW + 600)
    with http_fake(minting(first, second)) as (base_url, received):
        grant = tokens.PasswordGrant(Endpoint(base_url, True), "spa", clock=clock)
        assert grant.token("alice", PASSWORD) == first
        clock.now = NOW + 241  # 59 s left
        assert grant.token("alice", PASSWORD) == second
    assert len(received) == 2


def test_token_cached_per_user():
    alice, bob = jwt(NOW + 300, "alice"), jwt(NOW + 300, "bob")
    with http_fake(minting(alice, bob)) as (base_url, received):
        grant = tokens.PasswordGrant(Endpoint(base_url, True), "spa", clock=Clock(NOW))
        assert grant.token("alice", PASSWORD) == alice
        assert grant.token("bob", PASSWORD) == bob
        assert grant.token("alice", PASSWORD) == alice
    assert len(received) == 2


def test_seconds_left():
    assert tokens.seconds_left(jwt(NOW + 90), NOW) == 90
    assert tokens.seconds_left(jwt(NOW - 5), NOW) == -5


def test_token_claims_reads_the_payload_unverified():
    assert tokens.token_claims(jwt(NOW + 90, sub="bob")) == {"sub": "bob", "exp": int(NOW + 90)}


@pytest.mark.parametrize("token", ["not-a-jwt", "a.%%%.c", "a." + base64.urlsafe_b64encode(b"[1]").decode() + ".c"])
def test_token_claims_unreadable_raises_without_the_token(token):
    with pytest.raises(tokens.TokenError) as error:
        tokens.token_claims(token)
    assert token not in str(error.value)


def test_token_source_is_password_grant_where_set():
    source = tokens.token_source(make_target(), new_context=lambda: pytest.fail("no browser on kind-dev"))
    assert isinstance(source, tokens.PasswordGrant)


def test_token_source_is_browser_login_without_password_grant():
    """On nebari tokens come from a browser login; no browser context is made until a token is asked for."""
    source = tokens.token_source(nebari_shaped(), new_context=lambda: pytest.fail("no context before use"))
    assert isinstance(source, tokens.BrowserLogin)


# --- BrowserLogin, against tests_lib.fakes' browser -----------------------------

UI = "https://llm-keys.nebari.test"
CONSOLE = "https://usage.nebari.test"


class Contexts:
    """new_context for BrowserLogin: each call makes a FakeBrowserContext and records it."""

    def __init__(self, idp):
        self.idp = idp
        self.made: list[FakeBrowserContext] = []

    def __call__(self):
        context = FakeBrowserContext(self.idp)
        self.made.append(context)
        return context


def browser_login(idp, clock=None):
    contexts = Contexts(idp)
    return tokens.BrowserLogin(Endpoint(UI, True), contexts, clock=clock or Clock(NOW)), contexts


def test_bearer_from_first_api_request():
    """The token is the bearer of the SPA's first /api/ request on the UI host (Q33), nothing earlier or later."""
    first = jwt(NOW + 300)
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD}, [first])
    login, contexts = browser_login(idp)

    assert login.token("alice", PASSWORD) == first
    [context] = contexts.made
    assert context.visited == [f"{UI}/"]
    assert idp.logins == ["alice"]
    [page] = context.pages
    assert page.filled == {"#username": "alice", "#password": PASSWORD}
    assert page.closed


@pytest.mark.parametrize("bearer", [None, "Bearer ", "Basic YWxpY2U6eA=="], ids=["none", "empty", "not-bearer"])
def test_api_request_without_a_bearer_raises(bearer):
    """A failed capture raises; it never returns an empty token."""
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD}, bearer=bearer)
    login, _ = browser_login(idp)

    with pytest.raises(tokens.TokenError, match=rf"alice.*{UI}/api/me"):
        login.token("alice", PASSWORD)


def test_captured_token_with_under_60s_left_raises():
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD}, [jwt(NOW + 59)])
    login, _ = browser_login(idp)

    with pytest.raises(tokens.TokenError, match="59 s"):
        login.token("alice", PASSWORD)


def test_login_not_reaching_ui_raises_with_url():
    """Keycloak refuses the password: the error names the user and the page it stopped on, never the password."""
    idp = FakeIdentityProvider(UI, {"alice": "another-password"}, [jwt(NOW + 300)])
    login, contexts = browser_login(idp)

    with pytest.raises(tokens.TokenError) as raised:
        login.token("alice", PASSWORD)
    message = str(raised.value)
    assert "alice" in message
    assert "https://keycloak.nebari.test/realms/nebari/login-actions/authenticate" in message
    assert "s3ss10n" not in message  # the query (session code) is left out
    assert PASSWORD not in message and PASSWORD not in repr(raised.value)
    assert idp.rejected == ["alice"]  # submitted once, not retried
    assert all(page.closed for page in contexts.made[0].pages)


def test_one_context_per_user_reused():
    clock = Clock(NOW)
    idp = FakeIdentityProvider(
        UI, {"alice": PASSWORD, "bob": PASSWORD}, [jwt(NOW + 300, "alice"), jwt(NOW + 300, "bob"), jwt(NOW + 600)]
    )
    login, contexts = browser_login(idp, clock)

    login.token("alice", PASSWORD)
    login.token("bob", PASSWORD)
    clock.now = NOW + 241
    login.token("alice", PASSWORD)
    console = login.context(CONSOLE, "alice", PASSWORD)

    assert len(contexts.made) == 2
    assert console is contexts.made[0]
    assert idp.logins == ["alice", "bob"]  # the console used alice's session: no second form


def test_reload_recaptures_when_under_60s():
    clock = Clock(NOW)
    first, second = jwt(NOW + 300), jwt(NOW + 600)
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD}, [first, second])
    login, contexts = browser_login(idp, clock)

    assert login.token("alice", PASSWORD) == first
    clock.now = NOW + 239  # 61 s left: cached
    assert login.token("alice", PASSWORD) == first
    clock.now = NOW + 241  # 59 s left: reload and recapture
    assert login.token("alice", PASSWORD) == second

    [context] = contexts.made
    assert context.visited == [f"{UI}/", f"{UI}/"]
    assert idp.logins == ["alice"]  # the reload used the session; no second login


def test_relogin_when_session_ended():
    clock = Clock(NOW)
    first, second = jwt(NOW + 300), jwt(NOW + 900)
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD}, [first, second])
    login, contexts = browser_login(idp, clock)

    assert login.token("alice", PASSWORD) == first
    contexts.made[0].end_session()
    clock.now = NOW + 290
    assert login.token("alice", PASSWORD) == second

    assert len(contexts.made) == 1
    assert idp.logins == ["alice", "alice"]


def test_context_logs_in_at_url():
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD})
    login, contexts = browser_login(idp)

    context = login.context(CONSOLE, "alice", PASSWORD)

    assert context is contexts.made[0]
    assert context.session
    assert idp.logins == ["alice"]
    assert all(page.closed for page in context.pages)
    assert login.context(CONSOLE, "alice", PASSWORD) is context  # reused, signed in already
    assert idp.logins == ["alice"]


def test_context_login_refused_raises_with_url():
    idp = FakeIdentityProvider(UI, {"alice": "another-password"})
    login, _ = browser_login(idp)

    with pytest.raises(tokens.TokenError, match=r"alice.*https://keycloak\.nebari\.test/realms/nebari/login-actions"):
        login.context(CONSOLE, "alice", PASSWORD)


class BrokenContext(FakeBrowserContext):
    """A context whose new_page, goto or page close raises the way Playwright does."""

    def __init__(self, idp, broken):
        super().__init__(idp)
        self.broken = broken

    def new_page(self):
        if self.broken == "new_page":
            raise PlaywrightError("BrowserContext.new_page: Target page, context or browser has been closed")
        page = super().new_page()
        if self.broken == "goto":
            def goto(url):
                raise PlaywrightError(f"Page.goto: net::ERR_CERT_AUTHORITY_INVALID at {url}")
            page.goto = goto
        if self.broken == "close":
            close = page.close

            def failing_close():
                close()
                raise PlaywrightError("Page.close: Target page, context or browser has been closed")
            page.close = failing_close
        return page


@pytest.mark.parametrize(
    ("broken", "users", "want"),
    [
        ("new_page", {"alice": PASSWORD}, "failed at opening a page: BrowserContext.new_page"),
        ("goto", {"alice": PASSWORD}, "Page.goto: net::ERR_CERT_AUTHORITY_INVALID at https://llm-keys.nebari.test/"),
        ("close", {"alice": "another-password"}, "did not reach the SPA's first API request"),
    ],
    ids=["new-page", "goto", "close-after-a-failed-login"],
)
def test_playwright_errors_on_the_capture_path_are_token_errors(broken, users, want):
    """TokenError is the contract: no Playwright error escapes raw, and a failing close never replaces the cause."""
    idp = FakeIdentityProvider(UI, users, [jwt(NOW + 300)])
    login = tokens.BrowserLogin(Endpoint(UI, True), lambda: BrokenContext(idp, broken), clock=Clock(NOW))

    with pytest.raises(tokens.TokenError) as raised:
        login.token("alice", PASSWORD)
    assert want in str(raised.value)
    assert PASSWORD not in str(raised.value)


def test_failing_page_close_after_a_capture_keeps_the_token():
    token = jwt(NOW + 300)
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD}, [token])
    login = tokens.BrowserLogin(Endpoint(UI, True), lambda: BrokenContext(idp, "close"), clock=Clock(NOW))

    assert login.token("alice", PASSWORD) == token


def test_close_closes_every_context():
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD, "bob": PASSWORD}, [jwt(NOW + 300), jwt(NOW + 300)])
    login, contexts = browser_login(idp)
    login.token("alice", PASSWORD)
    login.token("bob", PASSWORD)

    login.close()

    assert [c.closed for c in contexts.made] == [True, True]


# --- Journey 12: one retry of a login that meets a transient network change (Q42) ---

CONSOLE_PAGE = f"{CONSOLE}/usage?range=7d#top"  # the retry records it without query or fragment
RETRIED_AT = datetime.fromtimestamp(NOW, UTC).isoformat(timespec="seconds")


class FailingContexts(Contexts):
    """Contexts whose every context fails its gotos as `failures` says (FakeBrowserContext.fail_goto)."""

    def __init__(self, idp, failures, *, emit_api_before_fail=False):
        super().__init__(idp)
        self.failures, self.emit_api_before_fail = failures, emit_api_before_fail

    def __call__(self):
        context = super().__call__()
        context.fail_goto = list(self.failures)
        context.emit_api_before_fail = self.emit_api_before_fail
        return context


def _login_through(path, login):
    if path == "token":
        return login.token("alice", PASSWORD)
    return login.context(CONSOLE_PAGE, "alice", PASSWORD)


@pytest.mark.parametrize("path", ["token", "context"])
@pytest.mark.parametrize(
    ("failures", "expected"),
    [
        (["network_changed"], "retried"),
        (["chrome_error"], "retried"),
        (["after_submit_chrome_error"], "retried"),
        (["network_changed", "close_raises"], "retried"),
        (["network_changed+close_raises"], "retried"),
        (["network_changed", "network_changed"], "failed twice"),
        (["http_500"], "not retried"),
        (["cert_invalid"], "not retried"),
    ],
    ids=["network-changed", "chrome-error", "chrome-error-after-submit", "close-raises-on-the-retry",
         "close-raises-on-the-transient-page", "twice", "http-500", "non-transient-error"],
)
def test_login_transient_retry(path, failures, expected):
    """Journey 12: one transient first attempt is retried once in a new page and recorded; nothing else is."""
    token = jwt(NOW + 300)
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD}, [token])
    contexts = FailingContexts(idp, failures)
    login = tokens.BrowserLogin(Endpoint(UI, True), contexts, clock=Clock(NOW))
    url = f"{UI}/" if path == "token" else f"{CONSOLE}/usage"
    retried = [{"username": "alice", "url": url, "time": RETRIED_AT}]

    if expected == "retried":
        got = _login_through(path, login)
        assert got == (token if path == "token" else contexts.made[0])
        assert login.retries == retried
        [context] = contexts.made
        assert len(context.pages) == 2 and all(page.closed for page in context.pages)
        assert "has been closed" not in repr(login.retries)
        return

    with pytest.raises(tokens.TokenError) as raised:
        _login_through(path, login)
    message = str(raised.value)
    assert "alice" in message
    assert PASSWORD not in message and PASSWORD not in repr(raised.value)
    assert raised.value.__cause__ is None
    assert raised.value.__context__ is None or raised.value.__suppress_context__  # raised from None
    if expected == "failed twice":
        assert "failed twice" in message
        assert message.count("net::ERR_NETWORK_CHANGED") == 2  # both attempts are named
        assert login.retries == retried
    else:
        assert login.retries == []
        assert len(contexts.made[0].pages) == 1


@pytest.mark.parametrize("failures", [["cert_invalid"], ["network_changed", "network_changed"]], ids=["non-transient", "twice"])
def test_login_error_where_prefix_has_no_query_or_fragment(failures):
    """The TokenError names the URL without its query or fragment (the TokenSource contract).

    Only the `where` prefix is asserted: Playwright's goto error echoes the full URL in its own first line
    (the fake does too), and that text is Playwright's, not ours.
    """
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD}, [jwt(NOW + 300)])
    login = tokens.BrowserLogin(Endpoint(UI, True), FailingContexts(idp, failures), clock=Clock(NOW))

    with pytest.raises(tokens.TokenError) as raised:
        login.context(f"{CONSOLE}/usage?code=x#frag", "alice", PASSWORD)

    assert str(raised.value).startswith(f"browser login for alice at {CONSOLE}/usage ")


def test_capture_reset_drops_first_attempt_request():
    """Q47: a request the failed first attempt sent never satisfies the second; its token is the second's own."""
    first, second = jwt(NOW + 300, "first-token"), jwt(NOW + 300, "second-token")
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD}, [first, second])
    contexts = FailingContexts(idp, ["network_changed"], emit_api_before_fail=True)
    login = tokens.BrowserLogin(Endpoint(UI, True), contexts, clock=Clock(NOW))

    assert login.token("alice", PASSWORD) == second
    assert contexts.made[0].pages[0].emitted_api


@pytest.mark.parametrize(("failures", "resets"), [([], 0), (["network_changed"], 1)], ids=["no-retry", "one-retry"])
def test_visit_calls_reset_once_per_retry(failures, resets):
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD})
    contexts = FailingContexts(idp, failures)
    login = tokens.BrowserLogin(Endpoint(UI, True), contexts, clock=Clock(NOW))
    calls = []

    login._visit(contexts(), CONSOLE_PAGE, "alice", lambda: PASSWORD, lambda page: page.url == CONSOLE_PAGE,
                 "the console", reset=lambda: calls.append(1))

    assert len(calls) == resets


def test_retries_go_to_the_list_given():
    shared: list = []
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD}, [jwt(NOW + 300)])
    source = tokens.token_source(nebari_shaped(), FailingContexts(idp, ["network_changed"]), login_retries=shared)

    assert source.retries is shared


def test_token_source_password_grant_ignores_login_retries():
    source = tokens.token_source(make_target(), lambda: pytest.fail("no browser on kind-dev"), login_retries=[])
    assert isinstance(source, tokens.PasswordGrant)


# --- the module-scoped model_pair fixture with a browser login (S7.0 review M1) ----
#
# journeys/test_access.py's model_pair is module-scoped and mints its keys
# through token_source. A browser-login target must not make it ask for a
# function-scoped fixture (pytest-playwright's new_context), which pytest
# refuses with ScopeMismatch. The tree below is the real root conftest,
# pytest.ini, journeys/conftest.py and journeys/test_access.py, with the
# cluster, Keycloak, the key manager and Chromium replaced.

SUITE = Path(__file__).resolve().parent.parent

MODEL_PAIR_FEATURES = """
known_failures = []

[F8]
title = "model pair"
tiers = ["integration"]
"""

MODEL_PAIR_TEST = """
import base64
import json
import time
from types import SimpleNamespace

import pytest

from journeys import test_access
from journeys.test_access import model_pair  # noqa: F401 - the fixture under test
from llm_journeys.keys import ApiKey
from tests_lib.fakes import FakeBrowser, FakeIdentityProvider, nebari_shaped

UI = "https://llm-keys.nebari.test"
IDP = FakeIdentityProvider(UI, {})
BROWSER = FakeBrowser(IDP)


def jwt():
    part = lambda obj: base64.urlsafe_b64encode(json.dumps(obj).encode()).decode().rstrip("=")
    return f"{part({'alg': 'RS256'})}.{part({'exp': int(time.time()) + 600})}.signature"


class Keycloak:
    def create_user(self, username, password):
        IDP.users[username] = password
        IDP.tokens.append(jwt())
        return "user-1"

    def add_user_to_group(self, user_id, group):
        pass

    def delete_user(self, user_id):
        pass


class Keys:
    def __init__(self, endpoint, token):
        self.token = token

    def create_key(self, model, description):
        assert self.token()
        return ApiKey("ns", model, "client-" + model, "secret")

    def revoke_key(self, key):
        assert self.token()


names = iter(["journey-a", "journey-b"])
test_access.KeyManagerClient = Keys
test_access._converged = lambda send, description: None
test_access.models = SimpleNamespace(
    new_model_name=lambda: next(names),
    mock_llm_model=lambda target, name, served, public: {"metadata": {"name": name}},
    apply_model=lambda target, manifest: None,
    wait_ready=lambda target, kind, name, timeout: {"metadata": {"name": name}, "spec": {"model": {"name": name}}},
    delete_model=lambda target, kind, name: None,
)


@pytest.fixture(scope="session")
def cluster():
    yield None


@pytest.fixture(scope="session")
def target():
    return nebari_shaped(keycloak=Keycloak())


@pytest.fixture(scope="session")
def sweep_leftovers():
    return None


@pytest.fixture(scope="session")
def browser():
    return BROWSER


@pytest.mark.feature("F8")
@pytest.mark.integration
def test_pair(model_pair):
    assert [m["metadata"]["name"] for m in model_pair] == ["journey-a", "journey-b"]
    [context] = BROWSER.contexts
    assert context.closed, "the pair's browser context is closed once its keys are revoked"
    assert len(IDP.logins) == 1
    assert BROWSER.context_args[0]["ignore_https_errors"] is False
"""


def _run_inner(pytester, monkeypatch, test_body: str, *args: str):
    """Run test_body as journeys/test_inner.py under the real suite conftests, with tests_lib importable."""
    for name in ("conftest.py", "pytest.ini", "journeys/__init__.py", "journeys/conftest.py", "journeys/test_access.py"):
        dest = pytester.path / name
        dest.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy(SUITE / name, dest)
    (pytester.path / "features.toml").write_text(MODEL_PAIR_FEATURES)
    (pytester.path / "journeys" / "test_inner.py").write_text(test_body)
    monkeypatch.setenv("PYTHONPATH", str(SUITE))  # tests_lib.fakes
    return pytester.runpytest_subprocess(
        "journeys/test_inner.py", "-p", "no:cacheprovider",
        "--target=kind-dev", "--kube-context=kind-journey-test", "--feature=F8", *args,
    )


def test_model_pair_mints_through_a_browser_login(pytester, monkeypatch):
    result = _run_inner(pytester, monkeypatch, MODEL_PAIR_TEST)

    output = result.stdout.str() + result.stderr.str()
    assert "ScopeMismatch" not in output, output
    result.assert_outcomes(passed=1)


LOGIN_RETRIES_TEST = MODEL_PAIR_TEST.split("@pytest.mark.feature")[0].replace(
    "BROWSER = FakeBrowser(IDP)",
    """

class Flaky(FakeBrowser):
    def new_context(self, **kwargs):
        context = super().new_context(**kwargs)
        if os.environ.get("FLAKY") == "1":
            context.fail_goto = ["network_changed"]  # the first load of each login context meets a change
        return context


BROWSER = Flaky(IDP)
""",
).replace("import base64", "import base64\nimport os\nfrom datetime import UTC, datetime, timedelta\nfrom playwright.sync_api import Error as PlaywrightError", 1) + """
class Page:
    def __init__(self, fail):
        self.fail = fail
        self.url = "about:blank"

    def goto(self, url):
        if self.fail:
            raise PlaywrightError(f"page.goto: net::ERR_NETWORK_CHANGED at {url}")
        return SimpleNamespace(url=url, status=200, json=lambda: {"rows": []})

    def close(self):
        pass


class ConsoleContext:
    def __init__(self):
        self.fail = os.environ.get("FLAKY") == "1"

    def new_page(self):
        fail, self.fail = self.fail, False
        return Page(fail)


@pytest.mark.feature("F8")
@pytest.mark.integration
def test_user_token(user_token, scratch_user):
    username, password = scratch_user()
    user_token(username, password)


@pytest.mark.feature("F8")
@pytest.mark.integration
def test_usage_source(usage_source):
    usage_source._context = ConsoleContext()  # the real console API is not behind the fake browser
    usage_source.usage(by="user", key="nobody", since=datetime.now(UTC) - timedelta(minutes=5))


@pytest.mark.feature("F8")
@pytest.mark.integration
def test_pair(model_pair):
    pass
"""


def _login_retries_of(pytester, monkeypatch, flaky: str) -> list[dict]:
    monkeypatch.setenv("FLAKY", flaky)
    result = _run_inner(pytester, monkeypatch, LOGIN_RETRIES_TEST)
    result.assert_outcomes(passed=3)
    return json.loads((pytester.path / "results" / "run-info.json").read_text())["login_retries"]


def test_session_records_every_login_retry_in_run_info(pytester, monkeypatch):
    """user_token, usage_source (its BrowserLogin and its ConsoleUsage) and model_pair share one session list."""
    retries = _login_retries_of(pytester, monkeypatch, "1")

    assert len(retries) == 4, retries
    assert all(set(r) == {"username", "url", "time"} and r["username"] for r in retries), retries
    assert sum(r["url"].startswith("https://llm-usage.nebari.test") for r in retries) == 2, retries


def test_clean_session_writes_empty_login_retries(pytester, monkeypatch):
    assert _login_retries_of(pytester, monkeypatch, "0") == []


LAUNCH_ARGS_TEST = """
import tempfile
from pathlib import Path

import pytest

from llm_journeys.target import Endpoint, chromium_args
from tests_lib.fakes import nebari_shaped, self_signed_cert


@pytest.fixture(scope="session")
def cluster():
    yield None


@pytest.fixture(scope="session")
def target():
    pems = []
    for host in ("llm-keys.nebari.test", "keycloak.nebari.test"):
        cert, _ = self_signed_cert(Path(tempfile.mkdtemp()), host)
        pems.append(cert.read_text())
    return nebari_shaped(external=Endpoint("https://llm.nebari.test", True), browser_pins=tuple(pems))


@pytest.fixture(scope="session")
def sweep_leftovers():
    return None


@pytest.mark.feature("F8")
@pytest.mark.integration
def test_launch_args(browser_type_launch_args, target):
    assert browser_type_launch_args["args"] == chromium_args(target)
    assert browser_type_launch_args["headless"] is False  # pytest-playwright's own options are kept (--headed)
    [rules, pins] = browser_type_launch_args["args"]
    assert rules == "--host-resolver-rules=MAP *.nebari.test 127.0.0.1,MAP nebari.test 127.0.0.1"
    assert pins.startswith("--ignore-certificate-errors-spki-list=") and pins.count(",") == 1
"""


def test_browser_launch_args_carry_every_pin(pytester, monkeypatch):
    """Chromium is launched with chromium_args(target), on top of pytest-playwright's options (Q44)."""
    result = _run_inner(pytester, monkeypatch, LAUNCH_ARGS_TEST, "--headed")
    result.assert_outcomes(passed=1)


# --- ConsoleUsage's page load goes through the same retry (Journey 12) -------------


class SpendResponse:
    def __init__(self, url, status, rows):
        self.url, self.status, self._rows = url, status, rows

    def json(self):
        return {"rows": self._rows}


class ConsolePage(FakeBrowserPage):
    """A console page: the context's next fail_goto entry fails it as FakeBrowserPage does, except
    "console_500" (the console itself answers 500); no entry loads the spend rows."""

    def goto(self, url):
        entry = self.context.fail_goto[0] if self.context.fail_goto else ""
        if entry not in ("", "console_500"):
            return super().goto(url)
        self.context.visited.append(url)
        if self.context.fail_goto:
            self.context.fail_goto.pop(0)
        self.url = url
        rows = [{"id": "alice", "requests": 5, "tokens": 250}]
        return SpendResponse(url, 500 if entry == "console_500" else 200, rows)


class ConsoleContext(FakeBrowserContext):
    def new_page(self):
        page = ConsolePage(self)
        self.pages.append(page)
        return page


CONSOLE_BARE = f"{CONSOLE}/api/v1/demo/spend"
USAGE_NOW = datetime.fromtimestamp(NOW, UTC)


@pytest.mark.parametrize(
    ("failures", "expected"),
    [
        (["network_changed"], "retried"),
        (["chrome_error"], "retried"),
        (["network_changed", "network_changed"], "failed twice"),
        (["network_changed", "chrome_error"], "failed twice"),
        (["console_500"], "not retried"),
        (["http_500"], "not retried"),
    ],
    ids=["network-changed", "chrome-error", "twice", "network-changed-then-chrome-error", "http-500",
         "redirected-off-the-console"],
)
def test_console_transient_retry(failures, expected):
    """Journey 12: one transient first page load is retried once in a new page and recorded; nothing else is."""
    idp = FakeIdentityProvider(UI, {"alice": PASSWORD}, [])
    context = ConsoleContext(idp)
    context.fail_goto = list(failures)
    retries: list[dict[str, str]] = []
    source = usage.ConsoleUsage(Endpoint(CONSOLE, True), context, clock=lambda: USAGE_NOW, username="alice",
                                retries=retries)
    since = USAGE_NOW - timedelta(minutes=5)

    if expected == "retried":
        assert source.usage(by="user", key="alice", since=since) == usage.Usage(requests=5, tokens=250)
        assert retries == [{"username": "alice", "url": CONSOLE_BARE, "time": RETRIED_AT}]
        assert source.retries is retries
        assert len(context.pages) == 2 and all(page.closed for page in context.pages)
        return

    with pytest.raises(RuntimeError) as raised:
        source.usage(by="user", key="alice", since=since)
    message = str(raised.value)
    assert "?" not in message.split("failed twice")[0]  # no query in the URL named
    assert all(page.closed for page in context.pages)
    if expected == "failed twice":
        assert f"console GET {CONSOLE_BARE} failed twice: first " in message
        assert message.count(CONSOLE_BARE) >= 3
        assert retries == [{"username": "alice", "url": CONSOLE_BARE, "time": RETRIED_AT}]
    else:
        assert "failed twice" not in message
        assert retries == []
        assert len(context.pages) == 1
