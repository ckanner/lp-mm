import { expect, type Page, type Request } from "@playwright/test";
import sample from "../fixtures/operations-new.json" with { type: "json" };
import { reviewOperations } from "./opsJourney";

const origin = "http://127.0.0.1:4176";
type MockReply =
  | { json: unknown; status?: number }
  | { body: Buffer; headers: Record<string, string> }
  | undefined;
export async function openConsole(
  page: Page,
  width: number,
  grants: string[],
  respond: (request: Request, url: URL) => MockReply,
) {
  const profile = {
    role: "operator",
    organization: sample.context.entity,
    principal: "finance",
    account: "",
    grants: ["OPS_CONTEXT", ...grants],
    authorizationVersion: "3",
    tradingLead: false,
    accounts: [],
    csrf: "A".repeat(43),
    expiresAt: new Date(Date.now() + 600000).toISOString(),
  };
  const errors: string[] = [];
  await page.setViewportSize({ width, height: 900 });
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/*", (route) => {
    const req = route.request(),
      url = new URL(req.url());
    if (url.origin !== origin || /demo|Sample/.test(url.pathname)) {
      errors.push("非正式运营路径");
      return route.abort();
    }
    if (!["fetch", "xhr"].includes(req.resourceType())) return route.continue();
    const method = req.method();
    if (method === "GET" && url.pathname === "/ops/v1/session" && !url.search)
      return route.fulfill({ json: profile });
    if (req.headers()["x-csrf-token"] !== profile.csrf || req.headers()["x-account-id"])
      errors.push("会话主体不符");
    if (method === "GET" && url.pathname === "/ops/v1/context" && !url.search)
      return route.fulfill({ json: sample.context });
    const response = respond(req, url);
    if (response) return route.fulfill(response);
    errors.push(`${method} ${url.pathname}`);
    return route.abort();
  });
  await page.goto(`${origin}/app`);
  const button = (name: string | RegExp) =>
    page.getByRole("button", { name, exact: typeof name === "string" });
  const checkpoint = async (state: string) => {
    await reviewOperations(page, width, state);
    expect(errors).toEqual([]);
  };
  return { profile, button, errors, checkpoint };
}
