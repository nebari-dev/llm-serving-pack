import { afterEach, describe, expect, it, vi } from "vitest";

import { sessionExpired } from "@/auth/session";

import { ApiError, api } from "./api";

vi.mock("@/auth/session", () => ({ sessionExpired: vi.fn() }));

function mockFetch(response: Partial<Response> & { jsonBody?: unknown; textBody?: string }) {
  const resp = {
    ok: response.ok ?? true,
    status: response.status ?? 200,
    json: async () => response.jsonBody,
    text: async () => response.textBody ?? "",
  } as unknown as Response;
  return vi.fn().mockResolvedValue(resp);
}

afterEach(() => {
  vi.restoreAllMocks();
  vi.clearAllMocks();
});

describe("api", () => {
  it("parses a JSON body on success", async () => {
    vi.stubGlobal("fetch", mockFetch({ jsonBody: { hello: "world" } }));
    await expect(api.get<{ hello: string }>("/api/x")).resolves.toEqual({ hello: "world" });
  });

  it("returns null for 204 responses", async () => {
    vi.stubGlobal("fetch", mockFetch({ status: 204 }));
    await expect(api.delete("/api/x")).resolves.toBeNull();
  });

  it("throws ApiError with status on a non-2xx response", async () => {
    vi.stubGlobal("fetch", mockFetch({ ok: false, status: 403, textBody: "forbidden" }));
    await expect(api.post("/api/x", {})).rejects.toMatchObject({
      name: "ApiError",
      status: 403,
    });
  });

  it("serializes the body as JSON and sends the session cookie, not a token", async () => {
    const fetchMock = mockFetch({ jsonBody: {} });
    vi.stubGlobal("fetch", fetchMock);
    await api.post("/api/x", { a: 1 });
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/x",
      expect.objectContaining({
        method: "POST",
        body: JSON.stringify({ a: 1 }),
        credentials: "same-origin",
        headers: expect.objectContaining({ "X-Requested-With": "XMLHttpRequest" }),
      }),
    );
    const init = fetchMock.mock.calls[0][1] as RequestInit;
    expect(init.headers).not.toHaveProperty("Authorization");
  });

  it("hands a 401 back to the gateway's sign-in and still throws", async () => {
    vi.stubGlobal("fetch", mockFetch({ ok: false, status: 401, textBody: "unauthorized" }));
    await expect(api.get("/api/x")).rejects.toMatchObject({ status: 401 });
    expect(sessionExpired).toHaveBeenCalledOnce();
  });

  it("does not treat a 403 as an ended session", async () => {
    vi.stubGlobal("fetch", mockFetch({ ok: false, status: 403, textBody: "forbidden" }));
    await expect(api.get("/api/x")).rejects.toMatchObject({ status: 403 });
    expect(sessionExpired).not.toHaveBeenCalled();
  });

  it("exposes ApiError as an Error subclass", () => {
    expect(new ApiError(500, "boom")).toBeInstanceOf(Error);
  });
});
