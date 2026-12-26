import type { WalletApplication, WalletPair } from "@lpmm/contracts/walletreview";
import type { Access } from "@lpmm/session/identity";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import {
  actionNames,
  channelStates,
  pairStates,
  person,
  sources,
  statusName,
  stepStates,
} from "./walletLabels";
import { lookFields, useLook } from "./walletLooks";

/** Where the provider is, apart from what the staff has decided. */
export function WalletProgress({ row }: { row: WalletApplication }) {
  const clock = useBusinessTime();
  const { channel, steps } = row;
  return (
    <section className="ops-detail wallet-block" aria-labelledby="wallet-progress">
      <h3 id="wallet-progress">身份核验进度</h3>
      <p className="ops-muted">
        以下由身份核验机构和系统写入，不是初审结论。通道{channelStates[channel.status]}
        {channel.code && `（${channel.code}）`}
        {channel.lastCheckAt && `，检测于 ${clock.at(channel.lastCheckAt)}`}
      </p>
      {steps.length === 0 && <p className="ops-muted">尚未送核。</p>}
      {steps.map((step) => (
        <Facts
          key={step.step}
          values={[
            ["步骤", step.step === "KYC_SUBMIT" ? "送交身份核验" : step.step],
            ["处理状态", stepStates[step.status]],
            ["机构申请人编号", step.applicant || "尚未取得"],
            ["已尝试次数", step.attempts],
            ["错误码", step.errorCode || "无"],
            ["最近发送", step.sentAt ? clock.at(step.sentAt) : "尚未发送"],
            ["下次处理", step.nextAt ? clock.at(step.nextAt) : "无"],
          ]}
        />
      ))}
    </section>
  );
}

/** Whoever has started a review can end it. That is not a second opinion. */
const withdrawn = (item: WalletPair) => item.decidedBy === item.proposedBy;

/** What people have decided, and why. The reasons are opened like any other original. */
export function WalletHistory({
  access,
  row,
  reference,
}: {
  access: Access;
  row: WalletApplication;
  reference: string;
}) {
  const clock = useBusinessTime();
  const { look, retry, close, value, busy, notice, open } = useLook(access, lookFields);
  const texts = new Map(value?.map((item) => [item.field, item.value]));
  const written =
    row.events.some((item) => item.hasNote) || row.reviews.some((item) => item.state !== "PENDING");
  const note = (name: string) =>
    texts.has(name) && <p className="wallet-note">{texts.get(name)}</p>;
  return (
    <section className="ops-detail wallet-block" aria-labelledby="wallet-history">
      <div className="ops-heading">
        <h3 id="wallet-history">审核记录</h3>
        {written && (
          <button
            type="button"
            className="ops-secondary"
            disabled={!reference && !value}
            aria-disabled={!!busy || undefined}
            onClick={() =>
              value
                ? close()
                : open
                  ? retry(open)
                  : look({
                      applicationId: row.applicationId,
                      version: row.version,
                      ownerId: "",
                      section: "NOTES",
                      reference,
                    })
            }
          >
            {value ? "隐藏内部备注" : open ? "用原编号重试备注" : "查看内部备注"}
          </button>
        )}
      </div>
      <p role="status" className="wallet-line">
        {busy ? "正在记录并打开备注…" : value ? "正在显示备注，两分钟后自动清除。" : notice}
      </p>
      <ol className="wallet-events">
        {row.events.map((item) => (
          <li key={item.revision}>
            <p>
              <strong>{statusName(item.to)}</strong>　{sources[item.source]}
              {item.source === "OPERATOR" && ` ${item.actor}`}
              {"　"}
              <time dateTime={item.at}>{clock.at(item.at)}</time>
            </p>
            <p className="wallet-line">
              {[
                item.reasonCode && `原因 ${item.reasonCode}`,
                item.reference && `依据 ${item.reference}`,
                item.checklistVersion &&
                  `清单第 ${item.checklistVersion} 版，确认 ${item.checklist.length} 项`,
                item.hasNote && "有内部备注",
              ]
                .filter(Boolean)
                .join("　")}
            </p>
            {item.customerReason && (
              <p className="wallet-note">客户看到的说明：{item.customerReason}</p>
            )}
            {note(`EVENT:${item.revision}`)}
          </li>
        ))}
      </ol>
      {row.reviews.length > 0 && (
        <>
          <h4>两人复核单</h4>
          <ol className="wallet-events">
            {row.reviews.map((item) => (
              <li key={item.pairId}>
                <p>
                  <strong>
                    {actionNames[item.action]}
                    {`　${withdrawn(item) ? "已撤回" : pairStates[item.state]}`}
                  </strong>
                </p>
                <p className="wallet-line">
                  第一位 {person(item.proposedBy)}，发起于 {clock.at(item.proposedAt)}
                  {item.state === "PENDING"
                    ? `，须在 ${clock.at(item.dueAt)} 前决定。理由在第二位决定后才显示。`
                    : `，原因 ${item.reasonCode}，依据 ${item.reference}`}
                </p>
                {note(`REVIEW:${item.pairId}:REASON`)}
                {item.decidedAt && (
                  <p className="wallet-line">
                    {withdrawn(item) ? "发起人撤回" : "第二位"} {person(item.decidedBy)}，决定于{" "}
                    {clock.at(item.decidedAt)}
                    {item.decisionCode && `，原因 ${item.decisionCode}`}
                    {item.decisionReference && `，依据 ${item.decisionReference}`}
                  </p>
                )}
                {note(`REVIEW:${item.pairId}:DECISION`)}
              </li>
            ))}
          </ol>
        </>
      )}
    </section>
  );
}
