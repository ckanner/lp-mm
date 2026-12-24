import type { Page } from "@playwright/test";

// Chromium can swap its certificate verifier while it starts, which aborts the
// first navigation. Only that abort is repeated, once, before anyone signs in.
export async function open(page: Page, url: string) {
  try {
    await page.goto(url);
  } catch (error) {
    if (!(error instanceof Error && error.message.includes("net::ERR_CERT_VERIFIER_CHANGED")))
      throw error;
    await page.goto(url);
  }
}
