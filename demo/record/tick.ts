import type { FrameLocator, Locator, Page } from "playwright";

/**
 * Picks each of the values that no metric picked before reads: a press on one
 * that is picked would leave it out.
 */
export async function tickAll(values: Locator): Promise<void> {
  const count = await values.count();
  for (let i = 0; i < count; i++) {
    const read = await values.nth(i).evaluate((e) => e.getAttribute("aria-pressed") === "true" || e.classList.contains("jv-alike"));
    if (!read) await values.nth(i).click();
  }
}

/** Adds the metrics picked, by the button of one or of several. */
export async function addPicked(on: Page | FrameLocator): Promise<void> {
  await on.locator("#pick-add:visible, #pick-list-add:visible").click();
}

/**
 * The first value of each metric that Pick values offers: the others of a
 * list or a column are offered as the very same metric.
 */
export async function metricsOf(on: Page | FrameLocator, values: Locator): Promise<{ value: Locator; path: string }[]> {
  const seen = new Map<string, Locator>();
  const count = await values.count();
  for (let i = 0; i < count; i++) {
    await values.nth(i).click();
    const path = (await on.locator("#pick-path").textContent()) ?? "";
    if (!seen.has(path)) seen.set(path, values.nth(i));
    await on.locator("#pick-close").click();
  }
  return [...seen].map(([path, value]) => ({ path, value }));
}

/** The formats that Pick values offers, by their names in its select. */
export async function formats(on: Page | FrameLocator): Promise<string[]> {
  return on.locator("#pick-format option").evaluateAll((all) => all.map((option) => option.getAttribute("value") ?? ""));
}

/** Chooses a format, whose select the page shows as a list of its own, and waits for its values. */
export async function chooseFormat(on: Page | FrameLocator, format: string): Promise<void> {
  // Undo shows the select again a frame later, and it takes no choice before.
  await on.locator("#pick-format-part").waitFor();
  await on.locator("#pick-format").evaluate((e, value) => {
    Object.assign(e, { value }).dispatchEvent(new Event("change", { bubbles: true }));
  }, format);
  if (format !== "prometheus") await on.locator("#pick-tree .jv-pick").first().waitFor();
}
