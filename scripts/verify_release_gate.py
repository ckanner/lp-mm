"""Mutate copies only. A crash/import failure must never count as a witness."""
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
CHANGES = (
    ("release_gate", 'self.before(name, "T45")', 'pass', "test_assessment_scenarios_precede_signatures"),
    ("release_gate", 'self.before(name, "T43")', 'pass', "test_assessment_scenarios_precede_signatures"),
    ("release_gate", 'if key == "X09" and not self.first:', 'if False:',
     "test_assessment_scenarios_precede_signatures"),
    ("release_gate", 'max(available) <= stamp(sec["retestAt"])', 'True',
     "test_retest_covers_the_final_work_and_drills_are_staffed"),
    ("release_gate", 'self.times[name] < self.duty[1]', 'self.times[name] <= self.duty[1]',
     "test_retest_covers_the_final_work_and_drills_are_staffed"),
    ("release_gate", 'distinct(journals, item["body"]["journal"], "DUPLICATE_INTERNAL_JOURNAL")', 'pass',
     "test_internal_journal_cannot_pay_two_venues"),
    ("release_gate", '"CONTROL", "SHADOW", "CLOSE"', '"CONTROL", "CLOSE"',
     "test_embedded_executors_and_trial_cannot_accept"),
    ("release_gate", 'isolated.isdisjoint(canonical(v) for v in clients | set(approved))',
     'isolated.isdisjoint(canonical(v) for v in clients)', "test_opening_and_customer_scope_isolated"),
    ("release_gate", 'isolated.isdisjoint(canonical(v) for v in clients | set(approved))',
     'isolated.isdisjoint(canonical(v) for v in approved)', "test_opening_and_customer_scope_isolated"),
    ("release_gate", 'all(x["asset"] in assets for x in d5["limits"].values())', 'True',
     "test_opening_and_customer_scope_isolated"),
    ("release_gate", 'self.live_accounts.add(item["body"]["party"])', 'pass',
     "test_live_customers_cannot_supply_load"),
    ("release_gate", 'self.live_accounts.update(b["party"] for b in item["body"]["buckets"])', 'pass',
     "test_live_customers_cannot_supply_load"),
    ("venue_evidence", 'require(feasible, "D1_LEG_DIRECTION")', 'pass',
     "test_preflight_direction_covers_entire_chain"),
    ("load_recovery", 'cut <= times["TRIGGERS"]', 'True', "test_x09_roster_signed_at_or_after_cut"),
    ("audit_local", 'last - first <= timedelta(seconds=600)', 'True',
     "test_parent_encloses_each_subtest_and_single_run_budget"),
    ("audit_local", 'parent[0] <= begin <= end <= parent[1]', 'begin <= end',
     "test_parent_encloses_each_subtest_and_single_run_budget"),
    ("release_gate", '*self.graph["T64"]["needs"], *FORMAL_INPUTS["T64"]', '*FORMAL_INPUTS["T64"],',
     "test_virtual_orders_need_the_control_chain_and_signed_scope"),
    ("release_gate", '*self.graph["T64"]["needs"], *FORMAL_INPUTS["T64"]', '*self.graph["T64"]["needs"],',
     "test_virtual_orders_need_the_control_chain_and_signed_scope"),
    ("release_gate", 'row["actor"] != designated', "True", "test_acceptor_does_not_sign_own_execution"),
    ("release_gate", '"TRIGGERS", *load_recovery.INPUTS', '"TRIGGERS"', "test_acceptor_does_not_sign_own_execution"),
    ("release_gate", 'item["actor"] != designated', "True", "test_embedded_executors_and_trial_cannot_accept"),
    ("release_gate", 'self.d3["trial"] != designated', "True", "test_embedded_executors_and_trial_cannot_accept"),
    ("release_gate", 'designated in self.inventory["A5"]["body"]["reviewers"]', "True",
     "test_embedded_executors_and_trial_cannot_accept"),
    ("release_gate", 'item["body"]["executor"] != designated', "True", "test_acceptor_does_not_sign_own_execution"),
    ("release_gate", 'self.inventory["T48"]["reviewer"] == designated', "True",
     "test_formal_t48_signed_by_designated_acceptor"),
    ("venue_evidence", "self.executor != self.reviewer", "True",
     "test_executor_cannot_review_own_live_evidence"),
    ("release_gate", 'self.before(ref, name)', 'if (ref, name) != ("T64", "T34"): self.before(ref, name)',
     "test_sandbox_evidence_precedes_t64_review"),
    ("release_gate", 'self.before(name, "T64")', 'self.before(name, "T34")',
     "test_sandbox_evidence_precedes_t64_review"),
    ("release_gate", 'not self.third and name != "T42"', 'self.first and name != "T42"',
     "test_reestimate_follows_all_formal_t42_prerequisites"),
    ("release_gate", "self.before(authority, task)", 'if authority != "B5": self.before(authority, task)',
     "test_decisions_precede_formal_consumers"),
    ("release_gate", "text(r[\"actor\"]) != text(r[\"reviewer\"])", "True", "test_scope_trust_clock_and_privacy"),
    ("release_checks", 'integer(r["status"]) == 403', "True", "test_trial_and_independent_security"),
    ("release_checks", 'integer(r["hit"]) == total', "True", "test_unit_process_denominator_and_mutation"),
    ("release_checks", "elapsed <= limit", "elapsed <= limit + 1", "test_load_inventory_and_tail"),
    ("release_gate", 'lo <= self.now < hi', 'lo <= self.now <= hi', "test_release_window_and_later_recap"),
    ("release_gate", 've.amount(v, k, signed=True)', 've.amount(v, signed=True)',
     "test_post_launch_asset_scope_and_precision"),
    ("release_checks", 've.amount(row["debit"], asset) == ve.amount(row["credit"], asset)',
     've.amount(row["debit"]) == ve.amount(row["credit"])', "test_post_launch_asset_scope_and_precision"),
    ("release_gate", 'self.live_assets <= assets', 'True', "test_post_launch_asset_scope_and_precision"),
    ("release_gate", 'trial_balance(x["balances"], assets)',
     'trial_balance(x["balances"], aliases(self.inventory["C4"]["body"]["assets"]))',
     "test_post_launch_asset_scope_and_precision"),
    ("release_gate", 'row["candidate"] == self.pack["candidate"]', "True", "test_isolation_series_binding"),
    ("release_gate", 'canonical(series) in {run["trace"] for run in traces}', "True", "test_isolation_series_binding"),
    ("release_gate", 'time.fromisoformat(item["body"]["cut"])', "time()", "test_release_recap_uses_signed_business_cut"),
    ("release_checks", 'triggered <= recorded', "True", "test_shared_authority_and_manifest_clock"),
    ("release_gate", 'self.nonlive_accounts.isdisjoint(self.live_accounts)', "True",
     "test_shared_authority_and_manifest_clock"),
    ("release_gate", 'set(products) <= markets[self.c1_site]', "True", "test_authority_market_scope_and_testnet_order"),
    ("release_gate", 'aliases(d5["venues"]) == aliases(ref["venues"]) == self.venues - {self.extra}',
     "True", "test_split_requires_original_first_venue_roster"),
    ("release_gate", 'witness["initialDigest"] == canonical(ref)', "True", "test_split_requires_linked_d5_scope"),
    ("release_gate", 'proof_map.setdefault(identity, fingerprint) == fingerprint', "True",
     "test_real_packages_must_match"),
)


T43_T44_CHANGES = (
    ("replay_pressure", 'previous <= current["start_ns"]', 'True',
     "test_worker_requests_are_serial_even_across_paired_groups"),
    ("replay_pressure", 'previous <= current["start_ns"]', 'previous < current["start_ns"]',
     "test_worker_requests_are_serial_even_across_paired_groups"),
    ("replay_pressure", 'q["done_ns"] <= cutoff', 'q["done_ns"] < cutoff',
     "test_worker_quotes_finish_before_the_first_sample_of_the_burst"),
    ("replay_pressure", 'cutoff = by_phase[first]["start_ns"]', 'cutoff = sample["start_ns"]',
     "test_worker_quotes_finish_before_the_first_sample_of_the_burst"),
    ("replay_pressure", 'cutoff = by_phase[first]["start_ns"]', 'cutoff = by_phase[first]["done_ns"]',
     "test_worker_quotes_finish_before_the_first_sample_of_the_burst"),
    ("replay_pressure", 'groups[first]["settle"][0]["done_ns"] <= sample["start_ns"]', 'True',
     "test_parallel_burst_samples_follow_settlement_order"),
    ("release_checks", 'ALERTS <= routes.keys()', 'True', "test_individual_alarm_scope_under_d4"),
    ("release_checks", 'event["receiver"] == text(assigned["receiver"])', 'True', "test_alarm_recipient_and_trace"),
    ("release_checks", 'event["escalatedTo"] == event["acknowledgedBy"]', 'event["escalatedTo"]',
     "test_alarm_recipient_and_trace"),
    ("release_checks", 'distinct(links, text(event["id"]), "DUPLICATE_ALARM")', 'text(event["id"])',
     "test_alarm_recipient_and_trace"),
    ("release_checks", 'max(begin, authorized) <= fired', 'begin <= fired', "test_alarm_clocks_and_escalation"),
    ("release_checks", 'fired <= received <= escalated <= ack <= recorded', 'fired <= ack <= recorded',
     "test_alarm_clocks_and_escalation"),
    ("release_checks", 'and ack < end, "ALERT_CLOCK"', 'and ack <= end, "ALERT_CLOCK"',
     "test_alarm_clocks_and_escalation"),
    ("release_checks", 'duration(fired, ack) <= duty["responseUs"]', 'duration(fired, ack) <= duty["responseUs"] + 1',
     "test_alarm_clocks_and_escalation"),
    ("release_gate", 'self.times[name] < drill[1]', 'self.times[name] <= drill[1]',
     "test_drill_window_is_separate_from_launch_duty"),
    ("release_checks", 'integer(minimum, 1) == integer(signed[kind], 1)', 'True', "test_profile_approval_and_minimum"),
    ("release_checks", 'covered == RULES', 'True', "test_profile_approval_and_minimum"),
    ("release_checks", 'at <= recorded, "COMMIT_CLOCK"', 'True, "COMMIT_CLOCK"', "test_extra_triggers_and_ledger_clock"),
    ("release_checks", 'at <= anchor, "ORIGINAL_DUE"', 'True, "ORIGINAL_DUE"', "test_trigger_origins_and_merged_commits"),
    ("release_checks", 'min(origins.get(key, anchor), anchor)', 'max(origins.get(key, anchor), anchor)',
     "test_trigger_origins_and_merged_commits"),
    ("release_checks", 'end >= latest.get(ident, triggered)', 'True', "test_trigger_origins_and_merged_commits"),
    ("release_checks", 'triggered == origins[ident]', 'True', "test_trigger_origins_and_merged_commits"),
    ("release_checks", 'begin <= at < end_load for at in submitted', 'True for at in submitted',
     "test_pressure_window_counts_triggers_not_finishes"),
    ("release_checks", 'begin <= triggered < end_load', 'begin <= triggered <= end_load',
     "test_pressure_window_counts_triggers_not_finishes"),
    ("release_checks", 'counts[kind] += 1', 'counts[kind] += len(required) if kind == "STOP" else 1',
     "test_profile_approval_and_minimum"),
    ("release_checks", 'counts[k] >= n', 'counts[k] >= 1', "test_profile_approval_and_minimum"),
    ("release_checks", 'all(counts[k] >= n for k, n in target["coverage"].items())', 'True',
     "test_each_stress_profile_needs_actual_samples"),
)


SHADOW_CHANGES = (
    ("shadow_replay", '"actualObservationDays": 0', '"actualObservationDays": 5', "test_local_shadow_never_accepted"),
    ("shadow_replay", '"NOT_READY" if blockers else "LOCAL_COMPLETE"', '"LOCAL_COMPLETE"', "test_local_shadow_checkpoint"),
    ("shadow_replay", 'saved == identity', 'True', "test_local_shadow_calendar_and_batch"),
    ("shadow_replay", 'db.execute("INSERT INTO ticks VALUES',
     'db.commit()\n                db.execute("INSERT INTO ticks VALUES',
     "test_local_shadow_final_tick_interrupted_before_commit"),
    ("shadow_replay", 'seq == len(samples) and seq < start', 'seq < start', "test_local_shadow_journal_binding"),
    ("shadow_replay", 'n == (0 if closed else len(samples))', 'n <= len(samples)', "test_local_shadow_faults"),
    ("venue_evidence", 'x["autoAdjusted"] is False', 'True', "test_local_shadow_shared_checks"),
    ("venue_evidence", 'cursor[site] == before', 'True', "test_local_shadow_faults"),
    ("venue_evidence", 'expected <= actual', 'True', "test_local_shadow_faults"),
    ("venue_evidence", 'integer(x["productionSends"]) ==', '', "test_local_shadow_shared_checks"),
    ("venue_evidence", 'v["principal"] - v["paid"] - v["frozen"] == v["eligible"]', 'True', "test_local_shadow_shared_checks"),
)


X09_CHANGES = (
    ("release_gate", 'for group in ("external", "banks"):', 'for group in ("external",):',
     "test_x09_separate_live_roster"),
    ("release_gate", 'for group in ("external", "banks"):', 'for group in ("banks",):',
     "test_x09_separate_live_roster"),
    ("load_recovery", 'if pack["phase"] == "T66" or pack["batch"] == "SAME" else None',
     'if pack["phase"] == "T66" else None', "test_x09_third_venue_writes"),
    ("load_recovery", 'counts[third, kind] >= minimum', 'counts[third, kind] >= 1',
     "test_x09_third_signed_floor_and_window"),
    ("load_recovery", 'begin <= stamp(plan[key]["start"]) < until', 'begin <= stamp(plan[key]["start"]) <= until',
     "test_x09_third_signed_floor_and_window"),
    ("load_recovery", 'distinct(seen, ("TASK", write["task"]), "X09_REPEAT_TASK")', "pass",
     "test_x09_one_write_per_task_across_profiles"),
    ("load_recovery", 'earliest <= latest, "X09_CONTROL_VERSION"', 'True, "X09_CONTROL_VERSION"',
     "test_x09_stop_version_clock"),
    ("release_gate", 'self.summary["recovery"] = load_recovery.reconcile(',
     'self.summary["recovery"] = {} if True else load_recovery.reconcile(', "test_x09_four_profiles_missing_facts"),
    ("load_recovery", 'approved["scope"] == "ISOLATED_TEST"', "True", "test_x09_c4_isolated_scope"),
    ("load_recovery", 'account not in live', "True", "test_x09_c4_isolated_scope"),
    ("load_recovery", 'and symbols <= markets.get(venue, set())', "", "test_x09_c4_isolated_scope"),
    ("load_recovery", 'witness["run"] == batch', "True", "test_x09_run_and_common_cut"),
    ("load_recovery", 'stamp(witness["cut"]) == cut <= times[name]', "cut <= times[name]", "test_x09_run_and_common_cut"),
    ("load_recovery", 'after["autoAdjusted"] is False', "True", "test_x09_run_and_common_cut"),
    ("load_recovery", 'end <= times["X09_RESTORED"]', "end", "test_x09_clock_and_capture"),
    ("load_recovery", 'stamp(commits[key]["committed"]) <= cut', "committed <= cut", "test_x09_commit_and_trade_links"),
    ("load_recovery", 'trade == trade_key(after[key])', "True", "test_x09_commit_and_trade_links"),
    ("load_recovery", 'order == execution(recovered["execution"])', "True", "test_x09_external_volume_and_fees"),
    ("load_recovery", 'written == stamp(run["events"][key][sender]["end"])', "True", "test_x09_send_and_task_clocks"),
    ("load_recovery", 'created <= reserved <= claimed', "created <= claimed", "test_x09_send_and_task_clocks"),
    ("load_recovery", 'integer(report["revision"]) == version', "True", "test_x09_stop_receipts"),
    ("load_recovery", 'sent[node].get(last) == timeline[n-1]', "True", "test_x09_stop_receipts"),
    ("load_recovery", 'restart is None and n == len(timeline)', "restart is None", "test_x09_stop_receipts"),
    ("load_recovery", 'distinct(seen, ("REQUEST", venue, account, client_id), "X09_REPEAT_SEND")',
     "pass", "test_x09_distinct_request_order_and_fill"),
    ("load_recovery", 'register("ORDER", scopes[0], remote)', "pass", "test_x09_distinct_request_order_and_fill"),
    ("load_recovery", 'register("FILL", scopes[1], fill)', "pass", "test_x09_distinct_request_order_and_fill"),
    ("load_recovery", 'written <= executed <= min(confirmed, verified)', "executed <= min(confirmed, verified)",
     "test_x09_clock_and_capture"),
    ("load_recovery", 'sum(f[2] for f in fills) == filled', "True", "test_x09_external_volume_and_fees"),
    ("load_recovery", 'qty * price == gross', "True", "test_x09_external_volume_and_fees"),
    ("load_recovery", 'fee_asset == fee_unit and fee_asset in route["fees"]', "fee_asset == fee_unit",
     "test_x09_managed_fee_basis"),
    ("load_recovery", 'price >= limit', "True", "test_x09_managed_fee_basis"),
    ("load_recovery", 'fee < (qty if side == "BUY" else gross)', 'True', "test_x09_managed_fee_basis"),
    ("load_recovery", 'amount(recovered["released"], base) == quantity - filled',
     "True", "test_x09_resolved_and_released_only"),
    ("load_recovery", 'amount(recovered["held"], base) == 0', "True", "test_x09_resolved_and_released_only"),
    ("load_recovery", 'code in {"INSUFFICIENT_FUNDS", "MIN_NOTIONAL"}', "True", "test_x09_resolved_and_released_only"),
    ("load_recovery", 'earliest <= stamp(receipt["committed"]) <= latest', "True", "test_x09_clock_and_capture"),
    ("load_recovery", 'Counter(actual_lines) == Counter(lines)', "True", "test_x09_missing_duplicate_and_balanced_wrong_journal"),
    ("load_recovery", 'not expected, "X09_MISSING_JOURNAL"', 'True, "X09_MISSING_JOURNAL"',
     "test_x09_missing_duplicate_and_balanced_wrong_journal"),
    ("load_recovery", 'initial[key] + movements[key] == final[key]', "True", "test_x09_endpoints_and_account_balances"),
    ("load_recovery", 'value == book[key]', "True", "test_x09_endpoints_and_account_balances"),
    ("load_recovery", 'values = [final[k, unit] for k in accounts]',
     'values = [amount(row["debit"], unit), -amount(row["credit"], unit)]', "test_x09_endpoints_and_account_balances"),
    ("load_recovery", 'symbol if "PAIR" in scope else None', 'symbol', "test_x09_legal_identifier_reuse_across_pairs"),
    ("load_recovery", 'not fee or fee_asset == fee_unit and fee_asset in route["fees"]',
     'not fee or fee_asset in route["fees"]', "test_x09_managed_fee_basis"),
    ("venue_evidence", 'row["actor"] == self.finance and x["state"] == "VERIFIED"', 'x["state"] == "VERIFIED"',
     "test_bank_tolerance_and_append_only_explanation"),
    ("load_recovery", 'and code in {"INSUFFICIENT_FUNDS", "MIN_NOTIONAL"}',
     'and (remote is not None or code in {"INSUFFICIENT_FUNDS", "MIN_NOTIONAL"})',
     "test_x09_resolved_and_released_only"),
    ("load_recovery", 'proof != "0" * 64', 'True', "test_x09_resolved_and_released_only"),
)


def main():
    with tempfile.TemporaryDirectory() as directory:
        base = Path(directory)
        paths = ["scripts/infra_probe.py", "deploy/local-drill.json",
                 "scripts/replay_faults.py", "tests/test_replay_pressure.py", "tests/test_audit_local.py",
                 "tests/test_release_gate.py", "tests/test_venue_evidence.py", "tests/test_shadow_replay.py",
                 "tests/load_witness.py", "tests/test_load_recovery.py",
                 "contracts/operations.openapi.json", "docs/engineering/ui/plan.html"]
        for name in paths:
            (base / name).parent.mkdir(exist_ok=True,parents=True)
            shutil.copyfile(ROOT / name,base / name)
        for module, old, new, name in CHANGES + T43_T44_CHANGES + SHADOW_CHANGES + X09_CHANGES:
            suite = "test_shadow_replay.py" if name.startswith("test_local_shadow_") else "test_release_gate.py"
            if module == "audit_local":
                suite = "test_audit_local.py"
            if module == "replay_pressure":
                suite = "test_replay_pressure.py"
            if name.startswith(("test_bank_", "test_preflight_direction_")):
                suite = "test_venue_evidence.py"
            if name.startswith("test_x09_"):
                suite = "test_load_recovery.py"
            for target in ("audit_local.py", "load_recovery.py", "release_gate.py", "release_checks.py", "venue_evidence.py", "shadow_replay.py", "replay_pressure.py"):
                shutil.copyfile(ROOT / "scripts" / target, base / "scripts" / target)
            filename = base / "scripts" / (module + ".py")
            original = filename.read_text(encoding="utf-8")
            if original.count(old)!=1:
                raise ValueError("obsolete mutation: "+name)
            filename.write_text(original.replace(old,new),encoding="utf-8")
            result = subprocess.run([sys.executable,"-B","-m","unittest","discover","-s","tests",
                                     "-p",suite,"-k",name],cwd=base,text=True,
                                    capture_output=True,timeout=60)
            if (result.returncode!=1 or "FAIL: "+name not in result.stderr or
                    "AssertionError" not in result.stderr or "ERROR:" in result.stderr):
                raise ValueError("mutation was not detected by "+name)
            print("detected",name)


if __name__ == "__main__":
    main()
