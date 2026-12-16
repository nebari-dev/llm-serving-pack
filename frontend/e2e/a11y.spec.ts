import AxeBuilder from "@axe-core/playwright";
import type { Page } from "@playwright/test";

import { expect, test } from "./fixtures";

const TAGS = ["wcag2a", "wcag2aa", "wcag21aa"];

/**
 * Known violations, left out of every scan. Keep each one to the narrowest
 * selector, with why it is here and when to look at it again. Fix a violation
 * in our own markup instead of adding it.
 */
const EXCLUDED = [
  // aria-hidden-focus. Base UI puts empty, focusable, aria-hidden spans around
  // an open menu. They pass focus on as soon as they get it, so nobody lands
  // on one, and we don't render them. Review by June 30, 2027: drop this line
  // and see if @base-ui/react still needs it.
  "[data-base-ui-focus-guard]",
];

/** Fails on any WCAG A or AA violation axe finds, color contrast included. */
async function expectNoViolations(page: Page) {
  // A half-faded dialog reads as low contrast, so let transitions finish.
  await page.waitForFunction(() =>
    document.getAnimations().every((a) => a.playState !== "running"),
  );
  const axe = new AxeBuilder({ page }).withTags(TAGS);
  for (const selector of EXCLUDED) {
    axe.exclude(selector);
  }
  const { violations } = await axe.analyze();
  const found = violations.flatMap((v) =>
    v.nodes.map((n) => `${v.id}: ${n.target.join(" ")}\n  ${n.failureSummary}`),
  );
  expect(found).toEqual([]);
}

async function openRowAction(page: Page, name: string) {
  await page.getByRole("button", { name: "Key actions" }).click();
  await page.getByRole("menuitem", { name }).click();
}

async function openCreate(page: Page) {
  await page.getByRole("button", { name: "Create new key" }).click();
  await expect(page.getByRole("dialog", { name: "Create API Key" })).toBeVisible();
}

for (const colorScheme of ["light", "dark"] as const) {
  test.describe(`${colorScheme} theme`, () => {
    // With no saved preference the app follows the OS.
    test.use({ colorScheme });

    test.beforeEach(async ({ page }) => {
      await page.goto("/keys");
      await expect(page.getByRole("row", { name: /Research notebook/ })).toBeVisible();
      await expect(page.locator("html")).toHaveClass(colorScheme === "dark" ? /dark/ : /^$/);
    });

    test("Models page", async ({ page }) => {
      await page.goto("/");
      await expect(page.getByRole("table", { name: "Models" })).toBeVisible();
      await expectNoViolations(page);
    });

    test("Keys page", async ({ page }) => {
      await expectNoViolations(page);
    });

    test("Keys page with no keys", async ({ page, keyManager }) => {
      keyManager.keys = [];
      await page.reload();
      await expect(page.getByText(/No API keys yet/)).toBeVisible();
      await expectNoViolations(page);
    });

    test("account menu", async ({ page }) => {
      await page.getByRole("button", { name: "Account menu" }).click();
      await expect(page.getByRole("menu")).toBeVisible();
      await expectNoViolations(page);

      await page.getByRole("menuitem", { name: "Sign out" }).hover();
      await expectNoViolations(page);
    });

    test("key actions menu", async ({ page }) => {
      await page.getByRole("button", { name: "Key actions" }).click();
      await expect(page.getByRole("menu")).toBeVisible();
      await expectNoViolations(page);

      await page.getByRole("menuitem", { name: "Revoke" }).hover();
      await expectNoViolations(page);
    });

    test("create dialog", async ({ page }) => {
      await openCreate(page);
      await expectNoViolations(page);
    });

    test("create dialog with an error", async ({ page }) => {
      await openCreate(page);
      await page.getByRole("button", { name: "Create", exact: true }).click();
      await expect(page.getByText("Please select a model.")).toBeVisible();
      await expectNoViolations(page);
    });

    test("key created dialog", async ({ page }) => {
      await openCreate(page);
      await page.getByRole("combobox", { name: "Model" }).click();
      await page.getByRole("option", { name: "models/llama" }).click();
      await page.getByRole("button", { name: "Create", exact: true }).click();
      await expect(page.getByRole("dialog", { name: "API Key Created" })).toBeVisible();
      await expectNoViolations(page);
    });

    test("rename dialog", async ({ page }) => {
      await openRowAction(page, "Rename");
      await expect(page.getByRole("dialog", { name: "Rename API key" })).toBeVisible();
      await expectNoViolations(page);
    });

    test("revoke dialog", async ({ page }) => {
      await openRowAction(page, "Revoke");
      await expect(page.getByRole("dialog", { name: "Revoke API Key?" })).toBeVisible();
      await expectNoViolations(page);
    });

    test("error banner", async ({ page, keyManager }) => {
      keyManager.failWith("DELETE", "/api/keys/", 500, "secret store unavailable");
      await openRowAction(page, "Revoke");
      await page.getByRole("button", { name: "Revoke Key" }).click();
      await expect(page.getByRole("alert")).toBeVisible();
      await expectNoViolations(page);
    });
  });
}
