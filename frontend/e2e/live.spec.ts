import { expect, test } from "@playwright/test";

// Runs only with E2E_BASE_URL set, against an app with a real key manager in
// dev mode behind it (see "Run the end-to-end tests" in ui-development.md).
// Nothing is stubbed. It creates one key for the first model and revokes it.
test("creates and revokes a key on a real key manager", async ({ page }) => {
  const name = `e2e ${Date.now()}`;
  await page.goto("/keys");

  await page.getByRole("button", { name: "Create new key" }).click();
  await page.getByRole("combobox", { name: "Model" }).click();
  await page.getByRole("option").first().click();
  await page.getByLabel("Description").fill(name);
  await page.getByRole("button", { name: "Create", exact: true }).click();

  const created = page.getByRole("dialog", { name: "API Key Created" });
  await expect(created.getByLabel("API Key", { exact: true })).not.toHaveValue("");
  await created.getByRole("button", { name: "I've copied my key" }).click();

  const row = page.getByRole("row", { name });
  await row.getByRole("button", { name: "Key actions" }).click();
  await page.getByRole("menuitem", { name: "Revoke" }).click();
  await page.getByRole("button", { name: "Revoke Key" }).click();
  await expect(row).toHaveCount(0);
});
