// Package fx replays narrow local FIX 4.4 market and trading profiles. Broker FIX
// dictionaries, session reset rules and real trading remain subject to C2.
package fx

import (
	"bufio"
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/quickfixgo/quickfix"
	"github.com/quickfixgo/quickfix/datadictionary"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
)

//go:embed fix44-market.xml
var profile string

var ErrProtocol = errors.New("invalid local FIX frame")

const (
	stamp   = "20060102-15:04:05.000000"
	maxBody = 64 << 10
	begin   = "8=FIX.4.4\x01"
)

type Dictionary struct {
	validator quickfix.Validator
	data      *datadictionary.DataDictionary
}

func Local44() (*Dictionary, error) { return compile(profile) }

func compile(xml string) (*Dictionary, error) {
	data, err := datadictionary.ParseSrc(strings.NewReader(xml))
	if err != nil {
		return nil, ErrProtocol
	}
	settings := quickfix.ValidatorSettings{CheckFieldsOutOfOrder: true, RejectInvalidMessage: true,
		CheckFieldsHaveValues: true, CheckUserDefinedFields: true}
	return &Dictionary{validator: quickfix.NewValidator(settings, data, nil), data: data}, nil
}

// Read exactly one length-delimited message. A bad frame closes this session;
// never scan ahead for bytes that look like a new header after a gap.
func readFrame(r *bufio.Reader) ([]byte, error) {
	head, err := r.ReadSlice(1)
	if err != nil || string(head) != begin {
		return nil, ErrProtocol
	}
	line, err := r.ReadSlice(1)
	field := string(line)
	if err != nil || !strings.HasPrefix(field, "9=") {
		return nil, ErrProtocol
	}
	n, err := strconv.Atoi(field[2 : len(field)-1])
	if err != nil || n <= 0 || n > maxBody || field != "9="+strconv.Itoa(n)+"\x01" {
		return nil, ErrProtocol
	}
	frame := make([]byte, len(begin)+len(field)+n+7)
	off := copy(frame, begin+field)
	if _, err := io.ReadFull(r, frame[off:]); err != nil {
		return nil, ErrProtocol
	}
	return frame, nil
}

// Validate framing and the local tag grammar before the generic FIX parser.
// No binary XML fields, nested groups, embedded checksums or raw input in errors.
func envelope(raw []byte) bool { return checkEnvelope(raw, nil) }

func checkEnvelope(raw []byte, trade *Dictionary) bool {
	if len(raw) < len(begin)+12 || len(raw) > maxBody+32 || !bytes.HasPrefix(raw, []byte(begin)) {
		return false
	}
	body := raw[:len(raw)-7]
	var sum byte
	for _, c := range body {
		sum += c
	}
	if body[len(body)-1] != 1 || string(raw[len(body):]) != fmt.Sprintf("10=%03d\x01", sum) {
		return false
	}
	fields := strings.Split(string(body[:len(body)-1]), "\x01")
	if len(fields) < 7 || len(fields) > 136 {
		return false
	}
	seen := map[string]bool{}
	for _, field := range fields {
		k, v, ok := strings.Cut(field, "=")
		if !ok || v == "" || len(v) > 64 || seen[k] {
			return false
		}
		if trade != nil {
			tag, err := strconv.Atoi(k)
			if err != nil || tag == 10 || strconv.Itoa(tag) != k || trade.data.FieldTypeByTag[tag] == nil {
				return false
			}
			seen[k] = true
			continue
		}
		if k == "268" {
			n, err := strconv.ParseUint(v, 10, 8)
			if err != nil || n > 40 {
				return false
			}
		}
		switch k {
		case "8", "9", "34", "35", "36", "43", "49", "52", "55", "56", "98", "108", "122", "123", "268":
			seen[k] = true
		case "269", "270", "271":
		default:
			return false
		}
	}
	return true
}

// Decode admits a fixture frame only after checksum, dictionary, exact
// counterparty, symbol, sequence and scalar checks. Never use FIX floats.
func (d *Dictionary) Decode(binding fx.Binding, generation int64, raw []byte) (fx.Event, error) {
	var none fx.Event
	if d == nil || d.validator == nil || !envelope(raw) {
		return none, ErrProtocol
	}
	msg := quickfix.NewMessage()
	if quickfix.ParseMessageWithDataDictionary(msg, bytes.NewBuffer(raw), d.data, d.data) != nil ||
		d.validator.Validate(msg) != nil {
		return none, ErrProtocol
	}
	header := func(tag quickfix.Tag) string { v, _ := msg.Header.GetString(tag); return v }
	body := func(tag quickfix.Tag) string { v, _ := msg.Body.GetString(tag); return v }
	at, err := time.Parse(stamp, header(52))
	seq, parse := strconv.ParseInt(header(34), 10, 32)
	if err != nil || parse != nil || header(49) != binding.Sender || header(56) != binding.Target ||
		header(34) != strconv.FormatInt(seq, 10) {
		return none, ErrProtocol
	}
	e := fx.Event{Binding: binding, Generation: generation, Sequence: seq, Next: seq + 1, Kind: header(35), SentAt: at}
	if e.Kind != fx.GapFill && (msg.Header.Has(43) || msg.Header.Has(122)) {
		return none, ErrProtocol
	}
	switch e.Kind {
	case fx.Logon:
		if body(98) != "0" || body(108) != "30" {
			return none, ErrProtocol
		}
	case fx.GapFill:
		original, parse := time.Parse(stamp, header(122))
		e.Next, err = strconv.ParseInt(body(36), 10, 32)
		if parse != nil || original.After(at) || err != nil || header(43) != "Y" || body(123) != "Y" ||
			body(36) != strconv.FormatInt(e.Next, 10) {
			return none, ErrProtocol
		}
	case fx.Snapshot:
		if body(55) != binding.Pair || !levels(msg, &e) {
			return none, ErrProtocol
		}
	}
	if !e.Valid() {
		return none, ErrProtocol
	}
	return e, nil
}

func levels(msg *quickfix.Message, e *fx.Event) bool {
	group := quickfix.NewRepeatingGroup(268, quickfix.GroupTemplate{
		quickfix.GroupElement(269), quickfix.GroupElement(270), quickfix.GroupElement(271)})
	if msg.Body.GetGroup(group) != nil || group.Len() < 2 || group.Len() > 40 {
		return false
	}
	for i := 0; i < group.Len(); i++ {
		line := group.Get(i)
		kind, _ := line.GetString(269)
		priceText, _ := line.GetString(270)
		qtyText, _ := line.GetString(271)
		price, p := amount.ParsePositive(priceText, amount.MaxScale)
		qty, q := amount.ParsePositive(qtyText, amount.MaxScale)
		if p != nil || q != nil {
			return false
		}
		level := market.Level{Price: price, Quantity: qty}
		switch kind {
		case "0":
			e.Bids = append(e.Bids, level)
		case "1":
			e.Asks = append(e.Asks, level)
		default:
			return false
		}
	}
	return true
}
