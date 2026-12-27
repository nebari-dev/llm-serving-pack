import { expect, test } from "./fixtures";

const WIDE = { width: 1024, height: 800 };
const NARROW = { width: 1023, height: 800 };

test("collapses when the window gets narrow and opens again when it is wide", async ({ page }) => {
  const collapse = page.getByRole("button", { name: "Collapse sidebar" });
  const expand = page.getByRole("button", { name: "Expand sidebar" });
  await page.setViewportSize(WIDE);
  await page.goto("/keys");
  await expect(collapse).toBeVisible();

  await page.setViewportSize(NARROW);
  await expect(expand).toBeVisible();

  // The button still opens it, until the window next gets narrow.
  await expand.click();
  await expect(collapse).toBeVisible();
  await page.setViewportSize(WIDE);
  await expect(collapse).toBeVisible();
  await page.setViewportSize(NARROW);
  await expect(expand).toBeVisible();
});

test("starts collapsed on a narrow window, with its links still named", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 800 });
  await page.goto("/");
  await expect(page.getByRole("button", { name: "Expand sidebar" })).toBeVisible();

  await page.getByRole("link", { name: "Keys", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Keys", exact: true })).toBeVisible();
});

test("stays collapsed on a wide window for someone who collapsed it", async ({ page }) => {
  const expand = page.getByRole("button", { name: "Expand sidebar" });
  await page.setViewportSize(WIDE);
  await page.goto("/keys");
  await page.getByRole("button", { name: "Collapse sidebar" }).click();

  await page.setViewportSize(NARROW);
  await expect(expand).toBeVisible();
  await page.setViewportSize(WIDE);
  await expect(expand).toBeVisible();
});
