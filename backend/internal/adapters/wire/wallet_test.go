package wire

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/ckanner/lp-mm/backend/internal/gen/trading"
	pb "github.com/ckanner/lp-mm/backend/internal/gen/wallet"
	"github.com/ckanner/lp-mm/backend/internal/gen/walletspec"
)

func walletMessage(t *testing.T, name string) proto.Message {
	t.Helper()
	for _, candidate := range []proto.Message{
		new(pb.Nothing),
		new(pb.WalletProblem),
		new(pb.EmailChange),
		new(pb.RecoveryUploadRequest),
		new(pb.RegisterRequest),
		new(pb.SignInRequest),
		new(pb.WalletSession),
		new(pb.MailAccepted),
		new(pb.MailRequest),
		new(pb.TokenRequest),
		new(pb.ResetPasswordRequest),
		new(pb.ChangePasswordRequest),
		new(pb.ChangeEmailRequest),
		new(pb.FundPasswordRequest),
		new(pb.TotpEnrollRequest),
		new(pb.TotpEnrollment),
		new(pb.TotpConfirmRequest),
		new(pb.RecoveryRequest),
		new(pb.RecoveryStatus),
		new(pb.LocaleRequest),
		new(pb.KycOwner),
		new(pb.KycAttachment),
		new(pb.KycDraftRequest),
		new(pb.KycDraft),
		new(pb.KycSubmitRequest),
		new(pb.KycStage),
		new(pb.KycProgress),
		new(pb.UploadRequest),
		new(pb.AttachmentLookup),
		new(pb.AssetBalance),
		new(pb.AssetOverview),
		new(pb.WireInstructions),
		new(pb.ChainInstructions),
		new(pb.DepositInstructions),
		new(pb.BankTarget),
		new(pb.ChainTarget),
		new(pb.BeneficiaryMailRequest),
		new(pb.BeneficiaryRequest),
		new(pb.Beneficiary),
		new(pb.BeneficiaryFilter),
		new(pb.BeneficiaryPage),
		new(pb.BeneficiaryLookup),
		new(pb.ClientBeneficiaryLookup),
		new(pb.WithdrawalPreviewRequest),
		new(pb.WithdrawalPreview),
		new(pb.WithdrawalRequest),
		new(pb.Withdrawal),
		new(pb.WithdrawalLookup),
		new(pb.ClientWithdrawalLookup),
		new(pb.ConvertTerms),
		new(pb.ConvertDirection),
		new(pb.ConvertQuoteRequest),
		new(pb.ConvertQuote),
		new(pb.ConvertRequest),
		new(pb.ConvertOrder),
		new(pb.ClientOrderLookup),
		new(pb.TransactionFilter),
		new(pb.TransactionExportRequest),
		new(pb.TransactionLookup),
		new(pb.Transaction),
		new(pb.TransactionPage),
	} {
		if string(candidate.ProtoReflect().Descriptor().Name()) == name {
			return candidate
		}
	}
	t.Fatal("unknown message", name)
	return nil
}

type walletCase struct {
	Name, Message, Body, Hex string
	Valid                    bool
	// Pad appends insignificant whitespace to reach a size limit.
	Pad int
}

func (c walletCase) bytes(t *testing.T) []byte {
	t.Helper()
	if c.Hex == "" {
		return append([]byte(c.Body), bytes.Repeat([]byte{' '}, c.Pad)...)
	}
	body, err := hex.DecodeString(c.Hex)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func walletCases(t *testing.T) []walletCase {
	t.Helper()
	src, err := os.ReadFile("../../../../contracts/examples/wallet.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []walletCase
	if err := json.Unmarshal(src, &cases); err != nil || len(cases) < 370 {
		t.Fatal("fixture inventory", err)
	}
	return cases
}

func TestWalletSharedContract(t *testing.T) {
	accepted, names := map[string]bool{}, map[string]bool{}
	for _, tc := range walletCases(t) {
		if names[tc.Name] {
			t.Fatal("repeated case", tc.Name)
		}
		names[tc.Name] = true
		t.Run(tc.Name, func(t *testing.T) {
			body := tc.bytes(t)
			got := walletMessage(t, tc.Message)
			problem := DecodeWallet(body, got)
			if !tc.Valid {
				if !errors.Is(problem, ErrWalletMessage) || !proto.Equal(got, walletMessage(t, tc.Message)) {
					t.Fatalf("expected safe rejection, got %v %v", got, problem)
				}
				return
			}
			if problem != nil {
				t.Fatal(problem)
			}
			accepted[tc.Message] = true
			encoded, err := EncodeWallet(got)
			if err != nil {
				t.Fatal(err)
			}
			var actual, want any
			if json.Unmarshal(encoded, &actual) != nil || json.Unmarshal(body, &want) != nil || !reflect.DeepEqual(actual, want) {
				t.Errorf("roundtrip %s != %s", encoded, body)
			}
		})
	}
	messages := pb.File_wallet_proto.Messages()
	for i := range messages.Len() {
		if name := string(messages.Get(i).Name()); !accepted[name] {
			t.Error("no valid sample", name)
		}
	}
}

// Removing any one cross field rule must let a shared counterexample through.
func TestWalletEveryRuleHasWitness(t *testing.T) {
	cases, original := walletCases(t), wallet.rules
	defer func() { wallet.rules = original }()
	for message, rules := range original {
		for i := range rules {
			wallet.rules = maps.Clone(original)
			wallet.rules[message] = slices.Concat(rules[:i], rules[i+1:])
			if !slices.ContainsFunc(cases, func(c walletCase) bool {
				return !c.Valid && c.Message == message && DecodeWallet(c.bytes(t), walletMessage(t, message)) == nil
			}) {
				t.Error("rule without counterexample", message, i)
			}
		}
	}
}

func TestWalletFormatCoverage(t *testing.T) {
	want := map[string]bool{}
	messages := pb.File_wallet_proto.Messages()
	for i := range messages.Len() {
		message := messages.Get(i)
		fields := message.Fields()
		for j := range fields.Len() {
			field := fields.Get(j)
			switch {
			case field.IsMap():
				if field.MapValue().Kind() != protoreflect.StringKind {
					t.Error("unhandled map", field.FullName())
				}
			case field.Kind() == protoreflect.StringKind:
				name := string(message.Name()) + "." + string(field.Name())
				want[name] = true
				for _, path := range references(wallet.fields[name]) {
					if !declared(message, path) {
						t.Error("unknown sibling", name, path)
					}
				}
			case field.Kind() != protoreflect.MessageKind && field.Kind() != protoreflect.BoolKind && field.Kind() != protoreflect.Uint32Kind:
				t.Error("unhandled kind", field.FullName())
			}
		}
	}
	for name := range want {
		if _, ok := wallet.fields[name]; !ok {
			t.Error("missing format", name)
		}
	}
	for name := range wallet.fields {
		if !want[name] {
			t.Error("stale format", name)
		}
	}
}

func references(rule fieldRule) []string {
	paths := slices.Clone([]string(rule.ByRail))
	if rule.By != "" {
		paths = append(paths, rule.By)
	}
	return paths
}

func conditionPaths(rules ...cond) (paths []string) {
	for _, c := range rules {
		for _, path := range append([]string{c.Field, c.AtMost, c.Equals, c.Same, c.StatusOf}, c.Sum...) {
			if path != "" {
				paths = append(paths, path)
			}
		}
		children := slices.Concat(c.Iff, c.All, c.Any)
		for _, child := range []*cond{c.Not, c.If, c.Then} {
			if child != nil {
				children = append(children, *child)
			}
		}
		paths = append(paths, conditionPaths(children...)...)
		if c.Every != nil {
			for _, path := range conditionPaths(*c.Every) {
				paths = append(paths, c.Field+"."+path)
			}
		}
		if c.Distinct != "" {
			paths = append(paths, c.Field+"."+c.Distinct)
		}
	}
	return paths
}

func TestWalletRuleReferences(t *testing.T) {
	for name, rules := range wallet.rules {
		message := pb.File_wallet_proto.Messages().ByName(protoreflect.Name(name))
		if message == nil {
			t.Fatal("unknown message", name)
		}
		for _, path := range conditionPaths(rules...) {
			if !declared(message, path) {
				t.Error("unknown field", name, path)
			}
		}
	}
	for name := range wallet.limits {
		if name != "default" && pb.File_wallet_proto.Messages().ByName(protoreflect.Name(name)) == nil {
			t.Error("limit for unknown message", name)
		}
	}
}

func declared(message protoreflect.MessageDescriptor, path string) bool {
	name, rest, nested := strings.Cut(path, ".")
	field := message.Fields().ByName(protoreflect.Name(name))
	return field != nil && (!nested || declared(field.Message(), rest))
}

func TestWalletDuplicates(t *testing.T) {
	for _, body := range []string{`{"email":"a@example.test","email":"a@example.test"}`,
		`{"email":"a@example.test","em\u0061il":"b@example.test"}`} {
		if DecodeWallet([]byte(body), new(pb.MailRequest)) == nil {
			t.Error(body)
		}
	}
}

func TestWalletScale(t *testing.T) {
	for _, body := range []string{`{"rail":"USD_ABA","amount":"1.001"}`, `{"rail":"SOL","amount":"1.0000001"}`} {
		if DecodeWallet([]byte(body), new(pb.WithdrawalPreviewRequest)) == nil {
			t.Error(body)
		}
	}
}

func TestWalletNested(t *testing.T) {
	for _, body := range []string{
		`{"items":[{"currency":"USD","available":"1.001","frozen":"0","held":"0"}],"asOf":"2026-12-23T08:30:00.000Z"}`,
		`{"items":[{"currency":"USD","available":"1","frozen":"0"}],"asOf":"2026-12-23T08:30:00.000Z"}`,
	} {
		if DecodeWallet([]byte(body), new(pb.AssetOverview)) == nil {
			t.Error(body)
		}
	}
}

func TestWalletBoundaries(t *testing.T) {
	largest := append(bytes.Repeat([]byte{' '}, maxBytes-2), '{', '}')
	if err := DecodeWallet(largest, new(pb.Nothing)); err != nil {
		t.Fatal(err)
	}
	if DecodeWallet(append(largest, ' '), new(pb.Nothing)) == nil {
		t.Error("oversize")
	}
	// Only this schema has a format table, so other messages fail closed.
	if DecodeWallet([]byte(`{}`), new(trading.Level)) == nil {
		t.Error("foreign message")
	}
	secret := "1234567.891"
	err := DecodeWallet([]byte(`{"rail":"USD_ABA","amount":"`+secret+`"}`), new(pb.WithdrawalPreviewRequest))
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Error("echoed value", err)
	}
	for _, message := range []proto.Message{
		&pb.MailRequest{Email: "not-an-address"},
		&pb.MailRequest{Email: string([]byte{0xff})},
		&pb.DepositInstructions{Wire: &pb.WireInstructions{}},
		&pb.TransactionLookup{TransactionId: strings.Repeat("a", maxBytes)},
	} {
		if b, err := EncodeWallet(message); !errors.Is(err, ErrWalletMessage) || b != nil {
			t.Error("encoded invalid", message.ProtoReflect().Descriptor().Name())
		}
	}
	if !Country("HK") || Country("XX") || Country("hk") || len(wallet.countries) != 249 {
		t.Error("ISO 3166-1 alpha-2 inventory")
	}
}

func TestWalletTableLoading(t *testing.T) {
	good := []string{walletspec.WalletFormats, walletspec.WalletValues, walletspec.KycFields, walletspec.Countries}
	for i := range good {
		bad := slices.Clone(good)
		bad[i] = "{"
		if _, err := loadWallet(bad[0], bad[1], bad[2], bad[3]); err == nil {
			t.Error("broken document accepted", i)
		}
	}
	for _, part := range []string{`"days": 366`, `"rows": 5000`, `"bytes": 4194304`, `"atOnce": 1`, `"hourly": 10`, `"columns": [`} {
		name, _, _ := strings.Cut(part, ":")
		bad := strings.Replace(good[1], name+":", `"other":`, 1)
		if _, err := loadWallet(good[0], bad, good[2], good[3]); bad == good[1] || err == nil {
			t.Error("export without", name)
		}
	}
	load := func(head, field, rule string) error {
		_, err := loadWallet(`{`+head+`,"fields":{"A.b":`+field+`},"rules":{"A":[`+rule+`]}}`, good[1], good[2], good[3])
		return err
	}
	head, field, rule := `"emailPattern":"a","labelDeny":"a","nameDeny":"a","nameBlank":"a","pageSize":1,"limits":{"default":1}`, `{"format":"id"}`, `{"field":"a","present":true}`
	if err := load(head, field, rule); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`"emailPattern":"a"`, `"labelDeny":"a"`, `"nameDeny":"a"`, `"nameBlank":"a"`, `"pageSize":1`, `"default":1`} {
		broken := map[string]string{"missing": strings.Replace(strings.Replace(head, part+",", "", 1), part, "", 1)}
		if strings.HasSuffix(part, `"a"`) {
			broken["not a pattern"] = strings.Replace(head, part, strings.Replace(part, `"a"`, `"("`, 1), 1)
		}
		for how, bad := range broken {
			if bad == head || load(bad, field, rule) == nil {
				t.Error("accepted", how, bad)
			}
		}
	}
	for _, bad := range []string{`{"format":"unknown"}`, `{"format":"enum"}`, `{"format":"enum","values":["nope"]}`,
		`{"format":"money","currency":"BTC"}`, `{"format":"money","byRail":1}`} {
		if load(head, bad, rule) == nil {
			t.Error("accepted", bad)
		}
	}
	for _, bad := range []string{`{}`, `{"present":true}`, `{"field":"a","zero":true,"positive":true}`,
		`{"field":"a","not":{"field":"a","zero":true}}`, `{"if":{"field":"a","zero":true}}`,
		`{"iff":[{"field":"a","zero":true}]}`, `{"field":"a","statusOf":"b","table":"nope"}`,
		`{"all":[{}]}`, `{"not":{}}`, `{"field":"a","every":{}}`, `{"every":{"field":"a","zero":true}}`,
		`{"sum":["a","b"],"zero":true}`, `{"sum":["a"],"equals":"b"}`, `{"field":"a","sum":["a","b"],"atMost":"c"}`,
		`{"equals":"b"}`, `{"sum":["a","b"],"not":{"field":"a","zero":true}}`} {
		if load(head, field, bad) == nil {
			t.Error("accepted", bad)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("a broken embedded table must stop the process")
		}
	}()
	must(loadWallet("{", "", "", ""))
}

func TestWalletTransactionExport(t *testing.T) {
	export := TransactionExport()
	if export.Days != 366 || export.Rows != 5000 || export.Bytes != 4<<20 || export.AtOnce != 1 || export.Hourly != 10 ||
		len(slices.Compact(slices.Sorted(slices.Values(export.Columns)))) != 26 || export.Columns[0] != "transactionId" {
		t.Error("export rules", export)
	}
}

func TestWalletPageSize(t *testing.T) {
	if PageSize() != 20 {
		t.Error("page size", PageSize())
	}
}

func TestWalletProblemStatus(t *testing.T) {
	for code, status := range wallet.problems {
		if ProblemStatus(code) != status || status < 400 || status > 599 {
			t.Error("status", code, status)
		}
	}
	if ProblemStatus("RESULT_UNKNOWN") != 503 || ProblemStatus("INVALID_CREDENTIALS") != 401 || ProblemStatus("TIMEOUT") != 0 {
		t.Error("problem table")
	}
}

// Go executes none of the KYC value rules yet; it only has to be able to.
func TestWalletKycPatterns(t *testing.T) {
	var forms struct {
		Types map[string]struct{ Pattern string }
	}
	if err := json.Unmarshal([]byte(walletspec.KycFields), &forms); err != nil {
		t.Fatal(err)
	}
	for name, kind := range forms.Types {
		if _, err := regexp.Compile(kind.Pattern); err != nil {
			t.Error(name, err)
		}
	}
}

// The largest draft the matrix allows, in Chinese, must survive both directions.
func TestWalletMaximumDraft(t *testing.T) {
	type field struct{ ID, Type string }
	var forms struct {
		Types    map[string]struct{ Max int }
		Business struct {
			Fields      []field
			Attachments []slot
			Owners      struct {
				Max         int
				Fields      []field
				Attachments []slot
			}
		}
	}
	if err := json.Unmarshal([]byte(walletspec.KycFields), &forms); err != nil {
		t.Fatal(err)
	}
	fill := func(fields []field) map[string]string {
		values := map[string]string{}
		for _, f := range fields {
			values[f.ID] = strings.Repeat("中", max(forms.Types[f.Type].Max, 64))
		}
		return values
	}
	id := strings.Repeat("a", 64)
	attachment := func(slot, owner string) *pb.KycAttachment {
		return &pb.KycAttachment{AttachmentId: id, Slot: slot, OwnerId: owner, MediaType: "application/pdf",
			Size: 5 << 20, Sha256: id, ScanStatus: "QUARANTINED", UploadedAt: "2026-12-23T08:30:00.000Z"}
	}
	draft := &pb.KycDraft{ApplicationId: id, Revision: "999999999999999999", ApplicantType: "BUSINESS",
		SchemaVersion: 2, Fields: fill(forms.Business.Fields), SavedAt: "2026-12-23T08:30:00.000Z"}
	for _, row := range forms.Business.Attachments {
		draft.Attachments = append(draft.Attachments, attachment(row.Slot, ""))
	}
	for i := range forms.Business.Owners.Max {
		owner := fmt.Sprintf("own-%d", i)
		draft.Owners = append(draft.Owners, &pb.KycOwner{OwnerId: owner, Fields: fill(forms.Business.Owners.Fields)})
		for _, row := range forms.Business.Owners.Attachments {
			draft.Attachments = append(draft.Attachments, attachment(row.Slot, owner))
		}
	}
	request := &pb.KycDraftRequest{BaseRevision: draft.Revision, ApplicantType: draft.ApplicantType,
		SchemaVersion: 2, Fields: draft.Fields, Owners: draft.Owners}
	if forms.Business.Owners.Max != 20 || len(draft.Attachments) != 26 {
		t.Fatal("matrix shape")
	}
	for _, message := range []proto.Message{request, draft} {
		body, err := EncodeWallet(message)
		if err != nil || len(body) <= 64<<10 {
			t.Fatal(len(body), err)
		}
		got := message.ProtoReflect().New().Interface()
		if err := DecodeWallet(body, got); err != nil || !proto.Equal(got, message) {
			t.Fatal(err)
		}
	}
}

func TestWalletUnknownReferences(t *testing.T) {
	descriptor := new(pb.BankTarget).ProtoReflect().Descriptor()
	if value, ok := sibling(map[string]any{}, descriptor, "nope"); ok || value != nil {
		t.Error("unknown sibling")
	}
	if wallet.text(fieldRule{Format: "nope"}, "x", nil, descriptor) {
		t.Error("unknown format")
	}
}

// A full page at the widest field values stays inside its own message limit.
func TestWalletFullPage(t *testing.T) {
	wide := func(n int) string { return strings.Repeat("中", n) }
	id, when := strings.Repeat("a", 64), "2026-12-23T08:30:00.000Z"
	money, reason := "999999999999999999.999999", "RETURNED_TO_SENDER"
	fee, actual := "499999999999999999.999999", "500000000000000000.000000"
	charged, refunded := "100000000000000000.000000", "399999999999999999.999999"
	history := &pb.TransactionPage{NextCursor: strings.Repeat("c", 256)}
	saved := &pb.BeneficiaryPage{NextCursor: strings.Repeat("c", 256)}
	for range wallet.pageSize {
		history.Items = append(history.Items, &pb.Transaction{TransactionId: id, TransactionType: "WITHDRAWAL",
			RequestedAmount: money, RequestedCurrency: "USDT", ActualAmount: &actual,
			ActualCurrency: proto.String("USDT"), FeeAmount: fee, FeeCurrency: "USDT", CreatedAt: when,
			CompletedAt: &when, DisplayStatus: "COMPLETED", DetailStatus: "PARTIAL_REFUNDED",
			FailureReasonCode: &reason, Rail: "TRC20", ChargedFeeAmount: &charged, RefundedAmount: &refunded,
			ReturnedAmount: &actual})
		saved.Items = append(saved.Items, &pb.Beneficiary{BeneficiaryId: id, Label: wide(64), Currency: "USDT",
			Rail: "USD_SWIFT", HolderName: wide(200), BankName: wide(200), DisplayTarget: wide(128),
			Verified: false, CreatedAt: when, ClientBeneficiaryId: &id})
	}
	for _, page := range []proto.Message{history, saved} {
		body, err := EncodeWallet(page)
		if err != nil || len(body) > wallet.limit(page.ProtoReflect().Descriptor().Name()) {
			t.Fatal(len(body), err)
		}
	}
}

// A comparison with a missing side never holds, so its negation does.
func TestWalletAbsentOperand(t *testing.T) {
	original := wallet.rules
	defer func() { wallet.rules = original }()
	for _, rule := range []cond{
		{Field: "charge_bearer", Equals: "amount"},
		{Field: "amount", Equals: "charge_bearer"},
		{Field: "amount", AtMost: "charge_bearer"},
		{Sum: []string{"amount", "amount"}, AtMost: "charge_bearer"},
		{Field: "charge_bearer", Same: "rail"},
		{Field: "rail", Same: "charge_bearer"},
		{Field: "charge_bearer", Same: "charge_bearer"},
	} {
		wallet.rules = map[string][]cond{"WithdrawalPreviewRequest": {{Not: &rule}}}
		body := []byte(`{"rail":"USD_ABA","amount":"1"}`)
		if err := DecodeWallet(body, new(pb.WithdrawalPreviewRequest)); err != nil {
			t.Error(rule, err)
		}
	}
}

// A withdrawal is acceptable exactly when its history row is.
func TestWalletWithdrawalProjection(t *testing.T) {
	var values struct {
		WithdrawalStatuses map[string]string
		FailureReasons     []string
	}
	if err := json.Unmarshal([]byte(walletspec.WalletValues), &values); err != nil {
		t.Fatal(err)
	}
	const when, total = "2026-12-23T08:30:00.000Z", 10
	grid, text := []int{0, 1, 2, 8, 9, 10}, strconv.Itoa
	for status, display := range values.WithdrawalStatuses {
		var ended *string
		if display != "PROCESSING" {
			ended = proto.String(when)
		}
		seen := 0
		for _, fee := range []int{0, 2} {
			for n := range len(grid) * len(grid) * len(grid) * len(grid) {
				settled, charged := grid[n%6], grid[n/6%6]
				refunded, returned := grid[n/36%6], grid[n/216]
				order := &pb.Withdrawal{WithdrawalId: "w-1", ClientWithdrawalId: "c-1", Currency: "USD",
					Rail: "USD_ABA", DisplayTarget: "****1", RequestedAmount: text(total), FeeAmount: text(fee),
					NetAmount: text(total - fee), SettledAmount: text(settled), ChargedFeeAmount: text(charged),
					RefundedAmount: text(refunded), ReturnedAmount: text(returned), DisplayStatus: display,
					DetailStatus: status, CreatedAt: when, CompletedAt: ended}
				_, want := EncodeWallet(order)
				row := &pb.Transaction{TransactionId: "w-1", TransactionType: "WITHDRAWAL", RequestedAmount: text(total),
					RequestedCurrency: "USD", FeeAmount: text(fee), FeeCurrency: "USD", CreatedAt: when, CompletedAt: ended,
					DisplayStatus: display, DetailStatus: status, Rail: "USD_ABA", ChargedFeeAmount: proto.String(text(charged)),
					RefundedAmount: proto.String(text(refunded)), ReturnedAmount: proto.String(text(returned))}
				if settled != 0 {
					row.ActualAmount, row.ActualCurrency = proto.String(text(settled)), proto.String("USD")
				}
				if _, got := EncodeWallet(row); (got == nil) != (want == nil) {
					t.Fatal("history differs", status, fee, settled, charged, refunded, returned, got, want)
				}
				if want != nil {
					continue
				}
				seen++
				// The amounts do not matter to the reason. Try each with the first that fit.
				for _, reason := range values.FailureReasons {
					if seen > 1 {
						break
					}
					order.FailureReasonCode, row.FailureReasonCode = &reason, &reason
					_, want := EncodeWallet(order)
					if _, got := EncodeWallet(row); (got == nil) != (want == nil) {
						t.Error("history differs", status, reason, got, want)
					}
				}
			}
		}
		if seen == 0 {
			t.Error("no acceptable withdrawal", status)
		}
	}
}
