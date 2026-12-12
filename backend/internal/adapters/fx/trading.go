package fx

import (
	"bytes"
	_ "embed"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/quickfixgo/quickfix"

	"github.com/ckanner/lp-mm/backend/internal/app/broker"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

//go:embed fix44-trading.xml
var tradingProfile string

// Deliberately separate dictionaries. This sample supports no password,
// reset-on-logon, message store auto-resend, gap fill, or live endpoint.
type Trading44 struct{ dictionary *Dictionary }

func LocalTrading44() (*Trading44, error) {
	d, err := compile(tradingProfile)
	if err != nil {
		return nil, err
	}
	return &Trading44{d}, nil
}

func (t *Trading44) parse(raw []byte) (*quickfix.Message, error) {
	if t == nil || t.dictionary == nil || !checkEnvelope(raw, t.dictionary) {
		return nil, ErrProtocol
	}
	d := t.dictionary
	m := quickfix.NewMessage()
	if quickfix.ParseMessageWithDataDictionary(m, bytes.NewBuffer(raw), d.data, d.data) != nil || d.validator.Validate(m) != nil {
		return nil, ErrProtocol
	}
	return m, nil
}

func (t *Trading44) encode(x broker.Outbound) ([]byte, error) {
	if !x.Valid() {
		return nil, ErrProtocol
	}
	sent := x.SentAt.UTC().Format(stamp)
	// Sender identifies the broker in the binding. Outbound messages reverse it.
	body := fmt.Sprintf("35=%s|49=%s|56=%s|34=%d|52=%s|", x.Kind, x.Target, x.Sender, x.Sequence, sent)
	switch x.Kind {
	case broker.Admin:
		body += "98=0|108=30|"
	case broker.Resend:
		body += fmt.Sprintf("7=%d|16=%d|", x.First, x.Last)
	case broker.Submit, broker.Status:
		side := "1"
		if x.Order.Side == venue.Sell {
			side = "2"
		}
		body += fmt.Sprintf("11=%s|1=%s|55=%s|460=4|54=%s|", x.Order.Key.ClientID, x.Alias, x.Pair, side)
		if x.Kind == broker.Submit {
			base, _, _ := strings.Cut(x.Pair, "/")
			body += fmt.Sprintf("60=%s|38=%s|40=2|44=%s|15=%s|59=3|", sent, x.Order.Quantity, x.Order.Limit, base)
		}
	}
	frame := fmt.Sprintf("%s9=%d\x01%s", begin, len(body), strings.ReplaceAll(body, "|", "\x01"))
	var sum byte
	for i := range len(frame) {
		sum += frame[i]
	}
	raw := []byte(frame + fmt.Sprintf("10=%03d\x01", sum))
	if _, err := t.parse(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func (t *Trading44) decode(s broker.Session, raw []byte) (broker.Inbound, error) {
	var none broker.Inbound
	m, err := t.parse(raw)
	if err != nil {
		return none, err
	}
	header := func(tag quickfix.Tag) string { v, _ := m.Header.GetString(tag); return v }
	body := func(tag quickfix.Tag) string { v, _ := m.Body.GetString(tag); return v }
	at, err := time.Parse(stamp, header(52))
	seq, e1 := strconv.ParseInt(header(34), 10, 32)
	if err != nil || e1 != nil || header(34) != strconv.FormatInt(seq, 10) || header(49) != s.Sender || header(56) != s.Target {
		return none, ErrProtocol
	}
	x := broker.Inbound{Session: s, Kind: header(35), Sequence: seq, SentAt: at}
	if m.Header.Has(43) || m.Header.Has(122) {
		x.Original, err = time.Parse(stamp, header(122))
		if err != nil || header(43) != "Y" {
			return none, ErrProtocol
		}
	}
	switch x.Kind {
	case broker.Admin:
		if body(98) != "0" || body(108) != "30" {
			return none, ErrProtocol
		}
	case broker.Exec:
		if !readReport(&x, body) {
			return none, ErrProtocol
		}
	}
	if !x.Valid() {
		return none, ErrProtocol
	}
	return x, nil
}

func readReport(x *broker.Inbound, body func(quickfix.Tag) string) bool {
	base, quote, _ := strings.Cut(x.Pair, "/")
	if body(1) != x.Alias || body(55) != x.Pair || body(460) != "4" || body(15) != base || body(40) != "2" || body(59) != "3" {
		return false
	}
	r := &x.Report
	at, err := time.Parse(stamp, body(60))
	if err != nil || at.Format("20060102") != body(75) {
		return false
	}
	r.At, r.ExecID, r.OrderID, r.Type = at, body(17), body(37), body(150)
	r.State = map[string]venue.State{"0": venue.Accepted, "1": venue.Partial, "2": venue.Filled, "4": venue.Canceled, "C": venue.Canceled, "8": venue.Rejected}[body(39)]
	if r.Type == "4" && body(39) != "4" || r.Type == "C" && body(39) != "C" {
		return false
	}
	if body(103) != "" {
		if body(103) != "3" || r.State != venue.Rejected {
			return false
		}
		r.Reason = "LIMIT"
	}
	r.Order.Key = venue.Key{Venue: x.Venue, Account: x.Alias, Pair: x.Pair, ClientID: body(11)}
	r.Order.Side = map[string]venue.Side{"1": venue.Buy, "2": venue.Sell}[body(54)]
	fields := map[quickfix.Tag]*amount.Decimal{38: &r.Order.Quantity, 44: &r.Order.Limit, 151: &r.Leaves, 14: &r.Filled, 6: &r.Average}
	if r.Type == "F" {
		if body(13) != "3" || body(479) != quote {
			return false
		}
		fields[32], fields[31], fields[12] = &r.Last, &r.Price, &r.Fee
	} else if body(13)+body(479)+body(32)+body(31)+body(12) != "" {
		return false
	}
	for tag, target := range fields {
		*target, err = amount.Parse(body(tag), amount.MaxScale)
		if err != nil {
			return false
		}
	}
	return true
}
