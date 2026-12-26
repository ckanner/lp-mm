import { requireShape } from "@lpmm/contracts/operations";
import { validID } from "@lpmm/contracts/session";
import {
  type Consent,
  recoveryDecision,
  type WalletRecovery,
  type WalletRecoveryItem,
  walletRecoveries,
  walletRecovery,
} from "@lpmm/contracts/walletreview";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useContext, useState } from "react";
import { ReadTime } from "./Items";
import type { Desk } from "./navigation";
import { PendingWrite, Queue } from "./Remote";
import { useRecord } from "./useRecord";
import { Citation, RecordFrame } from "./WalletCase";
import { WalletFilter } from "./WalletFilter";
import { WalletList } from "./WalletList";
import { WalletPapers } from "./WalletPapers";
import { focusOn } from "./walletFocus";
import { person, recoveryKinds, recoveryStates, statusName, userState } from "./walletLabels";
import { readsCustomers, reviewsCustomers, type WalletCommand } from "./walletWrites";
import "./wallet.css";

export function WalletRecoveries({ desk }: { desk: Desk }) {
  const { access } = desk;
  const reviews = reviewsCustomers(access);
  if (!readsCustomers(access))
    return <p role="alert">您没有查看恢复申请的权限，请联系管理员核对授权。</p>;
  return (
    <WalletList
      desk={desk}
      page="walletRecoveries"
      allowed={reviews}
      detail={(id, back) => <Recovery key={id} id={id} desk={desk} back={back} />}
    >
      {(open) => (
        <>
          {!reviews && (
            <p className="ops-notice">您可以查看列表。打开申请和作出决定，需要钱包合规权限。</p>
          )}
          <WalletFilter
            access={access}
            name="recoveries"
            statuses={recoveryStates}
            kinds={recoveryKinds}
            searchLabel="客户 UID 或恢复申请编号"
          >
            {(query) => (
              <Queue
                path="/wallet/recoveries"
                access={access}
                filter={query}
                limit={50}
                decode={walletRecoveries}
                check={(page) =>
                  requireShape(
                    page.items.every(
                      (row) =>
                        (!query["status"] || row.status === query["status"]) &&
                        (!query["kind"] || row.kind === query["kind"]),
                    ),
                  )
                }
                mark={(page) => ({ snapshot: "", ids: page.items.map((row) => row.recoveryId) })}
                conflict="列表已变化，请从首页重新查看。"
              >
                {(page) => (
                  <section className="ops-detail" aria-label="恢复申请列表">
                    <ReadTime label="列表读取时间" asOf={page.asOf} />
                    {page.items.length === 0 && (
                      <p className="ops-muted">当前条件下没有恢复申请。可以清空筛选后再看。</p>
                    )}
                    <ul className="wallet-list">
                      {page.items.map((row) => (
                        <Row key={row.recoveryId} row={row} open={reviews ? open : undefined} />
                      ))}
                    </ul>
                  </section>
                )}
              </Queue>
            )}
          </WalletFilter>
        </>
      )}
    </WalletList>
  );
}
function Row({
  row,
  open,
}: {
  row: WalletRecoveryItem;
  open: ((id: string, button: HTMLElement) => void) | undefined;
}) {
  const clock = useBusinessTime();
  return (
    <li>
      <div>
        <strong>{recoveryKinds[row.kind]}</strong>
        <small>{row.uid}</small>
        <small>申请 {row.recoveryId}</small>
      </div>
      <dl>
        <div>
          <dt>状态</dt>
          <dd data-group={row.status}>
            {recoveryStates[row.status]}
            {row.status === "PENDING_REVIEW" && row.agreed && "，已有一人同意"}
          </dd>
        </div>
        <div>
          <dt>邮箱</dt>
          <dd>{row.email}</dd>
        </div>
        <div>
          <dt>提交时间</dt>
          <dd>{clock.at(row.submittedAt)}</dd>
        </div>
        <div>
          <dt>{row.decidedAt ? "决定时间" : "到期时间"}</dt>
          <dd>{clock.at(row.decidedAt ?? row.dueAt)}</dd>
        </div>
      </dl>
      {open && (
        <button
          type="button"
          className="ops-secondary"
          aria-label={`打开恢复申请 ${row.recoveryId}`}
          onClick={(event) => open(row.recoveryId, event.currentTarget)}
        >
          打开申请
        </button>
      )}
    </li>
  );
}

const blocks: Record<Exclude<WalletRecovery["blocked"], "">, string> = {
  CONFLICT: "客户的登录资料已变化或账号已停用，这份申请不能再同意。请拒绝，并请客户重新提交。",
  SAME_PERSON: "您已经同意过，须由另一位合规人员复核。您仍可以改为拒绝。",
  ATTACHMENT_NOT_READY: "身份证明还没有通过安全检测，或已被删除，暂时不能同意。",
  NO_ENROLLED_DOCUMENT: "没有可比对的开户证件，不能同意。请拒绝，并通过其他渠道核实身份。",
  DOCUMENTS_NOT_VIEWED: "还有证件您没有看完每一页，看完后才能同意。",
  PREVIEW_UNAVAILABLE: "本机暂时不能预览附件，不能同意。请联系运维恢复。",
};
function Recovery({ id, desk, back }: { id: string; desk: Desk; back: () => void }) {
  const { access } = desk;
  const { data, before, busy, failed, reload } = useRecord<WalletRecovery>(
    access,
    `/wallet/recoveries/${id}`,
    walletRecovery,
    (row) => requireShape(row.recoveryId === id),
  );
  const [cited, cite] = useState("");
  const clock = useBusinessTime();
  const papers = {
    access,
    reference: validID(cited) ? cited : "",
    source: { applicationId: "", version: "", recoveryId: id },
    ready: data?.preview === "READY" && data.status === "PENDING_REVIEW",
    unseen: data?.unseen ?? [],
    required: data?.status === "PENDING_REVIEW",
    seen: reload,
  };
  return (
    <RecordFrame
      title={`恢复申请 ${id}`}
      busy={busy}
      failed={failed}
      loaded={!!data}
      changed={data ? news(data, before) : ""}
      missing="没有找到这份恢复申请。请返回名单核对编号。"
      reload={reload}
      back={back}
    >
      {data && (
        <>
          <section className="ops-detail wallet-block" aria-label="恢复申请概况">
            <p className="ops-value">
              <span>{recoveryKinds[data.kind]}</span>
              <strong>{recoveryStates[data.status]}</strong>
            </p>
            <Facts
              values={[
                ["客户 UID", data.uid],
                ["注册邮箱", data.email],
                ["登录账号", userState(data.userStatus)],
                ["提交时间", clock.at(data.submittedAt)],
                ["到期时间", clock.at(data.dueAt)],
                ["第一位同意", data.agreedBy ? person(data.agreedBy) : "尚无"],
                ...(data.agreedAt ? ([["同意时间", clock.at(data.agreedAt)]] as const) : []),
                ...(data.agreedReason ? ([["同意理由", data.agreedReason]] as const) : []),
                ...(data.decidedAt
                  ? ([
                      ["作出决定", person(data.decidedBy)],
                      ["决定时间", clock.at(data.decidedAt)],
                      ["决定理由", data.reason || "未填写"],
                    ] as const)
                  : []),
              ]}
            />
            {data.agreementLapsed && (
              <p className="ops-notice" data-warn="true">
                先前的同意已失效，例如开户资料有了新版本，或该人员已不再负责合规。须重新由两位人员同意。
              </p>
            )}
            {data.status === "PENDING_REVIEW" && data.agreedBy && (
              <p className="ops-muted">第一位的理由在您决定之后才显示，请您独立核对证件。</p>
            )}
          </section>
          {data.kind === "LOST_TOTP" ? (
            <>
              <Citation
                value={cited}
                change={cite}
                help="打开开户证件和本次证件，比对是否为同一人。"
              />
              <div className="wallet-compare">
                <section className="ops-detail wallet-block" aria-labelledby="wallet-proof">
                  <h3 id="wallet-proof">本次提交的证件</h3>
                  <WalletPapers {...papers} papers={data.papers} empty="没有提交证件。" />
                </section>
                <section className="ops-detail wallet-block" aria-labelledby="wallet-enrolled">
                  <h3 id="wallet-enrolled">开户时的证件</h3>
                  {data.applicationId && (
                    <p className="ops-muted">
                      取自申请 {data.applicationId} 第 {data.version} 版，状态「
                      {statusName(data.applicationStatus)}」。
                    </p>
                  )}
                  <WalletPapers
                    key={compared(data)}
                    {...papers}
                    papers={data.enrolled}
                    empty="没有可比对的开户证件。"
                  />
                </section>
              </div>
            </>
          ) : (
            <p className="ops-notice">重设资金密码不需要比对证件，客户在提交时已验证登录身份。</p>
          )}
          {!failed && data.status === "PENDING_REVIEW" && (
            <Decide key={`${data.revision}:${compared(data)}`} row={data} submit={desk.submit} />
          )}
        </>
      )}
    </RecordFrame>
  );
}

const effects: Record<WalletRecovery["kind"], string> = {
  LOST_TOTP: "客户可以重新绑定动态码",
  LOST_FUND_PASSWORD: "客户提交的新资金密码随即启用",
};
/** What the documents of the customer are taken from. */
const compared = (row: WalletRecovery) => `${row.applicationId}:${row.version}`;
/** What is not the same as when the page was read before, as far as a decision depends on it. */
function news(row: WalletRecovery, before: WalletRecovery | undefined) {
  const found = [];
  if (before && compared(before) !== compared(row))
    found.push(
      row.applicationId ? `开户证件已更新为申请第 ${row.version} 版` : "已没有可比对的开户证件",
    );
  if (before && before.revision !== row.revision) found.push("同意情况已变化");
  return found.length ? `${found.join("，")}，请重新核对。` : "";
}
const consents: Record<Consent, string> = { AGREE: "同意恢复", REFUSE: "拒绝恢复" };
function Decide({
  row,
  submit,
}: {
  row: WalletRecovery;
  submit: (command: WalletCommand, operationId: string) => void;
}) {
  const [consent, choose] = useState<Consent>();
  const [text, write] = useState("");
  const [operationId, review] = useState("");
  const [returned, back] = useState(false);
  const reason = text.trim();
  const input = { expectedVersion: row.revision, reason };
  const current = consent && row.actions.includes(consent) ? consent : undefined;
  if (useContext(PendingWrite))
    return (
      <section className="ops-detail wallet-block" aria-label="作出决定">
        <p className="ops-muted">原申请待核实，暂时只能查阅。</p>
      </section>
    );
  if (operationId && current)
    return (
      <section className="ops-detail wallet-block" aria-label="作出决定">
        <h3 ref={focusOn} tabIndex={-1}>
          请核对：{consents[current]}
        </h3>
        <Facts
          values={[
            ["恢复申请", row.recoveryId],
            ["客户", row.uid],
            ["办理事项", recoveryKinds[row.kind]],
            ["您的身份", row.agreedBy && current === "AGREE" ? "第二位复核人" : "决定人"],
            [
              "生效方式",
              current === "REFUSE"
                ? "立即关闭申请"
                : row.agreedBy
                  ? "已有一人同意，将立即生效"
                  : "目前无人同意，还需另一位同意",
            ],
            ["内部理由", reason],
            ["操作号", operationId],
          ]}
        />
        <div className="ops-actions">
          <button
            type="button"
            className="ops-primary"
            onClick={() =>
              submit(
                {
                  kind: "wallet-recover",
                  recoveryId: row.recoveryId,
                  input: { ...input, consent: current },
                },
                operationId,
              )
            }
          >
            确认{consents[current]}
          </button>
          <button
            type="button"
            className="ops-secondary"
            onClick={() => {
              review("");
              back(true);
            }}
          >
            返回修改
          </button>
        </div>
      </section>
    );
  const ready = !!current && valid({ ...input, consent: current });
  return (
    <section className="ops-detail wallet-block" aria-labelledby="wallet-consent">
      <h3 id="wallet-consent">作出决定</h3>
      {row.blocked && (
        <p className="ops-notice" data-warn="true">
          {blocks[row.blocked]}
        </p>
      )}
      <form
        className="ops-edit"
        onSubmit={(event) => {
          event.preventDefault();
          if (ready) review(crypto.randomUUID());
        }}
      >
        <fieldset className="wallet-actions">
          <legend>选择决定</legend>
          {row.actions.map((name) => (
            <button
              type="button"
              key={name}
              className="ops-secondary"
              aria-pressed={current === name}
              onClick={() => choose(name)}
            >
              {consents[name]}
            </button>
          ))}
        </fieldset>
        <p className="ops-muted">
          {current !== "REFUSE" &&
            row.actions.includes("AGREE") &&
            (row.agreedBy
              ? `已有一人同意，您再同意将立即生效，${effects[row.kind]}。`
              : "目前还没有人同意，您同意后还需另一位在到期前同意才生效。提交同意时如已有一人同意，本次同意不会受理，须重新核对。")}
          拒绝后申请关闭，客户需重新提交。
        </p>
        <label>
          内部理由（必填）
          <textarea
            rows={3}
            maxLength={500}
            value={text}
            onChange={(event) => write(event.currentTarget.value)}
          />
        </label>
        <div className="ops-actions">
          <button
            type="submit"
            className="ops-primary"
            disabled={!ready}
            ref={returned ? focusOn : undefined}
          >
            下一步：核对{current ? consents[current] : "决定"}
          </button>
        </div>
      </form>
    </section>
  );
}
function valid(input: Extract<WalletCommand, { kind: "wallet-recover" }>["input"]) {
  try {
    recoveryDecision({ ...input, operationId: "draft" });
    return true;
  } catch {
    return false;
  }
}
