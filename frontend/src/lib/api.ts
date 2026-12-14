import { sessionExpired } from "@/auth/session";

/** Error thrown for any non-2xx response, carrying the HTTP status. */
export class ApiError extends Error {
  readonly status: number;
  /** The response body text as the server sent it (empty when there is none). */
  readonly body: string;

  constructor(status: number, message: string, body = "") {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.body = body;
  }
}

// The header the NebariApp's denyRedirect matches: with it, a request whose
// session has ended gets 401 from the gateway instead of a redirect to
// Keycloak, which fetch could not follow.
const AJAX_HEADER = { "X-Requested-With": "XMLHttpRequest" } as const;

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  // Auth is the gateway's: the browser sends the session cookie with every
  // same-origin call, and the gateway forwards the person's token to the API.
  const opts: RequestInit = {
    method,
    credentials: "same-origin",
    headers: { "Content-Type": "application/json", ...AJAX_HEADER },
  };
  if (body !== undefined) {
    opts.body = JSON.stringify(body);
  }
  const resp = await fetch(path, opts);

  if (resp.status === 401) {
    sessionExpired();
  }

  if (!resp.ok) {
    const text = await resp.text().catch(() => "");
    throw new ApiError(
      resp.status,
      `${method} ${path} failed (${resp.status}): ${text.trim()}`,
      text.trim(),
    );
  }
  // 204 No Content (e.g. DELETE) has no body to parse.
  if (resp.status === 204) {
    return null as T;
  }
  return (await resp.json()) as T;
}

export const api = {
  get: <T>(path: string) => request<T>("GET", path),
  post: <T>(path: string, body?: unknown) => request<T>("POST", path, body),
  put: <T>(path: string, body?: unknown) => request<T>("PUT", path, body),
  delete: <T = void>(path: string) => request<T>("DELETE", path),
};
