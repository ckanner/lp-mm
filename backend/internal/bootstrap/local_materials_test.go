package bootstrap

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func (s *seedTrace) VerifyMovement(_ context.Context, v mv.Verification) (postgres.Result, error) {
	if _, e := v.Seal(); e != nil {
		return postgres.Result{}, e
	}
	return postgres.Result{}, s.step(v.Kind)
}

func textJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	checkLocal(t, err)
	return string(data)
}

func samplePair(ms int64) movementPair {
	return movementPair{Party: "client", External: "alpha-demo", Version: "1", Source: "user-credit",
		Recipient: "wallet", RecipientVersion: "1", Received: "3503.5", Delivered: "-0.05",
		IncomingRef: strings.Repeat("a", 64), OutgoingRef: strings.Repeat("b", 64), AtMS: ms}
}

func exampleNote(t *testing.T) ([]byte, materialNote, time.Time) {
	t.Helper()
	at := time.Date(2026, 12, 12, 1, 2, 3, 456000000, time.UTC)
	key := bytes.Repeat([]byte{0x31}, 32)
	return key, materialNote{Run: fmt.Sprintf("%x", sha256.Sum256(key)), Sequence: 1, Entity: "issuer",
		Purpose: "SETTLEMENT_PAIR", IssuedMS: at.UnixMilli(), Document: textJSON(t, samplePair(at.UnixMilli()))}, at
}

func sealFrame(key []byte, body string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = io.WriteString(mac, "lpmm/local/v1\n"+body)
	return fmt.Sprintf("%x %s", mac.Sum(nil), body)
}

// No listener or network address. The receiving descriptor is consumed by openPeer.
func materialSocket(t *testing.T, kind int, run string) (string, *os.File) {
	t.Helper()
	fds, e := syscall.Socketpair(syscall.AF_UNIX, kind, 0)
	checkLocal(t, e)
	remote := os.NewFile(uintptr(fds[1]), "synthetic-source")
	t.Cleanup(func() { _ = remote.Close() })
	return fmt.Sprintf("%d:%s", fds[0], run), remote
}

func TestMaterialAssembly(t *testing.T) {
	key, n, _ := exampleNote(t)
	before := localMaterials
	t.Cleanup(func() { localMaterials = before })
	for _, tc := range []string{"malformed", "wrong-peer", "valid"} {
		root := t.TempDir()
		localMaterials = "not-a-binding"
		if tc != "malformed" {
			binding, source := materialSocket(t, syscall.SOCK_STREAM, n.Run)
			localMaterials = binding
			frame := bytes.Clone(key)
			if tc == "wrong-peer" {
				frame[3] ^= 1
			}
			_, e := source.Write(frame)
			checkLocal(t, e)
		}
		// Fail before any real persistence or site startup.
		db := &fakeDatabase{start: errStep}
		err := startSites(t.Context(), localSetup{root: root}, localCluster{trading: db})
		_, fileErr := os.Stat(filepath.Join(root, "users.json"))
		if tc == "valid" {
			if !errors.Is(err, errStep) || fileErr != nil {
				t.Fatalf("valid commitment did not reach isolated seed: %v", err)
			}
		} else if !errors.Is(err, errIsolation) || !errors.Is(fileErr, os.ErrNotExist) {
			t.Fatalf("%s accepted before sender validation", tc)
		}
	}
}

type scriptedMaterial struct {
	net.Conn
	in                    *bytes.Reader
	out                   bytes.Buffer
	deadlineErr, writeErr bool
	until                 time.Time
}

func (s *scriptedMaterial) Read(p []byte) (int, error) { return s.in.Read(p) }
func (s *scriptedMaterial) Write(p []byte) (int, error) {
	if s.writeErr {
		return 0, errStep
	}
	return s.out.Write(p)
}
func (s *scriptedMaterial) SetDeadline(when time.Time) error {
	s.until = when
	if s.deadlineErr {
		return errStep
	}
	return nil
}
func (*scriptedMaterial) Close() error { return nil }

func TestMaterialFraming(t *testing.T) {
	key, n, now := exampleNote(t)
	line := sealFrame(key, textJSON(t, n))
	for _, ending := range []string{"", "\r\n", "\n"} {
		c := &scriptedMaterial{in: bytes.NewReader(append(bytes.Clone(key), line+ending...))}
		p := &materialPeer{Conn: c, run: n.Run}
		checkLocal(t, p.authenticate(t.Context()))
		defer p.release()
		applied := 0
		err := p.serve(t.Context(), func(context.Context, materialNote) (string, error) { applied++; return "RECORDED", nil }, func() time.Time { return now })
		if !errors.Is(err, errIsolation) || (applied == 1) != (ending == "\n") {
			t.Fatal("only LF-terminated statements can be imported")
		}
	}
}

func TestMaterialBinding(t *testing.T) {
	key, n, _ := exampleNote(t)
	binding, peer := materialSocket(t, syscall.SOCK_STREAM, n.Run)
	fd, _, _ := strings.Cut(binding, ":")
	// Invalid text must fail before the descriptor is consumed.
	for _, s := range []string{
		"no-fd", "bad:" + n.Run, "0:" + n.Run, "2:" + n.Run, "65536:" + n.Run,
		"0" + binding, "+" + binding, binding + "0", binding[:len(binding)-1], fd + ":" + strings.ToUpper(n.Run),
		fd + ":" + strings.Repeat("z", 64),
	} {
		if c, err := openPeer(s); !errors.Is(err, errIsolation) || c != nil {
			t.Fatal("invalid run binding")
		}
	}
	p, err := openPeer(binding)
	checkLocal(t, err)
	_, err = peer.Write(key)
	checkLocal(t, err)
	checkLocal(t, p.authenticate(t.Context()))
	keep := p.key
	if !bytes.Equal(keep, key) {
		t.Fatal("handshake")
	}
	p.release()
	if p.key != nil || !bytes.Equal(keep, make([]byte, 32)) {
		t.Fatal("material retained after shutdown")
	}
	datagram, _ := materialSocket(t, syscall.SOCK_DGRAM, n.Run)
	if c, err := openPeer(datagram); !errors.Is(err, errIsolation) || c != nil {
		t.Fatal("datagram bypassed stream framing")
	}
	f, err := os.Open(os.DevNull)
	checkLocal(t, err)
	defer func() { _ = f.Close() }()
	copyFD, err := syscall.Dup(int(f.Fd()))
	checkLocal(t, err)
	if c, err := openPeer(fmt.Sprintf("%d:%s", copyFD, n.Run)); !errors.Is(err, errIsolation) || c != nil {
		t.Fatal("not a socket")
	}
}

func TestMaterialAuthentication(t *testing.T) {
	key, n, _ := exampleNote(t)
	for _, tc := range []string{"deadline", "short", "wrong", "cancel", "valid"} {
		users, want := profiles(), profiles()
		x := localExample(t)
		c := &scriptedMaterial{in: bytes.NewReader(key), deadlineErr: tc == "deadline"}
		if tc == "short" {
			c.in = bytes.NewReader(key[:31])
		}
		if tc == "wrong" {
			c.in = bytes.NewReader(make([]byte, 32))
		}
		x.peer = &materialPeer{Conn: c, run: n.Run}
		ctx, cancel := context.WithCancel(t.Context())
		if tc == "cancel" {
			cancel()
		}
		started := time.Now()
		err := x.materialSetup(ctx, users)
		ended := time.Now()
		cancel()
		x.peer.release()
		if c.until.Before(started.Add(4*time.Minute)) || c.until.After(ended.Add(4*time.Minute)) {
			t.Fatal("material lifetime")
		}
		if tc != "valid" {
			if !errors.Is(err, errIsolation) || !reflect.DeepEqual(users, want) || len(x.directory) != len(localDirectory("fixture")) {
				t.Fatalf("unauthorized setup: %s", tc)
			}
			continue
		}
		checkLocal(t, err)
		for i, u := range want {
			if u.Role == id.Operator {
				want[i].Grants = append(want[i].Grants, "CASH_REGISTER", "SETTLEMENT_ALLOCATE")
			}
			if !users[i].Valid() || users[i].Principal == statementIssuer {
				t.Fatal("issuer must not have a session")
			}
		}
		if !reflect.DeepEqual(users, want) {
			t.Fatal("unrelated financial authority")
		}
	}
}

func TestMaterialSignature(t *testing.T) {
	key, n, now := exampleNote(t)
	raw := textJSON(t, n)
	signed := sealFrame(key, raw)
	deny := func(label, line string, k []byte, run string, next int64, at time.Time) {
		t.Helper()
		if v, ok := openNote([]byte(line), k, run, next, at); ok || v != (materialNote{}) {
			t.Fatal("invalid envelope accepted", label)
		}
	}
	for _, at := range []time.Time{now, now.Add(30*time.Second - time.Nanosecond)} {
		if v, ok := openNote([]byte(signed), key, n.Run, 1, at); !ok || v != n {
			t.Fatal("rejected current statement")
		}
	}
	deny("no separator", "malformed", key, n.Run, 1, now)
	deny("tag length", signed[1:], key, n.Run, 1, now)
	deny("hex", "xy"+signed[2:], key, n.Run, 1, now)
	deny("wrong signer", signed, make([]byte, 32), n.Run, 1, now)
	deny("key length", sealFrame(key[:31], raw), key[:31], n.Run, 1, now)
	deny("tampered", strings.Replace(signed, "3503.5", "3503.6", 1), key, n.Run, 1, now)
	deny("another run", signed, key, "other-run", 1, now)
	deny("reused sequence", signed, key, n.Run, 2, now)
	deny("expired", signed, key, n.Run, 1, now.Add(30*time.Second))
	deny("not issued", signed, key, n.Run, 1, now.Add(-time.Nanosecond))
	for _, body := range []string{
		"{", " " + raw, raw + " ", strings.Replace(raw, `"issuer"`, `"other"`, 1),
		strings.Replace(raw, `"Sequence":1`, `"Sequence":2`, 1),
		strings.Replace(raw, `"Sequence":1`, `"Sequence":2,"Sequence":1`, 1),
		strings.Replace(raw, `"Sequence":1`, `"sequence":1`, 1),
		strings.Replace(raw, `"Entity"`, `"Signer":"finance","Entity"`, 1),
	} {
		deny("bad body", sealFrame(key, body), key, n.Run, 1, now)
	}
	n.Sequence = 0
	deny("non-positive sequence", sealFrame(key, textJSON(t, n)), key, n.Run, 0, now)
	n.Sequence, n.IssuedMS = 1, 0
	deny("non-positive issuance", sealFrame(key, textJSON(t, n)), key, n.Run, 1, time.UnixMilli(0))
}

func TestMaterialStream(t *testing.T) {
	key, n, now := exampleNote(t)
	frame := func(sequence int64) string {
		m := n
		m.Sequence = sequence
		return sealFrame(key, textJSON(t, m)) + "\n"
	}
	for _, tc := range []struct {
		name, frames, want string
		calls              int
	}{
		{"sequence", frame(2) + frame(1) + frame(1) + frame(3) + frame(2), "DENIED\nRECORDED\nDENIED\nDENIED\nREPLAY\n", 2},
		{"malformed", "bad\n" + frame(1), "DENIED\nRECORDED\n", 1},
		{"oversized", strings.Repeat("a", 8192) + "\n" + frame(1), "", 0},
		{"attempts", strings.Repeat("x\n", 40) + frame(1), strings.Repeat("DENIED\n", 40), 0},
		{"transaction", frame(1) + frame(2), "", 1},
		{"write", frame(1) + frame(2), "", 1},
		{"stopped", frame(1), "", 0},
		{"shutdown-write", frame(1), "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &scriptedMaterial{in: bytes.NewReader(append(bytes.Clone(key), tc.frames...)), writeErr: tc.name == "write" || tc.name == "shutdown-write"}
			p := &materialPeer{Conn: c, run: n.Run}
			defer p.release()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			checkLocal(t, p.authenticate(ctx))
			if tc.name == "stopped" {
				cancel()
			}
			calls := 0
			err := p.serve(ctx, func(_ context.Context, got materialNote) (string, error) {
				calls++
				if got.Sequence != int64(calls) {
					t.Fatal("sequence gap")
				}
				if tc.name == "transaction" {
					return "RECORDED", errStep
				}
				if tc.name == "shutdown-write" {
					cancel()
				}
				if calls == 2 {
					return "REPLAY", nil
				}
				return "RECORDED", nil
			}, func() time.Time { return now })
			if ctx.Err() == nil && !errors.Is(err, errIsolation) || ctx.Err() != nil && err != nil || calls != tc.calls || c.out.String() != tc.want {
				t.Fatalf("bad protocol state: accepted %d replies %d error %v", calls, c.out.Len(), err)
			}
		})
	}
}

// The fixture deliberately uses different posting keys for the customer and
// the internal account. A generic suspense account must not work here.
type materialSeed struct{ *seedTrace }

func (s *materialSeed) ApplyRegistry(ctx context.Context, op ops.Operator, p registry.Prepared) (registry.Result, error) {
	if p.Action() != "RECIPIENT_MANAGE" {
		if op.Has("BENEFICIARY_READ") || op.Has("RECIPIENT_MANAGE") {
			s.t.Fatal("recipient authority leaked into master data")
		}
		return s.seedTrace.ApplyRegistry(ctx, op, p)
	}
	if !slices.Contains(s.order, "client-client") || !slices.Equal(op.Grants, []string{"REGISTRY_READ", "BENEFICIARY_READ", "RECIPIENT_MANAGE"}) ||
		op.Actor != enrollment || !op.EntityWide() || p.TargetRef() == "" || p.CommandID() != "local-recipient" {
		s.t.Fatal("wallet must be registered by the authorized importer after opening")
	}
	return registry.Result{}, s.step("wallet")
}

func TestMaterialSeed(t *testing.T) {
	key, n, _ := exampleNote(t)
	x := localExample(t)
	x.peer = &materialPeer{Conn: &scriptedMaterial{in: bytes.NewReader(key)}, run: n.Run}
	defer x.peer.release()
	checkLocal(t, x.materialSetup(t.Context(), profiles()))
	r := &materialSeed{&seedTrace{t: t}}
	checkLocal(t, x.seed(t.Context(), r))
	if x.client.Settlement != "posted-client" || x.client.Unallocated != "pending-client" || len(x.directory) != len(localDirectory("fixture"))+3 {
		t.Fatal("wrong customer funding keys or missing directory entries")
	}
	for i, code := range []string{"BITCOIN", "ETHEREUM"} {
		c, ok := x.directory[len(localDirectory("fixture"))+i].Payload().(registry.DictionaryChange)
		if !ok || c.Code != code || c.Kind != "CHANNEL" || c.ChannelType != "CHAIN" {
			t.Fatal("unexpected channel")
		}
	}
	index := slices.Index(r.order, "wallet")
	if index < 0 || !slices.Equal(r.order[index:], []string{"wallet", "authority", "stall-limit", "control"}) {
		t.Fatal("wallet order")
	}
	failed := &materialSeed{&seedTrace{t: t, failAt: index + 1}}
	if err := x.seed(t.Context(), failed); !errors.Is(err, errStep) || !slices.Equal(failed.order, r.order[:index+1]) {
		t.Fatal("failed recipient registration must abort startup")
	}
}

func statementScenario(at time.Time) *localScenario {
	return &localScenario{approval: localApproval(at), client: postgres.ClientAccounts{Settlement: "settlement-1", Unallocated: "unallocated-1"}}
}

func TestMaterialStatement(t *testing.T) {
	_, n, at := exampleNote(t)
	x := statementScenario(at)
	x.approval.Sources[0].Inventory = "actual-venue-key"
	notes, ok := x.pairNotes(n)
	if !ok {
		t.Fatal("rejected signed synthetic pair")
	}
	target, e := registry.TargetProof("issuer", nil, registry.RecipientChange{OwnerKind: "CUSTOMER", Party: "client", Currency: "BTC", Channel: "BITCOIN",
		Network: "BITCOIN", Address: "bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3"})
	checkLocal(t, e)
	want := []mv.Leg{
		{LegID: "in", ExternalID: "alpha-demo", ExternalVersion: "1", LedgerKey: "actual-venue-key", Currency: "USDT", Channel: "ETHEREUM", Network: "ETHEREUM", Source: "user-credit", Reference: strings.Repeat("a", 64), Proof: "payment", Amount: "3503.5"},
		{LegID: "out", ExternalID: "alpha-demo", ExternalVersion: "1", LedgerKey: "actual-venue-key", Currency: "BTC", Channel: "BITCOIN", Network: "BITCOIN", RecipientID: "wallet", RecipientVersion: "1", Reference: strings.Repeat("b", 64), Proof: "delivery", Amount: "-0.05"},
	}
	for i, v := range notes {
		expected := mv.Verification{Entity: "issuer", Verifier: "local-statement", Party: "client", Kind: []string{"RECEIPT", "DELIVERY"}[i], Legs: []mv.Evidence{{Leg: want[i], Counter: "unallocated-1", OccurredAt: "2026-12-12T01:02:03.456Z", TargetRef: []string{"", target}[i]}}}
		if !reflect.DeepEqual(v, expected) {
			t.Fatalf("wrong statement identity, amount or direction at leg %d", i)
		}
		sealed, e := v.Seal()
		checkLocal(t, e)
		if sealed.Legs[0].Leg.Reference == want[i].Reference {
			t.Fatal("unsealed reference")
		}
	}
	// The configured range is half open, in microseconds. Rounding the end
	// down to the last millisecond would reject a still-valid observation.
	x.approval.FromUS = at.UnixMicro()
	x.approval.UntilUS = at.UnixMicro() + 1
	if _, ok := x.pairNotes(n); !ok {
		t.Fatal("valid boundary rejected")
	}
	for _, change := range []func(*localScenario){
		func(x *localScenario) { x.approval.FromUS = at.UnixMicro() + 1 },
		func(x *localScenario) { x.approval.UntilUS = at.UnixMicro() },
		func(x *localScenario) { x.client.Unallocated = "" },
		func(x *localScenario) { x.client.Settlement = "" },
		func(x *localScenario) { x.client.Unallocated = x.client.Settlement },
		func(x *localScenario) { x.approval.Sources = nil },
		func(x *localScenario) { x.approval.Sources[0].Inventory = "" },
		func(x *localScenario) { x.approval.Sources[0].ExternalID = "other" },
	} {
		s := statementScenario(at)
		change(s)
		if _, ok := s.pairNotes(n); ok {
			t.Fatal("unbound or stale funding keys")
		}
	}
}

func TestMaterialStatementRejected(t *testing.T) {
	_, n, at := exampleNote(t)
	// An invalid material must be rejected before the transaction is opened.
	r := &localSites{localScenario: statementScenario(at)}
	deny := func(tc string, v materialNote) {
		t.Helper()
		if _, ok := r.pairNotes(v); ok {
			t.Fatalf("invalid material admitted: %s", tc)
		}
		if response, err := r.acceptMaterial(t.Context(), v); err != nil || response != "DENIED" {
			t.Fatalf("unverified statement: %s", tc)
		}
	}
	wrong := n
	wrong.Entity = "other"
	deny("entity", wrong)
	wrong = n
	wrong.Purpose = "RECON"
	deny("purpose", wrong)
	for _, raw := range []string{"{", n.Document + " ", strings.Replace(n.Document, `"Party"`, `"Currency":"BTC","Party"`, 1), strings.Replace(n.Document, `"Received"`, `"Received":"0","Received"`, 1)} {
		v := n
		v.Document = raw
		deny("schema", v)
	}
	for name, edit := range map[string]func(*movementPair){
		"client":             func(v *movementPair) { v.Party = "internal" },
		"account":            func(v *movementPair) { v.External = "other" },
		"version":            func(v *movementPair) { v.Version = "2" },
		"source":             func(v *movementPair) { v.Source = "finance" },
		"recipient":          func(v *movementPair) { v.Recipient = "other" },
		"recipient revision": func(v *movementPair) { v.RecipientVersion = "2" },
		"direction":          func(v *movementPair) { v.Delivered = "0.05" },
		"value":              func(v *movementPair) { v.Received = "3503.6" },
		"precision":          func(v *movementPair) { v.Received = "3503.50" },
		"outbound reference": func(v *movementPair) { v.OutgoingRef = v.IncomingRef },
		"inbound reference":  func(v *movementPair) { v.IncomingRef = v.OutgoingRef },
		"future":             func(v *movementPair) { v.AtMS++ },
		"zero":               func(v *movementPair) { v.AtMS = 0 },
	} {
		pair := samplePair(n.IssuedMS)
		edit(&pair)
		v := n
		v.Document = textJSON(t, pair)
		deny(name, v)
	}
}

// One change callback models the atomic staging/commit boundary. The tests
// below cover control flow only. Real database rollback is an integration test.
type materialStore struct {
	*seedTrace
	rows         map[string]mv.Verification
	transactions int
	commitErr    error
}

func (s *materialStore) change(ctx context.Context, run func(context.Context, localFacts) error) error {
	s.transactions++
	before := s.rows
	s.rows = maps.Clone(before)
	if err := errors.Join(run(ctx, s), s.commitErr); err != nil {
		s.rows = before
		return err
	}
	return nil
}
func (s *materialStore) VerifyMovement(ctx context.Context, v mv.Verification) (postgres.Result, error) {
	if _, e := s.seedTrace.VerifyMovement(ctx, v); e != nil {
		return postgres.Result{}, e
	}
	if stored, ok := s.rows[v.Kind]; ok {
		if !reflect.DeepEqual(stored, v) {
			return postgres.Result{}, errStep
		}
		return postgres.Result{Replay: true}, nil
	}
	s.rows[v.Kind] = v
	return postgres.Result{}, nil
}

func TestMaterialTransaction(t *testing.T) {
	_, n, at := exampleNote(t)
	s := &materialStore{seedTrace: &seedTrace{t: t}, rows: map[string]mv.Verification{}}
	r := &localSites{localScenario: statementScenario(at), source: s}
	for i, want := range []string{"RECORDED", "REPLAY"} {
		got, err := r.acceptMaterial(t.Context(), n)
		checkLocal(t, err)
		if got != want || len(s.rows) != 2 || s.transactions != i+1 || !slices.Equal(s.order, []string{"RECEIPT", "DELIVERY"}) {
			t.Fatal("pair must commit once or replay together")
		}
		s.order = nil
	}
	for _, tc := range []struct {
		label  string
		failAt int
		prior  string
		commit error
	}{
		{"receive", 1, "", nil}, {"deliver", 2, "", nil}, {"commit", 0, "", errStep},
		{"incoming-replay", 0, "RECEIPT", nil}, {"outgoing-replay", 0, "DELIVERY", nil},
	} {
		old := map[string]mv.Verification{}
		if tc.prior != "" {
			old[tc.prior] = s.rows[tc.prior]
		}
		store := &materialStore{seedTrace: &seedTrace{t: t, failAt: tc.failAt}, rows: old, commitErr: tc.commit}
		r.source = store
		got, e := r.acceptMaterial(t.Context(), n)
		if e == nil || got != "" || store.transactions != 1 || !reflect.DeepEqual(store.rows, old) {
			t.Fatalf("partially admitted pair: %s", tc.label)
		}
	}
}

func TestMaterialShutdown(t *testing.T) {
	// Closing the owner while the peer is blocked must interrupt the read.
	a, b := net.Pipe()
	defer func() { _ = b.Close() }()
	peer := &materialPeer{Conn: a}
	defer peer.release()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := peer.authenticate(ctx); !errors.Is(err, errIsolation) {
		t.Fatal("accepted cancelled handshake")
	}
	// An injected bind failure must stop the worker without replacing the
	// actual startup error with an I/O error or binding any real listener.
	a2, b2 := net.Pipe()
	defer func() { _ = b2.Close() }()
	r := testSites(t, &seedTrace{t: t})
	r.peer = &materialPeer{Conn: a2}
	defer r.peer.release()
	ctx, cancel = context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err := r.run(ctx, func(string, string) (net.Listener, error) { return nil, errStep })
	if !errors.Is(err, errStep) {
		t.Fatal("lost startup error during shutdown")
	}
}

func TestPreloadStatements(t *testing.T) {
	_, n, at := exampleNote(t)
	x := statementScenario(at)
	want, ok := x.pairNotes(n)
	preload := func(ctx context.Context, f localFacts) error {
		return x.preloadStatements(ctx, f, at.Add(-time.Microsecond))
	}
	s := &materialStore{seedTrace: &seedTrace{t: t, failAt: 2}, rows: map[string]mv.Verification{}}
	if err := s.change(t.Context(), preload); !errors.Is(err, errStep) || len(s.rows) != 0 {
		t.Fatal("a partial external observation was committed")
	}
	checkLocal(t, s.change(t.Context(), preload))
	if !ok || len(s.rows) != 2 || !reflect.DeepEqual(s.rows["RECEIPT"], want[0]) || !reflect.DeepEqual(s.rows["DELIVERY"], want[1]) {
		t.Fatal("external observations differ from the supplied independent sample")
	}
	if !errors.Is(s.change(t.Context(), preload), errIsolation) {
		t.Fatal("replay during initial seed")
	}
	x.client.Unallocated = ""
	if !errors.Is(s.change(t.Context(), preload), errIsolation) {
		t.Fatal("missing client account")
	}
}
