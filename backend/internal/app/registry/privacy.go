package registry

import "regexp"

// Cover the same separators as the exact-number check on registration,
// plus Unicode spaces, dashes and format characters. This rule is for
// display text, never for business IDs or chain addresses.
var longNumber = regexp.MustCompile(`\p{Nd}(?:[\p{Z}\p{Pd}._:/\p{Cf}]*\p{Nd}){7}`)

func HasLongNumber(text string) bool { return longNumber.MatchString(text) }

const HiddenName = "已隐藏"

func PublicName(name string) string {
	if HasLongNumber(name) {
		return HiddenName
	}
	return name
}

// Redact only freshly decoded read models. Keep the actual target and ledger
// keys for lookups. A display alias is never an instruction to move funds.
const hiddenBankAlias = "BANK-HIDDEN"

func (b *BankView) redact() {
	if b != nil {
		b.Holder = PublicName(b.Holder)
		b.BankName = PublicName(b.BankName)
	}
}

func (d *Dictionary) Redact() { d.Name = PublicName(d.Name) }
func (r *Recipient) Redact()  { r.Bank.redact() }

func (a *Account) Redact() {
	if a.Role == "BANK" && HasLongNumber(a.Subaccount) {
		a.Subaccount = hiddenBankAlias
		a.Name = DisplayName(a.Dimensions)
	}
}

func (x *External) Redact() {
	x.Name = PublicName(x.Name)
	x.Bank.redact()
	if x.Kind == "BANK" && HasLongNumber(x.AccountAlias) {
		x.AccountAlias = hiddenBankAlias
	}
	for i := range x.Accounts {
		x.Accounts[i].Redact()
	}
}
