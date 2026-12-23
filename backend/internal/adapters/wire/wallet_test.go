package wire

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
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
		new(pb.BeneficiaryRequest),
		new(pb.Beneficiary),
		new(pb.BeneficiaryPage),
		new(pb.BeneficiaryLookup),
		new(pb.WithdrawalPreviewRequest),
		new(pb.WithdrawalPreview),
		new(pb.WithdrawalRequest),
		new(pb.Withdrawal),
		new(pb.WithdrawalLookup),
		new(pb.ClientWithdrawalLookup),
		new(pb.ConvertQuoteRequest),
		new(pb.ConvertQuote),
		new(pb.ConvertRequest),
		new(pb.ConvertOrder),
		new(pb.ClientOrderLookup),
		new(pb.TransactionFilter),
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

func TestWalletSharedContract(t *testing.T) {
	src, err := os.ReadFile("../../../../contracts/examples/wallet.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Message, Body, Hex string
		Valid                    bool
	}
	if err := json.Unmarshal(src, &cases); err != nil || len(cases) < 150 {
		t.Fatal("fixture inventory", err)
	}
	accepted, names := map[string]bool{}, map[string]bool{}
	for _, tc := range cases {
		if names[tc.Name] {
			t.Fatal("repeated case", tc.Name)
		}
		names[tc.Name] = true
		t.Run(tc.Name, func(t *testing.T) {
			body := []byte(tc.Body)
			if tc.Hex != "" {
				var err error
				if body, err = hex.DecodeString(tc.Hex); err != nil {
					t.Fatal(err)
				}
			}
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
	for _, path := range []string{rule.By, rule.PresentWith} {
		if path != "" {
			paths = append(paths, path)
		}
	}
	for path := range rule.PresentWhen {
		paths = append(paths, path)
	}
	return paths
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
		&pb.DepositInstructions{},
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
	for _, rule := range []string{`{"format":"unknown"}`, `{"format":"enum"}`, `{"format":"enum","values":["nope"]}`,
		`{"format":"money","currency":"BTC"}`, `{"format":"money","byRail":1}`} {
		if _, err := loadWallet(`{"fields":{"A.b":`+rule+`}}`, good[1], good[2], good[3]); err == nil {
			t.Error("accepted", rule)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("a broken embedded table must stop the process")
		}
	}()
	must(loadWallet("{", "", "", ""))
}

func TestWalletUnknownReferences(t *testing.T) {
	descriptor := new(pb.BankTarget).ProtoReflect().Descriptor()
	if value, ok := sibling(map[string]any{}, descriptor, "nope"); ok || value != "" {
		t.Error("unknown sibling")
	}
	if wallet.text(fieldRule{Format: "nope"}, "x", nil, descriptor) {
		t.Error("unknown format")
	}
}
