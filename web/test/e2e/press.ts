import { type Locator, test } from "@playwright/test";

/**
 * Presses a button once. Now and then Playwright's Firefox delivers the release of
 * a click without the press, so the page never sees a click. Only then it presses
 * again, and leaves a note. Whatever the page did receive counts, answered or not.
 */
export async function press(button: Locator) {
  if (button.page().context().browser()?.browserType().name() !== "firefox") return button.click();
  const heard = await button.evaluateHandle(() => {
    const heard = { down: false, up: false };
    window.addEventListener("mousedown", () => Object.assign(heard, { down: true }), true);
    window.addEventListener("mouseup", () => Object.assign(heard, { up: true }), true);
    return heard;
  });
  await button.click();
  // A press that left the document has arrived.
  const lost = await heard.evaluate(({ down, up }) => up && !down).catch(() => false);
  if (!lost) return;
  test.info().annotations.push({ type: "lost press", description: String(button) });
  await button.click();
}
