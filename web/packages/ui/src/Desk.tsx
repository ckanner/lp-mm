import Button from "antd/es/button";
import ConfigProvider from "antd/es/config-provider";
import Input, { type InputRef } from "antd/es/input";
import { type ReactNode, StrictMode, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import "./theme.css";

type Row = Readonly<{
  id: string;
  name: string;
  status: string;
  context: string;
  value: string;
}>;

type DeskProps<T extends Row> = Readonly<{
  area: string;
  title: string;
  listTitle: string;
  records: readonly T[];
  children: (record: T) => ReactNode;
}>;

const theme = {
  token: {
    colorPrimary: "#006653",
    colorText: "#102b3e",
    colorTextPlaceholder: "#567083",
    colorBorder: "#97adbb",
    borderRadius: 8,
    controlHeight: 44,
    fontFamily: 'system-ui, "PingFang SC", "Microsoft YaHei", sans-serif',
    motion: false,
  },
};

export function mount(app: ReactNode) {
  const container = document.getElementById("root");
  if (!container) throw new Error("缺少入口容器");
  createRoot(container).render(<StrictMode>{app}</StrictMode>);
}

export function Desk<T extends Row>({ area, title, listTitle, records, children }: DeskProps<T>) {
  const [query, setQuery] = useState("");
  const [selection, select] = useState<string>();
  const search = useRef<InputRef>(null);
  const visible = records.filter(({ name, id, context }) =>
    [name, id, context].join(" ").toLowerCase().includes(query.trim().toLowerCase()),
  );
  const current = visible.find((row) => row.id === selection) ?? visible[0];

  return (
    <ConfigProvider theme={theme}>
      <header className="masthead">
        <div className="shell bar">
          <span className="brand">
            <i aria-hidden="true" />
            LP-MM
          </span>
          <span className="area">{area}</span>
          <span className="mode">本地样例 · 只读</span>
        </div>
      </header>
      <main className="shell">
        <h1>{title}</h1>
        <div className="workspace">
          <section className="panel picker" aria-label={listTitle}>
            <div className="section-title">
              <h2>{listTitle}</h2>
              <span aria-live="polite">{visible.length} 条</span>
            </div>
            <Input
              ref={search}
              type="search"
              aria-label="搜索记录"
              placeholder="搜索名称、编号或币对"
              value={query}
              onChange={(e) => {
                setQuery(e.target.value);
                select(undefined);
              }}
            />
            <ul className="rows">
              {visible.map((row) => (
                <li key={row.id}>
                  <button
                    type="button"
                    aria-pressed={row.id === current?.id}
                    onClick={() => select(row.id)}
                  >
                    <span>
                      <strong>{row.name}</strong>
                      <small>{row.id}</small>
                    </span>
                    <span>
                      <small>{row.context}</small>
                      <small>{row.status}</small>
                    </span>
                    <b>{row.value}</b>
                  </button>
                </li>
              ))}
            </ul>
          </section>
          <section className="panel detail" aria-label="当前记录" aria-live="polite">
            {current ? (
              <div key={current.id}>
                <div className="section-title">
                  <span>{current.id}</span>
                  <strong className="status">{current.status}</strong>
                </div>
                <h2>{current.name}</h2>
                {children(current)}
              </div>
            ) : (
              <div className="empty">
                <h2>没有匹配的记录</h2>
                <Button
                  onClick={() => {
                    setQuery("");
                    search.current?.focus();
                  }}
                >
                  清空搜索
                </Button>
              </div>
            )}
          </section>
        </div>
        <p className="footnote">数据来自本地示例，未连接账户或交易通道。</p>
      </main>
    </ConfigProvider>
  );
}

export function Facts({ values }: { values: readonly (readonly [string, string])[] }) {
  return (
    <dl className="facts">
      {values.map(([key, value]) => (
        <div key={key}>
          <dt>{key}</dt>
          <dd>{value}</dd>
        </div>
      ))}
    </dl>
  );
}
