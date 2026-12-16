import { expect, NEW_SECRET, test } from "./fixtures";

test("lists the person's keys", async ({ page }) => {
  await page.goto("/keys");

  const row = page.getByRole("row", { name: /Research notebook/ });
  await expect(row).toContainText("user-jane-1");
  await expect(row.getByRole("link", { name: "llama" })).toBeVisible();
});

test("says so when there are no keys", async ({ page, keyManager }) => {
  keyManager.keys = [];
  await page.goto("/keys");

  await expect(page.getByText("No API keys yet. Create one to call a model.")).toBeVisible();
  await expect(page.getByRole("table")).toHaveCount(0);
});

test("creates a key and shows its secret once", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.goto("/keys");

  await page.getByRole("button", { name: "Create new key" }).click();
  const create = page.getByRole("dialog", { name: "Create API Key" });
  await create.getByRole("combobox", { name: "Model" }).click();
  await page.getByRole("option", { name: "models/llama" }).click();
  await create.getByLabel("Description").fill("CI pipeline");
  await create.getByRole("button", { name: "Create", exact: true }).click();

  const created = page.getByRole("dialog", { name: "API Key Created" });
  await expect(created.getByLabel("API Key", { exact: true })).toHaveValue(NEW_SECRET);
  await created.getByRole("button", { name: "Copy", exact: true }).click();
  await expect(created.getByRole("button", { name: "Copied!" })).toBeVisible();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(NEW_SECRET);

  await created.getByRole("button", { name: "I've copied my key" }).click();
  await expect(created).toBeHidden();
  await expect(page.getByRole("row", { name: /CI pipeline/ })).toBeVisible();

  // Gone for good: not left in the page, and not back after a reload.
  expect(await page.content()).not.toContain(NEW_SECRET);
  await page.reload();
  await expect(page.getByRole("row", { name: /CI pipeline/ })).toBeVisible();
  expect(await page.content()).not.toContain(NEW_SECRET);
});

test("revokes a key", async ({ page }) => {
  await page.goto("/keys");
  const row = page.getByRole("row", { name: /Research notebook/ });

  await row.getByRole("button", { name: "Key actions" }).click();
  await page.getByRole("menuitem", { name: "Revoke" }).click();
  const dialog = page.getByRole("dialog", { name: "Revoke API Key?" });
  await expect(dialog).toContainText("Research notebook");
  await dialog.getByRole("button", { name: "Revoke Key" }).click();

  await expect(dialog).toBeHidden();
  await expect(row).toHaveCount(0);
});

test("shows a dismissible banner when a revoke fails, and keeps the key", async ({
  page,
  keyManager,
}) => {
  keyManager.failWith("DELETE", "/api/keys/", 500, "secret store unavailable");
  await page.goto("/keys");
  const row = page.getByRole("row", { name: /Research notebook/ });

  await row.getByRole("button", { name: "Key actions" }).click();
  await page.getByRole("menuitem", { name: "Revoke" }).click();
  await page.getByRole("button", { name: "Revoke Key" }).click();

  const banner = page.getByRole("alert");
  await expect(banner).toContainText("Failed to revoke key");
  await expect(banner).toContainText("secret store unavailable");
  await expect(row).toBeVisible();

  await banner.getByRole("button", { name: "Dismiss" }).click();
  await expect(banner).toHaveCount(0);
});
