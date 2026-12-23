package wire

import (
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/gen/walletspec"
)

const walletPackage = "octoport.wallet.v1"

// ErrWalletMessage carries no detail: values may be passwords or account numbers.
var ErrWalletMessage = errors.New("钱包消息格式不合法")

// Keep these patterns identical to web/packages/contracts/src/wallet.ts.
var patterns = map[string]*regexp.Regexp{
	"id":        identifier,
	"revision":  revision,
	"email":     regexp.MustCompile(`^[A-Za-z0-9_%+-]+(\.[A-Za-z0-9_%+-]+)*@([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]{2,63}$`),
	"otp":       regexp.MustCompile(`^[0-9]{6}$`),
	"token":     regexp.MustCompile(`^[A-Za-z0-9_-]+$`),
	"base32":    regexp.MustCompile(`^[A-Z2-7]{16,64}$`),
	"otpauth":   regexp.MustCompile(`^otpauth://totp/[!-~]+$`),
	"sha256":    regexp.MustCompile(`^[0-9a-f]{64}$`),
	"fieldName": regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,127}$`),
	"account":   regexp.MustCompile(`^[A-Za-z0-9]{4,34}$`),
	"routing":   regexp.MustCompile(`^[0-9]{9}$`),
	"swift":     regexp.MustCompile(`^[A-Z]{6}[A-Z0-9]{2}([A-Z0-9]{3})?$`),
	"address":   regexp.MustCompile(`^[A-Za-z0-9]{26,64}$`),
	"mapKey":    regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,63}$`),
}

var (
	control = regexp.MustCompile(`\p{Cc}`)
	blank   = regexp.MustCompile(`^\p{Zs}*$`)
)

// oneOrMany accepts "name" or ["name", ...] in the shared table.
type oneOrMany []string

func (o *oneOrMany) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*o = oneOrMany{one}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(o))
}

type fieldRule struct {
	Format      string
	Currency    string
	By          string
	ByRail      oneOrMany
	Values      oneOrMany
	In          []string
	Also        []string
	Min         int
	Max         int
	AllowZero   bool
	AllowEmpty  bool
	PresentWhen map[string]string
	PresentWith string
}

type walletBook struct {
	fields    map[string]fieldRule
	enums     map[string][]string
	scales    map[string]int
	rails     map[string]string
	media     []string
	slots     []string
	countries []string
	rateScale int
	mapValue  int
}

type slot struct{ Slot string }

func loadWallet(formats, values, kyc, countries string) (*walletBook, error) {
	var table struct {
		RateScale int
		Fields    map[string]fieldRule
	}
	var shared map[string]json.RawMessage
	var money struct {
		Currencies map[string]struct{ Scale int }
		Rails      map[string]string
	}
	var forms struct {
		Upload struct{ MediaTypes []string }
		Types  struct{ LongText struct{ Max int } }
		// Individual and business applicants share the attachment namespace.
		Individual struct{ Attachments []slot }
		Business   struct {
			Attachments []slot
			Owners      struct{ Attachments []slot }
		}
	}
	var iso struct{ Codes []string }
	if err := errors.Join(json.Unmarshal([]byte(formats), &table), json.Unmarshal([]byte(values), &shared),
		json.Unmarshal([]byte(values), &money), json.Unmarshal([]byte(kyc), &forms),
		json.Unmarshal([]byte(countries), &iso)); err != nil {
		return nil, err
	}
	b := &walletBook{fields: table.Fields, enums: map[string][]string{}, scales: map[string]int{},
		rails: money.Rails, media: forms.Upload.MediaTypes, countries: iso.Codes,
		rateScale: table.RateScale, mapValue: forms.Types.LongText.Max}
	for name, raw := range shared {
		var list []string
		var keyed map[string]any
		if json.Unmarshal(raw, &list) == nil {
			b.enums[name] = list
		} else if json.Unmarshal(raw, &keyed) == nil {
			for key := range keyed {
				b.enums[name] = append(b.enums[name], key)
			}
		}
	}
	for name, currency := range money.Currencies {
		b.scales[name] = currency.Scale
	}
	for _, s := range slices.Concat(forms.Individual.Attachments, forms.Business.Attachments, forms.Business.Owners.Attachments) {
		b.slots = append(b.slots, s.Slot)
	}
	for name, rule := range b.fields {
		if !b.known(rule) {
			return nil, errors.New("钱包格式表存在无法识别的规则: " + name)
		}
	}
	return b, nil
}

func (b *walletBook) known(r fieldRule) bool {
	switch r.Format {
	case "enum":
		for _, name := range r.Values {
			if len(b.enums[name]) == 0 {
				return false
			}
		}
		return len(r.Values) != 0
	case "money":
		return r.Currency == "" || b.scales[r.Currency] != 0
	case "instant", "secret", "text", "mediaType", "slot", "rate":
		return true
	}
	return patterns[r.Format] != nil
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

var wallet = must(loadWallet(walletspec.WalletFormats, walletspec.WalletValues, walletspec.KycFields, walletspec.Countries))

// Country reports an officially assigned ISO 3166-1 alpha-2 code.
func Country(code string) bool { return slices.Contains(wallet.countries, code) }

// DecodeWallet fills message from strict ProtoJSON. On failure it stays empty.
func DecodeWallet(body []byte, message proto.Message) error {
	var keys map[string]any
	descriptor := message.ProtoReflect().Descriptor()
	// ProtoJSON rejects duplicates (including escaped keys), unknown names,
	// invalid UTF-8 and two members of one oneof. The walk rejects the rest.
	strict := protojson.UnmarshalOptions{RecursionLimit: 8}
	if len(body) <= maxBytes && descriptor.ParentFile().Package() == walletPackage && json.Unmarshal(body, &keys) == nil {
		if err := strict.Unmarshal(body, message); err == nil && wallet.object(keys, descriptor) {
			return nil
		}
	}
	proto.Reset(message)
	return ErrWalletMessage
}

// EncodeWallet applies the same rules to what this server is about to send.
func EncodeWallet(message proto.Message) ([]byte, error) {
	b, err := Encode(message)
	if err != nil || DecodeWallet(b, message.ProtoReflect().New().Interface()) != nil {
		return nil, ErrWalletMessage
	}
	return b, nil
}

func (b *walletBook) object(keys map[string]any, descriptor protoreflect.MessageDescriptor) bool {
	fields, found := descriptor.Fields(), 0
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		rule := b.fields[string(descriptor.Name())+"."+string(field.Name())]
		raw, ok := keys[field.JSONName()]
		if !paired(rule, keys, descriptor, ok) {
			return false
		}
		if !ok {
			if field.HasOptionalKeyword() || field.ContainingOneof() != nil {
				continue
			}
			return false
		}
		found++
		if !b.field(raw, field, rule, keys) {
			return false
		}
	}
	oneofs := descriptor.Oneofs()
	for i := 0; i < oneofs.Len(); i++ {
		if !chosen(keys, oneofs.Get(i)) {
			return false
		}
	}
	// A leftover key is a snake_case alias.
	return found == len(keys)
}

// Every declared oneof of this schema is mandatory. Optional fields are exempt.
func chosen(keys map[string]any, oneof protoreflect.OneofDescriptor) bool {
	if oneof.IsSynthetic() {
		return true
	}
	members := oneof.Fields()
	for i := 0; i < members.Len(); i++ {
		if _, ok := keys[members.Get(i).JSONName()]; ok {
			return true
		}
	}
	return false
}

// paired enforces the optional fields whose presence follows a sibling.
func paired(rule fieldRule, keys map[string]any, descriptor protoreflect.MessageDescriptor, present bool) bool {
	for name, want := range rule.PresentWhen {
		if value, _ := sibling(keys, descriptor, name); present != (value == want) {
			return false
		}
	}
	if rule.PresentWith != "" {
		if _, other := sibling(keys, descriptor, rule.PresentWith); present != other {
			return false
		}
	}
	return true
}

// sibling follows a dotted path of proto names from the current object.
func sibling(keys map[string]any, descriptor protoreflect.MessageDescriptor, path string) (string, bool) {
	name, rest, nested := strings.Cut(path, ".")
	field := descriptor.Fields().ByName(protoreflect.Name(name))
	if field == nil {
		return "", false
	}
	raw, ok := keys[field.JSONName()]
	if nested {
		child, _ := raw.(map[string]any)
		return sibling(child, field.Message(), rest)
	}
	value, _ := raw.(string)
	return value, ok
}

func (b *walletBook) field(raw any, field protoreflect.FieldDescriptor, rule fieldRule, keys map[string]any) bool {
	if field.IsMap() {
		entries, ok := raw.(map[string]any)
		for key, value := range entries {
			// Values are draft form text. The KYC engine judges them by field type.
			text, isText := value.(string)
			if !patterns["mapKey"].MatchString(key) || !isText || utf8.RuneCountInString(text) > b.mapValue ||
				strings.ContainsRune(text, 0) {
				return false
			}
		}
		return ok
	}
	if field.IsList() {
		items, ok := raw.([]any)
		for _, item := range items {
			if !b.value(item, field, rule, keys) {
				return false
			}
		}
		return ok
	}
	return b.value(raw, field, rule, keys)
}

func (b *walletBook) value(raw any, field protoreflect.FieldDescriptor, rule fieldRule, keys map[string]any) bool {
	switch field.Kind() {
	case protoreflect.MessageKind:
		nested, ok := raw.(map[string]any)
		return ok && b.object(nested, field.Message())
	case protoreflect.StringKind:
		text, ok := raw.(string)
		return ok && b.text(rule, text, keys, field.ContainingMessage())
	case protoreflect.BoolKind:
		_, ok := raw.(bool)
		return ok
	default:
		// The schema's only other kind is uint32. ProtoJSON also takes "5";
		// this dialect keeps integers as JSON numbers, without a negative zero.
		n, ok := raw.(float64)
		return ok && !math.Signbit(n)
	}
}

func (b *walletBook) text(r fieldRule, s string, keys map[string]any, descriptor protoreflect.MessageDescriptor) bool {
	if s == "" {
		return r.AllowEmpty
	}
	switch r.Format {
	case "instant":
		return instant(s)
	case "secret":
		return utf8.RuneCountInString(s) <= r.Max && !control.MatchString(s)
	case "text":
		return utf8.RuneCountInString(s) <= r.Max && !control.MatchString(s) && !blank.MatchString(s)
	case "mediaType":
		return slices.Contains(b.media, s)
	case "slot":
		return slices.Contains(b.slots, s)
	case "enum":
		return b.member(r, s)
	case "money":
		value, err := amount.Parse(s, b.scale(r, keys, descriptor))
		return err == nil && (r.AllowZero || value.Sign() > 0)
	case "rate":
		return positive(s, b.rateScale)
	case "email":
		return len(s) <= 254 && patterns["email"].MatchString(s)
	case "token":
		least, most := r.Min, 512
		if least == 0 {
			least = 16
		}
		return len(s) >= least && len(s) <= most && patterns["token"].MatchString(s)
	case "otpauth":
		return len(s) <= r.Max && patterns["otpauth"].MatchString(s)
	case "revision":
		return r.AllowZero && s == "0" || revision.MatchString(s)
	}
	pattern := patterns[r.Format]
	return pattern != nil && pattern.MatchString(s)
}

func (b *walletBook) member(r fieldRule, s string) bool {
	if slices.Contains(r.Also, s) {
		return true
	}
	if r.In != nil && !slices.Contains(r.In, s) {
		return false
	}
	return slices.ContainsFunc(r.Values, func(name string) bool { return slices.Contains(b.enums[name], s) })
}

// scale returns -1, which no amount satisfies, for an unknown currency or rail.
func (b *walletBook) scale(r fieldRule, keys map[string]any, descriptor protoreflect.MessageDescriptor) int {
	currency := r.Currency
	if r.By != "" {
		currency, _ = sibling(keys, descriptor, r.By)
	}
	for _, path := range r.ByRail {
		if rail, ok := sibling(keys, descriptor, path); ok {
			currency = b.rails[rail]
			if currency == "" {
				return -1
			}
			break
		}
	}
	if currency == "" && r.By == "" {
		// A saved destination does not name its rail. Check the widest scale
		// here; the withdrawal use case rechecks against the stored currency.
		widest := 0
		for _, scale := range b.scales {
			widest = max(widest, scale)
		}
		return widest
	}
	if scale, ok := b.scales[currency]; ok {
		return scale
	}
	return -1
}
