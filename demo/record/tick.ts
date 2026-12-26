import type { Locator } from "playwright";

/**
 * Ticks, with Pick several on, each of the values that no metric ticked
 * before reads: a press on one that is read would untick it.
 */
export async function tickAll(values: Locator): Promise<void> {
  const count = await values.count();
  for (let i = 0; i < count; i++) {
    const read = await values.nth(i).evaluate((e) => e.getAttribute("aria-pressed") === "true" || e.classList.contains("jv-alike"));
    if (!read) await values.nth(i).click();
  }
}
