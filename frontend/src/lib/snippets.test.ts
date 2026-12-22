import { describe, expect, it } from "vitest";

import { baseUrl, curlSnippet, pythonSnippet } from "./snippets";

describe("snippets", () => {
  it("call the gateway's /v1 with the model ID", () => {
    const curl = curlSnippet("https://llm.example.com", "demo/readiness");
    expect(curl).toContain("curl https://llm.example.com/v1/chat/completions");
    expect(curl).toContain('"model":"demo/readiness"');

    const python = pythonSnippet("https://llm.example.com", "demo/readiness");
    expect(python).toContain('base_url="https://llm.example.com/v1"');
    expect(python).toContain('model="demo/readiness"');
  });

  it("read the key from the environment, never inline", () => {
    expect(curlSnippet("https://llm.example.com", "m")).toContain(
      'Authorization: Bearer $LLM_API_KEY"',
    );
    expect(pythonSnippet("https://llm.example.com", "m")).toContain(
      'api_key=os.environ["LLM_API_KEY"]',
    );
  });

  it("use placeholders when the gateway or model ID is unknown", () => {
    expect(baseUrl(undefined)).toBe("<gateway-url>/v1");
    expect(curlSnippet(undefined, undefined)).toContain('"model":"<model-id>"');
    expect(pythonSnippet(undefined, undefined)).toContain('model="<model-id>"');
  });

  it("keep a single quote in a model ID inside curl's shell string", () => {
    expect(curlSnippet("https://llm.example.com", "it's")).toContain(`"model":"it'\\''s"`);
  });

  it("keep a model ID with quotes inside its string", () => {
    expect(pythonSnippet("https://llm.example.com", 'a"b')).toContain('model="a\\"b"');
  });
});
