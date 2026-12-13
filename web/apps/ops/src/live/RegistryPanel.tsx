import * as wire from "@lpmm/contracts/registry";
import { useState } from "react";
import { Accounts, NewAccount } from "./Accounts";
import { Dictionaries, NewDictionary } from "./Dictionaries";
import { Externals, NewExternal } from "./Externals";
import type { Desk } from "./navigation";
import { ActiveCodes, CanEdit, Select, Text } from "./RegistryControls";
import {
  codes,
  type Directory,
  directoryScope,
  grants,
  kinds,
  registryLocation,
  roles,
  titles,
} from "./registry";
import { writable } from "./transactions";
import "./registry.css";

const dirs = {
  dictionaries: { label: "字典项", component: Dictionaries, options: codes },
  externals: { label: "外部账户", component: Externals, options: kinds },
  accounts: { label: "账本账户", component: Accounts, options: roles },
};
export function RegistryPanel({ desk, page }: { desk: Desk; page: Directory }) {
  const bank = desk.origin?.scope?.code === "FIAT_BANK";
  const [draft, edit] = useState({
    ...registryLocation(page, desk.target),
    ...(bank ? { kind: "BANK" } : {}),
    status: "",
    search: "",
  });
  const [query, apply] = useState({ filters: draft, version: 0 });
  const [adding, show] = useState(false);
  const { label, component: List, options } = dirs[page];
  const active = directoryScope(desk.access, page);
  const mayWrite = writable(desk.access, "REGISTRY_READ", grants[page]) && active;
  if (adding)
    return (
      <section className="ops-detail registry-add">
        <div className="ops-heading">
          <h2>新增{label}</h2>
          <button type="button" className="ops-secondary" onClick={() => show(false)}>
            取消新增
          </button>
        </div>
        {page === "dictionaries" ? (
          <NewDictionary desk={desk} />
        ) : (
          <ActiveCodes access={desk.access}>
            {(rows) =>
              page === "accounts" ? (
                <NewAccount desk={desk} codes={rows} />
              ) : (
                <NewExternal desk={desk} codes={rows} />
              )
            }
          </ActiveCodes>
        )}
      </section>
    );
  const { search } = draft;
  const valid = !search || wire.safeName(search);
  const filter = Object.fromEntries(Object.entries(draft).filter(([, value]) => !!value));
  const create = (
    <CanEdit enabled={mayWrite}>
      <button type="button" className="ops-primary" onClick={() => show(true)}>
        新增{label}
      </button>
    </CanEdit>
  );
  return (
    <>
      <form
        className="registry-filter"
        onSubmit={(event) => {
          event.preventDefault();
          if (valid) apply({ filters: draft, version: query.version + 1 });
        }}
      >
        {draft.id && (
          <button
            className="ops-secondary"
            type="button"
            onClick={() => edit({ ...draft, ...registryLocation(page, "") })}
          >
            清除限定编号 {draft.id}
          </button>
        )}
        <Select
          label="类别"
          value={draft.kind}
          edit={(kind) => edit({ ...draft, kind })}
          options={bank ? { BANK: kinds.BANK } : (options as Record<string, string>)}
          blank={bank ? "" : "全部类别"}
        />
        <Select
          label="状态"
          value={draft.status}
          edit={(status) => edit({ ...draft, status })}
          options={titles}
          blank="全部状态"
        />
        {page === "externals" && (
          <Text
            label="编号或名称"
            value={search}
            edit={(value) => edit({ ...draft, search: value })}
            max={120}
          />
        )}
        <button type="submit" className="ops-secondary" disabled={!valid}>
          查询目录
        </button>
        {!bank && create}
      </form>
      {query.filters === draft ? (
        <List
          key={query.version}
          desk={draft.id ? desk : { ...desk, target: "", pin: undefined }}
          filter={filter}
          missingBank={bank && create}
        />
      ) : (
        <p role="status">
          {valid ? "条件已更改，请查询目录。" : "请核对编号或名称，不能含银行账号。"}
        </p>
      )}
    </>
  );
}
