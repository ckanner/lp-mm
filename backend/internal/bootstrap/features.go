package bootstrap

import (
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/app/desk"
)

const (
	deskSwitch   = "LPMM_ENABLE_OTC_DESK"
	creditSwitch = "LPMM_ENABLE_INSTITUTION_CREDIT"
)

var featureSwitches = []string{deskSwitch, creditSwitch}

// Name the key but never repeat the value, which may be a misplaced secret.
var errFeature = errors.New("特性开关 " + strings.Join(featureSwitches, "、") + " 只接受 true 或 false")

// Both switches are off unless the deployment turns them on explicitly. The Go
// runtime keeps only the first of two entries with the same name, so a process
// cannot see a repeated switch. The deployment files must set each of them once.
type features struct{ desk, credit bool }

func readFeatures(env []string) (features, error) {
	set := make(map[string]bool)
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		if !slices.Contains(featureSwitches, key) {
			continue
		}
		if value != "true" && value != "false" {
			return features{}, errFeature
		}
		set[key] = value == "true"
	}
	return features{desk: set[deskSwitch], credit: set[creditSwitch]}, nil
}

// announce tells the operator which switches this process took. Without it, a
// forgotten one looks like an outage. Only the platform surface depends on
// them, so the other processes stay silent instead of reporting "false".
func (f features) announce() {
	slog.Info("特性开关", deskSwitch, f.desk, creditSwitch, f.credit)
}

// limit marks every market input before it reaches an order transaction. That
// transaction compares the mark with the locked capacity policy.
func (f features) limit(source func(string) desk.Inputs) func(string) desk.Inputs {
	return func(entity string) desk.Inputs {
		x := source(entity)
		x.DepositOnly = !f.credit
		return x
	}
}
