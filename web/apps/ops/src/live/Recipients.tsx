import * as wire from "@lpmm/contracts/registry";
import { Facts } from "@lpmm/ui/Desk";
import { useState } from "react";
import { validAddress } from "./address";
import { BankForm, bankFacts, blankBank } from "./Externals";
import { Items } from "./Items";
import type { Desk } from "./navigation";
import {
  ActiveCodes,
  CanEdit,
  ChangeLog,
  choices,
  Review,
  Select,
  Stamp,
  Text,
} from "./RegistryControls";
import { Queue } from "./Remote";
import { checkRecipients, ownerAllowed, supported } from "./recipient";
import { directoryScope, titles, validBank, validObjectId, whole } from "./registry";
import { authorized, writable } from "./transactions";

const customers = { CUSTOMER: "客户" };
const owners = { ...customers, OWN: "自有" };
type Props = { desk: Desk };
export function Recipients({ desk }: Props) {
  const access = desk.access;
  const [adding, open] = useState(false);
  const [draft, edit] = useState({
    id: desk.target,
    ownerKind: desk.origin?.party ? "CUSTOMER" : "",
    party: desk.origin?.party ?? "",
    currency: "",
    channel: "",
    status: "",
  });
  const [active, search] = useState({ filter: draft, version: 0 });
  const global = whole(access),
    administration = writable(access, "BENEFICIARY_READ", "RECIPIENT_MANAGE");
  const available = directoryScope(access, "recipients");
  if (adding)
    return (
      <section className="ops-detail registry-add">
        <div className="ops-heading">
          <h2>新增收款方</h2>
          <button type="button" className="ops-secondary" onClick={() => open(false)}>
            取消新增
          </button>
        </div>
        <ActiveCodes access={access}>
          {(codes) => <AddRecipient desk={desk} codes={codes} />}
        </ActiveCodes>
      </section>
    );
  const valid =
    (!draft.currency || wire.assetPattern.test(draft.currency)) &&
    (!draft.party || ownerAllowed(access, "CUSTOMER", draft.party)) &&
    (!draft.channel || wire.codePattern.test(draft.channel));
  const filter = Object.fromEntries(Object.entries(draft).filter(([, value]) => !!value));
  return (
    <>
      <form
        className="registry-filter"
        onSubmit={(event) => {
          event.preventDefault();
          if (valid) search({ filter: draft, version: active.version + 1 });
        }}
      >
        {draft.id && (
          <button type="button" className="ops-secondary" onClick={() => desk.open("recipients")}>
            清除限定编号 {draft.id}
          </button>
        )}
        {desk.origin?.party ? (
          <label>
            客户机构编号
            <input readOnly value={desk.origin.party} />
          </label>
        ) : (
          <>
            <Select
              label="归属"
              value={draft.ownerKind}
              options={global ? owners : customers}
              blank="授权范围"
              edit={(ownerKind) => edit({ ...draft, ownerKind, party: "" })}
            />
            {draft.ownerKind !== "OWN" && (
              <Text
                label="客户机构编号"
                value={draft.party}
                edit={(party) => edit({ ...draft, party })}
              />
            )}
          </>
        )}
        <Text
          label="币种"
          value={draft.currency}
          edit={(currency) => edit({ ...draft, currency })}
          max={12}
        />
        <Text
          label="链或通道编码"
          value={draft.channel}
          edit={(channel) => edit({ ...draft, channel })}
        />
        <Select
          label="状态"
          value={draft.status}
          options={titles}
          blank="全部状态"
          edit={(status) => edit({ ...draft, status })}
        />
        <button type="submit" className="ops-secondary" disabled={!valid}>
          查询白名单
        </button>
        <CanEdit enabled={administration && available && authorized(access, "REGISTRY_READ")}>
          <button type="button" className="ops-primary" onClick={() => open(true)}>
            新增收款方
          </button>
        </CanEdit>
      </form>
      {active.filter !== draft ? (
        <p role="status">
          {valid ? "筛选已更改，请查询白名单。" : "请核对授权客户、币种和通道编码。"}
        </p>
      ) : (
        <Queue
          key={active.version}
          path="/recipients"
          access={access}
          filter={filter}
          limit={50}
          decode={wire.recipients}
          check={(data) => checkRecipients(data, access, filter)}
        >
          {(data) => (
            <Stamp asOf={data.asOf}>
              <Items
                manual={!!desk.origin?.party}
                title="收款方"
                initial={desk.target}
                pin={desk.pin}
                rows={data.items}
                summary={(row) => (
                  <>
                    <span>
                      <b>{row.id}</b>
                      <small>
                        {row.party || owners.OWN} · {row.channel}
                      </small>
                    </span>
                    <span>
                      {row.currency}
                      <strong>{titles[row.status]}</strong>
                    </span>
                  </>
                )}
              >
                {(row) => <Recipient desk={desk} row={row} editable={administration} />}
              </Items>
            </Stamp>
          )}
        </Queue>
      )}
    </>
  );
}
function Recipient({ desk, row, editable }: Props & { row: wire.Recipient; editable: boolean }) {
  const facts = [
    ["收款方编号", row.id],
    ["归属", row.party || owners.OWN],
    ["币种", row.currency],
    ["通道", row.channel],
    ...(row.bank
      ? ([
          ["户名", row.bank.holder],
          ["银行", row.bank.bankName],
          ["地区", row.bank.region],
          ["银行账号", `•••• ${row.bank.last4}`],
        ] as const)
      : ([["链上地址", row.address as string]] as const)),
  ] as const;
  const active = row.status === "ACTIVE";
  return (
    <>
      <div className="ops-heading">
        <h2>{row.id}</h2>
        <span>
          {titles[row.status]} · 版本 {row.version}
        </span>
      </div>
      <Facts values={facts} />
      <p className="ops-muted live-stamp">
        {active
          ? "仅适用于指定归属、币种和通道。付款登记须再次核对收款信息。"
          : "已停用，不能用于新增付款登记。"}
      </p>
      <ChangeLog desk={desk} id={row.id} />
      <CanEdit enabled={active && editable}>
        <Review
          title="停用收款方"
          valid
          facts={[...facts, ["原版本", row.version]]}
          send={(e, id) =>
            desk.submit(
              {
                kind: "recipient",
                row,
                input: { ...e, id: row.id, expectedVersion: row.version, action: "DISABLE" },
              },
              id,
            )
          }
        >
          <p className="ops-notice" data-warn="true">
            确认后停止使用此目标，已登记的收付和审计记录保留。
          </p>
        </Review>
      </CanEdit>
    </>
  );
}
function AddRecipient({ desk, codes }: Props & { codes: readonly wire.Entry[] }) {
  const { access } = desk;
  const [ownerKind, choose] = useState<wire.Recipient["ownerKind"]>("CUSTOMER");
  const [party, select] = useState(desk.origin?.party ?? ""),
    [currency, switchTo] = useState(""),
    [channel, route] = useState("");
  const [id, identify] = useState(""),
    [address, enter] = useState("");
  const [bank, change] = useState<wire.Bank>(blankBank);
  const parties = Object.fromEntries(
    access.profile.accounts.filter((row) => !row.internal).map((row) => [row.id, row.name]),
  );
  const channels = codes.filter((row) => row.kind === "CHANNEL");
  const currencies = codes.filter(
    (row) => row.kind === "CURRENCY" && channels.some((item) => supported(item, row.code)),
  );
  const eligible = channels.filter((row) => supported(row, currency));
  const selected = eligible.find((row) => row.code === channel);
  const banking = selected?.channelType === "BANK";
  const addressOK = validAddress(currency, channel, address);
  const valid =
    validObjectId(id) &&
    ownerAllowed(access, ownerKind, party) &&
    !!selected &&
    currencies.some((row) => row.code === currency) &&
    (banking ? validBank(bank) : addressOK);
  function reset() {
    change(blankBank);
    enter("");
  }
  function clear() {
    reset();
    identify("");
    switchTo("");
    route("");
  }
  return (
    <Review
      evidenceScope={JSON.stringify([ownerKind, party, currency, channel, id])}
      title="新增收款方"
      valid={valid}
      facts={[
        ["收款方编号", id],
        ["归属", party || owners.OWN],
        ["币种", currency],
        ["通道", channel],
        ...(banking ? bankFacts(bank) : ([["链上地址", address]] as const)),
      ]}
      send={(e, key) =>
        desk.submit(
          {
            kind: "recipient",
            input: {
              ...e,
              action: "CREATE",
              expectedVersion: "0",
              ownerKind,
              id,
              currency,
              channel,
              ...(party ? { party } : {}),
              ...(banking ? { bank } : { network: channel, address }),
            },
          },
          key,
        )
      }
    >
      {desk.origin?.party ? (
        <p>本次收款方归属　客户 {party}</p>
      ) : (
        <>
          <Select
            label="收款方归属"
            value={ownerKind}
            options={whole(access) ? owners : customers}
            edit={(value) => {
              choose(value);
              select("");
              clear();
            }}
          />
          {ownerKind === "CUSTOMER" &&
            (access.profile.grants.includes("OPS_ALL_PARTIES") ? (
              <Text
                label="客户机构编号"
                value={party}
                edit={(value) => {
                  select(value);
                  clear();
                }}
              />
            ) : (
              <Select
                label="客户机构"
                value={party}
                blank="选择授权机构"
                options={parties}
                edit={(value) => {
                  select(value);
                  clear();
                }}
              />
            ))}
        </>
      )}
      <Text label="收款方编号" value={id} edit={identify} />
      <Select
        label="收款币种"
        value={currency}
        options={choices(currencies)}
        blank="选择可用币种"
        edit={(value) => {
          switchTo(value);
          route("");
          reset();
        }}
      />
      <Select
        label="链或银行通道"
        value={channel}
        options={choices(eligible)}
        blank="选择与币种匹配的通道"
        edit={(value) => {
          route(value);
          reset();
        }}
      />
      {!currencies.length && (
        <p className="ops-notice" data-warn="true">
          没有可用的币种与通道组合，请先核对字典。
        </p>
      )}
      {selected &&
        (banking ? (
          <BankForm bank={bank} change={change} />
        ) : (
          <>
            <Text label="链上地址" value={address} edit={enter} max={90} />
            <p className="ops-muted">
              {channel === "BITCOIN"
                ? "仅支持比特币主网小写 Bech32 v0 地址。"
                : "仅支持符合 ERC-55 校验的以太坊地址。"}
              当前通道不接收备注标签。
            </p>
            {address && !addressOK && (
              <p role="alert" className="ops-hint">
                地址格式、网络或校验和不符，请重新核对。
              </p>
            )}
          </>
        ))}
    </Review>
  );
}
