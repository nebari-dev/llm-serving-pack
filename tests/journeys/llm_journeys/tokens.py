"""User tokens for the internal endpoint and the key-manager API.

A TokenSource hands out a token valid for at least MIN_SECONDS_LEFT and
re-mints when the cached one is closer to expiry than that (Q50). On kind-dev
tokens come from a password grant; on nebari from a browser login
(BrowserLogin, journey tier).

BrowserLogin drives the key-manager UI in Chromium through the real Keycloak
login and takes the token from the Authorization header of the SPA's first
/api/ request (Q33), so no extra Keycloak client is needed. It keeps one
browser context per user: a token near expiry is recaptured by loading the UI
again in that context (Keycloak's session cookie signs the SPA in with no
form), and the form is filled again only when that session has ended. The
same context, signed in at another host, is what ConsoleUsage reads the usage
console through (Q53).

A password never appears in a message, a repr or a log.
"""

import base64
import binascii
import json
import logging
import time
from collections.abc import Callable
from datetime import UTC, datetime
from typing import Protocol
from urllib.parse import urlsplit

import requests
from nebari_journeys.ui import KEYCLOAK_PASSWORD_SELECTOR, KEYCLOAK_SUBMIT_SELECTOR, KEYCLOAK_USERNAME_SELECTOR
from playwright.sync_api import BrowserContext, Page
from playwright.sync_api import Error as PlaywrightError

from llm_journeys.navigation import CHROME_ERROR, RetryFailed, TransientNavigation, _bare, transient, with_one_retry
from llm_journeys.target import REALM_TOKEN_PATH, Endpoint, Target

log = logging.getLogger(__name__)

MIN_SECONDS_LEFT = 60
REQUEST_TIMEOUT = 30
LOGIN_TIMEOUT_MS = 60_000  # from loading a page to the login's end: the Keycloak form, its redirect, the SPA's first API call
POLL_MS = 250


class TokenError(RuntimeError):
    """A token could not be minted; the message names the user and cause, never the password."""


class TokenSource(Protocol):
    def token(self, username: str, password: str) -> str: ...  # valid for at least 60 s; re-mints when needed (Q50)


def token_claims(token: str) -> dict:
    """The JWT's payload claims, read without verifying the signature (for assertions such as F3's iss)."""
    try:
        payload = token.split(".")[1]
        claims = json.loads(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)))
    except (IndexError, binascii.Error, ValueError) as error:
        raise TokenError(f"token has no readable payload: {type(error).__name__}") from None
    if not isinstance(claims, dict):
        raise TokenError(f"token payload is a JSON {type(claims).__name__}, not an object")
    return claims


def seconds_left(token: str, now: float) -> float:
    """Seconds until the token's exp claim, negative once expired."""
    try:
        payload = token.split(".")[1]
        claims = json.loads(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)))
        return float(claims["exp"]) - now
    except (IndexError, binascii.Error, ValueError, KeyError, TypeError) as error:
        raise TokenError(f"token has no readable exp claim: {type(error).__name__}") from None


class PasswordGrant:
    """TokenSource: an OAuth2 password grant at the realm's token endpoint, cached per user."""

    def __init__(self, token_endpoint: Endpoint, client_id: str, *, clock: Callable[[], float] = time.time) -> None:
        self._url = f"{token_endpoint.base_url}{REALM_TOKEN_PATH}"
        self._verify = token_endpoint.verify
        self._client_id = client_id
        self._clock = clock
        self._cache: dict[tuple[str, str], str] = {}

    def token(self, username: str, password: str) -> str:
        cached = self._cache.get((username, password))
        if cached is not None and seconds_left(cached, self._clock()) >= MIN_SECONDS_LEFT:
            return cached
        token = self._mint(username, lambda: password)
        self._cache[(username, password)] = token
        return token

    def _mint(self, username: str, password: Callable[[], str]) -> str:
        # The password comes from a closure, never a parameter: a traceback
        # of a raise here prints this frame's arguments (C1).
        where = f"password grant for {username} at {self._url}"
        try:
            response = requests.post(
                self._url,
                data={
                    "client_id": self._client_id,
                    "username": username,
                    "password": password(),
                    "grant_type": "password",
                },
                verify=self._verify,
                timeout=REQUEST_TIMEOUT,
            )
        except requests.RequestException as error:
            # from None: the chained traceback's transport frames carry the form body.
            raise TokenError(f"{where} failed: {type(error).__name__}: {error}") from None
        try:
            body = response.json()
        except ValueError:
            body = None
        if response.status_code != 200:
            error = body.get("error") if isinstance(body, dict) else None
            raise TokenError(f"{where} returned HTTP {response.status_code}" + (f" ({error})" if error else ""))
        token = body.get("access_token") if isinstance(body, dict) else None
        if not isinstance(token, str) or not token:
            raise TokenError(f"{where} returned HTTP 200 without an access_token")
        return token


class BrowserLogin:
    """TokenSource: a real Keycloak login to the key-manager UI in Chromium; also gives the logged-in context (Q53).

    `new_context` makes a Playwright BrowserContext; it is called once per
    user, on that user's first token() or context(). close() closes them all.
    A visit whose first attempt meets a transient network change is run once
    more in a new page and recorded in `retries` (Q42): the list given, or a
    private one when None.
    """

    def __init__(
        self,
        ui: Endpoint,
        new_context: Callable[[], BrowserContext],
        *,
        clock: Callable[[], float] = time.time,
        retries: list[dict[str, str]] | None = None,
    ) -> None:
        self._ui = ui
        self._new_context = new_context
        self._clock = clock
        self.retries: list[dict[str, str]] = [] if retries is None else retries
        self._contexts: dict[tuple[str, str], BrowserContext] = {}
        self._tokens: dict[tuple[str, str], str] = {}

    def token(self, username: str, password: str) -> str:
        key = (username, password)
        cached = self._tokens.get(key)
        if cached is not None and seconds_left(cached, self._clock()) >= MIN_SECONDS_LEFT:
            return cached
        token = self._capture(self._context_for(key), username, lambda: password)
        left = seconds_left(token, self._clock())
        if left < MIN_SECONDS_LEFT:
            raise TokenError(
                f"browser login for {username} at {self._ui.base_url}: the captured token has {left:.0f} s left, "
                f"want at least {MIN_SECONDS_LEFT} s"
            )
        self._tokens[key] = token
        return token

    def context(self, url: str, username: str, password: str) -> BrowserContext:
        """The user's context, signed in at url: loads url there and logs in when Keycloak asks."""
        context = self._context_for((username, password))
        netloc = urlsplit(url).netloc
        self._visit(context, url, username, lambda: password, lambda page: urlsplit(page.url).netloc == netloc,
                    f"back at {netloc}")
        return context

    def close(self) -> None:
        contexts = list(self._contexts.values())
        self._contexts.clear()
        self._tokens.clear()
        for context in contexts:
            context.close()

    def _context_for(self, key: tuple[str, str]) -> BrowserContext:
        context = self._contexts.get(key)
        if context is None:
            context = self._contexts[key] = self._new_context()
        return context

    def _capture(self, context: BrowserContext, username: str, password: Callable[[], str]) -> str:
        """Load the UI and read the bearer of the SPA's first /api/ request on the UI's host."""
        ui_netloc = urlsplit(self._ui.base_url).netloc
        first: list = []

        def on_request(request) -> None:
            parts = urlsplit(request.url)
            if not first and parts.netloc == ui_netloc and parts.path.startswith("/api/"):
                first.append(request)

        # The header is read inside _visit, while the page is open: Request.header_value
        # asks the browser, and fails once the page is closed. reset empties first after a
        # transient attempt, so the retry never reads the failed attempt's request (Q47).
        authorization = self._visit(
            context, f"{self._ui.base_url}/", username, password, lambda page: bool(first),
            "the SPA's first API request", on_request, read=lambda page: first[0].header_value("authorization"),
            reset=first.clear,
        )
        scheme, _, token = (authorization or "").partition(" ")
        if scheme.lower() != "bearer" or not token.strip():
            raise TokenError(
                f"browser login for {username} at {self._ui.base_url}: the SPA's first API request "
                f"({_bare(first[0].url)}) carried no bearer token"
            )
        return token.strip()

    def _visit(
        self,
        context: BrowserContext,
        url: str,
        username: str,
        password: Callable[[], str],
        arrived: Callable[[Page], bool],
        goal: str,
        on_request: Callable[[object], None] | None = None,
        *,
        read: Callable[[Page], str | None] = lambda page: None,
        reset: Callable[[], None] = lambda: None,
    ) -> str | None:
        """Load url in a new page of context, wait until arrived(page), filling the Keycloak form once if shown,
        and return read(page), called before the page is closed.

        A transient first attempt (net::ERR_NETWORK_CHANGED, or the page left
        at chrome-error://) is recorded in self.retries, reset() is called, and
        the attempt runs once more in a new page (Q42). Every Playwright error
        on this path is a TokenError; a second failure names both attempts.
        The password comes from a closure, never a parameter: a traceback of a
        raise here prints this frame's arguments (C1).
        """
        where = f"browser login for {username} at {_bare(url)}"
        try:
            return with_one_retry(
                lambda: self._attempt(context, url, username, password, arrived, goal, on_request, read, where),
                username=username,
                url=url,
                retries=self.retries,
                now=lambda: datetime.fromtimestamp(self._clock(), UTC),
                reset=reset,
            )
        except RetryFailed as error:
            raise TokenError(f"{where} failed twice: first {error.first}; then {error.second}") from None

    def _attempt(
        self,
        context: BrowserContext,
        url: str,
        username: str,
        password: Callable[[], str],
        arrived: Callable[[Page], bool],
        goal: str,
        on_request: Callable[[object], None] | None,
        read: Callable[[Page], str | None],
        where: str,
    ) -> str | None:
        """One attempt of _visit in its own page; raises TransientNavigation when transient(...), else TokenError."""
        page = None
        try:
            page = context.new_page()
            if on_request is not None:
                page.on("request", on_request)
            submitted = False
            page.goto(url)
            for _ in range(LOGIN_TIMEOUT_MS // POLL_MS):
                if arrived(page):
                    return read(page)
                if transient(None, page):
                    raise TransientNavigation(
                        f"{_bare(page.url)}: the page was left at {CHROME_ERROR}"
                        + (" after submitting the Keycloak form" if submitted else "")
                    )
                if not submitted and page.locator(KEYCLOAK_USERNAME_SELECTOR).is_visible():
                    page.fill(KEYCLOAK_USERNAME_SELECTOR, username)
                    page.fill(KEYCLOAK_PASSWORD_SELECTOR, password())
                    page.click(KEYCLOAK_SUBMIT_SELECTOR)
                    submitted = True
                    continue
                page.wait_for_timeout(POLL_MS)
            raise TokenError(
                f"{where} did not reach {goal} within {LOGIN_TIMEOUT_MS // 1000} s"
                + (" after submitting the Keycloak form" if submitted else "")
                + f": the page is at {_bare(page.url)}"
            )
        except PlaywrightError as error:
            # from None: the chained traceback's frames hold the typed password.
            at = _bare(page.url) if page is not None else "opening a page"
            if transient(error, None):
                raise TransientNavigation(f"{at}: {str(error).splitlines()[0]}") from None
            raise TokenError(f"{where} failed at {at}: {str(error).splitlines()[0]}") from None
        finally:
            if page is not None:
                try:
                    page.close()
                except PlaywrightError as error:  # never replaces the result or the TokenError above
                    log.warning("%s: closing the page failed: %s", where, str(error).splitlines()[0])


def token_source(
    target: Target,
    new_context: Callable[[], BrowserContext],
    *,
    login_retries: list[dict[str, str]] | None = None,
) -> TokenSource:
    """PasswordGrant where the target names a password-grant client, else BrowserLogin on the UI (journey tier).

    login_retries is the list BrowserLogin records its retries in; PasswordGrant does not use it.
    """
    if target.password_grant_client is not None:
        return PasswordGrant(target.token_endpoint, target.password_grant_client)
    return BrowserLogin(target.ui, new_context, retries=login_retries)
