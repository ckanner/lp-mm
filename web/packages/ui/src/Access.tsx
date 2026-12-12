export function NoAccess({ area }: { area: string }) {
  return (
    <main className="shell access-empty">
      <span className="brand">
        <i aria-hidden="true" />
        LP-MM
      </span>
      <h1>无权访问{area}</h1>
      <p>请使用已获授权的账户登录。需要帮助时，请联系机构管理员。</p>
    </main>
  );
}
