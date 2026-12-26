package bootstrap

import (
	"bytes"
	"context"
	"crypto/rand"
	"log/slog"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/sumsub"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	port "github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

// walletChannels is the process that speaks to the providers of the wallet. It
// listens nowhere. Without an account at a provider it says so and does nothing.
const (
	walletChannels = "wallet-channels"
	channelLease   = 2 * time.Minute // Longer than any single request to the provider.
	channelTimeout = 5 * time.Minute // All documents of one application included.
	channelIdle    = 5 * time.Second
)

// walletChannel is one account at the provider of identity reviews.
type walletChannel struct {
	provider    port.Provider
	environment string
	level       string
	sealer      *inbox.Sealer
}

// place names the environment of the account. The database keeps its own word for a
// channel that nobody has set up.
func (c *walletChannel) place() string {
	if c == nil {
		return "UNCONFIGURED"
	}
	return c.environment
}

// channels takes the account as a whole or not at all. It connects to nobody.
func (s *walletSetup) channels(in walletFile) error {
	if in.KYC == nil && in.Facts == nil {
		return nil
	}
	if in.KYC == nil || in.Facts == nil {
		return errConfig
	}
	var current inbox.SealKey
	var older []inbox.SealKey
	for _, k := range in.Facts.Keys {
		// Who holds a key of the customers could otherwise guess what a provider has said.
		if slices.ContainsFunc(in.Keys, func(own walletFileKey) bool { return bytes.Equal(own.Secret, k.Secret) }) {
			return errConfig
		}
		key := inbox.SealKey{Version: k.Version, Secret: ports.NewSecret(string(k.Secret))}
		if k.Version == in.Facts.CurrentKey && current.Version == 0 {
			current = key
		} else {
			older = append(older, key)
		}
	}
	sealer, err := inbox.NewSealer(current, older...)
	if err != nil {
		return err
	}
	cfg := sumsub.Config{Environment: in.KYC.Environment, Token: ports.NewSecret(in.KYC.Token), Secret: ports.NewSecret(in.KYC.Secret), Level: in.KYC.Level, Now: time.Now, Wait: walletauth.Pause}
	for _, secret := range in.KYC.Webhooks {
		cfg.Webhooks = append(cfg.Webhooks, ports.NewSecret(secret))
	}
	provider, err := sumsub.New(cfg)
	if err != nil {
		return err
	}
	s.channel = &walletChannel{provider, in.KYC.Environment, in.KYC.Level, sealer}
	if !s.channel.account().Valid() {
		return errConfig
	}
	return nil
}

// account is what the registry has to know about the channel.
func (c *walletChannel) account() kyc.Channel {
	return kyc.Channel{Provider: sumsub.Provider, Environment: c.environment, Level: c.level, Types: []string{kyc.Individual}, Lease: channelLease}
}

// fits tells whether a process may start with this file. The account at a provider
// lies only with the process that uses it, and that one needs the documents too.
func (s *walletSetup) fits(action string) bool {
	switch {
	case s == nil:
		return true
	case action == walletDocuments:
		return s.files != nil && s.channel == nil
	case action == walletChannels:
		return s.channel == nil || s.files != nil
	}
	return s.channel == nil
}

// channelAlarm leaves out the source: it may hold a number of the provider.
func channelAlarm(ctx context.Context, i inbox.Incident) {
	slog.ErrorContext(ctx, "身份核验需要人工处理", "kind", i.Kind, "subject", i.Subject)
}

func newHandoff(in *walletSetup, db localCluster) (*kyc.Handoff, error) {
	store, err := postgres.NewWalletAuth(postgres.New(db.trading), issuer, in.vault, walletauth.Standard())
	if err != nil {
		return nil, err
	}
	out := &kyc.Handoff{Entity: issuer, Worker: walletChannels + "-" + rand.Text(), Timeout: channelTimeout, Idle: channelIdle, Now: time.Now, Wait: walletauth.Pause,
		Mark: func(ctx context.Context, at kyc.Health) error {
			return store.MarkKyc(ctx, sumsub.Provider, in.channel.place(), at)
		},
		Report: func(code string) { slog.WarnContext(context.Background(), "身份核验渠道异常", "code", code) }}
	if in.channel == nil {
		slog.Warn("未配置身份核验渠道的凭据，初审通过的申请停在等待送审，不会用模拟结果代替", "code", kyc.Unconfigured)
		return out, nil
	}
	channel, err := postgres.NewKycChannel(store, in.channel.sealer, channelAlarm, in.channel.account())
	if err != nil {
		return nil, err
	}
	out.Registry, out.Files, out.Provider = channel, in.files, in.channel.provider
	return out, nil
}
