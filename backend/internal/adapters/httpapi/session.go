package httpapi

import (
	"context"
	"strconv"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/routes"
	"github.com/ckanner/lp-mm/backend/internal/gen/trading"
)

type Sessions struct {
	Browser
	Login  func(context.Context, id.Request, string, string, string) (authn.Ticket, error)
	Lookup func(context.Context, id.Request, id.Rules, authn.Ticket, id.Action) (authn.Ticket, error)
}

func (s Sessions) Bind(h *server.Hertz) error {
	if !s.valid() || s.Login == nil || s.Lookup == nil {
		return id.ErrInvalid
	}
	var login, current, renew, logout string
	switch s.Site {
	case id.Platform:
		login, current, renew, logout = routes.LoginPath, routes.SessionInfoPath, routes.RenewPath, routes.LogoutPath
	case id.Operations:
		login, current, renew, logout = routes.OpsLoginPath, routes.OpsSessionInfoPath, routes.OpsRenewPath, routes.OpsLogoutPath
	default:
		// The wallet has its own customers and never shares these credentials.
		return id.ErrInvalid
	}
	h.POST(login, s.handle("LOGIN"))
	h.GET(current, s.handle(id.Current))
	h.POST(renew, s.handle(id.Renew))
	h.POST(logout, s.handle(id.Logout))
	return nil
}

func (s Sessions) call(ctx context.Context, c *app.RequestContext, r id.Request, action id.Action) (authn.Ticket, error) {
	if len(c.URI().QueryString()) != 0 || len(c.Request.Header.PeekAll("X-Account-ID")) != 0 {
		return authn.Ticket{}, id.ErrInvalid
	}
	if action == "LOGIN" {
		var in trading.LoginRequest
		if err := readMessage(c.Request.Body(), &in); err != nil {
			return authn.Ticket{}, err
		}
		return s.Login(ctx, r, in.Username, in.Password, in.Otp)
	}
	t, err := s.ticket(c, action == id.Current)
	if err != nil {
		return authn.Ticket{}, err
	}
	if c.IsPost() && readMessage(c.Request.Body(), &trading.Empty{}) != nil {
		return authn.Ticket{}, id.ErrInvalid
	}
	return s.Lookup(ctx, r, s.Rules, t, action)
}

func (s Sessions) handle(action id.Action) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		r, err := s.begin(c)
		if err != nil {
			failure(c, r, err)
			return
		}
		t, err := s.call(ctx, c, r, action)
		if err != nil {
			failure(c, r, err)
			return
		}
		const flags = "; Path=/; Secure; HttpOnly; SameSite=Strict"
		if action == id.Logout {
			c.Header("Set-Cookie", s.cookie()+"=; Max-Age=0"+flags)
			c.Status(204)
			return
		}
		if t.Cookie() == "" || !t.Valid() || t.Surface() != s.Site || t.Organization != r.Organization || t.Revision < 1 || t.ExpiresAt.IsZero() {
			failure(c, r, id.ErrDenied)
			return
		}
		if action != id.Current {
			c.Header("Set-Cookie", s.cookie()+"="+t.Cookie()+flags)
		}
		body := trading.Session{
			Organization: t.Organization, Principal: t.Principal, Account: t.Account, Role: string(t.Role),
			AuthorizationVersion: strconv.FormatInt(t.Revision, 10), Csrf: t.CSRF(), ExpiresAt: t.ExpiresAt.UTC().Format("2006-01-02T15:04:05.000Z"),
			Grants: t.Grants, TradingLead: t.TradingLead,
		}
		for _, a := range t.Accounts {
			body.Accounts = append(body.Accounts, &trading.AccountAccess{Id: a.ID, Name: a.Name, Internal: a.Internal})
		}
		reply(c, 200, &body)
	}
}
