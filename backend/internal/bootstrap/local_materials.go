package bootstrap

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// Only the single-use rehearsal binary is linked with an inherited descriptor
// and its peer's public run commitment. No listen address, file path, runtime
// flag, HTTP route or operator grant can activate this input.
var localMaterials string

type materialPeer struct {
	net.Conn
	run      string
	key      []byte
	policy   *policyPeer
	venue    *venuePeer
	reversal *reversalPeer
}

func openPeer(binding string) (*materialPeer, error) {
	fd, run, ok := strings.Cut(binding, ":")
	n, err := strconv.Atoi(fd)
	if !ok || err != nil || n < 3 || n > 65535 || strconv.Itoa(n) != fd || len(run) != 64 {
		return nil, errIsolation
	}
	if _, err = hex.DecodeString(run); err != nil || run != strings.ToLower(run) {
		return nil, errIsolation
	}
	file := os.NewFile(uintptr(n), "local-materials")
	defer func() { _ = file.Close() }()
	c, err := net.FileConn(file)
	if err != nil {
		return nil, errIsolation
	}
	if c.LocalAddr().Network() != "unix" || c.RemoteAddr() == nil {
		_ = c.Close()
		return nil, errIsolation
	}
	return &materialPeer{Conn: c, run: run}, nil
}

func (p *materialPeer) release() {
	clear(p.key)
	p.key = nil
	_ = p.Close()
}

// Authenticate before creating any users with the rehearsal-only grants.
// Keep the same absolute deadline for enrollment and all subsequent frames.
func (p *materialPeer) authenticate(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() { _ = p.Close() })
	defer stop()
	if err := p.SetDeadline(time.Now().Add(4 * time.Minute)); err != nil {
		return errIsolation
	}
	key := make([]byte, sha256.Size)
	if _, err := io.ReadFull(p, key); err != nil || ctx.Err() != nil {
		clear(key)
		return errIsolation
	}
	if reversalCommitment(key) == p.run {
		p.reversal = &reversalPeer{}
	} else if reconCommitment(key) == p.run {
		p.venue = newVenuePeer()
		p.venue.recon = &venueReconciliation{}
	} else if fmt.Sprintf("%x", sha256.Sum256(key)) != p.run {
		if policyCommitment(key) != p.run {
			if venueCommitment(key) != p.run {
				clear(key)
				return errIsolation
			}
			p.venue = newVenuePeer()
		} else {
			p.policy = newPolicyPeer()
		}
	}
	p.key = key
	return nil
}

// Every envelope binds the purpose and session as well as the exact values.
// An authenticated source has a single rehearsal role. Its identity and
// purposes are assigned here, never copied from a user's fields.
type materialNote struct {
	Run      string
	Sequence int64
	Entity   string
	Purpose  string
	IssuedMS int64
	Document string
}

const statementIssuer = "local-statement"
const statementPurpose = "SETTLEMENT_PAIR"

func openNote(line, key []byte, run string, next int64, now time.Time) (materialNote, bool) {
	var v materialNote
	signature, body, ok := bytes.Cut(line, []byte(" "))
	if !ok || len(signature) != 64 || len(key) != 32 || next < 1 {
		return v, false
	}
	tag, err := hex.DecodeString(string(signature))
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("lpmm/local/v1\n"))
	_, _ = mac.Write(body)
	if err != nil || !hmac.Equal(tag, mac.Sum(nil)) || json.Unmarshal(body, &v) != nil {
		return materialNote{}, false
	}
	canonical, _ := json.Marshal(v)
	at := time.UnixMilli(v.IssuedMS)
	if !bytes.Equal(body, canonical) || v.Run != run || v.Sequence != next || v.Entity != issuer || v.IssuedMS <= 0 ||
		at.After(now) || !now.Before(at.Add(30*time.Second)) {
		return materialNote{}, false
	}
	return v, true
}

type acceptMaterial func(context.Context, materialNote) (string, error)

// ScanLines would remove CR and accept an unterminated final frame at EOF.
func materialFrame(data []byte, _ bool) (int, []byte, error) {
	if end := bytes.IndexByte(data, '\n'); end >= 0 {
		return end + 1, data[:end], nil
	}
	return 0, nil, nil
}

func peerFailure(ctx context.Context) error {
	if ctx.Err() != nil {
		return nil
	}
	return errIsolation
}

func (p *materialPeer) serve(ctx context.Context, accept acceptMaterial, now func() time.Time) error {
	stop := context.AfterFunc(ctx, func() { _ = p.Close() })
	defer stop()
	reader := bufio.NewScanner(p)
	reader.Split(materialFrame)
	reader.Buffer(make([]byte, 2048), 8192)
	next := int64(1)
	for attempts := 0; attempts < 40; attempts++ {
		if !reader.Scan() || ctx.Err() != nil {
			return peerFailure(ctx)
		}
		result := "DENIED"
		if v, ok := openNote(reader.Bytes(), p.key, p.run, next, now()); ok {
			next++
			var err error
			result, err = accept(ctx, v)
			if err != nil {
				return peerFailure(ctx)
			}
		}
		if _, err := io.WriteString(p, result+"\n"); err != nil {
			return peerFailure(ctx)
		}
	}
	return errIsolation
}

func wallet() registry.RecipientChange {
	return registry.RecipientChange{Edit: registry.Edit{OperationID: "local-recipient", Action: "CREATE", ExpectedVersion: "0", Reason: "合成已核收款方", Proof: "local-wallet"},
		ID: "wallet", OwnerKind: "CUSTOMER", Party: "client", Currency: "BTC", Channel: "BITCOIN", Network: "BITCOIN",
		Address: "bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3"}
}
func localChannel(code string) registry.DictionaryChange {
	return registry.DictionaryChange{Edit: registry.Edit{OperationID: "local-" + code, Action: "CREATE", ExpectedVersion: "0", Reason: "本机合成渠道", Proof: "local-" + code},
		Kind: "CHANNEL", Code: code, Name: code, ChannelType: "CHAIN"}
}
func (x *localScenario) materialSetup(ctx context.Context, users []id.Profile) error {
	if err := x.peer.authenticate(ctx); err != nil {
		return err
	}
	if x.peer.reversal != nil {
		return x.reversalSetup(users)
	}
	if x.peer.policy != nil {
		return x.policySetup(users)
	}
	if x.peer.venue != nil {
		venueSetup(users, x.peer.venue.recon != nil)
		return nil
	}
	for i := range users {
		if users[i].Role == id.Operator {
			users[i].Grants = append(users[i].Grants, "CASH_REGISTER", "SETTLEMENT_ALLOCATE")
		}
	}
	var add []registry.Command
	for _, code := range []string{"BITCOIN", "ETHEREUM"} {
		add = append(add, localChannel(code))
	}
	return x.prepare(append(add, wallet()))
}

type movementPair struct {
	Party, External, Version, Source, Recipient, RecipientVersion, Received, Delivered, IncomingRef, OutgoingRef string
	AtMS                                                                                                         int64
}

func trainingPair(ms int64) movementPair {
	return movementPair{"client", "alpha-demo", "1", "user-credit", "wallet", "1", "3503.5", "-0.05", strings.Repeat("a", 64), strings.Repeat("b", 64), ms}
}

// Seed two fixed external observations before any user can sign in. These
// are neither journal entries nor a way to confirm an operator's submission.
func (x *localScenario) preloadStatements(ctx context.Context, f localFacts, observed time.Time) error {
	// The registry uses microseconds and the synthetic statement only carries
	// milliseconds. Truncation could place it before the wallet existed.
	ms := observed.Add(time.Millisecond - time.Nanosecond).UnixMilli()
	raw, _ := json.Marshal(trainingPair(ms))
	proofs, ok := x.pairNotes(materialNote{Entity: issuer, Purpose: statementPurpose, IssuedMS: ms, Document: string(raw)})
	if !ok {
		return errIsolation
	}
	for _, proof := range proofs {
		got, err := f.VerifyMovement(ctx, proof)
		if err != nil {
			return err
		}
		if got.Replay {
			return errIsolation
		}
	}
	return nil
}

// An exact model of this rehearsal's two independently observed statements.
// Never infer a receipt from the customer's order or use a submitted amount
// to create the proof. Local account keys are bound at provisioning time.
func (x *localScenario) pairNotes(note materialNote) ([2]mv.Verification, bool) {
	var v movementPair
	var proofs [2]mv.Verification
	if note.Entity != issuer || note.Purpose != statementPurpose || json.Unmarshal([]byte(note.Document), &v) != nil {
		return proofs, false
	}
	raw, _ := json.Marshal(v)
	want := trainingPair(v.AtMS)
	target, err := registry.TargetProof(issuer, nil, wallet())
	if !bytes.Equal(raw, []byte(note.Document)) || v != want || v.AtMS <= 0 || v.AtMS > note.IssuedMS ||
		time.UnixMilli(v.AtMS).Before(time.UnixMicro(x.approval.FromUS)) || !time.UnixMilli(note.IssuedMS).Before(time.UnixMicro(x.approval.UntilUS)) ||
		x.client.Unallocated == "" || x.client.Settlement == "" || x.client.Unallocated == x.client.Settlement ||
		len(x.approval.Sources) != 1 || x.approval.Sources[0].ExternalID != v.External || x.approval.Sources[0].Inventory == "" || err != nil {
		return proofs, false
	}
	for i, leg := range [2]mv.Leg{
		{LegID: "in", Proof: "payment", Channel: "ETHEREUM", Network: "ETHEREUM", Currency: "USDT", Amount: v.Received, Source: v.Source, Reference: v.IncomingRef},
		{LegID: "out", Proof: "delivery", Channel: "BITCOIN", Network: "BITCOIN", Currency: "BTC", Amount: v.Delivered, RecipientID: v.Recipient, RecipientVersion: v.RecipientVersion, Reference: v.OutgoingRef},
	} {
		leg.ExternalID, leg.ExternalVersion, leg.LedgerKey = v.External, v.Version, x.approval.Sources[0].Inventory
		e := mv.Evidence{Leg: leg, Counter: x.client.Unallocated, OccurredAt: time.UnixMilli(v.AtMS).UTC().Format(mv.Stamp)}
		if i == 1 {
			e.TargetRef = target
		}
		proofs[i] = mv.Verification{Entity: issuer, Kind: [2]string{"RECEIPT", "DELIVERY"}[i], Verifier: statementIssuer, Party: v.Party, Legs: []mv.Evidence{e}}
	}
	return proofs, true
}
func (r *localSites) acceptMaterial(ctx context.Context, note materialNote) (string, error) {
	if r.peer != nil && r.peer.reversal != nil {
		return r.acceptReversal(ctx, note, time.Now())
	}
	if r.peer != nil && r.peer.policy != nil {
		return r.acceptPolicy(ctx, note, time.Now())
	}
	if r.peer != nil && r.peer.venue != nil {
		return r.acceptVenue(ctx, note, time.Now())
	}
	pair, ok := r.pairNotes(note)
	if !ok {
		return "DENIED", nil
	}
	result := "RECORDED"
	err := r.source.change(ctx, func(ctx context.Context, f localFacts) error {
		for i, m := range pair {
			got, e := f.VerifyMovement(ctx, m)
			if e != nil {
				return e
			}
			if i == 0 && got.Replay {
				result = "REPLAY"
			}
			if got.Replay != (result == "REPLAY") {
				return errIsolation
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return result, nil
}
