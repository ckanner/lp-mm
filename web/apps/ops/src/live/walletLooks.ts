import * as wire from "@lpmm/contracts/operations";
import {
  fieldLook,
  fieldView,
  type PlainFields,
  paperPage,
  paperView,
  readSized,
  type WalletReceipt,
  walletReceipt,
} from "@lpmm/contracts/walletreview";
import type { Access, Reply } from "@lpmm/session/identity";
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

/** How long anything that was opened stays on the page. */
export const lookTime = 120000;
export type FieldRequest = Omit<ReturnType<typeof fieldView>, "operationId">;
export type PaperRequest = Omit<ReturnType<typeof paperView>, "operationId">;
export type PaperImage = Readonly<{ address: string; page: number; pages: number; plain: boolean }>;

/** The look did not give anything, and the server has said why. */
export class LookRefused extends Error {}

const refusals = new Map([
  ["429:VIEW_LIMITED", "已达到查看次数上限，暂时不能查看。请稍后再试，急需时联系合规负责人。"],
  ["429:PREVIEW_BUSY", "正在处理另一份附件，请稍候几秒再打开。本次已计入查看次数。"],
  ["429:RATE_LIMITED", "请求过于频繁，本次未受理。请稍后再打开。"],
  ["404:NOT_FOUND", "没有找到这项内容。请刷新申请后核对。"],
  ["409:CONFLICT", "申请已处理完毕，不能再查看。请刷新核对结果。"],
  ["409:PREVIEW_UNAVAILABLE", "本机暂时不能预览附件。请联系运维恢复，期间不能通过申请。"],
  ["409:PREVIEW_FAILED", "这一页没有转换成功。请再试一次，仍不成功时请联系运维。"],
  ["409:DOCUMENT_UNAVAILABLE", "附件取不到，或与登记的不符。请联系运维核查，不要据此作出决定。"],
  ["409:ATTACHMENT_NOT_READY", "附件还没有通过安全检测，或已被删除，不能查看。"],
  ["422:KYC_UNREADABLE", "本机看不到这份内容。请联系运维核对密钥。"],
  ["422:DOCUMENT_ENCRYPTED", "附件加了密码，无法查看。请拒绝申请并要求客户重新提交。"],
  ["422:DOCUMENT_UNREADABLE", "附件已损坏，无法查看。请拒绝申请并要求客户重新提交。"],
  ["422:DOCUMENT_TOO_MANY_PAGES", "附件页数超过上限，无法查看。请要求客户拆分后重新提交。"],
  ["422:DOCUMENT_TOO_LARGE", "附件的页面尺寸过大，无法查看。请要求客户重新提交。"],
  ["422:NO_SUCH_PAGE", "没有这一页。"],
  ["422:INVALID_CONFIG", "依据编号或页码不符，本次没有查看。"],
]);
const left = "页面曾切到后台或准备打印，内容已清除。重新打开会另计一次。";
const recorded = "上次的查看已登记，但内容没有送达本页，也不会补发。需要时请重新打开，会另计一次。";

function verify(
  receipt: WalletReceipt,
  access: Access,
  operationId: string,
  expected: { kind: string; resourceId: string; newValue: string },
) {
  const { audit } = receipt;
  wire.requireShape(
    receipt.operationId === operationId &&
      receipt.status === "APPLIED" &&
      audit.actor === access.profile.principal &&
      audit.kind === expected.kind &&
      audit.resourceId === expected.resourceId &&
      audit.newValue === expected.newValue,
  );
}
function refuse(reply: Reply): never {
  const { code } = wire.read(wire.issue, reply.body);
  const message = refusals.get(`${reply.status}:${code}`);
  // Anything else leaves open whether the look was recorded.
  throw message ? new LookRefused(message) : new Error("查看结果未知");
}
export async function lookFields(
  access: Access,
  input: FieldRequest,
  operationId: string,
  signal: AbortSignal,
): Promise<PlainFields> {
  const body = JSON.stringify(fieldView({ ...input, operationId }));
  const reply = await access.request("/wallet/field-views", { body, signal });
  if (reply.status !== 200) refuse(reply);
  const { receipt, disclosure } = readSized(fieldLook, reply.body, 512 * 1024);
  verify(receipt, access, operationId, {
    kind: "WALLET_VIEW_FIELDS",
    resourceId: input.applicationId,
    newValue: `${input.section} ${input.ownerId}`.trim(),
  });
  if (!disclosure) throw new LookRefused(recorded);
  wire.requireShape(disclosure.section === input.section && disclosure.ownerId === input.ownerId);
  return disclosure.fields;
}
export async function lookPaper(
  access: Access,
  input: PaperRequest,
  operationId: string,
  signal: AbortSignal,
): Promise<PaperImage> {
  const body = JSON.stringify(paperView({ ...input, operationId }));
  const reply = await access.request("/wallet/attachment-views", { body, signal });
  if (reply.status !== 200) refuse(reply);
  if (!reply.sheet) {
    verify(wire.read(walletReceipt, reply.body), access, operationId, {
      kind: "WALLET_VIEW_PAPER",
      resourceId: input.recoveryId || input.applicationId,
      newValue: `${input.attachmentId}:${input.page}`,
    });
    throw new LookRefused(recorded);
  }
  const { pages, plain } = paperPage(reply.sheet);
  const page = Number(input.page);
  wire.requireShape(page <= pages);
  return { address: reply.body, page, pages, plain };
}

/**
 * Leaving hides everything at once. A second window beside this one does not, because
 * documents are compared with other records, and every new look counts.
 */
export function watchLeaving(leave: () => void) {
  const hidden = () => {
    if (document.hidden) leave();
  };
  window.addEventListener("pagehide", leave);
  window.addEventListener("beforeprint", leave);
  document.addEventListener("visibilitychange", hidden);
  return () => {
    window.removeEventListener("pagehide", leave);
    window.removeEventListener("beforeprint", leave);
    document.removeEventListener("visibilitychange", hidden);
  };
}

type Send<I, T> = (
  access: Access,
  input: I,
  operationId: string,
  signal: AbortSignal,
) => Promise<T>;
type Attempt<I> = Readonly<{ input: I; operationId: string }>;
type State<I, T> = {
  value?: T;
  busy?: I;
  notice?: string;
  /** Nobody knows what became of this one. It can only go again under its number. */
  open?: Attempt<I>;
};

/** One look at a time. The content is in this state and nowhere else. */
export function useLook<I, T>(access: Access, send: Send<I, T>, seen?: (value: T) => void) {
  const [state, show] = useState<State<I, T>>({});
  const running = useRef<AbortController | null>(null);
  const timer = useRef(0);
  const stop = useCallback(() => {
    running.current?.abort();
    running.current = null;
    window.clearTimeout(timer.current);
  }, []);
  useEffect(() => stop, [stop]);
  useLayoutEffect(
    () =>
      watchLeaving(() => {
        stop();
        show((prior) => (prior.value || prior.busy ? { notice: left } : prior));
      }),
    [stop],
  );
  async function run({ input, operationId }: Attempt<I>) {
    if (running.current || document.hidden) return;
    const controller = new AbortController();
    running.current = controller;
    window.clearTimeout(timer.current);
    show({ busy: input });
    const end = Date.now() + lookTime;
    try {
      const value = await send(access, input, operationId, controller.signal);
      if (controller.signal.aborted) return;
      timer.current = window.setTimeout(
        () => show({ notice: "已满两分钟，内容已清除。重新打开会另计一次。" }),
        end - Date.now(),
      );
      show({ value });
      seen?.(value);
    } catch (error) {
      if (controller.signal.aborted) return;
      show(
        error instanceof LookRefused
          ? { notice: error.message }
          : {
              notice: "没有收到结果。请用原编号重试，不会重复计次。",
              open: { input, operationId },
            },
      );
    } finally {
      if (running.current === controller) running.current = null;
    }
  }
  return {
    ...state,
    look: (input: I) => run({ input, operationId: crypto.randomUUID() }),
    retry: () => (state.open ? run(state.open) : undefined),
    close() {
      stop();
      show({});
    },
  };
}
