import {
  pairs,
  type WalletAction,
  type WalletApplication,
  type WalletPair,
  walletDecision,
} from "@lpmm/contracts/walletreview";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { type ReactNode, useContext, useState } from "react";
import { PendingWrite } from "./Remote";
import { focusOn } from "./walletFocus";
import { actionNames, contents, effect, statuses } from "./walletLabels";
import type { WalletCommand } from "./walletWrites";

type Input = Extract<WalletCommand, { kind: "wallet-decide" }>["input"];
type Consent = "" | "AGREE" | "REFUSE";
type Draft = {
  reasonCode: string;
  customerReason: string;
  note: string;
  checklist: readonly string[];
};
const blankDraft: Draft = { reasonCode: "", customerReason: "", note: "", checklist: [] };

/** Everything that keeps this person from approving, in the order to deal with it. */
export function obstacles(row: WalletApplication) {
  const found: string[] = [];
  if (row.content !== "SHOWN")
    found.push(`${contents[row.content]}看不到资料时，不能通过、拒绝、恢复或解除。`);
  if (row.disputed)
    found.push(
      "身份核验机构对这位客户的结论互相矛盾，不能恢复账户。请先向机构核实。已发起的恢复复核单仍可不同意或撤回。",
    );
  if (row.status !== "PENDING_INTERNAL") return found;
  if (row.preview === "UNAVAILABLE")
    found.push("本机暂时不能预览附件，不能通过。请联系运维恢复，拒绝不受影响。");
  else if (row.unseen.length)
    found.push(`还有 ${row.unseen.length} 份附件您没有看完每一页，看完后才能通过。`);
  return found;
}

export function WalletDecide({
  row,
  principal,
  reference,
  cite,
  submit,
}: {
  row: WalletApplication;
  principal: string;
  reference: string;
  cite: (value: string) => void;
  submit: (command: WalletCommand, operationId: string) => void;
}) {
  const [action, choose] = useState<WalletAction>();
  const waiting = row.reviews.find((item) => item.state === "PENDING");
  const blocked = obstacles(row);
  if (useContext(PendingWrite))
    return (
      <Frame>
        <p className="ops-muted">原申请待核实，暂时只能查阅。</p>
      </Frame>
    );
  // A review that waits comes first. Another one of the kind would only be refused.
  const free = row.actions.filter((name) => name !== waiting?.action);
  // A contradiction of the provider keeps an account from coming back. It does not keep
  // the review of that from being closed.
  const refusing = row.disputed && waiting?.action === "RESUME";
  const open = refusing ? [...free, waiting.action] : row.actions;
  const current = action && open.includes(action) ? action : undefined;
  return (
    <Frame>
      {blocked.map((text) => (
        <p key={text} className="ops-notice" data-warn="true">
          {text}
        </p>
      ))}
      {waiting && (
        <Waiting pair={waiting} own={waiting.proposedBy === principal}>
          {open.includes(waiting.action) && (
            <button
              type="button"
              className="ops-secondary"
              aria-pressed={current === waiting.action}
              onClick={() => choose(waiting.action)}
            >
              {waiting.proposedBy === principal ? "撤回这张复核单" : "办理这张复核单"}
            </button>
          )}
        </Waiting>
      )}
      {free.length > 0 && (
        <fieldset className="wallet-actions">
          <legend>选择决定</legend>
          {free.map((name) => (
            <button
              type="button"
              key={name}
              className="ops-secondary"
              aria-pressed={current === name}
              onClick={() => choose(name)}
            >
              {actionNames[name]}
            </button>
          ))}
        </fieldset>
      )}
      {!open.length && (
        <p className="ops-muted">「{statuses[row.status]}」的申请现在没有您可以作出的决定。</p>
      )}
      {current && (
        <Form
          key={[row.revision, waiting?.pairId, current].join()}
          row={row}
          action={current}
          pair={waiting?.action === current ? waiting : undefined}
          own={waiting?.proposedBy === principal}
          refusing={refusing}
          reference={reference}
          cite={cite}
          submit={submit}
        />
      )}
    </Frame>
  );
}
function Frame({ children }: { children: ReactNode }) {
  return (
    <section className="ops-detail wallet-block" aria-labelledby="wallet-decide">
      <h3 id="wallet-decide">作出决定</h3>
      {children}
    </section>
  );
}
function Waiting({ pair, own, children }: { pair: WalletPair; own: boolean; children: ReactNode }) {
  const clock = useBusinessTime();
  return (
    <div className="ops-notice">
      <p>
        「{actionNames[pair.action]}」正在等待第二位决定。复核单 {pair.pairId}，由{" "}
        {own ? "您" : pair.proposedBy} 于 {clock.at(pair.proposedAt)} 发起，
        {clock.at(pair.dueAt)} 过期。
      </p>
      <p>
        {own
          ? "同一人不能作第二位。您只能撤回，或等另一位合规人员决定。"
          : "第一位的理由在您决定之后才显示，请您独立核对资料。"}
      </p>
      {children}
    </div>
  );
}

function Form({
  row,
  action,
  pair,
  own,
  refusing,
  reference,
  cite,
  submit,
}: {
  row: WalletApplication;
  action: WalletAction;
  pair: WalletPair | undefined;
  own: boolean;
  /** Nobody can agree to it at present. */
  refusing: boolean;
  reference: string;
  cite: (value: string) => void;
  submit: (command: WalletCommand, operationId: string) => void;
}) {
  const [draft, edit] = useState(blankDraft);
  const [consent, agree] = useState<Consent>(pair && (own || refusing) ? "REFUSE" : "");
  const [operationId, review] = useState("");
  const [returned, back] = useState(false);
  function edited() {
    review("");
    back(true);
  }
  const change = (part: Partial<Draft>) => edit({ ...draft, ...part });
  const approves = action === "APPROVE",
    rejects = action === "REJECT",
    paired = pairs(action);
  const { checklist } = row;
  const input: Input = {
    version: row.version,
    expectedVersion: row.revision,
    action,
    consent,
    pairId: pair?.pairId ?? "",
    reasonCode: draft.reasonCode.trim(),
    reference,
    customerReason: draft.customerReason.trim(),
    note: draft.note.trim(),
    checklistVersion: approves ? checklist.version : "",
    checklist: draft.checklist,
  };
  const ready = valid(input) && (!approves || draft.checklist.length === checklist.items.length);
  const name = !pair
    ? actionNames[action]
    : consent === "AGREE"
      ? `同意${actionNames[action]}`
      : own
        ? "撤回复核单"
        : `不同意${actionNames[action]}`;
  if (operationId)
    return (
      <div className="ops-edit">
        <h4 ref={focusOn} tabIndex={-1}>
          请核对：{name}
        </h4>
        <Facts
          values={[
            ["申请编号", `${row.applicationId}，第 ${row.version} 版`],
            ["客户", row.uid],
            ["当前状态", statuses[row.status]],
            ...(pair ? ([["复核单", pair.pairId]] as const) : []),
            ...(approves
              ? ([
                  ["清单", `第 ${checklist.version} 版，已逐项确认 ${draft.checklist.length} 项`],
                ] as const)
              : ([["原因代码", input.reasonCode]] as const)),
            ["依据编号", reference],
            ...(rejects ? ([["客户看到的说明", input.customerReason]] as const) : []),
            ["内部备注", input.note || "未填写"],
            ["操作号", operationId],
          ]}
        />
        <div className="ops-actions">
          <button
            type="button"
            className="ops-primary"
            onClick={() =>
              submit(
                { kind: "wallet-decide", applicationId: row.applicationId, input },
                operationId,
              )
            }
          >
            确认{name}
          </button>
          <button type="button" className="ops-secondary" onClick={edited}>
            返回修改
          </button>
        </div>
      </div>
    );
  return (
    <form
      className="ops-edit"
      onSubmit={(event) => {
        event.preventDefault();
        if (ready) review(crypto.randomUUID());
      }}
    >
      <p className="ops-muted">{effect(action, row.status)}</p>
      {pair && !own && !refusing && (
        <fieldset className="wallet-choice">
          <legend>您的决定</legend>
          {(["AGREE", "REFUSE"] as const).map((value) => (
            <label key={value}>
              <input
                type="radio"
                name="wallet-consent"
                checked={consent === value}
                onChange={() => agree(value)}
              />
              {value === "AGREE" ? "同意" : "不同意"}
            </label>
          ))}
        </fieldset>
      )}
      {approves && (
        <fieldset className="wallet-choice">
          <legend>
            核对清单（第 {checklist.version} 版{!checklist.confirmed && "，待合规确认"}）
          </legend>
          {checklist.items.map((item) => (
            <label key={item.checkId}>
              <input
                type="checkbox"
                checked={draft.checklist.includes(item.checkId)}
                onChange={(event) =>
                  change({
                    checklist: event.currentTarget.checked
                      ? [...draft.checklist, item.checkId]
                      : draft.checklist.filter((id) => id !== item.checkId),
                  })
                }
              />
              {item.text}
            </label>
          ))}
        </fieldset>
      )}
      {!approves && (
        <label>
          原因代码
          <input
            value={draft.reasonCode}
            maxLength={48}
            autoComplete="off"
            aria-describedby="wallet-code"
            onChange={(event) => change({ reasonCode: event.currentTarget.value.toUpperCase() })}
          />
          <small id="wallet-code">
            大写英文、数字和下划线，例如 DOCUMENT_BLURRED。代码表待合规确认。
          </small>
        </label>
      )}
      <label>
        决定的依据编号
        <input
          value={reference}
          maxLength={64}
          autoComplete="off"
          onChange={(event) => cite(event.currentTarget.value.trim())}
        />
      </label>
      {rejects && (
        <label>
          给客户的说明
          <textarea
            rows={3}
            maxLength={500}
            value={draft.customerReason}
            aria-describedby="wallet-said"
            onChange={(event) => change({ customerReason: event.currentTarget.value })}
          />
          <small id="wallet-said">客户会原样看到。请写明要补正什么，不要写内部判断。</small>
        </label>
      )}
      <label>
        内部备注{paired ? "（必填）" : "（选填）"}
        <textarea
          rows={3}
          maxLength={2000}
          value={draft.note}
          onChange={(event) => change({ note: event.currentTarget.value })}
        />
      </label>
      <div className="ops-actions">
        <button
          type="submit"
          className="ops-primary"
          disabled={!ready}
          ref={returned ? focusOn : undefined}
        >
          下一步：核对{name}
        </button>
      </div>
    </form>
  );
}
function valid(input: Input) {
  try {
    // The number only stands in here. The real one is drawn on the next page.
    walletDecision({ ...input, operationId: "draft" });
    return true;
  } catch {
    return false;
  }
}
