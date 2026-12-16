import { getToken } from "@/auth/keycloak";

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

type AuthInit = Omit<RequestInit, "headers"> & { headers?: Record<string, string> };

/**
 * fetch with the signed-in person's access token as a bearer. getToken()
 * refreshes it first if it is near expiry. The token can still expire between
 * getToken() and the server receiving it, so a 401 forces a refresh and one
 * retry. The usage pages call the usage API through this too.
 */
export async function authFetch(path: string, init: AuthInit = {}): Promise<Response> {
  const exec = async (forceRefresh = false) => {
    const token = await getToken(forceRefresh);
    return fetch(path, { ...init, headers: { ...init.headers, Authorization: `Bearer ${token}` } });
  };

  const resp = await exec();
  return resp.status === 401 ? exec(true) : resp;
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const opts: AuthInit = { method, headers: { "Content-Type": "application/json" } };
  if (body !== undefined) {
    opts.body = JSON.stringify(body);
  }
  const resp = await authFetch(path, opts);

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
  patch: <T>(path: string, body?: unknown) => request<T>("PATCH", path, body),
  delete: <T = void>(path: string) => request<T>("DELETE", path),
};
