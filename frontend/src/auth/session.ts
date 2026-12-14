// The gateway signs people in and holds the session in a cookie; the app never
// sees a token. These are the two ways the app hands control back to it.

/**
 * The gateway's sign-out path (the one the Nebari operator sets on every
 * NebariApp): it ends the session and sends the browser on to Keycloak.
 */
export const SIGN_OUT_PATH = "/logout";

/** Signs the person out at the gateway. */
export function signOut() {
  window.location.assign(SIGN_OUT_PATH);
}

const RELOAD_KEY = "llm-keys:session-reload";
const RELOAD_WINDOW_MS = 30_000;

/**
 * The session ended (an API call answered 401). Reloading the page lets the
 * gateway sign the person in again and bring them back here.
 *
 * At most one reload per 30 seconds: a 401 right after a fresh sign-in means
 * the API refuses the gateway's token (a misconfigured client, say), and
 * reloading again would loop. Then the call's error shows instead.
 */
export function sessionExpired() {
  const now = Date.now();
  const last = Number(sessionStorage.getItem(RELOAD_KEY) ?? 0);
  if (now - last < RELOAD_WINDOW_MS) {
    return;
  }
  sessionStorage.setItem(RELOAD_KEY, String(now));
  window.location.reload();
}
