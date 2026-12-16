import { expect, test } from "./fixtures";

test.use({ colorScheme: "light" });

test("switches theme and keeps it across a reload", async ({ page }) => {
  const html = page.locator("html");
  await page.goto("/keys");
  await expect(html).not.toHaveClass(/dark/);

  await page.getByRole("button", { name: "Account menu" }).click();
  await page.getByRole("menuitemradio", { name: "Dark mode" }).click();
  await expect(html).toHaveClass(/dark/);

  await page.reload();
  await expect(page.getByRole("heading", { name: "Keys", exact: true })).toBeVisible();
  await expect(html).toHaveClass(/dark/);

  await page.getByRole("button", { name: "Account menu" }).click();
  await expect(page.getByRole("menuitemradio", { name: "Dark mode" })).toBeChecked();
  await page.getByRole("menuitemradio", { name: "Light mode" }).click();
  await expect(html).not.toHaveClass(/dark/);
});
