package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/ckanner/lp-mm/backend/internal/domain/address"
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
	"otp":       regexp.MustCompile(`^[0-9]{6}$`),
	"token":     regexp.MustCompile(`^[A-Za-z0-9_-]+$`),
	"base32":    regexp.MustCompile(`^[A-Z2-7]{16,64}$`),
	"otpauth":   regexp.MustCompile(`^otpauth://totp/[!-~]+$`),
	"sha256":    regexp.MustCompile(`^[0-9a-f]{64}$`),
	"hash":      regexp.MustCompile(`^[0-9a-f]{32}$`),
	"fieldName": regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,127}$`),
	"account":   regexp.MustCompile(`^[A-Za-z0-9]{4,34}$`),
	"routing":   regexp.MustCompile(`^[0-9]{9}$`),
	"swift":     regexp.MustCompile(`^[A-Z]{6}[A-Z0-9]{2}([A-Z0-9]{3})?$`),
	"address":   regexp.MustCompile(`^[A-Za-z0-9]{26,64}$`),
	// The holder types this one, and capitals do not count. "account" is what a provider names.
	"payoutAccount": regexp.MustCompile(`^[A-Z0-9]{4,34}$`),
	// An IANA time zone. "Local" would be that of the server.
	"zone":   regexp.MustCompile(`^(UTC|[A-Z][A-Za-z0-9_+-]{0,31}(/[A-Za-z0-9_+-]{1,31}){1,2})$`),
	"mapKey": regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,63}$`),
}

var (
	control = regexp.MustCompile(`\p{Cc}`)
	blank   = regexp.MustCompile(`^\p{Zs}*$`)
	// ProtoJSON also takes "5", 5.0 or 5e0. This dialect has one spelling.
	integer = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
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
	Format     string
	Currency   string
	By         string
	ByRail     oneOrMany
	Values     oneOrMany
	In         []string
	Also       []string
	Min        int
	Max        int
	AllowZero  bool
	AllowEmpty bool
}

// cond is one node of the declarative cross field rules. Exactly one operator
// is set; wallet.ts interprets the same table.
type cond struct {
	Field string
	// Sum replaces Field as the subject of AtMost and Equals.
	Sum []string
	// Operators on the value at Field.
	In       []any
	Present  *bool
	Positive bool
	Zero     bool
	// Every holds for each message in the list at Field, seen from that message.
	Every *cond
	// Distinct holds when no two messages in the list at Field agree in that field of theirs.
	Distinct string
	AtMost   string
	Equals   string
	// Same compares two strings verbatim; Equals compares decimals.
	Same     string
	StatusOf string
	Table    string
	// Combinators. If requires Then.
	Not  *cond
	If   *cond
	Then *cond
	Iff  []cond
	All  []cond
	Any  []cond
}

// ExportRules bounds one history export and orders its columns. The heading of a column is
// "csv." and its name in the shared copy.
type ExportRules struct {
	Days, Rows, Bytes int
	// Exports of one customer under way, and in an hour.
	AtOnce, Hourly int
	Columns        []string
}

type walletBook struct {
	export    ExportRules
	fields    map[string]fieldRule
	rules     map[string][]cond
	limits    map[string]int
	enums     map[string][]string
	tables    map[string]map[string]any
	scales    map[string]int
	rails     map[string]string
	problems  map[string]int
	email     *regexp.Regexp
	media     []string
	kycSlots  []string
	recovery  []string
	countries []string
	rateScale int
	mapValue  int
	pageSize  int

	// A label and the names of a payout go into a letter. They must not look like a
	// link, or hide what they say.
	typed, typedBlank, nameBlank *regexp.Regexp
	deny                         map[string]*regexp.Regexp
}

type slot struct{ Slot string }

func slotNames(rows ...[]slot) (names []string) {
	for _, row := range slices.Concat(rows...) {
		names = append(names, row.Slot)
	}
	return names
}

func loadWallet(formats, values, kyc, countries string) (*walletBook, error) {
	var table struct {
		RateScale    int
		PageSize     int
		EmailPattern string
		LabelDeny    string
		NameDeny     string
		NameBlank    string
		Limits       map[string]int
		Fields       map[string]fieldRule
		Rules        map[string][]cond
	}
	var shared map[string]json.RawMessage
	var money struct {
		Currencies        map[string]struct{ Scale int }
		Rails             map[string]string
		Problems          map[string]int
		TransactionExport ExportRules
	}
	var forms struct {
		Upload struct{ MediaTypes []string }
		Blank  string
		Types  struct {
			Text     struct{ Pattern string }
			LongText struct{ Max int }
		}
		// Individual and business applicants share the attachment namespace.
		Individual struct{ Attachments []slot }
		Business   struct {
			Attachments []slot
			Owners      struct{ Attachments []slot }
		}
		Recovery struct{ Attachments []slot }
	}
	var iso struct{ Codes []string }
	if err := errors.Join(json.Unmarshal([]byte(formats), &table), json.Unmarshal([]byte(values), &shared),
		json.Unmarshal([]byte(values), &money), json.Unmarshal([]byte(kyc), &forms),
		json.Unmarshal([]byte(countries), &iso)); err != nil {
		return nil, err
	}
	var shapes [6]*regexp.Regexp
	var broken error
	for i, pattern := range []string{table.EmailPattern, forms.Types.Text.Pattern, forms.Blank, table.LabelDeny, table.NameDeny, table.NameBlank} {
		shape, err := regexp.Compile(pattern)
		shapes[i], broken = shape, errors.Join(broken, err)
	}
	if broken != nil || table.EmailPattern == "" || table.LabelDeny == "" || table.NameDeny == "" || table.NameBlank == "" || table.Limits["default"] <= 0 || table.PageSize <= 0 {
		return nil, errors.New("钱包格式表缺少邮箱规则、标签与户名规则、默认上限或单页上限")
	}
	export := money.TransactionExport
	if min(export.Days, export.Rows, export.Bytes, export.AtOnce, export.Hourly, len(export.Columns)) <= 0 {
		return nil, errors.New("钱包取值表缺少交易记录导出的上限或列")
	}
	b := &walletBook{export: export, fields: table.Fields, rules: table.Rules, limits: table.Limits, email: shapes[0],
		typed: shapes[1], typedBlank: shapes[2], nameBlank: shapes[5],
		deny:  map[string]*regexp.Regexp{"label": shapes[3], "name": shapes[4]},
		enums: map[string][]string{}, tables: map[string]map[string]any{}, scales: map[string]int{},
		rails: money.Rails, problems: money.Problems, media: forms.Upload.MediaTypes, countries: iso.Codes,
		kycSlots: slotNames(forms.Individual.Attachments, forms.Business.Attachments, forms.Business.Owners.Attachments),
		recovery: slotNames(forms.Recovery.Attachments), rateScale: table.RateScale, mapValue: forms.Types.LongText.Max, pageSize: table.PageSize}
	for name, raw := range shared {
		var list []string
		var keyed map[string]any
		if json.Unmarshal(raw, &list) == nil {
			b.enums[name] = list
		} else if json.Unmarshal(raw, &keyed) == nil {
			b.tables[name] = keyed
			for key := range keyed {
				b.enums[name] = append(b.enums[name], key)
			}
		}
	}
	for name, currency := range money.Currencies {
		b.scales[name] = currency.Scale
	}
	for name, rule := range b.fields {
		if !b.known(rule) {
			return nil, errors.New("钱包格式表存在无法识别的规则: " + name)
		}
	}
	for name, rules := range b.rules {
		if !b.sound(rules...) {
			return nil, errors.New("钱包跨字段规则不完整: " + name)
		}
	}
	return b, nil
}

func (b *walletBook) sound(rules ...cond) bool {
	for _, c := range rules {
		field := []bool{c.In != nil, c.Present != nil, c.Positive, c.Zero, c.Every != nil, c.Distinct != "", c.AtMost != "", c.Equals != "", c.Same != "", c.StatusOf != ""}
		summed := c.Sum != nil
		group := []bool{c.Not != nil, c.If != nil, c.Iff != nil, c.All != nil, c.Any != nil}
		set := 0
		for _, used := range slices.Concat(field, group) {
			if used {
				set++
			}
		}
		// A field operator takes one subject; only comparisons accept a sum.
		subject := c.Field != "" || summed
		if set != 1 || slices.Contains(field, true) != subject || (c.If != nil) != (c.Then != nil) ||
			summed && (len(c.Sum) < 2 || c.Field != "" || c.AtMost == "" && c.Equals == "") ||
			c.Iff != nil && len(c.Iff) != 2 || c.StatusOf != "" && b.tables[c.Table] == nil {
			return false
		}
		children := slices.Concat(c.Iff, c.All, c.Any)
		for _, child := range []*cond{c.Not, c.If, c.Then, c.Every} {
			if child != nil {
				children = append(children, *child)
			}
		}
		if !b.sound(children...) {
			return false
		}
	}
	return true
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
	case "instant", "secret", "text", "label", "name", "email", "mediaType", "kycSlot", "recoverySlot", "anySlot", "rate":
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

// TransactionExport is an engineering choice, the same on both ends.
func TransactionExport() ExportRules { return wallet.export }

// PageSize is the most that one page of a list holds.
func PageSize() int { return wallet.pageSize }

// Country reports an officially assigned ISO 3166-1 alpha-2 code.
func Country(code string) bool { return slices.Contains(wallet.countries, code) }

// ProblemStatus is the HTTP status of a problem code, or zero for an unknown code.
func ProblemStatus(code string) int { return wallet.problems[code] }

func (b *walletBook) limit(name protoreflect.Name) int {
	if size, ok := b.limits[string(name)]; ok {
		return size
	}
	return b.limits["default"]
}

// DecodeWallet fills message from strict ProtoJSON. On failure it stays empty.
func DecodeWallet(body []byte, message proto.Message) error {
	descriptor := message.ProtoReflect().Descriptor()
	// ProtoJSON rejects duplicates (including escaped keys), unknown names,
	// invalid UTF-8 and two members of one oneof. The walk rejects the rest.
	strict := protojson.UnmarshalOptions{RecursionLimit: 8}
	if len(body) <= wallet.limit(descriptor.Name()) && descriptor.ParentFile().Package() == walletPackage {
		// Keep number literals so the walk can judge their spelling.
		var keys map[string]any
		raw := json.NewDecoder(bytes.NewReader(body))
		raw.UseNumber()
		if raw.Decode(&keys) == nil {
			if err := strict.Unmarshal(body, message); err == nil && wallet.object(keys, descriptor) {
				return nil
			}
		}
	}
	proto.Reset(message)
	return ErrWalletMessage
}

// EncodeWallet applies the same rules to what this server is about to send.
func EncodeWallet(message proto.Message) ([]byte, error) {
	b, err := (protojson.MarshalOptions{EmitDefaultValues: true}).Marshal(message)
	// ProtoJSON pads its output at random; compact it before measuring.
	var compact bytes.Buffer
	if err != nil || json.Compact(&compact, b) != nil ||
		DecodeWallet(compact.Bytes(), message.ProtoReflect().New().Interface()) != nil {
		return nil, ErrWalletMessage
	}
	return compact.Bytes(), nil
}

func (b *walletBook) object(keys map[string]any, descriptor protoreflect.MessageDescriptor) bool {
	fields, found := descriptor.Fields(), 0
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		raw, ok := keys[field.JSONName()]
		if !ok {
			if field.HasOptionalKeyword() || field.ContainingOneof() != nil {
				continue
			}
			return false
		}
		found++
		if !b.field(raw, field, b.fields[string(descriptor.Name())+"."+string(field.Name())], keys) {
			return false
		}
	}
	oneofs := descriptor.Oneofs()
	for i := 0; i < oneofs.Len(); i++ {
		if !chosen(keys, oneofs.Get(i)) {
			return false
		}
	}
	// A leftover key is a snake_case alias. Cross field rules see only valid values.
	return found == len(keys) && !slices.ContainsFunc(b.rules[string(descriptor.Name())], func(rule cond) bool {
		return !b.holds(rule, keys, descriptor)
	})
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

func (b *walletBook) holds(c cond, keys map[string]any, descriptor protoreflect.MessageDescriptor) bool {
	holds := func(child cond) bool { return b.holds(child, keys, descriptor) }
	fails := func(child cond) bool { return !holds(child) }
	switch {
	case c.Not != nil:
		return fails(*c.Not)
	case c.If != nil:
		return fails(*c.If) || holds(*c.Then)
	case c.Iff != nil:
		return holds(c.Iff[0]) == holds(c.Iff[1])
	case c.All != nil:
		return !slices.ContainsFunc(c.All, fails)
	case c.Any != nil:
		return slices.ContainsFunc(c.Any, holds)
	}
	if c.AtMost != "" || c.Equals != "" {
		return compares(c, keys, descriptor)
	}
	value, present := sibling(keys, descriptor, c.Field)
	switch {
	case c.Present != nil:
		return present == *c.Present
	case c.Every != nil:
		items, _ := value.([]any)
		of := descriptor.Fields().ByName(protoreflect.Name(c.Field)).Message()
		return !slices.ContainsFunc(items, func(item any) bool {
			nested, _ := item.(map[string]any)
			return !b.holds(*c.Every, nested, of)
		})
	case c.Distinct != "":
		items, _ := value.([]any)
		of := descriptor.Fields().ByName(protoreflect.Name(c.Field)).Message()
		seen := map[any]bool{}
		for _, item := range items {
			nested, _ := item.(map[string]any)
			own, _ := sibling(nested, of, c.Distinct)
			seen[own] = true
		}
		return len(seen) == len(items)
	case c.In != nil:
		return present && slices.Contains(c.In, value)
	case c.Same != "":
		other, found := sibling(keys, descriptor, c.Same)
		return present && found && value == other
	case c.StatusOf != "":
		from, _ := sibling(keys, descriptor, c.StatusOf)
		name, _ := from.(string)
		status, known := b.tables[c.Table][name]
		return known && value == status
	}
	// Positive or Zero.
	number, ok := decimal(value)
	return ok && (number.Sign() > 0) == c.Positive
}

// compares checks a field or an exact decimal sum against another field.
// A missing amount satisfies neither comparison.
func compares(c cond, keys map[string]any, descriptor protoreflect.MessageDescriptor) bool {
	terms := c.Sum
	if terms == nil {
		terms = []string{c.Field}
	}
	var total amount.Decimal
	ok := true
	for _, path := range terms {
		value, _ := sibling(keys, descriptor, path)
		term, valid := decimal(value)
		next, err := total.Add(term)
		total, ok = next, ok && valid && err == nil
	}
	other, _ := sibling(keys, descriptor, c.AtMost+c.Equals)
	bound, bounded := decimal(other)
	if c.Equals != "" {
		return ok && bounded && total.Cmp(bound) == 0
	}
	return ok && bounded && total.Cmp(bound) <= 0
}

func decimal(value any) (amount.Decimal, bool) {
	text, _ := value.(string)
	number, err := amount.Parse(text, amount.MaxScale)
	return number, err == nil
}

// sibling follows a dotted path of proto names from the current object.
func sibling(keys map[string]any, descriptor protoreflect.MessageDescriptor, path string) (any, bool) {
	name, rest, nested := strings.Cut(path, ".")
	field := descriptor.Fields().ByName(protoreflect.Name(name))
	if field == nil {
		return nil, false
	}
	raw, ok := keys[field.JSONName()]
	if nested {
		child, _ := raw.(map[string]any)
		return sibling(child, field.Message(), rest)
	}
	return raw, ok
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
		// A message with a cursor is one page of a longer list.
		if field.ContainingMessage().Fields().ByName("next_cursor") != nil && len(items) > b.pageSize {
			return false
		}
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
		// The schema's only other kind is uint32.
		n, ok := raw.(json.Number)
		return ok && integer.MatchString(n.String())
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
	case "label", "name":
		return utf8.RuneCountInString(s) <= r.Max && b.typed.MatchString(s) && !b.typedBlank.MatchString(s) && !b.deny[r.Format].MatchString(s)
	case "address":
		// Only the mixed case of ERC-55 can tell a mistyped address.
		network, _ := sibling(keys, descriptor, r.By)
		return patterns["address"].MatchString(s) && (network != "ERC20" || address.Valid("USDT", "ETHEREUM", s, ""))
	case "mediaType":
		return slices.Contains(b.media, s)
	case "kycSlot":
		return slices.Contains(b.kycSlots, s)
	case "recoverySlot":
		return slices.Contains(b.recovery, s)
	case "anySlot":
		return slices.Contains(b.kycSlots, s) || slices.Contains(b.recovery, s)
	case "enum":
		return b.member(r, s)
	case "money":
		value, err := amount.Parse(s, b.scale(r, keys, descriptor))
		return err == nil && (r.AllowZero || value.Sign() > 0)
	case "rate":
		return positive(s, b.rateScale)
	case "email":
		// RFC 5321 also bounds the local part to 64 octets.
		return len(s) <= 254 && b.email.MatchString(s) && strings.IndexByte(s, '@') <= 64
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
		value, _ := sibling(keys, descriptor, r.By)
		currency, _ = value.(string)
	}
	for _, path := range r.ByRail {
		if value, ok := sibling(keys, descriptor, path); ok {
			rail, _ := value.(string)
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
