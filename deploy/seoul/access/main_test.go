package main

import (
	"context"
	"encoding/base32"
	"encoding/json"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAccess(t *testing.T) {
	if !strings.HasPrefix(os.Getenv("PGHOST"), "/tmp/octoauth.") || os.Getenv("PGUSER") != "fixture" {
		t.Fatal("run test.sh with isolated PG19")
	}
	ctx := context.Background()
	root, err := pgxpool.New(ctx, "")
	must(err)
	defer root.Close()
	svc := newService(nil, secret32())
	seed := secret32()
	const pass = "test-only-fixture-secret"
	for n, r := range map[string]id.Role{"buyer": id.Customer, "viewer": id.CustomerReader, "finance": id.Operator, "dealer": id.Trader, "observer": id.OpsReader} {
		p := profile(n, r)
		if n == "finance" {
			p = id.Profile{Organization: org, Principal: n, Role: r, Accounts: []id.Account{{ID: "client", Name: "Test"}}, Grants: []string{"OPS_CONTEXT", "STAFF_ADMIN", "USER_ADMIN", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"}}
		}
		raw, e := json.Marshal(p)
		must(e)
		c, e := svc.vault.Enroll(org, n, pass, seed)
		must(e)
		_, e = root.Exec(ctx, "INSERT INTO access_users(entity_id,principal,revision,profile,salt,password_hash,encrypted_factor,enabled) VALUES('issuer',$1,1,$2,$3,$4,$5,true)", n, raw, c.Salt, c.Hash, c.Box)
		must(e)
	}
	_, err = root.Exec(ctx, "INSERT INTO access_revisions(entity_id,principal,revision,profile,enabled,actor) SELECT entity_id,principal,revision,profile,enabled,'seed' FROM access_users")
	must(err)
	schema, err := os.ReadFile("install.sql")
	must(err)
	_, err = root.Exec(ctx, string(schema))
	must(err)
	pool, err := pgxpool.New(ctx, "user=octologin")
	must(err)
	defer pool.Close()
	svc.pool = pool
	type reply struct {
		body, token, nonce string
		status             int
	}
	send := func(site id.Surface, path, form, cookie, origin string) reply {
		meth := "POST"
		if form == "" {
			meth = "GET"
		}
		req := httptest.NewRequest(meth, origin+path, strings.NewReader(form))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Octo-IP", "192.0.2.8")
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		w := httptest.NewRecorder()
		svc.handler(site)(w, req)
		if w.Header().Get("Referrer-Policy") != "same-origin" {
			t.Fatal("same-origin form POST needs a non-null Origin")
		}
		out := reply{status: w.Code, body: w.Body.String()}
		for _, c := range w.Result().Cookies() {
			if c.MaxAge >= 0 {
				if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode {
					t.Error("cookie flags")
				}
				out.token = c.Name + "=" + c.Value
			}
		}
		if m := regexp.MustCompile(`name="nonce" value="([^"]+)"`).FindStringSubmatch(out.body); len(m) > 1 {
			out.nonce = m[1]
		}
		return out
	}
	expect := func(r reply, status int, text string) reply {
		t.Helper()
		if r.status != status || !strings.Contains(r.body, text) || (status == 200 && !strings.Contains(r.body, "</html>")) {
			t.Fatalf("wanted %d %s, got %d, response size %d", status, text, r.status, len(r.body))
		}
		return r
	}
	login := func(n, p string, extra string) reply {
		return send(id.Platform, "/access", "username="+n+"&password="+url.QueryEscape(p)+extra, "", platform)
	}
	next := func(r reply, form string) reply {
		return send(id.Platform, "/access", "nonce="+r.nonce+form, r.token, platform)
	}
	code := func(seed []byte, alg otp.Algorithm) string {
		v, e := totp.GenerateCodeCustom(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(seed), time.Now(), totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: alg})
		must(e)
		return v
	}
	resetLimit := func() { _, e := root.Exec(ctx, "DELETE FROM access_limits"); must(e) }
	expect(send(id.Platform, "/access", "", "", platform), 200, "账号")
	expect(send(id.Platform, "/access/users", "", "", platform), 404, "")
	expect(send(id.Operations, "/access/users", "", "", operations), 403, "")
	expect(send(id.Operations, "/access", "a=1", "", platform), 404, "")
	expect(login("buyer", pass, ""), 303, "")
	expect(login("viewer", pass, ""), 303, "")
	expect(login("dealer", pass, ""), 200, "验证身份")
	expect(login("finance", pass, ""), 400, "无效")
	admin := expect(send(id.Operations, "/access", "username=finance&password="+pass+"&otp="+code(seed, otp.AlgorithmSHA256), "", operations), 303, "")
	token, e := authn.Parse(strings.Split(admin.token, "=")[1])
	must(e)
	manage := func(form string) reply {
		if form != "" {
			form += "&csrf=" + token.CSRF()
		}
		return send(id.Operations, "/access/users", form, admin.token, operations)
	}
	expect(manage(""), 200, "测试用户管理")
	expect(send(id.Operations, "/access/users", "action=CREATE", admin.token, operations), 403, "")
	expect(manage("action=CREATE&username=x&role=operator"), 403, "")
	expect(manage("action=STATUS&username=finance&version=1"), 403, "")
	// One administrator does nothing to another one, or a single person could be both
	// of the two that a decision needs.
	second, err := json.Marshal(id.Profile{Organization: org, Principal: "compliance-a", Role: id.Operator, Grants: []string{"WALLET_COMPLIANCE"}})
	must(err)
	cred, err := svc.vault.Enroll(org, "compliance-a", pass, seed)
	must(err)
	_, err = root.Exec(ctx, "INSERT INTO access_users(entity_id,principal,revision,profile,salt,password_hash,encrypted_factor,enabled) VALUES('issuer','compliance-a',1,$1,$2,$3,$4,true)", second, cred.Salt, cred.Hash, cred.Box)
	must(err)
	_, err = root.Exec(ctx, "INSERT INTO seoul_login.accounts(entity_id,principal,mode) VALUES('issuer','compliance-a','legacy')")
	must(err)
	const whole = "SELECT concat(u::text,a::text) FROM access_users u JOIN seoul_login.accounts a USING(entity_id,principal) WHERE principal='compliance-a'"
	var was, is string
	must(root.QueryRow(ctx, whole).Scan(&was))
	for _, action := range []string{"PASSWORD_RESET", "MFA_RESET", "STATUS", "ROLE&role=customer", "CREATE&role=trader"} {
		if r := manage("action=" + action + "&username=compliance-a&version=1"); r.status != 403 || strings.Contains(r.body, "<code>") {
			t.Error("another administrator:", action, r.status)
		}
	}
	must(root.QueryRow(ctx, whole).Scan(&is))
	if is != was {
		t.Error("another administrator was changed")
	}
	resetLimit()
	temp := func(form string) string {
		t.Helper()
		r := expect(manage(form), 200, "临时密码")
		m := regexp.MustCompile("<code>([^<]+)</code>").FindStringSubmatch(r.body)
		if len(m) != 2 {
			t.Fatal("missing invitation")
		}
		return m[1]
	}
	initial := temp("action=CREATE&username=alice&role=customer")
	expect(manage("action=CREATE&username=alice&role=customer"), 403, "")
	a := expect(login("alice", initial, ""), 200, "设置新密码")
	const change = "&newpassword=" + pass + "&repeat=" + pass
	expect(next(a, change), 303, "")
	expect(next(a, change), 400, "无效")
	expect(login("alice", initial, ""), 400, "无效")
	logged := expect(login("alice", pass, ""), 303, "")
	stale := expect(manage("action=STATUS&username=alice&version=1"), 409, "本次操作未执行")
	if !strings.Contains(stale.body, `name="version" value="2"`) || strings.Contains(stale.body, "<code>") {
		t.Fatal("expected refreshed directory without a password")
	}
	expect(manage("action=STATUS&username=alice&version=2"), 200, "已停用")
	expect(login("alice", pass, ""), 400, "无效")
	tok, e := authn.Parse(strings.Split(logged.token, "=")[1])
	must(e)
	var count int
	must(root.QueryRow(ctx, "SELECT count(*) FROM access_sessions WHERE digest=$1", tok.Digest()).Scan(&count))
	if count != 0 {
		t.Fatal("session survived disable")
	}
	expect(manage("action=STATUS&username=alice&version=3"), 200, "管理")
	_ = temp("action=ROLE&username=alice&version=4&role=platform-reader")
	_ = temp("action=PASSWORD_RESET&username=alice&version=5")
	resetLimit()
	invite := temp("action=MFA_RESET&username=alice&version=6")
	started := expect(login("alice", invite, ""), 200, "data:image/png;base64,")
	readSeed := func(r reply) []byte {
		c := svc.pending[strings.Split(r.token, "=")[1]]
		v, e := svc.box.Open(nil, nil, c.factor, aad(c.user, false))
		must(e)
		return v
	}
	key := readSeed(started)
	pin := code(key, otp.AlgorithmSHA1)
	expect(next(started, change+"&otp="+pin), 303, "")
	again := expect(login("alice", pass, ""), 200, "验证身份")
	expect(next(again, "&otp="+pin), 400, "无效")
	qr := expect(login("viewer", pass, "&bind=on"), 200, "data:image/png;base64,")
	first := code(readSeed(qr), otp.AlgorithmSHA1)
	var wg sync.WaitGroup
	ch := make(chan int, 2)
	for range 2 {
		wg.Go(func() { ch <- next(qr, "&otp="+first).status })
	}
	wg.Wait()
	if (<-ch)+(<-ch) != 703 {
		t.Fatal("binding should commit once")
	}
	expect(login("viewer", pass, ""), 200, "验证身份")
	started = expect(login("buyer", pass, "&bind=on"), 200, "data:image/png;base64,")
	expect(manage("action=STATUS&username=buyer&version=1"), 200, "管理")
	expect(next(started, "&otp="+code(readSeed(started), otp.AlgorithmSHA1)), 400, "无效")
	for range 3 {
		expect(login("dealer", "wrong", ""), 400, "无效")
	}
	expect(login("dealer", pass, ""), 400, "无效")
	_ = temp("action=PASSWORD_RESET&username=dealer&version=1")
	_, e = root.Exec(ctx, "UPDATE seoul_login.accounts SET temporary_until=now()-interval '1 hour' WHERE principal='dealer'")
	must(e)
	expect(login("dealer", pass, ""), 400, "无效")
	resetLimit()
	for i := range 20 {
		expect(login("bad!"+strconv.Itoa(i), pass, ""), 400, "无效")
	}
	expect(login("viewer", pass, ""), 400, "频繁")

	resetLimit()
	expect(login("unknown", pass, ""), 400, "无效")
	expect(login("buyer", pass, "&username=b"), 400, "重复")
	expect(manage("action=BAD&username=buyer&version=2"), 403, "")
	expect(manage("action=ROLE&username=buyer&version=2&role=dealer"), 403, "")
	expect(send(id.Operations, "/access/users", "", "__Host-lpmm-ops=bad", operations), 403, "")
	expect(send(id.Operations, "/access/users", "", "__Host-lpmm-ops="+authn.Issue().Cookie(), operations), 403, "")
	expect(send(id.Platform, "/access", "nonce=bad", "", platform), 400, "无效")
	sql := func(q string) { _, e := root.Exec(ctx, q); must(e) }
	sql("update access_users set profile=profile-'Grants' where principal='finance'")
	expect(manage(""), 403, "")
	sql("update access_users set profile=(select profile from access_revisions where principal='finance' and revision=1)-'Accounts' where principal='finance'")
	expect(manage(""), 403, "")
	sql("update access_users set profile=(select profile from access_revisions where principal='finance' and revision=1) where principal='finance'")
	sql("update access_users set profile=profile-'Role' where principal='observer'")
	expect(send(id.Operations, "/access", "username=observer&password="+pass, "", operations), 403, "")
	sql("update access_users set profile=(select profile from access_revisions where principal='observer' and revision=1) where principal='observer'")
	invite = temp("action=CREATE&username=newdealer&role=dealer")
	expect(login("newdealer", invite, ""), 200, "data:image/png")
	invite = temp("action=CREATE&username=novice&role=customer")
	expect(next(login("novice", invite, ""), "&repeat=bad"), 400, "两次")
	expect(next(login("novice", invite, ""), "&newpassword=short&repeat=short"), 400, "12")
	expect(next(login("novice", invite, "&bind=on"), change+"&otp=a"), 400, "无效")
	resetLimit()
	expect(next(login("novice", invite, ""), change), 303, "")
	r := expect(send(id.Operations, "/access", "username=observer&password="+pass+"&bind=on", "", operations), 200, "验证身份")
	rebind := expect(send(id.Operations, "/access", "nonce="+r.nonce+"&otp="+code(seed, otp.AlgorithmSHA256), r.token, operations), 200, "data:image/png")
	readSeedCopy := readSeed(rebind)
	expect(send(id.Operations, "/access", "nonce="+rebind.nonce+"&otp="+code(readSeed(rebind), otp.AlgorithmSHA1), rebind.token, operations), 303, "")
	expect(login("viewer", pass, "&otp=no"), 400, "无效")
	expect(next(login("viewer", pass, ""), "&otp=no"), 400, "无效")
	sql("update access_users set failures=2,locked=false where principal='viewer'")
	inject := func(n int, run func() reply) {
		t.Helper()
		for i := 1; i <= n; i++ {
			f := &faultPool{pool: pool, left: i}
			svc.pool = f
			result := run()
			svc.pool = pool
			if f.left > 0 || result.status != 403 || result.token != "" || strings.Contains(result.body, "<code>") {
				t.Fatalf("fault %d of %d returned %d, remaining %d", i, n, result.status, f.left)
			}
		}
	}
	inject(8, func() reply { return login("novice", pass, "") })
	inject(7, func() reply { return login("viewer", "wrong", "") })
	inject(9, func() reply { return manage("action=CREATE&username=bob&role=dealer") })
	inject(12, func() reply { return manage("") })
	inject(8, func() reply { return manage("action=PASSWORD_RESET&username=novice&version=2") })
	resetLimit()
	sql("update access_users set encrypted_factor=decode(repeat('00',60),'hex') where principal='viewer'")
	expect(login("viewer", pass, "&otp=111111"), 403, "")
	resetLimit()
	vault := svc.vault
	svc.vault = busyVault{}
	expect(manage("action=CREATE&username=newuser&role=customer"), 403, "")
	svc.vault = vault
	// Explicitly corrupt an in-memory challenge. No user action may produce an empty binding.
	form := login("novice", pass, "&bind=on")
	flow := strings.Split(form.token, "=")[1]
	wrong := svc.pending[flow]
	wrong.factor = nil
	svc.pending[flow] = wrong
	expect(next(form, ""), 403, "")
	failAt := func(n int, r reply, extra string) {
		t.Helper()
		svc.pool = &faultPool{pool: pool, left: n}
		expect(next(r, extra), 403, "")
		svc.pool = pool
	}
	failAt(3, login("novice", pass, "&bind=on"), "")
	failAt(4, login("novice", pass, "&bind=on"), "&otp=invalid")
	form = login("novice", pass, "&bind=on")
	failAt(6, form, "&otp="+code(readSeed(form), otp.AlgorithmSHA1))
	sql("UPDATE access_users SET last_step=0 WHERE principal='observer'")
	r = expect(send(id.Operations, "/access", "username=observer&password="+pass, "", operations), 200, "验证身份")
	logged = expect(send(id.Operations, "/access", "nonce="+r.nonce+"&otp="+code(readSeedCopy, otp.AlgorithmSHA1), r.token, operations), 303, "")
	expect(send(id.Operations, "/access/users", "", logged.token, operations), 403, "")
	// Negative fixture in the disposable test cluster only: unsupported policy must fail closed.
	sql("ALTER TABLE seoul_login.accounts DROP CONSTRAINT accounts_mode_check; UPDATE seoul_login.accounts SET mode='unknown' WHERE principal='novice'")
	expect(login("novice", pass, ""), 403, "")
	resetLimit()
	svc.passwordOnly = true
	for _, f := range []struct {
		site         id.Surface
		origin, name string
	}{{id.Platform, platform, "viewer"}, {id.Operations, opsPublic, "finance"}, {id.Operations, opsPublic, "observer"}} {
		html := expect(send(f.site, "/access", "", "", f.origin), 200, "登录")
		if strings.Contains(html.body, "name=\"bind\"") || strings.Contains(html.body, "name=\"otp\"") {
			t.Fatal("password only should not request an authenticator")
		}
		expect(send(f.site, "/access", "username="+f.name+"&password="+pass, "", f.origin), 303, "")
	}
	expect(send(id.Platform, "/access", "", "", opsPublic), 404, "")
	expect(send(id.Operations, "/access", "username=buyer&password="+pass, "", opsPublic), 400, "无效")
	expect(send(id.Operations, "/access", "username=finance&password=wrong", "", opsPublic), 400, "无效")
	expect(login("finance", pass, ""), 400, "无效")
	expect(manage("action=MFA_RESET&username=alice&version=8"), 403, "")
	adminPage := expect(send(id.Operations, "/access/users", "", admin.token, opsPublic), 200, "创建用户")
	if strings.Contains(adminPage.body, "MFA_RESET") {
		t.Fatal("unexpected reset")
	}
	invite = temp("action=CREATE&username=trader2&role=dealer")
	firstPage := expect(login("trader2", invite, "&bind=on"), 200, "设置新密码")
	if strings.Contains(firstPage.body, "data:image/png") {
		t.Fatal("binding active")
	}
	expect(next(firstPage, change), 303, "")
	expect(login("trader2", pass, ""), 303, "")
	expect(manage("action=STATUS&username=trader2&version=2"), 200, "已停用")
	expect(login("trader2", pass, ""), 400, "无效")
	svc.passwordOnly = false
	more(t, svc)
}
