package postgres

import (
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
)

func TestRegistryAuditPrivacy(t *testing.T) {
	const grouped = "合成 12_34:56/78"
	for _, section := range []string{"accounts", "externals", "recipients", "dictionaries"} {
		x := auditEvent{Section: section, Reason: grouped}
		if x.publicReason() != "原备注含长数字，已隐藏" || x.Reason != grouped {
			t.Fatal("registry audit reason leaked or original changed")
		}
		x.Reason = "已核验"
		if x.publicReason() != x.Reason {
			t.Fatal("short registry note lost")
		}
	}
	if (auditEvent{Section: "dictionaries"}).publicValue(grouped) != "已隐藏" {
		t.Fatal("historical dictionary name disclosed")
	}
	other := auditEvent{Section: "settings", Reason: "批次-20261213"}
	if other.publicReason() != other.Reason || other.publicValue("12345678.52") != "12345678.52" {
		t.Fatal("unrelated operation or numeric configuration changed")
	}
	s := directoryAdmin()
	for _, p := range []struct{ action, section string }{{"DICTIONARY_MANAGE", "dictionaries"}, {"RECIPIENT_MANAGE", "recipients"}} {
		audit := ops.Audit{Section: p.section, Kind: p.action, OperationID: "cmd", ResourceID: "ref-20261213", Reason: grouped, OldValue: grouped, NewValue: grouped}
		receipt := asJSON(ops.Receipt{OperationID: "cmd", Audit: &audit})
		step := rowOf("ReadOperation", p.action, "ok", s.Revision, "", "", "", true, receipt, false)
		opSuccess(t, []sqlStep{step}, func(f *Facts) error {
			r, err := f.priorOperation(t.Context(), s, "cmd", "ok")
			if err != nil {
				return err
			}
			if r.Audit.Reason != "原备注含长数字，已隐藏" || r.Audit.ResourceID != audit.ResourceID ||
				p.section == "dictionaries" && (r.Audit.OldValue != "已隐藏" || r.Audit.NewValue != "已隐藏") {
				t.Fatal("unsafe receipt projection or changed reference")
			}
			return nil
		})
	}
}

func TestRegistryPrivateSearch(t *testing.T) {
	q := registry.Query{Resource: "externals", Search: "9876", Limit: 1}
	steps := []sqlStep{rowOf("FetchRegistryPage", orderUS, []byte(`[{"id":2,"at":20,"item":{"id":"bank","name":"9876-5432"}},{"id":1,"at":10,"item":{"id":"bank-9876","name":"9876-5432"}}]`))}
	opSuccess(t, steps, func(f *Facts) error {
		p, err := f.ReadRegistry(t.Context(), directoryAdmin(), q)
		if err == nil && (p.NextCursor == "" || len(p.Items.([]registry.External)) != 0) {
			t.Fatal("hidden digits matched a public search or lost the cursor")
		}
		return err
	})
	steps = []sqlStep{rowOf("FetchRegistryPage", orderUS, []byte(`[{"id":1,"at":10,"item":{"id":"bank-9876","name":"9876-5432"}}]`))}
	opSuccess(t, steps, func(f *Facts) error {
		p, err := f.ReadRegistry(t.Context(), directoryAdmin(), q)
		if err == nil {
			rows := p.Items.([]registry.External)
			if len(rows) != 1 || rows[0].ID != "bank-9876" || rows[0].Name != "已隐藏" {
				t.Fatal("visible identifier should remain searchable")
			}
		}
		return err
	})
}
