package bootstrap

import (
	"errors"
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
var errFeature = errors.New("特性开关 " + strings.Join(featureSwitches, "、") + " 只接受 true 或 false，且不得重复设置")

// Both switches are off unless the deployment turns them on explicitly.
type features struct{ desk, credit bool }

func readFeatures(env []string) (features, error) {
	set := make(map[string]bool)
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		if !slices.Contains(featureSwitches, key) {
			continue
		}
		if _, repeated := set[key]; repeated || value != "true" && value != "false" {
			return features{}, errFeature
		}
		set[key] = value == "true"
	}
	return features{desk: set[deskSwitch], credit: set[creditSwitch]}, nil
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
