import type { WalletApplication, WalletField, WalletOwner } from "@lpmm/contracts/walletreview";
import type { Access } from "@lpmm/session/identity";
import { useId, useRef } from "react";
import { answer, fields, sections } from "./walletLabels";
import { lookFields, useLook } from "./walletLooks";

type Place = { access: Access; row: WalletApplication; reference: string };

export function WalletFields(props: Place) {
  const { row } = props;
  return (
    <section className="ops-detail wallet-block" aria-labelledby="wallet-fields">
      <h3 id="wallet-fields">申请资料</h3>
      <Groups {...props} fields={row.fields} ownerId="" holder="" />
      {row.owners.map((owner, index) => (
        <Owner key={owner.ownerId} {...props} owner={owner} name={`受益人 ${index + 1}`} />
      ))}
    </section>
  );
}
function Owner({ owner, name, ...place }: Place & { owner: WalletOwner; name: string }) {
  const heading = useId();
  const roles = [
    owner.principal && "直接负责人",
    owner.percent && `持股 ${owner.percent}%`,
    owner.controls && "有实际控制权",
  ].filter(Boolean);
  return (
    <section aria-labelledby={heading} className="wallet-owner">
      <h4 id={heading}>
        {name}　{roles.join("，")}
      </h4>
      <Groups {...place} fields={owner.fields} ownerId={owner.ownerId} holder={name} />
    </section>
  );
}
function Groups({
  fields: all,
  ownerId,
  holder,
  ...place
}: Place & { fields: readonly WalletField[]; ownerId: string; holder: string }) {
  const names = [...new Set(all.map((item) => item.section))];
  return names.map((section) => (
    <Group
      key={section}
      {...place}
      section={section}
      ownerId={ownerId}
      title={`${holder}${sections[section] ?? section}`}
      fields={all.filter((item) => item.section === section)}
    />
  ));
}
function Group({
  access,
  row,
  reference,
  section,
  ownerId,
  title,
  fields: shown,
}: Place & { section: string; ownerId: string; title: string; fields: readonly WalletField[] }) {
  const heading = useId();
  const name = useRef<HTMLHeadingElement>(null);
  const { look, retry, close, value, busy, notice, open } = useLook(access, lookFields);
  const label = value ? "隐藏原文" : open ? "用原编号重试" : "查看原文";
  function hide() {
    close();
    // Without a reference the button cannot be used any more.
    name.current?.focus();
  }
  const plain = value && new Map(value.map((item) => [item.field, item.value]));
  return (
    <section className="wallet-group" aria-labelledby={heading} data-open={!!value}>
      <div className="wallet-group-head">
        <h4 id={heading} ref={name} tabIndex={-1}>
          {title}
        </h4>
        {section && (
          <button
            type="button"
            className="ops-secondary"
            aria-label={`${label}，${title}`}
            disabled={!reference && !value}
            aria-disabled={!!busy || undefined}
            onClick={() =>
              value
                ? hide()
                : open
                  ? retry(open)
                  : look({
                      applicationId: row.applicationId,
                      version: row.version,
                      ownerId,
                      section,
                      reference,
                    })
            }
          >
            {label}
          </button>
        )}
      </div>
      <dl className="wallet-values">
        {shown.map((item) => (
          <div key={item.field}>
            <dt>{fields[item.field] ?? item.field}</dt>
            <dd>{answer(item.field, plain?.get(item.field) ?? item.value)}</dd>
          </div>
        ))}
      </dl>
      <p role="status" className="wallet-line">
        {busy ? "正在记录并打开原文…" : value ? "正在显示原文，两分钟后自动清除。" : notice}
      </p>
    </section>
  );
}
