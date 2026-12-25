package kyc_test

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/gen/walletspec"
)

func archive(t *testing.T) kyc.Archive {
	t.Helper()
	out, err := kyc.ReadArchive(append(slices.Clone(walletspec.KycArchive), walletspec.KycFields)...)
	if err != nil || len(out) < 2 {
		t.Fatal(len(out), err)
	}
	return out
}

func values(all []kyc.Shown) map[string]string {
	out := map[string]string{}
	for _, x := range all {
		out[x.ID] = x.Value
	}
	return out
}

// The staff see the plain facts, the beginning of a name and the end of a
// number. Nothing tells how long the rest is.
func TestApplicantIsMasked(t *testing.T) {
	a := archive(t)
	person := map[string]string{"firstName": "Jane", "lastName": "李", "nativeName": " 张小明 ", "phone": "+8613800001234", "email": "jane@example.com", "gender": "FEMALE", "birthDate": "1990-01-02",
		"nationality": "CN", "passportNumber": "E12345678", "chinaIdNumber": "1234567", "ssn": "12345678", "politicallyExposed": "false", "street": "长安街 1 号", "wealthSource": "工资"}
	want := map[string]string{"firstName": "J***", "lastName": "***", "nativeName": "张***", "phone": "***", "email": "***", "gender": "***", "birthDate": "***",
		"nationality": "CN", "passportNumber": "****5678", "chinaIdNumber": "****", "ssn": "****5678", "politicallyExposed": "***", "street": "***", "wealthSource": "***"}
	for _, schema := range []int32{2, 3} {
		out, ok := a.Fields(schema, kyc.Individual, person)
		if !ok || !maps.Equal(values(out), want) {
			t.Fatal(schema, ok, out)
		}
		if out[0].ID != "firstName" || out[0].Tier != kyc.Personal || out[len(out)-1].ID != "politicallyExposed" {
			t.Fatal("not in the order of the form", out)
		}
	}
	firm := map[string]string{"companyName": "示例贸易", "registrationNumber": "91310000MA1K", "principalName": "Bo Li", "submitterName": "王", "registrationCountry": "SG"}
	if out, ok := a.Fields(3, kyc.Business, firm); !ok || !maps.Equal(values(out), map[string]string{"companyName": "示例贸易", "registrationNumber": "****MA1K", "principalName": "B***", "submitterName": "***", "registrationCountry": "SG"}) {
		t.Fatal(ok, out)
	}
	owner := map[string]string{"name": "Ann Lee", "idNumber": "S1234567D", "percent": "30", "birthDate": "1980-01-01"}
	if out, ok := a.Owner(2, owner); !ok || !maps.Equal(values(out), map[string]string{"name": "A***", "idNumber": "****567D", "percent": "30", "birthDate": "***"}) {
		t.Fatal(ok, out)
	}
}

// What a table does not know is not shown under another one.
func TestApplicantOfAnotherForm(t *testing.T) {
	a := archive(t)
	good := map[string]string{"firstName": "Jane"}
	for name, ok := range map[string]bool{
		"unknown version": second(a.Fields(9, kyc.Individual, good)),
		"unknown kind":    second(a.Fields(3, "TRUST", good)),
		"unknown answer":  second(a.Fields(3, kyc.Individual, map[string]string{"firstName": "Jane", "nickname": "Jj"})),
		"unknown owner":   second(a.Owner(9, good)),
		"nothing at all":  second(kyc.Archive{}.Fields(3, kyc.Business, nil)),
	} {
		if ok {
			t.Fatal(name)
		}
	}
	if _, _, ok := a.Caption(9, kyc.Individual, good); ok {
		t.Fatal("a caption without a table")
	}
	table := func(version, tier, owners string) string {
		one := `{"fields":[{"id":"a","tier":"` + tier + `"}]`
		return `{"version":` + version + `,"individual":` + one + `},"business":` + one + `,"owners":{"fields":[` + owners + `]}}}`
	}
	fine := table("4", "PII", `{"id":"b","tier":"BASIC"}`)
	if _, err := kyc.ReadArchive(fine); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string][]string{
		"no JSON": {"{"}, "twice": {fine, fine}, "version 0": {table("0", "PII", `{"id":"b","tier":"BASIC"}`)}, "unknown tier": {table("4", "SECRET", `{"id":"b","tier":"BASIC"}`)},
		"no owners": {table("4", "PII", "")}, "no name": {table("4", "PII", `{"id":"","tier":"BASIC"}`)}, "no tier": {table("4", "PII", `{"id":"b"}`)},
	} {
		if out, err := kyc.ReadArchive(bad...); err == nil || out != nil {
			t.Fatal(name)
		}
	}
}

func second[T any](_ T, ok bool) bool { return ok }

func TestCaptions(t *testing.T) {
	a := archive(t)
	for _, c := range []struct {
		kind          string
		in            map[string]string
		name, country string
	}{
		{kyc.Individual, map[string]string{"firstName": "Jane", "lastName": "Roe", "residenceCountry": "SG"}, "J*** R***", "SG"},
		{kyc.Individual, map[string]string{"firstName": "Xiaoming", "lastName": "Zhang", "nativeName": "张小明", "residenceCountry": "CN", "nationality": "HK"}, "张***", "CN"},
		{kyc.Business, map[string]string{"companyName": "Example Ltd", "registrationCountry": "HK", "operatingCountry": "SG"}, "E***", "HK"},
	} {
		if name, country, ok := a.Caption(3, c.kind, c.in); !ok || name != c.name || country != c.country {
			t.Fatal(name, country, ok)
		}
	}
	for number, want := range map[string]string{"": "", "66f1c0de12ab": "****de12ab", "short": "****", "elevenchars": "****"} {
		if got := kyc.Remote(number); got != want {
			t.Fatal(number, got)
		}
	}
}

// Every status is in one group, as the list and its filters say.
func TestStatusGroups(t *testing.T) {
	want := map[string]string{
		"UNSUBMITTED": "UNSUBMITTED", "PENDING_INTERNAL": "PENDING",
		"APPROVED_INTERNAL": "APPROVED", "PENDING_KYC_VENDOR": "APPROVED", "APPROVED_KYC_VENDOR": "APPROVED", "PENDING_VA_PROVIDER": "APPROVED", "VA_OPENED": "APPROVED",
		"ALLOCATING_ADDRESSES": "APPROVED", "PROVISIONING_REVIEW": "APPROVED", "ACTIVE": "APPROVED",
		"REJECTED_INTERNAL": "REJECTED", "REJECTED_KYC_VENDOR": "REJECTED", "REJECTED_VA_PROVIDER": "REJECTED",
		"SUSPENDED": "OTHER", "CLOSED": "OTHER", "RENEWED": "OTHER",
	}
	seen := map[string]string{}
	for _, group := range []string{"UNSUBMITTED", "PENDING", "APPROVED", "REJECTED", "OTHER"} {
		all, ok := kyc.Statuses(group)
		if !ok {
			t.Fatal(group)
		}
		for _, status := range all {
			if seen[status] != "" || kyc.Group(status) != group {
				t.Fatal(status, group, seen[status])
			}
			seen[status] = group
		}
	}
	if !reflect.DeepEqual(seen, want) {
		t.Fatal(seen)
	}
	if all, ok := kyc.Statuses(""); all != nil || !ok || kyc.Group("SOMETHING") != "OTHER" {
		t.Fatal("no filter", all, ok)
	}
	if _, ok := kyc.Statuses(strings.ToLower("PENDING")); ok {
		t.Fatal("unknown group")
	}
}
