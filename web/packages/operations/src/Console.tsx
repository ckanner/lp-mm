import { operationsView } from "@lpmm/session/roles";
import { NoAccess } from "@lpmm/ui/Access";
import { Facts } from "@lpmm/ui/Desk";
import { type ReactNode, useId, useState } from "react";
import { Audit } from "./Audit";
import {
  type Catalogue,
  type ConfigGateway,
  display,
  type Identity,
  type RecordLine,
  type Resource,
  type Result,
  type Section,
  sections,
  validate,
  validReason,
} from "./configuration";
import { Progress, useOperation } from "./useOperation";
import "./operations.css";

export type PanelContext = Readonly<{
  section: Section;
  fromRisk?: boolean;
  target: string | undefined;
  visit: (section: Section, id?: string) => void;
  writable: boolean;
  can: (grant: string) => boolean;
  locked: boolean;
  hold: (locked: boolean) => void;
  record: (entry: RecordLine) => void;
  revoke: () => void;
}>;
type Props = Readonly<{
  identity: Identity;
  catalogue: Catalogue;
  gateway: ConfigGateway;
  tools?: (context: PanelContext) => ReactNode;
  panels?: Partial<Record<Section, (context: PanelContext) => ReactNode>>;
  afterDetail?: Partial<Record<Section, (context: PanelContext, resource: Resource) => ReactNode>>;
}>;
type Edit = { value: string; reason: string; confirm: boolean };
const menu = Object.keys(sections) as Section[];

export function Console(props: Props) {
  const { principal, authorizationVersion, role, write } = props.identity;
  if (operationsView(role) === "denied") return <NoAccess area="内网运营" />;
  return (
    <Workspace key={JSON.stringify([principal, authorizationVersion, role, write])} {...props} />
  );
}
function Workspace({ identity, catalogue, gateway, tools, panels, afterDetail }: Props) {
  const [current, replace] = useState(catalogue);
  const [section, open] = useState<Section>("parties");
  const [selection, select] = useState<string>();
  const [fromRisk, setFromRisk] = useState(false);
  const [edit, change] = useState<Edit>();
  const [denied, revoke] = useState(false);
  const [held, hold] = useState(false);
  const [history, append] = useState<readonly RecordLine[]>([]);
  const [message, report] = useState("");
  const [failed, warn] = useState(false);
  const writable = operationsView(identity.role) === "operations" && !denied;
  const rows = current.items.filter((row) => row.section === section);
  const item = rows.find((row) => row.id === selection) ?? rows[0];
  const allowed = writable && !!item && identity.write.includes(item.id);
  const operation = useOperation<Result>(
    (id) => gateway.lookup(id),
    ({ operationId, result }) => {
      change(undefined);
      warn(result.status !== "saved");
      if (result.status === "denied") {
        revoke(true);
        report("权限已被撤销，写入已停止。请重新核实权限。");
      } else if (result.status === "invalid") {
        report("服务端未接受此次变更，请核对内容和允许范围。");
      } else {
        if (BigInt(result.current.revision) < BigInt(current.revision)) {
          warn(true);
          report("回传的版本较旧，未覆盖当前目录。请按操作号核实结果。");
          return;
        }
        replace(result.current);
        report(
          result.status === "saved"
            ? `已生效。操作号 ${operationId}`
            : "版本冲突，已取回新版本。本次修改未保存，请重新核对。",
        );
      }
    },
  );
  function navigate(next: Section, id?: string) {
    setFromRisk(section === "risk" && next === "positions" && !!id);
    open(next);
    select(id);
    change(undefined);
    report("");
  }
  const context: PanelContext = {
    section,
    fromRisk,
    target: selection,
    visit: navigate,
    writable,
    can: (grant) => writable && identity.write.includes(grant),
    locked: held,
    hold,
    record: (entry) =>
      append((previous) => [
        entry,
        ...previous.filter((row) => row.operationId !== entry.operationId),
      ]),
    revoke: () => revoke(true),
  };
  return (
    <>
      <header className="masthead">
        <div className="ops-width ops-bar">
          <span className="brand">
            <i aria-hidden="true" />
            LP-MM
          </span>
          <span>内网运营</span>
          <span className="ops-actor">
            {identity.principal}　·　{writable ? "运营操作" : "内部只读"}
          </span>
        </div>
      </header>
      <nav className="ops-nav" aria-label="运营六模块">
        <div className="ops-width">
          {menu.map((key) => (
            <button
              type="button"
              key={key}
              aria-current={section === key ? "page" : undefined}
              disabled={operation.locked || held}
              onClick={() => navigate(key)}
            >
              {sections[key]}
            </button>
          ))}
        </div>
      </nav>
      <main className="ops-width ops-main">
        {tools?.(context)}
        <div className="ops-heading ops-title">
          <div>
            <p>
              运营中心　/　
              {allowed
                ? "按权限配置与复核"
                : panels?.[section] && writable
                  ? "授权核查"
                  : "只读复核"}
            </p>
            <h1>{sections[section]}</h1>
          </div>
          {!panels?.[section] && (
            <p>
              目录版本 {current.revision}
              <br />
              数据时点　{current.asOf.replace("T", " ").replace("Z", " UTC")}
            </p>
          )}
        </div>
        {message && (
          <p className="ops-notice" data-warn={failed} role="status">
            {message}
          </p>
        )}
        {panels?.[section]?.(context) ?? (
          <div className="ops-grid">
            <section className="ops-directory" aria-label="对象列表">
              <div className="ops-heading">
                <h2>核查对象</h2>
                <span>{rows.length} 项</span>
              </div>
              {rows.map((row) => (
                <button
                  type="button"
                  key={row.id}
                  aria-pressed={row.id === item?.id}
                  disabled={operation.locked || held}
                  onClick={() => navigate(section, row.id)}
                >
                  <span>
                    <b>{row.name}</b>
                    <small>{row.id}</small>
                  </span>
                  <span>
                    <span>{row.field}</span>
                    <strong>{display(row)}</strong>
                  </span>
                </button>
              ))}
            </section>
            {item ? (
              <section className="ops-detail" aria-label="当前记录">
                <div className="ops-heading">
                  <h2>{item.name}</h2>
                  <span>版本 {item.version}</span>
                </div>
                <p className="ops-value">
                  <span>{item.field}</span>
                  <strong>{display(item)}</strong>
                </p>
                <Facts values={item.facts} />
                <p className="ops-muted">{item.note}</p>
                {item.disabled && (
                  <p className="ops-notice" data-warn="true">
                    {item.disabled}
                  </p>
                )}
                {allowed &&
                  item.rules.kind !== "fixed" &&
                  (edit ? (
                    <Editor
                      edit={edit}
                      change={change}
                      item={item}
                      principal={identity.principal}
                      locked={operation.locked}
                      confirm={() => {
                        report("");
                        operation.submit((operationId) =>
                          gateway.save({
                            operationId,
                            resourceId: item.id,
                            expectedVersion: item.version,
                            value: edit.value,
                            reason: edit.reason.trim(),
                          }),
                        );
                      }}
                    />
                  ) : (
                    <button
                      type="button"
                      className="ops-primary"
                      disabled={!!item.disabled || held}
                      onClick={() => {
                        change({ value: item.value, reason: "", confirm: false });
                        report("");
                      }}
                    >
                      编辑配置
                    </button>
                  ))}
                <Progress operation={operation} />
                {!edit && afterDetail?.[section]?.(context, item)}
              </section>
            ) : (
              <p className="ops-notice">暂无授权的核查对象</p>
            )}
          </div>
        )}
        <Audit key={section} section={section} rows={[...history, ...current.audit]} />
      </main>
    </>
  );
}
function Editor({
  edit,
  item,
  principal,
  change,
  locked,
  confirm,
}: {
  edit: Edit;
  item: Resource;
  principal: string;
  change: (next: Edit | undefined) => void;
  locked: boolean;
  confirm: () => void;
}) {
  const fieldId = useId();
  const issue = validate(item, edit.value);
  const blocked = !!issue || !validReason(edit.reason);
  return (
    <div className="ops-edit">
      {edit.confirm ? (
        <section aria-label="核对变更">
          <h3>核对变更</h3>
          <Facts
            values={[
              ["变更前", display(item)],
              ["变更后", display(item, edit.value)],
              ["操作者", principal],
              ["变更原因", edit.reason.trim()],
              ["生效时间", "服务端复核通过后立即生效"],
            ]}
          />
          <div className="ops-actions">
            <button
              className="ops-primary"
              type="button"
              disabled={locked || blocked}
              onClick={confirm}
            >
              确认保存
            </button>
            <button
              className="ops-secondary"
              type="button"
              disabled={locked}
              onClick={() => change({ ...edit, confirm: false })}
            >
              返回修改
            </button>
          </div>
        </section>
      ) : (
        <>
          <label htmlFor={fieldId}>
            {item.field}
            {item.unit && `（${item.unit}）`}
            {item.rules.kind === "choice" ? (
              <select
                id={fieldId}
                value={edit.value}
                onChange={(e) => change({ ...edit, value: e.target.value })}
              >
                {item.rules.options.map((option) => (
                  <option key={option.value} value={option.value}>
                    {option.title}
                  </option>
                ))}
              </select>
            ) : (
              <input
                id={fieldId}
                type="text"
                inputMode="decimal"
                value={edit.value}
                aria-invalid={!!issue}
                onChange={(e) => change({ ...edit, value: e.target.value })}
              />
            )}
          </label>
          {issue && (
            <p className="ops-hint" role="status">
              {issue}
            </p>
          )}
          <label>
            变更原因
            <textarea
              maxLength={120}
              rows={2}
              value={edit.reason}
              onChange={(e) => change({ ...edit, reason: e.target.value })}
            />
          </label>
          <div className="ops-actions">
            <button
              type="button"
              className="ops-primary"
              disabled={blocked}
              onClick={() => change({ ...edit, confirm: true })}
            >
              核对变更
            </button>
            <button type="button" className="ops-secondary" onClick={() => change(undefined)}>
              取消编辑
            </button>
          </div>
        </>
      )}
    </div>
  );
}
