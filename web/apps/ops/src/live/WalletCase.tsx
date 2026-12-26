import { requireShape } from "@lpmm/contracts/operations";
import { validID } from "@lpmm/contracts/session";
import { type WalletApplication, walletApplication } from "@lpmm/contracts/walletreview";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { Fragment, type ReactNode, useEffect, useRef, useState } from "react";
import type { Desk } from "./navigation";
import { useRecord } from "./useRecord";
import { WalletDecide } from "./WalletDecide";
import { WalletFields } from "./WalletFields";
import { WalletHistory, WalletProgress } from "./WalletHistory";
import { WalletPapers } from "./WalletPapers";
import { accountStates, applicants, contents, statuses, userState } from "./walletLabels";

/** What a page shows while a record is on its way, missing, out of date or not to be had. */
export function RecordFrame({
  title,
  busy,
  failed,
  loaded,
  changed,
  missing,
  reload,
  back,
  children,
}: {
  title: string;
  busy: boolean;
  failed: "missing" | "unavailable" | undefined;
  loaded: boolean;
  /** What the last reading has replaced, in words. Nothing of it is left on the page. */
  changed: string;
  missing: string;
  reload: () => void;
  back: () => void;
  children: ReactNode;
}) {
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => heading.current?.focus(), []);
  // What had the focus may have gone with the version before.
  useEffect(() => {
    if (changed && document.activeElement === document.body) heading.current?.focus();
  }, [changed]);
  return (
    <article aria-busy={busy} className="wallet-case">
      <div className="ops-heading">
        <h2 ref={heading} tabIndex={-1}>
          {title}
        </h2>
        <div className="ops-actions">
          <button type="button" className="ops-secondary" onClick={back}>
            返回名单
          </button>
          <button
            type="button"
            className="ops-secondary"
            aria-disabled={busy}
            onClick={() => !busy && reload()}
          >
            刷新
          </button>
        </div>
      </div>
      <p role="status" className="wallet-line" data-warn={!busy && !!changed}>
        {busy ? "正在读取…" : changed}
      </p>
      {failed && (
        <p className="ops-notice" role="alert" data-warn="true">
          {failed === "missing"
            ? missing
            : loaded
              ? "刷新没有成功，下方是上次读到的内容。请重新刷新后再作决定。"
              : "没有读到可核实的记录。请检查连接后刷新，仍不成功时请核对权限。"}
        </p>
      )}
      {children}
    </article>
  );
}

/** The one place to enter the case that looks are recorded for. */
export function Citation({
  value,
  change,
  help,
}: {
  value: string;
  change: (value: string) => void;
  help: string;
}) {
  return (
    <section className="ops-detail wallet-block wallet-citation" aria-label="查看依据">
      <label>
        查看的依据编号
        <input
          value={value}
          maxLength={64}
          autoComplete="off"
          aria-describedby="wallet-cited"
          onChange={(event) => change(event.currentTarget.value.trim())}
        />
      </label>
      <p id="wallet-cited" className="ops-muted">
        {validID(value) ? "" : "请先填写工单或案件编号，只含字母、数字、短横线和下划线。"}
        {help}
        每次查看都会记录您的账号、时间和依据编号，并计入每小时和每天的次数上限，上限待合规确认。内容两分钟后自动清除，切到后台或打印时立即清除。
      </p>
    </section>
  );
}

export function WalletCase({ id, desk, back }: { id: string; desk: Desk; back: () => void }) {
  const { access } = desk;
  const { data, before, busy, failed, reload } = useRecord<WalletApplication>(
    access,
    `/wallet/applications/${id}`,
    walletApplication,
    (row) => requireShape(row.applicationId === id),
  );
  const [cited, cite] = useState("");
  const clock = useBusinessTime();
  const reference = validID(cited) ? cited : "";
  const shared = { access, reference };
  return (
    <RecordFrame
      title={`申请 ${id}`}
      busy={busy}
      failed={failed}
      loaded={!!data}
      changed={
        data && before && before.version !== data.version
          ? `申请已更新为第 ${data.version} 版，请重新核对。`
          : ""
      }
      missing="没有找到这份申请。请返回名单核对编号。"
      reload={reload}
      back={back}
    >
      {data && (
        <>
          <section className="ops-detail wallet-block" aria-label="申请概况">
            <p className="ops-value">
              <span>
                {applicants[data.kind]}　第 {data.version} 版
              </span>
              <strong>{statuses[data.status]}</strong>
            </p>
            <Facts
              values={[
                ["客户 UID", data.uid],
                ["注册邮箱", data.email],
                ["提交时间", clock.at(data.submittedAt)],
                ["状态更新时间", clock.at(data.statusAt)],
                ["注册时间", clock.at(data.registeredAt)],
                ["登录账号", userState(data.userStatus)],
                ["资金账户", accountStates[data.accountStatus]],
                ...(data.finalRefusal
                  ? ([
                      ["最终拒绝", data.released ? "已允许重新申请" : "身份核验已作最终拒绝"],
                    ] as const)
                  : []),
                ["读取时间", clock.at(data.asOf)],
              ]}
            />
          </section>
          <Citation value={cited} change={cite} help="恢复账户和允许重新申请须两人各自填写依据。" />
          {/* Whatever was opened, ticked or written belongs to this version only. */}
          <Fragment key={data.version}>
            <div className="wallet-compare">
              {data.content === "SHOWN" ? (
                <WalletFields {...shared} row={data} />
              ) : (
                <section className="ops-detail wallet-block" aria-label="申请资料">
                  <p className="ops-notice" data-warn="true">
                    {contents[data.content]}
                  </p>
                </section>
              )}
              <section className="ops-detail wallet-block" aria-labelledby="wallet-papers">
                <h3 id="wallet-papers">附件</h3>
                <p className="ops-muted">
                  附件转成图像逐页查看，不能下载原件。有空白页或无法辨认的页面，就要求客户重新提交。PDF
                  每份不超过 20 页，此上限待业务确认。
                </p>
                {data.preview === "UNAVAILABLE" && (
                  <p className="ops-notice" data-warn="true">
                    本机暂时不能预览附件。请联系运维恢复，期间不能通过申请。
                  </p>
                )}
                <WalletPapers
                  {...shared}
                  papers={data.papers}
                  empty="这一版没有附件。"
                  source={{
                    applicationId: data.applicationId,
                    version: data.version,
                    recoveryId: "",
                  }}
                  owners={data.owners}
                  ready={data.preview === "READY"}
                  unseen={data.unseen}
                  required={data.status === "PENDING_INTERNAL"}
                  seen={reload}
                />
              </section>
            </div>
            <WalletProgress row={data} />
            <WalletHistory {...shared} row={data} />
            {!failed && (
              <WalletDecide
                row={data}
                principal={access.profile.principal}
                reference={cited}
                cite={cite}
                submit={desk.submit}
              />
            )}
          </Fragment>
        </>
      )}
    </RecordFrame>
  );
}
