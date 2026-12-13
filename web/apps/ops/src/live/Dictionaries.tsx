import * as wire from "@lpmm/contracts/registry";
import { Facts } from "@lpmm/ui/Desk";
import { useState } from "react";
import { Items } from "./Items";
import type { Desk } from "./navigation";
import {
  CanEdit,
  ChangeLog,
  disableImpact,
  type RegistryProps,
  Review,
  Select,
  Stamp,
  Text,
} from "./RegistryControls";
import { Queue } from "./Remote";
import { checkCodes, codes, dictionaryKey, titles, validDictionary, whole } from "./registry";
import { writable } from "./transactions";

const channels = { BANK: "银行通道", CHAIN: "区块链" };
const networks = { BITCOIN: "BITCOIN", ETHEREUM: "ETHEREUM" };
export function Dictionaries({ desk, filter }: RegistryProps) {
  return (
    <Queue
      access={desk.access}
      path="/dictionaries"
      filter={filter}
      limit={50}
      decode={wire.dictionaries}
      check={(page) => checkCodes(page, desk.access.profile.organization, filter)}
    >
      {(page) => (
        <Stamp asOf={page.asOf}>
          <Items
            title="字典项"
            initial={desk.target}
            pin={desk.pin}
            rows={page.items.map((row) => ({ id: dictionaryKey(row), ...row }))}
            summary={(row) => (
              <>
                <span>
                  <b>{row.code}</b>
                  <small>{row.name}</small>
                </span>
                <span>
                  {codes[row.kind]}
                  <strong>{titles[row.status]}</strong>
                </span>
              </>
            )}
          >
            {(row) => (
              <>
                <div className="ops-heading">
                  <h2>{row.name}</h2>
                  <span>
                    {titles[row.status]} · 版本 {row.version}
                  </span>
                </div>
                <Facts
                  values={[
                    ["类别", codes[row.kind]],
                    ["编码", row.code],
                    ["通道类型", row.channelType ? channels[row.channelType] : "不适用"],
                  ]}
                />
                <ChangeLog desk={desk} id={row.id} />
                <CanEdit
                  enabled={
                    row.status === "ACTIVE" &&
                    whole(desk.access) &&
                    writable(desk.access, "REGISTRY_READ", "DICTIONARY_MANAGE")
                  }
                >
                  <DictionaryEdit desk={desk} row={row} />
                </CanEdit>
              </>
            )}
          </Items>
        </Stamp>
      )}
    </Queue>
  );
}
function DictionaryEdit({ desk, row }: { desk: Desk; row: wire.Entry }) {
  const [action, select] = useState<"RENAME" | "DISABLE">("RENAME");
  const [name, rename] = useState(row.name);
  const change = action === "RENAME";
  return (
    <Review
      key={action}
      title={change ? "修改显示名" : "停用字典项"}
      valid={!change || (name !== row.name && wire.safeRegistryText(name))}
      facts={[
        ["编码", row.code],
        ["原版本", row.version],
        ["原显示名", row.name],
        ["变更为", change ? name : "停用"],
        ...(change ? [] : [disableImpact]),
      ]}
      send={(e, id) =>
        desk.submit(
          {
            kind: "registry",
            page: "dictionaries",
            input: {
              ...e,
              action,
              kind: row.kind,
              code: row.code,
              expectedVersion: row.version,
              ...(change ? { name } : {}),
            },
          },
          id,
        )
      }
    >
      <Select<"RENAME" | "DISABLE">
        label="变更方式"
        value={action}
        edit={select}
        options={{ RENAME: "修改显示名", DISABLE: "停用字典项" }}
      />
      {change ? (
        <Text label="新显示名" value={name} edit={rename} max={120} />
      ) : (
        <p className="ops-notice" data-warn="true">
          停用后不再可选，已被引用的编码不能停用。
        </p>
      )}
    </Review>
  );
}

export function NewDictionary({ desk }: { desk: Desk }) {
  const [kind, select] = useState<wire.Entry["kind"]>("VENUE");
  const [type, setType] = useState<keyof typeof channels>("BANK");
  const [custom, set] = useState(""),
    [name, rename] = useState("");
  const entity = desk.access.profile.organization,
    code = kind === "ENTITY" ? entity : custom;
  const channel = kind === "CHANNEL";
  function reset() {
    rename("");
    set("");
  }
  return (
    <Review
      key={kind + type}
      title="新增字典项"
      valid={validDictionary(kind, code, entity, type) && wire.safeRegistryText(name)}
      facts={[
        ["类别", channel ? channels[type] : codes[kind]],
        ["固定编码", code],
        ["显示名", name],
      ]}
      send={(e, id) =>
        desk.submit(
          {
            kind: "registry",
            page: "dictionaries",
            input: {
              ...e,
              kind,
              code,
              action: "CREATE",
              expectedVersion: "0",
              name,
              ...(channel ? { channelType: type } : {}),
            },
          },
          id,
        )
      }
    >
      <Select
        label="字典类别"
        value={kind}
        options={codes}
        edit={(value) => {
          select(value);
          reset();
        }}
      />
      {channel && (
        <Select
          label="通道类型"
          value={type}
          options={channels}
          edit={(value) => {
            setType(value);
            reset();
          }}
        />
      )}
      {kind === "ENTITY" ? (
        <p>法人编码　{entity}</p>
      ) : channel && type === "CHAIN" ? (
        <Select
          label="链编码"
          value={code}
          edit={set}
          options={networks}
          blank="请选择已支持的网络"
        />
      ) : (
        <Text label="固定编码" value={code} edit={set} />
      )}
      <Text label="显示名" value={name} edit={rename} max={120} />
    </Review>
  );
}
