package bootstrap

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Notifications carry no order data or authority. Use a dedicated connection:
// the worker lease lives in a long transaction, which would defer delivery.
// The indexed risk scan continues during listener startup and reconnects.
type noticeConn interface {
	runtimeQuery
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	WaitForNotification(context.Context) (*pgconn.Notification, error)
	Close(context.Context) error
}

type riskListener struct {
	config      *pgx.ConnConfig
	runtime     Runtime
	fingerprint string
}

func connectRisk(ctx context.Context, cfg *pgx.ConnConfig) (noticeConn, error) {
	return pgx.ConnectConfig(ctx, cfg)
}

func (l riskListener) watch(ctx context.Context, wake chan<- struct{}, connect func(context.Context, *pgx.ConnConfig) (noticeConn, error)) {
	c, err := connect(ctx, l.config.Copy())
	if err != nil {
		return
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if l.runtime.verifyTarget(ctx, c, l.fingerprint) != nil {
		return
	}
	if _, err = c.Exec(ctx, "LISTEN lpmm_testnet_risk"); err != nil {
		return
	}
	for {
		if _, err = c.WaitForNotification(ctx); err != nil {
			return
		}
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (l riskListener) start(ctx context.Context) (<-chan struct{}, func()) {
	ctx, cancel := context.WithCancel(ctx)
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			l.watch(ctx, wake, connectRisk)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}()
	return wake, func() { cancel(); <-done }
}
