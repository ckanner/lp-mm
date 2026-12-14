// In Playwright's macOS WebKit, Tab skips native buttons by default.
// Option-Tab visits them. Always leave focus movement to the browser.
export function buttonTab(browser: string, reverse = false) {
  const option = browser === "webkit" && process.platform === "darwin";
  return `${option ? "Alt+" : ""}${reverse ? "Shift+" : ""}Tab`;
}
