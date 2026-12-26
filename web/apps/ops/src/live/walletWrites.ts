import * as wire from "@lpmm/contracts/operations";
import { validID } from "@lpmm/contracts/session";
import {
  recoveryDecision,
  type WalletDecision,
  type WalletReceipt,
  walletDecision,
  walletReceipt,
} from "@lpmm/contracts/walletreview";
import type { Access } from "@lpmm/session/identity";
import type { Pointer } from "@lpmm/session/pending";
import { actionNames, statusName } from "./walletLabels";

export type WalletCommand =
  | { kind: "wallet-decide"; applicationId: string; input: Omit<WalletDecision, "operationId"> }
  | {
      kind: "wallet-recover";
      recoveryId: string;
      input: Omit<ReturnType<typeof recoveryDecision>, "operationId">;
    };
export type WalletPage = "walletCustomers" | "walletRecoveries";
const grant = "WALLET_COMPLIANCE";

/** Whoever may open applications, look at the originals and decide. */
export function reviewsCustomers({ profile }: Access) {
  return profile.role === "operator" && profile.grants.includes(grant);
}
/** Whoever may see the two lists. */
export function readsCustomers(access: Access) {
  const { role, grants } = access.profile;
  return (
    reviewsCustomers(access) ||
    ((role === "operator" || role === "ops-reader") && grants.includes("WALLET_CUSTOMER_READ"))
  );
}
export function walletPage(page: Pointer["page"]): page is WalletPage {
  return page === "walletCustomers" || page === "walletRecoveries";
}
export function walletCommand(command?: { kind: string }): command is WalletCommand {
  return command?.kind === "wallet-decide" || command?.kind === "wallet-recover";
}
export const walletTarget = (command: WalletCommand) =>
  command.kind === "wallet-decide" ? command.applicationId : command.recoveryId;

export function prepareWallet(operationId: string, command: WalletCommand) {
  const target = walletTarget(command);
  wire.requireShape(validID(target));
  const rights = { read: grant, grant };
  return command.kind === "wallet-decide"
    ? {
        ...rights,
        page: "walletCustomers" as const,
        path: `/wallet/applications/${target}/decisions`,
        body: JSON.stringify(walletDecision({ ...command.input, operationId })),
      }
    : {
        ...rights,
        page: "walletRecoveries" as const,
        path: `/wallet/recoveries/${target}/decisions`,
        body: JSON.stringify(recoveryDecision({ ...command.input, operationId })),
      };
}

const expired = "复核期限已过，本次决定没有生效。请核对现状，仍需办理时重新发起。";
function outcome({ status, audit }: WalletReceipt, recovers: boolean, act: string) {
  if (status === "SECOND_REVIEW_EXPIRED") return expired;
  if (recovers) {
    if (status === "SECOND_REVIEW_AWAITED")
      return "已记录您的同意，等待另一位合规人员复核。客户的登录和资金权限暂不变化。";
    return act === "AGREE" ? "已通过恢复申请。" : "已拒绝恢复申请。";
  }
  const name = actionNames[act as WalletDecision["action"]];
  if (status === "SECOND_REVIEW_AWAITED")
    return `已发起「${name}」，等待另一位合规人员在七天内决定。申请状态暂不变化。`;
  if (status === "SECOND_REVIEW_REFUSED") return `「${name}」没有获得同意，复核单已关闭。`;
  return `已${name}。申请状态为「${statusName(audit.newValue)}」。`;
}
export function verifyWallet(body: string, page: WalletPage, command?: WalletCommand) {
  const result = wire.read(walletReceipt, body);
  const [, desk, act] = /^WALLET_(KYC|RECOVERY)_([A-Z]+)$/.exec(result.audit.kind) ?? [];
  // A look at a document is on record as well, and it has decided nothing.
  wire.requireShape(act !== undefined && (desk === "RECOVERY") === (page === "walletRecoveries"));
  if (command) {
    const asked = command.kind === "wallet-decide" ? command.input.action : command.input.consent;
    wire.requireShape(result.audit.resourceId === walletTarget(command) && act === asked);
  }
  return {
    ...result,
    walletNote: outcome(result, desk === "RECOVERY", act),
    walletExpired: result.status === "SECOND_REVIEW_EXPIRED",
  };
}

const refusals = new Map([
  ["409:KYC_STALE", "申请已有新版本或状态已变化，本次没有提交。请按下方最新内容重新核对。"],
  ["409:CONFLICT", "申请已由他人处理或已不能办理，本次没有提交。请按下方最新内容核对。"],
  ["409:SECOND_REVIEW_PENDING", "已有一张两人复核单等待决定，不能再发起。请先处理那一张。"],
  ["409:KYC_REQUEST_OPEN", "身份核验还有结果未知的请求，暂时不能办理。请等待查询结果后再试。"],
  ["409:KYC_BANK_OPEN", "银行侧仍有这位客户的账户，不能终止。请先完成银行侧核查。"],
  ["409:KYC_DISPUTED", "身份核验机构对这位客户的结论互相矛盾，不能恢复。请先向机构核实。"],
  ["409:REFERENCE_LOST", "身份核验机构查不到原编号，不能重新送核。请先向机构核实。"],
  ["409:PREVIEW_UNAVAILABLE", "本机暂时不能预览附件，不能通过。请联系运维恢复预览后再审。"],
  ["409:KYC_REVIEW_INCOMPLETE", "清单没有逐项确认，或还有附件没有看完每一页，本次没有通过。"],
  [
    "409:FIRST_REVIEW_LAPSED",
    "第一位的同意已失效，本次没有生效。请先对原复核单选「不同意」，再重新发起。",
  ],
  ["409:SAME_PERSON", "您已是第一位，同一人不能再次同意。须由另一位合规人员决定。"],
  ["409:RECOVERY_STALE", "这份恢复申请的同意情况已变化，本次没有提交。请按下方最新内容重新核对。"],
  ["409:ATTACHMENT_NOT_READY", "身份证明还没有通过安全检测，或已被删除，暂时不能同意。"],
  ["409:NO_ENROLLED_DOCUMENT", "没有可比对的开户证件，不能同意。请拒绝申请，并通过其他渠道核实。"],
  ["409:DOCUMENTS_NOT_VIEWED", "还有证件没有看完每一页，本次没有同意。"],
  ["422:KYC_UNREADABLE", "本机看不到资料内容，不能作出这项决定。请联系运维核对密钥。"],
  ["422:INVALID_CONFIG", "提交内容不完整或格式不符，本次没有提交。"],
  ["404:NOT_FOUND", "没有找到这份申请，本次没有提交。请返回名单重新查找。"],
]);
export const walletRefusal = (status: number, code: string) => refusals.get(`${status}:${code}`);
/**
 * Nothing is on record under that number yet. The request can still arrive, and it takes
 * effect if the state that it names is still the current one. So the number stays until
 * whoever has sent it gives it up.
 */
export const notFound = "暂未查到，先前请求仍可能生效，请刷新核对。";
export const givenUp = "已放弃原操作号，先前请求仍可能生效。请按下方最新内容核对后再办理。";
