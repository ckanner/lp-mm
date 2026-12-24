-- 只读。对原库和每一份恢复出的副本各执行一次，输出必须逐行相同，unbalanced 必须为 0。
\set ON_ERROR_STOP on
BEGIN READ ONLY;
SELECT 'migrations ' || count(*) || ' ' || md5(string_agg(version || ':' || name || ':' || digest, ',' ORDER BY version))
  FROM public.lpmm_runtime_versions;
SELECT 'unbalanced ' || count(*) FROM (
  SELECT FROM public.entries GROUP BY entity_id, journal_id, currency
  HAVING sum(CASE side WHEN 'D' THEN amount ELSE -amount END) <> 0) x;
SELECT 'currency ' || currency || ' D ' || sum(amount) FILTER (WHERE side = 'D') || ' C ' || sum(amount) FILTER (WHERE side = 'C')
  FROM public.entries GROUP BY currency ORDER BY currency;
SELECT 'balances ' || md5(string_agg(entity_id || account_key || currency || balance, ',' ORDER BY entity_id, account_key, currency))
  FROM public.ledger_accounts;
SELECT format('SELECT %L || count(*) FROM %I.%I', 'rows ' || schemaname || '.' || tablename || ' ', schemaname, tablename)
  FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema') ORDER BY schemaname, tablename \gexec
COMMIT;
