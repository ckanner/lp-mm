package porttest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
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

var key = ports.WebhookKey{Version: "k1", Secret: ports.NewSecret(strings.Repeat("\x07", 32))}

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

type scripted interface {
	Settle(string, amount.Decimal) error
	Pay(string, amount.Decimal, amount.Decimal) error
	Fail(string, string) error
	Return(string, amount.Decimal, amount.Decimal) (ports.TransferID, error)
	Resend(...simkit.Fault) []ports.SignedPayload
}

func dec(text string) amount.Decimal { return must(amount.Parse(text, amount.MaxScale)) }

func script(s scripted, asset string, deposit func(string) error) porttest.Script {
	cost := dec("0.01")
	return porttest.Script{CostAsset: asset, Deposit: deposit,
		Settle: func(id string) error { return s.Settle(id, cost) },
		Part:   func(id string, value amount.Decimal) error { return s.Pay(id, value, cost) },
		Refuse: func(id string) error { return s.Fail(id, "REFUSED") },
		Return: func(id string) error { _, err := s.Return(id, dec("1"), dec("0.5")); return err },
	}
}

func deliveries(s interface {
	Resend(...simkit.Fault) []ports.SignedPayload
}) porttest.Webhooks {
	one := func(faults ...simkit.Fault) func() ports.SignedPayload {
		return func() ports.SignedPayload { return s.Resend(faults...)[0] }
	}
	return porttest.Webhooks{Event: one(), Expired: one(simkit.Expired), Garbled: one(simkit.Garbled)}
}

type (
	observation = ports.PayoutObservation
	page        = ports.StatementPage
)

// double overrides what both payout ports share.
type double[R any] struct {
	initiate func(context.Context, R) (observation, error)
	query    func(context.Context, string) (observation, error)
	list     func(context.Context, ports.Cursor) (page, error)
	trace    func(context.Context, ports.TransferID) (ports.Transfer, error)
}

func (d *double[R]) QueryTransfer(ctx context.Context, id ports.TransferID) (ports.Transfer, error) {
	return d.trace(ctx, id)
}

func (d *double[R]) onTrace(change func(*ports.Transfer, error) error) {
	sound := d.trace
	d.trace = func(ctx context.Context, id ports.TransferID) (ports.Transfer, error) {
		line, err := sound(ctx, id)
		err = change(&line, err)
		return line, err
	}
}

// hasty turns one kind of open question into an empty but certain answer.
func (d *double[R]) hasty(open error) {
	d.onTrace(func(_ *ports.Transfer, err error) error {
		if errors.Is(err, open) {
			return nil
		}
		return err
	})
}

func (d *double[R]) QueryPayout(ctx context.Context, id string) (observation, error) {
	return d.query(ctx, id)
}
func (d *double[R]) ListBalancesAndTransfers(ctx context.Context, c ports.Cursor) (page, error) {
	return d.list(ctx, c)
}

func (d *double[R]) onQuery(change func(context.Context, string, observation, error) (observation, error)) {
	sound := d.query
	d.query = func(ctx context.Context, id string) (observation, error) {
		o, err := sound(ctx, id)
		return change(ctx, id, o, err)
	}
}

func (d *double[R]) onList(change func(*page)) {
	sound := d.list
	d.list = func(ctx context.Context, c ports.Cursor) (page, error) {
		p, err := sound(ctx, c)
		change(&p)
		return p, err
	}
}

func (d *double[R]) drop(kind ports.TransferKind) {
	d.onList(func(p *page) {
		p.Transfers = slices.DeleteFunc(p.Transfers, func(line ports.Transfer) bool { return line.Kind == kind })
	})
}

func unpaid(id string, wanted ports.Money) observation {
	return observation{PayoutID: id, Outcome: ports.FailedUnpaid, Requested: wanted, Failed: wanted.Value, At: clock()}
}

type rail struct {
	*simva.Simulator
	double[fiatrail.WirePayoutRequest]
	open   func(context.Context, fiatrail.AccountRequest) (fiatrail.VirtualAccount, error)
	find   func(context.Context, string) (fiatrail.VirtualAccount, error)
	verify func(ports.SignedPayload) (fiatrail.WebhookEvent, error)
}

func (r *rail) QueryPayout(ctx context.Context, id string) (observation, error) {
	return r.double.QueryPayout(ctx, id)
}
func (r *rail) ListBalancesAndTransfers(ctx context.Context, c ports.Cursor) (page, error) {
	return r.double.ListBalancesAndTransfers(ctx, c)
}
func (r *rail) QueryTransfer(ctx context.Context, id ports.TransferID) (ports.Transfer, error) {
	return r.double.QueryTransfer(ctx, id)
}
func (r *rail) InitiateWirePayout(ctx context.Context, in fiatrail.WirePayoutRequest) (observation, error) {
	return r.initiate(ctx, in)
}
func (r *rail) OpenVirtualAccount(ctx context.Context, in fiatrail.AccountRequest) (fiatrail.VirtualAccount, error) {
	return r.open(ctx, in)
}
func (r *rail) FindAccount(ctx context.Context, id string) (fiatrail.VirtualAccount, error) {
	return r.find(ctx, id)
}
func (r *rail) VerifyWebhook(p ports.SignedPayload) (fiatrail.WebhookEvent, error) {
	return r.verify(p)
}

// again pays the same content under a number of its own.
func (r *rail) again(ctx context.Context, in fiatrail.WirePayoutRequest, n int32) {
	in.PayoutID = fmt.Sprint(in.PayoutID, "-copy-", n)
	_ = must(r.Simulator.InitiateWirePayout(ctx, in))
	if err := r.Settle(in.PayoutID, amount.Decimal{}); err != nil {
		panic(err)
	}
}

// payTwice sends a second wire when a completed payout is repeated.
func payTwice(r *rail) {
	r.initiate = func(ctx context.Context, in fiatrail.WirePayoutRequest) (observation, error) {
		o, err := r.Simulator.InitiateWirePayout(ctx, in)
		if o.Outcome == ports.Succeeded {
			r.again(ctx, in, 1)
		}
		return o, err
	}
}

// accept overwrites a changed part with the one that was sent first, so that the
// change goes unnoticed.
func accept(restore func(in, first *fiatrail.WirePayoutRequest)) func(*rail) {
	return func(r *rail) {
		first := payout()
		r.initiate = func(ctx context.Context, in fiatrail.WirePayoutRequest) (observation, error) {
			if in.Valid() {
				restore(&in, &first)
			}
			return r.Simulator.InitiateWirePayout(ctx, in)
		}
	}
}

func (r *rail) onEvent(change func(*fiatrail.WebhookEvent)) {
	r.verify = func(p ports.SignedPayload) (fiatrail.WebhookEvent, error) {
		e, err := r.Simulator.VerifyWebhook(p)
		if err == nil {
			change(&e)
		}
		return e, err
	}
}

func payout() fiatrail.WirePayoutRequest {
	return fiatrail.WirePayoutRequest{PayoutID: "P1", Rail: "USD_SWIFT", Amount: must(ports.ParseMoney("USD", "998")), HolderName: ports.NewSecret("Ada"),
		BankName: "B", AccountNumber: ports.NewSecret("1"), SwiftCode: "ZZZZUS00", ChargeBearer: "OUR"}
}

func domestic() fiatrail.WirePayoutRequest {
	in := payout()
	in.Rail, in.SwiftCode, in.ChargeBearer, in.RoutingNumber = "USD_ABA", "", "", "999999992"
	return in
}

// Each defect is one an adapter could plausibly ship with. The rule is the one
// that has to name it.
func TestRailDefects(t *testing.T) {
	for name, c := range map[string]struct {
		rule  string
		spoil func(*rail)
	}{
		"sound": {"", func(*rail) {}},
		"timeout read as failure": {"a lost answer is unknown", func(r *rail) {
			r.initiate = func(ctx context.Context, in fiatrail.WirePayoutRequest) (observation, error) {
				o, err := r.Simulator.InitiateWirePayout(ctx, in)
				if errors.Is(err, ports.ErrTimeout) {
					return unpaid(in.PayoutID, in.Amount), nil
				}
				return o, err
			}
		}},
		"canceled payout read as failure": {"a canceled payout is unknown", func(r *rail) {
			r.initiate = func(ctx context.Context, in fiatrail.WirePayoutRequest) (observation, error) {
				o, err := r.Simulator.InitiateWirePayout(ctx, in)
				if errors.Is(err, context.Canceled) {
					return unpaid(in.PayoutID, in.Amount), nil
				}
				return o, err
			}
		}},
		"canceled query read as failure": {"a canceled query is unknown", func(r *rail) {
			r.onQuery(func(_ context.Context, id string, o observation, err error) (observation, error) {
				if errors.Is(err, context.Canceled) {
					return unpaid(id, must(ports.ParseMoney("USD", "998"))), nil
				}
				return o, err
			})
		}},
		"empty query read as failure": {"an empty query is unknown", func(r *rail) {
			r.onQuery(func(_ context.Context, id string, o observation, err error) (observation, error) {
				if errors.Is(err, ports.ErrNotFound) {
					return observation{PayoutID: id, Outcome: ports.FailedUnpaid}, nil
				}
				return o, err
			})
		}},
		"empty query names a network": {"an empty query is unknown", func(r *rail) {
			r.onQuery(func(_ context.Context, _ string, o observation, err error) (observation, error) {
				if errors.Is(err, ports.ErrNotFound) {
					o.Network = "USD_ABA"
				}
				return o, err
			})
		}},
		"result on another network": {"a query finds the payout behind a lost answer", func(r *rail) {
			r.onQuery(func(_ context.Context, _ string, o observation, err error) (observation, error) {
				if err == nil {
					o.Network = "USD_ABA"
				}
				return o, err
			})
		}},
		"lost query read as failure": {"a lost query is unknown", func(r *rail) {
			r.onQuery(func(_ context.Context, id string, o observation, err error) (observation, error) {
				if errors.Is(err, ports.ErrTimeout) {
					return unpaid(id, must(ports.ParseMoney("USD", "998"))), nil
				}
				return o, err
			})
		}},
		"open payout read as failure": {"a query finds the payout behind a lost answer", func(r *rail) {
			r.onQuery(func(_ context.Context, _ string, o observation, err error) (observation, error) {
				if o.Outcome == ports.Accepted {
					o.Outcome, o.Failed = ports.FailedUnpaid, o.Requested.Value
				}
				return o, err
			})
		}},
		"partial read as success": {"a partial payment leaves the rest open", func(r *rail) {
			r.onQuery(func(_ context.Context, _ string, o observation, err error) (observation, error) {
				if o.Outcome == ports.Partial && !o.Final() {
					o.Outcome, o.Settled = ports.Succeeded, o.Requested.Value
				}
				return o, err
			})
		}},
		"refused rest read as success": {"a refused rest keeps the paid part", func(r *rail) {
			r.onQuery(func(_ context.Context, _ string, o observation, err error) (observation, error) {
				if o.Outcome == ports.Partial && o.Final() {
					o.Outcome, o.Settled, o.Failed = ports.Succeeded, o.Requested.Value, amount.Decimal{}
				}
				return o, err
			})
		}},
		"refusal read as success": {"an authoritative refusal is a failure", func(r *rail) {
			r.onQuery(func(_ context.Context, _ string, o observation, err error) (observation, error) {
				if o.Outcome == ports.FailedUnpaid {
					o.Outcome, o.Settled, o.Failed = ports.Succeeded, o.Requested.Value, amount.Decimal{}
				}
				return o, err
			})
		}},
		"return rewrites the payout": {"a return does not rewrite the payout", func(r *rail) {
			// The suite reads the completed payout once before the return.
			reads := 0
			r.onQuery(func(_ context.Context, id string, o observation, err error) (observation, error) {
				if id == "P1" && o.Outcome == ports.Succeeded {
					reads++
				}
				if reads > 1 {
					o.Outcome, o.Settled, o.Failed = ports.FailedUnpaid, amount.Decimal{}, o.Requested.Value
				}
				return o, err
			})
		}},
		"every send pays": {"every payout exactly once", func(r *rail) {
			payTwice(r)
			r.onList(func(p *page) {
				for i := range p.Transfers {
					p.Transfers[i].PayoutID, _, _ = strings.Cut(p.Transfers[i].PayoutID, "-copy-")
				}
			})
		}},
		"another number pays too": {"exactly once and no other", payTwice},
		"simultaneous sends all pay": {"exactly once and no other", func(r *rail) {
			// Every caller has found no original before the first one writes.
			var checked sync.WaitGroup
			var mu sync.Mutex
			var n int32
			checked.Add(porttest.Racers)
			r.initiate = func(ctx context.Context, in fiatrail.WirePayoutRequest) (observation, error) {
				if strings.HasSuffix(in.PayoutID, "-race") {
					checked.Done()
					checked.Wait()
					mu.Lock()
					defer mu.Unlock()
					if n++; n == 2 {
						r.again(ctx, in, n)
					}
				}
				return r.Simulator.InitiateWirePayout(ctx, in)
			}
		}},
		"other account accepted":           {"another account conflicts", accept(func(in, first *fiatrail.WirePayoutRequest) { in.AccountNumber = first.AccountNumber })},
		"other holder accepted":            {"another holder conflicts", accept(func(in, first *fiatrail.WirePayoutRequest) { in.HolderName = first.HolderName })},
		"other bank accepted":              {"another bank conflicts", accept(func(in, first *fiatrail.WirePayoutRequest) { in.BankName = first.BankName })},
		"sound domestic wire":              {"", func(*rail) {}},
		"domestic routing number accepted": {"another routing number conflicts", accept(func(in, _ *fiatrail.WirePayoutRequest) { in.RoutingNumber = domestic().RoutingNumber })},
		"other SWIFT accepted":             {"another SWIFT code conflicts", accept(func(in, first *fiatrail.WirePayoutRequest) { in.SwiftCode = first.SwiftCode })},
		"webhook read as failure": {"a webhook reports what the query reports", func(r *rail) {
			r.onEvent(func(e *fiatrail.WebhookEvent) {
				if e.Kind == ports.EventPayout {
					e.Payout.Outcome, e.Payout.Settled, e.Payout.Failed = ports.FailedUnpaid, amount.Decimal{}, e.Payout.Requested.Value
				}
			})
		}},
		"webhook names another receiver": {"a webhook reports what the query reports", func(r *rail) {
			r.onEvent(func(e *fiatrail.WebhookEvent) { e.Payout.Target = ports.NewSecret("other") })
		}},
		"webhook with a coarser time": {"a webhook reports what the query reports", func(r *rail) {
			r.onEvent(func(e *fiatrail.WebhookEvent) { e.Payout.At = e.Payout.At.Add(-time.Millisecond) })
		}},
		"webhook without a receiver": {"", func(r *rail) {
			r.onEvent(func(e *fiatrail.WebhookEvent) { e.Payout.Target = ports.Secret{} })
		}},
		"account event read as rejection": {"a webhook reports the account a query reports", func(r *rail) {
			r.onEvent(func(e *fiatrail.WebhookEvent) { e.Account.State = fiatrail.AccountRejected })
		}},
		"movement misread": {"a movement is announced as it is listed", func(r *rail) {
			r.onEvent(func(e *fiatrail.WebhookEvent) { e.Transfer.Amount = dec("1") })
		}},
		"movements not announced": {"a movement is announced", func(r *rail) {
			r.onEvent(func(e *fiatrail.WebhookEvent) { e.Kind = ports.EventPayout })
		}},
		"other content overwrites": {"other content conflicts", func(r *rail) {
			r.open = func(ctx context.Context, in fiatrail.AccountRequest) (fiatrail.VirtualAccount, error) {
				if in.Valid() {
					in.HolderName = ports.NewSecret("Ada")
				}
				return r.Simulator.OpenVirtualAccount(ctx, in)
			}
		}},
		"unknown request read as rejection": {"an unknown request number is no rejection", func(r *rail) {
			r.find = func(ctx context.Context, id string) (fiatrail.VirtualAccount, error) {
				a, err := r.Simulator.FindAccount(ctx, id)
				if errors.Is(err, ports.ErrNotFound) {
					return fiatrail.VirtualAccount{State: fiatrail.AccountRejected}, nil
				}
				return a, err
			}
		}},
		"request number not searchable": {"the request number finds the account", func(r *rail) {
			r.find = func(context.Context, string) (fiatrail.VirtualAccount, error) {
				return fiatrail.VirtualAccount{}, ports.ErrNotFound
			}
		}},
		"canceled search read as absence": {"a canceled search for a movement is unknown", func(r *rail) { r.hasty(context.Canceled) }},
		"lost search read as absence":     {"a lost search for a movement is unknown", func(r *rail) { r.hasty(ports.ErrTimeout) }},
		"nothing found read as reversal":  {"a movement that is not found is unknown", func(r *rail) { r.hasty(ports.ErrNotFound) }},
		"another rail in the answer": {"found by its number as it is listed", func(r *rail) {
			r.onTrace(func(line *ports.Transfer, err error) error { line.ID.Network = "USD_SWIFT"; return err })
		}},
		"another payer in the answer": {"found by its number as it is listed", func(r *rail) {
			r.onTrace(func(line *ports.Transfer, err error) error { line.Counterparty = ports.NewSecret("ADA L"); return err })
		}},
		"later screening in the answer": {"", func(r *rail) {
			r.onTrace(func(line *ports.Transfer, err error) error {
				if err == nil {
					line.Risk = ports.RiskClear
				}
				return err
			})
		}},
		"endless statement": {"the statement ends", func(r *rail) {
			r.list = func(ctx context.Context, _ ports.Cursor) (page, error) {
				p, err := r.Simulator.ListBalancesAndTransfers(ctx, "")
				p.More = true
				return p, err
			}
		}},
		"no cursor at the end": {"the last page says where to continue", func(r *rail) {
			r.onList(func(p *page) {
				if !p.More {
					p.Next = ""
				}
			})
		}},
		"returns dropped":  {"the statement shows the return", func(r *rail) { r.drop(ports.PayoutReturn) }},
		"deposits dropped": {"the statement shows the deposit", func(r *rail) { r.drop(ports.Deposit) }},
		"costs dropped":    {"the statement shows every channel cost", func(r *rail) { r.drop(ports.ChannelCost) }},
		"lines without a balance": {"balances move by the listed lines", func(r *rail) {
			r.onList(func(p *page) { p.Balances[0].Posted = dec("9000") })
		}},
		"transit counted twice": {"posted funds include", func(r *rail) {
			r.onList(func(p *page) { p.Balances[0].InTransit = dec("999999") })
		}},
		"unsigned body": {"a changed body is rejected", func(r *rail) {
			var last fiatrail.WebhookEvent
			r.verify = func(p ports.SignedPayload) (fiatrail.WebhookEvent, error) {
				if e, err := r.Simulator.VerifyWebhook(p); err == nil {
					last = e
				}
				return last, nil
			}
		}},
		"rejected content returned": {"a rejected event is empty", func(r *rail) {
			var last fiatrail.WebhookEvent
			r.verify = func(p ports.SignedPayload) (fiatrail.WebhookEvent, error) {
				e, err := r.Simulator.VerifyWebhook(p)
				if err == nil {
					last = e
				}
				return last, err
			}
		}},
		"no time window": {"outside the time window", func(r *rail) {
			r.verify = func(p ports.SignedPayload) (fiatrail.WebhookEvent, error) {
				e, err := r.Simulator.VerifyWebhook(p)
				if errors.Is(err, ports.ErrWindow) {
					p.Timestamp = clock().Unix()
					p.Signature = key.Sign(p)
					return r.Simulator.VerifyWebhook(p)
				}
				return e, err
			}
		}},
		"unreadable event lost": {"cannot be read keeps its delivery", func(r *rail) {
			r.verify = func(p ports.SignedPayload) (fiatrail.WebhookEvent, error) {
				e, err := r.Simulator.VerifyWebhook(p)
				if errors.Is(err, ports.ErrMalformed) {
					return fiatrail.WebhookEvent{}, err
				}
				return e, err
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := must(simva.New(simva.Config{Now: clock, Next: simkit.Sequence(1), Keys: []ports.WebhookKey{key}, PageSize: 2, Opening: dec("9000")}))
			r := &rail{s, double[fiatrail.WirePayoutRequest]{s.InitiateWirePayout, s.QueryPayout, s.ListBalancesAndTransfers, s.QueryTransfer}, s.OpenVirtualAccount, s.FindAccount, s.VerifyWebhook}
			c.spoil(r)
			sent, other := payout(), "YYYYUS00"
			if strings.Contains(name, "domestic") {
				sent, other = domestic(), "999999993"
			}
			expect(t, porttest.Rail{
				Webhooks: deliveries(s), Provider: r, Fail: lose(s.FailNext), Approve: s.Approve,
				Script: script(s, "USD", func(ref string) error {
					_, err := s.Deliver(simva.Wire{VendorRef: ref, Rail: "USD_ABA", Originator: "Ada", Amount: dec("5")})
					return err
				}),
				Account: fiatrail.AccountRequest{RequestID: "R1", CustomerRef: "W1", ApplicantType: "BUSINESS", HolderName: ports.NewSecret("Ada"), Currency: "USD", KYCRef: "K1"},
				Payout:  sent, OtherBank: other,
			}.Run, c.rule)
		})
	}
}

type vault struct {
	*simcobo.Simulator
	double[custody.CryptoPayoutRequest]
	allocate func(context.Context, custody.AddressRequest) (custody.DepositAddress, error)
}

func (v *vault) QueryPayout(ctx context.Context, id string) (observation, error) {
	return v.double.QueryPayout(ctx, id)
}
func (v *vault) ListBalancesAndTransfers(ctx context.Context, c ports.Cursor) (page, error) {
	return v.double.ListBalancesAndTransfers(ctx, c)
}
func (v *vault) QueryTransfer(ctx context.Context, id ports.TransferID) (ports.Transfer, error) {
	return v.double.QueryTransfer(ctx, id)
}
func (v *vault) InitiateCryptoPayout(ctx context.Context, in custody.CryptoPayoutRequest) (observation, error) {
	return v.initiate(ctx, in)
}
func (v *vault) AllocateDepositAddress(ctx context.Context, in custody.AddressRequest) (custody.DepositAddress, error) {
	return v.allocate(ctx, in)
}

const (
	receiver = "4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi"
	another  = "Es9vMFrzaCERmJfrF4H2FYD4KCoNkY11McCe8BenwNYB"
)

func TestCustodyDefects(t *testing.T) {
	for name, c := range map[string]struct {
		rule  string
		spoil func(*vault)
	}{
		"sound": {"", func(*vault) {}},
		"one address for all": {"address with other content conflicts", func(v *vault) {
			v.allocate = func(ctx context.Context, in custody.AddressRequest) (custody.DepositAddress, error) {
				if in.Valid() {
					in.CustomerRef = "everyone"
				}
				return v.Simulator.AllocateDepositAddress(ctx, in)
			}
		}},
		"address of another network": {"valid on its network", func(v *vault) {
			v.allocate = func(ctx context.Context, in custody.AddressRequest) (custody.DepositAddress, error) {
				a, err := v.Simulator.AllocateDepositAddress(ctx, in)
				a.Address = strings.Replace(a.Address, "SOL", "TRC20", 1)
				return a, err
			}
		}},
		"other address accepted": {"another address conflicts", func(v *vault) {
			v.initiate = func(ctx context.Context, in custody.CryptoPayoutRequest) (observation, error) {
				if in.Address == another {
					in.Address = receiver
				}
				return v.Simulator.InitiateCryptoPayout(ctx, in)
			}
		}},
		"gas reported in USDT": {"the channel cost keeps its own asset", func(v *vault) {
			v.onQuery(func(_ context.Context, _ string, o observation, err error) (observation, error) {
				if o.Cost.Asset != "" {
					o.Cost.Asset = "USDT"
				}
				return o, err
			})
		}},
		"gas booked in USDT": {"a cost line keeps its own asset", func(v *vault) {
			v.onList(func(p *page) {
				for i := range p.Transfers {
					p.Transfers[i].ID.Asset = "USDT"
				}
			})
		}},
		"gas dropped": {"the statement shows every channel cost", func(v *vault) { v.drop(ports.ChannelCost) }},
		"token account instead of the owner": {"names the account as it was handed out", func(v *vault) {
			v.onList(func(p *page) {
				for i := range p.Transfers {
					p.Transfers[i].Destination = simcobo.Alias(p.Transfers[i].Destination)
				}
			})
		}},
		"no contract in the answer": {"found by its number as it is listed", func(v *vault) {
			v.onTrace(func(line *ports.Transfer, err error) error { line.Contract = ""; return err })
		}},
		"more confirmations in the answer": {"", func(v *vault) {
			v.onTrace(func(line *ports.Transfer, err error) error {
				if err == nil {
					line.Confirmations += 6
				}
				return err
			})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := must(simcobo.New(simcobo.Config{Now: clock, Next: simkit.Sequence(1), Keys: []ports.WebhookKey{key}, PageSize: 2,
				Opening: map[string]simcobo.Stock{"SOL": {Token: dec("9000"), Gas: dec("1")}}}))
			v := &vault{s, double[custody.CryptoPayoutRequest]{s.InitiateCryptoPayout, s.QueryPayout, s.ListBalancesAndTransfers, s.QueryTransfer}, s.AllocateDepositAddress}
			c.spoil(v)
			expect(t, porttest.Custody{
				Webhooks: deliveries(s), Provider: v, Fail: lose(s.FailNext), ValidAddress: simcobo.ValidAddress, Other: another,
				Script: script(s, "SOL", func(to string) error {
					_, err := s.Deliver(simcobo.Coin{Address: simcobo.Alias(to), From: another, Amount: dec("5")})
					return err
				}),
				Address: custody.AddressRequest{RequestID: "R1", CustomerRef: "W1", Asset: "USDT", Network: "SOL"},
				Payout:  custody.CryptoPayoutRequest{PayoutID: "P1", Network: "SOL", Address: receiver, Amount: must(ports.ParseMoney("USDT", "10"))},
			}.Run, c.rule)
		})
	}
}

type reviewer struct {
	*simkyc.Simulator
	hasty error
	// severe reads every decision event as a rejection.
	severe bool
	spoil  string
}

func (r reviewer) Ready(ctx context.Context) error {
	if r.spoil == "closed" {
		return ports.ErrUpstream
	}
	return r.Simulator.Ready(ctx)
}

func (r reviewer) SubmitApplication(ctx context.Context, in kyc.Submission) (kyc.VendorReceipt, error) {
	hold := in.Hold
	switch r.spoil {
	case "deaf":
		in.Hold = func(ctx context.Context, ref string) error { _ = hold(ctx, ref); return nil }
	case "early":
		out, err := r.Simulator.SubmitApplication(ctx, in)
		in.Hold = func(context.Context, string) error { return nil }
		if err != nil && in.VendorRef == "" {
			_, _ = r.Simulator.SubmitApplication(ctx, in)
		}
		return out, err
	case "forgetful":
		in.VendorRef = ""
	case "obliging":
		in.Level = "L1"
	case "restless":
		in.Hold = func(ctx context.Context, _ string) error { return hold(ctx, "another") }
	}
	return r.Simulator.SubmitApplication(ctx, in)
}

func (r reviewer) FindReview(ctx context.Context, at kyc.Review) (kyc.VendorReceipt, error) {
	switch r.spoil {
	case "careless":
		at.VendorRef = ""
	case "generous":
		at.Level = "L1"
	}
	out, err := r.Simulator.FindReview(ctx, at)
	if r.spoil == "blind" {
		return kyc.VendorReceipt{}, ports.ErrNotFound
	}
	if r.spoil == "sure" && err != nil {
		err = nil
	}
	return out, err
}

func (r reviewer) VerifyWebhook(p ports.SignedPayload) (kyc.WebhookEvent, error) {
	e, err := r.Simulator.VerifyWebhook(p)
	if r.severe && err == nil {
		e.Decision.State = kyc.Rejected
	}
	return e, err
}

func (r reviewer) QueryStatus(ctx context.Context, at kyc.Review) (kyc.Decision, error) {
	if r.spoil == "lenient" {
		at.Level = "L1"
	}
	d, err := r.Simulator.QueryStatus(ctx, at)
	if r.spoil == "silent" {
		d.Level = ""
	}
	if r.hasty != nil && errors.Is(err, r.hasty) {
		d.State, err = kyc.Rejected, nil
	}
	return d, err
}

func TestKYCDefects(t *testing.T) {
	for spoil, rule := range map[reviewer]string{
		{}: "", {hasty: kyc.ErrHidden}: "an empty query is unknown", {hasty: context.Canceled}: "a canceled query is unknown", {hasty: ports.ErrTimeout}: "a lost query is unknown",
		{severe: true}: "a webhook reports the decision a query reports", {spoil: "closed"}: "the account can be used", {spoil: "deaf"}: "a refused submission stops",
		{spoil: "early"}: "a stopped submission is not in review", {spoil: "forgetful"}: "a number that the provider has lost opens nothing new",
		{spoil: "restless"}: "a request has one number at the provider", {spoil: "blind"}: "the request number finds the review", {spoil: "sure"}: "a request that was never sent is not found",
		{spoil: "careless"}: "a request with a number is not simply missing", {spoil: "silent"}: "a decision names its level", {spoil: "lenient"}: "an approval at another level is no answer",
		{spoil: "generous"}: "a review at another level is not the one", {spoil: "obliging"}: "a review at another level is not continued",
	} {
		s := must(simkyc.New(simkyc.Config{Now: clock, Next: simkit.Sequence(1), Keys: []ports.WebhookKey{key}}))
		spoil.Simulator = s
		expect(t, porttest.KYC{
			Webhooks: deliveries(s), Provider: spoil, Fail: lose(s.FailNext), Decide: func(ref string) error { return s.Decide(ref, kyc.Approved, "") },
			Submission: kyc.Submission{RequestID: "R1", ApplicationID: "A1", Version: 1, ApplicantType: "INDIVIDUAL", Level: "L1", Fields: map[string]ports.Secret{"a": ports.NewSecret("b")},
				Hold: func(context.Context, string) error { return nil }},
		}.Run, rule)
	}
}

// A provider without a signed time has no window. A harness has to say so.
func TestAgelessWebhooks(t *testing.T) {
	for ageless, rule := range map[bool]string{true: "", false: "whether the signature has a time"} {
		s := must(simkyc.New(simkyc.Config{Now: clock, Next: simkit.Sequence(1), Keys: []ports.WebhookKey{key}}))
		hooks := deliveries(s)
		hooks.Expired, hooks.Ageless = nil, ageless
		expect(t, porttest.KYC{
			Webhooks: hooks, Provider: s, Fail: lose(s.FailNext), Decide: func(ref string) error { return s.Decide(ref, kyc.Approved, "") },
			Submission: kyc.Submission{RequestID: "R1", ApplicationID: "A1", Version: 1, ApplicantType: "INDIVIDUAL", Level: "L1", Fields: map[string]ports.Secret{"a": ports.NewSecret("b")},
				Hold: func(context.Context, string) error { return nil }},
		}.Run, rule)
	}
}

func TestMailDefects(t *testing.T) {
	for copies, rule := range map[int]string{1: "", 2: "delivered once"} {
		m := must(simmail.New(clock, simkit.Sequence(1)))
		expect(t, porttest.Mail{
			Sender: m, Fail: lose(m.FailNext), Delivered: func() int { return copies },
			Message: mail.Message{MessageID: "M1", Template: "t", To: ports.NewSecret("a@example.test"), Subject: "s", Body: ports.NewSecret("b")},
		}.Run, rule)
	}
}

// drawer lets one rule after the other fail.
type drawer struct {
	*localdocstore.Store
	spoil string
}

func (d drawer) Get(ctx context.Context, area docstore.Area, name string) ([]byte, error) {
	if d.spoil == "areas" {
		if out, err := d.Store.Get(ctx, docstore.Quarantine, name); err == nil {
			return out, nil
		}
	}
	return d.Store.Get(ctx, area, name)
}

func (d drawer) Put(ctx context.Context, area docstore.Area, name string, sealed []byte) error {
	if d.spoil == "sizes" {
		sealed = sealed[:min(len(sealed), 4)]
	}
	return d.Store.Put(ctx, area, name, sealed)
}

func (d drawer) List(ctx context.Context, area docstore.Area, after string) ([]docstore.Entry, error) {
	out, err := d.Store.List(ctx, area, after)
	switch d.spoil {
	case "again":
		out, err = d.Store.List(ctx, area, "")
	case "times":
		for i := range out {
			out[i].At = time.Time{}
		}
	case "lists":
		return nil, errors.New("closed")
	}
	return out, err
}

func TestDocumentDefects(t *testing.T) {
	for spoil, rule := range map[string]string{"": "", "areas": "the areas are apart", "sizes": "an invalid request is refused", "again": "listed once and in order",
		"times": "an object has a time", "lists": "an empty store lists nothing"} {
		s := must(localdocstore.New(t.TempDir(), 4))
		expect(t, porttest.Documents{Keeper: drawer{s, spoil}, Largest: 4}.Run, rule)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
