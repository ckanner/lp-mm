import type { Options, Reply } from "@lpmm/session/identity";
import { fireEvent, screen } from "@testing-library/react";
import { vi } from "vitest";
import sample from "../../../test/fixtures/wallet-review.json";
import type { Desk } from "../src/live/navigation";
import { operator, reply } from "./operator";

type Client = ReturnType<typeof operator>;
type Answer = Reply | Promise<Reply> | undefined;
export type Routes = Record<string, (body: Record<string, string>, query: string) => Answer>;
export { reply, sample };
export const paper = "00000000-0000-4000-8000-000000000001";
export const proof = "00000000-0000-4000-8000-000000000002";
export const first = "SYNTHETICAPPLICATION000001";
export const second = "SYNTHETICAPPLICATION000002";
export const lost = "SYNTHETICRECOVERY000000001";

export const reviewer = (principal = "compliance-b", grants = ["WALLET_COMPLIANCE"]) =>
  operator({ principal, grants, accounts: [] });
export const reader = () =>
  operator({ role: "ops-reader", principal: "viewer", grants: ["WALLET_CUSTOMER_READ"] });

/** Answers what the test has prepared, and refuses everything else. */
export function serve(client: Client, routes: Routes) {
  client.request.mockImplementation(async (path: string, options: Options = {}) => {
    const { body, query } = options;
    const answer = routes[`${body === undefined ? "GET" : "POST"} ${path}`]?.(
      body === undefined ? {} : JSON.parse(body),
      String(query ?? ""),
    );
    if (!answer) throw new Error(`没有准备 ${path}`);
    return answer;
  });
  return client;
}
export function desk(client: Client, patch: Partial<Desk> = {}) {
  return { access: client, target: "", submit: vi.fn(), open: vi.fn(), ...patch } as Desk & {
    submit: ReturnType<typeof vi.fn>;
    open: ReturnType<typeof vi.fn>;
  };
}
/** The bodies that were sent to one place, in order. */
export const sent = (client: Client, path: string) =>
  client.request.mock.calls.flatMap(([to, options]) =>
    to === path && options?.body !== undefined ? [JSON.parse(options.body)] : [],
  );
export const reads = (client: Client, path: string) =>
  client.request.mock.calls.filter(([to, options]) => to === path && options?.body === undefined)
    .length;

export const receipt = (
  operationId: string,
  actor: string,
  audit: Partial<typeof sample.decided.audit>,
  status = "APPLIED",
) => ({
  ...sample.decided,
  operationId,
  status,
  audit: { ...sample.decided.audit, operationId, actor, ...audit },
});
export const image = (page: string, pages = "3", plain = "false"): Reply => ({
  status: 200,
  body: `data:image/png;base64,${btoa(`page-${page}`)}`,
  sheet: { pages, plain, expiresAt: "2026-12-20T08:02:01.000Z" },
});
export const problem = (status: number, code: string) => reply({ code, requestId: "R1" }, status);
export const plainFields = (
  body: Record<string, string>,
  actor: string,
  fields: { field: string; value: string }[],
) =>
  reply({
    receipt: receipt(String(body["operationId"]), actor, {
      kind: "WALLET_VIEW_FIELDS",
      resourceId: String(body["applicationId"]),
      newValue: `${body["section"]} ${body["ownerId"]}`.trim(),
    }),
    disclosure: {
      section: body["section"],
      ownerId: body["ownerId"],
      fields,
      expiresAt: "2026-12-20T08:02:01.000Z",
    },
  });

export const button = (name: string | RegExp) => screen.getByRole("button", { name });
export const click = (name: string | RegExp) => fireEvent.click(button(name));
export const enter = (label: string | RegExp, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
export function leave(hidden = true) {
  Object.defineProperty(document, "hidden", { configurable: true, value: hidden });
  document.dispatchEvent(new Event("visibilitychange"));
}
