// Example calls shown on Model detail. The key is never written into them:
// each reads it from the LLM_API_KEY environment variable, so a copied
// snippet is safe to paste into a shared notebook or a terminal history.

/** Shown in place of the gateway URL when the install does not configure one. */
export const GATEWAY_PLACEHOLDER = "<gateway-url>";

/** Shown in place of a model ID when the model lists none, such as a provider. */
export const MODEL_ID_PLACEHOLDER = "<model-id>";

/** The environment variable the snippets read the API key from. */
export const API_KEY_ENV = "LLM_API_KEY";

/** The OpenAI-compatible base URL: the gateway's `/v1`. */
export function baseUrl(gatewayUrl: string | undefined): string {
  return `${gatewayUrl ?? GATEWAY_PLACEHOLDER}/v1`;
}

/** A chat completion with curl. */
export function curlSnippet(gatewayUrl: string | undefined, modelId: string | undefined): string {
  const body = JSON.stringify({
    model: modelId ?? MODEL_ID_PLACEHOLDER,
    messages: [{ role: "user", content: "Hello" }],
  });
  return [
    `curl ${baseUrl(gatewayUrl)}/chat/completions \\`,
    `  -H "Authorization: Bearer $${API_KEY_ENV}" \\`,
    `  -H "Content-Type: application/json" \\`,
    // A single quote in the body would end the shell string early.
    `  -d '${body.replaceAll("'", "'\\''")}'`,
  ].join("\n");
}

/** A chat completion with the OpenAI Python SDK. */
export function pythonSnippet(gatewayUrl: string | undefined, modelId: string | undefined): string {
  return [
    "import os",
    "",
    "from openai import OpenAI",
    "",
    "client = OpenAI(",
    `    base_url=${JSON.stringify(baseUrl(gatewayUrl))},`,
    `    api_key=os.environ[${JSON.stringify(API_KEY_ENV)}],`,
    ")",
    "",
    "response = client.chat.completions.create(",
    `    model=${JSON.stringify(modelId ?? MODEL_ID_PLACEHOLDER)},`,
    '    messages=[{"role": "user", "content": "Hello"}],',
    ")",
    "print(response.choices[0].message.content)",
  ].join("\n");
}
