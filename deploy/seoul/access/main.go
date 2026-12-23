// Command access runs only in the Seoul simulator. The two listeners are
// distinct Unix sockets. Neither Host nor form data can select a trust zone.
package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"image/png"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/adapters/password"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/argon2"
)

const org = "issuer"
const platform = "https://octo-test.example.test"
const opsPublic = "https://octo-ops.example.test"
const operations = "https://ops.localhost:15174"

var denied = errors.New("invalid request")

//go:embed page.html
var source string
var page = template.Must(template.New("access").Parse(source))

type service struct {
	passwordOnly bool
	pool         interface {
		Begin(context.Context) (pgx.Tx, error)
	}
	vault interface {
		Enroll(string, string, string, []byte) (id.Credential, error)
	}
	box     cipher.AEAD
	slots   chan struct{}
	mu      sync.Mutex
	pending map[string]challenge
}
type challenge struct {
	user, nonce            string
	site                   id.Surface
	revision               int64
	until                  time.Time
	factor                 []byte
	change, verify, rotate bool
}
type user struct {
	Name, Role, Mode                    string
	Revision, Last                      int64
	Enabled, Locked, Temporary, Expired bool
	profile                             id.Profile
	cred                                id.Credential
}
type screen struct {
	PasswordOnly                          bool
	Mode, Error, Name, Token, Nonce, Pass string
	Ops, Change                           bool
	QR                                    template.URL
	Users                                 []user
}
type request struct {
	*service
	context.Context
	pgx.Tx
	q            *db.Queries
	form         *http.Request
	site         id.Surface
	addr, cookie string
	screen
	session, flow string
}

func newService(pool *pgxpool.Pool, key []byte) *service {
	vault, err := password.New(key, 4)
	must(err)
	block, err := aes.NewCipher(key)
	must(err)
	box, err := cipher.NewGCMWithRandomNonce(block)
	must(err)
	return &service{pool: pool, vault: vault, box: box, slots: make(chan struct{}, 4), pending: map[string]challenge{}}
}
func must(err error) {
	if err != nil {
		panic(err)
	}
}

var runtime = struct {
	key, dsn, dir string
	listen        func(string, string) (net.Listener, error)
}{
	"/etc/octo-login/auth", "host=/srv/lpmm port=59871 database=postgres user=octologin sslmode=disable pool_max_conns=8 statement_timeout=3500 lock_timeout=1800", "/run/octo-login", net.Listen,
}

func main() {
	key, err := os.ReadFile(runtime.key)
	must(err)
	pool, err := pgxpool.New(context.Background(), runtime.dsn)
	must(err)
	defer pool.Close()
	must(pool.Ping(context.Background()))
	s := newService(pool, key)
	s.passwordOnly = os.Getenv("OCTOPORT_SEOUL_LOGIN") == "simulation-password-only"
	clear(key)
	failures := make(chan error, 2)
	for _, site := range []id.Surface{id.Platform, id.Operations} {
		name := runtime.dir + "/" + string(site) + ".sock"
		_ = os.Remove(name)
		l, e := runtime.listen("unix", name)
		must(e)
		defer l.Close()
		must(os.Chmod(name, 0660))
		srv := &http.Server{Handler: s.handler(site), ReadTimeout: 6 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
		go func() { failures <- srv.Serve(l) }()
	}
	must(<-failures)
}
func (s *service) handler(site id.Surface) http.HandlerFunc {
	origin := platform
	if site == id.Operations {
		origin = operations
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		expectedOrigin := origin
		if site == id.Operations && "https://"+r.Host == opsPublic {
			expectedOrigin = opsPublic
		}
		addr, e := netip.ParseAddr(r.Header.Get("X-Octo-IP"))
		admin := r.URL.Path == "/access/users" && site == id.Operations
		if e != nil || "https://"+r.Host != expectedOrigin || r.URL.RawQuery != "" || (r.URL.Path != "/access" && !admin) {
			http.NotFound(w, r)
			return
		}
		if r.Method == "POST" {
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != expectedOrigin || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.ParseForm() != nil {
				http.Error(w, "请从本站重新登录", 403)
				return
			}
			for _, v := range r.PostForm {
				if len(v) != 1 {
					http.Error(w, "重复字段", 400)
					return
				}
			}
		} else if r.Method != "GET" {
			http.Error(w, "", 405)
			return
		}
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
		default:
			http.Error(w, "请稍后重试", 429)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 7*time.Second)
		defer cancel()
		x := &request{service: s, Context: ctx, site: site, addr: addr.Unmap().String(), cookie: "__Host-lpmm-" + string(site), form: r, screen: screen{PasswordOnly: s.passwordOnly, Mode: "login", Ops: site == id.Operations}}
		err := pgx.BeginFunc(ctx, s.pool, func(t pgx.Tx) error {
			x.Tx = t
			x.q = db.New(t)
			if admin {
				return x.manage()
			}
			if r.Method == "GET" {
				return nil
			}
			if err := x.budget(); err != nil {
				return err
			}
			if x.Error != "" {
				return nil
			}
			if r.PostForm.Has("nonce") {
				return x.finish()
			}
			return x.login()
		})
		if err != nil {
			if !errors.Is(err, denied) {
				log.Printf("access transaction failed (%T)", err)
			}
			http.Error(w, "请求未完成，请刷新后重新登录或联系管理员。", 403)
			return
		}
		cookie := func(name, value string, ttl int) {
			http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: ttl})
		}
		if x.session != "" {
			cookie(x.cookie, x.session, 0)
			cookie(x.cookie+"-setup", "", -1)
			http.Redirect(w, r, "/app", 303)
			return
		}
		if x.flow != "" {
			cookie(x.cookie+"-setup", x.flow, 300)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if admin && x.Error != "" {
			w.WriteHeader(http.StatusConflict)
		} else if x.Error != "" {
			w.WriteHeader(400)
		}
		if page.Execute(w, x.screen) != nil {
			log.Print("render failed")
		}
	}
}
func (x *request) budget() error {
	now, err := x.q.IdentityTime(x.Context)
	if err != nil {
		return err
	}
	_, err = x.q.TryBudget(x.Context, db.TryBudgetParams{EntityID: org, Bucket: "LOGIN", Subject: x.addr, WindowNo: now / 60000, Capacity: 20})
	if errors.Is(err, pgx.ErrNoRows) {
		x.Error = "登录过于频繁，请稍后再试。"
		return x.audit("", "LOGIN", "LIMITED", "", 0)
	}
	return err
}
func (x *request) audit(actor, action, result, target string, rev int64) error {
	return x.q.AuditAccess(x.Context, db.AuditAccessParams{EntityID: org, Principal: actor, Action: action, Outcome: result, Target: target, Revision: rev, RequestID: rand.Text(), Site: string(x.site), Peer: x.addr})
}
func (x *request) load(name string) (u user, err error) {
	var raw []byte
	err = x.QueryRow(x.Context, `SELECT u.principal,profile,revision,salt,password_hash,encrypted_factor,enabled,locked,last_step,mode,temporary_until IS NOT NULL,coalesce(temporary_until<=clock_timestamp(),false)
 FROM access_users u JOIN seoul_login.accounts a USING(entity_id,principal)
 WHERE u.entity_id='issuer' AND u.principal=$1 FOR UPDATE OF u,a`, name).Scan(&u.Name, &raw, &u.Revision, &u.cred.Salt, &u.cred.Hash, &u.cred.Box, &u.Enabled, &u.Locked, &u.Last, &u.Mode, &u.Temporary, &u.Expired)
	if err == nil && (json.Unmarshal(raw, &u.profile) != nil || !u.profile.Valid() || u.profile.Organization != org || u.profile.Principal != name) {
		err = denied
	}
	u.Role = string(u.profile.Role)
	return
}
func (x *request) reject(u user, count bool) error {
	x.Error = "登录信息无效或已过期。请核对账号、密码和登录入口。"
	outcome := "FAILED"
	if count {
		locked, e := x.q.LoginFailure(x.Context, db.LoginFailureParams{EntityID: org, Principal: u.Name, Threshold: 3})
		if e != nil {
			return e
		}
		if locked {
			outcome = "LOCKED"
			if e = x.drop(u.Name); e != nil {
				return e
			}
		}
	}
	return x.audit(u.Name, "LOGIN", outcome, "", u.Revision)
}
func (x *request) drop(name string) error {
	return x.q.DropPrincipalSessions(x.Context, db.DropPrincipalSessionsParams{EntityID: org, Principal: name})
}
func customer(r id.Role) bool { return r == id.Customer || r == id.CustomerReader }
func secret32() []byte        { b := make([]byte, 32); rand.Read(b); return b }
func matches(pass string, c id.Credential) bool {
	valid := c.Valid()
	if !valid {
		c.Salt = make([]byte, 16)
	}
	h := argon2.IDKey([]byte(pass), c.Salt, 2, 19*1024, 1, 32)
	defer clear(h)
	return subtle.ConstantTimeCompare(h, c.Hash) == 1 && valid
}
func (x *request) login() error {
	v := x.form.PostForm
	name := strings.TrimSpace(v.Get("username"))
	pass := v.Get("password")
	if !id.ValidID(name) || len(pass) > 256 || pass == "" || !utf8.ValidString(pass) {
		return x.reject(user{}, false)
	}
	// Compute Argon2 before taking user locks, then recheck revision and status.
	c, err := x.q.LoginSecret(x.Context, db.LoginSecretParams{EntityID: org, Principal: name})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	correct := matches(pass, id.Credential{Salt: c.Salt, Hash: c.PasswordHash, Box: c.EncryptedFactor})
	u, err := x.load(name)
	if errors.Is(err, pgx.ErrNoRows) {
		return x.reject(user{Name: name}, false)
	}
	if err != nil {
		return err
	}
	if !u.Enabled || u.Locked || u.Expired || u.profile.Surface() != x.site || c.Revision != u.Revision {
		return x.reject(u, false)
	}
	if !correct {
		return x.reject(u, true)
	}
	// Explicit opt-in for this deployment only. Keep role, lockout and
	// one-time password rotation checks, and preserve previously enrolled factors.
	if x.passwordOnly {
		if u.Temporary {
			return x.start(u, false)
		}
		return x.issue(u)
	}
	bind := v.Has("bind") || u.Mode == "required" || (u.Mode == "optional" && !customer(u.profile.Role))
	if u.Mode == "legacy" || u.Mode == "bound" {
		if v.Get("otp") == "" {
			x.Mode = "verify"
			return x.start(u, false)
		}
		ok, e := x.consume(&u, v.Get("otp"))
		if e != nil || !ok {
			return e
		}
	} else if u.Mode != "optional" && u.Mode != "required" {
		return denied
	}
	if bind || u.Temporary {
		return x.start(u, bind)
	}
	return x.issue(u)
}
func aad(name string, legacy bool) []byte {
	if legacy {
		return []byte("lpmm/totp/1|issuer|" + name)
	}
	return []byte("seoul/test/enrollment/1|issuer|" + name)
}
func (x *request) consume(u *user, code string) (bool, error) {
	legacy := u.Mode == "legacy"
	raw, err := x.box.Open(nil, nil, u.cred.Box, aad(u.Name, legacy))
	if err != nil {
		return false, denied
	}
	defer clear(raw)
	algo := otp.AlgorithmSHA1
	if legacy {
		algo = otp.AlgorithmSHA256
	}
	key := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	now, err := x.q.IdentityTime(x.Context)
	if err != nil {
		return false, err
	}
	for step := now / 30000; step >= now/30000-1 && step > u.Last; step-- {
		ok, e := totp.ValidateCustom(code, key, time.Unix(step*30, 0), totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: algo})
		if e == nil && ok {
			u.Last = step
			return true, x.q.ConfirmFactor(x.Context, db.ConfirmFactorParams{EntityID: org, Principal: u.Name, LastStep: step})
		}
	}
	return false, x.reject(*u, true)
}

var makeOTP = totp.Generate
var writePNG = png.Encode

func (x *request) start(u user, bind bool) error {
	c := challenge{verify: x.Mode == "verify", rotate: x.form.PostForm.Has("bind"), user: u.Name, site: x.site, revision: u.Revision, until: time.Now().Add(5 * time.Minute), nonce: rand.Text(), change: u.Temporary}
	x.Name = u.Name
	if x.Mode != "verify" {
		x.Mode = "setup"
		x.Change = u.Temporary
		if bind {
			seed := secret32()
			defer clear(seed)
			key, e := makeOTP(totp.GenerateOpts{Issuer: "Octoport Test", AccountName: string(x.site) + "-" + u.Name, Secret: seed, Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
			if e != nil {
				return e
			}
			img, e := key.Image(256, 256)
			if e != nil {
				return e
			}
			var b bytes.Buffer
			if e = writePNG(&b, img); e != nil {
				return e
			}
			x.QR = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes()))
			c.factor = x.box.Seal(nil, nil, seed, aad(u.Name, false))
		}
	}
	x.Nonce = c.nonce
	x.flow = rand.Text()
	x.mu.Lock()
	defer x.mu.Unlock()
	for k, p := range x.pending {
		if !time.Now().Before(p.until) {
			delete(x.pending, k)
		}
	}
	if len(x.pending) >= 512 {
		return denied
	}
	x.pending[x.flow] = c
	return x.audit(u.Name, "CHALLENGE", "ADMITTED", "", u.Revision)
}
func (x *request) finish() error {
	keys := x.form.CookiesNamed(x.cookie + "-setup")
	if len(keys) != 1 {
		return x.reject(user{}, false)
	}
	v := x.form.PostForm
	x.mu.Lock()
	c, ok := x.pending[keys[0].Value]
	ok = ok && c.nonce == v.Get("nonce") && c.site == x.site && time.Now().Before(c.until)
	if ok {
		delete(x.pending, keys[0].Value)
	}
	x.mu.Unlock()
	if !ok {
		return x.reject(user{}, false)
	}
	u, e := x.load(c.user)
	if e != nil {
		return e
	}
	if u.Revision != c.revision || u.Expired || !u.Enabled || u.Locked || u.profile.Surface() != x.site {
		return x.reject(u, false)
	}
	if c.verify {
		// A separate OTP prompt never completes a password rotation by itself.
		ok, e = x.consume(&u, v.Get("otp"))
		if !ok || e != nil {
			return e
		}
		if u.Temporary || c.rotate {
			x.Mode = "setup"
			return x.start(u, c.rotate)
		}
		return x.issue(u)
	}
	if c.change {
		pass := v.Get("newpassword")
		if pass != v.Get("repeat") || matches(pass, u.cred) {
			x.Error = "请重新登录并两次输入相同的新密码，不能沿用初始密码。"
			return nil
		}
		cred, err := x.vault.Enroll(org, u.Name, pass, secret32())
		if err != nil {
			x.Error = "请重新登录，新密码至少 12 个字符，最多 256 字节。"
			return nil
		}
		u.cred.Hash = cred.Hash
		u.cred.Salt = cred.Salt
	}
	if len(c.factor) > 0 {
		u.Mode = "bound"
		u.cred.Box = c.factor
		// The new secret has its own counter. The confirming code is consumed in
		// this same transaction and all outstanding old challenges lose their revision.
		u.Last = 0
		ok, e = x.consume(&u, v.Get("otp"))
		if !ok || e != nil {
			return e
		}
	}
	if !c.change && len(c.factor) == 0 {
		return denied
	}
	u.Temporary = false
	if e = x.save(&u, u.Name, "ACTIVATE"); e != nil {
		return e
	}
	return x.issue(u)
}
func (x *request) issue(u user) error {
	if u.Temporary || (!x.passwordOnly && u.Mode != "bound" && u.Mode != "legacy" && !(u.Mode == "optional" && customer(u.profile.Role))) {
		return denied
	}
	if e := x.q.ConfirmFactor(x.Context, db.ConfirmFactorParams{EntityID: org, Principal: u.Name, LastStep: u.Last}); e != nil {
		return e
	}
	ms, e := x.q.IdentityTime(x.Context)
	if e != nil {
		return e
	}
	t := authn.Issue()
	e = x.q.CreateSession(x.Context, db.CreateSessionParams{Digest: t.Digest(), EntityID: org, Principal: u.Name, Revision: u.Revision, Site: string(x.site), IdleUntil: ms + 600000, Deadline: ms + 3600000})
	if e != nil {
		return e
	}
	x.session = t.Cookie()
	return x.audit(u.Name, "LOGIN", "OK", "", u.Revision)
}
func (x *request) save(u *user, actor, action string) error {
	if !u.profile.Valid() || !u.cred.Valid() || u.profile.Principal != u.Name || u.profile.Organization != org {
		return denied
	}
	// Profile contains only JSON scalars and slices.
	raw, _ := json.Marshal(u.profile)
	var err error
	if u.Revision == 0 {
		u.Revision, err = x.q.CreateIdentity(x.Context, db.CreateIdentityParams{EntityID: org, Principal: u.Name, Profile: raw, Salt: u.cred.Salt, PasswordHash: u.cred.Hash, EncryptedFactor: u.cred.Box, Enabled: u.Enabled})
	} else {
		err = x.QueryRow(x.Context, `UPDATE access_users SET salt=$2,password_hash=$3,encrypted_factor=$4,profile=$5,enabled=$6,revision=revision+1,locked=$7,failures=CASE WHEN $8 THEN 0 ELSE failures END
 WHERE entity_id='issuer' AND principal=$1 AND revision=$9 RETURNING revision`, u.Name, u.cred.Salt, u.cred.Hash, u.cred.Box, raw, u.Enabled, u.Locked, action == "PASSWORD_RESET" || action == "MFA_RESET" || action == "ROLE", u.Revision).Scan(&u.Revision)
	}
	if err != nil {
		return err
	}
	if err = x.drop(u.Name); err != nil {
		return err
	}
	if err = x.q.SaveIdentityHistory(x.Context, db.SaveIdentityHistoryParams{EntityID: org, Principal: u.Name, Revision: u.Revision, Actor: actor, Profile: raw, Enabled: u.Enabled}); err != nil {
		return err
	}
	_, err = x.Exec(x.Context, `INSERT INTO seoul_login.accounts(entity_id,principal,mode,temporary_until) VALUES('issuer',$1,$2,CASE WHEN $3 THEN clock_timestamp()+interval '24 hours' END)
 ON CONFLICT(entity_id,principal) DO UPDATE SET mode=excluded.mode,temporary_until=CASE WHEN $4 THEN seoul_login.accounts.temporary_until ELSE excluded.temporary_until END`, u.Name, u.Mode, u.Temporary, action == "STATUS")
	if err != nil {
		return err
	}
	return x.audit(actor, action, "OK", u.Name, u.Revision)
}

// Only the existing, fully scoped Ops administrator can manage invitations.
// Test identities cannot inherit the administrator's grants.
func (x *request) manage() error {
	cookies := x.form.CookiesNamed(x.cookie)
	if len(cookies) != 1 {
		return denied
	}
	t, err := authn.Parse(cookies[0].Value)
	if err != nil {
		return denied
	}
	row, err := x.q.ReadSession(x.Context, db.ReadSessionParams{EntityID: org, Site: string(id.Operations), Digest: t.Digest()})
	var p id.Profile
	if err != nil || row.AtMs >= min(row.IdleUntil, row.Deadline) || json.Unmarshal(row.Profile, &p) != nil || p.Principal != "finance" || row.Principal != p.Principal || p.Organization != org || !p.Valid() || p.Role != id.Operator {
		return denied
	}
	for _, g := range []string{"OPS_CONTEXT", "STAFF_ADMIN", "USER_ADMIN", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"} {
		if !slices.Contains(p.Grants, g) {
			return denied
		}
	}
	if _, err = p.Authorize(id.Operations, id.Access{Action: id.UserAdmin, Account: "client"}); err != nil {
		return denied
	}
	x.Mode = "users"
	x.Token = t.CSRF()
	if x.form.Method == "POST" {
		if !t.Matches(x.form.PostForm.Get("csrf")) {
			return denied
		}
		if err = x.edit(row.Principal); err != nil {
			return err
		}
	}
	rows, err := x.Query(x.Context, `SELECT principal,profile->>'Role',revision,enabled,locked,mode,temporary_until IS NOT NULL,coalesce(temporary_until<=clock_timestamp(),false)
 FROM access_users JOIN seoul_login.accounts USING(entity_id,principal)
 WHERE entity_id='issuer' AND principal<>$1 ORDER BY principal`, row.Principal)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var u user
		if err = rows.Scan(&u.Name, &u.Role, &u.Revision, &u.Enabled, &u.Locked, &u.Mode, &u.Temporary, &u.Expired); err != nil {
			return err
		}
		x.Users = append(x.Users, u)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	now, e := x.q.IdentityTime(x.Context)
	if e != nil || now >= min(row.IdleUntil, row.Deadline) {
		return denied
	}
	return x.audit(row.Principal, "ACCOUNT_DIRECTORY", "OK", "", row.Revision)
}
func profile(name string, r id.Role) id.Profile {
	p := id.Profile{Principal: name, Role: r, Organization: org}
	client := id.Account{ID: "client", Name: "演示客户"}
	switch r {
	case id.Customer, id.CustomerReader:
		p.Account = "client"
		p.Accounts = []id.Account{client}
	case id.Trader:
		p.Accounts = []id.Account{client, {ID: "internal", Name: "演示内部账户", Internal: true}}
		p.Grants = []string{"RISK_READ"}
	case id.OpsReader:
		p.Grants = []string{"OPS_CONTEXT", "HEALTH_READ", "CONFIG_READ", "RISK_READ"}
	default:
		return id.Profile{}
	}
	return p
}
func (x *request) edit(actor string) error {
	v := x.form.PostForm
	action := v.Get("action")
	name := strings.TrimSpace(v.Get("username"))
	if !id.ValidID(name) || name == actor || (x.passwordOnly && action == "MFA_RESET") {
		return denied
	}
	var u user
	if action == "CREATE" {
		p := profile(name, id.Role(v.Get("role")))
		if !p.Valid() {
			return denied
		}
		u = user{Name: name, Enabled: true, profile: p}
	} else {
		var err error
		u, err = x.load(name)
		if err != nil || u.profile.Role == id.Operator {
			return denied
		}
		if strconv.FormatInt(u.Revision, 10) != v.Get("version") {
			x.Error = "账号 " + name + " 的资料已更新，本次操作未执行。请核对下方最新状态后再操作。"
			return nil
		}
		switch action {
		case "STATUS":
			u.Enabled = !u.Enabled
			return x.save(&u, actor, action)
		case "ROLE":
			role := id.Role(v.Get("role"))
			if !customer(u.profile.Role) || !customer(role) || role == u.profile.Role || u.profile.Account != "client" {
				return denied
			}
			u.profile.Role = role
		case "PASSWORD_RESET", "MFA_RESET":
		default:
			return denied
		}
	}
	x.Name = name
	x.Pass = rand.Text()
	cred, err := x.vault.Enroll(org, name, x.Pass, secret32())
	if err != nil {
		return err
	}
	u.cred.Hash = cred.Hash
	u.cred.Salt = cred.Salt
	if action == "CREATE" || action == "MFA_RESET" {
		u.cred.Box = cred.Box
		u.Mode = "required"
		if action == "CREATE" && customer(u.profile.Role) {
			u.Mode = "optional"
		}
	}
	u.Locked = false
	u.Temporary = true
	return x.save(&u, actor, action)
}
