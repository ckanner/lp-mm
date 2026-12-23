package porttest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/localdocstore"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simcobo"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simkyc"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simmail"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simva"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/custody"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	"github.com/ckanner/lp-mm/backend/internal/ports/fiatrail"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
	"github.com/ckanner/lp-mm/backend/internal/ports/mail"
	"github.com/ckanner/lp-mm/backend/internal/ports/porttest"
	"github.com/ckanner/lp-mm/backend/internal/ports/simkit"
)

var key = ports.WebhookKey{Version: "k1", Secret: bytes.Repeat([]byte{7}, 32)}

func clock() time.Time { return time.Unix(1797987600, 0) }

type report struct{ lines []string }

func (*report) Helper()                        {}
func (r *report) Errorf(f string, args ...any) { r.lines = append(r.lines, fmt.Sprintf(f, args...)) }

// expect requires the suite to name the broken rule, and to accept the sound
// implementation when rule is empty.
func expect(t *testing.T, run func(context.Context, porttest.Reporter), rule string) {
	t.Helper()
	var r report
	run(t.Context(), &r)
	found := slices.ContainsFunc(r.lines, func(line string) bool { return strings.Contains(line, rule) })
	if rule == "" && len(r.lines) != 0 || rule != "" && !found {
		t.Fatalf("wanted %q, got %q", rule, r.lines)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func lose(f func(string, ...simkit.Reply)) porttest.Fail {
	return func(call string, executed bool) {
		f(call, map[bool]simkit.Reply{true: simkit.TimeoutExecuted, false: simkit.TimeoutLost}[executed])
	}
}

type rail struct {
	*simva.Simulator
	initiate func(context.Context, fiatrail.WirePayoutRequest) (fiatrail.PayoutObservation, error)
	query    func(context.Context, string) (fiatrail.PayoutObservation, error)
	list     func(context.Context, fiatrail.Cursor) (fiatrail.StatementPage, error)
	open     func(context.Context, fiatrail.AccountRequest) (fiatrail.VirtualAccount, error)
	verify   func(ports.SignedPayload) (fiatrail.WebhookEvent, error)
}

func (r *rail) InitiateWirePayout(ctx context.Context, in fiatrail.WirePayoutRequest) (fiatrail.PayoutObservation, error) {
	return r.initiate(ctx, in)
}
func (r *rail) QueryPayout(ctx context.Context, id string) (fiatrail.PayoutObservation, error) {
	return r.query(ctx, id)
}
func (r *rail) ListBalancesAndTransfers(ctx context.Context, c fiatrail.Cursor) (fiatrail.StatementPage, error) {
	return r.list(ctx, c)
}
func (r *rail) OpenVirtualAccount(ctx context.Context, in fiatrail.AccountRequest) (fiatrail.VirtualAccount, error) {
	return r.open(ctx, in)
}
func (r *rail) VerifyWebhook(p ports.SignedPayload) (fiatrail.WebhookEvent, error) {
	return r.verify(p)
}

// Each defect is one an adapter could plausibly ship with.
func TestRailDefects(t *testing.T) {
	for name, c := range map[string]struct {
		rule  string
		spoil func(*rail)
	}{
		"sound": {"", func(*rail) {}},
		"timeout read as failure": {"a lost answer is unknown", func(r *rail) {
			r.initiate = func(ctx context.Context, in fiatrail.WirePayoutRequest) (fiatrail.PayoutObservation, error) {
				o, err := r.Simulator.InitiateWirePayout(ctx, in)
				if errors.Is(err, ports.ErrUnknown) {
					return ports.PayoutObservation{PayoutID: in.PayoutID, Outcome: ports.FailedUnpaid, Requested: in.Amount, Failed: in.Amount.Value, At: clock()}, nil
				}
				return o, err
			}
		}},
		"empty query read as failure": {"an empty query is unknown", func(r *rail) {
			r.query = func(ctx context.Context, id string) (fiatrail.PayoutObservation, error) {
				o, err := r.Simulator.QueryPayout(ctx, id)
				if errors.Is(err, ports.ErrNotFound) {
					return ports.PayoutObservation{PayoutID: id, Outcome: ports.FailedUnpaid}, nil
				}
				return o, err
			}
		}},
		"every send pays": {"exactly once", func(r *rail) {
			n := 0
			r.initiate = func(ctx context.Context, in fiatrail.WirePayoutRequest) (fiatrail.PayoutObservation, error) {
				o, err := r.Simulator.InitiateWirePayout(ctx, in)
				if o.Outcome != ports.Succeeded {
					return o, err
				}
				n++
				in.PayoutID = fmt.Sprint(in.PayoutID, "-", n)
				_ = must(r.Simulator.InitiateWirePayout(ctx, in))
				return o, r.Settle(in.PayoutID, amount.Decimal{})
			}
			r.list = func(ctx context.Context, cursor fiatrail.Cursor) (fiatrail.StatementPage, error) {
				page, err := r.Simulator.ListBalancesAndTransfers(ctx, cursor)
				for i := range page.Transfers {
					page.Transfers[i].PayoutID = "P1"
				}
				return page, err
			}
		}},
		"other content overwrites": {"other content conflicts", func(r *rail) {
			r.open = func(ctx context.Context, in fiatrail.AccountRequest) (fiatrail.VirtualAccount, error) {
				in.HolderName = "Ada"
				return r.Simulator.OpenVirtualAccount(ctx, in)
			}
		}},
		"endless statement": {"the statement ends", func(r *rail) {
			r.list = func(ctx context.Context, _ fiatrail.Cursor) (fiatrail.StatementPage, error) {
				page, err := r.Simulator.ListBalancesAndTransfers(ctx, "")
				page.More = true
				return page, err
			}
		}},
		"transit counted twice": {"posted funds include", func(r *rail) {
			r.list = func(ctx context.Context, cursor fiatrail.Cursor) (fiatrail.StatementPage, error) {
				page, err := r.Simulator.ListBalancesAndTransfers(ctx, cursor)
				page.Balances[0].InTransit = must(amount.Parse("999999", 0))
				return page, err
			}
		}},
		"unsigned body": {"a changed body is rejected", func(r *rail) {
			event := r.Simulator.VerifyWebhook
			var last fiatrail.WebhookEvent
			r.verify = func(p ports.SignedPayload) (fiatrail.WebhookEvent, error) {
				if e, err := event(p); err == nil {
					last = e
				}
				return last, nil
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := must(simva.New(simva.Config{Now: clock, Next: simkit.Sequence(1), Keys: []ports.WebhookKey{key}, PageSize: 2, Opening: must(amount.Parse("9000", 0))}))
			r := &rail{s, s.InitiateWirePayout, s.QueryPayout, s.ListBalancesAndTransfers, s.OpenVirtualAccount, s.VerifyWebhook}
			c.spoil(r)
			expect(t, porttest.Rail{
				Provider: r, Account: fiatrail.AccountRequest{RequestID: "R1", CustomerRef: "W1", ApplicantType: "BUSINESS", HolderName: "Ada", Currency: "USD", KYCRef: "K1"},
				Payout: fiatrail.WirePayoutRequest{PayoutID: "P1", Rail: "USD_SWIFT", Amount: must(ports.ParseMoney("USD", "998")), HolderName: "Ada", BankName: "B", AccountNumber: "1", SwiftCode: "ZZZZUS00", ChargeBearer: "OUR"},
				Fail:   lose(s.FailNext), Approve: s.Approve, Settle: func(id string) error { return s.Settle(id, amount.Decimal{}) },
				Event: func() ports.SignedPayload { return s.Drain()[0] },
			}.Run, c.rule)
		})
	}
}

type vault struct {
	*simcobo.Simulator
	shared bool
}

func (v vault) AllocateDepositAddress(ctx context.Context, in custody.AddressRequest) (custody.DepositAddress, error) {
	if v.shared {
		in.CustomerRef = "everyone"
	}
	a, err := v.Simulator.AllocateDepositAddress(ctx, in)
	return a, err
}

func TestCustodyDefects(t *testing.T) {
	for shared, rule := range map[bool]string{false: "", true: "address with other content conflicts"} {
		s := must(simcobo.New(simcobo.Config{Now: clock, Next: simkit.Sequence(1), Keys: []ports.WebhookKey{key}, PageSize: 2,
			Opening: map[string]simcobo.Stock{"SOL": {Token: must(amount.Parse("9000", 0))}}}))
		expect(t, porttest.Custody{
			Provider: vault{s, shared}, Address: custody.AddressRequest{RequestID: "R1", CustomerRef: "W1", Asset: "USDT", Network: "SOL"},
			Payout: custody.CryptoPayoutRequest{PayoutID: "P1", Network: "SOL", Address: "4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi", Amount: must(ports.ParseMoney("USDT", "1"))},
			Fail:   lose(s.FailNext), Settle: func(id string) error { return s.Settle(id, amount.Decimal{}) }, Event: func() ports.SignedPayload { return s.Drain()[0] },
		}.Run, rule)
	}
}

type reviewer struct {
	*simkyc.Simulator
	hasty bool
}

func (r reviewer) QueryStatus(ctx context.Context, ref string) (kyc.Decision, error) {
	d, err := r.Simulator.QueryStatus(ctx, ref)
	if r.hasty && err != nil {
		d.State, err = kyc.Rejected, nil
	}
	return d, err
}

func TestKYCDefects(t *testing.T) {
	for hasty, rule := range map[bool]string{false: "", true: "an empty query is unknown"} {
		s := must(simkyc.New(simkyc.Config{Now: clock, Next: simkit.Sequence(1), Keys: []ports.WebhookKey{key}}))
		expect(t, porttest.KYC{
			Provider: reviewer{s, hasty}, Fail: lose(s.FailNext), Decide: func(ref string) error { return s.Decide(ref, kyc.Approved, "") },
			Submission: kyc.Submission{RequestID: "R1", ApplicationID: "A1", Version: 1, ApplicantType: "INDIVIDUAL", Fields: map[string]string{"a": "b"}},
			Event:      func() ports.SignedPayload { return s.Drain()[0] },
		}.Run, rule)
	}
}

func TestMailDefects(t *testing.T) {
	for copies, rule := range map[int]string{1: "", 2: "delivered once"} {
		m := must(simmail.New(clock, simkit.Sequence(1)))
		expect(t, porttest.Mail{
			Sender: m, Fail: lose(m.FailNext), Delivered: func() int { return copies },
			Message: mail.Message{MessageID: "M1", Template: "t", To: "a@example.test", Subject: "s", Body: ports.NewSecret("b")},
		}.Run, rule)
	}
}

type drawer struct{ *localdocstore.Store }

func (d drawer) Open(ctx context.Context, id string) (docstore.Object, []byte, error) {
	return d.Inspect(ctx, id)
}

func TestDocumentDefects(t *testing.T) {
	for _, open := range []bool{false, true} {
		s := must(localdocstore.New(t.TempDir(), 4, clock))
		h := porttest.Documents{Store: s, Quarantine: s,
			Upload:    docstore.Upload{DocumentID: "D1", KeyVersion: "k1", Ciphertext: []byte("abc"), SHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
			Oversized: docstore.Upload{DocumentID: "D2", KeyVersion: "k1", Ciphertext: []byte("abcde"), SHA256: "36bbe50ed96841d10443bcb670d6554f0a34b761be67ec9c4a8ad2c0c44ca42c"}}
		rule := ""
		if open {
			h.Store, rule = drawer{s}, "a quarantined document stays closed"
		}
		expect(t, h.Run, rule)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
