import { movementReceipt, file as verifiedFile } from "@lpmm/contracts/books";
import { label } from "@lpmm/contracts/movements";
import * as wire from "@lpmm/contracts/operations";
import { cashPattern, issuePattern } from "@lpmm/contracts/reconboard";
import { type Disclosure, disclosure as verifiedNumber } from "@lpmm/contracts/registry";
import { validID } from "@lpmm/contracts/session";
import type { Section } from "@lpmm/operations/configuration";
import type { Access, Reply } from "@lpmm/session/identity";
import { type Pointer, pending } from "@lpmm/session/pending";
import {
  type Correction,
  checkCorrection,
  correctionPermission,
  type Download,
  type ExportCommand,
  materialize,
  prepareCorrection,
  prepareExport,
  verifyCorrection,
  verifyExport,
} from "./bookActions";
import { exact, type Pin } from "./Items";
import { canRegister, type Payment } from "./movements";
import {
  approved,
  type DisclosureRequest,
  prepareDisclosure,
  prepareMovement,
  type RegistrationRequest,
  verifyDisclosure,
  verifyMovement,
} from "./movementWrites";
import {
  lead,
  type PolicyCommand,
  preparePolicy,
  rulePermission,
  setupAccess,
  verifyPolicy,
} from "./policy";
import { type RecipientCommand, recipientDispatch, verifyRecipient } from "./recipient";
import { type ReconAction, reconAction, verifyRecon } from "./reconWrites";
import {
  directoryScope,
  grants,
  type Registration,
  registration,
  verifyRegistration,
} from "./registry";
import { canResume, type ResumeCommand, verifyResume } from "./resume";
import {
  checkDelivery,
  type Progress,
  ReviewReadIssue,
  type ReviewReceipt,
  reviewReader,
} from "./reviewPages";
import {
  notFound,
  prepareWallet,
  reviewsCustomers,
  verifyWallet,
  type WalletCommand,
  walletCommand,
  walletPage,
  walletRefusal,
} from "./walletWrites";

export const reviewReasons = {
  OVERDUE: "已到履约期限",
  EARLY_DELIVERY: "收款未齐时已交付",
  REVERSED: "原核销已冲回",
  DISPUTED: "履约存在争议",
} as const;

export const allocationPurpose = {
  RECEIPT: "收款",
  DELIVERY: "交付",
  DEPOSIT: "预存抵付",
};
type Input<T extends wire.Decoder<unknown>> = Omit<ReturnType<T>, "operationId">;
export type StaffMember = ReturnType<typeof wire.staffMember>;
export type Command =
  | ReconAction
  | ExportCommand
  | Correction
  | PolicyCommand
  | RecipientCommand
  | Registration
  | { kind: "staff"; current: StaffMember; input: Input<typeof wire.staffChange> }
  | { kind: "user"; input: Input<typeof wire.userChange> }
  | { kind: "change"; section: Section; input: Input<typeof wire.change> }
  | RegistrationRequest
  | DisclosureRequest
  | {
      kind: "reverse";
      sourceId: string;
      purpose: ReturnType<typeof wire.cashPage>["sources"][number]["purpose"];
      original: Pick<ReturnType<typeof wire.journal>, "amount" | "asset" | "debit" | "credit">;
      input: Input<typeof wire.reversal>;
    }
  | { kind: "follow"; batch: string; input: Input<typeof wire.followup> }
  | { kind: "review"; externalId: string; clientId: string; input: Input<typeof wire.review> }
  | ResumeCommand
  | WalletCommand
  | {
      kind: "allocate";
      sourceAccount: string;
      asset: string;
      party: string;
      purpose: keyof typeof allocationPurpose;
      input: Input<typeof wire.allocation>;
    };
type Dispatch = Readonly<{
  path: string;
  read: string;
  grant: string;
  page: Pointer["page"];
  body: string;
}>;
export type Outcome =
  /** Absent: the server has no record of it so far. */
  | { kind: "unknown"; pointer: Pointer; note?: string; declined?: boolean; absent?: boolean }
  | {
      kind: "saved" | "rejected";
      pointer: Pointer;
      message: string;
      disclosure?: Disclosure;
      payment?: Payment;
      controlVersion?: string;
      resource?: string;
      pin?: Pin;
      download?: Download;
      review?: ReviewReceipt;
    };

export function authorized(access: Access, grant: string) {
  const { grants } = access.profile;
  if (!grants.includes(grant)) return false;
  if (
    ["STAFF_READ", "AUDIT_READ", "HEALTH_READ", "REGISTRY_READ", "BENEFICIARY_READ"].includes(
      grant,
    ) &&
    !grants.includes("OPS_CONTEXT")
  )
    return false;
  return (
    !["RISK_READ", "EXTERNAL_READ", "RECON_READ", "STAFF_READ", "AUDIT_READ"].includes(grant) ||
    (grants.includes("OPS_ALL_PARTIES") && grants.includes("OPS_ALL_ACCOUNTS"))
  );
}
export function writable(access: Access, read: string, grant: string) {
  return (
    access.profile.role === "operator" && authorized(access, read) && authorized(access, grant)
  );
}
export function managed(access: Access) {
  return access.profile.role === "operator" && authorized(access, "USER_ADMIN")
    ? access.profile.accounts.filter((account) => !account.internal)
    : [];
}
export function canManageStaff(access: Access, row: StaffMember) {
  return (
    writable(access, "STAFF_READ", "STAFF_ADMIN") &&
    row.editable &&
    !row.tradingLead &&
    row.principal !== access.profile.principal
  );
}
function validStaffUpdate(access: Access, command: Extract<Command, { kind: "staff" }>) {
  const { current, input } = command;
  return (
    canManageStaff(access, current) &&
    input.principal === current.principal &&
    input.expectedVersion === current.version &&
    (current.role === "dealer") === (input.role === "dealer") &&
    (!input.unlock || current.locked) &&
    (current.role !== input.role || current.enabled !== input.enabled || input.unlock)
  );
}
function prepare(operationId: string, command: Command, access: Access): Dispatch {
  if (command.kind === "move") return prepareMovement(access, operationId, command);
  if (command.kind === "payee") return prepareDisclosure(access, operationId, command);
  if (command.kind === "observe" || command.kind === "explain")
    return reconAction(access, operationId, command);
  if (command.kind === "export") return prepareExport(access, operationId, command);
  if (command.kind === "correct") return prepareCorrection(access, operationId, command);
  if (command.kind === "recipient") return recipientDispatch(access, operationId, command);
  if (command.kind === "registry") return registration(access, operationId, command);
  if (walletCommand(command)) return prepareWallet(operationId, command);
  if (
    command.kind === "halt" ||
    command.kind === "rule" ||
    command.kind === "restore" ||
    command.kind === "resume"
  )
    return preparePolicy(access, operationId, command);
  const payload = { ...command.input, operationId };
  switch (command.kind) {
    case "staff":
      return {
        page: "staff",
        path: "/staff",
        read: "STAFF_READ",
        grant: "STAFF_ADMIN",
        body: JSON.stringify(wire.staffChange(payload)),
      };
    case "user":
      return {
        page: "users",
        path: "/customer-users",
        read: "USER_ADMIN",
        grant: "USER_ADMIN",
        body: JSON.stringify(wire.userChange(payload)),
      };
    case "change":
      wire.requireShape(!command.input.resourceId.startsWith("PAIR_SETUP-"));
      wire.requireShape(!/^(?:RATING|QUOTE_TEMPLATE|SCHEDULE)-/.test(command.input.resourceId));
      return {
        page: command.section,
        path: "/configuration/changes",
        read: "CONFIG_READ",
        grant: command.input.resourceId,
        body: JSON.stringify(wire.change(payload)),
      };
    case "reverse":
      wire.requireShape(
        command.input.expectedVersion === "1" &&
          label(command.input.proof) &&
          label(command.input.reason),
      );
      return {
        page: "cash-reversal",
        path: "/reversals",
        read: "CASH_READ",
        grant: "CASH_REVERSE",
        body: JSON.stringify(wire.reversal(payload)),
      };
    case "follow":
      wire.requireShape(validID(command.batch));
      return {
        page: "differences",
        path: `/reconciliations/${command.batch}/findings/${command.input.findingId}/notes`,
        read: "RECON_READ",
        grant: "RECON_FOLLOWUP",
        body: JSON.stringify(wire.followup(payload)),
      };
    case "review":
      wire.requireShape(validID(command.externalId));
      return {
        page: "review",
        path: `/external-orders/${command.externalId}/review`,
        read: "EXTERNAL_READ",
        grant: "EXTERNAL_REVIEW",
        body: JSON.stringify(wire.review(payload)),
      };
    case "hedge-resume":
      wire.requireShape(validID(command.externalId));
      return {
        page: "review",
        path: `/external-orders/${command.externalId}/resume`,
        read: "EXTERNAL_READ",
        grant: "RESUME_SENDING",
        body: JSON.stringify(wire.hedgeResume(payload)),
      };
    case "allocate":
      return {
        page: "settlement",
        path: "/allocations",
        read: "SETTLEMENT_READ",
        grant: "SETTLEMENT_ALLOCATE",
        body: JSON.stringify(wire.allocation(payload)),
      };
  }
}

function verifiedAllocation(body: string, command?: Extract<Command, { kind: "allocate" }>) {
  const result = wire.read(wire.allocated, body);
  const { current: row, audit } = result;
  wire.requireShape(
    audit.section === "settlement" &&
      audit.kind === "SETTLEMENT_ALLOCATE" &&
      audit.resourceId === row.id &&
      audit.version === row.version &&
      (audit.newValue === row.state || (row.dueAt === undefined && audit.newValue === row.version)),
  );
  const matches = row.allocations.filter((claim) => claim.operationId === result.operationId);
  const claim = matches[0];
  wire.requireShape(!!claim && matches.length === 1);
  wire.requireShape(new Set(row.sources.map((item) => item.id)).size === row.sources.length);
  const source = row.sources.find((item) => item.id === claim.source);
  if (row.allocationOnly !== undefined) {
    wire.requireShape(
      row.allocationOnly === true &&
        row.allocations.length === 1 &&
        row.sources.length <= 1 &&
        !row.nextCursor,
    );
  }
  // An older receipt can prove the allocation, but its first
  // historical page may have omitted that source. Only accept it on lookup.
  if (source) {
    wire.requireShape(!audit.currency || audit.currency === source.asset);
    wire.requireShape(exact(claim.amount, source.scale) <= exact(source.amount, source.scale));
  } else wire.requireShape(!command && row.allocationOnly === true && row.sources.length === 0);
  if (command)
    wire.requireShape(
      row.dueAt !== undefined &&
        row.id === command.input.obligationId &&
        claim.source === command.input.source &&
        source?.journal === command.input.journal &&
        // Compare the selected alias in memory, without adding it to the command body.
        row.sources.every((item) => item.account !== undefined) &&
        source.account === command.sourceAccount &&
        source.asset === command.asset &&
        row.party === command.party &&
        source.purpose === command.purpose &&
        exact(claim.amount, 18) === exact(command.input.amount, 18),
    );
  const settlementNote =
    source && !source.account
      ? "历史回执未附来源账户，请按履约单重新查询。"
      : row.allocationOnly
        ? source
          ? "仅含本次核销，请按履约单核查完整记录。"
          : "历史凭据未随附，请按履约单重新查询。"
        : "";
  const purpose = source?.purpose;
  const applied = purpose
    ? `${allocationPurpose[purpose]} ${claim.amount} ${source.asset}（${row.id}，来源 ${source.id}）。` +
      (purpose === "DEPOSIT" ? "已抵付部分从预存本金扣除，不重复入账。" : "")
    : "历史回执未附用途，请按履约单重新查询。";
  const reviewNote =
    row.state !== "REVIEW"
      ? ""
      : row.reviewReason
        ? `回执记载待复核（${reviewReasons[row.reviewReason]}），本次核销未释放占用。请勿重复交付。`
        : "历史回执未记录复核原因，请查当前履约单。";
  return { ...result, settlementNote: applied + reviewNote + settlementNote };
}

function verify(body: string, pointer: Pointer, principal: string, command?: Command) {
  const { page, operationId } = pointer;
  switch (page) {
    case "movements":
      return verifyMovement(body, command?.kind === "move" ? command : undefined);
    case "payee":
      return verifyDisclosure(body, command?.kind === "payee" ? command : undefined);
    case "reconboard":
      return verifyRecon(
        body,
        command && (command.kind === "observe" || command.kind === "explain") ? command : undefined,
      );
    case "balances":
      return verifyExport(body, command?.kind === "export" ? command : undefined);
    case "journals":
      return verifyCorrection(body, command?.kind === "correct" ? command : undefined);
    case "halt":
    case "rules":
      return verifyPolicy(
        body,
        page,
        command &&
          (command.kind === "halt" ||
            command.kind === "rule" ||
            command.kind === "restore" ||
            command.kind === "resume")
          ? command
          : undefined,
      );
    case "recipients":
      return verifyRecipient(body, command?.kind === "recipient" ? command : undefined);
    case "dictionaries":
    case "accounts":
    case "externals":
      return verifyRegistration(body, page, command?.kind === "registry" ? command : undefined);
    case "staff": {
      const result = wire.read(wire.userChanged, body),
        row = result.audit;
      wire.requireShape(
        row.section === "users" && row.kind === "STAFF_ADMIN" && row.resourceId !== principal,
      );
      if (command?.kind === "staff")
        wire.requireShape(
          row.resourceId === command.input.principal &&
            BigInt(row.version) > BigInt(command.input.expectedVersion),
        );
      return result;
    }
    case "users": {
      const result = wire.read(wire.userChanged, body),
        row = result.audit;
      wire.requireShape(
        row.section === "users" && row.kind === "USER_ADMIN" && row.resourceId !== principal,
      );
      if (command?.kind === "user")
        wire.requireShape(
          row.resourceId === command.input.principal &&
            BigInt(row.version) > BigInt(command.input.expectedVersion),
        );
      return result;
    }
    case "cash-reversal":
    case "cash": {
      const result = wire.read(movementReceipt, body);
      const { journal: row, current, audit } = result;
      // Legacy "cash" pointers predate movement receipts. Never infer a new
      // registration or a treasury action from a customer history pointer.
      wire.requireShape(!!row && (page !== "cash" || !current));
      if (page === "cash-reversal" || row.reverses) {
        checkCorrection(result);
        if (command?.kind === "reverse") {
          const { original, input } = command;
          wire.requireShape(
            row.reverses === input.journalId &&
              row.source === command.sourceId &&
              row.proof === input.proof &&
              row.reason === input.reason &&
              (!current || current.kind === command.purpose) &&
              row.asset === original.asset &&
              row.amount === original.amount &&
              row.debit === original.credit &&
              row.credit === original.debit,
          );
        }
      } else {
        wire.requireShape(
          audit.section === "cash" &&
            audit.kind === "CASH_REGISTER" &&
            audit.version === "1" &&
            row.version === "1" &&
            audit.currency === row.asset &&
            cashPattern.test(row.id) &&
            !!row.debit.trim() &&
            !!row.credit.trim() &&
            row.debit !== row.credit &&
            audit.resourceId === row.source &&
            audit.oldValue === "0" &&
            audit.newValue === row.amount &&
            audit.reason === row.reason,
        );
        wire.requireShape(row.actor === principal && row.operationId === operationId);
        wire.requireShape(label(row.proof) && label(row.reason));
      }
      return { ...result, cashSource: row.source };
    }
    case "differences": {
      const result = wire.read(wire.followed, body),
        row = result.finding;
      wire.requireShape(
        result.audit.section === "reconciliations" &&
          result.audit.kind === "RECON_FOLLOWUP" &&
          result.audit.resourceId === row.id &&
          issuePattern.test(row.id) &&
          row.id.startsWith("D-") &&
          row.batch === row.id.replace(/^D-(\d+)-\d+$/, "B-$1"),
      );
      wire.requireShape(
        row.notes.filter((note) => note.actor === principal && note.operationId === operationId)
          .length === 1,
      );
      if (command?.kind === "follow")
        wire.requireShape(row.id === command.input.findingId && row.batch === command.batch);
      return result;
    }
    case "review": {
      const result = wire.read(wire.reviewed, body);
      const resumed = result.audit.kind === "HEDGE_RESUME";
      wire.requireShape(!command || resumed === (command.kind === "hedge-resume"));
      if (resumed) {
        verifyResume(result, command?.kind === "hedge-resume" ? command : undefined);
        return { ...result, archive: result };
      }
      wire.requireShape(
        result.audit.section === "external" &&
          result.audit.kind === "EXTERNAL_REVIEW" &&
          result.audit.resourceId === result.current.externalId &&
          result.audit.version === result.current.revision &&
          result.audit.newValue === result.current.state &&
          /^H-[1-9]\d{0,18}$/.test(result.current.externalId),
      );
      if (command?.kind === "review")
        wire.requireShape(
          result.current.externalId === command.externalId &&
            "clientId" in result.current &&
            result.current.clientId === command.clientId &&
            "preview" in result.current &&
            result.current.preview === null &&
            BigInt(result.current.revision) > BigInt(command.input.expectedVersion),
        );
      return { ...result, archive: result };
    }
    case "walletCustomers":
    case "walletRecoveries":
      return verifyWallet(body, page, walletCommand(command) ? command : undefined);
    case "settlement":
      return verifiedAllocation(body, command?.kind === "allocate" ? command : undefined);
    default: {
      const result = wire.read(wire.changed, body),
        row = result.audit;
      wire.requireShape(row.section === page);
      if (command?.kind === "change")
        wire.requireShape(row.resourceId === command.input.resourceId);
      return result;
    }
  }
}
const refusals = new Map<string, string>([
  ["409:VERSION_CONFLICT", "版本已变化，未保存。请按最新内容重新核对。"],
  ["409:DUPLICATE_CASH_EVENT", "该流水已登记，未重复入账。"],
  ["409:ALREADY_REVERSED", "原凭证已被冲正。"],
  ["409:EXECUTION_MISMATCH", "外单回报不符，保留原占用。"],
  ["409:ALREADY_RESUMED", "这次终态已经确认过，无需重复提交。"],
  ["422:TERMINAL_UNCONFIRMED", "原单终态或逐笔成交尚未核实，未恢复。请等待查单或先完成核查。"],
  ["422:SECOND_REVIEWER_REQUIRED", "该终态由您人工核查写入，请由另一位负责人确认恢复。"],
  ["422:INVALID_CONFIG", "配置内容无效，未保存。"],
  ["422:EVIDENCE_MISMATCH", "证据内容不符，未保存。"],
  ["422:ALLOCATION_EXCEEDED", "请检查核销金额、币种精度和可分配余额。本次未核销。"],
]);

export function canInspect(access: Access, pointer: Pointer) {
  switch (pointer.page) {
    case "staff":
      return writable(access, "STAFF_READ", "STAFF_ADMIN");
    case "users":
      return managed(access).length > 0;
    case "dictionaries":
    case "accounts":
      return (
        directoryScope(access, pointer.page) &&
        writable(access, "REGISTRY_READ", grants[pointer.page])
      );
    case "externals":
      return (
        directoryScope(access, pointer.page) &&
        (writable(access, "REGISTRY_READ", "EXTERNAL_MANAGE") ||
          writable(access, "REGISTRY_READ", "BANK_REVEAL"))
      );
    case "recipients":
      return (
        directoryScope(access, pointer.page) &&
        writable(access, "BENEFICIARY_READ", "RECIPIENT_MANAGE")
      );
    case "settings":
    case "parties":
    case "prices":
    case "pairs":
    case "risk":
    case "positions":
      return lead(access, "RULE_MANAGE");
    case "rules":
      return ["RESUME_SENDING", "RESUME_RISK", "RULE_MANAGE"].some((grant) => lead(access, grant));
    case "differences":
      return writable(access, "RECON_READ", "RECON_FOLLOWUP");
    case "review":
      if (canResume(access)) return true;
      return writable(access, "EXTERNAL_READ", "EXTERNAL_REVIEW");
    case "walletCustomers":
    case "walletRecoveries":
      return reviewsCustomers(access);
    case "settlement":
      return writable(access, "SETTLEMENT_READ", "SETTLEMENT_ALLOCATE");
    case "cash-reversal":
    case "journals":
      return correctionPermission(access);
    case "cash":
      return writable(access, "CASH_READ", "CASH_REGISTER");
    case "movements":
      return canRegister(access);
    case "payee":
      return canRegister(access) && writable(access, "BENEFICIARY_READ", "BANK_REVEAL");
    default:
      return true;
  }
}
// A correction, allocation or first setup may outlive the original form. Keep the
// expected original in memory for this access only. The stored lookup
// pointer remains just the operation ID and page. Never replay the POST, except for a
// decision about a wallet customer: the server gives the same number its first answer.
type ExpectedPosting = Pointer & {
  command: Extract<Command, { kind: "reverse" | "correct" | "allocate" | "rule" }> | WalletCommand;
};
const expectations = new WeakMap<Access, ExpectedPosting>();

export function transactions(
  access: Access,
  scope: "controls" | "operations" = "operations",
  minimum = "0",
  progress?: Progress,
) {
  const record = pending(access.profile, scope);
  function release(pointer: Pointer) {
    record.release(pointer.operationId);
    if (expectations.get(access)?.operationId === pointer.operationId) expectations.delete(access);
  }
  function original() {
    const held = expectations.get(access);
    return held && held.operationId === record.read()?.operationId && walletCommand(held.command)
      ? { pointer: { operationId: held.operationId, page: held.page }, command: held.command }
      : undefined;
  }
  async function attempt(
    pointer: Pointer,
    request: () => Promise<Reply>,
    command: Command | undefined,
    signal: AbortSignal,
    earlier?: Pointer,
  ): Promise<Outcome> {
    try {
      const reviews =
        pointer.page === "review" ? reviewReader(access, signal, progress) : undefined;
      const reply = await request();
      let result: Outcome;
      if (reply.status === 200) {
        const expected = expectations.get(access);
        const original =
          expected?.operationId === pointer.operationId && expected.page === pointer.page;
        const receipt = verify(
          reply.body,
          pointer,
          access.profile.principal,
          original ? expected.command : command,
        );
        wire.requireShape(
          (receipt.audit.kind !== "CASH_REVERSE" || correctionPermission(access)) &&
            receipt.operationId === pointer.operationId &&
            receipt.audit.operationId === pointer.operationId &&
            receipt.audit.actor === access.profile.principal,
        );
        result =
          receipt.status === "EXECUTION_MISMATCH"
            ? { kind: "rejected", pointer, message: "已记录核查冲突，保留占用。请继续核实原外单。" }
            : { kind: "saved", pointer, message: `已核实操作回执。版本 ${receipt.revision}` };
        if ("archive" in receipt) {
          wire.requireShape(reviews !== undefined);
          result.review = await reviews.archive(receipt.archive);
          if (receipt.audit.kind === "HEDGE_RESUME")
            result.message = "已确认恢复。系统会按当前持仓另算新单，原单不会重发。";
        }
        if ("walletNote" in receipt) {
          result = {
            kind: receipt.walletExpired ? "rejected" : "saved",
            pointer,
            message: receipt.walletNote,
            resource: receipt.audit.resourceId,
          };
        }
        if ("settlementNote" in receipt) {
          result.resource = receipt.audit.resourceId;
          result.message += `。${receipt.settlementNote}`;
        }
        if ("notice" in receipt && receipt.notice)
          result.message +=
            "。新的美元上限已生效。现有持仓带按现价会超出上限，或当前没有现价可核对，系统将在每次决策时自动收紧持仓带";
        if (pointer.page === "externals")
          wire.requireShape(writable(access, "REGISTRY_READ", receipt.audit.kind));
        if (
          ["staff", "users", "dictionaries", "externals", "accounts", "recipients"].includes(
            pointer.page,
          )
        ) {
          result.resource = receipt.audit.resourceId;
          result.pin = { id: receipt.audit.resourceId, version: receipt.audit.version };
        }
        if ("cashSource" in receipt) result.resource = wire.ref(receipt.cashSource);
        if (pointer.page === "movements") result.resource = pointer.operationId;
        if (pointer.page === "payee")
          result.message = "已核实查阅记录。只有首次响应可以查看收款账号，请重新核对后申请查看。";
        if (pointer.page === "reconboard")
          result.resource = receipt.audit.resourceId.replace(/^[KD]-(\d+)-\d+$/, "B-$1");
        if (
          ["settings", "prices", "pairs", "risk", "parties", "positions"].includes(pointer.page)
        ) {
          wire.requireShape(rulePermission(access, receipt.audit.resourceId));
          result.resource = receipt.audit.resourceId;
          result.pin = { id: result.resource, version: receipt.audit.version };
        }
        if (pointer.page === "rules") {
          const { kind, resourceId } = receipt.audit;
          if (resourceId.startsWith("PAIR_SETUP-")) {
            wire.requireShape(setupAccess(access));
            result.message = `已核实首配回执。配置版本 ${receipt.audit.version}，首配时法人法币仍关闭。开通须另行授权。`;
          }
          result.pin = { id: resourceId, version: receipt.audit.version };
          wire.requireShape(
            lead(access, kind) &&
              (kind === "RESUME_SENDING" || access.profile.grants.includes(resourceId)),
          );
        }
        if (["rules", "journals", "balances", "review", "differences"].includes(pointer.page))
          result.resource = receipt.audit.resourceId;
        if ("download" in receipt) {
          if (receipt.download && command?.kind === "export") {
            result.download = await materialize(
              verifiedFile(receipt.download),
              command,
              access.profile.organization,
            );
            result.message = "已核实导出记录并发起下载。";
          } else result.message = "已核实导出记录。原申请只有首次响应提供文件。";
        }
        if (pointer.page === "halt") {
          wire.requireShape(BigInt(receipt.audit.version) >= BigInt(minimum));
          result.controlVersion = receipt.audit.version;
        }
        if ("disclosure" in receipt && receipt.disclosure)
          result.disclosure = verifiedNumber(receipt.disclosure);
        if (result.disclosure && command?.kind === "payee")
          result.payment = approved(command.payment, result.disclosure);
      } else {
        const issue = wire.read(wire.issue, reply.body);
        if (reviews) checkDelivery(reply.status, issue.code, !command);
        if (
          pointer.page === "review" &&
          reply.status === 409 &&
          issue.code === "EXECUTION_MISMATCH"
        )
          return {
            kind: "unknown",
            pointer,
            note: "外单回报冲突，保留原占用。请查询原操作核对隔离回执。",
          };
        if (reply.status === 422 && issue.code === "MOVEMENT_REQUIRED")
          return {
            kind: "unknown",
            pointer,
            note: "旧登记已关闭，只能按原操作号查询。请勿换号或重试登记。",
          };
        // The archive limit rejects the original write before it can commit.
        // This error also exists on read paths, which never release a pointer.
        // Only a halt gets this answer without having been tried. It cannot take effect any more.
        const declined =
          command?.kind === "halt" && reply.status === 429 && issue.code === "RATE_LIMITED";
        // It may still arrive. Only a person can give up a decision about a wallet customer.
        if (
          !command &&
          walletPage(pointer.page) &&
          reply.status === 404 &&
          issue.code === "NOT_FOUND"
        )
          return { kind: "unknown", pointer, note: notFound, absent: true };
        const message = declined
          ? "本次未受理，请立即重试或联系他人急停。"
          : reply.status === 422 &&
              issue.code === "REPORT_TOO_LARGE" &&
              command?.kind === "rule" &&
              command.row.detail &&
              issue.operationId === pointer.operationId
            ? "变更记录过长，未保存。请精简原因或请审批人核对模板，再重新确认。"
            : walletCommand(command)
              ? walletRefusal(reply.status, issue.code)
              : refusals.get(`${reply.status}:${issue.code}`);
        if (
          !command ||
          !message ||
          (issue.operationId && issue.operationId !== pointer.operationId)
        )
          return { kind: "unknown", pointer };
        // This halt was refused. The one before it, maybe of the same number, is still open.
        if (earlier) {
          record.reserve(earlier.operationId, earlier.page);
          const said = declined ? "本次未受理" : "本次未执行";
          const note = `${said}，先前的指令仍待核实。`;
          return { kind: "unknown", pointer: earlier, note, declined };
        }
        result = { kind: "rejected", pointer, message };
      }
      if (reviews) signal.throwIfAborted();
      release(pointer);
      return result;
    } catch (issue) {
      if (issue instanceof ReviewReadIssue)
        return { kind: "unknown", pointer, note: issue.message };
      // A failed response, a missing record, or a wrong identity never proves
      // that a write failed. Preserve the original lookup key across reloads.
      return { kind: "unknown", pointer };
    }
  }
  return {
    current: record.read,
    /** The decision that is still open, as long as this page remembers it. */
    original: () => original()?.command,
    /** Forgets a number that the server does not know, because a person has said so. */
    abandon: release,
    resend(signal: AbortSignal) {
      const held = original();
      if (!held) throw new Error("原操作内容已不在本页");
      const { pointer, command } = held;
      const { path, body, read, grant } = prepare(pointer.operationId, command, access);
      if (!writable(access, read, grant)) throw new Error("缺少操作授权");
      return attempt(pointer, () => access.request(path, { body }), command, signal);
    },
    submit(
      command: Command,
      operationId: string = crypto.randomUUID(),
      signal = new AbortController().signal,
    ) {
      const { path, body, page, read, grant } = prepare(operationId, command, access);
      if (
        !writable(access, read, grant) ||
        (command.kind === "allocate" &&
          command.purpose === "DEPOSIT" &&
          !authorized(access, "DEPOSIT_ALLOCATE")) ||
        (command.kind === "reverse" && !correctionPermission(access)) ||
        (command.kind === "hedge-resume" && !canResume(access)) ||
        (command.kind === "change" &&
          (!rulePermission(access, grant) || !!pending(access.profile, "controls").read())) ||
        (command.kind === "staff" && !validStaffUpdate(access, command)) ||
        (command.kind === "user" &&
          (command.input.principal === access.profile.principal ||
            !managed(access).some((row) => row.id === command.input.party)))
      )
        throw new Error("缺少操作授权");
      const posting =
        command.kind === "reverse" || command.kind === "correct" || command.kind === "allocate";
      const snapshot =
        posting ||
        walletCommand(command) ||
        (command.kind === "rule" && command.row.kind === "PAIR_SETUP")
          ? structuredClone(command)
          : undefined;
      const earlier = record.read();
      record.reserve(operationId, page);
      if (snapshot) expectations.set(access, { operationId, page, command: snapshot });
      const send = () => access.request(path, { body });
      return attempt({ operationId, page }, send, command, signal, earlier);
    },
    inspect(signal: AbortSignal) {
      const pointer = record.read();
      if (!pointer) throw new Error("待查记录不存在");
      if (!canInspect(access, pointer)) throw new Error("原操作授权已失效");
      return attempt(
        pointer,
        () => access.request(`/operations/${pointer.operationId}`, { signal }),
        undefined,
        signal,
      );
    },
  };
}
