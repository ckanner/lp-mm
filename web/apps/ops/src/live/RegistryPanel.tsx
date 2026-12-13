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
  validObjectId,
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
  const [exact, match] = useState(false);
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
  const valid = exact
    ? validObjectId(search) && !wire.numberPattern.test(search.replace(/[_-]/g, ""))
    : !search || wire.safeRegistryText(search);
  const values = exact ? { ...draft, id: search, search: "" } : draft;
  const filter = Object.fromEntries(Object.entries(values).filter(([, value]) => !!value));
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
          <>
            {!draft.id && (
              <Select
                label="查找方式"
                value={exact ? "id" : "search"}
                options={{ search: "模糊查找", id: "精确编号" }}
                edit={(mode) => {
                  match(mode === "id");
                  edit({ ...draft, search: "" });
                }}
              />
            )}
            <Text
              label={exact ? "外部账户编号" : "编号或名称"}
              value={search}
              edit={(value) => edit({ ...draft, search: value })}
              max={exact ? 64 : 120}
            />
          </>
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
          {valid
            ? "条件已更改，请查询目录。"
            : exact
              ? "请填写公开业务编号。仅由数字和分隔符组成的长编号请从授权列表核对，或按编号短片段模糊查找。"
              : "请核对编号或名称，不能含银行账号。带字母的长编号可按精确编号查找。"}
        </p>
      )}
    </>
  );
}
