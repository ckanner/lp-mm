package registry

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

// Protector is process-local. Its key is supplied by a trusted operator, never
// by a browser or the database. Keep old key versions available during rotation.
type Protector struct {
	id    string
	aead  cipher.AEAD
	index [32]byte
}

func NewProtector(keyID string, key []byte) (*Protector, error) {
	if !catalog.ValidSubject(keyID) || len(key) != 32 {
		return nil, ErrProtected
	}
	derive := func(label string) []byte {
		m := hmac.New(sha256.New, key)
		_, _ = m.Write([]byte("lp-mm/registry/v1/" + label))
		return m.Sum(nil)
	}
	block, _ := aes.NewCipher(derive("encryption"))
	aead, _ := cipher.NewGCMWithRandomNonce(block)
	return &Protector{id: keyID, aead: aead, index: [32]byte(derive("index"))}, nil
}

func (p *Protector) bankRef(entity string, b Bank) string {
	m := hmac.New(sha256.New, p.index[:])
	raw, _ := json.Marshal([]string{entity, b.Region, b.BankName, b.Number})
	_, _ = m.Write(raw)
	return hex.EncodeToString(m.Sum(nil))
}

type Sealed struct {
	KeyID, Last4, Index string
	Ciphertext          []byte
}

// TargetProof uses only immutable dimensions from the independently verified
// payment. It excludes local operation IDs, recipient IDs, status and reason.
func TargetProof(entity string, key *Protector, x RecipientChange) (string, error) {
	if !catalog.ValidSubject(entity) || !validTarget(x, proofText) {
		return "", ErrInvalid
	}
	var bank, holder string
	if x.Bank != nil {
		if key == nil || key.aead == nil {
			return "", ErrProtected
		}
		bank = key.bankRef(entity, *x.Bank)
		holder = x.Bank.Holder
	}
	return digest([]string{"target/v1", entity, x.OwnerKind, x.Party, x.Currency, x.Channel, x.Network, x.Address, x.Tag, bank, holder}), nil
}

// Prepared contains a sanitized immutable copy of a validated command.
// Its fingerprint excludes randomized encryption bytes and request time.
type Prepared struct {
	entity, session, grant, read, fingerprint, target string
	edit                                              Edit
	payload                                           Command
	key                                               *Protector
	bank                                              Sealed
}

func (p Prepared) Entity() string      { return p.entity }
func (p Prepared) CommandID() string   { return p.edit.OperationID }
func (p Prepared) Action() string      { return p.grant }
func (p Prepared) ReadGrant() string   { return p.read }
func (p Prepared) Reason() string      { return p.edit.Reason }
func (p Prepared) Fingerprint() string { return p.fingerprint }
func (p Prepared) TargetRef() string   { return p.target }
func (p Prepared) SessionRef() string  { return p.session }
func (p Prepared) Bank() Sealed {
	b := p.bank
	b.Ciphertext = slices.Clone(b.Ciphertext)
	return b
}

func cloneBank(b *Bank) *Bank {
	if b == nil {
		return nil
	}
	c := *b
	c.Number = ""
	return &c
}

func (p Prepared) Payload() Command {
	switch x := p.payload.(type) {
	case ExternalChange:
		x.Assets = slices.Clone(x.Assets)
		x.Bank = cloneBank(x.Bank)
		return x
	case RecipientChange:
		x.Bank = cloneBank(x.Bank)
		return x
	}
	return p.payload
}

func SessionRef(entity, session string) string {
	return digest([]string{"session/v1", entity, session})
}

func (p Prepared) Unseal(b Sealed) (string, error) {
	r, ok := p.payload.(Reveal)
	if !ok || b.KeyID != p.key.id {
		return "", ErrProtected
	}
	raw, err := p.key.aead.Open(nil, nil, b.Ciphertext, []byte(digest([]string{p.entity, r.Target, r.ID, b.KeyID, b.Index, b.Last4})))
	if err != nil {
		return "", ErrProtected
	}
	return string(raw), nil
}

// A proof or operation ID can legitimately contain dates or long serials.
// Only compare against this command's own number. JSON quotes keep fields
// separate, including when the original ID uses punctuation between groups.
var idSeparators = regexp.MustCompile(`[-_.:/]`)

// Intent identifies a registry/v1 request for the shared receipt protocol.
// Only Admit can yield a Prepared command to the registry writer.
type Intent struct {
	request    Prepared
	replayOnly bool
}

func (i Intent) CommandID() string   { return i.request.CommandID() }
func (i Intent) Action() string      { return i.request.Action() }
func (i Intent) ReadGrant() string   { return i.request.ReadGrant() }
func (i Intent) Reason() string      { return i.request.Reason() }
func (i Intent) Fingerprint() string { return i.request.Fingerprint() }

func (i Intent) Admit() (Prepared, error) {
	if i.replayOnly || i.request.Fingerprint() == "" {
		return Prepared{}, ErrInvalid
	}
	return i.request, nil
}

// Identify keeps pre-upgrade requests comparable without authorizing a
// new registration, change or disclosure under the original text rules.
func Identify(entity, session string, key *Protector, cmd Command) (Intent, error) {
	p, err := Prepare(entity, session, key, cmd)
	if err != ErrInvalid {
		return Intent{request: p}, err
	}
	old, err := prepare(entity, session, key, cmd, true)
	if err != nil {
		return Intent{}, ErrInvalid
	}
	return Intent{request: old, replayOnly: true}, nil
}

func Prepare(entity, session string, key *Protector, cmd Command) (Prepared, error) {
	return prepare(entity, session, key, cmd, false)
}

func prepare(entity, session string, key *Protector, cmd Command, original bool) (Prepared, error) {
	label := safeText
	if original {
		label = proofText
	}
	var p Prepared
	if !catalog.ValidSubject(entity) {
		return p, ErrInvalid
	}
	p.entity, p.read = entity, "REGISTRY_READ"
	var b *Bank
	var target, id string
	switch x := cmd.(type) {
	case DictionaryChange:
		if !validDictionary(entity, x, label) {
			return Prepared{}, ErrInvalid
		}
		p.edit, p.payload, p.grant = x.Edit, x, "DICTIONARY_MANAGE"
	case ExternalChange:
		if !validExternal(x, label, original) {
			return Prepared{}, ErrInvalid
		}
		b, target, id = x.Bank, "EXTERNAL", x.ID
		x.Bank = cloneBank(b)
		x.Assets = slices.Clone(x.Assets)
		slices.Sort(x.Assets)
		p.edit, p.payload, p.grant = x.Edit, x, "EXTERNAL_MANAGE"
	case AccountChange:
		if _, e := Preview(entity, x.Dimensions); e != nil ||
			!slices.Contains([]string{"TRADING", "CLIENT", "FEE", "EQUITY"}, x.Role) || x.Action != "CREATE" && x.Action != "DISABLE" {
			return Prepared{}, ErrInvalid
		}
		p.edit, p.payload, p.grant = x.Edit, x, "ACCOUNT_MANAGE"
	case RecipientChange:
		if !validRecipient(x, label) {
			return Prepared{}, ErrInvalid
		}
		if x.Action == "CREATE" {
			ref, e := TargetProof(entity, key, x)
			if e != nil {
				return Prepared{}, e
			}
			p.target = ref
		}
		b, target, id = x.Bank, "RECIPIENT", x.ID
		x.Bank = cloneBank(b)
		p.edit, p.payload, p.grant, p.read = x.Edit, x, "RECIPIENT_MANAGE", "BENEFICIARY_READ"
	case Reveal:
		if !validReveal(x) || session == "" || len(session) > 256 || !utf8.ValidString(session) {
			return Prepared{}, ErrInvalid
		}
		if key == nil || key.aead == nil {
			return Prepared{}, ErrProtected
		}
		if x.Target == "RECIPIENT" {
			p.read = "BENEFICIARY_READ"
		}
		p.edit, p.payload, p.grant, p.key, p.session = x.Edit, x, "BANK_REVEAL", key, SessionRef(entity, session)
	default:
		return Prepared{}, ErrInvalid
	}
	if !validEdit(p.edit, label) {
		return Prepared{}, ErrInvalid
	}
	if b != nil {
		if key == nil || key.aead == nil {
			return Prepared{}, ErrProtected
		}
		// A repeated bank number in an alias, free-text reference or edit ID
		// must not escape to the ordinary receipt or audit trail.
		sanitized, _ := json.Marshal(p.payload)
		if !original {
			sanitized = idSeparators.ReplaceAll(sanitized, nil)
		}
		if bytes.Contains(sanitized, []byte(b.Number)) {
			return Prepared{}, ErrInvalid
		}
		p.bank = Sealed{KeyID: key.id, Last4: b.Number[len(b.Number)-4:], Index: key.bankRef(entity, *b)}
		aad := digest([]string{entity, target, id, key.id, p.bank.Index, p.bank.Last4})
		p.bank.Ciphertext = key.aead.Seal(nil, nil, []byte(b.Number), []byte(aad))
	}
	p.fingerprint = digest([]any{"registry/v1", entity, p.grant, p.payload, p.bank.Index, p.session})
	return p, nil
}

func (p Prepared) Edit() Edit { return p.edit }
