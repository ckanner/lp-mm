"""Run exact negative witnesses without writing to any production package."""
import json
import os
from pathlib import Path
import platform
import subprocess
import sys
import tempfile

sys.path.insert(0, str(Path(__file__).resolve().parent))
from go_quality import SIMULATION, tagged  # noqa: E402

BASE = Path(__file__).resolve().parents[1] / "backend"
AMOUNT = [
    ('decimal.go','len(fraction) > scale','len(fraction) > scale+1','TestStrictInput'),
    ('decimal.go','case "JPY":\n\t\treturn 0, nil','case "JPY":\n\t\treturn 2, nil','TestFiatUnits'),
    ('decimal.go','d.Sign() == 0','d.Sign() < 0','TestStrictInput'),
    ('decimal.go','len(whole)+len(fraction) > MaxDigits','len(whole)+len(fraction) > MaxDigits+1','TestStrictInput'),
    ('rounding.go','Ceiling: apd.RoundCeiling','Ceiling: apd.RoundFloor','TestArithmeticAndBounds'),
    ('rounding.go','HalfEven: apd.RoundHalfEven','HalfEven: apd.RoundHalfUp','TestDivAndRound'),
    ('rounding.go','x.Negative != y.Negative','x.Negative || y.Negative','TestDivAndRound'),
    ('rounding.go','rem.Mul(&rem, apd.NewBigInt(2))','rem.Mul(&rem, apd.NewBigInt(1))','TestDivAndRound'),
    ('decimal.go','(*apd.Context).Sub','(*apd.Context).Add','TestFiatUnits'),
]


def elsewhere(package, test):
    """Whether only linux/amd64 has this test, and this is another system."""
    marks = [path.read_text().split("\n", 1)[0] for path in (BASE / package).glob("*_test.go") if f"func {test.split('/')[0]}(" in path.read_text()]
    only = marks != [] and all(mark.startswith("//go:build linux && amd64") for mark in marks)
    return only and (platform.system(), platform.machine()) != ("Linux", "x86_64")


def tags(package, file, test, suite=None):
    """The program that shows the fault. It is the released one unless only the test program has the code or the test."""
    if suite:
        return "integration"
    name = f"func {test.split('/')[0]}("
    homes = [path for path in (BASE / package).glob("*_test.go") if name in path.read_text()]
    if not homes:
        raise ValueError(f"no such test {package} {test}")
    return SIMULATION if tagged(BASE / package / file) or all(map(tagged, homes)) else ""


def baseline(cases):
    """Run every test that is about to catch a fault, without any fault. One that fails
    anyway would catch them all, and nobody would see that it proves nothing."""
    groups = {}
    for package, file, _, _, test, suite in cases:
        if not elsewhere(suite or package, test):
            groups.setdefault((tags(package, file, test, suite), suite or package), set()).add(test)
    passed, output = set(), []
    for tag in sorted({tag for tag, _ in groups}):
        places = {place: tests for (label, place), tests in groups.items() if label == tag}
        names = sorted({test.split("/")[0] for tests in places.values() for test in tests})
        process = subprocess.run(["go", "test", "-count=1", "-json", "-timeout=20m", "-tags=" + tag, "-run", "^(?:" + "|".join(names) + ")$",
                                  *("./" + place for place in sorted(places))], cwd=BASE, capture_output=True, text=True, timeout=1500)
        for line in process.stdout.splitlines():
            event = json.loads(line)
            output.append(event.get("Output", ""))
            if event["Action"] == "pass" and "Test" in event:
                passed.add((tag, event["Package"].split("/backend/", 1)[-1], event["Test"]))
        output.append(process.stderr)
    failed = sorted(f"{place} {test}" for (tag, place), tests in groups.items() for test in tests if (tag, place, test) not in passed)
    if failed:
        raise ValueError("These tests do not pass without a fault: " + ", ".join(failed) + "\n" + "".join(output)[-20000:])
    print(f"baseline | {sum(map(len, groups.values()))} tests pass without a fault")


def detect(package, file, old, new, test, *, suite=None):
    path = BASE / package / file
    original = path.read_text()
    if original.count(old) != 1:
        raise ValueError(f"{path}: review obsolete mutation {old}")
    if elsewhere(suite or package, test):
        if "CI" in os.environ:
            raise ValueError(f"{test} needs linux/amd64")
        print(f"NOT RUN {test}, which needs linux/amd64: {old!r} -> {new!r}")
        return
    with tempfile.TemporaryDirectory() as work:
        edit = Path(work) / file
        edit.write_text(original.replace(old, new))
        overlay = Path(work) / "overlay.json"
        overlay.write_text(json.dumps({"Replace": {str(path): str(edit)}}))
        # Some tests build the released program themselves. It has the same fault.
        process = subprocess.run(["go", "test", "-count=1", "-tags=" + tags(package, file, test, suite), f"-overlay={overlay}",
                                  "-run", "^" + "$/^".join(test.split("/")) + "$", "./" + (suite or package)],
                                 cwd=BASE, env={**os.environ, "GOFLAGS": f"-overlay={overlay}"}, capture_output=True, text=True, timeout=60)
        output = process.stdout + process.stderr
        if process.returncode != 1 or f"--- FAIL: {test} " not in output or "[build failed]" in output or "panic:" in output:
            raise ValueError(f"Mutation was not caught by {test}: {old!r} -> {new!r}\n{output}")
        print(f"detected {test}: {old!r} -> {new!r}")


# OC16: closed by default surfaces, switches and wallet limits.
SURFACES = [
    ("internal/adapters/httpapi", "wallet.go", 'strings.Cut(route, " "); strings.HasPrefix(path, walletPrefix)', 'strings.Cut(route, " "); path != ""', "TestWalletRoutes"),
    ("internal/adapters/httpapi", "wallet.go", "case size > limit:", "case size > limit && false:", "TestWalletRoutes"),
    ("internal/adapters/httpapi", "wallet.go", "server.WithStreamBody(true)", "server.WithStreamBody(false)", "TestWalletBodyAdmission"),
    ("internal/adapters/httpapi", "wallet.go", "slices.Max(slices.Collect(maps.Values(routes.BodyLimits)))", "slices.Min(slices.Collect(maps.Values(routes.BodyLimits)))", "TestWalletTotalLimit"),
    ("internal/adapters/httpapi", "wallet.go", "slices.Max(slices.Collect(maps.Values(routes.BodyLimits)))", "4*slices.Max(slices.Collect(maps.Values(routes.BodyLimits)))", "TestWalletTotalLimit"),
    ("internal/adapters/httpapi", "wallet.go", "_ = conn.SetReadDeadline(time.Now().Add(walletRead))", "_ = conn.SetReadDeadline(time.Now().Add(2 * walletRead))", "TestWalletBodyAdmission"),
    ("internal/adapters/httpapi", "wallet.go", "ctx, cancel := context.WithTimeout(ctx, total)", "ctx, cancel := context.WithCancel(ctx)", "TestWalletSilentStore"),
    ("internal/adapters/httpapi", "router.go", "const total = 8 * time.Second", "const total = 80 * time.Second", "TestWalletSilentStore"),
    ("internal/adapters/httpapi", "wallet_papers.go", "context.WithTimeout(ctx, uploadTotal)", "context.WithTimeout(ctx, 2*uploadTotal)", "TestWalletUpload"),
    ("internal/adapters/httpapi", "wallet_papers.go", "_ = conn.SetReadTimeout(uploadRead)", "_ = conn.SetReadTimeout(2 * uploadRead)", "TestWalletUploadShares"),
    ("internal/adapters/httpapi", "router.go", "time.Sleep(parting)", "_ = parting", "TestWalletBodyAdmission"),
    ("internal/adapters/httpapi", "wallet.go", "io.LimitReader(c.RequestBodyStream(), int64(most))", "c.RequestBodyStream()", "TestWalletBodyAdmission"),
    ("internal/adapters/httpapi", "wallet.go", "size = min(most, size)", "size = most", "TestWalletPipelinedRequest"),
    ("internal/adapters/httpapi", "wallet.go", "size = min(most, size)", "size = min(most, size) - size/8193", "TestWalletPipelinedRequest"),
    ("internal/adapters/httpapi", "wallet.go", "if err == nil && len(body) <= limit {", "if err == nil {", "TestWalletHiddenRequest"),
    ("internal/adapters/httpapi", "router.go", "if c.Request.IsBodyStream() {", "if c.Request.IsBodyStream() && c.Request.Header.ContentLength() >= 0 {", "TestWalletHiddenRequest"),
    ("internal/adapters/httpapi", "router.go", "		c.SetConnectionClose()\n", "", "TestWalletUploadSlots"),
    ("internal/adapters/httpapi", "wallet.go", "		if size <= limit {\n", "		if size >= -2 {\n", "TestWalletBodyAdmission"),
    ("internal/adapters/httpapi", "wallet.go", "c.Request.SetBodyRaw(body)", "_ = body", "TestWalletConnectionReuse"),
    ("internal/adapters/httpapi", "router.go", "		c.Request.ResetBody()\n", "", "TestWalletBodyAdmission"),
    ("internal/adapters/httpapi", "router.go", "h.Use(abandonBody, recovery.Recovery(recovery.WithRecoveryHandler(recoverRequest)))", "h.Use(recovery.Recovery(recovery.WithRecoveryHandler(recoverRequest)), abandonBody)", "TestWalletBodyAdmission"),
    ("internal/adapters/httpapi", "wallet.go", "case size > limit && upload:", "case size > limit+1 && upload:", "TestWalletRoutes"),
    ("internal/adapters/httpapi", "wallet_accounts.go", "\tif w.Accounts == nil {\n\t\treturn ticket, who, auth.ErrUnavailable", "\tif w.Accounts == nil {\n\t\treturn ticket, who, auth.ErrInvalid", "TestWalletRoutes"),
    ("internal/adapters/httpapi", "wallet.go", "w.Site != id.Wallet", "false", "TestWalletBinding"),
    ("internal/adapters/httpapi", "wallet.go", 'scope == "RECOVERY" && slices.Contains(routes.RecoveryRoutes, route)', 'scope == "RECOVERY"', "TestRecoveryScope"),
    ("internal/adapters/httpapi", "wallet_papers.go", "uploadSlots = 4", "uploadSlots = 1 << 20", "TestWalletUploadSlots"),
    ("internal/adapters/httpapi", "wallet.go", "w.pending(route, taken)", "w.pending(route, &slots{by: maps.Clone(taken.by)})", "TestWalletUploadSlots"),
    ("internal/adapters/httpapi", "wallet_papers.go", "defer give()", "defer func() {\n\t\tif len(in.Body) > 0 {\n\t\t\tgive()\n\t\t}\n\t}()", "TestWalletUploadSlots"),
    ("internal/adapters/httpapi", "wallet_papers.go", "defer give()", "defer func() {\n\t\tif len(in.Body) == 0 {\n\t\t\tgive()\n\t\t}\n\t}()", "TestWalletUploadSlots"),
    ("internal/adapters/httpapi", "wallet_papers.go", " || s.by[from] == sourceSlots", "", "TestWalletUploadShares"),
    ("internal/adapters/httpapi", "wallet_papers.go", "\t\tc.Header(\"Retry-After\", uploadRetry)\n", "", "TestWalletUploadSlots"),
    ("internal/adapters/httpapi", "wallet.go", "_, err = io.ReadFull(c.RequestBodyStream(), body)", "body, err = io.ReadAll(io.LimitReader(c.RequestBodyStream(), int64(len(body))))", "TestWalletAttachmentAllocation"),
    ("internal/adapters/httpapi", "session.go", "case id.Operations:", "case id.Operations, id.Wallet:", "TestWalletBinding"),
    # A silent database: no request outlives its total, no halt ends with it.
    ("internal/adapters/httpapi", "router.go", "h := newServer(ln, 64<<10)\n\th.Use(timed)\n", "h := newServer(ln, 64<<10)\n", "TestSilentDatabase"),
    ("internal/adapters/httpapi", "router.go", "h := newServer(ln, 256<<10)\n\th.Use(timed)\n", "h := newServer(ln, 256<<10)\n", "TestSilentDatabase"),
    ("internal/adapters/httpapi", "router.go", "const total = 8 * time.Second", "const total = 11 * time.Second", "TestSilentDatabase"),
    ("internal/adapters/httpapi", "router.go", "if err != nil && ctx.Err() != nil {", "if err != nil && ctx.Err() != nil && false {", "TestTimely"),
    ("internal/adapters/httpapi", "router.go", "if err != nil && ctx.Err() != nil {", "if ctx.Err() != nil {", "TestTimely"),
    ("internal/adapters/httpapi", "desk.go", "if err = timely(ctx, err); err != nil {", "if err != nil {", "TestSilentDatabase"),
    ("internal/adapters/httpapi", "ops_console.go", "if err = timely(ctx, err); err != nil {", "if err != nil {", "TestSilentDatabase"),
    ("internal/app/halts", "halts.go", "\tAttempt = 4 * time.Second", "\tAttempt = 9 * time.Second", "TestHaltTriesAgain"),
    ("internal/app/halts", "halts.go", "\tLimit = time.Minute", "\tLimit = 2 * time.Minute", "TestHaltGivesUp"),
    ("internal/app/halts", "halts.go", "context.WithTimeout(r.base, Attempt)\n\t\tout, err", "context.WithTimeout(r.base, Limit)\n\t\tout, err", "TestHaltTriesAgain"),
    ("internal/app/halts", "halts.go", "min(2*pause, longest)", "min(2*pause, first)", "TestHaltTriesAgain"),
    ("internal/app/halts", "halts.go", "!cut && !unknown && r.Refused(err)", "(!cut || true) && !unknown && r.Refused(err)", "TestHaltTriesAgain"),
    ("internal/app/halts", "halts.go", "!cut && !unknown && r.Refused(err)", "!cut && r.Refused(err)", "TestHaltRefused"),
    ("internal/app/halts", "halts.go", "!cut && !unknown && r.Refused(err)", "!cut && !unknown", "TestHaltTriesAgain"),
    ("internal/app/halts", "halts.go", "\t\t\tif unsure {\n", "\t\t\tif unsure && false {\n", "TestHaltRefused"),
    ("internal/app/halts", "halts.go", "unsure = unsure || unknown", "unsure = unknown && false", "TestHaltRefused"),
    ("internal/app/halts", "halts.go", "> Limit-Attempt-Expiry ||", "> Limit ||", "TestHaltGivesUp"),
    ("internal/app/halts", "halts.go", "> Limit-Attempt-Expiry ||", "> Limit*2 && false ||", "TestHaltPressedAgain"),
    ("internal/app/halts", "halts.go", "waited > Late {", "waited > 0 {", "TestHaltOutlivesItsRequest"),
    ("internal/app/halts", "halts.go", "waited > Late {", "waited > Limit {", "TestHaltOutlivesItsRequest"),
    ("internal/app/halts", "halts.go", "\t\t\tr.report(o)\n", "", "TestHaltGivesUp"),
    ("internal/app/halts", "halts.go", "\t\t\treturn nil, false, ErrUnknown", "\t\t\treturn nil, false, err", "TestHaltsEndWithTheProcess"),
    ("internal/app/halts", "halts.go", "if recover() != nil {", "if recover() != nil && err != nil {", "TestHaltTriesAgain"),
    ("internal/app/halts", "halts.go", "if f := r.flights[k]; f != nil {", "if f := r.flights[k]; f != nil && false {", "TestHaltMerges"),
    ("internal/app/halts", "halts.go", "\t\tf.again = o.Request.Arrived\n", "", "TestHaltPressedAgain"),
    ("internal/app/halts", "halts.go", "return key{o.Request.Surface, [32]byte(o.Ticket.Digest()), o.Number, o.Text}", "return key{o.Request.Surface, [32]byte(o.Ticket.Digest()), o.Number, \"\"}", "TestHaltMerges"),
    ("internal/app/halts", "halts.go", "return key{o.Request.Surface, [32]byte(o.Ticket.Digest()), o.Number, o.Text}", "return key{o.Request.Surface, [32]byte{}, o.Number, o.Text}", "TestHaltMerges"),
    ("internal/app/halts", "halts.go", "if f.known == known {", "if f.known || !f.known {", "TestHaltsAreFew"),
    ("internal/app/halts", "halts.go", "\t\t\troom = 0\n", "\t\t\troom += 0\n", "TestHaltMerges"),
    ("internal/app/halts", "halts.go", "other.site == k.site && other.digest", "other.digest", "TestHaltMerges"),
    ("internal/app/halts", "halts.go", "other.site == k.site && other.digest == k.digest", "other.site == k.site", "TestHaltMerges"),
    ("internal/app/halts", "halts.go", "\tTrusted   = 12", "\tTrusted   = 4", "TestHaltsAreFew"),
    ("internal/app/halts", "halts.go", "\t\tslog.Error(\"急停未受理，请立即重试或由他人急停\", o.about()...)\n", "", "TestHaltsAreFew"),
    ("internal/app/halts", "halts.go", "if room <= 0 {", "if room <= -9 {", "TestHaltsAreFew"),
    ("internal/app/halts", "halts.go", "\t\troom = Trusted\n", "\t\troom = Strangers\n", "TestHaltsAreFew"),
    ("internal/app/halts", "halts.go", "return now.Sub(at) > trust", "return now.Sub(at) > 9*trust", "TestHaltsAreFew"),
    ("internal/app/halts", "halts.go", "\t\t\tif r.wait(retell) {", "\t\t\tif r.wait(retell) && false {", "TestHaltGivesUp"),
    ("internal/app/halts", "halts.go", "time.AfterFunc(Grace, r.end)", "time.AfterFunc(0, r.end)", "TestHaltsEndWithTheProcess"),
    ("internal/app/halts", "halts.go", "time.AfterFunc(Grace, r.end)", "time.AfterFunc(2*Grace, r.end)", "TestHaltsEndWithTheProcess"),
    ("internal/app/halts", "halts.go", "\tr.work.Wait()\n\treturn err", "\treturn err", "TestHaltsEndWithTheProcess"),
    ("internal/app/halts", "halts.go", "\terr := sites(ctx)\n\tstop()\n", "\terr := sites(ctx)\n\ttime.Sleep(time.Second)\n\tstop()\n", "TestHaltsEndWithTheSite"),
    ("internal/adapters/postgres", "permission.go", "a.access.Action == identity.Halt && !a.request.Arrived.IsZero()", "a.access.Action == identity.Halt && !a.request.Arrived.IsZero() && false", "TestHaltSession"),
    ("internal/adapters/postgres", "permission.go", "at := row.AtMs - a.waited().Milliseconds()", "at := row.AtMs", "TestHaltSession"),
    ("internal/adapters/postgres", "permission.go", "at >= row.RenewedMs", "false", "TestHaltSession"),
    ("internal/adapters/postgres", "permission.go", "\t\trow, err = f.q.HaltSession(ctx, input)\n\t}", "\t}", "TestHaltSession"),
    ("internal/adapters/postgres", "permission.go", "\t\tif a.halt() {\n\t\t\treturn f.audit(ctx, a, ev)\n\t\t}\n", "", "TestHaltsOfBothSites"),
    ("internal/adapters/postgres", "permission.go", "\tif !a.halt() {\n\t\treturn f.q.AuditAccess(ctx, ev)\n\t}", "\tif true {\n\t\treturn f.q.AuditAccess(ctx, ev)\n\t}", "TestHaltSession"),
    ("internal/adapters/postgres", "permission.go", "Previous: a.ticket.Digest(), RenewedMs: pgtype.Int8{Int64: now, Valid: true}", "RenewedMs: pgtype.Int8{}", "TestHaltTraces"),
    ("internal/adapters/postgres", "permission.go", "WaitedUs: time.Since(r.Arrived).Microseconds()", "WaitedUs: 0", "TestHaltTraces"),
    ("internal/adapters/postgres", "halts.go", "errors.Is(err, ErrCommitUnknown) }", "false }", "TestHaltAnswers"),
    ("internal/adapters/postgres", "halts.go", "errors.As(err, &rule) || ", "errors.As(err, &rule) && false || ", "TestHaltAnswers"),
    ("internal/adapters/postgres", "halts.go", "id.ErrLogin, id.ErrLimited, ErrInvalid", "id.ErrLimited, ErrInvalid", "TestHaltAnswers"),
    ("internal/adapters/postgres", "halts.go", "if end := time.Now().Add(haltGoodbye); t.After(end) {", "if end := time.Now().Add(haltGoodbye); false {", "TestHaltPool"),
    ("internal/adapters/postgres", "halts.go", "if cancellation {", "if cancellation && false {", "TestHaltPool"),
    ("internal/adapters/postgres", "halts.go", "ok && time.Until(end) > haltConnect", "ok && time.Until(end) > 0", "TestHaltPool"),
    ("internal/adapters/postgres", "halts.go", "context.WithTimeout(ctx, haltConnect)", "context.WithTimeout(ctx, 9*haltConnect)", "TestHaltPool"),
    ("internal/adapters/postgres", "halts.go", "\tcfg = cfg.Copy()\n", "", "TestHaltPool"),
    ("internal/adapters/postgres", "halts.go", "haltConnections = 2 * halts.Strangers", "haltConnections = halts.Trusted", "TestHaltPool"),
    ("internal/adapters/postgres", "halts.go", "ShouldPingParams) bool { return true }", "ShouldPingParams) bool { return false }", "TestHaltPool"),
    ("internal/adapters/postgres", "halts.go", "c.RuntimeParams[\"transaction_timeout\"] = halts.Expiry.String()", "c.RuntimeParams[\"transaction_timeout\"] = \"60s\"", "TestHaltPool"),
    ("internal/adapters/postgres", "halts.go", "access.Action == id.Desk {", "access.Action != \"\" {", "TestHaltsKnowTheirPeople"),
    ("internal/adapters/postgres", "halts.go", "err == nil && access.Action", "access.Action", "TestHaltsKnowTheirPeople"),
    ("internal/adapters/postgres", "halts.go", "\t\t\tif err == nil {\n\t\t\t\th.Trust(ticket)", "\t\t\tif true {\n\t\t\t\th.Trust(ticket)", "TestHaltsKnowTheirPeople"),
    ("internal/adapters/postgres", "halts.go", "if in.Task != desk.Halt {", "if in.Task != desk.Halt || true {", "TestHaltsOfBothSites"),
    ("internal/adapters/postgres", "halts.go", "Number: halt.OperationID, Text: halt.Reason}", "Number: halt.OperationID}", "TestHaltsKnowTheirPeople"),
    ("internal/bootstrap", "halts.go", "\tcase <-time.After(farewell):\n", "", "TestProcessLeavesSilentPools"),
    ("internal/bootstrap", "runtime.go", "if r.halting() {", "if r.halting() || true {", "TestHaltsHaveTheirPool"),
    ("internal/bootstrap", "runtime.go", "\t\tif slot == &cluster.halts {", "\t\tif slot == &cluster.halts && false {", "TestHaltsHaveTheirPool"),
    ("internal/bootstrap", "runtime.go", "RuntimeParams[\"idle_in_transaction_session_timeout\"] = orphan", "RuntimeParams[\"idle_session_timeout\"] = orphan", "TestHaltsHaveTheirPool"),
    ("internal/bootstrap", "runtime.go", "r.Action == \"platform\" || r.Action == \"ops\" ||", "r.Action == \"platform\" ||", "TestHaltsHaveTheirPool"),
    ("internal/adapters/postgres", "store.go", "if due, ok := ctx.Deadline(); ok && ", "if due, ok := ctx.Deadline(); ok && false && ", "TestSettle"),
    ("internal/adapters/postgres", "store.go", "end = due.Add(time.Second)", "end = due", "TestSettle"),
    ("internal/adapters/postgres", "store.go", "context.WithDeadline(context.WithoutCancel(ctx), end)", "context.WithDeadline(ctx, end)", "TestSettle"),
    ("internal/adapters/postgres", "store.go", "settle(ctx, 5*time.Second)", "context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)", "TestDeskEndsInTime"),
    ("internal/adapters/postgres", "permission.go", "settle(ctx, 2*time.Second)", "context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)", "TestDeskEndsInTime"),
    ("internal/adapters/postgres", "desk.go", "settle(ctx, 2*time.Second)", "context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)", "TestDeskEndsInTime"),
    ("internal/adapters/postgres", "desk.go", "ctx.Err() == nil && code != \"\"", "code != \"\"", "TestDeskAuthority"),
    ("internal/adapters/httpapi", "closed.go", 'h.Any("/v1/*path", deskClosed)', 'h.GET("/v1/*path", deskClosed)', "TestDeskClosed"),
    ("internal/bootstrap", "features.go", 'value != "true" && value != "false"', 'value == ""', "TestFeatureSwitches"),
    ("internal/bootstrap", "features.go", "deskSwitch, f.desk, creditSwitch, f.credit", "deskSwitch, f.desk, creditSwitch, f.desk", "TestFeatureAnnouncement"),
    ("internal/bootstrap", "runtime.go", 'if r.Action == "platform" || r.Action == "serve" {', 'if r.Action == "platform" {', "TestFeatureAnnouncement"),
    ("internal/bootstrap", "local_start.go", "	enabled.announce()\n", "", "TestDemoFeatures"),
    ("internal/bootstrap", "persistent.go", "enabled:       cfg.enabled,", "enabled:       features{desk: true, credit: true},", "TestProcessOptionsReachTheSites"),
    ("internal/bootstrap", "runtime_database.go", "enabled: deps.enabled}", "enabled: features{desk: true, credit: true}}", "TestProcessOptionsReachTheSites"),
    ("internal/bootstrap", "persistent.go", "id.Wallet: cfg.WalletProxy}", 'id.Wallet: ""}', "TestProcessOptionsReachTheSites"),
    ("internal/bootstrap", "features.go", "x.DepositOnly = !f.credit", "x.DepositOnly = false", "TestCreditMark"),
    ("internal/bootstrap", "persistent.go", "Snapshot: r.enabled.limit(r.marketInputs(ctx))", "Snapshot: r.marketInputs(ctx)", "TestCreditMark"),
    ("internal/bootstrap", "local_start_sites.go", "Snapshot: r.enabled.limit(r.view)", "Snapshot: r.view", "TestDemoFeatures"),
    ("internal/bootstrap", "local_sites.go", "if !r.enabled.desk {", "if false {", "TestFeatureCombinations"),
    ("internal/bootstrap", "persistent.go", "	case id.Operations:\n", "	default:\n", "TestUnknownSurface"),
    ("internal/bootstrap", "persistent.go", "	return nil, errSurface\n}\n\nfunc", "	return []surface{platform}, nil\n}\n\nfunc", "TestUnknownSurface"),
    ("internal/bootstrap", "run.go", "enabled, err := readFeatures(os.Environ())\n	if err != nil", "enabled, err := readFeatures(os.Environ())\n	if err != nil && false", "TestFeatureStartup"),
    ("internal/bootstrap", "local_start.go", "slices.Contains(featureSwitches, k)", 'slices.Contains(featureSwitches, k) || strings.HasPrefix(k, "LPMM_ENABLE_")', "TestLocalInputOneUse"),
    ("internal/adapters/postgres", "orders_gate.go", "s.DepositOnly && b.Policy.Mode == capacity.Credit", "false && b.Policy.Mode == capacity.Credit", "TestCreditSwitchedOff"),
    ("internal/adapters/postgres", "orders_gate.go", "s.DepositOnly && b.Policy.Mode == capacity.Credit", "s.DepositOnly && (b.Policy.Mode == capacity.Credit || true)", "TestCreditSwitchedOff"),
    ("internal/adapters/postgres", "orders_place.go", "s = observe().WithMarket(s)", "s = observe().WithMarket(s)\n			s.DepositOnly = false", "TestCreditSwitchedOff"),
    ("internal/adapters/postgres", "desk_view.go", "	var v dealerView\n	v.Pair,", "	var v dealerView\n	s.DepositOnly = false\n	v.Pair,", "TestCreditSwitchedOff"),
]


# T64 uses only the synthetic recorded transport. Failure must come from
# the named assertion, including the boundary between signing and dispatch.
PREFLIGHT = [
    ("filters_preflight.go", "row.Count == nil", "row.Count == nil && false", "TestPreflightIncompleteQuota"),
    ("filters_preflight.go", "|| len(rows) == 0", "", "TestPreflightIncompleteQuota"),
    ("filters_preflight.go", "used = *r.Count", "used = 0", "TestPreflightRefreshQuota"),
    ("fees_preflight.go", "actual.Cmp(expected) != 0", "actual.Cmp(expected) != 0 || d.Discount != f.Discount.Discount", "TestPreflightDiscountPrecision"),
    ("fees_preflight.go", "actual.Cmp(expected) != 0", "actual.Cmp(expected) < 0 && false", "TestPreflightWireRejections"),
    ("binance_preflight.go", "|| !filters.remainingQuota()", "", "TestPreflightRefreshQuota"),
    ("filters_preflight.go", "enoughQuota(rows, 3, 60)", "enoughQuota(rows, 5, 120)", "TestPreflightRefreshQuota"),
    ("filters_preflight.go", "used > r.Limit-needed", "used >= r.Limit-needed", "TestPreflightRefreshQuota"),
    ("client.go", "dispatch.UTC().Before(at.UTC())", "false", "TestPreflightSignerClock"),
    ("client.go", "dispatch.After(signedAt.Add(signedWindow))", "false", "TestPreflightSignerClock"),
    ("client.go", "dispatch.After(signedAt.Add(signedWindow))", "!dispatch.Before(signedAt.Add(signedWindow))", "TestPreflightSignerClock"),
    ("binance_preflight.go", "at.UnixMilli() >= c.blockedUntil.Load()", "true", "TestPreflightThrottledReply"),
    ("binance_preflight.go", "p.owner != (TrialOwner{Entity: in.Entity, Trial: in.Trial, UID: in.UID})", "p.owner.UID != in.UID", "TestPreflightPinnedTrial"),
    ("binance_preflight.go", "p.owner != (TrialOwner{Entity: in.Entity, Trial: in.Trial, UID: in.UID})", "p.owner.Trial != in.Trial", "TestPreflightPinnedTrial"),
    ("binance_preflight.go", "!p.used.CompareAndSwap(false, true)", "false", "TestPreflightSpent"),
    ("filters_preflight.go", "orderedBounds(r.BidLimitMultDown, r.BidLimitMultUp) &&", "", "TestPreflightNoReferenceStillChecksShape"),
    ("filters_preflight.go", "orderedBounds(r.AskLimitMultDown, r.AskLimitMultUp) &&", "", "TestPreflightNoReferenceStillChecksShape"),
    ("filters_preflight.go", "lo.Cmp(hi) <= 0", "lo.Cmp(hi) >= 0", "TestPreflightBTC"),
    ("binance_preflight.go", "in.SpotOnly &&", "", "TestPreflightDenials"),
    ("binance_preflight.go", "!u.Unresolved &&", "", "TestPreflightDenials"),
    ("binance_preflight.go", "a.UID != in.UID ||", "", "TestPreflightDenials"),
    ("binance_preflight.go", "position.Add(locked)", "position.Add(amount.Decimal{})", "TestPreflightDenials"),
    ("binance_preflight.go", "free.Sub(held[entry.Asset])", "free.Sub(amount.Decimal{})", "TestPreflightDenials"),
    ("binance_preflight.go", "/api/v3/order/test", "/api/v3/order", "TestPreflightBTC"),
    ("fees_preflight.go", "side == venue.Sell", "side == venue.Buy", "TestPreflightBTC"),
    ("fees_preflight.go", "|| !*d.EnabledForSymbol", "|| *d.EnabledForSymbol", "TestPreflightWireRejections"),
    ("fees_preflight.go", "perLot, 0, amount.Ceiling", "perLot, 0, amount.Floor", "TestPreflightBTC"),
    ("fees_preflight.go", "rates[i] != (trialPair{m, t})", "rates[i] == (trialPair{m, t})", "TestPreflightBTC"),
    ("filters_preflight.go", "current >= f.MaxNumOrders", "current > f.MaxNumOrders", "TestPreflightDenials"),
    ("filters_preflight.go", "in.Usage.SymbolOpen >= f.MaxNumOrders", "in.Usage.SymbolOpen > f.MaxNumOrders", "TestPreflightDenials"),
    ("filters_preflight.go", "position.Cmp(limit) > 0", "position.Cmp(limit) < 0", "TestPreflightDenials"),
    ("filters_preflight.go", "need.Cmp(bound) > 0", "need.Cmp(bound) < 0", "TestPreflightWireRejections"),
    ("filters_preflight.go", "if !priceBand(in, f)", "if false && !priceBand(in, f)", "TestPreflightWireRejections"),
    ("binance_preflight.go", "!in.Observed.Before(r.Starts) &&", "", "TestPreflightRejectsPreviousWindow"),
    ("binance_preflight.go", "at.Before(r.Ends)", "!at.After(r.Ends)", "TestPreflightDispatchWindow"),
    ("binance_preflight.go", "at.Sub(in.Observed) < r.MaxAge", "at.Sub(in.Observed) <= r.MaxAge", "TestPreflightDispatchWindow"),
    ("binance_preflight.go", "&account, in.validAt", "&account, nil", "TestPreflightDispatchWindow"),
    ("binance_preflight.go", "&filters, in.validAt", "&filters, nil", "TestPreflightDispatchWindow"),
    ("binance_preflight.go", "&fees, in.validAt", "&fees, nil", "TestPreflightDispatchWindow"),
    ("binance_preflight.go", "&raw, in.validAt", "&raw, nil", "TestPreflightDispatchWindow"),
    ("client.go", "(!valid(at) || !valid(signedAt))", "!valid(signedAt)", "TestPreflightTimestampPrecision"),
    ("client.go", "(!valid(at) || !valid(signedAt))", "!valid(at)", "TestPreflightTimestampPrecision"),
    ("client.go", "|| valid != nil && (!valid(at) || !valid(signedAt))", "", "TestPreflightSigningAndHandoff"),
    ("client.go", "!valid(dispatch) ||", "", "TestPreflightSigningAndHandoff"),
    ("client.go", "|| c.retired.Load() || dispatch.UnixMilli()", "|| dispatch.UnixMilli()", "TestPreflightSigningAndHandoff"),
    ("client.go", "dispatch.UnixMilli() < c.blockedUntil.Load()", "dispatch.UnixMilli() <= 0", "TestPreflightSigningAndHandoff"),
]


def pending_payments():
    detect("internal/adapters/postgres", "movements_pending.go", "r.Micros > asOf || ", "", "TestPendingMovementRead")
    detect("internal/adapters/postgres", "movements_pending.go", "e.OccurredAt > item.RecordedAt", "false", "TestPendingMovementRead")
    detect("internal/adapters/postgres", "movements_pending.go", "used > 52<<10", "false", "TestPendingMovementBytes")
    detect("internal/adapters/httpapi", "ops_console.go", '&& route.resource != "pending-movements"', "", "TestOpsListener")


def preview_fiat():
    detect("internal/app/checkup", "check.go", "in.Fiats = slices.Clone(in.Fiats)", "", "TestPreviewFiat")
    detect("internal/adapters/httpapi", "ops_console.go", '"checkup", "section currency limit cursor"', '"checkup", "section limit cursor"', "TestOpsListener")


def approved_pair():
    detect("internal/adapters/postgres", "policy_setup.go", "Fiat: math.MaxInt64", "Fiat: math.MaxInt32", "TestSetupDetailBudget")
    detect("internal/adapters/postgres", "policy_setup.go", "if groups[id] == nil {", "id = x.Pair; if groups[id] == nil {", "TestSetupDetailBudget")
    detect("internal/app/policyboard", "setup.go", "!orders.ValidID(x.ID)", "!catalog.ValidSubject(x.ID)", "TestApprovedSetupBoundaries")
    detect("internal/app/policyboard", "setup.go", "len(p.Tiers) > 4", "len(p.Tiers) > 5", "TestApprovedSetupBoundaries")
    detect("internal/adapters/postgres", "policy_detail.go", "parts = append(parts, f.original.setup)", "parts = append(parts, nil)", "TestSetupReviewFences")
    detect("internal/adapters/postgres", "policy_setup.go", "s.Actor != b.Profile.Verifier && ", "", "TestSetupReviewFences")
    detect("internal/adapters/postgres", "ops.go", "err != nil || !setupGranted(s, stored.setupGrants)", "err != nil || len(stored.setupGrants) == 0", "TestSetupHistoryAndPrivateReplay")
    detect("internal/adapters/postgres", "rule_history.go", "until.UnixMicro() <= effective", "until.UnixMicro() < effective", "TestSetupHistoryAndPrivateReplay")


def schedule_stamps():
    for file, before, after in [
        ("policy_detail.go", 'strings.Repeat("a", 64)', 'strings.Repeat("a", 63)'),
        ("policy_detail.go", "boardTime(1)", "boardTime(0)"),
        ("policy_fields.go", "v == o.calendar.Schedule", "false"),
    ]:
        detect("internal/adapters/postgres", file, before, after, "TestBoardStampDetailLimit")


def item_stamps():
    for before, after in [
        ("stamp.Head == head", "true"),
        ("stamp.AtUS <= b.at", "stamp.AtUS < b.at"),
        ("stamp.AtUS <= b.at", "true"),
        ("identifier.MatchString(stamp.Actor)", 'identifier.MatchString("lead")'),
    ]:
        detect("internal/adapters/postgres", "policy_fields.go", before, after, "TestBoardStampIntegrity")
    for before, after in [
        ("catalog.ValidSubject(stamp.Actor)", 'catalog.ValidSubject("lead")'),
        ("privateStampDigits.MatchString(stamp.Actor)", "false"),
        ("strings.ToUpper(stamp.Actor)", "stamp.Actor"),
        ('ops.ResourceID(b.Entity, "ACTOR-REF", id, "", at)', 'ops.ResourceID(b.Entity, "ACTOR-REF", id, "", stamp.Actor)'),
    ]:
        detect("internal/adapters/postgres", "policy_fields.go", before, after, "TestBoardStampPrivacy")


def checkup_anchors():
    for before, after, test in [
        ("!p.PermitAnchor || rateErr", "rateErr", "TestInspectionAnchorTerms"),
        ("rateErr != nil", "false && rateErr != nil", "TestInspectionAnchorTerms"),
        ('p.Lower == ""', "false", "TestInspectionAnchorTerms"),
        ('p.Upper == ""', "false", "TestInspectionAnchorTerms"),
        ("p.Rate != approved.Rate", "p.Rate != c.in.Profile.AnchorRate", "TestInspectionAnchorTerms"),
        ("p.Lower != approved.Lower", "false", "TestInspectionAnchorTerms"),
        ("p.Upper != approved.Upper", "false", "TestInspectionAnchorTerms"),
        ('c.in.SettingsRevision != "" && (p.Rate', "(p.Rate", "TestInspectionAnchorTerms"),
        ("f.Currency == quote && f.Enabled", "f.Enabled", "TestInspectionAnchorFiat"),
        ("f.Enabled && f.Revision", "f.Revision", "TestInspectionAnchorFiat"),
        ("f.Revision > 0", "f.Revision >= 0", "TestInspectionAnchorFiat"),
        ("at.Currency = quote", "", "TestInspectionAnchorFiat"),
        ("if quote != p.Settlement {", "if true {", "TestInspectionAnchorBanks"),
        ("c.banks[quote] &&", "", "TestInspectionAnchorBanks"),
        ("!slices.Contains(approved.BankCurrencies, quote)", "false", "TestInspectionAnchorBanks"),
    ]:
        detect("internal/app/checkup", "products.go", before, after, test)


def board_book_checks():
    for before, after in [
        ("r.Fence(s, b, us) && s.Charge(b)", "r.Fence(s, b, us)"),
        ("r.Fence(s, b, us) && s.Charge(b)", "s.Charge(b)"),
        ("rate == r.FeeRate", "rate != r.FeeRate"),
        ("r.Available && r.Enabled", "r.Enabled"),
        ("r.Available && r.Enabled", "r.Available"),
    ]:
        detect("internal/adapters/postgres", "policy_books.go", before, after, "TestBoardBookValidity")
    detect("internal/adapters/postgres", "policy_frame.go", "!slices.ContainsFunc(bases, prices.CanPrice)", "false && !slices.ContainsFunc(bases, prices.CanPrice)", "TestBoardSpreadSelection")
    detect("internal/adapters/postgres", "policy_books.go", "if bad {", "if bad && false {", "TestBoardBookDiagnostics")
    detect("internal/adapters/postgres", "policy_frame.go", "leg.Blocked = leg.BookInvalid ||", "leg.Blocked =", "TestBoardBookDiagnostics")
    detect("internal/app/checkup", "model.go", "!spot || f.Stock", "!spot || true", "TestInspectionInvalidBooks")
    detect("internal/app/checkup", "products.go", "if c.in.InvalidBooks.Rejects", "if false && c.in.InvalidBooks.Rejects", "TestInspectionInvalidBooks")


def window_uses():
    pg, file = "internal/adapters/postgres", "venue_window_store.go"
    detect(pg, file, "w.RawLeft-c.Raw < w.ReserveRaw", "w.RawLeft-c.Raw <= w.ReserveRaw", "TestVenueWindowTransactions/trial")
    detect(pg, file, "w.WeightLeft-c.Weight < w.ReserveWeight", "w.WeightLeft-c.Weight <= w.ReserveWeight", "TestVenueWindowTransactions/trial")
    detect(pg, file, "return 0, err\n\t}\n\treturn ticket, rejection", "return ticket, err\n\t}\n\treturn ticket, rejection", "TestVenueWindowTransactions/trial")
    detect(pg, file, "return live && err == nil, err", "return live, err", "TestVenueWindowTransactions/finish")
    detect(pg, file, " || w.NewReference != k.ClientID", "", "TestVenueWindowTransactions")
    detect(pg, file, "err == nil && !fresh", "err != nil && !fresh", "TestVenueWindowTransactions/authorized")
    detect("internal/app/spot", "windows.go", "Raw: 5, Weight: 120, Orders: 2", "Raw: 4, Weight: 120, Orders: 2", "TestWindowCosts")
    detect("internal/app/hedge", "dispatch.go", "a.Permit = p", "a.Permit = Permit{}", "TestGateAfterQuota")
    cex = "internal/adapters/cex"
    detect(cex, "binance_preflight.go", "c.window != nil && !c.currentTrial(in)", "false", "TestWindowTrial")
    detect("internal/app/hedge", "dispatch.go", " || bounded.Err() != nil", "", "TestGateClosedRefusal")
    detect("internal/app/hedge", "dispatch.go", "leave = sync.OnceFunc(leave)", "_ = sync.OnceFunc(leave)", "TestGateTransportEnd")
    detect("internal/app/hedge", "dispatch.go", "staged.SendChecked(bounded, a, leave)", "staged.SendChecked(bounded, a, func() {})", "TestGateTransportEnd")
    detect(cex, "client.go", "defer func() { _ = res.Body.Close() }()", "_ = res.Body", "TestWindowTransportEnd/ok")
    detect(cex, "client.go", "return r.finish(ctx, err)", "return err", "TestWindowTransportEnd/cooldown")
    detect(cex, "client.go", "approval.endWrite()", "_ = approval", "TestWindowTransportEnd/ambiguous")
    detect(cex, "client.go", "len(values) == 1", "len(values) > 0", "TestWindowREST/duplicate-retry")
    detect(cex, "client.go", "!dispatch.Before(r.approval.Permit.Deadline)", "dispatch.After(r.approval.Permit.Deadline)", "TestWindowWriteCheck/expired")
    detect(cex, "client.go", "w.Store.ConfirmVenueWrite(ctx, w.Scope, r.ticket, *r.approval) != nil", "false", "TestWindowWriteCheck/deny")
    detect(cex, "trading.go", "approval.Permit.Entity != w.Scope.Entity || ", "", "TestWindowWriteCheck/foreign")
    detect(cex, "trading.go", " || approval.Control.Entity != w.Scope.Entity", "", "TestWindowWriteCheck/mismatch")
    detect(cex, "trading.go", "w != nil && (approval == nil || ", "w != nil && approval != nil && (", "TestWindowWriteCheck/unguarded")
    detect("internal/bootstrap", "local.go", "to_regprocedure('public.venue_window_now()') IS NOT NULL", "true", "TestLocalDatabaseGate")
    detect("internal/bootstrap", "local.go", "indisunique AND indisvalid AND indisready", "indisvalid AND indisready", "TestLocalDatabaseGate")


def venue_clock():
    sim = "internal/adapters/simvenue"
    detect(sim, "match.go", "target.Div(step, 0, amount.Floor)", "target.Div(step, 0, amount.Ceiling)", "TestPartialWholeLots")
    detect(sim, "match.go", "if lots.Sign() == 0", "if lots.Sign() < 0", "TestRejectOffGridBeforeWrite")
    detect(sim, "match.go", " && onGrid(o.Quantity, s.cfg.FillStep)", "", "TestRejectOffGridBeforeWrite")
    detect(sim, "simulator.go", " || !onGrid(row.Quantity, step)", "", "TestRejectOffGridBeforeWrite")
    detect(sim, "simulator.go", "!valid(cfg.FillStep) || ", "", "TestRejectOffGridBeforeWrite")
    simulator = "internal/adapters/simvenue"
    detect(simulator, "simulator.go", 's.cfg.Book.At = s.snapshot("BOOK")',
           's.snapshot("BOOK")', "TestLiveClockAcrossOrders")
    detect(simulator, "simulator.go", "time.Duration(n) * time.Millisecond",
           "time.Duration(n) * time.Microsecond", "TestReplayClock")
    detect(simulator, "simulator.go", "if s.cfg.Now == nil {",
           "if s.cfg.Now == nil || n > 0 {", "TestLiveClockAcrossOrders")
    detect(simulator, "simulator.go", "s.events[n-1].At.Add(time.Microsecond)",
           "s.events[n-1].At", "TestLiveClockRollback")
    detect(simulator, "match.go", "preview.cfg.Now = nil", "", "TestLiveClockAcrossOrders")
    detect("internal/adapters/postgres", "recovery.go", "return open && err == nil, err",
           "return open, err", "TestHasOpenProbes")


def trusted_receipts():
    detect("internal/bootstrap", "persistent.go", "if simulated {", "if true {", "TestSimulationHalt")
    detect("internal/bootstrap", "synthetic.go", "err != nil || halted", "err != nil || (halted && false)", "TestPersistentPublication")
    detect("internal/app/receipts", "verify.go", " && lowerHex(r.TargetRef, sha256.Size) != nil", "", "TestAuthorizedRoutes")
    for old, new, test in [
        ('a.Entity != "issuer" || ', '', 'TestLocalIssuer'),
        ('if !ed25519.Verify(', 'if false && !ed25519.Verify(', 'TestBindingAndSignature'),
        ('if r.Policy != hex.', 'if false && r.Policy != hex.', 'TestBindingAndSignature'),
        ('at.Before(stamp(a.ValidFrom)) || ', '', 'TestSignedButOutsideContract'),
        ('return bytes.Equal(raw, b)', 'return bytes.Equal(raw, b) || true', 'TestEnvelopeLimits'),
        (' || !signerEncoding(key)', '', 'TestSigningKeyEncoding'),
        ('a.Verifier != "receipt-source" || ', '', 'TestAuthority'),
    ]:
        detect("internal/app/receipts", "verify.go", old, new, test)
    detect("internal/adapters/postgres", "receipt_import.go", 'l.Source != "user-credit"', "false", "TestImportReceipt")
    detect("internal/adapters/postgres", "receipt_import.go", "verifier != receiptVerifier", "false", "TestLookupReceipt")
    detect("internal/bootstrap", "receipt.go", "after.Before(now)", "false", "TestReceiptCommand")
    detect("internal/bootstrap", "receipt.go", "receipts.Check(raw, instance, after) != nil", "false", "TestReceiptCommand")
    detect("internal/bootstrap", "receipt_database.go", "after < us", "false", "TestReceiptAtomic")
    detect("internal/bootstrap", "receipt_database.go", "result.Replay", "false && result.Replay", "TestReceiptAtomic")
    detect("internal/bootstrap", "receipt.go", 'job.status == "REJECTED"', 'false', "TestReceiptCommand")


def persistent_observations():
    detect("internal/bootstrap", "market_signals.go", "300*time.Millisecond", "time.Second", "TestMarketSignalBudget")
    detect("internal/bootstrap", "local_sites.go", "open || len(due)+len(queued) > 0",
           "open && false || len(due)+len(queued) > 0", "TestSweepObservations")
    detect("internal/bootstrap", "local_sites.go", "errors.Join(e1, e2, e3)",
           "errors.Join(e1, e2); _ = e3", "TestSweepObservations")
    detect("internal/bootstrap", "market_signals.go", "m.observe(source, b.At,", "m.observe(source, b.At.Add(-time.Second),", "TestSignalWatch")
    detect("internal/bootstrap", "market_signals.go", "s.LastOnline = at", "s.LastOnline = time.Time{}", "TestSignalWatch")
    detect("internal/bootstrap", "market_signals.go", 'state != "DISCONNECTED"', 'state == "DISCONNECTED"', "TestObservationOrder")
    detect("internal/app/operations", "system.go", "x.LastOnline.After(old.last)", "false", "TestSignalRestore")
    detect("internal/app/operations", "system.go", 'x.At.Equal(old.At)', 'false', "TestSignalRestore")


def public_routing():
    detect("internal/adapters/cex", "public_depth.go", "book.At = start.UTC()", "book.At = at", "TestPublicDepthTransit")
    detect("internal/adapters/cex", "public_depth.go", "if book.Version <= f.last {", "if book.Version < f.last {", "TestPublicDepthTransit")
    detect("internal/adapters/postgres", "market.go", "OriginSince: b.OriginSince", "OriginSince: 0", "TestPublishBookAtomically")
    detect("internal/adapters/postgres", "desk_view.go", "cmp.Or(ref.Origin, ref.Venue)", "cmp.Or(ref.Venue, ref.Origin)", "TestDealerPublicSource")
    detect("internal/domain/pricing", "reference.go", "now.Sub(b.At) >= ttl", "now.Sub(b.At) > ttl", "TestReferenceSpread")
    detect("internal/domain/pricing", "reference.go", "gap.Cmp(spread) < 0", "gap.Cmp(spread) > 0", "TestReferenceSpread")
    detect("internal/bootstrap", "public.go", "best.Version = s.head.Version + 1",
           "best.Version = s.head.Version + 2", "TestPublicSelection")
    detect("internal/bootstrap", "public.go", "b.Version <= previous.Version", "b.Version < previous.Version", "TestPublicSelection")
    detect("internal/adapters/cex", "public_depth.go", "len(reply.Error) != 0", "false", "TestPublicDepthWire")
    detect("internal/bootstrap", "public.go", "v.At.Before(s.head.At)", "v.At.After(now)", "TestPublicNoRollback")
    detect("internal/adapters/postgres", "orders_quote.go", "level.Spot.Version < book.OriginSince", "false", "TestQuoteSourceSwitch")
    detect("internal/adapters/postgres", "orders_quote.go", "book.Session != level.Spot.Session", "false", "TestQuoteSourceSwitch")
    detect("internal/adapters/postgres", "orders_quote.go", "book.Origin != level.Spot.Origin", "false", "TestQuoteSourceSwitch")


def testnet_wake():
    detect("internal/adapters/postgres", "orders_place.go", 'leg.Source.Origin == "testnet"',
           'leg.Source.Origin == "binance"', "TestTestnetTradeWake")
    detect("internal/bootstrap", "persistent_worker.go", "period = 250 * time.Millisecond",
           "period = 5 * time.Second", "TestRiskWakeJob")
    for predicate in ("cut.revision != w.warmRevision", "!cut.at.Before(w.next)", "cut.stopped || cut.revision != w.warmRevision"):
        replacement = "cut.revision != w.warmRevision" if predicate.startswith("cut.stopped") else "false"
        detect("internal/bootstrap", "testnet_hedge.go", predicate, replacement, "TestRiskFastCycle")
    detect("internal/bootstrap", "testnet_hedge.go", "w.warmRevision = 0\n\tbook, err :=",
           "book, err :=", "TestRiskFastCycle")


def local_wheel():
    simulator = "internal/adapters/simvenue"
    for before, after in [
        ("if err := ctx.Err(); err != nil", "if err := ctx.Err(); false"),
        ("!at.Before(end)", "at.After(end)"),
        ('s.emitAt(event("WRITE", unknown), at)', 's.emitAt(event("WRITE", unknown), s.nextTime())'),
        ("s.lastWrite = s.events[len(s.events)-1]", ""),
    ]:
        detect(simulator, "match.go", before, after, "TestWriteClockFence")
    for old, new, test in [
        ('cfg.FillStep = fixed(wheelStep)', '', "PartialGrid"),
        ('v.At.UnixMicro()', 'v.At.UnixMilli()', "Continuous"),
        ('v.Quantity, v.Limit', 'v.Limit, v.Quantity', "Recovery"),
        ('if materials != "" {', 'if false {', "Isolation"),
        ('"0.1", "0.1"', '"0", "0.1"', "Isolation"),
        ('"8000", "8000"', '"8000", "0"', "Isolation"),
        ('w.lost.Store(true)', '', "SnapshotRace"),
        ('w.gate.Revoke()', '', "LostControlReads"),
        ('signal.State, signal.Pending = "UNKNOWN", true', 'signal.State = "UNKNOWN"', "Recovery"),
        ('s.Sends, s.Writes, s.Lookups', 's.Writes, s.Writes, s.Lookups', "Statistics"),
        ('s.Lookups, s.FillQueries', 's.Lookups, s.Lookups', "Recovery"),
        ('err = os.Rename(f.Name(), filepath.Join(w.root, "hedge.json"))',
         '_ = os.Rename(f.Name(), filepath.Join(w.root, "hedge.json"))', "WalletBounds"),
    ]:
        detect("internal/bootstrap", "local_wheel.go", old, new, "TestWheel" + test)
    for old, new, test in [
        ('Initial: 4 * time.Second', 'Initial: time.Second', "Recovery"),
        ('Maximum: 30 * time.Second', 'Maximum: 60 * time.Second', "Recovery"),
        ('EscalateAttempts: 3', 'EscalateAttempts: 4', "Recovery"),
        ('k.Venue != w.route.Venue || ', '', "Authority"),
        ('k.Account != w.route.Account || ', '', "Authority"),
        (' || k.Pair != symbol', '', "Authority"),
        ('probeReader{w.sim}', 'w.sim', "Authority"),
        ('if result.Attempt == 1 {', 'if result.Attempt > 0 {', "UnknownAfterCommit"),
        ('w.task = w.newSweep()', '', "Recovery"),
        ('w.note.Rebuilds+1', '1', "Recovery"),
        ('result.Assessment.State == venue.Rejected', 'false', "NoReplacement"),
        ('result.Assessment.State == venue.Canceled', 'false', "CancelKeepsFill"),
        ('if err != nil && !errors.Is(err, venue.ErrUnknown) {',
         'if err != nil && !errors.Is(err, venue.ErrUnknown) && !errors.Is(err, postgres.ErrCommitUnknown) {', "ClaimCommitUnknown"),
        ('if w.note.Open || s != w.task', 'if s != w.task', "Recovery"),
        ('len(queued) > 1', 'len(queued) > 2', "Scope"),
        ('queued[0].Key != wheelKey()', 'false', "Scope"),
        ('if w.checkStock {', 'if false {', "StockUnsent"),
        ('!at.Before(w.stockUntil)', 'false', "ExpiredUnsent"),
        ('if w.stopped || at.Before(s.retry)', 'if w.stopped', "SameIntent"),
        ('due[0].Key != wheelKey()', 'false', "Scope"),
        ('due[0].At.After(at)', 'false', "Scope"),
        ('c.Revision == 1', 'c.Revision >= 1', "Authority"),
        ('c.Writer == w.writer', 'true', "Authority"),
        ('!w.authorized(c)', 'false && !w.authorized(c)', "Authority"),
        ('p.Revision, p.ControlID', 'p.Revision, p.Revision', "Continuous"),
        ('if result.Replay {', 'if false {', "ObsoleteHold"),
        ('w.view.Store(prev)', '_ = prev', "NoPlan"),
        ('result.Decision.Alarm || ', '', "NoPlan"),
        ('result.Reason == "NO_EXECUTABLE_ROUTE"', 'false', "NoPlan"),
        ('!errors.Is(err, venue.ErrUnknown)', 'true', "UnknownAfterCommit"),
        ('if w.sim.Stats().Writes != before {', 'if w.sim.Stats().Writes >= before {', "ExpiredPermit"),
        ('w.sim.Reconnect()', '', "Recovery"),
        ('if !errors.Is(err, venue.ErrUnavailable)', 'if err != nil', "SameIntent"),
    ]:
        detect("internal/bootstrap", "local_wheel_task.go", old, new, "TestWheel" + test)
    for old, new, test in [
        ('w.book.At = time.Time{}', '', "PriceCommitUncertain"),
        ('w.reopen = true', '', "PriceCommitUncertain"),
        ('w.book.Version+1', 'int64(1)', "Continuous"),
        ('if depth.At.After(at) {', 'if false {', "MarketEventClock"),
        ('checkVenueLedger(ctx, f, rows)', 'error(nil)', "Failures"),
        ('w.stockRevision++\n\tw.stockUntil', 'w.stockUntil', "Continuous"),
        ('w.stockRevision++\n\t\t\tw.stockAttempt', 'w.stockAttempt', "StockCommit"),
        ('if w.stockAttempt != nil {', 'if false {', "StockCommit"),
        ('if applied {', 'if applied || err == nil {', "StockRollback"),
        ('if applied {', 'w.stockAttempt = nil\n\t\tif applied {', "StockRetry"),
        ('feed(): w.book.Session', 'feed(): 42', "Recovery"),
    ]:
        detect("internal/bootstrap", "local_wheel_market.go", old, new, "TestWheel" + test)
    for old, new, test in [
        ('wallet.Asset != rows[i].Asset || ', '', "WalletBounds"),
        ('wallet.Frozen.Sign() != 0 || ', '', "WalletBounds"),
        (' || wallet.Available.Sign() < 0', '', "WalletBounds"),
        ('rows[i].Available = wallet.Available', '', "WalletBounds"),
        ('page.Entity != issuer || ', '', "LedgerMatch"),
        (' || page.NextCursor != ""', '', "LedgerMatch"),
        ('line.Category != "VENUE" || ', '', "LedgerMatch"),
        ('line.Amount != s.Available.String()', 'false', "LedgerMatch"),
        ('if matches != 1 {', 'if matches == 0 {', "LedgerMatch"),
        ('if matches != 1 {', 'if matches > 1 {', "LedgerMatch"),
    ]:
        detect("internal/bootstrap", "venue_account.go", old, new, "TestVenue" + test)
    for condition in [
        "rows[0].Revision != rows[1].Revision", "r.EntityID != x.Entity", "r.Venue != x.Venue",
        "r.VenueAccount != x.Account", "r.LedgerKey != x.LedgerKey", "r.Asset != x.Asset",
        "r.RefreshRequired", "r.ObservedAmount != x.Available.String()", "r.ObservedUs != x.Observed.UnixMicro()",
        "r.ExpiresUs != x.Expires.UnixMicro()", "r.ChangedUs != r.ObservedUs", "r.Revision != expected",
    ]:
        detect("internal/adapters/postgres", "hedges.go", condition, "false", "TestConfirmStockPair")
    detect("internal/adapters/postgres", "hedges.go", "return applied && err == nil, err",
           "return applied, err", "TestConfirmStockPair")
    detect("internal/adapters/postgres", "hedges.go", "r.ChangedUs >= x.Observed.UnixMicro()",
           "r.ChangedUs > x.Observed.UnixMicro()", "TestConfirmStockPair")


def risk_fx_warnings():
    for before, after in [
        ("if x.FXAlertUS > 0", "if false"),
        ("opStamp(x.FXAlertUS)", "opStamp(x.MarkUS)"),
        ('ID: "FX-" + opNumber(x.ControlID)', 'ID: "AL-" + opNumber(x.ControlID)'),
        ('if x.Warning != ""', 'if x.Warning != "" && x.FXAlertUS == 0'),
    ]:
        detect("internal/adapters/postgres", "ops_risk.go", before, after, "TestRiskFramePolicy")


def trace_reference():
    for before, after in [
        ('"reference! cursor", "", "Trace"', '"reference cursor", "", "Trace"'),
        ('if !recon.ValidRef(v) {', 'if false {'),
        ('if route.resource == "traces" {', 'if false {'),
        ('q.ID = v\n\t\t\t} else {\n\t\t\t\tq.Reference = v', 'q.ID = strings.ToLower(v)\n\t\t\t} else {\n\t\t\t\tq.Reference = v'),
    ]:
        detect("internal/adapters/httpapi", "ops_console.go", before, after, "TestOpsListener")


def trace_paging():
    for before, after, test in [
        ("s.Entity, s.Actor, s.Revision", "s.Entity, s.Actor, 0", "TestTraceScope"),
        ("s.Revision, reference,", 's.Revision, "",', "TestTraceScope"),
        ("s.Entity, s.Actor,", 's.Entity, "",', "TestTraceScope"),
        ("full.Revision, full.ServerTime", "full.OrderID, full.ServerTime", "TestTraceContinuity"),
        ("traceCursor(snapshot, int(pos)) != cursor", "false", "TestTraceScope"),
        ("p.Total += max(1, len(order.Fills))", "p.Total += len(order.Fills)", "TestTraceContinuity"),
        ("pos+len(t.Entries), p.Offset", "pos+len(t.Entries)+1, p.Offset", "TestTraceContinuity"),
        ("len(raw) <= batchMaxBytes", "len(raw) <= 64<<10", "TestTraceContinuity"),
        ("const traceTake = 400", "const traceTake = 401", "TestTraceBodyLimit"),
        ("p.Total > math.MaxInt32", "p.Total > math.MaxInt32+1", "TestTraceBodyLimit"),
    ]:
        detect("internal/adapters/postgres", "ops_trace_page.go", before, after, test)
    detect("internal/adapters/postgres", "ops_trace.go", "traceSnapshot(s, q.ID, original)",
           "traceSnapshot(s, q.ID, t)", "TestTraceScope")


def stable_settlement():
    detect("internal/domain/address", "network.go", 'return Supported(asset, "BITCOIN") || Supported(asset, "ETHEREUM")', "return true", "TestHasProfile")
    detect("internal/domain/orders", "routes.go", "amount.CashScale(base) >= 0 && address.HasProfile(base)", 'base != ""', "TestSettlementSupported")
    detect("internal/domain/orders", "routes.go", "amount.CashScale(stable) >= 0 && address.HasProfile(stable)", 'stable != ""', "TestSettlementSupported")
    detect("internal/domain/orders", "routes.go", "(quote == stable || fiatErr == nil)", '(quote == stable || fiatErr == nil || quote != "")', "TestSettlementSupported")
    detect("internal/app/checkup", "products.go", "!orders.SettlementSupported(p.Pair, p.Settlement)", "false", "TestCheckupSettlement")
    detect("internal/adapters/postgres", "orders_gate.go", "!orders.SettlementSupported(pair, v.Product.Settlement.Asset) {\n\t\treturn orderGate{}, orders.ErrUnavailable", "!orders.SettlementSupported(pair, v.Product.Settlement.Asset) {\n\t\treturn orderGate{}, orders.ErrLimit", "TestUnsupportedSettlement")


def client_ledger():
    pg = "internal/adapters/postgres"
    detect(pg, "orders_gate.go", "if err == nil && n == 1 {", "if false {", "TestOrderUnitGate")
    detect(pg, "registry.go", '(x.Role == "CLIENT" || x.Role == "TRADING") && x.Action == "DISABLE"', '(x.Role == "CLIENT" || x.Role == "TRADING") && x.Action == "CREATE"', "TestRegistryDirectoryWrites")
    detect(pg, "registry.go", ' || x.Role == "TRADING"', '', "TestRegistryDirectoryWrites")
    detect(pg, "registry.go", 'x.Role == "CLIENT" || x.Role == "TRADING"', 'x.Role == "CLIENT" || x.Role != ""', "TestRegistryDirectoryWrites")
    detect(pg, "registry.go", 'if x.Role == "CLIENT" {\n\t\t_, err := f.q.RegistryLedger', 'if false {\n\t\t_, err := f.q.RegistryLedger', "TestRegistryDirectoryWrites")
    detect("internal/app/checkup", "products.go", "if policy.MissingAccounts {", "if false {", "TestCheckupSettlement")


def obligation_review():
    detect("internal/adapters/postgres", "ops_settlement.go", "status.Deadline.Format(\"2006-01-02T15:04:05.000000Z\")", "opStamp(r.DueUs)", "TestOpsObligationTerms")
    detect("internal/adapters/postgres", "ops_settlement.go", "r.DueUs <= 0", "r.DueUs < 0", "TestOpsObligationTerms")
    detect("internal/adapters/postgres", "ops_settlement.go", "status.Deadline.Year() > 9999", "false", "TestOpsObligationTerms")
    detect("internal/adapters/postgres", "ops_settlement.go", "default:\n\t\treturn ops.Obligation{}, ErrInvalid", "default:\n\t\to.ReviewReason = status.Review", "TestOpsObligationTerms")
    detect("internal/adapters/postgres", "ops_settlement.go", "status, e := state.Project(time.UnixMicro(r.AtUs))", "status, e := state.Project(time.UnixMicro(r.AtUs - 1))", "TestOpsObligationTerms")


def monitor_facts():
    detect("internal/app/monitor", "changes.go", "f.AtUS < s.last.AtUS", "false", "TestMonitorReject")
    detect("internal/app/monitor", "changes.go", "f.Entity != s.last.Entity", "false", "TestMonitorReject")
    detect("internal/app/monitor", "changes.go", "next.open[k] = prior", "next.open[k] = a", "TestMonitorEpisodes")
    detect("internal/app/monitor", "changes.go", "if !known {", "if true {", "TestMonitorLocks")
    detect("internal/app/monitor", "changes.go", "maps.Copy(next.locks, s.locks)", "maps.Copy(next.locks, next.locks)", "TestMonitorLocks")
    detect("internal/app/monitor", "changes.go", "entry.at != 0 && entry.at != lock.AtUS", "false && entry.at != lock.AtUS", "TestMonitorReject")
    detect("internal/app/monitor", "changes.go", "known && lock.AtUS > entry.firstSeen", "false", "TestMonitorLocks")
    detect("internal/app/monitor", "changes.go", "known && lock.AtUS > entry.firstSeen", "known && lock.AtUS >= entry.firstSeen", "TestMonitorLocks")
    detect("internal/app/monitor", "changes.go", "slices.Clone(f.Active)", "f.Active", "TestMonitorEpisodes")
    detect("internal/adapters/postgres", "monitor.go", 's.Has("STAFF_READ") &&', "", "TestReadMonitor")
    detect("internal/adapters/postgres", "monitor.go", 'AccessMode: pgx.ReadOnly', 'AccessMode: pgx.ReadWrite', "TestReadMonitor")
    detect("internal/adapters/postgres", "monitor.go", 'state.Used.Cmp(state.Ceiling.Min(state.Near)) >= 0', 'state.Used.Cmp(state.Ceiling.Min(state.Near)) > 0', "TestMonitorAmounts")
    detect("internal/adapters/postgres", "monitor.go", 'len(*list) <= monitorLimit', 'len(*list) <= monitorLimit+1', "TestMonitorIncomplete")


def trade_party():
    detect("internal/adapters/httpapi", "ops_console.go", 'values.Get("scope") == "trading"', 'values.Get("scope") == "orders"', "TestOpsListener")
    detect("internal/adapters/httpapi", "ops_console.go", 'route.resource == "audit-log" && k == "party" && values.Get("scope") == "trading"', 'k == "party"', "TestOpsListener")
    detect("internal/adapters/postgres", "ops_trade_audit.go", 'catalog.ValidSubject(q.ID)', 'orders.ValidID(q.ID)', "TestTradePartyFilter")
    detect("internal/adapters/postgres", "ops_trade_audit.go", 'orders.ValidID(q.ResourceID)', 'catalog.ValidSubject(q.ResourceID)', "TestTradePartyFilter")


def books_rebook():
    detect("internal/adapters/postgres", "books.go", '"journals-rebook-v3", ', '"journals-fx-v2", ', "TestBookPaging")
    detect("internal/adapters/postgres", "books.go", '"journal-links-v2", ', '"journal-links-v1", ', "TestBookLinkCursor")


def exchange_schema():
    detect("internal/bootstrap", "local.go", "to_regprocedure('public.recon_spot_net_v33(text,jsonb)') IS NOT NULL", "true", "TestLocalDatabaseGate")
    detect("internal/bootstrap", "local.go", "to_regprocedure('public.recon_spot_net(text,jsonb)') IS NOT NULL", "true", "TestLocalDatabaseGate")
    detect("internal/bootstrap", "local.go", "tgname='trading_policy_scope'", "tgname='trading_policy_other'", "TestLocalDatabaseGate")
    detect("internal/app/registry", "validation.go", 'strings.HasPrefix(d.Subaccount, "wallet_")', "false", "TestDirectory")
    detect("internal/adapters/postgres", "ledger.go", "strings.HasPrefix(a.Key, walletKey) != (a.Scope == ScopeWallet)", "false", "TestAccountClaim")


def board_stock():
    detect('internal/adapters/postgres', 'policy_books.go', 'fiatErr == nil || c.hasDepth(b, base, false)', 'fiatErr == nil || true || c.hasDepth(b, base, false)', 'TestBoardBookValidity')
    detect('internal/adapters/postgres', 'policy_books.go', 'fiatErr == nil || c.hasDepth(b, base, false)', 'fiatErr == nil && c.hasDepth(b, base, false)', 'TestBoardBookValidity')
    detect('internal/adapters/postgres', 'policy_books.go', 'c.hasDepth(b, base, false)', 'c.hasDepth(b, base, true)', 'TestBoardBookValidity')
    detect('internal/adapters/postgres', 'policy_books.go', 'c.hasDepth(b, quote, true)', 'c.hasDepth(b, quote, false)', 'TestBoardBookValidity')
    detect('internal/adapters/postgres', 'policy_books.go', '|| c.hasDepth(b, quote, true)', '&& c.hasDepth(b, quote, true)', 'TestBoardBookValidity')
    detect('internal/adapters/postgres', 'policy_books.go', 'Stock: len(c.Stock) > 0', 'Stock: true', 'TestBoardBookDiagnostics')
    detect('internal/adapters/postgres', 'policy_books.go', 'Stock: len(c.Stock) > 0', 'Stock: false', 'TestBoardBookDiagnostics')


def bank_privacy():
    detect("internal/app/registry", "prepare.go", "i.replayOnly || ", "", "TestRegistryIntent")
    detect("internal/app/registry", "prepare.go", "old, err := prepare(entity, session, key, cmd, true)", "old, err := prepare(entity, session, key, cmd, false)", "TestRegistryIntent")
    detect("internal/adapters/postgres", "ops_registry.go", "if intent.Action() == \"BANK_REVEAL\"", "if intent.Action() == \"REPLAY\"", "TestRegistryReceiptOnly")
    detect("internal/adapters/postgres", "ops_trade_audit.go", "registry.HasLongNumber(x.Reason)", "false", "TestTradeReasonPrivacy")
    detect("internal/app/registry", "validation.go", "!HasLongNumber(v) &&", "", "TestRegistryPrivateText")
    detect("internal/app/registry", "validation.go", " && (original || !HasLongNumber(x.AccountAlias))", "", "TestRegistryPrivateAliases")
    detect("internal/app/registry", "prepare.go", "sanitized = idSeparators.ReplaceAll(sanitized, nil)", "", "TestRegistryPrivateAliases")
    detect("internal/app/registry", "privacy.go", "._:/", ".:/", "TestRegistryPrivateText")
    detect("internal/app/registry", "privacy.go", "._:/", "._/", "TestRegistryPrivateText")
    detect("internal/app/registry", "privacy.go", "._:/", "._:", "TestRegistryPrivateText")
    detect("internal/app/registry", "prepare.go", "validTarget(x, proofText)", "validTarget(x, safeText)", "TestRegistryHistoricalTargetProof")
    detect("internal/app/registry", "validation.go", "validTarget(x, label)", "validTarget(x, proofText)", "TestRegistryHistoricalTargetProof")
    detect("internal/app/registry", "validation.go", "!digits.MatchString(v) && labelText(v)", "labelText(v)", "TestRegistryHistoricalTargetProof")
    detect("internal/app/registry", "privacy.go", "a.Subaccount = hiddenBankAlias", "a.Subaccount = a.Owner", "TestRegistryReadModels")
    detect("internal/adapters/postgres", "ops.go", 'if read == "REGISTRY_READ" || read == "BENEFICIARY_READ"', 'if read == "REGISTRY_READ"', "TestRegistryAuditPrivacy")
    detect("internal/adapters/postgres", "registry_read.go", "x.Name == registry.HiddenName &&", "false &&", "TestRegistryPrivateSearch")


def quote_rejections():
    pg = 'internal/adapters/postgres'
    detect('internal/domain/orders','policy.go','return q.Quantity.Cmp(room) > 0','return q.Quantity.Cmp(room) >= 0','TestQuoteDirectionRoom')
    detect(pg,'desk.go','if task == desk.Quote {','if task != desk.Override {','TestQuoteRejectionCodes')
    detect(pg,'desk.go','if errors.Is(err, ErrCommitUnknown) {','if false && errors.Is(err, ErrCommitUnknown) {','TestDeskAuthority')
    detect(pg,'orders_gate.go','if !r.expired {','if false && !r.expired {','TestQuoteRejectionCodes')
    detect(pg,'orders_gate.go','r.expired = ok && !at.Before(b.ValidUntil)','r.expired = ok && at.After(b.ValidUntil)','TestQuoteRejectionFacts')
    detect(pg,'orders_gate.go','!g.Valuation.Live(g.At)','false','TestQuoteRejectionFacts')
    detect(pg, "decision_slots.go", "turn: semaphore.NewWeighted(1)", "turn: semaphore.NewWeighted(2)", "TestSessionSlots")
    detect(pg, "decision_slots.go", "if slot.users == 0", "if slot.users <= 1", "TestSessionSlots")
    detect(pg, "decision_slots.go", "TradingConnections - 2", "TradingConnections - 1", "TestDecisionSlots")
    detect(pg, "decision_slots.go", "action == identity.Trade || ", "", "TestDecisionSlots")
    detect(pg, "decision_slots.go", "action == identity.Quote || ", "", "TestDecisionSlots")
    detect(pg, "decision_slots.go", "action == identity.Manual", "action == identity.Read", "TestDecisionSlots")
    detect(pg,'orders_gate.go','!c.Valid(g.Controls[symbol].Position.Key, g.At)','!c.Valid(g.Controls[symbol].Position.Key, g.At) && g.marks[symbol].Valid()','TestAllLegControlsBeforePortfolio')
    detect(pg,'ops_trade_audit.go','x.Kind == "REJECT_"+x.Reason','true','TestTradeAuditProjection')
    detect(pg,'ops_trade_audit.go','m.ParentID == x.ResourceID','false','TestTradeAuditProjection')


def dollar_warnings():
    detect('internal/adapters/postgres', 'ops_risk.go', 'amount.ParseSigned(*own, amount.MaxScale)', 'amount.ParseSigned(*r.Balances[0].Net, amount.MaxScale)', 'TestDollarWarnings')
    detect('internal/adapters/postgres', 'ops_risk.go', 'hit = hit || alarm', 'hit = alarm', 'TestDollarWarnings')
    detect('internal/adapters/postgres', 'ops_risk.go', 'if invalid {', 'if invalid && !hit {', 'TestDollarWarnings')
    detect('internal/adapters/postgres', 'ops_risk.go', 'net.Abs().String()', 'net.String()', 'TestDollarWarnings')
    detect('internal/adapters/postgres', 'ops_risk.go', 'Since: r.AsOf, ObservedOnly: true', 'Since: r.AsOf, ObservedOnly: false', 'TestDollarWarnings')
    detect('internal/adapters/postgres', 'ops_risk.go', 'warn("NET", "美元净额超出可表示范围。请核对逐币账本，暂停依赖此读数。")', '', 'TestDollarWarnings')


def deposit_details():
    detect('internal/adapters/postgres', 'ops_settlement.go', 'string(row.Lots)', '""', 'TestOpsDepositPages')
    pg = "internal/adapters/postgres"
    case = "TestOpsDepositProjection"
    for name in ("unblocked", "original"):
        guard = name + ", err := p.Assess(used, unlocked, at)\n\tif err != nil && !errors.Is(err, capacity.ErrFrozen) {\n\t\treturn d"
        detect(pg, "ops_settlement.go", guard, guard.replace("return d", "return nil"), case)
    detect(pg, "ops_settlement.go", "if freezeErr != nil || offsetErr != nil", "if freezeErr != nil && offsetErr != nil", case)
    detect(pg, "ops_settlement.go", "new(offset.String())", "new(frozen.String())", case)


def deposit_opening():
    detect("internal/app/registry", "validation.go", 'Role: "MARGIN", Owner: party', 'Role: "CLIENT", Owner: party', "TestClientDeposit")
    detect("internal/app/registry", "validation.go", 'case "TRADING", "FEE", "EQUITY":', 'case "MARGIN":\n\tcase "TRADING", "FEE", "EQUITY":', "TestClientDeposit")
    detect("internal/app/registry", "validation.go", "entity, d.Role, d.Owner, d.Subaccount", "entity, d.Role, d.Subaccount", "TestClientDeposit")
    detect("internal/adapters/postgres", "client_opening.go", "if !out.Replay {", "if true {", "TestClientOpening")


def order_contention():
    pg = "internal/adapters/postgres"
    detect(pg, "risk.go", "locked == nil || len(b.Legs) == 0", "locked == nil", "TestAnchorOrderRetainsBookLock")
    detect(pg, "risk.go", "locked.lockedBy != f || ", "", "TestOrderPositionIsolation/transaction")
    detect(pg, "risk.go", "locked.Plan.Institution != b.Institution || ", "", "TestOrderPositionIsolation/owner")
    detect(pg, "capacity.go", "g.lockedBy != f || ", "", "TestOrderCreditIsolation")
    detect(pg, "capacity.go", "g.Plan.Institution != owner || ", "", "TestOrderCreditIsolation")
    detect(pg, "capacity.go", "b.State.Used.String(), nil)", '"1000", nil)', "TestOrderUnitAtomic")
    detect(pg, "capacity.go", "row.HoldID != hold.ID", "false", "TestOrderStoredFacts")
    detect(pg, "capacity.go", "b.storedCeiling != b.State.Ceiling.String()", "false", "TestOrderUnitAtomic")
    detect(pg, "orders_place.go", "appended(0, n, err)", "appended(0, max(n, 1), err)", "TestOrderStoredFacts")
    detect(pg, "facts.go", "n != int64(count)", "n > int64(count)", "TestFinancialFacts/short_insert")
    detect("internal/domain/amount", "decimal.go", "fraction <= MaxScale", "fraction <= MaxScale+1", "TestWithinInputBounds")
    detect("internal/domain/amount", "decimal.go", "whole+fraction <= MaxDigits", "whole+fraction <= MaxDigits+1", "TestWithinInputBounds")
    detect("internal/domain/risk", "position.go", "!bounded(l.Quantity) || ", "", "TestLotRemainders")
    detect("internal/domain/risk", "position.go", "strconv.Itoa(i-first+1)", "strconv.Itoa(i-first)", "TestEqualLotRemainders")
    detect(pg, "risk.go", "l.Quantity != lots[i-1].Quantity", "false", "TestStoredLotQuantities")


def position_engine():
    pg = "internal/adapters/postgres"
    detect(pg, "position_lots.go", "result.ID != p.Revision", "result.ID < p.Revision", "TestIncrementalPosition")
    detect(pg, "position_lots.go", "row.FirstImmediate != 0 || ", "", "TestDecisionPositionFields")
    detect(pg, "position_lots.go", "FirstDelayed: lotTime(row.FirstDelayed)", "FirstDelayed: lotTime(row.LastOpened)", "TestDecisionPositionFields")
    path = "internal/domain/risk"
    detect(path, "lot_summary.go", "s.Total != p.Net.Abs() || ", "", "TestLotSummaryEvidence")
    detect(path, "lot_summary.go", "s.Pending = slices.Clone(s.Pending)", "_ = slices.Clone(s.Pending)", "TestLotSummaryDeadlines")
    detect(path, "lot_summary.go", "if at.Before(l.DueAt)", "if !at.After(l.DueAt)", "TestLotSummaryDeadlines")
    detect(path, "lot_summary.go", "due = earlier(due, s.FirstImmediate)", "due = s.FirstImmediate", "TestLotSummaryDeadlines")
    detect(path, "lot_summary.go", "if !due.IsZero() && !at.Before(due)", "if !due.IsZero() && at.After(due)", "TestLotSummaryDeadlines")


def wallet_signin():
    """OC04: who a customer of the wallet is. The rules in SQL need a database."""
    http, auth, password = "internal/adapters/httpapi", "internal/app/walletauth", "internal/adapters/passhash"
    mail, boot, store = "internal/adapters/smtp", "internal/bootstrap", "internal/adapters/postgres"
    detect(http, "wallet_accounts.go", "!ScopeAllows(who.Scope, route)", "false", "TestWalletScopes")
    detect(http, "wallet_accounts.go", "w.ticket(c, route == readRoute)", "w.ticket(c, true)", "TestWalletScopes")
    detect(http, "wallet_accounts.go", "if slices.Contains(openRoutes, route) {", "if slices.Contains(openRoutes, route) || w.calls()[route] == nil {", "TestWalletScopes")
    detect(http, "wallet_accounts.go", "err != nil || route == signOutRoute {", "err != nil {", "TestWalletSession")
    detect(http, "wallet_accounts.go", "; Secure; HttpOnly;", "; Secure;", "TestWalletEntry")
    detect(http, "wallet_accounts.go", "auth.Origin{Address: r.Address,", 'auth.Origin{Address: string(c.GetHeader("X-Lpmm-Client-IP")),', "TestWalletEntry")
    detect(http, "wallet_accounts.go", "RetryAt: instant(refusal.RetryAt), Limit:", "Limit:", "TestWalletRefusals")
    detect(http, "wallet_accounts.go", "	case err != nil:\n		w.refuse(c, r, \"RESULT_UNKNOWN\")", "	case err != nil:\n		w.refuse(c, r, \"UNAVAILABLE\")", "TestWalletRefusals")
    detect(http, "wallet_accounts.go", "len(c.URI().QueryString()) != 0 && routes.Queries[route] == nil || ", "", "TestWalletRefusals")
    detect(http, "wallet_accounts.go", '!c.IsGet() && string(c.Method()) != "DELETE" && !sentJSON(c)', "false", "TestWalletRefusals")
    detect(auth, "service.go", "	if !strong(in.Password, in.Email) {", "	if false {", "TestRegister")
    detect(auth, "service.go", "	defer s.even(ctx, s.Now())\n	if err := s.Store.Admit", "	if err := s.Store.Admit", "TestRegister")
    detect(auth, "service.go", "	defer s.even(ctx, s.Now())\n	refuse", "	refuse", "TestSignIn")
    detect(auth, "service.go", "case !proved:", "case !proved && c.Disabled:", "TestSignIn")
    detect(auth, "service.go", "	case c.Disabled:", "	case false:", "TestSignIn")
    detect(auth, "service.go", '} else if c.Factor.ID != "" {', "} else if false {", "TestSecondFactor")
    detect(auth, "service.go", "		scope = ScopeRecovery", "		scope = ScopeFull", "TestSignIn")
    detect(auth, "service.go", "	if who.Verified {", "	if false {", "TestSendVerification")
    detect(auth, "letters.go", "Recover, SaveRecipient} {", "Recover} {", "TestLetters")
    detect(auth, "letters.go", 'if !strings.HasPrefix(l.Pages[kind.Purpose], "/") {', "if kind == (Kind{}) {", "TestLetters")
    detect(auth, "letters.go", "Template: kind.Template, To: to,", "Template: kind.Template, To: ports.NewSecret(token),", "TestLetters")
    detect(auth, "courier.go", "keep := context.WithoutCancel(ctx)", "keep := ctx", "TestCourierStops")
    detect(auth, "courier.go", 'out = Outcome{Status: "PENDING", Code: "UNKNOWN",', 'out = Outcome{Status: "FAILED", Code: "UNKNOWN",', "TestCourier")
    detect(password, "hasher.go", "make(chan struct{}, running+waiting)", "make(chan struct{}, running+waiting+1)", "TestHasherLimits")
    detect(password, "hasher.go", "== 1 && usable, nil", "== 1 || !usable, nil", "TestHasher")
    detect(mail, "smtp.go", "if err = c.StartTLS(m.tls); err != nil {", "if err = c.StartTLS(m.tls); err != nil && false {", "TestNoPlainText")
    detect(mail, "smtp.go", "MinVersion: tls.VersionTLS12, ServerName: cfg.Host}", "MinVersion: tls.VersionTLS12, ServerName: cfg.Host, InsecureSkipVerify: true}", "TestNoPlainText")
    detect(mail, "smtp.go", "	if err = body.Close(); err != nil {\n		return permanent(err)", "	if err = body.Close(); err != nil {\n		return nil", "TestOutcomes")
    detect(mail, "smtp.go", "_ = conn.SetDeadline(until)", "_ = until", "TestOutcomes")
    detect(boot, "runtime.go", "r.WalletFile != \"\" && r.Action != \"wallet\" && !r.background() && !rekey", "false", "TestWalletFileReachesTheService")
    detect(boot, "wallet.go", "strict.DisallowUnknownFields()", "_ = strict", "TestWalletFile")
    detect(boot, "persistent.go", "		if r.courier != nil {", "		if false {", "TestWalletCourierRuns")
    detect(store, "wallet_auth.go", "{within(64), within(56), within(48)}", "{within(64)}", "TestWalletSubjects")
    detect(store, "wallet_auth.go", '{within(32), "", within(24)}', "{within(32)}", "TestWalletSubjects")
    detect(store, "wallet_auth.go", '"code", sqlState(err)', '"code", err.Error()', "TestWalletFailuresAreLogged")
    detect(http, "wallet_accounts.go", "	if len(found) != 1 {", "	if len(found) == 0 {", "TestWalletDevice")
    detect(auth, "service.go", "	if scope == ScopeFull {", "	if true {", "TestDevices")
    detect(auth, "service.go", "s.Step-s.Now().Sub(from)%s.Step", "s.Step-s.Now().Sub(from)", "TestSteps")
    detect(auth, "service.go", "context.WithTimeout(context.WithoutCancel(ctx), time.Second)", "context.WithTimeout(ctx, time.Second)", "TestRegister")
    detect(auth, "service.go", "context.WithTimeout(context.WithoutCancel(ctx), time.Second)", "context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)", "TestRegister")
    detect(auth, "service.go", "err == ErrUnavailable {", "err != nil {", "TestUnstoredSignIn")
    detect(auth, "service.go", "		err = s.unjudged(ctx, waive, err)\n", "", "TestUnstoredSignIn")
    detect(auth, "service.go", "			return refuse(s.unjudged(ctx, waive, err))\n		}\n	}\n	out := Pass{", "			return refuse(err)\n		}\n	}\n	out := Pass{", "TestSecondFactor")
    detect(auth, "security.go", "	who.Locale = locale\n	return who, nil\n", "	return s.Store.Read(ctx, Entry{}, true)\n", "TestLocale")
    detect(auth, "rules.go", "2*r.Pair.Wide < r.Email && ", "", "TestRules")


def wallet_security():
    """OC04: what a customer has to prove, and what the staff and the owner may do."""
    http, auth = "internal/adapters/httpapi", "internal/app/walletauth"
    boot, store = "internal/bootstrap", "internal/adapters/postgres"
    detect(auth, "security.go", "	if c.Disabled || c.Identity != who.Revision {\n		return excused(", "	if c.Disabled {\n		return excused(", "TestProof")
    detect(auth, "security.go", 'return wrong("BAD_PASSWORD", ErrCredentials)', "return excused(ErrCredentials)", "TestProof")
    detect(auth, "security.go", "if p.fund != nil && c.Fund.Hash != nil {", "if false {", "TestProof")
    detect(auth, "security.go", 'if c.Factor.ID != "" && !p.lost {', "if false {", "TestProof")
    detect(auth, "security.go", "		if same {", "		if same && false {", "TestPasswords")
    detect(auth, "security.go", "[]Credential{c.Fund, c.Credential}", "[]Credential{c.Credential}", "TestPasswords")
    detect(auth, "security.go", "	if !strong(next, c.Email) {", "	if false {", "TestPasswords")
    detect(auth, "security.go", "	if !who.Verified {\n		return Pass{}, ErrUnverified", "	if false {\n		return Pass{}, ErrUnverified", "TestProof")
    detect(auth, "security.go", "	if !who.Verified {\n		return Enrollment{}, ErrUnverified", "	if false {\n		return Enrollment{}, ErrUnverified", "TestEnrolment")
    detect(auth, "security.go", 'c.Pending.ID == "" || c.Pending.ID != id', 'c.Pending.ID == ""', "TestEnrolment")
    detect(auth, "security.go", "	case !s.CooldownUntil.IsZero():", "	case false:", "TestMoney")
    detect(auth, "security.go", "	case !s.Verified:\n", "	case false:\n", "TestMoney")
    detect(auth, "security.go", "	case !s.TwoFactor:\n", "	case false:\n", "TestMoney")
    detect(auth, "totp.go", "[]int64{at, at - 1, at + 1}", "[]int64{at, at - 1, at + 1, at - 2}", "TestTotp")
    detect(auth, "recovery.go", "	case fund && who.Scope != ScopeFull:", "	case false:", "TestRecovery")
    detect(auth, "recovery.go", ', fund == (in.Attachment != ""):', ":", "TestRecovery")
    detect('internal/app/operations', 'recovery.go', 'strings.TrimSpace(c.Reason) != ""', 'c.Reason != ""', 'TestRecoveryDecision')
    detect('internal/app/operations', 'recovery.go', 'utf8.RuneCountInString(c.Reason) <= 500', 'len(c.Reason) <= 500', 'TestRecoveryDecision')
    detect(auth, "recovery.go", "if err != nil || owner.UID != who.UID ||", "if err != nil ||", "TestRecovery")
    detect(auth, "recovery.go", " || owner.Identity != who.Revision {", " {", "TestRecovery")
    detect(auth, "recovery.go", "		if err != nil && err != ErrToken {", "		if err != nil {", "TestRecovery")
    detect(auth, "security.go", "at == ByLink || at == AtChange && c.Fund.Hash != nil\n", "at == ByLink\n", "TestPasswords")
    detect(auth, "security.go", "at == ByLink || at == AtChange && c.Fund.Hash != nil\n", "(at == ByLink || at == AtChange) && c.Fund.Hash != nil\n", "TestPasswords")
    detect(auth, "security.go", "		if counted {\n			return s.unjudged(", "		if false {\n			return s.unjudged(", "TestBusyHasher")
    detect(auth, "security.go", "		counted = false\n", "", "TestBusyHasher")
    detect(auth, "security.go", "s.fresh(ctx, from, in.Next, c, kind, AtChange)", "s.fresh(ctx, from, in.Next, c, kind, noLook)", "TestPasswords")
    detect(auth, "rules.go", "if first && n <= r.Fresh {", "if first {", "TestRules")
    detect(auth, "rules.go", "return min(gap, r.Slow)", "return gap", "TestRules")
    detect(auth, "address.go", "strings.EqualFold(in.Email.Reveal(), who.Email.Reveal())", 'strings.EqualFold(in.Email.Reveal(), "")', "TestAddress")
    detect(auth, "address.go", 'err != nil || change.Status != "COMPLETED"', "err != nil", "TestAddress")
    detect(auth, "service.go", "live.At); c.Step == 0 {", "live.At); false {", "TestSecondFactor")
    detect(auth, "service.go", "s.unjudged(ctx, waive, err))\n		}\n		if err = s.Store.Guess(", "err)\n		}\n		if err = s.Store.Guess(", "TestSecondFactor")
    detect(auth, "service.go", "errors.Join(s.Store.Pardon(ctx, from, live), waive(ctx))", "errors.Join(s.Store.Pardon(ctx, from, live))", "TestSecondFactor")
    detect(auth, "security.go", "	if counted {\n		if err := s.Store.Guess(", "	_, _ = s.Hasher.Hash(ctx, next)\n	if counted {\n		if err := s.Store.Guess(", "TestBusyHasher")
    detect(auth, "security.go", "		return nil, busy(err)\n	}\n	for _, old", "		return nil, err\n	}\n	for _, old", "TestBusyHasher")
    detect(store, "wallet_security.go", "		if renewed.Before(expired) {", "		if false {", "TestWalletForget")
    detect(auth, "courier.go", "err != nil || found == Nothing {", "err != nil || found != Held {", "TestCourierPassesDeadLetters")
    detect(http, "wallet_accounts.go", "	forgotRoute, resetRoute}", "	forgotRoute, resetRoute, confirmChangeRoute}", "TestWalletScopes")
    detect(http, "wallet_security.go", "	w.leave(c)\n	w.know(c, p)\n	return nil, nil", "	w.know(c, p)\n	return nil, nil", "TestWalletSecurityRoutes")
    detect(http, "router.go", "c *app.RequestContext, _ any, _ []byte) {", 'c *app.RequestContext, cause any, _ []byte) {\n	slog.Error("panic", "cause", cause)', "TestWalletLogsNothing")
    detect(boot, "runtime.go", 'r.Operator+r.Reference != "" && !rekey', "false", "TestWalletRekeyCommand")
    detect(boot, "rekey.go", "postgres.ErrRekeyLeft: errRekeyLeft, ", "", "TestWalletRekeyCommand")
    detect(boot, "rekey.go", "postgres.ErrRekeyOther: errRekeyOther, ", "", "TestWalletRekeyCommand")
    detect(http, "wallet_security.go", "ForgotPassword(ctx, from, ports.NewSecret(in.Email), w.device(c))", "ForgotPassword(ctx, from, ports.NewSecret(in.Email), ports.Secret{})", "TestWalletSecurityRoutes")
    detect(store, "wallet_security.go", "s.rules.Guess.Day, walletauth.Day}}", "s.rules.Guess.Day, s.rules.Window}}", "TestWalletEvidence")
    detect(store, "wallet_security.go", 'gone != nil && row.Status != "PENDING"', "gone != nil", "TestWalletAddressChange")
    detect(store, "wallet_security.go", "			locked, err = s.until(ctx, f, locked, s.ahead(c, next))\n", "", "TestWalletEvidence")
    detect(store, "wallet_security.go", "at == walletauth.AtCode && c.Factor.ID != \"\" ||", "at == walletauth.AtCode ||", "TestWalletEvidence")
    detect(store, "wallet_auth.go", "s.giveBack(ctx, f, false, all[:i])", "s.giveBack(ctx, f, false, all[:0])", "TestWalletAdmit")
    detect(store, "wallet_security.go", "	if live != in.Factor {", '	if live != "" && live != in.Factor {', "TestWalletApply")
    detect(store, "wallet_rekey.go", "needed && closed {", "needed && false {", "TestWalletRekey")
    detect(store, "wallet_rekey.go", "if recorded != total {", "if recorded < 0 {", "TestWalletRekey")
    detect(store, "wallet_rekey.go", "behind = behind || u.Due > 0", "behind = false", "TestWalletRekey")
    detect(store, "channel_cases.go", "c.Final != nil && (!row.Final || row.Unbooked)", "c.Final != nil && !row.Final", "TestDepositCases")
    detect(store, "kyc_seals.go", "if version >= v.current {", "if false {", "TestWalletRekeyHalfRows")
    detect(store, "wallet_rekey.go", "min(user.EmailHmacKeyVersion, user.EmailKeyVersion) < target", "user.EmailHmacKeyVersion < target", "TestWalletRekeyHalfRows")
    detect(store, "wallet_rekey.go", "min(c.NewEmailHmacKeyVersion, c.NewEmailKeyVersion) >= target", "c.NewEmailHmacKeyVersion >= target", "TestWalletRekeyHalfRows")
    detect(store, "wallet_auth.go", " || !vault.review.usable()", "", "TestWalletRekeyPapers")
    detect(store, "channel_seals.go", '"counterparty", entity, transfer)', '"counterparty", entity)', "TestWalletRekeyChannels")
    detect(store, "channel_seals.go", 'return kycPlace("channel_cases", column, entity, kind, subject)', 'return kycPlace("channel_cases", column, entity, kind)', "TestWalletRekeyChannels")
    detect(store, "channel_seals.go", 'return kycPlace("channel_cases", column, entity, kind, subject)', 'return kycPlace("channel_cases", column, entity, subject)', "TestWalletRekeyChannels")
    detect(store, "channel_seals.go", 'return kycPlace("channel_cases", column, entity, kind, subject)', 'return kycPlace("channel_cases", entity, kind, subject)', "TestWalletRekeyChannels")
    detect(store, "channel_seals.go", "s.vault.review.again(row.CounterpartyKeyVersion", "s.vault.kyc.again(row.CounterpartyKeyVersion", "TestWalletRekeyChannels")
    detect(store, "channel_seals.go", "missing != nil || !hmac.Equal(caseDigest(", "missing != nil || false && !hmac.Equal(caseDigest(", "TestWalletRekeyChannels")
    detect(store, "channel_seals.go", "	if row.ReplacedCipher != nil {", "	if false {", "TestWalletRekeyChannels")
    detect(store, "facts.go", "if err == nil && locked != ", "if err == nil && false && locked != ", "TestFinancialFacts")
    detect(store, "inbox.go", " || refused.ConstraintName == receiverChanged", "", "TestInboxReceive")


def wallet_kyc():
    """OC05: which answers an application needs, and papers that do not open."""
    store, engine, http = "internal/adapters/postgres", "internal/app/kyc", "internal/adapters/httpapi"
    detect(engine, "draft.go", "\tcase !who.Verified:", "\tcase false:", "TestDraftRefusals")
    detect(engine, "draft.go", "\tcase c.Schema != s.Matrix.Version:", "\tcase false:", "TestDraftRefusals")
    detect(engine, "draft.go", "wrong != nil {", "false {", "TestDraftRefusals")
    detect(engine, "draft.go", "if len(content) > mostContent {", "if false {", "TestDraftRefusals")
    detect(engine, "draft.go", "s.Matrix.Current(Form{Type: r.Type, Fields: in.Fields, Owners: in.Owners})", "Form{Type: r.Type, Fields: in.Fields, Owners: in.Owners}", "TestDraft")
    detect(http, "wallet_accounts.go", "Code: incomplete.Code, Fields: incomplete.Fields}", "Code: incomplete.Code}", "TestWalletDraft")
    detect(http, "wallet_kyc.go", "int32(min(in.SchemaVersion, 1<<31-1))", "int32(in.SchemaVersion)", "TestWalletDraft")
    detect(store, "wallet_kyc.go", "user.Status != \"ACTIVE\" || ", "", "TestWalletSaveDraft")
    detect(store, "wallet_kyc.go", " || user.IdentityRevision != who.Revision:", ":", "TestWalletSaveDraft")
    detect(store, "wallet_kyc.go", "\t\tcase !user.Verified:", "\t\tcase false:", "TestWalletSaveDraft")
    detect(store, "wallet_kyc.go", "if err != nil || busy {", "if err != nil || busy && false {", "TestWalletSaveDraft")
    detect(store, "wallet_kyc.go", "if in.Revision != old.Revision+1 {", "if false {", "TestWalletSaveDraft")
    detect(store, "wallet_kyc.go", "\t\t\tin.ID = old.ApplicationID\n", "\t\t\t_ = old.ApplicationID\n", "TestWalletSaveDraft")
    detect(store, "wallet_kyc.go", "if err == nil && in.Revision == old.Revision {", "if err == nil && in.Revision == -old.Revision {", "TestWalletSaveDraft")
    detect(store, "wallet_kyc.go", "if err == nil && in.Revision == old.Revision {", "if in.Revision == old.Revision {", "TestWalletSaveDraft")
    detect(store, "wallet_kyc.go", "last.Type == in.Type && ", "", "TestWalletSaveDraft")
    detect(store, "wallet_kyc.go", "last.Schema == in.Schema && ", "", "TestWalletSaveDraft")
    detect(store, "wallet_kyc.go", "bytes.Equal(last.Content, in.Content)", "(true || bytes.Equal(last.Content, in.Content))", "TestWalletSaveDraft")
    detect('internal/adapters/postgres', 'ops_recovery.go', 'case at.State != kyc.Passed:', 'case at.State == "":', 'TestOpsRecoveryDecision')
    detect(engine, "matrix.go", "\td.DisallowUnknownFields()\n", "", "TestParseRefuses")
    detect(engine, "matrix.go", "return strict(raw, &n.when)", "return json.Unmarshal(raw, &n.when)", "TestParseRefuses")
    detect(engine, "matrix.go", "return n.always != nil", "return true", "TestParseRefuses")
    detect(engine, "matrix.go", "!m.follows(s, &w.When)", "false", "TestParseRefuses")
    detect(engine, "matrix.go", "if parts++; !m.follows(own.section, c) {", "if parts++; false {", "TestParseRefuses")
    detect(engine, "matrix.go", "r.When != nil && !m.follows(body, r.When) || ", "", "TestParseRefuses")
    detect(engine, "matrix.go", "where.kind(r.Reports) == \"\" && (r.Each != nil || r.Reports != \"owners\")", "where.kind(r.Reports) == \"\" && r.Reports == \"\"", "TestParseRefuses")
    detect(engine, "matrix.go", "a.Slot == \"\" || !m.needed(s, a.Required)", "a.Slot == \"\"", "TestParseRefuses")
    detect(engine, "matrix.go", "!m.needed(s, f.Required) || ", "", "TestParseRefuses")
    detect(engine, "matrix.go", "len(c.Any) > 0 && c.Field == \"\" && c.In == nil && c.AtLeast == \"\" && ", "", "TestParseRefuses")
    detect(engine, "matrix.go", "c.AtLeast == threshold && c.In == nil && name == \"percent\"", "c.In == nil && name == \"percent\"", "TestParseRefuses")
    detect(engine, "matrix.go", "c.AtLeast == threshold && c.In == nil && name == \"percent\"", "c.AtLeast == threshold && c.In == nil", "TestParseRefuses")
    detect(engine, "matrix.go", "name != \"\" && len(c.In) > 0 && ", "name != \"\" && ", "TestParseRefuses")
    detect(engine, "matrix.go", "return !m.valid(m.Types[name], value, \"\")", "return value == \"\"", "TestParseRefuses")
    detect(engine, "matrix.go", " || k.Scale != 0 && (name != \"percent\" || k.Scale != 2)", "", "TestParseRefuses")
    detect(engine, "matrix.go", "k.pattern.MatchString(value) && (k.Values", "(k.Max > 0 || k.pattern.MatchString(value)) && (k.Values", "TestSharedSamples")
    detect(engine, "matrix.go", "return met, !met", "return met, false", "TestSharedSamples")
    detect(engine, "matrix.go", "case c.Any != nil:\n\t\treturn slices.ContainsFunc(", "case c.Any != nil:\n\t\treturn !slices.ContainsFunc(", "TestSharedSamples")
    detect(engine, "matrix.go", ">= m.hundredths(m.OwnershipThreshold)", "> m.hundredths(m.OwnershipThreshold)", "TestSharedSamples")
    detect(engine, "matrix.go", "(part + \"00\")[:2]", "part", "TestSharedSamples")
    detect(engine, "matrix.go", "r.None != nil && met(r.None):", "false:", "TestSharedSamples")
    detect(engine, "matrix.go", "case r.AtLeastOne != nil && !met(r.AtLeastOne), ", "case ", "TestSharedSamples")
    detect(engine, "matrix.go", "never && n > 0 || n > 1", "never && n > 0", "TestSharedSamples")
    detect(engine, "matrix.go", "d == (Document{a.Slot, owner})", "d.Slot == a.Slot", "TestSharedSamples")
    detect(engine, "matrix.go", " && f.Otherwise == \"\"", "", "TestSharedSamples")
    detect(engine, "matrix.go", "(k.NotAfter == \"\" || value <= today)", "(k.NotAfter == \"\" || value < today)", "TestSharedSamples")
    detect(engine, "matrix.go", "now.UTC().Format", "now.Format", "TestSharedSamples")
    detect(engine, "matrix.go", "utf8.RuneCountInString(value) <= k.Max", "len(value) <= k.Max", "TestSharedSamples")
    detect(engine, "matrix.go", "if seen[o.ID] || !m.ids.MatchString(o.ID) {", "if seen[o.ID] {", "TestSharedSamples")
    detect(engine, "matrix.go", "len(f.Owners) > own.Max || ", "", "TestSharedSamples")
    detect(engine, "matrix.go", "\tif len(s.keep(values)) != len(values) {", "\tif false {", "TestSharedSamples")
    detect(engine, "matrix.go", "k.Algorithm != \"\" && algorithms[k.Algorithm] == nil || ", "", "TestParseRefuses")
    detect(engine, "matrix.go", "kept[i] = Owner{o.ID, own.keep(o.Fields)}", "kept[i] = Owner{o.ID, o.Fields}\n		_ = own", "TestCurrent")
    detect(engine, "algorithms.go", "== v[17]", "!= 0", "TestSharedSamples")
    detect(engine, "algorithms.go", "area < \"900\"", "area <= \"900\"", "TestSharedSamples")
    detect(engine, "algorithms.go", "return err == nil", "return err == nil || true", "TestSharedSamples")
    detect(store, "kyc_seals.go", "		if done {", "		if done || true {", "TestWalletRekeyPapers")
    detect(store, "kyc_seals.go", "	if err != nil {\n		return nil, nil, false\n	}\n", "	_ = err\n", "TestWalletRekeyPapers")
    detect(store, "wallet_auth.go", " || !vault.kyc.usable()", "", "TestWalletRekeyPapers")


def wallet_submit():
    """OC05: what a submitted version consists of, and who gets which answer."""
    store, engine, http = "internal/adapters/postgres", "internal/app/kyc", "internal/adapters/httpapi"
    detect(engine, "submit.go", "if r.Schema != s.Matrix.Version {", "if false {", "TestSubmitRefusals")
    detect(engine, "submit.go", 'case "REJECTED":', 'case "HARMFUL":', "TestSubmitRefusals")
    detect(engine, "submit.go", "if waiting != nil {", "if false {", "TestSubmitRefusals")
    detect(engine, "submit.go", "harmful...)); wrong != nil {", "harmful...)); wrong != nil && waiting == nil {", "TestSubmitRefusals")
    detect(engine, "submit.go", "s.Matrix.Check(d.Form, s.Now())", "s.Matrix.Check(d.Form, s.Now().AddDate(0, 0, 1))", "TestSubmitRefusals")
    detect(engine, "submit.go", 'if o.Fields["ownership"] == "true" {', "if true {", "TestSubmit")
    detect(engine, "submit.go", 'Controls: o.Fields["control"] == "true"', 'Controls: o.Fields["principal"] == "true"', "TestSubmit")
    detect(engine, "submit.go", "string(sealable(d.Form))", "string(sealable(Form{Fields: d.Form.Fields}))", "TestSubmit")
    detect(engine, "submit.go", "parts = append(parts, p.ID, ", "parts = append(parts, ", "TestSubmit")
    detect(engine, "submit.go", "p.Slot, p.Owner, p.MediaType, p.SHA256)", "p.Slot, p.MediaType, p.SHA256)", "TestSubmit")
    detect(engine, "submit.go", "p.MediaType, p.SHA256)", "p.MediaType)", "TestSubmit")
    detect(engine, "submit.go", "\"APPROVED\", at.Reached[k.passed]", "\"APPROVED\", at.Reached[at.Status]", "TestReadProgress")
    detect(engine, "submit.go", 'here.next == "REJECTED" {', 'here.next != "" {', "TestReadProgress")
    detect(engine, "submit.go", "	if !ok {", "	if false && !ok {", "TestReadProgress")
    detect(engine, "submit.go", "at.Again && here.next == \"REJECTED\"", "at.Again", "TestReadProgress")
    detect(engine, "submit.go", "at.Again && here.next == \"REJECTED\"", "here.next == \"REJECTED\"", "TestReadProgress")
    detect(engine, "submit.go", "i == here.passed && passed {", "i == here.passed && passed && false {", "TestReadProgress")
    detect(engine, "submit.go", "Banking: s.Banking}", "Banking: true}", "TestReadProgress")
    detect(engine, "papers.go", "Refusal{Code: Shut}", "Refusal{Code: Unavailable}", "TestExpects")
    detect(http, "wallet_kyc.go", "CanResubmit: p.Again, BankingOpen: p.Banking", "CanResubmit: p.Banking, BankingOpen: p.Again", "TestWalletSubmit")
    detect(store, "wallet_submit.go", "Again: !busy", "Again: !busy || true", "TestWalletStanding")
    detect(http, "wallet_kyc.go", "RejectionReason: known(p.Reason)", "RejectionReason: nil", "TestWalletSubmit")
    detect(http, "wallet_kyc.go", 'if text == "" {', "if false {", "TestWalletSubmit")
    detect(store, "wallet_submit.go", 'user.Status != "ACTIVE" || ', "", "TestWalletSubmit")
    detect(store, "wallet_submit.go", " || user.IdentityRevision != who.Revision {", " {", "TestWalletSubmit")
    detect(store, "wallet_submit.go", "row.ApplicationID != in.ID || ", "", "TestWalletSubmit")
    detect(store, "wallet_submit.go", " || row.DraftRevision != in.Revision {", " {", "TestWalletSubmit")
    detect(store, "wallet_submit.go", "if !user.Verified {", "if false {", "TestWalletSubmit")
    detect(store, "wallet_submit.go", "	first := false\n", "	first := true\n", "TestWalletSubmit")
    detect(store, "wallet_auth.go", "		*first = before\n", "		_ = before\n", "TestWalletSubmit")
    detect(http, "wallet_accounts.go", "var numbered = []string{submitRoute, addPayeeRoute", "var numbered = []string{progressRoute, addPayeeRoute", "TestWalletSameNumberWhileFrozen")
    detect(http, "wallet_accounts.go", "errors.Is(err, auth.ErrUnavailable) && slices.Contains(numbered, route) {", "errors.Is(err, auth.ErrUnavailable) {", "TestWalletSameNumberWhileFrozen")
    detect(store, "wallet_submit.go", "if first = errors.Is(err, pgx.ErrNoRows); !first {", "if !errors.Is(err, pgx.ErrNoRows) {", "TestWalletSubmit")
    detect(store, "wallet_submit.go", "if err != nil || busy {", "if err != nil || busy && false {", "TestWalletSubmit")
    detect(store, "wallet_submit.go", " || err == nil && draft.ApplicationID != in.ID {", " {", "TestWalletSubmit")
    detect(store, "wallet_submit.go", "if draft.Revision != in.Revision {", "if draft.Revision < in.Revision {", "TestWalletSubmit")
    detect(store, "wallet_submit.go", "wrong = refused", "_ = refused", "TestWalletSubmit")
    detect(store, "wallet_submit.go", "last.Version+1, ", "1+0*last.Version, ", "TestWalletSubmit")
    detect(store, "wallet_submit.go", ' && strings.HasPrefix(r.ToStatus, "REJECTED_")', ' && strings.HasPrefix(r.ToStatus, "")', "TestWalletStanding")
    detect(store, "wallet_submit.go", "!before {", "!before || true {", "TestWalletStanding")


def kyc_review():
    """OC06: which decision applies, what an answer of the provider means, and who may report it."""
    store, engine, ports = "internal/adapters/postgres", "internal/app/kyc", "internal/ports/kyc"
    detect(engine, "review.go", "o.Code == \"\" && o.Action == Approve", "o.Code == \"\"", "TestOrders")
    detect(engine, "review.go", " && (o.Action == Reject || o.Reason == \"\")", "", "TestOrders")
    detect(engine, "review.go", "(o.Action == Reject) == (strings.TrimSpace(o.Reason) != \"\") && ", "", "TestOrders")
    detect(engine, 'review.go', '{"by", staff.MatchString(o.By)}', '{"by", true}', 'TestOrders')
    detect(engine, "review.go", "{\"reference\", number.MatchString(o.Reference)}", "{\"reference\", true}", "TestOrders")
    detect(engine, "review.go", "Closed, Opened: Closed,", "Closed, Opened: Closed, Active: Closed,", "TestActions")
    detect(engine, "review.go", "Suspend: {Active: Suspended,", "Suspend: {Active: Suspended, Suspended: Active,", "TestActions")
    detect(engine, "review.go", "\treturn texts[\"\"]", "\treturn reason", "TestDeclined")
    detect(engine, "steps.go", "(c.Environment == \"sandbox\" || c.Environment == \"production\")", "c.Environment != \"\"", "TestChannel")
    detect(engine, "steps.go", "wrong = wrong || !sent || !named", "wrong = wrong || !named", "TestSettle")
    detect(engine, "steps.go", "wrong = wrong || sent || r.Reference != \"\" || r.Code != \"\"", "wrong = wrong || r.Reference != \"\" || r.Code != \"\"", "TestSettle")
    detect(engine, "steps.go", "[]string{NotFound, NotSubmitted, Lost, Divergent}", "[]string{NotFound, NotSubmitted, Divergent}", "TestSettle")
    detect(engine, "steps.go", "if at.Reference != \"\" && reference != at.Reference {", "if false {", "TestSettle")
    detect(engine, "steps.go", "(at.Heard || at.Since < settled)", "(at.Heard || at.Since < 0)", "TestSettle")
    # A message during a search neither takes the search away nor is it forgotten.
    detect(engine, "steps.go", "(at.Heard || at.Since < settled)", "at.Since < settled", "TestSettle")
    detect(engine, "steps.go", "if at.Heard && plan.Status == \"UNKNOWN\" {", "if false {", "TestSettle")
    detect(engine, "steps.go", "if at.Heard && plan.Status == \"UNKNOWN\" {", "if plan.Status == \"UNKNOWN\" {", "TestSettle")
    detect(engine, "steps.go", "max(inbox.Gap-at.Asked, time.Microsecond)", "time.Microsecond", "TestSettle")
    detect(engine, "steps.go", "max(inbox.Gap-at.Asked, time.Microsecond)", "inbox.Gap - at.Asked", "TestSettle")
    detect(engine, "steps.go", "case search && reference != \"\":", "case search && false:", "TestSettle")
    detect(engine, "steps.go", "r.Answer != Refused && plan.Code", "plan.Code", "TestSettle")
    detect(engine, "steps.go", "plan.Code != Lost && ", "", "TestSettle")
    detect(engine, "steps.go", " && plan.Code != Lost && plan.Code != Divergent; {", " && plan.Code != Lost; {", "TestSettle")
    # A store that is away costs no attempt, and a review at another level never goes again.
    detect(engine, "steps.go", "case goes && r.Answer == Halted:", "case goes && r.Answer == Halted && at.Tries < again.Limit:", "TestSettle")
    detect(engine, "steps.go", "\tcase r.Answer == Mismatched:\n\t\tplan = Plan{Status: \"FAILED\", Code: Divergent}\n", "", "TestSettle")
    detect(engine, "steps.go", "at.Tries < again.Limit", "at.Tries <= again.Limit", "TestSettle")
    detect(engine, "steps.go", "\tif at.Code == Divergent {", "\tif false {", "TestSettle")
    detect(ports, "provider.go", " || s == RejectedFinal", "", "TestSubmissionShape")
    detect(store, "wallet_review.go", "if at.Revision != in.Revision {", "if false {", "TestWalletReviewApplication")
    detect(store, "wallet_auth.go", "errors.Is(err, ErrCommitUnknown) || !*first {", "errors.Is(err, ErrCommitUnknown) {", "TestWalletReviewAgain")
    detect(store, "wallet_review.go", "	first := false\n", "	first := true\n", "TestWalletReviewApplication")
    detect(store, 'wallet_review.go', 'if err != nil || was != nil {', 'if err != nil || was != nil && false {', 'TestWalletReviewAgain')
    detect(store, 'wallet_review.go', '"kyc_review_request", "kyc_paired', '"kyc_review_once", "kyc_paired', 'TestWalletReviewApplication')
    detect(store, "wallet_review.go", "(!at.RefusalFinal || at.Released)", "!at.RefusalFinal", "TestWalletReviewApplication")
    detect(store, "wallet_review.go", "(!at.RefusalFinal || at.Released)", "at.Released", "TestWalletReviewApplication")
    detect(store, "wallet_review.go", "if err != nil || open {", "if err != nil || open && false {", "TestWalletReviewApplication")
    detect(store, "wallet_review.go", "if step.ErrorCode == kyc.Lost {", "if false {", "TestWalletReviewApplication")
    detect(store, "wallet_review.go", "step.Status != \"FAILED\" || ", "", "TestWalletReviewApplication")
    detect(store, "wallet_review.go", " || step.ErrorCode == kyc.Divergent", "", "TestWalletReviewApplication")
    detect(store, 'wallet_review.go', '*was != in {', 'was.RequestID != in.RequestID {', 'TestWalletReviewAgain')
    detect(store, 'wallet_review.go', 'if in.Action.From(old.FromStatus) != old.ToStatus {', 'if false {', 'TestWalletReviewAgain')
    detect(store, "kyc_seals.go", "e.CustomerReason, e.RequestID, e.Reference)", "e.CustomerReason, e.RequestID)", "TestWalletNoteSeals")
    detect(store, "kyc_seals.go", "e.ApplicationID, e.Version, e.Revision, e.Actor", "e.ApplicationID, e.Version, e.Actor", "TestWalletNoteSeals")
    detect(store, "kyc_channel.go", "if auth == nil || !channel.Valid() {", "if auth == nil {", "TestKycChannelSetup")
    # What the provider speaks of is looked up before it goes again, and a search without an end is reported.
    detect(store, "kyc_channel.go", 'if row.Status != "PENDING" || row.Heard {', 'if row.Status != "PENDING" {', "TestKycTake")
    detect(store, "kyc_channel.go", "\tif endless {\n", "\tif endless && false {\n", "TestKycTake")
    detect(engine, "steps.go", "search > MostSearches && ", "", "TestEndless")
    detect(engine, "steps.go", " && search%MostSearches == 1 }", " }", "TestEndless")
    detect(store, "kyc_channel.go", "return at, at.LeaseOwner == job.Owner && ", "return at, ", "TestKycSettle")
    detect(store, "kyc_channel.go", "number = at.Searches", "number = at.Attempts", "TestKycSettle")
    detect(store, "kyc_channel.go", "number == job.Attempt && ", "number >= job.Attempt && ", "TestKycSettle")
    detect(store, "kyc_channel.go", "\t\tif over {\n", "\t\tif false {\n", "TestKycSettle")
    detect(store, "wallet_review.go", "\t\tif action == kyc.Resume {", "\t\tif false {", "TestWalletReviewPairs")
    detect(store, "kyc_channel.go", "at.Provider.String == c.channel.Provider && ", "", "TestKycSettle")
    detect(store, "kyc_channel.go", "int(at.Attempts - at.Forgiven)", "int(at.Attempts)", "TestKycSettle")
    detect(store, "kyc_channel.go", "over = plan.Status == \"FAILED\" && !plan.Resend", "over = false", "TestKycSettle")
    detect(store, "kyc_channel.go", " && at.ExternalReference != \"\" && at.ExternalReference != reference {", " && at.ExternalReference == \"?\" {", "TestKycRenew")
    detect(store, "kyc_channel.go", "waits := at.Status == kyc.PendingVendor && step.ErrorCode", "waits := step.ErrorCode", "TestKycLearn")
    detect(store, "kyc_channel.go", "case at.Status == kyc.PendingVendor && step.ErrorCode != kyc.Divergent:", "case at.Status != \"\" && step.ErrorCode != kyc.Divergent:", "TestKycStall")
    detect(store, "kyc_channel.go", "case at.Status == kyc.PendingVendor && step.ErrorCode != kyc.Divergent:", "case at.Status == kyc.PendingVendor:", "TestKycStall")
    # Only an answer at the level of the request is one, and nobody has to hear the same twice.
    detect(store, "kyc_channel.go", "if d.Level != job.Level {", "if false {", "TestKycLearn")
    detect(store, "kyc_channel.go", "if d.Level != job.Level {", "if d.Level != c.channel.Level {", "TestKycLearn")
    detect(store, "kyc_channel.go", "result, wait, news = \"\", kyc.Pace(step.Now.Time.Sub(step.SentAt.Time)), n == 1", "result, wait, news = \"\", kyc.Pace(step.Now.Time.Sub(step.SentAt.Time)), n >= 0", "TestKycStall")
    detect(store, "kyc_channel.go", "result, news = lookupMismatch, step.ErrorCode != kyc.Divergent", "result, news = lookupMismatch, true", "TestKycStall")
    detect(store, "kyc_channel.go", "job.Task != kyc.Poll || code == kyc.Divergent || ", "job.Task != kyc.Poll || ", "TestKycStall")
    detect(store, "kyc_channel.go", "level != \"\" && level != known.Level {", "level != \"\" && level != known.Level && false {", "TestKycListener")
    detect(store, "kyc_channel.go", "if step.ErrorCode != \"\" && step.ErrorCode != kyc.Divergent {", "if false {", "TestKycLearn")
    detect(store, "kyc_channel.go", "\t\t\t\tat.Forgiven++\n", "", "TestKycSettle")
    detect(store, "kyc_channel.go", "hidden = plan.Code == kyc.Hidden && at.ErrorCode != kyc.Hidden", "hidden = plan.Code == kyc.Hidden", "TestKycSettle")
    detect(store, "kyc_channel.go", "\t\tif r.Answer == kyc.Mismatched {\n\t\t\twhy = r.Code\n\t\t}\n", "", "TestKycSettle")
    detect(store, "kyc_channel.go", " && step.ErrorCode != kyc.Divergent && known", " && known", "TestKycLearn")
    detect(store, "kyc_channel.go", " && known.Disposition != inbox.Divergent\n", "\n", "TestKycLearn")
    detect(store, "kyc_channel.go", "step.Status == \"DONE\" && c.has(step)", "c.has(step)", "TestKycLearn")
    detect(store, "kyc_channel.go", "step.Status == \"DONE\" && c.has(step) && ", "step.Status == \"DONE\" && ", "TestKycLearn")
    detect(store, "kyc_channel.go", "if done && plan.Wait > 0 {", "if done {", "TestKycSettle")
    detect(store, "kyc_channel.go", "result = lookupDivergent //", "result = lookupFinal //", "TestKycQuestionEnds")
    detect(store, "kyc_channel.go", "\t\tcase waits:\n", "\t\tdefault:\n", "TestKycQuestionEnds")
    detect(store, "kyc_channel.go", "if e.Key.Provider != c.channel.Provider {", "if false {", "TestKycListener")
    detect(store, "kyc_channel.go", "if !known.Open {\n\t\treturn inbox.Ended, x.fail(err)", "if !known.Open {\n\t\treturn inbox.Recorded, x.fail(err)", "TestKycListener")
    detect(store, "kyc_channel.go", "\tif change.Disposition != inbox.Divergent {", "\tif change.Disposition == inbox.Unchanged {", "TestKycHeard")
    # A process that has lost its question leaves nothing of the answer.
    detect(store, "lookups.go", "if err == nil && n != 1 {", "if err == nil && n != 1 && false {", "TestKycLearn")
    detect(store, "lookups.go", "err = withdrawn{walletauth.ErrConflict}", "err = walletauth.ErrConflict", "TestKycLearn")
    detect(store, "lookups.go", "\t\terr = inbox.ErrTaken\n", "\t\terr = nil\n", "TestInboxNextQuestion")
    detect(store, "lookups.go", "if id.LineIndex > math.MaxInt32 {", "if id.LineIndex > math.MaxUint32-1 {", "TestInboxQuestions")
    detect(store, "lookups.go", "text(ports.TransactionID(id.Network, id.ExternalTxID))", "text(id.ExternalTxID)", "TestInboxQuestions")
    detect(store, "lookups.go", "{Recorded: q.Recorded, CaseIds: cases,", "{Recorded: true, CaseIds: cases,", "TestInboxQuestions")
    detect(store, "lookups.go", "Triggers: int32(min(len(cases), 1))", "Triggers: 0*int32(min(len(cases), 1))", "TestInboxQuestions")
    detect(store, "lookups.go", "Missed: end.Missed, Returned: end.Returned,", "Missed: true, Returned: end.Returned,", "TestInboxQuestions")
    detect(store, "lookups.go", "|| lease <= 0 {", "{", "TestInboxNextQuestion")
    detect(store, "lookups.go", "return n == 1, x.fail(err)", "return n >= 0, x.fail(err)", "TestInboxQuestions")
    detect(store, "lookups.go", "return x.fail(x.guard(ctx, x.entity, name))", "return x.guard(ctx, x.entity, name)", "TestInboxQuestions")
    detect(store, "kyc_channel.go", "int64(d.Version) != job.Version || ", "", "TestKycLearn")
    detect(store, "kyc_channel.go", " && step.ExternalReference == job.Reference, err", ", err", "TestKycLearn")
    detect(store, "kyc_channel.go", "\tif err != nil || id == \"\" {", "\tif err != nil && false || id == \"?\" {", "TestKycHeard")


def wallet_papers():
    """OC05: attachments, their store and scanner, and who may send how many."""
    store, engine, http, boot = "internal/adapters/postgres", "internal/app/kyc", "internal/adapters/httpapi", "internal/bootstrap"
    bucket, scanner = "internal/adapters/s3store", "internal/adapters/clamd"
    detect(http, "wallet_papers.go", " || s.by[customer] == 1", "", "TestWalletUploadShares")
    detect(http, "wallet_papers.go", "Prefix(64)", "Prefix(128)", "TestSource")
    detect(http, "wallet_papers.go", "|| len(values) != 1 || values[0] == \"\":", "|| values[0] == \"\":", "TestWalletUpload")
    detect(http, "wallet_papers.go", "!slices.Contains(names, name) || ", "!slices.Contains(names, name) && false || ", "TestWalletUpload")
    detect(http, "wallet_papers.go", 'case name == "ownerId":', "case true:", "TestWalletUpload")
    detect(http, "wallet_papers.go", "Proof: route == uploadProofRoute", "Proof: false", "TestWalletUpload")
    detect(http, "wallet_papers.go", "w.Applications.Expects(who, in); err != nil {", "w.Applications.Expects(who, in); false {", "TestWalletUpload")
    detect(http, "wallet_papers.go", "case size > limit:", "case size > limit && false:", "TestWalletChunkedUpload")
    detect(engine, "papers.go", "case !known || !m.ids.MatchString(in.ID):", "case !known:", "TestExpects")
    detect(engine, "papers.go", "case !known || !m.ids", "case known && !known || !m.ids", "TestExpects")
    detect(engine, "papers.go", " && in.Owner == \"\"\n", "\n", "TestExpects")
    detect(engine, "papers.go", " && m.ids.MatchString(in.Owner)", "", "TestExpects")
    detect(engine, "papers.go", "case !slices.Contains(m.Upload.MediaTypes, in.MediaType):", "case false:", "TestExpects")
    detect(engine, "papers.go", "case !in.Proof && !who.Verified:", "case !who.Verified:", "TestExpects")
    detect(engine, "papers.go", "case !in.Proof && !who.Verified:", "case false:", "TestExpects")
    detect(engine, "papers.go", "case s.Files == nil:", "case false:", "TestExpects")
    detect(engine, "papers.go", "[]byte(starts[in.MediaType])", "nil", "TestUploadRefusals")
    detect(engine, "papers.go", "len(in.Body) > s.Matrix.Upload.MaxBytes", "len(in.Body) > 2*s.Matrix.Upload.MaxBytes", "TestUploadRefusals")
    detect(engine, "papers.go", "err != nil || found {", "err != nil || found && false {", "TestUploadRefusals")
    detect(engine, "papers.go", "Object: rand.Text()", "Object: p.ID", "TestUpload")
    detect(engine, "papers.go", "terms = Terms{Most: mostProofs}", "terms = Terms{Most: mostPapers}", "TestTerms")
    detect(engine, "papers.go", "own.Attachments.has(d.Slot) && slices", "own.Attachments.has(d.Slot) || slices", "TestTerms")
    detect(engine, "papers.go", "entity, uid, p.ID, p.Slot", "entity, p.ID, p.Slot", "TestUpload")
    detect(engine, "papers.go", "p.MediaType, p.SHA256)", "p.MediaType)", "TestUpload")
    detect(engine, "papers.go", "aead.Seal(plain[:0], nil", "aead.Seal(nil, nil", "TestSealInPlace")
    detect(engine, "papers.go", "m.Upload.MaxBytes > 0 && ", "", "TestParseRefuses")
    detect(engine, "papers.go", "starts[name] == \"\"", "name == \"\"", "TestParseRefuses")
    detect(engine, "checker.go", "if !report.Clean {", "if false {", "TestCheck")
    detect(engine, "checker.go", "docstore.Clean, h.Object, sealed)", "docstore.Clean, h.Object, plain)", "TestCheck")
    detect(engine, "checker.go", "err != nil || !decided {", "err != nil || !decided && false {", "TestCheckRepeats")
    detect(engine, "checker.go", "return stored(c.Files.Delete(ctx, docstore.Quarantine, h.Object))", "return nil", "TestCheck")
    detect(engine, "checker.go", "case errors.Is(err, scan.ErrUndecided), errors.Is(err, errDamaged):", "case errors.Is(err, scan.ErrUndecided):", "TestNoVerdict")
    detect(engine, "checker.go", "case errors.Is(err, errStore):", "case false:", "TestStoreTrouble")
    detect(engine, "checker.go", "most = mostAway", "most = mostTries", "TestStoreTrouble")
    detect(engine, "checker.go", "			lost = 0\n			continue", "			continue", "TestStoreTrouble")
    detect(engine, "checker.go", "if lost == mostLost {", "if false {", "TestStoreTrouble")
    detect(engine, "checker.go", "			l.from = next\n", "", "TestStoreTrouble")
    detect(engine, "checker.go", "if whole {", "if whole || true {", "TestStoreTrouble")
    detect(engine, "checker.go", "case ctx.Err() != nil:", "case false:", "TestStoreTrouble")
    detect(engine, "checker.go", "firstRetry << tries", "firstRetry", "TestNoVerdict")
    detect(engine, "checker.go", "if c.Now().Before(last.until) {", "if false {", "TestNoVerdict")
    detect(engine, "checker.go", "h.Object, docstore.Quarantine, docstore.Clean)", "h.Object, docstore.Quarantine)", "TestClear")
    detect(engine, "checker.go", "if len(orphans) > mostOrphans {", "if false {", "TestSweepStops")
    detect(engine, "checker.go", "now.Add(-orphanAge)", "now", "TestSweep")
    detect(engine, "checker.go", " && docstore.Check(area, e.Name) == nil", "", "TestSweep")
    detect(engine, "checker.go", "slices.Contains(needed, name)", "slices.Contains(needed, \"\")", "TestSweep")
    detect(engine, "checker.go", "now.Before(c.nextSweep)", "false", "TestSweep")
    detect(engine, "checker.go", "	c.nextSweep = now.Add(mostRest)\n", "", "TestSweep")
    detect(engine, "checker.go", "stored(c.discard(ctx, h.ID, lost.area))", "c.discard(ctx, h.ID, lost.area)", "TestSweepTrouble")
    detect(engine, "checker.go", "c.walk(ctx, lost.line,", "c.walk(ctx, &line{},", "TestSweepTrouble")
    detect(engine, "checker.go", "min(2*rest, mostRest)", "2 * rest", "TestRun")
    detect(store, "wallet_papers.go", " || user.IdentityRevision != who.Revision:", ":", "TestWalletAdmitPaper")
    detect(store, "wallet_papers.go", "row.Detached || old != in {", "old != in {", "TestWalletAdmitPaper")
    detect(store, "wallet_papers.go", "row.Detached || old != in {", "row.Detached {", "TestWalletAdmitPaper")
    detect(store, "wallet_papers.go", "if !verified {", "if false {", "TestWalletAdmitPaper")
    detect(store, "wallet_papers.go", "err != nil || terms.Fits(draft) {", "err != nil || terms.Fits(draft) || true {", "TestWalletAdmitPaper")
    detect(store, "wallet_papers.go", "err != nil || found || refusal != granted {", "err != nil || found && false || refusal != granted {", "TestWalletAddPaper")
    detect(store, "wallet_papers.go", "if err = s.takeBack(ctx, f, who.UID, in.Document); err != nil {", "if false {", "TestWalletAddPaper")
    detect(store, "wallet_papers.go", " || err == nil && row.Slot == \"recoveryIdentity\"", "", "TestWalletDropPaper")
    detect(boot, "runtime.go", "!customers.fits(r.Action)", "false", "TestWalletDocumentsProcess")
    detect(boot, "runtime.go", "return err // It names", "return errConfig // It names", "TestWalletDocumentsProcess")
    detect(boot, "rekey.go", "readWallet(r.WalletFile, r.WalletOrigin)\n\tif err != nil {\n\t\treturn err\n", "readWallet(r.WalletFile, r.WalletOrigin)\n\tif err != nil {\n\t\treturn errConfig\n", "TestWalletRekeyCommand")
    detect(boot, "runtime.go", "r.Action != \"wallet\" && !r.background() && !rekey", "r.Action != \"wallet\" && r.Action != walletChannels && !rekey", "TestWalletDocumentsProcess")
    detect(bucket, "sign.go", "escape(req.URL.Path, true)", "req.URL.Path", "TestSignatureOfAWS")
    detect(bucket, "sign.go", "req.Header.Set(hashed, digest(body))", "req.Header.Set(hashed, digest(nil))", "TestSignatureOfAWS")
    detect(bucket, "store.go", "cfg.Endpoint != \"https://\"+u.Host", "false", "TestConfig")
    detect(bucket, "store.go", "if len(out) > most {", "if false {", "TestRefusals")
    detect(bucket, "store.go", "case code != http.StatusOK && code != http.StatusNoContent:", "case false:", "TestRefusals")
    detect(bucket, "store.go", "!found || name <= after {", "!found {", "TestRefusals")
    detect(bucket, "store.go", "return ports.ErrUnknown\n", "return err\n", "TestSilence")
    detect(bucket, "store.go", "!errors.Is(err, docstore.ErrMissing) {", "err != nil {", "TestRefusals")
    detect(scanner, "clamd.go", "err != nil || !s.fresh(engine) {", "err != nil {", "TestNoVerdict")
    detect(scanner, "clamd.go", "		entered = true\n", "", "TestNoVerdict")
    detect(scanner, "clamd.go", "case verdict == \"stream: OK\" &&", "case strings.HasSuffix(verdict, \"OK\") &&", "TestNoVerdict")
    detect(scanner, "clamd.go", "&& whole:", "&& (whole || true):", "TestHalfRead")
    detect(scanner, "clamd.go", "bad && strings.HasPrefix(found, \"stream: \")", "bad", "TestNoVerdict")
    detect(scanner, "clamd.go", "age < oldest+zones", "age < 2*oldest+zones", "TestNoVerdict")
    detect(scanner, "clamd.go", "age > -zones && ", "", "TestNoVerdict")
    detect(scanner, "clamd.go", "if filepath.IsAbs(cfg.Address) {\n\t\tif len(cfg.Authorities) > 0 {", "if filepath.IsAbs(cfg.Address) {\n\t\tif false {", "TestConfig")


def wallet_codec():
    wire = "internal/adapters/wire"
    detect(wire, "wallet.go", "amount.Parse(s, b.scale(r, keys, descriptor))", "amount.Parse(s, amount.MaxScale+0*b.scale(r, keys, descriptor))", "TestWalletScale")
    detect(wire, "wallet.go", "err == nil && wallet.object(keys, descriptor)", "(err == nil || true) && wallet.object(keys, descriptor)", "TestWalletDuplicates")
    detect(wire, "wallet.go", "return ok && b.object(nested, field.Message())", "return ok || b.object(nested, field.Message())", "TestWalletNested")
    # One witness per operator of the shared rule table and per new boundary.
    for old, new, case in (
        ("return known && value == status", "return known || value == status", "R1_提现展示与明细不一致"),
        ("total.Cmp(bound) <= 0", "total.Cmp(bound) <= 1", "R2_已付超过净额"),
        ("total.Cmp(bound) <= 0", "total.Cmp(bound) < 0", "R2_状态_COMPLETED"),
        ("total.Cmp(bound) == 0", "total.Cmp(bound) <= 0", "R2_部分退回三项之和不足"),
        ("present && found && value == other", "present && found && (value == other || true)", "R2_交易费用币种不符"),
        ("range terms {", "range terms[:1] {", "R2_部分到账余额退回"),
        ("len(items) > b.pageSize", "len(items) > 4*b.pageSize", "分页_交易超过上限"),
        ("(number.Sign() > 0) == c.Positive", "(number.Sign() > 0) == c.Positive || !c.Positive", "R2_PENDING_REVIEW_不得已付"),
        ("return holds(c.Iff[0]) == holds(c.Iff[1])", "return holds(c.Iff[0]) == holds(c.Iff[1]) || true", "R10_试算缺费用承担"),
        ("return fails(*c.If) || holds(*c.Then)", "return fails(*c.If) || holds(*c.Then) || true", "R6_缺新侧确认不得完成"),
        ("return !b.holds(rule, keys, descriptor)", "return !b.holds(rule, keys, descriptor) && false", "R5_保存缺名称"),
        ("b.typed.MatchString(s) && ", "", "B_标签含双向控制符"),
        ("!b.typedBlank.MatchString(s) && ", "", "B_户名只有零宽字符"),
        (" && !b.deny[r.Format].MatchString(s)", "", "B_标签含裸域名"),
        ("!b.deny[r.Format]", '!b.deny["label"]', "B_裸域名户名放行"),
        (' && (network != "ERC20" || address.Valid("USDT", "ETHEREUM", s, ""))', ' && (network != "ERC20" || address.Valid("USDT", "ETHEREUM", s, "") || true)', "B_ERC20_全小写"),
        ("^[A-Z0-9]{4,34}$", "^[A-Za-z0-9]{4,34}$", "B_未规范化的账号含小写字母"),
        ("return !b.holds(*c.Every, nested, of)", "return !b.holds(*c.Every, nested, of) && false", "C_列表项带_deletedAt"),
        ("^[0-9a-f]{32}$", "^[0-9a-f-]+$", "兑换_条件版本看得出是第几版"),
        ("^[0-9a-f]{32}$", "^[0-9a-fA-F]{32}$", "兑换_条件版本用大写"),
        ("return len(seen) == len(items)", "return len(seen) == len(items) || true", "兑换_条件里买入_USDT_出现两次"),
        ("integer.MatchString(n.String())", "(integer.MatchString(n.String()) || true)", "R12_整数字面量_1.0"),
        ("strings.IndexByte(s, '@') <= 64", "strings.IndexByte(s, '@') <= 65", "R16_邮箱_本地部分_65"),
        ("len(body) <= wallet.limit(descriptor.Name())", "len(body) <= 4*wallet.limit(descriptor.Name())", "R9_其他消息仍是默认上限"),
        ("return slices.Contains(b.recovery, s)\n", "return slices.Contains(b.recovery, s) || slices.Contains(b.kycSlots, s)\n", "R4_恢复端点用开户槽"),
    ):
        detect(wire, "wallet.go", old, new, "TestWalletSharedContract/" + case)
    for old, new, case in (
        ("norm.NFC.String(sent)", "norm.NFKC.String(sent)", "TestWalletTargets/全角字母不变"),
        ('return sent + "XXX"', "return sent", "TestWalletTargets/八位_SWIFT_比较时补足"),
        ("return strings.ToLower(sent)", "return sent", "TestWalletTargets/ERC20_去掉粘贴带来的换行，比较时转小写"),
        ("append([]string{use, rail, number, code}, names...)", "append([]string{use, rail, number, code}, names[:0]...)", "TestWalletTargetIdentity"),
        ('return target("octoport-destination/v1", bank, chain)', 'return target("octoport-destination/v1", bank, chain, bank.GetHolderName())', "TestWalletTargetIdentity"),
        ('"octoport-destination/v1"', '"octoport-target/v1"', "TestWalletTargetIdentity"),
        ('code = targetKey("swift", bank.GetSwiftCode())', "code = bank.GetSwiftCode()", "TestWalletTargetIdentity"),
        ("	default:\n		return ports.Secret{}, ErrWalletMessage\n", "", "TestWalletTargetIdentity"),
    ):
        detect(wire, "target.go", old, new, case)
    detect(wire, "wallet.go", "[A-Z][A-Za-z0-9_+-]{0,31}(/", "[A-Za-z][A-Za-z0-9_+-]{0,31}(/", "TestWalletSharedContract/历史_导出时区写法不对_5")
    detect(wire, "wallet.go", "[A-Za-z0-9_+-]{1,31}){1,2})$", "[A-Za-z0-9_+-]{1,31}){0,2})$", "TestWalletSharedContract/历史_导出时区写法不对_1")
    detect(wire, "wallet.go", "export.Bytes, export.AtOnce, ", "export.Bytes, ", "TestWalletTableLoading")
    detect(wire, "wallet.go", "return ok && bounded && total.Cmp(bound) == 0", "return ok && (!bounded || total.Cmp(bound) == 0)", "TestWalletAbsentOperand")


# OC03: channel ports, inbox and simulators. Each entry is one plausible way
# to lose money or to trust an unauthenticated event.
def wallet_channels():
    for case in [
        ("internal/ports", "webhook.go", "!hmac.Equal([]byte(key.Sign(p)), []byte(p.Signature))", "false", "TestWebhookSignature"),
        ("internal/ports", "webhook.go", "field(string(p.RawBody))", "field(fmt.Sprint(len(p.RawBody)))", "TestWebhookSignature"),
        ("internal/ports", "webhook.go", "len(p.Headers) != len(v.cfg.Headers)", "false", "TestWebhookSignature"),
        ("internal/ports", "webhook.go", "len(p.RawBody) > MaxWebhookBody", "len(p.RawBody) >= MaxWebhookBody", "TestWebhookSignature"),
        ("internal/ports", "webhook.go", "age >= v.cfg.MaxAge", "age > v.cfg.MaxAge", "TestWebhookWindow"),
        ("internal/ports", "webhook.go", "age < -v.cfg.MaxSkew", "age <= -v.cfg.MaxSkew", "TestWebhookWindow"),
        ("internal/ports", "webhook.go", "|| age < -v.cfg.MaxSkew", "", "TestWebhookWindow"),
        ("internal/ports", "webhook.go", "!now.Before(key.NotAfter)", "now.After(key.NotAfter)", "TestWebhookKeyRotation"),
        ("internal/ports", "webhook.go", "now.Before(key.NotBefore) ||", "", "TestWebhookKeyRotation"),
        ("internal/ports", "value.go", 'fmt.Errorf("%w: no record found", ErrUnknown)', 'errors.New("no record found")', "TestOpenOutcomesAreUnknown"),
        ("internal/ports", "value.go", 'fmt.Errorf("%w: provider error", ErrUnknown)', 'errors.New("provider error")', "TestOpenOutcomesAreUnknown"),
        ("internal/ports", "payout.go", "return o.Settled.Sign() == 0 && o.Failed == o.Requested.Value", "return o.Failed.Sign() > 0", "TestPayoutObservationAmounts"),
        ("internal/ports", "value.go", '"%d:%s", len(part), part', '"%s", part', "TestCanonicalText"),
        ("internal/ports", "statement.go", "fmt.Sprint(id.LineIndex)", "fmt.Sprint(id.LineIndex * 0)", "TestTransferIdentity"),
        ("internal/ports", "value.go", "return slog.StringValue(hidden)", "return slog.AnyValue(struct{}{})", "TestSecretsStayHidden"),
        ("internal/ports", "value.go", 'return []byte(`"` + hidden + `"`), nil', "return []byte(`{}`), nil", "TestSecretsStayHidden"),
        ("internal/ports", "value.go", '&& strings.Trim(text, "\\x00") != ""', "", "TestWebhookConfiguration"),
        ("internal/ports", "value.go", "len(text) >= sha256.Size", "len(text) >= 0", "TestWebhookConfiguration"),
        ("internal/ports", "webhook.go", "!k.NotAfter.After(k.NotBefore)", "k.NotAfter.Before(k.NotBefore)", "TestWebhookConfiguration"),
        ("internal/ports", "webhook.go", "|| slices.Contains(cfg.Headers[:i], name)", "|| i < 0", "TestWebhookConfiguration"),
        ("internal/ports/fiatrail", "provider.go", "r.AccountNumber.Reveal(), r.RoutingNumber", "r.RoutingNumber", "TestWireTarget"),
        ("internal/ports/custody", "provider.go", "ports.Canonical(r.Network, r.Address)", "ports.Canonical(r.Network)", "TestChainRequests"),
        ("internal/ports/kyc", "provider.go", "parts = append(parts, name, m[name].Reveal())", "parts = append(parts, name)", "TestSubmissionCanonical"),
        ("internal/ports/simkit", "core.go", "if reply.lost() {", "if false {", "TestScriptedReplies"),
        ("internal/ports/simkit", "treasury.go", "if old := t.payouts[in.PayoutID]; old != nil {", "if old := t.payouts[in.PayoutID]; old != nil && old.intent != in {", "TestPayoutOnce"),
        ("internal/ports/simkit", "treasury.go", "return ports.UnknownPayout(in.PayoutID), err", "return ports.PayoutObservation{PayoutID: in.PayoutID, Outcome: ports.FailedUnpaid}, err", "TestPayoutOnce"),
        ("internal/ports/simkit", "treasury.go", "return ports.UnknownPayout(id), err", "return ports.PayoutObservation{PayoutID: id, Outcome: ports.FailedUnpaid}, err", "TestEmptyQueryIsUnknown"),
        ("internal/ports/simkit", "treasury.go", "if t.payouts[in.PayoutID] != nil {\n\t\t\t\treturn ports.ErrConflict", "if t.payouts[in.PayoutID] != nil {\n\t\t\t\treturn ports.ErrInvalid", "TestMalformedRetryConflicts"),
        ("internal/ports/simkit", "treasury.go", "exact(exact(b.Posted.Sub(b.InTransit)).Sub(b.Frozen))", "exact(b.Posted.Sub(b.InTransit))", "TestFrozenFunds"),
        ("internal/ports/simkit", "hooks.go", "return Frame{Delivery: d}, ports.ErrMalformed", "return Frame{}, ports.ErrMalformed", "TestSignedButMalformed"),
        ("internal/ports/simkit", "treasury.go", "pool.InTransit = exact(pool.InTransit.Add(in.Amount))", "", "TestAuthoritativeFailures"),
        ("internal/ports/simkit", "treasury.go", "|| total.Cmp(p.seen.Settled) > 0", "", "TestBankReturn"),
        ("internal/ports/simkit", "treasury.go", "p.returned = total", "p.returned, p.seen.Outcome = total, ports.FailedUnpaid", "TestBankReturn"),
        ("internal/ports/simkit", "treasury.go", "if at < t.cuts[i].end {", "if at < 0 {", "TestStatementCut"),
        ("internal/app/inbox/inboxmem", "store.go", "old.Event.Digest != e.Digest", "false", "TestStore"),
        ("internal/app/inbox/inboxmem", "store.go", "m.conflicts[e.Key]++", "", "TestStore"),
        ("internal/app/inbox/inboxmem", "store.go", "if r.State == inbox.Processed {", "if false {", "TestStore"),
        ("internal/app/inbox", "event.go", 'return kind + ":" + provider + ":" + id', 'return kind + ":" + id', "TestSubjects"),
        ("internal/app/inbox", "event.go", 'subject("account", provider, a.VendorRef)', 'subject("account", provider, a.VendorRef+":"+a.CustomerRef)', "TestSubjects"),
        ("internal/app/inbox", "service.go", "|| !from.valid()", "", "TestApplyRefusesUnknownOrigin"),
        ("internal/app/inbox", "service.go", "if e.Kind != ports.EventUnreadable {", "if true {", "TestUnreadableEvent"),
        # A message only causes a question, whatever it is about.
        ("internal/app/inbox", "service.go", "return s.listener.hear(ctx, tx, e)", "return s.merger.Apply(ctx, tx, Source{Query, e.Key.EventID}, e.Evidence)", "TestReplayAndConflict"),
        ("internal/app/inbox", "fact.go", "case Request, Response, Query, Statement:", "case Request, Response, Webhook, Query, Statement:", "TestApplyRefusesUnknownOrigin"),
        ("internal/app/inbox", "lookup.go", "if !wanted || !named {", "if !wanted || !named && false {", "TestStrangers"),
        ("internal/app/inbox", "lookup.go", 'if lock == "" {', "if false {", "TestStrangers"),
        ("internal/app/inbox", "lookup.go", "if standing == Stranger {", "if false {", "TestStrangers"),
        ("internal/app/inbox", "lookup.go", "if standing == Ended {", "if false {", "TestStrangers"),
        ("internal/app/inbox", "service.go", ", Unasked: NeedsPerson}", "}", "TestStrangers"),
        ("internal/app/inbox", "lookup.go", "ask.Recorded = standing == Recorded", "ask.Recorded = true", "TestStrangers"),
        ("internal/app/inbox", "lookup.go", "if !noted {", "if !noted && false {", "TestStrangers"),
        # A movement is asked for by the whole of its identity, in this environment.
        ("internal/app/inbox", "lookup.go", "q.Kind, q.Transfer = ports.EventTransfer, id", "q.Transfer = id", "TestMovementsAreAskedInFull"),
        ("internal/app/inbox", "lookup.go", " || e.Kind == ports.EventScreening {", " {", "TestMovementsAreAskedInFull"),
        ("internal/app/inbox", "lookup.go", "named && err == nil && id.Env", "named && (err == nil || true) && id.Env", "TestMovementsAreAskedInFull"),
        ("internal/app/inbox", "lookup.go", "id.Env == l.Environment && ", "", "TestMovementsAreAskedInFull"),
        ("internal/app/inbox", "lookup.go", "id.Valid() && ", "", "TestMovementsAreAskedInFull"),
        ("internal/app/inbox", "lookup.go", "id.Valid() && id.Key() == number", "id.Valid()", "TestMovementsAreAskedInFull"),
        # What the tables cannot hold is no line, and never keeps those after it waiting.
        ("internal/ports", "statement.go", "{id.Env, id.ProviderAccount, id.Asset, id.Network}, func", "{id.Env, id.Asset, id.Network}, func", "TestTransferIdentity"),
        ("internal/ports", "statement.go", "{id.Env, id.ProviderAccount, id.Asset, id.Network}, func", "{id.ProviderAccount}, func", "TestTransferIdentity"),
        ("internal/ports", "statement.go", "numbered.MatchString(id.ExternalTxID) &&", 'id.ExternalTxID != "" &&', "TestTransferIdentity"),
        ("internal/ports", "statement.go", "numbered  = regexp.MustCompile(`^[!-~]([ -~]{0,254}[!-~])?$`)", "numbered  = named", "TestTransferIdentity"),
        ("internal/ports", "statement.go", " && id.LineIndex <= math.MaxInt32", " && id.LineIndex <= math.MaxUint32", "TestTransferIdentity"),
        ("internal/ports", "statement.go", "t.ID.Valid() && t.moves() &&", "t.ID.Valid() &&", "TestTransferIdentity"),
        ("internal/ports", "statement.go", "{t.PayoutID, t.Destination}, func", "{t.PayoutID}, func", "TestTransferIdentity"),
        ("internal/ports", "statement.go", "{t.PayoutID, t.Destination}, func", "{t.Destination}, func", "TestTransferIdentity"),
        ("internal/ports", "statement.go", "contracts.MatchString(t.Contract) && ", "", "TestTransferIdentity"),
        ("internal/ports", "statement.go", "len(t.Counterparty.Reveal()) <= longest && ", "", "TestTransferIdentity"),
        ("internal/ports", "statement.go", " && utf8.ValidString(t.Counterparty.Reveal())", " && (utf8.ValidString(t.Counterparty.Reveal()) || true)", "TestTransferIdentity"),
        # Only what nobody here has a record of is given up, after the configured number.
        ("internal/app/deposits", "patience.go", "case q.Recorded:\n", "case false:\n", "TestPatience"),
        ("internal/app/deposits", "patience.go", "int(q.Misses)+1 >= p.pace.Limit", "int(q.Misses)+1 > p.pace.Limit", "TestPatience"),
        ("internal/app/deposits", "patience.go", "int(q.Misses)+1 >= p.pace.Limit", "int(q.Attempt) >= p.pace.Limit", "TestPatience"),
        ("internal/app/deposits", "patience.go", "found == Missing && p.spent(q)", "found == Missing", "TestAnswer"),
        ("internal/app/deposits", "patience.go", "case found == Missing && last:", "case found == Missing:", "TestPatience"),
        ("internal/app/deposits", "patience.go", "case found == Pending && last:", "case last:", "TestPatience"),
        ("internal/app/deposits", "patience.go", "return Mismatch, 0", "return Final, 0", "TestPatience"),
        ("internal/app/deposits", "patience.go", "if !pace.Valid() {", "if pace.Limit < 0 {", "TestPatienceNeedsALimit"),
        # Money becomes that of a customer only if nothing is missing and nothing speaks
        # against it, and what is no money of a customer is written down as such.
        ("internal/app/deposits", 'decide.go', 'out.receiver = append(out.receiver, notActive)', '_ = notActive', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', 'payer != "" && d.Holder', 'd.Holder', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', 'case risk == ports.RiskClear && !d.RisksDiffer:', 'case risk == ports.RiskClear:', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', 'if d.RisksDiffer {', 'if false {', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', 'if d.ReportsDiffer {', 'if false {', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', 'if !final || seen == nil {\n\t\t\tif at', 'if !final {\n\t\t\tif at', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', 'if !final || seen == nil {\n\t\t\treturn', 'if !final {\n\t\t\treturn', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', 'now.risk == Passed && (d.Asset', 'now.risk != HighRisk && (d.Asset', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', '|| now.name == Matched)', '|| now.name != Mismatched)', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', 'Reasons: reasons, Booked', 'Reasons: reasons[:1], Booked', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', 'if d.Risk == "" && now.risk != "" {', 'if now.risk != "" {', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', 'slices.DeleteFunc(now.reasons, func(r string) bool { return slices.Contains(d.Reasons, r) })', 'now.reasons', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', 'return screened || d.Risk != ""', 'return true', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', 'case d.RiskConfirmed || !d.RisksDiffer && (', 'case !d.RisksDiffer && (', 'TestJudge'),
        ("internal/app/deposits", 'decide.go', '(d.RiskReported || risk == ports.RiskHigh)', '(risk == ports.RiskHigh)', 'TestJudge'),
        ("internal/app/deposits", 'cases.go', 'if kind == screeningDiffers || kind == badLine {', 'if kind != fakeToken {', 'TestContradiction'),
        ("internal/app/deposits", 'cases.go', 'if kind == badLine {', 'if kind != fakeToken {', 'TestContradiction'),
        ("internal/app/deposits", 'rules.go', 'if room <= 0 {', 'if room < 0 {', 'TestRules'),
        ("internal/app/deposits", 'rules.go', 'if known.Asked || known.Listed && !known.Done {', 'if known.Listed && !known.Done {', 'TestRules'),
        ("internal/app/deposits", 'rules.go', 'if known.Asked || known.Listed && !known.Done {', 'if known.Asked || known.Listed {', 'TestRules'),
        ("internal/app/deposits", 'rules.go', ' || !known.Registered {', ' {', 'TestRules'),
        ("internal/app/deposits", 'rules.go', '!place.Ours && place.Account == ""', 'place.Account == ""', 'TestRules'),
        ("internal/app/deposits", 'service.go', 'if t.ID.Env != at.Environment || t.ID.ProviderAccount != at.Number {', 'if false {', 'TestLineRefused'),
        ("internal/app/deposits", 'service.go', 's.run(ctx, false, q.Provider, from,', 's.run(ctx, true, q.Provider, from,', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'found, kind = Foreign, mismatchedAnswer', 'found, kind = Pending, mismatchedAnswer', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'if t.ID.Key() != q.Reference {', 'if false {', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'q.Recorded = q.Recorded || r.ours', '_ = r.ours', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'if coins[network] == "" || contract == "" {', 'if coins[network] == "" || contract == "-" {', 'TestNew'),
        ("internal/app/deposits", 'service.go', 'r.news = append(r.news, inbox.Incident{Kind: kind, Subject: subject, Source: r.from})', 'r.alarm(context.Background(), inbox.Incident{Kind: kind, Subject: subject, Source: r.from})', 'TestLine'),
        ("internal/app/deposits", 'route.go', 'if known.Other != "" {', 'if false {', 'TestLine'),
        ("internal/app/deposits", 'route.go', 'if !known.Registered {', 'if false {', 'TestLineRefused'),
        ("internal/app/deposits", 'route.go', 't.Status != ports.Booked || t.Confirmations < rule.Required', 't.Status != ports.Booked', 'TestLine'),
        ("internal/app/deposits", 'route.go', 'if rule.Version == 0 {', 'if false {', 'TestLine'),
        ("internal/app/deposits", 'route.go', 'if divergent = found == inbox.Divergent; divergent {', 'if divergent = found == ""; divergent {', 'TestContradiction'),
        ("internal/app/deposits", 'route.go', 'case t.Kind == ports.Payout && t.PayoutID == "" || at.Ours:', 'case t.Kind == ports.Payout || at.Ours:', 'TestLine'),
        ("internal/app/deposits", 'route.go', 'native := t.Contract == "" && coins[t.ID.Network] == t.ID.Asset', 'native := t.Contract == "" && coins[t.ID.Network] != ""', 'TestLine'),
        ("internal/app/deposits", 'route.go', 'case coins[t.ID.Network] == t.ID.Asset:', 'case coins[t.ID.Network] != "":', 'TestLine'),
        ("internal/app/deposits", 'route.go', 'if t.ID.Asset != "USDT" || address', 'if address', 'TestLine'),
        ("internal/app/deposits", 'route.go', 'address.Spelling(t.ID.Network, t.Contract) !=', 't.Contract !=', 'TestLine'),
        ("internal/app/deposits", 'route.go', 'case !at.Ours && !native:', 'case !at.Ours:', 'TestLine'),
        # What is no money of a customer has no amount before it is final.
        ("internal/app/deposits", 'route.go', 'return at, Pending, final, nil\n}', 'return at, Pending, final || true, nil\n}', 'TestLine'),
        ("internal/app/deposits", 'route.go', 'return at, Pending, final, nil\n\t}', 'return at, Pending, final || true, nil\n\t}', 'TestLine'),
        ("internal/app/deposits", 'route.go', 'case final && at.Ours && at.Receiver == "":', 'case false:', 'TestLine'),
        ("internal/app/deposits", 'route.go', '!r.ours || known.Asked {', '!r.ours {', 'TestLine'),
        # The provider takes back what it has called final, or calls money risky in a
        # report that nobody has adopted.
        ("internal/app/deposits", 'route.go', 'back := final && seen == nil &&', 'back := false && final && seen == nil &&', 'TestAnswer'),
        ("internal/app/deposits", 'route.go', 'seen == nil && !divergent && r.from.Channel == inbox.Query', 'seen == nil && r.from.Channel == inbox.Query', 'TestAnswer'),
        ("internal/app/deposits", 'route.go', '!divergent && r.from.Channel == inbox.Query', '!divergent', 'TestAnswer'),
        ("internal/app/deposits", 'route.go', 'if err == nil && news && t.Risk == ports.RiskHigh {', 'if err == nil && false && news {', 'TestContradiction'),
        ("internal/app/deposits", 'route.go', 'if err == nil && news && t.Risk == ports.RiskHigh {', 'if err == nil && news {', 'TestContradiction'),
        ("internal/app/deposits", 'route.go', 'if err == nil && news && t.Risk == ports.RiskHigh {', 'if err == nil && (news || true) && t.Risk == ports.RiskHigh {', 'TestContradiction'),
        ("internal/app/deposits", 'route.go', 'if err == nil && at.Ours {', 'if err == nil && at.Ours && false {', 'TestLine'),
        # Money of another environment never gets in.
        ("internal/app/deposits", 'service.go', 'if at.Environment != s.env {\n\t\treturn inbox.ErrInvalid\n\t}\n\tif', 'if false {\n\t\treturn inbox.ErrInvalid\n\t}\n\tif', 'TestLineRefused'),
        ("internal/app/deposits", 'service.go', 'if at.Environment != s.env {\n\t\treturn inbox.ErrInvalid\n\t}\n\treturn', 'if false {\n\t\treturn inbox.ErrInvalid\n\t}\n\treturn', 'TestLineRefused'),
        ("internal/app/deposits", 'service.go', 'if q.Environment != s.env {', 'if false {', 'TestLineRefused'),
        ("internal/app/deposits", 'service.go', 'if store == nil || env == "" ||', 'if store == nil ||', 'TestNew'),
        ("internal/app/deposits", 'execute.go', 'if c.Environment != s.env {', 'if false {', 'TestExecute'),
        ("internal/app/deposits", 'review.go', 'if at.Environment != s.env {', 'if false {', 'TestReviews'),
        ("internal/app/deposits", 'register.go', 'if env != s.env || ', 'if ', 'TestRegistry'),
        # A provider that does not answer says nothing, and somebody hears of it. Another
        # look that finds nothing goes back to the people.
        ("internal/app/deposits", 'service.go', 'return errors.Join(failure, err)', 'return err', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'Missed: found != Unreachable && !r.ours}', 'Missed: !r.ours}', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'q, found, err := q, Unreachable, error(nil)', 'q, found, err := q, Missing, error(nil)', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'if opened {\n\t\t\tend.Returned = append(end.Returned, id)', 'if opened {\n\t\t\t_ = append(end.Returned, id)', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', '_, _, err = r.tx.File(ctx, c)', '_ = r.tx.File', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'r.tell(CaseReturned, c.Kind+"/"+c.Subject)', '_ = CaseReturned', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'r.tell(CaseWaiting, c.Kind+"/"+c.Subject)', '_, _ = CaseWaiting, c', 'TestRemind'),
        ("internal/app/deposits", 'route.go', 'if d.Status == Reversed && seen != nil {', 'if d.Status == Reversed {', 'TestLine'),
        ("internal/app/deposits", 'route.go', 'return d, d.settled(steps, risk != ports.Unscreened), nil', 'return d, true, nil', 'TestLine'),
        ("internal/app/deposits", 'cases.go', 'known.Adopted || ', '', 'TestReplacement'),
        ("internal/app/deposits", 'cases.go', 'case name == "amount" && known.Status != Hold:', 'case name == "amount":', 'TestReplacement'),
        ("internal/app/deposits", 'cases.go', '[]Status{Observed, Confirming, KYTPending, Hold}', '[]Status{Observed, Confirming, KYTPending, Hold, Available}', 'TestReplacement'),
        ("internal/app/deposits", 'cases.go', 'default:\n\t\t\treturn out, ErrRefused', 'default:\n\t\t\tcontinue', 'TestReplacement'),
        ("internal/app/deposits", 'cases.go', 'if !changed {', 'if !changed && false {', 'TestReplacement'),
        ("internal/app/deposits", 'cases.go', 'case name == "deducted" && known.Deposit == "":', 'case name == "deducted":', 'TestReplacement'),
        ("internal/app/deposits", 'cases.go', 'out.Deducted, was[name] = &less, known.Deducted.String()', 'out.Deducted = &less', 'TestReplacement'),
        ("internal/app/deposits", 'cases.go', '"amount": known.Amount.String()', '"amount": out.Amount.String()', 'TestReplacement'),
        ("internal/app/deposits", 'cases.go', 'return out, c.Transfer != "" && json', 'return out, json', 'TestCaseMovement'),
        ("internal/app/deposits", 'cases.go', 'if kind == mismatchedAnswer {', 'if false {', 'TestCaseMovement'),
        ("internal/app/deposits", 'decide.go', 'if !final || seen == nil {\n\t\t\treturn', 'if seen == nil {\n\t\t\treturn', 'TestJudge'),
        ("internal/app/deposits", 'review.go', 'term <= 0', 'term < 0', 'TestNewReviews'),
        ("internal/app/deposits", 'review.go', 'if r.Request == d.Request && r.Decision == d {', 'if r.Request == d.Request {', 'TestReviews'),
        ("internal/app/deposits", 'review.go', 'if at.Status != CaseOpen {', 'if false {', 'TestReviews'),
        ("internal/app/deposits", 'review.go', '!slices.Contains(c.choices(), d.Choice) || ', '', 'TestReviews'),
        ("internal/app/deposits", 'review.go', ' || d.Movement.Env != c.Environment || d.Movement.ProviderAccount != c.Number', '', 'TestReviews'),
        ("internal/app/deposits", 'review.go', 'named != (d.Movement != (ports.TransferID{}))', 'false', 'TestReviews'),
        ("internal/app/deposits", 'review.go', 'case at.Now.By == by:', 'case false:', 'TestReviews'),
        ("internal/app/deposits", 'review.go', 'case !bytes.Equal(at.Digest, digest(at.facts())):', 'case bytes.Equal(at.Digest, nil):', 'TestReviews'),
        ("internal/app/deposits", 'review.go', 'fmt.Sprint(r.Basis, r.Reports)', 'fmt.Sprint(r.Basis)', 'TestReviews'),
        # Nothing would end the deposit if the first report were kept too early.
        ("internal/app/deposits", 'review.go', '} else if err == nil && !known.Final {', '} else if err == nil && false {', 'TestReviews'),
        # A decision that keeps failing is taken back by two people.
        ("internal/app/deposits", 'review.go', 'if at.Attempts == 0 {', 'if at.Attempts < 0 {', 'TestReviews'),
        ("internal/app/deposits", 'review.go', ' || at.Now.Recall != "" {', ' {', 'TestReviews'),
        ("internal/app/deposits", 'review.go', 'case at.Now.RecalledBy == by:', 'case false:', 'TestReviews'),
        ("internal/app/deposits", 'review.go', 'case at.Status != CaseApproved || at.Now.Recall != recall:', 'case at.Status != CaseApproved:', 'TestReviews'),
        ("internal/app/deposits", 'review.go', 'if r.Recall == request && r.Request == proposal && r.RecalledBy == by && r.RecallReason == reason {', 'if r.Recall == request {', 'TestReviews'),
        ("internal/app/deposits", 'review.go', 'case at.Status != CaseProposed || at.Now.Request != proposal:', 'case at.Status != CaseProposed:', 'TestReviews'),
        ("internal/app/deposits", 'review.go', 'if r.Approval == request && r.Request == proposal && r.ApprovedBy == by {', 'if r.Approval == request {', 'TestReviews'),
        ("internal/app/deposits", 'review.go', 'return append(slices.Clone(r.Before), r.Now)', 'return []Round{r.Now}', 'TestReviews'),
        # Two people register an account, a place or a policy, and nothing else than what
        # the first one has proposed.
        ("internal/app/deposits", 'register.go', 'case to == CaseApproved && known.By == by:', 'case false:', 'TestRegistryDecisions'),
        ("internal/app/deposits", 'register.go', 'case known.Decision == request:', 'case false:', 'TestRegistryDecisions'),
        ("internal/app/deposits", 'register.go', 'case known.Status != CaseProposed:', 'case false:', 'TestRegistryDecisions'),
        ("internal/app/deposits", 'register.go', 'known.DecidedBy == by && known.Reason == reason; {', 'known.DecidedBy == by; {', 'TestRegistryDecisions'),
        ("internal/app/deposits", 'register.go', 'range opened {', 'range opened[:0] {', 'TestRegistryDecisions'),
        ("internal/app/deposits", 'register.go', 'if fresh {', 'if true || fresh {', 'TestRegistryDecisions'),
        ("internal/app/deposits", 'register.go', 'address.Spelling(r.Network, r.Location)', 'address.Spelling("", r.Location)', 'TestRegistry'),
        ("internal/app/deposits", 'register.go', 'err != nil || !same || known.Kind != kind', 'err != nil || !same && same || known.Kind != kind', 'TestRegistry'),
        ("internal/app/deposits", 'register.go', ' || known.By != by {', ' {', 'TestRegistry'),
        ("internal/app/deposits", 'register.go', 'content["ended_receiver_id"] = receiver', '_ = receiver', 'TestRegistry'),
        ("internal/app/deposits", 'execute.go', 'r.Status == CaseApproved && r.Due', 'r.Status == CaseApproved', 'TestExecute'),
        ("internal/app/deposits", 'execute.go', 'r.Status == CaseApproved && r.Due', 'r.Due', 'TestExecute'),
        ("internal/app/deposits", 'execute.go', 'if errors.Is(err, ErrSealed) {', 'if false && errors.Is(err, ErrSealed) {', 'TestExecute'),
        ("internal/app/deposits", 'execute.go', 'if !bytes.Equal(at.Digest, digest(at.facts())) {', 'if bytes.Equal(at.Digest, nil) {', 'TestExecute'),
        ("internal/app/deposits", 'execute.go', 'r.tx.Postpone(ctx, id, r.patience.pace.Delay(at.Attempts+1))', 'r.tx.Postpone(ctx, id, 0)', 'TestExecute'),
        ("internal/app/deposits", 'execute.go', 'if at.Overdue {', 'if false {', 'TestExecute'),
        ("internal/app/deposits", 'execute.go', 'r.tell(CaseReturned, c.Kind+"/"+c.Subject)', '_ = CaseReturned', 'TestExecute'),
        ("internal/app/deposits", 'execute.go', 'was, seen = next.Was, at.Final', 'seen = at.Final', 'TestExecute'),
        ("internal/app/deposits", 'execute.go', 'err := s.run(ctx, true,', 'err := s.run(ctx, false,', 'TestExecute'),
        ("internal/app/deposits", 'cases.go', 'return about.Lock()', 'return about.Key()', 'TestExecute'),
        ("internal/app/deposits", 'execute.go', 'r.question(about, known.Listed), 0, id)', 'r.question(about, true), 0, id)', 'TestExecute'),
        ("internal/app/deposits", 'execute.go', 'r.question(about, known.Listed), 0, id)', 'r.question(about, known.Listed), 0)', 'TestExecute'),
        ("internal/app/deposits", 'execute.go', 'if next.Amount.Sign() > 0 && record.Deposit != "" {', 'if record.Deposit != "" {', 'TestExecute'),
        ("internal/app/deposits", 'execute.go', 'if next.Amount.Sign() > 0 && record.Deposit != "" {', 'if next.Amount.Sign() > 0 {', 'TestExecute'),
        ("internal/app/deposits", 'route.go', 'if id != 0 {', 'if false {', 'TestExecute'),
        ("internal/app/deposits", 'route.go', 'if err == nil {\n\t\t\terr = r.aside(ctx, t, id)', 'if err == nil {\n\t\t\t_ = r.aside', 'TestContradiction'),
        ("internal/app/deposits", 'route.go', 'return Settled, r.respelled(ctx, known.Other, t)', '_, err := r.about(ctx, secondSpelling, known.Other, t, nil)\n\t\treturn Settled, err', 'TestSpelledTwice'),
        ("internal/app/deposits", 'route.go', '_, _, err = r.decide(ctx, listed, false, ports.Unscreened, nil)', '_ = listed', 'TestSpelledTwice'),
        ("internal/app/deposits", 'route.go', 't.ID.Network = "USD_SWIFT"', 't.ID.Network = "USD_ABA"', 'TestSpelledTwice'),
        ("internal/app/deposits", 'route.go', 'if t.ID.Network = "USD_ABA"; t.ID.Key() != listed {', 'if t.ID.Key() != listed {', 'TestSpelledTwice'),
        ("internal/app/deposits", 'route.go', 'if divergent {\n\t\twhy = nil', 'if false && divergent {\n\t\twhy = nil', 'TestFinalByAnother'),
        ("internal/app/deposits", 'service.go', 'Missed: found != Unreachable && !r.ours}', 'Missed: found != Unreachable}', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'if err := r.tx.Guard(ctx, q.Transfer.Lock()); err != nil {\n\t\treturn err\n', 'if err := error(nil); err != nil {\n\t\treturn err\n', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'err = r.tx.Guard(ctx, c.lock())', '_ = c.lock()', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'if len(end.Returned) < len(q.Cases) {', 'if false {', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'end.Result, end.Wait = "", r.patience.pace.Delay(int(q.Attempt))', 'end.Result, end.Wait = "", 0', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', '\tif !q.Recorded {\n\t\treturn nil\n', '\tif false {\n\t\treturn nil\n', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'if err == nil && !known.Listed {', 'if err == nil && !(known.Listed && false) {', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'r.tell(MovementLost, q.Reference)', '_ = MovementLost', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'errors.Is(err, ErrSealed) || errors.Is(err, inbox.ErrIncomparable):', 'errors.Is(err, inbox.ErrIncomparable):', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'errors.Is(err, ErrSealed) || errors.Is(err, inbox.ErrIncomparable):', 'errors.Is(err, ErrSealed):', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'r.tell(CaseUnreadable, c.Kind+"/"+c.Subject)', '_ = CaseUnreadable', 'TestAnswer'),
        ("internal/app/deposits", 'service.go', 'r.tell(ProposalWaiting, p.Kind+"/"+p.Request)', '_, _ = ProposalWaiting, p', 'TestRemind'),
        ("internal/app/deposits", 'execute.go', 'at.Environment != s.env || ', '', 'TestExecute'),
        ("internal/app/deposits", 'review.go', 'c, err := tx.Case(ctx, id)\n\t\tif err != nil {\n\t\t\treturn false, err\n', 'c, err := tx.Case(ctx, id)\n\t\tif false {\n\t\t\treturn false, err\n', 'TestReviews'),
        ("internal/app/deposits", 'review.go', 'if _, err := tx.Case(ctx, id); err != nil {', 'if _, err := tx.Case(ctx, id); false {', 'TestReviews'),
        ("internal/app/deposits", 'review.go', 'replay, err = do(ctx, tx, at)', 'if _, err = tx.Case(ctx, id); err != nil {\n\t\t\treturn err\n\t\t}\n\t\treplay, err = do(ctx, tx, at)', 'TestReviews'),
        ("internal/app/deposits", 'register.go', 'if env != s.env || !valid || ', 'if env != s.env || ', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', 'r.Vault == "BANK" && r.Network', 'r.Network', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', 'r.Network == "" && r.Asset == "USD"', 'r.Asset == "USD"', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', 'r.Network == "" && r.Asset == "USD"', 'r.Network == ""', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', 'slices.Contains([]string{"HOT", "COLD", "GAS"}, r.Vault) && ', '', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', '(r.Asset == "USDT" || r.Asset == coin)', '(r.Asset == "USDT" || coin != "")', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', 'return kept && named(r.Provider, r.Number, r.Location, r.Pool, r.Reference)', 'return kept && named(r.Provider)', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', 'return kept && named(r.Provider, r.Number, r.Location, r.Pool, r.Reference)', 'return kept && named(r.Number, r.Location, r.Pool, r.Reference)', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', 'named(at.Provider, at.Number, reference)', 'true', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', 'return coins[p.Network] != "" && p.Version', 'return p.Version', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', 'p.Version > 0 && ', '', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', '(counted || p.Finality == "PROVIDER") && ', '', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', 'counted == (p.Confirmations > 0) && ', '', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', 'p.Confirmations <= math.MaxInt32', 'p.Confirmations <= math.MaxUint32', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', 'p.RecheckHours > 0 && ', '', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', ' && p.RecheckHours <= 365*24', '', 'TestRegistryRefused'),
        ("internal/app/deposits", 'register.go', 'ports.Money{Asset: "USDT"', 'ports.Money{Asset: "ETH"', 'TestRegistryRefused'),
        ("internal/ports", 'statement.go', ' && dated(t.At)', '', 'TestTransferIdentity'),
        ("internal/ports", 'statement.go', 'year > 0 && ', '', 'TestTransferIdentity'),
        ("internal/ports", 'statement.go', ' && year < 10000', '', 'TestTransferIdentity'),
        ("internal/ports", 'statement.go', 'at.UTC().Year()', 'at.Year()', 'TestTransferIdentity'),
        ("internal/adapters/postgres", 'channel_cases.go', 'return 0, false, &inbox.Incomparable{Subject: c.Subject, Source: c.Source}', 'return 0, false, x.fail(&inbox.Incomparable{Subject: c.Subject, Source: c.Source})', 'TestCaseStatements'),
        ("internal/app/kyc", "submit.go", 'if applicant == "BUSINESS" {', 'if applicant != "" {', "TestLegalName"),
        ("internal/app/inbox", "event.go", 'return subject("transfer", provider, key), subject("screening", provider, key)', 'return subject("transfer", provider, key), subject("transfer", provider, key)', "TestSubjects"),
        ("internal/app/inbox", "lookup.go", "kind == ports.EventUnreadable || ", 'kind == "" || ', "TestUnconfigured"),
        ("internal/app/inbox", "lookup.go", " || r.Room < 0 {", " {", "TestUnconfigured"),
        ("internal/app/inbox", "lookup.go", "if err := tx.Guard(ctx, lock); err != nil {", "if err := tx.Guard(ctx, lock); err != nil && false {", "TestQuestionFailures"),
        ("internal/app/inbox", "service.go", "err == nil && !r.Replay && kind", "err == nil && kind", "TestStrangers"),
        ("internal/app/inbox/inboxmem", "store.go", "questions: maps.Clone(m.questions)", "questions: m.questions", "TestStore"),
        ("internal/app/inbox/inboxmem", "store.go", "facts: maps.Clone(m.facts)", "facts: m.facts", "TestStore"),
        ("internal/app/inbox", "fact.go", "case known.Stage == Final:", "case false:", "TestMerge"),
        ("internal/app/inbox", "fact.go", "return Divergent\n\t\t}\n\t\treturn Stale", "return Divergent\n\t\t}\n\t\treturn Applied", "TestAnyOrder"),
        ("internal/app/inbox", "fact.go", "\t}\n\treturn Stale\n}", "\t}\n\treturn Applied\n}", "TestMerge"),
        ("internal/app/inbox", "fact.go", "next.Stage == Final || grown > 0", "grown > 0", "TestMerge"),
        ("internal/app/inbox", "fact.go", "if len(missing) > 0 {", "if len(missing) > 0 && false {", "TestKeyRotation"),
        ("internal/app/inbox", "fact.go", "if next.Cost == none {", "if false {", "TestCostRules"),
        ("internal/app/inbox", "fact.go", "case known.Cost == none:", "case known.Cost == none && next.At.After(known.At):", "TestCostRules"),
        ("internal/app/inbox", "fact.go", "case next.Cost.Asset != known.Cost.Asset:", "case false:", "TestCostRules"),
        ("internal/app/inbox", "fact.go", "case order == 0 && next.Cost != known.Cost:", "case false:", "TestCostRules"),
        ("internal/app/inbox", "fact.go", "case order == 0 && next.Cost != known.Cost:", "case next.At.Equal(known.CostAt) && next.Cost != known.Cost:", "TestPartsInOneMoment"),
        ("internal/app/inbox", "fact.go", "cmp.Compare(next.Stage, known.CostStage), ", "", "TestHistoryInAnyOrder"),
        ("internal/app/inbox", "fact.go", ", next.Progress.Cmp(known.CostProgress))", ")", "TestHistoryInAnyOrder"),
        ("internal/app/inbox", "fact.go", "cmp.Compare(next.Stage, known.CostStage), next.Progress.Cmp(known.CostProgress)", "cmp.Compare(next.Stage, known.Stage), next.Progress.Cmp(known.Progress)", "TestCostKeepsItsState"),
        ("internal/app/inbox", "fact.go", "case order < 0:", "case order > 0:", "TestCostInAnyOrder"),
        ("internal/app/inbox", "fact.go", "KnownAt: known.CostAt", "KnownAt: known.At", "TestCostKeepsItsState"),
        ("internal/app/inbox", "fact.go", "next.Progress, next.Unverified, next.At", "next.Progress, known.Unverified || next.Unverified, next.At", "TestUnverifiedReceiver"),
        ("internal/app/inbox", "fact.go", "if !slices.Contains(known.CostConflicts, conflict.ID) {", "if true {", "TestCostRules"),
        ("internal/app/inbox", "fact.go", "known.CostConflicts), conflict.ID)", "known.CostConflicts))", "TestCostRules"),
        ("internal/app/inbox", "fact.go", "conflict.ID = id //", "conflict.ID = id + next.At.String() //", "TestCostRules"),
        ("internal/app/inbox", "fact.go", "case after.Cost != known.Cost:", "case after.Cost != known.Cost && d != Stale:", "TestCostRules"),
        ("internal/app/inbox", "fact.go", "case out.CostConflict != nil:", "case false:", "TestCostRules"),
        ("internal/app/inbox", "fact.go", "if d != Unchanged && d != Stale {", "if d == Applied {", "TestCostRules"),
        ("internal/app/inbox", "fact.go", "if d != Unchanged && d != Stale {", "if d == Applied || d == CostAdjusted {", "TestUnverifiedReceiver"),
        ("internal/app/inbox", "fact.go", "next.Subject, name, value) != old {", "next.Subject, name, value) != old && next.Stage < Final {", "TestChangedContentIsDivergent"),
        ("internal/app/inbox", "fact.go", "!ok {\n\t\t\tmissing = append(missing, old.Version)", "!ok {\n\t\t\tdiffers = append(differs, name)", "TestKeyRotation"),
        ("internal/app/inbox", "fact.go", "registered := known.Registered && sealed", "registered := known.Registered || sealed && false", "TestIncompleteIntent"),
        ("internal/app/inbox", "fact.go", "registered := known.Registered && sealed", "registered := known.Registered || sealed", "TestUnverifiedReceiver"),
        ("internal/app/inbox", "fact.go", "if next.Registered && e.Content[\"target\"] == (ports.Secret{}) {", "if false {", "TestIncompleteIntent"),
        ("internal/app/inbox", "fact.go", "if !s.usable() {", "if s == nil {", "TestUnconfigured"),
        ("internal/app/inbox", "event.go", "|| target == (ports.Secret{}) ", "", "TestIncompleteIntent"),
        ("internal/app/inbox", "event.go", "e.Fact.Stage == Final && o.ExternalRef", "o.ExternalRef", "TestHistoryInAnyOrder"),
        ("internal/app/inbox", "event.go", "a.SwiftCode, \"reference\"", "\"\", \"reference\"", "TestChangedContentIsDivergent"),
        ("internal/app/inbox", "service.go", ".UTC().Truncate(time.Microsecond)", ".UTC()", "TestTimePrecision"),
        ("internal/app/inbox", "service.go", "out.Unverified = before.Unverified", "out.Unverified = merged.After.Unverified", "TestUnverifiedReceiver"),
        ("internal/app/inbox", "service.go", "m.sealer.usable() && ", "", "TestUnconfigured"),
        ("internal/ports", "statement.go", 'network == "ERC20" || network', "network", "TestTransferIdentity"),
        ("internal/ports", "statement.go", 'network == "ERC20" || network == "TRC20"', 'network != ""', "TestTransferIdentity"),
        ("internal/ports", "statement.go", "form == nil || form.MatchString(TransactionID(id.Network, id.ExternalTxID))", "form == nil || form != nil", "TestTransferIdentity"),
        ("internal/app/inbox", "event.go", "ports.TransactionID(o.Network, o.ExternalRef)", "o.ExternalRef", "TestTransactionSpelling"),
        ("internal/app/inbox", "event.go", "ports.TransactionID(t.ID.Network, t.ID.ExternalTxID)", "t.ID.ExternalTxID", "TestTransactionSpelling"),
        ("internal/app/inbox", "retry.go", "attempts > 1 && d < r.Max", "attempts > 0 && d < r.Max", "TestRetryPolicy"),
        ("internal/app/inbox", "retry.go", "return min(d, r.Max)", "return d", "TestRetryPolicy"),
        ("internal/app/inbox", "retry.go", " && r.Lease > 0", "", "TestRetryPolicy"),
        ("internal/app/inbox", "service.go", "m.alarm(ctx, Incident{KeyMissing, key.Subject, from, key.Missing})", "", "TestAlarms"),
        ("internal/app/inbox", "service.go", "s.merger.alarm(ctx, Incident{KeyMissing, closed.Subject, from, closed.Missing})", "_ = closed", "TestAlarms"),
        ("internal/app/inbox", "service.go", "s.merger.alarm(ctx, Incident{KeyMissing, closed.Subject, Source{Webhook, e.Key.EventID}, closed.Missing})", "_ = closed", "TestAlarms"),
        ("internal/app/inbox", "event.go", '"reason": reason(d.Reason)', '"reason": d.Reason', "TestReasonsAreCodes"),
        ("internal/app/inbox", "event.go", '"reason": reason(a.Reason)', '"reason": a.Reason', "TestReasonsAreCodes"),
        ("internal/app/inbox", "event.go", '"reason": reason(o.Reason)', '"reason": o.Reason', "TestReasonsAreCodes"),
        ("internal/app/inbox", "event.go", 'return "OTHER"', "return text", "TestReasonsAreCodes"),
        ("internal/app/inbox", "service.go", "refused := errors.Is(err, ErrInvalid) && e.Kind != ports.EventUnreadable", "refused := false", "TestRefusedEvents"),
        ("internal/app/inbox", "service.go", 'original, r, err := e, Record{}, ErrInvalid', 'original, r, err := e, Record{}, error(nil)', "TestRefusedEvents"),
        ("internal/app/inbox", "event.go", "if !storable.MatchString(number) {", "if false {", "TestRefusedEvents"),
        ("internal/app/inbox/inboxmem", "store.go", 'if strings.Contains(text, "\\x00") || ', 'if strings.Contains(text, "\\x00") && false || ', "TestStore"),
        ("internal/app/inbox", "service.go", "s.merger.alarm(ctx, Incident{Kind: Refused,", "_ = append([]Incident{}, Incident{Kind: Refused,", "TestRefusedEvents"),
        ("internal/app/inbox", "service.go", "if refused && r.State == Received {", "if refused {", "TestRefusedEvents"),
        ("internal/app/inbox", "service.go", "s.merger.alarm(ctx, Incident{Kind: Unfiled,", "_ = append([]Incident{}, Incident{Kind: Unfiled,", "TestRefusedEvents"),
        ("internal/app/inbox", "service.go", 'fmt.Sprintf("%.128q", e.Key.EventID)', "e.Key.EventID", "TestRefusedEvents"),
        ("internal/app/inbox", "service.go", "if err != nil && r.State == Suspended {", "if false {", "TestAlarms"),
        ("internal/app/inbox/inboxmem", "store.go", "if errors.Is(cause, inbox.ErrIncomparable) {", "if errors.Is(cause, inbox.ErrIncomparable) && false {", "TestStore"),
        ("internal/app/inbox/inboxmem", "store.go", "if next.open && r.Attempts == attempt {", "if next.open {", "TestStore"),
        ("internal/app/inbox/inboxmem", "store.go", "if next.open && r.Attempts == attempt {", "if r.Attempts == attempt {", "TestStore"),
        ("internal/app/inbox/inboxmem", "store.go", "m.plans[key].due = now.Add(m.retry.Lease)", "m.plans[key].due = now", "TestStore"),
        ("internal/adapters/postgres", "inbox_vault.go", "|| k.Version < 1 ", "", "TestVaultKeys"),
        ("internal/adapters/postgres", "inbox_vault.go", "used || ", "used && false || ", "TestVaultKeys"),
        ('internal/adapters/postgres', 'inbox_vault.go', 'k.Version < 1 || !k.Secret.UsableKey() {\n\t\t\treturn', 'k.Version < 1 {\n\t\t\treturn', 'TestVaultKeys'),
        ("internal/adapters/postgres", "inbox_vault.go", "ports.Canonical(p.table, name, p.entity,", "ports.Canonical(p.table, p.entity,", "TestVaultKeys"),
        ("internal/adapters/postgres", "inbox_vault.go", "ports.Canonical(p.table, name, p.entity,", "ports.Canonical(name, p.entity,", "TestInboxPlaces"),
        ("internal/adapters/postgres", "inbox_vault.go", "ports.Canonical(p.table, name, p.entity,", "ports.Canonical(p.table, name,", "TestInboxPlaces"),
        ("internal/adapters/postgres", "inbox_vault.go", "p.key.EventID, p.kind, p.subject)", "p.key.EventID, p.subject)", "TestInboxPlaces"),
        ("internal/adapters/postgres", "inbox_vault.go", "p.key.EventID, p.kind, p.subject)", "p.key.EventID, p.kind)", "TestInboxPlaces"),
        ("internal/adapters/postgres", "inbox.go", "place{conflictsTable, s.entity, e.Key, old.Kind, old.Subject}", "place{eventsTable, s.entity, e.Key, old.Kind, old.Subject}", "TestInboxPlaces"),
        ("internal/adapters/postgres", "inbox_vault.go", "keyed(k.digest, key.Provider, key.EventID, content.String())", "keyed(k.digest, content.String())", "TestVaultKeys"),
        ("internal/adapters/postgres", "inbox.go", "if !vault.usable() {", "if vault == nil {", "TestVaultKeys"),
        ("internal/adapters/postgres", "inbox.go", ' || refused.Code == "40P01"', "", "TestInboxReceive"),
        ("internal/adapters/postgres", "inbox.go", 'refused.Code == "40001" || ', "", "TestInboxReceive"),
        ("internal/adapters/postgres", "inbox.go", "lookup && errors.Is(err, ErrCommitUnknown)", "errors.Is(err, ErrCommitUnknown)", "TestInboxQueue"),
        ("internal/adapters/postgres", "inbox.go", "lookup && errors.Is(err, ErrCommitUnknown)", "false", "TestInboxConsume"),
        ("internal/adapters/postgres", "inbox.go", "|| try == inboxTries {", "|| try == inboxTries+1 {", "TestInboxReceive"),
        ("internal/adapters/postgres", "inbox.go", "\t\tx.failure = classify(err)\n\t}\n\treturn x.failure", "\t\treturn classify(err)\n\t}\n\treturn x.failure", "TestInboxFact"),
        ("internal/adapters/postgres", "inbox.go", "if int(row.Failures) >= s.retry.Limit {", "if false {", "TestInboxConsume"),
        ("internal/adapters/postgres", "inbox.go", "|| row.Busy {", "{", "TestInboxConsume"),
        ("internal/adapters/postgres", "inbox.go", "if attempt == 0 {", "if attempt == 0 && false {", "TestInboxConsume"),
        ("internal/adapters/postgres", "inbox.go", "context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)", "context.WithTimeout(ctx, 5*time.Second)", "TestInboxConsume"),
        ("internal/adapters/postgres", "inbox.go", "if err == nil && n != 1 {", "if err == nil && n != 1 && false {", "TestInboxFact"),
        ("internal/adapters/postgres", "inbox.go", 'strings.ReplaceAll(value, "\\x00", string(utf8.RuneError))', 'strings.ReplaceAll(value, "\\x00", string(utf8.RuneError)+"\\x00")', "TestInboxReceive"),
        ("internal/ports/custody", "provider.go", 'if r.Network == "" || r.Address == "" {', "if false {", "TestChainRequests"),
        ("internal/ports/fiatrail", "provider.go", '|| r.RoutingNumber+r.SwiftCode == ""', "", "TestWireTarget"),
        ("internal/app/inbox", "fact.go", "added = true", "added = false", "TestMissingIsNotDifferent"),
        ("internal/app/inbox", "fact.go", "confirmed := d == Unchanged && known.Unverified && !next.Unverified", "confirmed := d == Unchanged && known.Unverified", "TestUnverifiedReceiver"),
        ("internal/app/inbox", "seal.go", "\"octoport-fact/v1\", subject, name", "\"octoport-fact/v1\", name", "TestSealsAreBoundAndHidden"),
        ("internal/app/inbox", "seal.go", "subject, name, value.Reveal()", "subject, value.Reveal()", "TestSealsAreBoundAndHidden"),
        ("internal/app/inbox", "seal.go", "[]byte(key.Reveal())", "[]byte(key.String())", "TestSealsAreBoundAndHidden"),
        ("internal/app/inbox", "seal.go", "|| !k.Secret.UsableKey()", "", "TestSealerKeys"),
        ("internal/app/inbox", "event.go", "Unverified: known, At", "Unverified: false && known, At", "TestUnverifiedReceiver"),
        ("internal/app/inbox", "event.go", "from = ports.PlainName(from)", "from = from + \"\"", "TestMissingIsNotDifferent"),
        ("internal/app/inbox", "event.go", "ports.PlainName(a.BankName)", "a.BankName", "TestMissingIsNotDifferent"),
        ("internal/app/inbox", "event.go", "e.Content[\"external_ref\"] = ports.NewSecret(ports.TransactionID(o.Network, o.ExternalRef))", "e.Content[\"external_ref\"] = ports.Secret{}", "TestChangedContentIsDivergent"),
        ("internal/app/inbox", "event.go", "\"target\", target.Reveal())", "\"target\", target.Reveal()[:0])", "TestChangedContentIsDivergent"),
        ("internal/app/inbox", "event.go", "\"requested\", requested.Value.String(), \"target\"", "\"target\"", "TestChangedContentIsDivergent"),
        ("internal/app/inbox", "event.go", "\"destination\", to,", "\"destination\", to[:0],", "TestChangedContentIsDivergent"),
        ("internal/app/inbox", "event.go", "content(\"kind\", string(t.Kind), \"asset\"", "content(\"asset\"", "TestChangedContentIsDivergent"),
        ("internal/app/inbox", "event.go", "\"contract\", token,", "\"contract\", token[:0],", "TestChangedContentIsDivergent"),
        ("internal/app/inbox", "event.go", 'Key{key.Provider, "unreadable:" + id}', "Key{key.Provider, key.EventID}", "TestUnreadableEvent"),
        ("internal/app/inbox", "service.go", "Source: from, Before: before,", "Source: from, Before: Fact{},", "TestCostInAnyOrder"),
        ("internal/app/inbox", "service.go", "if d != Divergent && !merged", "if !merged", "TestChangedContentIsDivergent"),
        ("internal/app/inbox", "service.go", "if d == Unchanged || d == Stale {", "if d == Unchanged || d == Stale || d == Divergent {", "TestChangedContentIsDivergent"),
        ("internal/ports", "webhook.go", "type SignedPayload struct {\n\tRedacted\n", "type SignedPayload struct {\n", "TestPayloadStaysHidden"),
        ("internal/ports/fiatrail", "provider.go", "ports.PlainName(r.HolderName.Reveal())", "r.HolderName.Reveal()", "TestWireTarget"),
        ("internal/ports/porttest", "contract.go", "&& kind == ports.EventPayout && got == want", "&& kind == ports.EventPayout", "TestRailDefects"),
        ("internal/ports/porttest", "contract.go", "&& e.Decision == d", "", "TestKYCDefects"),
        ("internal/ports/porttest", "contract.go", "errors.Is(err, kyc.ErrLevel) && d.State == kyc.Unknown, ", "true, ", "TestKYCDefects"),
        ("internal/ports/porttest", "contract.go", "s.rule(d.Level == h.Submission.Level, ", "s.rule(true, ", "TestKYCDefects"),
        ("internal/ports/porttest", "contract.go", "&& e.Account == a", "", "TestRailDefects"),
        ("internal/app/inbox", "fact.go", "if grown < 0 {", "if false {", "TestMerge"),
        ("internal/app/inbox", "service.go", "e.Digest != sha256.Sum256(e.Raw)", "len(e.Digest) != sha256.Size", "TestInvalidEvents"),
        ("internal/app/inbox", "event.go", 'fmt.Sprintf("%s:%d", d.ApplicationID, d.Version)', "d.ApplicationID", "TestDecisionsPerVersion"),
        ("internal/domain/address", "wallet.go", "bytes.Equal(raw[21:], sum[:4])", "len(sum) > 0", "TestWalletTron"),
        ("internal/domain/address", "wallet.go", "sha256.Sum256(first[:])", "first", "TestWalletTron"),
        ("internal/domain/address", "wallet.go", "|| raw[0] != 0x41", "", "TestWalletTron"),
        ("internal/domain/address", "wallet.go", "|| zero(raw[1:21])", "", "TestWalletTron"),
        ("internal/domain/address", "wallet.go", "return ok && !zero(raw)", "return ok && raw != nil", "TestWalletSolana"),
        ("internal/domain/address", "wallet.go", "len(raw) == size", "len(raw) >= size", "TestWalletSolana"),
        ("internal/adapters/simkyc", "simulator.go", "if s.versions[v] {", "if false {", "TestDecisions"),
        ("internal/adapters/simva", "simulator.go", "old, found = s.customers[who]", "_ = s.customers[who]", "TestContract"),
        ("internal/adapters/simcobo", "simulator.go", "got, found := s.addresses[at]", "got, found := custody.DepositAddress{}, false", "TestContract"),
        ("internal/adapters/simcobo", "simulator.go", "Cost: gas(in.Network)", "Cost: token(in.Network)", "TestContract"),
        ("internal/adapters/simcobo", "simulator.go", "&& address == forge(network, raw)", "", "TestSimulatedAddressesAreNotReal"),
        ("internal/adapters/simcobo", "simulator.go", "Malformed: !in.Valid()", "Malformed: false", "TestContract"),
        ("internal/adapters/simva", "simulator.go", "s.requests[in.RequestID] = old", "_ = old", "TestContract"),
        ("internal/adapters/simmail", "inbox.go", "found && old.message != in", "false", "TestContract"),
        ("internal/adapters/localdocstore", "store.go", "f.Name() > after", "f.Name() >= after", "TestContract"),
        ("internal/adapters/localdocstore", "store.go", "len(sealed) > s.largest", "len(sealed) >= s.largest", "TestContract"),
        ("internal/adapters/localdocstore", "store.go", "!errors.Is(err, fs.ErrNotExist) {\n\t\treturn err", "err != nil {\n\t\treturn err", "TestContract"),
        ("internal/adapters/localdocstore", "store.go", "errors.Join(ctx.Err(), docstore.Check(area, name))", "ctx.Err()", "TestContract"),
    ]:
        detect(*case)


def wallet_console():
    """OC07: who opens and decides an application, what it shows, two people, and the keys of the console."""
    store, engine, ops, identity = "internal/adapters/postgres", "internal/app/kyc", "internal/app/operations", "internal/domain/identity"
    boot, http, authn = "internal/bootstrap", "internal/adapters/httpapi", "internal/app/authn"
    for case in [
        (store, 'wallet_review.go', 'return out, true, refused, once(err)', 'return out, false, refused, once(err)', 'TestWalletReviewApplication'),
        (engine, 'review.go', ' && o.Pair != o.RequestID}', '}', 'TestOrders'),
        (engine, 'review.go', ' && (!o.Action.Paired() || strings.TrimSpace(o.Note) != "")', '', 'TestOrders'),
        (engine, 'review.go', 'o.Action.Paired() && number.MatchString(o.Pair)', 'number.MatchString(o.Pair)', 'TestOrders'),
        (engine, 'review.go', 'o.Pair == "" && !o.Refuse ||', 'o.Pair == "" ||', 'TestOrders'),
        (engine, 'review.go', 'return a == Resume || a == Release', 'return a == Resume', 'TestOrders'),
        (engine, 'desk.go', 'case e.Tier == Sensitive:', 'case false:', 'TestApplicantIsMasked'),
        (engine, 'desk.go', 'if size == len(name) {', 'if size == len(name) && false {', 'TestApplicantIsMasked'),
        (engine, 'desk.go', 'if len(all) < least {', 'if len(all) < last {', 'TestApplicantIsMasked'),
        (engine, 'desk.go', 'twice || in.Version < 1', 'in.Version < 1 && !twice', 'TestApplicantOfAnotherForm'),
        (engine, 'desk.go', 'if len(fields) == 0 || slices', 'if slices', 'TestApplicantOfAnotherForm'),
        (engine, 'desk.go', 'len(fields) > 0 && seen == len(values)', 'len(fields) > 0', 'TestApplicantOfAnotherForm'),
        (engine, 'desk.go', 'len(fields) > 0 && seen == len(values)', 'seen == len(values)', 'TestApplicantOfAnotherForm'),
        (engine, 'guide.go', 'in.Version < 1 || ', '', 'TestBrokenReviewGuides'),
        (engine, 'guide.go', 'in.Individual.OwnerSections != nil ||', 'false ||', 'TestBrokenReviewGuides'),
        (engine, 'guide.go', 'covers(in.Business.OwnerSections, owners)', 'covers(in.Business.OwnerSections, owners) && false', 'TestBrokenReviewGuides'),
        (engine, 'guide.go', 'return len(masked) == 0', 'return true', 'TestBrokenReviewGuides'),
        (engine, 'guide.go', '|| once[s.ID] ||', '||', 'TestBrokenReviewGuides'),
        (engine, 'guide.go', 'if !masked[id] {', 'if false {', 'TestBrokenReviewGuides'),
        (engine, 'guide.go', 'if strings.TrimSpace(c.Text) == "" {', 'if false {', 'TestBrokenReviewGuides'),
        (engine, 'guide.go', 'len(slices.Compact(slices.Clone(ids))) == len(ids) && ', '', 'TestBrokenReviewGuides'),
        (engine, 'guide.go', 'len(ids) <= 30 && ', '', 'TestBrokenReviewGuides'),
        (engine, 'guide.go', 'version == g.Version && ', '', 'TestReviewGuide'),
        (engine, 'guide.go', 'g.Version > 0 && ', '', 'TestReviewGuide'),
        (engine, 'guide.go', 'slices.Sorted(slices.Values(ids))', 'ids', 'TestReviewGuide'),
        (engine, 'guide.go', 'all = w.OwnerSections', '_ = w.OwnerSections', 'TestReviewGuide'),
        (engine, 'review.go', '&& listed(o.Checked) ||', '||', 'TestOrders'),
        (engine, 'review.go', 'o.Action == Approve && o.Checklist > 0 &&', 'o.Action == Approve &&', 'TestOrders'),
        (engine, 'review.go', 'o.Checklist == 0 && o.Checked == ""', 'o.Checklist == 0', 'TestOrders'),
        (engine, 'desk.go', 'return shown(a[schema].Business.owners, values)', 'return shown(a[schema].Business.Fields, values)', 'TestApplicantIsMasked'),
        (engine, 'desk.go', 'values["nativeName"]; own != ""', 'values["nativeName"]; false', 'TestCaptions'),
        (engine, 'desk.go', 'GroupOther:    {Suspended, Closed, Renewed},', 'GroupOther:    {Closed, Renewed},', 'TestStatusGroups'),
        (ops, 'wallet.go', 'len(c.ReasonCode) > 48 || ', '', 'TestWalletDecision'),
        (ops, 'wallet.go', '(c.PairID == "") != (c.Consent == "") || ', '', 'TestWalletDecision'),
        (ops, 'wallet.go', ' && c.Consent != Agree && c.Consent != Refuse', ' && false', 'TestWalletDecision'),
        (ops, 'wallet.go', 'err != nil || strconv.FormatInt(n, 10) != raw', 'err != nil', 'TestWalletDecision'),
        (ops, 'wallet.go', 'c.Action, c.Consent, c.PairID', 'c.Action, c.PairID', 'TestWalletIntent'),
        (ops, 'wallet.go', '[]string{entity, c.ApplicationID', '[]string{c.ApplicationID', 'TestWalletIntent'),
        (ops, 'wallet.go', 'c.ReasonCode, c.Reference, c.ChecklistVersion,', 'c.ReasonCode, c.Reference, c.Note, c.ChecklistVersion,', 'TestWalletIntent'),
        (ops, 'wallet.go', 'c.ChecklistVersion, kyc.Items(c.Checklist)})', 'c.ChecklistVersion})', 'TestWalletIntent'),
        (ops, 'wallet.go', 'i.reason = kyc.SecondWaits', '_ = kyc.SecondWaits', 'TestWalletIntent'),
        (ops, 'wallet.go', 's.Has(id.WalletCustomers) || ', 's.Role != "" || ', 'TestWalletGrants'),
        (ops, 'wallet.go', 'return s.CanWrite(id.WalletCompliance)', 'return s.Has(id.WalletCompliance)', 'TestWalletGrants'),
        (identity, 'identity.go', 'if seen[WalletPayouts] && (', 'if false && (', 'TestWalletGrants'),
        (identity, 'identity.go', ' || p.Principal == strings.ToLower(p.Principal)', ' || true', 'TestWalletGrants'),
        (authn, 'email.go', 'if len(local) > 1 {', 'if len(local) > 0 {', 'TestMaskEmail'),
        (http, 'ops_console.go', '\n\t\tkyc.Stale, kyc.RequestOpen,', '\n\t\tkyc.RequestOpen,', 'TestOpsListener'),
        (http, 'ops_console.go', '\t\tx.ApplicationID = ref\n', '\t\t_ = ref\n', 'TestOpsListener'),
        (store, 'ops_wallet.go', 'if !s.ReviewsCustomers() {\n\t\treturn nil, opForbidden()', 'if false {\n\t\treturn nil, opForbidden()', 'TestOpsWalletApplication'),
        (store, 'ops_wallet.go', 'if version = opID(q.Version, ""); version == 0 {', 'if version = opID(q.Version, ""); false {', 'TestOpsWalletApplication'),
        (store, 'ops_wallet.go', 'if !s.ReviewsCustomers() {\n\t\treturn ops.Receipt{}', 'if false {\n\t\treturn ops.Receipt{}', 'TestOpsWalletDecision'),
        (store, 'ops_wallet.go', 'if !s.ReadsCustomers() {', 'if false {', 'TestOpsWalletCustomers'),
        (store, 'ops_wallet.go', 'Section: q.Status, Scope: q.Kind,', 'Section: q.Status,', 'TestOpsWalletCustomers'),
        (store, 'ops_wallet.go', 'until <= since || !known ||', 'until <= since ||', 'TestOpsWalletCustomers'),
        (store, 'ops_wallet.go', 'x.Country, known = d.Forms.Caption(r.SchemaVersion, r.ApplicantType, in.Fields); !known {', 'x.Country, known = d.Forms.Caption(r.SchemaVersion, r.ApplicantType, in.Fields); false {', 'TestOpsWalletCustomers'),
        (store, 'ops_wallet.go', 'if needsContent(in.Action) && at.content != ops.ContentShown {', 'if false {', 'TestOpsWalletDecision'),
        (store, 'ops_wallet.go', 'if !known { // Half', 'if false { // Half', 'TestOpsWalletOwners'),
        (store, 'ops_wallet.go', 'was == nil || *was != in {', 'was == nil {', 'TestOpsWalletDecision'),
        (store, 'ops_wallet.go', 'intent = intent.Proposal()', '_ = intent.Proposal()', 'TestOpsWalletProposal'),
        (store, 'ops_wallet.go', 'errors.Is(err, errTampered) || ', '', 'TestOpsWalletFailure'),
        (store, 'ops_wallet.go', 'refused, err = back.Refusal, nil', '_ = back', 'TestOpsWalletFailure'),
        (store, 'ops_wallet.go', 'a == kyc.Approve || a == kyc.Reject || a.Paired()', 'a == kyc.Approve || a.Paired()', 'TestOpsWalletDecision'),
        (store, 'ops_wallet.go', 'action == kyc.Release && (!at.RefusalFinal || at.Released)', 'action == kyc.Release && !at.RefusalFinal', 'TestOpsWalletActions'),
        (store, 'ops_wallet.go', 'action == kyc.Release && (!at.RefusalFinal || at.Released)', 'action == kyc.Release && at.Released', 'TestOpsWalletActions'),
        (store, 'ops_wallet.go', ' || action == kyc.Close && open ||', ' || action == kyc.Close && open && false ||', 'TestOpsWalletActions'),
        (store, 'ops_wallet.go', ' || sent.Code == kyc.Divergent)', ')', 'TestOpsWalletActions'),
        (store, 'ops_wallet.go', 'append([]ops.WalletOwner{}, at.owners...)', 'at.owners', 'TestOpsWalletApplication'),
        (store, 'ops_wallet.go', 'kyc.Remote(x.External)', 'x.External', 'TestOpsWalletApplication'),
        (store, 'ops_wallet.go', 'at.content != ops.ContentShown || action == kyc.Release', 'false || action == kyc.Release', 'TestOpsWalletActions'),
        (store, 'ops.go', 'e == nil && p.verify != nil {', 'e == nil && p.verify != nil && false {', 'TestOpsWalletDecision'),
        (store, 'inbox_vault.go', 'documents, "encryption")', 'documents, "digest")', 'TestReviewKeys'),
        (store, 'wallet_review.go', 'case row.Expired:', 'case false:', 'TestWalletReviewPairs'),
        (store, 'wallet_review.go', 'case row.ProposedBy == in.By:', 'case false:', 'TestWalletReviewPairs'),
        (store, 'wallet_review.go', 'case row.Revision != at.Revision:', 'case false:', 'TestWalletReviewPairs'),
        (store, 'wallet_review.go', ' || row.Status != "PENDING" {', ' {', 'TestWalletReviewPairs'),
        (store, 'wallet_review.go', 'row.Kind != string(in.Action) || ', '', 'TestWalletReviewPairs'),
        (store, 'wallet_review.go', 'row.Version != at.version || ', '', 'TestWalletReviewPairs'),
        (store, 'wallet_review.go', 'if !row.Expired {', 'if false {', 'TestWalletReviewPairs'),
        (store, 'wallet_review.go', 'if in.Action == kyc.Resume { // Nobody', 'if false { // Nobody', 'TestWalletReviewPairs'),
        (store, 'wallet_review.go', '"kyc_paired_reviews_pkey", ', '', 'TestWalletReviewPairs'),
        (store, 'kyc_seals.go', '"reason", entity, uid, p.ReviewID, p.ApplicationID, p.Version, p.Kind, p.Revision, p.ProposedBy,', '"reason", entity, uid, p.ReviewID, p.ApplicationID, p.Version, p.Kind, p.Revision,', 'TestWalletPairSeals'),
        (store, 'kyc_seals.go', 'p.Status, p.DecidedBy, p.DecisionRequest,', 'p.Status, p.DecisionRequest,', 'TestWalletPairSeals'),
        (store, 'kyc_seals.go', 'r.DecisionCipher != nil && r.DecisionKeyVersion < who.KeyVersion', 'false', 'TestWalletRekeyPapers'),
        (boot, 'review.go', ' || in.Purpose != reviewPurpose', '', 'TestReviewKeyFile'),
        (boot, 'review.go', 'os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600', 'os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600', 'TestReviewKeyFile'),
        (boot, 'review.go', 'os.O_WRONLY, 0600', 'os.O_WRONLY, 0644', 'TestReviewKeyFile'),
        (boot, 'review.go', 'postgres.NewWalletVault(current, others...)', 'postgres.NewWalletVault(current)', 'TestReviewKeyCommand'),
        (boot, 'review.go', '\tif who == nil {\n\t\tslog.Warn(\"', '\tif who == nil {\n\t\tslog.Debug(\"', 'TestReviewKeysReachTheConsole'),
        (boot, 'runtime.go', 'r.ReviewFile != "" && !r.console() && !derive || ', '', 'TestReviewKeyCommand'),
        (boot, 'runtime.go', 'if who, err = readReview(r.ReviewFile); err != nil {', 'if who, err = readReview(r.ReviewFile); false {', 'TestReviewKeysReachTheConsole'),
        (boot, 'persistent.go', 'openReview(console, cfg.reviewer, cfg.terms)', 'openReview(console, nil, cfg.terms)', 'TestReviewKeysReachTheConsole'),
        (boot, 'runtime_database.go', 'err = errors.Join(err, os.Remove(path))', '_ = path', 'TestRuntimeStagedSeed'),
        (boot, 'local_seed.go', 'return string(p.Role) })', 'return p.Principal })', 'TestWalletStaff'),
        (ops, 'wallet.go', ' || out.Action == kyc.Approve && c.ReasonCode != ""', '', 'TestWalletDecision'),
        (ops, 'access.go', 'q.Resource + ":" + q.ID}', 'q.Resource}', 'TestConsoleAdmission'),
        (store, 'ops_wallet.go', 'action == kyc.Approve && !d.Preview || ', '', 'TestOpsWalletActions'),
        (store, 'ops_wallet.go', 'if in.Action == kyc.Approve && !d.Preview {', 'if false {', 'TestOpsWalletDecision'),
        (store, 'ops_wallet.go', 'if !d.Guide.Complete(at.ApplicantType, in.Checklist, in.Checked) {', 'if false {', 'TestOpsWalletDecision'),
        (store, 'ops_wallet.go', 'Section: d.Guide.Section(applicant, owner, x.ID)', 'Section: d.Guide.Section(applicant, false, x.ID)', 'TestOpsWalletOwners'),
        (http, 'ops_console.go', 'kyc.Conflict, kyc.NoPreview,', 'kyc.Conflict,', 'TestOpsListener'),
        # Who looks at what, how often, and what has to be seen before somebody agrees.
        (boot, 'review.go', 'Guide: guide, Views: terms.views(), ', 'Guide: guide, ', 'TestReviewKeysReachTheConsole'),
        (http, 'ops_console.go', 'kyc.ManyViews', '"none"', 'TestOpsListener'),
        ('internal/app/kyc', 'review.go', 'o.Code != unviewed && ', '', 'TestOrders'),
        ('internal/app/kyc', 'guide.go', 'hour > r.Hour || day', 'hour >= r.Hour || day', 'TestViewRules'),
        ('internal/app/kyc', 'guide.go', ' || day > r.Day', '', 'TestViewRules'),
        (ops, 'views.go', '(c.OwnerID == "" || id.ValidID(c.OwnerID)) && ', '', 'TestFieldView'),
        (ops, 'views.go', 'id.ValidID(c.Section) && ', '', 'TestFieldView'),
        (ops, 'views.go', 'append(what, reference)', 'what', 'TestFieldView'),
        (ops, 'views.go', ' && c.RecoveryID == ""', '', 'TestPaperView'),
        (ops, 'views.go', 'if n > 1000 {', 'if n > 1001 {', 'TestPaperView'),
        (store, 'ops_wallet.go', 'if at.Status != kyc.Submitted { // Nobody', 'if false { // Nobody', 'TestOpsWalletDecision'),
        (store, 'ops_wallet.go', 'return len(left) == 0, err', 'return len(left) >= 0, err', 'TestOpsWalletDecision'),
        (store, 'ops_wallet.go', 'if len(out.Unseen) > 0 {', 'if false {', 'TestOpsWalletApplication'),
        (store, 'ops_wallet.go', ' + ":" + opNumber(at.Version)\n', '\n', 'TestOpsWalletApplication'),
        (store, 'ops_views.go', 'if !s.ReviewsCustomers() {', 'if false {', 'TestOpsPaperView'),
        (store, 'ops_views.go', 'if !valid {', 'if false {', 'TestOpsPaperView'),
        (store, 'ops_views.go', 'if at.content != ops.ContentShown {', 'if false {', 'TestOpsFieldView'),
        (store, 'ops_views.go', 'if x.Section == section {', 'if true {', 'TestOpsFieldView'),
        (store, 'ops_views.go', 'at.plain[owner][x.Field]', 'at.plain[""][x.Field]', 'TestOpsFieldView'),
        (store, 'ops_views.go', 'if err == nil && len(out.Fields) == 0 {', 'if false {', 'TestOpsFieldView'),
        (store, 'ops_views.go', 'd.Views.Exceeded(sum.Hour, sum.Day)', 'd.Views.Exceeded(sum.Hour, 0)', 'TestOpsFieldView'),
        (store, 'ops_views.go', 'd.Views.Exceeded(sum.Hour, sum.Day)', 'd.Views.Exceeded(0, sum.Day)', 'TestOpsPaperView'),
        (store, 'ops_views.go', 'if !at.Bound {', 'if false {', 'TestOpsPaperView'),
        (store, 'ops_views.go', 'if !d.Preview {', 'if false {', 'TestOpsPaperView'),
        (store, 'ops_views.go', 'case at.Progress != underReview:', 'case false:', 'TestOpsPaperPurpose'),
        (store, 'ops_views.go', ' && !slices.Contains(at.Papers, view.AttachmentID)', '', 'TestOpsPaperPurpose'),
        (store, 'ops_views.go', 'if status == kyc.Submitted {', 'if status != "" {', 'TestOpsPaperPurpose'),
        (store, 'ops_views.go', 'a.ResourceID = c.RecoveryID', '_ = c.RecoveryID', 'TestOpsPaperPurpose'),
        (store, 'ops_views.go', 'err == nil && rows != 1', 'err == nil && rows < 0', 'TestPaperShown'),
        # The review of a request for recovery.
        (ops, 'recovery.go', 'id.ValidID(c.RecoveryID) && ', '', 'TestRecoveryDecision'),
        (ops, 'recovery.go', '(c.Consent == Agree || c.Consent == Refuse)', 'c.Consent != ""', 'TestRecoveryDecision'),
        (ops, 'recovery.go', ' && !strings.ContainsRune(c.Reason, 0)', '', 'TestRecoveryDecision'),
        (ops, 'recovery.go', '[]string{entity, c.RecoveryID, c.ExpectedVersion, c.Consent}', '[]string{entity, c.RecoveryID, c.ExpectedVersion}', 'TestRecoveryDecision'),
        (ops, 'recovery.go', '[]string{entity, c.RecoveryID, c.ExpectedVersion, c.Consent}', '[]string{entity, c.ExpectedVersion, c.Consent}', 'TestRecoveryDecision'),
        (ops, 'recovery.go', '[]string{entity, c.RecoveryID, c.ExpectedVersion, c.Consent}', '[]string{c.RecoveryID, c.ExpectedVersion, c.Consent}', 'TestRecoveryDecision'),
        (ops, 'recovery.go', '[]string{entity, c.RecoveryID, c.ExpectedVersion, c.Consent}', '[]string{entity, c.RecoveryID, c.Consent}', 'TestRecoveryDecision'),
        (ops, 'recovery.go', ' && c.Seen() > 0', '', 'TestRecoveryDecision'),
        (store, 'ops_recovery.go', 'if c.Seen() != agreement(at) {', 'if c.Seen() > agreement(at) {', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'if c.Seen() != agreement(at) {', 'if c.Seen() < agreement(at) {', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', '\t\treturn 2 * at.Agreements\n', '\t\treturn 2*at.Agreements + 1\n', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', ', opOptionalTime(at.ReviewedUs), opNumber(agreement(at))\n', ', opOptionalTime(at.ReviewedUs), out.Revision\n', 'TestOpsRecoveryCase'),
        (http, 'ops_console.go', ', kyc.SamePerson,', ',', 'TestOpsListener'),
        (http, 'ops_console.go', 'ops.RecoveryStale, ', '', 'TestOpsListener'),
        (store, 'ops_wallet.go', 'return out, contradicted, nil', 'return out, false, nil', 'TestOpsWalletApplication'),
        (ops, 'recovery.go', 'recoveryPrefix + c.Consent, c.Consent,', 'recoveryPrefix + c.Consent, c.Reason,', 'TestRecoveryDecision'),
        (ops, 'policy.go', ', strings.HasPrefix(action, recoveryPrefix)', '', 'TestRecoveryDecision'),
        (ops, 'access.go', ' || q.Resource == "wallet-recovery"', '', 'TestConsoleAdmission'),
        (http, 'ops_console.go', 'x.RecoveryID = ref', '_ = ref', 'TestOpsListener'),
        (http, 'ops_console.go', 'ops.RecoveryUnseen', '"none"', 'TestOpsListener'),
        (store, 'ops_recovery.go', 'if !s.ReadsCustomers() {', 'if false {', 'TestOpsRecoveries'),
        (store, 'ops_recovery.go', 'if !s.ReviewsCustomers() {', 'if false {', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'Section: q.Status, Scope: q.Kind,', 'Scope: q.Kind,', 'TestOpsRecoveries'),
        (store, 'ops_recovery.go', '!slices.Contains(ops.RecoveryStatus, q.Status)', 'false', 'TestOpsRecoveries'),
        (store, 'ops_recovery.go', 'if slices.Contains(at.Papers, p.AttachmentID) {', 'if true {', 'TestOpsRecoveryCase'),
        (store, 'ops_recovery.go', 'out.Unseen = append(out.Unseen, left...)', '_ = left', 'TestOpsRecoveryCase'),
        (store, 'ops_recovery.go', 'case !lost:', 'case !lost && false:', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'at.ReviewApplication == at.ApplicationID && ', '', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'at.ReviewApprovals == at.Approvals && ', '', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', ' && at.ReviewVersion == at.Version {', ' {', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'if _, err = f.lapse(ctx, s.Entity, &at); err != nil {', 'if err != nil {', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'return !lapsed, err', 'return !lapsed || true, err', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'out.AgreedBy, out.AgreedAt, out.Revision = at.ReviewedBy, opOptionalTime(at.ReviewedUs), opNumber', 'out.Revision = opNumber', 'TestOpsRecoveryCase'),
        (store, 'wallet_review.go', 'err != nil || !there {', 'err != nil || !there && false {', 'TestWalletReviewPairs'),
        (http, 'ops_console.go', ' kyc.Lapsed,', '', 'TestOpsListener'),
        (store, 'ops_recovery.go', 'if at.Progress != underReview {', 'if at.Status != underReview {', 'TestOpsRecoveryCase'),
        (store, 'ops_recovery.go', 'case !d.Preview:', 'case false:', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'err != nil || len(left) == 0 {', 'err != nil || len(left) >= 0 {', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'case at.ReviewedBy == s.Actor:', 'case false:', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'case at.ApplicationID == "":', 'case false:', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', ' || !at.Current:', ':', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'at.UserStatus != "ACTIVE" || ', '', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'late.ConstraintName == "wallet_recovery_in_time"', 'late.ConstraintName != ""', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'late.ConstraintName == "wallet_recovery_in_time"', 'false && late != nil', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'err == nil && !same {', 'err == nil && !same && false {', 'TestOpsRecoveryDecision'),
        (store, 'ops_recovery.go', 'if r.Status == kyc.SecondExpired {', 'if false {', 'TestOpsRecoveryDecision'),
        (store, 'ops_wallet.go', 'if !s.ReviewsCustomers() {\n\t\treturn nil, opForbidden()\n\t}\n\tif q.Resource == "wallet-recovery" {\n', 'if !s.ReviewsCustomers() && q.Resource != "wallet-recovery" {\n\t\treturn nil, opForbidden()\n\t}\n\tif q.Resource == "wallet-recovery" {\n', 'TestOpsRecoveryCase'),
        (store, 'wallet_auth.go', 'Valid: who.sources[0].current != nil', 'Valid: true', 'TestOpsRecoveryLog'),
    ]:
        detect(*case)


def main():
    for case in SURFACES:
        detect(*case)
    wallet_codec()
    wallet_signin()
    wallet_security()
    wallet_kyc()
    kyc_review()
    wallet_console()
    wallet_submit()
    wallet_papers()
    wallet_channels()
    position_engine()
    order_contention()
    stable_settlement()
    client_ledger()
    obligation_review()
    monitor_facts()
    trade_party()
    books_rebook()
    board_stock()
    exchange_schema()
    bank_privacy()
    quote_rejections()
    dollar_warnings()
    deposit_details()
    deposit_opening()
    trace_reference()
    risk_fx_warnings()
    trace_paging()
    testnet_wake()
    testnet_book()
    public_routing()
    persistent_observations()
    trusted_receipts()
    local_wheel()
    venue_clock()
    window_uses()
    detect("internal/adapters/httpapi", "desk_reply.go", "Net: b.Net,", "Net: b.Bank,", "TestRiskNetWire")
    detect("internal/adapters/postgres", "ops_catalogue.go", "resource.Options = []string{}", "", "TestPolicyRatingReview")
    checkup_anchors()
    board_book_checks()
    item_stamps()
    pending_payments()
    preview_fiat()
    approved_pair()
    schedule_stamps()
    for case in PREFLIGHT:
        detect("internal/adapters/cex", *case)
    for case in AMOUNT:
        detect("internal/domain/amount", *case)
    detect("internal/adapters/postgres", "client_opening.go", "x.Verifier == s.Actor", "false", "TestClientOpeningAuthority")
    detect("internal/adapters/postgres", "client_opening.go", "!canOpenClientAccounts(s, x.Party)", "false", "TestClientOpeningAuthority")
    detect("internal/adapters/postgres", "client_opening.go", "prior != \"\" && prior != digest", "false", "TestClientOpening")
    detect("internal/adapters/postgres", "client_opening.go", "state.NowUs >= x.Policy.UntilUS", "state.NowUs > x.Policy.UntilUS", "TestClientOpening")
    detect("internal/adapters/postgres", "registry.go", "if len(out) > i && out[i].LedgerKey != item.LedgerKey", "if false && len(out) > i && out[i].LedgerKey != item.LedgerKey", "TestClientOpening")
    detect("internal/app/hedge", "dispatch.go", "context.WithDeadline(write, p.Deadline)",
           "context.WithCancel(write)", "TestWriteDeadlineCoversConnectionWait")
    detect("internal/domain/risk", "decision.go", "d.Mode == Forced || d.Mode == Stop || d.Mode == Expired || d.RouteBlocked",
           "d.Mode == Stop || d.RouteBlocked", "TestRouteBlockSurvivesQuote")
    detect("internal/domain/risk", "decision.go", "c.Revision < p.ConfigRevision", "false", "TestRouteBlockSurvivesQuote")
    detect("internal/adapters/wire", "trading.go", "limit.Cmp(last) <= 0", "limit.Cmp(last) < 0", "TestQuoteBands")
    simulator = "internal/adapters/simvenue"
    detect(simulator, "match.go", "if !s.fits(o, target) {", "if false && !s.fits(o, target) {",
           "TestNoPrecisionLossBeforeWrite")
    detect(simulator, "match.go", "if s.paused != nil &&", "if false && s.paused != nil &&",
           "TestNoInterleavingWhilePartial")
    pg = "internal/adapters/postgres"
    detect(pg, "execution.go", "value.Fixed(scale)", "value.Fixed(scale+1)", "TestCashAndPriceBounds")
    detect(pg, "execution.go", "fill.Fee.Sign() != 0", "fill.Fee.Sign() < 0", "TestExecutionTransactions")
    detect(pg, "facts.go", "len(whole)+len(part) <= 38", "len(whole)+len(part) <= 39", "TestPositiveDecimal")

    for old, new, test in [
        ('return Divide,', 'return Multiply,', 'TestFiatMatrix'),
        ('!v.FiatEnabled ||', '', 'TestFiatMatrix'),
        ('m.Inventory.Cmp(a.limit) > 0', 'm.Inventory.Cmp(a.limit) >= 0', 'TestNewAssetRequiresApproval'),
        ('m.Price.Cmp(a.lower) < 0', 'false', 'TestNewAssetRequiresApproval'),
        ('!s.PermitAnchor ||', '', 'TestNewAssetRequiresApproval'),
        ('scale != p.AmountScale ||', 'scale < -1 ||', 'TestFiatMatrix'),
        ('m.Asset != s.Asset ||', '', 'TestNewAssetRequiresApproval'),
    ]:
        detect("internal/domain/catalog", "catalog.go", old, new, test)

    for old, new, test in [
        ('now.Sub(s.At) >= p.TTL', 'now.Sub(s.At) > p.TTL', 'TestCompleteBook'),
        ('s.At.After(now) ||', '', 'TestCompleteBook'),
        ('level.Quantity.Cmp(quantity) >= 0', 'level.Quantity.Cmp(quantity) > 0', 'TestVisibleDepth'),
        ('w.Start <= now.UnixMicro()', 'w.Start < now.UnixMicro()', 'TestCalendarAndPause'),
    ]:
        detect("internal/domain/market", "market.go", old, new, test)

    for old, new, test in [
        ('s.closed || b.Session != s.ID()', 's.closed', 'TestReadinessRequiresFreshAuthority'),
        ('s.closed = true', 's.closed = false', 'TestReadinessRequiresFreshAuthority'),
        ('if !b.Covers(side, q)', 'if false && !b.Covers(side, q)', 'TestIndependentVenues'),
    ]:
        detect("internal/app/marketdata", "session.go", old, new, test)
    detect('internal/app/spot', 'evidence.go', 'if old != f {',
          'if false && old != f {', 'TestEvidence')
    detect("internal/adapters/cex", "json.go", "r > 127", "r > 65535", "TestAmbiguousReplyKeys")
    detect("internal/adapters/cex", "market.go", "elapsed < s.ReadTimeout", "elapsed <= s.ReadTimeout",
           "TestSlowConsumerCannotRefreshBufferedFrames")
    detect("internal/adapters/cex", "market.go", "last = book.Version", "last = book.Version; book.Version--",
           "TestLatestOnlyWhilePersisting")

    for file, old, new, test in [
        ("policy.go", "if !l.Verified {", "if false {", "TestPrepaid"),
        ("policy.go", "net.Sub(frozen)", "net.Add(frozen)", "TestPrepaid"),
        ("policy.go", "eligible.Mul(mult)", "eligible.Add(mult)", "TestPrepaid"),
        ("policy.go", "after.Cmp(s.Near) > 0", "after.Cmp(s.Near) >= 0", "TestNear"),
        ("policy.go", "now.UnixMicro() >= p.UntilUS", "now.UnixMicro() > p.UntilUS", "TestNear"),
        ("limits.go", "cash.Round(scale, amount.Ceiling)", "cash.Round(scale, amount.Floor)", "TestLimits"),
        ("limits.go", "direction = net.Neg()", "direction = net", "TestLimits"),
        ("limits.go", "grant.Sign() == 0 || ", "", "TestLimits"),
        ("limits.go", "quantity.Cmp(threshold) > 0", "quantity.Cmp(threshold) >= 0", "TestLimits"),
        ("limits.go", "dayAfter.Cmp(total) > 0", "dayAfter.Cmp(total) >= 0", "TestLimits"),
    ]:
        detect("internal/domain/capacity", file, old, new, test)
    detect(pg, "capacity.go", "!b.At.Before(a.ExpiresAt)", "b.At.After(a.ExpiresAt)", "TestAdmitAtomic")

    for file,old,new,test in [
        ('price.go','ok && venue != ""','ok && b.Sign()>0 && venue != ""','TestChooseFinalCustomerPrice'),
        ('price.go','len(levels) == 5','len(levels) == 6','TestSpecifiedSizeAndCaps'),
        ('price.go','!now.Before(b.ValidUntil)','now.After(b.ValidUntil)','TestInvalidMarketAndRules'),
        ('exact.go','total.Add(total, available)','total.Set(available)','TestLevelDepthAndSpreads'),
        ('exact.go','e.plan.PriceScale, e.side == Buy','e.plan.PriceScale, e.side == Sell','TestChooseFinalCustomerPrice'),
        ('exact.go','e.side == Buy && cmp > 0','e.side == Buy && cmp < 0','TestChooseFinalCustomerPrice'),
        ('exact.go','(e.side == Buy) ==','(e.side == Sell) ==','TestFXCostAndSide'),
        ('exact.go','e.plan.AmountScale, e.side == Buy','e.plan.AmountScale, e.side == Sell','TestBudgetSearchDoesNotAssumeSellAmountsIncrease'),
    ]:
        detect('internal/domain/pricing',file,old,new,test)
    for old,new,test in [
        ('mode = amount.Ceiling','mode = amount.Floor','TestLegMatrix'),
        ('Residual: residual','Residual: amount.Decimal{}.Max(residual)','TestLegMatrix'),
        ('prorate(q, tier.Spot.Rate)','prorate(tier.Quantity, tier.Spot.Rate)','TestLockedTierAndProRata'),
        ('if p.FXOp == catalog.Multiply','if p.FXOp == catalog.Divide','TestLegMatrix'),
        ('signed(cash, !buy), signed(usd, buy)','signed(cash, buy), signed(usd, buy)','TestLegMatrix'),
    ]:
        detect('internal/domain/legs','split.go',old,new,test)

    fx='internal/adapters/fx'
    for file, before, after, test in [
     ('dictionary.go','string(raw[len(body):]) !=','false && string(raw[len(body):]) !=','TestRejectMalformed'),
     ('dictionary.go','header(49) != binding.Sender ||','', 'TestRejectMalformed'),
     ('dictionary.go',' || body(108) != "30"','','TestRejectMalformed'),
     ('dictionary.go','body(123) != "Y" ||','','TestRejectMalformed'),
     ('replay.go','e.Next != c.gapUntil','e.Next < c.gapUntil','TestSequenceFailsClosed'),
     ('replay.go','e.SentAt.Before(c.last)','false','TestSequenceFailsClosed'),
     ('replay.go','defer func() { err = errors.Join(err, s.Close(ctx)) }()','', 'TestGapAndReopen'),
     ('replay.go','if err = observe(s, e.Sequence); err != nil','if err = observe(s, e.Sequence); false', 'TestReplayFailures'),
    ]:
     detect(fx,file,before,after,test)


    for file,old,new,test in [
        ('position.go','p.Realized.Add(pnl)','p.Realized.Sub(pnl)','TestPositionCrossAndWeightedCost'),
        ('position.go','p.Net.Mul(ask)','p.Net.Mul(bid)','TestPositionCrossAndWeightedCost'),
        ('position.go','m.At.Add(wait)','m.At.Add(wait+time.Microsecond)','TestPositionCrossAndWeightedCost'),
        ('position.go','j = order[i]', 'j = i', 'TestLateExecutionReducesOldestExposure'),
        ('position.go','lots[i].OpenedAt.Compare(lots[j].OpenedAt)','lots[i].DueAt.Compare(lots[j].DueAt)','TestLotOrderPreservesBookingAndTies'),
        ('position.go','return lots[i].OpenedAt.Compare(lots[j].OpenedAt)', 'if lots[i].OpenedAt.Equal(lots[j].OpenedAt) { return j-i }; return lots[i].OpenedAt.Compare(lots[j].OpenedAt)', 'TestLotOrderPreservesBookingAndTies'),
        ('position.go','next.Lots = slices.Clone(p.Lots)', 'next.Lots = p.Lots', 'TestLotOrderPreservesBookingAndTies'),
        ('position.go','return slices.DeleteFunc(lots,', 'slices.Reverse(lots); return slices.DeleteFunc(lots,', 'TestLotOrderPreservesBookingAndTies'),
        ('position.go','a.OpenedAt.Compare(b.OpenedAt)', 'a.DueAt.Compare(b.DueAt)', 'TestLotOrderPreservesBookingAndTies'),
        ('decision.go','d.Target.Abs().Sub(same)','d.Target.Abs().Add(same)','TestBandWaitAndProtection'),
        ('decision.go','same.Cmp(d.Net.Abs()) > 0','same.Cmp(d.Net.Abs()) > 1','TestBandWaitAndProtection'),
        ('decision.go','d.Target = excess.Max(expired).Min(n)','d.Target, _ = excess.Add(expired)','TestDueFIFOAndMinimum'),
        ('decision.go','!d.At.Before(lot.DueAt)','d.At.After(lot.DueAt)','TestDueFIFOAndMinimum'),
        ('decision.go','excess.Cmp(c.Minimum) >= 0','excess.Cmp(c.Minimum) > 0','TestDueFIFOAndMinimum'),
        ('decision.go','in.Bid.Cmp(d.LimitPrice) < 0','in.Bid.Cmp(d.LimitPrice) <= 0','TestBandWaitAndProtection'),
        ('decision.go','value.Cmp(c.MaxLossUSD.Neg()) <= 0','value.Cmp(c.MaxLossUSD.Neg()) < 0','TestLossAndControls'),
        ('decision.go','usd.Cmp(l.MaxUSD) >= 0','usd.Cmp(l.MaxUSD) > 0','TestLimits'),
        ('decision.go','net.Cmp(short.Neg()) <= 0','net.Cmp(short.Neg()) < 0','TestUSDGate'),
    ]:
        detect("internal/domain/risk",file,old,new,test)

    detect("internal/adapters/postgres","risk_control.go","q.Abs().Mul(m)","q.Mul(m)","TestEvaluateTransaction")
    for before,after,test in [
     ('quantity.Div(step, 0, amount.Floor)','quantity.Div(step, 0, amount.Ceiling)','TestSelectionAndFeeHold'),
     ('one.Add(r.FeeRate)','one.Sub(r.FeeRate)','TestSelectionAndFeeHold'),
     ('one.Sub(r.FeeRate)\n\t}', 'one.Add(r.FeeRate)\n\t}', 'TestSelectionAndFeeHold'),
     ('feePrice = b.Bids[0].Price','feePrice = limit','TestSelectionAndFeeHold'),
     ('price < 0','price > 0','TestSelectionAndFeeHold'),
     ('protected.Cmp(d.LimitPrice) > 0','protected.Cmp(d.LimitPrice) > 1','TestRefuseUnsafeOrUnavailable'),
     ('fixed.PositionRevision != d.Revision ||','', 'TestRefuseUnsafeOrUnavailable'),
     ('fixed.Order.Quantity.Cmp(reducible(d)) > 0','fixed.Order.Quantity.Cmp(reducible(d)) > 1','TestRefuseUnsafeOrUnavailable'),
     ('cap.Cmp(fixed.FeeCap) > 0','cap.Cmp(fixed.FeeCap) > 1','TestRefuseUnsafeOrUnavailable'),
    ]:
     detect('internal/app/hedge','plan.go',before,after,test)

    for file, before, after, test in [
        ('dispatch.go', '!now.Before(p.Deadline)', 'now.After(p.Deadline)', 'TestWriteBoundary'),
        ('dispatch.go', 'now.Before(p.Claimed) ||', '', 'TestWriteBoundary'),
        ('dispatch.go', 'reply.Order != o ||', '', 'TestWriteBoundary'),
        ('dispatch.go', 'defer leave()', '_ = leave', 'TestWriteBoundary'),
        ('report.go', 'r.Sequence > prev.Sequence+1', 'r.Sequence > prev.Sequence+5', 'TestReportEvidenceBoundaries'),
        ('report.go', 'r.Sequence <= prev.Sequence', 'r.Sequence < prev.Sequence-1', 'TestReportEvidenceBoundaries'),
        ('report.go', 'fees.Cmp(p.FeeCap) > 0', 'fees.Cmp(p.FeeCap) > 1', 'TestReportEvidenceBoundaries'),
        ('report.go', 'f.At.Nanosecond()%1000 != 0 ||', '', 'TestReportEvidenceBoundaries'),
        ('report.go', 'if !known[f.TradeID]', 'if true || !known[f.TradeID]', 'TestConfirmedRemainder'),
        ('report.go', 'left, cap = amount.Decimal{}, amount.Decimal{}', 'left, cap = left, cap', 'TestConfirmedRemainder'),
        ('report.go', 'prev.Terminal.Terminal() && !e.State.Terminal()', 'false && !e.State.Terminal()', 'TestReportEvidenceBoundaries'),
        ('report.go', 'prev.Terminal.Terminal() && !e.State.Terminal()', 'false && !e.State.Terminal()', 'TestReportAfterTheEnd'),
        ('report.go', 'if prev.State.Terminal() {', 'if false {', 'TestReportAfterTheEnd'),
        ('report.go', 'late := r.Channel == Manual && ', 'late := ', 'TestReportAfterTheEnd'),
        ('report.go', '&& e.State.Terminal() && e.Filled.Cmp(booked) > 0', '&& e.Filled.Cmp(booked) > 0', 'TestReportAfterTheEnd'),
        ('report.go', 'prev.Remote == "" && !late', 'prev.Remote == ""', 'TestReportAfterTheEnd'),
        ('report.go', 'prev.Announced = seen.Max(e.Filled)', '', 'TestReportAfterTheEnd'),
        ('report.go', 'if same {', 'if same && !prev.Review {', 'TestReportAfterTheEnd'),
        ('report.go', 'if same {', 'if same && prev.Remote != "" {', 'TestReportAfterTheEnd'),
        ('report.go', 'if same {', 'if e.Order == p.Order {', 'TestReportAfterTheEnd'),
        ('report.go', 'e.Order == p.Order && spot.ValidStatus(e)', 'spot.ValidStatus(e)', 'TestReportAfterTheEnd'),
        ('report.go', 'spot.ValidStatus(e) && token.MatchString(e.OrderID)', 'spot.ValidStatus(e)', 'TestReportAfterTheEnd'),
        ('report.go', 'booked := seen', 'booked := prev.Announced', 'TestReportEvidenceBoundaries'),
        ('report.go', ' || e.Filled.Cmp(seen) < 0', '', 'TestReportAfterTheEnd'),
        ('report.go', 'r.ExpectedVersion != prev.Version', 'r.ExpectedVersion < prev.Version', 'TestReportEvidenceBoundaries'),
    ]:
        detect("internal/app/hedge", file, before, after, test)

    # Authentication and browser boundaries
    for case in [
        ("internal/domain/identity", "identity.go", "p.Role == Trader || p.Role == Customer", "p.Role != Operator", "TestFiveRoles"),
        ("internal/domain/identity", "identity.go", "!slices.ContainsFunc(p.Accounts", "false && !slices.ContainsFunc(p.Accounts", "TestFiveRoles"),
        ("internal/domain/identity", "identity.go", "p.Role == OpsReader && !readGrant(g)", "false", "TestReadGrants"),
        ("internal/domain/identity", "identity.go", '"BALANCE_READ", "CHECKS_READ"',
         '"BALANCE_READ", "BALANCE_EXPORT", "CHECKS_READ"', "TestReadGrants"),
        ("internal/app/authn", "authn.go", "base64.RawURLEncoding.Strict()", "base64.RawURLEncoding", "TestTokenIsolation"),
        ("internal/adapters/password", "password.go", "subtle.ConstantTimeCompare(hash, c.Hash) != 1", "false && subtle.ConstantTimeCompare(hash, c.Hash) != 1", "TestPasswordAndFactor"),
        ("internal/adapters/password", "password.go", "previous|current == 0", "false && previous|current == 0", "TestPasswordAndFactor"),
        ("internal/adapters/password", "password.go", ' + "|" + user)', ')', "TestPasswordAndFactor"),
        ("internal/adapters/httpapi", "browser.go", "count != 1", "count < 1", "TestBrowserGuard"),
        ("internal/adapters/httpapi", "browser.go", "!t.Matches(string(h[0]))", "false", "TestBrowserGuard"),
        ("internal/adapters/httpapi", "browser.go", '!exactHeader(c, "Origin", b.Origin, c.IsGet())', "false", "TestBrowserGuard"),
        ("internal/adapters/httpapi", "browser.go", 'desc.ByJSONName(k)', 'desc.ByName(protoreflect.Name(k))', "TestWireErrors"),
        ("internal/adapters/httpapi", "session.go", "Secure; HttpOnly; SameSite=Strict", "Secure; SameSite=Lax", "TestSessionIsolation"),
        ("internal/adapters/postgres","permission.go","if written != 1", "if false && written != 1", "TestBusinessScopeAndRevocation"),
        ("internal/adapters/postgres","permission.go","row.Slid != (row.Admitted && slide)", "false && row.Slid != (row.Admitted && slide)", "TestSessionAdmissionLimits"),
        ("internal/adapters/postgres","desk.go","if quote {", "if quote || in.Task == desk.Place {", "TestDeskMarketLease"),
    ]:
        detect(*case)

    for case in [
        ('internal/app/hedge', 'control.go', 'a.At.Before(s.ChangedAt)', 'a.At.After(s.ChangedAt)', 'TestCompleteStopEvidence'),
        ('internal/app/hedge', 'control.go', 'len(s.Required) == 0 ||', '', 'TestCompleteStopEvidence'),
        ('internal/app/hedge', 'write_gate.go', 'len(g.active) == 0', 'len(g.active) >= 0', 'TestGateAdmission'),
        ('internal/app/hedge', 'write_gate.go', 'h.cancel()', '_ = h', 'TestGateAdmission'),
        ('internal/app/hedge', 'write_gate.go', '!g.lost &&', '', 'TestGateAdmission'),
        ('internal/app/hedge', 'write_gate.go', 'c.Revision < prev.Revision', 'c.Revision+1 < prev.Revision', 'TestGateSyncFailure'),
        ('internal/app/hedge', 'recovery.go', 'p.Attempt >= r.Policy.EscalateAttempts', 'p.Attempt > r.Policy.EscalateAttempts', 'TestPrimaryReadBackoff'),
        ('internal/app/hedge', 'recovery.go', 'p.Started.Sub(p.Dispatched) >= r.Policy.EscalateAfter', 'p.Started.Sub(p.Dispatched) > r.Policy.EscalateAfter', 'TestPrimaryReadBackoff'),
        ('internal/app/hedge', 'recovery.go', 'wait *= 2', 'wait *= 3', 'TestPrimaryReadBackoff'),
        ('internal/app/hedge', 'report.go', 'stop(prev, Verify, "NO_EVIDENCE")', 'stop(prev, Alert, "NO_EVIDENCE")', 'TestPrimaryReadBackoff'),
        ('internal/domain/orders', 'orders.go', 't.Used.Add(q)', 'q.Add(t.Used.Neg())', 'TestCumulativeTerms'),
        ('internal/domain/orders', 'orders.go', '!now.Before(t.ExpiresAt)', 'now.After(t.ExpiresAt)', 'TestCumulativeTerms'),
        ('internal/domain/orders', 'orders.go', 'price != l.Price', 'false && price != l.Price', 'TestCumulativeTerms'),
        ('internal/domain/orders', 'orders.go', 'proposed.Cmp(rate) < 0', 'proposed.Cmp(rate) < -1', 'TestAdjustmentAndInventory'),
        ('internal/domain/orders', 'routes.go', 'change.Cmp(headroom) > 0', 'change.Cmp(headroom) > 1', 'TestProjectedRisk'),
        ('internal/domain/orders', 'routes.go', 'after.Cmp(limit.MaxUSD) > 0', 'after.Cmp(limit.MaxUSD) > 1', 'TestProjectedRisk'),
        ('internal/domain/orders', 'routes.go', 'next.Cmp(short.Neg()) < 0', 'next.Cmp(short.Neg()) < -1', 'TestProjectedRisk'),
        ('internal/adapters/postgres', 'orders_quote.go', 'if !g.At.Before(t.ExpiresAt)', 'if g.At.After(t.ExpiresAt)', 'TestOrderUnitCommitGuards'),
        ('internal/adapters/postgres', 'orders_place.go', 'r.Replay = true', 'r.Replay = false', 'TestOrderUnitReplay'),
        ('internal/adapters/postgres', 'orders_place.go', 'q.manual && !s.CanAdjust', 'q.manual && false', 'TestOrderUnitCommitGuards'),
        ('internal/adapters/postgres', 'orders_read.go', 'c = orderCursor{}', 'c.Scope = binding', 'TestOrderUnitRead'),
        ('internal/domain/funding', 'proof.go', '!p.Verified ||', 'false && !p.Verified ||', 'TestManualProof'),
        ('internal/domain/funding', 'proof.go', 'p.pair("D", "MARGIN"', 'p.pair("D", "CLIENT"', 'TestManualProof'),
        ('internal/domain/funding', 'proof.go', 'p.pair("D", "CLIENT", p.Institution', 'p.pair("C", "CLIENT", p.Institution', 'TestManualProof'),
        ('internal/domain/funding', 'proof.go', 'p.pair("C", "VENUE"', 'p.pair("D", "VENUE"', 'TestManualProof'),
        ('internal/domain/funding', 'proof.go', 'p.Currency == p.Received.Currency', 'false && p.Currency == p.Received.Currency', 'TestManualProof'),
        ('internal/adapters/postgres', 'funding.go', 'if origin.Kind == string(funding.Deposit)', 'if false && origin.Kind == string(funding.Deposit)', 'TestCashCorrections'),
        ('internal/domain/settlement', 'settlement.go', 's.Received.Add(c.Delta)', 's.Received.Sub(c.Delta)', 'TestTwoSidedSettlement'),
        ('internal/domain/settlement', 'settlement.go', 's.Review = "EARLY_DELIVERY"', 's.Review = ""', 'TestLateEarlyAndRejected'),
        ('internal/domain/settlement', 'settlement.go', 'if !old && !now.Before(s.Deadline)', 'if !old && now.After(s.Deadline)', 'TestLateEarlyAndRejected'),
        ('internal/domain/settlement', 'settlement.go', 's.Released = s.Review == "" && s.Received == s.Receivable && s.Delivered == s.Payable', 's.Released = s.Review == "" && s.Received == s.Receivable', 'TestTwoSidedSettlement'),
        ('internal/domain/settlement', 'settlement.go', 'effect = Restore', 'effect = Hold', 'TestTwoSidedSettlement'),
        ('internal/domain/settlement', 'settlement.go', 's.Review = "REVERSED"', 's.Review = ""', 'TestTwoSidedSettlement'),
    ]:
        detect(*case)

    for case in [
        # OC15: the rules of the wallet reconciliation.
        ("internal/domain/walletrecon", "pool.go", "return []Pool{token, coin}", "return []Pool{token}", "TestChannelReconGas"),
        ("internal/domain/walletrecon", "pool.go", "\t\tall = append(all, b.Pool)", "\t\t_ = b", "TestChannelReconBookedUnconfigured"),
        ("internal/domain/walletrecon", "pool.go", "\t\tall = append(all, o.Pool)", "\t\t_ = o", "TestChannelReconUnknownVault"),
        ("internal/domain/walletrecon", "pool.go", "\t\tall = append(all, l.Pool)", "\t\t_ = l", "TestChannelReconBookedUnconfigured"),
        ("internal/domain/walletrecon", "pool.go", "\t\tall = append(all, d.Pool)", "\t\t_ = d", "TestChannelReconBookedUnconfigured"),
        ("internal/domain/walletrecon", "pool.go", "p.Vault == Hot || p.Vault == Cold", "p.Vault != \"\"", "TestChannelReconUnknownVault"),
        ("internal/domain/walletrecon", "pool.go", "return p.check() != check", "return false && p.check() != check", "TestChannelReconUnconfigured"),
        ("internal/domain/walletrecon", "pool.go", "\"SOL\": 9, \"ETH\": 18", "\"SOL\": 9, \"ETH\": 8", "TestChannelReconScale"),
        ("internal/domain/walletrecon", "compare.go", "unique(in.Outside, func(o Outside) Pool { return o.Pool })", "unique(in.Outside, func(o Outside) Pool { o.Network = \"ERC20\"; return o.Pool })", "TestChannelReconNetworks"),
        ("internal/domain/walletrecon", "compare.go", "unique(in.Outside, func(o Outside) Pool { return o.Pool })", "unique(in.Outside, func(o Outside) Pool { o.Account = \"va-1\"; return o.Pool })", "TestChannelReconAccounts"),
        ("internal/domain/walletrecon", "compare.go", "unique(in.Outside, func(o Outside) Pool { return o.Pool })", "unique(in.Outside, func(o Outside) Pool { o.Vault = Hot; return o.Pool })", "TestChannelReconVaults"),
        ("internal/domain/walletrecon", "compare.go", "difference := m.sub(out.Posted, own)", "posted := out.Posted\n\t\tif out.InTransit != nil {\n\t\t\tposted = m.add(posted, *out.InTransit)\n\t\t}\n\t\tdifference := m.sub(posted, own)", "TestChannelReconInTransit"),
        ("internal/domain/walletrecon", "compare.go", "difference := m.sub(out.Posted, own)", "posted := out.Posted\n\t\tif out.Held != nil {\n\t\t\tposted = m.sub(posted, *out.Held)\n\t\t}\n\t\tdifference := m.sub(posted, own)", "TestChannelReconInTransit"),
        ("internal/domain/walletrecon", "compare.go", "items = append(append(items, account), found...)", "items = append(items, account)\n\t\tif difference.Sign() != 0 {\n\t\t\titems = append(items, found...)\n\t\t}", "TestChannelReconOffsetLines"),
        ("internal/domain/walletrecon", "compare.go", "account.State = i.State", "_ = i.State", "TestChannelReconOffsetLines"),
        ("internal/domain/walletrecon", "compare.go", "i.State == Different || i.State == Unbooked && account.State == Matched", "i.State != Matched", "TestPoolCarriesTheWorst"),
        ("internal/domain/walletrecon", "compare.go", "out.Step != nil && m.sub(out.Posted, out.Step.Posted) != out.Step.Listed", "false && m.sub(out.Posted, out.Step.Posted) != out.Step.Listed", "TestChannelReconStep"),
        ("internal/domain/walletrecon", "compare.go", "case Payout, ChannelCost:\n\t\treturn -1", "case Payout:\n\t\treturn -1\n\tcase ChannelCost:\n\t\treturn 1", "TestChannelReconListed"),
        ("internal/domain/walletrecon", "compare.go", "\treturn group{l.Pool, l.Kind, l.Subject, 0}", "\tif l.Kind == ChannelCost {\n\t\tl.Kind = Payout\n\t}\n\treturn group{l.Pool, l.Kind, l.Subject, 0}", "TestChannelReconCostSplit"),
        ("internal/domain/walletrecon", "compare.go", "\t\treturn group{l.Pool, l.Kind, \"\", l.ID}", "\t\treturn group{l.Pool, Deposit, \"\", 0}", "TestChannelReconUnknownPayout"),
        ("internal/domain/walletrecon", "compare.go", "limit > 0 && age >= -skew && age <= limit", "age >= -skew && (limit <= 0 || age <= limit)", "TestChannelReconStale"),
        ("internal/domain/walletrecon", "compare.go", "limit > 0 && age >= -skew && age <= limit", "limit > 0 && age <= limit", "TestChannelReconStale"),
        ("internal/domain/walletrecon", "compare.go", "l.At.Before(first.At)", "l.At.After(first.At)", "TestChannelReconPendingLate"),
        ("internal/domain/walletrecon", "compare.go", "since = doc.At", "_ = doc.At", "TestChannelReconAhead"),
        ("internal/domain/walletrecon", "compare.go", "case l.Cut > 0 && l.Cut <= out.Cut:", "case l.Cut >= 0 && l.Cut <= out.Cut:", "TestChannelReconAhead"),
        ("internal/domain/walletrecon", "compare.go", "case l.Cut > 0 && l.Cut <= out.Cut:", "case l.Cut > 0:", "TestChannelReconAhead"),
        ("internal/domain/walletrecon", "compare.go", "case doc.Dispute != \"\":", "case doc.Dispute != \"\" && false:", "TestChannelReconPending"),
        ("internal/domain/walletrecon", "compare.go", "case booked.Sign() != 0 && booked.Sign() != key.kind.inward():", "case booked.Sign() != 0 && booked.Sign() != key.kind.inward() && false:", "TestChannelReconAhead"),
        ("internal/domain/walletrecon", "compare.go", "\treturn cmp.Or(doc.Pending, Divergent)", "\treturn cmp.Or(doc.Pending, KYTPending)", "TestChannelReconPending"),
        ("internal/domain/walletrecon", "compare.go", "\tcase booked.Sign() != 0:\n\t\treturn Divergent", "\tcase booked.Sign() != 0 && false:\n\t\treturn Divergent", "TestChannelReconListed"),
        ("internal/domain/walletrecon", "compare.go", "case l.Payout != \"\" || l.Kind == Payout:\n\t\treturn UnknownPayout", "case l.Payout != \"\" || l.Kind == Payout:\n\t\treturn PayoutListed", "TestChannelReconUnknownPayout"),
        ("internal/domain/walletrecon", "compare.go", "l.Place == Platform && l.Kind == Deposit", "l.Kind == Deposit", "TestChannelReconUnknownPayout"),
        ("internal/domain/walletrecon", "compare.go", "case out.Cut == 0:\n\t\treturn NotListed", "case out.Cut == 0:\n\t\treturn \"\"", "TestChannelReconPoolGone"),
        ("internal/domain/walletrecon", "compare.go", "case !within(r.CutAt.Sub(out.AsOf), r.Limits.Statement):", "case false && !within(r.CutAt.Sub(out.AsOf), r.Limits.Statement):", "TestChannelReconPoolGone"),
        ("internal/domain/walletrecon", "compare.go", "late < 0 || ", "", "TestReconLateClose"),
        ("internal/domain/walletrecon", "compare.go", "case r.closing() && (l.Cut > 0 && l.Cut <= out.Completed || l.At.After(out.AsOf)):", "case r.closing():", "TestReconNextDayProof"),
        ("internal/domain/walletrecon", "compare.go", "case r.closing() && (l.Cut > 0 && l.Cut <= out.Completed || l.At.After(out.AsOf)):", "case l.Cut > 0 && l.Cut <= out.Completed || l.At.After(out.AsOf):", "TestReconFirstCut"),
        ("internal/domain/walletrecon", "compare.go", "case r.closing() && (l.Cut > 0 && l.Cut <= out.Completed || l.At.After(out.AsOf)):", "case r.closing() && l.Cut > 0 && l.Cut <= out.Completed:", "TestReconNextDayProof"),
        ("internal/domain/walletrecon", "compare.go", "\t\tif ahead.Abs().Cmp(after.Abs()) < 0 {\n\t\t\tlater = ahead\n\t\t}\n", "", "TestReconNextDayProof"),
        ("internal/domain/walletrecon", "compare.go", "own := m.sub(book.Balance, moved)", "own := m.add(book.Balance, amount.Decimal{})\n\t\t_ = moved", "TestReconFirstCut"),
        ("internal/domain/walletrecon", "day.go", "at.In(loc).Date()", "at.In(map[bool]*time.Location{true: time.UTC, false: loc}[true]).Date()", "TestReconBusinessDay"),
        ("internal/domain/walletrecon", "day.go", "end := time.Date(y, m, d+1, 0, 0, 0, 0, loc)", "end := time.Date(y, m, d, 0, 0, 0, 0, loc).Add(24 * time.Hour)", "TestReconDayLength"),
        ("internal/domain/walletrecon", "day.go", "h+m+s != 0", "h+m+s < 0", "TestReconDayLength"),
        ("internal/domain/walletrecon", "result.go", "\tcase n.Missing > 0:\n\t\treturn Incomplete\n\tcase n.Differences > 0:\n\t\treturn Unequal", "\tcase n.Differences > 0:\n\t\treturn Unequal\n\tcase n.Missing > 0:\n\t\treturn Incomplete", "TestResultOrder"),
        ("internal/domain/walletrecon", "result.go", "\t\treturn Waiting\n", "\t\treturn Equal\n", "TestResultOrder"),
        ("internal/domain/walletrecon", "result.go", "\treturn NoItems\n", "\treturn Equal\n", "TestResultOrder"),
        ("internal/domain/walletrecon", "result.go", "case i.Reason == \"\":\n", "case i.Reason == \"\" && false:\n", "TestChannelReconPending"),
        ("internal/domain/walletrecon", "result.go", "\t\t\tn.Missing++\n\t\t\tcontinue", "\t\t\tn.Missing++", "TestChannelReconUnknownVault"),
        ("internal/domain/walletrecon", "result.go", "string(i.State), string(i.Reason)}", "string(i.Reason)}", "TestReconPendingTurns"),
        ("internal/domain/walletrecon", "result.go", "\t\treturn \"-\"\n", "\t\treturn \"0\"\n", "TestBalanceUnreported"),
        ("internal/domain/walletrecon", "result.go", "\tslices.Sort(lines) // The", "\tslices.Sort(lines[:0]) // The", "TestReconUnchanged"),
        ("internal/domain/walletrecon", "result.go", "fmt.Sprint(i.Transfer),", "fmt.Sprint(i.Transfer, i.Cut),", "TestReconUnchanged"),
        ("internal/domain/walletrecon", "result.go", "string(o.Result), fmt.Sprint(policy)}", "string(o.Result)}", "TestDigestCovers"),
        ("internal/domain/walletrecon", "result.go", "\tm.err = cmp.Or(m.err, err)\n", "\t_ = cmp.Or(m.err, err)\n", "TestNothingIsRounded"),
        ("internal/domain/walletrecon", "cover.go", "\tif a.Category != \"CLIENT\" {", "\tif a.Category == \"TRADING\" {\n\t\treturn true, nil\n\t}\n\tif a.Category != \"CLIENT\" {", "TestCoverageTrading"),
        ("internal/domain/walletrecon", "cover.go", "\tcase \"wallet_recovery\":\n\t\treturn false, nil", "\tcase \"wallet_recovery\":\n\t\treturn true, nil", "TestCoverageRecovery"),
        ("internal/domain/walletrecon", "cover.go", "\"wallet_withdraw_frozen\", \"wallet_compliance_hold\":\n\t\treturn true, nil", "\"wallet_withdraw_frozen\":\n\t\treturn true, nil\n\tcase \"wallet_compliance_hold\":\n\t\treturn false, nil", "TestCoverageHeld"),
        ("internal/domain/walletrecon", "cover.go", "\treturn false, ErrInvalid // A", "\treturn false, nil // A", "TestCoverageRefuses"),
        ("internal/domain/walletrecon", "cover.go", "\t\tif barred[currency] {", "\t\tif barred[currency] && false {", "TestCoverageMissing"),
        ("internal/domain/walletrecon", "cover.go", "\t\t\t\tbarred[i.Currency] = true", "\t\t\t\t_ = i.Currency", "TestCoverageMissing"),
        ("internal/domain/walletrecon", "cover.go", "if i.State == Matched || i.State == Unbooked {", "if i.State == Matched {", "TestCoverageBookValue"),
        ("internal/domain/walletrecon", "cover.go", "assets[i.Currency] = m.add(assets[i.Currency], *i.Book)\n\t\t\t} else", "assets[i.Currency] = m.add(assets[i.Currency], *i.Outside)\n\t\t\t} else", "TestCoverageBookValue"),
        ("internal/domain/walletrecon", "cover.go", "\t\t\t\tif i.Reason == NextDay {", "\t\t\t\tif i.Reason == NextDay && false {", "TestCoverageBookValue"),
        ("internal/domain/walletrecon", "cover.go", "assets[currency].Cmp(debt) < 0", "assets[currency].Cmp(debt) < -1", "TestCoverageConvert"),
        ("internal/domain/walletrecon", "cover.go", "short := Reason(\"\")\n\t\tif assets[currency].Cmp(debt) < 0", "sum := amount.Decimal{}\n\t\tfor c := range needed {\n\t\t\tsum = m.add(sum, m.sub(assets[c], owed[c]))\n\t\t}\n\t\tshort := Reason(\"\")\n\t\tif sum.Sign() < 0", "TestCoverageCurrencies"),
        ("internal/domain/walletrecon", "cover.go", "if a.Balance != a.Entries {", "if false && a.Balance != a.Entries {", "TestCoverageLedger"),
        ("internal/domain/walletrecon", "cover.go", "if totals[currency].Sign() != 0 {", "if false && totals[currency].Sign() != 0 {", "TestCoverageLedger"),
        ("internal/domain/walletrecon", "cover.go", "\tif idle && len(debts) == 0 {", "\tif idle && len(debts) >= 0 {", "TestCoverageUnconfigured"),
        ("internal/domain/walletrecon", "compare.go", "\t\tswitch {\n\t\tcase unlisted.Sign() != 0", "\t\tif unlisted.Abs().Cmp(m.keep(amount.Parse(\"0.01\", 2))) <= 0 {\n\t\t\tunlisted = amount.Decimal{}\n\t\t}\n\t\tswitch {\n\t\tcase unlisted.Sign() != 0", "TestChannelReconCent"),
        ("internal/domain/walletrecon", "compare.go", "\t\tswitch {\n\t\tcase unlisted.Sign() != 0", "\t\tunlisted = m.keep(unlisted.Round(8, amount.TowardZero))\n\t\tswitch {\n\t\tcase unlisted.Sign() != 0", "TestChannelReconScale"),
        ("internal/domain/walletrecon", "compare.go", "\t\tswitch {\n\t\tcase unlisted.Sign() != 0", "\t\tif len(found) > 0 {\n\t\t\tunlisted = amount.Decimal{}\n\t\t}\n\t\tswitch {\n\t\tcase unlisted.Sign() != 0", "TestChannelReconPendingAndGap"),
        ("internal/domain/walletrecon", "compare.go", "if out.Base != nil {\n\t\t\tstart", "if false {\n\t\t\tstart", "TestReconBase"),
        ("internal/domain/walletrecon", "compare.go", "start, held = out.Base.Posted, out.Base.Posted", "start, held = out.Base.Posted, book.Opening", "TestReconBase"),
        ("internal/domain/walletrecon", "compare.go", "start, held = out.Base.Posted, out.Base.Posted", "start, held = out.Opening, out.Base.Posted", "TestReconBase"),
        ("internal/domain/walletrecon", "compare.go", "l.Cut <= o.Base.Cut {", "l.Cut < o.Base.Cut {", "TestReconBaseChanged"),
        ("internal/domain/walletrecon", "compare.go", "o.Base != nil && l.Cut > 0 && l.Cut", "o.Base != nil && l.Cut", "TestReconBaseUnlisted"),
        ("internal/domain/walletrecon", "compare.go", "m.sub(unlisted, m.sub(listed, settled))", "m.sub(unlisted, listed)", "TestReconBaseChanged"),
        ("internal/domain/walletrecon", "compare.go", "m.sub(documents[key].Booked, settled)", "documents[key].Booked", "TestReconBaseChanged"),
        ("internal/domain/walletrecon", "compare.go", "b.Cut > o.Cut || ", "", "TestReconBaseRefused"),
        ("internal/domain/walletrecon", "compare.go", "b.Cut < 1 || b.Cut", "b.Cut", "TestReconBaseRefused"),
        ("internal/domain/walletrecon", "compare.go", " || !exact(o.Currency, b.Posted))", ")", "TestReconBaseRefused"),
        ("internal/domain/walletrecon", "compare.go", "case out.Opening != book.Opening:", "case false && out.Opening != book.Opening:", "TestChannelReconOpening"),
        ("internal/domain/walletrecon", "compare.go", "unlisted.Sign() != 0 || undocumented.Sign() != 0 ||", "unlisted != undocumented ||", "TestChannelReconLeftOut"),
        ("internal/domain/walletrecon", "compare.go", "unlisted.Sign() != 0 || undocumented.Sign() != 0 ||", "unlisted.Sign() != 0 ||", "TestChannelReconLeftOut"),
        ("internal/domain/walletrecon", "compare.go", "unlisted.Sign() != 0 || undocumented.Sign() != 0 ||", "undocumented.Sign() != 0 ||", "TestChannelReconLeftOut"),
        ("internal/domain/walletrecon", "compare.go", "slices.Contains(patient, item.Reason) && within(now.Sub(since), r.Limits.Pending[item.Reason])", "slices.Contains(patient, item.Reason) && !since.IsZero()", "TestChannelReconPendingLate"),
        ("internal/domain/walletrecon", "compare.go", "slices.Contains(patient, item.Reason) && within(now.Sub(since), r.Limits.Pending[item.Reason])", "slices.Contains(patient, item.Reason) && since.IsZero()", "TestChannelReconPending"),
        ("internal/domain/walletrecon", "compare.go", "\t\tnow = out.AsOf", "\t\t_ = out.AsOf", "TestReconNextDayOverdue"),
        ("internal/domain/walletrecon", "compare.go", "!configured[p] && !book.Used && book.Balance.Sign() == 0 && out.Cut", "!configured[p] && out.Cut", "TestChannelReconBookedUnconfigured"),
        ("internal/domain/walletrecon", "compare.go", "out.Cut == 0 && len(groups[p]) == 0 {", "out.Cut == 0 && len(groups[p]) == 0 && false {", "TestChannelReconOnlyOpened"),
        ("internal/domain/walletrecon", "compare.go", "out.Cut == 0 && len(groups[p]) == 0 {", "out.Cut == 0 {", "TestChannelReconBookedUnconfigured"),
        ("internal/domain/walletrecon", "compare.go", "\tif len(items) == 0 {", "\tif len(items) == 0 && false {", "TestChannelReconUnconfigured"),
        ("internal/domain/walletrecon", "compare.go", "max(late, read) > r.Limits.Window", "read > r.Limits.Window", "TestReconLateClose"),
        ("internal/domain/walletrecon", "compare.go", "max(late, read) > r.Limits.Window", "late > r.Limits.Window", "TestReconAfterWindow"),
        ("internal/domain/walletrecon", "compare.go", " || late-read > skew", "", "TestReconAfterWindow"),
        ("internal/domain/walletrecon", "compare.go", "r.Limits.Window <= 0 || max(late, read) > r.Limits.Window", "r.Limits.Window > 0 && max(late, read) > r.Limits.Window", "TestReconNoWindow"),
        ("internal/domain/walletrecon", "compare.go", "o.First != (o.Step == nil) ||", "o.First && o.Step != nil ||", "TestChannelReconStepUnknown"),
        ("internal/domain/walletrecon", "compare.go", " && !overdue {", " && (!overdue || true) {", "TestReconNextDayOverdue"),
        ("internal/domain/walletrecon", "compare.go", "overdue := doc.At.Before(out.AsOf) && !within", "overdue := !within", "TestReconNextDayOverdue"),
        ("internal/domain/walletrecon", "pool.go", " || p.Environment != environment", "", "TestReconOneEnvironment"),
        ("internal/domain/walletrecon", "result.go", "\tif m.err != nil {\n\t\treturn Outcome{}, m.err", "\tif m.err != nil {\n\t\treturn o, m.err", "TestNothingIsRounded"),
        ("internal/domain/walletrecon", "cover.go", "needed[held[0]] = needed[held[0]] || o.Result == Failed", "needed[held[0]] = needed[held[0]] || o.Result == Failed && used[held[0]]", "TestCoverageMissing"),
        ("internal/domain/walletrecon", "cover.go", "\t\t\t\tneeded[currency] = needed[currency] || used[currency]\n\t\t\t\topen", "\t\t\t\topen", "TestCoverageMissing"),
        ("internal/domain/walletrecon", "cover.go", "\t\t\ti.Level, i.Kind = IndicatorLevel, Existence\n", "\t\t\tif i.State == Missing {\n\t\t\t\tbarred[held[0]] = true\n\t\t\t}\n\t\t\ti.Level, i.Kind = IndicatorLevel, Existence\n", "TestCoverageMissing"),
        ("internal/domain/walletrecon", "cover.go", "apart = apart || books[currency] != kept[[2]string{category, currency}]", "apart = apart || false && books[currency] != kept[[2]string{category, currency}]", "TestCoverageSameBooks"),
        ("internal/domain/walletrecon", "cover.go", "apart = apart || balance.Sign() != 0", "_ = balance", "TestCoverageSameBooks"),
        ("internal/domain/walletrecon", "cover.go", "if i.Level != LineLevel || i.Reason == NextDay {", "if i.Level != LineLevel {", "TestCoverageBookValue"),
        ("internal/domain/walletrecon", "cover.go", "!bank.CutAt.Equal(r.CutAt) || ", "", "TestCoverageSameCut"),
        ("internal/domain/walletrecon", "cover.go", "!custody.CutAt.Equal(r.CutAt) || ", "", "TestCoverageSameCut"),
        ("internal/domain/walletrecon", "cover.go", "bank.Environment != r.Environment || ", "", "TestCoverageSameCut"),
        ("internal/domain/walletrecon", "cover.go", " || custody.Environment != r.Environment", "", "TestCoverageSameCut"),
        ('internal/domain/recon', 'rate.go', 'gap.Sign() >= 0', 'gap.Sign() > 0', 'TestRebuildSpread'),
        ('internal/domain/recon', 'rate.go', 'unit.RatString() != string(x.UnitCost)', 'false && unit.RatString() != string(x.UnitCost)', 'TestRebuildSpread'),
        ('internal/domain/recon', 'recon.go', 'b.Sub(a)', 'a.Sub(b)', 'TestMatching'),
        ('internal/domain/recon', 'recon.go', 'reason = "MISSING_EXTERNAL"', 'reason = "DIFFERENCE"', 'TestMatching'),
        ('internal/domain/recon', 'recon.go', 's.CutUS != c.At.UnixMicro()', 'false && s.CutUS != c.At.UnixMicro()', 'TestMatching'),
        ('internal/domain/recon', 'recon.go', 'n.Expected > 0', 'n.Expected >= 0', 'TestReconInput'),
        ('internal/domain/recon', 'statement.go', 'p.ObservedUS < p.CutUS', 'false && p.ObservedUS < p.CutUS', 'TestSampleChain'),
        ('internal/domain/recon', 'statement.go', 'i.EffectiveUS > cutUS', 'false && i.EffectiveUS > cutUS', 'TestSampleChain'),
        ('internal/domain/recon', 'statement.go', 'i.Value == strconv.FormatInt(i.EffectiveUS, 10)', 'i.Value != "" || i.Value == strconv.FormatInt(i.EffectiveUS, 10)', 'TestStatementPointInTime'),
        ('internal/domain/recon', 'statement.go', 'i.EffectiveUS < 1', 'i.EffectiveUS < 0', 'TestStatementPointInTime'),
        ('internal/domain/recon', 'statement.go', 'i.EffectiveUS == cutUS', 'i.EffectiveUS <= cutUS', 'TestStatementPointInTime'),
        ('internal/domain/recon', 'statement.go', 'case "BALANCE", "BROKER":', 'case "BALANCE":', 'TestStatementPointInTime'),
        ('internal/domain/recon', 'statement.go', 'case "BALANCE", "BROKER":', 'case "BROKER":', 'TestStatementPointInTime'),
        ('internal/domain/recon', 'statement.go', '!item.MatchesCut(p.CutUS)', 'false', 'TestStatementPointInTime'),
        ('internal/domain/recon', 'statement.go', 'p.Sequence > 1 && !ValidRef(p.Previous)', 'p.Sequence > 2 && !ValidRef(p.Previous)', 'TestSampleChain'),
        ('internal/domain/recon', 'statement.go', 'if item != old {', 'if false && item != old {', 'TestSampleChain'),
        ('internal/adapters/statement', 'sample.go', 'when != strconv.FormatInt(ts, 10)', 'false && when != strconv.FormatInt(ts, 10)', 'TestRedactedProfiles'),
    ]:
        detect(*case)

    for case in [
        ('internal/adapters/cex', 'symbol.go', '!s.IsSpotTradingAllowed ||', '', 'TestBinanceSymbolRules'),
        ('internal/adapters/cex', 'symbol.go', 's.Status != "TRADING"', 'false', 'TestBinanceSymbolRules'),
        ('internal/adapters/cex', 'symbol.go', '!slices.Contains(s.OrderTypes, "LIMIT")', '!slices.Contains(s.OrderTypes, "MARKET")', 'TestBinanceSymbolRules'),
        ('internal/adapters/cex', 'symbol.go', 'if seen[f.FilterType] {', 'if false {', 'TestBinanceSymbolRules'),
        ('internal/adapters/cex', 'symbol.go', 's.Symbol != base+quote', 'false', 'TestBinanceSymbolRules'),
        ('internal/app/hedge', 'plan.go', 'r.FeeBasis.Valid() &&', '', 'TestApprovedReceiptFees'),
        ('internal/app/hedge', 'plan.go', 'fixed.FeeBasis != r.FeeBasis ||', '', 'TestApprovedReceiptFees'),
        ('internal/app/hedge', 'plan.go', 'limit.Div(factor, amount.MaxScale, amount.Ceiling)', 'limit.Mul(factor)', 'TestApprovedReceiptFees'),
        ('internal/app/hedge', 'plan.go', 'if p.FeeBasis == ReceiptFee {', 'if false {', 'TestApprovedReceiptFees'),
        ('internal/app/hedge', 'plan.go', 'notional = aligned', 'notional = limit', 'TestApprovedReceiptFees'),
        ('internal/app/hedge', 'report.go', 'spent = amount.Decimal{}', 'spent = fee', 'TestApprovedReceiptFees'),
        ('internal/app/hedge', 'report.go', 'f.Fee.Cmp(allowance) > 0', 'f.Fee.Cmp(allowance) < 0', 'TestApprovedReceiptFees'),
        ('internal/app/hedge', 'report.go', 'f.FeeAsset != asset', 'f.FeeAsset == asset', 'TestApprovedReceiptFees'),
        ('internal/domain/risk', 'position.go', 'f.Quantity.Sub(f.Fee)', 'f.Quantity.Add(f.Fee)', 'TestFeeTakenFromAcquiredBase'),
        ('internal/adapters/postgres', 'external_proofs.go', 'orderID != "H-"+strconv.FormatInt(n, 10)', 'false', 'TestExternalRead'),
        ('internal/adapters/postgres', 'external_proofs.go', 'order != n ||', 'order < 0 ||', 'TestExternalRead'),
        ('internal/adapters/postgres', 'external_proofs.go', 'latest.Verifier == actor', 'false', 'TestExternalReviewAuthority'),
        ('internal/adapters/postgres', 'external_proofs.go', 'latest.ProofRef != proof', 'false', 'TestExternalReviewAuthority'),
        ('internal/adapters/postgres', 'external_proofs.go', '!identifier.MatchString(t.TradeID)', 'false', 'TestExternalProofCodec'),
        ('internal/adapters/postgres', 'external_proofs.go', 'doc.Trades = append(doc.Trades,', 'doc.Trades = append(doc.Trades[:0],', 'TestExternalProofCodec'),
        ('internal/adapters/postgres', 'external_proofs.go', 't.FeeAsset = ""', 't.FeeAsset = "BAD"', 'TestExternalProofCodec'),
        ('internal/adapters/postgres', 'external_proofs.go', 'ExpectedVersion: x.prior.Version', 'ExpectedVersion: x.prior.Version+1', 'TestExternalReviewAuthority'),
    ]:
        detect(*case)
    detect("internal/adapters/cex","batch.go","c.retired.Store(true)","c.retired.Store(false)","TestBatchWaterlineAndRetirement")

    for case in [
        ('internal/adapters/cex', 'bitstamp.go', '!hmac.Equal(mac,', 'false && !hmac.Equal(mac,', 'TestBitstampRefusalAuthority'),
        ('internal/adapters/cex', 'bitstamp.go', '!decode(r.body, &refusal, true)', '!decode(r.body, &refusal, false)', 'TestBitstampRefusalAuthority'),
        ('internal/adapters/cex', 'bitstamp.go', 'case "400.009":', 'case "400.009","400.019":', 'TestBitstampRefusalAuthority'),
        ('internal/adapters/cex', 'bitstamp.go', 'a.ClientID == o.Key.ClientID', 'true', 'TestBitstampRecovery'),
        ('internal/adapters/cex', 'bitstamp.go', 'value != actual', 'value == actual', 'TestBitstampRecovery'),
        ('internal/adapters/cex', 'bitstamp.go', 'charge.Sign() != 0 &&', 'charge.Sign() < 0 &&', 'TestBitstampRecovery'),
        ('internal/adapters/cex', 'bitstamp.go', 'sum != total', 'sum == total', 'TestBitstampSnapshots'),
        ('internal/adapters/cex', 'bitstamp.go', '!confirmed.State.Terminal()', 'false', 'TestBitstampRecovery'),
        ('internal/app/hedge', 'report.go', '!permit.direct.open.CompareAndSwap(true, false)', 'false', 'TestSynchronousRefusal'),
        ('internal/app/hedge', 'dispatch.go', 'defer p.direct.open.Store(false)', 'defer p.direct.open.Store(true)', 'TestSynchronousRefusal'),
        ('internal/ports/venue', 'venue.go', 'e.Order != d.order ||', '', 'TestRefusalBinding'),
        ('internal/adapters/cex', 'kraken.go', 'k.seq.last+1', 'k.seq.last', 'TestKrakenSequence'),
        ('internal/adapters/cex', 'kraken.go', 'k.account + "\\x00" + k.symbol', 'k.account + "\\x00" + "all"', 'TestKrakenSequence'),
        ('internal/adapters/cex', 'kraken.go', 'k.seq.ordersBlocked.Store(true)', 'k.seq.ordersBlocked.Store(false)', 'TestKrakenAdmissionAndErrors'),
        ('internal/adapters/cex', 'kraken.go', '&& reply.Result == nil', '', 'TestKrakenAdmissionAndErrors'),
        ('internal/adapters/cex', 'kraken.go', 'total.Sub(frozen)', 'total.Add(frozen)', 'TestKrakenPublicAndBalances'),
        ('internal/adapters/cex', 'kraken.go', 'q.Sign() != 0', 'q.Sign() < 0', 'TestKrakenPublicAndBalances'),
        ('internal/adapters/cex', 'kraken_history.go', 'h.ClientID != wireID ||', '', 'TestKrakenAuthoritativeHistory'),
        ('internal/adapters/cex', 'kraken_history.go', 'done.Cursor.Next != "" ||', '', 'TestKrakenAuthoritativeHistory'),
        ('internal/adapters/cex', 'kraken_history.go', 'x.Ordertxid != e.OrderID ||', '', 'TestKrakenAuthoritativeHistory'),
        ('internal/adapters/cex', 'kraken_history.go', 'cost != value ||', 'cost != value && false ||', 'TestKrakenAuthoritativeHistory'),
        ('internal/adapters/cex', 'kraken_history.go', 'f.At.After(e.At)', 'false', 'TestKrakenAuthoritativeHistory'),
        ('internal/adapters/cex', 'kraken_history.go', 'f.At.Before(krakenTime(h.Opentm))', 'false', 'TestKrakenAuthoritativeHistory'),
        ('internal/adapters/cex', 'kraken_history.go', 'min(i+20, len(h.Trades))', 'min(i+21, len(h.Trades))', 'TestKrakenTradePages'),
    ]:
        detect(*case)
    detect("internal/adapters/postgres", "orders_place.go", "o.gate.product.Resolve(at, o.gate.stable)", "o.gate.product.Resolve(o.gate.At, o.gate.stable)", "TestOrderDecisionClock")
    detect("internal/adapters/postgres", "orders_gate.go", "if fundsUntil.Before(b.ValidUntil)", "if false && fundsUntil.Before(b.ValidUntil)", "TestOrderDecisionClock")
    detect("internal/adapters/postgres", "orders_gate.go", "fundsUntil = limit.Until", "fundsUntil = b.ValidUntil", "TestOrderBrokerDepthExpiry")

    for case in [
        ('internal/app/operations', 'command.go', 's.Role != "operator" || !s.Has(grant)', '!s.Has(grant)', 'TestOperationsAccess'),
        ('internal/app/operations', 'accounts.go', 'x.Purpose == "DEPOSIT"', 'x.Purpose == "DELIVERY"', 'TestOperationsAccess'),
        ('internal/app/operations', 'supervision.go', 'r.Differences = nil', 'r.Differences = r.Differences[:1]', 'TestOperationsAccess'),
        ('internal/app/operations', 'catalogue.go', 'kind, party, subject, symbol}', 'kind, party, party, symbol}', 'TestResourceKeys'),
        ('internal/adapters/postgres', 'ops.go', 'row.Fingerprint != digest', 'false && row.Fingerprint != digest', 'TestOpsGuards'),
        ('internal/adapters/postgres', 'ops_catalogue.go', 'opID(x.ExpectedVersion, "") != o.Version', 'false', 'TestOpsResources'),
        ('internal/adapters/postgres', 'ops_cash.go', 'p.Amount.Cmp(n) != 0', 'false && p.Amount.Cmp(n) != 0', 'TestOpsCashJournal'),
        ('internal/adapters/postgres', 'ops_cash.go', 't.Reversal != x.Proof', 'false', 'TestOpsCashChargeback'),
        ('internal/adapters/postgres', 'ops_settlement.go', 'o.PolicyVersion != x.PolicyVersion', 'false', 'TestOpsApply'),
        ('internal/adapters/postgres', 'ops_settlement.go', 'n.Cmp(maxQty) > 0', 'false && n.Cmp(maxQty) > 0', 'TestOpsApply'),
        ('internal/adapters/postgres', 'ops_review.go', 'if old == fill {', 'if old.At.UnixMilli() == fill.At.UnixMilli() {', 'TestExternalPreviewComparison'),
        ('internal/adapters/postgres', 'ops_review.go', 'old.FeeAsset = ""', 'old.FeeAsset = "USD"', 'TestExternalPreviewComparison'),
        ('internal/adapters/postgres', 'ops_review.go', 'fill.FeeAsset = ""', 'fill.FeeAsset = "USD"', 'TestExternalPreviewComparison'),
        ('internal/adapters/postgres', 'ops_review_page.go', 'len(raw) <= 64<<10', 'len(raw) < 64<<10', 'TestReviewDeliveryBounds'),
        ('internal/adapters/postgres', 'ops_review_page.go', 'len(buf) <= batchMaxBytes', 'len(buf) <= 64<<10', 'TestReviewDeliveryBounds'),
        ('internal/adapters/postgres', 'ops_review_page.go', 'const reviewTake = 50', 'const reviewTake = 51', 'TestReviewDeliveryPages'),
        ('internal/adapters/postgres', 'ops_review_page.go', 'max(rows.booked, rows.pending)', 'min(rows.booked, rows.pending)', 'TestReviewDeliveryPages'),
        ('internal/adapters/postgres', 'ops_review_page.go', 'delete(value, "asOf")', 'delete(value, "missing")', 'TestReviewDeliveryPages'),
        ('internal/adapters/postgres', 'ops_review_page.go', 'actor.Actor, actor.Revision', 'actor.Actor, 0', 'TestReviewDeliveryFences'),
        ('internal/adapters/postgres', 'ops_review_page.go', 'actor.Entity, actor.Actor', 'actor.Entity, ""', 'TestReviewDeliveryFences'),
        ('internal/adapters/postgres', 'ops_review_page.go', 'reviewCursor(page, int(offset)) != q.Cursor', 'false', 'TestReviewDeliveryFences'),
        ('internal/adapters/postgres', 'ops_review_page.go', 'preview.Fills = reviewPart(preview.Fills, p)', 'preview.Fills = preview.Fills[:0]', 'TestReviewDeliveryPages'),
        ('internal/adapters/postgres', 'ops_review_page.go', 'out := maps.Clone(c)', 'out := c', 'TestReviewReceiptPages'),
        ('internal/adapters/postgres', 'ops_review_page.go', 'before := maps.Clone(preview)', 'before := preview', 'TestReviewReceiptPages'),
        ('internal/adapters/postgres', 'ops_review_page.go', 'receipt.Status == "EXECUTION_MISMATCH"', 'receipt.Status == "BAD"', 'TestReviewDeliveryBounds'),
        ('internal/adapters/postgres', 'ops_access.go', 'return reviewDelivery(actor, query, data)', 'return reviewDelivery(actor, input.Query, data)', 'TestReviewDeliverySession'),
        ('internal/adapters/postgres', 'ops_review.go', 'ClientID: x.ClientID', 'ClientID: x.OrderID', 'TestExternalReviewPreview'),
        ('internal/adapters/postgres', 'ops_review.go', 'Filled: e.Filled.String()', 'Filled: x.Filled', 'TestExternalReviewPreview'),
        ('internal/adapters/postgres', 'ops_review.go', 'range pending.fills', 'range x.Fills', 'TestExternalReviewPreview'),
        ('internal/adapters/postgres', 'ops_review.go', 'RemoteID: e.OrderID', 'RemoteID: x.OrderID', 'TestExternalReviewPreview'),
        ('internal/adapters/postgres', 'ops_review.go', 'Fee: f.Fee.String()', 'Fee: "0"', 'TestExternalReviewPreview'),
        ('internal/adapters/postgres', 'ops_review.go', 'FeeAsset: f.FeeAsset', 'FeeAsset: ""', 'TestExternalReviewPreview'),
        ('internal/adapters/postgres', 'ops_review.go', 'At: opTime(e.At)', 'At: opTime(x.VerifiedAt)', 'TestExternalReviewPreview'),
        ('internal/adapters/postgres', 'external_proofs.go', '!equalRecord(data, canonical)', 'false && !equalRecord(data, canonical)', 'TestExternalProofDocument'),
        ('internal/adapters/postgres', 'external_proofs.go', ' || v.VerifiedUs < 0', '', 'TestExternalReviewPreview'),
        ('internal/adapters/postgres', 'ops.go', 'client != preview', 'client && !preview', 'TestOpsGuards'),
        ('internal/adapters/postgres', 'ops_review.go', 'status = "EXECUTION_MISMATCH"', 'status = "APPLIED"', 'TestOpsReview'),
        ('internal/app/operations', 'access.go', 'if !a.Internal {', 'if true {', 'TestConsoleAdmission'),
        ('internal/app/operations', 'access.go', 'slices.Contains(s.Customers, party)', '(s.AllParties || slices.Contains(s.Customers, party))', 'TestConsoleAdmission'),
        ('internal/app/operations', 'access.go', 'a.Resource = string(id.CashReverse)', 'a.Resource = string(id.CashRegister)', 'TestConsoleAdmission'),
        ('internal/app/operations', 'access.go', 'q != (Query{})', 'false', 'TestConsoleAdmission'),
        ('internal/adapters/httpapi', 'ops_console.go', 'name == "detailFingerprint" &&', 'false &&', 'TestRuleProofPresence'),
        ('internal/adapters/httpapi', 'ops_console.go', 'o.Site != id.Operations', 'false', 'TestOpsListener'),
        ('internal/adapters/httpapi', 'ops_console.go', 'strings.HasSuffix(k, "!")', 'false', 'TestOpsListener'),
        ('internal/adapters/httpapi', 'ops_console.go', 'json.RejectUnknownMembers(true)', 'json.RejectUnknownMembers(false)', 'TestOpsListener'),
        ('internal/adapters/httpapi', 'ops_console.go', 'x.FindingID != finding', 'false', 'TestOpsListener'),
        ('internal/adapters/httpapi', 'ops_console.go', "v.Kind() == 'n'", "v.Kind() == ']'", 'TestOpsListener'),
        ('internal/adapters/httpapi', 'ops_console.go', 'v.Status == "EXECUTION_MISMATCH"', 'false', 'TestOpsListener'),
        ('internal/adapters/postgres', 'ops.go', 's.Entity, s.Actor, m.action, m.path, c', 's.Entity, m.action, m.path, c', 'TestOpsGuards'),
        ('internal/adapters/postgres', 'ops_access.go', 'row.Revision != expected', 'false', 'TestOpsUserEnrollmentBoundary'),
        ('internal/adapters/postgres', 'ops_access.go', 'c.Principal == s.Actor', 'false', 'TestOpsUserEnrollmentBoundary'),
        ('internal/adapters/postgres', 'ops_access.go', 'c.Unlock && !row.Locked', 'false', 'TestOpsUserEnrollmentBoundary'),
        ('internal/adapters/postgres', 'ops_access.go', 'if !s.Manages(q.ID) {', 'if false {', 'TestOpsSessionBoundary'),
    ]:
        detect(*case)
    detect("internal/domain/recon", "statement.go", "p.Profile != SpotC", "p.Profile != \"KRAKEN_OTHER\"", "TestRedactedProfiles", suite="internal/adapters/statement")

    for case in [
        ('internal/app/operations', 'catalogue.go', 'account, inventory}', 'account, account}', 'TestVenueGrantKeys'),
        ('internal/adapters/postgres', 'ops_policy.go', 'x.Expected == 0', 'false', 'TestOpsChoices'),
        ('internal/adapters/postgres', 'ops_policy.go', 'x.Ratings[p.Rating] != p.Multiplier', 'false', 'TestOpsChoices'),
        ('internal/adapters/postgres', 'ops_policy.go', 'check.Validate() != nil', 'false && check.Validate() != nil', 'TestOpsChoices'),
        ('internal/adapters/postgres', 'ops_policy.go', 'if seen[key] {', 'if false && seen[key] {', 'TestOpsChoices'),
        ('internal/adapters/postgres', 'ops_policy.go', 'choices[p.Rating] != p.Multiplier', 'false', 'TestOpsEditPolicy'),
        ('internal/adapters/postgres', 'ops_policy.go', 'o.Account != o.Route.Inventory', 'false', 'TestOpsEditPolicy'),
        ('internal/adapters/postgres', 'ops_catalogue.go', 's.Within(o.Party, o.Account)', 's.Within(o.Party, "")', 'TestOpsEditPolicy'),
    ]:
        detect(*case)
    detect("internal/adapters/httpapi", "browser.go", "bootstrap && c.IsGet()", "(bootstrap || c.IsGet())", "TestOpsListener")

    for case in [
        ('internal/app/broker', 'profile.go', 'qty.Cmp(p.Order.Quantity) >= 0', '(true || qty.Cmp(p.Order.Quantity) >= 0)', 'TestBrokerCapacity'),
        ('internal/app/broker', 'profile.go', 'required, _ := p.Margin.Add(p.Fee)', 'required, _ := p.Margin.Sub(p.Fee)', 'TestBrokerCapacity'),
        ('internal/app/broker', 'profile.go', 'target, _ = l.Price.Add(r.FeePerBase)', 'target, _ = l.Price.Sub(r.FeePerBase)', 'TestProtectedLimitsBothSides'),
        ('internal/app/broker', 'profile.go', 'd.At.Before(b.ValidUntil)', '!d.At.After(b.ValidUntil)', 'TestProtectedLimitsBothSides'),
        ('internal/app/broker', 'profile.go', 'x.Used.Cmp(x.Deposit) <= 0', 'true', 'TestAccountAndAuthority'),
        ('internal/app/broker', 'report.go', 'value.Div(quantity, 18, amount.HalfEven)', 'value.Div(quantity, 18, amount.Floor)', 'TestAveragePriceRounding'),
        ('internal/app/broker', 'report.go', 'err == nil && expected == reported', 'err == nil || expected == reported', 'TestAveragePriceRounding'),
        ('internal/app/broker', 'report.go', 'fees.Cmp(p.FeeCap) > 0', 'fees.Cmp(p.FeeCap) > 1', 'TestReportValidationAndAmount'),
        ('internal/app/broker', 'report.go', 'r.At.Before(p.Claimed)', 'false', 'TestReportValidationAndAmount'),
        ('internal/app/broker', 'report.go', 'r.Order.Key.Pair, string(r.Order.Side)', '"", string(r.Order.Side)', 'TestReportValidationAndAmount'),
        ('internal/app/broker', 'report.go', '!e.Report.At.After(origin)', 'true', 'TestAccountAndAuthority'),
        ('internal/adapters/fx', 'trading.go', 'body(1) != x.Alias ||', '', 'TestBrokerDictionary'),
        ('internal/adapters/fx', 'trading.go', 'body(479) != quote', 'body(479) == quote', 'TestBrokerDictionary'),
        ('internal/adapters/fx', 'trading.go', 'header(43) != "Y"', 'header(43) == "Y"', 'TestBrokerDictionary'),
        ('internal/adapters/fx', 'trading.go', 'body(460) != "4" ||', '', 'TestBrokerDictionary'),
        ('internal/adapters/postgres', 'broker.go', 'h.Review ||', '', 'TestBrokerClaimRollback'),
        ('internal/adapters/postgres', 'broker.go', '!h.Enabled ||', '', 'TestBrokerClaimRollback'),
    ]:
        detect(*case)
    for case in [
        ('internal/app/desk','desk.go','current != target','current != target && false','TestScopeFromTicket'),
        ('internal/app/desk','desk.go','global && i.Target != ""','global && i.Target == ""','TestDeskPrivileges'),
        ('internal/domain/pricing','depth.go','size.Sign() <= 0','size.Sign() < 0','TestMarginalDeskBands'),
        ('internal/adapters/httpapi','desk_reply.go','!a.At.Before(p.ChangedAt)','true','TestStopRequiresEverySender'),
        ('internal/adapters/httpapi','desk_reply.go','if p.AllStopped() {','if len(p.Acks)>0 {','TestStopRequiresEverySender'),
        ('internal/adapters/httpapi','desk_reply.go','!id.ValidID(r.ClientOrderID)','false','TestTradingListener'),
        ('internal/adapters/httpapi','desk_reply.go','len(data) > 64<<10','len(data) > 128<<10','TestTradingListener'),
        ('internal/adapters/postgres','desk.go','i.Reference != x.CommandID','false','TestDeskControlHistory'),
        ('internal/adapters/postgres','desk.go','if !slices.Contains(g.Grants, "RISK_READ")','if slices.Contains(g.Grants, "RISK_READ")','TestDeskReads'),
        ('internal/adapters/postgres','desk_view.go','if err == nil && adjust {','if err == nil && !adjust {','TestDealerPreview'),
    ]:
        detect(*case)

    for case in [
        ('internal/app/operations', 'system.go', 'p.TradingLead || ', '', 'TestStaffScope'),
        ('internal/app/operations', 'system.go', 'p.Principal == s.Actor || ', '', 'TestStaffScope'),
        ('internal/app/operations', 'system.go', 'strings.HasSuffix(g, "_ADMIN")', 'strings.HasSuffix(g, "_ADMIN") && false', 'TestStaffScope'),
        ('internal/app/operations', 'system.go', '!x.At.After(old.At)', 'x.At.Before(old.At)', 'TestServiceSignals'),
        ('internal/app/operations', 'system.go', '!at.Before(v.Until)', 'at.After(v.Until)', 'TestServiceSignals'),
        ('internal/app/operations', 'system.go', 'if detail {\n\t\t\t// Keep', 'if true {\n\t\t\t// Keep', 'TestServiceSignals'),
        ('internal/adapters/postgres', 'ops_system.go', 'scope.BusinessZone == "Local"', 'false', 'TestOpsSystemReads'),
        ('internal/adapters/postgres', 'ops_system.go', 'row.Revision != version', 'row.Revision > version', 'TestOpsStaffAdmin'),
        ('internal/adapters/postgres', 'ops_system.go', 'p.Surface() != (id.Profile{Role: role}).Surface()', 'false', 'TestOpsStaffAdmin'),
    ]:
        detect(*case)

    for case in [
        ("internal/app/registry", "prepare.go", "p.payload, p.bank.Index, p.session", "p.payload, p.bank.Last4, p.session", "TestProtect"),
        ("internal/app/registry", "prepare.go", "bytes.Contains(sanitized, []byte(b.Number))", "false && bytes.Contains(sanitized, []byte(b.Number))", "TestProtect"),
        ("internal/app/registry", "prepare.go", "nil, b.Ciphertext,", "nil, b.Ciphertext[1:],", "TestProtect"),
        ("internal/domain/address", "network.go", "return sum == 1", "return sum != 0", "TestAddresses"),
        ("internal/domain/address", "network.go", "if c >= 'A'", "if false && c >= 'A'", "TestAddresses"),
        ("internal/app/registry", "request.go", '"BTC": 8', '"BTC": 9', "TestMovements"),
        ("internal/app/registry", "request.go", "|| seen[m.LegID]", "|| false && seen[m.LegID]", "TestMovements"),
        ("internal/adapters/postgres", "registry_payments.go", '!s.Has("BANK_REVEAL")', "false", "TestRegistryPaymentAuthorization"),
        ("internal/adapters/postgres", "registry_payments.go", '!s.Has("CASH_READ")', "false", "TestRegistryPaymentAuthorization"),
        ("internal/adapters/postgres", "registry_payments.go", '!s.Has("BENEFICIARY_READ")', "false", "TestRegistryPaymentAuthorization"),
        ("internal/adapters/postgres", "registry.go", "if !row.RegistryActive", "if false && !row.RegistryActive", "TestRegistryDirectoryWrites"),
        ("internal/adapters/postgres", "registry_read.go", "remaining -= len(wire) + 1", "remaining -= len(wire) / 3", "TestRegistryConsoleRead"),
        ("internal/adapters/postgres", "ops.go", 'row.AuthRevision != s.Revision || !s.Has("OPS_CONTEXT")', '!s.Has("OPS_CONTEXT")', "TestRegistryConsoleApply"),
    ]:
        detect(*case)

    for old, new in [
        ("v.VerifiedUS < v.UntilUS", "v.VerifiedUS <= v.UntilUS"),
        ("v.VerifiedUS >= v.CapturedUS", "v.VerifiedUS >= 0"),
        ("err == nil && len(v.Fingerprint) == 64", "err == nil"),
    ]:
        detect("internal/app/policyboard", "model.go", old, new, "TestResumeReference")
    for case in [
        ('internal/app/policyboard', 'command.go', 'x.OldValue == x.Value', 'false', 'TestCommandIdentity'),
        ('internal/app/policyboard', 'detail.go', 'detailDigest.MatchString(x.DetailFingerprint)', 'true', 'TestDetailCommandIdentity'),
        ('internal/adapters/postgres', 'policy_fields.go', 'len(r.Options) == 0 && !namedChoice(r.Kind)', 'len(r.Options) == 0', 'TestPolicyReviewScope'),
        ('internal/adapters/postgres', 'policy_fields.go', '!o.calendar.Schedules[v].Enabled', 'false', 'TestPolicyReviewSchedule'),
        ('internal/adapters/postgres', 'policy_detail.go', 'ExtraBPS: t.ExtraBPS', 'ExtraBPS: "0"', 'TestPolicyReviewScope'),
        ('internal/adapters/postgres', 'policy_detail.go', 'factor := factors[name]', 'factor := policy.Multiplier', 'TestPolicyRatingReview'),
        ('internal/adapters/postgres', 'policy_detail.go', 'End: boardTime(w.End)', 'End: boardTime(w.End-1)', 'TestPolicyReviewSchedule'),
        ('internal/adapters/postgres', 'policy_detail.go', 'len(row)+1 > boardByteLimit', 'len(row)+1 > 128<<10', 'TestPolicyReviewSchedule'),
        ('internal/adapters/postgres', 'policy_apply.go', '|| namedChoice(v.Kind)', '', 'TestPolicyRatingReview'),
        ('internal/app/policyboard', 'command.go', 'entity, p.action, c', 'entity, p.action, c.CommandID()', 'TestCommandIdentity'),
        ('internal/app/policyboard', 'profile.go', 'us < r.UntilUS', 'us <= r.UntilUS', 'TestSigningChecks'),
        ('internal/app/policyboard', 'profile.go', '!r.Blocked', 'true', 'TestSigningChecks'),
        ('internal/app/policyboard', 'profile.go', 'fee.Sign() == 0', 'true', 'TestSignedBookPrice'),
        ('internal/domain/orders', 'policy.go', 'len(p.Tiers) > 4', 'len(p.Tiers) > 5', 'TestLadderConversion'),
        ('internal/domain/orders', 'policy.go', 'qty.Cmp(last) <= 0', 'qty.Cmp(last) < 0', 'TestLadderConversion'),
        ('internal/domain/orders', 'policy.go', 'raised.Cmp(allowed) <= 0', 'raised.Cmp(allowed) >= 0', 'TestLadderConversion'),
        ('internal/domain/orders', 'policy.go', 'bpsUnit.Add(extra)', 'bpsUnit.Sub(extra)', 'TestLadderConversion'),
        ('internal/app/policyboard', 'profile.go', 'l.Quantity.Mul(factor)', 'l.Quantity.Mul(one)', 'TestSignedBookPrice'),
        ('internal/app/policyboard', 'profile.go', 'time.UnixMicro(r.UntilUS).UTC()', 'time.UnixMicro(r.UntilUS+1).UTC()', 'TestSignedBookPrice'),
        ('internal/domain/risk', 'decision.go', 'err == nil && !fallback', 'err == nil || fallback', 'TestExplicitRiskApproval'),
        ('internal/adapters/postgres', 'policy_apply.go', '!s.TradingLead ||', 'false ||', 'TestBoardSwitchAccess'),
        ('internal/adapters/postgres', 'policy_apply.go', '!s.CanWrite(x.ResourceID)', 'false', 'TestBoardWriteVersionAndPrivileges'),
        ('internal/adapters/postgres', 'policy_apply.go', '!legacy && x.OldValue != v.Value', 'false', 'TestBoardWriteVersionAndPrivileges'),
        ('internal/adapters/postgres', 'policy_apply.go', '!slices.Contains(v.Options, x.Value)', 'false', 'TestBoardWriteVersionAndPrivileges'),
        ('internal/adapters/postgres', 'policy_apply.go', '!b.bound(s)', 's.ExternalID==""', 'TestBoardSignedImport'),
        ('internal/adapters/postgres', 'policy_apply.go', 'state.ChangedAt.UnixMicro() >= until', 'state.ChangedAt.UnixMicro() > until', 'TestBoardSwitchAccess'),
        ('internal/adapters/postgres', 'policy_apply.go', '!b.ladder(p, item.Symbol, value)', 'false', 'TestBoardTradingEdits'),
        ('internal/adapters/postgres', 'policy_runtime.go', 'src.Revision != x.Revision', 'false', 'TestBoardDispatchFilter'),
        ('internal/adapters/postgres', 'policy_runtime.go', 'src.FeeBasis != string(x.FeeBasis)', 'false', 'TestBoardDispatchFilter'),
        ('internal/adapters/postgres', 'policy_runtime.go', 'src.FeePerBase != r.FeePerBase.String()', 'false', 'TestBoardFXFeeAndBinding'),
        ('internal/adapters/postgres', 'ops_catalogue.go', 'if o.Managed {', 'if false {', 'TestBoardLegacyUsesNewGate'),
        ('internal/adapters/postgres', 'policy_frame.go', 'if c.Last != key', 'if false', 'TestBoardProjection'),
        ('internal/adapters/postgres', 'policy_frame.go', 'us > b.at', 'us >= b.at', 'TestBoardVenueTimes'),
        ('internal/adapters/postgres', 'policy_frame.go', 'b.observed(v.Healthy)', 'b.observed(v.Latest)', 'TestBoardVenueTimes'),
        ('internal/domain/orders', 'policy.go', '!pricing.SpreadFits(*basis, prev.ExtraBPS)', 'false && !pricing.SpreadFits(*basis, prev.ExtraBPS)', 'TestTradingSpreadBound'),
        ('internal/app/checkup', 'products.go', 'pricing.SpreadFits(base, extra)', 'pricing.SpreadFits(base, extra) || true', 'TestInspectionQuoteTerms'),
        ('internal/app/checkup', 'check.go', 'c.in.AsOf.Sub(at) > 24*time.Hour', 'c.in.AsOf.Sub(at) >= 24*time.Hour', 'TestSeverityAndGuides'),
        ('internal/app/checkup', 'check.go', 'c.out.Complete = c.out.Red == 0', 'c.out.Complete = c.out.Yellow == 0', 'TestSeverityAndGuides'),
        ('internal/adapters/postgres', 'ops_board.go', 'revision != s.Revision', 'false', 'TestBoardReceiptRevocation'),
        ('internal/adapters/postgres', 'ops_board.go', 's.CanWrite(resource)', 'true', 'TestBoardReceiptRevocation'),
        ('internal/domain/identity', 'identity.go', 'slices.Contains(p.Grants, string(Halt))', 'true', 'TestSwitchGrantsIndependent'),
        ('internal/adapters/postgres', 'policy_frame.go', 'used+n > boardByteLimit', 'used+n > 128<<10', 'TestBoardEncodedPageSize'),
    ]:
        detect(*case)

    # books
    domain = "internal/app/books"
    adapter = "internal/adapters/postgres"
    detect(domain, "journal.go", "if n.Sign() != 0 {", "if false && n.Sign() != 0 {",
           "TestPostingBalanceByCurrency")
    detect(domain, "journal.go", "case p.Allocated:", "case false:",
           "TestPostingCorrections")
    detect(domain, "balances.go", "product.Div(due, scale, amount.Floor)",
           "product.Div(due, scale, amount.HalfEven)", "TestBalanceBusinessDaysAndPreview")
    detect(domain, "export.go", "\"'\" + strings.Map", "\"\" + strings.Map", "TestSafeCSV")
    detect(adapter, "books.go", 'export && !s.CanWrite("BALANCE_EXPORT")',
           'false', "TestBooksFilterScope")
    detect(adapter, "books.go", "token != \"\" && token != snapshot",
           "false", "TestBooksScopedExport")

    detect(adapter, "books.go", '"journals-rebook-v3", ', "", "TestBookPaging")
    detect(adapter, "books.go", "offset+bookLinkLimit < total", "offset+bookLinkLimit+1 < total", "TestBookLinkCursor")
    detect(adapter, "books.go", "token != b.linkCursor(s, *j, total, offset)", "false", "TestBookLinkCursor")
    detect(adapter, "books.go", "b.Zone, b.Watermark, total, offset", "b.Zone, int64(0), total, offset", "TestBookLinkCursor")
    detect(adapter, "books.go", "if total > bookLinkLimit {", "if total >= bookLinkLimit {", "TestBookLinkCursor")

    # reconboard
    detect("internal/app/reconboard", "board.go", "if i < len(f.Metrics) {", "if true {", "TestOrderPresentationAndBinding")
    detect("internal/app/reconboard", "command.go", 'l.OrderKind = ""', '', "TestOrderPresentationAndBinding")
    detect("internal/app/reconboard", "order.go", 'm.Account != x.Account', 'false', "TestOrderKeysAndOrigins")
    detect("internal/app/reconboard", "order.go", 'x.Account == ""', 'false', "TestOrderKeysAndOrigins")
    detect("internal/adapters/postgres", "reconboard.go", 'false, s.Has("EXTERNAL_READ")', 'false, true', "TestReconBoardOrderAccess")
    detect("internal/app/reconboard", "board.go", "if l.identityDiff != nil {", "if false {", "TestOrderIdentityProjection")
    detect("internal/app/reconboard", "command.go", "l.Difference = l.identityDiff", "l.Difference = nil", "TestOrderIdentityProjection")
    detect("internal/app/reconboard", "order.go", 'x.Field == "ORDER_ID"', "true", "TestOrderIdentityProjection")
    detect("internal/adapters/postgres", "ops_recon.go", "!reconboard.IsOrderIdentifier(x)", "(true || !reconboard.IsOrderIdentifier(x))", "TestOpsOrderIdentityViews")
    detect("internal/adapters/postgres", "ops_recon.go", "line.Difference = view.Difference", "line.Difference = nil", "TestOpsOriginalFollowupIdentity")
    detect("internal/adapters/postgres", "ops_recon.go", "original.ID != row.FindingID ||", "", "TestOpsOriginalFollowupIdentity")
    detect("internal/adapters/postgres", "ops_recon.go", "line.Batch != view.Batch ||", "", "TestOpsOriginalFollowupIdentity")
    domain = "internal/app/reconboard"
    detect(domain, "board.go", "delta.Abs().Cmp(limits[key]) <= 0",
           "delta.Abs().Cmp(limits[key]) < 0", "TestImmutableAccountComparisons")
    detect(domain, "board.go", "totals[key].Abs().Cmp(limits[key]) > 0",
           "totals[key].Abs().Cmp(limits[key]) > 1", "TestVenueToleranceIsShared")
    detect(domain, "board.go", 'l.Reason == "MISSING_EXTERNAL" ||', "false ||",
           "TestImmutableAccountComparisons")
    detect(domain, "board.go", "if l.Verification == nil {", "if true {", "TestImmutableAccountComparisons")
    detect(domain, "command.go", "l.Account == x.Account", "true", "TestImmutableAccountComparisons")
    detect("internal/adapters/postgres", "reconboard.go", "|| !s.CanWrite(c.Action())",
           "|| false", "TestReconBoardWrites")
    detect(domain, "command.go", "slices.Contains(layers, l.Layer)", "slices.Contains([]string{External, Order}, l.Layer)",
           "TestReconCorrectionKinds")
    detect(domain, "command.go", 'x.Corrected == "ABSENT"', 'x.Corrected == ""',
           "TestReconCorrectionKinds")
    detect(domain, "command.go", "&& !bankDigits.MatchString(raw)", "&& true", "TestStatementReferencePrivacy")
    detect(domain, "command.go", "return !bankDigits.MatchString(raw) &&", "return true &&", "TestStatementReferencePrivacy")
    detect("internal/app/reportpage", "page.go", "remaining < 0", "remaining <= 0", "TestFit")
    detect(adapter, "ops_finance.go", "len(file.Data) > maxBookFile", "false", "TestExportReceipt")
    detect(adapter, "ops_finance.go", 's.Has("OPS_CONTEXT") &&', '', "TestFinanceScope")
    detect(adapter, "ops.go", "!financeScope(s) || row.AuthRevision != s.Revision", "!financeScope(s)", "TestFinanceScope")
    detect(adapter, "ops_finance.go", "Currency: v.Currency", 'Currency: ""', "TestFinanceAPI")
    detect("internal/app/operations", "access.go", "a.Resource = reconboard.Verify", "a.Resource = reconboard.EnterBank", "TestFinanceActions")

    # Registered payments, legacy receipts and correction authority.
    detect("internal/app/movements", "command.go", "&& !digits.MatchString(l.Source)", "", "TestPaymentRedaction")
    detect("internal/app/movements", "command.go", "recon.ValidRef(s) && !digits.MatchString(s)", "recon.ValidRef(s)", "TestPaymentRedaction")
    detect("internal/app/movements", "command.go", "&& !digits.MatchString(s) && utf8.ValidString(s)", "&& utf8.ValidString(s)", "TestPaymentRedaction")
    detect("internal/adapters/postgres", "movements_reverse.go", "|| !mv.ValidProof(x.Proof)", "", "TestMovementReverse")
    detect("internal/adapters/postgres", "movements_reverse.go", "|| !mv.ValidReason(x.Reason)", "", "TestMovementReverse")
    detect("internal/app/movements", "command.go", "c.Memo != \"\" && !text(c.Memo, 500)", "false", "TestCommandInvalid")
    detect("internal/app/movements", "command.go", "l.Amount == \"0\"", "false", "TestCommandInvalid")
    detect("internal/app/movements", "command.go", "amount.CashScale(l.Currency)", "amount.MaxScale", "TestCommandInvalid")
    detect("internal/app/movements", "command.go", "strings.TrimPrefix(strings.ToLower(reference), \"0x\")", "strings.ToLower(reference)", "TestCommandInvalid")
    detect("internal/app/movements", "command.go", "a.Amount != \"-\"+b.Amount", "false", "TestCommandInvalid")
    detect("internal/app/movements", "command.go", "a.LedgerKey == b.LedgerKey", "false", "TestCommandInvalid")
    detect("internal/app/movements", "command.go", "p.cmd = p.Request()", "", "TestCommandIdentityAndAccess")
    detect("internal/app/movements", "command.go", "|| !s.Has(\"REGISTRY_READ\")", "", "TestCommandIdentityAndAccess")
    detect("internal/app/movements", "command.go", "l.Network == \"\" && !s.Has(\"BANK_REVEAL\")", "false", "TestCommandIdentityAndAccess")
    detect("internal/app/movements", "command.go", "|| p.cmd.Party == \"\" && !s.EntityWide()", "", "TestCommandIdentityAndAccess")
    detect("internal/app/movements", "command.go", "e.Leg.LegID == \"out\" && !hex64.MatchString(e.TargetRef)", "false", "TestTrustedImport")
    detect("internal/app/movements", "command.go", "|| c.Fee != nil && *c.Fee != *v.Fee", "", "TestTrustedImport")
    detect("internal/app/movements", "command.go", "return hash(e.Physical() + \"|\" + v.Replaces)", "return e.Physical()", "TestCommandIdentityAndAccess")
    detect("internal/app/movements", "plan.go", "net.Sub(payment)", "net.Add(payment)", "TestPlanCash")
    detect("internal/app/movements", "plan.go", "payment.Abs().Cmp(net.Abs()) > 0", "payment.Abs().Cmp(net.Abs()) >= 0", "TestPlanCash")
    detect("internal/app/movements", "plan.go", "next.Sign() < 0", "next.Sign() <= 0", "TestPlanTransferSnapshot")
    detect("internal/app/movements", "plan.go", "p.append(a, n.Neg())", "p.append(a, n)", "TestPlanTransferSnapshot")
    detect("internal/app/movements", "plan.go", "left.Cmp(right) > 0", "left.Cmp(right) >= 0", "TestPlanRates")
    detect("internal/app/movements", "plan.go", "!at.Before(timestamp(v.Until))", "at.After(timestamp(v.Until))", "TestPlanRates")
    detect("internal/app/movements", "plan.go", "|| v.Verifier == s.Actor", "", "TestPlanDenials")
    detect("internal/app/movements", "plan.go", "s.Revision, p.session, cmd", "s.Revision, cmd", "TestPlanTransferSnapshot")
    detect("internal/app/movements", "plan.go", "s.Revision, p.session, cmd", "p.session, cmd", "TestPlanTransferSnapshot")
    detect("internal/adapters/postgres", "movements.go", "result.Replay != prior", "false", "TestMovementImporter")
    detect("internal/adapters/postgres", "movements.go", "|| v.Verifier == s.Actor", "", "TestMovementPreview")
    detect("internal/adapters/postgres", "movements.go", "if row.Used {", "if false {", "TestMovementPreview")
    detect("internal/adapters/postgres", "movements.go", "if !ok {\n\t\t\treturn opError(\"EVIDENCE_MISMATCH\")", "if false && !ok {\n\t\t\treturn opError(\"EVIDENCE_MISMATCH\")", "TestMovementPreview")
    detect("internal/adapters/postgres", "movements.go", "if commit && preview.Snapshot != cmd.Snapshot", "if false && commit && preview.Snapshot != cmd.Snapshot", "TestMovementPost")
    detect("internal/adapters/postgres", "movements_read.go", "cursor.Cut != row.Cut", "false", "TestMovementRead")
    detect("internal/adapters/postgres", "movements_read.go", "used > 52<<10", "used > 500<<10", "TestMovementRead")
    detect("internal/adapters/postgres", "movements_reverse.go", "row.Allocated || row.Reserved", "row.Reserved", "TestMovementReverse")
    detect("internal/adapters/postgres", "movements_reverse.go", "row.Allocated || row.Reserved", "row.Allocated", "TestMovementReverse")
    detect("internal/adapters/postgres", "movements_reverse.go", "s.Actor == row.Verifier", "false", "TestMovementReverse")
    detect("internal/adapters/postgres", "movements_reverse.go", "row.Proof != x.Proof ||", "", "TestMovementReverse")
    detect("internal/adapters/postgres", "movements_reverse.go", "case row.Reversed:", "case false:", "TestMovementReverse")
    detect("internal/adapters/httpapi", "ops_console.go", "|| x.PreviewOnly() != preview", "", "TestOpsListener")
    detect("internal/adapters/httpapi", "ops_console.go", "if !reflect.DeepEqual(before, after) {", "if false && !reflect.DeepEqual(before, after) {", "TestOpsListener")
    detect("internal/adapters/postgres", "ops_movements.go", "if !allowed {", "if false && !allowed {", "TestOpsMovementReceiptGrants")
    detect("internal/adapters/postgres", "ops_movements.go", "row.AuthRevision != s.Revision ||", "", "TestOpsMovementReceiptGrants")
    detect("internal/adapters/postgres", "ops_movements.go", "if !s.EntityWide() || !s.Has(\"JOURNAL_READ\") {", "if !s.EntityWide() {", "TestOpsMovementReceiptGrants")
    detect("internal/adapters/postgres", "ops_movements.go", "!s.Has(\"OPS_CONTEXT\") || !p.ValidateAccess(s)", "!p.ValidateAccess(s)", "TestOpsMovementCommands")
    detect("internal/adapters/postgres", "ops_movements.go", "if !mv.ValidProof(x.Proof) || !mv.ValidReason(x.Reason)", "if !mv.ValidReason(x.Reason)", "TestOpsMovementReverseGate")
    detect("internal/adapters/postgres", "ops_movements.go", "if managed {", "if false && managed {", "TestOpsMovementReverseGate")
    detect("internal/adapters/postgres", "ops.go", "if v.PaymentBook {", "if false && v.PaymentBook {", "TestOpsMovementCommands")
    detect("internal/adapters/postgres", "ops.go", "if read == \"CASH_READ\" && (row.PaymentBook || r.Current != nil) {", "if false {", "TestOpsMovementReceiptGrants")

    # T63 bounded source groups, allocation history and archive recovery.
    detect("internal/adapters/postgres", "ops_cash.go", "if n < len(data) {", "if false {", "TestFundsPageEnvelope")
    detect("internal/adapters/postgres", "ops_cash.go", " || c.Mark != c.fundsMark(size, version)", "", "TestFundsHistoryBoundary")
    detect("internal/adapters/postgres", "ops_settlement.go", "len(raw) <= 64<<10", "len(raw) > 0", "TestFundsArchivedReceipt")
    detect("internal/adapters/postgres", "ops_settlement.go", "len(raw) <= 64<<10 && o.NextCursor == \"\"", "len(raw) <= 64<<10", "TestFundsArchivedReceipt")
    detect("internal/adapters/postgres", "ops_settlement.go", "a.OperationID == r.OperationID {", "true {", "TestFundsArchivedReceipt")
    detect("internal/adapters/postgres", "ops_settlement.go", "matches == 1 && linked", "matches >= 1 && linked", "TestFundsArchivedReceipt")
    detect("internal/adapters/postgres", "ops_settlement.go", "return src.ID == a.Source", "return true", "TestFundsArchivedReceipt")
    detect("internal/adapters/postgres", "ops_settlement.go", "o.Version != r.Audit.Version || ", "", "TestFundsArchivedReceipt")
    detect("internal/adapters/postgres", "ops_settlement.go", "current.AllocationOnly = true", "current.AllocationOnly = false", "TestOpsApply")

    detect("internal/adapters/postgres", "ops_access.go", "opStamp(rows.AsOfUs)", "opStamp(0)", "TestOpsSessionBoundary")
    detect("internal/adapters/postgres", "ops_review.go", "opTime(x.AsOf)", "opTime(x.LastReportAt)", "TestOpsReview")
    detect("internal/adapters/postgres", "external_proofs.go", "time.UnixMicro(v.AsOfUs).UTC()", "time.UnixMicro(v.VerifiedUs).UTC()", "TestExternalRead")
    detect("internal/adapters/postgres", "ops_batch.go", "line.ID, line.Version)", "line.ID)", "TestOpsBatchPages")
    detect("internal/adapters/postgres", "ops_batch.go", "cursor(int(pos)) != q.Cursor", "false", "TestOpsBatchPages")
    detect("internal/adapters/postgres", "ops_batch.go", "bytes+n+1 > batchMaxBytes", "bytes+n+1 > 512<<10", "TestOpsBatchBodyBudget")
    detect("internal/adapters/postgres", "ops_batch.go", "full.Cursors = nil", "full.Cursors = append(full.Cursors, ops.Cursor{})", "TestOpsBatchPages")
    detect("internal/adapters/postgres", "ops_batch.go", "last.Actor != r.Audit.Actor ||", "", "TestOpsLongNote")
    detect("internal/adapters/postgres", "ops_batch.go", "last.OperationID != r.OperationID ||", "", "TestOpsLongNote")
    detect("internal/adapters/postgres", "ops_trace.go", "t.Batch.SummaryOnly = true", "t.Batch.SummaryOnly = false", "TestOpsLongNote")
    detect("internal/adapters/postgres", "ops_recon.go", "issues.Count > 100 ||", "false ||", "TestOpsRiskSummary")
    detect("internal/adapters/postgres", "policy_fields.go", "strings.Compare(b.UpdatedAt, a.UpdatedAt)", "strings.Compare(a.UpdatedAt, b.UpdatedAt)", "TestBoardRecentFirst")
    detect("internal/adapters/postgres", "policy_frame.go", "strings.Compare(b.LastMarketAt, a.LastMarketAt)", "strings.Compare(a.LastMarketAt, b.LastMarketAt)", "TestBoardRecentFirst")
    detect("internal/adapters/httpapi", "ops_console.go", "q.FindingID = v", "q.FindingID = q.ID", "TestOpsListener")
    detect("internal/adapters/postgres", "ops_settlement.go", "Account: v.Account, Direction:", "Account: t.Counter, Direction:", "TestOpsSettlement")
    detect("internal/app/operations", "accounts.go", "allocationOnly,omitzero", "allocationOnly,omitempty", "TestOpsListener", suite="internal/adapters/httpapi")
    detect("internal/domain/amount", "decimal.go", "return 6\n", "return 18\n", "TestCashInputScales")
    detect("internal/domain/amount", "decimal.go", "return 8\n", "return 18\n", "TestCashInputScales")
    detect("internal/domain/funding", "proof.go", "scale := amount.CashScale(currency)", "scale := amount.MaxScale", "TestCashAmountLimits")
    detect("internal/domain/funding", "proof.go", "raw == maximum.String()", "true", "TestCashAndBookedPrecision")
    detect("internal/domain/funding", "proof.go", "&& !ValidCash(currency, maximum)", "", "TestCashAndBookedPrecision")
    detect("internal/adapters/postgres", "ops_settlement.go", "n, e = maxQty, nil", "n = maxQty", "TestOpsExactRemainder")
    detect("internal/adapters/postgres", "settlement.go", "rem.Min(open)", "rem.Max(open)", "TestLockedAllocationRemainder")
    detect("internal/adapters/postgres", "ops_cash.go", "if _, err := amount.Parse(v, n); err != nil", "if _, err := amount.Parse(v, n); false && err != nil", "TestOpsCashInputAndHistory")
    detect("internal/adapters/postgres", "ops_settlement.go", "x.Scale = amount.MaxScale", "x.Scale = v.Scale", "TestOpsCashInputAndHistory")
    detect("internal/app/reconboard", "board.go", "l.Field == \"FROZEN\"", "l.Field == \"AVAILABLE\"", "TestFrozenSourceScope")
    detect("internal/app/reconboard", "board.go", "|| v.JournalID == \"\"", "|| true", "TestFrozenSourceScope")
    detect("internal/adapters/postgres", "ops_system.go", 'c.Mark != records[0].Mark', 'false', "TestRuleHistoryAuditBudget")
    detect("internal/adapters/postgres", "rule_history.go", 'OperationID: r.OperationID}', 'OperationID: ""}', "TestRuleHistoryBinding")
    detect("internal/adapters/postgres", "rule_history.go", '!s.Has("AUDIT_READ")', "false", "TestRuleHistoryAccess")
    detect("internal/adapters/postgres", "rule_history.go", 'expected.digest != m.digest', 'expected.digest == ""', "TestRuleHistoryBinding")
    detect("internal/adapters/postgres", "rule_history.go", '!equalRecord(raw, row.Receipt)', "len(raw) == 0", "TestRuleHistoryIntegrity")
    detect("internal/adapters/postgres", "rule_history.go", '!ruleAdvanced(d.SourceBefore, d.SourceAfter)', "false", "TestRuleHistoryBinding")
    for case in [
        ('internal/app/hedge', 'coalesce.go', 'input == nil || ', '', 'TestCoalesceConfiguration'),
        ('internal/app/hedge', 'coalesce.go', 'limit < 1', 'limit < -1', 'TestCoalesceConfiguration'),
        ('internal/app/hedge', 'coalesce.go', 'window < 0', 'window < -1', 'TestCoalesceErrors'),
        ('internal/app/hedge', 'coalesce.go', 'window >= time.Second', 'window > time.Second', 'TestCoalesceErrors'),
        ('internal/app/hedge', 'coalesce.go', 'event.From.After(now())', 'false', 'TestCoalesceErrors'),
        ('internal/app/hedge', 'coalesce.go', '!event.Key.Valid()', 'false', 'TestCoalesceDeadlineFromEarliest'),
        ('internal/app/hedge', 'coalesce.go', '!token.MatchString(event.Fill)', 'false', 'TestCoalesceErrors'),
        ('internal/app/hedge', 'coalesce.go', 'event.From.IsZero()', 'false', 'TestCoalesceErrors'),
        ('internal/app/hedge', 'coalesce.go', 'group.Count > 0 && event.Key != group.Key', 'false', 'TestCoalesceErrors'),
        ('internal/app/hedge', 'coalesce.go', 'event.From.Before(group.From)', 'event.From.After(group.From)', 'TestCoalesceDeadlineFromEarliest'),
        ('internal/app/hedge', 'coalesce.go', 'window).Sub(now())', 'window+1).Sub(now())', 'TestCoalesceBound'),
        ('internal/app/hedge', 'coalesce.go', 'group.Count >= limit', 'group.Count > limit', 'TestCoalesceDistinct'),
        ('internal/app/hedge', 'coalesce.go', 'group.Count = len(seen)', 'group.Count++', 'TestCoalesceBound'),
        ('internal/app/hedge', 'coalesce.go', 'if !open && group.Count > 0', 'if !open && group.Count >= limit', 'TestCoalesceDistinct'),
        ('internal/app/hedge', 'coalesce.go', 'if !open && group.Count > 0', 'if !open', 'TestCoalesceErrors'),
        ('internal/app/hedge', 'coalesce.go', 'return WakeBatch{}, ctx.Err()', 'return group, nil', 'TestCoalesceErrors'),
        ('internal/app/hedge', 'coalesce.go', 'return WakeBatch{}, err', 'return group, nil', 'TestCoalesceErrors'),
        ('internal/app/hedge', 'coalesce.go', 'if delay <= 0 || group.Count >= limit', 'if delay <= 0 || group.Count >= 1', 'TestCoalesceBound'),
        ('internal/adapters/cex', 'managed_loopback.go', 'if !catalog.ValidSubject(account)', 'if !catalog.ValidSubject(account) && false', 'TestManagedLoopbackNamespace'),
        ('internal/adapters/cex', 'managed_loopback.go', '"loopback:" + batch + ":" + alias', '"loopback." + batch + ":" + alias', 'TestManagedLoopbackNamespace'),
        ('internal/adapters/cex', 'managed_loopback.go', 'if !catalog.ValidSubject(account) {\n\t\treturn nil, venue.ErrInvalid\n\t}\n\tc.account = account', 'if !catalog.ValidSubject(account) {\n\t\treturn nil, venue.ErrInvalid\n\t}\n\tc.account += account', 'TestManagedLoopbackNamespace'),
        ('internal/adapters/cex', 'managed_loopback.go', 'return nil, err', 'return nil, venue.ErrConflict', 'TestManagedLoopbackNamespace'),
    ]:
        detect(*case)
    detect("internal/app/operations", "system.go", "code = observed.State", "code = state", "TestServiceSignals")
    detect("internal/app/operations", "system.go", "at.Sub(observed.At)", "at.Sub(observed.Until)", "TestServiceSignals")
    detect("internal/app/operations", "system.go", "at.Sub(observed.Until)", "at.Sub(observed.At)", "TestServiceSignals")
    for case in [
        ('internal/app/operations', 'system.go', 'x.Pending && (key != "sweep" || x.State != "UNKNOWN")', 'false', 'TestPendingSweepSummary'),
        ('internal/app/operations', 'system.go', 'state == "UNKNOWN" && observed.Pending', 'observed.Pending', 'TestPendingSweepSummary'),
        ('internal/bootstrap', 'local_sites.go', 'signal.State, signal.Pending = "UNKNOWN", true', 'signal.State = "UNKNOWN"', 'TestDemoSource'),
        ('internal/bootstrap', 'local_sites.go', 'err != nil && !job.monitor && ctx.Err() == nil', 'err != nil && ctx.Err() == nil', 'TestDemoMonitorRecovery'),
        ('internal/bootstrap', 'local_start_sites.go', 'work: heartbeat}', 'work: heartbeat, monitor:true}', 'TestDemoMonitorRecovery'),
        ('internal/bootstrap', 'local_start_sites.go', 'work: r.publish}', 'work: r.publish, monitor:true}', 'TestDemoMonitorRecovery'),
        ('internal/bootstrap', 'local_start_sites.go', 'work: r.sweep, monitor: true', 'work: r.sweep', 'TestDemoMonitorRecovery'),
        ('internal/bootstrap', 'local_start_sites.go', 'work: r.reconcile, monitor: true', 'work: r.reconcile', 'TestDemoMonitorRecovery'),
        ('internal/bootstrap', 'local_sites.go', 'now.UTC().Truncate(time.Minute)', 'now.UTC().Truncate(time.Hour)', 'TestScheduledReconciliation'),
        ('internal/bootstrap', 'local_materials.go', 'run != strings.ToLower(run)', 'false', 'TestMaterialBinding'),
        ('internal/bootstrap', 'local_materials.go', 'c.LocalAddr().Network() != "unix"', 'false', 'TestMaterialBinding'),
        ('internal/bootstrap', 'local_materials.go', 'fmt.Sprintf("%x", sha256.Sum256(key)) != p.run', 'false && fmt.Sprintf("%x", sha256.Sum256(key)) != p.run', 'TestMaterialAssembly'),
        ('internal/bootstrap', 'local_materials.go', 'reader.Split(materialFrame)', 'reader.Split(bufio.ScanLines)', 'TestMaterialFraming'),
        ('internal/bootstrap', 'local_materials.go', '!hmac.Equal(tag, mac.Sum(nil))', 'false && !hmac.Equal(tag, mac.Sum(nil))', 'TestMaterialSignature'),
        ('internal/bootstrap', 'local_materials.go', '!bytes.Equal(body, canonical)', 'false && !bytes.Equal(body, canonical)', 'TestMaterialSignature'),
        ('internal/bootstrap', 'local_materials.go', 'v.Run != run', 'false', 'TestMaterialSignature'),
        ('internal/bootstrap', 'local_materials.go', 'v.Sequence != next', 'false', 'TestMaterialSignature'),
        ('internal/bootstrap', 'local_materials.go', 'v.Entity != issuer', 'false', 'TestMaterialSignature'),
        ('internal/bootstrap', 'local_materials.go', '!now.Before(at.Add(30*time.Second))', 'now.After(at.Add(30*time.Second))', 'TestMaterialSignature'),
        ('internal/bootstrap', 'local_materials.go', 'next++', 'next += 2', 'TestMaterialStream'),
        ('internal/bootstrap', 'local_materials.go', 'attempts < 40', 'attempts <= 40', 'TestMaterialStream'),
        ('internal/bootstrap', 'local_materials.go', 'users[i].Role == id.Operator', 'users[i].Role == id.Operator || users[i].Role == id.OpsReader', 'TestMaterialAuthentication'),
        ('internal/adapters/httpapi', 'browser.go', 'addr.Unmap().String() != b.TrustedProxy', 'false && addr.Unmap().String() != b.TrustedProxy', 'TestTrustedProxyAddress'),
        ('internal/adapters/httpapi', 'browser.go', 'return client.Unmap().String()', 'return peer', 'TestTrustedProxyAddress'),
        ('internal/adapters/postgres', 'desk.go', 'e == nil && !out.Receipt.Replay', 'e == nil', 'TestDeskMarketLease'),
        ('internal/adapters/postgres', 'desk.go', 'generation: x.Live[*d.LeasedFeed]', 'generation: 1', 'TestDeskMarketLease'),
        ('internal/adapters/postgres', 'market_lease.go', 'if !alive {', 'if !alive && false {', 'TestDeskMarketLease'),
        ('internal/adapters/postgres', 'store.go', 'if facts.lease != nil {', 'if facts.lease != nil && false {', 'TestDeskMarketLease'),
        ('internal/bootstrap', 'persistent.go', 'if cfg.Action == "worker" {', 'if cfg.Action == "worker" && false {', 'TestTestnetWorkerReady'),
        ('internal/bootstrap', 'persistent.go', 'at := time.UnixMicro(us).UTC()', 'at := time.UnixMicro(us).UTC().Add(-time.Minute)', 'TestPersistentSeedWithoutMaterials'),
        ('internal/bootstrap', 'persistent.go', 'if p.Role == id.Operator {', 'if p.Role == id.Operator || p.Role == id.OpsReader {', 'TestPersistentSeedIsExplicit'),
        ('internal/bootstrap', 'persistent.go', 'cfg.SeedTime.AddDate(1, 0, 0)', 'cfg.SeedTime.AddDate(10, 0, 0)', 'TestPersistentSeedIsExplicit'),
        ('internal/bootstrap', 'persistent.go', 'if entity != issuer {', 'if entity == "" {', 'TestPersistentRefresh'),
        ('internal/bootstrap', 'persistent.go', 'r.snapshot(generation)', 'r.snapshot(1)', 'TestPersistentRefresh'),
        ('internal/bootstrap', 'persistent_worker.go', 'r.pin(ctx, generation)', 'r.pin(ctx, generation+1)', 'TestTestnetWorkerReady'),
        ('internal/bootstrap', 'synthetic.go', 'observeLocal(c, f, pair, at, revision)', 'observeLocal(c, f, balances(), at, revision)', 'TestPersistentPublication'),
        ('internal/bootstrap', 'synthetic.go', 'revision+1, at)', 'revision, at)', 'TestPersistentPublication'),
        ('internal/bootstrap', 'persistent_merchant.go', 'Role: id.CustomerReader', 'Role: id.Customer', 'TestPersistentMerchant'),
        ('internal/bootstrap', 'persistent_merchant.go', 'x.identities[0].Profile.Account != x.identities[1].Profile.Account', 'false', 'TestPersistentMerchant'),
        ('internal/bootstrap', 'local_seed.go', 'if party == "client" {', 'if party == "internal" {', 'TestMaterialSeed'),
        ('internal/bootstrap', 'local_seed.go', 'if command.Action() == "RECIPIENT_MANAGE"', 'if false && command.Action() == "RECIPIENT_MANAGE"', 'TestSeedRecipientsLast'),
        ('internal/bootstrap', 'local_materials.go', 'note.Purpose != statementPurpose', 'false', 'TestMaterialStatementRejected'),
        ('internal/bootstrap', 'local_materials.go', 'v != want', 'v.Party != want.Party', 'TestMaterialStatementRejected'),
        ('internal/bootstrap', 'local_materials.go', '!bytes.Equal(raw, []byte(note.Document))', 'false && !bytes.Equal(raw, []byte(note.Document))', 'TestMaterialStatementRejected'),
        ('internal/bootstrap', 'local_materials.go', 'Currency: "USDT"', 'Currency: "BTC"', 'TestMaterialStatement'),
        ('internal/bootstrap', 'local_materials.go', 'Counter: x.client.Unallocated', 'Counter: x.client.Settlement', 'TestMaterialStatement'),
        ('internal/bootstrap', 'local_materials.go', 'Verifier: statementIssuer', 'Verifier: "finance"', 'TestMaterialStatement'),
        ('internal/bootstrap', 'local_materials.go', 'if got.Replay != (result == "REPLAY")', 'if false && got.Replay != (result == "REPLAY")', 'TestMaterialTransaction'),
        ('internal/bootstrap', 'local_materials.go', 'if e != nil {', 'if e != nil && false {', 'TestMaterialTransaction'),
        ('internal/bootstrap', 'local_materials.go', 'policyCommitment(key) != p.run', 'false', 'TestMaterialAssembly'),
        ('internal/bootstrap', 'local_materials.go', 'if x.peer.policy != nil {', 'if false {', 'TestPolicyMaterialRoles'),
        ('internal/bootstrap', 'local_policy.go', '[]byte("lpmm/local/policy/v1\\n")', '[]byte("lpmm/local/v1\\n")', 'TestPolicyMaterialRoles'),
        ('internal/bootstrap', 'local_policy.go', 'ops.ResourceID(issuer, "QUOTE_TEMPLATE", "client", "client", symbol)', 'ops.ResourceID(issuer, "QUOTE_TEMPLATE", "client", "internal", symbol)', 'TestPolicyMaterialRoles'),
        ('internal/bootstrap', 'local_policy.go', 'x.approval.Choices[resource] = []string{"small"}', 'x.approval.Choices[resource] = []string{"small","private"}', 'TestPolicyMaterialRoles'),
        ('internal/bootstrap', 'local_policy.go', 'resource, "RESUME_SENDING"', 'resource, "RESUME_SENDING", "CASH_REGISTER"', 'TestPolicyMaterialRoles'),
        ('internal/bootstrap', 'local_policy.go', 'n.Run != r.peer.run', 'false', 'TestPolicyMaterialScope'),
        ('internal/bootstrap', 'local_policy.go', 'now.UnixMicro() >= r.approval.UntilUS', 'now.UnixMicro() > r.approval.UntilUS', 'TestPolicyMaterialScope'),
        ('internal/bootstrap', 'local_policy.go', 'bytes.Equal(raw, []byte(document))', 'bytes.Equal(raw, raw)', 'TestPolicyMaterialScope'),
        ('internal/bootstrap', 'local_policy.go', 'v != first && v != second', 'v.Proof != first.Proof && v.Proof != second.Proof', 'TestPolicyMaterialScope'),
        ('internal/bootstrap', 'local_policy.go', 'Actor: "local-choices"', 'Actor: "finance"', 'TestPolicyMaterialChoices'),
        ('internal/bootstrap', 'local_policy.go', 'ExtraBPS: v.ExtraBPS', 'ExtraBPS: v.PrivateExtraBPS', 'TestPolicyMaterialChoices'),
        ('internal/bootstrap', 'local_policy.go', 'result.ID != v.Expected+1', 'false', 'TestPolicyMaterialChoices'),
        ('internal/bootstrap', 'local_policy.go', 'answer = "REPLAY"', 'answer = "RECORDED"', 'TestPolicyMaterialChoices'),
        ('internal/bootstrap', 'local_policy.go', 'return policyOutcome(answer, err)', 'if err == postgres.ErrCommitUnknown { return answer, nil }; return policyOutcome(answer,err)', 'TestPolicyMaterialChoices'),
        ('internal/bootstrap', 'local_policy.go', 'state.ID != command', 'false && state.ID != command', 'TestPolicyMaterialCut'),
        ('internal/bootstrap', 'local_policy.go', '!state.Halted', 'false', 'TestPolicyMaterialCut'),
        ('internal/bootstrap', 'local_policy.go', 'err == pgx.ErrNoRows', 'false && err == pgx.ErrNoRows', 'TestPolicyMaterialCut'),
        ('internal/bootstrap', 'local_policy.go', 'sha256.Sum256(v.Facts)) != v.Fingerprint', 'sha256.Sum256(v.Facts)) == ""', 'TestPolicyMaterialCutBinding'),
        ('internal/bootstrap', 'local_policy.go', 'facts.Policy != 2', 'false', 'TestPolicyMaterialCutBinding'),
        ('internal/bootstrap', 'local_policy.go', 'facts.Halt != v.Revision', 'false', 'TestPolicyMaterialCutBinding'),
        ('internal/bootstrap', 'local_policy.go', 'v.CapturedUS < v.RequestedUS', 'false', 'TestPolicyMaterialCutBinding'),
        ('internal/bootstrap', 'local_policy.go', 'facts.Inventory[0].Revision != facts.Inventory[1].Revision', 'false', 'TestPolicyMaterialCutBinding'),
        ('internal/bootstrap', 'local_policy.go', 'cut.stock <= state.oldStock', 'cut.stock < state.oldStock', 'TestPolicyMaterialLifecycle'),
        ('internal/bootstrap', 'local_policy.go', 'state.finished.Load() || cut.stock', 'false || cut.stock', 'TestPolicyMaterialLifecycle'),
        ('internal/bootstrap', 'local_policy.go', 'cut.command != "policy-stop-first"', 'false', 'TestPolicyMaterialNoFinalResume'),
        ('internal/bootstrap', 'local_policy.go', 'v.WriterHash != r.writerHash()', 'false', 'TestPolicyMaterialProofBinding'),
        ('internal/bootstrap', 'local_policy.go', '!slices.Equal(v.Nodes, []string{worker})', 'len(v.Nodes) == 0', 'TestPolicyMaterialProofBinding'),
        ('internal/bootstrap', 'local_policy.go', 'v.Fingerprint != cut.fingerprint', 'false', 'TestPolicyMaterialProofBinding'),
        ('internal/bootstrap', 'local_policy.go', 'v.VerifiedUS < cut.capturedUS', 'false', 'TestPolicyMaterialProofBinding'),
        ('internal/bootstrap', 'local_policy.go', 'v.VerifiedUS/1000 > n.IssuedMS', 'false', 'TestPolicyMaterialProofBinding'),
        ('internal/bootstrap', 'local_policy.go', 'now.UnixMicro() >= v.UntilUS', 'now.UnixMicro() > v.UntilUS', 'TestPolicyMaterialProofBinding'),
        ('internal/bootstrap', 'local_policy.go', 'v.UntilUS > r.approval.UntilUS', 'false', 'TestPolicyMaterialProofBinding'),
        ('internal/bootstrap', 'local_policy.go', 'Verifier: "local-review"', 'Verifier: "finance"', 'TestPolicyMaterialLifecycle'),
        ('internal/bootstrap', 'local_policy.go', 'Writer: state.nextWriter,', 'Writer: v.WriterHash,', 'TestPolicyMaterialLifecycle'),
        ('internal/bootstrap', 'local_policy.go', 'result.ID != proof.Revision || result.Replay', 'result.ID != proof.Revision', 'TestPolicyMaterialProofBinding'),
        ('internal/bootstrap', 'local_materials.go', 'if r.peer != nil && r.peer.policy != nil {', 'if false {', 'TestPolicyMaterialStream'),
        ('internal/bootstrap', 'local_policy.go', 'x.peer.policy.nextWriter == x.writer', 'false', 'TestPolicyGateAssembly'),
        ('internal/bootstrap', 'local_policy.go', '[]byte(x.peer.policy.nextWriter)', '[]byte(x.writer)', 'TestPolicyMaterialChoices'),
        ('internal/bootstrap', 'local_policy.go', 'Writer: state.nextWriter,', 'Writer: r.writer,', 'TestPolicyMaterialLifecycle'),
        ('internal/bootstrap', 'local_policy_gate.go', 'h.acked == 2', 'true', 'TestPolicyGateRefusesGaps'),
        ('internal/bootstrap', 'local_policy_gate.go', 'h.policy.finished.Load()', 'true', 'TestPolicyGateRefusesGaps'),
        ('internal/bootstrap', 'local_policy_gate.go', 'c.Writer == h.policy.nextWriter', 'true', 'TestPolicyGateRefusesGaps'),
        ('internal/bootstrap', 'local_policy_gate.go', 'c.Writer != h.original', 'true', 'TestPolicyGateRefusesGaps'),
        ('internal/bootstrap', 'local_policy_gate.go', 'c.ID == "policy-stop-first"', 'true', 'TestPolicyGateRefusesGaps'),
        ('internal/bootstrap', 'local_policy_gate.go', 'c.ID == "policy-stop-final"', 'true', 'TestPolicyGateRefusesGaps'),
        ('internal/bootstrap', 'local_policy_gate.go', 'c.ChangedAt.Before(prior.ChangedAt)', 'false', 'TestPolicyGateRefusesGaps'),
        ('internal/bootstrap', 'local_policy_gate.go', 'c.Revision > prior.Revision+1', 'false', 'TestPolicyGateRefusesGaps'),
        ('internal/bootstrap', 'local_policy_gate.go', 'if switchNow {\n\t\th.first.Revoke()', 'if false {\n\t\th.first.Revoke()', 'TestPolicyGateRotation'),
        ('internal/bootstrap', 'local_policy_gate.go', 'selected = h.next', 'selected = h.first', 'TestPolicyGateRotation'),
        ('internal/bootstrap', 'local_policy_gate.go', 'h.acked != c.Revision', 'false', 'TestPolicyGateRefusesGaps'),
        ('internal/bootstrap', 'local_policy_gate.go', 'h.failed = true', 'h.failed = false', 'TestPolicyGateRefusesGaps'),
        ('internal/bootstrap', 'local_policy_gate.go', 'current != observed', 'false && current != observed', 'TestPolicyGateReadback'),
        ('internal/bootstrap', 'local_policy_gate.go', 'current.Writer != p.nextWriter', 'false', 'TestPolicyGateReadback'),
        ('internal/bootstrap', 'local_policy_gate.go', 'current.Revision != 3', 'false', 'TestPolicyGateReadback'),
        ('internal/bootstrap', 'local_venue.go', '[]byte("lpmm/local/venue/v1\\n")', '[]byte("lpmm/local/v1\\n")', 'TestVenueRoles'),
        ('internal/bootstrap', 'local_materials.go', 'if venueCommitment(key) != p.run {', 'if false {', 'TestMaterialAssembly'),
        ('internal/bootstrap', 'local_materials.go', 'if x.peer.venue != nil {', 'if false {', 'TestVenueRoles'),
        ('internal/bootstrap', 'local_materials.go', 'if r.peer != nil && r.peer.venue != nil {', 'if false {', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue.go', 'users[i].TradingLead = false', 'users[i].TradingLead = true', 'TestVenueRoles'),
        ('internal/bootstrap', 'local_venue.go', '"EXTERNAL_REVIEW", "AUDIT_READ"', '"EXTERNAL_REVIEW", "AUDIT_READ", "CASH_REGISTER"', 'TestVenueRoles'),
        ('internal/bootstrap', 'local_start_sites.go', 'if r.peer != nil && r.peer.venue != nil {\n\t\tv :=', 'if false {\n\t\tv :=', 'TestVenueRoles'),
        ('internal/bootstrap', 'local_venue.go', 'n.Run != r.peer.run', 'false', 'TestVenueScope'),
        ('internal/bootstrap', 'local_venue.go', 'n.Entity != issuer', 'false', 'TestVenueScope'),
        ('internal/bootstrap', 'local_venue.go', 'now.UnixMicro() >= r.approval.UntilUS', 'now.UnixMicro() > r.approval.UntilUS', 'TestVenueScope'),
        ('internal/bootstrap', 'local_venue.go', 'n.Purpose != v.next', 'false', 'TestVenueScope'),
        ('internal/bootstrap', 'local_venue.go', 'n.Document != v.document', 'false', 'TestVenueScope'),
        ('internal/bootstrap', 'local_venue.go', 'n.IssuedMS < v.afterMS', 'false', 'TestVenueVerify'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'len(due) != 1', 'len(due) == 0', 'TestVenueCustomerBinding'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'due[0].Key != req.Intent.Key', 'false', 'TestVenueCustomerBinding'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'Subject: "client"', 'Subject: "internal"', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'o.ClientOrderID != venueIntent', 'false', 'TestVenueCustomerBinding'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'o.Quantity != d.Lot', 'false', 'TestVenueCustomerBinding'),
        ('internal/bootstrap', 'local_venue_dispatch.go', '!o.FilledAt.Equal(wake.At)', 'false', 'TestVenueCustomerBinding'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'o.FilledAt.UnixMilli() > issuedMS', 'false', 'TestVenueCustomerBinding'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'p.Revision != 1', 'false', 'TestVenueCustomerBinding'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'p.Net != lot.Neg()', 'false', 'TestVenueCustomerBinding'),
        ('internal/bootstrap', 'local_venue_dispatch.go', '"F"+strconv.FormatInt(p.Lots[0].EventID, 10) != o.FillID', 'false && "F"+strconv.FormatInt(p.Lots[0].EventID, 10) != o.FillID', 'TestVenueCustomerBinding'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'plan.Replay ||', '', 'TestVenueDispatchFailures'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'plan.Decision.Sendable != lot', 'false', 'TestVenueDispatchFailures'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'Session: r.inputs.Live[feed()]', 'Session: 1', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'v.gate.Bind(v.check, claim, wire, time.Now)', 'v.gate.Bind(func(context.Context,hedge.Control,string,hedge.Permit)error{return nil}, claim, wire, time.Now)', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'if w.sim != nil {', 'if false {', 'TestVenueSingleWrite'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'o.Limit != fixed(d.Spot)', 'false', 'TestVenueSingleWrite'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'Mode: simvenue.PartialDisconnect', 'Mode: simvenue.LostReply', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'EmptyLookups: 1', 'EmptyLookups: 0', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'v.sim.Reconnect()', '', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'e.Key != key', 'false', 'TestVenueTrace'),
        ('internal/bootstrap', 'local_venue_dispatch.go', '!events[j-1].At.Before(e.At)', 'false', 'TestVenueTrace'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'n.ExternalID, n.Version = venueOrderID(permit), 1', 'n.ExternalID, n.Version = "H-1", 1', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'events[7].At.UnixMicro(), stats', 'events[7].At.UnixMicro(), simvenue.Stats{}', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue.go', 'v.route.Recover(ctx, v.sim, v.order)', 'v.route.Recover(ctx, v.sim, venue.Order{})', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue.go', 'e.OrderID != "sim-39-1"', 'e.OrderID == "sim-39-1"', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue.go', 't.Price != v.order.Limit', 'false', 'TestVenueTrace'),
        ('internal/bootstrap', 'local_venue.go', 'Stats: stats', 'Stats: v.sending.Stats', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue.go', 's.ClientID == o.Key.ClientID', 'true', 'TestVenueVerify'),
        ('internal/bootstrap', 'local_venue.go', 's.Version == v.sending.Version', 'true', 'TestVenueVerify'),
        ('internal/bootstrap', 'local_venue.go', 's.Pending == d.Lot', 'true', 'TestVenueVerify'),
        ('internal/bootstrap', 'local_venue.go', 's.Proof == "" && s.VerifiedAt.IsZero()', 's.VerifiedAt.IsZero()', 'TestVenueVerify'),
        ('internal/bootstrap', 'local_venue.go', 'f.VerifyExternal(ctx, issuer, venueActor,', 'f.VerifyExternal(ctx, issuer, "finance",', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue.go', 'v.report, []venue.Fill{v.fill}', 'v.report, nil', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue.go', 'imported.ID <= 0 || imported.Replay', 'imported.ID <= 0', 'TestVenueVerify'),
        ('internal/bootstrap', 'local_venue.go', 's.FillProof[t.TradeID] == venueProof', 'true', 'TestVenueInventory'),
        ('internal/bootstrap', 'local_venue.go', 's.Pending == d.Open', 'true', 'TestVenueInventory'),
        ('internal/bootstrap', 'local_venue.go', 'Spent: fixed(d.Spent)', 'Spent: fixed(d.Held)', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue_stock.go', 's.visible.Swap(nil)', 's.visible.Load()', 'TestVenueDeskInventory'),
        ('internal/bootstrap', 'local_venue_stock.go', 's.visible.Store(previous)', 's.visible.Store(nil)', 'TestVenueDeskInventory'),
        ('internal/bootstrap', 'local_venue_stock.go', 'x.InventoryKnown, x.Inventory = false, amount.Decimal{}', 'x.InventoryKnown, x.Inventory = true, amount.Decimal{}', 'TestVenueDeskInventory'),
        ('internal/bootstrap', 'local_venue_stock.go', 'if stock.Observed.After(x.At) {', 'if true {', 'TestVenueDeskInventory'),
        ('internal/bootstrap', 'local_venue_stock.go', 'if stock.Expires.Before(x.Until) {', 'if true {', 'TestVenueDeskInventory'),
        ('internal/bootstrap', 'local_venue_stock.go', 's.visible.Store(&rows[1])', 's.visible.Store(&rows[0])', 'TestVenueDeskInventory'),
        ('internal/bootstrap', 'local_venue_stock.go', 'in.Observations = maps.Clone(in.Observations)', '_ = maps.Clone(in.Observations)', 'TestVenueDeskInventory'),
        ('internal/bootstrap', 'local_venue_stock.go', 'if err == nil {', 'if true {', 'TestVenueFailedStockCommit'),
        ('internal/bootstrap', 'local_venue_dispatch.go', 'previous := v.stock.freeze()', 'previous := v.stock.visible.Load()', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue_stock.go', 'at = time.Now().UTC().Truncate(time.Microsecond)\n\t\trows, err = venueBalances(ctx, s.reader)', 'rows, err = venueBalances(ctx, s.reader)\n\t\tat = time.Now().UTC().Truncate(time.Microsecond)', 'TestVenueObservationStart'),
        ('internal/bootstrap', 'local_venue_stock.go', 'if s.frozen {', 'if false {', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue_stock.go', 'w.Available.Add(w.Frozen)', 'w.Available.Add(w.Frozen.Neg())', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue_stock.go', 'if s.reader != nil {', 'if false {', 'TestVenuePublisherFailure'),
        ('internal/bootstrap', 'local_venue_stock.go', 's.reader, s.frozen = v.sim, false', 's.reader, s.frozen = nil, false', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_venue_stock.go', 'if v.sim.Stats() !=', 'if false && v.sim.Stats() !=', 'TestVenueInventory'),
        ('internal/bootstrap', 'local_venue_stock.go', 'ok = true\n\t\treturn observeLocal(ctx, f, rows, at, s.revision)', 'ok = true\n\t\treturn nil', 'TestVenueRehearsal'),
        ('internal/bootstrap', 'local_recon.go', '[]byte("lpmm/local/recon/v1\\n")', '[]byte("lpmm/local/venue/v1\\n")', 'TestReconPeerRoles'),
        ('internal/bootstrap', 'local_materials.go', 'if reconCommitment(key) == p.run {', 'if false {', 'TestReconPeerRoles'),
        ('internal/bootstrap', 'local_materials.go', 'venueSetup(users, x.peer.venue.recon != nil)', 'venueSetup(users, true)', 'TestReconPeerRoles'),
        ('internal/bootstrap', 'local_venue.go', 'users[i].Organization == issuer &&', '', 'TestReconPeerRoles'),
        ('internal/bootstrap', 'local_venue.go', 'users[i].Principal == "finance"', 'true', 'TestReconPeerRoles'),
        ('internal/bootstrap', 'local_venue.go', '"RECON_READ", "RECON_VERIFY"', '"RECON_READ", "RECON_VERIFY", "RECON_BANK"', 'TestReconPeerRoles'),
        ('internal/bootstrap', 'local_venue_stock.go', 'v.recon.started = true', 'v.recon.started = false', 'TestReconHandoff'),
        ('internal/bootstrap', 'local_venue_stock.go', '"RECON_CUT", time.Now().UnixMilli()', '"RECON_SHEET", time.Now().UnixMilli()', 'TestReconHandoff'),
        ('internal/bootstrap', 'local_venue.go', 'v.recon != nil && v.recon.started', 'v.recon != nil', 'TestReconHandoff'),
        ('internal/bootstrap', 'local_recon.go', 'day != reconDay(time.UnixMilli(n.IssuedMS), reconZone)', 'false', 'TestReconRejectClock'),
        ('internal/bootstrap', 'local_recon.go', 'day != reconDay(time.UnixMicro(v.sending.FilledUS), reconZone)', 'false', 'TestReconRejectClock'),
        ('internal/bootstrap', 'local_recon.go', 'day != reconDay(v.fill.At, reconZone)', 'false', 'TestReconRejectClock'),
        ('internal/bootstrap', 'local_recon.go', 'x != (reconScope{', 'false && x != (reconScope{', 'TestReconRejectDocuments'),
        ('internal/bootstrap', 'local_recon.go', 'Verifier: reconActor, Proof: x.Proof, Zone:', 'Verifier: "finance", Proof: x.Proof, Zone:', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon.go', 'NoBanks: x.NoBanks', 'NoBanks: false', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon.go', 'Asset: "BTC", Amount: x.BTC', 'Asset: "BTC", Amount: "0.01"', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon.go', 'Asset: "USDT", Amount: x.USDT', 'Asset: "ETH", Amount: x.USDT', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon.go', 's.ID <= 0 || s.Replay', 's.ID <= 0', 'TestReconRejectCut'),
        ('internal/bootstrap', 'local_recon.go', 'c.At.UnixMilli() < n.IssuedMS', 'false', 'TestReconRejectCut'),
        ('internal/bootstrap', 'local_recon.go', 'c.At.UnixMicro() >= untilUS', 'c.At.UnixMicro() > untilUS', 'TestReconRejectCut'),
        ('internal/bootstrap', 'local_recon.go', 'reconDay(c.At, c.Zone) != day', 'false', 'TestReconRejectCut'),
        ('internal/bootstrap', 'local_recon.go', 'c.LastFill <= 0', 'false', 'TestReconRejectCut'),
        ('internal/bootstrap', 'local_recon.go', 'c.LastAllocation != 0', 'false', 'TestReconRejectCut'),
        ('internal/bootstrap', 'local_recon.go', '"O"+strconv.FormatInt(c.LastTrade, 10) != v.sending.OrderID', 'false && "O"+strconv.FormatInt(c.LastTrade, 10) != v.sending.OrderID', 'TestReconRejectCut'),
        ('internal/bootstrap', 'local_recon_sheet.go', '|| x != want', '|| false && x != want', 'TestReconRejectDocuments'),
        ('internal/bootstrap', 'local_recon_sheet.go', 'CutUS: x.CutUS', 'CutUS: x.CutUS+1', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon_sheet.go', '"ORDER_ID", x.OrderID', '"ORDER_ID", x.RemoteID', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon_sheet.go', '"FEE_ASSET", x.FeeAsset', '"FEE_ASSET", "USDT"', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon_sheet.go', 'strconv.FormatInt(x.ExecutedUS, 10)', 'strconv.FormatInt(x.ExecutedUS/1000, 10)', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon_sheet.go', '"AVAILABLE", x.BTCAvailable', '"AVAILABLE", "2.02"', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon_sheet.go', '"AVAILABLE", x.USDTAvailable', '"AVAILABLE", "198600"', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon_sheet.go', '"FROZEN", x.USDTFrozen', '"FROZEN", "0"', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon_sheet.go', 'r.Cut != c', 'r.Cut.ID != c.ID', 'TestReconRejectReport'),
        ('internal/bootstrap', 'local_recon_sheet.go', 'len(r.Findings) != 1', 'len(r.Findings) == 0', 'TestReconRejectReport'),
        ('internal/bootstrap', 'local_recon_sheet.go', 'd.Difference == "0.01"', 'true', 'TestReconRejectReport'),
        ('internal/bootstrap', 'local_recon_sheet.go', 'd.Trace == "inventory"', 'true', 'TestReconRejectReport'),
        ('internal/bootstrap', 'local_recon_sheet.go', 'd.Version == 1', 'true', 'TestReconRejectReport'),
        ('internal/bootstrap', 'local_recon_sheet.go', 'd.Key == (recon.Key{Kind: "BALANCE", Asset: "BTC", Reference: "BTC", Field: "AVAILABLE"})', 'true', 'TestReconRejectReport'),
        ('internal/bootstrap', 'local_recon.go', '|| x != want', '|| false && x != want', 'TestReconRejectDocuments'),
        ('internal/bootstrap', 'local_recon.go', 'Verifier: reconActor, Proof: x.Proof, Batch:', 'Verifier: reconOwner, Proof: x.Proof, Batch:', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon.go', 'Corrected: x.Corrected', 'Corrected: x.Observed', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon.go', 'ExpectedVersion: x.ExpectedVersion', 'ExpectedVersion: "2"', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon.go', 'result.Replay != (r.correction != 0)', 'false', 'TestReconRejectCorrection'),
        ('internal/bootstrap', 'local_recon.go', 'result.ID != r.correction', 'false', 'TestReconRejectCorrection'),
        ('internal/bootstrap', 'local_recon.go', 'return "REPLAY", nil', 'return "CORRECTED", nil', 'TestReconPeerStatement'),
        ('internal/bootstrap', 'local_recon.go', 'if err == postgres.ErrInvalid {', 'if err == postgres.ErrInvalid || err == postgres.ErrCommitUnknown {', 'TestReconRejectCorrection'),
        ('internal/bootstrap', 'local_recon.go', '"RECON_SHEET", time.Now().UnixMilli()', '"RECON_SHEET", time.Now().Add(-time.Second).UnixMilli()', 'TestReconSignedScope'),
        ('internal/bootstrap', 'local_recon_sheet.go', '"RECON_CORRECTION", time.Now().UnixMilli()', '"RECON_CORRECTION", time.Now().Add(-time.Second).UnixMilli()', 'TestReconSignedScope'),
        ('internal/bootstrap', 'local_materials.go', 'if reversalCommitment(key) == p.run {', 'if false {', 'TestReversalRoles'),
        ('internal/bootstrap', 'local_materials.go', 'if x.peer.reversal != nil {', 'if false {', 'TestReversalRoles'),
        ('internal/bootstrap', 'local_materials.go', 'if r.peer != nil && r.peer.reversal != nil {', 'if false {', 'TestReversalPrivateFrames'),
        ('internal/bootstrap', 'local_reversal.go', '[]byte("lpmm/local/reversal/v1\\n")', '[]byte("lpmm/local/recon/v1\\n")', 'TestReversalRoles'),
        ('internal/bootstrap', 'local_reversal.go', 'u.Organization != issuer', 'false', 'TestReversalRoles'),
        ('internal/bootstrap', 'local_reversal.go', 'u.Principal != "finance"', 'false', 'TestReversalRoles'),
        ('internal/bootstrap', 'local_reversal.go', 'u.TradingLead = false', 'u.TradingLead = true', 'TestReversalRoles'),
        ('internal/bootstrap', 'local_reversal.go', '"RISK_READ", "SETTLEMENT_READ"', '"RISK_READ", "SETTLEMENT_READ", "SETTLEMENT_ALLOCATE"', 'TestReversalRoles'),
        ('internal/bootstrap', 'local_reversal.go', 'localChannel("ETHEREUM")', 'localChannel("BITCOIN")', 'TestReversalRoles'),
        ('internal/bootstrap', 'local_reversal.go', 'n.Run != r.peer.run', 'false', 'TestReversalScope'),
        ('internal/bootstrap', 'local_reversal.go', 'n.Entity != issuer', 'false', 'TestReversalScope'),
        ('internal/bootstrap', 'local_reversal.go', '!now.Before(issued.Add(30*time.Second))', 'now.After(issued.Add(30*time.Second))', 'TestReversalScope'),
        ('internal/bootstrap', 'local_reversal.go', 'now.UnixMicro() >= a.UntilUS', 'now.UnixMicro() > a.UntilUS', 'TestReversalScope'),
        ('internal/bootstrap', 'local_reversal.go', 'src.ExternalID != "alpha-demo"', 'false', 'TestReversalScope'),
        ('internal/bootstrap', 'local_reversal.go', 'src.Revision != 1', 'false', 'TestReversalScope'),
        ('internal/bootstrap', 'local_reversal.go', 'src.Enabled != "true"', 'false', 'TestReversalScope'),
        ('internal/bootstrap', 'local_reversal.go', 'r.client.Unallocated == r.client.Settlement', 'false', 'TestReversalScope'),
        ('internal/bootstrap', 'local_reversal.go', 'r.client.Unallocated != p.counter', 'false', 'TestReversalDocuments'),
        ('internal/bootstrap', 'local_reversal.go', 'n.IssuedMS < p.afterMS', 'false', 'TestReversalDocuments'),
        ('internal/bootstrap', 'local_reversal.go', 'd != observedPayment(d.AtMS)', 'd.Proof != "payment"', 'TestReversalDocuments'),
        ('internal/bootstrap', 'local_reversal.go', 'd.AtMS > n.IssuedMS', 'false', 'TestReversalScope'),
        ('internal/bootstrap', 'local_reversal.go', 'p.paidMS != d.AtMS', 'false', 'TestReversalDocuments'),
        ('internal/bootstrap', 'local_reversal.go', 'Counter: r.client.Unallocated', 'Counter: r.client.Settlement', 'TestReversalSequence'),
        ('internal/bootstrap', 'local_reversal.go', 'Verifier: paymentVerifier', 'Verifier: "finance"', 'TestReversalSequence'),
        ('internal/bootstrap', 'local_reversal.go', 'o.ClientOrderID != d.ClientOrderID', 'false', 'TestReversalTrade'),
        ('internal/bootstrap', 'local_reversal.go', 'o.Side != "BUY"', 'false', 'TestReversalTrade'),
        ('internal/bootstrap', 'local_reversal.go', 'o.Quantity != deal.Lot', 'false', 'TestReversalTrade'),
        ('internal/bootstrap', 'local_reversal.go', 'o.Price != deal.Price', 'false', 'TestReversalTrade'),
        ('internal/bootstrap', 'local_reversal.go', 'o.Amount != d.Amount', 'false', 'TestReversalTrade'),
        ('internal/bootstrap', 'local_reversal.go', 'o.FilledAt.UnixMicro() < src.SpecUS', 'false', 'TestReversalTrade'),
        ('internal/bootstrap', 'local_reversal.go', 'o.FilledAt.After(at)', 'o.FilledAt.UnixMilli() > at.UnixMilli()', 'TestReversalTrade'),
        ('internal/bootstrap', 'local_reversal.go', 'reconDay(o.FilledAt, reconZone) != day', 'false', 'TestReversalTrade'),
        ('internal/bootstrap', 'local_reversal.go', 'if e == orders.ErrMissing {', 'if e != nil {', 'TestReversalFailures'),
        ('internal/bootstrap', 'local_reversal.go', 'result.Replay != (p.paidMS != 0)', 'false', 'TestReversalFailures'),
        ('internal/bootstrap', 'local_reversal.go', 'result.ID != at.UnixMicro()', 'false', 'TestReversalFailures'),
        ('internal/bootstrap', 'local_reversal.go', 'd.ClientOrderID != "demo-only"', 'false', 'TestReversalDocuments'),
        ('internal/bootstrap', 'local_reversal.go', 'd.Proof != p.source.Proof', 'false', 'TestReversalDocuments'),
        ('internal/bootstrap', 'local_reversal.go', 'p.target.JournalID != "" && p.target != target', 'false', 'TestReversalUnderLock'),
        ('internal/bootstrap', 'local_reversal.go', 'Role: "ops-reader"', 'Role: "operator"', 'TestReversalSequence'),
        ('internal/bootstrap', 'local_reversal.go', 'page.NextCursor != ""', 'false', 'TestReversalOriginal'),
        ('internal/bootstrap', 'local_reversal.go', 'len(page.Journal) != 1', 'len(page.Journal) == 0', 'TestReversalUnderLock'),
        ('internal/bootstrap', 'local_reversal.go', 'page.Sources[0] != evidence', 'page.Sources[0].ID != evidence.ID', 'TestReversalOriginal'),
        ('internal/bootstrap', 'local_reversal.go', 'j != want', 'j.Amount != want.Amount', 'TestReversalOriginal'),
        ('internal/bootstrap', 'local_reversal.go', 'at.UnixMilli() < p.paidMS', 'false', 'TestReversalOriginal'),
        ('internal/bootstrap', 'local_reversal.go', 'at.UnixMilli() > issuedMS', 'false', 'TestReversalOriginal'),
        ('internal/bootstrap', 'local_reversal.go', 'book.Source != "MOVEMENT"', 'false', 'TestReversalOriginal'),
        ('internal/bootstrap', 'local_reversal.go', 'book.Status != "POSTED"', 'false', 'TestReversalOriginal'),
        ('internal/bootstrap', 'local_reversal.go', 'book.BlockedReason != "FORBIDDEN"', 'book.BlockedReason == "RESERVED"', 'TestReversalUnderLock'),
        ('internal/bootstrap', 'local_reversal.go', 'book.ReversedBy != ""', 'false', 'TestReversalOriginal'),
        ('internal/bootstrap', 'local_reversal.go', '!slices.Contains(book.Links, link)', 'false && !slices.Contains(book.Links, link)', 'TestReversalOriginal'),
        ('internal/bootstrap', 'local_reversal.go', 'len(book.Entries) != 2', 'len(book.Entries) < 2', 'TestReversalOriginal'),
        ('internal/bootstrap', 'local_reversal.go', '!slices.Contains(book.Entries, debit)', 'false && !slices.Contains(book.Entries, debit)', 'TestReversalOriginal'),
        ('internal/bootstrap', 'local_reversal.go', '!slices.Contains(book.Entries, credit)', 'false && !slices.Contains(book.Entries, credit)', 'TestReversalUnderLock'),
        ('internal/bootstrap', 'local_reversal.go', 'd != want {', 'd.Target != want.Target {', 'TestReversalDocuments'),
        ('internal/bootstrap', 'local_reversal.go', 'issuer, correctionVerifier, p.target.JournalID', 'issuer, "finance", p.target.JournalID', 'TestReversalSequence'),
        ('internal/bootstrap', 'local_reversal.go', 'fmt.Sprintf("J-CASH-%d", got.ID) != p.target.JournalID', 'false', 'TestReversalFailures'),
        ('internal/bootstrap', 'local_reversal.go', 'got.Replay != p.authorized', 'false', 'TestReversalFailures'),
        ('internal/bootstrap', 'local_reversal.go', 'if actual != p.target {', 'if actual.JournalID != p.target.JournalID {', 'TestReversalUnderLock'),
        ('internal/bootstrap', 'local_reversal.go', 'if err == errReversalScope {', 'if errors.Is(err, errReversalScope) {', 'TestReversalFailures'),
        ('internal/bootstrap', 'local_reversal.go', 'p.authorized = true', 'p.authorized = false', 'TestReversalSequence'),
        ('internal/bootstrap', 'local_start_sites.go', 'r.observe(issuer, "reconciliation", signal)', 'r.observe(issuer, "sweep", signal)', 'TestDemoMonitorRecovery'),
        # REAL-A 行情来源显式、USDT/USD 真实区间与脱锚停报停成
        ('internal/bootstrap', 'runtime.go', 'if publisher || r.TestnetFile != "" {', 'if r.TestnetFile != "" {', 'TestExplicitMarketSource'),
        ('internal/bootstrap', 'runtime.go', '|| !syntheticMode() {', '{', 'TestSyntheticBook'),
        ('internal/bootstrap', 'local_start.go', 'if !syntheticMode() {', 'if false {', 'TestSyntheticBook'),
        ('internal/bootstrap', 'synthetic.go', 'syntheticBook != "" && market.SyntheticOrigin != ""', 'syntheticBook != "" || market.SyntheticOrigin != ""', 'TestSyntheticBook'),
        # Failures that a release used to meet only in the tests of the simulated venue.
        ('internal/bootstrap', 'local_seed.go', '"RECIPIENT_MANAGE"}\n\t\tif _, err := f.ApplyRegistry(ctx, actor, command); err != nil {', '"RECIPIENT_MANAGE"}\n\t\tif _, err := f.ApplyRegistry(ctx, actor, command); err != nil && false {', 'TestSeedRecipientsLast'),
        ('internal/bootstrap', 'local_sites.go', 'revision); e != nil {', 'revision); e != nil && false {', 'TestPersistentSeedFailures'),
        ('internal/bootstrap', 'persistent.go', 'us, err := f.ClockUS(ctx)\n\tif err != nil {', 'us, err := f.ClockUS(ctx)\n\tif err != nil && false {', 'TestPersistentSeedFailures'),
        ('internal/bootstrap', 'persistent.go', 'if err = x.rehearse(ctx, f, at); err == nil {', 'if err = x.rehearse(ctx, f, at); err != nil {', 'TestPersistentSeedFailures'),
        ('internal/bootstrap', 'local_sites.go', 'cut, err := f.CaptureRecon(ctx, meta)\n\tif err != nil {', 'cut, err := f.CaptureRecon(ctx, meta)\n\tif err != nil && false {', 'TestScheduledReconciliation'),
        ('internal/bootstrap', 'local_sites.go', 'error { return fn(ctx, f) })', 'error { _ = fn(ctx, f); return nil })', 'TestLocalStoreTransactions'),
        ('internal/bootstrap', 'venue_account.go', 'error { return run(f) })', 'error { _ = run(f); return nil })', 'TestLocalStoreTransactions'),
        ('internal/bootstrap', 'run.go', 'errors.Join(err, platform.Close(), ops.Close())', 'errors.Join(err, platform.Close())', 'TestRoutesRollback'),
        ('internal/bootstrap', 'persistent_worker.go', '\t}\n\tif err != nil {\n\t\treturn err\n\t}\n\t// Close the book', '\t}\n\tif err != nil && false {\n\t\treturn err\n\t}\n\t// Close the book', 'TestTestnetWorkerReady'),
        ('internal/bootstrap', 'persistent_worker.go', 'if err := r.pin(ctx, generation); err != nil {', 'if err := r.pin(ctx, generation); err != nil && false {', 'TestTestnetWorkerReady'),
        ('internal/bootstrap', 'persistent.go', 'if ctx.Err() != nil {\n\t\t\t\treturn nil', 'if ctx.Err() != nil && false {\n\t\t\t\treturn nil', 'TestTestnetWorkerReady'),
        ('internal/adapters/postgres', 'market_lease.go', "=nullif('\" + market.SyntheticOrigin + \"',''))\"", "='\" + market.SyntheticOrigin + \"')\"", 'TestMarketOrigin'),
        # What a release does in the place of the simulated venue. These run without the tag.
        ('internal/bootstrap', 'release.go', 'syntheticMode() bool       { return false }', 'syntheticMode() bool       { return true }', 'TestReleaseHasNothingSimulated'),
        ('internal/bootstrap', 'release.go', 'syntheticName() string     { return "" }', 'syntheticName() string     { return "alpha" }', 'TestReleaseHasNothingSimulated'),
        ('internal/bootstrap', 'release.go', '{ return [2]string{} }', '{ return [2]string{"2", "200000"} }', 'TestReleaseHasNothingSimulated'),
        ('internal/bootstrap', 'release.go', '{ return market.Snapshot{} }', '{ return market.Snapshot{Source: feed()} }', 'TestReleaseHasNothingSimulated'),
        ('internal/bootstrap', 'release.go', 'type simulatedSites struct{}', 'type simulatedSites struct{ wheel bool }', 'TestReleaseHasNothingSimulated'),
        ('internal/bootstrap', 'release.go', 'type simulatedInput struct{}', 'type simulatedInput struct{ rehearsal bool }', 'TestReleaseHasNothingSimulated'),
        ('internal/bootstrap', 'release.go', 'prepareRehearsal() error { return nil }', 'prepareRehearsal() error { return errSimulation }', 'TestReleaseSeedHasNoRehearsal'),
        ('internal/bootstrap', 'release.go', 'localFacts, time.Time) error { return nil }', 'localFacts, time.Time) error { return errSimulation }', 'TestReleaseSeedHasNoRehearsal'),
        ('internal/bootstrap', 'release.go', 'Config, features) error { return errSimulation }', 'Config, features) error { return nil }', 'TestReleaseRefusesSimulation'),
        ('internal/bootstrap', 'release.go', 'time.Time) error { return errSimulation }}', 'time.Time) error { return errIsolation }}', 'TestReleaseRefusesSimulation'),
        ('internal/bootstrap', 'runtime.go', 'if r.Market == synthetic && !syntheticMode() {', 'if false {', 'TestReleaseRefusesSimulation'),
        ('internal/bootstrap', 'runtime.go', '|| !syntheticMode() {', '{', 'TestReleaseRefusesSimulation'),
        ('internal/domain/market', 'origin_release.go', 'const SyntheticOrigin = ""', 'const SyntheticOrigin = "fixture"', 'TestReleaseHasNoSyntheticOrigin'),
        ('internal/domain/market', 'origin_release.go', 'return false', 'return true', 'TestReleaseHasNoSyntheticOrigin'),
        ('internal/domain/market', 'origin.go', 'SyntheticOrigin != "" && origin', 'origin', 'TestSyntheticOrigin'),
        ('internal/domain/market', 'origin.go', 'origin == SyntheticOrigin', 'true', 'TestSyntheticOrigin'),
        ('internal/bootstrap', 'peg.go', 'age >= limit', 'age >= 9*limit', 'TestPegSelection'),
        ('internal/bootstrap', 'peg.go', 'age >= marketSignalTTL', 'age >= 9*marketSignalTTL', 'TestPegDisagreement'),
        ('internal/bootstrap', 'peg.go', 'age >= marketSignalTTL', 'age >= limit', 'TestPegDisagreement'),
        ('internal/bootstrap', 'peg.go', 'age >= 0 && age < pegRecent', 'age != age', 'TestPegSelection'),
        ('internal/bootstrap', 'peg.go', 'age >= 0 && age < pegRecent', 'age == age', 'TestPegSelection'),
        ('internal/bootstrap', 'peg.go', 'age < 0 ||', '', 'TestPegSelection'),
        ('internal/bootstrap', 'peg.go', 'len(names) == 0 || errors.Join', 'errors.Join', 'TestPegSelection'),
        ('internal/bootstrap', 'peg.go', 'gap.Cmp(spread) > 0', 'gap.Cmp(spread) > 9', 'TestPegDisagreement'),
        ('internal/bootstrap', 'peg.go', 'fixed("0.01")', 'fixed("0.0101")', 'TestPegDisagreement'),
        ('internal/bootstrap', 'peg.go', 'next.Bid.Min(bid)', 'next.Bid.Max(bid)', 'TestPegSelection'),
        ('internal/bootstrap', 'peg.go', 'next.Ask.Max(ask)', 'next.Ask.Min(ask)', 'TestPegSelection'),
        ('internal/bootstrap', 'peg.go', 'b.At.Before(next.At)', 'b.At.After(next.At)', 'TestPegSelection'),
        ('internal/bootstrap', 'peg.go', 'if b.At.After(p.latest[source].At) {', 'if true {', 'TestPegSelection'),
        ('internal/bootstrap', 'peg.go', 'next.Version++', 'next.Version = 1', 'TestPegSelection'),
        ('internal/bootstrap', 'peg.go', 'b.Pair != pegSymbol ||', '', 'TestPegWatch'),
        ('internal/bootstrap', 'binance.go', 'b.Peg = r.pegs.current(time.Now())', '_ = r.pegs.current(time.Now())', 'TestPegWatch'),
        ('internal/bootstrap', 'persistent.go', 'if peg.Valid() && ', 'if ', 'TestPegObservation'),
        ('internal/bootstrap', 'persistent.go', 'delete(x.Observations, "USDT")', '', 'TestPegObservation'),
        ('internal/bootstrap', 'persistent.go', 'max(observed, pegAt)', 'observed', 'TestPegObservation'),
        ('internal/bootstrap', 'persistent.go', 'min(expires, pegUntil)', 'expires', 'TestPegObservation'),
        ('internal/adapters/postgres', 'market.go', 'if _, ok := knownOrigin(b.Origin); !ok {', 'if _, ok := knownOrigin(b.Origin); false && !ok {', 'TestMarketOrigin'),
        ('internal/adapters/postgres', 'market.go', 'e3 != nil || !known {', 'e3 != nil || false && !known {', 'TestMarketOrigin'),
        ('internal/adapters/postgres', 'market.go', 'return false, false', 'return false, true', 'TestMarketOrigin'),
        ('internal/adapters/postgres', 'market.go', 'name == brokerOrigin || market.Synthetic(name)', 'true', 'TestMarketOrigin'),
        ('internal/adapters/postgres', 'market.go', 'if _, err = levels.peg(); err != nil {', 'if _, err = levels.peg(); false {', 'TestMarketPeg'),
        ('internal/adapters/postgres', 'market.go', 'p.Until.Sub(p.At) > market.PegTTL', 'false', 'TestMarketPeg'),
        ('internal/adapters/postgres', 'market.go', 'e2 != nil || !p.Valid() ||', 'e2 != nil ||', 'TestMarketPeg'),
        ('internal/adapters/postgres', 'orders_gate.go', 'f.band = pegBand{g.Plan.PegLower.String(), g.Plan.PegUpper.String()}', 'f.band = pegBand{"0", "9"}', 'TestDeskMarketLease/live'),
        ('internal/adapters/postgres', 'recon.go', 'amount.Parse(q.AnchorHigh, 18)', 'amount.Parse("", 18)', 'TestReconciliationRebuild'),
        ('internal/app/marketdata', 'session.go', 'Origin: market.SyntheticOrigin', 'Origin: "kraken"', 'TestReadinessRequiresFreshAuthority'),
        ('internal/domain/market', 'market.go', 'p.Ask.Cmp(p.Bid) >= 0', 'true', 'TestPegValidity'),
        ('internal/domain/market', 'market.go', 'p.Until.After(p.At)', 'true', 'TestPegValidity'),
        ('internal/domain/catalog', 'catalog.go', 'm.High.Cmp(a.upper) > 0', 'm.Price.Cmp(a.upper) > 0', 'TestSpotAndStableRoutes'),
        ('internal/domain/catalog', 'catalog.go', 'm.High.Cmp(m.Price) < 0', 'false', 'TestSpotAndStableRoutes'),
        ('internal/domain/catalog', 'catalog.go', 'cmp.Or(s.Lower, DefaultLower)', 'cmp.Or(s.Lower, "0.9")', 'TestSpotAndStableRoutes'),
        ('internal/domain/catalog', 'catalog.go', 'cmp.Or(s.Upper, DefaultUpper)', 'cmp.Or(s.Upper, "1.1")', 'TestSpotAndStableRoutes'),
        ('internal/adapters/cex', 'public_depth.go', 'if !currentPublicObservation(raw.Time, at) {', 'if false {', 'TestCoinbaseWire'),
        ('internal/adapters/cex', 'public_depth.go', 'raw.InAuction ||', '', 'TestCoinbaseWire'),
        ('internal/adapters/cex', 'public_depth.go', 'if f.bitstamp() || coinbase {', 'if f.bitstamp() {', 'TestCoinbaseCache'),
        ('internal/adapters/cex', 'public_depth.go', 'return none, errSameImage', 'return none, venue.ErrUnknown', 'TestCoinbaseCache'),
        ('internal/adapters/cex', 'public_depth.go', 'name = "USDTZUSD"', 'name = "XBTUSDT"', 'TestPublicPeg'),
        ('internal/adapters/cex', 'public_depth.go', 'book.Pair = "USDT/USD"', 'book.Pair = "BTC/USDT"', 'TestPublicPeg'),
        ('internal/adapters/cex', 'public_depth.go', 'h.next = at.Add(h.spacing)', 'h.next = now', 'TestPublicHostBudget'),
        ('internal/adapters/cex', 'public_depth.go', '{url: krakenPegURL, host: kraken}', '{url: krakenPegURL, host: coinbase}', 'TestPublicHostBudget'),
        ('internal/adapters/cex', 'public_depth.go', 'if ctx.Err() != nil || time.Now().Before(h.until) {', 'if ctx.Err() != nil {', 'TestPublicHostPause'),
        ('internal/adapters/cex', 'public_depth.go', 'until.After(h.until)', '!until.IsZero()', 'TestPublicHostPause'),
        ('internal/adapters/cex', 'public_depth.go', 'if err == errThrottled {', 'if false {', 'TestPublicHostPause'),
        ('internal/adapters/cex', 'public_depth.go', 'code == "EGeneral:Too many requests"', 'false', 'TestPublicHostPause'),
        ('internal/adapters/cex', 'public_depth.go', 'strings.HasPrefix(code, "EService: Throttled")', 'false', 'TestPublicHostPause'),
        ('internal/adapters/cex', 'public_depth.go', '|| f.bitstamp() && book.Version == f.last', '', 'TestBitstampRepeat'),
        ('internal/adapters/cex', 'public_depth.go', 'f.bitstamp() && book.Version == f.last', 'f.bitstamp() && book.Version <= f.last', 'TestBitstampRepeat'),
        ('internal/adapters/cex', 'public_depth.go', '&& uint64(micros) != f.last', '', 'TestBitstampRepeat'),
        ('internal/adapters/cex', 'public_depth.go', '|| !currentPublicObservation(image, at)', '', 'TestBitstampRepeat'),
        ('internal/adapters/postgres', 'orders_quote.go', 'AnchorLower: g.Plan.PegLower.String()', 'AnchorLower: ""', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'recon.go', 'cmp.Or(band.Lower, q.AnchorLower)', 'band.Lower', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'recon.go', 'cmp.Or(band.Upper, q.AnchorUpper)', 'band.Upper', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'recon.go', 'p.PegLower.String() != q.AnchorLower', 'false', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'recon.go', 'p.PegUpper.String() != q.AnchorUpper', 'false', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'recon.go', 'Origin: q.AnchorOrigin', 'Origin: "kraken"', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'recon.go', 'Version: q.AnchorVersion', 'Version: 1', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'orders_quote.go', 'AnchorHigh: g.stable.High.String()', 'AnchorHigh: g.stable.Price.String()', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'orders_quote.go', 'book.Origin == ""', 'false', 'TestQuoteSourceSwitch'),
        ('internal/domain/catalog', 'catalog.go', 'm.Origin == ""', 'false', 'TestNewAssetRequiresApproval'),
        ('internal/domain/catalog', 'catalog.go', 'm.Version <= 0', 'false', 'TestNewAssetRequiresApproval'),
        ('internal/domain/risk', 'mark.go', 'if net.Sign() < 0 {', 'if net.Sign() > 0 {', 'TestMarkSides'),
        ('internal/domain/risk', 'mark.go', 'm.Short.Cmp(m.Long) >= 0', 'true', 'TestMarkSides'),
        ('internal/domain/risk', 'mark.go', 'm.Source != "" &&', '', 'TestMarkSides'),
        ('internal/domain/risk', 'mark.go', 'm.Version > 0 &&', '', 'TestMarkSides'),
        ('internal/domain/capacity', 'limits.go', 'now.UnixMicro() < v.UntilUS', 'now.UnixMicro() <= v.UntilUS', 'TestLimits'),
        ('internal/domain/orders', 'routes.go', 'now.Before(c.Until) && !c.Halted', '!c.Halted', 'TestProjectedRisk'),
        ('internal/domain/orders', 'routes.go', 'low, high = b.Peg.Bid, b.Peg.Ask', 'low, high = b.Peg.Ask, b.Peg.Bid', 'TestBookMarkDirections'),
        ('internal/domain/orders', 'routes.go', 'bid.Round(amount.MaxScale, amount.Floor)', 'bid.Round(amount.MaxScale, amount.Ceiling)', 'TestBookMarkDirections'),
        ('internal/domain/orders', 'routes.go', 'ask.Round(amount.MaxScale, amount.Ceiling)', 'ask.Round(amount.MaxScale, amount.Floor)', 'TestBookMarkDirections'),
        ('internal/domain/orders', 'routes.go', 'case quote != "USD":', 'case false:', 'TestBookMarkDirections'),
        ('internal/domain/orders', 'routes.go', 'if b.Peg.At.Before(m.At) {', 'if false {', 'TestBookMarkDirections'),
        ('internal/adapters/postgres', 'orders_gate.go', '!g.withinSingle()', 'false && !g.withinSingle()', 'TestBoardSignedQuoteCut'),
        ('internal/adapters/postgres', 'orders_gate.go', 'price := g.stable.High', 'price := g.stable.Price', 'TestAnchorLadderPrice'),
        ('internal/adapters/postgres', 'orders_gate.go', '.USDPerBase.Short', '.USDPerBase.Long', 'TestBoardSignedQuoteCut'),
        ('internal/adapters/postgres', 'risk_control.go', 'm := mark.For(q)', 'm := mark.Long', 'TestEvaluateTransaction'),
        ('internal/adapters/postgres', 'risk_control.go', '!mark.Valid()', 'false', 'TestEvaluateTransaction'),
        ('internal/adapters/postgres', 'policy_books.go', 'm.Short.Cmp(prices[asset]) > 0', 'true', 'TestQuotePrices'),
        ('internal/adapters/postgres', 'policy_books.go', 'time.UnixMicro(us).Before(b.Peg.Until)', 'time.UnixMicro(us-1).Before(b.Peg.Until)', 'TestQuotePrices'),
        ('internal/bootstrap', 'persistent.go', 'end.Before(c.Until)', 'false', 'TestLiveControlWindow'),
        ('internal/bootstrap', 'persistent.go', 'b.Peg.At.After(c.At)', 'false', 'TestLiveControlWindow'),
        ('internal/bootstrap', 'persistent.go', 'x.Controls = priced(x.Controls, best)', '_ = priced(x.Controls, best)', 'TestPegObservation'),
        ('internal/bootstrap', 'testnet_hedge.go', 'fresh, ok := hedgeInput(c.Config, current, time.Now())\n\t\tif !ok {', 'fresh, ok := hedgeInput(c.Config, current, time.Now())\n\t\tif !ok && false {', 'TestTestnetFailClosed/late-range'),
        # A price lives no longer than its USDT/USD range, here and at both writes.
        ('internal/bootstrap', 'local_seed.go', '!now.Before(book.Peg.Until)', 'false', 'TestLiveControlWindow'),
        ('internal/bootstrap', 'testnet_hedge.go', 'req, ok := hedgeInput(c.Config, book, time.Now())', 'req, ok := hedgeInput(c.Config, book, book.At)', 'TestTestnetFailClosed/expired-range'),
        ('internal/bootstrap', 'testnet_hedge.go', 'fresh, ok := hedgeInput(c.Config, current, time.Now())', 'fresh, ok := hedgeInput(c.Config, current, current.At)', 'TestTestnetFailClosed/late-expired'),
        ('internal/bootstrap', 'testnet_hedge.go', 'if errors.Is(err, risk.ErrUnpriced) {', 'if false {', 'TestTestnetFailClosed/reserve-unpriced'),
        ('internal/bootstrap', 'testnet_hedge.go', '|| errors.Is(err, risk.ErrUnpriced) {', '{', 'TestTestnetFailClosed/acquire-unpriced'),
        ('internal/adapters/postgres', 'hedges.go', '!time.UnixMicro(us).Before(r.PricedUntil)', 'false', 'TestHedgeReservationFailures'),
        ('internal/adapters/postgres', 'hedges.go', '!time.UnixMicro(us).Before(r.PricedUntil)', 'time.UnixMicro(us).After(r.PricedUntil)', 'TestAcquireHedgeBoundary'),
        # A band gives way to its dollar limit and never stops a reduction.
        ('internal/domain/risk', 'decision.go', 'c, tightened := c.Fit(in.USDPerBase)', '_, tightened := c.Fit(in.USDPerBase)', 'TestBandWithinDollarLimit'),
        ('internal/domain/risk', 'decision.go', 'usd.Cmp(l.MaxUSD) <= 0', 'usd.Cmp(l.MaxUSD) < 0', 'TestBandWithinDollarLimit'),
        ('internal/domain/risk', 'decision.go', 'l.MaxUSD.Div(rate, amount.MaxScale, amount.Floor)', 'l.MaxUSD.Div(rate, amount.MaxScale, amount.Ceiling)', 'TestBandWithinDollarLimit'),
        ('internal/domain/risk', 'decision.go', 'c.Short.fit(m.Short)', 'c.Short.fit(m.Long)', 'TestBandWithinDollarLimit'),
        ('internal/domain/risk', 'decision.go', 'Alarm: fallback || tightened', 'Alarm: fallback', 'TestBandWithinDollarLimit'),
        ('internal/app/policyboard', 'profile.go', 'parse(r.Marks[i].BufferBPS)', 'parse("0")', 'TestSignedBandLimit'),
        ('internal/app/policyboard', 'profile.go', 'side = c.Long', 'side = c.Short', 'TestSignedBandLimit'),
        ('internal/app/policyboard', 'profile.go', 'if !ok || price.Sign() <= 0 {', 'if !ok {', 'TestSignedBandLimit'),
        ('internal/app/policyboard', 'profile.go', 'if !ok || price.Sign() <= 0 {', 'if !ok || i < 0 || price.Sign() <= 0 {', 'TestSignedBandLimit'),
        ('internal/app/policyboard', 'profile.go', 'return ok && side.Band.Sign() == 0', 'return ok', 'TestSignedBandLimit'),
        ('internal/app/policyboard', 'profile.go', 'return ok && side.Band.Sign() == 0', 'return false', 'TestSignedBandLimit'),
        ('internal/app/policyboard', 'profile.go', 'return a.Cmp(b) > 0', 'return a.Cmp(b) >= 0', 'TestSignedBandLimit'),
        ('internal/app/policyboard', 'profile.go', 'next, last = l.LongBand, was.LongBand', 'next, last = l.LongBand, was.ShortBand', 'TestSignedBandLimit'),
        ('internal/adapters/postgres', 'policy_apply.go', 'notice, ok = b.banded(v.Rule, x.Value)', 'notice, _ = b.banded(v.Rule, x.Value)', 'TestBoardBandLimit'),
        ('internal/adapters/postgres', 'policy_apply.go', 'return board.BandTightened, term == "USD"', 'return board.BandTightened, false', 'TestBoardBandLimit'),
        ('internal/adapters/postgres', 'policy_apply.go', 'return board.BandTightened, term == "USD"', 'return board.BandTightened, true', 'TestBoardBandLimit'),
        ('internal/adapters/postgres', 'policy_apply.go', 'return board.BandTightened, term == "USD"', 'return "", term == "USD"', 'TestBoardBandLimit'),
        ('internal/adapters/postgres', 'ops_board.go', 'Notice: v.Notice', 'Notice: ""', 'TestBoardConsoleAccess'),
        ('internal/adapters/postgres', 'policy_apply.go', 'term == "BAND" && c < 0', 'term == "BAND" && c > 0', 'TestBoardBandLimit'),
        ('internal/adapters/postgres', 'policy_apply.go', 'term == "USD" && c > 0', 'term == "USD" && c < 0', 'TestBoardBandLimit'),
        ('internal/adapters/postgres', 'policy_apply.go', '!b.importable(approved)', '!b.importable(approved) && false', 'TestBoardBandLimit'),
        # Only a wider band waits for a price that it fits.
        ('internal/adapters/postgres', 'policy_apply.go', 'if i < 0 && price.Sign() == 0 {', 'if false {', 'TestBoardImportAgainstApproved'),
        ('internal/adapters/postgres', 'policy_apply.go', 'if i < 0 && price.Sign() == 0 {', 'if price.Sign() == 0 {', 'TestBoardImportAgainstApproved'),
        ('internal/adapters/postgres', 'policy_apply.go', 'l.Wider(approved[i], long)', 'true', 'TestBoardImportAgainstApproved'),
        ('internal/adapters/postgres', 'policy_apply.go', 'l.Wider(approved[i], long)', 'false', 'TestBoardImportAgainstApproved'),
        # A small move between reserve and claim keeps the reserved order.
        ('internal/app/hedge', 'plan.go', 'fixed.Mode != d.Mode || ', '', 'TestRecheckNeedsSameMode'),
        ('internal/app/hedge', 'plan.go', 'Cmp(reducible(d)) > 0', 'Cmp(aligned) > 0', 'TestRecheckAfterSmallMove'),
        ('internal/app/hedge', 'plan.go', 'd.Net.Abs().Sub(other)', 'd.Net.Abs().Add(other)', 'TestRecheckAfterSmallMove'),
        ('internal/app/hedge', 'plan.go', 'other = d.Pending.Buy', 'other = d.Pending.Sell', 'TestRecheckAfterSmallMove'),
        ('internal/domain/capacity', 'limits.go', 'v.Source == ""', 'false', 'TestLimits'),
        ('internal/domain/orders', 'routes.go', 'rate := c.USDPerBase.Short', 'rate := c.USDPerBase.Long', 'TestCounterRate'),
        ('internal/domain/orders', 'routes.go', 'if p.FXOp == catalog.Multiply {', 'if false {', 'TestCounterRate'),
        ('internal/domain/orders', 'routes.go', 'Rate: stable.High.String()', 'Rate: stable.Price.String()', 'TestCounterRate'),
        ('internal/domain/orders', 'routes.go', 'Source: stable.Origin', 'Source: counter', 'TestCounterRate'),
        ('internal/domain/orders', 'routes.go', 'if counter == "USD" {', 'if counter != "USD" {', 'TestCounterRate'),
        ('internal/domain/orders', 'routes.go', 'UntilUS: c.Until.UnixMicro()', 'UntilUS: c.Until.UnixMicro() + 1', 'TestCounterRate'),
        ('internal/adapters/postgres', 'recon.go', 'n.String() == c.Notional', 'n.Sign() > 0', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'recon.go', 'time.UnixMicro(c.AtUS))', 'time.Now())', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'recon.go', 'c.Held == c.Notional', 'true', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'recon.go', 'c.FX.From == counter', '(true || c.FX.From == counter)', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'recon.go', 'c.FX.Into == c.Currency', 'true', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'recon.go', '|| !t.Charge.exact(t.Pair, a.Amount)', '', 'TestReconciliationRebuild'),
        ('internal/adapters/postgres', 'ops_risk.go', 'if x.Unrealized = nil; profit != nil {', 'if profit != nil {', 'TestFrameValuation'),
        ('internal/adapters/postgres', 'ops_risk.go', 'p.Cmp(*profit) < 0', 'p.Cmp(*profit) > 0', 'TestFrameValuation'),
        ('internal/adapters/postgres', 'ops_risk.go', '	if !h.Shared {', '	if h.Shared {', 'TestEndedHedgeAlert'),
        ('internal/adapters/postgres', 'ops_risk.go', 'if risk.DeskOf(h.Pair) == risk.ConversionDesk {', 'if risk.DeskOf(h.Pair) != risk.ConversionDesk {', 'TestEndedHedgeAlert'),
        ('internal/adapters/postgres', 'ops_risk.go', 'net.Mul(b.Asks[0].Price)', 'net.Mul(b.Bids[0].Price)', 'TestFrameValuation'),
        ('internal/adapters/postgres', 'ops_risk.go', '&& c.Route.Pair != x.Pair', '&& false', 'TestFrameValuation'),
        ('internal/adapters/postgres', 'ops_risk.go', '!time.UnixMicro(us).Before(b.Peg.Until)', 'false', 'TestFrameValuation'),
        ('internal/adapters/postgres', 'ops_risk.go', 'x.Sendable = new("0")', 'x.Sendable = &x.Net', 'TestFrameValuation'),
        ('internal/adapters/postgres', 'ops_risk.go', 'if x.Net == "0" {', 'if false {', 'TestFrameDesks'),
        ('internal/adapters/postgres', 'orders_gate.go', 'errors.Is(err, risk.ErrUnpriced)', 'false', 'TestQuoteRejectionFacts'),
        ('internal/adapters/postgres', 'orders_gate.go', '!o.At.After(g.At) && ', '', 'TestAllLegControlsBeforePortfolio'),
        ('internal/adapters/postgres', 'orders_gate.go', '&& g.At.Before(o.Until)', '', 'TestAllLegControlsBeforePortfolio'),
        ('internal/adapters/postgres', 'orders_gate.go', 'g.marks[asset+"/USD"]', 'g.marks[asset]', 'TestAllLegControlsBeforePortfolio'),
        ('internal/adapters/postgres', 'orders_gate.go', 'Long: o.Price, Short: o.High', 'Long: o.High, Short: o.Price', 'TestAllLegControlsBeforePortfolio'),
        ('internal/adapters/postgres', 'risk_control.go', 'risk.ErrUnpriced', 'risk.ErrInvalid', 'TestEvaluateTransaction'),
        ('internal/bootstrap', 'local_seed.go', 'market.StableDollar: stable', '"USDT": stable', 'TestLiveControlWindow'),
        ('internal/domain/orders', 'routes.go', 'Price: b.Peg.Bid', 'Price: b.Peg.Ask', 'TestBookMarkDirections'),
        # No reported balance, no quote and no order.
        ('internal/adapters/postgres', 'orders_gate.go', 'if s.InventoryUnknown {', 'if false {', 'TestInventoryUnknown'),
        ('internal/app/desk', 'desk.go', 's.InventoryUnknown = x.InventoryUnknown', 's.InventoryUnknown = false', 'TestScopeFromTicket'),
        ('internal/app/desk', 'errors.go', 'case errors.Is(err, orders.ErrInventory):', 'case false:', 'TestRejectionCodes'),
        ('internal/bootstrap', 'persistent.go', 'x.InventoryUnknown = expires == 0', 'x.InventoryUnknown = false', 'TestPersistentRefresh'),
        ('internal/bootstrap', 'persistent.go', ' && !x.InventoryUnknown', '', 'TestPersistentRefresh'),
        ('internal/bootstrap', 'persistent_worker.go', 'if r.sandbox != nil || r.mode == synthetic {', 'if true {', 'TestLiveWorker'),
        # Outside the harness the seed makes up no recipient, proof or balance.
        ('internal/bootstrap', 'synthetic.go', 'x.rehearsal = syntheticMode(); !x.rehearsal', 'x.rehearsal = true; !x.rehearsal', 'TestPersistentSeedWithoutMaterials'),
        ('internal/bootstrap', 'synthetic.go', 'if !x.rehearsal {\n', 'if false {\n', 'TestPersistentSeedWithoutMaterials'),
        ('internal/bootstrap', 'persistent.go', 'if cfg.Market == "testnet" {\n\t\tx.opening', 'if false {\n\t\tx.opening', 'TestPersistentSeedWithoutMaterials'),
        ('internal/bootstrap', 'persistent.go', 'x.opening = cfg.Testnet.opening', '_ = cfg.Testnet.opening', 'TestPersistentSeedWithoutMaterials'),
        ('internal/bootstrap', 'persistent.go', 'if x.opening[0].Available.Sign() == 0 {', 'if false {', 'TestPersistentSeedWithoutMaterials'),
        ('internal/bootstrap', 'persistent.go', 'if market == "testnet" {', 'if false {', 'TestPersistentSeedWithoutMaterials'),
        ('internal/bootstrap', 'local_seed.go', 'if asset.Available.Sign() == 0 {', 'if false {', 'TestPersistentSeedWithoutMaterials'),
        # The venue account sets the rate, the end and the size of the testnet authority.
        ('internal/adapters/cex', 'testnet_orders.go', 'fees, buy.Max(sell), rules', 'fees, buy.Min(sell), rules', 'TestTestnetSnapshotTerms'),
        ('internal/adapters/cex', 'testnet_orders.go', 'fees, buy.Max(sell), rules', 'fees, testnetMaxRate, rules', 'TestTestnetSnapshotTerms'),
        ('internal/adapters/cex', 'testnet_orders.go', ' || t.limit.Cmp(rules.MaxNotional) < 0', '', 'TestTestnetSnapshotTerms'),
        ('internal/adapters/cex', 'testnet_orders.go', 'if rules.MaxNotional.Sign() == 0 || t.limit.Cmp(rules.MaxNotional) < 0 {', 'if true {', 'TestTestnetSnapshotTerms'),
        ('internal/app/hedge', 'plan.go', 'aligned = aligned.Min(fits)', '_ = fits', 'TestOrderCapSplitsExposure'),
        ('internal/app/hedge', 'plan.go', 'levels[0].Price.Max(levels[len(levels)-1].Price)', 'levels[len(levels)-1].Price', 'TestOrderCapSplitsExposure'),
        ('internal/app/hedge', 'plan.go', 'levels[0].Price.Max(levels[len(levels)-1].Price)', 'levels[0].Price', 'TestOrderCapSplitsExposure'),
        ('internal/bootstrap', 'persistent.go', 'x.approval.UntilUS = cfg.Testnet.UntilUS', '_ = cfg.Testnet.UntilUS', 'TestRuntimeTestnetTerms'),
        ('internal/bootstrap', 'persistent.go', 'cfg.Testnet.FeeRate, "5000"', '"0.001", "5000"', 'TestTestnetInitialWallet'),
        ('internal/bootstrap', 'persistent.go', 'x.resize(testnetSizes)', 'x.resize(demoSizes)', 'TestTestnetInitialWallet'),
        ('internal/bootstrap', 'testnet_hedge.go', '&& t.UntilUS > seeded.UnixMicro()', '', 'TestTestnetInitialWallet'),
        ('internal/bootstrap', 'testnet_hedge.go', 'rate.String() == t.FeeRate', 'rate.Sign() >= 0', 'TestTestnetInitialWallet'),
        ('internal/bootstrap', 'testnet_hedge.go', 'if rate.Cmp(w.fee) > 0 {', 'if false {', 'TestTestnetWorker'),
        ('internal/bootstrap', 'testnet_hedge.go', 'if !initial && errors.Is(err, venue.ErrUnavailable) {', 'if errors.Is(err, venue.ErrUnavailable) {', 'TestTestnetSnapshotMiss'),
        ('internal/bootstrap', 'testnet_hedge.go', 'if !initial && errors.Is(err, venue.ErrUnavailable) {', 'if !initial && err != nil {', 'TestTestnetSnapshotMiss'),
        ('internal/bootstrap', 'testnet_hedge.go', 'if !initial && errors.Is(err, venue.ErrUnavailable) {', 'if false {', 'TestTestnetSnapshotMiss'),
        ('internal/bootstrap', 'testnet_hedge.go', 'errors.Join(errDepthDisconnected, err)', 'errDepthDisconnected', 'TestTestnetSnapshotMiss'),
        ('internal/bootstrap', 'testnet_hedge.go', 'if ctx.Err() == nil {\n\t\t\tslog.Warn("测试网账户读取失败', 'if true {\n\t\t\tslog.Warn("测试网账户读取失败', 'TestTestnetSnapshotMiss'),
        ('internal/adapters/cex', 'testnet.go', 'res.StatusCode >= http.StatusInternalServerError', 'false', 'TestTestnetCutShort'),
        ('internal/adapters/cex', 'testnet.go', 'res.StatusCode >= http.StatusInternalServerError', 'res.StatusCode != http.StatusOK', 'TestTestnetCutShort'),
        ('internal/adapters/cex', 'testnet.go', 'res.StatusCode)\n\t\treturn nil, errCutShort\n\t}\n\tif len(data)', 'res.StatusCode)\n\t\treturn nil, venue.ErrUnknown\n\t}\n\tif len(data)', 'TestTestnetCutShort'),
        ('internal/adapters/cex', 'testnet.go', 'fmt.Errorf("answer cut short: %w", venue.ErrUnknown)', 'fmt.Errorf("answer cut short: %w", venue.ErrUnavailable)', 'TestTestnetCutShort'),
        ('internal/adapters/cex', 'testnet_orders.go', 'errors.Is(err, errCutShort)', 'errors.Is(err, venue.ErrUnknown)', 'TestTestnetCutShort'),
        ('internal/bootstrap', 'testnet_hedge.go', 'if rate.Cmp(w.fee) > 0 {', 'if rate.Cmp(w.fee) != 0 {', 'TestTestnetWorker'),
        ('internal/bootstrap', 'runtime_database.go', 'cfg.Market, cfg.Testnet = "testnet", &keys.Testnet', 'cfg.Market = "testnet"', 'TestRuntimeTestnetTerms'),
        # An ended hedge waits for one operator to confirm that exact end.
        ('internal/adapters/postgres', 'hedge_resume.go', 'if !s.EntityWide() || !s.TradingLead {', 'if !s.EntityWide() {', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'if !s.EntityWide() || !s.TradingLead {', 'if !s.TradingLead {', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'if action == hedgeResume {', 'if false {', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'expected == 0 || err != nil', 'err != nil', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'case x.Version != expected:', 'case x.Version > expected:', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'case x.Version != expected:', 'case x.Version < expected:', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'case !x.resumption.settled:', 'case false:', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'case x.resumption.confirmed:', 'case false:', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'c.Terminal != x.State || ', '', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'filled.String() != x.Filled', 'filled.Sign() < 0', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'x.resumption.reviewers, s.Actor', 'x.resumption.reviewers[:0], s.Actor', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'x.resumption.reviewers, s.Actor', 'x.resumption.reviewers[:min(1, len(x.resumption.reviewers))], s.Actor', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'row.Settled && !s.Review', 'row.Settled', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'if !venue.State(s.State).Terminal() {', 'if !venue.State(s.State).Terminal() && false {', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'if !identifier.MatchString(entity) {', 'if false {', 'TestRestoreHedgeEndings'),
        ('internal/adapters/postgres', 'ops_review.go', 'x.Review || x.resumption.ended && !x.resumption.settled', 'x.Review', 'TestHedgeResumeUnsettled'),
        ('internal/adapters/postgres', 'hedge_reports.go', 'prior.Announced, prior.Review = a.Announced, true', 'prior.Review = true', 'TestReceiptProofHistory'),
        ('internal/bootstrap', 'persistent.go', 'if cfg.Action != "wallet" {', 'if cfg.Action == "worker" {', 'TestStartRestoresHedgeEndings'),
        ('internal/bootstrap', 'persistent.go', 'if cfg.Action != "wallet" {', 'if true {', 'TestStartRestoresHedgeEndings'),
        ('internal/bootstrap', 'persistent.go', 'if len(missing) > 0 {', 'if false {', 'TestStartRestoresHedgeEndings'),
        ('internal/bootstrap', 'persistent.go', 'if len(missing) > 0 {', 'if true {', 'TestStartRestoresHedgeEndings'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'x.resumption.confirmed = true', '', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'hedge_resume.go', 'Version: c.ExpectedVersion, OldValue: x.State', 'Version: opNumber(x.Version+1), OldValue: x.State', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'ops.go', 's.CanWrite(m.grant)', 's.CanWrite(m.action)', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'ops.go', 's.CanWrite(actionGrant(row.Action))', 's.CanWrite(row.Action)', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'ops.go', 'case hedgeResume:\n\t\tif !s.TradingLead {', 'case hedgeResume:\n\t\tif false {', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'ops.go', 'hedgeResume, "EXTERNAL_READ", x.Reason, x.ExternalID', 'hedgeResume, "EXTERNAL_READ", x.Reason, ""', 'TestHedgeResume'),
        ('internal/adapters/postgres', 'ops_review_page.go', ' && receipt.Audit.Kind != hedgeResume', '', 'TestReviewDeliveryBounds'),
        ('internal/adapters/postgres', 'ops_risk.go', '"REJECTED": "被拒"', '"REJECTED": "已撤余"', 'TestEndedHedgeAlert'),
        ('internal/adapters/postgres', 'ops_risk.go', '"FILLED": "撤余后补记为全部成交"', '"FILLED": "已撤余"', 'TestEndedHedgeAlert'),
        ('internal/adapters/postgres', 'ops_risk.go', 'strings.ReplaceAll(h.Pair, "/", "-")', 'strings.TrimSpace(h.Pair)', 'TestEndedHedgeAlert'),
        ('internal/adapters/postgres', 'ops_risk.go', 'for _, h := range summary.Stalled {', 'for _, h := range summary.Stalled[:0] {', 'TestEndedHedgeAlert'),
        ('internal/adapters/postgres', 'ops_risk.go', 'for _, h := range summary.Ended {', 'for _, h := range summary.Ended[:0] {', 'TestEndedHedgeAlert'),
        ('internal/app/operations', 'access.go', 'Action: id.RestoreSending, Resource: "HEDGE_RESUME"', 'Action: id.RestoreSending, Resource: string(id.Investigate)', 'TestConsoleAdmission'),
        ('internal/adapters/httpapi', 'ops_console.go', '"ALREADY_REVERSED", "ALREADY_RESUMED"', '"ALREADY_REVERSED"', 'TestOpsListener'),
        ('internal/adapters/httpapi', 'ops_console.go', 'x, e := decodeOps[ops.HedgeResume](raw)\n\t\tx.ExternalID = ref', 'x, e := decodeOps[ops.HedgeResume](raw)', 'TestOpsListener'),
        ('internal/bootstrap', 'testnet_hedge.go', ' || cut.round != w.round', '', 'TestRiskFastCycle'),
        ('internal/bootstrap', 'testnet_hedge.go', 'p.Revision, w.round)', 'p.Revision, 0)', 'TestTestnetWorker'),
        ('internal/bootstrap', 'persistent.go', 'p.Grants = append(p.Grants, "RESUME_SENDING")', '', 'TestSimulationHalt'),
        ('internal/bootstrap', 'persistent.go', 'p.Grants = append(p.Grants, "RESUME_SENDING")', 'p.Grants = append(p.Grants, "RESUME_SENDING", "HALT")', 'TestSimulationHalt'),
    ]:
        detect(*case)


def testnet_book():
    """A quiet testnet book stays usable only on answers of the exchange."""
    for package, file, old, new, test in [
        ('internal/adapters/cex', 'testnet_depth.go', 'testnetFresh = 4 * time.Second', 'testnetFresh = 9 * time.Second', 'TestTestnetDepthOutage'),
        ('internal/adapters/cex', 'testnet_depth.go', 'testnetQuiet = 1200 * time.Millisecond', 'testnetQuiet = 3900 * time.Millisecond', 'TestTestnetQuietBook'),
        ('internal/adapters/cex', 'testnet_depth.go', 'testnetSpacing = time.Second', 'testnetSpacing = 10 * time.Millisecond', 'TestTestnetDepthAllowance'),
        ('internal/adapters/cex', 'testnet_depth.go', '!slices.Equal(a.Bids, b.Bids) || ', '', 'TestTestnetDepthOrder'),
        ('internal/adapters/cex', 'testnet_depth.go', ' || !slices.Equal(a.Asks, b.Asks)', '', 'TestTestnetDepthOrder'),
        ('internal/adapters/cex', 'testnet_depth.go', 'if contradicts(h.Book, b) {', 'if false {', 'TestTestnetDepthOrder'),
        ('internal/adapters/cex', 'testnet_depth.go', 'b.Version < h.Version || ', '', 'TestTestnetDepthOrder'),
        ('internal/adapters/cex', 'testnet_depth.go', 'b.At.Before(h.At) || ', '', 'TestTestnetDepthOrder'),
        ('internal/adapters/cex', 'testnet_depth.go', ' || pushed && b.Version == h.Version', '', 'TestTestnetDepthOrder'),
        ('internal/adapters/cex', 'testnet_depth.go', 'age < 0 || age >= testnetFresh', 'age >= testnetFresh', 'TestTestnetDepthWriter'),
        ('internal/adapters/cex', 'testnet_depth.go', 'min(testnetSpacing, time.UnixMicro(t.polled.Load()).Add(testnetSpacing).Sub(now))', 'time.UnixMicro(t.polled.Load()).Add(testnetSpacing).Sub(now)', 'TestTestnetDepthAllowance'),
        ('internal/adapters/cex', 'testnet_depth.go', 'max(wait, testnetQuiet-age)', 'max(wait, 0)', 'TestTestnetQuietBook'),
        ('internal/adapters/cex', 'testnet_depth.go', 't.polled.Store(t.now().UnixMicro())', '', 'TestTestnetDepthAllowance'),
        ('internal/adapters/cex', 'testnet_depth.go', '\t\talive()\n\t\treturn answer(payload)', '\t\treturn answer(payload)', 'TestTestnetQuietBook'),
        ('internal/adapters/cex', 'testnet_depth.go', 'return answer(payload)', '_ = answer\n\t\treturn nil', 'TestTestnetQuietBook'),
        ('internal/adapters/cex', 'testnet_depth.go', 'book.Version < last.Version || ', '', 'TestTestnetDepthFaults'),
        ('internal/adapters/cex', 'testnet_depth.go', ' || contradicts(last, book)', '', 'TestTestnetDepthFaults'),
        ('internal/adapters/cex', 'testnet_depth.go', 'start.UnixMilli() < t.blockedUntil.Load()', 'false', 'TestTestnetDepthAllowance'),
        ('internal/adapters/cex', 'testnet_depth.go', 't.throttled(res) || ', '', 'TestTestnetDepthAllowance'),
        ('internal/adapters/cex', 'testnet_depth.go', ' || res.StatusCode != http.StatusOK', '', 'TestTestnetDepthOutage'),
        ('internal/adapters/cex', 'testnet_depth.go', 'len(data) > maxBytes || ', '', 'TestTestnetDepthOutage'),
        ('internal/adapters/cex', 'testnet_depth.go', '!currentPublicObservation(date, at)', 'date.After(at.Add(time.Hour))', 'TestTestnetDepthOutage'),
        ('internal/adapters/cex', 'testnet_depth.go', 'age != "" && age != "0"', 'age == "stale"', 'TestTestnetDepthOutage'),
        ('internal/adapters/cex', 'testnet_depth.go', 'Version: raw.LastUpdateID, At: start', 'Version: raw.LastUpdateID, At: at', 'TestTestnetQuietBook'),
        ('internal/adapters/cex', 'testnet.go', ' && res.StatusCode != http.StatusTeapot', '', 'TestTestnetDepthAllowance'),
        ('internal/adapters/cex', 'market.go', 'mode != "binance" || ', '', 'TestBinanceReadOnlyDepth'),
        ('internal/bootstrap', 'binance.go', 'if time.Since(opened) >= testnetHeld {', 'if time.Since(opened) >= 0 {', 'TestTestnetReconnect'),
        ('internal/bootstrap', 'binance.go', 'if time.Since(opened) >= testnetHeld {', 'if time.Since(opened) < 0 {', 'TestTestnetReconnect'),
        ('internal/bootstrap', 'binance.go', 'min(2*pause, testnetLastPause)', '2 * pause', 'TestTestnetReconnect'),
        ('internal/bootstrap', 'binance.go', 'pause = min(2*pause, testnetLastPause)', '', 'TestTestnetReconnect'),
        ('internal/bootstrap', 'binance.go', 'rand.N(pause/2)', 'rand.N(time.Duration(1))', 'TestTestnetReconnect'),
        ('internal/bootstrap', 'binance.go', 'if r.Market == "testnet" {', 'if false {', 'TestTestnetReconnect'),
        ('internal/bootstrap', 'binance.go', 'if r.Market == "testnet" {', 'if true {', 'TestTestnetReconnect'),
        ('internal/bootstrap', 'binance.go', 'if version++; r.mode == "testnet" {', 'if version++; false {', 'TestTestnetBookVersions'),
        ('internal/bootstrap', 'binance.go', 'if version++; r.mode == "testnet" {', 'if version++; true {', 'TestLiveWorker'),
        ('internal/bootstrap', 'persistent_worker.go', 'if mode == "testnet" && r.sandbox != nil {', 'if false {', 'TestTestnetDepthReader'),
        ('internal/bootstrap', 'persistent_worker.go', 'if mode == "testnet" && r.sandbox != nil {', 'if r.sandbox != nil {', 'TestTestnetDepthReader'),
        # The health page tells the testnet apart and claims nothing without an answer.
        ('internal/bootstrap', 'market_signals.go', 'if mode == synthetic {', 'if mode == synthetic || mode == "testnet" {', 'TestTestnetMarketSignal'),
        ('internal/bootstrap', 'market_signals.go', 'case !m.testnet && (', 'case (', 'TestTestnetMarketSignal'),
        ('internal/bootstrap', 'testnet_venue.go', 'if err == nil {', 'if true {', 'TestTestnetTradeSignal'),
        ('internal/bootstrap', 'testnet_venue.go', 'w.note(err)\n\treturn rules, wallet, rate, err', 'return rules, wallet, rate, err', 'TestTestnetTradeSignal'),
        ('internal/bootstrap', 'testnet_venue.go', 'w.note(err)\n\treturn err', 'return err', 'TestTestnetTradeSignal'),
        ('internal/bootstrap', 'testnet_venue.go', 'w.note(err)\n\treturn e, err', 'return e, err', 'TestTestnetTradeSignal'),
        ('internal/bootstrap', 'testnet_venue.go', 'w.note(err)\n\treturn fills, err', 'return fills, err', 'TestTestnetTradeSignal'),
        ('internal/bootstrap', 'testnet_venue.go', 'if us == 0 {', 'if false {', 'TestTestnetTradeSignal'),
        ('internal/bootstrap', 'persistent_worker.go', 'r.sandbox = trade', '_ = trade', 'TestTestnetWorkerSignals'),
        ('internal/bootstrap', 'persistent_worker.go', 'if trade != nil {', 'if false {', 'TestTestnetWorkerSignals'),
        ('internal/bootstrap', 'persistent_worker.go', '{"binance-trade", tradeSignalTTL}}', '}', 'TestPersistentRefresh'),
        ('internal/bootstrap', 'persistent.go', 'console.LabelTestnet()', '', 'TestTestnetHealthLabels'),
        ('internal/adapters/postgres', 'store.go', 's.signals.Testnet = true', 's.signals.Testnet = false', 'TestOpsSystemReads'),
        ('internal/app/operations', 'system.go', ' && r != nil && r.Testnet {', ' && r != nil {', 'TestTestnetSensors'),
        ('internal/app/operations', 'system.go', 'if state == "ONLINE" && own.online != "" {', 'if own.online != "" {', 'TestTestnetSensors'),
        # A new connection continues the numbers of the last. Smaller ones never count, also when they grow.
        ('internal/adapters/cex', 'testnet_depth.go', 'if head.Version == 0 && !t.past.admits(book, t.now()) {', 'if false {', 'TestTestnetDepthBehind'),
        ('internal/adapters/cex', 'testnet_depth.go', 't.past.last = head.Book', '', 'TestTestnetDepthBehind'),
        ('internal/adapters/cex', 'testnet_depth.go', 'b.Version >= p.last.Version && !contradicts(p.last, b)', 'b.Version >= p.last.Version', 'TestTestnetDepthBehind'),
        ('internal/adapters/cex', 'testnet_depth.go', 'b.Version >= p.last.Version && ', 'b.Version > p.last.Version && ', 'TestTestnetPastLimits'),
        ('internal/adapters/cex', 'testnet_depth.go', 'slog.Warn("测试网盘口编号倒退', 'slog.Debug("测试网盘口编号倒退', 'TestTestnetDepthBehind'),
        ('internal/adapters/cex', 'testnet_depth.go', '\t\tp.told = now\n', '', 'TestTestnetDepthBehind'),
        ('internal/adapters/cex', 'testnet_depth.go', 'age < 0 || age >= testnetRemind', 'age >= testnetRemind', 'TestTestnetPastLimits'),
        ('internal/adapters/cex', 'testnet_depth.go', 'age >= testnetRemind', 'age > testnetRemind', 'TestTestnetPastLimits'),
        ('internal/adapters/cex', 'testnet_depth.go', 'testnetRemind = 5 * time.Minute', 'testnetRemind = time.Hour', 'TestTestnetDepthBehind'),
        ('internal/bootstrap', 'testnet_hedge.go', 'if err := checkVenueLedger(ctx, f, rows); err != nil {', 'if err := checkVenueLedger(ctx, f, rows); err != nil && !initial {', 'TestTestnetResetRestart'),
        ('internal/bootstrap', 'testnet_hedge.go', 'if open, err := w.db.HasOpenProbes(ctx, tradingDesk()); err != nil || open {\n\t\treturn err\n\t}\n\t// Only a', 'if open, err := w.db.HasOpenProbes(ctx, tradingDesk()); err != nil || open && !initial {\n\t\treturn err\n\t}\n\t// Only a', 'TestTestnetResetRestart'),
        # A 429 or 418 pauses the worker, also after a restart. It never looks ready.
        ('internal/adapters/cex', 'testnet.go', 'extend(&s.state.blockedUntil, end.UnixMilli())', 's.state.blockedUntil.Store(end.UnixMilli())', 'TestTestnetPausedUntil'),
        ('internal/bootstrap', 'testnet_hedge.go', 'if !w.client.PausedUntil().After(now) {', 'if true {', 'TestTestnetPauseRunning'),
        ('internal/bootstrap', 'testnet_hedge.go', '!until.After(now) || err != nil && !errors.Is(err, venue.ErrUnavailable)', '!until.After(now) || err != nil', 'TestTestnetPauseRunning'),
        ('internal/bootstrap', 'testnet_hedge.go', '!until.After(now) || err != nil && !errors.Is(err, venue.ErrUnavailable)', '!until.After(now)', 'TestTestnetPauseLimits'),
        ('internal/bootstrap', 'testnet_hedge.go', '!until.After(now) || err != nil && !errors.Is(err, venue.ErrUnavailable)', 'err != nil && !errors.Is(err, venue.ErrUnavailable)', 'TestTestnetPauseLimits'),
        ('internal/bootstrap', 'testnet_hedge.go', 'if err := w.keep(ctx, until); err != nil {', 'if err := error(nil); err != nil {', 'TestTestnetPauseRunning'),
        ('internal/bootstrap', 'testnet_hedge.go', 'return errDepthDisconnected', 'return nil', 'TestTestnetPauseReady'),
        # Without a usable time the pause is ten minutes, which a restart does not shorten either.
        ('internal/adapters/cex', 'testnet.go', 'pause == 0 || pause > TestnetBan', 'pause > TestnetBan', 'TestTestnetPausedUntil'),
        ('internal/adapters/cex', 'testnet.go', 'pause == 0 || pause > TestnetBan', 'pause == 0', 'TestTestnetPausedUntil'),
        ('internal/adapters/cex', 'testnet.go', 'pause > TestnetBan', 'pause >= TestnetBan', 'TestTestnetPausedUntil'),
        ('internal/adapters/cex', 'testnet.go', 'len(values) == 1 {\n\t\tseconds, _', 'len(values) > 0 {\n\t\tseconds, _', 'TestTestnetPausedUntil'),
        ('internal/adapters/cex', 'testnet.go', 'testnetCaution = 10 * time.Minute', 'testnetCaution = 9 * time.Minute', 'TestTestnetPausedUntil'),
        # A stored time that no exchange named is told apart, once, with the way out.
        ('internal/bootstrap', 'testnet_pause.go', 'time.Until(stored) <= cex.TestnetBan', 'time.Until(stored) <= 1000*cex.TestnetBan', 'TestTestnetPauseWait'),
        ('internal/bootstrap', 'testnet_pause.go', 'time.Until(stored) <= cex.TestnetBan', 'time.Until(stored) < cex.TestnetBan', 'TestTestnetPauseWait'),
        ('internal/bootstrap', 'testnet_pause.go', 'if !told {', 'if told || !told {', 'TestTestnetPauseWait'),
        ('internal/bootstrap', 'testnet_pause.go', 'slog.Error("主库中的测试网停顿', 'slog.Warn("主库中的测试网停顿', 'TestTestnetPauseWait'),
        ('internal/bootstrap', 'testnet_pause.go', 'r.sandbox.PauseUntil(stored)', '', 'TestTestnetPauseWait'),
        ('internal/bootstrap', 'testnet_pause.go', 'if until.After(kept) {', 'if until.After(kept) || true {', 'TestTestnetPauseWait'),
        ('internal/bootstrap', 'testnet_pause.go', 'gate.Sync(ctx, r.syncSource)', 'error(nil)', 'TestTestnetPauseWait'),
        ('internal/bootstrap', 'testnet_pause.go', 'min(left, pauseCheck)', 'pauseCheck', 'TestTestnetPauseWait'),
        ('internal/bootstrap', 'testnet_pause.go', 'if errors.Is(err, pgx.ErrNoRows) {', 'if err != nil || errors.Is(err, pgx.ErrNoRows) {', 'TestRiskWakeJob'),
        ('internal/bootstrap', 'persistent_worker.go', 'if err := r.awaitVenue(ctx); err != nil {', 'if err := error(nil); err != nil {', 'TestRiskWakeJob'),
        # What the exchange lists is the only evidence for RECON-02 and RECON-03.
        ('internal/adapters/cex', 'testnet_statement.go', 'opened.Add(-statementMargin)', 'opened.Add(-offset.Abs() - clockElapsed)', 'TestTestnetStatementOpening'),
        ('internal/adapters/cex', 'testnet_statement.go', 'statementMargin = signedWindow + clockElapsed', 'statementMargin = signedWindow', 'TestTestnetStatementOpening'),
        ('internal/adapters/cex', 'testnet_orders.go', 'elapsed > clockElapsed', 'elapsed > 2*clockElapsed', 'TestTestnetStatementOpening'),
        ('internal/adapters/cex', 'testnet_statement.go', 'if account.UID != r.state.grant.UID {', 'if account.UID != r.state.grant.UID && false {', 'TestTestnetStatementFaults'),
        ('internal/adapters/cex', 'testnet_statement.go', 'if found != 2 {', 'if found != 2 && false {', 'TestTestnetStatementFaults'),
        ('internal/adapters/cex', 'testnet_statement.go', 'if page == nil {', 'if page == nil && false {', 'TestTestnetStatementFaults'),
        ('internal/adapters/cex', 'testnet_statement.go', 'id == nil || *id < next || ms <= 0', 'id == nil || ms <= 0', 'TestTestnetStatementFaults'),
        ('internal/adapters/cex', 'testnet_statement.go', 'id == nil || *id < next || ms <= 0', 'id == nil || *id < next', 'TestTestnetStatementFaults'),
        ('internal/adapters/cex', 'testnet_statement.go', 'if len(page) < statementRows {', 'if len(page) <= statementRows {', 'TestTestnetStatementPages'),
        ('internal/adapters/cex', 'testnet_statement.go', 'current < statementPages', 'current <= statementPages', 'TestTestnetStatementPages'),
        ('internal/adapters/cex', 'testnet_statement.go', 'earlier < statementEarlier', 'earlier <= statementEarlier', 'TestTestnetStatementPages'),
        ('internal/adapters/cex', 'testnet_statement.go', 'return nil, ErrTestnetHistory', 'return all, nil', 'TestTestnetStatementPages'),
        ('internal/adapters/cex', 'testnet_statement.go', 'r.state.opened = kept', '_ = kept', 'TestTestnetStatement'),
        ('internal/adapters/cex', 'testnet_statement.go', 'return max(o.Time, o.UpdateTime)', 'return o.Time', 'TestTestnetStatementOpenBefore'),
        ('internal/adapters/cex', 'testnet_statement.go', 'leading && state.Terminal()', 'leading', 'TestTestnetStatementOpenBefore'),
        ('internal/adapters/cex', 'testnet_statement.go', 'early && *f.OrderID < kept.orders.next', 'early', 'TestTestnetStatementOpenBefore'),
        ('internal/adapters/cex', 'testnet_statement.go', ' && !names[o.ClientOrderID]', '', 'TestTestnetStatementNames'),
        ('internal/adapters/cex', 'testnet_statement.go', 'if state == venue.Unknown {', 'if state == venue.Unknown && false {', 'TestTestnetStatementFaults'),
        ('internal/adapters/cex', 'testnet_statement.go', ' || *f.IsBuyer != (order.side == venue.Buy)', '', 'TestTestnetStatementFaults'),
        ('internal/adapters/cex', 'testnet_statement.go', 'charged = "NONE"', 'charged = f.CommissionAsset', 'TestTestnetStatement'),
        ('internal/adapters/cex', 'testnet_statement.go', 'charged := f.CommissionAsset', 'charged := "BTC"', 'TestTestnetStatementDifferences'),
        ('internal/adapters/cex', 'testnet_statement.go', 'order.compared && order.total != order.filled', 'order.compared && false', 'TestTestnetStatementFaults'),
        ('internal/adapters/cex', 'testnet_statement.go', 'r.sums = append(r.sums, sum[:]...)\n', '', 'TestTestnetStatement'),
        ('internal/adapters/cex', 'testnet_statement.go', 'Query: query,', 'Query: path + "?" + args.Encode(),', 'TestTestnetStatement'),
        ('internal/adapters/cex', 'testnet_statement.go', 'r.state.fetch(ctx, r.offset,', 'r.state.fetch(ctx, r.state.signOffset,', 'TestTestnetStatementOpening'),
        # It counts only if it belongs to the cut. A match is never assumed.
        ('internal/bootstrap', 'testnet_recon.go', 'if err != nil || books.done {', 'if err != nil {', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'if !books.open || books.stuck {', 'if true || books.stuck {', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'if !books.open || books.stuck {', 'if !books.open {', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'if err == nil && now != books {', 'if err == nil && now != books && false {', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'case !seen && len(found) > 0:', 'case !seen && len(found) < 0:', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'case !seen && len(found) > 0:', 'case len(found) > 0:', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'case books.open:', 'case books.open && len(found) > 0:', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', '\t\t\t\t\tif len(found) > 0 {\n\t\t\t\t\t\tseen = found\n\t\t\t\t\t}', '\t\t\t\t\tif len(found) > 1 {\n\t\t\t\t\t\tseen = found\n\t\t\t\t\t}', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'sighted(log, reason, sheet.Cursor, found)', '_ = sighted', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'if try == reconTries ||', 'if try > reconTries ||', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'books.stuck && errors.Is(reason, errOrderOpen)', 'books.stuck', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'books.stuck && errors.Is(reason, errOrderOpen) || ', '', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', ' || r.sandbox.PausedUntil().After(time.Now())', '', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'errors.Is(reason, cex.ErrTestnetHistory) || r.sandbox', 'r.sandbox', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'log.Error("测试网本批次', 'log.Warn("测试网本批次', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'context.WithTimeout(ctx, reconLimit)', 'context.WithTimeout(ctx, 4*reconLimit)', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'return seen, errAskingLong, ctx.Err()', 'return seen, reason, ctx.Err()', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'return seen, reason, ctx.Err()\n\t\t}\n\t\tselect', 'return seen, reason, nil\n\t\t}\n\t\tselect', 'TestTestnetReconciliationErrors'),
        ('internal/bootstrap', 'testnet_recon.go', 'return seen, nil, reason', 'return nil, nil, reason', 'TestTestnetReconciliationErrors'),
        ('internal/bootstrap', 'testnet_recon.go', 'return seen, nil, err\n', 'return nil, nil, err\n', 'TestTestnetReconciliationErrors'),
        ('internal/bootstrap', 'testnet_recon.go', 'if len(seen) > 0 && ctx.Err() == nil {', 'if len(seen) > 0 {', 'TestTestnetReconciliationErrors'),
        ('internal/bootstrap', 'testnet_recon.go', 'if len(seen) > 0 && ctx.Err() == nil {', 'if len(seen) > 1 && ctx.Err() == nil {', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'log = log.With("note", "本批曾看到差异", "differences", len(seen))\n', '', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', '\t\tr.unconfirmed(ctx, now, log)\n', '', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', '\t\t\tlog.Error("对账读写主库失败，本批没有结果，下一分钟重做", "cause", err)\n', '', 'TestTestnetReconciliationErrors'),
        ('internal/bootstrap', 'testnet_recon.go', 'log.Error("未入库差异的次数没有记上，告警会少计这一批", "cause", err)', '_ = err', 'TestTestnetReconciliationErrors'),
        ('internal/bootstrap', 'testnet_recon.go', '_, err = r.readReconciliation(ctx, now)', '_ = r.readReconciliation', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'return d.Source != sheet.Source', 'return false && d.Source != sheet.Source', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'return f.Key == d.Key', 'return f.Source == d.Source', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'return outcome(log, seen, found), nil, nil', 'return outcome(log, nil, found), nil, nil', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'if i == reconLines {', 'if i > reconLines {', 'TestTestnetReconciliationMany'),
        ('internal/bootstrap', 'testnet_recon.go', 'if errors.Is(err, r.err) {', 'if err != nil {', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'testnet_recon.go', 'cut.At.UnixMicro()', '0*cut.At.UnixMicro()', 'TestTestnetReconciliation'),
        ('internal/bootstrap', 'persistent_worker.go', 'compare = venueRecon{r}.read', '_ = venueRecon{r}.read', 'TestTestnetWorkerSignals'),
        ('internal/bootstrap', 'persistent_worker.go', 'reconcile.wake, reconcile.later = first, true', 'reconcile.wake, reconcile.later = first, false', 'TestTestnetWorkerSignals'),
        ('internal/bootstrap', 'persistent_worker.go', '\t\tfirst <- struct{}{}\n', '', 'TestTestnetWorkerSignals'),
        ('internal/bootstrap', 'persistent.go', 'seeded: cfg.SeedTime, ', '', 'TestTestnetHealthLabels'),
        # Unit tests stay off the network.
        ('internal/bootstrap', 'persistent.go', 'public: liveDepth, ', '', 'TestTestnetDepthReader'),
        ('internal/bootstrap', 'persistent_worker.go', 'r.public(ctx, mode, generation, consume)', 'liveDepth(ctx, mode, 0*generation, consume)', 'TestTestnetDepthReader'),
        ('internal/adapters/cex', 'market.go', 'if ctx.Err() != nil {\n\t\treturn venue.ErrUnavailable // The dialer', 'if ctx.Err() != nil && false {\n\t\treturn venue.ErrUnavailable // The dialer', 'TestCanceledBeforeDial'),
        ('internal/adapters/cex', 'testnet_depth.go', 'if ctx.Err() != nil {\n\t\treturn venue.ErrUnavailable // The dialer', 'if ctx.Err() != nil && false {\n\t\treturn venue.ErrUnavailable // The dialer', 'TestCanceledBeforeDial'),
        ('internal/netguard', 'netguard.go', 'panic(report(string(stack[:runtime.Stack(stack, true)])))', '_ = report(string(stack[:runtime.Stack(stack, true)]))\n\treturn nil, errOffline', 'TestRealNameEndsTheProgram'),
        ('internal/netguard', 'netguard.go', 'Dial: refuse}', 'Dial: offline}', 'TestRealNameEndsTheProgram'),
        ('internal/netguard', 'netguard.go', 'func init() { install() }', '', 'TestRealNameEndsTheProgram'),
        ('internal/netguard', 'netguard.go', '\t_, _ = net.DefaultResolver.LookupHost(context.Background(), "netguard.invalid.")\n', '\t_ = context.Background\n', 'TestBubblesShareTheResolver'),
        ('internal/netguard', 'netguard.go', 'strings.Contains(goroutine, "/lp-mm/backend/")', 'strings.Contains(goroutine, "goroutine")', 'TestReport'),
        ('internal/netguard', 'netguard.go', 'strings.HasSuffix(found[1], ".TestMain")', 'strings.HasSuffix(found[1], ".TestOther")', 'TestReport'),
        ('internal/netguard', 'netguard.go', 'slices.Compact(tests)', 'tests', 'TestReport'),
        # Conversions have a desk, a limit and hedge accounts of their own.
        ('internal/domain/risk', 'position.go', 'if instrument == market.StableDollar {', 'if false && instrument == market.StableDollar {', 'TestDesks'),
        ('internal/domain/risk', 'position.go', 'return d == TradingDesk || d == ConversionDesk', 'return d != ""', 'TestDesks'),
        ('internal/adapters/postgres', 'risk_control.go', 'if risk.DeskOf(r.Instrument) != risk.DeskOf(k.Instrument) {', 'if false {', 'TestEvaluateTransaction'),
        ('internal/adapters/postgres', 'risk_control.go', '\t\t\tif mark.Valid() {\n', '\t\t\tif true {\n', 'TestEvaluateTransaction'),
        ('internal/adapters/postgres', 'risk_control.go', 'mark.For(q).String()', 'mark.Long.String()', 'TestEvaluateTransaction'),
        ('internal/adapters/postgres', 'risk_control.go', '!desk.Valid() || ', '', 'TestRiskWakeAndReplay'),
        ('internal/app/hedge', 'recovery.go', 'len(s.Accounts) > 0 &&', 'true &&', 'TestScope'),
        ('internal/app/hedge', 'recovery.go', '!token.MatchString(a.Venue) || ', '', 'TestScope'),
        ('internal/app/hedge', 'recovery.go', ' || !token.MatchString(a.Name)', '', 'TestScope'),
        ('internal/app/hedge', 'recovery.go', '!scope.Valid() || ', '', 'TestScope'),
        ('internal/adapters/postgres', 'recovery.go', 'if !scope.Valid() {', 'if false {', 'TestRecoveryClaims'),
        ('internal/adapters/postgres', 'recovery.go', 'if !scope.Valid() || after', 'if after', 'TestRecoveryClaims'),
        ('internal/adapters/postgres', 'recovery.go', 'if !scope.Valid() || !identifier', 'if !identifier', 'TestRecoveryClaims'),
        ('internal/bootstrap', 'routing.go', 'Name: l.route.Account})', 'Name: l.route.Inventory})', 'TestRoutingLocks'),
        ('internal/bootstrap', 'local_seed.go', 'Name: hedgeAccount}', 'Name: "coin"}', 'TestTradingDesk'),
        ('internal/adapters/postgres', 'desk.go', 'account: d.LeasedAccount, ', '', 'TestDeskMarketLease'),
        ('internal/app/hedge', 'recovery.go', 's.Desk.Valid() && ', '', 'TestScope'),
        ('internal/bootstrap', 'local_seed.go', 'Desk: risk.TradingDesk, Accounts', 'Desk: risk.ConversionDesk, Accounts', 'TestTradingDesk'),
        ('internal/bootstrap', 'routing.go', 'Desk: risk.DeskOf(x.key.Instrument)', 'Desk: risk.ConversionDesk', 'TestRoutingLocks'),
        ('internal/adapters/postgres', 'ops_risk.go', 'x.Limit = &u.InventoryLimit', 'x.Limit = new(u.InventoryLimit + "0")', 'TestFrameDesks'),
        ('internal/adapters/postgres', 'ops_risk.go', 'if words := convertState[u.State]; words != "" {', 'if words := convertState[u.State]; false {', 'TestFrameDesks'),
        ('internal/adapters/postgres', 'ops_risk.go', 'if u.InventoryLimit == "" {', 'if false {', 'TestFrameDesks'),
        ('internal/adapters/postgres', 'ops_risk.go', 'ObservedOnly: x.Since == nil', 'ObservedOnly: true', 'TestFrameDesks'),
        ('internal/adapters/httpapi', 'desk_reply.go', ', Combined: r.Aggregate.Combined', '', 'TestRiskTotals'),
        # What leaves for the provider of identity reviews, what counts as its answer, and who may ask.
        ('internal/adapters/sumsub', 'adapter.go', '!strings.HasPrefix(token, mark) || ', '', 'TestSettings'),
        ('internal/adapters/sumsub', 'adapter.go', 'slices.Contains(cfg.Webhooks, ports.Secret{})', 'false', 'TestSettings'),
        ('internal/adapters/sumsub', 'adapter.go', 'case !*out.Exists && want.VendorRef != "":', 'case false:', 'TestResumed'),
        ('internal/adapters/sumsub', 'adapter.go', 'case want.VendorRef != "" && out.View.ID != want.VendorRef:', 'case false:', 'TestResumed'),
        ('internal/adapters/sumsub', 'adapter.go', 'case out.Exists == nil || !*out.Exists && out.View.ID != "":', 'case out.Exists == nil:', 'TestResumed'),
        ('internal/adapters/sumsub', 'adapter.go', 'out.View.ID != "":\n\t\treturn applicant{}, ports.ErrUpstream', 'out.View.ID != "":\n\t\treturn applicant{}, ports.ErrNotFound', 'TestResumed'),
        ('internal/adapters/sumsub', 'adapter.go', 'case refused && no.status == http.StatusNotFound:', 'case refused && no.status == 0:', 'TestResumed'),
        ('internal/adapters/sumsub', 'adapter.go', 'case out.View.Review.Level != want.Level:', 'case false:', 'TestLevelOfRequest'),
        ('internal/adapters/sumsub', 'adapter.go', 'case out.View.Review.Level != want.Level:', 'case out.View.Review.Level != a.level:', 'TestLevelOfRequest'),
        ('internal/adapters/sumsub', 'adapter.go', 'url.QueryEscape(f.in.Level)', 'url.QueryEscape(f.level)', 'TestLevelOfRequest'),
        ('internal/adapters/sumsub', 'adapter.go', 'current := name == a.level', 'current := true', 'TestLevelOfRequest'),
        ('internal/adapters/sumsub', 'adapter.go', 'case unclear && over:', 'case false:', 'TestDecisions'),
        ('internal/adapters/sumsub', 'adapter.go', '\tif out.Items == nil {', '\tif false {', 'TestResumed'),
        ('internal/adapters/sumsub', 'adapter.go', 'make([]byte, 0, len(file)+2<<10)', 'append(make([]byte, 0, 24*len(file)), make([]byte, 20*len(file))...)[:0]', 'TestMemory'),
        ('internal/adapters/sumsub', 'adapter.go', 'case out.View.Review.Level == "":', 'case false:', 'TestLevelOfRequest'),
        ('internal/adapters/sumsub', 'webhook.go', 'state == kyc.Unknown || in.Sandbox', 'state == kyc.Unknown || in.Level == "" || in.Sandbox', 'TestWebhook'),
        ('internal/adapters/postgres', 'kyc_channel.go', ' || d.Level == "" {', ' {', 'TestKycLearn'),
        ('internal/adapters/postgres', 'kyc_channel.go', ' && level != "" && level != known.Level', ' && level != known.Level', 'TestKycListener'),
        ('internal/adapters/s3store', 'store.go', 'why.Code == "NoSuchBucket"', 'false', 'TestRefusals'),
        ('internal/adapters/sumsub', 'adapter.go', 'case at.Inactive:', 'case false:', 'TestResumed'),
        ('internal/adapters/sumsub', 'adapter.go', 'if out, err := at.receipt(); err != nil || out.Filed {', 'if out, err := at.receipt(); err != nil {', 'TestSubmission'),
        ('internal/adapters/sumsub', 'adapter.go', 'if out.Total > len(out.Items) {', 'if false {', 'TestResumed'),
        ('internal/adapters/sumsub', 'adapter.go', 'if item.Off {', 'if false {', 'TestResumed'),
        ('internal/adapters/sumsub', 'adapter.go', 'left = slices.DeleteFunc(left, func(p paper) bool { return p.name == item.File.Name })', '', 'TestResumed'),
        ('internal/adapters/sumsub', 'adapter.go', 'hex.EncodeToString(sum[:]) != p.SHA256', 'false && hex.EncodeToString(sum[:]) != p.SHA256', 'TestResumed'),
        ('internal/adapters/sumsub', 'adapter.go', '\tdefer clear(file)\n', '', 'TestCleared'),
        ('internal/adapters/sumsub', 'adapter.go', '\tdefer func() { clear(body.Bytes()) }()\n', '', 'TestCleared'),
        ('internal/adapters/sumsub', 'adapter.go', 'err = f.in.Hold(ctx, f.ref); err != nil {\n\t\treturn err\n', 'err = f.in.Hold(ctx, f.ref); false {\n\t\treturn err\n', 'TestHeld'),
        ('internal/adapters/sumsub', 'adapter.go', 'if err == nil && at.Inactive {', 'if false {', 'TestDecisions'),
        ('internal/adapters/sumsub', 'adapter.go', 'at.Inactive || errors.Is(err, ports.ErrConflict)', 'at.Inactive', 'TestContract'),
        ('internal/adapters/sumsub', 'adapter.go', 'v.Request != request || ', '', 'TestDecisions'),
        ('internal/adapters/sumsub', 'adapter.go', 'ok && no.code == sameImage', 'ok && false && no.code == sameImage', 'TestResumed'),
        ('internal/adapters/sumsub', 'client.go', 'return http.ErrUseLastResponse', 'return nil', 'TestAnswers'),
        ('internal/adapters/sumsub', 'client.go', 'c.now().Unix(), 10)', 'c.now().UnixMilli(), 10)', 'TestSubmission'),
        ('internal/adapters/sumsub', 'client.go', '\t_, _ = mac.Write(body)\n', '', 'TestSubmission'),
        ('internal/adapters/sumsub', 'client.go', 'c.until = c.now().Add(wait)', 'c.until = c.now()', 'TestBusy'),
        ('internal/adapters/sumsub', 'client.go', 'min(time.Duration(seconds)*time.Second, mostQuiet)', 'time.Duration(seconds) * time.Second', 'TestAnswers'),
        ('internal/adapters/sumsub', 'client.go', 'at.Add(gaps[method])', 'at', 'TestPace'),
        ('internal/adapters/sumsub', 'client.go', 'len(text) > largest || ', '', 'TestAnswers'),
        ('internal/adapters/sumsub', 'client.go', ' && status != http.StatusRequestTimeout:', ':', 'TestAnswers'),
        ('internal/adapters/sumsub', 'client.go', '\treturn ports.ErrUnknown\n', '\treturn err\n', 'TestTransport'),
        ('internal/adapters/sumsub', 'translate.go', 'if s.Video != "" && s.Video != "disabled" || ', 'if ', 'TestLevels'),
        ('internal/adapters/sumsub', 'translate.go', ' || s.Input.Type != "" && s.Input.Type != "fileUpload" {', ' {', 'TestLevels'),
        ('internal/adapters/sumsub', 'translate.go', 'f.Required && !at && !slices.Contains(person, f.Name)', 'false', 'TestLevels'),
        ('internal/adapters/sumsub', 'translate.go', ' && seen["APPLICANT_DATA"]', '', 'TestLevels'),
        ('internal/adapters/sumsub', 'translate.go', 'if want.address {', 'if true {', 'TestSubmission'),
        ('internal/adapters/sumsub', 'translate.go', 'if want.proof {', 'if true {', 'TestSubmission'),
        ('internal/adapters/sumsub', 'translate.go', ' && d.OwnerID == ""', '', 'TestTranslate'),
        ('internal/adapters/sumsub', 'verdict.go', 'case "completed":', 'case "completed", "init":', 'TestDecisions'),
        ('internal/adapters/sumsub', 'verdict.go', 'r.Answer == "RED" && r.Reject == "FINAL"', 'r.Answer == "RED"', 'TestDecisions'),
        ('internal/adapters/sumsub', 'verdict.go', '"SANCTIONS", ', '', 'TestDecisions'),
        ('internal/adapters/sumsub', 'webhook.go', 'if len(a.webhooks) == 0 {', 'if false {', 'TestWebhook'),
        ('internal/adapters/sumsub', 'webhook.go', 'if !a.genuine(p) {', 'if false {', 'TestWebhook'),
        ('internal/adapters/sumsub', 'webhook.go', ' || in.Sandbox != a.sandbox', '', 'TestWebhook'),
        ('internal/adapters/sumsub', 'webhook.go', 'in.Test || ', '', 'TestWebhook'),
        ('internal/adapters/sumsub', 'webhook.go', '"HMAC_SHA256_HEX": sha256.New,', '"HMAC_SHA256_HEX": sha256.New, "HMAC_SHA1_HEX": sha256.New,', 'TestWebhook'),
        ('internal/app/kyc', 'handoff.go', '\t\th.mark(ctx, Unconfigured)\n', '', 'TestHandoffWithoutProvider'),
        ('internal/app/kyc', 'handoff.go', '\t\th.fresh = h.Now().Add(checkEvery)\n', '', 'TestHandoffPauses'),
        ('internal/app/kyc', 'handoff.go', '\th.fresh = time.Time{}\n\twait :=', '\twait :=', 'TestHandoffPauses'),
        ('internal/app/kyc', 'handoff.go', 'return min(checkEvery<<min(tries, 3), mostPause)', 'return checkEvery', 'TestHandoffPauses'),
        ('internal/app/kyc', 'handoff.go', 'case gone != nil:', 'case false:', 'TestHandoffLetsGo'),
        ('internal/app/kyc', 'handoff.go', 'if errors.Is(err, walletauth.ErrConflict) {', 'if errors.Is(err, walletauth.ErrConflict) && false {', 'TestHandoffSend'),
        ('internal/app/kyc', 'handoff.go', 'case !receipt.Filed:\n\t\treturn Result{Answer: Unclear', 'case false:\n\t\treturn Result{Answer: Unclear', 'TestHandoffSend'),
        ('internal/app/kyc', 'handoff.go', 'case stuck.Answer != "":', 'case false:', 'TestHandoffSend'),
        # The store of the documents is away for everybody, or lacks one object of one application.
        ('internal/app/kyc', 'handoff.go', '\treturn Result{Answer: Halted, Code: code}\n', '\treturn Result{Answer: Postponed, Code: code}\n', 'TestHandoffWaitsForTheStore'),
        ('internal/app/kyc', 'handoff.go', 'h.Registry.Take(ctx, h.Worker, sends)', 'h.Registry.Take(ctx, h.Worker, sends || true)', 'TestHandoffWaitsForTheStore'),
        ('internal/app/kyc', 'handoff.go', 'next: h.Now().Add(longer(h.store.tries))', 'next: h.Now().Add(checkEvery)', 'TestHandoffWaitsForTheStore'),
        ('internal/app/kyc', 'handoff.go', 'h.mark(ctx, h.store.code)', 'h.mark(ctx, "")', 'TestHandoffWaitsForTheStore'),
        ('internal/app/kyc', 'handoff.go', 'return h.store.code == "" || h.store.try', 'return h.store.code == ""', 'TestHandoffTriesAnother'),
        ('internal/app/kyc', 'handoff.go', '\t\th.proof = held.Object\n\t\th.back()\n', '\t\th.proof = held.Object\n', 'TestHandoffTriesAnother'),
        ('internal/app/kyc', 'handoff.go', 'h.back()\n\t\treturn Result{Answer: Refused, Code: code}', 'return Result{Answer: Refused, Code: code}', 'TestHandoffOneDocument'),
        ('internal/app/kyc', 'handoff.go', 'h.back()\n\t\treturn Result{Answer: Postponed, Code: code}', 'return Result{Answer: Postponed, Code: code}', 'TestHandoffOneDocument'),
        ('internal/app/kyc', 'handoff.go', 'h.store.next, h.store.try = h.Now().Add(checkEvery), true', 'h.store.try = true', 'TestHandoffOneDocument'),
        ('internal/app/kyc', 'handoff.go', 'if err == nil && decision.Level == "" {', 'if false {', 'TestHandoffPollWithoutLevel'),
        ('internal/app/kyc', 'handoff.go', 'err == nil || errors.Is(err, docstore.ErrMissing) || h.serves(ctx)', 'err == nil || h.serves(ctx)', 'TestHandoffOneDocument'),
        ('internal/app/kyc', 'handoff.go', 'err == nil || errors.Is(err, docstore.ErrMissing) || h.serves(ctx)', 'err == nil || errors.Is(err, docstore.ErrMissing)', 'TestHandoffOneDocument'),
        ('internal/app/kyc', 'handoff.go', '\tif served {\n', '\tif served && false {\n', 'TestHandoffOneDocument'),
        ('internal/app/kyc', 'handoff.go', 'case errors.Is(err, port.ErrLevel):', 'case false:', 'TestHandoffFind'),
        ('internal/app/kyc', 'handoff.go', 'case errors.Is(err, port.ErrHidden):', 'case false:', 'TestHandoffPoll'),
        ('internal/app/kyc', 'handoff.go', 'if out.Answer != Mismatched {', 'if true {', 'TestHandoffFind'),
        ('internal/app/kyc', 'handoff.go', 'out.Answer == Mismatched, out.Code == Hidden:', 'out.Code == Hidden:', 'TestHandoffPoll'),
        ('internal/app/kyc', 'handoff.go', 'VendorRef: j.Reference, Level: j.Level}', 'VendorRef: j.Reference}', 'TestHandoffFind'),
        ('internal/app/kyc', 'handoff.go', 'out.Answer = Unclear // Nothing was sent, but nothing is known either.', '_ = out', 'TestHandoffFind'),
        ('internal/app/kyc', 'handoff.go', 'return Result{Answer: Unclear, Code: "UNANSWERED"}, halt{}\n\tcase t.Channel:', 'return Result{Answer: Postponed, Code: "UNANSWERED"}, halt{}\n\tcase t.Channel:', 'TestHandoffSend'),
        ('internal/app/kyc', 'handoff.go', '\tif out.Answer == "" {\n\t\treturn stop\n\t}\n', '', 'TestHandoffLetsGo'),
        ('internal/app/kyc', 'handoff.go', '\tctx, done := context.WithTimeout(context.WithoutCancel(ctx), reportTime)\n\tdefer done()\n\tif _, err := h.Registry.Settle', '\tctx, done := context.WithTimeout(ctx, reportTime)\n\tdefer done()\n\tif _, err := h.Registry.Settle', 'TestHandoffEnds'),
        ('internal/adapters/postgres', 'kyc_dossier.go', ' || job.Task != kyc.Send', '', 'TestKycDossier'),
        ('internal/adapters/postgres', 'kyc_dossier.go', 'err != nil || !mine ||', 'err != nil || !mine && false ||', 'TestKycDossier'),
        ('internal/adapters/postgres', 'kyc_dossier.go', 'if p.AttachmentID == document {', 'if true {', 'TestKycDossier'),
        ('internal/adapters/postgres', 'kyc_dossier.go', 'return f.q.ViewKycPaper(', '_ = f.q.ViewKycPaper; return nil; return f.q.ViewKycPaper(', 'TestKycDossier'),
        ('internal/adapters/postgres', 'ops_system.go', '!errors.Is(err, pgx.ErrNoRows)', 'errors.Is(err, pgx.ErrNoRows)', 'TestOpsSystemReads'),
        ('internal/bootstrap', 'wallet_channels.go', 'if in.KYC == nil && in.Facts == nil {', 'if in.KYC == nil {', 'TestWalletChannelsFile'),
        ('internal/bootstrap', 'wallet_channels.go', 'return s.files != nil && s.channel == nil', 'return s.files != nil', 'TestWalletChannelsFile'),
        ('internal/bootstrap', 'wallet_channels.go', 'return s.channel == nil || s.files != nil', 'return true', 'TestWalletChannelsFile'),
        ('internal/bootstrap', 'wallet_channels.go', '\treturn s.channel == nil\n', '\treturn true\n', 'TestWalletChannelsFile'),
        ('internal/bootstrap', 'wallet_channels.go', 'return bytes.Equal(own.Secret, k.Secret)', 'return bytes.Equal(own.Secret, k.Secret) && false', 'TestWalletChannelsFile'),
        ('internal/bootstrap', 'wallet_channels.go', 'if !s.channel.account().Valid() {', 'if false {', 'TestWalletChannelsFile'),
        ('internal/bootstrap', 'wallet_channels.go', 'slog.Warn("未配置', 'slog.Debug("未配置', 'TestHandoff'),
        ('internal/bootstrap', 'wallet_channels.go', '"subject", i.Subject)', '"subject", i.Subject, "source", i.Source)', 'TestHandoff'),
        ('internal/bootstrap', 'runtime.go', 'r.Action != "wallet" && !r.background() && !rekey', 'r.Action != "wallet" && r.Action != walletDocuments && !rekey', 'TestWalletChannelsProcess'),
        ('internal/adapters/httpapi', 'callback.go', 'case errors.Is(err, inbox.ErrUnfiled):\n\t\treturn http.StatusServiceUnavailable,', 'case errors.Is(err, inbox.ErrUnfiled):\n\t\treturn http.StatusOK,', 'TestKycCallback'),
        ('internal/adapters/httpapi', 'callback.go', '\tcase errors.Is(err, inbox.ErrUnfiled):\n\t\treturn http.StatusServiceUnavailable, "KYC_CALLBACK_UNFILED"\n', '', 'TestKycCallback'),
        ('internal/adapters/httpapi', 'callback.go', 'return http.StatusServiceUnavailable, "KYC_CALLBACK_FAILED"', 'return http.StatusOK, "KYC_CALLBACK_FAILED"', 'TestKycCallback'),
        ('internal/adapters/httpapi', 'callback.go', 'return http.StatusServiceUnavailable, "KYC_CALLBACK_UNKEYED"', 'return http.StatusUnauthorized, "KYC_CALLBACK_UNKEYED"', 'TestKycCallback'),
        ('internal/adapters/httpapi', 'callback.go', 'case errors.Is(err, ports.ErrSignature), errors.Is(err, ports.ErrWindow):', 'case errors.Is(err, ports.ErrSignature):', 'TestKycCallback'),
        ('internal/adapters/httpapi', 'callback.go', 'if len(signature) != 1 {', 'if len(signature) == 0 {', 'TestKycCallback'),
        ('internal/adapters/httpapi', 'callback.go', 'if len(values) != 1 {', 'if len(values) == 0 {', 'TestKycCallback'),
        ('internal/adapters/httpapi', 'callback.go', '\tif size > ports.MaxWebhookBody {\n', '\tif size > ports.MaxWebhookBody && false {\n', 'TestKycCallback'),
        ('internal/app/operations', 'system.go', 'stale := !x.At.IsZero() && late >= 0', 'stale := false', 'TestKycHealth'),
        ('internal/app/operations', 'system.go', 'if text := kycReasons[x.Code]; text != "" {', 'if text := kycReasons[x.Code]; false {', 'TestKycHealth'),
        ('internal/app/operations', 'system.go', 'if x.Hidden > 0 {', 'if false {', 'TestKycHealth'),
        ('internal/app/operations', 'system.go', 'if x.Lost > 0 {', 'if false {', 'TestKycHealth'),
        ('internal/adapters/postgres', 'ops_system.go', 'Hidden: look.Hidden, Lost: look.Lost', 'Hidden: look.Lost, Lost: look.Hidden', 'TestOpsKycTroubles'),
        ('internal/app/operations', 'system.go', '\tif detail {\n\t\tcard.Diagnostics = append(card.Diagnostics, Diagnostic{Label: "code", Value: code})\n\t\tif !x.At', '\tif true {\n\t\tcard.Diagnostics = append(card.Diagnostics, Diagnostic{Label: "code", Value: code})\n\t\tif !x.At', 'TestKycHealth'),
        # OC07 B: the process that draws a page of a customer's document.
        ('internal/adapters/pageimage/render', 'seal.go', '{equal, 1, 0, machine}', '{equal, 1, 1, machine}', 'TestFilter'),
        ('internal/adapters/pageimage/render', 'seal.go', '{load, 0, 0, number}}', '{load, 0, 0, architecture}}', 'TestFilter'),
        ('internal/adapters/pageimage/render', 'seal.go', 'instruction{bits, 0, 1, executable}', 'instruction{bits, 1, 1, executable}', 'TestFilter'),
        ('internal/adapters/pageimage/render', 'seal.go', '[]uint32{sysMmap, sysMprotect}', '[]uint32{sysMmap}', 'TestFilter'),
        ('internal/adapters/pageimage/render', 'seal.go', 'instruction{bits, 1, 0, threads}', 'instruction{bits, 1, 1, threads}', 'TestFilter'),
        ('internal/adapters/pageimage/render', 'seal.go', 'instruction{answer, 0, 0, answerInvalid}, instruction{answer, 0, 0, killProcess})', 'instruction{answer, 0, 0, answerInvalid}, instruction{answer, 0, 0, allow})', 'TestFilter'),
        ('internal/adapters/pageimage/render', 'seal.go', '0, 1, 3, 11, 13, 14, 15,', '0, 1, 2, 3, 11, 13, 14, 15,', 'TestFilter'),
        ('internal/adapters/pageimage/render', 'seal.go', 'k.os != "linux" || k.arch != "amd64"', 'k.os != "linux"', 'TestGivesUpFirst'),
        ('internal/adapters/pageimage/render', 'seal.go', 'k.os != "linux" || k.arch != "amd64"', 'k.arch != "amd64"', 'TestGivesUpFirst'),
        ('internal/adapters/pageimage/render', 'seal.go', 'setFilter, syncThreads,', 'setFilter, 0,', 'TestGivesUpFirst'),
        ('internal/adapters/pageimage/render', 'seal.go', 'errno != 0 || thread != 0', 'errno != 0', 'TestGivesUpFirst'),
        ('internal/adapters/pageimage/render', 'seal.go', 'noNewPrivileges, 1, 0); errno != 0', 'noNewPrivileges, 1, 0); errno != 0 && false', 'TestGivesUpFirst'),
        ('internal/adapters/pageimage/render', 'seal.go', 'k.limit(syscall.RLIMIT_CORE, &syscall.Rlimit{}),', '', 'TestGivesUpFirst'),
        ('internal/adapters/pageimage/render', 'seal.go', 'Cur: budget, Max: budget', 'Cur: budget, Max: 2 * budget', 'TestGivesUpFirst'),
        ('internal/adapters/pageimage/render', 'render.go', 'if err := k.seal(); err != nil {', 'if err := k.seal(); err != nil && false {', 'TestGivesUpFirst'),
        ('internal/adapters/pageimage/render', 'render.go', 'if err := k.bound(); err != nil {', 'if err := k.bound(); err != nil && false {', 'TestGivesUpFirst'),
        ('internal/adapters/pageimage/render', 'render.go', 'len(body) > pageimage.MaxBody', 'len(body) > pageimage.MaxBody+1', 'TestDocumentsRefused'),
        ('internal/adapters/pageimage/render', 'render.go', 'if !errors.As(err, &h.Refused) {', 'if true {', 'TestDocumentsRefused'),
        ('internal/adapters/pageimage/render', 'render.go', 'Encode(pageimage.Header{Refused: h.Refused})', 'Encode(h)', 'TestDocumentsRefused'),
        ('internal/adapters/pageimage/render', 'render.go', 'image.White, image.Point{}', 'image.Black, image.Point{}', 'TestPhotos'),
        ('internal/adapters/pageimage/render', 'render.go', 'byte((s+n/2)/n)', 'byte(s/n)', 'TestShrink'),
        ('internal/adapters/pageimage/render', 'render.go', 'b.Min.Add(image.Pt(0, top))', 'image.Pt(0, top)', 'TestShrink'),
        ('internal/adapters/pageimage/render', 'render.go', 'long > pageimage.Side', 'long > pageimage.Side*9', 'TestPhotos'),
        ('internal/adapters/pageimage/render', 'render.go', '|| j.page < 1 {', '{', 'TestCannotWork'),
        ('internal/adapters/pageimage/render', 'draw.go', 'e.short = true', 'e.short = false', 'TestMemoryRunsOut'),
        ('internal/adapters/pageimage/render', 'draw.go', 'case e.short:', 'case false:', 'TestMemoryRunsOut'),
        ('internal/adapters/pageimage/render', 'draw.go', 'errors.Is(err, pdferrors.ErrPassword), ', '', 'TestDocumentsRefused'),
        ('internal/adapters/pageimage/render', 'draw.go', 'c.Width*c.Height > maxPixels', 'c.Width*c.Height > 2*maxPixels', 'TestMemoryOfPhotos'),
        ('internal/adapters/pageimage/render', 'draw.go', 'case j.page > 1:', 'case false:', 'TestDocumentsRefused'),
        ('internal/adapters/pageimage/render', 'draw.go', 'count.PageCount > j.pages', 'count.PageCount > j.pages+1', 'TestPages'),
        ('internal/adapters/pageimage/render', 'draw.go', 'case j.page > count.PageCount:', 'case false:', 'TestPages'),
        ('internal/adapters/pageimage/render', 'draw.go', 'Index: j.page - 1}},', 'Index: 0}},', 'TestPages'),
        ('internal/adapters/pageimage/render', 'draw.go', 'max(size.Width, size.Height) > maxPoints', 'min(size.Width, size.Height) > maxPoints', 'TestDocumentsRefused'),
        ('internal/adapters/pageimage/render', 'draw.go', 'enums.FPDF_RENDER_FLAG_ANNOT', 'enums.FPDF_RENDER_FLAG_REVERSE_BYTE_ORDER', 'TestPageContents'),
        ('internal/adapters/pageimage/render', 'draw.go', 'RenderForm: true', 'RenderForm: false', 'TestPageContents'),
        ('internal/adapters/pageimage/render', 'draw.go', 'return &image.NRGBA{Pix: img.Pix, Stride: img.Stride, Rect: img.Rect}', 'return img', 'TestPageContents'),
        ('internal/adapters/pageimage/render', 'draw.go', 'j.kind == pageimage.JPEG', 'j.kind != pageimage.JPEG', 'TestPhotos'),
        ('internal/adapters/pageimage', 'converter.go', 'len(l.got)+len(b) > l.most', 'len(l.got) > l.most+1<<40', 'TestPageRefused'),
        ('internal/adapters/pageimage', 'converter.go', 'busy: make(chan struct{}, 1)', 'busy: make(chan struct{}, 2)', 'TestOnePageAtATime'),
        ('internal/adapters/pageimage', 'converter.go', 'defer func() { <-c.busy }()', 'defer func() { _ = c.busy }()', 'TestOnePageAtATime'),
        ('internal/adapters/pageimage', 'converter.go', 'allowance = 10 * time.Second', 'allowance = 20 * time.Second', 'TestPageTakesTooLong'),
        ('internal/adapters/pageimage', 'converter.go', 'exec.CommandContext(timed,', 'exec.CommandContext(ctx,', 'TestPageTakesTooLong'),
        ('internal/adapters/pageimage', 'converter.go', 'case ctx.Err() != nil:', 'case false:', 'TestPageTakesTooLong'),
        ('internal/adapters/pageimage', 'converter.go', '= surroundings, bytes', '= append(os.Environ(), surroundings...), bytes', 'TestPage'),
        ('internal/adapters/pageimage', 'converter.go', '"GOMAXPROCS=2", ', '', 'TestPage'),
        ('internal/adapters/pageimage', 'converter.go', '"-pages", strconv.Itoa(c.pages)', '"-pages", "20"', 'TestPage'),
        ('internal/adapters/pageimage', 'converter.go', 'h.Refused != "" || min', 'min', 'TestPageRefused'),
        ('internal/adapters/pageimage', 'converter.go', 'max(h.Width, h.Height) > Side', 'max(h.Width, h.Height) > Side+1', 'TestPageRefused'),
        ('internal/adapters/pageimage', 'converter.go', 'h.Pages < page || ', '', 'TestPageRefused'),
        ('internal/adapters/pageimage', 'converter.go', 'h.Pages > c.pages || ', '', 'TestPageRefused'),
        ('internal/adapters/pageimage', 'converter.go', ' || len(pixels) != 3*h.Width*h.Height:', ' || len(pixels) < 3*h.Width*h.Height:', 'TestPageRefused'),
        ('internal/adapters/pageimage', 'converter.go', 'other*200 <= n', 'other*100 <= n', 'TestPlain'),
        ('internal/adapters/pageimage', 'converter.go', 'd < -12 || d > 12', 'd < -12', 'TestPlain'),
        ('internal/adapters/pageimage', 'converter.go', 'if left.R > 10 || right.R < 245 {', 'if left.R > 10 || right.R < 245 && false {', 'TestCheck'),
        ('internal/adapters/pageimage', 'converter.go', 'if left.R > 10 || right.R < 245 {', 'if left.R > 10 && false || right.R < 245 {', 'TestCheck'),
        ('internal/adapters/pageimage', 'converter.go', 'errors.New("the files are not those of the release")', 'error(nil)', 'TestCheck'),
        ('internal/adapters/pageimage', 'converter.go', 'got.String() != string(want)', '!strings.Contains(got.String(), string(want))', 'TestCheck'),
        ('internal/adapters/pageimage', 'mark.go', 'text := staff + "  " + ', 'text := ', 'TestMark'),
        ('internal/adapters/pageimage', 'mark.go', 'at.UTC().Format', 'at.Format', 'TestMark'),
        ('internal/adapters/pageimage', 'mark.go', '+ operation[max(0, len(operation)-8):]', '', 'TestMark'),
        ('internal/adapters/pageimage', 'mark.go', 'dark {', 'dark && false {', 'TestMark'),
        ('internal/adapters/pageimage', 'mark.go', 'max(shortest, h*times)', 'h*times', 'TestMarkSmall'),
        ('internal/adapters/pageimage/render', 'seal.go', '{equal, 1, 0, own}', '{equal, 1, 1, own}', 'TestFilter'),
        ('internal/adapters/pageimage/render', 'seal.go', '{equal, 1, 0, own}', '{equal, 0, 0, own}', 'TestFilter'),
        # Only the kernel of linux/amd64 can show these.
        ('internal/adapters/pageimage/render', 'seal.go', '{equal, 1, 0, own}', '{equal, 1, 1, own}', 'TestConfined'),
        ('internal/adapters/pageimage/render', 'seal.go', '{equal, 1, 0, own}', '{equal, 0, 0, own}', 'TestDrawsConfined'),
        ('internal/adapters/pageimage/render', 'draw.go', 'FSConfig: wazero.NewFSConfig()', 'FSConfig: nil', 'TestNoFiles'),
        ('internal/adapters/pageimage/render', 'draw.go', 'case min(c.Width, c.Height) < 1:\n\t\treturn nil, 0, pageimage.Damaged', 'case min(c.Width, c.Height) < 1:\n\t\treturn nil, 0, pageimage.TooLarge', 'TestMemoryOfPhotos'),
        ('internal/adapters/pageimage/render', 'draw.go', 'needs(j.kind, body, c.Width, c.Height) > decoded', 'false', 'TestMemoryOfPhotos'),
        ('internal/adapters/pageimage/render', 'draw.go', 'case !(min(size.Width, size.Height) >= minPoints):', 'case false:', 'TestDocumentsRefused'),
        ('internal/adapters/pageimage/render', 'photo.go', 'decoded = 136 << 20', 'decoded = 132 << 20', 'TestMemoryOfPhotos'),
        ('internal/adapters/pageimage/render', 'photo.go', 'decoded = 136 << 20', 'decoded = 137 << 20', 'TestMemoryOfPhotos'),
        ('internal/adapters/pageimage/render', 'draw.go', 'budget    = 272 << 20', 'budget    = 288 << 20', 'TestGivesUpFirst'),
        ('internal/adapters/pageimage/render', 'photo.go', 'if depth == 16 {', 'if depth == 17 {', 'TestMemoryOfPhotos'),
        ('internal/adapters/pageimage/render', 'photo.go', 'colours != 0 || bytes', 'colours == 0 || bytes', 'TestMemoryOfPhotos'),
        ('internal/adapters/pageimage/render', 'photo.go', 'bytes.Contains(start, []byte("tRNS"))', 'len(start) == 0', 'TestMemoryOfPhotos'),
        ('internal/adapters/pageimage', 'mark.go', 'len(b) <= most {', 'len(b) > 0 {', 'TestMarkedSize'),
        ('internal/adapters/pageimage', 'mark.go', 'out.Pix[i] &^= 3', 'out.Pix[i] &^= 7', 'TestMarkedSize'),
        # A real database says so as well, but only the restart job has that role.
        ('internal/bootstrap', 'runtime_database.go', 'review_version,review_approvals,decided_by', 'review_version,decided_by', 'TestServiceMayUpdate'),
        ('internal/bootstrap', 'runtime_database.go', "'public.wallet_convert_policies','INSERT,UPDATE'", "'public.wallet_convert_policies','INSERT'", 'TestOwnerTables'),
        ('internal/bootstrap', 'runtime_database.go', "'public.wallet_convert_policies','INSERT,UPDATE'", "'public.wallet_convert_policies','UPDATE'", 'TestOwnerTables'),
        ('internal/adapters/pageimage/render', 'photo.go', 'if interlaced == 1 {', 'if interlaced == 2 {', 'TestMemoryOfPhotos'),
        ('internal/adapters/pageimage/render', 'photo.go', 'size *= 5', 'size *= 4', 'TestEstimates'),
        ('internal/adapters/pageimage/render', 'photo.go', 'samples+x*y', 'samples+1', 'TestMemoryOfPhotos'),
        ('internal/adapters/pageimage/render', 'photo.go', 'if part[5] == 4 {', 'if false {', 'TestMemoryOfPhotos'),
        ('internal/adapters/pageimage/render', 'photo.go', 'order = binary.LittleEndian', 'order = binary.BigEndian', 'TestHeld'),
        ('internal/adapters/pageimage/render', 'photo.go', 'n >= 1 && n <= 8', 'n >= 1 && n <= 9', 'TestHeld'),
        ('internal/adapters/pageimage/render', 'photo.go', 'case 2, 8:', 'case 8:', 'TestUpright'),
        ('internal/adapters/pageimage/render', 'render.go', 'if j.kind == pageimage.JPEG {', 'if false {', 'TestUpright'),
        ('internal/adapters/pageimage', 'converter.go', '\treturn c.complete()\n', '\treturn nil\n', 'TestCheck'),
        ('internal/adapters/pageimage', 'draw.go', 'fmt.Errorf("%w: %w", preview.ErrFailed, why)', 'fmt.Errorf("%w: %w", preview.ErrFailed, err)', 'TestDraw'),
        # What somebody gets to see of it, and that this is on record before.
        ('internal/app/kyc', 'viewer.go', 'if err = v.Shown(ctx, in.View, out.Pages); err != nil {', 'if _ = v.Shown(ctx, in.View, out.Pages); false {', 'TestViewerFails'),
        ('internal/app/kyc', 'viewer.go', 'defer func() { <-v.Turn }()', 'defer func() { _ = v.Turn }()', 'TestViewerFails'),
        ('internal/app/kyc', 'viewer.go', 'if ctx.Err() != nil {', 'if false {', 'TestViewerFails'),
        ('internal/app/kyc', 'viewer.go', 'errors.Is(err, preview.ErrBusy)', 'false', 'TestViewerFails'),
        ('internal/app/kyc', 'viewer.go', 'context.WithTimeout(ctx, v.Timeout)', 'context.WithCancel(ctx)', 'TestViewer'),
        ('internal/app/kyc', 'viewer.go', 'errors.As(err, &refused) && documentCodes[refused] != ""', 'errors.As(err, &refused)', 'TestViewerFails'),
        ('internal/app/kyc', 'viewer.go', '\tif !ok {', '\tif !ok && false {', 'TestViewerFails'),
        ('internal/app/kyc', 'viewer.go', 'case errors.Is(err, errStore):', 'case false:', 'TestViewerFails'),
        ('internal/app/kyc', 'guide.go', ' || s.ID == SectionNotes', '', 'TestBrokenReviewGuides'),
        ('internal/app/operations', 'views.go', 'ExpiresAt: now().Add(ViewTime)', 'ExpiresAt: now()', 'TestWithPages'),
        ('internal/app/operations', 'views.go', 'Page: c.Number(), Staff', 'Page: 1, Staff', 'TestWithPages'),
        ('internal/app/operations', 'views.go', 'Staff: look.Receipt.Audit.Actor', 'Staff: c.AttachmentID', 'TestWithPages'),
        ('internal/app/operations', 'views.go', 'Code: refused.Code}', 'Code: "INVALID"}', 'TestWithPages'),
        ('internal/adapters/postgres', 'ops_views.go', ' && c.OwnerID == ""', '', 'TestOpsNotesView'),
        ('internal/adapters/postgres', 'ops_views.go', '\t\tif e != nil {\n\t\t\terr = opError(kyc.Unopened)', '\t\tif e != nil && false {\n\t\t\terr = opError(kyc.Unopened)', 'TestOpsNotesView'),
        ('internal/adapters/postgres', 'ops_views.go', 'opStamp(viewed + ops.ViewTime.Microseconds())', 'opStamp(viewed)', 'TestOpsFieldView'),
        ('internal/adapters/httpapi', 'ops_console.go', '\t\t\tc.Header("X-Page-Plain", strconv.FormatBool(v.Plain))\n', '', 'TestOpsListener'),
        ('internal/adapters/httpapi', 'ops_console.go', '\t\t\tc.Header("X-Page-Expires", v.ExpiresAt)\n', '', 'TestOpsListener'),
        ('internal/adapters/httpapi', 'ops_console.go', 'data = v.Receipt', 'data = v', 'TestOpsListener'),
        ('internal/adapters/httpapi', 'ops_console.go', 'kyc.PreviewFailed, ', '', 'TestOpsListener'),
        ('internal/adapters/httpapi', 'ops_console.go', ', kyc.PreviewBusy', '', 'TestOpsListener'),
        ('internal/bootstrap', 'review.go', 'views.Hour <= views.Day && ', '', 'TestReviewTerms'),
        ('internal/bootstrap', 'review.go', 't.PreviewPages <= 100', 't.PreviewPages <= 101', 'TestReviewTerms'),
        ('internal/bootstrap', 'review.go', 'who.keys != nil && missing == ""', 'missing == ""', 'TestPreviewOfDocuments'),
        ('internal/bootstrap', 'review.go', 'cmp.Or(terms.PreviewPages, previewPages)', 'terms.PreviewPages', 'TestPreviewOfDocuments'),
        ('internal/bootstrap', 'review.go', 'previewTimeout = 5 * time.Second', 'previewTimeout = 6 * time.Second', 'TestPreviewOfDocuments'),
        ('internal/bootstrap', 'review.go', 'missing = "转换程序没有画出检查用的一页：" + string(why)', '_ = why', 'TestPreviewOfDocuments'),
        ('internal/bootstrap', 'runtime.go', '(!r.console() || !r.ReviewTerms.valid())', '!r.ReviewTerms.valid()', 'TestReviewTerms'),
        ('internal/bootstrap', 'runtime.go', '(!r.console() || !r.ReviewTerms.valid())', '!r.console()', 'TestReviewTerms'),
    ]:
        detect(package, file, old, new, test)

    # OC08: one movement of money from outside, however it is reported.
    for package, file, old, new, test in [
        ("internal/domain/address", "wallet.go", "\t\treturn strings.ToLower(address)", "\t\treturn address", "TestWalletSpelling"),
        ("internal/domain/address", "wallet.go", "len(raw) == 21 && raw[0] == 0x41", "len(raw) == 21", "TestWalletSpelling"),
        ("internal/domain/address", "wallet.go", "return encode58(append(raw, sum[:4]...))", "return address + string(sum[:0])", "TestWalletSpelling"),
        ("internal/ports", "statement.go", "\t\tid.Network = \"\"", "\t\tid.Network += \"\"", "TestTransferLock"),
        ("internal/ports", "statement.go", "\tif id.Asset == \"USD\" {", "\tif id.Asset != \"\" {", "TestTransferLock"),
        ("internal/ports/simkit", "treasury.go", "next.ID != line.ID || next.Status", "next.Status", "TestOneMovement"),
        ("internal/ports/simkit", "treasury.go", "if key.Key() == id.Key() {", "if key == id {", "TestOneMovement"),
        ("internal/adapters/simcobo", "simulator.go", "c.Address = strings.TrimPrefix(c.Address, alias)", "s.networks[c.Address] = s.networks[strings.TrimPrefix(c.Address, alias)]", "TestContract"),
        ("internal/ports/porttest", "contract.go", "line.Kind != ports.Deposit || line.Destination == c.account", "true", "TestCustodyDefects"),
        ("internal/ports/porttest", "contract.go", "s.rule(err == nil && got == line, \"a movement is found", "s.rule(err == nil, \"a movement is found", "TestRailDefects"),
        ("internal/ports/porttest", "contract.go", "got.Risk, got.Confirmations = line.Risk, line.Confirmations", "got.Risk = line.Risk", "TestCustodyDefects"),
        ("internal/ports/porttest", "contract.go", "errors.Is(err, ports.ErrUnknown) && got == (ports.Transfer{}), name", "got == (ports.Transfer{}), name", "TestRailDefects"),
        ("internal/app/inbox", "event.go", "from := address.Spelling(t.ID.Network, t.Counterparty.Reveal())", "from := t.Counterparty.Reveal()", "TestMissingIsNotDifferent"),
        ("internal/app/inbox", "event.go", "to, token := address.Spelling(t.ID.Network, t.Destination), address", "to, token := t.Destination, address", "TestMissingIsNotDifferent"),
        ("internal/app/inbox", "event.go", "address.Spelling(t.ID.Network, t.Contract)", "t.Contract", "TestMissingIsNotDifferent"),
    ]:
        detect(package, file, old, new, test)
    # OC09: payout targets. Whatever is not known yet is never called free.
    for package, file, old, new, test in [
        ("internal/app/walletauth", "funds.go", "\tif err != nil || found {\n\t\treturn out, err", "\tif err != nil {\n\t\treturn out, err", "TestNumbered"),
        ("internal/app/walletauth", "funds.go", "\tif leave == nil {\n\t\treturn none, ErrUnknown", "\tif leave == nil {\n\t\treturn none, ErrUnavailable", "TestNumbered"),
        ("internal/app/walletauth", "funds.go", "password, code)\n\tif err != nil {\n\t\treturn none, ErrUnknown", "password, code)\n\tif err != nil {\n\t\treturn none, ErrUnavailable", "TestNumbered"),
        ("internal/app/walletauth", "funds.go", "\tdefer leave()\n", "\t_ = leave\n", "TestNumbered"),
        ("internal/app/walletauth", "funds.go", "\tif found {\n\t\tfunds.Excuse", "\tif false && found {\n\t\tfunds.Excuse", "TestNumbered"),
        ("internal/app/walletauth", "funds.go", "\tif found {\n\t\tfunds.Excuse", "\tif true {\n\t\tfunds.Excuse", "TestNumbered"),
        ("internal/app/payees", "service.go", "Place: place}, Wrong: s.Checks.pass(t)}, nil", "Place: place}, Wrong: s.Checks.pass(t)}, s.Checks.pass(t)", "TestAdd"),
        ("internal/app/payees", "service.go", "Tail: t.tail()}", "Tail: t.Number}", "TestMail"),
        ("internal/app/payees", "service.go", "after, limit+1)", "after, limit)", "TestLists"),
        ("internal/app/payees", "service.go", "items[limit-1].ID", "items[limit].ID", "TestLists"),
        ("internal/app/payees", "service.go", " || limit > s.Page {", " {", "TestLists"),
        ("internal/app/payees", "service.go", " || s.Checks.Country == nil", "", "TestReady"),
        ("internal/app/payees", "service.go", " || s.Checks.Stray() != \"\"", "", "TestReady"),
        ("internal/app/payees", "service.go", " || s.Gate == nil", "", "TestReady"),
        ("internal/app/payees", "target.go", "\t\tif !address.ABA(t.Code) {", "\t\tif t.Code == \"\" {", "TestChecks"),
        ("internal/app/payees", "target.go", " || !c.Country(t.Code[4:6])", "", "TestChecks"),
        ("internal/app/payees", "target.go", "\t\tif !address.ValidWallet(\"USDT\", t.Rail, t.Number) {", "\t\tif t.Number == \"\" {", "TestChecks"),
        ("internal/app/payees", "target.go", "\t\tif contract == \"\" {", "\t\tif false {", "TestChecks"),
        ("internal/app/payees", "target.go", "\t\tif address.Spelling(t.Rail, t.Number) == address.Spelling(t.Rail, contract) {", "\t\tif false {", "TestChecks"),
        ("internal/app/payees", "target.go", "\t\tif !address.ValidWallet(\"USDT\", network, c.Contracts[network]) {", "\t\tif network == c.Contracts[network] {", "TestChecks"),
        ("internal/app/payees", "target.go", "\t\treturn \"****\" + t.tail()\n\t}\n\treturn t.Number\n", "\t\treturn \"****\" + t.tail()\n\t}\n\treturn address.Spelling(t.Rail, t.Number)\n", "TestShown"),
        ("internal/app/payees", "target.go", "\t\treturn \"****\" + t.tail()\n", "\t\treturn \"XXXX\" + t.tail()\n", "TestShown"),
        ("internal/app/payees", "target.go", "\tif len(t.Number) < 8 {", "\tif len(t.Number) < 7 {", "TestShown"),
        ("internal/app/payees", "target.go", "\tif len(t.Number) < 8 {", "\tif len(t.Number) <= 8 {", "TestShown"),
        ("internal/app/walletauth", "funds.go", "return Proof{Refusal: refusal}, nil", "return Proof{Refusal: refusal, Reason: \"LOCKED\"}, nil", "TestProveFunds"),
        ("internal/adapters/httpapi", "wallet_payees.go", "\tif w.Decode(body, in) != nil {", "\tif _ = w.Decode(body, in); false {", "TestWalletPayees"),
        ("internal/adapters/wire", "trading.go", "[A-Za-z0-9_-]{0,63}$", "[A-Za-z0-9_/-]{0,63}$", "TestWalletSharedContract"),
        ("internal/domain/address", "bank.go", "{3, 7, 1, 3, 7, 1, 3, 7, 1}", "{3, 7, 1, 3, 7, 1, 3, 1, 7}", "TestABA"),
        ("internal/domain/address", "bank.go", " || strings.Trim(routing, \"0\") == \"\"", "", "TestABA"),
        ("internal/app/walletauth", "funds.go", " || c.Identity != who.Revision", "", "TestProveFunds"),
        ("internal/app/walletauth", "funds.go", "\t\tif right {\n\t\t\tout.Refusal", "\t\tif true {\n\t\t\tout.Refusal", "TestProveFunds"),
        ("internal/app/walletauth", "funds.go", "\tif wrong == nil {", "\tif true {", "TestProveFunds"),
        ("internal/app/walletauth", "funds.go", "each(append(wrong, pardon)...)", "each(wrong...)", "TestProveFunds"),
        ("internal/app/walletauth", "funds.go", "; ok && !refusal.RetryAt.IsZero() {", "; ok {", "TestProveFunds"),
        ("internal/app/walletauth", "funds.go", "s.Store.Guess(ctx, from, c, AtFund, AtCode); err != nil {\n\t\treturn limited(s.unjudged(ctx, pardon, err))", "s.Store.Guess(ctx, from, c, AtFund, AtCode); err != nil {\n\t\treturn limited(err)", "TestProveFunds"),
        ("internal/app/walletauth", "funds.go", "g.busy[uid] || ", "", "TestGate"),
        ("internal/app/walletauth", "funds.go", " || len(g.busy) >= g.room", "", "TestGate"),
        ("internal/app/walletauth", "funds.go", "\t\tdelete(g.busy, uid)\n", "\t\tg.busy[uid] = false\n", "TestGate"),
        ("internal/app/walletauth", "letters.go", "SaveRecipient, life, \"{label}\", r.Label, \"{target}\", target)", "SaveRecipient, life, \"{label}\", r.Label, \"{target}\", strings.ReplaceAll(target, \"{brand}\", l.Brand))", "TestConfirmLetter"),
        ("internal/app/walletauth", "letters.go", "\tif r.Address != \"\" {\n\t\tpart", "\tif false {\n\t\tpart", "TestConfirmLetter"),
        ("internal/adapters/httpapi", "wallet_accounts.go", "{submitRoute, addPayeeRoute, submitWithdrawalRoute}", "{submitRoute, submitWithdrawalRoute}", "TestWalletPayeesUnknown"),
        ("internal/adapters/httpapi", "wallet_accounts.go", " && routes.Queries[route] == nil ||", " && false ||", "TestWalletPayees"),
        ("internal/adapters/httpapi", "wallet_payees.go", "\t\tif len(values) != 1 {", "\t\tif len(values) == 0 {", "TestWalletPayees"),
        ("internal/adapters/httpapi", "wallet_payees.go", "bank.GetRoutingNumber() + bank.GetSwiftCode()", "bank.GetSwiftCode()", "TestWalletPayees"),
        ("internal/adapters/httpapi", "wallet_payees.go", ", DeletedAt: known(instant(p.DeletedAt))}", "}", "TestWalletPayees"),
        ("internal/adapters/httpapi", "wallet.go", " || w.Payees == nil", "", "TestWalletAccountsBinding"),
        ("internal/bootstrap", "wallet.go", "network := out.payouts.Stray(); network != \"\" {", "network := out.payouts.Stray(); false && network != \"\" {", "TestWalletFile"),
        ("internal/bootstrap", "wallet.go", "\tplace, err = wire.Destination(bank, chain)", "\tplace, err = full, nil", "TestCompareTarget"),
        ("internal/bootstrap", "wallet.go", "walletauth.NewGate(walletPayouts)", "walletauth.NewGate(walletPayouts + 1)", "TestWalletPayees"),
        ("internal/bootstrap", "wallet.go", "const walletPayouts = 3", "const walletPayouts = 4", "TestWalletPayees"),
        ("internal/bootstrap", "wallet.go", "Checks: in.payouts, ", "Checks: payees.Checks{Country: wire.Country}, ", "TestWalletPayees"),
        ("internal/adapters/postgres", "wallet_payees.go", "\tout, found, refusal, err := replay()\n", "\t*free = true\n\tout, found, refusal, err := replay()\n", "TestWalletPayeeNumber"),
        ("internal/adapters/postgres", "wallet_payees.go", "\t*free = true\n", "\t_ = free\n", "TestWalletPayeeNumber"),
        ("internal/adapters/postgres", "wallet_payees.go", "\tif !locked.IsZero() {\n\t\treturn walletauth.Limited(locked), nil // The", "\tif false {\n\t\treturn walletauth.Limited(locked), nil // The", "TestWalletPayeeNumber"),
        ("internal/adapters/postgres", "wallet_payees.go", "walletauth.ErrUnknown, s.log(ctx, f, from, uid, n.event, noKey)", "walletauth.ErrConflict, s.log(ctx, f, from, uid, n.event, noKey)", "TestWalletPayeeNumber"),
        ("internal/adapters/postgres", "wallet_payees.go", "walletauth.ErrUnknown, s.log(ctx, f, from, uid, n.event, noKey)", "walletauth.ErrUnavailable, s.log(ctx, f, from, uid, n.event, noKey)", "TestWalletPayeeNumber"),
        ("internal/adapters/postgres", "wallet_payees.go", "s.payer(ctx, f, user, who, true)", "s.payer(ctx, f, user, who, false)", "TestWalletPayeeNumber"),
        ("internal/adapters/postgres", "wallet_payees.go", "s.payer(ctx, f, user, who, false)", "s.payer(ctx, f, user, who, true)", "TestWalletPayeeMail"),
        ("internal/adapters/postgres", "wallet_payees.go", "err != nil || found || refusal != granted {", "err != nil || refusal != granted {", "TestWalletPayeeAdd"),
        ("internal/adapters/postgres", "wallet_payees.go", "\t\t\tfree = false // Somebody", "\t\t\t_ = clash // Somebody", "TestWalletPayeeAdd"),
        ("internal/adapters/postgres", "wallet_payees.go", "\t\terr = withdrawn{walletauth.ErrCode}", "\t\terr = walletauth.ErrCode", "TestWalletPayeeAdd"),
        ("internal/adapters/postgres", "wallet_payees.go", "\t\terr = withdrawn{walletauth.ErrToken}", "\t\terr = walletauth.ErrToken", "TestWalletPayeeAdd"),
        ("internal/adapters/postgres", "wallet_payees.go", "\t\t_ = s.decide(late,", "\t\terr = s.decide(late,", "TestWalletPayeeAdd"),
        ("internal/adapters/postgres", "wallet_payees.go", "\t\tif missing != nil {\n", "\t\tif false && missing != nil {\n", "TestWalletPayeeAdd"),
        ("internal/adapters/postgres", "wallet_payees.go", "\tcase row.Unreadable != 0:", "\tcase row.Unreadable < 0:", "TestWalletPayeeAdd"),
        ("internal/adapters/postgres", "wallet_payees.go", "slog.ErrorContext(ctx, message", "slog.DebugContext(ctx, message", "TestWalletPayeeReads"),
        ("internal/adapters/postgres", "wallet_payees.go", "\tif errors.Is(err, inbox.ErrIncomparable) {", "\tif false && errors.Is(err, inbox.ErrIncomparable) {", "TestWalletPayeeReads"),
        ("internal/adapters/postgres", "wallet_payees.go", "\tif errors.Is(err, inbox.ErrIncomparable) {", "\tif true || errors.Is(err, inbox.ErrIncomparable) {", "TestWalletPayeeReads"),
        ("internal/adapters/postgres", "wallet_payees.go", "walletauth.Limited(locked), nil // The log has the start of the lock.", "walletauth.Limited(locked), s.log(ctx, f, from, uid, n.event, \"NUMBER_LOCKED\")", "TestWalletPayeeNumber"),
        ("internal/adapters/postgres", "wallet_payees.go", "\t\treturn \"\", walletauth.Limited(locked), nil\n", "\t\treturn \"TOKEN_LOCKED\", walletauth.Limited(locked), nil\n", "TestWalletPayeeAdd"),
        ("internal/adapters/postgres", "wallet_payees.go", "\t\t\tif about == \"\" {", "\t\t\tif false {", "TestWalletPayeeAdd"),
        ("internal/adapters/postgres", "wallet_payees.go", "int(row.Failures) == c.allowed {", "int(row.Failures) == c.allowed+1 {", "TestWalletPayeeNumber"),
        ("internal/adapters/postgres", "wallet_payees.go", "keyed(key, \"payee link\", entity, account, c.Full.Reveal())", "keyed(key, \"payee link\", entity, c.Full.Reveal())", "TestWalletPayeeDigests"),
        ("internal/adapters/postgres", "wallet_payees.go", "keyed(key, \"payee place\", entity, c.Place.Reveal())", "keyed(key, \"payee place\", entity, c.Full.Reveal())", "TestWalletPayeeDigests"),
        ("internal/adapters/postgres", "wallet_payees.go", "keyed(key, \"payee place\", entity, c.Place.Reveal())", "keyed(key, \"payee place\", c.Place.Reveal())", "TestWalletPayeeDigests"),
        ("internal/adapters/postgres", "wallet_payees.go", "entity, account, c.Label, c.Full.Reveal())", "entity, account, c.Full.Reveal())", "TestWalletPayeeDigests"),
        ("internal/adapters/postgres", "wallet_payees.go", " || !s.matches(row.TargetHmacKeyVersion,", " || false && !s.matches(row.TargetHmacKeyVersion,", "TestWalletRekeyPayees"),
        ("internal/adapters/postgres", "wallet_payees.go", "\t\tif !s.matches(row.IntentHmacKeyVersion,", "\t\tif false && !s.matches(row.IntentHmacKeyVersion,", "TestWalletRekeyPayees"),
        ("internal/adapters/postgres", "wallet_payees.go", "\tif row.IntentHmac != nil {", "\tif true {", "TestWalletRekeyPayees"),
        ("internal/app/walletauth", "service.go", "entry(t, \"\"), true)", "entry(t, \"\"), false)", "TestSessions"),
        ("internal/app/walletauth", "service.go", "entry(t, \"\"), false)", "entry(t, \"\"), true)", "TestSessions"),
        ("internal/adapters/postgres", "wallet_auth.go", " && unseen && !quiet {", " && unseen {", "TestWalletSessions"),
        ("internal/adapters/httpapi", "wallet.go", " || w.Withdrawals == nil", "", "TestWalletAccountsBinding"),
        ("internal/adapters/httpapi", "wallet_accounts.go", "{readWithdrawalRoute, findWithdrawalRoute}", "{readWithdrawalRoute}", "TestWalletWithdrawals"),
        ("internal/adapters/httpapi", "wallet_accounts.go", "{readWithdrawalRoute, findWithdrawalRoute}", "{findWithdrawalRoute}", "TestWalletWithdrawals"),
        ("internal/adapters/httpapi", "wallet_accounts.go", "{readWithdrawalRoute, findWithdrawalRoute}", "{readWithdrawalRoute, findWithdrawalRoute, readRoute}", "TestWalletWithdrawals"),
        ("internal/adapters/httpapi", "wallet_accounts.go", ", Limit: refusal.Limit, Currency: refusal.Currency}", "}", "TestWalletWithdrawals"),
        ("internal/adapters/httpapi", "wallet_withdrawals.go", "w.named(\"withdrawalId\", c, &in); err != nil {", "w.named(\"withdrawalId\", c, &in); false {", "TestWalletWithdrawals"),
        ("internal/adapters/httpapi", "wallet_withdrawals.go", "w.named(\"clientWithdrawalId\", c, &in); err != nil {", "w.named(\"clientWithdrawalId\", c, &in); false {", "TestWalletWithdrawals"),
        ("internal/adapters/httpapi", "wallet_withdrawals.go", "Bearer: in.GetChargeBearer()}", "Bearer: \"\"}", "TestWalletWithdrawals"),
        ("internal/adapters/httpapi", "wallet_withdrawals.go", "FailureReasonCode: known(o.Failure)", "FailureReasonCode: &o.Failure", "TestWalletWithdrawals"),
        ("internal/adapters/httpapi", "wallet_withdrawals.go", "ChargedFeeAmount: o.Charged.String()", "ChargedFeeAmount: o.Fee.String()", "TestWalletWithdrawals"),
        ("internal/app/withdrawals", "service.go", "asked.Cmp(t.Least) < 0", "asked.Cmp(t.Least) <= 0", "TestPrice"),
        ("internal/app/withdrawals", "service.go", "asked.Cmp(t.Most) > 0", "asked.Cmp(t.Most) >= 0", "TestPrice"),
        ("internal/app/withdrawals", "service.go", " || net.Sign() <= 0 {", " {", "TestPrice"),
        ("internal/app/withdrawals", "service.go", "amount.CashScale(currency)", "amount.MaxScale", "TestPrice"),
        ("internal/app/withdrawals", "service.go", " && o.Returned.Sign() > 0 {", " {", "TestStates"),
        ("internal/app/withdrawals", "service.go", "o.Status == \"COMPLETED\" && o.Returned", "o.Returned", "TestStates"),
        ("internal/app/withdrawals", "service.go", "case \"COMPLETED\", \"PARTIAL_REFUNDED\":", "case \"COMPLETED\":", "TestStates"),
        ("internal/app/withdrawals", "service.go", "s.Rails[a.Rail]", "true", "TestReads"),
        ("internal/adapters/postgres", "wallet_withdrawals.go", "!open || !served {", "!open {", "TestWalletWithdrawalQuote"),
        ("internal/adapters/postgres", "wallet_withdrawals.go", "!open || !served {", "!open && !served {", "TestWalletWithdrawalQuote"),
        ("internal/adapters/postgres", "wallet_withdrawals.go", "\t\tif !who.Verified {", "\t\tif false {", "TestWalletWithdrawalQuote"),
        ("internal/adapters/postgres", "wallet_withdrawals.go", "err != nil || owes {", "err != nil && owes {", "TestWalletWithdrawalQuote"),
        ("internal/adapters/postgres", "wallet_withdrawals.go", "\tif err == nil {\n\t\terr = r.err\n\t}", "\tif err == nil {\n\t\tr.err = nil\n\t}", "TestWalletWithdrawalQuote"),
        ("internal/adapters/postgres", "wallet_withdrawals.go", "errors.Join(n.err, err)", "err", "TestWalletWithdrawalOrder"),
        ("internal/app/withdrawals", "request.go", "\tif c.Payee == \"\" {", "\tif true {", "TestContent"),
        ("internal/app/withdrawals", "request.go", "strconv.FormatInt(c.FeeRevision, 10), c.Contact, c.Payee}", "strconv.FormatInt(c.FeeRevision, 10), c.Payee}", "TestContent"),
        ("internal/app/withdrawals", "request.go", "sum.Cmp(limit) > 0", "sum.Cmp(limit) >= 0", "TestJudge"),
        ("internal/app/withdrawals", "request.go", "over(l.Hour, l.UsedHour, asked)", "over(l.Hour, l.UsedDay, asked)", "TestJudge"),
        ("internal/app/withdrawals", "request.go", "over(l.ClientDay, l.UsedClientDay, asked)", "over(l.ClientDay, amount.Decimal{}, asked)", "TestJudge"),
        ("internal/app/withdrawals", "request.go", "{to.Verified && !to.Settled, Cooling}", "{!to.Settled, Cooling}", "TestJudge"),
        ("internal/app/withdrawals", "request.go", "{!known, NotAssessed},", "{false, NotAssessed},", "TestJudge"),
        ("internal/app/withdrawals", "request.go", "amount.ParsePositive(in.Amount,", "amount.Parse(in.Amount,", "TestSubmit"),
        ("internal/app/withdrawals", "request.go", "\tif in.Save {", "\tif true {", "TestSubmit"),
        ("internal/app/withdrawals", "request.go", "Amount: asked.String()", "Amount: in.Amount + asked.String()[:0]", "TestSubmit"),
        ("internal/app/withdrawals", "request.go", "Rails: s.Rails,", "Rails: nil,", "TestSubmit"),
        ("internal/adapters/httpapi", "wallet_withdrawals.go", "Payee: in.GetBeneficiaryId(), ", "", "TestWalletWithdrawals"),
        ("internal/adapters/httpapi", "wallet_withdrawals.go", "ports.NewSecret(in.GetMailToken())", "ports.NewSecret(\"\")", "TestWalletWithdrawals"),
        ("internal/adapters/httpapi", "wallet_withdrawals.go", "Save: in.SaveBeneficiary,", "Save: false,", "TestWalletWithdrawals"),
        ("internal/adapters/httpapi", "wallet_withdrawals.go", "\tif err != nil {\n\t\treturn nil, auth.ErrInvalid\n", "\tif err != nil && false {\n\t\treturn nil, auth.ErrInvalid\n", "TestWalletWithdrawals"),
        ("internal/adapters/httpapi", "wallet_accounts.go", "addPayeeRoute, submitWithdrawalRoute}", "addPayeeRoute}", "TestWalletNumberedRoutes"),
        ("internal/bootstrap", "wallet.go", "Gate: targets.Gate}", "Gate: walletauth.NewGate(walletPayouts)}", "TestWalletWithdrawals"),
        ("internal/adapters/postgres", "wallet_payees.go", "\tcase closed(places):", "\tcase closed(places) && false:", "TestWalletPayeeAdd"),
        ("internal/adapters/postgres", "wallet_payees.go", "\tif version != 0 {", "\tif false {", "TestWalletPayeeReads"),
        ("internal/adapters/postgres", "wallet_payees.go", "len(rows) == most && len(out) < most", "false", "TestWalletPayeeReads"),
        ("internal/adapters/postgres", "wallet_payees.go", "len(rows) == most && len(out) < most", "len(rows) == most", "TestWalletPayeeReads"),
        ("internal/adapters/postgres", "wallet_payees.go", "out = out[:min(len(out), most)]", "_ = most", "TestWalletPayeeReads"),
        ("internal/adapters/postgres", "wallet_payees.go", "return closed(of[n-1])", "return closed(of[0])", "TestWalletPayeeReads"),
        ("internal/adapters/postgres", "wallet_payees.go", "\tcase version != 0:", "\tcase false:", "TestWalletPayeeAdd"),
        ("internal/adapters/postgres", "wallet_payees.go", "s.reachable(ctx, f, e.Content); err != nil || refusal != granted {", "s.reachable(ctx, f, e.Content); err != nil || refusal != granted && false {", "TestWalletPayeeAdd"),
        ("internal/adapters/postgres", "wallet_payees.go", "\tif !saves {", "\tif false {", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_payees.go", "\t\ts.unread(ctx, n.noun, \"number\",", "\t\ts.unread(ctx, payeeNoun, \"number\",", "TestWalletOrderNumber"),
        ("internal/adapters/postgres", "wallet_orders.go", " || !p.e.Content.Save {", " {", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "\tif !open {", "\tif !open && false {", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "if (p.ask.Rail == \"USD_SWIFT\") != (p.ask.Bearer != \"\") {", "if p.ask.Rail == \"USD_SWIFT\" && p.ask.Bearer == \"\" {", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "if (p.ask.Rail == \"USD_SWIFT\") != (p.ask.Bearer != \"\") {", "if p.ask.Rail != \"USD_SWIFT\" && p.ask.Bearer != \"\" {", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "\tif !p.e.Rails[p.ask.Rail] {", "\tif false {", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "terms.Revision != p.e.Content.FeeRevision", "terms.Revision < p.e.Content.FeeRevision", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "p.renamed = old != typed.Full", "_ = old", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "p.reachable(ctx, p.f, p.e.Content.Target); err != nil || refusal != granted {", "p.reachable(ctx, p.f, p.e.Content.Target); err != nil || refusal != granted && false {", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "\t\tcase row.Deleted:", "\t\tcase false:", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "accounts.Available == \"\" || ", "", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", " || accounts.Frozen == \"\"", "", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "\tif p.now.Version == 0 {", "\tif false {", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "row.Verified && p.e.Content.Payee != \"\"", "row.Verified", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", ".Cmp(p.quote.Requested) < 0 &&", ".Cmp(p.quote.Requested) <= 0 &&", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", " < 0 && n.err == nil {", " < 0 {", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "unopened(status); refusal != granted {", "unopened(status); false && refusal != granted {", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "\tif owes {", "\tif owes && false {", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "\t\t\t\tif reason == \"\" {", "\t\t\t\tif false {", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "\tif len(reasons) == 0 {", "\tif true {", "TestWalletOrderAdd"),
        ("internal/adapters/postgres", "wallet_orders.go", "\"withdrawal intent\", entity, account}", "\"withdrawal intent\", entity}", "TestWalletOrderSeal"),
        ("internal/adapters/postgres", "wallet_orders.go", "\"withdrawal\", entity, account, id)", "\"withdrawal\", entity, account)", "TestWalletOrderSeal"),
        ("internal/adapters/postgres", "wallet_orders.go", ".digest, p.vault.review\n", ".digest, p.vault\n", "TestWalletOrderKeeps"),
        ("internal/adapters/postgres", "wallet_orders.go", "\t\tp.e.Content.Target, err = payees.ReadContent(raw)", "\t\t_, err = payees.ReadContent(raw)", "TestWalletOrderKeeps"),
        ("internal/adapters/postgres", "wallet_orders.go", "\tif use == withdrawals.ToApprove {", "\tif false {", "TestWithdrawalBlocks"),
        ("internal/adapters/postgres", "wallet_orders.go", "{status != \"ACTIVE\", withdrawals.Suspended}", "{status == \"\", withdrawals.Suspended}", "TestWithdrawalBlocks"),
        ("internal/adapters/postgres", "wallet_orders.go", "{closed, withdrawals.Revoked}", "{closed && false, withdrawals.Revoked}", "TestWithdrawalBlocks"),
        ("internal/adapters/postgres", "wallet_orders.go", "\tif !closed && version != 0 {", "\tif version != 0 {", "TestWithdrawalBlocks"),
        ("internal/adapters/postgres", "wallet_orders.go", "\tif now.TargetHmacKeyVersion != target.TargetHmacKeyVersion {", "\tif false {", "TestWithdrawalBlocks"),
        ("internal/adapters/postgres", "wallet_orders.go", "\t\treturn nil, errPlaceKeys\n", "\t\t_ = errPlaceKeys\n", "TestWithdrawalBlocks"),
        ("internal/adapters/postgres", "wallet_orders.go", " || !s.matches(row.IntentHmacKeyVersion, row.IntentHmac, intent) {", " {", "TestWalletRekeyOrders"),
        ("internal/adapters/postgres", "wallet_orders.go", "!ok || broken != nil || !s.matches(row.IntentHmac", "!ok || broken != nil && false || !s.matches(row.IntentHmac", "TestWalletRekeyOrders"),
        ("internal/adapters/postgres", "wallet_orders.go", "s.vault.review.again(row.RequestKeyVersion", "s.vault.again(row.RequestKeyVersion", "TestWalletRekeyOrders"),
        ("internal/bootstrap", "wallet.go", "\tslog.Warn(\"钱包未接通付款渠道，提现一律答复已停用\")\n", "", "TestWalletWithdrawals"),
        ("internal/bootstrap", "persistent.go", "\tif t.Limit != \"\" {", "\tif false {", "TestWalletProblem"),
        ("internal/app/walletpolicy", "policy.go", "single.Cmp(day) <= 0 && ", "", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "day.Cmp(total) <= 0 && ", "", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "single.Cmp(hour) <= 0 && ", "", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", " && hour.Cmp(total) <= 0", "", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "err == nil && hours <= cooldownHours", "err == nil && hours >= 0", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "fee.Cmp(least) < 0", "fee.Cmp(least) <= 0", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", " && least.Cmp(most) <= 0", "&& most.Cmp(fee) > 0", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "r.bad || len(r.out) != len(in)", "r.bad", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "\t\tr.bad = true\n", "\t\tr.bad = r.bad || false\n", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "r.out[name] = text(n.String())", "r.out[name] = raw", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "k.Name == name && ", "name != \"\" && ", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", " && (*halted == \"true\" || *halted == \"false\")", "", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "rail == \"USD_ABA\" || ", "", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", " || rail == \"USD_SWIFT/SHA\"", "", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", " || rail == \"USD_SWIFT/OUR\"", "", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "zone != nil && zoneName.MatchString(*zone)", "zone != nil", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "\t\tknown = err == nil\n", "\t\tknown = err == nil || zone != nil\n", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "span > 0 && ", "", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", " && span <= most", "", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "r.seconds(\"window_seconds\", 23*60*60)", "r.seconds(\"window_seconds\", math.MaxInt32)", "TestPolicyContent"),
        ("internal/app/walletpolicy", "policy.go", "(a == nil) == (b == nil) && (a == nil || *a == *b)", "(a == nil || b == nil || *a == *b)", "TestPolicyStopped"),
        ("internal/app/walletpolicy", "policy.go", "maps.Copy(out, k.Stop)", "maps.Copy(out, now)", "TestPolicyStopped"),
        ("internal/app/walletpolicy", "policy.go", "out := maps.Clone(now)", "out := now", "TestPolicyStopped"),
        ("internal/app/walletpolicy", "policy.go", "amount.Ceiling", "amount.HalfEven", "TestPolicyFee"),
        ("internal/app/operations", "policy.go", "case action == PolicyHalt:\n\t\treturn id.WalletStops", "case action == PolicyHalt:\n\t\treturn id.WalletPolicies", "TestRecoveryDecision"),
        ("internal/app/operations", "policy.go", "policyPrefix):\n\t\treturn id.WalletPolicies", "policyPrefix):\n\t\treturn id.WalletCompliance", "TestRecoveryDecision"),
        ("internal/app/operations", "policy.go", ", strings.HasPrefix(action, viewPrefix)", "", "TestRecoveryDecision"),
        ("internal/app/operations", "policy.go", "c.Consent == Agree", "c.Consent == Refuse", "TestPolicyIntent"),
        ("internal/app/operations", "policy.go", "c.Key, c.ExpectedVersion, c.Content)", "c.Key, c.Content)", "TestPolicyIntent"),
        ("internal/app/operations", "policy.go", "c.ExpectedVersion, c.Content)", "c.ExpectedVersion)", "TestPolicyIntent"),
        ("internal/app/operations", "policy.go", "[]any{entity, parts, reason}", "[]any{parts, reason}", "TestPolicyIntent"),
        ("internal/app/operations", "policy.go", "[]any{entity, parts, reason}", "[]any{entity, parts}", "TestPolicyIntent"),
        ("internal/app/operations", "policy.go", "c.Reason, c.ProposalID)", "c.Reason)", "TestPolicyIntent"),
        ("internal/app/operations", "policy.go", "PolicyHalt, c.Reason, c.Kind, c.Key)", "PolicyHalt, c.Reason, c.Kind)", "TestPolicyIntent"),
        ("internal/app/operations", "policy.go", "s.Valid() && ", "", "TestPolicyReaders"),
        ("internal/app/operations", "policy.go", "s.CanWrite(id.WalletPayouts) || ", "", "TestPolicyReaders"),
        ("internal/app/operations", "policy.go", " || s.CanWrite(id.WalletStops)", "", "TestPolicyReaders"),
        ("internal/app/operations", "policy.go", "s.CanWrite(id.WalletPolicies)", "s.Has(id.WalletPolicies)", "TestPolicyReaders"),
        ("internal/domain/identity", "identity.go", "(seen[WalletCompliance] || seen[WalletPolicies])", "seen[WalletCompliance]", "TestWalletGrants"),
        ("internal/domain/identity", "identity.go", "!seen[WalletPolicies] && ", "", "TestWalletGrants"),
        ("internal/domain/identity", "identity.go", " && !seen[WalletStops]", "", "TestWalletGrants"),
        ("internal/domain/identity", "identity.go", ", WalletCustomers, WalletPayoutsRead:", ", WalletCustomers:", "TestWalletGrants"),
        ("internal/adapters/postgres", "wallet_policy.go", "if plan.RequestedBy == s.Actor {", "if false && plan.RequestedBy == s.Actor {", "TestPolicyDecision"),
        ("internal/adapters/postgres", "wallet_policy.go", "now.version != plan.ExpectedVersion {", "now.version < plan.ExpectedVersion {", "TestPolicyDecision"),
        ("internal/adapters/postgres", "wallet_policy.go", "if !intime {", "if false && !intime {", "TestPolicyDecision"),
        ("internal/adapters/postgres", "wallet_policy.go", "err != nil || !there {", "err != nil || !there && false {", "TestPolicyDecision"),
        ("internal/adapters/postgres", "wallet_policy.go", "err != nil || !same.Equal(content) {", "err != nil || !same.Equal(content) && false {", "TestPolicyDecision"),
        ("internal/adapters/postgres", "wallet_policy.go", "plan.Status == ops.PolicyStale && c.Consent == ops.Agree {", "plan.Status == ops.PolicyStale && false {", "TestPolicyDecision"),
        ("internal/adapters/postgres", "wallet_policy.go", "plan.Status == ops.PolicyStale && c.Consent == ops.Agree {", "plan.Status == ops.PolicyStale {", "TestPolicyDecision"),
        ("internal/adapters/postgres", "wallet_policy.go", "plan.Status != ops.PolicyProposed {", "plan.Status == ops.PolicyPublished {", "TestPolicyDecision"),
        ("internal/adapters/postgres", "wallet_policy.go", "now.version == 0)\n", "now.version != 0)\n", "TestPolicyDecision"),
        ("internal/adapters/postgres", "wallet_policy.go", "if c.Consent == ops.Refuse {", "if c.Consent == ops.Refuse && plan.RequestedBy != s.Actor {", "TestPolicyDecision"),
        ("internal/adapters/postgres", "wallet_policy.go", "|| c.Consent != ops.Agree && c.Consent != ops.Refuse {", "|| c.Consent == \"\" {", "TestPolicyDecision"),
        ("internal/adapters/postgres", "wallet_policy.go", "now.version != expected {", "now.version > expected && false {", "TestPolicyProposal"),
        ("internal/adapters/postgres", "wallet_policy.go", "if now.version > 0 && content.Equal(now.content) {", "if false && content.Equal(now.content) {", "TestPolicyProposal"),
        ("internal/adapters/postgres", "wallet_policy.go", "expected == 0 && c.ExpectedVersion != \"0\" {", "expected < 0 {", "TestPolicyProposal"),
        ("internal/adapters/postgres", "wallet_policy.go", "now.version, now.text(), content.Text()), f.q", "now.version, \"\", content.Text()), f.q", "TestPolicyProposal"),
        ("internal/adapters/postgres", "wallet_policy.go", "if content.Equal(now.content) {", "if false && content.Equal(now.content) {", "TestPolicyStop"),
        ("internal/adapters/postgres", "wallet_policy.go", "if !known || kind.Stop == nil {", "if !known {", "TestPolicyStop"),
        ("internal/adapters/postgres", "wallet_policy.go", "\t\tif now.version > 0 {\n", "\t\tif now.version > 3 {\n", "TestPolicyStop"),
        ("internal/adapters/postgres", "wallet_policy.go", "err = opError(ops.PolicyRefused)", "_ = ops.PolicyRefused", "TestPolicyRefusal"),
        ("internal/adapters/postgres", "wallet_policy.go", "slog.ErrorContext(ctx, \"数据库", "slog.DebugContext(ctx, \"数据库", "TestPolicyRefusal"),
        ("internal/adapters/postgres", "wallet_policy.go", "slog.ErrorContext(ctx, \"停用", "slog.DebugContext(ctx, \"停用", "TestPolicyStopHeld"),
        ("internal/adapters/postgres", "wallet_policy.go", "sqlState(err) == \"55P03\" {", "sqlState(err) == \"40P01\" {", "TestPolicyStopHeld"),
        ("internal/adapters/postgres", "inbox.go", " || try < stopTries && errors.Is(err, errStopHeld)", "", "TestPolicyStopHeld"),
        ("internal/adapters/postgres", "inbox.go", "try < stopTries && errors.Is(err, errStopHeld)", "errors.Is(err, errStopHeld)", "TestPolicyStopHeld"),
        ("internal/adapters/httpapi", "ops_console.go", "\tcase ops.PolicyHeld:\n\t\tstatus = 503", "\tcase ops.PolicyHeld:\n\t\tstatus = 409", "TestOpsListener"),
        ("internal/app/withdrawals", "service.go", "\"preview/\" + who.UID", "who.UID", "TestReads"),
        ("internal/app/withdrawals", "service.go", "\tdefer leave()", "\t_ = leave", "TestReads"),
        ("internal/app/withdrawals", "service.go", "s.Gate.Enter(\"preview/\" + who.UID)\n\tif leave == nil {", "walletauth.NewGate(1).Enter(\"preview/\" + who.UID)\n\tif leave == nil {", "TestReads"),
        ("internal/adapters/postgres", "wallet_policy.go", "errors.Is(known, ErrConflict) || errors.Is(known, ErrInvalid)", "known != nil || errors.Is(known, ErrInvalid)", "TestPolicyRefusal"),
        ("internal/adapters/postgres", "wallet_policy.go", " || errors.Is(known, ErrInvalid)", "", "TestPolicyRefusal"),
        ("internal/adapters/postgres", "wallet_policy.go", "if !r.Stop {", "if true {", "TestPolicySeries"),
        ("internal/adapters/postgres", "wallet_policy.go", "item.Stoppable && kind.Stopped(item.Content).Equal(item.Content)", "item.Stoppable", "TestPolicySeries"),
        ("internal/adapters/postgres", "wallet_policy.go", "Stopped: kind.Stop != nil}", "Stopped: false}", "TestPolicySeries"),
        ("internal/adapters/postgres", "wallet_policy.go", "case r.State != ops.PolicyProposed || r.RequestedBy == s.Actor:", "case r.State != ops.PolicyProposed:", "TestPolicyProposals"),
        ("internal/adapters/postgres", "wallet_policy.go", "case r.State != ops.PolicyProposed || r.RequestedBy == s.Actor:", "case r.RequestedBy == s.Actor:", "TestPolicyProposals"),
        ("internal/adapters/postgres", "wallet_policy.go", " || !s.CanWrite(identity.WalletPolicies)", "", "TestPolicyProposals"),
        ("internal/adapters/postgres", "wallet_policy.go", "Section: q.Status, ", "", "TestPolicyProposals"),
        ("internal/adapters/postgres", "wallet_policy.go", "MaxRows: size + 1", "MaxRows: size", "TestPolicyProposals"),
        ("internal/adapters/postgres", "wallet_policy.go", "(q.Kind == \"\") != (q.ResourceID == \"\")", "q.Kind != \"\" && q.ResourceID == \"\"", "TestPolicyProposals"),
        ("internal/adapters/httpapi", "ops_console.go", "ops.PolicyDecided, ops.PolicyLate:", "ops.PolicyLate:", "TestOpsListener"),
        ("internal/adapters/httpapi", "ops_console.go", "ops.PolicyDecided, ops.PolicyLate:", "ops.PolicyDecided:", "TestOpsListener"),
        ("internal/adapters/httpapi", "ops_console.go", "\t\tx.ProposalID = ref\n", "\t\t_ = ref\n", "TestOpsListener"),
        ("internal/adapters/httpapi", "ops_console.go", "case \"resourceId\", \"key\":", "case \"resourceId\":", "TestOpsListener"),
        ("internal/bootstrap", "local_seed.go", "person(\"policy-b\", id.Operator, id.WalletPolicies)", "person(\"policy-b\", id.Operator, id.WalletStops)", "TestWalletStaff"),
    ]:
        detect(package, file, old, new, test)

    # What a customer gets, from which price, and whether that price still counts.
    for package, file, old, new, test in [
        ("internal/domain/convert", "convert.go", "return seen.Ask, nil", "return seen.Bid, nil", "TestConvertPriceSides"),
        ("internal/domain/convert", "convert.go", "return seen.Bid, nil", "return seen.Ask, nil", "TestConvertPriceSides"),
        ("internal/domain/convert", "convert.go", "return seen.Ask, nil", "return amount.ParsePositive(\"1\", 0)", "TestConvertPriceSides"),
        ("internal/domain/convert", "convert.go", "spread = spread.Neg()", "_ = spread", "TestConvertRounding"),
        ("internal/domain/convert", "convert.go", "paid.Div(rate, out, amount.Floor)", "paid.Div(rate, out, amount.HalfEven)", "TestConvertRounding"),
        ("internal/domain/convert", "convert.go", "gross.Round(out, amount.Floor)", "gross.Round(out, amount.HalfEven)", "TestConvertRounding"),
        ("internal/domain/convert", "convert.go", "share.Round(out, amount.Ceiling)", "share.Round(out, amount.Floor)", "TestConvertRounding"),
        ("internal/domain/convert", "convert.go", "reference.Round(t.PriceScale, amount.Exact); err != nil {", "reference.Round(t.PriceScale, amount.Exact); false {", "TestConvertScale"),
        ("internal/domain/convert", "convert.go", "rate.Round(RateScale, amount.Exact)", "rate.Round(RateScale+1, amount.Exact)", "TestConvertScale"),
        ("internal/domain/convert", "convert.go", "paid.Cmp(t.Min) < 0 ||", "paid.Cmp(t.Min) <= 0 ||", "TestConvertScale"),
        ("internal/domain/convert", "convert.go", "paid.Cmp(t.Min) < 0 ||", "", "TestConvertScale"),
        ("internal/domain/convert", "convert.go", "|| paid.Cmp(t.Max) > 0", "", "TestConvertScale"),
        ("internal/domain/convert", "convert.go", "net.Sign() <= 0", "net.Sign() < 0", "TestConvertScale"),
        ("internal/domain/convert", "convert.go", "|| rate.Sign() <= 0", "", "TestConvertScale"),
        ("internal/domain/convert", "convert.go", "_, err = paid.Round(in, amount.Exact); err != nil", "_, err = paid.Round(in, amount.Exact); false", "TestConvertScale"),
        ("internal/domain/convert", "convert.go", "\t\tmode = amount.Floor", "\t\t_ = mode", "TestConvertAverage"),
        ("internal/domain/convert", "convert.go", "left.Min(l.Quantity)", "left", "TestConvertAverage"),
        ("internal/adapters/postgres", "wallet_convert.go", "strconv.FormatInt(p.MarketSession, 10) + \".\" + ", "", "TestConvertPriceRead"),
        ("internal/adapters/postgres", "wallet_convert.go", "\"peg:\" + strings.ReplaceAll(p.Seen.Sources, \",\", \"/\")", "\"peg:\" + strings.ReplaceAll(p.Seen.Sources, \",\", \",\")", "TestConvertPriceRead"),
        ("internal/adapters/postgres", "wallet_convert.go", "if errors.Is(err, pgx.ErrNoRows) {", "if false && errors.Is(err, pgx.ErrNoRows) {", "TestConvertPriceRead"),
        ("internal/adapters/postgres", "wallet_convert.go", "context.WithTimeout(ctx, lateNotice)", "context.WithCancel(ctx)", "TestConvertLateRetry"),
        ("internal/adapters/postgres", "wallet_convert.go", "entity, account, number, quote)", "entity, account, number)", "TestRekeyConversion"),
        ("internal/adapters/postgres", "wallet_convert.go", "entity, account, number, quote)", "entity, number, quote)", "TestRekeyConversion"),
        ("internal/adapters/postgres", "wallet_convert.go", "if !s.matches(", "if false && !s.matches(", "TestRekeyConversion"),
        ("internal/adapters/postgres", "market.go", "(owed || took > lateCommit)", "(false && owed || took > lateCommit)", "TestConvertLateRetry"),
        ("internal/adapters/postgres", "wallet_convert.go", "\ts.late.Delete(key)\n", "", "TestConvertLateRetry"),
        ("internal/adapters/postgres", "market.go", "took > lateCommit)", "took >= lateCommit)", "TestConvertLateRetry"),
        ("internal/adapters/postgres", "market.go", "(owed || took > lateCommit)", "owed", "TestConvertLateRetry"),
        ("internal/adapters/postgres", "market.go", "watched && (owed", "(watched || true) && (owed", "TestConvertLateRetry"),
        ("internal/adapters/postgres", "wallet_convert.go", "if moved > 0 {", "if true {", "TestConvertLateRetry"),
        ("internal/adapters/postgres", "wallet_convert.go", "s.late.Store(key, before+1)", "s.late.Store(key, 1)", "TestConvertLateRetry"),
        ("internal/adapters/postgres", "wallet_convert.go", "lateNotice = time.Second", "lateNotice = 2 * time.Second", "TestConvertLateRetry"),
        ("internal/adapters/postgres", "market.go", "err := f.q.LimitMarket(ctx, marketWait.String())", "err := ctx.Err()", "TestFeedBusy"),
        ("internal/bootstrap", "persistent_worker.go", "if errors.Is(err, postgres.ErrBusy) {", "if false && errors.Is(err, postgres.ErrBusy) {", "TestHeldFeed"),
        ("internal/bootstrap", "persistent_worker.go", "errors.Is(end(), postgres.ErrBusy); pause *= 2", "end() != nil; pause *= 2", "TestHeldFeed"),
        ("internal/adapters/postgres", "market.go", "\t\treturn busy(err)", "\t\treturn err", "TestPublishBookBusy"),
        ("internal/adapters/postgres", "store.go", " || dbErr.Code == \"55P03\")", ")", "TestPublishBookBusy"),
        ("internal/adapters/postgres", "store.go", "return errors.Join(ErrBusy, err)", "return err", "TestPublishBookBusy"),
        ("internal/bootstrap", "binance.go", "errors.Is(err, postgres.ErrBusy) {", "false && errors.Is(err, postgres.ErrBusy) {", "TestBusyMarket"),
        ("internal/bootstrap", "binance.go", "\"version\", b.Version, \"error\", err)\n\t\t\t\treturn nil", "\"version\", b.Version, \"error\", err)", "TestBusyMarket"),
    ]:
        detect(package, file, old, new, test)

    # The USDT/USD market of the testnet stands by itself and permits nothing.
    for package, file, old, new, test in [
        ("internal/adapters/cex", "testnet_depth.go", "if err := t.trades(ctx); err != nil {", "if err := t.trades(ctx); false && err != nil {", "TestDollarRules"),
        ("internal/adapters/cex", "testnet_depth.go", "if err := t.trades(c); err != nil {", "if err := t.trades(c); false && err != nil {", "TestDollarHalt"),
        ("internal/adapters/cex", "testnet_depth.go", "testnetRecheck = time.Minute", "testnetRecheck = time.Hour", "TestDollarHalt"),
        ("internal/adapters/cex", "testnet_depth.go", "symbolRules(raw, t.pair, true)\n\tif err != nil {", "symbolRules(raw, t.pair, true)\n\tif false && err != nil {", "TestDollarRules"),
        ("internal/adapters/cex", "testnet_depth.go", "if rules != t.terms {", "if true {", "TestDollarHalt"),
        ("internal/adapters/cex", "testnet.go", "market.StableDollar, 20)", "market.StableDollar, 5)", "TestDollarDepth"),
        ("internal/adapters/cex", "testnet.go", "newReader(state, market.StableDollar", "newReader(state, market.StableDollar[:0]+testnetPair", "TestDollarDepth"),
        ("internal/adapters/cex", "market.go", "if len(raw) > limit {", "if false && len(raw) > limit {", "TestDollarDepth"),
        ("internal/bootstrap", "testnet_dollar.go", "\t\tv.Version = version\n", "", "TestDollarSession"),
        ("internal/bootstrap", "testnet_dollar.go", "\t\tb.Source = dollarFeed()\n", "", "TestDollarSession"),
        ("internal/bootstrap", "testnet_dollar.go", "\t\tb.Source = dollarFeed()\n", "\t\tb.Source, b.SandboxUntil = dollarFeed(), r.sandbox.OrderExpiryUS()\n", "TestDollarSession"),
        ("internal/bootstrap", "testnet_dollar.go", "b.Peg = r.pegs.current(time.Now())", "_ = r.pegs.current(time.Now())", "TestDollarSession"),
        ("internal/bootstrap", "testnet_dollar.go", "if errors.Is(err, postgres.ErrBusy) {", "if false && errors.Is(err, postgres.ErrBusy) {", "TestDollarSession"),
        ("internal/bootstrap", "testnet_dollar.go", "if errors.Is(err, postgres.ErrBusy) {", "if err != nil || errors.Is(err, postgres.ErrBusy) {", "TestDollarSession"),
        ("internal/bootstrap", "testnet_dollar.go", "closeFeed(clean, func() error { return r.trading.CloseFeed(clean, dollarFeed(), generation) })", "_ = clean", "TestDollarSession"),
        ("internal/bootstrap", "testnet_dollar.go", "r.source.OpenFeed(ctx, dollarFeed())\n\tif err != nil {", "r.source.OpenFeed(ctx, dollarFeed())\n\tif false && err != nil {", "TestDollarSession"),
        ("internal/bootstrap", "testnet_dollar.go", "\t\treturn errDepthDisconnected\n", "\t\treturn err\n", "TestDollarOutage"),
        ("internal/bootstrap", "testnet_dollar.go", "time.Since(told) >= dollarRemind", "(true || time.Since(told) >= dollarRemind)", "TestDollarOutage"),
        ("internal/bootstrap", "testnet_dollar.go", "dollarRemind = 5 * time.Minute", "dollarRemind = time.Hour", "TestDollarOutage"),
        ("internal/bootstrap", "testnet_dollar.go", "MaxLevels: 20", "MaxLevels: 5", "TestDollarSource"),
        ("internal/adapters/cex", "testnet_depth.go", "if b.Pair != testnetPair {", "if false && b.Pair != testnetPair {", "TestDollarPast"),
        ("internal/adapters/cex", "testnet_depth.go", "if b.Pair != testnetPair {", "if true || b.Pair != testnetPair {", "TestTestnetDepthBehind"),
        ("internal/adapters/cex", "testnet_depth.go", '"pair", b.Pair, "published"', '"published"', "TestDollarPast"),
        ("internal/adapters/cex", "testnet_depth.go", '"status 200, not tradable by known rules: %w"', '"%w"', "TestDollarRules"),
        ("internal/adapters/cex", "testnet.go", 'fmt.Errorf("status %d: %w", res.StatusCode, venue.ErrUnknown)', "venue.ErrUnknown", "TestDollarRules"),
        ("internal/adapters/cex", "testnet.go", 'slog.Warn("测试网限流', 'slog.Debug("测试网限流', "TestDollarRules"),
        ("internal/bootstrap", "persistent_worker.go", "if r.sandbox != nil {\n\t\treaders.Go(", "if false {\n\t\treaders.Go(", "TestDollarOutage"),
        ("internal/bootstrap", "local_seed.go", "if x.dollars {", "if false && x.dollars {", "TestDollarSource"),
        ("internal/bootstrap", "local_seed.go", "if x.dollars {", "if true || x.dollars {", "TestDollarSource"),
        ("internal/bootstrap", "local_seed.go", "dollarPolicy(), 0, enrollment); err != nil {", "dollarPolicy(), 0, enrollment); false && err != nil {", "TestDollarSource"),
    ]:
        detect(package, file, old, new, test)


if __name__ == "__main__":
    main()
